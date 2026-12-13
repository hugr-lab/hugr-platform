package console

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
)

// TestSourceRefreshStatement (spec 025): the database, then the schema and the table when named, each a literal; a
// table without its schema, and a name with a control character, are refused.
func TestSourceRefreshStatement(t *testing.T) {
	for _, c := range []struct {
		in   SourceRefresh
		db   string
		want string
	}{
		{SourceRefresh{}, "sales", `SELECT platform.refresh_source('sales')`},
		{SourceRefresh{Schema: "public"}, "sales", `SELECT platform.refresh_source('sales', 'public')`},
		{SourceRefresh{Schema: "public", Table: "o'rders"}, "sales", `SELECT platform.refresh_source('sales', 'public', 'o''rders')`},
	} {
		if got, err := c.in.statement(c.db); err != nil || got != c.want {
			t.Errorf("%+v: %q %v", c.in, got, err)
		}
	}
	for name, c := range map[string]struct {
		in SourceRefresh
		db string
	}{
		"a table without its schema": {SourceRefresh{Table: "orders"}, "sales"},
		"a control character":        {SourceRefresh{Schema: "a\nb"}, "sales"},
		"a database it cannot say":   {SourceRefresh{}, "sa\x00les"},
	} {
		if got, err := c.in.statement(c.db); err == nil {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// TestSourceRefresh (spec 025): the cluster bundle refreshes a source on every node through one node that writes, and
// the console records it with the person and the names; a form it refuses reaches no node; below the cluster bundle the
// route is refused.
func TestSourceRefresh(t *testing.T) {
	h := newHarness(t, clusterInfo, node("hugr-node-etl-a", "etl"))
	var ran []string
	answer := h.nodes.answer
	h.nodes.answer = func(n fleet.Node, statement string) (*Result, error) {
		if strings.HasPrefix(statement, "SELECT platform.refresh_source(") {
			ran = append(ran, statement)
			return &Result{Columns: []string{"refreshed"}, Rows: [][]any{{true}}}, nil
		}
		return answer(n, statement)
	}
	code, out, body := h.do(t, "POST", APIPrefix+"policy/sources/sales/refresh", opsToken, `{"schema": "public", "table": "orders"}`)
	if code != 200 || out["node"] != "hugr-node-etl-a" || out["database"] != "sales" || out["table"] != "orders" ||
		len(ran) != 1 || ran[0] != `SELECT platform.refresh_source('sales', 'public', 'orders')` {
		t.Fatalf("refresh: %d %s %q", code, body, ran)
	}
	// the whole source, with no body at all
	if code, _, body := h.do(t, "POST", APIPrefix+"policy/sources/sales/refresh", opsToken, ""); code != 200 ||
		ran[len(ran)-1] != `SELECT platform.refresh_source('sales')` {
		t.Fatalf("the whole source: %d %s %q", code, body, ran)
	}
	events := h.audit.of("source.refresh")
	if len(events) != 2 || events[0].Subject != testIssuer+"|ops@example.org" || events[0].Via != audit.ViaConsole ||
		events[0].Resource != "source/sales" || !hasAttr(events[0], "hugr.table", "orders") || events[0].Outcome != audit.Done {
		t.Errorf("each refresh recorded with the person and the names: %+v", events)
	}
	for name, b := range map[string]string{
		"a table without its schema": `{"table": "orders"}`,
		"an unknown field":           `{"script": "x"}`,
	} {
		if code, _, _ := h.do(t, "POST", APIPrefix+"policy/sources/sales/refresh", opsToken, b); code < 400 || code >= 500 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if len(ran) != 2 {
		t.Errorf("a refused form reached the node: %q", ran)
	}
	// below the cluster bundle: refused before any node
	p := newHarness(t, policyInfo, node("hugr-node-etl-a", "etl"))
	if code, _, _ := p.do(t, "POST", APIPrefix+"policy/sources/sales/refresh", opsToken, ""); code != http.StatusForbidden {
		t.Errorf("the policy bundle refreshed a source: %d", code)
	}
}
