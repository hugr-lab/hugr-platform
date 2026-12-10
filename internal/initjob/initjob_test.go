package initjob

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testConfig() *Config {
	return &Config{
		Tresor: TresorConfig{URL: "https://tresor.example", TokenFile: "/t", Grants: []string{"group:hugr-nodes", "role:Seeder"},
			NodesPrincipal: "group:hugr-nodes"},
		Catalog: CatalogConfig{Secret: "hugr_policy_catalog", Engine: "postgres", Host: "pg.db.svc", Port: 5432,
			Database: "hugr", Login: "hugr_catalog", SSLMode: "disable",
			Admin: AdminConfig{SecretName: "hugr-init-db-admin", Dir: "/a", Database: "postgres"}},
		Door: DoorConfig{Secret: "hugr_door", Audience: "api://hugr",
			Scopes: []string{"quack:console.example.org:443", "quack:hugr.example.org:9494"},
			Grants: []string{"role:platform_admin"}},
	}
}

// fakeTresor records what the Job asks
type fakeTresor struct {
	exists    bool        // the catalog's secret
	door      *Descriptor // the doors' secret, if there is one
	createErr error
	grantErr  error
	ruleErr   error
	created   map[string]*Secret
	grants    map[string]map[string]string // secret -> id -> principal
	rules     map[string]map[string]string // type -> id -> principal
	calls     []string
}

func (f *fakeTresor) Discover(context.Context) error {
	f.calls = append(f.calls, "discover")
	return nil
}
func (f *fakeTresor) Exists(_ context.Context, _ string) (bool, error) {
	f.calls = append(f.calls, "exists")
	return f.exists, nil
}
func (f *fakeTresor) Describe(_ context.Context, name string) (*Descriptor, error) {
	f.calls = append(f.calls, "describe")
	if name != "hugr_door" {
		return nil, nil
	}
	return f.door, nil
}

// theDoors is the doors' secret as the test configuration names it
func theDoors() *Descriptor {
	return &Descriptor{Name: "hugr_door", Type: "quack", Dynamic: true,
		Scope: []string{"quack:hugr.example.org:9494", "quack:console.example.org:443"}}
}
func (f *fakeTresor) Create(_ context.Context, name string, s Secret) error {
	f.calls = append(f.calls, "create")
	if f.createErr != nil {
		return f.createErr
	}
	if f.created == nil {
		f.created = map[string]*Secret{}
	}
	f.created[name] = &s
	return nil
}
func (f *fakeTresor) Grant(_ context.Context, name, id, principal string) error {
	f.calls = append(f.calls, "grant")
	if f.grantErr != nil {
		return f.grantErr
	}
	if f.grants == nil {
		f.grants = map[string]map[string]string{}
	}
	if f.grants[name] == nil {
		f.grants[name] = map[string]string{}
	}
	f.grants[name][id] = principal
	return nil
}

func (f *fakeTresor) UseRule(_ context.Context, secretType, id, principal string) error {
	f.calls = append(f.calls, "rule")
	if f.ruleErr != nil {
		return f.ruleErr
	}
	if f.rules == nil {
		f.rules = map[string]map[string]string{}
	}
	if f.rules[secretType] == nil {
		f.rules[secretType] = map[string]string{}
	}
	f.rules[secretType][id] = principal
	return nil
}

type fakeDatabase struct {
	err                       error
	login, password, database string
	called                    bool
}

func (f *fakeDatabase) Ensure(_ context.Context, login, password, database string) error {
	f.called, f.login, f.password, f.database = true, login, password, database
	return f.err
}

type fakeAdmin struct{ deleted bool }

func (f *fakeAdmin) Delete(context.Context) error { f.deleted = true; return nil }

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// TestRunFresh: an install with no secret makes the login, writes it once, grants it, and deletes the
// administrator's Secret
func TestRunFresh(t *testing.T) {
	c := testConfig()
	tr, db, admin := &fakeTresor{}, &fakeDatabase{}, &fakeAdmin{}
	if err := Run(context.Background(), c, tr, func() (Database, error) { return db, nil }, admin, quiet()); err != nil {
		t.Fatal(err)
	}
	if !db.called || db.login != "hugr_catalog" || db.database != "hugr" {
		t.Fatalf("the database step: %+v", db)
	}
	raw, err := base64.RawURLEncoding.DecodeString(db.password)
	if err != nil || len(raw) != 32 {
		t.Errorf("the login's password is not 32 random bytes, base64url")
	}
	s := tr.created["hugr_policy_catalog"]
	if s == nil || s.Type != "postgres" || s.Params["password"] != db.password || s.Params["user"] != "hugr_catalog" ||
		s.Params["host"] != "pg.db.svc" || s.Params["port"] != "5432" || s.Params["dbname"] != "hugr" ||
		s.Params["sslmode"] != "disable" || s.Params["sslrootcert"] != nil || len(s.RedactKeys) != 1 ||
		s.RedactKeys[0] != "password" {
		t.Errorf("the secret written: %+v", s)
	}
	if len(tr.grants["hugr_policy_catalog"]) != 2 {
		t.Errorf("the grants: %v", tr.grants)
	}
	for id, p := range tr.grants["hugr_policy_catalog"] {
		if id != grantID(p) || !strings.HasPrefix(id, "hugr-init-") {
			t.Errorf("grant %q for %q is not the Job's id", id, p)
		}
	}
	// the doors' secret (spec 009): a token minted for the reader, for the nodes, sent only to the doors named
	d := tr.created["hugr_door"]
	headers, _ := d.Params["extra_http_headers"].(map[string]any)
	value, _ := headers["value"].(map[string]string)
	if d == nil || d.Type != "quack" || d.Provider != "config" || d.Params["token"] != "mint+exchange://api://hugr" ||
		headers["type"] != "MAP(VARCHAR, VARCHAR)" || len(value) != 1 ||
		value["Authorization"] != "Bearer ${exchange://api://hugr}" ||
		strings.Join(d.Scope, ",") != "quack:console.example.org:443,quack:hugr.example.org:9494" || len(d.Params) != 2 {
		t.Errorf("the doors' secret: %+v", d)
	}
	if g := tr.grants["hugr_door"]; len(g) != 1 || g[grantID("role:platform_admin")] != "role:platform_admin" {
		t.Errorf("the doors' grants: %v", g)
	}
	if !admin.deleted {
		t.Error("the administrator's Secret was kept")
	}
	// spec 017: the nodes use every native user, by the type's rule
	if r := tr.rules["acl_user"]; len(r) != 1 || r[grantID("group:hugr-nodes")] != "group:hugr-nodes" || len(tr.rules) != 1 {
		t.Errorf("the native users' rule: %v", tr.rules)
	}
	if strings.Join(tr.calls, ",") != "discover,exists,create,grant,grant,describe,create,grant,rule" {
		t.Errorf("the order: %v", tr.calls)
	}
	// a verified connection: the node's CA bundle is the secret's root
	c.Catalog.SSLMode, c.Catalog.NodeCAFile = "verify-full", "/etc/hugr/ca/ca.crt"
	if s := catalogSecret(c, "pw"); s.Params["sslmode"] != "verify-full" || s.Params["sslrootcert"] != "/etc/hugr/ca/ca.crt" {
		t.Errorf("a verified catalog's secret: %v", s.Params)
	}
}

// TestRunAgain: a run after the secrets exist touches neither the database nor a secret, and grants again
func TestRunAgain(t *testing.T) {
	tr, admin := &fakeTresor{exists: true, door: theDoors()}, &fakeAdmin{}
	made := false
	err := Run(context.Background(), testConfig(), tr, func() (Database, error) { made = true; return &fakeDatabase{}, nil },
		admin, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if made || len(tr.created) != 0 {
		t.Error("a run after the secrets exist made one again")
	}
	if len(tr.grants["hugr_policy_catalog"]) != 2 || len(tr.grants["hugr_door"]) != 1 || !admin.deleted ||
		len(tr.rules["acl_user"]) != 1 {
		t.Errorf("a run again: grants %v, rules %v, admin deleted %v", tr.grants, tr.rules, admin.deleted)
	}
	// the doors' secret an administrator wrote (or changed) is theirs: a run with the catalog's made writes only that
	tr = &fakeTresor{door: &Descriptor{Name: "hugr_door", Type: "quack", Dynamic: true,
		Scope: []string{"quack:console.example.org:443"}}}
	if err := Run(context.Background(), testConfig(), tr, func() (Database, error) { return &fakeDatabase{}, nil },
		&fakeAdmin{}, quiet()); err != nil {
		t.Fatal(err)
	}
	if tr.created["hugr_door"] != nil || tr.created["hugr_policy_catalog"] == nil || len(tr.grants["hugr_door"]) != 1 {
		t.Errorf("an existing doors' secret: created %v, grants %v", tr.created, tr.grants)
	}
}

// TestRunDoorNotOurs: an existing secret by the doors' name that is not the doors' - another type, a scope beyond the
// doors named, no scope - is granted to nobody, the run fails saying why; the catalog's work and the administrator's
// Secret's deletion are done before it
func TestRunDoorNotOurs(t *testing.T) {
	for name, d := range map[string]*Descriptor{
		"another type":   {Name: "hugr_door", Type: "http", Dynamic: true, Scope: []string{"quack:console.example.org:443"}},
		"a broader door": {Name: "hugr_door", Type: "quack", Dynamic: true, Scope: []string{"quack:console.example.org:4"}},
		"another door":   {Name: "hugr_door", Type: "quack", Dynamic: true, Scope: []string{"quack:elsewhere.example:443"}},
		"no scope":       {Name: "hugr_door", Type: "quack", Dynamic: true},
		"a fixed token":  {Name: "hugr_door", Type: "quack", Scope: []string{"quack:console.example.org:443"}},
	} {
		tr, admin := &fakeTresor{door: d}, &fakeAdmin{}
		err := Run(context.Background(), testConfig(), tr, func() (Database, error) { return &fakeDatabase{}, nil }, admin,
			quiet())
		if err == nil || !strings.Contains(err.Error(), "nothing granted") {
			t.Errorf("%s: %v", name, err)
		}
		if len(tr.grants["hugr_door"]) != 0 || tr.created["hugr_door"] != nil {
			t.Errorf("%s: the secret was granted or written: %v", name, tr.grants)
		}
		if tr.created["hugr_policy_catalog"] == nil || !admin.deleted {
			t.Errorf("%s: the catalog's part was not done first", name)
		}
	}
	// the doors' write failing leaves no administrator's credential behind either
	tr, admin := &fakeTresor{}, &fakeAdmin{}
	tr.grantErr = nil
	failing := &failingDoor{fakeTresor: tr}
	if err := Run(context.Background(), testConfig(), failing, func() (Database, error) { return &fakeDatabase{}, nil },
		admin, quiet()); err == nil || !admin.deleted {
		t.Errorf("a failed doors' write: %v, admin deleted %v", err, admin.deleted)
	}
}

// TestRunDoorTakenUnseen: the doors' write refused as taken (412) though the listing showed none - written meanwhile,
// or an entry the listing hides (a service login): judged before any grant, never granted unseen
func TestRunDoorTakenUnseen(t *testing.T) {
	for name, after := range map[string]*Descriptor{
		"hidden from the listing":   nil,
		"another's, not the doors'": {Name: "hugr_door", Type: "quack", Scope: []string{"quack:console.example.org:443"}},
	} {
		tr := &takenDoor{fakeTresor: &fakeTresor{}, after: after}
		err := Run(context.Background(), testConfig(), tr, func() (Database, error) { return &fakeDatabase{}, nil },
			&fakeAdmin{}, quiet())
		if err == nil || len(tr.grants["hugr_door"]) != 0 {
			t.Errorf("%s: %v, grants %v", name, err, tr.grants)
		}
	}
	// written meanwhile by another run, as ours: granted
	tr := &takenDoor{fakeTresor: &fakeTresor{}, after: theDoors()}
	if err := Run(context.Background(), testConfig(), tr, func() (Database, error) { return &fakeDatabase{}, nil },
		&fakeAdmin{}, quiet()); err != nil || len(tr.grants["hugr_door"]) != 1 {
		t.Errorf("the doors' secret written meanwhile: %v, grants %v", err, tr.grants)
	}
}

// takenDoor answers the doors' write with ErrExists, then describes it as after
type takenDoor struct {
	*fakeTresor
	after   *Descriptor
	refused bool
}

func (f *takenDoor) Create(ctx context.Context, name string, s Secret) error {
	if name == "hugr_door" {
		f.refused = true
		return ErrExists
	}
	return f.fakeTresor.Create(ctx, name, s)
}

func (f *takenDoor) Describe(ctx context.Context, name string) (*Descriptor, error) {
	if name == "hugr_door" && f.refused {
		return f.after, nil
	}
	return f.fakeTresor.Describe(ctx, name)
}

// failingDoor refuses the doors' write only
type failingDoor struct{ *fakeTresor }

func (f *failingDoor) Create(ctx context.Context, name string, s Secret) error {
	if name == "hugr_door" {
		return errors.New("422")
	}
	return f.fakeTresor.Create(ctx, name, s)
}

// TestRunNativeUsers: no nodes' principal, no rule; a refused rule fails the run, after the catalog's and the doors'
// work (a run again writes it)
func TestRunNativeUsers(t *testing.T) {
	c := testConfig()
	c.Tresor.NodesPrincipal = ""
	tr := &fakeTresor{}
	if err := Run(context.Background(), c, tr, func() (Database, error) { return &fakeDatabase{}, nil }, &fakeAdmin{},
		quiet()); err != nil {
		t.Fatal(err)
	}
	if len(tr.rules) != 0 || strings.Contains(strings.Join(tr.calls, ","), "rule") {
		t.Errorf("a rule without the nodes' principal: %v", tr.calls)
	}
	tr = &fakeTresor{ruleErr: errors.New("tresor answered 403 no_verb")}
	err := Run(context.Background(), testConfig(), tr, func() (Database, error) { return &fakeDatabase{}, nil },
		&fakeAdmin{}, quiet())
	if err == nil || !strings.Contains(err.Error(), "403 no_verb") {
		t.Errorf("a refused rule: %v", err)
	}
	if tr.created["hugr_policy_catalog"] == nil || len(tr.grants["hugr_door"]) != 1 {
		t.Errorf("a refused rule: the catalog's and the doors' work not done first: %v", tr.calls)
	}
}

// TestLoadDefaults: the doors' secret is hugr_door unless named
func TestLoadDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw := `tresor: {url: "https://tresor.example", tokenFile: /t, grants: ["group:hugr-nodes"], nodesPrincipal: "group:hugr-nodes"}
catalog: {secret: hugr_policy_catalog, engine: postgres, host: pg.db.svc, database: hugr, login: hugr_catalog,
  admin: {secretName: hugr-init-db-admin, dir: /a}}
door: {audience: "api://hugr", scopes: ["quack:console.example.org:443"], grants: ["role:platform_admin"]}
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.Door.Secret != "hugr_door" || c.Tresor.NodesPrincipal != "group:hugr-nodes" {
		t.Fatalf("the doors' default name: %v %+v", err, c)
	}
}

// TestRunFailures: the administrator's Secret stays while the Job has not done what it was for
func TestRunFailures(t *testing.T) {
	cases := map[string]struct {
		tr *fakeTresor
		db *fakeDatabase
	}{
		"the database refuses":              {&fakeTresor{}, &fakeDatabase{err: errors.New("no")}},
		"the secret appears meanwhile":      {&fakeTresor{createErr: ErrExists}, &fakeDatabase{}},
		"tresor refuses the write":          {&fakeTresor{createErr: errors.New("403")}, &fakeDatabase{}},
		"tresor refuses a grant":            {&fakeTresor{grantErr: errors.New("403")}, &fakeDatabase{}},
		"tresor refuses a grant, run again": {&fakeTresor{exists: true, grantErr: errors.New("403")}, &fakeDatabase{}},
	}
	for name, tc := range cases {
		admin := &fakeAdmin{}
		err := Run(context.Background(), testConfig(), tc.tr, func() (Database, error) { return tc.db, nil }, admin, quiet())
		if err == nil {
			t.Errorf("%s: no error", name)
		}
		if admin.deleted {
			t.Errorf("%s: the administrator's Secret was deleted", name)
		}
		if tc.db.err != nil && len(tc.tr.created) != 0 {
			t.Errorf("%s: a secret was written for a login the database refused", name)
		}
	}
}

func TestGrantID(t *testing.T) {
	if grantID("group:A") == grantID("group:a") {
		t.Error("two principals that read alike share a grant id")
	}
	if id := grantID("group:hugr-nodes"); id != "hugr-init-group-hugr-nodes-"+id[len(id)-8:] || len(id) != 35 {
		t.Errorf("a grant id %q is not readable", id)
	}
	ids := map[string]bool{}
	for range 3 {
		ids[grantID("group:hugr-nodes")] = true
	}
	if len(ids) != 1 {
		t.Error("a grant id changes between runs")
	}
	if long := grantID("role:" + strings.Repeat("x", 300)); len(long) > 200 {
		t.Errorf("a grant id of %d characters", len(long))
	}
}

func TestConfigValidate(t *testing.T) {
	if err := testConfig().Validate(); err != nil {
		t.Fatalf("a complete configuration: %v", err)
	}
	stand := testConfig()
	stand.Door.Scopes, stand.Door.AllowLoopback = []string{"quack:127.0.0.1:8444", "quack:localhost:65535"}, true
	if err := stand.Validate(); err != nil {
		t.Errorf("a demo stand's loopback doors, allowed: %v", err)
	}
	cases := map[string]func(*Config){
		"tresor over http":        func(c *Config) { c.Tresor.URL = "http://tresor" },
		"tresor's userinfo":       func(c *Config) { c.Tresor.URL = "https://u:p@tresor" },
		"no token file":           func(c *Config) { c.Tresor.TokenFile = "" },
		"no grant":                func(c *Config) { c.Tresor.Grants = nil },
		"no door":                 func(c *Config) { c.Door.Scopes = nil },
		"a door in upper case":    func(c *Config) { c.Door.Scopes = []string{"quack:Console.example.org:443"} },
		"a door on port 0":        func(c *Config) { c.Door.Scopes = []string{"quack:c.example:0"} },
		"a door past 65535":       func(c *Config) { c.Door.Scopes = []string{"quack:c.example:70000"} },
		"a loopback door":         func(c *Config) { c.Door.Scopes = []string{"quack:127.0.0.1:8444"} },
		"localhost as a door":     func(c *Config) { c.Door.Scopes = []string{"quack:localhost:8444"} },
		"the nodes at the doors":  func(c *Config) { c.Door.Grants = []string{"group:hugr-nodes"} },
		"a door with a path":      func(c *Config) { c.Door.Scopes = []string{"quack:c.example:443/x"} },
		"a door with no port":     func(c *Config) { c.Door.Scopes = []string{"quack:c.example"} },
		"a door of another type":  func(c *Config) { c.Door.Scopes = []string{"https://c.example:443"} },
		"nobody at the doors":     func(c *Config) { c.Door.Grants = nil },
		"a door grant to a user":  func(c *Config) { c.Door.Grants = []string{"user:x"} },
		"no audience":             func(c *Config) { c.Door.Audience = "" },
		"an audience with braces": func(c *Config) { c.Door.Audience = "x}${claim://sub" },
		"an audience with query":  func(c *Config) { c.Door.Audience = "api://hugr?scope=x" },
		"the door as the catalog": func(c *Config) { c.Door.Secret = c.Catalog.Secret },
		"a grant to a subject":    func(c *Config) { c.Tresor.Grants = []string{"subject:x|y"} },
		"the nodes as a subject":  func(c *Config) { c.Tresor.NodesPrincipal = "subject:x|y" },
		"the nodes as a client":   func(c *Config) { c.Tresor.NodesPrincipal = "client:hugr-node" },
		"the nodes with a space":  func(c *Config) { c.Tresor.NodesPrincipal = "group:hugr nodes" },
		"the nodes' principal at the doors": func(c *Config) {
			c.Tresor.NodesPrincipal, c.Door.Grants = "group:n2", []string{"group:n2"}
		},
		"another engine":          func(c *Config) { c.Catalog.Engine = "mssql" },
		"a host with a space":     func(c *Config) { c.Catalog.Host = "pg db" },
		"a database with a quote": func(c *Config) { c.Catalog.Database = `hugr"x` },
		"an upper-case login":     func(c *Config) { c.Catalog.Login = "Hugr" },
		"an sslmode of prefer":    func(c *Config) { c.Catalog.SSLMode = "prefer" },
		"no admin dir":            func(c *Config) { c.Catalog.Admin.Dir = "" },
		"no secret name":          func(c *Config) { c.Catalog.Secret = "" },
	}
	for name, change := range cases {
		c := testConfig()
		change(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestTresorClient: the protocol as the Job speaks it - discovery without a token, the rest with the projected one,
// the write conditional, a 412 as ErrExists, a refusal's type and detail, no redirect followed
func TestTresorClient(t *testing.T) {
	var seen []string
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		seen = append(seen, r.Method+" "+r.URL.Path+" "+auth+" "+r.Header.Get("If-None-Match"))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/.well-known/duckdb-secrets":
			_, _ = io.WriteString(w, `{"protocol":"duckdb-secrets/1","api":"`+server.URL+`/"}`)
		case auth != "Bearer tok-1":
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"type":"unauthenticated"}`)
		case r.Method == "GET" && r.URL.Path == "/v1/secrets":
			_, _ = io.WriteString(w, `[{"name":"sales"},{"name":"hugr_policy_catalog"}]`)
		case r.Method == "PUT" && r.URL.Path == "/v1/secrets/taken":
			w.WriteHeader(412)
			_, _ = io.WriteString(w, `{"type":"precondition_failed"}`)
		case r.Method == "PUT" && r.URL.Path == "/v1/secrets/new":
			var s Secret
			if json.NewDecoder(r.Body).Decode(&s) != nil || s.Type != "postgres" {
				w.WriteHeader(422)
				return
			}
			w.WriteHeader(201)
			_, _ = io.WriteString(w, `{}`)
		case r.Method == "PUT" && strings.HasPrefix(r.URL.Path, "/v1/secrets/new/grants/"):
			var g map[string]any
			_ = json.NewDecoder(r.Body).Decode(&g)
			if g["principal"] != "group:nodes" {
				w.WriteHeader(422)
				_, _ = io.WriteString(w, `{"type":"invalid_secret","detail":"a principal"}`)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "PUT" && r.URL.Path == "/admin/v1/types/acl_user/grants/r1":
			var g map[string]any
			_ = json.NewDecoder(r.Body).Decode(&g)
			verbs, _ := g["verbs"].([]any)
			if g["principal"] != "group:nodes" || len(verbs) != 1 || verbs[0] != "use" || len(g) != 2 {
				w.WriteHeader(422)
				_, _ = io.WriteString(w, `{"type":"invalid_secret","detail":"a grant gives use, and only use"}`)
				return
			}
			_, _ = io.WriteString(w, `{"type":"acl_user","grants":[]}`)
		case r.URL.Path == "/v1/secrets/moved":
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	_ = os.WriteFile(token, []byte("tok-1\n"), 0o600)
	ca := filepath.Join(dir, "ca.crt")
	_ = os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600)

	tr, err := NewTresor(server.URL, token, ca)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := tr.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(seen[0], "  ") {
		t.Errorf("the discovery carried a token: %q", seen[0])
	}
	if ok, err := tr.Exists(ctx, "hugr_policy_catalog"); err != nil || !ok {
		t.Errorf("exists: %v %v", ok, err)
	}
	if ok, err := tr.Exists(ctx, "other"); err != nil || ok {
		t.Errorf("a missing secret: %v %v", ok, err)
	}
	if err := tr.Create(ctx, "taken", Secret{Type: "postgres"}); !errors.Is(err, ErrExists) {
		t.Errorf("a 412: %v", err)
	}
	if err := tr.Create(ctx, "new", Secret{Type: "postgres"}); err != nil {
		t.Errorf("a create: %v", err)
	}
	if !strings.HasSuffix(seen[len(seen)-1], "Bearer tok-1 *") {
		t.Errorf("the write is not conditional: %q", seen[len(seen)-1])
	}
	if err := tr.Grant(ctx, "new", "g1", "group:nodes"); err != nil {
		t.Errorf("a grant: %v", err)
	}
	err = tr.Grant(ctx, "new", "g1", "group:other")
	if err == nil || !strings.Contains(err.Error(), "422 invalid_secret: a principal") {
		t.Errorf("a refused grant: %v", err)
	}
	// spec 017: the native users' rule, and a service before 0.10.0 (no such route) named as the cause
	if err := tr.UseRule(ctx, "acl_user", "r1", "group:nodes"); err != nil {
		t.Errorf("a use rule: %v", err)
	}
	if !strings.HasSuffix(seen[len(seen)-1], "Bearer tok-1 ") || !strings.HasPrefix(seen[len(seen)-1], "PUT /admin/v1/") {
		t.Errorf("the rule's request: %q", seen[len(seen)-1])
	}
	err = tr.UseRule(ctx, "acl_user", "r1", "group:other")
	if err == nil || !strings.Contains(err.Error(), "422 invalid_secret") || strings.Contains(err.Error(), "0.10.0") {
		t.Errorf("a refused rule: %v", err)
	}
	if err := tr.UseRule(ctx, "acl_user", "r2", "group:nodes"); err == nil ||
		!strings.Contains(err.Error(), "tresor-server before 0.10.0") {
		t.Errorf("an older service's 404: %v", err)
	}
	if err := tr.do(ctx, "GET", tr.api+"/v1/secrets/moved", nil, nil, true, nil); err == nil {
		t.Error("a redirect was followed with the bearer")
	}
	// the token is read at each request: a renewed one is sent from then on
	_ = os.WriteFile(token, []byte("tok-2"), 0o600)
	if _, err := tr.Exists(ctx, "x"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("the renewed token was not read: %v", err)
	}
}
