# Concepts

This page explains how the platform's parts share the work: what a node group is, how a node starts and reports, how
a policy write reaches every node, and where each kind of state lives. For the parts themselves, see
[the overview](./index.md).

## A node group and its three faces

A node group has three faces. Each is written by different people and judged in a different place. The group's name
joins them.

| face | what it says | who writes it | judged where |
| --- | --- | --- | --- |
| the `HugrNodeGroup` (Kubernetes) | how many nodes, of which size | the infrastructure's people: the console, `kubectl`, GitOps | Kubernetes, with the operator's webhook and the installation's plan |
| the resource group (policy catalog) | whom the group's nodes serve, and the sessions' limits there | the policy administrator: `CREATE` / `ALTER` / `DROP RESOURCE GROUP`, grants | duckdb-acl, at every session's opening |
| the cluster profile `IN GROUP` (policy catalog) | what a node of the group is: the engine's limits, its extensions, its sources | whoever holds the `cluster` bundle: `CLUSTER …` statements | the node, at its start and on its tick |

- **The name ties them.** A group's nodes serve the resource group `spec.resourceGroup` names, by default the
  group's own name. The node sets it as `acl_node_group`, and the profile's `IN GROUP` items for that name apply to
  it. Two `HugrNodeGroup`s may serve one resource group.
- **The faces stay loosely coupled.** The operator writes nothing into the policy, and SQL does not drive
  Kubernetes.
- **A resource group is not CPU and memory.** It is placement and the sessions' limits. The engine's limits are the
  profile's, and the pod's resources are the size's.
- **A group whose resource group the policy lacks serves nobody new.** Its nodes drain themselves, and the group's
  status says `Draining`. Its pods stay until someone scales the group down or deletes it. The console's group page
  adds a group's resource group to the policy as a step of its own.

The statements are hugr-node's and duckdb-acl's: see [Node groups and the cluster profile](./node/cluster.md) and
duckdb-acl's [management SQL](https://hugr-lab.github.io/duckdb-acl/management-sql/).

### Where a client is served

The role decides the group, and the node decides, not the front. The front seats a new connection on a node of the
default group. If the principal belongs to another group, the node refuses with `wrong_resource_group`, naming the
groups that serve it, and the front seats the connection on one of those. From then on the connection stays on that
node. See [The front](./connect/front.md).

### How a change reaches the nodes

| what changes | where | how it reaches the nodes |
| --- | --- | --- |
| a source or an extension added to the profile | the cluster profile | **hot**: the node that runs the statement applies it, and every other node of the scope on its next tick |
| an extension updated or removed, an engine setting | the cluster profile | **restart**: the nodes report it, and the group is restarted |
| a source re-pointed, or detached while in use | the cluster profile | **drain** |
| the sessions' limits of a resource group | the policy | at once, for new sessions |
| the policy (grants, roles, objects) | the policy | at once, through the [policy notices](#the-policy-notices) |
| the number or size of nodes | the `HugrNodeGroup` | Kubernetes: a size change rolls the group pod by pod |
| the node image | the `HugrPlatform` | the operator's rollout, group by group (see [Upgrading](./install/upgrade.md)) |

Nothing restarts by itself. A group's status lists the nodes that need a restart (`status.profile.needsRestart`).
Restarting is setting the group's `spec.restartedAt`: the console's restart button, or a `kubectl patch`. Kubernetes
then rolls the pods one at a time, a new pod up before an old one drains, and each new pod applies the profile at its
start.

```sh
kubectl -n hugr patch hng etl --type merge -p "{\"spec\":{\"restartedAt\":\"$(date -u +%FT%TZ)\"}}"
```

## The entry and the heartbeat

A node holds no credential and no configuration of its own. It starts from the orchestrator.

- **The entry.** A node pod starts with the orchestrator's address and a projected ServiceAccount token (audience
  `hugr-platform`). It asks `GET /v1/bootstrap` with that token. The operator verifies the token with a TokenReview:
  it must be the ServiceAccount of a group, from a pod of that group's Deployment. It answers with the bootstrap
  document: the group, the node's label, tresor and the node's identity in the IdP, the extension sources, the
  catalog's secret name, the heartbeat interval. The document holds pointers and names, never a secret. What the node
  does with it is in [Running a platform node](./node/node.md#in-an-orchestrated-cluster).
- **The heartbeat.** Every node reports `POST /v1/heartbeat` every interval (`spec.heartbeat.intervalSeconds`,
  15 seconds by default) with the same token. The report carries its build, the profile version it has applied, what
  needs a restart, its drift and its load. A node can speak only for itself.
- **The Lease.** The operator renews a Lease named after the pod, of three intervals. A lost node is an expired
  Lease. The Lease's annotations carry a summary of the report: the profile versions, whether the node takes a new
  session, whether it drains, its sessions and seats. The front and the console read it.
- **The group's status** is aggregated from its pods' Leases every 5 seconds: the profile's target and how many nodes
  applied it, who needs a restart, what fails on the nodes (`failing`), who is lost, whether the nodes know their
  resource group, and the builds they run. See [Resources](./reference/resources.md#hugrnodegroup-status).

When the orchestrator is down, running nodes keep running and read the policy catalog every second until it is back.
New and restarted nodes wait for it.

## The policy notices

A node that writes the policy reports the version it made, and the orchestrator tells the platform's other nodes.
Each node then reads what changed from the policy catalog at once, instead of polling it every second.

- **The report.** When a policy write commits, the node sends `POST /v1/policy-written` with the version. The write
  never waits for the report.
- **The relay.** Every node keeps a long poll open on `GET /v1/policy-notices`. Any replica of the operator answers
  it. The replicas share one sequence per platform, in the ConfigMap `hugr-policy-notices-<platform>`.
- **A notice is a version only**, never what changed. duckdb-acl reads the change from the catalog's log, where only
  a policy writer can write. A lost, late or repeated notice costs a node one extra read of the catalog at most.
- **When the orchestrator cannot be reached**, a node reads the catalog every second, as duckdb-acl's own poll would,
  until the orchestrator answers again. A node never keeps an old grant because the orchestrator is down.

The node's side is in [Running a platform node](./node/node.md#policy-writes).

## One node prepares the catalog

A platform's first nodes start together, and a new node image may need the catalog migrated. Only one node prepares
the policy catalog. Every other node waits until it is done.

- **Initialize.** On a platform with a first policy (`spec.firstPolicy`), while no live node reports the catalog
  made, the first pod that asks for its document is told to initialize the catalog. Only that node writes the first
  policy. A node that finds an empty catalog without being told so stops.
- **Migrate.** During an upgrade whose node image needs a newer catalog schema, one pod of the canary group is told to
  migrate it.
- **Choosing.** The choice is a Kubernetes Lease per platform, `hugr-catalog-<platform>`, taken by the first pod that
  asks. Any replica of the operator answers the entry, so the choice is not kept in memory.
- **The others wait.** While the catalog is prepared, every other pod is answered `503` with `Retry-After: 10` and
  the sentence "the catalog is being prepared by `<pod>`". The node asks again, for up to 10 minutes, and is not ready
  meanwhile. It does not exit and restart.
- **The end.** Once the preparer's heartbeat reports the catalog made (or at the new schema), the Lease is released
  and the other pods are served.
- **A preparer that dies** stops renewing the Lease, and after 180 seconds the next pod that asks takes it over.
  duckdb-acl's initialization and migration are idempotent, so the second preparer finishes what the first left.

A node waits this way from hugr-node v0.6.3 on (its spec 059).

## Who holds what

Each kind of state has one home. Nothing else holds a copy.

- **Credentials live only in tresor.** The catalog's login (`hugr_policy_catalog`), the doors' secret (`hugr_door`),
  the data sources' secrets, a protected extension source's credential, the telemetry destination's credential, the
  extension store's signing key and the native users are tresor's. The charts' values, the platform's resources and
  the bootstrap document hold names only. A node logs in to tresor with its group's workload identity, a projected
  ServiceAccount token, and keeps no secret on its disk.
  - TLS keys are the exception, kept by Kubernetes and cert-manager: the doors' key (a Secret, or issued into each
    pod by cert-manager's csi-driver and never written to a Secret) and the front's and the console's public
    certificates.
  - The database administrator's login for `hugr-init` comes once, in a Secret the Job deletes after use.
- **The policy lives only in the policy catalog.** The policy, the cluster profile and the resource groups are changed
  with SQL on any node, and judged by duckdb-acl there. The orchestrator writes none of it. `spec.firstPolicy` names
  what the first node writes into an empty catalog; once a catalog has its policy, the field changes nothing.
- **Extensions come only from the extension store.** A node installs nothing by itself. It loads what the orchestrator
  fetched, verified and re-signed, and trusts only the platform's key.
- **The infrastructure lives only in Kubernetes.** The `HugrPlatform` (pointers, sizes, the plan) and the
  `HugrNodeGroup`s (count, size) are Kubernetes resources, under Kubernetes' access control. The orchestrator has no
  database of its own. See [Resources](./reference/resources.md).

**The namespace is the boundary.** Whoever may create pods in the platform's namespace can run one as a group's
ServiceAccount, and so act as that group. The namespace is the platform's alone. The chart's `admissionPolicies`
(Kubernetes 1.30 or later) let a group's pods, ReplicaSets and Deployment come only from the operator and the
cluster's own controllers.
