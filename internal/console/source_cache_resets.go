package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// spec 025 part 2: each attached physical catalog's cache reset scripts (duckdb-acl spec 214), read from
// platform.source_cache_resets (spec 215) on a node of the group whose catalogs are shown - attached catalogs are a
// node's own - and written by the policy bundle as every policy editor writes: the statement composed by the server,
// previewed, and run only as shown while the scripts are as they were read (spec 013's way). A script runs as the node;
// its text is never logged.

// The levels a script resets, in the view's words.
var cacheResetLevels = []string{"TABLE", "SCHEMA", "SOURCE"}

const stmtSourceCacheResets = `SELECT "database", "type", attached, "level", sql, origin FROM platform.source_cache_resets ` +
	`ORDER BY "database", "level"`

var errResetsChanged = errors.New("the cache reset scripts changed since they were read: read them again")

// CacheResetLevel is one level of a catalog: its script (Shown false: the node shows the reader no script - the policy
// bundle's alone), and whether it is the catalog's own (set) or its extension's (default). An empty script resets
// nothing at that level.
type CacheResetLevel struct {
	Level  string `json:"level"`
	SQL    string `json:"sql"`
	Shown  bool   `json:"shown"`
	Origin string `json:"origin"`
}

// CacheResetSource is a physical catalog as the node lists it: its extension's type (empty when it is not attached on
// the node), whether it is attached, its three levels, and the version an edit is made from.
type CacheResetSource struct {
	Database string            `json:"database"`
	Type     string            `json:"type"`
	Attached bool              `json:"attached"`
	Levels   []CacheResetLevel `json:"levels"`
	Version  string            `json:"version"`
}

// CacheResetsRead is `GET policy/source-cache-resets?group=`: the node that answered, its group, and its catalogs.
type CacheResetsRead struct {
	Node    string             `json:"node"`
	Group   string             `json:"group"`
	Sources []CacheResetSource `json:"sources"`
}

// CacheResetForm is a level's edit: set its script (an empty one resets nothing there), or back to its extension's
// default. Group is the group whose node the scripts were read on.
type CacheResetForm struct {
	Group    string `json:"group"`
	Database string `json:"database"`
	Level    string `json:"level"`
	Op       string `json:"op"` // set | default
	SQL      string `json:"sql"`
}

// CacheResetEdit is what the editor sends: the form, the version it was made from, and - to write - the statement it
// was shown.
type CacheResetEdit struct {
	Form       CacheResetForm `json:"form"`
	Version    string         `json:"version"`
	Statements []string       `json:"statements,omitempty"`
}

// cacheResetSources groups the view's rows by catalog, the levels in their order.
func cacheResetSources(result *Result) []CacheResetSource {
	byName := map[string]*CacheResetSource{}
	var order []string
	for _, row := range result.Records() {
		name := str(row["database"])
		src, ok := byName[name]
		if !ok {
			src = &CacheResetSource{Database: name, Levels: []CacheResetLevel{}}
			byName[name] = src
			order = append(order, name)
		}
		if t := str(row["type"]); t != "" {
			src.Type = t
		}
		if a, _ := row["attached"].(bool); a {
			src.Attached = true
		}
		sql, shown := row["sql"].(string)
		src.Levels = append(src.Levels, CacheResetLevel{Level: strings.ToUpper(str(row["level"])), SQL: sql,
			Shown: shown, Origin: str(row["origin"])})
	}
	out := make([]CacheResetSource, 0, len(order))
	for _, name := range order {
		src := byName[name]
		slices.SortFunc(src.Levels, func(a, b CacheResetLevel) int {
			return slices.Index(cacheResetLevels, a.Level) - slices.Index(cacheResetLevels, b.Level)
		})
		src.Version = cacheResetVersion(*src)
		out = append(out, *src)
	}
	return out
}

// cacheResetVersion of a catalog as read: a digest of its levels - each one's script as shown (or that none is) and
// where it comes from.
func cacheResetVersion(src CacheResetSource) string {
	parts := make([][]any, 0, len(src.Levels))
	for _, l := range src.Levels {
		parts = append(parts, []any{l.Level, l.Shown, l.SQL, l.Origin})
	}
	b, _ := json.Marshal(parts)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// levelOf the form, in the view's words
func (f CacheResetForm) levelOf() (string, error) {
	level := strings.ToUpper(f.Level)
	if !slices.Contains(cacheResetLevels, level) {
		return "", errors.New("the level is TABLE, SCHEMA or SOURCE")
	}
	return level, nil
}

// statement the form writes over the level as read: `CALL platform.set_source_cache_reset('<db>', '<LEVEL>', '<sql>')`
// or `CALL platform.drop_source_cache_reset('<db>', '<LEVEL>')`, every value a literal.
func (f CacheResetForm) statement(current CacheResetLevel) (string, error) {
	level, err := f.levelOf()
	if err != nil {
		return "", err
	}
	db, ok := literal(f.Database)
	if !ok {
		return "", fmt.Errorf("a catalog's name the console does not write: %q", f.Database)
	}
	if !current.Shown {
		return "", errors.New("the node shows you no script here: writing one is the policy bundle's")
	}
	switch f.Op {
	case "default":
		if current.Origin != "set" {
			return "", fmt.Errorf("the %s level runs its default already: nothing to write", level)
		}
		return "CALL platform.drop_source_cache_reset(" + db + ", '" + level + "')", nil
	case "set":
	default:
		return "", errors.New("the op is set or default")
	}
	script := "''" // nothing at this level
	if f.SQL != "" {
		if script, ok = scriptLiteral(f.SQL); !ok {
			return "", errScriptText
		}
	}
	if current.Origin == "set" && current.SQL == f.SQL {
		return "", errors.New("the script is as stored: nothing to write")
	}
	return "CALL platform.set_source_cache_reset(" + db + ", '" + level + "', " + script + ")", nil
}

// readCacheResets reads the view on a node of the group (any node that seats the person when none of it does).
func (s *Server) readCacheResets(ctx context.Context, token, group string) (*CacheResetsRead, error) {
	result, node, err := s.onNodeOf(ctx, token, group, stmtSourceCacheResets)
	if err != nil {
		return nil, err
	}
	return &CacheResetsRead{Node: node.Label, Group: node.Group(), Sources: cacheResetSources(result)}, nil
}

// composedCacheReset reads the scripts again on the form's group and composes the edit's statement - only while the
// catalog is as it was read.
func (s *Server) composedCacheReset(ctx context.Context, token string, edit *CacheResetEdit) ([]string, error) {
	level, err := edit.Form.levelOf()
	if err != nil {
		return nil, err
	}
	read, err := s.readCacheResets(ctx, token, edit.Form.Group)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(read.Sources, func(src CacheResetSource) bool { return src.Database == edit.Form.Database })
	if i < 0 {
		return nil, fmt.Errorf("the node lists no catalog %q: none attached there, nor a script stored for it",
			edit.Form.Database)
	}
	src := read.Sources[i]
	if src.Version != edit.Version {
		return nil, errResetsChanged
	}
	j := slices.IndexFunc(src.Levels, func(l CacheResetLevel) bool { return l.Level == level })
	if j < 0 {
		return nil, fmt.Errorf("the node lists no %s level for %q", level, edit.Form.Database)
	}
	statement, err := edit.Form.statement(src.Levels[j])
	if err != nil {
		return nil, err
	}
	return []string{statement}, nil
}

func (s *Server) sourceCacheResetsRead(w http.ResponseWriter, r *http.Request, token string, p *person) {
	if !slices.Contains(p.rights.Views, "source_cache_resets") {
		problem(w, http.StatusForbidden, "forbidden",
			"your rights do not read the cache reset scripts (or the node has no platform.source_cache_resets)")
		return
	}
	read, err := s.readCacheResets(r.Context(), token, r.URL.Query().Get("group"))
	if err != nil {
		policyProblem(w, err)
		return
	}
	answer(w, read)
}

func (s *Server) sourceCacheResetPreview(w http.ResponseWriter, r *http.Request, token string, _ *person) {
	var edit CacheResetEdit
	if err := decodeStrictUpTo(r, &edit, 3*MaxScriptBytes); err != nil {
		problem(w, http.StatusBadRequest, "bad_request", "send {\"form\": {...}, \"version\": ...}")
		return
	}
	statements, err := s.composedCacheReset(r.Context(), token, &edit)
	if err != nil {
		cacheResetProblem(w, err)
		return
	}
	answer(w, GrantWritten{Statements: statements, Answers: []*Answer{}})
}

// sourceCacheResetWrite runs the edit's statement on one node that writes, and answers what it said.
func (s *Server) sourceCacheResetWrite(w http.ResponseWriter, r *http.Request, token string, p *person) {
	var edit CacheResetEdit
	if err := decodeStrictUpTo(r, &edit, 3*MaxScriptBytes); err != nil {
		problem(w, http.StatusBadRequest, "bad_request", "send {\"form\": {...}, \"version\": ...}")
		return
	}
	statements, err := s.composedCacheReset(r.Context(), token, &edit)
	if err == nil && !slices.Equal(statements, edit.Statements) {
		err = errNotShown
	}
	if err != nil {
		cacheResetProblem(w, err)
		return
	}
	out, err := s.writeAnswered(r.Context(), token, statements)
	if err != nil {
		policyProblem(w, err)
		return
	}
	if out.Refused != nil {
		// the catalog and the level, never the script's text
		s.Log.Info("a cache reset script not written", "database", edit.Form.Database, "level", edit.Form.Level,
			"by", p.subject, "error", out.Refused.Message)
	}
	answer(w, out)
}

func cacheResetProblem(w http.ResponseWriter, err error) {
	if errors.Is(err, errResetsChanged) {
		problem(w, http.StatusConflict, "resets_changed", err.Error())
		return
	}
	grantProblem(w, err)
}
