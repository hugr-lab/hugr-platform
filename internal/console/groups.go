package console

import (
	"context"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
)

// The console's names in server-side apply, one per field it sets: an apply removes the fields its owner set before
// and does not name now, so each field is owned apart - a restart never drops the count a scale set, a new size never
// the doors (spec 006). All are apart from the operator's (hugr-platform) and the administrator's.
const (
	FieldOwner        = "hugr-console"
	RestartFieldOwner = "hugr-console-restart"
	SizeFieldOwner    = "hugr-console-size"
	DoorsFieldOwner   = "hugr-console-doors"
	DrainFieldOwner   = "hugr-console-drain"
	// ScalingFieldOwner owns the scaling's mode, min, max and idle a person sets (spec 011 stage 4): its thresholds
	// stay whoever's they are
	ScalingFieldOwner = "hugr-console-scaling"
	// CreateFieldOwner made the group (a create, not an apply: a later apply of one field takes that field over and
	// leaves the rest as they were made)
	CreateFieldOwner = "hugr-console-create"
)

// ChangedByAnnotation names, on a group, who last changed it from the console: the person's `sub` at the IdP, never a
// token (spec 003).
const ChangedByAnnotation = "platform.hugr.io/changed-by"

// GroupChange is one write of a group: exactly one of its count, its restart, its size, its doors, its drain time.
type GroupChange struct {
	Namespace, Name string
	ChangedBy       string
	Replicas        *int32
	RestartedAt     string
	Size            string
	Quack           *bool
	DrainSeconds    *int32
	Scaling         *ScalingChange
}

// ScalingChange is how a group's size is decided, as a person sets it: the mode, and an auto group's bounds and idle
// time (spec 011 stage 4).
type ScalingChange struct {
	Mode     string
	Min, Max int32
	Idle     time.Duration // 0: the default
}

// GroupWriter writes a group: a change of one field, a new group, a group's deletion.
type GroupWriter interface {
	Change(ctx context.Context, change GroupChange) error
	Create(ctx context.Context, group *v1alpha1.HugrNodeGroup) error
	Delete(ctx context.Context, namespace, name string, uid types.UID) error
}

// ApplyWriter writes by server-side apply, taking the fields it sets: the count a person sets in the console is
// the console's until someone sets it otherwise (a later apply with another owner conflicts and has to force).
type ApplyWriter struct {
	Client client.Client
}

// Owner of the change's field.
func (c GroupChange) Owner() string {
	switch {
	case c.Replicas != nil:
		return FieldOwner
	case c.Size != "":
		return SizeFieldOwner
	case c.Quack != nil:
		return DoorsFieldOwner
	case c.DrainSeconds != nil:
		return DrainFieldOwner
	case c.Scaling != nil:
		return ScalingFieldOwner
	}
	return RestartFieldOwner
}

// Content of the apply: only the field the change sets, so nothing else of the group changes owner.
func (c GroupChange) Content() map[string]any {
	spec := map[string]any{}
	switch {
	case c.Replicas != nil:
		spec["replicas"] = int64(*c.Replicas)
	case c.Size != "":
		spec["size"] = c.Size
	case c.Quack != nil:
		spec["doors"] = map[string]any{"quack": *c.Quack}
	case c.DrainSeconds != nil:
		spec["drainSeconds"] = int64(*c.DrainSeconds)
	case c.Scaling != nil:
		scaling := map[string]any{"mode": c.Scaling.Mode}
		if c.Scaling.Max > 0 { // auto's bounds, or manual's kept for a later switch back
			scaling["min"], scaling["max"] = int64(c.Scaling.Min), int64(c.Scaling.Max)
			if c.Scaling.Idle > 0 {
				scaling["idle"] = c.Scaling.Idle.String()
			}
		}
		spec["scaling"] = scaling
	case c.RestartedAt != "":
		spec["restartedAt"] = c.RestartedAt
	}
	metadata := map[string]any{"name": c.Name, "namespace": c.Namespace}
	if c.ChangedBy != "" {
		metadata["annotations"] = map[string]any{ChangedByAnnotation: c.ChangedBy}
	}
	return map[string]any{
		"apiVersion": v1alpha1.GroupVersion.String(),
		"kind":       "HugrNodeGroup",
		"metadata":   metadata,
		"spec":       spec,
	}
}

// Applied is the group's spec with the change in it: what the audit records the change against (spec 022).
func (c GroupChange) Applied(spec v1alpha1.HugrNodeGroupSpec) v1alpha1.HugrNodeGroupSpec {
	out := *spec.DeepCopy()
	switch {
	case c.Replicas != nil:
		out.Replicas = *c.Replicas
	case c.Size != "":
		out.Size = c.Size
	case c.Quack != nil:
		out.Doors.Quack = *c.Quack
	case c.DrainSeconds != nil:
		d := *c.DrainSeconds
		out.DrainSeconds = &d
	case c.Scaling != nil:
		scaling := out.Scaling
		if scaling == nil {
			scaling = &v1alpha1.ScalingSpec{}
		}
		scaling.Mode = c.Scaling.Mode
		if c.Scaling.Max > 0 {
			scaling.Min, scaling.Max = c.Scaling.Min, c.Scaling.Max
			scaling.Idle = nil
			if c.Scaling.Idle > 0 {
				scaling.Idle = &metav1.Duration{Duration: c.Scaling.Idle}
			}
		}
		out.Scaling = scaling
	case c.RestartedAt != "":
		out.RestartedAt = c.RestartedAt
	}
	return out
}

// Change applies the change.
func (w ApplyWriter) Change(ctx context.Context, change GroupChange) error {
	applied := client.ApplyConfigurationFromUnstructured(&unstructured.Unstructured{Object: change.Content()})
	return w.Client.Apply(ctx, applied, client.FieldOwner(change.Owner()), client.ForceOwnership)
}

// Create makes the group; one that exists already is the API server's conflict.
func (w ApplyWriter) Create(ctx context.Context, group *v1alpha1.HugrNodeGroup) error {
	return w.Client.Create(ctx, group, client.FieldOwner(CreateFieldOwner))
}

// Delete deletes the group of that UID: its Deployment goes with it (the owner reference), each pod drains at its
// SIGTERM.
func (w ApplyWriter) Delete(ctx context.Context, namespace, name string, uid types.UID) error {
	group := &v1alpha1.HugrNodeGroup{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
	return w.Client.Delete(ctx, group, client.PropagationPolicy(metav1.DeletePropagationBackground),
		client.Preconditions{UID: &uid})
}
