// Package mongodb turns the settings profile the platform ships with every
// call into a live MongoDB client, and runs read/write operations over it.
//
// The plugin holds no database configuration of its own. A connection travels
// in each request as `body.settings`, the same named profile the runtime folds
// into action bodies — so one running plugin can serve many databases and
// rotating a password needs no redeploy.
package mongodb

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
)

// ErrNoSettings is returned when a call arrives without a connection. It is
// phrased for the person looking at the node, since that is where the fix is.
var ErrNoSettings = errors.New("this node has no MongoDB connection: pick a settings profile in the node drawer (host, database, user, password) or create one from the plugin's set-up form")

// Config is a resolved MongoDB connection. Either a full connection string (URI)
// is given, or the discrete fields are, and the two are merged into one
// `mongodb://` URI the driver understands.
type Config struct {
	URI        string
	Host       string
	Port       string
	Database   string
	User       string
	Password   string
	TLS        string
	AuthSource string
	ReplicaSet string
	// Direct is "auto" (default), "on" or "off". A single-node or local replica
	// set advertises its members by a hostname that is often unreachable from
	// outside (e.g. a Docker service name); connecting straight to the given
	// host with directConnection=true avoids that discovery. "auto" turns it on
	// for a discrete host with no replica-set name — the common local case.
	Direct string
}

// ParseConfig reads a connection out of the settings profile the platform ships
// with every action call as `body.settings`.
//
// The profile is a free-form key/value record: it is filled from the plugin's
// own set-up form when the platform could read it, and hand-typed otherwise. So
// keys are matched leniently — case, spaces, dashes and underscores are ignored,
// and the usual synonyms for each field are accepted.
func ParseConfig(settings map[string]any) (Config, error) {
	if len(settings) == 0 {
		return Config{}, ErrNoSettings
	}

	values := make(map[string]string, len(settings))
	for key, value := range settings {
		if text := toString(value); text != "" {
			values[canonicalKey(key)] = text
		}
	}

	cfg := Config{
		URI:        pick(values, uriKeys),
		Host:       pick(values, hostKeys),
		Port:       pick(values, portKeys),
		Database:   pick(values, databaseKeys),
		User:       pick(values, userKeys),
		Password:   pick(values, passwordKeys),
		TLS:        pick(values, tlsKeys),
		AuthSource: pick(values, authSourceKeys),
		ReplicaSet: pick(values, replicaSetKeys),
		Direct:     pick(values, directKeys),
	}

	if cfg.URI == "" && cfg.Host == "" {
		// Something was configured, but none of it is a MongoDB connection —
		// most likely the wrong profile is selected on the node.
		return Config{}, fmt.Errorf("%w (the selected profile has none of these: %s)", ErrNoSettings, strings.Join(sortedKeys(settings), ", "))
	}
	return cfg, nil
}

// ConnString renders the config as a `mongodb://` URI the driver parses. A URI
// given verbatim wins outright — a user who pasted a full connection string
// means it, and re-deriving one from half-filled fields would only fight them.
func (c Config) ConnString() string {
	if uri := strings.TrimSpace(c.URI); uri != "" {
		return uri
	}

	host := strings.TrimSpace(c.Host)
	if port := strings.TrimSpace(c.Port); port != "" {
		host = host + ":" + port
	}

	u := url.URL{Scheme: "mongodb", Host: host, Path: "/" + strings.TrimSpace(c.Database)}
	if user := strings.TrimSpace(c.User); user != "" {
		if pass := c.Password; pass != "" {
			u.User = url.UserPassword(user, pass)
		} else {
			u.User = url.User(user)
		}
	}

	q := url.Values{}
	if isTruthy(c.TLS) {
		q.Set("tls", "true")
	}
	if src := strings.TrimSpace(c.AuthSource); src != "" {
		q.Set("authSource", src)
	}
	if rs := strings.TrimSpace(c.ReplicaSet); rs != "" {
		q.Set("replicaSet", rs)
	}
	if c.directConnection() {
		q.Set("directConnection", "true")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// directConnection decides whether to pin the driver to the given host instead
// of doing replica-set discovery. "on"/"off" are explicit; "auto" (the default)
// turns it on when no replica-set name is given, so a single-node or local
// replica set — whose advertised member hostname is often unreachable — connects
// straight to the host that was typed rather than chasing an internal name.
func (c Config) directConnection() bool {
	switch strings.ToLower(strings.TrimSpace(c.Direct)) {
	case "on", "true", "yes", "1", "direct":
		return true
	case "off", "false", "no", "0":
		return false
	default: // auto / empty
		return strings.TrimSpace(c.ReplicaSet) == ""
	}
}

// DatabaseName is the database an action reads and writes. A pasted URI wins
// verbatim — the same rule ConnString follows — so its path is authoritative
// when set, and the discrete Database field is used only without a URI (or when
// the URI names no database).
func (c Config) DatabaseName() string {
	if uri := strings.TrimSpace(c.URI); uri != "" {
		if u, err := url.Parse(uri); err == nil {
			if db := strings.Trim(u.Path, "/"); db != "" {
				return db
			}
		}
	}
	return strings.TrimSpace(c.Database)
}

// Field synonyms, in preference order. Each entry is already canonical (lower
// case, letters and digits only) — see canonicalKey.
var (
	uriKeys        = []string{"uri", "connectionstring", "connstring", "connectionurl", "url", "connuri", "dsn"}
	hostKeys       = []string{"host", "hostname", "server", "address", "endpoint"}
	portKeys       = []string{"port"}
	databaseKeys   = []string{"database", "dbname", "db"}
	userKeys       = []string{"user", "username", "role", "login", "account"}
	passwordKeys   = []string{"password", "pass", "pwd", "secret", "apikey", "token"}
	tlsKeys        = []string{"tls", "ssl", "sslmode", "usessl", "usetls"}
	authSourceKeys = []string{"authsource", "authdb", "authenticationdatabase"}
	replicaSetKeys = []string{"replicaset", "rs"}
	directKeys     = []string{"directconnection", "direct", "directconn"}
)

func pick(values map[string]string, keys []string) string {
	for _, key := range keys {
		if value, ok := values[key]; ok {
			return value
		}
	}
	return ""
}

// isTruthy reads a TLS/SSL setting leniently. MongoDB wants `tls=true`, but the
// field is worded like Postgres's sslmode, so the enabling values (require,
// verify-full, …) as well as the plain booleans all switch it on; only an empty
// value or an explicit off switches it off.
func isTruthy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "false", "0", "no", "off", "disable", "disabled", "prefer", "allow":
		return false
	default:
		return true
	}
}

// canonicalKey reduces a settings key to letters and digits, lower case, so
// "Host name", "host_name" and "hostName" are one key.
func canonicalKey(key string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(key) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// toString renders a profile value. The settings editor stores anything that
// parses as JSON (numbers, booleans) as that type, so values are not always
// strings — a port arrives as a float64.
func toString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case fmt.Stringer:
		return strings.TrimSpace(typed.String())
	case float64:
		if typed == float64(int64(typed)) {
			return fmt.Sprintf("%d", int64(typed))
		}
		return fmt.Sprintf("%v", typed)
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", typed))
	}
}

func sortedKeys(settings map[string]any) []string {
	keys := make([]string, 0, len(settings))
	for key := range settings {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// Pool hands out one client per distinct connection, so every job using the
// same settings profile shares a driver client (and its own connection pool)
// instead of dialling afresh. Clients are safe for concurrent use.
type Pool struct {
	mu      sync.Mutex
	clients map[string]*Client
}

// maxPooledClients bounds the cache: a handful of profiles is the norm, and the
// pool is drained rather than grown without limit if that ever changes.
const maxPooledClients = 16

func NewPool() *Pool { return &Pool{clients: map[string]*Client{}} }

// Client resolves the settings profile shipped with a call into a client,
// opening (and caching) a driver client for it on first use.
func (p *Pool) Client(settings map[string]any) (*Client, error) {
	cfg, err := ParseConfig(settings)
	if err != nil {
		return nil, err
	}
	return p.For(cfg)
}

// For returns the client for an already-parsed config.
func (p *Pool) For(cfg Config) (*Client, error) {
	key := cfg.fingerprint()

	p.mu.Lock()
	defer p.mu.Unlock()

	if client, ok := p.clients[key]; ok {
		return client, nil
	}
	client, err := New(cfg)
	if err != nil {
		return nil, err
	}
	if len(p.clients) >= maxPooledClients {
		for k, c := range p.clients {
			c.Close()
			delete(p.clients, k)
		}
	}
	p.clients[key] = client
	return client, nil
}

// fingerprint identifies a connection without keeping the password in a map key.
func (c Config) fingerprint() string {
	sum := sha256.Sum256([]byte(c.ConnString() + "\x00" + c.DatabaseName()))
	return hex.EncodeToString(sum[:])
}
