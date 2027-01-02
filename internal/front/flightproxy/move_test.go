package flightproxy

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
)

// The few Flight SQL messages a move is decided by, as protobuf writes them; each is under 128 bytes.
func pb(number byte, value string) string {
	return string([]byte{number<<3 | 2, byte(len(value))}) + value
}
func command(kind, value string) string {
	return pb(1, "type.googleapis.com/arrow.flight.protocol.sql."+kind) + pb(2, value)
}
func query(kind, value string) string { return pb(2, command(kind, value)) } // a FlightDescriptor
func prepare() string                 { return pb(1, "CreatePreparedStatement") }
func closePrepared(handle string) string {
	return pb(1, "ClosePreparedStatement") + pb(2, command("ActionClosePreparedStatementRequest", pb(1, handle)))
}

var aQuery = query("CommandStatementQuery", pb(1, "SELECT 1"))

// seen is what a node was asked, with the metadata of each call.
type seen struct {
	mu    sync.Mutex
	names []string
	mds   []metadata.MD
}

func (n *seen) all() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.names)
}

// has waits for a call: the old node is told of the move after the client has its answer.
func (n *seen) has(call string) bool {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if slices.Contains(n.all(), call) {
			return true
		}
	}
	return false
}

// record each call as its method, or an action as its type, and answer with the node's label - a prepared statement's
// creation with a handle of the node's.
func record(to *seen, then func(*fakeNode, string, []string, grpc.ServerStream) error) func(*fakeNode, string,
	[]string, grpc.ServerStream) error {
	return func(n *fakeNode, name string, got []string, s grpc.ServerStream) error {
		if name == "DoAction" {
			name = got[0][2 : 2+got[0][1]]
		}
		md, _ := metadata.FromIncomingContext(s.Context())
		to.mu.Lock()
		to.names, to.mds = append(to.names, name), append(to.mds, md)
		to.mu.Unlock()
		if then != nil && name != closeAction {
			return then(n, name, got, s)
		}
		if name == "CreatePreparedStatement" {
			return send(s, pb(1, command("ActionCreatePreparedStatementResult", pb(1, n.label+".AB"))))
		}
		return send(s, n.label)
	}
}

func leaving(n fleet.Node) fleet.Node {
	n.Lease.Summary.Draining, n.Lease.Summary.AdmitSession = true, false
	return n
}

func state(text string) string { return base64.RawURLEncoding.EncodeToString([]byte(text)) }

func cookies(state string) metadata.MD {
	jar := "acl_flight_session_id=s1; acl_node=node-a"
	if state != "" {
		jar += "; acl_session_state=" + state
	}
	return metadata.Pairs("cookie", jar, "authorization", "Bearer t", "x-acl-view-as", "r")
}

func TestSessionMovesOffALeavingNode(t *testing.T) {
	prepared := query("CommandPreparedStatementQuery", pb(1, "node-a.AB"))
	for _, c := range []struct {
		name, method, message string
		state                 string
		want                  string
	}{
		{"a query", "GetFlightInfo", aQuery, "", "node-b"},
		{"its settings go with it", "GetFlightInfo", aQuery, state(`{"v":1,"p":"x","set":{"TimeZone":"UTC"}}`), "node-b"},
		{"a statement to prepare", "DoAction", prepare(), "", "node-b"},
		{"an update's text", "DoPut", pb(1, query("CommandStatementUpdate", pb(1, "DELETE FROM t"))), "", "node-b"},
		{"a transaction", "GetFlightInfo", aQuery, state(`{"v":1,"pinned":["transaction"]}`), "node-a"},
		{"a temporary table", "GetFlightInfo", aQuery, state(`{"v":1,"pinned":["temp"]}`), "node-a"},
		{"a pin of a later node", "GetFlightInfo", aQuery, state(`{"v":1,"pinned":["new"]}`), "node-a"},
		{"a later state", "GetFlightInfo", aQuery, state(`{"v":2}`), "node-a"},
		{"no state at all", "GetFlightInfo", aQuery, "!", "node-a"},
		{"a prepared statement's run", "GetFlightInfo", prepared, "", "node-a"},
		{"a ticket", "DoGet", pb(1, command("TicketStatementQuery", pb(1, "node-a.CD"))), "", "node-a"},
		{"a catalog command", "GetFlightInfo", query("CommandGetTables", ""), "", "node-a"},
		{"an ingest", "DoPut", pb(1, query("CommandStatementIngest", pb(2, "t"))), "", "node-a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var onA, onB seen
			a, b := startNode(t, "node-a", record(&onA, nil)), startNode(t, "node-b", record(&onB, nil))
			r := start(t, leaving(member(a, "general", true, true)), member(b, "general", true, true))
			got := r.call(t, c.method, cookies(c.state), c.message)
			if got.err != nil || len(got.messages) != 1 || !strings.Contains(got.messages[0], c.want) {
				t.Fatalf("answered by %q (%v), want %s", got.messages, got.err, c.want)
			}
			if c.want == "node-a" {
				if len(onB.all()) != 0 || slices.Contains(onA.all(), closeAction) {
					t.Errorf("the session stays: a %q, b %q", onA.all(), onB.all())
				}
				return
			}
			if !onA.has(closeAction) || len(onA.all()) != 1 {
				t.Fatalf("the old node is told to end the session, and nothing else: %q", onA.all())
			}
			md := onA.mds[0]
			if md.Get("cookie")[0] != cookies(c.state).Get("cookie")[0] || md.Get("authorization")[0] != "Bearer t" ||
				len(md.Get("x-acl-view-as")) != 0 {
				t.Errorf("by the call's cookies and token: %v", md)
			}
		})
	}
}

func TestSessionWithAnExpiredTokenStays(t *testing.T) {
	a, b := startNode(t, "node-a", ok), startNode(t, "node-b", ok)
	r := start(t, leaving(member(a, "general", true, true)), member(b, "general", true, true))
	for want, exp := range map[string]time.Time{"node-a": time.Now(), "node-b": time.Now().Add(time.Hour)} {
		md := cookies("")
		md.Set("authorization", fmt.Sprintf("Bearer e30.%s.c2ln", state(fmt.Sprintf(`{"exp":%d}`, exp.Unix()))))
		if got := r.call(t, "GetFlightInfo", md, aQuery); got.err != nil || !strings.HasPrefix(got.messages[0], want) {
			t.Errorf("a token until %s: %+v, want %s", exp, got, want)
		}
	}
}

func TestSessionStaysWithNowhereToGo(t *testing.T) {
	a, b, c := startNode(t, "node-a", ok), startNode(t, "node-b", ok), startNode(t, "node-c", ok)
	// another group's node, and one of its own that takes no new session
	r := start(t, leaving(member(a, "general", true, true)), member(b, "etl", false, true),
		member(c, "general", true, false))
	got := r.call(t, "GetFlightInfo", cookies(""), aQuery)
	if got.err != nil || !strings.HasPrefix(got.messages[0], "node-a") {
		t.Fatalf("the session stays: %+v", got)
	}
	// a node that serves on is left by nobody
	r.fleet.Set(fleet.NewView([]fleet.Node{member(a, "general", true, true), member(b, "general", true, true)}))
	for range 10 {
		if got := r.call(t, "GetFlightInfo", cookies(""), aQuery); !strings.HasPrefix(got.messages[0], "node-a") {
			t.Fatalf("a call goes where its cookie says: %+v", got)
		}
	}
	// a client that names no session has none to move
	r.fleet.Set(fleet.NewView([]fleet.Node{leaving(member(a, "general", true, true)), member(b, "general", true, true)}))
	if got := r.call(t, "GetFlightInfo", metadata.Pairs("cookie", "acl_node=node-a"), aQuery); !strings.HasPrefix(
		got.messages[0], "node-a") {
		t.Fatalf("a call without a session: %+v", got)
	}
}

func TestOpenPreparedStatementHoldsTheSession(t *testing.T) {
	var onA, onB seen
	a, b := startNode(t, "node-a", record(&onA, nil)), startNode(t, "node-b", record(&onB, nil))
	up, down := member(a, "general", true, true), member(b, "general", true, true)
	r := start(t, up, down)
	if got := r.call(t, "DoAction", cookies(""), prepare()); got.err != nil {
		t.Fatal(got.err)
	}
	gone := leaving(member(a, "general", true, true))
	r.fleet.Set(fleet.NewView([]fleet.Node{gone, down}))
	for _, call := range [][2]string{{"GetFlightInfo", aQuery}, {"DoAction", prepare()}} {
		if got := r.call(t, call[0], cookies(""), call[1]); !strings.Contains(got.messages[0], "node-a") {
			t.Fatalf("the session holds a prepared statement: %+v", got)
		}
	}
	// another session on the same client connection holds none
	other := metadata.Pairs("cookie", "acl_flight_session_id=s2; acl_node=node-a")
	if got := r.call(t, "GetFlightInfo", other, aQuery); got.messages[0] != "node-b" {
		t.Fatalf("another session's statements are its own: %+v", got)
	}
	// both handles are one in this test: one close ends them
	if got := r.call(t, "DoAction", cookies(""), closePrepared("node-a.AB")); got.messages[0] != "node-a" {
		t.Fatalf("the close goes to its node: %+v", got)
	}
	if got := r.call(t, "GetFlightInfo", cookies(""), aQuery); got.messages[0] != "node-b" {
		t.Fatalf("nothing holds it any more: %+v", got)
	}
}

func TestRunningCallHoldsTheSession(t *testing.T) {
	var onB seen
	release := make(chan struct{})
	a := startNode(t, "node-a", func(n *fakeNode, name string, _ []string, s grpc.ServerStream) error {
		if err := send(s, n.label); err != nil || name != "DoGet" {
			return err
		}
		<-release // a result still read
		return nil
	})
	b := startNode(t, "node-b", record(&onB, nil))
	r := start(t, leaving(member(a, "general", true, true)), member(b, "general", true, true))
	ctx, cancel := context.WithTimeout(metadata.NewOutgoingContext(context.Background(), cookies("")), 10*time.Second)
	defer cancel()
	stream, err := r.conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true, ClientStreams: true}, service+"DoGet")
	if err != nil {
		t.Fatal(err)
	}
	ticket := pb(1, command("TicketStatementQuery", pb(1, "node-a.CD")))
	if err := stream.SendMsg(&frame{data: mem.BufferSlice{mem.SliceBuffer([]byte(ticket))}}); err != nil {
		t.Fatal(err)
	}
	var f frame
	if err := stream.RecvMsg(&f); err != nil {
		t.Fatal(err)
	}
	f.free()
	if got := r.call(t, "GetFlightInfo", cookies(""), aQuery); got.messages[0] != "node-a" {
		t.Fatalf("a result is read on the node: %+v", got)
	}
	close(release)
	if err := stream.RecvMsg(&f); err != io.EOF {
		t.Fatalf("the result ends as it would: %v", err)
	}
	// the front's side of the call ends a moment after the client saw its end
	for deadline := time.Now().Add(5 * time.Second); len(onB.all()) == 0; {
		if r.call(t, "GetFlightInfo", cookies(""), aQuery); time.Now().After(deadline) {
			t.Fatal("the session did not move once its result was read")
		}
	}
}

func TestAnErrorOfTheNewNodeIsTheClients(t *testing.T) {
	var onA, onB, onC seen
	a := startNode(t, "node-a", record(&onA, nil))
	refuses := func(*fakeNode, string, []string, grpc.ServerStream) error {
		return status.Error(codes.Unauthenticated, "acl: authentication failed")
	}
	b, c := startNode(t, "node-b", record(&onB, refuses)), startNode(t, "node-c", record(&onC, refuses))
	r := start(t, leaving(member(a, "general", true, true)), member(b, "general", true, true),
		member(c, "general", true, true))
	got := r.call(t, "GetFlightInfo", cookies(""), aQuery)
	if status.Code(got.err) != codes.Unauthenticated || len(onB.all())+len(onC.all()) != 1 {
		t.Fatalf("one node judged it, and its answer is the client's: %v, b %q, c %q", got.err, onB.all(), onC.all())
	}
	if !onA.has(closeAction) || len(onA.all()) != 1 {
		t.Errorf("the old session is ended, the statement not sent back: %q", onA.all())
	}
}

func TestASessionItsNodeSentAwayIsEnded(t *testing.T) {
	for _, c := range []struct {
		name, refusal string
		cookies       metadata.MD
		prepared      bool // the session has a statement open on its node
		ended         bool
	}{
		{"a node that drains", "acl: node is draining - not accepting new sessions", cookies(""), false, true},
		{"a full node", "acl: node at capacity - it seats no new session now; try another node", cookies(""), false, true},
		{"what is open there is not cut", "acl: node is draining - not accepting new sessions", cookies(""), true, false},
		{"a call without a session", "acl: node is draining - not accepting new sessions",
			metadata.Pairs("cookie", "acl_node=node-a"), false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var onA, onB seen
			a := startNode(t, "node-a", record(&onA, func(n *fakeNode, name string, _ []string, s grpc.ServerStream) error {
				if name == "CreatePreparedStatement" {
					return send(s, pb(1, command("ActionCreatePreparedStatementResult", pb(1, n.label+".AB"))))
				}
				return status.Error(codes.Unavailable, c.refusal)
			}))
			b := startNode(t, "node-b", record(&onB, nil))
			// the front sees nothing of it yet: both nodes serve
			r := start(t, member(a, "general", true, true), member(b, "general", true, true))
			if c.prepared {
				r.call(t, "DoAction", c.cookies, prepare())
			}
			if got := r.call(t, "GetFlightInfo", c.cookies, aQuery); got.err != nil || got.messages[0] != "node-b" {
				t.Fatalf("the other node takes the call: %+v", got)
			}
			if c.ended {
				if !onA.has(closeAction) {
					t.Errorf("the session is ended where it was: %q", onA.all())
				}
				return
			}
			time.Sleep(50 * time.Millisecond) // for an end that must not come
			if slices.Contains(onA.all(), closeAction) {
				t.Errorf("nothing is ended: %q", onA.all())
			}
		})
	}
}

func TestNoNodeTookTheSession(t *testing.T) {
	var onA, onB, onC seen
	a := startNode(t, "node-a", record(&onA, nil))
	full := func(*fakeNode, string, []string, grpc.ServerStream) error {
		return status.Error(codes.Unavailable, "acl: node at capacity - it seats no new session now; try another node")
	}
	b, c := startNode(t, "node-b", record(&onB, full)), startNode(t, "node-c", record(&onC, full))
	nodes := []fleet.Node{leaving(member(a, "general", true, true)), member(b, "general", true, true),
		member(c, "general", true, true)}
	r := start(t, nodes...)
	got := r.call(t, "GetFlightInfo", cookies(""), aQuery)
	if status.Code(got.err) != codes.Unavailable || len(onB.all()) != 1 || len(onC.all()) != 1 {
		t.Fatalf("a full node passes the call on, as for any new session: %v, b %q, c %q", got.err, onB.all(), onC.all())
	}
	if len(onA.all()) != 0 {
		t.Errorf("nobody took the session, so it is not ended: %q", onA.all())
	}
}
