package flightproxy

import (
	"context"
	"io"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"

	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
	"github.com/hugr-lab/hugr-platform/internal/front/flightwire"
	"github.com/hugr-lab/hugr-platform/internal/front/route"
)

// A Flight session moves to another node (spec 040) when its node is leaving: the next statement it begins is sent to
// a node that takes new sessions, which makes the session from the client's state cookie (duckdb-acl spec 135), and the
// old node is told to end its own. What the front has to know of the session beyond its cookies - whether another of
// its calls runs, which prepared statements it holds - is kept here, for as long as the client's connection is open.

// held is a client connection's sessions, by their cookie. It goes with the connection.
type held struct {
	mu       sync.Mutex
	sessions map[string]*session
}

// session is one Flight session as its calls through this front show it.
type session struct {
	of       *held
	id       string
	running  int
	prepared map[string]bool // the handles of its open prepared statements
}

type heldKey struct{}

// clients gives each client connection its sessions.
type clients struct{}

func (clients) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return context.WithValue(ctx, heldKey{}, &held{sessions: map[string]*session{}})
}
func (clients) HandleConn(context.Context, stats.ConnStats)                     {}
func (clients) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context { return ctx }
func (clients) HandleRPC(context.Context, stats.RPCStats)                       {}

// enter a call of the session its cookie names; nil when it names none.
func enter(ctx context.Context, md metadata.MD) *session {
	h, _ := ctx.Value(heldKey{}).(*held)
	id := route.Cookie(md.Get("cookie"), route.SessionCookie)
	if h == nil || id == "" {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.sessions[id]
	if s == nil {
		s = &session{of: h, id: id, prepared: map[string]bool{}}
		h.sessions[id] = s
	}
	s.running++
	return s
}

// leave at the call's end.
func (s *session) leave() {
	if s == nil {
		return
	}
	s.of.mu.Lock()
	defer s.of.mu.Unlock()
	if s.running--; s.running == 0 && len(s.prepared) == 0 {
		delete(s.of.sessions, s.id)
	}
}

// opened: a prepared statement the session holds from now on.
func (s *session) opened(handle string) {
	if s == nil || handle == "" {
		return
	}
	s.of.mu.Lock()
	defer s.of.mu.Unlock()
	s.prepared[handle] = true
}

func (s *session) closed(handle string) {
	if s == nil {
		return
	}
	s.of.mu.Lock()
	defer s.of.mu.Unlock()
	delete(s.prepared, handle)
}

// free: nothing but the call that asks holds the session on its node - no other call, no open prepared statement. One
// whose node is not in the fleet any more is gone with it.
func (s *session) free(view *fleet.View) bool {
	s.of.mu.Lock()
	defer s.of.mu.Unlock()
	if s.running > 1 {
		return false
	}
	for handle := range s.prepared {
		if label := route.ConnectionLabel(handle); label == "" || view.Node(label) != nil {
			return false
		}
	}
	return true
}

// moveTo is the node a routed call takes its session to; nil: the call goes where its cookie says. A session whose
// token has expired stays: its node serves it on, and no other node would take it.
func (p *Proxy) moveTo(from *fleet.Node, s *session, name string, md metadata.MD, first []byte,
	view *fleet.View) *fleet.Node {
	if from == nil || s == nil || !from.Leaving() || !flightwire.Begins(name, first) ||
		route.Pinned(route.Cookie(md.Get("cookie"), route.StateCookie)) ||
		route.Expired(md.Get("authorization"), time.Now()) || !s.free(view) {
		return nil
	}
	return view.Choose(fleet.Flight, []string{from.Group()}, map[string]bool{from.Label: true}, time.Now(), p.random())
}

// CloseWait is how long the old node may take to end a session that moved.
const CloseWait = 10 * time.Second

// closeSession ends a session that moved on the node it left: Flight's CloseSession, under the call's own cookies and
// token, which the front keeps no longer than that. One that does not get through ends by the node's idle timeout.
func (p *Proxy) closeSession(n *fleet.Node, md metadata.MD) {
	conn, err := p.conn(n)
	if err != nil {
		return
	}
	own := metadata.MD{"cookie": md.Get("cookie"), "authorization": md.Get("authorization")}
	go func() {
		ctx, cancel := context.WithTimeout(metadata.NewOutgoingContext(context.Background(), own), CloseWait)
		defer cancel()
		s, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, service+"DoAction")
		if err != nil {
			return
		}
		// Action{type = 1: "CloseSession"}, its body an empty CloseSessionRequest
		action := append([]byte{1<<3 | 2, byte(len(closeAction))}, closeAction...)
		if s.SendMsg(&frame{data: mem.BufferSlice{mem.SliceBuffer(action)}}) != nil || s.CloseSend() != nil {
			return
		}
		for err == nil {
			var f frame
			if err = s.RecvMsg(&f); err == nil {
				f.free()
			}
		}
		if err != io.EOF && p.Report != nil && p.Report.Log != nil {
			p.Report.Log.Warn("a moved session was not closed on the node it left", "node", n.Label)
		}
	}()
}

const closeAction = "CloseSession"
