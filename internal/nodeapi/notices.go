package nodeapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"
)

// NoticeWait is how long a long poll of /v1/policy-notices waits for a notice before it answers 204: under the node
// API's 30-second write timeout.
const NoticeWait = 25 * time.Second

// PolicyWritten is a node's POST /v1/policy-written (spec 023, hugr-node spec 057): the version its policy write made.
type PolicyWritten struct {
	Version *int64 `json:"version"`
}

// policyWritten takes a version a node's write made; the relay writes it within its window, never before the answer.
func (s *Server) policyWritten(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	node := s.node(w, r)
	if node == nil {
		return
	}
	if s.Notices == nil {
		http.Error(w, "this orchestrator relays no policy notices", http.StatusServiceUnavailable)
		return
	}
	var req PolicyWritten
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&req); err != nil || req.Version == nil {
		http.Error(w, "send {\"version\": <the policy version>}", http.StatusBadRequest)
		return
	}
	s.Notices.Report(node.Platform.Name, *req.Version)
	w.WriteHeader(http.StatusNoContent)
}

// policyNotices answers a node's long poll: the platform's newest notice once its sequence differs from after (at
// once without after), or 204 after NoticeWait with none.
func (s *Server) policyNotices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	node := s.node(w, r)
	if node == nil {
		return
	}
	if s.Notices == nil {
		http.Error(w, "this orchestrator relays no policy notices", http.StatusServiceUnavailable)
		return
	}
	var after *int64
	if v := r.URL.Query().Get("after"); v != "" {
		seq, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			http.Error(w, "after is the seq of the last notice answered", http.StatusBadRequest)
			return
		}
		after = &seq
	}
	wait := s.NoticeWait
	if wait <= 0 {
		wait = NoticeWait
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	notice, ok := s.Notices.Wait(ctx, node.Platform.Name, after)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(notice)
}
