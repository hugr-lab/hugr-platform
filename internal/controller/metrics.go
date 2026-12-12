package controller

import (
	"context"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/build"
)

// FleetGauges are the fleet's metrics on the audit's destination (spec 022): the groups, the nodes by state and the
// upgrade's phase. Only the leader reports them, so two replicas never count the fleet twice.
func FleetGauges(reader client.Reader, namespace string, leader func() bool, now func() time.Time) []audit.Gauge {
	return []audit.Gauge{
		{Name: "hugr.groups", Description: "the node groups of the platform's namespace",
			Read: func(ctx context.Context) []audit.Point {
				if !leader() {
					return nil
				}
				var groups v1alpha1.HugrNodeGroupList
				if reader.List(ctx, &groups, client.InNamespace(namespace)) != nil {
					return nil
				}
				n := int64(0)
				for _, g := range groups.Items {
					if g.DeletionTimestamp == nil {
						n++
					}
				}
				return []audit.Point{{Value: n}}
			}},
		{Name: "hugr.nodes", Description: "the nodes by the state their Lease says: live, draining or lost",
			Read: func(ctx context.Context) []audit.Point {
				if !leader() {
					return nil
				}
				var leases coordinationv1.LeaseList
				if reader.List(ctx, &leases, client.InNamespace(namespace),
					client.MatchingLabels{build.LabelManagedBy: build.ManagedBy}, client.HasLabels{build.LabelGroup}) != nil {
					return nil
				}
				counts := map[string]int64{"live": 0, "draining": 0, "lost": 0}
				t := now()
				for i := range leases.Items {
					state := NodeStateOf(leases.Items[i].Name, &leases.Items[i], t)
					switch {
					case state.Lost:
						counts["lost"]++
					case state.Summary.Draining:
						counts["draining"]++
					default:
						counts["live"]++
					}
				}
				points := make([]audit.Point, 0, len(counts))
				for _, s := range []string{"live", "draining", "lost"} {
					points = append(points, audit.Point{Value: counts[s], Attrs: map[string]string{"state": s}})
				}
				return points
			}},
		{Name: "hugr.upgrade.phase", Description: "1 for the phase the latest rollout of a node image is in",
			Read: func(ctx context.Context) []audit.Point {
				if !leader() {
					return nil
				}
				var platforms v1alpha1.HugrPlatformList
				if reader.List(ctx, &platforms, client.InNamespace(namespace)) != nil {
					return nil
				}
				var points []audit.Point
				for _, p := range platforms.Items {
					if up := p.Status.Upgrade; up != nil {
						points = append(points, audit.Point{Value: 1,
							Attrs: map[string]string{"hugr.platform": p.Name, "hugr.phase": up.Phase}})
					}
				}
				return points
			}},
	}
}
