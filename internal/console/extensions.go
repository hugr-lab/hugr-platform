package console

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/build"
	"github.com/hugr-lab/hugr-platform/internal/extstore"
)

// ExtensionsAnswer is the console's Repositories section (spec 021): the sources and their state, the keys, and the
// store's sets with the groups that run each and their manifest.
type ExtensionsAnswer struct {
	Sources []SourceView `json:"sources"`
	// Target is the newest set, Rolled the one every group runs when no rollout is under way
	Target  string            `json:"target"`
	Rolled  string            `json:"rolled"`
	Missing []string          `json:"missing"`
	Reason  string            `json:"reason"`
	Signing string            `json:"signing"`
	Keys    []KeyView         `json:"keys"`
	Sets    []SetView         `json:"sets"`
	Role    string            `json:"role"` // the operator's role in tresor: what "Grant to the orchestrator" grants
	Known   map[string]string `json:"known"`
}

// SourceView is a source: its URL, key mode, auth (a tresor secret's name only) and state.
type SourceView struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Keys      string `json:"keys"`
	Auth      string `json:"auth"`
	AuthState string `json:"authState"`
	LastFetch *struct {
		At      time.Time `json:"at"`
		Outcome string    `json:"outcome"`
		Reason  string    `json:"reason"`
	} `json:"lastFetch"`
}

// KeyView is a signing key.
type KeyView struct {
	Fingerprint string    `json:"fingerprint"`
	Secret      string    `json:"secret"`
	FirstSeen   time.Time `json:"firstSeen"`
	Retirable   bool      `json:"retirable"`
}

// SetView is a set of the store: which groups run it, and its entries' provenance.
type SetView struct {
	ID      string           `json:"id"`
	DuckDB  string           `json:"duckdb"`
	Created time.Time        `json:"created"`
	From    string           `json:"from"`
	Reason  string           `json:"reason"`
	Groups  []string         `json:"groups"`
	Entries []extstore.Entry `json:"entries"`
}

func (s *Server) extensions(w http.ResponseWriter, r *http.Request, _ string, _ *person) {
	platform, err := s.Platform(r.Context())
	if err != nil {
		problem(w, http.StatusServiceUnavailable, "no_platform", "the platform is not read yet")
		return
	}
	answer := ExtensionsAnswer{Sources: []SourceView{}, Keys: []KeyView{}, Sets: []SetView{}, Missing: []string{},
		Rolled: platform.Status.ExtensionSet, Role: platform.Spec.Operator.EffectiveTresorRole(),
		Known: map[string]string{"core": extstore.CoreURL, "community": extstore.CommunityURL}}
	states := map[string]v1alpha1.ExtensionSourceStatus{}
	if st := platform.Status.Extensions; st != nil {
		answer.Target, answer.Reason, answer.Signing = st.Target, st.Reason, st.Signing
		answer.Missing = append(answer.Missing, st.Missing...)
		for _, k := range st.Keys {
			answer.Keys = append(answer.Keys, KeyView{Fingerprint: k.Fingerprint, Secret: k.Secret,
				FirstSeen: k.FirstSeen.Time, Retirable: k.Retirable})
		}
		for _, src := range st.Sources {
			states[src.Name] = src
		}
	}
	resolved := extstore.SourcesOf(platform.Spec.Extensions.Sources)
	for _, spec := range platform.Spec.Extensions.Sources {
		src := resolved[spec.Name]
		v := SourceView{Name: spec.Name, URL: src.URL, Keys: src.Keys, Auth: spec.Auth, AuthState: states[spec.Name].AuthState}
		if f := states[spec.Name].LastFetch; f != nil {
			v.LastFetch = &struct {
				At      time.Time `json:"at"`
				Outcome string    `json:"outcome"`
				Reason  string    `json:"reason"`
			}{f.At.Time, f.Outcome, f.Reason}
		}
		answer.Sources = append(answer.Sources, v)
	}
	if s.Store != nil {
		runs := s.setsRun(r.Context(), platform.Namespace)
		sets, _ := s.Store.Sets()
		for i := len(sets) - 1; i >= 0; i-- { // newest first
			m := sets[i]
			entries, _ := s.Store.Entries(m.ID)
			if entries == nil {
				entries = []extstore.Entry{}
			}
			groups := runs[m.ID]
			if groups == nil {
				groups = []string{}
			}
			answer.Sets = append(answer.Sets, SetView{ID: m.ID, DuckDB: m.DuckDB, Created: m.Created, From: m.From,
				Reason: m.Reason, Groups: groups, Entries: entries})
		}
	}
	writeJSON(w, answer)
}

func writeJSON(w http.ResponseWriter, v any) { answer(w, v) }

// setsRun are the groups whose Deployment mounts each set
func (s *Server) setsRun(ctx context.Context, namespace string) map[string][]string {
	var list appsv1.DeploymentList
	out := map[string][]string{}
	if s.Reader.List(ctx, &list, client.InNamespace(namespace), client.HasLabels{build.LabelGroup}) != nil {
		return out
	}
	for _, d := range list.Items {
		if set := d.Spec.Template.Annotations[build.AnnotationExtensionSet]; set != "" {
			out[set] = append(out[set], d.Labels[build.LabelGroup])
		}
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

// SourceWrite is a source as the console writes it: names and a URL, the credential a tresor secret's name - there is
// no field for a credential.
type SourceWrite struct {
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
	Keys string `json:"keys,omitempty"`
	Auth string `json:"auth,omitempty"`
}

var (
	sourceName = regexp.MustCompile(`^[a-z0-9_]{1,63}$`)
	secretName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,200}$`)
)

// SourcesFieldOwner is the console's name when it writes the platform's sources (server-side apply).
const SourcesFieldOwner = "hugr-console-extension-sources"

// writeSources replaces the platform's sources: what the orchestrator may fetch from and sign for the whole fleet,
// the cluster bundle's to change (spec 021). Each source is checked here and again by the resource's schema.
func (s *Server) writeSources(w http.ResponseWriter, r *http.Request, token string, p *person) {
	var in struct {
		Sources []SourceWrite `json:"sources"`
	}
	if err := decodeStrict(r, &in); err != nil {
		problem(w, http.StatusBadRequest, "bad_request", "send {\"sources\": [{\"name\", \"url\", \"keys\", \"auth\"}]}")
		return
	}
	seen := map[string]bool{}
	var specs []map[string]any
	var written []v1alpha1.ExtensionSourceSpec
	for _, src := range in.Sources {
		switch {
		case !sourceName.MatchString(src.Name) || seen[src.Name]:
			problem(w, http.StatusBadRequest, "bad_request", "a source's name is lower-case letters, digits and '_', its own")
			return
		case src.URL == "" && src.Name != "core" && src.Name != "community":
			problem(w, http.StatusBadRequest, "bad_request", "a source other than core and community names its url")
			return
		case src.URL != "" && !plainHTTPS(src.URL):
			problem(w, http.StatusBadRequest, "bad_request",
				"a source's url is https, with no credential, query or fragment in it: a credential is a tresor secret")
			return
		case src.Keys != "" && src.Keys != "discovery" && src.Keys != "core" && src.Keys != "community":
			problem(w, http.StatusBadRequest, "bad_request", "a source's keys are discovery, core or community")
			return
		case src.Auth != "" && !secretName.MatchString(src.Auth):
			problem(w, http.StatusBadRequest, "bad_request", "a source's auth is the name of a tresor secret")
			return
		}
		seen[src.Name] = true
		spec := map[string]any{"name": src.Name}
		for k, v := range map[string]string{"url": src.URL, "keys": src.Keys, "auth": src.Auth} {
			if v != "" {
				spec[k] = v
			}
		}
		specs = append(specs, spec)
		written = append(written, v1alpha1.ExtensionSourceSpec{Name: src.Name, URL: src.URL, Keys: src.Keys, Auth: src.Auth})
	}
	if !s.rightsNow(w, r, token) {
		return
	}
	platform, err := s.Platform(r.Context())
	if err != nil {
		problem(w, http.StatusServiceUnavailable, "no_platform", "the platform is not read yet")
		return
	}
	before := platform.Spec.Extensions.Sources
	content := map[string]any{"apiVersion": v1alpha1.GroupVersion.String(), "kind": "HugrPlatform",
		"metadata": map[string]any{"name": platform.Name, "namespace": platform.Namespace},
		"spec":     map[string]any{"extensions": map[string]any{"sources": specs}}}
	applied := client.ApplyConfigurationFromUnstructured(&unstructured.Unstructured{Object: content})
	if s.Applier == nil {
		problem(w, http.StatusServiceUnavailable, "kubernetes", "this console writes no platform")
		return
	}
	if err := s.Applier.Apply(r.Context(), applied, client.FieldOwner(SourcesFieldOwner), client.ForceOwnership); err != nil {
		s.writeProblem(w, err, platform.Name, "the sources could not be written")
		return
	}
	s.Audit.Emit(r.Context(), audit.Event{Kind: "extension.source", Actor: audit.Person, Subject: p.subject,
		Via: audit.ViaConsole, Resource: "HugrPlatform/" + platform.Name,
		Change: audit.Diff(map[string]any{"sources": before}, map[string]any{"sources": written})})
	w.WriteHeader(http.StatusNoContent)
}

// plainHTTPS: an https URL with a host and no userinfo, query or fragment
func plainHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" &&
		!u.ForceQuery
}
