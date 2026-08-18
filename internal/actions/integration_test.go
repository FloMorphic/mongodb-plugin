package actions

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/FloMorphic/mongodb-plugin/internal/mongodb"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// TestIntegration exercises the real database path — insert, find, an update,
// the Insert action's upsert-by-_id, and create-collection idempotence —
// against a live MongoDB. It is skipped unless MONGO_TEST_URI is set, so
// `go test ./...` stays hermetic.
//
//	MONGO_TEST_URI="mongodb://localhost:27017/inflow_it" \
//	  go test ./internal/actions -run TestIntegration -v
func TestIntegration(t *testing.T) {
	uri := os.Getenv("MONGO_TEST_URI")
	if uri == "" {
		t.Skip("set MONGO_TEST_URI to run the live-database integration test")
	}

	client, err := mongodb.New(mongodb.Config{URI: uri})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := client.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}

	const coll = "findings_it"
	// Start clean, however a previous run left off.
	if _, err := client.Delete(ctx, coll, bson.M{}, true); err != nil {
		t.Fatalf("pre-clean: %v", err)
	}
	defer client.Delete(context.Background(), coll, bson.M{}, true)

	// 1. Create the collection, and prove re-running is a no-op.
	if created, err := client.CreateCollection(ctx, coll); err != nil {
		t.Fatalf("create: %v", err)
	} else if !created {
		t.Log("collection already existed before the test")
	}
	if created, err := client.CreateCollection(ctx, coll); err != nil {
		t.Fatalf("create again: %v", err)
	} else if created {
		t.Error("second create should be a no-op, reported created=true")
	}

	// 2. Insert a document with a chosen _id (as the Write action would).
	ins, err := client.InsertOne(ctx, coll, bson.M{
		"_id": 2, "finding_name": "Duplicate Records", "severity": "Medium", "status": "In Progress",
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if ins.InsertedCount != 1 {
		t.Fatalf("insert count = %d, want 1", ins.InsertedCount)
	}

	// 3. Find it back.
	res, err := client.Find(ctx, coll, bson.M{"_id": 2}, nil, nil, 100)
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if res.Count != 1 {
		t.Fatalf("find returned %d docs, want 1", res.Count)
	}
	if got := fmt.Sprint(res.Documents[0]["finding_name"]); got != "Duplicate Records" {
		t.Errorf("finding_name = %q", got)
	}

	// 4. Update it with an update operator.
	up, err := client.Update(ctx, coll, bson.M{"_id": 2}, bson.M{"$set": bson.M{"status": "Resolved"}}, false, false)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if up.MatchedCount != 1 || up.ModifiedCount != 1 {
		t.Fatalf("update matched=%d modified=%d, want 1/1", up.MatchedCount, up.ModifiedCount)
	}

	// 5. The Insert action's upsert-by-_id path: replacing the existing _id must
	//    update in place, not add a second document.
	rep, err := client.Replace(ctx, coll, bson.M{"_id": 2}, bson.M{"_id": 2, "severity": "High", "status": "Closed"}, true)
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if rep.MatchedCount != 1 {
		t.Fatalf("replace matched=%d, want 1 (should have updated, not inserted)", rep.MatchedCount)
	}

	res, err = client.Find(ctx, coll, bson.M{"_id": 2}, nil, nil, 100)
	if err != nil {
		t.Fatalf("re-find: %v", err)
	}
	if res.Count != 1 {
		t.Fatalf("after upsert, _id has %d docs, want 1", res.Count)
	}
	if got := res.Documents[0]["severity"]; got != "High" {
		t.Errorf("severity = %#v, want High", got)
	}
	if _, ok := res.Documents[0]["status"]; !ok || res.Documents[0]["status"] != "Closed" {
		t.Errorf("status = %#v, want Closed", res.Documents[0]["status"])
	}
	// The replaced document dropped finding_name (replace swaps the whole doc).
	if _, ok := res.Documents[0]["finding_name"]; ok {
		t.Errorf("replace should have removed finding_name, got %#v", res.Documents[0]["finding_name"])
	}

	// 6. A delete reports its count.
	del, err := client.Delete(ctx, coll, bson.M{"_id": 2}, false)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if del.DeletedCount != 1 {
		t.Fatalf("delete count = %d, want 1", del.DeletedCount)
	}
}
