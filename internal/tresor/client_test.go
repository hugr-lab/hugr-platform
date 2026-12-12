package tresor

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const secretValue = "s3cr3t-0f9a8b7c"

// fakeTresor serves discovery and one http secret to the operator's token, and refuses the rest as tresor does.
func fakeTresor(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		problem := func(status int, kind string) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"type": kind, "detail": "a fixed detail"})
		}
		switch {
		case r.URL.Path == "/.well-known/duckdb-secrets":
			_ = json.NewEncoder(w).Encode(map[string]any{"protocol": "duckdb-secrets/1", "api": srv.URL})
			return
		case r.Header.Get("Authorization") != "Bearer operator-token":
			problem(http.StatusUnauthorized, "unauthenticated")
			return
		}
		switch r.URL.Path {
		case "/v1/secrets/otel":
			_, _ = w.Write([]byte(`{"name":"otel","type":"http","scope":["https://otel"],"params":{` +
				`"bearer_token":"` + secretValue + `",` +
				`"extra_http_headers":{"type":"MAP(VARCHAR, VARCHAR)","value":{"X-Tenant":"ops"}}},` +
				`"redact_keys":["bearer_token"],"expires_at":null}`))
		case "/v1/secrets/s3":
			_, _ = w.Write([]byte(`{"name":"s3","type":"s3","params":{"key_id":"k"}}`))
		case "/v1/secrets/kept":
			problem(http.StatusForbidden, "no_verb")
		default:
			problem(http.StatusNotFound, "not_found")
		}
	}))
	t.Cleanup(srv.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("operator-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return srv, token
}

func pool(srv *httptest.Server) *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(srv.Certificate())
	return p
}

func TestReadsAnHTTPSecret(t *testing.T) {
	srv, token := fakeTresor(t)
	c := New(srv.URL, token, pool(srv))
	s, err := c.Secret(context.Background(), "otel")
	if err != nil {
		t.Fatal(err)
	}
	headers, err := HTTPHeaders(s)
	if err != nil {
		t.Fatal(err)
	}
	if headers["Authorization"] != "Bearer "+secretValue || headers["X-Tenant"] != "ops" || len(headers) != 2 {
		t.Errorf("headers: %d of them", len(headers))
	}
}

func TestRefusalsSayWhatToDoAndNoValue(t *testing.T) {
	srv, token := fakeTresor(t)
	c := New(srv.URL, token, pool(srv))
	if _, err := c.Secret(context.Background(), "kept"); !errors.Is(err, ErrNotGranted) {
		t.Errorf("no use: %v", err)
	}
	if _, err := c.Secret(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(bad, []byte("someone-else"), 0o600)
	if _, err := New(srv.URL, bad, pool(srv)).Secret(context.Background(), "otel"); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("another token: %v", err)
	}
	if _, err := New(srv.URL, filepath.Join(t.TempDir(), "none"), pool(srv)).Secret(context.Background(), "otel"); err == nil ||
		strings.Contains(err.Error(), "none") {
		t.Errorf("no token file: %v", err)
	}
	s, err := c.Secret(context.Background(), "s3")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := HTTPHeaders(s); err == nil {
		t.Error("an s3 secret gives no http headers")
	}
	// a secret whose values are broken says so without quoting them
	broken := &Secret{Name: "b", Type: "http", Params: map[string]Param{"bearer_token": {Type: "VARCHAR",
		Text: "a\r\nInjected: " + secretValue}}}
	if _, err := HTTPHeaders(broken); err == nil || strings.Contains(err.Error(), secretValue) {
		t.Errorf("a broken token: %v", err)
	}
}

func TestDiscoveryMustBeHTTPS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"protocol": "duckdb-secrets/1", "api": "http://plain.example"})
	}))
	defer srv.Close()
	token := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(token, []byte("t"), 0o600)
	if _, err := New(srv.URL, token, pool(srv)).Secret(context.Background(), "otel"); err == nil {
		t.Error("an http api is refused")
	}
}
