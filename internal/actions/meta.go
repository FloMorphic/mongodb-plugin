package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Inflowenger/go-plugin-sdk/formkit"
	"github.com/Inflowenger/go-plugin-sdk/sdkv1"
)

// metaTimeout keeps meta RPCs snappy: they answer a form a user is waiting on,
// so a slow server should fail fast rather than hang the drawer. It is comfortably
// under the platform's synchronous request window, and the driver's own
// server-selection timeout is shorter still, so a bad connection reports back
// well before the caller gives up. See mongodb.serverSelectionTimeout.
const metaTimeout = 8 * time.Second

// Metas are synchronous helper RPCs served outside the job lifecycle: the
// settings form's "Test connection" button, and the Insert form's one lookup —
// a single button that lists a connection's collections and then samples the
// chosen collection's fields as form inputs.
//
// Each is wrapped in safeMeta: the SDK dispatches a meta inline with no panic
// recovery, so a panic would leave the request unanswered and the caller would
// see a gateway timeout rather than an error. safeMeta turns any panic into a
// reported failure so the button always gets a reply.
func (r *Registry) Metas() []sdkv1.Meta {
	return []sdkv1.Meta{
		{Method: "mongodb.meta.ping.check", RequestHandler: safeMeta(r.metaPingCheck)},
		{Method: "mongodb.meta.collection.pick", RequestHandler: safeMeta(r.metaPick)},
	}
}

// safeMeta guarantees a meta handler always returns something to marshal, even
// if it panics — the SDK's dispatch has no recovery of its own, and a handler
// that neither returns nor responds turns into a silent gateway timeout.
func safeMeta(fn func(sdkv1.Request) any) func(sdkv1.Request) any {
	return func(req sdkv1.Request) (out any) {
		defer func() {
			if r := recover(); r != nil {
				out = formkit.Failure("connection check failed: %v", r).Patch(nil)
			}
		}()
		return fn(req)
	}
}

// metaPick backs the Insert form's single "Collections / fields" button, so the
// form needs no throwaway field just to anchor a second button. It reads what
// the Collection box holds (posted as `value`) and branches:
//
//   - empty box → list the connection's collections, rebuilding Collection as a
//     drop-down;
//   - a collection set → sample a document and re-render the form with a value
//     input per field (see fieldsEnvelope).
//
// A name that matches an empty (or missing) collection falls through to the
// list, so a typo just shows the choices. Either branch is a whole-form answer,
// not a patch, because the options and the field inputs did not exist when the
// plugin was compiled.
func (r *Registry) metaPick(req sdkv1.Request) any {
	call := decodeMeta[map[string]any](req.Data)
	conn, _ := call["settings"].(map[string]any)
	client, err := r.pool.Client(conn)
	if err != nil {
		return formkit.Failure("%s", err).Patch(nil)
	}

	ctx, cancel := context.WithTimeout(context.Background(), metaTimeout)
	defer cancel()

	collection := strings.TrimSpace(metaString(call, "value"))
	if collection == "" {
		collection = strings.TrimSpace(metaString(call, "collection"))
	}

	// A collection already chosen: sample its fields and re-render with a value
	// input for each. An empty or unknown collection falls through to the list.
	if collection != "" {
		fields, err := client.SampleFields(ctx, collection)
		if err != nil {
			return formkit.Failure("cannot sample %s: %s", collection, err).About("collection").Patch(nil)
		}
		if len(fields) > 0 {
			return fieldsEnvelope(fields, formkit.FormData(call))
		}
	}

	names, err := client.ListCollections(ctx)
	if err != nil {
		return formkit.Failure("cannot list collections: %s", err).Patch(nil)
	}
	options := make([]formkit.Option, 0, len(names))
	for _, name := range names {
		options = append(options, formkit.Option{Value: name, Label: name})
	}
	if len(options) == 0 {
		return formkit.Warning("no collections on %s yet — type a name to create one on first write", client.ConnInfo()).About("collection").Patch(nil)
	}

	heading := formkit.Success("%d collections on %s — pick one, then press ↻ again to sample its fields", len(options), client.ConnInfo())
	if collection != "" {
		heading = formkit.Warning("no sample fields for %q on %s — pick a collection below, then press ↻ again", collection, client.ConnInfo())
	}
	return formkit.Choose(insertForm, "collection", options, formkit.FormData(call), heading)
}

// fieldsEnvelope rebuilds the Insert dialog with a value input per sampled
// field. It starts from the form's own schema and layout (a fresh copy from the
// builder), adds a `values` object whose properties are the fields, and drops a
// control for each into a "Field values" group placed just above the JSON-record
// field. The returned map carries only envelope keys, which is what tells the
// host to re-render the dialog rather than patch a single field.
func fieldsEnvelope(fields []string, data map[string]any) map[string]any {
	schema := insertFormDef.SchemaMap()
	ui := insertFormDef.UIMap()

	valueProps := make(map[string]any, len(fields))
	controls := make([]any, 0, len(fields))
	seen := make(map[string]bool, len(fields))
	for _, field := range fields {
		if field == "" || seen[field] {
			continue
		}
		seen[field] = true
		valueProps[field] = map[string]any{
			"type":        "string",
			"title":       field,
			"description": "a literal or a {{$.path}} token; blank to omit",
		}
		controls = append(controls, map[string]any{
			"type":  "Control",
			"scope": "#/properties/values/properties/" + field,
		})
	}

	if props, ok := schema["properties"].(map[string]any); ok {
		props["values"] = map[string]any{
			"type":       "object",
			"title":      "Field values",
			"properties": valueProps,
		}
	}

	group := map[string]any{"type": "Group", "label": "Field values", "elements": controls}
	if elements, ok := ui["elements"].([]any); ok {
		ui["elements"] = insertBefore(elements, "#/properties/record", group)
	}

	return map[string]any{
		"schema":         schema,
		"uischema":       ui,
		"data":           data,
		formkit.NotifKey: formkit.Success("Sampled %d fields — fill the ones you want", len(controls)).About("collection"),
	}
}

// insertBefore splices an element into a UI Schema's element list just ahead of
// the control at the given scope, appending it if that control is not found.
func insertBefore(elements []any, scope string, element any) []any {
	out := make([]any, 0, len(elements)+1)
	inserted := false
	for _, el := range elements {
		if !inserted {
			if m, ok := el.(map[string]any); ok {
				if s, _ := m["scope"].(string); s == scope {
					out = append(out, element)
					inserted = true
				}
			}
		}
		out = append(out, el)
	}
	if !inserted {
		out = append(out, element)
	}
	return out
}

// metaString reads a string field from a meta call's flat body, or "" if it is
// absent or not a string.
func metaString(call map[string]any, key string) string {
	if v, ok := call[key].(string); ok {
		return v
	}
	return ""
}

// metaPingCheck backs the settings form's "Test connection" button and its
// submit validation. It opens the connection being edited and pings it, so a
// wrong host or password is reported in the dialog instead of failing every
// node later.
//
// The values arrive one of two ways: on an action's drawer the bound profile is
// under "settings"; the plugin set-up dialog has no bound profile and sends the
// values being edited at the top level, alongside the keys the host adds.
func (r *Registry) metaPingCheck(req sdkv1.Request) any {
	body := decodeMeta[map[string]any](req.Data)

	conn, _ := body["settings"].(map[string]any)
	if len(conn) == 0 {
		conn = body
		for _, hostKey := range []string{"settings", "value", "targetField", "form"} {
			delete(conn, hostKey)
		}
	}

	client, err := r.pool.Client(conn)
	if err != nil {
		return formkit.Failure("%s", err).Patch(nil)
	}

	ctx, cancel := context.WithTimeout(context.Background(), metaTimeout)
	defer cancel()

	if err := client.Ping(ctx); err != nil {
		return formkit.Failure("cannot reach %s: %s", client.ConnInfo(), err).Patch(nil)
	}
	// A patch with nothing but a message: the test writes no value into the
	// profile, and saying what it found is the whole point of the button.
	return formkit.Success("Connected to %s.", client.ConnInfo()).Patch(nil)
}

// Settings declares what a MongoDB settings profile must contain. The platform
// renders this form when the plugin is set up, stores the answers as a named,
// reusable profile, and ships the values back with every call as body.settings.
//
// The submit handler is a validator, not a store: it checks the values against
// the live server so a wrong connection is reported in the dialog.
func (r *Registry) Settings() *sdkv1.Settings {
	return &sdkv1.Settings{
		FormBuilder: settingsForm,
		SubmitHandler: func(req sdkv1.Request) (resp sdkv1.Response) {
			// The SDK marshals whatever this returns; a panic here would leave the
			// save unanswered, so recover into a plain error response.
			defer func() {
				if rec := recover(); rec != nil {
					resp = sdkv1.Response{Error: fmt.Sprintf("connection test failed: %v", rec)}
				}
			}()

			submitted := decodeMeta[map[string]any](req.Data)
			if nested, ok := submitted["settings"].(map[string]any); ok {
				submitted = nested
			}

			client, err := r.pool.Client(submitted)
			if err != nil {
				return sdkv1.Response{Error: err.Error()}
			}

			ctx, cancel := context.WithTimeout(context.Background(), metaTimeout)
			defer cancel()

			if err := client.Ping(ctx); err != nil {
				return sdkv1.Response{Error: "connection test failed: " + err.Error()}
			}
			return sdkv1.Response{Data: map[string]any{"ok": true, "connectedTo": client.ConnInfo()}}
		},
	}
}

// SettingsForm exposes the same form for PluginIntro.Settings — the document the
// platform's plugin set-up dialog reads to build the profile editor.
func (r *Registry) SettingsForm() *sdkv1.FormBuilder {
	settings := r.Settings().FormBuilder
	return &settings
}

// decodeMeta reads a meta RPC's arguments. Meta calls come from the form
// renderer rather than the job pipeline, so the payload may or may not be
// wrapped in the {_registry, body} envelope — try both, and treat anything
// unreadable as "no arguments" rather than an error.
func decodeMeta[T any](data []byte) T {
	var out T
	if len(bytes.TrimSpace(data)) == 0 {
		return out
	}

	var envelope struct {
		Body json.RawMessage `json:"body"`
	}
	if json.Unmarshal(data, &envelope) == nil && len(envelope.Body) > 0 {
		if json.Unmarshal(envelope.Body, &out) == nil {
			return out
		}
	}

	_ = json.Unmarshal(data, &out)
	return out
}
