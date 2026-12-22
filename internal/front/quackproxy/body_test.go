package quackproxy

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
)

// lateEnd is a request's body whose reads past `left` bytes come late, as under load.
type lateEnd struct {
	io.ReadCloser
	left int64
}

func (b *lateEnd) Read(p []byte) (int, error) {
	if b.left <= 0 {
		time.Sleep(100 * time.Millisecond)
	} else if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	if err == io.EOF && n > 0 {
		err = nil // the end is told by the next read
	}
	return n, err
}

// TestAnswerBeforeTheBodysEnd: a node answers once it has the message's last byte. The front's own look for the
// body's end may come after that, and must not cut the answer.
func TestAnswerBeforeTheBodysEnd(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 32<<20)
	n := startNode(t, "a", func(w http.ResponseWriter, _ []byte) { _, _ = w.Write(big) })
	f := fleet.New()
	f.Set(fleet.NewView([]fleet.Node{member(n, "g", true, true)}))
	p := &Proxy{Fleet: f, Namespace: "x", NoNodeWait: 200 * time.Millisecond, Insecure: true}
	h := p.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = &lateEnd{r.Body, r.ContentLength}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	resp, err := http.Post(srv.URL+"/quack", "application/octet-stream", bytes.NewReader(corpus(t, "request_fetch")))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	time.Sleep(300 * time.Millisecond) // the answer is still on its way when the front looks for the body's end
	got, err := io.Copy(io.Discard, resp.Body)
	if err != nil || got != int64(len(big)) {
		t.Fatalf("%d bytes of %d: %v", got, len(big), err)
	}
}

// TestAnswerBeforeTheMessageIsWhole: a node may answer a message it has not read to its end.
func TestAnswerBeforeTheMessageIsWhole(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 32<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		_, _ = w.Write(big)
	}))
	t.Cleanup(srv.Close)
	n := startNode(t, "a", func(http.ResponseWriter, []byte) {})
	n.srv.Close()
	n.srv = srv
	f := fleet.New()
	f.Set(fleet.NewView([]fleet.Node{member(n, "g", true, true)}))
	p := &Proxy{Fleet: f, Namespace: "x", NoNodeWait: 200 * time.Millisecond, Insecure: true}
	h := p.Handler()
	const tail = 100 << 10
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = &lateEnd{r.Body, r.ContentLength - tail} // the tail is read while the answer is on its way
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	message := append(corpus(t, "request_fetch"), make([]byte, tail)...)
	resp, err := http.Post(front.URL+"/quack", "application/octet-stream", bytes.NewReader(message))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	time.Sleep(300 * time.Millisecond)
	got, err := io.Copy(io.Discard, resp.Body)
	if err != nil || got != int64(len(big)) {
		t.Fatalf("%d bytes of %d: %v", got, len(big), err)
	}
}
