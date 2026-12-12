package nodeapi

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/build"
	"github.com/hugr-lab/hugr-platform/internal/extstore"
)

// EnsureRequest is a node's POST /v1/extensions (spec 021, hugr-node spec 056).
type EnsureRequest struct {
	Name     string `json:"name"`
	Source   string `json:"source"`
	Version  string `json:"version"`
	Update   bool   `json:"update"`
	DuckDB   string `json:"duckdb"`
	Platform string `json:"platform"`
}

// EnsureAnswer is its 200.
type EnsureAnswer struct {
	Name      string `json:"name"`
	Source    string `json:"source"`
	Version   string `json:"version"`
	Set       string `json:"set"`
	NextStart bool   `json:"next_start"`
}

var (
	plainName = regexp.MustCompile(`^[a-z0-9_]{1,63}$`)
	part      = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)
)

// ensure answers a node's ask for an extension in its set: the orchestrator fetches it from the source named, verifies
// it, re-signs it and writes it before the answer; a refusal is one sentence.
func (s *Server) ensure(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	node := s.node(w, r)
	if node == nil {
		return
	}
	if s.Store == nil {
		http.Error(w, "this orchestrator keeps no extension store", http.StatusServiceUnavailable)
		return
	}
	var req EnsureRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || !plainName.MatchString(req.Name) ||
		!plainName.MatchString(req.Source) || !part.MatchString(req.DuckDB) || !part.MatchString(req.Platform) ||
		(req.Version != "" && !part.MatchString(req.Version)) {
		http.Error(w, "send {\"name\", \"source\", \"version\", \"update\", \"duckdb\", \"platform\"}", http.StatusBadRequest)
		return
	}
	set := node.Pod.Annotations[build.AnnotationExtensionSet]
	if set == "" {
		http.Error(w, "the node's pod mounts no set of the store", http.StatusConflict)
		return
	}
	p := node.Platform
	if !slices.ContainsFunc(p.Spec.Extensions.Sources, func(src v1alpha1.ExtensionSourceSpec) bool { return src.Name == req.Source }) {
		s.recordEnsure(r, node, req, extstore.Result{Outcome: extstore.Untrusted})
		http.Error(w, "the platform does not trust the source "+req.Source, http.StatusForbidden)
		return
	}
	res := s.Store.Ensure(r.Context(), p, extstore.Request{Name: req.Name, Source: req.Source, Version: req.Version,
		DuckDB: req.DuckDB, Platform: req.Platform, Update: req.Update, By: node.Pod.Name}, set)
	if res.Outcome != extstore.Present {
		s.recordEnsure(r, node, req, res)
	}
	switch res.Outcome {
	case extstore.Present, extstore.Stored, extstore.NextSet:
		answer := EnsureAnswer{Name: req.Name, Source: req.Source, Version: req.Version, Set: set,
			NextStart: res.Outcome == extstore.NextSet}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	case extstore.Untrusted:
		http.Error(w, res.Reason, http.StatusForbidden)
	case extstore.Conflict:
		http.Error(w, res.Reason, http.StatusConflict)
	case extstore.Failed:
		http.Error(w, res.Reason, http.StatusBadGateway)
	default:
		http.Error(w, res.Reason, http.StatusServiceUnavailable)
	}
}

// recordEnsure is the audit's extension.ensure: a node's ask answered with something other than "present".
func (s *Server) recordEnsure(r *http.Request, node *Node, req EnsureRequest, res extstore.Result) {
	e := audit.Event{Kind: "extension.ensure", Reason: res.Reason, Actor: audit.Node, Subject: node.Pod.Name,
		Via: audit.ViaNodeAPI, Group: node.Group.Name, Pod: node.Pod.Name,
		Attrs: []audit.Attr{audit.String("hugr.extension", req.Name), audit.String("hugr.source", req.Source),
			audit.String("hugr.version", req.Version), audit.String("hugr.answer", string(res.Outcome))}}
	switch res.Outcome {
	case extstore.Stored, extstore.NextSet:
		e.Outcome = audit.Done
	case extstore.Untrusted, extstore.Conflict:
		e.Outcome = audit.Refused
	default:
		e.Outcome = audit.Failed
	}
	s.Audit.Emit(r.Context(), e)
}

// SourceAnswer is one source in GET /v1/extensions/sources.
type SourceAnswer struct {
	Name      string      `json:"name"`
	URL       string      `json:"url"`
	Keys      string      `json:"keys"`
	Auth      string      `json:"auth"`
	AuthState string      `json:"auth_state"`
	LastFetch *FetchState `json:"last_fetch"`
}

// FetchState is a source's last fetch.
type FetchState struct {
	At      string `json:"at"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

// sources answers the platform's sources (platform.extension_sources): names, URLs and secret names only.
func (s *Server) sources(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	node := s.node(w, r)
	if node == nil {
		return
	}
	p := node.Platform
	resolved := extstore.SourcesOf(p.Spec.Extensions.Sources)
	states := map[string]v1alpha1.ExtensionSourceStatus{}
	if p.Status.Extensions != nil {
		for _, st := range p.Status.Extensions.Sources {
			states[st.Name] = st
		}
	}
	answer := struct {
		Sources []SourceAnswer `json:"sources"`
	}{Sources: []SourceAnswer{}}
	for _, spec := range p.Spec.Extensions.Sources {
		src := resolved[spec.Name]
		st := states[spec.Name]
		a := SourceAnswer{Name: spec.Name, URL: src.URL, Keys: src.Keys, Auth: spec.Auth, AuthState: st.AuthState}
		if a.AuthState == "" {
			a.AuthState = "public"
			if spec.Auth != "" {
				a.AuthState = "unknown"
			}
		}
		if f := st.LastFetch; f != nil {
			a.LastFetch = &FetchState{At: f.At.UTC().Format("2006-01-02T15:04:05Z"), Outcome: f.Outcome, Reason: f.Reason}
		}
		answer.Sources = append(answer.Sources, a)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

// StoreEntry is one entry of the node's set in GET /v1/extensions/store.
type StoreEntry struct {
	Name          string `json:"name"`
	Platform      string `json:"platform"`
	Source        string `json:"source"`
	Version       string `json:"version"`
	FooterVersion string `json:"footer_version"`
	SourceKey     string `json:"source_key"`
	SHA256        string `json:"sha256"`
	FetchedAt     string `json:"fetched_at"`
}

// store answers the node's set and its entries with their provenance (platform.extension_store).
func (s *Server) store(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	node := s.node(w, r)
	if node == nil {
		return
	}
	if s.Store == nil {
		http.Error(w, "this orchestrator keeps no extension store", http.StatusServiceUnavailable)
		return
	}
	set := node.Pod.Annotations[build.AnnotationExtensionSet]
	meta, err := s.Store.Store.Set(set)
	if err != nil {
		http.Error(w, "the node's set is not in the store", http.StatusConflict)
		return
	}
	entries, err := s.Store.Store.Entries(set)
	if err != nil {
		http.Error(w, "the store cannot be read now", http.StatusServiceUnavailable)
		return
	}
	answer := struct {
		Set     string       `json:"set"`
		DuckDB  string       `json:"duckdb"`
		Entries []StoreEntry `json:"entries"`
	}{Set: set, DuckDB: meta.DuckDB, Entries: []StoreEntry{}}
	for _, e := range entries {
		answer.Entries = append(answer.Entries, StoreEntry{Name: e.Name, Platform: e.Platform, Source: e.Source,
			Version: e.Version, FooterVersion: e.FooterVersion, SourceKey: e.SourceKey, SHA256: e.SHA256,
			FetchedAt: e.FetchedAt.UTC().Format("2006-01-02T15:04:05Z")})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

