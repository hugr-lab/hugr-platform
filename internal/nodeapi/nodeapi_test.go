package nodeapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/build"
	"github.com/hugr-lab/hugr-platform/internal/extstore"
	"github.com/hugr-lab/hugr-platform/internal/notices"
	"github.com/hugr-lab/hugr-platform/internal/storeop"
	"github.com/hugr-lab/hugr-platform/internal/tresor"
	"github.com/hugr-lab/hugr-platform/pkg/nodeproto"
)

// fakeReviewer answers a TokenReview per token, and counts the reviews it was asked for.
type fakeReviewer struct {
	answers map[string]authenticationv1.TokenReviewStatus
	calls   int
}

func (f *fakeReviewer) Review(_ context.Context, token string) (authenticationv1.TokenReviewStatus, error) {
	f.calls++
	return f.answers[token], nil
}

// jwt is a token-shaped bearer for a name (three base64url parts): what the API server would review
func jwt(name string) string {
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(name)) + ".c2lnbmF0dXJl"
}

func ref(owner metav1.Object, kind, apiVersion string) metav1.OwnerReference {
	yes := true
	return metav1.OwnerReference{APIVersion: apiVersion, Kind: kind, Name: owner.GetName(), UID: owner.GetUID(), Controller: &yes}
}

type world struct {
	recorded []audit.Event // what the node API recorded (spec 022)
	client   client.Client
	server   *Server
	reviewer *fakeReviewer
	now      time.Time
}

// newWorld: the platform, the groups etl and bi, etl's ServiceAccount, Deployment, ReplicaSet and pod, bi's pod.
func newWorld(t *testing.T) *world {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	platform := &v1alpha1.HugrPlatform{ObjectMeta: metav1.ObjectMeta{Name: "hugr", Namespace: "hugr"},
		Spec: v1alpha1.HugrPlatformSpec{
			Node:       v1alpha1.NodeSpec{Image: "img"},
			IdP:        v1alpha1.IdPSpec{Issuer: "https://login.example/t/v2.0"},
			Tresor:     v1alpha1.TresorSpec{Host: "tresor.example:443"},
			Repository: v1alpha1.RepositorySpec{Prefix: "https://kista.example/t/prod"},
			Heartbeat:  v1alpha1.HeartbeatSpec{IntervalSeconds: 10},
		}}
	var objs []client.Object
	// an account of the namespace that is no group's
	objs = append(objs, platform, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: "hugr"}})
	for _, name := range []string{"etl", "bi"} {
		group := &v1alpha1.HugrNodeGroup{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "hugr", UID: types.UID("group-" + name)},
			Spec: v1alpha1.HugrNodeGroupSpec{Platform: "hugr", Replicas: 1, Size: "large",
				Identity: v1alpha1.WorkloadIdentity{ClientID: name + "-app"}}}
		groupRef := ref(group, "HugrNodeGroup", v1alpha1.GroupVersion.String())
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: build.Name(group), Namespace: "hugr",
			Labels: map[string]string{build.LabelGroup: name}, OwnerReferences: []metav1.OwnerReference{groupRef}}}
		deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: build.Name(group), Namespace: "hugr",
			UID: types.UID("deploy-" + name), OwnerReferences: []metav1.OwnerReference{groupRef}}}
		rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: build.Name(group) + "-7f9c", Namespace: "hugr",
			UID: types.UID("rs-" + name), OwnerReferences: []metav1.OwnerReference{ref(deployment, "Deployment", "apps/v1")}}}
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: build.Name(group) + "-7f9c-x2k8p", Namespace: "hugr",
			UID: types.UID("pod-" + name), Labels: map[string]string{build.LabelGroup: name},
			OwnerReferences: []metav1.OwnerReference{ref(rs, "ReplicaSet", "apps/v1")}},
			Spec: corev1.PodSpec{ServiceAccountName: build.Name(group)}}
		objs = append(objs, group, sa, deployment, rs, pod)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	w := &world{client: c, reviewer: &fakeReviewer{answers: map[string]authenticationv1.TokenReviewStatus{}},
		now: time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)}
	auditor := audit.New(logr.Discard(), nil)
	auditor.Tap(func(e audit.Event, _ uint64) { w.recorded = append(w.recorded, e) })
	w.server = &Server{Auth: &Authenticator{Reviewer: w.reviewer, Reader: c, Direct: c, Namespace: "hugr",
		Now: func() time.Time { return w.now }},
		Leases: c, Direct: c, Log: logr.Discard(), Now: func() time.Time { return w.now }, Audit: auditor}
	// the good token: etl's pod
	w.reviewer.answers[etlToken] = review("hugr", "hugr-node-etl", "hugr-node-etl-7f9c-x2k8p", "pod-etl")
	return w
}

// etlToken stands for etl's pod's projected token
var etlToken = jwt("etl-pod-token-7d1")

func review(namespace, account, pod, uid string) authenticationv1.TokenReviewStatus {
	extra := map[string]authenticationv1.ExtraValue{}
	if pod != "" {
		extra[ExtraPodName] = authenticationv1.ExtraValue{pod}
		extra[ExtraPodUID] = authenticationv1.ExtraValue{uid}
	}
	return authenticationv1.TokenReviewStatus{Authenticated: true, Audiences: []string{build.OrchestratorAud},
		User: authenticationv1.UserInfo{Username: "system:serviceaccount:" + namespace + ":" + account, Extra: extra}}
}

func (w *world) call(method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	w.server.Handler().ServeHTTP(rec, req)
	return rec
}

func TestBootstrapAnswersTheGroupsPod(t *testing.T) {
	w := newWorld(t)
	rec := w.call(http.MethodGet, "/v1/bootstrap", etlToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var doc nodeproto.Document
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.NodeGroup != "etl" || doc.NodeLabel != "hugr-node-etl-7f9c-x2k8p" || doc.Tresor.Identity.ClientID != "etl-app" ||
		doc.Heartbeat.IntervalSeconds != 10 {
		t.Errorf("the document is not the group's: %+v", doc)
	}
	if strings.Contains(rec.Body.String(), etlToken) {
		t.Error("the document carries the token")
	}
}

// TestBootstrapFirstPolicy: the platform's first policy travels in every node's document, naming the namespace's
// groups (spec 005, hugr-node spec 015); one the node could not write is not served
func TestBootstrapFirstPolicy(t *testing.T) {
	w := newWorld(t)
	var platform v1alpha1.HugrPlatform
	if err := w.client.Get(context.Background(), types.NamespacedName{Namespace: "hugr", Name: "hugr"}, &platform); err != nil {
		t.Fatal(err)
	}
	platform.Spec.Console = &v1alpha1.ConsoleSpec{ClientID: "console-app", Audiences: v1alpha1.ConsoleAudiences{Nodes: "api://hugr", Tresor: "api://tresor"}}
	platform.Spec.FirstPolicy = &v1alpha1.FirstPolicySpec{
		Issuer:         v1alpha1.FirstPolicyIssuer{Name: "corp", RolesClaim: "roles"},
		Administrators: "hugr-admins", DefaultGroup: "bi",
	}
	if err := w.client.Update(context.Background(), &platform); err != nil {
		t.Fatal(err)
	}
	rec := w.call(http.MethodGet, "/v1/bootstrap", etlToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var doc nodeproto.Document
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	policy := doc.FirstPolicy
	if policy == nil || policy.Issuer.URL != "https://login.example/t/v2.0" || len(policy.Clients) != 1 ||
		policy.Clients[0].ClientID != "console-app" || len(policy.ResourceGroups) != 2 ||
		policy.ResourceGroups[0] != (nodeproto.FirstPolicyGroup{Name: "bi", Default: true}) ||
		policy.ResourceGroups[1] != (nodeproto.FirstPolicyGroup{Name: "etl"}) {
		t.Errorf("the first policy is not the platform's: %+v", policy)
	}
	platform.Spec.FirstPolicy.DefaultGroup = "missing"
	if err := w.client.Update(context.Background(), &platform); err != nil {
		t.Fatal(err)
	}
	if rec := w.call(http.MethodGet, "/v1/bootstrap", etlToken, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a default group no group serves: status %d, want 503", rec.Code)
	}
}

// TestTokenReviewRefusals: every answer but a bound token of a group's own pod is a 403.
func TestTokenReviewRefusals(t *testing.T) {
	w := newWorld(t)
	notAuthenticated := review("hugr", "hugr-node-etl", "hugr-node-etl-7f9c-x2k8p", "pod-etl")
	notAuthenticated.Authenticated = false
	otherAudience := review("hugr", "hugr-node-etl", "hugr-node-etl-7f9c-x2k8p", "pod-etl")
	otherAudience.Audiences = []string{"https://kubernetes.default.svc"}
	user := review("hugr", "x", "", "")
	user.User.Username = "alice"
	w.reviewer.answers[jwt("not-authenticated")] = notAuthenticated
	w.reviewer.answers[jwt("other-audience")] = otherAudience
	w.reviewer.answers[jwt("a-user")] = user
	w.reviewer.answers[jwt("foreign-account")] = review("hugr", "default", "hugr-node-etl-7f9c-x2k8p", "pod-etl")
	w.reviewer.answers[jwt("other-namespace")] = review("prod", "hugr-node-etl", "hugr-node-etl-7f9c-x2k8p", "pod-etl")
	w.reviewer.answers[jwt("unbound")] = review("hugr", "hugr-node-etl", "", "")
	w.reviewer.answers[jwt("pod-of-another-group")] = review("hugr", "hugr-node-etl", "hugr-node-bi-7f9c-x2k8p", "pod-bi")
	w.reviewer.answers[jwt("missing-pod")] = review("hugr", "hugr-node-etl", "hugr-node-etl-gone", "pod-gone")
	w.reviewer.answers[jwt("recreated-pod")] = review("hugr", "hugr-node-etl", "hugr-node-etl-7f9c-x2k8p", "an-older-uid")
	for _, name := range []string{"unknown", "not-authenticated", "other-audience", "a-user", "foreign-account",
		"other-namespace", "unbound", "pod-of-another-group", "missing-pod", "recreated-pod"} {
		if rec := w.call(http.MethodGet, "/v1/bootstrap", jwt(name), ""); rec.Code != http.StatusForbidden {
			t.Errorf("token %q: status %d, want 403", name, rec.Code)
		}
	}
	// a bearer that is no token is refused before it costs the API server a review
	calls := w.reviewer.calls
	for _, garbage := range []string{"", "not-a-token", "a.b", "a..c", "a.b.c=", jwt(strings.Repeat("x", MaxTokenBytes))} {
		if rec := w.call(http.MethodGet, "/v1/bootstrap", garbage, ""); rec.Code != http.StatusForbidden {
			t.Errorf("garbage %.20q: status %d, want 403", garbage, rec.Code)
		}
	}
	if w.reviewer.calls != calls {
		t.Errorf("garbage bearers cost %d reviews", w.reviewer.calls-calls)
	}
	// spec 022: a refusal that names an account is recorded, with its fixed reason; a garbage bearer is not
	var refused []audit.Event
	for _, e := range w.recorded {
		if e.Kind == "node.refused" {
			refused = append(refused, e)
		}
	}
	if len(refused) != 8 { // every named token but "unknown" and "not-authenticated", which name no account
		t.Errorf("refusals recorded: %d, want 8: %+v", len(refused), refused)
	}
	for _, e := range refused {
		if e.Outcome != audit.Refused || e.Actor != audit.Node || e.Via != audit.ViaNodeAPI || e.Reason == "" ||
			strings.Contains(e.Reason, "jwt") || e.Subject == "" {
			t.Errorf("a refusal's record: %+v", e)
		}
	}
}

func TestPodNotOfTheGroupsDeployment(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	// a pod someone made by hand, running as the group's account with its label - not of its Deployment
	var etl v1alpha1.HugrNodeGroup
	_ = w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: "etl"}, &etl)
	hand := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "by-hand", Namespace: "hugr", UID: "pod-hand",
		Labels: map[string]string{build.LabelGroup: "etl"}}, Spec: corev1.PodSpec{ServiceAccountName: "hugr-node-etl"}}
	if err := w.client.Create(ctx, hand); err != nil {
		t.Fatal(err)
	}
	w.reviewer.answers[jwt("hand")] = review("hugr", "hugr-node-etl", "by-hand", "pod-hand")
	if rec := w.call(http.MethodGet, "/v1/bootstrap", jwt("hand"), ""); rec.Code != http.StatusForbidden {
		t.Errorf("a pod outside the group's Deployment: status %d, want 403", rec.Code)
	}
}

const beat = `{"node_id": "hugr-node-etl-7f9c-x2k8p", "config": {"target": 4, "applied": 4, "needs_restart": false},
 "load": {"draining": false, "group": "etl", "group_known": true, "group_default": true, "sessions": {"live": 3},
          "admit": {"new_session": true}}}`

func TestHeartbeatKeepsTheLease(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if rec := w.call(http.MethodPost, "/v1/heartbeat", etlToken, beat); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var lease coordinationv1.Lease
	if err := w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: "hugr-node-etl-7f9c-x2k8p"}, &lease); err != nil {
		t.Fatal(err)
	}
	if *lease.Spec.HolderIdentity != "hugr-node-etl-7f9c-x2k8p" || *lease.Spec.LeaseDurationSeconds != 30 {
		t.Errorf("holder %v duration %v, want the pod and 3 intervals", *lease.Spec.HolderIdentity, *lease.Spec.LeaseDurationSeconds)
	}
	if len(lease.OwnerReferences) != 1 || lease.OwnerReferences[0].Kind != "Pod" || lease.OwnerReferences[0].UID != "pod-etl" {
		t.Errorf("the Lease is not the pod's: %+v", lease.OwnerReferences)
	}
	if lease.Labels[build.LabelGroup] != "etl" {
		t.Errorf("the Lease is not labelled with its group: %v", lease.Labels)
	}
	s := nodeproto.ParseSummary(lease.Annotations)
	if s.Target != 4 || s.Applied != 4 || s.Sessions != 3 || !s.AdmitSession || s.Group != "etl" || !s.GroupDefault {
		t.Errorf("the summary: %+v", s)
	}
	first := lease.Spec.RenewTime.Time
	w.now = w.now.Add(10 * time.Second)
	if rec := w.call(http.MethodPost, "/v1/heartbeat", etlToken, strings.Replace(beat, `"live": 3`, `"live": 9`, 1)); rec.Code != http.StatusNoContent {
		t.Fatalf("second beat: status %d", rec.Code)
	}
	_ = w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: "hugr-node-etl-7f9c-x2k8p"}, &lease)
	if !lease.Spec.RenewTime.Time.After(first) || nodeproto.ParseSummary(lease.Annotations).Sessions != 9 {
		t.Errorf("the second beat did not renew the Lease: %v %v", lease.Spec.RenewTime, lease.Annotations)
	}
	// a node that reports serving another group than the operator gave it: the operator's group in the Lease, and no
	// new session and no default for the front to seat by
	w.now = w.now.Add(10 * time.Second)
	if rec := w.call(http.MethodPost, "/v1/heartbeat", etlToken, strings.Replace(beat, `"group": "etl"`, `"group": "interactive"`, 1)); rec.Code != http.StatusNoContent {
		t.Fatalf("a beat naming another group: status %d", rec.Code)
	}
	_ = w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: "hugr-node-etl-7f9c-x2k8p"}, &lease)
	if s := nodeproto.ParseSummary(lease.Annotations); s.Group != "etl" || s.AdmitSession || s.GroupDefault {
		t.Errorf("a node claiming another group: %+v", s)
	}
}

func TestHeartbeatForAnotherNode(t *testing.T) {
	w := newWorld(t)
	body := strings.Replace(beat, "hugr-node-etl-7f9c-x2k8p", "hugr-node-bi-7f9c-x2k8p", 1)
	if rec := w.call(http.MethodPost, "/v1/heartbeat", etlToken, body); rec.Code != http.StatusConflict {
		t.Errorf("a node beating for another: status %d, want 409", rec.Code)
	}
	if len(w.recorded) != 1 || w.recorded[0].Kind != "node.refused" || w.recorded[0].Pod != "hugr-node-etl-7f9c-x2k8p" ||
		w.recorded[0].ReasonCode != "foreign" {
		t.Errorf("a heartbeat for another node is recorded as the node's refusal: %+v", w.recorded)
	}
	var lease coordinationv1.Lease
	if err := w.client.Get(context.Background(), types.NamespacedName{Namespace: "hugr", Name: "hugr-node-bi-7f9c-x2k8p"}, &lease); err == nil {
		t.Error("the other node's Lease was written")
	}
}

func TestMethodsAndHealth(t *testing.T) {
	w := newWorld(t)
	if rec := w.call(http.MethodPost, "/v1/bootstrap", etlToken, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /v1/bootstrap: %d", rec.Code)
	}
	if rec := w.call(http.MethodGet, "/v1/heartbeat", etlToken, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /v1/heartbeat: %d", rec.Code)
	}
	if rec := w.call(http.MethodGet, "/healthz", "", ""); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Errorf("/healthz: %d %q - unauthenticated, and nothing about the fleet", rec.Code, rec.Body)
	}
}

func TestIncompletePlatformIsNotServed(t *testing.T) {
	w := newWorld(t)
	var etl v1alpha1.HugrNodeGroup
	ctx := context.Background()
	_ = w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: "etl"}, &etl)
	etl.Spec.Identity.ClientID = ""
	if err := w.client.Update(ctx, &etl); err != nil {
		t.Fatal(err)
	}
	if rec := w.call(http.MethodGet, "/v1/bootstrap", etlToken, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a document the node would refuse: status %d, want 503", rec.Code)
	}
	if len(w.recorded) != 1 || w.recorded[0].Kind != "node.bootstrap" || w.recorded[0].Outcome != audit.Failed ||
		w.recorded[0].Group != "etl" {
		t.Errorf("a document not made is recorded: %+v", w.recorded)
	}
}

// TestReviewCache: a node's heartbeats cost one review a minute, not one each - the pod chain is still read each time
func TestReviewCache(t *testing.T) {
	w := newWorld(t)
	for i := 0; i < 3; i++ {
		if rec := w.call(http.MethodGet, "/v1/bootstrap", etlToken, ""); rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
	}
	if w.reviewer.calls != 1 {
		t.Errorf("%d reviews for three calls within a minute, want 1", w.reviewer.calls)
	}
	w.now = w.now.Add(ReviewCacheFor + time.Second)
	_ = w.call(http.MethodGet, "/v1/bootstrap", etlToken, "")
	if w.reviewer.calls != 2 {
		t.Errorf("%d reviews after the cache expired, want 2", w.reviewer.calls)
	}
	// a cached review does not keep a deleted pod in: the pod is read every time
	var pod corev1.Pod
	ctx := context.Background()
	_ = w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: "hugr-node-etl-7f9c-x2k8p"}, &pod)
	_ = w.client.Delete(ctx, &pod)
	if rec := w.call(http.MethodGet, "/v1/bootstrap", etlToken, ""); rec.Code != http.StatusForbidden {
		t.Errorf("a deleted pod's cached token: status %d, want 403", rec.Code)
	}
}

// TestReplicaSetOfAnotherUID: the pod's ownerReference names the ReplicaSet by name and uid - a ReplicaSet recreated
// under that name is not the one the pod was made by
func TestReplicaSetOfAnotherUID(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	var pod corev1.Pod
	_ = w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: "hugr-node-etl-7f9c-x2k8p"}, &pod)
	pod.OwnerReferences[0].UID = "an-old-replicaset"
	if err := w.client.Update(ctx, &pod); err != nil {
		t.Fatal(err)
	}
	if rec := w.call(http.MethodGet, "/v1/bootstrap", etlToken, ""); rec.Code != http.StatusForbidden {
		t.Errorf("a ReplicaSet of another uid: status %d, want 403", rec.Code)
	}
}

// TestForeignLeaseIsNotTaken: a Lease named like the pod that the operator did not write for it (the leader
// election's, anyone's) is never renewed by a heartbeat
func TestForeignLeaseIsNotTaken(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	holder := "someone"
	foreign := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: "hugr-node-etl-7f9c-x2k8p", Namespace: "hugr"},
		Spec: coordinationv1.LeaseSpec{HolderIdentity: &holder}}
	if err := w.client.Create(ctx, foreign); err != nil {
		t.Fatal(err)
	}
	if rec := w.call(http.MethodPost, "/v1/heartbeat", etlToken, beat); rec.Code != http.StatusConflict {
		t.Errorf("a heartbeat over a foreign Lease: status %d, want 409", rec.Code)
	}
	var lease coordinationv1.Lease
	_ = w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: "hugr-node-etl-7f9c-x2k8p"}, &lease)
	if *lease.Spec.HolderIdentity != "someone" {
		t.Errorf("the foreign Lease was taken: holder %q", *lease.Spec.HolderIdentity)
	}
}

// spec 008: the rollout's canary - a pod of the canary group made from the target image - is told to migrate the
// catalog; no other pod is, and no pod once the canary phase is over
func TestBootstrapCanaryMigrates(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	set := func(podImage, phase, group string, migrate bool) {
		t.Helper()
		var platform v1alpha1.HugrPlatform
		if err := w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: "hugr"}, &platform); err != nil {
			t.Fatal(err)
		}
		platform.Spec.Node.Image = "img2"
		platform.Status.Upgrade = &v1alpha1.UpgradeStatus{From: "img", To: "img2", Phase: phase, Group: group,
			Migrate: migrate}
		if err := w.client.Update(ctx, &platform); err != nil {
			t.Fatal(err)
		}
		var pod corev1.Pod
		if err := w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: "hugr-node-etl-7f9c-x2k8p"}, &pod); err != nil {
			t.Fatal(err)
		}
		pod.Spec.Containers = []corev1.Container{{Name: build.NodeName, Image: podImage}}
		if err := w.client.Update(ctx, &pod); err != nil {
			t.Fatal(err)
		}
	}
	migrates := func() bool {
		t.Helper()
		rec := w.call(http.MethodGet, "/v1/bootstrap", etlToken, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		var doc nodeproto.Document
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Catalog.Migrate
	}
	set("img2", "Canary", "etl", true)
	if !migrates() {
		t.Error("the canary's new pod is not told to migrate")
	}
	cases := map[string]func(){
		"an old pod of the canary group":  func() { set("img", "Canary", "etl", true) },
		"a pod of another group":          func() { set("img2", "Canary", "bi", true) },
		"after the canary":                func() { set("img2", "Groups", "etl", true) },
		"a rollout that does not migrate": func() { set("img2", "Canary", "etl", false) },
		"a blocked rollout's canary":      func() { set("img2", "Blocked", "etl", true) },
	}
	for name, setUp := range cases {
		setUp()
		if migrates() {
			t.Errorf("%s is told to migrate", name)
		}
	}
}

// TestHeartbeatAnswersTheScaleDown (spec 011): the node whose pod the autoscaler marked hears {"drain": "scale-down"}
// in its heartbeat's answer; once unmarked, 204 again (hugr-node spec 045 resumes it)
func TestHeartbeatAnswersTheScaleDown(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	var pod corev1.Pod
	key := types.NamespacedName{Namespace: "hugr", Name: "hugr-node-etl-7f9c-x2k8p"}
	if err := w.client.Get(ctx, key, &pod); err != nil {
		t.Fatal(err)
	}
	pod.Annotations = map[string]string{nodeproto.AnnotationScaleDown: nodeproto.ScaleDownDrain}
	if err := w.client.Update(ctx, &pod); err != nil {
		t.Fatal(err)
	}
	rec := w.call(http.MethodPost, "/v1/heartbeat", etlToken, beat)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"drain":"scale-down"`) ||
		rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("the marked node's heartbeat: %d %q", rec.Code, rec.Body)
	}
	_ = w.client.Get(ctx, key, &pod)
	delete(pod.Annotations, nodeproto.AnnotationScaleDown)
	_ = w.client.Update(ctx, &pod)
	if rec := w.call(http.MethodPost, "/v1/heartbeat", etlToken, beat); rec.Code != http.StatusNoContent {
		t.Errorf("unmarked: %d %q", rec.Code, rec.Body)
	}
}

// spec 021: the extension routes - a token refused before anything, an untrusted source refused before the store is
// asked, a conflict answered with what the set holds, present answered from the set, the views read the platform
func TestExtensionRoutes(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	store := &extstore.Store{Root: t.TempDir()}
	set, err := store.CreateSet("v2.0.1", "", "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(set.ID, extstore.Entry{Name: "spatial", Platform: "linux_amd64", Source: "core",
		FooterVersion: "1.4.0", SignedBy: "sha256:k"}, make([]byte, 600)); err != nil {
		t.Fatal(err)
	}
	w.server.Store = &storeop.Service{Store: store, Reader: w.client,
		Tresor: func(context.Context, *v1alpha1.HugrPlatform) (*tresor.Client, error) {
			return nil, errors.New("tresor is not reached in this test")
		}}
	var p v1alpha1.HugrPlatform
	_ = w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: "hugr"}, &p)
	p.Spec.Extensions.Sources = []v1alpha1.ExtensionSourceSpec{{Name: "core"}, {Name: "kista", URL: "https://k", Auth: "kista-token"}}
	if err := w.client.Update(ctx, &p); err != nil {
		t.Fatal(err)
	}
	var pod corev1.Pod
	_ = w.client.Get(ctx, types.NamespacedName{Namespace: "hugr", Name: "hugr-node-etl-7f9c-x2k8p"}, &pod)
	pod.Annotations = map[string]string{build.AnnotationExtensionSet: set.ID}
	if err := w.client.Update(ctx, &pod); err != nil {
		t.Fatal(err)
	}
	ask := func(token, body string) *httptest.ResponseRecorder {
		return w.call(http.MethodPost, "/v1/extensions", token, body)
	}
	body := func(name, source, version string) string {
		return `{"name": "` + name + `", "source": "` + source + `", "version": "` + version +
			`", "update": false, "duckdb": "v2.0.1", "platform": "linux_amd64"}`
	}
	if rec := ask(jwt("unknown"), body("spatial", "core", "")); rec.Code != http.StatusForbidden {
		t.Errorf("a refused token: %d", rec.Code)
	}
	if rec := ask(etlToken, body("spatial", "elsewhere", "")); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "does not trust the source elsewhere") {
		t.Errorf("an untrusted source: %d %s", rec.Code, rec.Body)
	}
	rec := ask(etlToken, body("spatial", "core", ""))
	var answer EnsureAnswer
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &answer) != nil || answer.Set != set.ID ||
		answer.NextStart {
		t.Errorf("present: %d %s", rec.Code, rec.Body)
	}
	if rec := ask(etlToken, body("spatial", "kista", "")); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), "holds spatial from core at 1.4.0") {
		t.Errorf("a conflict: %d %s", rec.Code, rec.Body)
	}
	if rec := ask(etlToken, `{"name": "../x"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("a malformed ask: %d", rec.Code)
	}
	if rec := ask(etlToken, body("postgres_scanner", "core", "")); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a fetch while tresor is down: %d %s", rec.Code, rec.Body)
	}
	var ensures []audit.Event
	for _, e := range w.recorded {
		if e.Kind == "extension.ensure" {
			ensures = append(ensures, e)
		}
	}
	if len(ensures) != 3 { // untrusted, conflict, unavailable - never "present"
		t.Errorf("extension.ensure records: %+v", ensures)
	}

	rec = w.call(http.MethodGet, "/v1/extensions/sources", etlToken, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"kista"`) ||
		!strings.Contains(rec.Body.String(), `"auth":"kista-token"`) || !strings.Contains(rec.Body.String(),
		`"url":"`+extstore.CoreURL+`"`) {
		t.Errorf("the sources: %d %s", rec.Code, rec.Body)
	}
	rec = w.call(http.MethodGet, "/v1/extensions/store", etlToken, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"set":"`+set.ID+`"`) ||
		!strings.Contains(rec.Body.String(), `"footer_version":"1.4.0"`) {
		t.Errorf("the store: %d %s", rec.Code, rec.Body)
	}
	if rec := w.call(http.MethodGet, "/v1/extensions/store", "", ""); rec.Code != http.StatusForbidden {
		t.Errorf("the store without a token: %d", rec.Code)
	}
}

// spec 023: a node reports its policy write and long-polls the platform's notices, by its pod's token
func TestPolicyNoticeRoutes(t *testing.T) {
	w := newWorld(t)
	// without a relay, both routes answer 503
	if rec := w.call(http.MethodPost, "/v1/policy-written", etlToken, `{"version":1}`); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no relay, report: %d", rec.Code)
	}
	w.server.Notices = &notices.Relay{Reader: w.client, Writer: w.client, Namespace: "hugr", Log: logr.Discard(),
		Window: 20 * time.Millisecond}
	w.server.NoticeWait = 150 * time.Millisecond
	for _, c := range []struct{ method, path, token, body string }{
		{http.MethodPost, "/v1/policy-written", "", `{"version":1}`},
		{http.MethodPost, "/v1/policy-written", jwt("unknown"), `{"version":1}`},
		{http.MethodGet, "/v1/policy-notices", "", ""},
		{http.MethodGet, "/v1/policy-notices?after=0", jwt("unknown"), ""},
	} {
		if rec := w.call(c.method, c.path, c.token, c.body); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without a node's token: %d, want 403", c.method, c.path, rec.Code)
		}
	}
	for _, body := range []string{"", "{}", `{"version":"7"}`, `{"version":1.5}`, "not json"} {
		if rec := w.call(http.MethodPost, "/v1/policy-written", etlToken, body); rec.Code != http.StatusBadRequest {
			t.Errorf("report %q: %d, want 400", body, rec.Code)
		}
	}
	if rec := w.call(http.MethodGet, "/v1/policy-written", etlToken, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET report: %d", rec.Code)
	}
	if rec := w.call(http.MethodGet, "/v1/policy-notices?after=x", etlToken, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("after=x: %d", rec.Code)
	}
	// the first poll, without after: the current notice at once - none yet, "something may have changed"
	rec := w.call(http.MethodGet, "/v1/policy-notices", etlToken, "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"seq":0,"version":-1}` {
		t.Errorf("first poll: %d %s", rec.Code, rec.Body.String())
	}
	// nothing new: 204 when the wait is up
	if rec := w.call(http.MethodGet, "/v1/policy-notices?after=0", etlToken, ""); rec.Code != http.StatusNoContent {
		t.Errorf("poll with no notice: %d, want 204", rec.Code)
	}
	if rec := w.call(http.MethodPost, "/v1/policy-written", etlToken, `{"version":42}`); rec.Code != http.StatusNoContent {
		t.Fatalf("report: %d %s", rec.Code, rec.Body.String())
	}
	var answer notices.Notice
	eventually := time.Now().Add(2 * time.Second)
	for time.Now().Before(eventually) {
		rec = w.call(http.MethodGet, "/v1/policy-notices?after=0", etlToken, "")
		if rec.Code == http.StatusOK {
			break
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || answer != (notices.Notice{Seq: 1, Version: 42}) {
		t.Errorf("poll after the report: %d %s", rec.Code, rec.Body.String())
	}
	// no record per notice (spec 023): acl's own event records the write
	for _, e := range w.recorded {
		if strings.HasPrefix(e.Kind, "policy") {
			t.Errorf("a notice recorded: %+v", e)
		}
	}
}
