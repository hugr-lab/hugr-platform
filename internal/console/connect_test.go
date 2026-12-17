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
