// Package quackproxy is the front's quack door (spec 002): an HTTP/1.1 reverse proxy for `POST /quack`, each request
// routed on its own, and `GET /.well-known/quack-auth`. A request goes to the node its label names - the acl_node
// cookie, the X-Quack-Connection-Id header, else the connection id in the message's own header - and a CONNECT is
// seated on a node that may take it, seated again when the node refuses it by its placement or because it is full.
// The front reads a message's header and an error answer's text; it writes no quack message and forwards every body
// untouched.
package quackproxy

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hugr-lab/hugr-platform/internal/front/demand"
	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
	"github.com/hugr-lab/hugr-platform/internal/front/flightproxy"
	"github.com/hugr-lab/hugr-platform/internal/front/metrics"
	"github.com/hugr-lab/hugr-platform/internal/front/quackwire"
	"github.com/hugr-lab/hugr-platform/internal/front/report"
	"github.com/hugr-lab/hugr-platform/internal/front/route"
)

// ConnectionIDHeader is the header a quack client with duckdb/duckdb-quack#297 names its connection by.
const ConnectionIDHeader = "X-Quack-Connection-Id"

// MaxConnect is the largest CONNECT the front keeps to send again (it carries a token).
const MaxConnect = 1 << 20

// HeaderWait is how long a request's body may take to bring the message's header: the front reads it before any node
// or token has judged the caller.
const HeaderWait = 30 * time.Second

// MaxConnsPerNode bounds the front's connections to one node (a node's quack server holds 1024 by default).
const MaxConnsPerNode = 1024

// Proxy is the door.
type Proxy struct {
	Fleet *fleet.Fleet
	// Namespace of the platform: a node's TLS name is <its Service>.<namespace>.svc.
	Namespace string
	// Roots verify the nodes (the cluster CA bundle).
	Roots *x509.CertPool
	// NoNodeWait is how long a new connection waits for a placeable node of its group.
	NoNodeWait time.Duration
	// Demand wakes a group with no node (spec 011 stage 2); nil: none, a group with no node is refused after
	// NoNodeWait.
	Demand *demand.Demand
	// Report is what the front says of its calls; nil: the metrics alone
	Report *report.Reporter
	// Insecure speaks plain HTTP to the nodes - a test's only.
	Insecure bool

	mu         sync.Mutex
	transports map[string]*http.Transport // by Service
}

// Handler of the door.
func (p *Proxy) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /quack", p.quack)
	mux.HandleFunc("GET /.well-known/quack-auth", p.discovery)
	mux.HandleFunc("OPTIONS /quack", p.discovery) // a browser client's preflight: any node answers it alike
	return mux
}

func (p *Proxy) transport(service string) *http.Transport {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.transports == nil {
		p.transports = map[string]*http.Transport{}
	}
	if t := p.transports[service]; t != nil {
		return t
	}
	t := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: p.Roots, ServerName: service + "." + p.Namespace + ".svc"},
		TLSHandshakeTimeout: 5 * time.Second,
		// a quack client keeps 64 requests in flight; the body is the protocol's, never re-encoded
		MaxIdleConnsPerHost: 256,
		MaxConnsPerHost:     MaxConnsPerNode,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
	}
	p.transports[service] = t
	return t
}

// random is a generator of one choice's own: the handlers of both doors choose at once, and a shared one would race.
func (p *Proxy) random() *rand.Rand {
	return rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
}

func (p *Proxy) target(n *fleet.Node) *url.URL {
	scheme := "https"
	if p.Insecure {
		scheme = "http"
	}
	return &url.URL{Scheme: scheme, Host: net.JoinHostPort(n.Address, strconv.Itoa(int(n.QuackPort)))}
}

func (p *Proxy) quack(w http.ResponseWriter, r *http.Request) {
	body := bufio.NewReaderSize(r.Body, quackwire.HeaderLimit)
	control := http.NewResponseController(w)
	// The node may answer before the message is read to its end, and the transport looks for that end even past the
	// last byte. Unless told otherwise the server closes the client's body as an answer begins: the read fails, and the
	// transport cuts the node's answer.
	_ = control.EnableFullDuplex()
	_ = control.SetReadDeadline(time.Now().Add(HeaderWait))
	header, err := quackwire.PeekHeader(body)
	_ = control.SetReadDeadline(time.Time{}) // the body itself is the node's to wait for
	kind, name := kindOf(header.Type)
	call := p.Report.Begin(r.Context(), report.Quack, kind, name)
	if err != nil {
		call.End(ended(r, report.Refused), nil)
		http.Error(w, "hugr: not a quack message", http.StatusBadRequest)
		return
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{body, r.Body}
	if header.Type == quackwire.Connect {
		p.connect(w, r, call)
		return
	}
	// the message's own connection id first: a cookie is one per jar, and a client holding connections on two nodes
	// sends one of them in every request
	label := route.ConnectionLabel(header.ConnectionID)
	if label == "" {
		label = route.ConnectionLabel(r.Header.Get(ConnectionIDHeader))
	}
	if label == "" {
		label = route.CookieLabel(r.Header.Values("Cookie"))
	}
	view, _ := p.Fleet.View()
	outcome := report.Routed
	n := view.Routable(label, fleet.Quack)
	if n == nil {
		// a node the front does not see: any node answers that it does not know the connection, and the client
		// connects again - the front writes no quack message of its own
		outcome = report.UnknownLabel
		if n = p.choose(r, view.DefaultGroups(time.Now()), nil, nil, time.Time{}); n == nil {
			call.End(ended(r, report.NoNode), nil)
			p.refuseNoNode(w, nil)
			return
		}
	}
	p.forward(w, r, n, call, outcome)
}

// kindOf a message, for the metrics and records: a fixed set.
func kindOf(t quackwire.Type) (kind, name string) {
	switch t {
	case quackwire.Connect:
		return report.Connect, "connect"
	case quackwire.Prepare:
		return report.Statement, "prepare"
	case quackwire.Fetch:
		return report.Fetch, "fetch"
	case quackwire.SendData:
		return report.Other, "send_data"
	case quackwire.Heartbeat:
		return report.Other, "heartbeat"
	}
	return report.Other, "other"
}

// ended is the outcome, unless the client left first: then nothing went wrong here.
func ended(r *http.Request, outcome string) string {
	if r.Context().Err() != nil {
		return report.ClientGone
	}
	return outcome
}

// choose a placeable node of the groups, waiting up to NoNodeWait for one - and, for groups a node named, while the
// operator starts one (spec 011 stage 2).
func (p *Proxy) choose(r *http.Request, groups []string, tried map[string]bool, named []string,
	holdUntil time.Time) *fleet.Node {
	return p.Demand.Wait(r.Context(), p.Fleet, p.NoNodeWait, named, holdUntil, func(v *fleet.View) *fleet.Node {
		return v.Choose(fleet.Quack, groups, tried, time.Now(), p.random())
	})
}

// unanswered: the nodes tried did not answer at all (gone between the fleet's view and the dial).
func (p *Proxy) unanswered(w http.ResponseWriter) {
	http.Error(w, "hugr: the node did not answer", http.StatusBadGateway)
}

func (p *Proxy) refuseNoNode(w http.ResponseWriter, groups []string) {
	http.Error(w, flightproxy.NoNodeText(groups), http.StatusServiceUnavailable)
}

// forward one request to the node, its body streamed both ways, and say how it ended: with `outcome` when the node's
// answer reached the client whole. A proxy that cannot finish an answer ends the handler by a panic, which goes on to
// the server: it is how the client learns that the answer is not whole.
func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, n *fleet.Node, call *report.Call, outcome string) {
	target := p.target(n)
	var answer *answered
	sent := false // the handler came to its end: what was read is written
	call.Node("node chosen", n)
	defer func() {
		switch {
		case sent && answer != nil && answer.whole: // a client that leaves right after its answer had all of it
		case r.Context().Err() != nil:
			outcome = report.ClientGone
		case answer == nil: // ErrorHandler said so
			outcome = report.UpstreamError
		case answer.err != nil:
			outcome = report.AnswerCut
		case !answer.whole:
			outcome = report.ClientGone // the node had more to say, and the client took no more
		}
		if answer != nil {
			call.Sent(answer.bytes)
		}
		call.End(outcome, n)
	}()
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = target.Scheme, target.Host
			pr.Out.Host = pr.In.Host // the client's, as it sent it
		},
		Transport: p.transport(n.Service),
		ModifyResponse: func(resp *http.Response) error {
			answer = &answered{ReadCloser: counting{resp.Body, "out"}}
			resp.Body = answer
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "hugr: the node did not answer", http.StatusBadGateway)
		},
		ErrorLog: silent, // the call's own record says it, without the addresses
	}
	r.Body = counting{r.Body, "in"}
	proxy.ServeHTTP(w, r)
	sent = true
}

var silent = log.New(io.Discard, "", 0)

// answered is a node's answer as the front read it: to its end, or to an error.
type answered struct {
	io.ReadCloser
	bytes int
	whole bool
	err   error
}

func (a *answered) Read(b []byte) (int, error) {
	n, err := a.ReadCloser.Read(b)
	a.bytes += n
	if err == io.EOF {
		a.whole = true
	} else if err != nil {
		a.err = err
	}
	return n, err
}

// connect seats a CONNECT: on a node that may take a new connection, again when the node refuses it by its
// placement or because it is full. The message is small and kept to send again.
func (p *Proxy) connect(w http.ResponseWriter, r *http.Request, call *report.Call) {
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxConnect+1))
	if err != nil || len(body) > MaxConnect {
		call.End(ended(r, report.Refused), nil)
		http.Error(w, "hugr: the CONNECT is not readable", http.StatusBadRequest)
		return
	}
	metrics.Bytes.WithLabelValues("quack", "in").Add(float64(len(body)))
	view, _ := p.Fleet.View()
	seat := route.NewSeat(view.DefaultGroups(time.Now()))
	outcome := report.Seated
	silent := false                               // the last node tried did not answer
	holdUntil := time.Now().Add(p.Demand.Limit()) // one hold for a starting node, whatever the re-seats
	for {
		n := p.choose(r, seat.Groups, seat.Tried, seat.NamedGroups(), holdUntil)
		if r.Context().Err() != nil {
			call.End(report.ClientGone, nil)
			return // the client went: no node is tried for it
		}
		if n == nil && silent {
			call.End(report.UpstreamError, nil)
			p.unanswered(w)
			return
		}
		if n == nil {
			call.Wanted(seat.NamedGroups())
			call.End(report.NoNode, nil)
			p.refuseNoNode(w, seat.NamedGroups())
			return
		}
		resp, answer, wrote, err := p.send(r, n, body)
		if err != nil {
			// only a CONNECT that never reached the node is sent again: one it received may have opened a session
			silent = true
			if !wrote && seat.Next(n.Label, route.Unreachable, nil) {
				call.Reseated(n, "unreachable")
				outcome = report.Reseated
				continue
			}
			call.End(ended(r, report.UpstreamError), n)
			p.unanswered(w)
			return
		}
		silent = false
		text, _ := quackwire.ErrorText(answer)
		kind, groups := route.QuackRefusal(resp.Header.Get(route.GroupsHeader), text)
		if kind != route.None && seat.Next(n.Label, kind, groups) {
			reason := "wrong_resource_group"
			if kind == route.Busy {
				reason = "at_capacity"
			}
			call.Reseated(n, reason)
			outcome = report.Reseated
			continue
		}
		p.reply(w, resp, answer)
		call.Sent(len(answer))
		call.End(outcome, n)
		return
	}
}

// send the CONNECT to the node and read its whole answer (a connection's first answer is small). A redirect is never
// followed: the answer is the node's. `wrote`: the request reached the node whole, whatever happened after.
func (p *Proxy) send(r *http.Request, n *fleet.Node, body []byte) (*http.Response, []byte, bool, error) {
	var wrote atomic.Bool
	ctx := httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) { wrote.Store(info.Err == nil) },
	})
	out := r.Clone(ctx)
	out.URL = p.target(n)
	out.URL.Path, out.URL.RawQuery = r.URL.Path, r.URL.RawQuery
	out.RequestURI = ""
	out.Body = io.NopCloser(bytes.NewReader(body))
	out.ContentLength = int64(len(body))
	for k := range out.Header {
		if hop(k) {
			out.Header.Del(k)
		}
	}
	resp, err := p.transport(n.Service).RoundTrip(out)
	if err != nil {
		return nil, nil, wrote.Load(), err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, nil, true, err
	}
	return resp, answer, true, nil
}

// discovery: what every node answers alike - the policy's discovery document, a CORS preflight. Any node that answers
// at all (of the default group first), another when one does not answer or says it is draining (503).
func (p *Proxy) discovery(w http.ResponseWriter, r *http.Request) {
	call := p.Report.Begin(r.Context(), report.Quack, report.Other, "discovery")
	view, _ := p.Fleet.View()
	seat := route.NewSeat(view.DefaultGroups(time.Now()))
	silent := false
	for {
		n := p.Fleet.Wait(r.Context(), p.NoNodeWait, func(v *fleet.View) *fleet.Node {
			if n := v.ChooseAnswering(fleet.Quack, seat.Groups, seat.Tried, time.Now(), p.random()); n != nil {
				return n
			}
			return v.ChooseAnswering(fleet.Quack, nil, seat.Tried, time.Now(), p.random())
		})
		if r.Context().Err() != nil {
			call.End(report.ClientGone, nil)
			return
		}
		if n == nil && silent {
			call.End(report.UpstreamError, nil)
			p.unanswered(w)
			return
		}
		if n == nil {
			call.End(report.NoNode, nil)
			p.refuseNoNode(w, nil)
			return
		}
		resp, answer, _, err := p.send(r, n, nil)
		if err != nil {
			silent = true
			if seat.Next(n.Label, route.Unreachable, nil) {
				continue
			}
			call.End(ended(r, report.UpstreamError), n)
			p.unanswered(w)
			return
		}
		if resp.StatusCode == http.StatusServiceUnavailable && seat.Next(n.Label, route.Busy, nil) {
			continue // a node draining before its Lease says so
		}
		p.reply(w, resp, answer)
		call.Sent(len(answer))
		call.End(report.Routed, n)
		return
	}
}

// reply with a node's whole answer.
func (p *Proxy) reply(w http.ResponseWriter, resp *http.Response, answer []byte) {
	for k, v := range resp.Header {
		if !hop(k) {
			w.Header()[k] = v
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(answer)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(answer)
	metrics.Bytes.WithLabelValues("quack", "out").Add(float64(len(answer)))
}

// hop-by-hop headers are the connection's, never forwarded (RFC 9110 7.6.1)
func hop(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Connection", "Keep-Alive", "Proxy-Connection", "Proxy-Authenticate", "Proxy-Authorization", "Te",
		"Trailer", "Transfer-Encoding", "Upgrade", "Content-Length":
		return true
	}
	return false
}

type counting struct {
	io.ReadCloser
	direction string
}

func (c counting) Read(b []byte) (int, error) {
	n, err := c.ReadCloser.Read(b)
	metrics.Bytes.WithLabelValues("quack", c.direction).Add(float64(n))
	return n, err
}
