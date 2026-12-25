package nodeapi

import (
	"context"
	"fmt"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/build"
	"github.com/hugr-lab/hugr-platform/internal/upgrade"
	"github.com/hugr-lab/hugr-platform/pkg/nodeproto"
)

// spec 026: one pod prepares the policy catalog - it creates an empty one (the first policy's platform), or migrates it
// as the rollout's canary - and every other pod that would open it waits: its bootstrap is answered 503 until a
// heartbeat reports the catalog ready. The preparer is the holder of one Lease per platform, taken by compare-and-set,
// so every replica of the operator names the same pod.

// CatalogLeaseSeconds covers the preparer's whole bootstrap (it heartbeats only once it serves); its heartbeats renew
// it, and a preparer that died is replaced once it lapses
const CatalogLeaseSeconds = 180

// CatalogRetryAfter is what a waiting pod is told to wait before it asks again
const CatalogRetryAfter = 10

// AnnotationCatalogPrepare names what the holder does: initialize or migrate
const AnnotationCatalogPrepare = "platform.hugr.io/catalog-prepare"

// CatalogLeaseName of a platform
func CatalogLeaseName(platform string) string { return "hugr-catalog-" + platform }

// CatalogTurn is a pod's part in preparing the catalog: told to initialize it, told to migrate it, or to wait for the
// pod named (none of these: it opens the catalog as it is)
type CatalogTurn struct {
	Initialize bool
	Migrate    bool
	Wait       string
}

// StaticTurn is what a pod of the group would be told on a platform whose catalog no node has reported - the console's
// view of a document (spec 010), never the node API's answer: the first policy's platform initializes, the rollout's
// canary migrates
func StaticTurn(platform *v1alpha1.HugrPlatform, group *v1alpha1.HugrNodeGroup, release string) CatalogTurn {
	if migrating(platform, release) {
		return CatalogTurn{Migrate: platform.Status.Upgrade.Group == group.Name}
	}
	return CatalogTurn{Initialize: platform.Spec.FirstPolicy != nil}
}

// podRelease is the release a pod runs: its node image and the set it mounts
func podRelease(pod *corev1.Pod) string {
	return upgrade.Release(build.NodeImage(&pod.Spec), pod.Annotations[build.AnnotationExtensionSet])
}

// migrating: the rollout's canary phase migrates the catalog, and a pod of this release is of the new build
func migrating(platform *v1alpha1.HugrPlatform, release string) bool {
	up := platform.Status.Upgrade
	return up != nil && up.Migrate && up.Phase == upgrade.PhaseCanary && up.To == upgrade.TargetRelease(platform) &&
		release == up.To
}

// catalogTurn: the pod's part, from the live nodes' reports and the platform's Lease
func (s *Server) catalogTurn(ctx context.Context, node *Node, release string) (CatalogTurn, error) {
	platform := node.Platform
	if migrating(platform, release) {
		canary := platform.Status.Upgrade.Group == node.Group.Name
		target := platform.Spec.Node.CatalogSchema
		if target <= 0 {
			// a release that does not say its schema: the canary group migrates and nobody waits (spec 008 as it was)
			return CatalogTurn{Migrate: canary}, nil
		}
		migrated, err := s.catalogReported(ctx, platform, func(schema int64) bool { return schema >= target })
		if err != nil || migrated {
			return CatalogTurn{}, err
		}
		if !canary {
			// a pod of the new build outside the canary group: it would refuse the older catalog
			holder, err := s.catalogHolder(ctx, platform)
			if err != nil {
				return CatalogTurn{}, err
			}
			if holder == "" {
				holder = "the rollout's canary"
			}
			return CatalogTurn{Wait: holder}, nil
		}
		return s.takeCatalog(ctx, node, CatalogTurn{Migrate: true})
	}
	if platform.Spec.FirstPolicy == nil {
		return CatalogTurn{}, nil // no node creates a catalog without the platform's first policy (spec 005)
	}
	created, err := s.catalogReported(ctx, platform, func(schema int64) bool { return schema > 0 })
	if err != nil || created {
		return CatalogTurn{}, err
	}
	return s.takeCatalog(ctx, node, CatalogTurn{Initialize: true})
}

// catalogReported: a live node of the platform's namespace reports the catalog's stamp as `ready` wants it
func (s *Server) catalogReported(ctx context.Context, platform *v1alpha1.HugrPlatform,
	ready func(schema int64) bool) (bool, error) {
	var leases coordinationv1.LeaseList
	if err := s.Leases.List(ctx, &leases, client.InNamespace(platform.Namespace),
		client.HasLabels{build.LabelGroup}); err != nil {
		return false, err
	}
	now := s.now()
	for i := range leases.Items {
		lease := &leases.Items[i]
		if !leaseLive(lease, now) {
			continue
		}
		if ready(nodeproto.ParseSummary(lease.Annotations).CatalogSchema) {
			return true, nil
		}
	}
	return false, nil
}

// catalogHolder: the pod that holds the platform's Lease now ("" none, or one that lapsed)
func (s *Server) catalogHolder(ctx context.Context, platform *v1alpha1.HugrPlatform) (string, error) {
	var lease coordinationv1.Lease
	err := s.Direct.Get(ctx, types.NamespacedName{Namespace: platform.Namespace, Name: CatalogLeaseName(platform.Name)},
		&lease)
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !leaseLive(&lease, s.now()) || lease.Spec.HolderIdentity == nil {
		return "", nil
	}
	return *lease.Spec.HolderIdentity, nil
}

// takeCatalog: the pod holds the platform's Lease - made, renewed, or taken over once it lapsed - and is told `turn`;
// held by another live pod, the pod waits for it. Read from the API server, not the cache: two replicas answering two
// pods at once must see each other's write (a conflict is read again).
func (s *Server) takeCatalog(ctx context.Context, node *Node, turn CatalogTurn) (CatalogTurn, error) {
	platform := node.Platform
	key := types.NamespacedName{Namespace: platform.Namespace, Name: CatalogLeaseName(platform.Name)}
	kind := "initialize"
	if turn.Migrate {
		kind = "migrate"
	}
	pod := node.Pod.Name
	for attempt := 0; attempt < 4; attempt++ {
		now := metav1.NewMicroTime(s.now())
		seconds := int32(CatalogLeaseSeconds)
		var lease coordinationv1.Lease
		err := s.Direct.Get(ctx, key, &lease)
		if apierrors.IsNotFound(err) {
			lease = coordinationv1.Lease{
				ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace,
					Labels:      map[string]string{build.LabelManagedBy: build.ManagedBy},
					Annotations: map[string]string{AnnotationCatalogPrepare: kind}},
				Spec: coordinationv1.LeaseSpec{HolderIdentity: &pod, LeaseDurationSeconds: &seconds, AcquireTime: &now,
					RenewTime: &now},
			}
			err = s.Leases.Create(ctx, &lease)
			if apierrors.IsAlreadyExists(err) {
				continue
			}
			if err != nil {
				return CatalogTurn{}, err
			}
			s.Log.Info("the catalog's preparer named", "pod", pod, "prepare", kind)
			return turn, nil
		}
		if err != nil {
			return CatalogTurn{}, err
		}
		holder := ""
		if lease.Spec.HolderIdentity != nil {
			holder = *lease.Spec.HolderIdentity
		}
		if holder != pod && leaseLive(&lease, s.now()) {
			return CatalogTurn{Wait: holder}, nil
		}
		if holder != pod {
			lease.Spec.AcquireTime = &now // a preparer that lapsed (it died): the next to ask finishes its work
			s.Log.Info("the catalog's preparer replaced", "pod", pod, "lapsed", holder, "prepare", kind)
		}
		lease.Spec.HolderIdentity, lease.Spec.RenewTime, lease.Spec.LeaseDurationSeconds = &pod, &now, &seconds
		if lease.Annotations == nil {
			lease.Annotations = map[string]string{}
		}
		lease.Annotations[AnnotationCatalogPrepare] = kind
		err = s.Leases.Update(ctx, &lease)
		if apierrors.IsConflict(err) {
			continue
		}
		if err != nil {
			return CatalogTurn{}, err
		}
		return turn, nil
	}
	return CatalogTurn{}, fmt.Errorf("the catalog's Lease kept changing")
}

// catalogHeard: the preparer's heartbeat renews its Lease until it reports the catalog ready, which ends its turn - as
// the rollout leaving its release does
func (s *Server) catalogHeard(ctx context.Context, node *Node, summary nodeproto.Summary) {
	platform, release := node.Platform, podRelease(node.Pod)
	key := types.NamespacedName{Namespace: platform.Namespace, Name: CatalogLeaseName(platform.Name)}
	var lease coordinationv1.Lease
	if err := s.Leases.Get(ctx, key, &lease); err != nil {
		if !apierrors.IsNotFound(err) {
			s.Log.Error(err, "the catalog's Lease not read", "pod", node.Pod.Name)
		}
		return
	}
	if lease.Spec.HolderIdentity == nil || *lease.Spec.HolderIdentity != node.Pod.Name {
		return
	}
	ready, superseded := summary.CatalogSchema > 0, false
	if lease.Annotations[AnnotationCatalogPrepare] == "migrate" {
		ready = platform.Spec.Node.CatalogSchema > 0 && summary.CatalogSchema >= platform.Spec.Node.CatalogSchema
		// the rollout moved to another release (or ended) after this pod was named: it serves, so its bootstrap is
		// over, and its build may never report the schema - holding on, it would keep the new canary waiting for good
		superseded = !ready && !migrating(platform, release)
	}
	if ready || superseded {
		// the turn is over - released, not deleted (the operator updates Leases, it deletes none): held by nobody, it
		// names nobody to wait for, and a catalog that needs preparing again is taken anew
		lease.Spec.HolderIdentity, lease.Spec.RenewTime = nil, nil
		delete(lease.Annotations, AnnotationCatalogPrepare)
		if err := s.Leases.Update(ctx, &lease); err != nil && !apierrors.IsConflict(err) {
			s.Log.Error(err, "the catalog's Lease not released", "pod", node.Pod.Name)
			return
		}
		if superseded {
			s.Log.Info("the catalog's preparer is of a release no longer rolled out: its turn is over", "pod",
				node.Pod.Name, "schema", summary.CatalogSchema)
			return
		}
		s.Log.Info("the catalog is ready", "pod", node.Pod.Name, "schema", summary.CatalogSchema)
		return
	}
	now := metav1.NewMicroTime(s.now())
	lease.Spec.RenewTime = &now
	if err := s.Leases.Update(ctx, &lease); err != nil && !apierrors.IsConflict(err) {
		s.Log.Error(err, "the catalog's Lease not renewed", "pod", node.Pod.Name)
	}
}

// leaseLive: renewed within its duration
func leaseLive(lease *coordinationv1.Lease, now time.Time) bool {
	if lease.Spec.RenewTime == nil || lease.Spec.LeaseDurationSeconds == nil {
		return false
	}
	return !now.After(lease.Spec.RenewTime.Add(time.Duration(*lease.Spec.LeaseDurationSeconds) * time.Second))
}
