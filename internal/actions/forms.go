package actions

import (
	"github.com/Inflowenger/go-plugin-sdk/formkit"
)

// Every form this plugin serves is declared here with the SDK's formkit builder,
// which generates the JSON Schema and the JSON Forms UI schema from one
// statement per field. A malformed form panics at start-up (Build calls
// Validate), where it is a compile-time-shaped mistake rather than a dialog that
// will not open.

const (
	descFilter = `MongoDB query filter as JSON, e.g. {"status": "active", "age": {"$gte": 18}}. Empty matches every document. Pull values from the flow with {{$.path}}: {"orgId": "{{$.trigger.orgId}}"}. Extended JSON is accepted, so {"_id": {"$oid": "652f..."}} matches an ObjectId.`

	descProjection = `Optional fields to return, as JSON, e.g. {"name": 1, "email": 1, "_id": 0}. Empty returns whole documents.`
	descSort       = `Optional sort, as JSON: 1 ascending, -1 descending, e.g. {"createdAt": -1}.`
	descLimit      = `Most documents to return. Capped at 100 — a larger number is treated as 100. Accepts a {{$.path}} token that resolves to a number.`

	descDocument  = `Document as JSON. For insertOne/replaceOne a single object; for insertMany a JSON array of objects. Values may be {{$.path}} tokens: {"name": "{{$.user.name}}"}.`
	descUpdate    = `Update as JSON, using update operators — {"$set": {"status": "shipped"}}, {"$inc": {"count": 1}}. Required for updateOne / updateMany.`
	descWriteFilt = `Which documents to act on, as JSON — the same shape as a Find filter. Required for update, replace and delete. {} matches every document, so a delete with {} empties the collection.`
	descInsertRec = `Optional JSON object for the document, e.g. {"finding_id": 7, "severity": "high"}. When given, it wins over the field inputs above. Values may be {{$.path}} tokens. Include an _id that already exists and the stored document is replaced (upsert).`
)

// ---------------------------------------------------------------- settings --

// settingsForm is stored by the platform as a reusable settings profile and
// shipped with every call as body.settings. The plugin keeps nothing.
//
// The connection is a MongoDB URI, MongoDB Compass style: paste a full
// connection string (the primary, and the only reliable path for replica sets,
// sharded clusters and Atlas), or fill the grouped fields to *build* a
// single-host URI. A pasted URI always wins and is used verbatim — the fields
// below it are then ignored, so cluster/SRV/auth options a builder can't express
// are never second-guessed.
var settingsForm = formkit.New("MongoDB connection").
	Describe("The connection is a MongoDB URI. Paste a full connection string below — recommended, and the only reliable way for replica sets, sharded clusters and Atlas — or fill the fields to build a single-host URI. The plugin keeps nothing; the platform ships the profile with every call as body.settings.").
	SubmitTo("mongodb.meta.ping.check").
	Add(
		formkit.Text("uri", "Connection string (URI)").
			Describe("mongodb://user:pass@host:27017/dbname or mongodb+srv://user:pass@cluster0.abcd.mongodb.net/dbname. Recommended, and required for clusters and Atlas. When given it is used as-is and the fields below are ignored."),
	).
	Group("Or build a URI from fields (single host)",
		formkit.Text("host", "Host").Describe("e.g. localhost or db.internal. Only for a single host — for a cluster paste a URI above."),
		formkit.Integer("port", "Port").Default(27017),
		formkit.Text("database", "Database"),
		formkit.Text("user", "User").Describe("Optional — leave blank for a server with no auth."),
		formkit.Secret("password", "Password"),
		formkit.Enum("sslmode", "SSL / TLS", "disable", "require").
			Describe("require turns on TLS (tls=true); disable leaves it off. Atlas (mongodb+srv) always uses TLS.").
			Default("disable"),
		formkit.Text("authSource", "Auth source").
			Describe("Optional database that holds the user's credentials, e.g. admin. Empty uses the connection's default."),
		formkit.Text("replicaSet", "Replica set").
			Describe("Optional replica-set name, e.g. rs0. Setting it turns on replica-set discovery."),
		formkit.Enum("directConnection", "Direct connection", "auto", "on", "off").
			Default("auto").
			Describe("Connect straight to the host without replica-set discovery. auto turns it on for a single host with no replica-set name — use this for a local or single-node MongoDB whose members advertise an unreachable hostname (e.g. a Docker service name). Set off to force discovery."),
	).
	Add(
		// The button hangs off the last field and its answer appears under it, so
		// a bad connection is reported while it is being entered rather than by
		// every node that later fails. It writes no value — saying what it found
		// is the whole point. It tests whichever connection is configured: the
		// pasted URI, or the URI built from the fields.
		formkit.Text("test", "Test connection").
			Describe("Press ↻ to check the connection against the live server before saving.").
			Lookup("mongodb.meta.ping.check", "Test connection"),
	).
	Build()

// ------------------------------------------------------------------ actions --

var findForm = formkit.New("Find (read)").Add(
	formkit.Text("collection", "Collection").Required().
		Describe("The collection to query, e.g. users."),
	formkit.TextArea("filter", "Filter (JSON)").Default("{}").
		Describe(descFilter).
		Help("Read-only intent: use this to query. Writes belong on the Write or Insert action."),
	formkit.TextArea("projection", "Projection (JSON)").
		Describe(descProjection),
	formkit.TextArea("sort", "Sort (JSON)").
		Describe(descSort),
	formkit.Text("limit", "Max documents").Default("100").
		Describe(descLimit),
).Build()

var writeForm = formkit.New("Write (insert / update / delete)").Add(
	formkit.Text("collection", "Collection").Required().
		Describe("The collection to write to, e.g. orders."),
	formkit.Enum("operation", "Operation",
		"insertOne", "insertMany", "updateOne", "updateMany", "replaceOne", "deleteOne", "deleteMany").
		Required().Default("insertOne").
		Describe("What to do. insert* needs a document; update*/replaceOne need a filter and (update or document); delete* needs a filter."),
	formkit.TextArea("document", "Document (JSON)").
		Describe(descDocument).
		Help("Used by insertOne, insertMany (array) and replaceOne. Example: {\"status\": \"new\", \"total\": 42}."),
	formkit.TextArea("filter", "Filter (JSON)").
		Describe(descWriteFilt).
		Help("Used by update*, replaceOne and delete*. Example: {\"_id\": {\"$oid\": \"652f...\"}}."),
	formkit.TextArea("update", "Update (JSON)").
		Describe(descUpdate).
		Help("Used by updateOne / updateMany. Example: {\"$set\": {\"status\": \"shipped\"}}."),
	formkit.Bool("upsert", "Upsert").
		Describe("For update / replace: when nothing matches the filter, insert a new document instead."),
).Build()

// insertFormDef is kept as the builder (not just its Built form) because the
// fields-load meta rebuilds the dialog from it — SchemaMap / UIMap give it a
// fresh copy to splice the sampled field inputs into. See fieldsEnvelope.
var insertFormDef = formkit.New("Insert / upsert document").
	Describe("Add a document to a collection. Pick the collection, press ↻ to sample its fields as value inputs, and fill the ones you want — or paste a JSON record below. Include an _id that already exists and the stored document is replaced instead of added.").
	Add(
		// One button does both steps: with the box empty it lists the collections
		// to pick from; once a collection is set, pressing it again samples a
		// document and loads its fields as the value inputs below. See metaPick.
		formkit.Text("collection", "Collection").Required().
			Describe("The collection to write to. Press ↻ with the box empty to list collections; pick one, then press ↻ again to sample its fields as value inputs below.").
			Lookup("mongodb.meta.collection.pick", "Collections / fields"),
		formkit.TextArea("record", "JSON record (optional)").
			Describe(descInsertRec),
	)

var insertForm = insertFormDef.Build()

var createCollectionForm = formkit.New("Create collection (if not exists)").Add(
	formkit.Text("collection", "Collection").Required().
		Describe("Name of the collection to create, e.g. findings. If it already exists it is left untouched."),
).Build()
