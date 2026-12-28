package console

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// setFront gives the harness's platform a front with the given address and certificate.
func setFront(t *testing.T, h *harness, front *v1alpha1.FrontSpec) {
	t.Helper()
	var p v1alpha1.HugrPlatform
	if err := h.kube.Get(context.Background(), client.ObjectKey{Namespace: "hugr", Name: "hugr"}, &p); err != nil {
		t.Fatal(err)
	}
	p.Spec.Front = front
	if err := h.kube.Update(context.Background(), &p); err != nil {
		t.Fatal(err)
	}
}

// caFile writes a CA's certificate followed by its key, as a careless source could hold both: the console must serve
// the certificate alone.
func caFile(t *testing.T) (string, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "hugr-platform"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	path := filepath.Join(t.TempDir(), "ca.crt")
	body := append(append([]byte{}, cert...), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})...)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, cert
}

func getRaw(h *harness, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.http.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

// spec 030: the console says where the clients reach the front, and offers the internal CA only when the front's
// certificate is that CA's - its certificate, never a key
func TestConnectFront(t *testing.T) {
	h := newHarness(t, observeInfo, node("hugr-node-etl-a", "etl"))
	path, cert := caFile(t)
	h.server.InternalCAFile = path

	// no front address: the config names none, and no CA is served
	setFront(t, h, &v1alpha1.FrontSpec{})
	if _, out, _ := h.do(t, "GET", APIPrefix+"config", "", ""); out["front"] != nil {
		t.Fatalf("a front without an address: %v", out["front"])
	}
	if w := getRaw(h, APIPrefix+"ca.pem"); w.Code != http.StatusNotFound {
		t.Fatalf("the CA served for a front whose certificate is not the internal CA's: %d", w.Code)
	}

	// an address with the Service's ports, the certificate the internal CA's
	setFront(t, h, &v1alpha1.FrontSpec{Address: &v1alpha1.FrontAddress{Host: "hugr.example.org"},
		Certificate: v1alpha1.FrontCertificateSpec{InternalCA: true}})
	_, out, _ := h.do(t, "GET", APIPrefix+"config", "", "")
	front, _ := out["front"].(map[string]any)
	if front["host"] != "hugr.example.org" || front["flightPort"] != float64(32010) || front["quackPort"] != float64(9494) ||
		front["internalCA"] != true {
		t.Fatalf("the front's address with the default ports: %v", out["front"])
	}
	w := getRaw(h, APIPrefix+"ca.pem")
	if w.Code != 200 || w.Body.String() != string(cert) || strings.Contains(w.Body.String(), "PRIVATE KEY") {
		t.Fatalf("ca.pem is the CA's certificate alone: %d %q", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), "hugr-ca.pem") {
		t.Errorf("ca.pem's file name: %q", w.Header().Get("Content-Disposition"))
	}

	// SQL Server's clients: only where the door is, on the port they see
	for _, c := range []struct {
		port, outside int32
		want          any
	}{{0, 1433, nil}, {1433, 0, float64(1433)}, {1433, 14330, float64(14330)}} {
		setFront(t, h, &v1alpha1.FrontSpec{TDSPort: c.port, Address: &v1alpha1.FrontAddress{Host: "h", TDSPort: c.outside}})
		_, out, _ = h.do(t, "GET", APIPrefix+"config", "", "")
		if front, _ = out["front"].(map[string]any); front["tdsPort"] != c.want {
			t.Errorf("tdsPort %v for %+v", front["tdsPort"], c)
		}
	}

	// an outside load balancer's ports, and the administrator's own certificate: no CA offered
	setFront(t, h, &v1alpha1.FrontSpec{Address: &v1alpha1.FrontAddress{Host: "10.0.0.7", FlightPort: 443, QuackPort: 8443}})
	_, out, _ = h.do(t, "GET", APIPrefix+"config", "", "")
	front, _ = out["front"].(map[string]any)
	if front["flightPort"] != float64(443) || front["quackPort"] != float64(8443) || front["internalCA"] != false {
		t.Fatalf("the front's own ports, the administrator's certificate: %v", out["front"])
	}
	if w := getRaw(h, APIPrefix+"ca.pem"); w.Code != http.StatusNotFound {
		t.Fatalf("the CA served for the administrator's certificate: %d", w.Code)
	}
}

// discoveringNodes answers a door's discovery document, or fails for the nodes it names
type discoveringNodes struct {
	*fakeNodes
	fail  map[string]bool
	asked []string
}

func (d *discoveringNodes) Discover(_ context.Context, node fleet.Node) ([]byte, error) {
	d.asked = append(d.asked, node.Label)
	if d.fail[node.Label] {
		return nil, errUnreachable
	}
	return []byte(`{"issuers":[{"name":"corp","clients":[{"name":"desktop","client_id":"hugr-desktop","flows":["authcode","device"]}]}]}`), nil
}

// spec 030: the Connect page's clients - a node's Flight door's discovery, from the first node that answers, for anyone
// signed in; the person's token is not what the door is asked with
func TestConnectDiscovery(t *testing.T) {
	h := newHarness(t, observeInfo, node("hugr-node-etl-a", "etl"), node("hugr-node-general-a", "general"))
	d := &discoveringNodes{fakeNodes: h.nodes, fail: map[string]bool{}}
	h.server.Nodes = d
	code, out, _ := h.do(t, "GET", APIPrefix+"connect", opsToken, "")
	doc, _ := out["discovery"].(map[string]any)
	if code != 200 || doc == nil || len(doc["issuers"].([]any)) != 1 {
		t.Fatalf("the door's discovery: %d %v", code, out)
	}
	// the first node unreachable: the next one answers
	d.fail[d.asked[0]] = true
	d.asked = nil
	if code, out, _ = h.do(t, "GET", APIPrefix+"connect", opsToken, ""); code != 200 || len(d.asked) != 2 {
		t.Fatalf("a node that does not answer, then one that does: %d %v %v", code, out, d.asked)
	}
	// none answers: 503, named
	d.fail = map[string]bool{"hugr-node-etl-a": true, "hugr-node-general-a": true}
	if code, out, _ = h.do(t, "GET", APIPrefix+"connect", opsToken, ""); code != http.StatusServiceUnavailable || out["error"] != "no_node" {
		t.Fatalf("no node answers: %d %v", code, out)
	}
	if code, _, _ = h.do(t, "GET", APIPrefix+"connect", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("the clients without a sign-in: %d", code)
	}
}
