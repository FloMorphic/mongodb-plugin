package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/FloMorphic/mongodb-plugin/internal/mongodb"
	"github.com/Inflowenger/go-plugin-sdk/sdkv1"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// ------------------------------------------------------------------- read --

type findInput struct {
	Collection string `json:"collection"`
	Filter     string `json:"filter"`
	Projection string `json:"projection"`
	Sort       string `json:"sort"`
	Limit      string `json:"limit"`
}

// maxRowLimit is the ceiling on how many documents a read returns. A larger
// request is clamped to it rather than refused, and it is also the default.
const maxRowLimit = 100

func (r *Registry) find() sdkv1.Action {
	return sdkv1.Action{
		Method:      "mongodb.find",
		Title:       "Find (read)",
		Description: "Query a collection and get the matching documents back. The filter, projection and sort are MongoDB query JSON; pull values from the flow inline with {{$.path}}. At most 100 documents are returned.",
		Icon:        sdkv1.Icon{Icon: "mdi-database-search"},
		Form:        findForm,
		RequestHandler: run(r, "find", func(ctx context.Context, job *sdkv1.Job, client *mongodb.Client, in findInput) (map[string]any, error) {
			collection := strings.TrimSpace(in.Collection)
			if collection == "" {
				return nil, fmt.Errorf("missing required input: collection")
			}
			filter, err := parseDoc("filter", in.Filter)
			if err != nil {
				return nil, err
			}
			projection, err := parseDoc("projection", in.Projection)
			if err != nil {
				return nil, err
			}
			sort, err := parseDoc("sort", in.Sort)
			if err != nil {
				return nil, err
			}
			limit, err := resolveLimit(in.Limit)
			if err != nil {
				return nil, err
			}

			job.Progress(50, sdkv1.Frame{Title: "find", Content: preview(collection, in.Filter)})

			res, err := client.Find(ctx, collection, filter, projection, sort, limit)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"documents": res.Documents,
				"count":     res.Count,
			}, nil
		}),
	}
}

// resolveLimit turns the (already {{$.path}}-resolved) limit field into the
// document cap to apply. Empty means the default; anything over the ceiling is
// clamped to it, so a read never returns more than maxRowLimit documents. A
// non-number is an error, since it is almost always an unresolved token the user
// meant to fill.
func resolveLimit(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return maxRowLimit, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("max documents must be a whole number up to %d: %q", maxRowLimit, s)
	}
	if n <= 0 || n > maxRowLimit {
		return maxRowLimit, nil
	}
	return n, nil
}

// ------------------------------------------------------------------ write --

type writeInput struct {
	Collection string `json:"collection"`
	Operation  string `json:"operation"`
	Document   string `json:"document"`
	Filter     string `json:"filter"`
	Update     string `json:"update"`
	Upsert     bool   `json:"upsert"`
}

func (r *Registry) write() sdkv1.Action {
	return sdkv1.Action{
		Method:      "mongodb.write",
		Title:       "Write (insert / update / delete)",
		Description: "Run an insert, update or delete and get the affected counts back. Pick the operation; supply a document (insert), or a filter and update (update/delete). Values accept {{$.path}} tokens.",
		Icon:        sdkv1.Icon{Icon: "mdi-database-edit"},
		Form:        writeForm,
		RequestHandler: run(r, "write", func(ctx context.Context, job *sdkv1.Job, client *mongodb.Client, in writeInput) (map[string]any, error) {
			collection := strings.TrimSpace(in.Collection)
			if collection == "" {
				return nil, fmt.Errorf("missing required input: collection")
			}
			op := normalizeOp(in.Operation)
			if op == "" {
				return nil, fmt.Errorf("operation must be one of: insertOne, insertMany, updateOne, updateMany, replaceOne, deleteOne, deleteMany (got %q)", in.Operation)
			}

			job.Progress(50, sdkv1.Frame{Title: op, Content: preview(collection, firstNonEmpty(in.Filter, in.Document))})

			res, err := r.runWrite(ctx, client, collection, op, in)
			if err != nil {
				return nil, err
			}
			return writeOutput(res), nil
		}),
	}
}

// runWrite dispatches a write operation to the matching client call, decoding
// the JSON inputs each one needs.
func (r *Registry) runWrite(ctx context.Context, client *mongodb.Client, collection, op string, in writeInput) (mongodb.WriteResult, error) {
	switch op {
	case "insertOne":
		doc, err := requireDoc("document", in.Document)
		if err != nil {
			return mongodb.WriteResult{}, err
		}
		return client.InsertOne(ctx, collection, doc)

	case "insertMany":
		docs, err := parseDocArray(in.Document)
		if err != nil {
			return mongodb.WriteResult{}, err
		}
		return client.InsertMany(ctx, collection, docs)

	case "updateOne", "updateMany":
		filter, err := requireDoc("filter", in.Filter)
		if err != nil {
			return mongodb.WriteResult{}, err
		}
		update, err := requireDoc("update", in.Update)
		if err != nil {
			return mongodb.WriteResult{}, err
		}
		if !hasUpdateOperator(update) {
			return mongodb.WriteResult{}, fmt.Errorf("update must use update operators, e.g. {\"$set\": {...}}; to swap a whole document use replaceOne")
		}
		return client.Update(ctx, collection, filter, update, op == "updateMany", in.Upsert)

	case "replaceOne":
		filter, err := requireDoc("filter", in.Filter)
		if err != nil {
			return mongodb.WriteResult{}, err
		}
		doc, err := requireDoc("document", in.Document)
		if err != nil {
			return mongodb.WriteResult{}, err
		}
		return client.Replace(ctx, collection, filter, doc, in.Upsert)

	case "deleteOne", "deleteMany":
		filter, err := requireDoc("filter", in.Filter)
		if err != nil {
			return mongodb.WriteResult{}, err
		}
		return client.Delete(ctx, collection, filter, op == "deleteMany")
	}
	return mongodb.WriteResult{}, fmt.Errorf("unsupported operation: %s", op)
}

// --------------------------------------------------------- insert / upsert --

// insertInput is a document to write, given one of two ways. The field values
// loaded into the form arrive under `values`; a pasted JSON object arrives as
// `record` and, when present, wins.
type insertInput struct {
	Collection string         `json:"collection"`
	Values     map[string]any `json:"values"`
	Record     string         `json:"record"`
}

func (r *Registry) insert() sdkv1.Action {
	return sdkv1.Action{
		Method:      "mongodb.document.insert",
		Title:       "Insert / Upsert document",
		Description: "Write a document to a collection from field inputs or a JSON record. When it carries an _id that already exists, the stored document is replaced instead (upsert). Values accept {{$.path}} tokens.",
		Icon:        sdkv1.Icon{Icon: "mdi-file-document-plus"},
		Form:        insertForm,
		RequestHandler: run(r, "insert", func(ctx context.Context, job *sdkv1.Job, client *mongodb.Client, in insertInput) (map[string]any, error) {
			collection := strings.TrimSpace(in.Collection)
			if collection == "" {
				return nil, fmt.Errorf("missing required input: collection")
			}
			doc, err := insertData(job, in)
			if err != nil {
				return nil, err
			}
			if len(doc) == 0 {
				return nil, fmt.Errorf("no document values: fill in at least one field, or a JSON record")
			}

			// An _id turns a clash into a replace (upsert); without one, the
			// server generates an _id and it is a plain insert.
			id, hasID := doc["_id"]

			job.Progress(50, sdkv1.Frame{Title: "insert", Content: preview(collection, "")})

			var res mongodb.WriteResult
			if hasID {
				res, err = client.Replace(ctx, collection, bson.M{"_id": id}, doc, true)
			} else {
				res, err = client.InsertOne(ctx, collection, doc)
			}
			if err != nil {
				return nil, err
			}
			out := writeOutput(res)
			out["collection"] = collection
			out["upsert"] = hasID
			out["document"] = mongodb.NormalizeForOutput(doc)
			return out, nil
		}),
	}
}

// insertData turns the action's two input shapes into the document to write. A
// JSON record wins when present; otherwise the loaded field inputs are used,
// with each value resolved and typed the way a JSON scalar is.
func insertData(job *sdkv1.Job, in insertInput) (bson.M, error) {
	// A pasted record. Its {{$.path}} tokens were resolved by run() before it
	// reached here, since Record is a plain string field, so it now parses as
	// ordinary (or extended) JSON.
	if rec := strings.TrimSpace(in.Record); rec != "" {
		return requireDoc("record", rec)
	}

	// Field inputs. run()'s reflect walker rewrites strings on the input, but not
	// the values inside this map, so resolve them here. A blank field is omitted.
	vr := newVarResolver(job)
	doc := bson.M{}
	for key, raw := range in.Values {
		s, ok := raw.(string)
		if !ok {
			if raw != nil {
				doc[key] = raw
			}
			continue
		}
		if s = strings.TrimSpace(vr.resolve(s)); s == "" {
			continue
		}
		doc[key] = coerceValue(s)
	}
	return doc, nil
}

// ------------------------------------------------------ create collection --

type createCollectionInput struct {
	Collection string `json:"collection"`
}

func (r *Registry) createCollection() sdkv1.Action {
	return sdkv1.Action{
		Method:      "mongodb.collection.create",
		Title:       "Create Collection (if not exists)",
		Description: "Create a collection only if it does not already exist; an existing collection is left untouched. Creating a collection makes it empty — writing documents is the Write or Insert action's job.",
		Icon:        sdkv1.Icon{Icon: "mdi-table-plus"},
		Form:        createCollectionForm,
		RequestHandler: run(r, "create collection", func(ctx context.Context, job *sdkv1.Job, client *mongodb.Client, in createCollectionInput) (map[string]any, error) {
			collection := strings.TrimSpace(in.Collection)
			if collection == "" {
				return nil, fmt.Errorf("missing required input: collection")
			}

			job.Progress(50, sdkv1.Frame{Title: "create collection", Content: collection})

			created, err := client.CreateCollection(ctx, collection)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"collection": collection,
				"created":    created,
			}, nil
		}),
	}
}

// ---------------------------------------------------------------- helpers --

// validOps is the set of write operations the Write action accepts, keyed by
// their canonical (lower-case) form for lenient matching.
var validOps = map[string]string{
	"insertone":  "insertOne",
	"insertmany": "insertMany",
	"updateone":  "updateOne",
	"updatemany": "updateMany",
	"replaceone": "replaceOne",
	"deleteone":  "deleteOne",
	"deletemany": "deleteMany",
}

// normalizeOp maps a user-typed operation to its canonical name, or "" if it is
// not one this plugin runs. Matching ignores case and separators, so "update_one"
// and "updateOne" are the same.
func normalizeOp(op string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(op) {
		if r >= 'a' && r <= 'z' {
			b.WriteRune(r)
		}
	}
	return validOps[b.String()]
}

// hasUpdateOperator reports whether an update document is expressed with update
// operators ($set, $inc, …) rather than a plain replacement, which the driver
// requires for UpdateOne/UpdateMany.
func hasUpdateOperator(update bson.M) bool {
	for k := range update {
		if strings.HasPrefix(k, "$") {
			return true
		}
	}
	return false
}

// parseDoc decodes an optional JSON object field into BSON. An empty field is a
// nil document, which the caller reads as "no filter / no projection". MongoDB
// Extended JSON is accepted, so {"_id": {"$oid": "..."}} and {"$date": ...}
// resolve to real ObjectIDs and dates.
func parseDoc(field, raw string) (bson.M, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	var doc bson.M
	if err := bson.UnmarshalExtJSON([]byte(s), false, &doc); err != nil {
		return nil, fmt.Errorf("%s is not a valid JSON object: %w", field, err)
	}
	return doc, nil
}

// requireDoc is parseDoc for a field that must be present and non-empty.
func requireDoc(field, raw string) (bson.M, error) {
	doc, err := parseDoc(field, raw)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("missing required input: %s", field)
	}
	return doc, nil
}

// parseDocArray decodes the document field for insertMany: either a JSON array
// of objects, or a single object treated as a one-element array.
func parseDocArray(raw string) ([]any, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("missing required input: document (a JSON array of objects for insertMany)")
	}
	if strings.HasPrefix(s, "[") {
		var arr bson.A
		if err := bson.UnmarshalExtJSON([]byte(s), false, &arr); err != nil {
			return nil, fmt.Errorf("document is not a valid JSON array: %w", err)
		}
		if len(arr) == 0 {
			return nil, fmt.Errorf("document array is empty: nothing to insert")
		}
		return []any(arr), nil
	}
	doc, err := requireDoc("document", s)
	if err != nil {
		return nil, err
	}
	return []any{doc}, nil
}

// coerceValue reads one field-input string into a typed value. A clean JSON
// scalar wins (42 an integer, true a boolean, null null); otherwise the raw
// string is the value, which is what a hand-typed word or id is.
func coerceValue(s string) any {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return s
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return s
	}
	if dec.More() {
		return s
	}
	return normalizeNumbers(v)
}

// normalizeNumbers walks a decoded JSON value and turns json.Number into int64
// (when integral) or float64, so a whole number does not reach the driver as a
// float and get stored as 42.0.
func normalizeNumbers(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		if f, err := t.Float64(); err == nil {
			return f
		}
		return t.String()
	case []any:
		for i := range t {
			t[i] = normalizeNumbers(t[i])
		}
		return t
	case map[string]any:
		for k := range t {
			t[k] = normalizeNumbers(t[k])
		}
		return t
	default:
		return v
	}
}

// writeOutput renders a WriteResult as an action output map, leaving out the
// counts and ids that do not apply to the operation that ran.
func writeOutput(res mongodb.WriteResult) map[string]any {
	out := map[string]any{"operation": res.Operation}
	if res.InsertedCount > 0 {
		out["insertedCount"] = res.InsertedCount
	}
	if len(res.InsertedIDs) > 0 {
		out["insertedIds"] = res.InsertedIDs
		if len(res.InsertedIDs) == 1 {
			out["insertedId"] = res.InsertedIDs[0]
		}
	}
	if strings.HasPrefix(res.Operation, "update") || res.Operation == "replaceOne" {
		out["matchedCount"] = res.MatchedCount
		out["modifiedCount"] = res.ModifiedCount
		out["upsertedCount"] = res.UpsertedCount
		if res.UpsertedID != nil {
			out["upsertedId"] = res.UpsertedID
		}
	}
	if strings.HasPrefix(res.Operation, "delete") {
		out["deletedCount"] = res.DeletedCount
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// preview trims a collection and a JSON fragment to one short line for a
// progress frame.
func preview(collection, doc string) string {
	doc = strings.Join(strings.Fields(doc), " ")
	line := collection
	if doc != "" {
		line = collection + " " + doc
	}
	if len(line) > 120 {
		return line[:117] + "…"
	}
	return line
}
