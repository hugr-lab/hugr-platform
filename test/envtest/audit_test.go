//go:build envtest

package envtest

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
)

// spec 022 through a real API server: a group's create and the platform's change are recorded as resource.change
// with the API server's user, a delete too, and the recording webhook refuses nothing
func TestChangesThroughTheAPIAreRecorded(t *testing.T) {
	c := start(t)
	ctx := context.Background()
	g := group("audited", 1)
	must(t, c.client.Create(ctx, g))
	var p v1alpha1.HugrPlatform
	must(t, c.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "hugr"}, &p))
	p.Spec.Plan.MaxNodes++
	must(t, c.client.Update(ctx, &p))
	must(t, c.client.Delete(ctx, g))
	eventually(t, 10*time.Second, "the three changes recorded", func() bool {
		return len(c.recorded.of("resource.change")) >= 3
	})
	byResource := map[string]string{}
	for _, e := range c.recorded.of("resource.change") {
		if e.Subject == "" || e.Subject == "system:serviceaccount:hugr:hugr-platform" {
			t.Errorf("a change without the API server's user: %+v", e)
		}
		byResource[e.Resource+" "+e.Attrs[0].Str] = e.Subject
	}
	for _, want := range []string{"HugrNodeGroup/audited CREATE", "HugrPlatform/hugr UPDATE", "HugrNodeGroup/audited DELETE"} {
		if _, ok := byResource[want]; !ok {
			t.Errorf("not recorded: %s (%v)", want, byResource)
		}
	}
}
