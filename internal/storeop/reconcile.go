package storeop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/build"
	"github.com/hugr-lab/hugr-platform/internal/extstore"
	"github.com/hugr-lab/hugr-platform/internal/tresor"
)

// Every is how often the leader looks at the store: the keys tresor computes expire within about a minute.
const Every = 15 * time.Second

// unusedFor is how long a set no one uses is kept before it is removed (a group's pods may still be starting on it).
const unusedFor = 10 * time.Minute

// Reconciler keeps a platform's store, on the leader.
type Reconciler struct {
	client.Client
	Service *Service
}

// +kubebuilder:rbac:groups=platform.hugr.io,resources=hugrplatforms,verbs=get;list;watch
// +kubebuilder:rbac:groups=platform.hugr.io,resources=hugrplatforms/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch

// Reconcile one platform's store.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var p v1alpha1.HugrPlatform
	if err := r.Get(ctx, req.NamespacedName, &p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if p.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	before := p.Status.Extensions
	status := before.DeepCopy()
	if status == nil {
		status = &v1alpha1.ExtensionsStatus{}
	}
	reason := r.keep(ctx, &p, status)
	status.Reason = reason
	if !equality.Semantic.DeepEqual(before, status) {
		original := p.DeepCopy()
		p.Status.Extensions = status
		if err := r.Status().Patch(ctx, &p, client.MergeFrom(original)); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
	}
	return ctrl.Result{RequeueAfter: Every}, nil
}

// keep the store one step: the keys, the target set, the sources' state, the sets no one uses. The reason it could
// not, or "".
func (r *Reconciler) keep(ctx context.Context, p *v1alpha1.HugrPlatform, status *v1alpha1.ExtensionsStatus) string {
	s := r.Service
	s.init()
	duckdb := p.Spec.Node.DuckDBVersion
	if duckdb == "" {
		return "spec.node.duckdbVersion names the duckdb the store is filled for"
	}
	tc, err := s.Tresor(ctx, p)
	if err != nil {
		return "tresor: " + err.Error()
	}
	inUse, err := s.SetsInUse(ctx, p)
	if err != nil {
		return "the sets in use cannot be read: " + err.Error()
	}
	if why := r.keys(ctx, p, tc, status, inUse); why != "" {
		return why
	}
	env, err := s.Env(ctx, p)
	if err != nil {
		return err.Error()
	}
	env.Signer = &signer{svc: s, tresor: tc, platform: p, key: status.Signing}
	why := r.target(ctx, p, env, status, duckdb, inUse)
	if why == "" {
		status.ObservedGeneration = p.Generation
	}
	// the sources' state after the fetches, so their last fetch is this look's
	r.sources(ctx, p, tc, status)
	if why != "" {
		return why
	}
	r.collect(ctx, p, status, inUse)
	return ""
}

// keys reads the signing secrets' public keys, writes the discovery document (with the keys a set in use still
// needs), and chooses the key that signs: the newest every group trusts.
func (r *Reconciler) keys(ctx context.Context, p *v1alpha1.HugrPlatform, tc *tresor.Client,
	status *v1alpha1.ExtensionsStatus, inUse map[string]bool) string {
	s := r.Service
	seen := map[string]v1alpha1.ExtensionKeyStatus{}
	for _, k := range status.Keys {
		seen[k.Fingerprint] = k
	}
	current := map[string]extstore.Key{} // in tresor now: what may sign
	var failures []string
	for _, secret := range Signing(p) {
		keys, err := s.SigningKeys(ctx, tc, secret)
		if err != nil {
			failures = append(failures, describe(err, secret, p).Error())
			continue
		}
		for _, k := range keys {
			current[k.Fingerprint] = k
			if _, ok := seen[k.Fingerprint]; !ok {
				seen[k.Fingerprint] = v1alpha1.ExtensionKeyStatus{Fingerprint: k.Fingerprint, Secret: secret,
					FirstSeen: metav1.NewTime(s.now().UTC())}
				s.Audit.Emit(ctx, audit.Event{Kind: "extension.key", Reason: "a new signing key", Actor: audit.Orchestrator,
					Attrs: []audit.Attr{audit.String("hugr.key", k.Fingerprint), audit.String("hugr.secret", secret)}})
			}
		}
	}
	if len(current) == 0 {
		// nothing signs: the discovery document stays as it is, so what the store holds keeps loading
		return "no signing key is readable in tresor: " + strings.Join(failures, "; ")
	}
	// the keys the sets in use were signed with stay listed, read from the document as it is, even once tresor no
	// longer has them (a secret deleted too early): the sets already signed still load
	needed := map[string]bool{}
	for id := range inUse {
		entries, _ := s.Store.Entries(id)
		for _, e := range entries {
			needed[e.SignedBy] = true
		}
	}
	listed := map[string]extstore.Key{}
	for fp, k := range current {
		listed[fp] = k
	}
	var cm corev1.ConfigMap
	err := r.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: build.DiscoveryConfigMap}, &cm)
	if err != nil && !apierrors.IsNotFound(err) {
		return "the discovery document cannot be read: " + err.Error()
	}
	for _, k := range documentKeys(&cm) {
		if needed[k.Fingerprint] {
			listed[k.Fingerprint] = k
		}
	}
	// the order: as first seen, so the document changes only when a key comes or goes
	order := make([]string, 0, len(listed))
	for fp := range listed {
		order = append(order, fp)
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := seen[order[i]].FirstSeen.Time, seen[order[j]].FirstSeen.Time
		if !a.Equal(b) {
			return a.Before(b)
		}
		return order[i] < order[j]
	})
	if err := r.writeDocument(ctx, p, &cm, order, listed); err != nil {
		return "the discovery document cannot be written: " + err.Error()
	}

	// the key that signs: the newest in tresor that every group's pods trust (their template lists the keys)
	trusted, err := r.groupsTrust(ctx, p.Namespace)
	if err != nil {
		return "the groups' keys cannot be read: " + err.Error()
	}
	signing := ""
	for i := len(order) - 1; i >= 0; i-- {
		fp := order[i]
		if _, ok := current[fp]; !ok {
			continue
		}
		if every(trusted, fp) {
			signing = fp
			break
		}
	}
	if signing != status.Signing && signing != "" {
		s.Audit.Emit(ctx, audit.Event{Kind: "extension.key", Reason: "the signing moved to a key every group trusts",
			Actor: audit.Orchestrator, Attrs: []audit.Attr{audit.String("hugr.key", signing),
				audit.String("hugr.from", status.Signing)}})
	}
	status.Signing = signing
	var keys []v1alpha1.ExtensionKeyStatus
	for _, fp := range order {
		k := seen[fp]
		retirable := !needed[fp] && fp != signing
		if retirable && !k.Retirable {
			s.Audit.Emit(ctx, audit.Event{Kind: "extension.key", Reason: "no set in use needs the key any more",
				Actor: audit.Orchestrator, Attrs: []audit.Attr{audit.String("hugr.key", fp)}})
		}
		k.Retirable = retirable
		keys = append(keys, k)
	}
	status.Keys = keys
	if signing == "" {
		return "no signing key is one every group trusts yet"
	}
	return ""
}

func every(trusted [][]string, fp string) bool {
	for _, t := range trusted {
		if !slices.Contains(t, fp) {
			return false
		}
	}
	return true
}

// groupsTrust are the keys each group's Deployment lists (a group with no Deployment trusts what it will be given)
func (r *Reconciler) groupsTrust(ctx context.Context, namespace string) ([][]string, error) {
	templates, err := r.Service.templates(ctx, namespace)
	if err != nil {
		return nil, err
	}
	var out [][]string
	for _, t := range templates {
		// a Deployment from before the store trusts none of its keys yet: it takes the current ones when it rolls
		if keys := t.Annotations[build.AnnotationExtensionKeys]; keys != "" {
			out = append(out, strings.Split(keys, ","))
		}
	}
	return out, nil
}

// templates of the groups' Deployments
func (s *Service) templates(ctx context.Context, namespace string) ([]corev1.PodTemplateSpec, error) {
	var list appsv1.DeploymentList
	if err := s.Reader.List(ctx, &list, client.InNamespace(namespace), client.HasLabels{build.LabelGroup}); err != nil {
		return nil, err
	}
	var out []corev1.PodTemplateSpec
	for _, d := range list.Items {
		out = append(out, d.Spec.Template)
	}
	return out, nil
}

// discovery is duckdb's discovery document
type discovery struct {
	Version       int      `json:"version"`
	SignatureKeys []string `json:"signature_keys"`
}

func documentKeys(cm *corev1.ConfigMap) []extstore.Key {
	var doc discovery
	if json.Unmarshal([]byte(cm.Data[build.DiscoveryKey]), &doc) != nil {
		return nil
	}
	keys, _ := extstore.ParseKeys(doc.SignatureKeys)
	return keys
}

// writeDocument writes the discovery ConfigMap when its keys change: the document a node pins at its start, and the
// keys' fingerprints the pod templates carry.
func (r *Reconciler) writeDocument(ctx context.Context, p *v1alpha1.HugrPlatform, cm *corev1.ConfigMap,
	order []string, keys map[string]extstore.Key) error {
	doc := discovery{Version: 1}
	for _, fp := range order {
		doc.SignatureKeys = append(doc.SignatureKeys, keys[fp].Base64())
	}
	data, _ := json.Marshal(doc)
	want := map[string]string{build.DiscoveryKey: string(data), build.DiscoveryFingerprints: strings.Join(order, ",")}
	if cm.Name != "" && equality.Semantic.DeepEqual(cm.Data, want) {
		return nil
	}
	if cm.Name == "" {
		cm.ObjectMeta = metav1.ObjectMeta{Name: build.DiscoveryConfigMap, Namespace: p.Namespace,
			Labels: map[string]string{build.LabelManagedBy: build.ManagedBy}}
		if err := controllerutil.SetControllerReference(p, cm, r.Scheme()); err != nil {
			return err
		}
		cm.Data = want
		return r.Create(ctx, cm)
	}
	cm.Data = want
	return r.Update(ctx, cm)
}

// sources records each source's state: its credential usable or why not, and its last fetch. A change of the sources
// is recorded where it is made: extension.source by the console, resource.change through the API.
func (r *Reconciler) sources(ctx context.Context, p *v1alpha1.HugrPlatform, tc *tresor.Client,
	status *v1alpha1.ExtensionsStatus) {
	old := map[string]v1alpha1.ExtensionSourceStatus{}
	for _, s := range status.Sources {
		old[s.Name] = s
	}
	var out []v1alpha1.ExtensionSourceStatus
	for _, spec := range p.Spec.Extensions.Sources {
		st := old[spec.Name]
		st.Name = spec.Name
		st.URL, st.Keys, st.Auth = spec.URL, spec.Keys, spec.Auth
		state := "public"
		if spec.Auth != "" {
			_, err := tc.Secret(ctx, spec.Auth)
			switch {
			case err == nil:
				state = "usable"
			case errors.Is(err, tresor.ErrNotGranted):
				state = "not_granted"
			case errors.Is(err, tresor.ErrNotFound):
				state = "missing"
			default:
				state = st.AuthState // tresor down: as it was
			}
			if (state == "not_granted" || state == "missing") && st.AuthState != state {
				r.Service.Audit.Emit(ctx, audit.Event{Kind: "extension.source.unusable", Outcome: audit.Refused,
					Reason: describe(err, spec.Auth, p).Error(), Actor: audit.Orchestrator,
					Attrs: []audit.Attr{audit.String("hugr.source", spec.Name), audit.String("hugr.secret", spec.Auth)}})
			}
		}
		st.AuthState = state
		if f := r.Service.Store.LastFetch(spec.Name); f != nil {
			st.LastFetch = &v1alpha1.ExtensionFetchStatus{At: metav1.NewTime(f.At), Outcome: f.Outcome, Reason: f.Reason}
		}
		out = append(out, st)
	}
	status.Sources = out
}

// required are the entries the target set holds before any node starts: httpfs, hugr_node and the catalog's
// extensions, for every platform the store fills.
func required(p *v1alpha1.HugrPlatform, duckdb string) []extstore.Request {
	httpfs := p.Spec.Extensions.HTTPFS
	if httpfs.Source == "" {
		httpfs.Source = "core"
	}
	refs := []struct {
		name string
		ref  v1alpha1.ExtensionRef
	}{{"httpfs", httpfs}, {"hugr_node", p.Spec.Node.Extension}}
	for _, e := range p.Spec.Catalog.Extensions {
		refs = append(refs, struct {
			name string
			ref  v1alpha1.ExtensionRef
		}{e.Name, v1alpha1.ExtensionRef{Source: e.Source, Version: e.Version}})
	}
	var out []extstore.Request
	for _, platform := range Platforms(p) {
		for _, r := range refs {
			out = append(out, extstore.Request{Name: r.name, Source: r.ref.Source, Version: r.ref.Version,
				DuckDB: duckdb, Platform: platform, By: ByConfiguration})
		}
	}
	return out
}

// target fills the newest set with the required entries, and makes the next one for a replacement: a required
// entry of another source or version, an update a node asked for, the signing key's move.
func (r *Reconciler) target(ctx context.Context, p *v1alpha1.HugrPlatform, env extstore.Env,
	status *v1alpha1.ExtensionsStatus, duckdb string, inUse map[string]bool) string {
	s := r.Service
	target := status.Target
	if meta, err := s.Store.Set(target); target == "" || err != nil || meta.DuckDB != duckdb {
		target = ""
	}
	if target == "" {
		// the status may be one the cache has not caught up with (the set it named written a moment ago): the store's
		// newest set for this duckdb is the target, and a set is made only when it has none - two first sets would
		// roll the groups twice
		if sets, err := s.Store.Sets(); err == nil {
			for i := len(sets) - 1; i >= 0; i-- {
				if sets[i].DuckDB == duckdb {
					target = sets[i].ID
					status.Target = target
					break
				}
			}
		}
	}
	if target == "" {
		meta, err := s.Store.CreateSet(duckdb, "", "the store's first set for duckdb "+duckdb)
		if err != nil {
			return "the store cannot be written: " + err.Error()
		}
		r.recordSet(ctx, meta, "created")
		target = meta.ID
		status.Target = target
		inUse[target] = true
	}
	var missing []string
	var replace []extstore.Request
	for _, req := range required(p, duckdb) {
		have, err := s.Store.Entry(target, req.Platform, req.Name)
		if err != nil {
			return "the store cannot be read: " + err.Error()
		}
		if have != nil {
			if !have.Same(req.Source, req.Version) {
				replace = append(replace, req)
			}
			continue
		}
		res := s.ensureWith(ctx, p, env, req, target)
		if res.Outcome != extstore.Present && res.Outcome != extstore.Stored {
			missing = append(missing, fmt.Sprintf("%s for %s (%s)", req.Name, req.Platform, res.Reason))
		}
	}
	status.Missing = missing
	asked, err := s.Store.PendingUpdates(duckdb)
	if err != nil {
		return "the store's pending updates cannot be read: " + err.Error()
	}
	// a staged update is on the shared volume: it enters a set only when the platform's own key signed it as its
	// record says; another is dropped
	trusted := documentKeysOf(ctx, r.Client, p.Namespace)
	type staged struct {
		update extstore.Pending
		data   []byte
	}
	var pending []staged
	for _, pu := range asked {
		data, err := s.Store.Staged(pu)
		if fp, verr := extstore.Verify(data, trusted); err != nil || verr != nil || fp != pu.Entry.SignedBy {
			_ = s.Store.Done(pu)
			continue
		}
		pending = append(pending, staged{update: pu, data: data})
	}
	entries, _ := s.Store.Entries(target)
	resign := false
	for _, e := range entries {
		if e.SignedBy != status.Signing {
			resign = true
		}
	}
	if len(replace) == 0 && len(pending) == 0 && !resign {
		return ""
	}
	reasons := []string{}
	if len(replace) > 0 {
		reasons = append(reasons, "the configuration's entries changed")
	}
	if len(pending) > 0 {
		reasons = append(reasons, "an update asked for")
	}
	if resign {
		reasons = append(reasons, "the signing key moved")
	}
	next, err := s.Store.CreateSet(duckdb, target, strings.Join(reasons, "; "))
	if err != nil {
		return "the store cannot be written: " + err.Error()
	}
	for _, req := range replace {
		if err := s.Store.Drop(next.ID, req.Platform, req.Name); err != nil {
			return "the next set cannot be written: " + err.Error()
		}
		res := s.ensurer.Ensure(ctx, env, req, next.ID, nil)
		if res.Outcome != extstore.Stored && res.Outcome != extstore.Present {
			status.Missing = append(status.Missing, fmt.Sprintf("%s for %s (%s)", req.Name, req.Platform, res.Reason))
			return "the next set is not filled: " + res.Reason
		}
	}
	for _, pu := range pending {
		if err := s.Store.Put(next.ID, pu.update.Entry, pu.data); err != nil {
			return "the next set cannot be written: " + err.Error()
		}
	}
	if resign {
		if err := extstore.ResignSet(ctx, s.Store, env.Signer, next.ID, next.ID, trusted, status.Signing); err != nil {
			return "the next set cannot be re-signed: " + err.Error()
		}
	}
	for _, pu := range pending {
		_ = s.Store.Done(pu.update)
	}
	r.recordSet(ctx, next, "created")
	status.Target = next.ID
	inUse[next.ID] = true
	return ""
}

func documentKeysOf(ctx context.Context, c client.Client, namespace string) []extstore.Key {
	var cm corev1.ConfigMap
	if c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: build.DiscoveryConfigMap}, &cm) != nil {
		return nil
	}
	return documentKeys(&cm)
}

func (r *Reconciler) recordSet(ctx context.Context, meta extstore.SetMeta, what string) {
	r.Service.Audit.Emit(ctx, audit.Event{Kind: "extension.set", Reason: "a set " + what, Actor: audit.Orchestrator,
		Attrs: []audit.Attr{audit.String("hugr.set", meta.ID), audit.String("hugr.from", meta.From),
			audit.String("hugr.why", meta.Reason), audit.String("hugr.duckdb", meta.DuckDB)}})
}

// collect removes the sets no one uses, once they have been unused a while.
func (r *Reconciler) collect(ctx context.Context, p *v1alpha1.HugrPlatform, status *v1alpha1.ExtensionsStatus,
	inUse map[string]bool) {
	s := r.Service
	if up := p.Status.Upgrade; up != nil {
		for _, release := range []string{up.From, up.To} {
			if _, set, ok := strings.Cut(release, "#"); ok {
				inUse[set] = true
			}
		}
	}
	sets, err := s.Store.Sets()
	if err != nil {
		return
	}
	for _, meta := range sets {
		if inUse[meta.ID] || s.now().Sub(meta.Created) < unusedFor {
			continue
		}
		if err := s.Store.RemoveSet(meta.ID); err == nil {
			r.recordSet(ctx, meta, "removed")
		}
	}
}

// SetupWithManager registers the reconciler: the platform, and every Every after.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&v1alpha1.HugrPlatform{}).Named("extension-store").Complete(r)
}
