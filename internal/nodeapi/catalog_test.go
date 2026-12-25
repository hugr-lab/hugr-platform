package nodeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/build"
	"github.com/hugr-lab/hugr-platform/internal/upgrade"
	"github.com/hugr-lab/hugr-platform/pkg/nodeproto"
)

// biToken stands for bi's pod's projected token
var biToken = jwt("bi-pod-token-4c2")

const (
	etlPod = "hugr-node-etl-7f9c-x2k8p"
	biPod  = "hugr-node-bi-7f9c-x2k8p"
)

// catalogWorld: the world with bi's pod able to ask too, and the platform given its first policy
func catalogWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.reviewer.answers[biToken] = review("hugr", "hugr-node-bi", biPod, "pod-bi")
	w.platform(t, func(p *v1alpha1.HugrPlatform) {
		p.Spec.Console = &v1alpha1.ConsoleSpec{ClientID: "console-app",
			Audiences: v1alpha1.ConsoleAudiences{Nodes: "api://hugr", Tresor: "api://tresor"}}
		p.Spec.FirstPolicy = &v1alpha1.FirstPolicySpec{Issuer: v1alpha1.FirstPolicyIssuer{Name: "corp", RolesClaim: "roles"},
			Administrators: "hugr-admins", DefaultGroup: "bi"}
	})
	return w
}

func (w *world) platform(t *testing.T, change func(*v1alpha1.HugrPlatform)) {
	t.Helper()
	var platform v1alpha1.HugrPlatform
	if err := w.client.Get(context.Background(), types.NamespacedName{Namespace: "hugr", Name: "hugr"}, &platform); err != nil {
		t.Fatal(err)
	}
	change(&platform)
	if err := w.client.Update(context.Background(), &platform); err != nil {
		t.Fatal(err)
	}
}

// bootstrapOf: the pod's answer - its document, or the status and the words of a refusal
func (w *world) bootstrapOf(t *testing.T, token string) (int, nodeproto.Document, string, string) {
	t.Helper()
	rec := w.call(http.MethodGet, "/v1/bootstrap", token, "")
	var doc nodeproto.Document
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, doc, strings.TrimSpace(rec.Body.String()), rec.Header().Get("Retry-After")
}

// beatWith: a heartbeat of the pod reporting the catalog's stamp
func (w *world) beatWith(t *testing.T, token, pod string, schema int64) {
	t.Helper()
	body := strings.Replace(beat, `"node_id": "`+etlPod+`"`, `"node_id": "`+pod+`"`, 1)
	body = strings.Replace(body, `"config":`, fmt.Sprintf(`"catalog": {"build": %d, "schema": %d, "min_reader": 1}, "config":`,
		schema, schema), 1)
	if rec := w.call(http.MethodPost, "/v1/heartbeat", token, body); rec.Code != http.StatusNoContent {
		t.Fatalf("heartbeat of %s: status %d: %s", pod, rec.Code, rec.Body)
	}
}

// released: the turn is over - no Lease, or one held by nobody
func released(lease *coordinationv1.Lease) bool {
	return lease == nil || lease.Spec.HolderIdentity == nil
}

func (w *world) catalogLease(t *testing.T) *coordinationv1.Lease {
	t.Helper()
	var lease coordinationv1.Lease
	err := w.client.Get(context.Background(), types.NamespacedName{Namespace: "hugr", Name: CatalogLeaseName("hugr")}, &lease)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return &lease
}

// spec 026: on a fresh platform the first pod that asks initializes the catalog and alone carries the first policy;
// another is held (503, Retry-After, naming it) until the first reports the catalog, then served without either
func TestCatalogOnePreparer(t *testing.T) {
	w := catalogWorld(t)
	code, doc, _, _ := w.bootstrapOf(t, etlToken)
	if code != http.StatusOK || !doc.Catalog.Initialize || doc.Catalog.Migrate || doc.FirstPolicy == nil {
		t.Fatalf("the first pod: %d initialize=%v first policy=%v", code, doc.Catalog.Initialize, doc.FirstPolicy != nil)
	}
	if lease := w.catalogLease(t); lease == nil || *lease.Spec.HolderIdentity != etlPod ||
		lease.Annotations[AnnotationCatalogPrepare] != "initialize" {
		t.Fatalf("the catalog's Lease: %+v", lease)
	}
	code, _, said, retry := w.bootstrapOf(t, biToken)
	if code != http.StatusServiceUnavailable || retry != "10" || !strings.Contains(said, "being prepared by "+etlPod) {
		t.Fatalf("the second pod: %d %q Retry-After %q", code, said, retry)
	}
	// the preparer asks again (its node restarted before it reported): still its turn
	if code, doc, _, _ := w.bootstrapOf(t, etlToken); code != http.StatusOK || !doc.Catalog.Initialize {
		t.Fatalf("the preparer asking again: %d initialize=%v", code, doc.Catalog.Initialize)
	}
	// its heartbeat before the catalog has its schema renews the turn; one that reports it ends the turn
	w.now = w.now.Add(30 * time.Second)
	w.beatWith(t, etlToken, etlPod, 0)
	if lease := w.catalogLease(t); lease == nil || !lease.Spec.RenewTime.Time.Equal(w.now) {
		t.Fatalf("the preparer's heartbeat did not renew its turn: %+v", lease)
	}
	w.beatWith(t, etlToken, etlPod, 33)
	if lease := w.catalogLease(t); !released(lease) {
		t.Fatalf("the catalog's Lease outlived the report of the catalog: %+v", lease)
	}
	for name, token := range map[string]string{"the other pod": biToken, "the preparer": etlToken} {
		code, doc, said, _ := w.bootstrapOf(t, token)
		if code != http.StatusOK || doc.Catalog.Initialize || doc.FirstPolicy != nil {
			t.Errorf("%s after the catalog was made: %d initialize=%v first policy=%v %s", name, code,
				doc.Catalog.Initialize, doc.FirstPolicy != nil, said)
		}
	}
}

// spec 026: a preparer that died stops renewing its turn; once the Lease lapses the next pod that asks takes it over
func TestCatalogLapsedPreparer(t *testing.T) {
	w := catalogWorld(t)
	if code, doc, _, _ := w.bootstrapOf(t, etlToken); code != http.StatusOK || !doc.Catalog.Initialize {
		t.Fatalf("the first pod: %d", code)
	}
	w.now = w.now.Add((CatalogLeaseSeconds - 1) * time.Second)
	if code, _, _, _ := w.bootstrapOf(t, biToken); code != http.StatusServiceUnavailable {
		t.Fatalf("within the preparer's Lease: %d", code)
	}
	w.now = w.now.Add(2 * time.Second)
	code, doc, said, _ := w.bootstrapOf(t, biToken)
	if code != http.StatusOK || !doc.Catalog.Initialize || doc.FirstPolicy == nil {
		t.Fatalf("after it lapsed: %d initialize=%v %s", code, doc.Catalog.Initialize, said)
	}
	if lease := w.catalogLease(t); lease == nil || *lease.Spec.HolderIdentity != biPod {
		t.Fatalf("the Lease was not taken over: %+v", lease)
	}
	if code, _, said, _ := w.bootstrapOf(t, etlToken); code != http.StatusServiceUnavailable ||
		!strings.Contains(said, biPod) {
		t.Fatalf("the lapsed preparer asking again: %d %s", code, said)
	}
}

// spec 026: a platform whose catalog a live node reports as made names nobody - a fleet restarted one pod at a time
// opens it as it is; and a platform without a first policy never initializes (spec 005)
func TestCatalogAlreadyMade(t *testing.T) {
	w := catalogWorld(t)
	if code, doc, _, _ := w.bootstrapOf(t, etlToken); code != http.StatusOK || !doc.Catalog.Initialize {
		t.Fatalf("the first pod: %d", code)
	}
	w.beatWith(t, etlToken, etlPod, 33)
	w.now = w.now.Add(time.Hour) // the Lease of etl's node long lapsed: its report is not live
	w.beatWith(t, biToken, biPod, 33)
	if code, doc, _, _ := w.bootstrapOf(t, etlToken); code != http.StatusOK || doc.Catalog.Initialize {
		t.Errorf("a pod of a platform whose catalog a live node reports: %d initialize=%v", code, doc.Catalog.Initialize)
	}
	plain := newWorld(t)
	if code, doc, _, _ := plain.bootstrapOf(t, etlToken); code != http.StatusOK || doc.Catalog.Initialize ||
		plain.catalogLease(t) != nil {
		t.Errorf("a platform with no first policy: %d initialize=%v", code, doc.Catalog.Initialize)
	}
}

// spec 026: while the canary migrates a release that says its schema, one pod of the canary group migrates and a
// pod of the new build in another group waits; the canary's report of the schema ends the wait
func TestCatalogMigrationHoldsTheNewBuild(t *testing.T) {
	w := catalogWorld(t)
	ctx := context.Background()
	w.platform(t, func(p *v1alpha1.HugrPlatform) {
		p.Spec.Node.Image = "img2"
		p.Spec.Node.CatalogSchema = 34
		p.Status.Upgrade = &v1alpha1.UpgradeStatus{From: "img", To: upgrade.TargetRelease(p), Phase: upgrade.PhaseCanary,
			Group: "etl", Migrate: true}
	})
	for _, name := range []string{etlPod, biPod} {
		var pod corev1.Pod
		if err := w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: name}, &pod); err != nil {
			t.Fatal(err)
		}
		pod.Spec.Containers = []corev1.Container{{Name: build.NodeName, Image: "img2"}}
		if err := w.client.Update(ctx, &pod); err != nil {
			t.Fatal(err)
		}
	}
	// the old catalog is made: no pod initializes; the canary migrates
	w.beatWith(t, etlToken, etlPod, 33)
	code, doc, said, _ := w.bootstrapOf(t, etlToken)
	if code != http.StatusOK || !doc.Catalog.Migrate || doc.Catalog.Initialize || doc.FirstPolicy != nil {
		t.Fatalf("the canary: %d migrate=%v initialize=%v %s", code, doc.Catalog.Migrate, doc.Catalog.Initialize, said)
	}
	code, _, said, _ = w.bootstrapOf(t, biToken)
	if code != http.StatusServiceUnavailable || !strings.Contains(said, etlPod) {
		t.Fatalf("a new-build pod of another group during the migration: %d %s", code, said)
	}
	w.beatWith(t, etlToken, etlPod, 34)
	if lease := w.catalogLease(t); !released(lease) {
		t.Fatalf("the migration's Lease outlived the canary's report: %+v", lease)
	}
	if code, doc, said, _ := w.bootstrapOf(t, biToken); code != http.StatusOK || doc.Catalog.Migrate {
		t.Errorf("after the migration: %d migrate=%v %s", code, doc.Catalog.Migrate, said)
	}
}

// a rollout whose target changed under its canary (the store made the release's set after the image had begun to roll):
// the first canary serves an older build that never reports the release's schema, and it must not hold the new one
func TestCatalogSupersededPreparer(t *testing.T) {
	w := catalogWorld(t)
	ctx := context.Background()
	image := func(name, image string) {
		var pod corev1.Pod
		if err := w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: name}, &pod); err != nil {
			t.Fatal(err)
		}
		pod.Spec.Containers = []corev1.Container{{Name: build.NodeName, Image: image}}
		if err := w.client.Update(ctx, &pod); err != nil {
			t.Fatal(err)
		}
	}
	roll := func(image, group string) {
		w.platform(t, func(p *v1alpha1.HugrPlatform) {
			p.Spec.Node.Image, p.Spec.Node.CatalogSchema = image, 34
			p.Status.Upgrade = &v1alpha1.UpgradeStatus{From: "img", To: upgrade.TargetRelease(p),
				Phase: upgrade.PhaseCanary, Group: group, Migrate: true}
		})
	}
	roll("img2", "etl")
	image(etlPod, "img2")
	w.beatWith(t, etlToken, etlPod, 33)
	if code, doc, said, _ := w.bootstrapOf(t, etlToken); code != http.StatusOK || !doc.Catalog.Migrate {
		t.Fatalf("the first canary: %d migrate=%v %s", code, doc.Catalog.Migrate, said)
	}
	// it serves, at the older schema: still the preparer while the rollout is to its release
	w.beatWith(t, etlToken, etlPod, 33)
	if lease := w.catalogLease(t); released(lease) {
		t.Fatal("the preparer of the release being rolled out keeps its turn")
	}
	roll("img3", "bi")
	image(biPod, "img3")
	if code, _, said, _ := w.bootstrapOf(t, biToken); code != http.StatusServiceUnavailable || !strings.Contains(said, etlPod) {
		t.Fatalf("the new canary before the first is heard: %d %s", code, said)
	}
	w.beatWith(t, etlToken, etlPod, 33)
	if code, doc, said, _ := w.bootstrapOf(t, biToken); code != http.StatusOK || !doc.Catalog.Migrate {
		t.Fatalf("the new canary: %d migrate=%v %s", code, doc.Catalog.Migrate, said)
	}
}
