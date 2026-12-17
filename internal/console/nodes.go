package console

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apache/arrow-go/v18/arrow/flight"
	"github.com/apache/arrow-go/v18/arrow/flight/flightsql"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
	"github.com/hugr-lab/hugr-platform/internal/front/route"
)

// Result of a statement: its columns and rows, each value as encoding/json marshals it.
type Result struct {
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
}

// Records are the rows as objects by column name.
func (r *Result) Records() []map[string]any {
	out := make([]map[string]any, 0, len(r.Rows))
	for _, row := range r.Rows {
		record := make(map[string]any, len(r.Columns))
		for i, c := range r.Columns {
			if i < len(row) {
				record[c] = row[i]
			}
		}
		out = append(out, record)
	}
	return out
}

// Answer is what a management statement answers (duckdb-acl spec 179): one row, ok and message - a false says what did
// not happen, a message what the node says beside a write (a count, a grant's hint); a STRUCT answer's own fields
// follow the pair as columns of their own (hugr-node's CLUSTER forms), kept in Fields. A refusal is an error, never an
// answer.
type Answer struct {
	OK      bool           `json:"ok"`
	Message string         `json:"message"`
	Fields  map[string]any `json:"-"`
}

// errNotAnAnswer is a result that is no management answer: not one row with ok and message.
var errNotAnAnswer = errors.New("the node answered no (ok, message) row")

// AnswerOf reads the answer of a management statement's result. An ok that is NULL or no boolean is not ok - the node
// never answers one, and the console must not read it as done.
func AnswerOf(r *Result) (Answer, error) {
	if r == nil || len(r.Rows) != 1 {
		return Answer{}, errNotAnAnswer
	}
	record := r.Records()[0]
	ok, hasOK := record["ok"]
	message, hasMessage := record["message"]
	if !hasOK || !hasMessage {
		return Answer{}, errNotAnAnswer
	}
	out := Answer{Fields: record}
	out.OK, _ = ok.(bool)
	out.Message, _ = message.(string)
	return out, nil
}

// NodeError is a node's refusal: its gRPC code and its message, passed to the person as the message only.
type NodeError struct {
	Code    codes.Code
	Message string
	// Groups are the resource groups that serve the person, when the node refused it as another group's
	// (duckdb-acl spec 096: the trailer x-acl-resource-groups).
	Groups []string
}

func (e *NodeError) Error() string { return e.Message }

// Unreachable is a node that did not answer: no connection, or no answer before the deadline.
var errUnreachable = errors.New("the node did not answer")

// errTimedOut: the node took longer than the call's deadline - it may still be at it, so the call is not sent to
// another node (an unreachable one, still).
var errTimedOut = fmt.Errorf("%w in time", errUnreachable)

// Caller runs a statement on a node with a person's token.
type Caller interface {
	Query(ctx context.Context, node fleet.Node, token, statement string) (*Result, error)
}

// Pool is the console's Caller over Flight SQL (spec 003): one gRPC channel per node, and no session kept on any:
// every call carries the person's token as its bearer and no cookie, so the node seats a session for that call alone
// and closes it on the call's way out (duckdb-acl spec 050) - the console occupies a node's seats only while it asks,
// leaves nothing to idle out, and a draining node seats the call of a person who may resume it (spec 066's
// addendum). The pool keeps no token.
type Pool struct {
	// Namespace of the nodes: a node is dialled by its pod's address with its group's TLS name
	// (hugr-node-<group>.<ns>.svc), as the front does (spec 002).
	Namespace string
	// Roots are the platform's CA bundle; a new pool restarts the channels.
	Roots func(context.Context) (*x509.CertPool, error)
	// Timeout of one statement, 15 s when zero.
	Timeout time.Duration

	mu       sync.Mutex
	channels map[string]*channel
}

type channel struct {
	address  string
	roots    *x509.CertPool
	client   *flightsql.Client
	notAfter time.Time // the doors' certificate, as the last handshake showed it
}

// channelLinger is how long a channel replaced by a new address or CA bundle stays open for the calls still on it.
const channelLinger = time.Minute

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (p *Pool) timeout() time.Duration {
	if p.Timeout > 0 {
		return p.Timeout
	}
	return 15 * time.Second
}

// callTimeout carries a statement's own deadline in its context: a read the node takes long over (a catalog's check
// against its sources, what exposes a source) waits longer than a page's quick read.
type callTimeout struct{}

// withCallTimeout gives the statements called with ctx this deadline instead of the pool's.
func withCallTimeout(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, callTimeout{}, d)
}

// maxMessage is the largest Arrow batch the console reads from a node: one DuckDB chunk of long texts (a view's SQL,
// a row filter) passes gRPC's default of 4 MiB.
const maxMessage = 64 << 20

// Query runs one statement on the node and reads its whole result.
func (p *Pool) Query(ctx context.Context, node fleet.Node, token, statement string) (*Result, error) {
	if node.FlightPort == 0 || node.Address == "" {
		return nil, errUnreachable
	}
	client, err := p.client(ctx, node)
	if err != nil {
		return nil, err
	}
	timeout := p.timeout()
	if d, ok := ctx.Value(callTimeout{}).(time.Duration); ok && d > 0 {
		timeout = d
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var header, trailer metadata.MD
	var remote peer.Peer
	info, err := client.Execute(outgoing(ctx, token), statement, grpc.Header(&header), grpc.Trailer(&trailer),
		grpc.Peer(&remote))
	p.handshake(node.Label, &remote)
	if err != nil {
		return nil, withGroups(nodeError(err), trailer)
	}
	// the cookies the node sets (its session's, its label's) are not sent back: the next call is a session of its own
	result := &Result{}
	for _, endpoint := range info.Endpoint {
		if err := p.read(ctx, client, token, endpoint.Ticket, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// loadReader reads a node's load report without a statement (the Pool does; a test's Caller may not).
type loadReader interface {
	Load(ctx context.Context, node fleet.Node, token string) (map[string]any, error)
}

// Load reads the node's load report through the Flight Handshake `node-load` (duckdb-acl spec 079 / 097), which opens
// no session: a statement's per-call session is one more session's end, and so moves the node's `idle_since` - the
// autoscaler would never see a node idle that the console looks at (spec 012). The answer is flattened to the columns
// of `platform.node_load`, so the page reads one shape. The node answers the Handshake only with its endpoint on and to
// a bearer holding `observe`; a node that does not (an older bootstrap) or a person who reads the view by a point
// grant alone is read by the statement instead.
func (p *Pool) Load(ctx context.Context, node fleet.Node, token string) (map[string]any, error) {
	if node.FlightPort == 0 || node.Address == "" {
		return nil, errUnreachable
	}
	client, err := p.client(ctx, node)
	if err != nil {
		return nil, err
	}
	report, err := p.handshakeLoad(ctx, client, node.Label, token)
	if err != nil {
		var refused *NodeError
		if errors.Is(err, errNoAnswer) ||
			errors.As(err, &refused) && (refused.Code == codes.Unimplemented || refused.Code == codes.PermissionDenied) {
			return loadByStatement(ctx, p, node, token)
		}
		return nil, err
	}
	return FlatLoad(report)
}

// discoveryReader reads a door's discovery document (spec 030).
type discoveryReader interface {
	Discover(ctx context.Context, node fleet.Node) ([]byte, error)
}

// Discover is the node's Flight door's discovery document (duckdb-acl spec 064): a Handshake whose payload is
// discover-auth, asked with no bearer - it is what the door answers to anyone before a sign-in - and so in no session.
func (p *Pool) Discover(ctx context.Context, node fleet.Node) ([]byte, error) {
	if node.FlightPort == 0 || node.Address == "" {
		return nil, errUnreachable
	}
	client, err := p.client(ctx, node)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	stream, err := client.Client.Handshake(ctx)
	if err != nil {
		return nil, nodeError(err)
	}
	if err := stream.Send(&flight.HandshakeRequest{Payload: []byte("discover-auth")}); err != nil && !errors.Is(err, io.EOF) {
		return nil, nodeError(err)
	}
	_ = stream.CloseSend()
	answer, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		return nil, errNoAnswer
	}
	if err != nil {
		return nil, nodeError(err)
	}
	_, _ = stream.Recv()
	return answer.GetPayload(), nil
}

func (p *Pool) handshakeLoad(ctx context.Context, client *flightsql.Client, label, token string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	var remote peer.Peer
	stream, err := client.Client.Handshake(outgoing(ctx, token), grpc.Peer(&remote))
	if err != nil {
		return nil, nodeError(err)
	}
	// io.EOF: the node ended the call already - its status (a refusal to fall back on) is what Recv reads
	err = stream.Send(&flight.HandshakeRequest{Payload: []byte("node-load")})
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, nodeError(err)
	}
	_ = stream.CloseSend()
	answer, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		return nil, errNoAnswer // a node that does not know the payload ends the exchange without a word
	}
	if err != nil {
		return nil, nodeError(err)
	}
	// the call ends at the node's end of the stream, which is when gRPC fills in the peer
	_, _ = stream.Recv()
	p.handshake(label, &remote)
	return answer.GetPayload(), nil
}

// loadByStatement reads the report as `platform.node_load`'s one row - a statement, so a session on the node.
func loadByStatement(ctx context.Context, nodes Caller, node fleet.Node, token string) (map[string]any, error) {
	result, err := nodes.Query(ctx, node, token, stmtLoad)
	if err != nil {
		return nil, err
	}
	if len(result.Rows) != 1 {
		return nil, errNoLoad
	}
	return result.Records()[0], nil
}

// errNoAnswer: the node ended the Handshake without answering `node-load` (an acl before spec 079).
var errNoAnswer = errors.New("the node does not answer node-load")

// errNoLoad: the node answered, but not with one report.
var errNoLoad = errors.New("the node answered no load report")

// FlatLoad turns the node's report (`acl_node_load()`'s JSON) into the row `platform.node_load` answers: the same column
// names, a count as an int64, `sessions_idle_since` a time as arrow-go prints a TIMESTAMP (UTC), a map as an object (the
// view's is a list of key / value pairs; the page reads both).
func FlatLoad(report []byte) (map[string]any, error) {
	decoder := json.NewDecoder(strings.NewReader(string(report)))
	decoder.UseNumber()
	var doc map[string]any
	if err := decoder.Decode(&doc); err != nil || doc == nil {
		return nil, errNoLoad
	}
	part := func(name string) map[string]any {
		m, _ := doc[name].(map[string]any)
		return m
	}
	config, sessions, memory, admit := part("config"), part("sessions"), part("memory"), part("admit")
	idle := any(nil)
	if n, ok := jsonInt(sessions["idle_since"]).(int64); ok {
		// as arrow-go's GetOneForMarshal prints a TIMESTAMP without a time zone (the view's column)
		idle = time.Unix(n, 0).UTC().Format("2006-01-02T15:04:05.999999999")
	}
	groups := map[string]any{}
	if byGroup, ok := sessions["by_group"].(map[string]any); ok {
		for name, v := range byGroup {
			entry, _ := v.(map[string]any)
			groups[name] = map[string]any{"live": jsonInt(entry["live"]), "max": jsonInt(entry["max"])}
		}
	}
	doors := map[string]any{}
	if byDoor, ok := sessions["by_door"].(map[string]any); ok {
		for door, v := range byDoor {
			doors[door] = jsonInt(v)
		}
	}
	return map[string]any{
		"draining":               doc["draining"],
		"observe":                doc["observe"],
		"group":                  doc["group"],
		"group_known":            doc["group_known"],
		"group_default":          doc["group_default"],
		"config_target":          jsonInt(config["target"]),
		"config_applied":         jsonInt(config["applied"]),
		"sessions_live":          jsonInt(sessions["live"]),
		"sessions_max":           jsonInt(sessions["max"]),
		"sessions_by_door":       doors,
		"sessions_by_group":      groups,
		"sessions_idle_since":    idle,
		"memory_used":            jsonInt(memory["used"]),
		"memory_working":         jsonInt(memory["working"]),
		"memory_limit":           jsonInt(memory["limit"]),
		"temp_used":              jsonInt(memory["temp_used"]),
		"temp_limit":             jsonInt(memory["temp_limit"]),
		"memory_critical":        memory["critical"],
		"admit_new_session":      admit["new_session"],
		"admit_new_quack_client": admit["new_quack_client"],
		"admit_new_stream":       admit["new_stream"],
	}, nil
}

// jsonInt is a JSON number as an int64 (a column's BIGINT), null and anything else as nil.
func jsonInt(v any) any {
	n, ok := v.(json.Number)
	if !ok {
		return nil
	}
	if i, err := n.Int64(); err == nil {
		return i
	}
	return nil
}

func (p *Pool) read(ctx context.Context, client *flightsql.Client, token string, ticket *flight.Ticket,
	result *Result) error {
	// a ticket is redeemed by the principal that made it, without a cookie (duckdb-acl spec 134's addendum)
	reader, err := client.DoGet(outgoing(ctx, token), ticket)
	if err != nil {
		return nodeError(err)
	}
	defer reader.Release()
	if result.Columns == nil {
		for _, f := range reader.Schema().Fields() {
			result.Columns = append(result.Columns, f.Name)
		}
	}
	for reader.Next() {
		batch := reader.RecordBatch()
		for r := 0; r < int(batch.NumRows()); r++ {
			row := make([]any, batch.NumCols())
			for c := range row {
				column := batch.Column(c)
				if column.IsNull(r) {
					continue
				}
				row[c] = plain(column.GetOneForMarshal(r))
			}
			result.Rows = append(result.Rows, row)
		}
	}
	if err := reader.Err(); err != nil {
		return nodeError(err)
	}
	return nil
}

// plain turns a nested value into Go's own, at every depth: arrow hands a list or a map as JSON, and a struct as a map
// whose fields are handed the same way - a list inside a struct stayed JSON (an object grant's excluded names read as
// none, spec 007 stage 2c).
func plain(v any) any {
	switch v := v.(type) {
	case json.RawMessage:
		var out any
		if json.Unmarshal(v, &out) != nil {
			return string(v)
		}
		return out
	case map[string]any:
		for k, e := range v {
			v[k] = plain(e)
		}
	case []any:
		for i, e := range v {
			v[i] = plain(e)
		}
	}
	return v
}

// handshake keeps the expiry of the certificate the node answered with.
func (p *Pool) handshake(label string, remote *peer.Peer) {
	info, ok := remote.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.PeerCertificates) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.channels[label]; c != nil {
		c.notAfter = info.State.PeerCertificates[0].NotAfter
	}
}

// CertificateExpiry of a node's doors, once the console has spoken to it.
func (p *Pool) CertificateExpiry(label string) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.channels[label]; c != nil && !c.notAfter.IsZero() {
		return c.notAfter, true
	}
	return time.Time{}, false
}

// Prune closes the channels of nodes that are gone.
func (p *Pool) Prune(live func(label string) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for label, c := range p.channels {
		if !live(label) {
			_ = c.client.Close()
			delete(p.channels, label)
		}
	}
}

// outgoing is a call's metadata: the person's bearer, nothing else.
// outgoing is the call's metadata: the person's bearer, and the console action's trace as the Flight call's
// traceparent, which the node's door takes as the statement's (duckdb-acl's observability page), so acl's records of
// it share the console's trace id (spec 022).
func outgoing(ctx context.Context, token string) context.Context {
	md := metadata.Pairs("authorization", "Bearer "+token)
	if tp := audit.Traceparent(ctx); tp != "" {
		md.Set("traceparent", tp)
	}
	return metadata.NewOutgoingContext(ctx, md)
}

func (p *Pool) client(ctx context.Context, node fleet.Node) (*flightsql.Client, error) {
	roots, err := p.Roots(ctx)
	if err != nil {
		return nil, err
	}
	address := net.JoinHostPort(node.Address, strconv.Itoa(int(node.FlightPort)))
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.channels == nil {
		p.channels = map[string]*channel{}
	}
	if c := p.channels[node.Label]; c != nil {
		if c.address == address && c.roots == roots {
			return c.client, nil
		}
		// the calls still on it finish: closed once they are past their deadline
		old := c.client
		time.AfterFunc(channelLinger, func() { _ = old.Close() })
		delete(p.channels, node.Label)
	}
	creds := credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots,
		ServerName: node.Service + "." + p.Namespace + ".svc"})
	client, err := flightsql.NewClient(address, nil, nil, grpc.WithTransportCredentials(creds),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxMessage)))
	if err != nil {
		return nil, fmt.Errorf("the node %s: %w", node.Label, err)
	}
	p.channels[node.Label] = &channel{address: address, roots: roots, client: client}
	return client, nil
}

// withGroups adds the resource groups a refusal named.
func withGroups(err error, trailer metadata.MD) error {
	var refused *NodeError
	if errors.As(err, &refused) {
		for _, value := range trailer.Get(route.GroupsHeader) {
			refused.Groups = append(refused.Groups, route.Groups(value)...)
		}
	}
	return err
}

// nodeError is what the person learns of a failed call: an unreachable node, or the node's own message.
func nodeError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errTimedOut
	}
	s, ok := status.FromError(err)
	if !ok {
		return errUnreachable
	}
	switch s.Code() {
	case codes.DeadlineExceeded:
		return errTimedOut
	case codes.Canceled:
		return errUnreachable
	case codes.Unavailable:
		// the transport's own failure, not a node that answered "draining" (duckdb-acl spec 066)
		if s.Message() == "" || strings.Contains(s.Message(), "connection error") ||
			strings.Contains(s.Message(), "transport") {
			return errUnreachable
		}
	}
	return &NodeError{Code: s.Code(), Message: s.Message()}
}
