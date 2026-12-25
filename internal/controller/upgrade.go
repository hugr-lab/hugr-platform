package controller

import (
	"context"
	"errors"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/build"
	"github.com/hugr-lab/hugr-platform/internal/upgrade"
)

// UpgradeReconciler moves a platform's groups onto a new node image in order (spec 008): it reads what each group
// runs and writes the platform's status.image and status.upgrade. The group reconciler gives each group its image
// (upgrade.ReleaseFor), and the node API serves the canary its migration flag.
type UpgradeReconciler struct {
	client.Client
	Now func() time.Time
	// Audit records each phase the rollout enters (spec 022). Nil records nothing.
	Audit *audit.Auditor
}

// +kubebuilder:rbac:groups=platform.hugr.io,resources=hugrplatforms,verbs=get;list;watch
// +kubebuilder:rbac:groups=platform.hugr.io,resources=hugrplatforms/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch

// Reconcile one platform's rollout.
func (r *UpgradeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var platform v1alpha1.HugrPlatform
	if err := r.Get(ctx, req.NamespacedName, &platform); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if platform.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	if platform.Status.Extensions == nil || platform.Status.Extensions.Target == "" {
		// spec 021: nothing to roll before the store has its first set - a fresh install's release is decided with it
		return ctrl.Result{RequeueAfter: StatusEvery}, nil
	}
	groups, err := r.fleet(ctx, &platform)
	if err != nil {
		return ctrl.Result{}, err
	}
	release, up := upgrade.Decide(r.now(), upgrade.TargetOf(&platform), upgrade.StatusRelease(&platform),
		platform.Status.Upgrade, groups, StoreCheck(&platform))
	image, set := upgrade.SplitRelease(release)
	if image != platform.Status.Image || set != platform.Status.ExtensionSet ||
		!equality.Semantic.DeepEqual(up, platform.Status.Upgrade) {
		// the rollout's fields are this reconciler's alone: a merge patch of them, whatever else the status holds
		original := platform.DeepCopy()
		platform.Status.Image, platform.Status.ExtensionSet, platform.Status.Upgrade = image, set, up
		if err := r.Status().Patch(ctx, &platform, client.MergeFrom(original)); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		if e, ok := PhaseEvent(original.Status.Upgrade, up); ok {
			r.Audit.Emit(ctx, e)
		}
	}
	return ctrl.Result{RequeueAfter: StatusEvery}, nil
}

// PhaseEvent is the record of a rollout entering a phase (spec 022): a new phase, or a Blocked or Paused one whose
// reason changed. Blocked is a failure; the rest are done.
func PhaseEvent(before, after *v1alpha1.UpgradeStatus) (audit.Event, bool) {
	if after == nil {
		return audit.Event{}, false
	}
	if before != nil && before.Phase == after.Phase && before.To == after.To &&
		(before.Reason == after.Reason || (after.Phase != upgrade.PhaseBlocked && after.Phase != upgrade.PhasePaused)) {
		return audit.Event{}, false
	}
	e := audit.Event{Kind: "upgrade.phase", Actor: audit.Orchestrator, Reason: after.Reason, Group: after.Group,
		Attrs: []audit.Attr{audit.String("hugr.phase", after.Phase), audit.String("hugr.from", after.From),
			audit.String("hugr.to", after.To)}}
	if after.Phase == upgrade.PhaseBlocked {
		e.Outcome = audit.Failed
	}
	return e, true
}

// StoreCheck is the rollout's precondition under the extension store (spec 021): the target set holds every boot and
// catalog entry, fetched, verified and re-signed for the platforms the fleet runs. The leader fetches again at every
// look, so a set that lacks an entry waits (a source down, a release not published yet) - it does not block.
func StoreCheck(platform *v1alpha1.HugrPlatform) upgrade.Check {
	return func() (string, error) {
		ext := platform.Status.Extensions
		switch {
		case ext == nil || ext.Target == "":
			return "", errors.New("the extension store has no set yet")
		case ext.ObservedGeneration != platform.Generation:
			// a new release changes the image and hugr_node's version at once, and the store makes the set after: the
			// image must not roll with the set of the release before
			reason := "the extension store has not made the set of the platform's spec yet"
			if ext.Reason != "" {
				reason += ": " + ext.Reason
			}
			return "", errors.New(reason)
		case len(ext.Missing) > 0:
			return "", errors.New("the extension store's set " + ext.Target + " lacks " + strings.Join(ext.Missing, ", "))
		}
		return "", nil
	}
}

// fleet is the platform's groups as the rollout sees them: each one's release (its image and set) and its nodes'.
func (r *UpgradeReconciler) fleet(ctx context.Context, platform *v1alpha1.HugrPlatform) ([]upgrade.Group, error) {
	var groups v1alpha1.HugrNodeGroupList
	if err := r.List(ctx, &groups, client.InNamespace(platform.Namespace)); err != nil {
		return nil, err
	}
	var out []upgrade.Group
	now := r.now()
	defaultGroup := ""
	if platform.Spec.FirstPolicy != nil {
		defaultGroup = platform.Spec.FirstPolicy.DefaultGroup
	}
	for i := range groups.Items {
		group := &groups.Items[i]
		if group.Spec.Platform != platform.Name || group.DeletionTimestamp != nil {
			continue
		}
		g := upgrade.Group{Name: group.Name, Replicas: group.Spec.Replicas,
			Default: defaultGroup != "" && group.EffectiveResourceGroup() == defaultGroup}
		var deployment appsv1.Deployment
		err := r.Get(ctx, types.NamespacedName{Namespace: group.Namespace, Name: build.Name(group)}, &deployment)
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return nil, err
		default:
			g.Image = ReleaseOf(&deployment.Spec.Template)
			g.Rolled, g.Failed = DeploymentRolled(&deployment)
		}
		var pods corev1.PodList
		if err := r.List(ctx, &pods, client.InNamespace(group.Namespace),
			client.MatchingLabels(build.SelectorLabels(group))); err != nil {
			return nil, err
		}
		var leases coordinationv1.LeaseList
		if err := r.List(ctx, &leases, client.InNamespace(group.Namespace),
			client.MatchingLabels{build.LabelGroup: group.Name}); err != nil {
			return nil, err
		}
		byPod := map[string]*coordinationv1.Lease{}
		for j := range leases.Items {
			byPod[leases.Items[j].Name] = &leases.Items[j]
		}
		for j := range pods.Items {
			pod := &pods.Items[j]
			lease, ok := byPod[pod.Name]
			if pod.DeletionTimestamp != nil || !ok {
				continue
			}
			state := NodeStateOf(pod.Name, lease, now)
			if state.Lost {
				continue
			}
			s := state.Summary
			if s.GroupDefault && defaultGroup == "" {
				g.Default = true // no first policy names it: the nodes say which group the policy's default is
			}
			g.Nodes = append(g.Nodes, upgrade.Node{Name: pod.Name,
				Image:         upgrade.Release(build.NodeImage(&pod.Spec), pod.Annotations[build.AnnotationExtensionSet]),
				DuckDBVersion: s.DuckDBVersion, CatalogBuild: s.CatalogBuild, CatalogSchema: s.CatalogSchema,
				CatalogMinReader: s.CatalogMinReader})
		}
		out = append(out, g)
	}
	return out, nil
}

// ReleaseOf a pod template: its node image and the set it mounts.
func ReleaseOf(t *corev1.PodTemplateSpec) string {
	return upgrade.Release(build.NodeImage(&t.Spec), t.Annotations[build.AnnotationExtensionSet])
}

// DeploymentRolled says whether a Deployment runs only its template - its generation observed, every replica updated
// and available, none of an older ReplicaSet left - or that its rollout stopped: its progress deadline passed.
func DeploymentRolled(d *appsv1.Deployment) (bool, string) {
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse &&
			c.Reason == "ProgressDeadlineExceeded" {
			return false, c.Message
		}
	}
	if d.Status.ObservedGeneration < d.Generation {
		return false, ""
	}
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	s := d.Status
	return s.UpdatedReplicas == want && s.AvailableReplicas == want && s.Replicas == want, ""
}

func (r *UpgradeReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// SetupWithManager registers the reconciler: the platform, and every StatusEvery after (the groups' Deployments and
// Leases are read, not watched: the rollout moves at the status's pace).
func (r *UpgradeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.HugrPlatform{}).
		Named("upgrade").
		Complete(r)
}
