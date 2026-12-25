package storeop

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/build"
	"github.com/hugr-lab/hugr-platform/internal/extstore"
	"github.com/hugr-lab/hugr-platform/internal/tresor"
)

func newKey() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}

var sourceKey, signingKey1, signingKey2 = newKey(), newKey(), newKey()

func der(k *rsa.PrivateKey) []byte {
	d, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	return d
}

// ext is a synthetic extension for duckdb v2.0.1 on linux_amd64, signed by k
func ext(t *testing.T, k *rsa.PrivateKey, version string) []byte {
	t.Helper()
	body := make([]byte, 2048)
	_, _ = rand.Read(body)
	fields := [8]string{"4", "linux_amd64", "v2.0.1", version}
	meta := make([]byte, 256)
	for i := 0; i < 8; i++ {
		copy(meta[(7-i)*32:], fields[i])
	}
	data := append(append(body, meta...), make([]byte, 256)...)
	digest := extstore.Digest(data)
	sig, _ := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, digest[:])
	out, _ := extstore.Resign(data, sig)
	return out
}

func gz(b []byte) []byte {
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	_, _ = w.Write(b)
	_ = w.Close()
	return out.Bytes()
}

// fakeTresor holds the signing secrets (each one key) and the sources' secrets
type fakeTresor struct {
	mu      sync.Mutex
	signing map[string]*rsa.PrivateKey // secret -> its key
	granted map[string]bool            // http secrets the operator's role may use
	signs   int
}

func (f *fakeTresor) handler(t *testing.T, base func() string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		problem := func(status int, kind string) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"type": kind})
		}
		if r.URL.Path == "/.well-known/duckdb-secrets" {
			_ = json.NewEncoder(w).Encode(map[string]string{"protocol": "duckdb-secrets/1", "api": base()})
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/v1/secrets/")
		if mint, ok := strings.CutSuffix(name, "/mint"); ok {
			key := f.signing[mint]
			var req struct {
				Input   string            `json:"input"`
				Context map[string]string `json:"context"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			digest, _ := base64.StdEncoding.DecodeString(req.Input)
			if key == nil || req.Context["key"] != extstore.Fingerprint(der(key)) || len(digest) != 32 {
				problem(422, "invalid_input")
				return
			}
			sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest)
			f.signs++
			_ = json.NewEncoder(w).Encode(map[string]any{"value": base64.StdEncoding.EncodeToString(sig)})
			return
		}
		if key, ok := f.signing[name]; ok {
			_ = json.NewEncoder(w).Encode(map[string]any{"name": name, "type": "hugr_extension_signing",
				"params": map[string]any{"algorithm": "rsa-2048-pkcs1v15-sha256", "sign": "mint+sign://generate",
					"public_keys": map[string]any{"type": "VARCHAR[]", "value": []string{base64.StdEncoding.EncodeToString(der(key))}}},
				"expires_at": time.Now().Add(time.Minute).Format(time.RFC3339)})
			return
		}
		if granted, ok := f.granted[name]; ok {
			if !granted {
				problem(403, "no_verb")
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"name": name, "type": "http",
				"params": map[string]any{"bearer_token": "src-token"}})
			return
		}
		problem(404, "not_found")
	})
}

type rig struct {
	t       *testing.T
	client  client.Client
	rec     *Reconciler
	svc     *Service
	tresor  *fakeTresor
	files   map[string][]byte
	events  []audit.Event
	now     time.Time
	srvMu   sync.Mutex
	fetches int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, files: map[string][]byte{}, now: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC),
		tresor: &fakeTresor{signing: map[string]*rsa.PrivateKey{"hugr-extension-signing": signingKey1},
			granted: map[string]bool{"kista-token": true, "kista-ungranted": false}}}
	// one https server stands for tresor and the sources
	var srv *httptest.Server
	tresorHandler := r.tresor.handler(t, func() string { return srv.URL + "/tresor" })
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if rest, ok := strings.CutPrefix(req.URL.Path, "/tresor"); ok {
			req.URL.Path = rest
			tresorHandler.ServeHTTP(w, req)
			return
		}
		if req.URL.Path == "/repo/.well-known/duckdb-extension-repo.json" {
			_ = json.NewEncoder(w).Encode(map[string]any{"signature_keys": []string{base64.StdEncoding.EncodeToString(der(sourceKey))}})
			return
		}
		r.srvMu.Lock()
		data, ok := r.files[req.URL.Path]
		if ok {
			r.fetches++
		}
		r.srvMu.Unlock()
		if !ok {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write(gz(data))
	}))
	t.Cleanup(srv.Close)
	r.serve("/repo/v2.0.1/linux_amd64/httpfs.duckdb_extension.gz", ext(t, sourceKey, "1.0"))
	r.serve("/repo/hugr_node/0.5.0/v2.0.1/linux_amd64/hugr_node.duckdb_extension.gz", ext(t, sourceKey, "0.5.0"))
	r.serve("/repo/hugr_node/0.6.0/v2.0.1/linux_amd64/hugr_node.duckdb_extension.gz", ext(t, sourceKey, "0.6.0"))
	r.serve("/repo/spatial/1.5/v2.0.1/linux_amd64/spatial.duckdb_extension.gz", ext(t, sourceKey, "1.5"))

	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	repo := srv.URL + "/repo"
	platform := &v1alpha1.HugrPlatform{ObjectMeta: metav1.ObjectMeta{Name: "hugr", Namespace: "hugr", UID: "p1"},
		Spec: v1alpha1.HugrPlatformSpec{
			Node: v1alpha1.NodeSpec{Image: "img", DuckDBVersion: "v2.0.1",
				Extension: v1alpha1.ExtensionRef{Source: "kista", Version: "0.5.0"}},
			Tresor: v1alpha1.TresorSpec{Host: strings.TrimPrefix(srv.URL, "https://") + "/tresor"},
			Extensions: v1alpha1.ExtensionsSpec{Storage: v1alpha1.ExtensionStorageSpec{Claim: "hugr-extensions"},
				Platforms: []string{"linux_amd64"},
				Sources: []v1alpha1.ExtensionSourceSpec{{Name: "core", URL: repo, Keys: "discovery"},
					{Name: "kista", URL: repo, Auth: "kista-token"}}}}}
	r.client = fake.NewClientBuilder().WithScheme(scheme).WithObjects(platform).
		WithStatusSubresource(&v1alpha1.HugrPlatform{}).Build()
	auditor := audit.New(logr.Discard(), nil)
	auditor.Tap(func(e audit.Event, _ uint64) { r.events = append(r.events, e) })
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	token := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(token, []byte("operator"), 0o600)
	r.svc = &Service{Store: &extstore.Store{Root: t.TempDir(), Now: func() time.Time { return r.now }},
		Reader: r.client, Audit: auditor, Now: func() time.Time { return r.now },
		Roots: func(context.Context) (*x509.CertPool, error) { return pool, nil },
		Tresor: func(_ context.Context, p *v1alpha1.HugrPlatform) (*tresor.Client, error) {
			return tresor.New("https://"+p.Spec.Tresor.Host, token, pool), nil
		}}
	r.rec = &Reconciler{Client: r.client, Service: r.svc}
	return r
}

func (r *rig) serve(path string, data []byte) {
	r.srvMu.Lock()
	r.files[path] = data
	r.srvMu.Unlock()
}

func (r *rig) reconcile() *v1alpha1.HugrPlatform {
	r.t.Helper()
	if _, err := r.rec.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Namespace: "hugr", Name: "hugr"}}); err != nil {
		r.t.Fatal(err)
	}
	return r.platform()
}

func (r *rig) platform() *v1alpha1.HugrPlatform {
	var p v1alpha1.HugrPlatform
	if err := r.client.Get(context.Background(), types.NamespacedName{Namespace: "hugr", Name: "hugr"}, &p); err != nil {
		r.t.Fatal(err)
	}
	return &p
}

func (r *rig) kinds(kind string) []audit.Event {
	var out []audit.Event
	for _, e := range r.events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func (r *rig) entry(set, name string) *extstore.Entry {
	e, err := r.svc.Store.Entry(set, "linux_amd64", name)
	if err != nil {
		r.t.Fatal(err)
	}
	return e
}

func (r *rig) group(keys ...string) {
	r.t.Helper()
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "hugr-node-etl", Namespace: "hugr",
		Labels: map[string]string{build.LabelGroup: "etl"}},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{build.AnnotationExtensionKeys: strings.Join(keys, ","),
				build.AnnotationExtensionSet: r.platform().Status.Extensions.Target}}}}}
	var existing appsv1.Deployment
	if r.client.Get(context.Background(), client.ObjectKeyFromObject(d), &existing) == nil {
		existing.Spec.Template = d.Spec.Template
		if err := r.client.Update(context.Background(), &existing); err != nil {
			r.t.Fatal(err)
		}
		return
	}
	if err := r.client.Create(context.Background(), d); err != nil {
		r.t.Fatal(err)
	}
}

func TestTheStoresFirstSet(t *testing.T) {
	r := newRig(t)
	p := r.reconcile()
	st := p.Status.Extensions
	key1 := extstore.Fingerprint(der(signingKey1))
	if st == nil || st.Reason != "" || st.Target == "" || len(st.Missing) != 0 || st.Signing != key1 {
		t.Fatalf("status: %+v", st)
	}
	var cm corev1.ConfigMap
	if err := r.client.Get(context.Background(), types.NamespacedName{Namespace: "hugr", Name: build.DiscoveryConfigMap},
		&cm); err != nil {
		t.Fatal(err)
	}
	if cm.Data[build.DiscoveryFingerprints] != key1 || !strings.Contains(cm.Data[build.DiscoveryKey],
		base64.StdEncoding.EncodeToString(der(signingKey1))) {
		t.Errorf("the discovery document: %v", cm.Data)
	}
	if owner := metav1.GetControllerOf(&cm); owner == nil || owner.Kind != "HugrPlatform" {
		t.Error("the discovery ConfigMap is not the platform's")
	}
	for _, name := range []string{"httpfs", "hugr_node"} {
		e := r.entry(st.Target, name)
		if e == nil || e.SignedBy != key1 {
			t.Errorf("%s in the first set: %+v", name, e)
		}
	}
	if r.entry(st.Target, "hugr_node").FooterVersion != "0.5.0" {
		t.Error("hugr_node at the configured version")
	}
	if len(r.kinds("extension.fetch")) != 2 || len(r.kinds("extension.set")) != 1 || len(r.kinds("extension.key")) < 1 {
		t.Errorf("the records: %+v", r.events)
	}
	for _, s := range st.Sources {
		if s.Name == "kista" && s.AuthState != "usable" || s.Name == "core" && s.AuthState != "public" {
			t.Errorf("source %s: %+v", s.Name, s)
		}
		if s.LastFetch == nil || s.LastFetch.Outcome != "stored" {
			t.Errorf("source %s's last fetch: %+v", s.Name, s.LastFetch)
		}
	}
	// a look that changes nothing: no fetch, no set
	fetches := r.fetches
	r.reconcile()
	if r.fetches != fetches || len(r.kinds("extension.set")) != 1 {
		t.Error("a second look fetched or made a set")
	}
}

// a look at a status the cache has not caught up with (no target yet, the first set written a moment ago) takes the
// store's newest set, and makes no second first set (the regression: two first sets 3 s apart rolled the groups twice)
func TestAStaleStatusMakesNoSecondFirstSet(t *testing.T) {
	r := newRig(t)
	first := r.reconcile().Status.Extensions.Target
	p := r.platform()
	original := p.DeepCopy()
	p.Status.Extensions.Target = ""
	if err := r.client.Status().Patch(context.Background(), p, client.MergeFrom(original)); err != nil {
		t.Fatal(err)
	}
	if got := r.reconcile().Status.Extensions.Target; got != first {
		t.Errorf("the target after a stale look: %q, want the first set %q", got, first)
	}
	if sets, _ := r.svc.Store.Sets(); len(sets) != 1 || len(r.kinds("extension.set")) != 1 {
		t.Errorf("a stale look made another set: %d sets, %d records", len(sets), len(r.kinds("extension.set")))
	}
}

// a new hugr_node version makes a new set from the newest, the old one untouched; an update a node asked for goes
// into the next set too
func TestReplacementsMakeTheNextSet(t *testing.T) {
	r := newRig(t)
	first := r.reconcile().Status.Extensions.Target
	r.group(extstore.Fingerprint(der(signingKey1)))
	p := r.platform()
	p.Spec.Node.Extension.Version = "0.6.0"
	if err := r.client.Update(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(time.Second)
	second := r.reconcile().Status.Extensions.Target
	if second == first {
		t.Fatalf("no new set for a new hugr_node: %+v", r.platform().Status.Extensions)
	}
	if r.entry(second, "hugr_node").FooterVersion != "0.6.0" || r.entry(first, "hugr_node").FooterVersion != "0.5.0" {
		t.Error("the new set has the new build and the old one keeps its own")
	}
	if r.entry(second, "httpfs").SHA256 != r.entry(first, "httpfs").SHA256 {
		t.Error("an unchanged entry is not carried over")
	}

	// a node asks for an update of an extension its set holds: staged, applied in the next set
	r.group(extstore.Fingerprint(der(signingKey1)))
	r.serve("/repo/v2.0.1/linux_amd64/spatial.duckdb_extension.gz", ext(t, sourceKey, "1.4"))
	ask := extstore.Request{Name: "spatial", Source: "kista", DuckDB: "v2.0.1", Platform: "linux_amd64", By: "pod-1"}
	if res := r.svc.Ensure(context.Background(), r.platform(), ask, second); res.Outcome != extstore.Stored {
		t.Fatalf("an install: %+v", res)
	}
	ask.Version, ask.Update = "1.5", true
	if res := r.svc.Ensure(context.Background(), r.platform(), ask, second); res.Outcome != extstore.NextSet {
		t.Fatalf("an update: %+v", res)
	}
	r.now = r.now.Add(time.Second)
	third := r.reconcile().Status.Extensions.Target
	if third == second || r.entry(third, "spatial").FooterVersion != "1.5" || r.entry(second, "spatial").FooterVersion != "1.4" {
		t.Errorf("the update's set: %s %+v", third, r.entry(third, "spatial"))
	}
	if pending, _ := r.svc.Store.PendingUpdates("v2.0.1"); len(pending) != 0 {
		t.Error("an applied update stays pending")
	}

	// the first set is no one's: removed once it has been unused a while
	r.group(extstore.Fingerprint(der(signingKey1)))
	r.now = r.now.Add(unusedFor + time.Minute)
	r.reconcile()
	if _, err := r.svc.Store.Set(first); err == nil {
		t.Error("an unused set is kept")
	}
	if _, err := r.svc.Store.Set(third); err != nil {
		t.Error("the target was removed")
	}
}

// a new signing key is listed at once, signs only once every group trusts it, and then re-signs a new set
func TestRotation(t *testing.T) {
	r := newRig(t)
	key1, key2 := extstore.Fingerprint(der(signingKey1)), extstore.Fingerprint(der(signingKey2))
	r.reconcile()
	r.group(key1)
	p := r.platform()
	p.Spec.Extensions.Signing = []string{"hugr-extension-signing", "hugr-extension-signing-2"}
	if err := r.client.Update(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	r.tresor.mu.Lock()
	r.tresor.signing["hugr-extension-signing-2"] = signingKey2
	r.tresor.mu.Unlock()
	r.now = r.now.Add(time.Minute)
	st := r.reconcile().Status.Extensions
	var cm corev1.ConfigMap
	_ = r.client.Get(context.Background(), types.NamespacedName{Namespace: "hugr", Name: build.DiscoveryConfigMap}, &cm)
	if cm.Data[build.DiscoveryFingerprints] != key1+","+key2 {
		t.Errorf("both keys listed, oldest first: %q", cm.Data[build.DiscoveryFingerprints])
	}
	if st.Signing != key1 {
		t.Fatalf("the new key signs before the group trusts it: %s", st.Signing)
	}
	before := st.Target
	r.group(key1, key2) // the group rolled onto the document with both
	r.now = r.now.Add(time.Second)
	st = r.reconcile().Status.Extensions
	if st.Signing != key2 || st.Target == before {
		t.Fatalf("the signing moves to the key every group trusts, and a new set is signed by it: %+v", st)
	}
	for _, name := range []string{"httpfs", "hugr_node"} {
		if e := r.entry(st.Target, name); e.SignedBy != key2 {
			t.Errorf("%s re-signed: %s", name, e.SignedBy)
		}
		data, _ := r.svc.Store.File(st.Target, *r.entry(st.Target, name))
		k2, _ := extstore.ParseKey(base64.StdEncoding.EncodeToString(der(signingKey2)))
		if _, err := extstore.Verify(data, []extstore.Key{k2}); err != nil {
			t.Errorf("%s does not verify with the new key", name)
		}
	}
	if e := r.entry(before, "httpfs"); e.SignedBy != key1 {
		t.Error("the old set changed")
	}
}

func TestAProtectedSourceNotGranted(t *testing.T) {
	r := newRig(t)
	p := r.platform()
	p.Spec.Extensions.Sources[1].Auth = "kista-ungranted"
	if err := r.client.Update(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	st := r.reconcile().Status.Extensions
	for _, s := range st.Sources {
		if s.Name == "kista" && s.AuthState != "not_granted" {
			t.Errorf("kista: %+v", s)
		}
	}
	if len(st.Missing) != 1 || !strings.Contains(st.Missing[0], "hugr_node") ||
		!strings.Contains(st.Missing[0], "not granted to role:hugr-orchestrator") {
		t.Errorf("hugr_node from a source the operator may not read: %v", st.Missing)
	}
	if u := r.kinds("extension.source.unusable"); len(u) != 1 || !hasAttr(u[0], "hugr.secret", "kista-ungranted") {
		t.Errorf("the unusable source's record: %+v", u)
	}
	for _, e := range r.events {
		data, _ := json.Marshal(e)
		if strings.Contains(string(data), "src-token") {
			t.Errorf("a credential in a record: %s", data)
		}
	}
}

func hasAttr(e audit.Event, key, value string) bool {
	for _, a := range e.Attrs {
		if a.Key == key && a.Str == value {
			return true
		}
	}
	return false
}

// a staged update planted on the volume without the platform's signature never enters a set
func TestAForgedStagedUpdateIsDropped(t *testing.T) {
	r := newRig(t)
	first := r.reconcile().Status.Extensions.Target
	forged := ext(t, sourceKey, "6.6.6") // signed by a key the nodes do not trust
	if err := r.svc.Store.Stage(extstore.Pending{DuckDB: "v2.0.1", By: "someone", Entry: extstore.Entry{Name: "spatial",
		Platform: "linux_amd64", Source: "kista", FooterVersion: "6.6.6",
		SignedBy: extstore.Fingerprint(der(signingKey1))}}, forged); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(time.Second)
	if got := r.reconcile().Status.Extensions.Target; got != first {
		t.Errorf("a forged update made the set %s", got)
	}
	if pending, _ := r.svc.Store.PendingUpdates("v2.0.1"); len(pending) != 0 {
		t.Error("the forged update stays pending")
	}
}

// the status says which spec the target is of: an upgrade waits for the set of its own (a set made for the spec before
// would roll the new image with the old hugr_node)
func TestTheTargetsGeneration(t *testing.T) {
	r := newRig(t)
	generation := func(n int64, version string) {
		p := r.platform()
		p.Generation, p.Spec.Node.Extension.Version = n, version
		if err := r.client.Update(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	generation(3, r.platform().Spec.Node.Extension.Version)
	if st := r.reconcile().Status.Extensions; st.ObservedGeneration != 3 || st.Reason != "" {
		t.Fatalf("the first set: %+v", st)
	}
	generation(4, "9.9.9") // no source serves it
	if st := r.reconcile().Status.Extensions; st.ObservedGeneration != 3 || st.Reason == "" {
		t.Errorf("a set that could not be made is not the spec's: %+v", st)
	}
}
