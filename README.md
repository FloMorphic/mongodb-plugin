# Inflowenger MongoDB plugin

A MongoDB node for the Inflowenger workflow canvas, built on the
`go-plugin-sdk` (`sdkv1`) under the **inflowv1** protocol. It runs as a
long-running Go process and is called by the Fractal runtime over NATS.

The plugin holds **no** database configuration. A connection travels in every
call as a settings profile (`body.settings`), so one running plugin serves many
databases and rotating a password needs no redeploy.

## Actions

| Action | Method | What it does |
| --- | --- | --- |
| **Find (read)** | `mongodb.find` | Query a collection and return the matching documents, with a count. Filter / projection / sort are MongoDB query JSON. Pull values from the flow inline with `{{$.path}}`. Returns **at most 100 documents**. |
| **Write (insert/update/delete)** | `mongodb.write` | Run one of `insertOne`, `insertMany`, `updateOne`, `updateMany`, `replaceOne`, `deleteOne`, `deleteMany` and return the driver's execution counts. |
| **Insert / Upsert document** | `mongodb.document.insert` | Write a document from per-field inputs or a JSON record. Include an `_id` that already exists and the stored document is **replaced** (upsert). |
| **Create Collection (if not exists)** | `mongodb.collection.create` | Creates a collection only when it does not already exist; existing collections are left untouched. |

## Find (read)

A **Collection** and a **Filter**, plus optional **Projection**, **Sort** and
**Max documents**. The filter, projection and sort are ordinary MongoDB query
JSON:

```json
{ "status": "active", "age": { "$gte": 18 } }
```

Leave the filter empty (or `{}`) to match every document. **Max documents** is
capped at **100**: leave it blank for the default of 100, and any larger number
(or a `{{$.path}}` token that resolves to one) is treated as 100.

The result is `{ documents: [...], count: N }`. BSON values are normalised to
clean JSON — an `_id` comes back as a hex string, a date as an RFC 3339 string.

## Write (insert / update / delete)

Pick an **Operation** and fill the fields it needs:

| Operation | Needs | Returns |
| --- | --- | --- |
| `insertOne` | **Document** (one JSON object) | `insertedId` |
| `insertMany` | **Document** (a JSON array of objects) | `insertedIds` |
| `updateOne` / `updateMany` | **Filter** + **Update** (with operators) | `matchedCount`, `modifiedCount`, `upsertedCount` |
| `replaceOne` | **Filter** + **Document** | `matchedCount`, `modifiedCount`, `upsertedCount` |
| `deleteOne` / `deleteMany` | **Filter** | `deletedCount` |

**Update** must use update operators — a plain object is rejected so a partial
update is never mistaken for a whole-document replacement:

```json
{ "$set": { "status": "shipped" }, "$inc": { "attempts": 1 } }
```

Tick **Upsert** on an update or replace to insert a new document when the filter
matches nothing.

A `deleteMany` with an empty filter (`{}`) empties the collection — the filter is
never defaulted for a delete, so this is always deliberate.

## Insert / Upsert document

Write one document, given one of two ways:

- **Per-field inputs.** The **Collection** field has a single ↻ *Collections /
  fields* button: press it with the box empty to list the collections, pick one,
  then press it again to **sample** a document and load its top-level fields as
  value inputs. Fill the ones you want; each accepts a literal or a `{{$.path}}`
  token, and a blank field is omitted. (MongoDB is schemaless, so this is a sample
  of what a document looks like, not a fixed schema.)
- **A JSON record.** Paste a `{ "field": value }` object into **JSON record**; it
  wins over the field inputs when present. Values may be `{{$.path}}` tokens, and
  MongoDB Extended JSON is accepted:
  ```json
  { "finding_id": 7, "severity": "high", "name": "{{$.event.title}}" }
  ```

When the document carries an `_id` that already exists, it is **replaced**
(upsert) rather than added; without an `_id`, the server generates one and it is
a plain insert. The output carries the written document, the operation, and
`upsert: true|false`.

## Create Collection

Just a **Collection** name. `IF NOT EXISTS` semantics are applied for you —
existence is checked first, so re-running a flow is a no-op and the output's
`created` flag says truthfully whether the collection was newly made. Creating a
collection makes it **empty**; writing documents is the Write or Insert action's
job.

## Values, safely

User input is never string-concatenated into a query. Every filter, document and
update is parsed as JSON and handed to the driver as **BSON**, so a value can
never alter the shape of the operation. Each per-field value is read as a JSON
scalar so it keeps its type:

| You type | Stored as |
| --- | --- |
| `42` | integer |
| `42.5` | double |
| `true` | boolean |
| `null` | null |
| `alice`, `user@x.com`, `007` | string (not valid JSON → left as text) |
| `"42"` | string (quoted → forced text) |

### MongoDB Extended JSON

Filters, documents and updates accept **relaxed Extended JSON**, so typed BSON
values a plain JSON object cannot express still work:

```json
{ "_id": { "$oid": "652f1c0f9b1e8a0012345678" }, "due": { "$date": "2026-08-18T00:00:00Z" } }
```

## `{{JSONPATH}}` — pull values from the flow

Any string input — every JSON field and every per-field value — is resolved
against the flow scope before it runs. Write `{{$.path}}` and the runtime
substitutes the value from upstream nodes:

```json
{ "orderId": "{{$.trigger.orderId}}" }
```

A token the scope can't supply is left verbatim rather than silently dropped.
Each distinct path is fetched from the runtime once per call, however many fields
reference it.

## Connection (settings profile)

The connection is a MongoDB **URI**, the way MongoDB Compass works. The set-up
form leads with a connection-string field and treats everything else as a way to
*build* one:

- **Connection string (URI)** — `mongodb://user:pass@host:27017/dbname` or
  `mongodb+srv://user:pass@cluster0.abcd.mongodb.net/dbname`. This is the primary
  input and the **only reliable path for replica sets, sharded clusters and
  Atlas**. When given it is used **verbatim** — the fields below are ignored, so
  SRV, multiple hosts, and auth options a builder can't express are never
  second-guessed. The database is read from the URI path.
- **Host / Port / Database / User / Password / SSL-TLS / Auth source / Replica
  set / Direct connection** — a convenience that composes a **single-host** URI
  when you don't paste one. **SSL / TLS** `require` turns on `tls=true`; `disable`
  leaves it off (Atlas `mongodb+srv` always uses TLS). For anything beyond a
  single host, paste a URI.

Press **Test connection** (↻) to ping the live server before saving. A wrong host
or port fails fast (~3 s) with the server's own message rather than hanging. Keys
are matched leniently (case, spaces, dashes and underscores are ignored, plus the
usual synonyms), so a hand-typed profile still resolves.

### Direct connection (single-node / local replica sets)

A single-node or local replica set advertises its members by a hostname that is
often unreachable from outside — e.g. a Docker service name like
`mongo_cluster_1:27017`. By default the driver *discovers* the topology and then
tries to reach that advertised name, so connecting to `localhost:27018` can fail
with `ReplicaSetNoPrimary … no such host` even though the port is open.

The **Direct connection** field fixes this:

| Value | Effect |
| --- | --- |
| `auto` (default) | Connect straight to the host (`directConnection=true`) when no replica-set name is set — the right choice for a local or single-node server. Setting a **Replica set** name turns discovery back on. |
| `on` | Always connect straight to the host, even with a replica-set name. |
| `off` | Always do replica-set discovery. |

With a full **connection string** the plugin never injects this — add
`?directConnection=true` yourself if you need it. So for a local single-node
replica set the URI form is `mongodb://localhost:27018/dbname?directConnection=true`.

## Running

Provisioning is a prerequisite: the plugin must be defined in a space to get
`PLUGIN_ID`, `INFRA_CRED` (base64) and `INFRA_URL`. Put them in `.env.inflow`
(see `.env.inflow.example`) — **MongoDB credentials never go here**, they are a
settings profile.

```sh
go build ./...
go run .
```

The SDK logs each subscribed subject on startup. Add the node to a flow, bind a
settings profile, and run it.

### Tests

```sh
go test ./...                 # hermetic: forms, parsing, connection-string building

# live-database integration test (needs a reachable MongoDB):
MONGO_TEST_URI="mongodb://localhost:27017/inflow_it" \
  go test ./internal/actions -run TestIntegration -v
```

## Layout

```
main.go                     wiring: intro, settings, actions, block after Start()
internal/mongodb/           connection profile → driver client → Find / write ops / Ping
internal/actions/           the four actions, the {{JSONPATH}} resolver, forms, the collection/field + connection-test metas
```
