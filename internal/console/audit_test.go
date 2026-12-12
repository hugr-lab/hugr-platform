package console

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"

	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
)

// spec 022: the console records a sign-in once per token, each write once with the person and what changed, a route
// the person's rights do not include, and a token the nodes refuse
func TestConsoleRecords(t *testing.T) {
	h := newHarness(t, clusterInfo, node("hugr-node-etl-a", "etl"))
	h.server.NewGroupTLS = newTLS
	person := testIssuer + "|ops@example.org"

	for i := 0; i < 2; i++ {
		if code, _, _ := h.do(t, "GET", APIPrefix+"groups", opsToken, ""); code != http.StatusOK {
			t.Fatalf("groups: %d", code)
		}
	}
	signins := h.audit.of("console.signin")
	if len(signins) != 1 || signins[0].Subject != person || signins[0].Actor != audit.Person {
		t.Fatalf("one sign-in per token, with the person: %+v", signins)
	}
	if !hasAttr(signins[0], "hugr.bundles", "observe,operate,cluster") {
		t.Errorf("the sign-in carries the rights the node gave: %+v", signins[0].Attrs)
	}

	body := `{"name": "reports", "size": "small", "replicas": 2, "clientID": "hugr-node-reports"}`
	if code, _, _ := h.do(t, "POST", APIPrefix+"groups", opsToken, body); code != http.StatusCreated {
		t.Fatalf("create: %d", code)
	}
	if code, _, _ := h.do(t, "PATCH", APIPrefix+"groups/etl", opsToken, `{"replicas": 3}`); code != http.StatusNoContent {
		t.Fatalf("change: %d", code)
	}
	if code, _, _ := h.do(t, "DELETE", APIPrefix+"groups/etl", opsToken, ""); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	for _, kind := range []string{"group.create", "group.change", "group.delete"} {
		events := h.audit.of(kind)
		if len(events) != 1 || events[0].Subject != person || events[0].Via != audit.ViaConsole ||
			events[0].Actor != audit.Person {
			t.Errorf("%s once, by the person through the console: %+v", kind, events)
		}
	}
	change := h.audit.of("group.change")[0].Change
	if len(change) != 1 || change[0].Field != "replicas" || change[0].Old != 2.0 || change[0].New != 3.0 {
		t.Errorf("the change is the field written, old and new: %+v", change)
	}
	if created := h.audit.of("group.create")[0]; created.Resource != "HugrNodeGroup/reports" || len(created.Change) == 0 {
		t.Errorf("a create names the group and its fields: %+v", created)
	}

	// below the cluster bundle: a write refused, recorded once
	o := newHarness(t, operateInfo, node("hugr-node-etl-a", "etl"))
	o.server.NewGroupTLS = newTLS
	if code, _, _ := o.do(t, "POST", APIPrefix+"groups", opsToken, body); code != http.StatusForbidden {
		t.Fatalf("operate makes no group: %d", code)
	}
	if code, _, _ := o.do(t, "PATCH", APIPrefix+"groups/etl", opsToken, `{"replicas": 3}`); code != http.StatusForbidden {
		t.Fatalf("operate scales no group: %d", code)
	}
	refused := o.audit.of("console.refused")
	if len(refused) != 2 || refused[0].Subject != person || refused[0].Outcome != audit.Refused ||
		!hasAttr(refused[0], "hugr.route", "POST "+APIPrefix+"groups") {
		t.Errorf("each refused route once, with the person and the route: %+v", refused)
	}
	if len(o.audit.of("group.create")) != 0 || len(o.audit.of("group.change")) != 0 {
		t.Error("nothing refused is recorded as written")
	}
}

func TestConsoleRecordsARefusedToken(t *testing.T) {
	h := newHarness(t, clusterInfo, node("hugr-node-etl-a", "etl"))
	h.nodes.answer = func(fleet.Node, string) (*Result, error) {
		return nil, &NodeError{Code: codes.Unauthenticated, Message: "acl: authentication failed"}
	}
	if code, _, _ := h.do(t, "GET", APIPrefix+"groups", opsToken, ""); code != http.StatusUnauthorized {
		t.Fatalf("a refused token: %d", code)
	}
	events := h.audit.of("console.unauthenticated")
	if len(events) != 1 || events[0].Subject != "" || events[0].Outcome != audit.Refused {
		t.Errorf("an unverified token names nobody: %+v", events)
	}
	if len(h.audit.of("console.signin")) != 0 {
		t.Error("no sign-in for a refused token")
	}
}

// a console action is one trace: every statement it runs on a node carries it, and the Flight call sends it as its
// traceparent
func TestConsoleStatementsCarryTheActionsTrace(t *testing.T) {
	h := newHarness(t, clusterInfo, node("hugr-node-etl-a", "etl"))
	if code, _, _ := h.do(t, "GET", APIPrefix+"groups", opsToken, ""); code != http.StatusOK {
		t.Fatal(code)
	}
	h.nodes.mu.Lock()
	calls := append([]call{}, h.nodes.calls...)
	h.nodes.mu.Unlock()
	if len(calls) == 0 {
		t.Fatal("no statement")
	}
	for _, c := range calls {
		if !strings.HasPrefix(c.traceparent, "00-") || c.traceparent != calls[0].traceparent {
			t.Errorf("a statement outside the action's trace: %q", c.traceparent)
		}
	}
	if got := h.lastTraceresponse; got != calls[0].traceparent {
		t.Errorf("the answer's traceresponse %q is not its statements' trace %q", got, calls[0].traceparent)
	}
	ctx := audit.StartTrace(context.Background())
	md, _ := metadata.FromOutgoingContext(outgoing(ctx, "t"))
	if got := md.Get("traceparent"); len(got) != 1 || got[0] != audit.Traceparent(ctx) {
		t.Errorf("the Flight call's traceparent: %v", got)
	}
	md, _ = metadata.FromOutgoingContext(outgoing(context.Background(), "t"))
	if len(md.Get("traceparent")) != 0 {
		t.Error("no trace, no header")
	}
}

func hasAttr(e audit.Event, key, value string) bool {
	for _, a := range e.Attrs {
		if a.Key == key && a.Str == value {
			return true
		}
	}
	return false
}
