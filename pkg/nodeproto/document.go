// Package nodeproto is the protocol between a node and the orchestrator (spec 001, hugr-node spec 010): the bootstrap
// document a node fetches at its entry, the heartbeat it sends, and the small summary of a heartbeat the fleet reads.
// It has no Kubernetes dependency, so a bare-metal service can import it when one is needed.
package nodeproto

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// DocumentVersion is the document a node of an orchestrated cluster reads.
const DocumentVersion = 2

// Document is the bootstrap document, version 2. It holds pointers and names only, never a credential.
type Document struct {
	Version    int        `json:"version"`
	NodeGroup  string     `json:"node_group"`
	NodeLabel  string     `json:"node_label"`
	Tresor     Tresor     `json:"tresor"`
	Extensions Extensions `json:"extensions"`
	Catalog    Catalog    `json:"catalog"`
	Heartbeat  Heartbeat  `json:"heartbeat"`
	// FirstPolicy is written by the node that attaches a catalog nobody administers yet (hugr-node spec 015).
	FirstPolicy *FirstPolicy `json:"first_policy,omitempty"`
}

// FirstPolicy is the platform's first policy: names only, never SQL nor a secret.
type FirstPolicy struct {
	Issuer         FirstPolicyIssuer   `json:"issuer"`
	Clients        []FirstPolicyClient `json:"clients"`
	Administrators string              `json:"administrators"`
	ResourceGroups []FirstPolicyGroup  `json:"resource_groups"`
	// ClusterIssuer and Services: the services next to the platform (hugr-node spec 065); a node before it ignores both.
	ClusterIssuer *ClusterIssuer       `json:"cluster_issuer,omitempty"`
	Services      []FirstPolicyService `json:"services,omitempty"`
}

// ClusterIssuer is the issuer of the cluster's ServiceAccount tokens.
type ClusterIssuer struct {
	Name      string   `json:"name"`
	URL       string   `json:"url"`
	Private   bool     `json:"private,omitempty"`
	Audiences []string `json:"audiences"`
}

// FirstPolicyService is a service known by its ServiceAccount.
type FirstPolicyService struct {
	Name           string   `json:"name"`
	Namespace      string   `json:"namespace"`
	ServiceAccount string   `json:"service_account"`
	ActFor         []string `json:"act_for"`
	Group          string   `json:"group,omitempty"`
}

// FirstPolicyIssuer is the IdP the people's tokens come from.
type FirstPolicyIssuer struct {
	Name       string   `json:"name"`
	URL        string   `json:"url"`
	Audiences  []string `json:"audiences"`
	RolesClaim string   `json:"roles_claim"`
}

// FirstPolicyClient is an application whose tokens count.
type FirstPolicyClient struct {
	Name     string `json:"name"`
	ClientID string `json:"client_id"`
	// Flows people sign in with by this client (hugr-node spec 063): authcode, device, password; none: token-only.
	Flows []string `json:"flows,omitempty"`
}

// FirstPolicyGroup is a resource group of the deployment.
type FirstPolicyGroup struct {
	Name    string `json:"name"`
	Default bool   `json:"default,omitempty"`
}

// Tresor is where a node logs in, and as whom.
type Tresor struct {
	Host     string   `json:"host"`
	Identity Identity `json:"identity"`
	// SessionAudience is the audience of a session's token, handed to tresor as it is (hugr-node spec 066)
	SessionAudience string `json:"session_audience,omitempty"`
}

// Identity is the node's workload identity in the organisation's IdP.
type Identity struct {
	Issuer   string `json:"issuer"`
	ClientID string `json:"client_id"`
	Scope    string `json:"scope,omitempty"`
}

// ExtensionsRepository is the one repository a node trusts (spec 021, hugr-node spec 056): the platform's, created
// from its mounted discovery folder.
const ExtensionsRepository = "platform"

// Extensions is where a node's extensions come from: the platform's repository, and the sources an install may name
// (names only; the orchestrator fetches).
type Extensions struct {
	Repository string   `json:"repository"`
	Sources    []string `json:"sources"`
}

// CatalogExtension is an extension the policy catalog needs: its name, its source and its version ("" none).
type CatalogExtension struct {
	Name       string `json:"name"`
	Repository string `json:"repository"`
	Version    string `json:"version,omitempty"`
}

// Catalog names the policy catalog's reserved secret.
type Catalog struct {
	Secret string `json:"secret"`
	Schema string `json:"schema"`
	// Extensions the catalog needs, each from a source of Extensions.Sources (empty: the node resolves the scanner)
	Extensions []CatalogExtension `json:"extensions,omitempty"`
	// Migrate tells the upgrade's canary to migrate the catalog at its step 5 (spec 008, hugr-node spec 017)
	Migrate bool `json:"migrate,omitempty"`
	// Initialize tells the one pod the orchestrator names to create an empty catalog and write the first policy
	// (spec 026, hugr-node spec 059); never with Migrate
	Initialize bool `json:"initialize,omitempty"`
}

// Heartbeat is how often the node reports.
type Heartbeat struct {
	IntervalSeconds int `json:"interval_seconds"`
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// accountName is a ServiceAccount's name: dots too
var accountName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)

// AdminRole is the first policy's role of the platform's administrators, and MaxServices what one may name (hugr-node
// specs 015, 065).
const (
	AdminRole   = "platform_admin"
	MaxServices = 16
)

// plainName is what the node takes as a name in the first policy: it goes into a management statement as is
var plainName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,63}$`)

// ValidPlainName says whether a name is one the first policy carries as is - a group's resource group among them:
// every node's bootstrap document lists every group's, so one name it refuses stops every node from starting.
func ValidPlainName(name string) bool { return plainName.MatchString(name) }

// ValidLabel says whether a name is a DNS label of at most max characters (RFC 1123): what a node's label must be
// (duckdb-acl spec 134), and what a group's name must be so that its pods' names are labels too.
func ValidLabel(name string, max int) bool {
	return len(name) <= max && dnsLabel.MatchString(name)
}

// Validate checks what the node checks (hugr-node spec 010), so that the orchestrator never serves a document the
// node would refuse.
func (d Document) Validate() error {
	var problems []string
	if d.Version != DocumentVersion {
		problems = append(problems, fmt.Sprintf("version %d is not %d", d.Version, DocumentVersion))
	}
	if d.NodeGroup == "" {
		problems = append(problems, "no node_group")
	}
	if d.Catalog.Initialize && d.Catalog.Migrate {
		problems = append(problems, "the catalog is to be initialized or migrated, never both") // hugr-node spec 059
	}
	if !ValidLabel(d.NodeLabel, 63) {
		problems = append(problems, "node_label is not a DNS label")
	}
	if d.Tresor.Host == "" || d.Tresor.Identity.Issuer == "" || d.Tresor.Identity.ClientID == "" {
		problems = append(problems, "tresor needs a host, an issuer and a client_id")
	}
	if d.Extensions.Repository != ExtensionsRepository {
		problems = append(problems, "extensions.repository is not "+ExtensionsRepository)
	}
	sources := map[string]bool{}
	for _, s := range d.Extensions.Sources {
		if !plainName.MatchString(s) || sources[s] {
			problems = append(problems, fmt.Sprintf("the source %q is not a plain name of its own", s))
		}
		sources[s] = true
	}
	for _, e := range d.Catalog.Extensions {
		if !plainName.MatchString(e.Name) || !sources[e.Repository] {
			problems = append(problems, fmt.Sprintf("the catalog's extension %q is not from one of the sources", e.Name))
		}
	}
	if d.Catalog.Secret == "" {
		problems = append(problems, "no catalog secret")
	}
	if d.Heartbeat.IntervalSeconds < 1 || d.Heartbeat.IntervalSeconds > 3600 {
		problems = append(problems, "heartbeat interval_seconds is 1..3600")
	}
	if d.FirstPolicy != nil {
		problems = append(problems, d.FirstPolicy.problems(d.NodeGroup)...)
	}
	if len(problems) > 0 {
		return errors.New("the bootstrap document: " + strings.Join(problems, "; "))
	}
	return nil
}

// problems are what the node refuses in a first policy (hugr-node spec 015), for a node of nodeGroup
func (p *FirstPolicy) problems(nodeGroup string) []string {
	var problems []string
	add := func(problem string) {
		problems = append(problems, "first_policy: "+problem)
	}
	if !plainName.MatchString(p.Issuer.Name) {
		add("the issuer's name is not a plain name ([A-Za-z0-9_-], at most 63)")
	}
	if !strings.HasPrefix(p.Issuer.URL, "https://") || strings.Contains(p.Issuer.URL, "@") {
		add("the issuer's url is not an https URL without userinfo")
	}
	if p.Issuer.RolesClaim == "" {
		add("no roles_claim")
	}
	if len(p.Issuer.Audiences) == 0 || slices.Contains(p.Issuer.Audiences, "") {
		add("the audiences are not one or more non-empty strings")
	}
	names, ids := map[string]bool{}, map[string]bool{}
	for _, c := range p.Clients {
		if !plainName.MatchString(c.Name) || c.ClientID == "" || names[c.Name] || ids[c.ClientID] {
			add(fmt.Sprintf("the client %q is not a plain name with a client_id, both its own", c.Name))
		}
		names[c.Name], ids[c.ClientID] = true, true
		seen := map[string]bool{}
		for _, f := range c.Flows {
			if (f != "authcode" && f != "device" && f != "password") || seen[f] {
				add(fmt.Sprintf("the client %q has a flow %q that is not one of authcode, device, password, each once", c.Name, f))
			}
			seen[f] = true
		}
	}
	if len(p.Clients) == 0 {
		add("no client")
	}
	if p.Administrators == "" {
		add("no administrators")
	}
	groups, defaults := map[string]bool{}, 0
	for _, g := range p.ResourceGroups {
		if !plainName.MatchString(g.Name) || groups[g.Name] {
			add(fmt.Sprintf("the resource group %q is not a plain name of its own", g.Name))
		}
		groups[g.Name] = true
		if g.Default {
			defaults++
		}
	}
	if defaults > 1 {
		add("more than one default resource group")
	}
	if !groups[nodeGroup] {
		add("no resource group for the node's own group")
	}
	for _, problem := range p.serviceProblems(names, groups) {
		add(problem)
	}
	return problems
}

// serviceProblems are what the node refuses in the cluster's issuer and the services (hugr-node spec 065), beside the
// clients and the resource groups the first policy names
func (p *FirstPolicy) serviceProblems(names, groups map[string]bool) []string {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}
	if issuer := p.ClusterIssuer; issuer != nil {
		if !plainName.MatchString(issuer.Name) {
			add("the cluster issuer's name is not a plain name")
		}
		if !strings.HasPrefix(issuer.URL, "https://") || strings.Contains(issuer.URL, "@") {
			add("the cluster issuer's url is not an https URL without userinfo")
		}
		if strings.EqualFold(issuer.Name, p.Issuer.Name) || issuer.URL == p.Issuer.URL {
			add("the cluster issuer has the issuer's name or url")
		}
		if len(issuer.Audiences) == 0 || slices.Contains(issuer.Audiences, "") {
			add("the cluster issuer's audiences are not one or more non-empty strings")
		}
	} else if len(p.Services) > 0 {
		add("services without the cluster issuer")
	}
	if len(p.Services) > MaxServices {
		add("more than %d services", MaxServices)
	}
	accounts, targets := map[string]bool{}, map[string]bool{}
	for _, s := range p.Services {
		if !plainName.MatchString(s.Name) || s.Name == AdminRole || names[s.Name] {
			add("the service %q is not a plain name of its own, apart from the clients' and %s", s.Name, AdminRole)
		}
		names[s.Name] = true
		if len(s.Namespace) > 63 || !dnsLabel.MatchString(s.Namespace) || len(s.ServiceAccount) > 253 ||
			!accountName.MatchString(s.ServiceAccount) {
			add("the service %q has a namespace or a ServiceAccount that is not a Kubernetes name", s.Name)
		}
		account := s.Namespace + ":" + s.ServiceAccount
		if accounts[account] {
			add("the service %q has another service's ServiceAccount", s.Name)
		}
		accounts[account] = true
		if len(s.ActFor) == 0 {
			add("the service %q acts for no role", s.Name)
		}
		seen := map[string]bool{}
		for _, role := range s.ActFor {
			if !plainName.MatchString(role) || role == AdminRole || seen[role] {
				add("the service %q acts for %q, which is not a plain name, each once, other than %s", s.Name, role, AdminRole)
			}
			seen[role], targets[role] = true, true
		}
		if s.Group != "" && !groups[s.Group] {
			add("the service %q's group %q is no group's resource group", s.Name, s.Group)
		}
	}
	for _, s := range p.Services {
		if targets[s.Name] {
			add("a service acts for %q, a service's own role", s.Name)
		}
	}
	return problems
}
