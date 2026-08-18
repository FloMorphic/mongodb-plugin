package mongodb

import "testing"

func TestConnStringFromFields(t *testing.T) {
	cfg, err := ParseConfig(map[string]any{
		"host":       "db.internal",
		"port":       float64(27018), // the settings editor stores numbers as float64
		"database":   "app",
		"user":       "svc",
		"password":   "p@ss word",
		"sslmode":    "require",
		"authSource": "admin",
		"replicaSet": "rs0",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.ConnString()
	// The password's space and @ must be percent-encoded, not left to split the
	// URI. Query params carry tls/authSource/replicaSet.
	want := "mongodb://svc:p%40ss%20word@db.internal:27018/app?authSource=admin&replicaSet=rs0&tls=true"
	if got != want {
		t.Errorf("ConnString:\n got %q\nwant %q", got, want)
	}
	if cfg.DatabaseName() != "app" {
		t.Errorf("DatabaseName = %q, want app", cfg.DatabaseName())
	}
}

func TestConnStringURIWins(t *testing.T) {
	cfg, err := ParseConfig(map[string]any{
		"uri":  "mongodb+srv://u:p@cluster0.abcd.mongodb.net/shop?retryWrites=true",
		"host": "ignored",
		"db":   "ignored",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ConnString(); got != "mongodb+srv://u:p@cluster0.abcd.mongodb.net/shop?retryWrites=true" {
		t.Errorf("a pasted URI should win verbatim, got %q", got)
	}
	// The database is read from the URI path when no discrete field is set.
	if got := cfg.DatabaseName(); got != "shop" {
		t.Errorf("DatabaseName from URI = %q, want shop", got)
	}
}

func TestParseConfigLenientKeys(t *testing.T) {
	// Case, spaces, dashes and underscores are ignored, and synonyms are accepted.
	cfg, err := ParseConfig(map[string]any{
		"Host Name": "h",
		"DB":        "d",
		"Username":  "u",
		"Pwd":       "s",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "h" || cfg.Database != "d" || cfg.User != "u" || cfg.Password != "s" {
		t.Errorf("lenient keys not matched: %+v", cfg)
	}
}

func TestParseConfigErrors(t *testing.T) {
	if _, err := ParseConfig(nil); err == nil {
		t.Error("no settings should error")
	}
	if _, err := ParseConfig(map[string]any{"foo": "bar"}); err == nil {
		t.Error("a profile with no connection fields should error")
	}
}

func TestDirectConnection(t *testing.T) {
	// auto (default) with no replica set → direct, so a single-node/local server
	// whose members advertise an unreachable hostname still connects.
	cfg, _ := ParseConfig(map[string]any{"host": "localhost", "port": float64(27018), "database": "app"})
	if got := cfg.ConnString(); got != "mongodb://localhost:27018/app?directConnection=true" {
		t.Errorf("auto/no-rs: %q, want directConnection=true", got)
	}

	// auto with a replica-set name → discovery, no directConnection.
	cfg, _ = ParseConfig(map[string]any{"host": "h", "database": "app", "replicaSet": "rs0"})
	if got := cfg.ConnString(); got != "mongodb://h/app?replicaSet=rs0" {
		t.Errorf("auto/rs: %q, want replicaSet, no directConnection", got)
	}

	// off forces discovery even without a replica-set name.
	cfg, _ = ParseConfig(map[string]any{"host": "h", "database": "app", "directConnection": "off"})
	if got := cfg.ConnString(); got != "mongodb://h/app" {
		t.Errorf("off: %q, want no directConnection", got)
	}

	// on forces it even with a replica-set name.
	cfg, _ = ParseConfig(map[string]any{"host": "h", "database": "app", "replicaSet": "rs0", "directConnection": "on"})
	if got := cfg.ConnString(); got != "mongodb://h/app?directConnection=true&replicaSet=rs0" {
		t.Errorf("on/rs: %q, want directConnection=true", got)
	}

	// A pasted URI is never touched.
	cfg, _ = ParseConfig(map[string]any{"uri": "mongodb://localhost:27018/app"})
	if got := cfg.ConnString(); got != "mongodb://localhost:27018/app" {
		t.Errorf("uri should be verbatim: %q", got)
	}
}

func TestIsTruthy(t *testing.T) {
	on := []string{"true", "require", "verify-full", "1", "yes", "on", "TLS"}
	off := []string{"", "false", "0", "no", "off", "disable", "prefer"}
	for _, v := range on {
		if !isTruthy(v) {
			t.Errorf("isTruthy(%q) = false, want true", v)
		}
	}
	for _, v := range off {
		if isTruthy(v) {
			t.Errorf("isTruthy(%q) = true, want false", v)
		}
	}
}
