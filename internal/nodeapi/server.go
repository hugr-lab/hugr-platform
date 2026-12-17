package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-logr/logr"
	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/build"
	"github.com/hugr-lab/hugr-platform/internal/notices"
	"github.com/hugr-lab/hugr-platform/internal/storeop"
	"github.com/hugr-lab/hugr-platform/internal/upgrade"
	"github.com/hugr-lab/hugr-platform/pkg/nodeproto"
)

// Server answers the nodes.
type Server struct {
	Auth *Authenticator
	// Leases reads (from the cache) and writes the pods' Leases; Direct reads them from the API server.
	Leases client.Client
	Direct client.Reader
	Log    logr.Logger
	Now    func() time.Time
	// Audit records the refusals and the documents not made (spec 022); a heartbeat or a bootstrap that succeeds
	// is not recorded. Nil records nothing.
	Audit *audit.Auditor
	// Store is the extension store the nodes ask (spec 021); nil answers 503.
	Store *storeop.Service
	// Notices relays the nodes' policy-write notices (spec 023); nil answers 503. NoticeWait bounds a long poll
	// (0: NoticeWait).
	Notices    *notices.Relay
	NoticeWait time.Duration
}

// Handler of the node API, health included.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/bootstrap", s.bootstrap)
	mux.HandleFunc("/v1/heartbeat", s.heartbeat)
	mux.HandleFunc("/v1/extensions", s.ensure)
	mux.HandleFunc("/v1/extensions/sources", s.sources)
	mux.HandleFunc("/v1/extensions/store", s.store)
	mux.HandleFunc("/v1/policy-written", s.policyWritten)
	mux.HandleFunc("/v1/policy-notices", s.policyNotices)
	// unauthenticated, and nothing about the fleet
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	mux.HandleFunc("/healthz", ok)
	mux.HandleFunc("/readyz", ok)
	return mux
}

func (s *Server) node(w http.ResponseWriter, r *http.Request) *Node {
	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found {
		token = ""
	}
	node, err := s.Auth.Authenticate(r.Context(), strings.TrimSpace(token))
	if err == nil {
		return node
	}
	var refusal *Refusal
	if errors.As(err, &refusal) {
		logger := s.Log
		if refusal.Account == "" {
			logger = s.Log.V(1) // no account: a garbage bearer - not every one of a flood is worth a line
		}
		logger.Info("node refused", "path", r.URL.Path, "reason", refusal.Reason, "account", refusal.Account,
			"pod", refusal.Pod)
		if refusal.Account != "" {
			// a bearer that names no account is no node's: not every one of a flood is a record
			subject := refusal.Pod
			if subject == "" {
				subject = refusal.Account
			}
			s.Audit.Emit(r.Context(), audit.Event{Kind: "node.refused", Outcome: audit.Refused, ReasonCode: "token",
				Reason: refusal.Reason, Actor: audit.Node, Subject: subject, Via: audit.ViaNodeAPI, Pod: refusal.Pod,
				Attrs: []audit.Attr{audit.String("hugr.path", r.URL.Path)}})
		}
		http.Error(w, "forbidden", http.StatusForbidden)
		return nil
	}
	s.Log.Error(err, "node not checked", "path", r.URL.Path)
	http.Error(w, "the orchestrator cannot check the token now", http.StatusServiceUnavailable)
	return nil
}

// bootstrap answers a pod its group's document: pointers and names only.
func (s *Server) bootstrap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	node := s.node(w, r)
	if node == nil {
		return
	}
	var groups []v1alpha1.HugrNodeGroup
	if node.Platform.Spec.FirstPolicy != nil {
		// spec 005: the first policy names the namespace's groups, so a node of any of them may write it
		var list v1alpha1.HugrNodeGroupList
		if err := s.Auth.Reader.List(r.Context(), &list, client.InNamespace(node.Platform.Namespace)); err != nil {
			s.Log.Error(err, "groups not listed for the first policy", "pod", node.Pod.Name)
			http.Error(w, "the orchestrator cannot read the platform now", http.StatusServiceUnavailable)
			return
		}
		groups = list.Items
	}
	release := upgrade.Release(build.NodeImage(&node.Pod.Spec), node.Pod.Annotations[build.AnnotationExtensionSet])
	// spec 026: one pod prepares the catalog; another that would open it waits for it (hugr-node spec 059 retries)
	turn, err := s.catalogTurn(r.Context(), node, release)
	if err != nil {
		s.Log.Error(err, "the catalog's turn not decided", "pod", node.Pod.Name)
		http.Error(w, "the orchestrator cannot read the platform now", http.StatusServiceUnavailable)
		return
	}
	if turn.Wait != "" {
		s.Log.V(1).Info("bootstrap held: the catalog is being prepared", "pod", node.Pod.Name, "by", turn.Wait)
		w.Header().Set("Retry-After", strconv.Itoa(CatalogRetryAfter))
		http.Error(w, "the catalog is being prepared by "+turn.Wait, http.StatusServiceUnavailable)
		return
	}
	document, err := NodeDocument(node.Platform, node.Group, groups, node.Pod.Name, release,
		build.HeartbeatSeconds(node.Platform, node.Pod.Annotations), turn)
	if err != nil {
		// the installation is incomplete: the node would refuse the document, so it is not served
		s.Log.Info("bootstrap document incomplete", "group", node.Group.Name, "pod", node.Pod.Name, "reason", err.Error())
		s.Audit.Emit(r.Context(), audit.Event{Kind: "node.bootstrap", Outcome: audit.Failed, ReasonCode: "incomplete",
			Reason: "the platform's configuration is incomplete", Actor: audit.Node, Subject: node.Pod.Name,
			Via: audit.ViaNodeAPI, Group: node.Group.Name, Pod: node.Pod.Name})
		http.Error(w, "the platform's configuration is incomplete", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(document)
}

// NodeDocument is what a pod of the group is served (spec 001, hugr-node spec 010), made from the pod's release (its
// image and set) and its turn (spec 026): the one pod named initializes the catalog and alone carries the first
// policy, which names the namespace's groups (spec 005); the one named of the canary group migrates it (spec 008) -
// or why it is refused: a document the node would refuse is never served. The console shows the same (spec 010).
func NodeDocument(platform *v1alpha1.HugrPlatform, group *v1alpha1.HugrNodeGroup, groups []v1alpha1.HugrNodeGroup,
	pod, release string, interval int32, turn CatalogTurn) (nodeproto.Document, error) {
	document := build.Document(platform, group, pod, interval)
	document.Catalog.Migrate = turn.Migrate
	document.Catalog.Initialize = turn.Initialize
	if platform.Spec.FirstPolicy != nil {
		// judged for every pod - a first policy no node could write is the platform's misconfiguration, shown and
		// refused alike - and carried by the one that initializes
		policy, err := build.FirstPolicy(platform, groups)
		if err != nil {
			return document, err
		}
		if turn.Initialize {
			document.FirstPolicy = policy
		}
	}
	return document, document.Validate()
}

// heartbeat keeps a pod's report as its Lease: renewed, with a summary in its annotations.
func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	node := s.node(w, r)
	if node == nil {
		return
	}
	report, load, err := nodeproto.ReadReport(r.Body, node.Pod.Name)
	switch {
	case errors.Is(err, nodeproto.ErrForeignNode):
		s.Log.Info("heartbeat for another node refused", "pod", node.Pod.Name)
		s.Audit.Emit(r.Context(), audit.Event{Kind: "node.refused", Outcome: audit.Refused, ReasonCode: "foreign",
			Reason: "a node speaks only for itself", Actor: audit.Node, Subject: node.Pod.Name, Via: audit.ViaNodeAPI,
			Group: node.Group.Name, Pod: node.Pod.Name, Attrs: []audit.Attr{audit.String("hugr.path", r.URL.Path)}})
		http.Error(w, "a node speaks only for itself", http.StatusConflict)
		return
	case errors.Is(err, nodeproto.ErrTooLarge):
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// the pod's own interval, the one its document gave it
	interval := time.Duration(build.HeartbeatSeconds(node.Platform, node.Pod.Annotations)) * time.Second
	summary := nodeproto.SummaryOf(report, load).Placed(node.Group.EffectiveResourceGroup())
	err = s.renew(r.Context(), node, summary, 3*interval)
	if errors.Is(err, errForeignLease) {
		s.Log.Info("a Lease named like the pod is not its own", "pod", node.Pod.Name)
		http.Error(w, "a Lease of this name is not the node's", http.StatusConflict)
		return
	}
	if err != nil {
		s.Log.Error(err, "lease not renewed", "pod", node.Pod.Name)
		http.Error(w, "the orchestrator cannot keep the report now", http.StatusServiceUnavailable)
		return
	}
	// spec 026: the catalog's preparer renews its turn, and ends it once it reports the catalog ready
	s.catalogHeard(r.Context(), node, summary)
	// spec 011: the node the autoscaler drains for a scale-down hears it here (hugr-node spec 045)
	if node.Pod.Annotations[nodeproto.AnnotationScaleDown] == nodeproto.ScaleDownDrain {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(nodeproto.HeartbeatAnswer{Drain: "scale-down"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// errForeignLease: a Lease of the pod's name that the operator did not write for this pod (the leader election's, one
// someone else keeps) - never taken over
var errForeignLease = errors.New("a Lease named like the pod is not its own")

// renew the pod's Lease: named after the pod, owned by it (it goes with the pod), held by it for 3 intervals.
func (s *Server) renew(ctx context.Context, node *Node, summary nodeproto.Summary, duration time.Duration) error {
	now := metav1.NewMicroTime(s.now())
	seconds := int32(duration / time.Second)
	key := types.NamespacedName{Namespace: node.Pod.Namespace, Name: node.Pod.Name}
	// a create racing another replica's is an AlreadyExists: read it and update instead
	retriable := func(err error) bool { return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) }
	attempt := 0
	return retry.OnError(retry.DefaultRetry, retriable, func() error {
		// the operator's cache first (it watches the Leases); after a conflict, the API server's
		reader := client.Reader(s.Leases)
		if attempt > 0 {
			reader = s.Direct
		}
		attempt++
		var lease coordinationv1.Lease
		err := reader.Get(ctx, key, &lease)
		if apierrors.IsNotFound(err) {
			lease = coordinationv1.Lease{
				ObjectMeta: metav1.ObjectMeta{
					Name: key.Name, Namespace: key.Namespace,
					Labels:      map[string]string{build.LabelGroup: node.Group.Name, build.LabelManagedBy: build.ManagedBy},
					Annotations: summary.Annotations(),
					OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: node.Pod.Name,
						UID: node.Pod.UID}},
				},
				Spec: coordinationv1.LeaseSpec{HolderIdentity: &key.Name, LeaseDurationSeconds: &seconds,
					AcquireTime: &now, RenewTime: &now},
			}
			return s.Leases.Create(ctx, &lease)
		}
		if err != nil {
			return err
		}
		if lease.Labels[build.LabelManagedBy] != build.ManagedBy || !ownedBy(&lease, node.Pod.UID) {
			return errForeignLease
		}
		if lease.Annotations == nil {
			lease.Annotations = map[string]string{}
		}
		written := summary.Annotations()
		for k, v := range written {
			lease.Annotations[k] = v
		}
		// what this report leaves out goes: a key never outlives the report that wrote it
		for _, k := range nodeproto.ReportedKeys {
			if _, ok := written[k]; !ok {
				delete(lease.Annotations, k)
			}
		}
		lease.Spec.HolderIdentity = &key.Name
		lease.Spec.LeaseDurationSeconds = &seconds
		lease.Spec.RenewTime = &now
		return s.Leases.Update(ctx, &lease)
	})
}

func ownedBy(lease *coordinationv1.Lease, uid types.UID) bool {
	for _, ref := range lease.OwnerReferences {
		if ref.Kind == "Pod" && ref.UID == uid {
			return true
		}
	}
	return false
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
