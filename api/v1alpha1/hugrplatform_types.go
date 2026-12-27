package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// HugrPlatformSpec is the installation's: the pointers every node needs, the sizes and the plan's bounds. No field
// holds a credential (spec 001).
// +kubebuilder:validation:XValidation:rule="!has(self.firstPolicy) || !has(self.firstPolicy.services) || size(self.firstPolicy.services) == 0 || has(self.clusterIssuer)",message="firstPolicy.services needs clusterIssuer: it signs the services' ServiceAccount tokens"
// +kubebuilder:validation:XValidation:rule="!has(self.firstPolicy) || has(self.console)",message="firstPolicy needs console: the console's client is how the administrator gets in"
type HugrPlatformSpec struct {
	// Node is what every node runs.
	Node NodeSpec `json:"node"`
	// Upgrade is the administrator's say over a rollout of a new node image (spec 008).
	// +optional
	Upgrade UpgradeSpec `json:"upgrade,omitempty"`
	// IdP is the organisation's IdP: users, nodes, the operator, tresor and kista trust it.
	IdP IdPSpec `json:"idp"`
	// ClusterIssuer is the cluster's ServiceAccount issuer (spec 031): the first policy trusts it beside the IdP, for
	// the services it names.
	// +optional
	ClusterIssuer *ClusterIssuerSpec `json:"clusterIssuer,omitempty"`
	// Tresor is the secrets service, a product of its own, reached directly.
	Tresor TresorSpec `json:"tresor"`
	// Operator is the operator's own identity as a client of the nodes (reads only: the observe bundle).
	// +optional
	Operator OperatorSpec `json:"operator,omitempty"`
	// Repository is the installation's kista, which the console mounts (spec 003). The nodes trust no repository but
	// the platform's own (spec 021).
	// +optional
	Repository RepositorySpec `json:"repository,omitempty"`
	// Extensions is the platform's extension store (spec 021): its volume, the sources the orchestrator fetches
	// from, the tresor secrets that sign, the platforms it fills.
	Extensions ExtensionsSpec `json:"extensions"`
	// Catalog names the policy catalog's reserved secret; its type is the catalog's.
	// +optional
	Catalog CatalogSpec `json:"catalog,omitempty"`
	// CABundle is the nodes' HUGR_CA_FILE. It replaces their system roots (hugr-node spec 006): it holds them, plus
	// the CA of the operator's certificate.
	// +optional
	CABundle *CABundleSpec `json:"caBundle,omitempty"`
	// Heartbeat is how often a node reports.
	// +optional
	Heartbeat HeartbeatSpec `json:"heartbeat,omitempty"`
	// Front is the clients' one address for the nodes' doors (spec 002); without it the operator builds no front.
	// +optional
	Front *FrontSpec `json:"front,omitempty"`
	// Console is the web console's sign-in (spec 003); without it the operator serves no console.
	// +optional
	Console *ConsoleSpec `json:"console,omitempty"`
	// FirstPolicy is what the first node writes into a policy catalog nobody administers yet (spec 005, hugr-node
	// spec 015): the IdP, the applications whose tokens count, the administrators, the default group. Names only,
	// never SQL nor a secret; a catalog that has its policy is never written again, whatever this says later.
	// +optional
	FirstPolicy *FirstPolicySpec `json:"firstPolicy,omitempty"`
	// Telemetry is where the orchestrator (spec 022) and the front (spec 035) send their records and metrics over
	// OTLP, the front its spans too. Empty: nothing leaves either process.
	// +optional
	Telemetry *TelemetrySpec `json:"telemetry,omitempty"`
	// Sizes says what a group's size means in this cluster.
	// +kubebuilder:validation:MinProperties=1
	Sizes map[string]SizeSpec `json:"sizes"`
	// Plan is what the operator will run: the sizes allowed and the nodes in all.
	Plan PlanSpec `json:"plan"`
}

// ClusterIssuerSpec is the issuer of the cluster's ServiceAccount tokens.
type ClusterIssuerSpec struct {
	// URL is the tokens' iss (kubectl get --raw /.well-known/openid-configuration).
	// +kubebuilder:validation:Pattern=`^https://[^@]+$`
	URL string `json:"url"`
	// Private: only the API server publishes its keys, to ServiceAccounts (kind, a self-managed cluster). The nodes then
	// mount a ServiceAccount token for the API server and the cluster's CA, and read the keys with them. False: a
	// public issuer (AKS, EKS, GKE).
	// +optional
	Private bool `json:"private,omitempty"`
}

// NodeSpec is what every node runs.
type NodeSpec struct {
	// Image is the hugr-node image.
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`
	// ImagePullPolicy of the nodes' container.
	// +optional
	ImagePullPolicy corev1.PullPolicy `json:"imagePullPolicy,omitempty"`
	// DuckDBVersion is the DuckDB release the image runs (the release names it): an upgrade checks the repository's
	// channel serves the catalog's extension for it before any node moves, and every new node must report it (spec
	// 008). Empty: neither is checked.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._+-]{1,64}$`
	// +optional
	DuckDBVersion string `json:"duckdbVersion,omitempty"`
	// CatalogSchema is the policy catalog's schema version the image's build reads and writes, and
	// CatalogMinReader the oldest build that reads what it writes (duckdb-acl spec 094; the release names both). An
	// upgrade to a newer schema has its canary migrate the catalog; 0: the catalog is not judged.
	// +kubebuilder:validation:Minimum=0
	// +optional
	CatalogSchema int64 `json:"catalogSchema,omitempty"`
	// +kubebuilder:validation:Minimum=0
	// +optional
	CatalogMinReader int64 `json:"catalogMinReader,omitempty"`
	// Extension is hugr_node's source and version, which the store holds before any node starts (spec 021).
	Extension ExtensionRef `json:"extension"`
}

// ExtensionsSpec is the platform's extension store (spec 021).
type ExtensionsSpec struct {
	// Storage is the store's volume: ReadWriteMany, the operator's read-write, the nodes' read-only.
	Storage ExtensionStorageSpec `json:"storage"`
	// Sources are the repositories the orchestrator fetches from, in order. core and community are known by name.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=32
	// +optional
	Sources []ExtensionSourceSpec `json:"sources,omitempty"`
	// Signing are the tresor secrets (type hugr_extension_signing) whose keys sign the store; one in steady state.
	// Default [hugr-extension-signing].
	// +kubebuilder:validation:MaxItems=8
	// +optional
	Signing []string `json:"signing,omitempty"`
	// Platforms the store fills its boot and catalog entries for. Default linux_amd64 and linux_arm64.
	// +optional
	Platforms []string `json:"platforms,omitempty"`
	// HTTPFS is httpfs's source and version. Default the source core, no version.
	// +optional
	HTTPFS ExtensionRef `json:"httpfs,omitempty"`
}

// ExtensionStorageSpec is the store's volume: a ReadWriteMany claim of the namespace, which the operator mounts
// read-write and every node pod read-only. The chart makes it (its size and class are the chart's values), since the
// operator's own pod mounts it.
type ExtensionStorageSpec struct {
	// Claim is the PersistentVolumeClaim's name.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`
	Claim string `json:"claim"`
}

// ExtensionSourceSpec is a repository the orchestrator fetches from.
// +kubebuilder:validation:XValidation:rule="has(self.url) || self.name in ['core', 'community']",message="a source other than core and community names its url"
type ExtensionSourceSpec struct {
	// Name of the source, as an install's FROM names it.
	// +kubebuilder:validation:Pattern=`^[a-z0-9_]{1,63}$`
	Name string `json:"name"`
	// URL is the repository's https prefix. core and community default to duckdb's.
	// +kubebuilder:validation:Pattern=`^https://[^@?#\s]+$`
	// +optional
	URL string `json:"url,omitempty"`
	// Keys: discovery (the source's own .well-known/duckdb-extension-repo.json, the default), or core or community
	// (duckdb's keys of that name: a mirror of duckdb's repositories). core and community default to their own.
	// +kubebuilder:validation:Enum=discovery;core;community
	// +optional
	Keys string `json:"keys,omitempty"`
	// Auth is a tresor secret of type http (bearer_token, extra_http_headers) granted use to the operator's role. Its
	// name only: the credential stays in tresor.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_.-]{1,200}$`
	// +optional
	Auth string `json:"auth,omitempty"`
}

// ExtensionRef is an extension's source and version ("" the source's build for the duckdb version).
type ExtensionRef struct {
	// +kubebuilder:validation:Pattern=`^[a-z0-9_]{1,63}$`
	// +optional
	Source string `json:"source,omitempty"`
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._+-]{1,64}$`
	// +optional
	Version string `json:"version,omitempty"`
}

// CatalogExtension is an extension the policy catalog needs, filled into the store before any node starts.
type CatalogExtension struct {
	// +kubebuilder:validation:Pattern=`^[a-z0-9_]{1,63}$`
	Name string `json:"name"`
	// +kubebuilder:validation:Pattern=`^[a-z0-9_]{1,63}$`
	Source string `json:"source"`
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._+-]{1,64}$`
	// +optional
	Version string `json:"version,omitempty"`
}

// UpgradeSpec is the administrator's say over a rollout (spec 008).
type UpgradeSpec struct {
	// Paused holds the rollout where it is; set back to false, a blocked rollout tries its step again.
	// +optional
	Paused bool `json:"paused,omitempty"`
	// AllowCatalogDowntime lets the canary take a strict catalog step: one past the old nodes' window, after which
	// they stop serving at their next check until they move too.
	// +optional
	AllowCatalogDowntime bool `json:"allowCatalogDowntime,omitempty"`
}

// IdPSpec is the organisation's IdP.
type IdPSpec struct {
	// Issuer is the IdP's issuer URL, the one the nodes' tokens for tresor come from.
	// +kubebuilder:validation:Pattern=`^https://`
	Issuer string `json:"issuer"`
	// FederationAudience is the audience of the ServiceAccount token a node presents as its client assertion
	// (FLOW federated). Entra's is api://AzureADTokenExchange, the default.
	// +optional
	FederationAudience string `json:"federationAudience,omitempty"`
}

// TresorSpec points at the secrets service.
type TresorSpec struct {
	// Host is tresor's host:port.
	// +kubebuilder:validation:MinLength=1
	Host string `json:"host"`
	// Scope is the OAuth scope a node asks the IdP for, if the IdP needs one.
	// +optional
	Scope string `json:"scope,omitempty"`
	// SessionAudience is the audience of the tokens people sign in to the nodes with (spec 033). Set, a node hands a
	// session's token to tresor as it is, and tresor-server exchanges it (its issuers[].sessions) - Entra's way; empty,
	// the node exchanges it at the IdP first, Keycloak's.
	// +optional
	SessionAudience string `json:"sessionAudience,omitempty"`
}

// OperatorSpec is the operator's identity as a client of the nodes.
type OperatorSpec struct {
	// Identity is the operator's workload identity, federated from its ServiceAccount.
	// +optional
	Identity WorkloadIdentity `json:"identity,omitempty"`
	// TresorRole is the role tresor gives the operator's ServiceAccount through the cluster issuer's role_rules
	// (spec 022): a secret the orchestrator reads grants it use. Default hugr-orchestrator.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_.-]{1,128}$`
	// +optional
	TresorRole string `json:"tresorRole,omitempty"`
}

// DefaultTresorRole is the operator's role in tresor when spec.operator.tresorRole is empty.
const DefaultTresorRole = "hugr-orchestrator"

// EffectiveTresorRole is the operator's role in tresor.
func (o OperatorSpec) EffectiveTresorRole() string {
	if o.TresorRole == "" {
		return DefaultTresorRole
	}
	return o.TresorRole
}

// TelemetrySpec is the OTLP destination of the orchestrator (spec 022) and the front (spec 035).
type TelemetrySpec struct {
	// Endpoint is the OTLP endpoint, https: for http/protobuf the base the signals' paths (/v1/logs, /v1/metrics,
	// /v1/traces) are added to, for grpc the host and port.
	// +kubebuilder:validation:Pattern=`^https://[^@?#\s]+$`
	Endpoint string `json:"endpoint"`
	// Protocol is http/protobuf (the default) or grpc.
	// +kubebuilder:validation:Enum=http/protobuf;grpc
	// +optional
	Protocol string `json:"protocol,omitempty"`
	// Auth is a tresor secret of type http (bearer_token, or extra_http_headers for a key in a header) that the
	// operator reads with its tresor role and the front with its own, hugr-front: grant use to both. Its name only: the credential stays in tresor.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_.-]{1,200}$`
	// +optional
	Auth string `json:"auth,omitempty"`
	// ResourceAttributes are added to every record's and metric's resource.
	// +kubebuilder:validation:MaxProperties=32
	// +optional
	ResourceAttributes map[string]string `json:"resourceAttributes,omitempty"`
}

// WorkloadIdentity is an identity in the organisation's IdP that a ServiceAccount is federated into.
type WorkloadIdentity struct {
	// ClientID is the identity's client id in the IdP.
	// +optional
	ClientID string `json:"clientID,omitempty"`
}

// RepositorySpec points at the extension repository.
type RepositorySpec struct {
	// Name is the repository's name on the nodes (CREATE EXTENSION REPOSITORY). Default hugr.
	// +optional
	Name string `json:"name,omitempty"`
	// Prefix is the repository's https prefix; its signing keys are read from it.
	// +kubebuilder:validation:Pattern=`^https://[^@]+$`
	Prefix string `json:"prefix"`
}

// CatalogSpec names the policy catalog.
type CatalogSpec struct {
	// Secret is the reserved secret in tresor that holds the catalog's login. Default hugr_policy_catalog.
	// +optional
	Secret string `json:"secret,omitempty"`
	// Schema is the catalog's schema. Default acl.
	// +optional
	Schema string `json:"schema,omitempty"`
	// Extensions the catalog needs, filled into the store before any node starts (spec 021). Without them a node
	// resolves the catalog's scanner from the secret's type and asks for it at its start.
	// +kubebuilder:validation:MaxItems=8
	// +optional
	Extensions []CatalogExtension `json:"extensions,omitempty"`
}

// CABundleSpec is a CA bundle in a ConfigMap of the namespace.
type CABundleSpec struct {
	ConfigMapRef ConfigMapKeyRef `json:"configMapRef"`
}

// ConfigMapKeyRef names a key of a ConfigMap.
type ConfigMapKeyRef struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// HeartbeatSpec is how often a node reports.
type HeartbeatSpec struct {
	// IntervalSeconds between two heartbeats. A node is lost after three. Default 15.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=3600
	// +optional
	IntervalSeconds int32 `json:"intervalSeconds,omitempty"`
}

// FrontSpec is the front (spec 002): a stateless proxy for the nodes' doors: Flight SQL, quack, and
// TDS where it is on.
type FrontSpec struct {
	// Replicas of the front. Default 2.
	// +kubebuilder:validation:Minimum=1
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`
	// ServiceType of the front's Service: ClusterIP (the default), or LoadBalancer where the clients come from
	// outside the cluster.
	// +kubebuilder:validation:Enum=ClusterIP;LoadBalancer
	// +optional
	ServiceType corev1.ServiceType `json:"serviceType,omitempty"`
	// Certificate is the Secret (kubernetes.io/tls) of the public certificate the clients see - the administrator's,
	// or the secretName of a cert-manager Certificate. Default hugr-front.
	// +optional
	Certificate FrontCertificateSpec `json:"certificate,omitempty"`
	// Address is where the clients reach the front (spec 030): the console shows it to people. The platform cannot
	// know it - a load balancer's name, a DNS record - so the installer gives it; without it the console shows none.
	// +optional
	Address *FrontAddress `json:"address,omitempty"`
	// CABundle verifies the nodes' doors (their group's certificate, spec 001 decision 3). Default: the platform's
	// caBundle.
	// +optional
	CABundle *CABundleSpec `json:"caBundle,omitempty"`
	// FlightPort of the Service. Default 32010, the nodes' own.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	FlightPort int32 `json:"flightPort,omitempty"`
	// QuackPort of the Service. Default 9494.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	QuackPort int32 `json:"quackPort,omitempty"`
	// TDSPort of the Service (spec 037): the door for SQL Server's clients, 1433 as they expect it. Absent: the nodes
	// and the front have no such door. Setting or removing it rolls every group's nodes; the policy says which roles
	// may use it.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	TDSPort int32 `json:"tdsPort,omitempty"`
	// TDSHoldSeconds is how long a TDS client is held while a node of its group starts; then it hears that the
	// database is not available now (40613), and drivers sign in again. Below the drivers' own login timeout. Default 8.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=300
	// +optional
	TDSHoldSeconds int32 `json:"tdsHoldSeconds,omitempty"`
	// TDSDrainSeconds is how long a stopping front keeps its open TDS connections before it cuts them. Default 30.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=86400
	// +optional
	TDSDrainSeconds int32 `json:"tdsDrainSeconds,omitempty"`
	// NoNodeWaitSeconds is how long a new connection waits for a node of its group before it is refused. Default 5.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=300
	// +optional
	NoNodeWaitSeconds *int32 `json:"noNodeWaitSeconds,omitempty"`
	// Resources of the front's container.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`
}

// FrontCertificateSpec names the public certificate's Secret.
type FrontCertificateSpec struct {
	// SecretName is hugr-front or starts with hugr-front-: the front mounts no other Secret of the namespace (the
	// operator's own, a group's door key), as a group mounts only hugr-node-... ones.
	// +kubebuilder:validation:Pattern=`^hugr-front(-[a-z0-9]([-a-z0-9]*[a-z0-9])?)?$`
	// +kubebuilder:validation:MaxLength=253
	// +optional
	SecretName string `json:"secretName,omitempty"`
	// InternalCA says the certificate is issued by the platform's internal CA (the chart sets it when it issues the
	// front's certificate from the internal issuer): the console then offers that CA to the clients (spec 030).
	// +optional
	InternalCA bool `json:"internalCA,omitempty"`
}

// FrontAddress is the front's address as the clients reach it (spec 030).
type FrontAddress struct {
	// Host the clients connect to: a DNS name or an IP address, no scheme, port or path.
	// +kubebuilder:validation:Pattern=`^([A-Za-z0-9]([-A-Za-z0-9]{0,61}[A-Za-z0-9])?)(\.[A-Za-z0-9]([-A-Za-z0-9]{0,61}[A-Za-z0-9])?)*$|^[0-9a-fA-F:.]+$`
	// +kubebuilder:validation:MaxLength=253
	Host string `json:"host"`
	// FlightPort the clients reach the Flight SQL door on. Default: the front's flightPort.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	FlightPort int32 `json:"flightPort,omitempty"`
	// QuackPort the clients reach the quack door on. Default: the front's quackPort.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	QuackPort int32 `json:"quackPort,omitempty"`
	// TDSPort the clients reach the TDS door on. Default: the front's tdsPort.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	TDSPort int32 `json:"tdsPort,omitempty"`
}

// ConsoleSpec is the web console's sign-in (spec 003). The browser signs the person in at spec.idp.issuer with PKCE;
// nothing here is a secret - the client is public.
type ConsoleSpec struct {
	// ClientID is the console's public client at the IdP.
	// +kubebuilder:validation:MinLength=1
	ClientID string `json:"clientID"`
	// Audiences are what each token the browser asks for is meant for.
	Audiences ConsoleAudiences `json:"audiences"`
	// Scopes asked at sign-in besides openid and profile.
	// +optional
	Scopes []string `json:"scopes,omitempty"`
	// Links are the backends the console links out to - telemetry and lineage (spec 003 round 2); the console
	// queries none of them.
	// +optional
	// +kubebuilder:validation:MaxItems=8
	Links []ConsoleLink `json:"links,omitempty"`
}

// ConsoleAudiences names a token's audience per service.
type ConsoleAudiences struct {
	// Nodes is the audience of the policy's client for the console: its API and every node-side action.
	// +kubebuilder:validation:MinLength=1
	Nodes string `json:"nodes"`
	// Tresor is tresor-server's: its mounted console, and the SQL page's way to the doors (spec 009) - a platform
	// always has tresor.
	// +kubebuilder:validation:MinLength=1
	Tresor string `json:"tresor"`
	// Kista is kista's, for its mounted console.
	// +optional
	Kista string `json:"kista,omitempty"`
}

// ConsoleLink is a backend the console links out to.
type ConsoleLink struct {
	// Kind of backend.
	// +kubebuilder:validation:Enum=telemetry;lineage
	Kind string `json:"kind"`
	// Name shown as "Open in <name>".
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	Name string `json:"name"`
	// URL template: https, no userinfo; {node}, {group}, {session} and {trace} are replaced, URL-escaped.
	// +kubebuilder:validation:Pattern=`^https://[^@/\s]+(/[^\s]*)?$`
	// +kubebuilder:validation:MaxLength=2048
	URL string `json:"url"`
}

// FirstPolicySpec is the platform's first policy. The console's client (console.clientID, its tokens for
// console.audiences.nodes) is always one of its clients, and its resource groups are the namespace's groups'.
type FirstPolicySpec struct {
	// Issuer is the IdP the people's tokens come from.
	Issuer FirstPolicyIssuer `json:"issuer"`
	// Clients are applications besides the console whose tokens count: a tool's registration (DBeaver, a driver).
	// +kubebuilder:validation:MaxItems=16
	// +optional
	Clients []FirstPolicyClient `json:"clients,omitempty"`
	// Services run next to the platform, each known by its ServiceAccount (spec 031): the first policy gives each a role
	// without grants, the right to act for the users of the roles it names, its resource group, and a client that takes
	// that account's tokens for console.audiences.nodes. It needs clusterIssuer.
	// +kubebuilder:validation:MaxItems=16
	// +listType=map
	// +listMapKey=name
	// +optional
	Services []FirstPolicyService `json:"services,omitempty"`
	// Administrators is the roles claim's value that makes a person the platform's administrator.
	// +kubebuilder:validation:MinLength=1
	Administrators string `json:"administrators"`
	// DefaultGroup is the resource group of a principal bound to none: one of the namespace's groups' resource
	// groups. Without it, a principal is served only by the groups the administrator binds it to.
	// +optional
	DefaultGroup string `json:"defaultGroup,omitempty"`
}

// FirstPolicyIssuer is the first policy's IdP.
type FirstPolicyIssuer struct {
	// Name of the issuer in the policy.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_-]{1,63}$`
	Name string `json:"name"`
	// URL is the issuer of the people's tokens (their iss); its keys are read from it by discovery. Default:
	// spec.idp.issuer.
	// +kubebuilder:validation:Pattern=`^https://[^@]+$`
	// +optional
	URL string `json:"url,omitempty"`
	// Audiences the people's tokens may carry besides the console's (console.audiences.nodes).
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MinLength=1
	// +optional
	Audiences []string `json:"audiences,omitempty"`
	// RolesClaim is the claim that carries a person's roles: roles for Entra ID, realm_access.roles for Keycloak.
	// +kubebuilder:validation:MinLength=1
	RolesClaim string `json:"rolesClaim"`
}

// FirstPolicyClient is an application whose tokens count.
// +kubebuilder:validation:XValidation:rule="self.name != 'console'",message="console is the console's own client, made from console.clientID"
type FirstPolicyClient struct {
	// Name of the client in the policy.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_-]{1,63}$`
	Name string `json:"name"`
	// ClientID is the application's id at the IdP: its tokens' azp.
	// +kubebuilder:validation:MinLength=1
	ClientID string `json:"clientID"`
	// Flows people sign in with by this client (spec 030, hugr-node spec 063): the first policy writes it with its id and
	// these flows, and the doors advertise it - DBeaver and the JDBC driver need nothing but the front's address. A
	// public client at the IdP (PKCE with a loopback redirect, the device code); none: the client is token-only.
	// +kubebuilder:validation:MaxItems=3
	// +listType=set
	// +optional
	Flows []ClientFlow `json:"flows,omitempty"`
}

// FirstPolicyService is a service next to the platform; its identity is its ServiceAccount's.
// +kubebuilder:validation:XValidation:rule="!(self.name in ['console', 'platform_admin'])",message="console and platform_admin are the first policy's own names"
// +kubebuilder:validation:XValidation:rule="!(self.name in self.actFor) && !('platform_admin' in self.actFor)",message="a service acts for users' roles: neither its own nor platform_admin"
type FirstPolicyService struct {
	// Name of its role and its client in the policy.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_-]{1,63}$`
	Name string `json:"name"`
	// Namespace it runs in.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace"`
	// ServiceAccount it runs as.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=253
	ServiceAccount string `json:"serviceAccount"`
	// ActFor lists the roles whose users it runs statements for (duckdb-acl spec 223). A role the policy lacks is
	// created without grants; the administrator gives it its own.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:Pattern=`^[A-Za-z0-9_-]{1,63}$`
	// +kubebuilder:validation:items:MaxLength=63
	// +listType=set
	ActFor []string `json:"actFor"`
	// Group is the resource group its sessions run in: one of the namespace's groups' resource groups.
	// +optional
	Group string `json:"group,omitempty"`
}

// ClientFlow is a sign-in flow a door advertises for a client (duckdb-acl spec 064).
// +kubebuilder:validation:Enum=authcode;device;password
type ClientFlow string

// SizeSpec is what one size means: the container's resources, where it runs, and its spill volume.
type SizeSpec struct {
	// Resources of the node's container. The node sizes its engine from limits.memory and requests.cpu; a size
	// sets no CPU limit, which would only throttle.
	Resources corev1.ResourceRequirements `json:"resources"`
	// Threads is the nodes' DuckDB thread count, apart from their cores (spec 027): a node waits on its sources more
	// than it computes. Handed to the node as HUGR_POD_THREADS (hugr-node spec 060), its default and its ceiling for a
	// profile's threads. Unset: the CPU request in whole cores, as before.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1024
	Threads *int32 `json:"threads,omitempty"`
	// Scheduling places the pods: one pod per VM of a pool.
	// +optional
	Scheduling SchedulingSpec `json:"scheduling,omitempty"`
	// Temp is the spill volume.
	Temp TempSpec `json:"temp"`
}

// SchedulingSpec places a size's pods.
type SchedulingSpec struct {
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`
	// +optional
	Affinity *corev1.Affinity `json:"affinity,omitempty"`
}

// TempSpec is the spill volume: an emptyDir on the VM's local disk, of a size.
type TempSpec struct {
	// Medium is where the volume lives: local, the VM's own disk (an emptyDir).
	// +kubebuilder:validation:Enum=local
	// +optional
	Medium string `json:"medium,omitempty"`
	// Size is the volume's sizeLimit; the node keeps its spill under 90% of it.
	Size resource.Quantity `json:"size"`
}

// PlanSpec is what the operator will run.
type PlanSpec struct {
	// MaxNodes is the most nodes over every group of the namespace.
	// +kubebuilder:validation:Minimum=0
	MaxNodes int32 `json:"maxNodes"`
	// Sizes the plan allows.
	// +kubebuilder:validation:MinItems=1
	Sizes []string `json:"sizes"`
}

// HugrPlatformStatus is the installation's state.
type HugrPlatformStatus struct {
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// Image is the node image every group runs when no rollout is under way (spec 008).
	// +optional
	Image string `json:"image,omitempty"`
	// ExtensionSet is the store's set every group runs when no rollout is under way (spec 021), beside Image.
	// +optional
	ExtensionSet string `json:"extensionSet,omitempty"`
	// Extensions is the store as the leader keeps it (spec 021).
	// +optional
	Extensions *ExtensionsStatus `json:"extensions,omitempty"`
	// Upgrade is the latest rollout of a node image: where it stands, or how it ended.
	// +optional
	Upgrade *UpgradeStatus `json:"upgrade,omitempty"`
	// Telemetry is how the orchestrator's audit export goes (spec 022), as the leader sees it.
	// +optional
	Telemetry *TelemetryStatus `json:"telemetry,omitempty"`
}

// ExtensionsStatus is the store's state (spec 021).
type ExtensionsStatus struct {
	// Target is the newest set: what the groups move to.
	// +optional
	Target string `json:"target,omitempty"`
	// ObservedGeneration is the platform's generation the target was made for: until it is the spec's own, an upgrade
	// waits - the target is the set of the spec before.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Missing is what the target lacks of its boot and catalog entries: the upgrade waits for it.
	// +optional
	Missing []string `json:"missing,omitempty"`
	// Signing is the key that signs now; Keys every key the discovery document lists.
	// +optional
	Signing string `json:"signing,omitempty"`
	// +optional
	Keys []ExtensionKeyStatus `json:"keys,omitempty"`
	// Sources as the orchestrator last used them.
	// +optional
	Sources []ExtensionSourceStatus `json:"sources,omitempty"`
	// Reason the store is not kept (tresor down, no signing key), the store's last word.
	// +optional
	Reason string `json:"reason,omitempty"`
}

// ExtensionKeyStatus is one signing key: its fingerprint, the secret it is of, when it was first seen, and whether a
// set in use still needs it.
type ExtensionKeyStatus struct {
	Fingerprint string      `json:"fingerprint"`
	Secret      string      `json:"secret"`
	FirstSeen   metav1.Time `json:"firstSeen"`
	// +optional
	Retirable bool `json:"retirable,omitempty"`
}

// ExtensionSourceStatus is a source as the orchestrator last used it.
type ExtensionSourceStatus struct {
	Name string `json:"name"`
	// URL, Keys and Auth as last seen: a change of them is the audit's extension.source
	// +optional
	URL string `json:"url,omitempty"`
	// +optional
	Keys string `json:"keys,omitempty"`
	// +optional
	Auth string `json:"auth,omitempty"`
	// AuthState: public, usable, missing or not_granted
	AuthState string `json:"authState"`
	// +optional
	LastFetch *ExtensionFetchStatus `json:"lastFetch,omitempty"`
}

// ExtensionFetchStatus is a fetch's outcome: stored, refused or failed, and a fixed reason.
type ExtensionFetchStatus struct {
	At      metav1.Time `json:"at"`
	Outcome string      `json:"outcome"`
	// +optional
	Reason string `json:"reason,omitempty"`
}

// TelemetryStatus is the audit export's state (spec 022).
type TelemetryStatus struct {
	// Healthy: the last export succeeded, or there was nothing to send yet.
	Healthy bool `json:"healthy"`
	// LastError is the exporter's last failure, with no URL query and no header.
	// +optional
	LastError string `json:"lastError,omitempty"`
	// Dropped is how many records this process dropped, every cause together.
	// +optional
	Dropped int64 `json:"dropped,omitempty"`
}

// UpgradeStatus is a rollout of a node image across the groups (spec 008): the preconditions, a canary that migrates
// the catalog when the image's build needs it, then the groups one at a time.
type UpgradeStatus struct {
	// From is the image the groups ran when the rollout began; To is the one it moves them to.
	From string `json:"from"`
	To   string `json:"to"`
	// Phase: Preconditions, Canary, Groups, Complete, Blocked (stopped on a failure, until the administrator pauses
	// and resumes it, or sets another image) or Paused (spec.upgrade.paused).
	Phase string `json:"phase"`
	// Group rolls now: the canary, then each group in turn.
	// +optional
	Group string `json:"group,omitempty"`
	// Moved lists the groups that run To.
	// +optional
	Moved []string `json:"moved,omitempty"`
	// Migrate: the canary's new nodes migrate the catalog (their document's catalog.migrate).
	// +optional
	Migrate bool `json:"migrate,omitempty"`
	// Resume is the phase a Blocked or Paused rollout goes back to.
	// +optional
	Resume string `json:"resume,omitempty"`
	// Reason the rollout is Blocked or Paused.
	// +optional
	Reason    string      `json:"reason,omitempty"`
	StartedAt metav1.Time `json:"startedAt"`
}

// HugrPlatform is one installation of the platform, one per namespace.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=hp
type HugrPlatform struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   HugrPlatformSpec   `json:"spec,omitempty"`
	Status HugrPlatformStatus `json:"status,omitempty"`
}

// HugrPlatformList is a list of installations.
//
// +kubebuilder:object:root=true
type HugrPlatformList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []HugrPlatform `json:"items"`
}
