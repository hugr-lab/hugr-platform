package console

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/hugr-lab/hugr-platform/internal/audit"
)

// spec 025: a source's metadata cache reset on every node (duckdb-acl spec 214) - after a change made outside acl (a
// migration, an ETL tool, an ACL NATIVE DDL), which no node's extension saw. The console runs
// platform.refresh_source on one node as the person (the cluster bundle); acl writes the change to the policy's log,
// and every node resets that attached catalog's cache (spec 213's notices, spec 023's relay). A pipeline that made such
// a change calls the same route with its own token.

// SourceRefresh is `POST policy/sources/{database}/refresh`: the schema and the table, when the refresh is narrower
// than the whole source.
type SourceRefresh struct {
	Schema string `json:"schema,omitempty"`
	Table  string `json:"table,omitempty"`
}

// SourceRefreshed is its answer: the node that wrote the refresh, and what it named.
type SourceRefreshed struct {
	Node     string `json:"node"`
	Database string `json:"database"`
	Schema   string `json:"schema,omitempty"`
	Table    string `json:"table,omitempty"`
}

// statement is `SELECT platform.refresh_source('<database>'[, '<schema>'[, '<table>']])`, each name a literal.
func (in SourceRefresh) statement(database string) (string, error) {
	if in.Table != "" && in.Schema == "" {
		return "", errors.New("name the table's schema too")
	}
	args := []string{}
	for _, name := range []string{database, in.Schema, in.Table} {
		if name == "" {
			continue
		}
		lit, ok := literal(name)
		if !ok {
			return "", errors.New("a name the console does not write: no control character, at most 1024 bytes")
		}
		args = append(args, lit)
	}
	return "SELECT platform.refresh_source(" + strings.Join(args, ", ") + ")", nil
}

// sourceRefresh runs the refresh on a node that writes and records it: the person and the names, never anything else.
func (s *Server) sourceRefresh(w http.ResponseWriter, r *http.Request, token string, p *person) {
	var in SourceRefresh
	if err := decodeStrict(r, &in); err != nil && !errors.Is(err, io.EOF) {
		problem(w, http.StatusBadRequest, "bad_request", "send {\"schema\", \"table\"}, both optional, or nothing")
		return
	}
	database := r.PathValue("database")
	if database == "" {
		problem(w, http.StatusBadRequest, "bad_request", "name the source")
		return
	}
	statement, err := in.statement(database)
	if err != nil {
		grantProblem(w, err)
		return
	}
	ctx := r.Context()
	_, node, err := s.write(ctx, token, statement)
	event := audit.Event{Kind: "source.refresh", Actor: audit.Person, Subject: p.subject, Via: audit.ViaConsole,
		Resource: "source/" + database, Attrs: []audit.Attr{audit.String("hugr.database", database)}}
	if in.Schema != "" {
		event.Attrs = append(event.Attrs, audit.String("hugr.schema", in.Schema))
	}
	if in.Table != "" {
		event.Attrs = append(event.Attrs, audit.String("hugr.table", in.Table))
	}
	if node != nil {
		event.Node = node.Label
	}
	if err != nil {
		var refused *NodeError
		event.Outcome, event.ReasonCode, event.Reason = audit.Failed, "node", "no node wrote the refresh"
		if errors.As(err, &refused) {
			event.Outcome, event.Reason = audit.Refused, "the node refused the refresh"
		}
		s.Audit.Emit(ctx, event)
		policyProblem(w, err)
		return
	}
	s.Audit.Emit(ctx, event)
	s.Log.Info("a source refreshed on every node", "database", database, "schema", in.Schema, "table", in.Table,
		"by", p.subject)
	answer(w, SourceRefreshed{Node: node.Label, Database: database, Schema: in.Schema, Table: in.Table})
}
