// Package tdsproxy is the front's TDS door (spec 037), for SQL Server's clients. The front ends the client's TLS, reads
// its login, seats it on a node that may take it - again when the node serves another group or has no room - and repeats
// the login there; once the node signed the client in, it copies bytes. One connection of a client is one connection to
// a node. The front decides nothing: the node checks the login, which the front neither logs nor keeps after it.
package tdsproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/hugr-lab/hugr-platform/internal/front/demand"
	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
	"github.com/hugr-lab/hugr-platform/internal/front/metrics"
	"github.com/hugr-lab/hugr-platform/internal/front/report"
	"github.com/hugr-lab/hugr-platform/internal/front/route"
	"github.com/hugr-lab/hugr-platform/internal/front/tdswire"
)

const (
	// stepWait is how long each step of a sign-in waits for the client, tokenWait for a token: a person signs in
	stepWait  = 30 * time.Second
	tokenWait = 5 * time.Minute
	// dialWait for a node's TCP, its TLS and its PRELOGIN each; nodeWait for its word on a login
	dialWait = 5 * time.Second
	nodeWait = time.Minute
	// federatedFor is how long a node's word on tokens holds: it is the policy's, the same at every node
	federatedFor = time.Minute
	// DefaultHold of a client whose group has no node: less than the time a driver gives its login
	DefaultHold = 8 * time.Second

	unavailableText = "The database is not currently available. Please retry the connection later."
)

// Proxy is the door.
type Proxy struct {
	Fleet *fleet.Fleet
	// Namespace of the platform: a node's TLS name is <its Service>.<namespace>.svc.
	Namespace string
	// Roots verify the nodes (the cluster CA bundle).
	Roots *x509.CertPool
	// Certificate the clients see, asked for at every handshake: it is renewed while the front runs.
	Certificate func(*tls.ClientHelloInfo) (*tls.Certificate, error)
	// NoNodeWait is how long a new connection waits for a placeable node of its group.
	NoNodeWait time.Duration
	// Hold is how long a client is held at most while the operator starts a node of its group (0: DefaultHold); then it
	// hears that the database is not available now, and tries again.
	Hold time.Duration
	// Demand wakes a group with no node (spec 011 stage 2); nil: none.
	Demand *demand.Demand
	// Report is what the front says of its calls; nil: the metrics alone
	Report *report.Reporter
	// Insecure does not verify the nodes - a test's only.
	Insecure bool

	mu       sync.Mutex
	listener net.Listener
	stopping bool                  // no new clients
	open     map[net.Conn]struct{} // the clients'
	cut      bool                  // the open ones are ended here
	serving  sync.WaitGroup

	asking    sync.Mutex // one question at a time
	federated bool       // whether the nodes take tokens, as one said last
	asked     time.Time  // when; zero: never
	unheard   time.Time  // when none answered
}

// ErrClosed is Serve's answer after Shutdown.
var ErrClosed = errors.New("the TDS door is closed")

// Serve the listener's clients until Shutdown.
func (p *Proxy) Serve(l net.Listener) error {
	p.mu.Lock()
	p.listener = l
	stopping := p.stopping
	p.mu.Unlock()
	if stopping {
		_ = l.Close()
		return ErrClosed
	}
	for {
		conn, err := l.Accept()
		if err != nil {
			p.mu.Lock()
			stopping := p.stopping
			p.mu.Unlock()
			if stopping {
				return ErrClosed
			}
			var passing net.Error
			//lint:ignore SA1019 as net/http does: no descriptor is left now
			if errors.As(err, &passing) && passing.Temporary() {
				time.Sleep(100 * time.Millisecond)
				continue
			}
			return err
		}
		if !p.enter(conn) {
			_ = conn.Close()
			return ErrClosed
		}
		go func() {
			defer p.leave(conn)
			defer func() {
				if recover() != nil && p.Report != nil && p.Report.Log != nil { // one client's end, not everybody's
					p.Report.Log.Error("tds door", "reason", "a connection panicked")
				}
			}()
			p.serve(conn)
		}()
	}
}

func (p *Proxy) enter(conn net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopping {
		return false
	}
	if p.open == nil {
		p.open = map[net.Conn]struct{}{}
	}
	p.open[conn] = struct{}{}
	p.serving.Add(1)
	return true
}

func (p *Proxy) leave(conn net.Conn) {
	_ = conn.Close()
	p.mu.Lock()
	delete(p.open, conn)
	p.mu.Unlock()
	p.serving.Done()
}

func (p *Proxy) wasCut() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cut
}

// Shutdown takes no new client and waits for the open connections until ctx ends; those are cut then, and its error
// says so.
func (p *Proxy) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	p.stopping = true
	if p.listener != nil {
		_ = p.listener.Close()
	}
	p.mu.Unlock()
	over := make(chan struct{})
	go func() {
		p.serving.Wait()
		close(over)
	}()
	select {
	case <-over:
		return nil
	case <-ctx.Done():
	}
	p.mu.Lock()
	p.cut = true
	for conn := range p.open {
		_ = conn.Close()
	}
	p.mu.Unlock()
	<-over
	return ctx.Err()
}

// serve one client from its first byte to its end.
func (p *Proxy) serve(raw net.Conn) {
	call := p.Report.Begin(context.Background(), report.TDS, report.Connect, "login")
	client, node, n, outcome := p.signIn(raw, call)
	if node == nil {
		if p.wasCut() {
			outcome = report.FrontStopped
		}
		call.End(outcome, n)
		if client != nil {
			_ = client.Close() // says goodbye in TLS: what the client was told arrives
		}
		return
	}
	call.End(outcome, n)
	session := p.Report.Begin(context.Background(), report.TDS, report.Other, "session")
	outcome, sent := p.join(client, node)
	session.Sent(sent)
	session.End(outcome, n)
}

// join the two connections until one of them ends, and how many bytes the client was sent.
func (p *Proxy) join(client *client, node net.Conn) (outcome string, sent int) {
	type end struct {
		outcome string
		sent    int
	}
	ends := make(chan end, 2)
	go func() {
		_, err := pump(node, client, "in")
		if err == errWrite {
			ends <- end{outcome: report.NodeClosed}
			return
		}
		ends <- end{outcome: report.Routed} // the client had all it wanted
	}()
	go func() {
		n, err := pump(client, node, "out")
		if err == errWrite {
			ends <- end{outcome: report.Routed, sent: n}
			return
		}
		ends <- end{outcome: report.NodeClosed, sent: n}
	}()
	first := <-ends
	_ = client.Close()
	_ = node.Close()
	second := <-ends
	if p.wasCut() {
		first.outcome = report.FrontStopped
	}
	return first.outcome, first.sent + second.sent
}

var errWrite = errors.New("the other side takes no more")

// pump bytes to one side until either ends: a TLS record at a time, which is a packet of TDS 7.x.
func pump(to io.Writer, from io.Reader, direction string) (int, error) {
	counter := metrics.Bytes.WithLabelValues(report.TDS, direction)
	buffer := make([]byte, 16<<10)
	total := 0
	for {
		n, err := from.Read(buffer)
		if n > 0 {
			counter.Add(float64(n))
			total += n
			if _, err := to.Write(buffer[:n]); err != nil {
				return total, errWrite
			}
		}
		if err != nil {
			return total, err
		}
	}
}

// client is the client's side once its TLS is up.
type client struct {
	*tls.Conn
	strict bool // TDS 8: TLS came first
	early  []byte
}

func (c *client) Read(b []byte) (int, error) {
	if len(c.early) > 0 {
		n := copy(b, c.early)
		c.early = c.early[n:]
		return n, nil
	}
	return c.Conn.Read(b)
}

// within runs a step that does not listen to the client, and ends the step's context when the client leaves meanwhile. A
// byte the client sends early is kept.
func (c *client) within(step func(ctx context.Context)) (left bool) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = c.SetReadDeadline(time.Time{})
	over := make(chan bool)
	go func() {
		var b [1]byte
		n, err := c.Conn.Read(b[:])
		if n > 0 {
			c.early = append(c.early, b[0])
			over <- false
			return
		}
		var timeout net.Error
		gone := !errors.As(err, &timeout) || !timeout.Timeout()
		if gone {
			cancel()
		}
		over <- gone
	}()
	step(ctx)
	_ = c.SetReadDeadline(time.Unix(1, 0)) // the reader stops; TLS reads on after a timeout
	return <-over
}

// read a message of the sign-in from the client.
func (c *client) read(t tdswire.Type, wait time.Duration) ([]byte, error) {
	_ = c.SetDeadline(time.Now().Add(wait))
	return tdswire.ReadMessage(c, t, tdswire.MaxLogin)
}

// write whole packets to the client, each in a TLS record of its own.
func (c *client) write(raw []byte) error {
	_ = c.SetWriteDeadline(time.Now().Add(stepWait))
	for len(raw) > 0 {
		size := tdswire.FirstPacket(raw)
		if _, err := c.Conn.Write(raw[:size]); err != nil {
			return err
		}
		raw = raw[size:]
	}
	return nil
}

func (c *client) unavailable() {
	var raw bytes.Buffer
	_ = tdswire.WriteMessage(&raw, tdswire.Response, tdswire.ErrorAnswer(tdswire.ErrorUnavailable, unavailableText))
	_ = c.write(raw.Bytes())
}

// went says how a step ended that read from the client: a client that left did nothing wrong.
func went(err error) string {
	if errors.Is(err, tdswire.ErrProtocol) {
		return report.Refused
	}
	return report.ClientGone
}

// greet the client: its TLS, its PRELOGIN and the front's answer. The client is nil when nothing can be said to it.
func (p *Proxy) greet(raw net.Conn) (*client, tdswire.PreloginMessage, error) {
	var asks tdswire.PreloginMessage
	_ = raw.SetDeadline(time.Now().Add(stepWait))
	var first [1]byte
	if _, err := io.ReadFull(raw, first[:]); err != nil {
		return nil, asks, err
	}
	conn := &peeked{Conn: raw, first: first[:]}
	const handshake = 0x16
	if first[0] == handshake {
		c := &client{Conn: tls.Server(conn, p.first()), strict: true}
		if err := c.Handshake(); err != nil {
			return nil, asks, err
		}
		if c.ConnectionState().NegotiatedProtocol != tdswire.ALPN {
			return nil, asks, tdswire.ErrProtocol
		}
		asks, err := p.prelogin(c, true)
		return c, asks, err
	}
	asks, err := p.prelogin(conn, false)
	if err != nil {
		return nil, asks, err
	}
	if asks.Encryption == tdswire.EncryptionNotSupported {
		return nil, asks, tdswire.ErrProtocol // it was told that encryption is required
	}
	inside := &insidePrelogin{Conn: conn}
	c := &client{Conn: tls.Server(inside, p.inside())}
	if err := c.Handshake(); err != nil {
		return nil, asks, err
	}
	inside.over = true
	return c, asks, nil
}

// prelogin reads the client's PRELOGIN and answers it: MARS as it asks, tokens as the nodes take them.
func (p *Proxy) prelogin(conn io.ReadWriter, strict bool) (tdswire.PreloginMessage, error) {
	body, err := tdswire.ReadMessage(conn, tdswire.Prelogin, tdswire.MaxPrelogin)
	if err != nil {
		return tdswire.PreloginMessage{}, err
	}
	asks, err := tdswire.ParsePrelogin(body)
	if err != nil {
		return asks, err
	}
	asks.Federated = asks.Federated && p.takesTokens()
	answer := asks
	answer.Encryption = tdswire.EncryptionRequired
	if strict || asks.Encryption == tdswire.EncryptionOn {
		answer.Encryption = tdswire.EncryptionOn
	}
	return asks, tdswire.WriteMessage(conn, tdswire.Response, answer.Bytes())
}

// signIn a client at a node. Without a node the outcome says why, and the client was told, unless it is nil.
func (p *Proxy) signIn(raw net.Conn, call *report.Call) (*client, net.Conn, *fleet.Node, string) {
	c, asks, err := p.greet(raw)
	if err != nil {
		return c, nil, nil, went(err)
	}
	login, err := c.read(tdswire.Login, stepWait)
	defer func() { clear(login) }()
	if err == nil {
		err = tdswire.CheckLogin(login, c.strict)
	}
	if err != nil {
		return c, nil, nil, went(err)
	}
	var token []byte
	defer func() { clear(token) }()

	view, _ := p.Fleet.View()
	seat := route.NewSeat(view.DefaultGroups(time.Now()))
	hold := p.Hold
	if hold <= 0 {
		hold = DefaultHold
	}
	until := time.Now().Add(hold) // one hold for a starting node, whatever the re-seats
	outcome := report.Seated
	var refusal []byte // of the last node: it had no room
	silent := false    // the last node did not answer
	for {
		var n *fleet.Node
		if c.within(func(ctx context.Context) { n = p.choose(ctx, seat, until) }) {
			return c, nil, nil, report.ClientGone
		}
		if n == nil {
			call.Wanted(seat.NamedGroups())
			if refusal != nil {
				_ = c.write(refusal)
				return c, nil, nil, report.NoNode
			}
			c.unavailable()
			if silent {
				return c, nil, nil, report.UpstreamError
			}
			return c, nil, nil, report.NoNode
		}
		call.Node("node chosen", n)
		at := &attempt{proxy: p, client: c, node: n, asks: asks, login: login, token: token}
		err := at.run()
		token = at.token // kept for the next node: the client gives it once
		switch {
		case at.left != "":
			at.close()
			return c, nil, n, at.left
		case err != nil:
			at.close()
			silent, refusal = true, nil
			// a login that a node received whole is not said to another: it may have opened a session
			if !at.received && seat.Next(n.Label, route.Unreachable, nil) {
				call.Reseated(n, "unreachable")
				outcome = report.Reseated
				continue
			}
			c.unavailable()
			return c, nil, n, report.UpstreamError
		case at.answer.SignedIn:
			if c.write(at.raw) != nil {
				at.close()
				return c, nil, n, report.ClientGone
			}
			_ = c.SetDeadline(time.Time{})
			_ = at.conn.SetDeadline(time.Time{})
			return c, at.conn, n, outcome
		}
		at.close()
		silent, refusal = false, nil
		if at.answer.Refusal != route.None && seat.Next(n.Label, at.answer.Refusal, at.answer.Groups) {
			reason := "wrong_resource_group"
			if at.answer.Refusal == route.Busy {
				reason, refusal = "at_capacity", at.raw
			}
			call.Reseated(n, reason)
			outcome = report.Reseated
			continue
		}
		_ = c.write(at.raw) // the node's refusal, as it is
		return c, nil, n, outcome
	}
}

// choose a placeable node of the seat's groups, waiting for one a little - and, for groups a node named, while the
// operator starts one, until `until`.
func (p *Proxy) choose(ctx context.Context, seat *route.Seat, until time.Time) *fleet.Node {
	short := max(0, min(p.NoNodeWait, time.Until(until)))
	return p.Demand.Wait(ctx, p.Fleet, short, seat.NamedGroups(), until, func(v *fleet.View) *fleet.Node {
		return v.Choose(fleet.TDS, seat.Groups, seat.Tried, time.Now(), random())
	})
}

// random is a generator of one choice's own: the handlers choose at once, and a shared one would race.
func random() *rand.Rand { return rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())) }

// attempt is one node asked to sign the client in.
type attempt struct {
	proxy  *Proxy
	client *client
	node   *fleet.Node
	asks   tdswire.PreloginMessage
	login  []byte
	token  []byte // the client's, once a node asked for it

	conn     net.Conn
	received bool   // the node has the whole login
	left     string // not empty: the client ended it, and how
	answer   tdswire.Answer
	raw      []byte // the answer in the node's packets
}

func (a *attempt) close() {
	if a.conn != nil {
		_ = a.conn.Close()
	}
}

// run the login at the node, to its last word on it.
func (a *attempt) run() error {
	var err error
	step := func(t tdswire.Type, body []byte) bool {
		if a.client.within(func(ctx context.Context) { err = a.say(ctx, t, body) }) {
			a.left = report.ClientGone
		}
		return err == nil && a.left == ""
	}
	if !step(tdswire.Login, a.login) || !a.answer.NeedsToken {
		return err
	}
	if a.token == nil {
		// the client learns where to get a token, and brings it
		if a.client.write(a.raw) != nil {
			a.left = report.ClientGone
			return nil
		}
		if a.token, err = a.client.read(tdswire.Token, tokenWait); err != nil {
			a.left = went(err)
			return nil
		}
	}
	if step(tdswire.Token, a.token) && a.answer.NeedsToken {
		return tdswire.ErrProtocol
	}
	return err
}

// say a message to the node, which it is connected to first, and read its answer.
func (a *attempt) say(ctx context.Context, t tdswire.Type, body []byte) error {
	if a.conn == nil {
		conn, takes, err := a.proxy.dial(ctx, a.node, a.asks)
		if err != nil {
			return err
		}
		a.conn = conn
		if a.asks.Federated && !takes {
			a.proxy.learned(false) // the policy changed: the node refuses this login, the next client hears it right
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = a.conn.Close() }) // the client left
	defer stop()
	_ = a.conn.SetDeadline(time.Now().Add(nodeWait))
	if err := tdswire.WriteMessage(a.conn, t, body); err != nil {
		return err
	}
	a.received = true
	var raw bytes.Buffer
	answer, err := tdswire.ReadMessage(io.TeeReader(a.conn, &raw), tdswire.Response, tdswire.MaxLogin)
	if err != nil {
		return err
	}
	a.raw = raw.Bytes()
	a.answer, err = tdswire.ParseAnswer(answer)
	return err
}

// dial a node over TDS 8 and exchange PRELOGINs: `takes` is whether it takes tokens.
func (p *Proxy) dial(ctx context.Context, n *fleet.Node, asks tdswire.PreloginMessage) (net.Conn, bool, error) {
	dialer := &net.Dialer{Timeout: dialWait, KeepAlive: 30 * time.Second}
	raw, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(n.Address, strconv.Itoa(int(n.TDSPort))))
	if err != nil {
		return nil, false, err
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	conn := tls.Client(raw, &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: p.Roots, NextProtos: []string{tdswire.ALPN},
		ServerName: n.Service + "." + p.Namespace + ".svc", InsecureSkipVerify: p.Insecure,
		DynamicRecordSizingDisabled: true})
	_ = conn.SetDeadline(time.Now().Add(dialWait))
	says, err := func() (tdswire.PreloginMessage, error) {
		if err := conn.Handshake(); err != nil {
			return asks, err
		}
		if conn.ConnectionState().NegotiatedProtocol != tdswire.ALPN {
			return asks, tdswire.ErrProtocol
		}
		asks.Encryption = tdswire.EncryptionOn
		if err := tdswire.WriteMessage(conn, tdswire.Prelogin, asks.Bytes()); err != nil {
			return asks, err
		}
		body, err := tdswire.ReadMessage(conn, tdswire.Response, tdswire.MaxPrelogin)
		if err != nil {
			return asks, err
		}
		return tdswire.ParsePrelogin(body)
	}()
	if err != nil {
		_ = raw.Close()
		return nil, false, err
	}
	return conn, says.Federated, nil
}

func (p *Proxy) learned(takes bool) {
	p.asking.Lock()
	defer p.asking.Unlock()
	p.federated, p.asked = takes, time.Now()
}

// takesTokens: whether the nodes take a token, which is the policy's and the same at every node. A client is told before
// a node is known, so any node that answers is asked, and its word kept for a minute. When none answers the last word
// holds, and yes without one: the login says the truth later.
func (p *Proxy) takesTokens() bool {
	p.asking.Lock()
	defer p.asking.Unlock()
	if !p.asked.IsZero() && time.Since(p.asked) < federatedFor {
		return p.federated
	}
	if time.Since(p.unheard) < dialWait { // the clients that waited do not each ask again
		return p.asked.IsZero() || p.federated
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*dialWait)
	defer cancel()
	tried := map[string]bool{}
	for range 1 + route.MaxReseats {
		view, _ := p.Fleet.View()
		n := view.ChooseAnswering(fleet.TDS, nil, tried, time.Now(), random())
		if n == nil {
			break
		}
		tried[n.Label] = true
		conn, takes, err := p.dial(ctx, n, tdswire.PreloginMessage{Federated: true})
		if err != nil {
			continue
		}
		_ = conn.Close()
		p.federated, p.asked = takes, time.Now()
		return takes
	}
	p.unheard = time.Now()
	return p.asked.IsZero() || p.federated
}
