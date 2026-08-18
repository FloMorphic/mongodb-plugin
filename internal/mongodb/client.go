package mongodb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// namespaceExists is the server error code for CreateCollection on a collection
// that already exists (48, NamespaceExists) — the Create action treats it as a
// no-op rather than a failure.
const namespaceExists = 48

// Connection timeouts are bounded so a wrong host or an unreachable server fails
// fast — with a clear message — instead of blocking. The driver's default
// server-selection timeout is 30s, which is longer than the platform's
// synchronous request window: an unbounded Ping never replies in time and the
// caller sees a gateway error rather than "cannot reach host". These keep the
// "Test connection" button (and every action's first command) honest and quick.
const (
	serverSelectionTimeout = 3 * time.Second
	connectTimeout         = 3 * time.Second
)

// Client is a ready-to-use driver client for one connection, bound to a single
// database. Find and the write helpers are the two halves of the plugin —
// reading documents, and writing with a count — and every user-supplied filter,
// document or update is decoded from JSON so it is bound as BSON, never spliced
// into a query string.
type Client struct {
	client   *mongo.Client
	db       *mongo.Database
	connInfo string
}

// New opens a driver client for the config. The URI is parsed eagerly so a
// malformed connection string fails here, at set-up, rather than on the first
// query; the driver does not dial until a command is first run, so the Ping in
// the connection test is what proves the connection.
func New(cfg Config) (*Client, error) {
	dbName := cfg.DatabaseName()
	if dbName == "" {
		return nil, fmt.Errorf("no database in the connection: set a Database, or include one in the connection string")
	}

	opts := options.Client().ApplyURI(cfg.ConnString()).
		SetServerSelectionTimeout(serverSelectionTimeout).
		SetConnectTimeout(connectTimeout)
	if err := opts.Validate(); err != nil {
		return nil, fmt.Errorf("invalid connection settings: %w", err)
	}

	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, fmt.Errorf("cannot open connection: %w", err)
	}

	host := "cluster"
	if len(opts.Hosts) > 0 {
		host = opts.Hosts[0]
	}
	return &Client{
		client:   client,
		db:       client.Database(dbName),
		connInfo: fmt.Sprintf("%s/%s", host, dbName),
	}, nil
}

// Close disconnects the client. It is called when a client is evicted from the
// cache.
func (c *Client) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.client.Disconnect(ctx)
}

// ConnInfo is host/database — enough to say which database a node is talking to,
// with no credentials in it.
func (c *Client) ConnInfo() string { return c.connInfo }

// Ping verifies the connection is live, for the "Test connection" button.
func (c *Client) Ping(ctx context.Context) error {
	return c.client.Ping(ctx, readpref.Primary())
}

// FindResult is what a read returns: the documents as JSON-able maps and a
// count.
type FindResult struct {
	Documents []map[string]any `json:"documents"`
	Count     int              `json:"count"`
}

// Find runs a query and reads its documents. `filter`, `projection` and `sort`
// are BSON already decoded from the user's JSON; a nil filter matches every
// document. `limit` caps how many are read; 0 means no cap.
func (c *Client) Find(ctx context.Context, collection string, filter, projection, sort bson.M, limit int) (FindResult, error) {
	if filter == nil {
		filter = bson.M{}
	}
	opts := options.Find()
	if len(projection) > 0 {
		opts.SetProjection(projection)
	}
	if len(sort) > 0 {
		opts.SetSort(sort)
	}
	if limit > 0 {
		opts.SetLimit(int64(limit))
	}

	cur, err := c.db.Collection(collection).Find(ctx, filter, opts)
	if err != nil {
		return FindResult{}, err
	}
	defer cur.Close(ctx)

	out := make([]map[string]any, 0, 16)
	for cur.Next(ctx) {
		var doc bson.M
		if err := cur.Decode(&doc); err != nil {
			return FindResult{}, err
		}
		out = append(out, normalizeDoc(doc))
	}
	if err := cur.Err(); err != nil {
		return FindResult{}, err
	}
	return FindResult{Documents: out, Count: len(out)}, nil
}

// WriteResult is what a write returns: the operation performed and the counts
// the driver reported for it. Fields that do not apply to an operation are left
// zero and omitted from the action output.
type WriteResult struct {
	Operation     string `json:"operation"`
	InsertedCount int64  `json:"insertedCount"`
	MatchedCount  int64  `json:"matchedCount"`
	ModifiedCount int64  `json:"modifiedCount"`
	UpsertedCount int64  `json:"upsertedCount"`
	DeletedCount  int64  `json:"deletedCount"`
	InsertedIDs   []any  `json:"insertedIds,omitempty"`
	UpsertedID    any    `json:"upsertedId,omitempty"`
}

// InsertOne writes one document and reports the generated (or supplied) _id.
func (c *Client) InsertOne(ctx context.Context, collection string, doc bson.M) (WriteResult, error) {
	res, err := c.db.Collection(collection).InsertOne(ctx, doc)
	if err != nil {
		return WriteResult{}, err
	}
	return WriteResult{Operation: "insertOne", InsertedCount: 1, InsertedIDs: []any{normalizeValue(res.InsertedID)}}, nil
}

// InsertMany writes several documents and reports their _ids.
func (c *Client) InsertMany(ctx context.Context, collection string, docs []any) (WriteResult, error) {
	res, err := c.db.Collection(collection).InsertMany(ctx, docs)
	if err != nil {
		return WriteResult{}, err
	}
	ids := make([]any, len(res.InsertedIDs))
	for i, id := range res.InsertedIDs {
		ids[i] = normalizeValue(id)
	}
	return WriteResult{Operation: "insertMany", InsertedCount: int64(len(ids)), InsertedIDs: ids}, nil
}

// Update runs an update, one document or many, optionally upserting. `update`
// must use update operators ({"$set": {...}}); the driver rejects a plain
// replacement document here, which is what ReplaceOne is for.
func (c *Client) Update(ctx context.Context, collection string, filter, update bson.M, many, upsert bool) (WriteResult, error) {
	coll := c.db.Collection(collection)
	var res *mongo.UpdateResult
	var err error
	if many {
		res, err = coll.UpdateMany(ctx, filter, update, options.UpdateMany().SetUpsert(upsert))
	} else {
		res, err = coll.UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(upsert))
	}
	if err != nil {
		return WriteResult{}, err
	}
	op := "updateOne"
	if many {
		op = "updateMany"
	}
	return WriteResult{
		Operation:     op,
		MatchedCount:  res.MatchedCount,
		ModifiedCount: res.ModifiedCount,
		UpsertedCount: res.UpsertedCount,
		UpsertedID:    normalizeValue(res.UpsertedID),
	}, nil
}

// Replace swaps a whole matching document for `doc`, optionally upserting when
// nothing matches. It is the write behind the Insert/Upsert action when an _id
// is supplied.
func (c *Client) Replace(ctx context.Context, collection string, filter, doc bson.M, upsert bool) (WriteResult, error) {
	res, err := c.db.Collection(collection).ReplaceOne(ctx, filter, doc, options.Replace().SetUpsert(upsert))
	if err != nil {
		return WriteResult{}, err
	}
	return WriteResult{
		Operation:     "replaceOne",
		MatchedCount:  res.MatchedCount,
		ModifiedCount: res.ModifiedCount,
		UpsertedCount: res.UpsertedCount,
		UpsertedID:    normalizeValue(res.UpsertedID),
	}, nil
}

// Delete removes documents matching the filter, one or many.
func (c *Client) Delete(ctx context.Context, collection string, filter bson.M, many bool) (WriteResult, error) {
	coll := c.db.Collection(collection)
	var res *mongo.DeleteResult
	var err error
	if many {
		res, err = coll.DeleteMany(ctx, filter)
	} else {
		res, err = coll.DeleteOne(ctx, filter)
	}
	if err != nil {
		return WriteResult{}, err
	}
	op := "deleteOne"
	if many {
		op = "deleteMany"
	}
	return WriteResult{Operation: op, DeletedCount: res.DeletedCount}, nil
}

// ListCollections returns the database's collection names, for the Insert form's
// picker.
func (c *Client) ListCollections(ctx context.Context) ([]string, error) {
	return c.db.ListCollectionNames(ctx, bson.M{})
}

// SampleFields returns the top-level field names of one document in a
// collection, so the Insert form can offer a value field per field. MongoDB is
// schemaless, so this is a sample of what a document looks like, not a schema;
// an empty collection yields no fields.
func (c *Client) SampleFields(ctx context.Context, collection string) ([]string, error) {
	var doc bson.D
	err := c.db.Collection(collection).FindOne(ctx, bson.M{}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	fields := make([]string, 0, len(doc))
	for _, e := range doc {
		fields = append(fields, e.Key)
	}
	return fields, nil
}

// CreateCollection creates a collection, treating "already exists" as success so
// re-running a flow stays a no-op. Existence is checked first so the returned
// flag says truthfully whether the collection was newly created — recent servers
// make `create` idempotent and report no error on an existing collection, so the
// error alone cannot tell the two apart. The code-48 fallback still covers older
// servers and the create-create race.
func (c *Client) CreateCollection(ctx context.Context, collection string) (bool, error) {
	existing, err := c.db.ListCollectionNames(ctx, bson.M{"name": collection})
	if err != nil {
		return false, err
	}
	if len(existing) > 0 {
		return false, nil
	}
	if err := c.db.CreateCollection(ctx, collection); err != nil {
		var serverErr mongo.ServerError
		if errors.As(err, &serverErr) && serverErr.HasErrorCode(namespaceExists) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// NormalizeForOutput turns a document built for a write (which may hold BSON
// types after Extended JSON parsing — an ObjectID _id, a date) into a clean,
// JSON-able map for the action output.
func NormalizeForOutput(doc bson.M) map[string]any { return normalizeDoc(doc) }

// normalizeDoc normalizes every value in a decoded document to something that
// marshals to clean JSON.
func normalizeDoc(doc bson.M) map[string]any {
	out := make(map[string]any, len(doc))
	for k, v := range doc {
		out[k] = normalizeValue(v)
	}
	return out
}

// normalizeValue turns a BSON-decoded value into something that marshals to
// clean JSON. The driver hands back BSON-faithful Go types — a bson.ObjectID for
// _id, a bson.DateTime for a date, a bson.M for a sub-document — and left as-is
// those would serialise as byte arrays or nested wrappers. Scalars pass through.
func normalizeValue(value any) any {
	switch v := value.(type) {
	case nil:
		return nil
	case bson.ObjectID:
		return v.Hex()
	case bson.DateTime:
		return v.Time().UTC().Format(time.RFC3339Nano)
	case time.Time:
		return v.UTC().Format(time.RFC3339Nano)
	case bson.Decimal128:
		return v.String()
	case bson.Binary:
		return base64.StdEncoding.EncodeToString(v.Data)
	case bson.M:
		return normalizeDoc(v)
	case map[string]any:
		return normalizeDoc(v)
	case bson.D:
		m := make(map[string]any, len(v))
		for _, e := range v {
			m[e.Key] = normalizeValue(e.Value)
		}
		return m
	case bson.A:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = normalizeValue(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = normalizeValue(e)
		}
		return out
	default:
		return v
	}
}
