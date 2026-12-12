package extstore

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const credential = "s3cr3t-source-token-9a8b"

// fakeSource is a repository: its discovery document, its extensions signed by its own key, and the requests it got
type fakeSource struct {
	server  *httptest.Server
	key     *rsa.PrivateKey
	files   map[string][]byte // path -> gzip
	fetches atomic.Int32
	mu      sync.Mutex
	headers []http.Header
	require map[string]string // a header the source requires, or nothing
}

func newSource(t *testing.T, key *rsa.PrivateKey) *fakeSource {
	t.Helper()
	s := &fakeSource{key: key, files: map[string][]byte{}}
	s.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.headers = append(s.headers, r.Header.Clone())
		require := s.require
		s.mu.Unlock()
		for k, v := range require {
			if r.Header.Get(k) != v {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		if r.URL.Path == "/.well-known/duckdb-extension-repo.json" {
			_ = json.NewEncoder(w).Encode(map[string]any{"version": 1,
				"signature_keys": []string{publicOf(t, s.key).Base64()}})
			return
		}
		data, ok := s.files[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		s.fetches.Add(1)
		time.Sleep(50 * time.Millisecond) // long enough for concurrent ensures to meet
		_, _ = w.Write(data)
	}))
	t.Cleanup(s.server.Close)
	return s
}

func (s *fakeSource) add(t *testing.T, path string, data []byte) {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	_, _ = gz.Write(data)
	_ = gz.Close()
	s.files[path] = b.Bytes()
}

// platformSigner signs with a key of the test's: tresor's part
type platformSigner struct{ key *rsa.PrivateKey }

func (p platformSigner) Sign(_ context.Context, digest [32]byte) ([]byte, Key, error) {
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, digest[:])
	if err != nil {
		return nil, Key{}, err
	}
	der, _ := marshalPublic(&p.key.PublicKey)
	k, _ := ParseKey(Key{DER: der}.Base64())
	return sig, k, nil
}

var platformKey = func() *rsa.PrivateKey {
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	return k
}()

type world struct {
	store   *Store
	ensurer *Ensurer
	fetcher *Fetcher
	source  *fakeSource
	events  []FetchEvent
	mu      sync.Mutex
	sources map[string]Source
}

func newWorld(t *testing.T) *world {
	t.Helper()
	src := newSource(t, testKey)
	w := &world{store: &Store{Root: t.TempDir()}, source: src}
	w.sources = map[string]Source{"kista": {Name: "kista", URL: src.server.URL, Keys: KeysDiscovery}}
	w.fetcher = &Fetcher{HTTP: src.server.Client(), Headers: func(_ context.Context, secret string) (map[string]string, error) {
		switch secret {
		case "kista-token":
			return map[string]string{"Authorization": "Bearer " + credential}, nil
		case "kista-key":
			return map[string]string{"X-API-Key": credential}, nil
		}
		return nil, errors.New("the secret \"" + secret + "\" is not granted to role:hugr-orchestrator in tresor")
	}}
	w.ensurer = &Ensurer{Store: w.store,
		OnFetch: func(e FetchEvent) {
			w.mu.Lock()
			w.events = append(w.events, e)
			w.mu.Unlock()
		}}
	return w
}

func (w *world) env() Env {
	return Env{Sources: w.sources, Fetcher: w.fetcher, Signer: platformSigner{key: platformKey}}
}

func (w *world) set(t *testing.T) string {
	t.Helper()
	m, err := w.store.CreateSet("v2.0.1", "", "test")
	if err != nil {
		t.Fatal(err)
	}
	return m.ID
}

var spatial = Request{Name: "spatial", Source: "kista", DuckDB: "v2.0.1", Platform: "linux_amd64", By: "pod-a"}

func TestEnsureFetchesOnceVerifiesAndResigns(t *testing.T) {
	w := newWorld(t)
	w.source.add(t, "/v2.0.1/linux_amd64/spatial.duckdb_extension.gz",
		extension(t, testKey, "linux_amd64", "v2.0.1", "1.4.0", "", 4096))
	set, other := w.set(t), w.set(t)

	var wg sync.WaitGroup
	results := make([]Result, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = w.ensurer.Ensure(context.Background(), w.env(), spatial, set, []string{other})
		}(i)
	}
	wg.Wait()
	if n := w.source.fetches.Load(); n != 1 {
		t.Errorf("concurrent ensures of one key fetched %d times", n)
	}
	for _, r := range results {
		if r.Outcome != Stored && r.Outcome != Present {
			t.Fatalf("ensure: %+v", r)
		}
	}
	for _, s := range []string{set, other} {
		e, err := w.store.Entry(s, "linux_amd64", "spatial")
		if err != nil || e == nil || e.FooterVersion != "1.4.0" || e.SourceKey != publicOf(t, testKey).Fingerprint {
			t.Fatalf("set %s: %+v %v", s, e, err)
		}
		data, err := w.store.File(s, *e)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Verify(data, []Key{publicOf(t, platformKey)}); err != nil {
			t.Errorf("the stored file is not the platform's: %v", err)
		}
		if _, err := Verify(data, []Key{publicOf(t, testKey)}); err == nil {
			t.Error("the stored file still carries the source's signature")
		}
		info, err := os.ReadFile(filepath.Join(w.store.Root, "sets", s, "v2.0.1", "linux_amd64", "repositories",
			"platform", "spatial.duckdb_extension.info"))
		if err != nil {
			t.Fatal(err)
		}
		fields, repoType, _ := ParseInfo(info)
		if fields[102] != RepositoryDir || fields[106] != RepositoryName || fields[103] != "1.4.0" || repoType != 2 ||
			fields[107] != publicOf(t, platformKey).Fingerprint {
			t.Errorf("the .info: %v %d", fields, repoType)
		}
	}
	if again := w.ensurer.Ensure(context.Background(), w.env(), spatial, set, nil); again.Outcome != Present {
		t.Errorf("a second ensure: %+v", again)
	}
	if n := w.source.fetches.Load(); n != 1 {
		t.Errorf("a present entry fetched again: %d", n)
	}
	if len(w.events) != 1 || w.events[0].Outcome != "stored" {
		t.Errorf("one fetch, recorded once: %+v", w.events)
	}
}

func TestEnsureRefusals(t *testing.T) {
	w := newWorld(t)
	w.source.add(t, "/v2.0.1/linux_amd64/spatial.duckdb_extension.gz",
		extension(t, testKey, "linux_amd64", "v2.0.1", "1.4.0", "", 512))
	w.source.add(t, "/v2.0.1/linux_amd64/forged.duckdb_extension.gz",
		extension(t, platformKey, "linux_amd64", "v2.0.1", "1", "", 512)) // signed by a key the source does not list
	w.source.add(t, "/v2.0.1/linux_amd64/wrongdb.duckdb_extension.gz",
		extension(t, testKey, "linux_amd64", "v2.0.0", "1", "", 512))
	set := w.set(t)
	ctx := context.Background()
	if r := w.ensurer.Ensure(ctx, w.env(), Request{Name: "spatial", Source: "elsewhere", DuckDB: "v2.0.1",
		Platform: "linux_amd64"}, set, nil); r.Outcome != Untrusted {
		t.Errorf("an untrusted source: %+v", r)
	}
	forged := spatial
	forged.Name = "forged"
	if r := w.ensurer.Ensure(ctx, w.env(), forged, set, nil); r.Outcome != Failed || !strings.Contains(r.Reason, "signature") {
		t.Errorf("a signature by none of the source's keys: %+v", r)
	}
	wrong := spatial
	wrong.Name = "wrongdb"
	if r := w.ensurer.Ensure(ctx, w.env(), wrong, set, nil); r.Outcome != Failed || !strings.Contains(r.Reason, "duckdb") {
		t.Errorf("a file for another duckdb: %+v", r)
	}
	missing := spatial
	missing.Name = "absent"
	if r := w.ensurer.Ensure(ctx, w.env(), missing, set, nil); r.Outcome != Failed || !strings.Contains(r.Reason, "serves no") {
		t.Errorf("an extension the source does not serve: %+v", r)
	}
	for _, name := range []string{"forged", "wrongdb", "absent"} {
		if e, _ := w.store.Entry(set, "linux_amd64", name); e != nil {
			t.Errorf("a refused %s was stored", name)
		}
	}
	// the set holds spatial from kista; an install from another trusted source is refused with what is there
	if r := w.ensurer.Ensure(ctx, w.env(), spatial, set, nil); r.Outcome != Stored {
		t.Fatal(r)
	}
	w.sources["mirror"] = Source{Name: "mirror", URL: w.source.server.URL, Keys: KeysDiscovery}
	other := spatial
	other.Source = "mirror"
	if r := w.ensurer.Ensure(ctx, w.env(), other, set, nil); r.Outcome != Conflict || !strings.Contains(r.Reason, "from kista") {
		t.Errorf("another source of a name the set holds: %+v", r)
	}
}

// an update of a name the set holds is fetched, verified and signed into staging for the next set; the set in use
// keeps its file
func TestUpdateIsTheNextSets(t *testing.T) {
	w := newWorld(t)
	w.source.add(t, "/v2.0.1/linux_amd64/spatial.duckdb_extension.gz",
		extension(t, testKey, "linux_amd64", "v2.0.1", "1.4.0", "", 512))
	w.source.add(t, "/spatial/1.5.0/v2.0.1/linux_amd64/spatial.duckdb_extension.gz",
		extension(t, testKey, "linux_amd64", "v2.0.1", "1.5.0", "", 512))
	set := w.set(t)
	ctx := context.Background()
	if r := w.ensurer.Ensure(ctx, w.env(), spatial, set, nil); r.Outcome != Stored {
		t.Fatal(r)
	}
	update := spatial
	update.Version, update.Update = "1.5.0", true
	r := w.ensurer.Ensure(ctx, w.env(), update, set, nil)
	if r.Outcome != NextSet || r.Entry.FooterVersion != "1.5.0" {
		t.Fatalf("an update: %+v", r)
	}
	if e, _ := w.store.Entry(set, "linux_amd64", "spatial"); e.FooterVersion != "1.4.0" {
		t.Error("the set in use changed under its nodes")
	}
	pending, err := w.store.PendingUpdates("v2.0.1")
	if err != nil || len(pending) != 1 || pending[0].Entry.Version != "1.5.0" || pending[0].By != "pod-a" {
		t.Fatalf("pending: %+v %v", pending, err)
	}
	// the next set: made from the one in use, the update written in, the old set untouched
	next, err := w.store.CreateSet("v2.0.1", set, "update")
	if err != nil {
		t.Fatal(err)
	}
	data, err := w.store.Staged(pending[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := w.store.Put(next.ID, pending[0].Entry, data); err != nil {
		t.Fatal(err)
	}
	_ = w.store.Done(pending[0])
	if e, _ := w.store.Entry(next.ID, "linux_amd64", "spatial"); e.FooterVersion != "1.5.0" {
		t.Error("the next set lacks the update")
	}
	if e, _ := w.store.Entry(set, "linux_amd64", "spatial"); e.FooterVersion != "1.4.0" {
		t.Error("making the next set changed the old one")
	}
	old, _ := w.store.File(set, Entry{Name: "spatial", Platform: "linux_amd64"})
	if f, _ := ParseFooter(old); f.Version != "1.4.0" {
		t.Error("the old set's file was replaced through a hard link")
	}
	if p, _ := w.store.PendingUpdates("v2.0.1"); len(p) != 0 {
		t.Error("a done update stays pending")
	}
	if err := w.store.RemoveSet(set); err != nil {
		t.Fatal(err)
	}
	if sets, _ := w.store.Sets(); len(sets) != 1 || sets[0].ID != next.ID {
		t.Errorf("sets after the removal: %+v", sets)
	}
}

// a protected source: its tresor secret's headers go to it (discovery included); a secret the operator may not read
// fetches nothing; no credential reaches a reason or an event
func TestSourceCredentials(t *testing.T) {
	w := newWorld(t)
	w.source.add(t, "/v2.0.1/linux_amd64/spatial.duckdb_extension.gz",
		extension(t, testKey, "linux_amd64", "v2.0.1", "1", "", 512))
	set := w.set(t)
	ctx := context.Background()
	for _, tc := range []struct{ secret, header, value string }{
		{"kista-token", "Authorization", "Bearer " + credential},
		{"kista-key", "X-API-Key", credential},
	} {
		w.source.require = map[string]string{tc.header: tc.value}
		w.sources["kista"] = Source{Name: "kista", URL: w.source.server.URL, Keys: KeysDiscovery, Auth: tc.secret}
		fresh := w.set(t)
		if r := w.ensurer.Ensure(ctx, w.env(), spatial, fresh, nil); r.Outcome != Stored {
			t.Fatalf("%s: %+v", tc.secret, r)
		}
	}
	w.source.require = map[string]string{"Authorization": "Bearer " + credential}
	w.sources["kista"] = Source{Name: "kista", URL: w.source.server.URL, Keys: KeysDiscovery, Auth: "not-granted"}
	r := w.ensurer.Ensure(ctx, w.env(), spatial, set, nil)
	if r.Outcome != Unavailable || !strings.Contains(r.Reason, "not granted") {
		t.Errorf("a secret the operator may not use: %+v", r)
	}
	w.sources["kista"] = Source{Name: "kista", URL: w.source.server.URL, Keys: KeysDiscovery}
	if r := w.ensurer.Ensure(ctx, w.env(), spatial, set, nil); r.Outcome != Failed || !strings.Contains(r.Reason, "refused") {
		t.Errorf("a protected source without its credential: %+v", r)
	}
	for _, e := range w.events {
		if strings.Contains(e.Reason, credential) {
			t.Errorf("a credential in an event: %+v", e)
		}
	}
	plain := Source{Name: "plain", URL: "http://example.org", Keys: KeysDiscovery}
	if _, err := w.fetcher.Fetch(ctx, plain, "x", "", "v2.0.1", "linux_amd64"); err == nil {
		t.Error("http is refused")
	}
}

func TestSourcesOf(t *testing.T) {
	got := SourcesOf(nil)
	if len(got) != 0 {
		t.Error("nothing listed, nothing trusted")
	}
}

func marshalPublic(k *rsa.PublicKey) ([]byte, error) { return x509.MarshalPKIXPublicKey(k) }
