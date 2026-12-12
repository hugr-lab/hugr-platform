// Package storeop is the operator's side of the extension store (spec 021): the ensures the nodes ask for on every
// replica, and the leader's keeping of the store - the signing keys and the discovery document, the target set filled
// with the boot and catalog entries, a new set for a replacement, the sets no one uses removed. Every fetch, set and key
// is an audit record (spec 022).
package storeop

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/build"
	"github.com/hugr-lab/hugr-platform/internal/extstore"
	"github.com/hugr-lab/hugr-platform/internal/tresor"
)

// Defaults of spec.extensions.
var (
	DefaultSigning   = []string{"hugr-extension-signing"}
	DefaultPlatforms = []string{"linux_amd64", "linux_arm64"}
)

// Signing secrets of the platform.
func Signing(p *v1alpha1.HugrPlatform) []string {
	if len(p.Spec.Extensions.Signing) > 0 {
		return p.Spec.Extensions.Signing
	}
	return DefaultSigning
}

// Platforms the store fills its boot and catalog entries for.
func Platforms(p *v1alpha1.HugrPlatform) []string {
	if len(p.Spec.Extensions.Platforms) > 0 {
		return p.Spec.Extensions.Platforms
	}
	return DefaultPlatforms
}

// Service is the store as every replica uses it: the volume, the platform's tresor, its CA bundle, the audit.
type Service struct {
	Store *extstore.Store
	// Reader reads the groups, Deployments, pods and the discovery ConfigMap (the manager's cache)
	Reader client.Reader
	// Tresor is the operator's client of the platform's tresor, verified by its CA bundle
	Tresor func(ctx context.Context, p *v1alpha1.HugrPlatform) (*tresor.Client, error)
	// Roots are the platform's CA bundle, which the fetches trust
	Roots func(ctx context.Context) (*x509.CertPool, error)
	Audit *audit.Auditor
	Now   func() time.Time

	once    sync.Once
	ensurer *extstore.Ensurer

	keysMu sync.Mutex
	keys   map[string]cachedKeys // secret -> its public keys, until they expire

	countMu sync.Mutex
	ensures map[string]int64    // a node's ensures by outcome, "present" included
	fetches map[[2]string]int64 // fetches by source and outcome
}

type cachedKeys struct {
	keys    []extstore.Key
	expires time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) init() {
	s.once.Do(func() {
		s.ensurer = &extstore.Ensurer{Store: s.Store, Now: s.Now, OnFetch: s.recordFetch}
	})
}

// recordFetch is the audit's extension.fetch (spec 021): what was asked, by whom, and how it ended.
func (s *Service) recordFetch(e extstore.FetchEvent) {
	s.countMu.Lock()
	if s.fetches == nil {
		s.fetches = map[[2]string]int64{}
	}
	s.fetches[[2]string{e.Request.Source, e.Outcome}]++
	s.countMu.Unlock()
	_ = s.Store.RecordFetch(e.Request.Source, extstore.FetchRecord{At: s.now().UTC(), Outcome: e.Outcome,
		Reason: e.Reason})
	ev := audit.Event{Kind: "extension.fetch", Reason: e.Reason, Attrs: []audit.Attr{
		audit.String("hugr.extension", e.Request.Name), audit.String("hugr.source", e.Request.Source),
		audit.String("hugr.version", e.Request.Version), audit.String("hugr.duckdb", e.Request.DuckDB),
		audit.String("hugr.platform_name", e.Request.Platform)}}
	ev.Actor, ev.Subject, ev.Pod = actorOf(e.Request.By)
	switch e.Outcome {
	case "stored":
		ev.Outcome = audit.Done
	case "refused":
		ev.Outcome = audit.Refused
	default:
		ev.Outcome = audit.Failed
	}
	if en := e.Entry; en != nil {
		ev.Attrs = append(ev.Attrs, audit.String("hugr.footer_version", en.FooterVersion),
			audit.String("hugr.source_key", en.SourceKey), audit.String("hugr.sha256", en.SHA256),
			audit.Int("hugr.size", en.Size))
	}
	s.Audit.Emit(context.Background(), ev)
}

// actorOf who asked: a pod (a node's ensure), or the orchestrator for its configuration
func actorOf(by string) (audit.Actor, string, string) {
	if by == "" || by == ByConfiguration {
		return audit.Orchestrator, "", ""
	}
	return audit.Node, by, by
}

// ByConfiguration is who asks for the boot and catalog entries.
const ByConfiguration = "configuration"

// Env is what an ensure fetches with for the platform now: its sources, the fetcher over its CA bundle with each
// source's tresor credential, and the signer by the key the store chose.
func (s *Service) Env(ctx context.Context, p *v1alpha1.HugrPlatform) (extstore.Env, error) {
	if s.Roots == nil || s.Tresor == nil {
		return extstore.Env{}, errors.New("the operator has no tresor client or CA bundle")
	}
	roots, err := s.Roots(ctx)
	if err != nil {
		return extstore.Env{}, errors.New("the platform's CA bundle is not read")
	}
	tc, err := s.Tresor(ctx, p)
	if err != nil {
		return extstore.Env{}, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	fetcher := &extstore.Fetcher{HTTP: &http.Client{Transport: transport, Timeout: 5 * time.Minute},
		Headers: func(ctx context.Context, secret string) (map[string]string, error) {
			sec, err := tc.Secret(ctx, secret)
			if err != nil {
				return nil, describe(err, secret, p)
			}
			return tresor.HTTPHeaders(sec)
		}}
	return extstore.Env{Sources: extstore.SourcesOf(p.Spec.Extensions.Sources), Fetcher: fetcher,
		Signer: &signer{svc: s, tresor: tc, platform: p}}, nil
}

// describe a tresor refusal of a secret: what to do, naming the secret and never a value
func describe(err error, secret string, p *v1alpha1.HugrPlatform) error {
	switch {
	case errors.Is(err, tresor.ErrNotGranted):
		return fmt.Errorf("the secret %q is not granted to role:%s in tresor", secret,
			p.Spec.Operator.EffectiveTresorRole())
	case errors.Is(err, tresor.ErrNotFound):
		return fmt.Errorf("no secret %q in tresor that role:%s may see", secret, p.Spec.Operator.EffectiveTresorRole())
	}
	return err
}

// SigningKeys of a signing secret, cached until tresor says they must be read again.
func (s *Service) SigningKeys(ctx context.Context, tc *tresor.Client, secret string) ([]extstore.Key, error) {
	s.keysMu.Lock()
	if c, ok := s.keys[secret]; ok && s.now().Before(c.expires) {
		s.keysMu.Unlock()
		return c.keys, nil
	}
	s.keysMu.Unlock()
	texts, expires, err := tc.SigningKeys(ctx, secret)
	if err != nil {
		return nil, err
	}
	keys, err := extstore.ParseKeys(texts)
	if err != nil {
		return nil, fmt.Errorf("the secret %q: %w", secret, err)
	}
	s.keysMu.Lock()
	if s.keys == nil {
		s.keys = map[string]cachedKeys{}
	}
	s.keys[secret] = cachedKeys{keys: keys, expires: expires}
	s.keysMu.Unlock()
	return keys, nil
}

// signer signs through tresor with the key the store chose (status.extensions.signing), of the secret that lists it.
type signer struct {
	svc      *Service
	tresor   *tresor.Client
	platform *v1alpha1.HugrPlatform
	// key, when set, is the one to sign with (the leader's choice this reconcile); else the platform's status
	key string
}

func (g *signer) Sign(ctx context.Context, digest [32]byte) ([]byte, extstore.Key, error) {
	fingerprint := g.key
	if fingerprint == "" && g.platform.Status.Extensions != nil {
		fingerprint = g.platform.Status.Extensions.Signing
	}
	if fingerprint == "" {
		return nil, extstore.Key{}, errors.New("no key every group trusts signs yet")
	}
	for _, secret := range Signing(g.platform) {
		keys, err := g.svc.SigningKeys(ctx, g.tresor, secret)
		if err != nil {
			continue
		}
		for _, k := range keys {
			if k.Fingerprint != fingerprint {
				continue
			}
			sig, err := g.tresor.Sign(ctx, secret, digest[:], fingerprint)
			if err != nil {
				return nil, extstore.Key{}, describe(err, secret, g.platform)
			}
			return sig, k, nil
		}
	}
	return nil, extstore.Key{}, fmt.Errorf("the key %s is in none of the signing secrets", fingerprint)
}

// SetsInUse are the sets some group's Deployment or pod mounts, the target and the rolled one: what an add reaches,
// and what is never removed.
func (s *Service) SetsInUse(ctx context.Context, p *v1alpha1.HugrPlatform) (map[string]bool, error) {
	in := map[string]bool{}
	if p.Status.ExtensionSet != "" {
		in[p.Status.ExtensionSet] = true
	}
	if p.Status.Extensions != nil && p.Status.Extensions.Target != "" {
		in[p.Status.Extensions.Target] = true
	}
	var pods corev1.PodList
	if err := s.Reader.List(ctx, &pods, client.InNamespace(p.Namespace), client.HasLabels{build.LabelGroup}); err != nil {
		return nil, err
	}
	for _, pod := range pods.Items {
		if set := pod.Annotations[build.AnnotationExtensionSet]; set != "" {
			in[set] = true
		}
	}
	templates, err := s.templates(ctx, p.Namespace)
	if err != nil {
		return nil, err
	}
	for _, t := range templates {
		if set := t.Annotations[build.AnnotationExtensionSet]; set != "" {
			in[set] = true
		}
	}
	return in, nil
}

// Ensure an extension a node asks for, in its set and every set in use of its duckdb version.
func (s *Service) Ensure(ctx context.Context, p *v1alpha1.HugrPlatform, req extstore.Request,
	set string) extstore.Result {
	s.init()
	res := func() extstore.Result {
		// present, or a conflict, is answered from the store: no tresor, no source
		if have, err := s.Store.Entry(set, req.Platform, req.Name); err == nil && have != nil &&
			(have.Same(req.Source, req.Version) || !req.Update) {
			return s.ensurer.Ensure(ctx, extstore.Env{}, req, set, nil)
		}
		env, err := s.Env(ctx, p)
		if err != nil {
			return extstore.Result{Outcome: extstore.Unavailable, Reason: "the orchestrator cannot fetch now: " +
				err.Error()}
		}
		return s.ensureWith(ctx, p, env, req, set)
	}()
	s.countMu.Lock()
	if s.ensures == nil {
		s.ensures = map[string]int64{}
	}
	s.ensures[string(res.Outcome)]++
	s.countMu.Unlock()
	return res
}

// Gauges are the store's metrics (spec 021): the nodes' ensures by outcome and the fetches by source and outcome of
// this replica, and the store's sets, entries and bytes from the leader alone (one volume, counted once).
func (s *Service) Gauges(leader func() bool) []audit.Gauge {
	return []audit.Gauge{
		{Name: "hugr.extensions.ensures", Description: "the nodes' ensures, by outcome", Counter: true,
			Read: func(context.Context) []audit.Point {
				s.countMu.Lock()
				defer s.countMu.Unlock()
				var out []audit.Point
				for o, n := range s.ensures {
					out = append(out, audit.Point{Value: n, Attrs: map[string]string{"outcome": o}})
				}
				return out
			}},
		{Name: "hugr.extensions.fetches", Description: "the fetches from the sources, by source and outcome",
			Counter: true, Read: func(context.Context) []audit.Point {
				s.countMu.Lock()
				defer s.countMu.Unlock()
				var out []audit.Point
				for k, n := range s.fetches {
					out = append(out, audit.Point{Value: n, Attrs: map[string]string{"source": k[0], "outcome": k[1]}})
				}
				return out
			}},
		{Name: "hugr.extensions.store", Description: "the store's sets, entries and bytes",
			Read: func(context.Context) []audit.Point {
				if !leader() {
					return nil
				}
				sets, err := s.Store.Sets()
				if err != nil {
					return nil
				}
				var entries, bytes int64
				for _, m := range sets {
					es, _ := s.Store.Entries(m.ID)
					entries += int64(len(es))
					for _, e := range es {
						bytes += e.Size
					}
				}
				return []audit.Point{{Value: int64(len(sets)), Attrs: map[string]string{"what": "sets"}},
					{Value: entries, Attrs: map[string]string{"what": "entries"}},
					{Value: bytes, Attrs: map[string]string{"what": "bytes"}}}
			}},
	}
}

func (s *Service) ensureWith(ctx context.Context, p *v1alpha1.HugrPlatform, env extstore.Env, req extstore.Request,
	set string) extstore.Result {
	s.init()
	meta, err := s.Store.Set(set)
	if err != nil {
		return extstore.Result{Outcome: extstore.Unavailable, Reason: "the node's set is not in the store"}
	}
	if meta.DuckDB != req.DuckDB {
		return extstore.Result{Outcome: extstore.Failed, Reason: fmt.Sprintf("the node runs duckdb %s and its set is for %s",
			req.DuckDB, meta.DuckDB)}
	}
	inUse, err := s.SetsInUse(ctx, p)
	if err != nil {
		return extstore.Result{Outcome: extstore.Unavailable, Reason: "the sets in use cannot be read now"}
	}
	var others []string
	for id := range inUse {
		if id == set {
			continue
		}
		if m, err := s.Store.Set(id); err == nil && m.DuckDB == req.DuckDB {
			others = append(others, id)
		}
	}
	return s.ensurer.Ensure(ctx, env, req, set, others)
}
