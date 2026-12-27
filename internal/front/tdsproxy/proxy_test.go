package tdsproxy

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/hugr-lab/hugr-platform/internal/front/demand"
	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
	"github.com/hugr-lab/hugr-platform/internal/front/tdswire"
	"github.com/hugr-lab/hugr-platform/pkg/nodeproto"
)

const nodeName = "hugr-node-x.hugr.svc"

// pair signs itself, for these names.
func pair(t *testing.T, names ...string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

// The answers of a toy node.
func number(n uint32, state byte, text string) []byte {
	units := utf16.Encode([]rune(text))
	e := append(binary.LittleEndian.AppendUint32(nil, n), state, 14)
	e = binary.LittleEndian.AppendUint16(e, uint16(len(units)))
	for _, u := range units {
		e = binary.LittleEndian.AppendUint16(e, u)
	}
	e = append(e, 0, 0, 1, 0, 0, 0)
	return append(binary.LittleEndian.AppendUint16([]byte{0xAA}, uint16(len(e))), e...)
}

var (
	done      = append([]byte{0xFD, 2}, make([]byte, 11)...)
	failed    = slices.Concat(number(18456, 1, "Login failed for user 'ann'."), done)
	full      = slices.Concat(number(40501, 2, "The service is currently busy."), done)
	asksToken = []byte{0xEE, 2, 0, 0, 0, 1, 1}
)

func otherGroup(groups string) []byte {
	return slices.Concat(number(50100, 1, "The login belongs to another resource group: "+groups), failed)
}

func welcome(label string) []byte {
	return slices.Concat([]byte{0xAD, byte(len(label)), 0}, []byte(label), done)
}

// toy is a node's TDS door: TDS 8, one answer to each message of a login, then an echo in upper case.
type toy struct {
	label     string
	listener  net.Listener
	federated bool
	answers   func(turn int) []byte // nil: hangs up
	mu        sync.Mutex
	logins    [][]byte
	tokens    [][]byte
	prelogins int
	conns     []net.Conn
}

func newToy(t *testing.T, cert tls.Certificate, label string, answers func(turn int) []byte) *toy {
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{tdswire.ALPN},
		DynamicRecordSizingDisabled: true})
	if err != nil {
		t.Fatal(err)
	}
	n := &toy{label: label, listener: l, answers: answers}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go n.serve(conn)
		}
	}()
	return n
}

func (n *toy) serve(conn net.Conn) {
	defer conn.Close()
	n.mu.Lock()
	n.conns = append(n.conns, conn)
	n.mu.Unlock()
	body, err := tdswire.ReadMessage(conn, tdswire.Prelogin, tdswire.MaxPrelogin)
	if err != nil {
		return
	}
	asks, _ := tdswire.ParsePrelogin(body)
	n.mu.Lock()
	n.prelogins++
	asks.Federated = asks.Federated && n.federated
	n.mu.Unlock()
	_ = tdswire.WriteMessage(conn, tdswire.Response, asks.Bytes())
	want := tdswire.Login
	for turn := 0; ; turn++ {
		body, err := tdswire.ReadMessage(conn, want, tdswire.MaxLogin)
		if err != nil {
			return
		}
		n.mu.Lock()
		if want == tdswire.Login {
			n.logins = append(n.logins, body)
		} else {
			n.tokens = append(n.tokens, body)
		}
		n.mu.Unlock()
		answer := n.answers(turn)
		if answer == nil {
			return
		}
		_ = tdswire.WriteMessage(conn, tdswire.Response, answer)
		if parsed, _ := tdswire.ParseAnswer(answer); parsed.SignedIn {
			break
		}
		want = tdswire.Token
	}
	buffer := make([]byte, 100000)
	for {
		size, err := conn.Read(buffer)
		if err != nil {
			return
		}
		_, _ = conn.Write(bytes.ToUpper(buffer[:size]))
	}
}

func (n *toy) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.logins)
}

func always(answer []byte) func(int) []byte { return func(int) []byte { return answer } }

func (n *toy) member(group string, dflt bool) fleet.Node {
	return fleet.Node{Label: n.label, Service: "hugr-node-x", Address: "127.0.0.1", TDSPort: int32(n.listener.Addr().(*net.TCPAddr).Port),
		Ready: true, Serving: true, Lease: &fleet.Lease{Until: time.Now().Add(time.Hour), Summary: nodeproto.Summary{
			Group: group, GroupDefault: dflt, AdmitSession: true, SeatsLeft: 10}}}
}

type front struct {
	*Proxy
	addr   string
	public *x509.CertPool
}

func start(t *testing.T, roots *x509.CertPool, nodes ...fleet.Node) *front {
	cert, public := pair(t, "front")
	f := fleet.New()
	f.Set(fleet.NewView(nodes))
	p := &Proxy{Fleet: f, Namespace: "hugr", Roots: roots, NoNodeWait: 100 * time.Millisecond, Hold: 300 * time.Millisecond,
		Certificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &cert, nil }}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = p.Serve(l) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = p.Shutdown(ctx)
	})
	return &front{p, l.Addr().String(), public}
}

// connect as a client of TDS 8 or 7.x, up to its login.
func (f *front) connect(t *testing.T, strict, federated bool) (*tls.Conn, tdswire.PreloginMessage) {
	t.Helper()
	raw, err := net.Dial("tcp", f.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	_ = raw.SetDeadline(time.Now().Add(20 * time.Second))
	config := &tls.Config{RootCAs: f.public, ServerName: "front"}
	hello := func(conn io.ReadWriter) tdswire.PreloginMessage {
		asks := tdswire.PreloginMessage{MARS: true, Federated: federated}
		if err := tdswire.WriteMessage(conn, tdswire.Prelogin, asks.Bytes()); err != nil {
			t.Fatal(err)
		}
		body, err := tdswire.ReadMessage(conn, tdswire.Response, tdswire.MaxPrelogin)
		if err != nil {
			t.Fatal(err)
		}
		says, err := tdswire.ParsePrelogin(body)
		if err != nil {
			t.Fatal(err)
		}
		return says
	}
	if strict {
		config.NextProtos = []string{tdswire.ALPN}
		conn := tls.Client(raw, config)
		return conn, hello(conn)
	}
	says := hello(raw)
	inside := &insidePrelogin{Conn: raw}
	conn := tls.Client(inside, config)
	if err := conn.Handshake(); err != nil {
		t.Fatal(err)
	}
	inside.over = true
	return conn, says
}

func login() []byte {
	b := make([]byte, 200)
	binary.LittleEndian.PutUint32(b, 200)
	binary.LittleEndian.PutUint32(b[8:], 32767)
	copy(b[94:], "the password")
	return b
}

func ask(t *testing.T, conn net.Conn, kind tdswire.Type, body []byte) []byte {
	t.Helper()
	if err := tdswire.WriteMessage(conn, kind, body); err != nil {
		t.Fatal(err)
	}
	answer, err := tdswire.ReadMessage(conn, tdswire.Response, tdswire.MaxLogin)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func isNumber(answer []byte, n uint32) bool {
	return len(answer) > 7 && answer[0] == 0xAA && binary.LittleEndian.Uint32(answer[3:]) == n
}

func echo(t *testing.T, conn net.Conn) {
	t.Helper()
	text := strings.Repeat("select 1;", 20000)
	go func() { _, _ = conn.Write([]byte(text)) }()
	got := make([]byte, len(text))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != strings.ToUpper(text) {
		t.Fatalf("the bytes after the login: %v", err)
	}
}

func TestSignIn(t *testing.T) {
	cert, roots := pair(t, nodeName)
	for _, strict := range []bool{false, true} {
		n := newToy(t, cert, "n1", always(welcome("n1")))
		f := start(t, roots, n.member("general", true))
		conn, says := f.connect(t, strict, false)
		if want := map[bool]tdswire.Encryption{false: tdswire.EncryptionRequired, true: tdswire.EncryptionOn}[strict]; says.Encryption != want || !says.MARS || says.Federated {
			t.Errorf("strict %v: the front's PRELOGIN is %+v", strict, says)
		}
		if got := ask(t, conn, tdswire.Login, login()); !bytes.Equal(got, welcome("n1")) {
			t.Fatalf("strict %v: %q", strict, got)
		}
		echo(t, conn)
		want := login()
		if !strict {
			binary.LittleEndian.PutUint32(want[8:], 16383)
		}
		if !bytes.Equal(n.logins[0], want) {
			t.Errorf("strict %v: the node got another login", strict)
		}
		_ = n.conns[0].Close() // the node goes: the client's connection ends
		if _, err := io.ReadAll(conn); err != nil && !strings.Contains(err.Error(), "reset") {
			t.Errorf("the end: %v", err)
		}
	}
}

// records counts the TLS records of data that come over a connection, and their sizes without what TLS adds.
type records struct {
	net.Conn
	mu    sync.Mutex
	seen  []byte
	since int
}

func (r *records) Read(b []byte) (int, error) {
	n, err := r.Conn.Read(b)
	r.mu.Lock()
	r.seen = append(r.seen, b[:n]...)
	r.mu.Unlock()
	return n, err
}

func (r *records) sizes() (out []int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	const header, added = 5, 8 + 16 // of TLS 1.2 with AES-GCM; ChaCha20 adds 16
	for at := r.since; at+header <= len(r.seen); {
		size := int(binary.BigEndian.Uint16(r.seen[at+3:]))
		if r.seen[at] == 0x17 {
			out = append(out, size-added)
		}
		at += header + size
		r.since = at
	}
	return out
}

// TestPacketsAndRecords: a client of TDS 7.x gets each packet in one TLS record, of a long answer to its login and of a
// node's stream alike - MSOLEDBSQL of SQL Server 2022 hangs up otherwise.
func TestPacketsAndRecords(t *testing.T) {
	cert, roots := pair(t, nodeName)
	long := slices.Concat(number(5701, 0, strings.Repeat("x", 3000)), welcome("a")) // 6 KB: two packets
	n := newToy(t, cert, "a", always(long))
	f := start(t, roots, n.member("a", true))
	raw, err := net.Dial("tcp", f.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(20 * time.Second))
	if err := tdswire.WriteMessage(raw, tdswire.Prelogin, tdswire.PreloginMessage{}.Bytes()); err != nil {
		t.Fatal(err)
	}
	if _, err := tdswire.ReadMessage(raw, tdswire.Response, tdswire.MaxPrelogin); err != nil {
		t.Fatal(err)
	}
	inside := &insidePrelogin{Conn: raw}
	conn := tls.Client(inside, &tls.Config{RootCAs: f.public, ServerName: "front", DynamicRecordSizingDisabled: true,
		CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256}})
	if err := conn.Handshake(); err != nil {
		t.Fatal(err)
	}
	inside.over = true
	seen := &records{Conn: raw}
	inside.Conn = seen
	if answer := ask(t, conn, tdswire.Login, login()); len(answer) != len(long) {
		t.Fatalf("the answer to the login: %d bytes", len(answer))
	}
	if got, want := seen.sizes(), []int{4096, len(long) + 2*8 - 4096}; !slices.Equal(got, want) {
		t.Errorf("the login's records %v, want %v", got, want)
	}
	const packets = 50
	buffer := make([]byte, 4096)
	for range packets { // the toy answers each write with one of the same size
		if _, err := conn.Write(buffer); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(conn, buffer); err != nil {
			t.Fatal(err)
		}
	}
	if got := seen.sizes(); len(got) != packets || slices.Min(got) != 4096 || slices.Max(got) != 4096 {
		t.Errorf("%d packets came in the records %v", packets, got)
	}
}

func TestSeats(t *testing.T) {
	cert, roots := pair(t, nodeName)
	type toys map[string][]byte // "<label> <group>": its answer
	for name, c := range map[string]struct {
		nodes toys
		want  []byte
		tried int
	}{
		"in the group a node names":     {toys{"a general": otherGroup("nobody,eu%20north"), "b eu north": welcome("b")}, welcome("b"), 2},
		"past a full node":              {toys{"a general": full, "b general": welcome("b")}, welcome("b"), 0},
		"every node full":               {toys{"a general": full}, full, 1},
		"another group at most twice":   {toys{"a general": otherGroup("x"), "b x": otherGroup("y"), "c y": otherGroup("z"), "d z": welcome("d")}, otherGroup("z"), 3},
		"no room at most twice":         {toys{"a general": full, "b general": full, "c general": full, "d general": full}, full, 3},
		"a wrong password is not asked": {toys{"a general": failed, "b general": failed}, failed, 1},
		"a node that hangs up": {toys{"a general": nil, "b general": nil},
			tdswire.ErrorAnswer(tdswire.ErrorUnavailable, unavailableText), 1},
	} {
		t.Run(name, func(t *testing.T) {
			var all []*toy
			var members []fleet.Node
			for at, answer := range c.nodes {
				label, group, _ := strings.Cut(at, " ")
				n := newToy(t, cert, label, always(answer))
				all, members = append(all, n), append(members, n.member(group, group == "general"))
			}
			conn, _ := start(t, roots, members...).connect(t, false, false)
			if got := ask(t, conn, tdswire.Login, login()); !bytes.Equal(got, c.want) {
				t.Errorf("the client got %q", got)
			}
			tried := 0
			for _, n := range all {
				tried += n.count()
			}
			if c.tried != 0 && tried != c.tried {
				t.Errorf("%d logins, want %d", tried, c.tried)
			}
		})
	}
}

func TestUnreachable(t *testing.T) {
	cert, roots := pair(t, nodeName)
	gone := newToy(t, cert, "gone", nil)
	_ = gone.listener.Close()
	n := newToy(t, cert, "n1", always(welcome("n1")))
	f := start(t, roots, gone.member("general", true), n.member("general", true))
	for range 6 {
		conn, _ := f.connect(t, false, false)
		if got := ask(t, conn, tdswire.Login, login()); !bytes.Equal(got, welcome("n1")) {
			t.Fatalf("%q", got)
		}
	}
	// a node whose certificate is not the group's gets no login
	foreign, _ := pair(t, nodeName)
	other := newToy(t, foreign, "other", always(welcome("other")))
	wrongName, _ := pair(t, "hugr-node-y.hugr.svc")
	named := newToy(t, wrongName, "named", always(welcome("named")))
	conn, _ := start(t, roots, other.member("general", true), named.member("general", true)).connect(t, false, false)
	if got := ask(t, conn, tdswire.Login, login()); !isNumber(got, 40613) || other.count()+named.count() != 0 {
		t.Errorf("%q, %d and %d logins", got, other.count(), named.count())
	}
}

func TestToken(t *testing.T) {
	cert, roots := pair(t, nodeName)
	turns := func(last []byte) func(int) []byte {
		return func(turn int) []byte {
			if turn == 0 {
				return asksToken
			}
			return last
		}
	}
	a, b := newToy(t, cert, "a", turns(otherGroup("etl"))), newToy(t, cert, "b", turns(welcome("b")))
	a.federated, b.federated = true, true
	f := start(t, roots, a.member("general", true), b.member("etl", false))
	conn, says := f.connect(t, false, true)
	if !says.Federated {
		t.Fatal("the nodes take tokens, and the front did not say so")
	}
	if got := ask(t, conn, tdswire.Login, login()); !bytes.Equal(got, asksToken) {
		t.Fatalf("%q", got)
	}
	if got := ask(t, conn, tdswire.Token, []byte("the token")); !bytes.Equal(got, welcome("b")) {
		t.Fatalf("%q", got)
	}
	if string(a.tokens[0]) != "the token" || string(b.tokens[0]) != "the token" {
		t.Errorf("tokens: %q, %q", a.tokens, b.tokens)
	}
	// a client that brings no token is told so, and the nodes were asked about tokens once
	if _, says := f.connect(t, true, true); !says.Federated || a.prelogins+b.prelogins != 3 {
		t.Errorf("%+v after %d and %d PRELOGINs", says, a.prelogins, b.prelogins)
	}
}

func TestFederatedUnknown(t *testing.T) {
	cert, roots := pair(t, nodeName)
	n := newToy(t, cert, "n", always(welcome("n")))
	if _, says := start(t, roots, n.member("general", true)).connect(t, false, true); says.Federated {
		t.Error("the node takes no token, and the front said it does")
	}
	if _, says := start(t, roots).connect(t, false, true); !says.Federated {
		t.Error("with no node to ask, the login decides")
	}
}

func TestHeld(t *testing.T) {
	cert, roots := pair(t, nodeName)
	a := newToy(t, cert, "a", always(otherGroup("etl")))
	b := newToy(t, cert, "b", always(welcome("b")))
	f := start(t, roots, a.member("general", true))
	client := fake.NewClientset()
	f.Demand = &demand.Demand{Client: client, Namespace: "hugr", Holder: "front-0", Poll: 20 * time.Millisecond}
	conn, _ := f.connect(t, false, false)
	started := time.Now()
	if got := ask(t, conn, tdswire.Login, login()); !isNumber(got, 40613) {
		t.Fatalf("%q", got)
	}
	if took := time.Since(started); took < f.Hold/2 || took > 10*f.Hold {
		t.Errorf("held for %v", took)
	}
	if _, err := client.CoordinationV1().Leases("hugr").Get(context.Background(), nodeproto.DemandLeaseName("etl"), metav1.GetOptions{}); err != nil {
		t.Errorf("no demand for the group: %v", err)
	}
	// the node comes while the client is held
	f.Hold = 10 * time.Second
	conn, _ = f.connect(t, false, false)
	time.AfterFunc(200*time.Millisecond, func() {
		f.Fleet.Set(fleet.NewView([]fleet.Node{a.member("general", true), b.member("etl", false)}))
	})
	if got := ask(t, conn, tdswire.Login, login()); !bytes.Equal(got, welcome("b")) {
		t.Fatalf("%q", got)
	}
	echo(t, conn)
}

func TestClientLeavesWhileHeld(t *testing.T) {
	_, roots := pair(t, nodeName)
	f := start(t, roots)
	f.NoNodeWait, f.Hold = time.Minute, time.Minute
	conn, _ := f.connect(t, false, false)
	_ = tdswire.WriteMessage(conn, tdswire.Login, login())
	time.Sleep(50 * time.Millisecond)
	_ = conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.Shutdown(ctx); err != nil {
		t.Errorf("the front still holds a client that left: %v", err)
	}
}

func TestRefusedAtTheDoor(t *testing.T) {
	_, roots := pair(t, nodeName)
	f := start(t, roots)
	send := func(bytes []byte) []byte {
		raw, err := net.Dial("tcp", f.addr)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		_ = raw.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = raw.Write(bytes)
		answer, err := io.ReadAll(raw)
		if err != nil && !strings.Contains(err.Error(), "reset") {
			t.Errorf("the front keeps the connection: %v", err)
		}
		return answer
	}
	if got := send([]byte("GET / HTTP/1.1\r\n\r\n")); len(got) != 0 {
		t.Errorf("an answer to HTTP: %q", got)
	}
	var plain bytes.Buffer
	_ = tdswire.WriteMessage(&plain, tdswire.Prelogin, tdswire.PreloginMessage{Encryption: tdswire.EncryptionNotSupported}.Bytes())
	if got := send(plain.Bytes()); len(got) == 0 { // it hears that encryption is required
		t.Error("no PRELOGIN for a client without encryption")
	}
	raw, _ := net.Dial("tcp", f.addr) // TLS first, without TDS 8's name
	conn := tls.Client(raw, &tls.Config{RootCAs: f.public, ServerName: "front"})
	defer conn.Close()
	if _, err := conn.Write([]byte("x")); err == nil {
		if _, err := conn.Read(make([]byte, 1)); err == nil {
			t.Error("a TLS client without ALPN tds/8.0 is served")
		}
	}
}

func TestCertificateRenewed(t *testing.T) {
	cert, roots := pair(t, nodeName)
	n := newToy(t, cert, "n", always(welcome("n")))
	f := start(t, roots, n.member("general", true))
	before, _ := pair(t, "front")
	after, public := pair(t, "front")
	var now atomic.Pointer[tls.Certificate]
	now.Store(&before)
	f.Certificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return now.Load(), nil }
	now.Store(&after)
	f.public = public
	for _, strict := range []bool{false, true} {
		conn, _ := f.connect(t, strict, false)
		ask(t, conn, tdswire.Login, login())
	}
}

func TestShutdown(t *testing.T) {
	cert, roots := pair(t, nodeName)
	n := newToy(t, cert, "n", always(welcome("n")))
	f := start(t, roots, n.member("general", true))
	conn, _ := f.connect(t, false, false)
	ask(t, conn, tdswire.Login, login())
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	over := make(chan error, 1)
	go func() { over <- f.Shutdown(ctx) }()
	time.Sleep(50 * time.Millisecond)
	if _, err := net.Dial("tcp", f.addr); err == nil {
		t.Error("a new client while the front stops")
	}
	echo(t, conn) // the open one goes on
	if err := <-over; err == nil {
		t.Error("the open connection was not cut")
	}
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("the connection lives on")
	}
}
