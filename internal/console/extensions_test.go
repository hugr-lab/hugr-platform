package console

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hugr-lab/hugr-platform/internal/extstore"
)

// recordingApplier keeps what the console applies
type recordingApplier struct {
	client.Writer
	applied []runtime.ApplyConfiguration
	owner   string
}

func (a *recordingApplier) Apply(_ context.Context, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
	a.applied = append(a.applied, obj)
	o := &client.ApplyOptions{}
	o.ApplyOptions(opts)
	a.owner = o.FieldManager
	return nil
}

// spec 021: the Repositories section - the sources read by the fleet's readers, written by the cluster bundle with a
// tresor secret's name and never a credential, each write a record of the person's
func TestExtensionSources(t *testing.T) {
	h := newHarness(t, clusterInfo, node("hugr-node-etl-a", "etl"))
	applier := &recordingApplier{}
	h.server.Applier = applier
	h.server.Store = &extstore.Store{Root: t.TempDir()}
	code, out, raw := h.do(t, "GET", APIPrefix+"extensions", opsToken, "")
	if code != http.StatusOK || out["role"] != "hugr-orchestrator" || out["target"] != "v2.0.1-20261212000000-a1b2c3" {
		t.Fatalf("the section: %d %s", code, raw)
	}
	good := `{"sources": [{"name": "core"}, {"name": "kista", "url": "https://kista.example/ext/corp/prod", "auth": "kista-token"}]}`
	if code, _, raw := h.do(t, "PUT", APIPrefix+"extensions/sources", opsToken, good); code != http.StatusNoContent {
		t.Fatalf("a write: %d %s", code, raw)
	}
	if len(applier.applied) != 1 || applier.owner != SourcesFieldOwner {
		t.Errorf("applied %d, owner %q", len(applier.applied), applier.owner)
	}
	if events := h.audit.of("extension.source"); len(events) != 1 || events[0].Subject != testIssuer+"|ops@example.org" ||
		!strings.Contains(events[0].Change.JSON(4096), "kista-token") {
		t.Errorf("the write's record: %+v", events)
	}
	for _, bad := range []string{
		`{"sources": [{"name": "kista", "url": "https://user:pass@kista.example/"}]}`,
		`{"sources": [{"name": "kista", "url": "https://kista.example/?token=x"}]}`,
		`{"sources": [{"name": "kista", "url": "http://kista.example/"}]}`,
		`{"sources": [{"name": "kista", "url": "https://kista.example/", "token": "x"}]}`,
		`{"sources": [{"name": "kista"}]}`,
		`{"sources": [{"name": "core"}, {"name": "core"}]}`,
		`{"sources": [{"name": "Kista", "url": "https://kista.example/"}]}`,
	} {
		if code, _, _ := h.do(t, "PUT", APIPrefix+"extensions/sources", opsToken, bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, code)
		}
	}
	if len(applier.applied) != 1 {
		t.Error("a refused write was applied")
	}
	o := newHarness(t, operateInfo, node("hugr-node-etl-a", "etl"))
	o.server.Applier = &recordingApplier{}
	if code, _, _ := o.do(t, "PUT", APIPrefix+"extensions/sources", opsToken, good); code != http.StatusForbidden {
		t.Errorf("below the cluster bundle: %d", code)
	}
}
