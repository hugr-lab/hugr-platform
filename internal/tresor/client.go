// Package tresor is the orchestrator's client of tresor (the duckdb-secrets/1 protocol): it reads the material of a
// secret granted to the operator's role, with the operator's projected ServiceAccount token as its bearer (specs 021,
// 022). The material is kept in memory by the caller only; nothing here logs or returns a value in an error.
package tresor

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Client reads secrets from tresor as the operator.
type Client struct {
	base      string
	tokenFile string
	client    *http.Client

	mu  sync.Mutex
	api string
}

// New is a client of tresor at base (https://host[:port]), verifying it with roots (nil: the system's), its bearer
// read from tokenFile at each request (the kubelet renews it).
func New(base, tokenFile string, roots *x509.CertPool) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	return &Client{base: strings.TrimRight(base, "/"), tokenFile: tokenFile,
		client: &http.Client{Transport: transport, Timeout: 30 * time.Second,
			// the bearer is the operator's identity: never carried to wherever a redirect points
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// The ways a read fails that a caller tells apart: each says what to do, never what the secret holds.
var (
	// ErrNotFound: no such secret, or the operator cannot see it.
	ErrNotFound = errors.New("no such secret in tresor, or the operator cannot see it")
	// ErrNotGranted: the operator's role holds no use of the secret.
	ErrNotGranted = errors.New("the operator's role holds no use of the secret in tresor")
	// ErrUnauthenticated: tresor refused the operator's token.
	ErrUnauthenticated = errors.New("tresor refused the operator's token")
)

// Error is a refusal or failure tresor answered: its status and problem type, the detail cut short. The detail is
// tresor's text, which names no value (its protocol: "the detail says what, never the value").
type Error struct {
	Status int
	Type   string
	Detail string
}

func (e *Error) Error() string {
	switch {
	case e.Type == "":
		return fmt.Sprintf("tresor answered %d", e.Status)
	case e.Detail == "":
		return fmt.Sprintf("tresor answered %d %s", e.Status, e.Type)
	default:
		return fmt.Sprintf("tresor answered %d %s: %s", e.Status, e.Type, e.Detail)
	}
}

// Is maps tresor's answers onto the errors a caller tells apart.
func (e *Error) Is(target error) bool {
	switch target {
	case ErrNotFound:
		return e.Status == http.StatusNotFound
	case ErrNotGranted:
		return e.Status == http.StatusForbidden && e.Type == "no_verb"
	case ErrUnauthenticated:
		return e.Status == http.StatusUnauthorized
	}
	return false
}

// Param is one parameter of a secret: text, or a typed value ({"type", "value"}).
type Param struct {
	Type  string          // VARCHAR for text
	Text  string          // the value when it is text
	Value json.RawMessage // the value as tresor sent it
}

// UnmarshalJSON reads a bare string (VARCHAR) or {"type", "value"}.
func (p *Param) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		*p = Param{Type: "VARCHAR", Text: text, Value: data}
		return nil
	}
	var typed struct {
		Type  string          `json:"type"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(data, &typed); err != nil || typed.Type == "" {
		return errors.New("a parameter that is neither text nor {type, value}")
	}
	*p = Param{Type: typed.Type, Value: typed.Value}
	if strings.EqualFold(typed.Type, "VARCHAR") {
		if err := json.Unmarshal(typed.Value, &p.Text); err != nil {
			return errors.New("a VARCHAR parameter whose value is not a string")
		}
	}
	return nil
}

// Secret is a secret's material, as the operator reads it.
type Secret struct {
	Name      string           `json:"name"`
	Type      string           `json:"type"`
	Scope     []string         `json:"scope"`
	Params    map[string]Param `json:"params"`
	ExpiresAt *time.Time       `json:"expires_at"`
}

// Secret reads a secret's material: the operator's role must hold its use.
func (c *Client) Secret(ctx context.Context, name string) (*Secret, error) {
	api, err := c.discover(ctx)
	if err != nil {
		return nil, err
	}
	var s Secret
	if err := c.do(ctx, http.MethodGet, api+"/v1/secrets/"+url.PathEscape(name), nil, true, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// HTTPHeaders are the request headers an http secret gives: bearer_token as Authorization: Bearer, and
// extra_http_headers (MAP(VARCHAR, VARCHAR)) as they are. A secret of another type, or one giving neither, is an
// error that names no value.
func HTTPHeaders(s *Secret) (map[string]string, error) {
	if s.Type != "http" {
		return nil, fmt.Errorf("the secret %q is of type %q, not http", s.Name, s.Type)
	}
	headers := map[string]string{}
	if p, ok := s.Params["extra_http_headers"]; ok {
		var m map[string]string
		if err := json.Unmarshal(p.Value, &m); err != nil {
			return nil, fmt.Errorf("the secret %q: extra_http_headers is not a map of text", s.Name)
		}
		for k, v := range m {
			if k == "" || strings.ContainsAny(k, " \t\r\n:") || strings.ContainsAny(v, "\r\n") {
				return nil, fmt.Errorf("the secret %q: extra_http_headers holds a header that is not one", s.Name)
			}
			headers[k] = v
		}
	}
	if p, ok := s.Params["bearer_token"]; ok {
		if p.Text == "" || strings.ContainsAny(p.Text, "\r\n") {
			return nil, fmt.Errorf("the secret %q: bearer_token is not a token", s.Name)
		}
		headers["Authorization"] = "Bearer " + p.Text
	}
	if len(headers) == 0 {
		return nil, fmt.Errorf("the secret %q gives neither bearer_token nor extra_http_headers", s.Name)
	}
	return headers, nil
}

// discover reads the service's API base from its discovery document, once.
func (c *Client) discover(ctx context.Context) (string, error) {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api != "" {
		return api, nil
	}
	var doc struct {
		Protocol string `json:"protocol"`
		API      string `json:"api"`
	}
	if err := c.do(ctx, http.MethodGet, c.base+"/.well-known/duckdb-secrets", nil, false, &doc); err != nil {
		return "", fmt.Errorf("tresor's discovery: %w", err)
	}
	if !strings.HasPrefix(doc.Protocol, "duckdb-secrets/") {
		return "", errors.New("tresor's discovery names no duckdb-secrets protocol")
	}
	u, err := url.Parse(doc.API)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" {
		return "", errors.New("tresor's discovery names an api that is not an https URL without userinfo")
	}
	api = strings.TrimRight(doc.API, "/")
	c.mu.Lock()
	c.api = api
	c.mu.Unlock()
	return api, nil
}

func (c *Client) do(ctx context.Context, method, target string, body []byte, auth bool, out any) error {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth {
		token, err := readToken(c.tokenFile)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		// the transport's error names the URL, which holds no query and no credential here
		return fmt.Errorf("tresor unreachable: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("tresor's answer not read: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var problem struct {
			Type   string `json:"type"`
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(data, &problem)
		if len(problem.Detail) > 300 {
			problem.Detail = problem.Detail[:300]
		}
		return &Error{Status: resp.StatusCode, Type: problem.Type, Detail: problem.Detail}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("tresor answered something that is not the protocol's")
		}
	}
	return nil
}

// readToken reads the projected token at each request (the kubelet renews it); never logged.
func readToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("the operator's projected token for tresor cannot be read")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", errors.New("the operator's projected token file for tresor holds no token")
	}
	return token, nil
}

// ErrRateLimited: tresor refused a mint for the caller's rate (429): try again later.
var ErrRateLimited = errors.New("tresor limits the operator's mints for now")

// SigningKeys are a signing secret's public keys (spec 021: a hugr_extension_signing secret, tresor's sign): base64
// DER SPKI, computed by tresor on each read, never empty, with when they must be read again.
func (c *Client) SigningKeys(ctx context.Context, name string) ([]string, time.Time, error) {
	s, err := c.Secret(ctx, name)
	if err != nil {
		return nil, time.Time{}, err
	}
	p, ok := s.Params["public_keys"]
	if !ok {
		return nil, time.Time{}, fmt.Errorf("the secret %q lists no public_keys", name)
	}
	var keys []string
	if err := json.Unmarshal(p.Value, &keys); err != nil || len(keys) == 0 {
		return nil, time.Time{}, fmt.Errorf("the secret %q: public_keys is not a list of keys", name)
	}
	if sign, ok := s.Params["sign"]; !ok || !strings.HasPrefix(sign.Text, "mint+sign://") {
		return nil, time.Time{}, fmt.Errorf("the secret %q signs nothing: no mint+sign:// param", name)
	}
	expires := time.Now().Add(time.Minute)
	if s.ExpiresAt != nil {
		expires = *s.ExpiresAt
	}
	return keys, expires, nil
}

// Sign asks tresor to sign a digest with the secret's key named by its fingerprint (tresor's sign operation): the
// signature, which tresor verified before answering.
func (c *Client) Sign(ctx context.Context, secret string, digest []byte, fingerprint string) ([]byte, error) {
	api, err := c.discover(ctx)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]any{"param": "sign", "operation": "sign",
		"input": base64.StdEncoding.EncodeToString(digest), "context": map[string]string{"key": fingerprint}})
	var answer struct {
		Value string `json:"value"`
	}
	err = c.do(ctx, http.MethodPost, api+"/v1/secrets/"+url.PathEscape(secret)+"/mint", body, true, &answer)
	var refused *Error
	if errors.As(err, &refused) && refused.Status == http.StatusTooManyRequests {
		return nil, ErrRateLimited
	}
	if err != nil {
		return nil, err
	}
	sig, err := base64.StdEncoding.DecodeString(answer.Value)
	if err != nil {
		return nil, errors.New("tresor's signature is not base64")
	}
	return sig, nil
}
