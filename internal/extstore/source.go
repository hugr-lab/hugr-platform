package extstore

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
)

// duckdb's own repositories
const (
	CoreURL      = "https://extensions.duckdb.org"
	CommunityURL = "https://community-extensions.duckdb.org"
)

// The ways a source's keys are known.
const (
	KeysDiscovery = "discovery"
	KeysCore      = "core"
	KeysCommunity = "community"
)

// maxExtension bounds a fetched extension, uncompressed.
const maxExtension = 1 << 30

// Source is a repository the orchestrator fetches from (spec.extensions.sources, defaults filled).
type Source struct {
	Name string
	URL  string
	Keys string
	// Auth is the tresor secret whose headers a fetch sends ("" a public source)
	Auth string
}

// SourcesOf the platform's sources: core and community known by name - their duckdb URL and keys unless the entry says
// otherwise - and the rest as written. A source is trusted only when listed.
func SourcesOf(specs []v1alpha1.ExtensionSourceSpec) map[string]Source {
	out := map[string]Source{}
	for _, s := range specs {
		src := Source{Name: s.Name, URL: strings.TrimRight(s.URL, "/"), Keys: s.Keys, Auth: s.Auth}
		switch s.Name {
		case "core":
			if src.URL == "" {
				src.URL = CoreURL
			}
			if src.Keys == "" {
				src.Keys = KeysCore
			}
		case "community":
			if src.URL == "" {
				src.URL = CommunityURL
			}
			if src.Keys == "" {
				src.Keys = KeysCommunity
			}
		}
		if src.Keys == "" {
			src.Keys = KeysDiscovery
		}
		out[s.Name] = src
	}
	return out
}

// Headers reads the headers a tresor http secret gives (the operator's role must hold its use).
type Headers func(ctx context.Context, secret string) (map[string]string, error)

// Fetcher reads extensions and keys from sources over https, with each source's credential read from tresor for the
// request and kept in memory only.
type Fetcher struct {
	HTTP    *http.Client
	Headers Headers
}

// ErrCredential is a source whose secret the operator may not read: nothing is fetched from it.
type ErrCredential struct{ Err error }

func (e *ErrCredential) Error() string { return "the source's credential: " + e.Err.Error() }
func (e *ErrCredential) Unwrap() error { return e.Err }

var part = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)

// URL of an extension in a source, duckdb's own template: <url>/<duckdb>/<platform>/<name>.duckdb_extension.gz, or
// <url>/<name>/<version>/<duckdb>/<platform>/... with a version.
func (s Source) ExtensionURL(name, version, duckdb, platform string) (string, error) {
	for _, p := range []string{name, duckdb, platform} {
		if !part.MatchString(p) {
			return "", fmt.Errorf("%q is not a name, version or platform", p)
		}
	}
	if version == "" {
		return fmt.Sprintf("%s/%s/%s/%s.duckdb_extension.gz", s.URL, duckdb, platform, name), nil
	}
	if !part.MatchString(version) {
		return "", fmt.Errorf("%q is not a version", version)
	}
	return fmt.Sprintf("%s/%s/%s/%s/%s/%s.duckdb_extension.gz", s.URL, name, version, duckdb, platform, name), nil
}

// Keys a source's extensions are verified with: duckdb's core or community keys, or the source's own discovery
// document, read each time with the source's credential.
func (f *Fetcher) Keys(ctx context.Context, s Source) ([]Key, error) {
	switch s.Keys {
	case KeysCore:
		return CoreKeys(), nil
	case KeysCommunity:
		return CommunityKeys(), nil
	}
	body, err := f.get(ctx, s, s.URL+"/.well-known/duckdb-extension-repo.json", 1<<20)
	if err != nil {
		return nil, fmt.Errorf("the source's discovery document: %w", err)
	}
	var doc struct {
		SignatureKeys []string `json:"signature_keys"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || len(doc.SignatureKeys) == 0 {
		return nil, errors.New("the source's discovery document names no signature_keys")
	}
	return ParseKeys(doc.SignatureKeys)
}

// Fetch an extension from a source, uncompressed.
func (f *Fetcher) Fetch(ctx context.Context, s Source, name, version, duckdb, platform string) ([]byte, error) {
	target, err := s.ExtensionURL(name, version, duckdb, platform)
	if err != nil {
		return nil, err
	}
	compressed, err := f.get(ctx, s, target, maxExtension)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, errors.New("the source's file is not gzip")
	}
	data, err := io.ReadAll(io.LimitReader(gz, maxExtension+1))
	if err != nil {
		return nil, errors.New("the source's file does not decompress")
	}
	if len(data) > maxExtension {
		return nil, errors.New("the source's file is past 1 GiB")
	}
	return data, nil
}

// errNotFound is a source that serves no such file.
var errNotFound = errors.New("the source serves no such extension")

func (f *Fetcher) get(ctx context.Context, s Source, target string, limit int64) ([]byte, error) {
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return nil, errors.New("a source is fetched over https only, without userinfo")
	}
	headers := map[string]string{}
	if s.Auth != "" {
		if f.Headers == nil {
			return nil, &ErrCredential{Err: errors.New("the operator reads no tresor secret")}
		}
		if headers, err = f.Headers(ctx, s.Auth); err != nil {
			return nil, &ErrCredential{Err: err}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("User-Agent", "hugr-platform")
	client := *f.HTTP
	host := u.Host
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		// a credential goes to the source's host alone: a redirect elsewhere carries none (http drops only
		// Authorization by itself), and plain http is never followed
		if next.URL.Scheme != "https" || len(via) > 5 {
			return errors.New("a redirect that is not https")
		}
		if next.URL.Host != host {
			for k := range headers {
				next.Header.Del(k)
			}
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the source is unreachable: %s", hostOnly(err, host))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, errNotFound
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, fmt.Errorf("the source refused the request (%d)", resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the source answered %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, errors.New("the source's answer was cut")
	}
	if int64(len(body)) > limit {
		return nil, errors.New("the source's answer is too large")
	}
	return body, nil
}

// hostOnly is a transport error as a fixed sentence and the host: never the URL's query (none here) nor a header
func hostOnly(err error, host string) string {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return host + " did not answer in time"
	}
	return host
}
