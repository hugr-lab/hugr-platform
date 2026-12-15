package console

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
)

// TestCacheResetStatements (spec 025 part 2): a level set (a script, or nothing at all) and back to its default, every
// value a literal; what the view does not say, an edit of a level the node shows no script of, a default that is
// already the level's, a script as stored and a text the console does not write are refused.
func TestCacheResetStatements(t *testing.T) {
	setLevel := CacheResetLevel{Level: "TABLE", SQL: "CALL postgres_clear_cache()", Shown: true, Origin: "set"}
	defLevel := CacheResetLevel{Level: "SOURCE", SQL: "CALL postgres_clear_cache()", Shown: true, Origin: "default"}
	for _, c := range []struct {
		name    string
		form    CacheResetForm
		current CacheResetLevel
		want    string
	}{
		{"a script, its quotes doubled", CacheResetForm{Database: "etl_pg", Level: "table", Op: "set",
			SQL: "SELECT count(*) FROM postgres_query(${database}, 'SELECT 1', clear_catalog_cache := true)"}, defLevel,
			`CALL platform.set_source_cache_reset('etl_pg', 'TABLE', 'SELECT count(*) FROM postgres_query(${database}, ''SELECT 1'', clear_catalog_cache := true)')`},
		{"nothing at this level", CacheResetForm{Database: "etl_pg", Level: "SCHEMA", Op: "set"}, defLevel,
			`CALL platform.set_source_cache_reset('etl_pg', 'SCHEMA', '')`},
		{"two lines, a catalog with a quote", CacheResetForm{Database: "o'hare", Level: "SOURCE", Op: "set",
			SQL: "CALL a();\n\tCALL b()"}, defLevel, "CALL platform.set_source_cache_reset('o''hare', 'SOURCE', 'CALL a();\n\tCALL b()')"},
		{"the default's own text, pinned", CacheResetForm{Database: "sales", Level: "SOURCE", Op: "set",
			SQL: "CALL postgres_clear_cache()"}, defLevel, `CALL platform.set_source_cache_reset('sales', 'SOURCE', 'CALL postgres_clear_cache()')`},
		{"back to the default", CacheResetForm{Database: "sales", Level: "TABLE", Op: "default"}, setLevel,
			`CALL platform.drop_source_cache_reset('sales', 'TABLE')`},
	} {
		got, err := c.form.statement(c.current)
		if err != nil || got != c.want {
			t.Errorf("%s: %q %v", c.name, got, err)
		}
	}
	for name, c := range map[string]struct {
		form    CacheResetForm
		current CacheResetLevel
	}{
		"another level":            {CacheResetForm{Database: "sales", Level: "COLUMN", Op: "set", SQL: "SELECT 1"}, defLevel},
		"another op":               {CacheResetForm{Database: "sales", Level: "TABLE", Op: "drop"}, setLevel},
		"no op":                    {CacheResetForm{Database: "sales", Level: "TABLE", SQL: "SELECT 1"}, setLevel},
		"a catalog it cannot say":  {CacheResetForm{Database: "sa\nles", Level: "TABLE", Op: "set", SQL: "SELECT 1"}, defLevel},
		"no catalog":               {CacheResetForm{Level: "TABLE", Op: "set", SQL: "SELECT 1"}, defLevel},
		"no script shown":          {CacheResetForm{Database: "sales", Level: "TABLE", Op: "set", SQL: "SELECT 1"}, CacheResetLevel{Level: "TABLE", Origin: "set"}},
		"its default already":      {CacheResetForm{Database: "sales", Level: "SOURCE", Op: "default"}, defLevel},
		"as stored":                {CacheResetForm{Database: "sales", Level: "TABLE", Op: "set", SQL: "CALL postgres_clear_cache()"}, setLevel},
		"nothing, as stored":       {CacheResetForm{Database: "sales", Level: "TABLE", Op: "set"}, CacheResetLevel{Level: "TABLE", Shown: true, Origin: "set"}},
		"blank":                    {CacheResetForm{Database: "sales", Level: "TABLE", Op: "set", SQL: " \n "}, defLevel},
		"a control character":      {CacheResetForm{Database: "sales", Level: "TABLE", Op: "set", SQL: "SELECT '\x01'"}, defLevel},
		"past 64 KiB":              {CacheResetForm{Database: "sales", Level: "TABLE", Op: "set", SQL: strings.Repeat("-", MaxScriptBytes+1)}, defLevel},
		"a quote that would close": {CacheResetForm{Database: "x', 'TABLE', 'DROP') --", Level: "TABLE", Op: "default"}, CacheResetLevel{Level: "TABLE", Shown: true, Origin: "default"}},
	} {
		if got, err := c.form.statement(c.current); err == nil {
			t.Errorf("%s: %q", name, got)
		}
	}
	// a name that would close the literal is written doubled, inside it
	got, err := CacheResetForm{Database: "x', 'TABLE', 'DROP') --", Level: "TABLE", Op: "set", SQL: "SELECT 1"}.statement(defLevel)
	if err != nil || got != `CALL platform.set_source_cache_reset('x'', ''TABLE'', ''DROP'') --', 'TABLE', 'SELECT 1')` {
		t.Errorf("a quote in the name: %q %v", got, err)
	}
}

// resetsResult is the view's answer: sales attached with its defaults, etl_pg's TABLE level set, a stored binding on a
// catalog this node does not attach, and a reader shown no script (sql NULL) when hidden.
func resetsResult(hidden bool, tableSQL string) *Result {
	sql := func(s string) any {
		if hidden {
			return nil
		}
		return s
	}
	return &Result{Columns: []string{"database", "type", "attached", "level", "sql", "origin"}, Rows: [][]any{
		{"etl_pg", "postgres", true, "SCHEMA", sql(""), "default"},
		{"etl_pg", "postgres", true, "SOURCE", sql("CALL postgres_clear_cache()"), "default"},
		{"etl_pg", "postgres", true, "TABLE", sql(tableSQL), "set"},
		{"lake", nil, false, "SOURCE", sql(""), "default"},
		{"lake", nil, false, "TABLE", sql("CALL x()"), "set"},
		{"lake", nil, false, "SCHEMA", sql(""), "default"},
	}}
}

// TestCacheResetSources: the rows grouped by catalog, the levels in TABLE, SCHEMA, SOURCE order; a catalog not attached
// has no type; a reader shown no script sees none, and every level's version moves with its script or its origin.
func TestCacheResetSources(t *testing.T) {
	got := cacheResetSources(resetsResult(false, "CALL postgres_clear_cache()"))
	if len(got) != 2 || got[0].Database != "etl_pg" || got[0].Type != "postgres" || !got[0].Attached ||
		got[1].Database != "lake" || got[1].Type != "" || got[1].Attached {
		t.Fatalf("sources: %+v", got)
	}
	var levels []string
	for _, l := range got[0].Levels {
		levels = append(levels, l.Level)
	}
	if !reflect.DeepEqual(levels, []string{"TABLE", "SCHEMA", "SOURCE"}) || !got[0].Levels[0].Shown ||
		got[0].Levels[0].Origin != "set" || got[0].Levels[1].SQL != "" || !got[0].Levels[1].Shown {
		t.Errorf("etl_pg's levels: %+v", got[0].Levels)
	}
	hidden := cacheResetSources(resetsResult(true, "CALL postgres_clear_cache()"))
	if hidden[0].Levels[0].Shown || hidden[0].Levels[0].SQL != "" || hidden[0].Version == got[0].Version {
		t.Errorf("a reader shown no script: %+v", hidden[0])
	}
	other := cacheResetSources(resetsResult(false, "CALL other()"))
	if other[0].Version == got[0].Version || other[1].Version != got[1].Version {
		t.Error("a catalog's version moves with its own scripts only")
	}
}

// resetsNode answers the view (its TABLE script as the last write left it) and records the writes.
func resetsNode(h *harness, wrote *[]string, hidden bool) {
	answer := h.nodes.answer
	table := "CALL postgres_clear_cache()"
	h.nodes.answer = func(n fleet.Node, statement string) (*Result, error) {
		switch {
		case statement == stmtSourceCacheResets:
			r := resetsResult(hidden, table)
			if n.Group() != "etl" {
				r.Rows = r.Rows[3:] // another group's node attaches no etl_pg
			}
			return r, nil
		case strings.HasPrefix(statement, "CALL platform.set_source_cache_reset("), strings.HasPrefix(statement, "CALL platform.drop_source_cache_reset("):
			*wrote = append(*wrote, n.Label+": "+statement)
			return &Result{Columns: []string{"ok"}, Rows: [][]any{{true}}}, nil
		}
		return answer(n, statement)
	}
}

// TestCacheResetEditor (spec 025 part 2): the scripts are read on a node of the group asked; an edit previews its
// statement and writes only what was shown, while the catalog is as read; a catalog the node does not list, a stale or
// an unshown edit are refused with nothing written; a reader shown no script writes none, and below the policy bundle
// no edit is even composed.
func TestCacheResetEditor(t *testing.T) {
	info := infoRow([]string{"observe", "policy"}, []string{"node_load", "sessions", "source_cache_resets"}, nil)
	h := newHarness(t, info, node("hugr-node-general-a", "general"), node("hugr-node-etl-a", "etl"))
	var wrote []string
	resetsNode(h, &wrote, false)

	code, out, body := h.do(t, "GET", APIPrefix+"policy/source-cache-resets?group=etl", opsToken, "")
	if code != 200 || out["node"] != "hugr-node-etl-a" || out["group"] != "etl" || len(out["sources"].([]any)) != 2 {
		t.Fatalf("read on etl's node: %d %s", code, body)
	}
	src := out["sources"].([]any)[0].(map[string]any)
	v := src["version"].(string)
	if src["database"] != "etl_pg" || v == "" {
		t.Fatalf("etl_pg: %v", src)
	}

	edit := `{"form": {"group": "etl", "database": "etl_pg", "level": "TABLE", "op": "default"}, "version": "` + v + `"}`
	want := `CALL platform.drop_source_cache_reset('etl_pg', 'TABLE')`
	code, out, body = h.do(t, "POST", APIPrefix+"policy/source-cache-reset/preview", opsToken, edit)
	if code != 200 || !reflect.DeepEqual(out["statements"], []any{want}) || len(wrote) != 0 {
		t.Fatalf("preview: %d %s %q", code, body, wrote)
	}
	if code, out, _ := h.do(t, "POST", APIPrefix+"policy/source-cache-reset", opsToken, edit); code != http.StatusConflict ||
		out["error"] != "not_shown" {
		t.Errorf("a write without the statement shown: %d %v", code, out)
	}
	shown := strings.Replace(edit, `"version"`, `"statements": [`+jsonString(want)+`], "version"`, 1)
	code, out, body = h.do(t, "POST", APIPrefix+"policy/source-cache-reset", opsToken, shown)
	if code != 200 || len(wrote) != 1 || !strings.HasSuffix(wrote[0], want) || out["refused"] != nil {
		t.Fatalf("write: %d %s %q", code, body, wrote)
	}
	if code, out, _ := h.do(t, "POST", APIPrefix+"policy/source-cache-reset", opsToken, strings.Replace(shown, v, "0123", 1)); code != http.StatusConflict ||
		out["error"] != "resets_changed" {
		t.Errorf("stale: %d %v", code, out)
	}
	for name, b := range map[string]string{
		// general's node attaches no etl_pg: the edit names a catalog its node does not list
		"another group's node": `{"form": {"group": "general", "database": "etl_pg", "level": "TABLE", "op": "default"}, "version": "` + v + `"}`,
		"a catalog none lists": `{"form": {"group": "etl", "database": "nowhere", "level": "TABLE", "op": "default"}, "version": "` + v + `"}`,
		"another level":        `{"form": {"group": "etl", "database": "etl_pg", "level": "ROW", "op": "default"}, "version": "` + v + `"}`,
		"its default already":  `{"form": {"group": "etl", "database": "etl_pg", "level": "SOURCE", "op": "default"}, "version": "` + v + `"}`,
		"an unknown field":     `{"form": {"group": "etl", "database": "etl_pg", "level": "TABLE", "op": "default", "x": 1}, "version": "` + v + `"}`,
	} {
		if code, _, _ := h.do(t, "POST", APIPrefix+"policy/source-cache-reset/preview", opsToken, b); code < 400 || code >= 500 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if len(wrote) != 1 {
		t.Errorf("a refused edit reached the node: %q", wrote)
	}

	// a reader the node shows no script: it reads the levels, and an edit of one is refused before any node writes
	hHidden := newHarness(t, info, node("hugr-node-etl-a", "etl"))
	var hiddenWrote []string
	resetsNode(hHidden, &hiddenWrote, true)
	code, out, body = hHidden.do(t, "GET", APIPrefix+"policy/source-cache-resets?group=etl", opsToken, "")
	if code != 200 {
		t.Fatalf("a reader shown no script: %d %s", code, body)
	}
	level := out["sources"].([]any)[0].(map[string]any)["levels"].([]any)[0].(map[string]any)
	if level["shown"] != false || level["sql"] != "" {
		t.Errorf("a script shown to a reader the node hides it from: %v", level)
	}
	hv := out["sources"].([]any)[0].(map[string]any)["version"].(string)
	if code, _, _ := hHidden.do(t, "POST", APIPrefix+"policy/source-cache-reset/preview", opsToken,
		`{"form": {"group": "etl", "database": "etl_pg", "level": "TABLE", "op": "set", "sql": "SELECT 1"}, "version": "`+hv+`"}`); code != http.StatusUnprocessableEntity {
		t.Errorf("an edit of a script not shown: %d", code)
	}
	if len(hiddenWrote) != 0 {
		t.Errorf("a hidden script written: %q", hiddenWrote)
	}

	// below the policy bundle, and without the view: no read, no edit
	h2 := newHarness(t, clusterInfo, node("hugr-node-etl-a", "etl"))
	var wrote2 []string
	resetsNode(h2, &wrote2, false)
	if code, _, _ := h2.do(t, "GET", APIPrefix+"policy/source-cache-resets?group=etl", opsToken, ""); code != http.StatusForbidden {
		t.Errorf("a reader without the view: %d", code)
	}
	if code, _, _ := h2.do(t, "POST", APIPrefix+"policy/source-cache-reset/preview", opsToken, edit); code != http.StatusForbidden {
		t.Errorf("the cluster bundle composed an edit: %d", code)
	}
	if len(wrote2) != 0 {
		t.Errorf("below the policy bundle a node wrote: %q", wrote2)
	}
}
