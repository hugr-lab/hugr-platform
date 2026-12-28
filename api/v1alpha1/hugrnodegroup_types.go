package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// HugrNodeGroupSpec is one pool of nodes: how many, of which size. People edit it with standard tooling.
type HugrNodeGroupSpec struct {
	// Platform is the HugrPlatform of the namespace the group belongs to.
	// +kubebuilder:validation:MinLength=1
	Platform string `json:"platform"`
	// Replicas is the number of nodes.
	// +kubebuilder:validation:Minimum=0
	Replicas int32 `json:"replicas"`
	// Size is one of the platform's sizes, allowed by its plan.
	// +kubebuilder:validation:MinLength=1
	Size string `json:"size"`
	// ResourceGroup is the policy's resource group the nodes serve (acl_node_group). Default: the group's name.
	// +optional
	ResourceGroup string `json:"resourceGroup,omitempty"`
	// Identity is the group's workload identity in the IdP, federated from the group's ServiceAccount: the
	// nodes' login to tresor.
	Identity WorkloadIdentity `json:"identity"`
	// DrainSeconds a stopping node waits for its sessions (HUGR_DRAIN_DEADLINE); the pod's grace is 30 s more.
	// Default 300.
	// +kubebuilder:validation:Minimum=0
	// +optional
	DrainSeconds *int32 `json:"drainSeconds,omitempty"`
	// Doors the nodes open. Flight is always open.
	// +optional
	Doors DoorsSpec `json:"doors,omitempty"`
	// TLS is the doors' certificate, one per group, for the name hugr-node-<group>.<namespace>.svc: a
	// kubernetes.io/tls Secret, or one cert-manager's csi-driver issues into each pod (spec 005).
	TLS TLSSpec `json:"tls"`
	// RestartedAt rolls the group when it changes: the console's restart button, or a kubectl patch.
	// +optional
	RestartedAt string `json:"restartedAt,omitempty"`
	// Scaling decides the group's size (spec 011): by hand - replicas, the default - or by its load between a
	// minimum and a maximum, the autoscaler writing replicas.
	// +optional
	Scaling *ScalingSpec `json:"scaling,omitempty"`
}

// ScalingSpec is how a group's size is decided (spec 011).
type ScalingSpec struct {
	// Mode is manual (replicas as written) or auto (the autoscaler writes replicas, between min and max).
	// +kubebuilder:validation:Enum=manual;auto
	// +optional
	Mode string `json:"mode,omitempty"`
	// Min nodes; 0 lets the group stop when nobody uses it. A group that is the policy's default keeps at least 1.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Min int32 `json:"min,omitempty"`
	// Max nodes, at least 1 for an auto group; the plan counts an auto group at its max.
	// +kubebuilder:validation:Minimum=1
	// +optional
	Max int32 `json:"max,omitempty"`
	// Idle: a node with no session for this long stops while the group is above min. Default 30m.
	// +optional
	Idle *metav1.Duration `json:"idle,omitempty"`
	// ScaleUp is when a node is added.
	// +optional
	ScaleUp ScaleUpSpec `json:"scaleUp,omitempty"`
	// Cooldown: no second step for the group within it. Default 2m.
	// +optional
	Cooldown *metav1.Duration `json:"cooldown,omitempty"`
	// ScaleDown is when a node is drained to go: the group's load fits in one node fewer.
	// +optional
	ScaleDown ScaleDownSpec `json:"scaleDown,omitempty"`
}

// ScaleDownSpec (the owner, 2026-11-19): when the group's load, on one node fewer, has stayed below `load` for `for`,
// one node is drained - it takes no new connection, its sessions end by themselves - and it goes once it has had no
// session for `idle`; the load back resumes it.
type ScaleDownSpec struct {
	// Load: the group's load on one node fewer, in percent - the worst of its working memory, spill, sessions, quack
	// seats and the memory its statements ask against their limits (default 60).
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	Load int32 `json:"load,omitempty"`
	// For: how long the load must fit before a node is drained. Default 5m.
	// +optional
	For *metav1.Duration `json:"for,omitempty"`
	// Idle: how long the drained node waits with no session before it goes. Default 5m.
	// +optional
	Idle *metav1.Duration `json:"idle,omitempty"`
}

// ScaleUpSpec: a node is added when every placeable node of the group passes one of these for `for`. A share is a
// percent; unset is its default.
type ScaleUpSpec struct {
	// MemoryUsed: the engine's working memory, percent of memory_limit (default 80) - the main signal.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	MemoryUsed int32 `json:"memoryUsed,omitempty"`
	// TempUsed: the spill, percent of max_temp_directory_size (default 80).
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	TempUsed int32 `json:"tempUsed,omitempty"`
	// SessionsUsed: the live sessions, percent of the node's acl_max_sessions (default 90).
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	SessionsUsed int32 `json:"sessionsUsed,omitempty"`
	// SeatsUsed: the quack seats seated, percent (default 90).
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	SeatsUsed int32 `json:"seatsUsed,omitempty"`
	// MemoryAsked: how much of a node's room for statements they hold and ask, percent, averaged over 30 s (default 90).
	// A read counts against its session's share of memory_limit, a computation's operator_memory_limit against the whole.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	MemoryAsked int32 `json:"memoryAsked,omitempty"`
	// CPUWaited: the share of the last minute in which a thread of the node was ready to run and had no CPU, percent
	// (default 50). A node with more threads than CPUs waits with one heavy statement already: set it higher there.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	CPUWaited int32 `json:"cpuWaited,omitempty"`
	// StreamsWaiting: this many streams wait for the stream budget (default 1).
	// +kubebuilder:validation:Minimum=1
	// +optional
	StreamsWaiting int32 `json:"streamsWaiting,omitempty"`
	// For: how long every node must be past a threshold. Default 60s.
	// +optional
	For *metav1.Duration `json:"for,omitempty"`
}

// Auto says whether the autoscaler decides the group's size.
func (g *HugrNodeGroup) Auto() bool {
	return g.Spec.Scaling != nil && g.Spec.Scaling.Mode == "auto"
}

// DoorsSpec says which doors the nodes open.
type DoorsSpec struct {
	// Quack opens the quack door beside Flight.
	// +optional
	Quack bool `json:"quack,omitempty"`
}

// TLSSpec names the doors' certificate: exactly one of a Secret and the csi-driver.
//
// +kubebuilder:validation:XValidation:rule="has(self.secretRef) != has(self.csi)",message="tls names exactly one of secretRef and csi"
type TLSSpec struct {
	// SecretRef is a kubernetes.io/tls Secret of the namespace, named hugr-node-…: its key is kept in etcd.
	// +optional
	SecretRef *SecretRef `json:"secretRef,omitempty"`
	// CSI has cert-manager's csi-driver issue each pod its own certificate: the key is made on the pod's node, held
	// in memory and never written to a Secret (spec 005, the owner's decision 6).
	// +optional
	CSI *CSICertificate `json:"csi,omitempty"`
}

// CSICertificate is what the csi-driver asks its issuer for; the names are the operator's (the group's Service).
type CSICertificate struct {
	IssuerRef IssuerRef `json:"issuerRef"`
	// Duration of a certificate, a Go duration ("720h"). Default: the csi-driver's (720h); it renews at two
	// thirds.
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(h|m|s))+$`
	// +optional
	Duration string `json:"duration,omitempty"`
}

// IssuerRef names a cert-manager issuer.
type IssuerRef struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// Kind is Issuer (the namespace's, the default), ClusterIssuer, or an external issuer's kind.
	// +optional
	Kind string `json:"kind,omitempty"`
	// Group is the issuer's API group: cert-manager.io, the default, or an external issuer's.
	// +optional
	Group string `json:"group,omitempty"`
}

// SecretRef names a Secret of the namespace.
type SecretRef struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// ProfileStatus is the group's convergence on the cluster profile.
type ProfileStatus struct {
	// Target is the highest profile version a live node reports.
	// +optional
	Target int64 `json:"target,omitempty"`
	// Applied is how many live nodes have applied the target.
	// +optional
	Applied int32 `json:"applied,omitempty"`
	// NeedsRestart lists the nodes that report an item they can apply only at a restart or a drain.
	// +optional
	NeedsRestart []string `json:"needsRestart,omitempty"`
	// Failing lists what fails on the group's nodes now and holds part of the profile (spec 015): a source a script
	// holds detached, a script awaiting its retry. Sorted by node, then name; at most 20 entries.
	// +optional
	Failing []FailingItem `json:"failing,omitempty"`
	// FailingMore is how many failing items the list leaves out past its 20.
	// +optional
	FailingMore int32 `json:"failingMore,omitempty"`
}

// FailingItem is one item a node reports failing.
type FailingItem struct {
	// Node is the node that reports it.
	Node string `json:"node"`
	// Kind is the item's kind: source or script.
	Kind string `json:"kind"`
	// Name is the item's name.
	Name string `json:"name"`
	// Reason is the node's: the script's name and the error's class, never its text nor the error's message.
	// +optional
	Reason string `json:"reason,omitempty"`
}

// BuildCount is how many of a group's live nodes report one build.
type BuildCount struct {
	// Build is the hugr_node build the nodes report.
	Build string `json:"build"`
	// DuckDB is the DuckDB release they run.
	// +optional
	DuckDB string `json:"duckdb,omitempty"`
	// Nodes reporting it.
	Nodes int32 `json:"nodes"`
}

// CatalogStamp is the policy catalog's schema version and the oldest build that may read it (duckdb-acl spec 094).
type CatalogStamp struct {
	Schema    int64 `json:"schema"`
	MinReader int64 `json:"minReader"`
}

// HugrNodeGroupStatus is the group's state, aggregated from its Deployment and its nodes' Leases.
type HugrNodeGroupStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +optional
	Replicas int32 `json:"replicas,omitempty"`
	// +optional
	ReadyReplicas int32 `json:"readyReplicas,omitempty"`
	// +optional
	Profile ProfileStatus `json:"profile,omitempty"`
	// Lost lists the nodes whose Lease expired.
	// +optional
	Lost []string `json:"lost,omitempty"`
	// ResourceGroupKnown says whether the nodes find their resource group in the policy (nil: no node reported).
	// +optional
	ResourceGroupKnown *bool `json:"resourceGroupKnown,omitempty"`
	// Builds counts the live nodes per build they report (spec 008): during an upgrade, two.
	// +optional
	Builds []BuildCount `json:"builds,omitempty"`
	// Catalog is the policy catalog's schema as the live nodes report it: the newest stamp any of them read.
	// +optional
	Catalog *CatalogStamp `json:"catalog,omitempty"`
	// Scaling is the autoscaler's (spec 011): since when the group is past a threshold, and its last decision.
	// +optional
	Scaling *ScalingStatus `json:"scaling,omitempty"`
	// Conditions: Ready, Refused (past the plan), Draining (the resource group is gone).
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ScalingStatus is what the autoscaler keeps between its looks (a new leader reads it on).
type ScalingStatus struct {
	// PressureSince: every placeable node has been past a threshold since then.
	// +optional
	PressureSince *metav1.Time `json:"pressureSince,omitempty"`
	// Last is the last change of replicas the autoscaler made.
	// +optional
	Last *ScalingDecision `json:"last,omitempty"`
	// DefaultGroup is the resource group this group served as the policy's default: kept so (a floor of 1) while it
	// serves that one, whatever a heartbeat says.
	// +optional
	DefaultGroup string `json:"defaultGroup,omitempty"`
	// UnderloadSince: the group's load has fitted in one node fewer since then.
	// +optional
	UnderloadSince *metav1.Time `json:"underloadSince,omitempty"`
	// Surplus is the node drained for the scale-down: it takes no new connection, and goes once idle.
	// +optional
	Surplus string `json:"surplus,omitempty"`
	// SurplusMarkedAt / SurplusDrainedSince: when it was picked, and when it first said it drains.
	// +optional
	SurplusMarkedAt *metav1.Time `json:"surplusMarkedAt,omitempty"`
	// +optional
	SurplusDrainedSince *metav1.Time `json:"surplusDrainedSince,omitempty"`
	// Resuming is the node resumed from the scale-down while it still says it drains (growth waits for it).
	// +optional
	Resuming string `json:"resuming,omitempty"`
	// +optional
	ResumingSince *metav1.Time `json:"resumingSince,omitempty"`
	// Ignored is a node that did not drain when marked: not picked again.
	// +optional
	Ignored string `json:"ignored,omitempty"`
}

// ScalingDecision is one change of a group's size, and why.
type ScalingDecision struct {
	At     metav1.Time `json:"at"`
	From   int32       `json:"from"`
	To     int32       `json:"to"`
	Reason string      `json:"reason"`
}

// HugrNodeGroup is one pool of nodes.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=hng
// +kubebuilder:printcolumn:name="Replicas",type=integer,JSONPath=`.spec.replicas`
// +kubebuilder:printcolumn:name="Ready",type=integer,JSONPath=`.status.readyReplicas`
// +kubebuilder:printcolumn:name="Size",type=string,JSONPath=`.spec.size`
// +kubebuilder:printcolumn:name="Target",type=integer,JSONPath=`.status.profile.target`
// +kubebuilder:printcolumn:name="Applied",type=integer,JSONPath=`.status.profile.applied`
type HugrNodeGroup struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   HugrNodeGroupSpec   `json:"spec,omitempty"`
	Status HugrNodeGroupStatus `json:"status,omitempty"`
}

// HugrNodeGroupList is a list of groups.
//
// +kubebuilder:object:root=true
type HugrNodeGroupList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []HugrNodeGroup `json:"items"`
}

// The group's defaults, in one place.
const (
	DefaultDrainSeconds       = 300
	DefaultHeartbeatSeconds   = 15
	DefaultRepositoryName     = "hugr"
	DefaultCatalogSecret      = "hugr_policy_catalog"
	DefaultCatalogSchema      = "acl"
	DefaultFederationAudience = "api://AzureADTokenExchange"
	DefaultFrontReplicas      = 2
	DefaultFrontSecret        = "hugr-front"
	DefaultFrontFlightPort    = 32010
	DefaultFrontQuackPort     = 9494
	DefaultFrontNoNodeWait    = 5
	DefaultFrontTDSHold       = 8
	DefaultFrontTDSDrain      = 30
)

// EffectiveResourceGroup is the policy's resource group the group's nodes serve.
func (g *HugrNodeGroup) EffectiveResourceGroup() string {
	if g.Spec.ResourceGroup != "" {
		return g.Spec.ResourceGroup
	}
	return g.Name
}

// EffectiveDrainSeconds is how long a stopping node waits for its sessions.
func (g *HugrNodeGroup) EffectiveDrainSeconds() int32 {
	if g.Spec.DrainSeconds != nil {
		return *g.Spec.DrainSeconds
	}
	return DefaultDrainSeconds
}

// EffectiveHeartbeatSeconds is the nodes' heartbeat interval.
func (p *HugrPlatform) EffectiveHeartbeatSeconds() int32 {
	if p.Spec.Heartbeat.IntervalSeconds > 0 {
		return p.Spec.Heartbeat.IntervalSeconds
	}
	return DefaultHeartbeatSeconds
}

// EffectiveReplicas of the front.
func (f *FrontSpec) EffectiveReplicas() int32 {
	if f.Replicas != nil {
		return *f.Replicas
	}
	return DefaultFrontReplicas
}

// EffectiveSecret of the front's public certificate.
func (f *FrontSpec) EffectiveSecret() string {
	if f.Certificate.SecretName != "" {
		return f.Certificate.SecretName
	}
	return DefaultFrontSecret
}

// EffectivePorts of the front's Service: Flight, quack.
func (f *FrontSpec) EffectivePorts() (int32, int32) {
	flight, quack := f.FlightPort, f.QuackPort
	if flight == 0 {
		flight = DefaultFrontFlightPort
	}
	if quack == 0 {
		quack = DefaultFrontQuackPort
	}
	return flight, quack
}

// TDS says whether the platform has a TDS door, on its nodes and its front.
func (p *HugrPlatform) TDS() bool { return p.Spec.Front != nil && p.Spec.Front.TDSPort != 0 }

// EffectiveTDSSeconds of the front: how long a client is held for a starting node, and how long a stopping front keeps
// the open connections.
func (f *FrontSpec) EffectiveTDSSeconds() (hold, drain int32) {
	hold, drain = f.TDSHoldSeconds, f.TDSDrainSeconds
	if hold == 0 {
		hold = DefaultFrontTDSHold
	}
	if drain == 0 {
		drain = DefaultFrontTDSDrain
	}
	return hold, drain
}

// EffectiveNoNodeWaitSeconds of the front.
func (f *FrontSpec) EffectiveNoNodeWaitSeconds() int32 {
	if f.NoNodeWaitSeconds != nil {
		return *f.NoNodeWaitSeconds
	}
	return DefaultFrontNoNodeWait
}
