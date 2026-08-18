package actions

import (
	"encoding/json"
	"testing"

	"github.com/FloMorphic/mongodb-plugin/internal/mongodb"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// TestFormsBuild fails if any package-level form is malformed: formkit.Build
// panics on an invalid form, and merely loading this test package evaluates
// every form var, so a broken form cannot reach a user as a dialog that will
// not open.
func TestFormsBuild(t *testing.T) {
	r := New()
	if got := len(r.All()); got != 4 {
		t.Fatalf("want 4 actions, got %d", got)
	}
	for _, a := range r.All() {
		if a.Method == "" || a.RequestHandler == nil {
			t.Fatalf("action %q is incomplete", a.Title)
		}
		if a.Form.Jsonschema == "" {
			t.Fatalf("action %q has no schema", a.Method)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(a.Form.Jsonschema), &doc); err != nil {
			t.Fatalf("action %q schema does not parse: %v", a.Method, err)
		}
	}
	if r.SettingsForm().Jsonschema == "" {
		t.Fatal("settings form has no schema")
	}
	if got := len(r.Metas()); got != 2 {
		t.Fatalf("want 2 metas, got %d", got)
	}
}

func TestCoerceValue(t *testing.T) {
	cases := []struct {
		in   string
		want any
	}{
		{"42", int64(42)},
		{"42.5", 42.5},
		{"true", true},
		{"null", nil},
		{"alice", "alice"},
		{"007", "007"}, // invalid JSON (leading zero) → stays a string
		{`"42"`, "42"}, // quoted → forced string
		{"", ""},       // empty stays empty string
		{"1 2", "1 2"}, // trailing token → string
		{"user@x.com", "user@x.com"},
	}
	for _, c := range cases {
		if got := coerceValue(c.in); got != c.want {
			t.Errorf("coerceValue(%q) = %#v, want %#v", c.in, got, c.want)
		}
	}
}

func TestResolveLimit(t *testing.T) {
	cases := []struct {
		in      string
		want    int
		wantErr bool
	}{
		{"", 100, false},     // empty → default/ceiling
		{"25", 25, false},    // within range
		{"100", 100, false},  // the ceiling itself
		{"5000", 100, false}, // clamped down to the ceiling
		{"0", 100, false},    // non-positive → ceiling, never unlimited
		{"-3", 100, false},   // negative → ceiling
		{"  10 ", 10, false}, // surrounding space tolerated
		{"{{$.n}}", 0, true}, // unresolved token is an error, not silently 0
		{"lots", 0, true},    // non-numeric is an error
	}
	for _, c := range cases {
		got, err := resolveLimit(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("resolveLimit(%q) = %d, want error", c.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("resolveLimit(%q) errored: %v", c.in, err)
		} else if got != c.want {
			t.Errorf("resolveLimit(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestNormalizeOp(t *testing.T) {
	cases := map[string]string{
		"insertOne":   "insertOne",
		"insert_one":  "insertOne",
		"INSERTMANY":  "insertMany",
		"update-many": "updateMany",
		"replaceOne":  "replaceOne",
		"deleteOne":   "deleteOne",
		"delete many": "deleteMany",
		"find":        "", // not a write op
		"":            "",
		"drop":        "",
	}
	for in, want := range cases {
		if got := normalizeOp(in); got != want {
			t.Errorf("normalizeOp(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseDoc(t *testing.T) {
	// Empty is a nil document (no filter).
	if doc, err := parseDoc("filter", "  "); err != nil || doc != nil {
		t.Errorf("empty filter = %v, %v; want nil, nil", doc, err)
	}
	// Plain JSON parses.
	doc, err := parseDoc("filter", `{"status": "active", "age": {"$gte": 18}}`)
	if err != nil {
		t.Fatal(err)
	}
	if doc["status"] != "active" {
		t.Errorf("status = %#v", doc["status"])
	}
	// Extended JSON resolves an $oid to a real ObjectID.
	doc, err = parseDoc("filter", `{"_id": {"$oid": "652f1c0f9b1e8a0012345678"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["_id"].(bson.ObjectID); !ok {
		t.Errorf("_id = %T, want bson.ObjectID", doc["_id"])
	}
	// Malformed JSON is an error naming the field.
	if _, err := parseDoc("filter", `{bad`); err == nil {
		t.Error("malformed JSON should error")
	}
}

func TestHasUpdateOperator(t *testing.T) {
	if !hasUpdateOperator(bson.M{"$set": bson.M{"a": 1}}) {
		t.Error("$set should be recognised as an update operator")
	}
	if hasUpdateOperator(bson.M{"a": 1}) {
		t.Error("a plain replacement document has no update operator")
	}
}

func TestParseDocArray(t *testing.T) {
	// A single object becomes a one-element slice.
	arr, err := parseDocArray(`{"a": 1}`)
	if err != nil || len(arr) != 1 {
		t.Fatalf("single object → %v, %v; want one element", arr, err)
	}
	// A JSON array keeps its elements.
	arr, err = parseDocArray(`[{"a": 1}, {"b": 2}]`)
	if err != nil || len(arr) != 2 {
		t.Fatalf("array → %v, %v; want two elements", arr, err)
	}
	// An empty array is an error — nothing to insert.
	if _, err := parseDocArray(`[]`); err == nil {
		t.Error("empty array should error")
	}
	// An empty field is an error.
	if _, err := parseDocArray("  "); err == nil {
		t.Error("empty document should error")
	}
}

func TestWriteOutput(t *testing.T) {
	// An update carries the update counts, not insert/delete ones.
	out := writeOutput(mongodb.WriteResult{Operation: "updateMany", MatchedCount: 3, ModifiedCount: 2, UpsertedCount: 1})
	if out["matchedCount"] != int64(3) || out["modifiedCount"] != int64(2) || out["upsertedCount"] != int64(1) {
		t.Errorf("update output missing counts: %#v", out)
	}
	if _, ok := out["deletedCount"]; ok {
		t.Errorf("update output should not carry deletedCount: %#v", out)
	}
	// A delete carries only the deleted count.
	out = writeOutput(mongodb.WriteResult{Operation: "deleteOne", DeletedCount: 5})
	if out["deletedCount"] != int64(5) {
		t.Errorf("delete output = %#v", out)
	}
	if _, ok := out["matchedCount"]; ok {
		t.Errorf("delete output should not carry matchedCount: %#v", out)
	}
}
