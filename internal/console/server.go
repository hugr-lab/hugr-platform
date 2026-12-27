package console

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/rand/v2"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/build"
	"github.com/hugr-lab/hugr-platform/internal/extstore"
	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
)

// APIPrefix of the console's API (spec 003).
const APIPrefix = "/api/v1/console/"

// Server is the console's HTTP side: the API under APIPrefix and the web build beside it.
type Server struct {
	// Platform is the HugrPlatform this console serves.
	Platform func(ctx context.Context) (*v1alpha1.HugrPlatform, error)
	// Reader reads the platform's groups (the manager's cache).
	Reader client.Reader
	// Groups writes the groups: one field by server-side apply, a new group, a deletion (spec 006).
	Groups GroupWriter
	// NewGroupTLS is the doors' certificate of a group the console makes: the chart's own groups' (the csi-driver from
	// the internal issuer); empty, the console makes no group.
	NewGroupTLS v1alpha1.TLSSpec
	// Fleet is the nodes as their EndpointSlices and Leases show them (the front's watcher, spec 002).
	Fleet *fleet.Fleet
	// Nodes runs a statement on a node with the person's token.
	Nodes Caller
	// Kube reads a node's pod, events, log and usage (round 2); nil reads none.
	Kube Kube
	// Web serves the web build; nil serves nothing but the API.
	Web http.Handler
	// Mounts are the services the mounted consoles talk to, under the console's origin (/tresor, /kista).
	Mounts []*Mount
	// Quack is the platform's quack door under the console's origin, for the SQL page's DuckDB (spec 007); nil
	// serves none.
	Quack *Mount
	Log   logr.Logger
	// Now is time.Now unless a test sets it.
	Now func() time.Time
	// Audit records the console's sign-ins, refusals and writes (spec 022). Nil records nothing.
	Audit *audit.Auditor
	// Store is the extension store's volume, read for its sets and manifest (spec 021); nil shows none.
	Store *extstore.Store
	// Applier writes the platform's sources by server-side apply (spec 021); nil writes none.
	Applier client.Writer
	// InternalCAFile is the platform's internal CA (the issuer of the operator's serving certificate): the console
	// serves its certificate to the clients when the front's certificate is that CA's (spec 030); empty serves none.
	InternalCAFile string

	rights rightsCache
	seen   seenTokens
	rndMu  sync.Mutex
	rnd    *rand.Rand
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) random() *rand.Rand {
	s.rndMu.Lock()
	defer s.rndMu.Unlock()
	if s.rnd == nil {
		s.rnd = rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	}
	return rand.New(rand.NewPCG(s.rnd.Uint64(), s.rnd.Uint64()))
}

func (s *Server) view() *fleet.View {
	if s.Fleet == nil {
		return nil
	}
	v, _ := s.Fleet.View()
	return v
}

// platformView is the fleet of this platform's groups only: the watch sees every node of the namespace, and a
// namespace may hold several platforms (--console-platform) - the rights a person has here are this platform's
// nodes' to answer, and the console reaches no other node.
func (s *Server) platformView(ctx context.Context) (*fleet.View, error) {
	v := s.view()
	if v == nil {
		return nil, nil
	}
	mine, err := s.platformGroups(ctx)
	if err != nil {
		return nil, err
	}
	var nodes []fleet.Node
	for _, n := range v.Nodes() {
		if mine[groupOf(n)] {
			nodes = append(nodes, *n)
		}
	}
	return fleet.NewView(nodes), nil
}

// platformGroups are the names of this platform's groups.
func (s *Server) platformGroups(ctx context.Context) (map[string]bool, error) {
	platform, err := s.Platform(ctx)
	if err != nil {
		return nil, err
	}
	var list v1alpha1.HugrNodeGroupList
	if err := s.Reader.List(ctx, &list, client.InNamespace(platform.Namespace)); err != nil {
		return nil, err
	}
	mine := map[string]bool{}
	for _, g := range list.Items {
		if g.Spec.Platform == platform.Name {
			mine[g.Name] = true
		}
	}
	return mine, nil
}

// Handler of the console: the API, then the web build.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+APIPrefix+"config", s.config)
	// spec 030: the internal CA's certificate, for a client of the front - public, as the config is
	mux.HandleFunc("GET "+APIPrefix+"ca.pem", s.caPEM)
	mux.Handle("GET "+APIPrefix+"me", s.person(nil, s.me))
	// spec 030: the clients a door signs people in with, for the Connect page - anyone signed in
	mux.Handle("GET "+APIPrefix+"connect", s.person(nil, s.connect))
	mux.Handle("GET "+APIPrefix+"groups", s.person(func(r Rights) bool { return r.Fleet }, s.groups))
	// spec 006: the groups themselves - the cluster bundle's, as a scale; a group's place in the policy - the node's
	// to judge, offered to the policy bundle
	groupsRight := func(r Rights) bool { return r.Scale }
	mux.Handle("POST "+APIPrefix+"groups", s.person(groupsRight, s.createGroup))
	mux.Handle("PATCH "+APIPrefix+"groups/{group}", s.person(groupsRight, s.patchGroup))
	mux.Handle("DELETE "+APIPrefix+"groups/{group}", s.person(groupsRight, s.deleteGroup))
	policyRight := func(r Rights) bool { return r.Policy }
	mux.Handle("GET "+APIPrefix+"groups/{group}/policy", s.person(policyRight, s.groupPolicy))
	// spec 010: what a node of the group starts with - names only, the fleet's
	mux.Handle("GET "+APIPrefix+"groups/{group}/bootstrap", s.person(func(r Rights) bool { return r.Fleet }, s.groupBootstrap))
	mux.Handle("POST "+APIPrefix+"groups/{group}/policy", s.person(policyRight, s.addGroupToPolicy))
	mux.Handle("DELETE "+APIPrefix+"groups/{group}/policy", s.person(policyRight, s.removeGroupFromPolicy))
	// spec 007 stage 2b: a group's sources - the set, the check of what its roles reach, a repair run by hand
	mux.Handle("GET "+APIPrefix+"groups/{group}/sources", s.person(func(r Rights) bool { return r.Fleet }, s.groupSources))
	mux.Handle("POST "+APIPrefix+"groups/{group}/sources/repair",
		s.person(func(r Rights) bool { return r.Infrastructure }, s.repairGroupSource))
	// spec 007: the policy's pages - each view and function checked against what the person reads, in the handler
	mux.Handle("GET "+APIPrefix+"policy/views/{view}", s.person(nil, s.policyView))
	mux.Handle("GET "+APIPrefix+"policy/sources", s.person(nil, s.policySources))
	// spec 025: a source's cache reset on every node (duckdb-acl spec 214), the cluster bundle's
	mux.Handle("POST "+APIPrefix+"policy/sources/{database}/refresh",
		s.person(func(r Rights) bool { return r.Infrastructure }, s.sourceRefresh))
	// spec 025 part 2: each attached catalog's cache reset scripts (duckdb-acl spec 215's view), read on a node of the
	// group shown by whoever the node lets read the view; written by the policy bundle
	mux.Handle("GET "+APIPrefix+"policy/source-cache-resets", s.person(nil, s.sourceCacheResetsRead))
	mux.Handle("POST "+APIPrefix+"policy/source-cache-reset/preview", s.person(policyRight, s.sourceCacheResetPreview))
	mux.Handle("POST "+APIPrefix+"policy/source-cache-reset", s.person(policyRight, s.sourceCacheResetWrite))
	mux.Handle("GET "+APIPrefix+"policy/functions/{function}", s.person(nil, s.policyCall))
	// spec 007 stage 2c: the grant editor - read a grant, see its statements, write them, check them; the node judges
	// spec 013: a resource group's limits, comment, default mark and roles - with or without a group of nodes
	mux.Handle("GET "+APIPrefix+"policy/resource-group", s.person(policyRight, s.resourceGroupRead))
	mux.Handle("POST "+APIPrefix+"policy/resource-group/preview", s.person(policyRight, s.resourceGroupPreview))
	mux.Handle("POST "+APIPrefix+"policy/resource-group", s.person(policyRight, s.resourceGroupWrite))
	// spec 016: a session's scripts - read, see the statement, write it, try it first (the node runs it as a session would)
	mux.Handle("GET "+APIPrefix+"policy/session-script", s.person(policyRight, s.sessionScriptRead))
	mux.Handle("POST "+APIPrefix+"policy/session-script/preview", s.person(policyRight, s.sessionScriptPreview))
	mux.Handle("POST "+APIPrefix+"policy/session-script", s.person(policyRight, s.sessionScriptWrite))
	mux.Handle("POST "+APIPrefix+"policy/session-script/try", s.person(policyRight, s.sessionScriptTry))
	mux.Handle("GET "+APIPrefix+"policy/grant", s.person(nil, s.grantRead))
	mux.Handle("POST "+APIPrefix+"policy/grant/preview", s.person(nil, s.grantPreview))
	mux.Handle("POST "+APIPrefix+"policy/grant", s.person(nil, s.grantWrite))
	mux.Handle("POST "+APIPrefix+"policy/grant/check", s.person(nil, s.grantCheck))
	// the quack door for the SQL page's DuckDB: a person signed in to the console, whatever their rights - the door
	// judges the session
	for _, path := range quackPaths {
		mux.Handle(path, s.person(nil, s.quackDoor))
	}
	mux.Handle("GET "+APIPrefix+"nodes/{label}", s.person(func(r Rights) bool { return r.Fleet }, s.node))
	mux.Handle("GET "+APIPrefix+"nodes/{label}/sessions",
		s.person(func(r Rights) bool { return r.Sessions }, s.sessions))
	mux.Handle("POST "+APIPrefix+"nodes/{label}/sessions/{id}/end",
		s.person(func(r Rights) bool { return r.EndSession }, s.endSession))
	mux.Handle("POST "+APIPrefix+"nodes/{label}/drain",
		s.person(func(r Rights) bool { return r.Drain }, s.action(stmtDrain)))
	mux.Handle("POST "+APIPrefix+"nodes/{label}/resume",
		s.person(func(r Rights) bool { return r.Resume }, s.action(stmtResume)))
	// round 2
	fleetRight := func(r Rights) bool { return r.Fleet }
	mux.Handle("GET "+APIPrefix+"nodes/{label}/kubernetes", s.person(fleetRight, s.kubernetes))
	mux.Handle("GET "+APIPrefix+"nodes/{label}/memory", s.person(fleetRight, s.memory))
	mux.Handle("GET "+APIPrefix+"nodes/{label}/inventory", s.person(fleetRight, s.inventory))
	mux.Handle("GET "+APIPrefix+"nodes/{label}/logs",
		s.person(func(r Rights) bool { return r.Infrastructure }, s.logs))
	mux.Handle("GET "+APIPrefix+"nodes/{label}/events", s.person(func(r Rights) bool { return r.Events }, s.events))
	mux.Handle("POST "+APIPrefix+"nodes/{label}/sessions/{id}/tracing",
		s.person(func(r Rights) bool { return r.Tracing }, s.tracing))
	mux.Handle("GET "+APIPrefix+"cluster", s.person(fleetRight, s.cluster))
	// spec 021: the platform's extension sources and store - read by the fleet's readers, written by the cluster bundle
	mux.Handle("GET "+APIPrefix+"extensions", s.person(fleetRight, s.extensions))
	mux.Handle("PUT "+APIPrefix+"extensions/sources", s.person(groupsRight, s.writeSources))
	// spec 010 stage 2: the profile changed by a CLUSTER statement, the cluster bundle's; the node judges it again
	mux.Handle("POST "+APIPrefix+"cluster/profile", s.person(func(r Rights) bool { return r.Infrastructure }, s.changeProfile))
	// the console keeps no session on a node (each call is one of its own): signing out forgets the rights it read
	mux.Handle("POST "+APIPrefix+"sign-out", s.bearer(s.signOut))
	mux.HandleFunc(APIPrefix, func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusNotFound, "not_found", "no such route")
	})
	for _, m := range s.Mounts {
		mux.Handle(m.Prefix+"/", m.Handler())
		if m.Discovery != "" {
			mux.Handle("GET "+m.Prefix+m.Discovery, m.DiscoveryHandler())
		}
	}
	if s.Web != nil {
		mux.Handle("/", s.Web)
	}
	return secured(mux)
}

// secured adds the headers every answer carries; the API's are never cached.
func secured(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Strict-Transport-Security", "max-age=31536000") // the console is served over TLS only
		if strings.HasPrefix(r.URL.Path, APIPrefix) {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// problem answers an error as JSON: a fixed code and a message for the person.
func problem(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": message})
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// bearer of the request, or a 401.
func bearer(r *http.Request) (string, bool) {
	value := r.Header.Get("Authorization")
	scheme, token, ok := strings.Cut(value, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		return "", false
	}
	return strings.TrimSpace(token), true
}

type personHandler func(w http.ResponseWriter, r *http.Request, token string, p *person)

func (s *Server) bearer(next func(w http.ResponseWriter, r *http.Request, token string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearer(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			problem(w, http.StatusUnauthorized, "unauthenticated", "sign in")
			return
		}
		next(w, r, token)
	})
}

// person resolves the token's rights (cached by its hash) and lets the request through when `allowed` says so. The
// request starts a trace (spec 022): its records carry it, and so does every statement it runs on a node.
func (s *Server) person(allowed func(Rights) bool, next personHandler) http.Handler {
	return s.bearer(func(w http.ResponseWriter, r *http.Request, token string) {
		if !current(token, s.now()) {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			problem(w, http.StatusUnauthorized, "unauthenticated", "your sign-in has expired; sign in again")
			return
		}
		r = r.WithContext(audit.StartTrace(r.Context()))
		// the answer names its trace (W3C trace context's traceresponse), so what it ran can be found by it
		w.Header().Set("Traceresponse", audit.Traceparent(r.Context()))
		p, err := s.lookup(r.Context(), token)
		switch {
		case errors.Is(err, errRefused):
			s.Audit.Emit(r.Context(), audit.Event{Kind: "console.unauthenticated", Outcome: audit.Refused,
				ReasonCode: "token", Reason: "the nodes refused the token", Via: audit.ViaConsole,
				Attrs: []audit.Attr{audit.String("hugr.route", r.Method+" "+r.URL.Path)}})
			w.Header().Set("WWW-Authenticate", "Bearer")
			problem(w, http.StatusUnauthorized, "unauthenticated", "the nodes refused your sign-in; sign in again")
			return
		case errors.Is(err, errNoNode):
			problem(w, http.StatusServiceUnavailable, "no_node",
				"no node answers, so the console cannot learn what you may see; the cluster's state is in Kubernetes")
			return
		case err != nil:
			s.Log.Info("rights not read", "error", err.Error())
			problem(w, http.StatusBadGateway, "node_error", "the node did not answer as expected")
			return
		}
		if allowed != nil && !allowed(p.rights) {
			s.refused(r, p)
			problem(w, http.StatusForbidden, "forbidden", "your rights do not include this")
			return
		}
		// a handler's own refusal (a right it judges by the request) is recorded too
		watch := &statusWriter{ResponseWriter: w}
		next(watch, r, token, p)
		if watch.status == http.StatusForbidden {
			s.refused(r, p)
		}
	})
}

// refused records a person's request for a route their rights do not include.
func (s *Server) refused(r *http.Request, p *person) {
	s.Audit.Emit(r.Context(), audit.Event{Kind: "console.refused", Outcome: audit.Refused, ReasonCode: "rights",
		Reason: "the person's rights do not include this", Actor: audit.Person, Subject: p.subject,
		Via: audit.ViaConsole, Attrs: []audit.Attr{audit.String("hugr.route", r.Method+" "+r.URL.Path)}})
}

// statusWriter keeps the status a handler answered.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Flush passes a streamed answer on.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) lookup(ctx context.Context, token string) (*person, error) {
	hash := tokenHash(token)
	now := s.now()
	if p, ok := s.rights.get(hash, now); ok {
		return p, nil
	}
	view, err := s.platformView(ctx)
	if err != nil {
		return nil, err
	}
	info, err := askRights(ctx, s.Nodes, view, token, now, s.random())
	if err != nil {
		return nil, err
	}
	until := now.Add(rightsTTL)
	if exp := claimsOf(token).exp.Add(tokenSkew); exp.Before(until) {
		until = exp // never past the token's own time
	}
	p := &person{rights: RightsOf(info), subject: subjectOf(token), until: until, used: now}
	s.rights.put(hash, p, now)
	if s.seen.first(hash, claimsOf(token).exp.Add(tokenSkew), now) {
		s.Audit.Emit(ctx, audit.Event{Kind: "console.signin", Actor: audit.Person, Subject: p.subject,
			Via: audit.ViaConsole, Attrs: []audit.Attr{audit.String("hugr.bundles", strings.Join(p.rights.Bundles, ","))}})
	}
	return p, nil
}

// ConfigAnswer is what the browser needs before the sign-in: nothing in it is a secret.
type ConfigAnswer struct {
	Platform  string                    `json:"platform"`
	Issuer    string                    `json:"issuer"`
	ClientID  string                    `json:"clientID"`
	Scopes    []string                  `json:"scopes"`
	Audiences v1alpha1.ConsoleAudiences `json:"audiences"`
	Mounts    map[string]MountAnswer    `json:"mounts"`
	Links     []v1alpha1.ConsoleLink    `json:"links"`
	// Front is where the clients reach the front (spec 030), when the installer gave it.
	Front *FrontAnswer `json:"front,omitempty"`
}

// FrontAnswer is the front's address as the clients reach it, and whether its certificate is the internal CA's (the
// console then serves that CA at ca.pem).
type FrontAnswer struct {
	Host       string `json:"host"`
	FlightPort int32  `json:"flightPort"`
	QuackPort  int32  `json:"quackPort"`
	TDSPort    int32  `json:"tdsPort,omitempty"` // 0: no such door
	InternalCA bool   `json:"internalCA"`
}

// MountAnswer is where a mounted console is served from (same origin, spec 003).
type MountAnswer struct {
	Base     string `json:"base"`
	Audience string `json:"audience,omitempty"`
	Tenant   string `json:"tenant,omitempty"`
}

func (s *Server) config(w http.ResponseWriter, r *http.Request) {
	platform, err := s.Platform(r.Context())
	if err != nil || platform.Spec.Console == nil {
		problem(w, http.StatusNotFound, "no_console", "this platform has no console configured")
		return
	}
	c := platform.Spec.Console
	out := ConfigAnswer{Platform: platform.Name, Issuer: platform.Spec.IdP.Issuer, ClientID: c.ClientID,
		Scopes: append([]string{}, c.Scopes...), Audiences: c.Audiences, Mounts: map[string]MountAnswer{},
		Links: append([]v1alpha1.ConsoleLink{}, c.Links...)}
	if c.Audiences.Tresor != "" {
		out.Mounts["tresor"] = MountAnswer{Base: "/tresor", Audience: c.Audiences.Tresor}
	}
	if c.Audiences.Kista != "" {
		out.Mounts["kista"] = MountAnswer{Base: "/kista", Audience: c.Audiences.Kista, Tenant: kistaTenant(platform)}
	}
	if f := platform.Spec.Front; f != nil && f.Address != nil {
		flight, quack := f.EffectivePorts()
		out.Front = &FrontAnswer{Host: f.Address.Host, FlightPort: flight, QuackPort: quack,
			TDSPort: f.TDSPort, InternalCA: f.Certificate.InternalCA && s.InternalCAFile != ""}
		if f.Address.FlightPort != 0 {
			out.Front.FlightPort = f.Address.FlightPort
		}
		if f.Address.QuackPort != 0 {
			out.Front.QuackPort = f.Address.QuackPort
		}
		if f.TDSPort != 0 && f.Address.TDSPort != 0 {
			out.Front.TDSPort = f.Address.TDSPort
		}
	}
	answer(w, out)
}

// connect is what the Connect page needs from a node (spec 030): its Flight door's discovery document, the issuers
// and the clients a driver signs a person in with - read from a node of this platform, the first that answers. The
// document is what the door serves to anyone; the person's token is not sent with it.
func (s *Server) connect(w http.ResponseWriter, r *http.Request, _ string, _ *person) {
	reader, ok := s.Nodes.(discoveryReader)
	if !ok {
		problem(w, http.StatusNotFound, "no_discovery", "this console reads no door's discovery")
		return
	}
	view, err := s.platformView(r.Context())
	if err != nil || view == nil || len(view.Nodes()) == 0 {
		problem(w, http.StatusServiceUnavailable, "no_node", "no node of this platform answers now")
		return
	}
	var last error
	for _, n := range view.Nodes() {
		doc, err := reader.Discover(r.Context(), *n)
		if err != nil {
			last = err
			continue
		}
		var parsed map[string]any
		if json.Unmarshal(doc, &parsed) != nil {
			last = errors.New("the door's discovery document is not JSON")
			continue
		}
		answer(w, map[string]any{"discovery": parsed})
		return
	}
	problem(w, http.StatusServiceUnavailable, "no_node", "no node answered with its door's discovery: "+personMessage(last))
}

// caPEM is the internal CA's certificate (spec 030): only its CERTIFICATE blocks, never a key or anything else the
// file holds, and only while the front's certificate is that CA's - otherwise the clients have no use for it.
func (s *Server) caPEM(w http.ResponseWriter, r *http.Request) {
	platform, err := s.Platform(r.Context())
	if err != nil || platform.Spec.Front == nil || !platform.Spec.Front.Certificate.InternalCA || s.InternalCAFile == "" {
		problem(w, http.StatusNotFound, "no_ca", "the front's certificate is not the platform's internal CA's")
		return
	}
	raw, err := os.ReadFile(s.InternalCAFile)
	if err != nil {
		problem(w, http.StatusServiceUnavailable, "no_ca", "the internal CA cannot be read")
		return
	}
	var out []byte
	for rest := raw; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type == "CERTIFICATE" {
			out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: block.Bytes})...)
		}
	}
	if len(out) == 0 {
		problem(w, http.StatusServiceUnavailable, "no_ca", "the internal CA holds no certificate")
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="`+platform.Name+`-ca.pem"`)
	_, _ = w.Write(out)
}

// kistaTenant the repository's prefix names (<kista>/<tenant>/<channel>), empty when it names none.
func kistaTenant(platform *v1alpha1.HugrPlatform) string {
	_, tenant, err := kistaPrefix(platform.Spec.Repository.Prefix)
	if err != nil {
		return ""
	}
	return tenant
}

// MeAnswer is the person's rights.
type MeAnswer struct {
	Rights Rights `json:"rights"`
}

func (s *Server) me(w http.ResponseWriter, _ *http.Request, _ string, p *person) {
	answer(w, MeAnswer{Rights: p.rights})
}

func (s *Server) groups(w http.ResponseWriter, r *http.Request, _ string, _ *person) {
	platform, err := s.Platform(r.Context())
	if err != nil {
		problem(w, http.StatusServiceUnavailable, "no_platform", "the platform is not read yet")
		return
	}
	var list v1alpha1.HugrNodeGroupList
	if err := s.Reader.List(r.Context(), &list, client.InNamespace(platform.Namespace)); err != nil {
		problem(w, http.StatusServiceUnavailable, "kubernetes", "the groups could not be read")
		return
	}
	var kube KubeState
	if s.Kube != nil {
		// best effort, each part: without the metrics API the page shows no usage, without the pods no starting node
		kube.Usage, _ = s.Kube.UsageAll(r.Context())
		var err error
		if kube.Pods, err = s.Kube.GroupPods(r.Context()); err != nil {
			s.Log.Info("the groups' pods not read", "error", err.Error())
		}
		if kube.Deployments, err = s.Kube.GroupDeployments(r.Context()); err != nil {
			s.Log.Info("the groups' Deployments not read", "error", err.Error())
		}
		if kube.Warnings, err = s.Kube.PodWarnings(r.Context()); err != nil {
			s.Log.Info("the pods' warnings not read", "error", err.Error())
		}
	}
	view, err := s.platformView(r.Context())
	if err != nil {
		problem(w, http.StatusServiceUnavailable, "kubernetes", "the groups could not be read")
		return
	}
	out := FleetOf(platform, list.Items, view, s.now(), kube)
	out.NewGroup.Available = s.NewGroupTLS.CSI != nil || s.NewGroupTLS.SecretRef != nil
	answer(w, out)
}

// webhookMessage is the admission's reason without the API server's framing.
func webhookMessage(err error) string {
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		if m := status.Status().Message; m != "" {
			if _, reason, ok := strings.Cut(m, "denied the request: "); ok {
				return reason
			}
			return m
		}
	}
	return "the change was refused"
}

// nodeOf the request's label in the fleet, or a 404.
func (s *Server) nodeOf(w http.ResponseWriter, r *http.Request) (*fleet.Node, bool) {
	v, err := s.platformView(r.Context())
	if err != nil {
		problem(w, http.StatusServiceUnavailable, "kubernetes", "the platform's groups could not be read")
		return nil, false
	}
	label := r.PathValue("label")
	if v != nil && v.Node(label) != nil {
		return v.Node(label), true
	}
	// a pod of the platform's group with no endpoint yet (being made, not starting) has its page too: Kubernetes'
	// parts answer, the node's own say it does not answer
	if s.Kube != nil {
		if pod, err := s.Kube.Pod(r.Context(), label); err == nil && pod.Labels[build.LabelGroup] != "" {
			if mine, err := s.platformGroups(r.Context()); err == nil && mine[pod.Labels[build.LabelGroup]] {
				return &fleet.Node{Label: label, Service: build.NodeName + "-" + pod.Labels[build.LabelGroup]}, true
			}
		}
	}
	problem(w, http.StatusNotFound, "not_found", "no such node")
	return nil, false
}

// NodeAnswerFull is `GET nodes/{label}`: Kubernetes' part always, the node's own when it answers.
type NodeAnswerFull struct {
	Kubernetes NodeAnswer     `json:"kubernetes"`
	Group      string         `json:"group"`
	Load       map[string]any `json:"load"`
	LoadError  string         `json:"loadError,omitempty"`
}

func (s *Server) node(w http.ResponseWriter, r *http.Request, token string, _ *person) {
	n, ok := s.nodeOf(w, r)
	if !ok {
		return
	}
	out := NodeAnswerFull{Kubernetes: nodeAnswer(n, s.now()), Group: groupOf(n)}
	if s.Kube != nil {
		if pod, err := s.Kube.Pod(r.Context(), n.Label); err == nil {
			state := podState(pod, s.now(), nil)
			out.Kubernetes.Pod = &state
		}
	}
	load, err := s.load(r.Context(), *n, token)
	if err != nil {
		out.LoadError = personMessage(err)
	} else {
		out.Load = load
	}
	answer(w, out)
}

// load is a node's load report: without a session where the caller can (spec 012), else by the statement.
func (s *Server) load(ctx context.Context, n fleet.Node, token string) (map[string]any, error) {
	if reader, ok := s.Nodes.(loadReader); ok {
		return reader.Load(ctx, n, token)
	}
	return loadByStatement(ctx, s.Nodes, n, token)
}

func (s *Server) sessions(w http.ResponseWriter, r *http.Request, token string, _ *person) {
	n, ok := s.nodeOf(w, r)
	if !ok {
		return
	}
	result, err := s.Nodes.Query(r.Context(), *n, token, stmtSessions)
	if err != nil {
		nodeProblem(w, err)
		return
	}
	answer(w, map[string]any{"sessions": result.Records()})
}

func (s *Server) endSession(w http.ResponseWriter, r *http.Request, token string, p *person) {
	statement, err := killSession(r.PathValue("id"))
	if err != nil {
		problem(w, http.StatusBadRequest, "bad_request", "not a session id")
		return
	}
	n, ok := s.nodeOf(w, r)
	if !ok {
		return
	}
	result, err := s.Nodes.Query(r.Context(), *n, token, statement)
	if err != nil {
		nodeProblem(w, err)
		return
	}
	// KILL SESSION answers not ok for an id the node does not hold (ended already, or another node's)
	if said, err := AnswerOf(result); err != nil || !said.OK {
		problem(w, http.StatusNotFound, "not_found", "this node holds no such session; it may have ended")
		return
	}
	s.Log.Info("node action", "node", n.Label, "by", p.subject, "action", "KILL")
	answer(w, map[string]any{"ended": true})
}

func (s *Server) action(statement string) personHandler {
	return func(w http.ResponseWriter, r *http.Request, token string, p *person) {
		// a pod being stopped drains itself as it goes: a resume of it would reopen admission until its agent drains
		// it again, a drain changes nothing - refused here, not only hidden on the page
		if s.Kube != nil {
			if pod, err := s.Kube.Pod(r.Context(), r.PathValue("label")); err == nil && pod.DeletionTimestamp != nil {
				problem(w, http.StatusConflict, "stopping", "this node's pod is stopping: it drains itself as it goes")
				return
			}
		}
		s.run(w, r, token, p, statement)
	}
}

func (s *Server) run(w http.ResponseWriter, r *http.Request, token string, p *person, statement string) {
	n, ok := s.nodeOf(w, r)
	if !ok {
		return
	}
	result, err := s.Nodes.Query(r.Context(), *n, token, statement)
	if err != nil {
		nodeProblem(w, err)
		return
	}
	said, err := AnswerOf(result)
	if err != nil {
		problem(w, http.StatusBadGateway, "bad_answer", err.Error())
		return
	}
	s.Log.Info("node action", "node", n.Label, "by", p.subject, "action", strings.Fields(statement)[0], "ok", said.OK)
	// DRAIN NODE: ok, how many sessions remain; RESUME NODE: not ok when the node was not draining - the page says it
	answer(w, said)
}

func (s *Server) signOut(w http.ResponseWriter, _ *http.Request, token string) {
	s.rights.forget(tokenHash(token))
	w.WriteHeader(http.StatusNoContent)
}

// personMessage is what the person reads of a failed node call.
func personMessage(err error) string {
	var refused *NodeError
	if errors.As(err, &refused) {
		return refused.Message
	}
	if errors.Is(err, errNoLoad) {
		return errNoLoad.Error()
	}
	if errors.Is(err, errWriteUnknown) {
		return "the node did not answer in time: the change may have been written - read it again before writing it " +
			"once more"
	}
	if errors.Is(err, errTimedOut) {
		return "the node did not answer in time"
	}
	return "the node does not answer"
}

// nodeProblem answers a failed node call: the node's message, never more.
func nodeProblem(w http.ResponseWriter, err error) {
	var refused *NodeError
	if errors.Is(err, errWriteUnknown) {
		problem(w, http.StatusGatewayTimeout, "node_timeout", "the node did not answer in time: the change may have "+
			"been written - read it again before writing it once more")
		return
	}
	if errors.Is(err, errTimedOut) {
		problem(w, http.StatusGatewayTimeout, "node_timeout", "the node did not answer in time")
		return
	}
	if !errors.As(err, &refused) {
		problem(w, http.StatusServiceUnavailable, "node_unreachable", "the node does not answer")
		return
	}
	status := http.StatusConflict
	switch refused.Code {
	case codes.Unauthenticated:
		status = http.StatusUnauthorized
	case codes.PermissionDenied, codes.InvalidArgument:
		// the node judged the statement and refused it (duckdb-acl answers a refusal as a binder error)
		status = http.StatusForbidden
	case codes.NotFound:
		status = http.StatusNotFound
	case codes.Unavailable, codes.Unknown:
		// draining, at capacity, a policy it cannot read - the node's state, no sign-in to redo; a node before
		// duckdb-acl's spec 227 says these as UNKNOWN "authentication failed"
		status = http.StatusServiceUnavailable
	}
	problem(w, status, "node_refused", refused.Message)
}
