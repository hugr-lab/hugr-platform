# Resources

The platform has two Kubernetes resources, both namespaced, in the API group `platform.hugr.io/v1alpha1`:
`HugrPlatform`, the installation, and `HugrNodeGroup`, one pool of nodes. No field of either holds a credential.

The source of truth is the Go types,
[`api/v1alpha1`](https://github.com/hugr-lab/hugr-platform/tree/main/api/v1alpha1), and the CRDs generated from them,
[`charts/hugr-platform/crds`](https://github.com/hugr-lab/hugr-platform/tree/main/charts/hugr-platform/crds).

```sh
kubectl -n hugr get hugrplatforms      # short name: hp
kubectl -n hugr get hugrnodegroups     # short name: hng
```

## HugrPlatform

One per namespace: the pointers every node needs, the sizes and the plan's bounds. The `hugr-platform` chart writes it
from `platform.spec` in its values (see [Chart values](./values.md)), filling `caBundle` and the front's certificate
when they are left unset.

### HugrPlatform spec

`spec.node`, `spec.idp`, `spec.tresor`, `spec.extensions`, `spec.sizes` and `spec.plan` are required.

**The node**

| field | type | meaning |
| --- | --- | --- |
| `node.image` | string, required | The hugr-node image every node runs. A change starts a rollout ([Upgrading](../install/upgrade.md)). |
| `node.imagePullPolicy` | string | The nodes' container's pull policy. |
| `node.duckdbVersion` | string | The DuckDB release the image runs, as the release names it. An upgrade checks that the catalog's extension is served for it before any node moves, and every new node must report it. Empty: neither is checked. |
| `node.catalogSchema` | integer | The policy catalog's schema version the image's build reads and writes. An upgrade to a newer schema has a node of the new build migrate the catalog. 0: the catalog is not judged. |
| `node.catalogMinReader` | integer | The oldest build that reads what that build writes. |
| `node.extension.source`, `node.extension.version` | string (`node.extension` required) | `hugr_node`'s source (one of `extensions.sources`) and version, which the extension store holds before any node starts. No version: the source's build for the DuckDB version. |

**Upgrades**

| field | type | meaning |
| --- | --- | --- |
| `upgrade.paused` | boolean | Holds a rollout where it is. Set back to false, a blocked rollout tries its step again. |
| `upgrade.allowCatalogDowntime` | boolean | Lets the canary take a strict catalog step: one past the old nodes' window, after which they stop serving at their next check until they move too. |

**Identity and services**

| field | type | meaning |
| --- | --- | --- |
| `idp.issuer` | string (https), required | The organisation's IdP: users, nodes, the operator, tresor and kista trust it. The nodes' tokens for tresor come from it. |
| `idp.federationAudience` | string | The audience of the ServiceAccount token a node presents to the IdP as its client assertion. Default `api://AzureADTokenExchange` (Entra's). |
| `clusterIssuer.url` | string (https), required with `clusterIssuer` | The cluster's ServiceAccount issuer. The first policy trusts it, for the services it names. |
| `clusterIssuer.private` | boolean | Only the API server publishes its keys (kind, a self-managed cluster): the nodes' pods then mount a ServiceAccount token for the API server and the cluster's CA, and read the keys with them. Default false. |
| `tresor.host` | string, required | tresor-server's `host:port`. |
| `tresor.scope` | string | The OAuth scope a node asks the IdP for, for tresor's token, if the IdP needs one. |
| `tresor.sessionAudience` | string | The audience of people's tokens for the nodes. Set, a node hands a session's token to tresor as it is, and tresor-server exchanges it (Entra). Empty, the node exchanges it at the IdP first (Keycloak). Nodes read it at their start. |
| `operator.identity.clientID` | string | The operator's workload identity in the IdP, federated from its ServiceAccount, for its reads on the nodes. |
| `operator.tresorRole` | string | The role tresor gives the operator's ServiceAccount; the secrets the orchestrator reads grant it `use`. Default `hugr-orchestrator`. |
| `repository.name` | string | The kista repository's name. Default `hugr`. |
| `repository.prefix` | string (https), required with `repository` | The installation's kista, which the console mounts. The nodes trust no repository but the platform's own store. |
| `catalog.secret` | string | The tresor secret holding the policy catalog's login; its type is the catalog's. Default `hugr_policy_catalog`. |
| `catalog.schema` | string | The catalog's schema. Default `acl`. |
| `catalog.extensions[]` | list (at most 8) of `name`, `source`, `version` | The extensions the catalog needs, filled into the store before any node starts. Without them a node resolves the catalog's scanner from the secret's type. |
| `caBundle.configMapRef.name`, `.key` | string | A ConfigMap key of the namespace: the nodes' CA bundle (`HUGR_CA_FILE`). It replaces their system roots, so it holds them plus the operator's CA. The chart fills it with `hugr-ca-bundle`. |
| `heartbeat.intervalSeconds` | integer, 1 to 3600 | How often a node reports. A node is lost after three intervals. Default 15. |

**The extension store**

| field | type | meaning |
| --- | --- | --- |
| `extensions.storage.claim` | string, required | The store's PersistentVolumeClaim (ReadWriteMany), which the chart makes. The operator mounts it read-write, every node pod read-only. |
| `extensions.sources[]` | list (at most 32) | The repositories the orchestrator fetches from, in order. |
| `extensions.sources[].name` | string, required | The source's name, as an install's `FROM` names it. `core` and `community` are known by name. |
| `extensions.sources[].url` | string (https) | The repository's prefix. Required but for `core` and `community`, which default to duckdb's. |
| `extensions.sources[].keys` | `discovery`, `core` or `community` | Where the source's keys come from: its own `.well-known/duckdb-extension-repo.json` (the default), or duckdb's keys of that name (a mirror of duckdb's repositories). |
| `extensions.sources[].auth` | string | A tresor secret of type `http` (`bearer_token`, `extra_http_headers`) granted `use` to the operator's role. Its name only. |
| `extensions.signing` | list (at most 8) of string | The tresor secrets (type `hugr_extension_signing`) whose keys sign the store; one in steady state. Default `[hugr-extension-signing]`. |
| `extensions.platforms` | list of string | The platforms the store is filled for. Default `linux_amd64` and `linux_arm64`. |
| `extensions.httpfs.source`, `.version` | string | httpfs's source and version. Default the source `core`, no version. |

**The front and the console**

| field | type | meaning |
| --- | --- | --- |
| `front` | object | The front ([The front](../connect/front.md)). Without it the operator builds none. |
| `front.replicas` | integer | Default 2. |
| `front.serviceType` | `ClusterIP` or `LoadBalancer` | The front's Service. `LoadBalancer` where the clients come from outside the cluster. Default `ClusterIP`. |
| `front.certificate.secretName` | string | The `kubernetes.io/tls` Secret of the public certificate the clients see. `hugr-front` or a name starting with `hugr-front-`. Default `hugr-front`. |
| `front.caBundle.configMapRef` | object | What verifies the nodes' doors. Default the platform's `caBundle`. |
| `front.flightPort`, `front.quackPort` | integer | The Service's ports. Default 32010 and 9494. |
| `front.tdsPort` | integer | The Service's port of the TDS door ([SQL Server's clients](../connect/sql-server.md)). Absent: neither the front nor the nodes have it. Setting or removing it rolls every group. |
| `front.tdsHoldSeconds` | integer, 1 to 300 | How long a TDS client is held while a node of its group starts. Default 8. |
| `front.tdsDrainSeconds` | integer, 1 to 86400 | How long a stopping front keeps its open TDS connections. Default 30. |
| `front.noNodeWaitSeconds` | integer, 0 to 300 | How long a new connection waits for a node of its group before it is refused. Default 5. |
| `front.resources` | resource requirements | The front's container. |
| `console` | object | The web console's sign-in ([The console](../console.md)). Without it the operator serves no console. |
| `console.clientID` | string, required | The console's public client at the IdP. |
| `console.audiences.nodes` | string, required | The audience of the policy's client for the console: its API and every action on a node. |
| `console.audiences.tresor` | string, required | tresor-server's audience: its mounted console, and the SQL page's way to the doors. |
| `console.audiences.kista` | string | kista's, for its mounted console. |
| `console.scopes` | list of string | Scopes asked at sign-in besides `openid` and `profile`. |
| `console.links[]` | list (at most 8) | Backends the console links out to: `kind` (`telemetry` or `lineage`), `name` (shown as "Open in `<name>`"), `url` (an https template; `{node}`, `{group}`, `{session}` and `{trace}` are replaced). |

**The first policy**

What the first node writes into a policy catalog nobody administers yet: names only, never SQL nor a secret. A
catalog that has its policy is never written again, whatever this says later. It needs `console`: the console's
client is always one of its clients, and its resource groups are the namespace's groups'.

| field | type | meaning |
| --- | --- | --- |
| `firstPolicy.issuer.name` | string, required | The issuer's name in the policy. |
| `firstPolicy.issuer.url` | string (https) | The issuer of the people's tokens. Default `idp.issuer`. |
| `firstPolicy.issuer.audiences` | list (at most 16) of string | Audiences the people's tokens may carry besides `console.audiences.nodes`. |
| `firstPolicy.issuer.rolesClaim` | string, required | The claim that carries a person's roles: `roles` for Entra ID, `realm_access.roles` for Keycloak. |
| `firstPolicy.clients[]` | list (at most 16) of `name`, `clientID` | Applications besides the console whose tokens count (a tool's registration). `clientID` is the application's `azp`. The name `console` is the console's own. |
| `firstPolicy.services[]` | list (at most 16) of `name`, `namespace`, `serviceAccount`, `actFor`, `group` | [Services next to the platform](../install/services.md), each known by its ServiceAccount. It needs `clusterIssuer`. |
| `firstPolicy.administrators` | string, required | The roles claim's value that makes a person the platform's administrator. |
| `firstPolicy.defaultGroup` | string | The resource group of a principal bound to none: one of the namespace's groups' resource groups. Without it, a principal is served only by the groups an administrator binds it to. |

**Telemetry**

| field | type | meaning |
| --- | --- | --- |
| `telemetry.endpoint` | string (https), required with `telemetry` | The OTLP destination of the orchestrator ([Observability](../operations/observability.md#the-orchestrators-audit)) and the front ([its telemetry](../operations/observability.md#the-fronts-telemetry)). For `http/protobuf`, the base the signals' paths are added to; for `grpc`, the host and port. |
| `telemetry.protocol` | `http/protobuf` or `grpc` | Default `http/protobuf`. |
| `telemetry.auth` | string | A tresor secret of type `http` the operator reads with its tresor role and the front with its own, `hugr-front`. Its name only. |
| `telemetry.resourceAttributes` | map (at most 32) | Added to every record's and metric's resource. |

**Sizes and the plan**

| field | type | meaning |
| --- | --- | --- |
| `sizes` | map, at least one entry, required | What a group's size means in this cluster, by name. |
| `sizes.<name>.resources` | resource requirements, required | The node's container. The node sizes its engine from `limits.memory` and `requests.cpu`; a size sets no CPU limit, which would only throttle. A size must set a memory limit and a CPU request. |
| `sizes.<name>.threads` | integer, 1 to 1024 | The nodes' DuckDB thread count, apart from their cores (`HUGR_POD_THREADS`). Unset: the CPU request in whole cores. |
| `sizes.<name>.scheduling` | `nodeSelector`, `tolerations`, `affinity` | Where the pods run. |
| `sizes.<name>.temp.medium` | `local` | The spill volume: an emptyDir on the VM's own disk ([which has to be a fast one](../install/requirements.md#the-disk-for-the-spill)). |
| `sizes.<name>.temp.size` | quantity, required | The spill volume's size limit. The node keeps its spill under 90% of it. |
| `plan.maxNodes` | integer, required | The most nodes over every group of the namespace. |
| `plan.sizes` | list of string, required | The sizes the plan allows. |

### HugrPlatform status

| field | meaning |
| --- | --- |
| `conditions` | `FrontReady`: whether the front's objects are applied. |
| `image` | The node image every group runs when no rollout is under way. |
| `extensionSet` | The store's set every group runs when no rollout is under way. |
| `extensions.target` | The newest set: what the groups move to. |
| `extensions.missing` | What the target lacks of its required entries; an upgrade waits for it. |
| `extensions.signing` | The key that signs now. |
| `extensions.keys[]` | Every key the store's discovery document lists: `fingerprint`, `secret`, `firstSeen`, and `retirable` when no set in use needs it. |
| `extensions.sources[]` | Each source as the orchestrator last used it: `name`, `url`, `keys`, `auth`, `authState` (`public`, `usable`, `missing` or `not_granted`) and `lastFetch` (`at`, `outcome`: stored, refused or failed, `reason`). |
| `extensions.reason` | Why the store is not kept (tresor down, no signing key). |
| `upgrade.from`, `upgrade.to` | The latest rollout of a node image: the image the groups ran, and the one it moves them to. |
| `upgrade.phase` | `Preconditions`, `Canary`, `Groups`, `Complete`, `Blocked` (stopped on a failure) or `Paused`. |
| `upgrade.group`, `upgrade.moved` | The group rolling now, and the groups that run the new image. |
| `upgrade.migrate` | The canary's new nodes migrate the catalog. |
| `upgrade.resume`, `upgrade.reason` | The phase a blocked or paused rollout goes back to, and why it stopped. |
| `upgrade.startedAt` | When the rollout began. |
| `telemetry.healthy`, `telemetry.lastError`, `telemetry.dropped` | How the orchestrator's audit export goes, as the leader sees it. |

## HugrNodeGroup

One pool of nodes, edited with standard tooling: the console, `kubectl`, GitOps. The operator's webhook judges every
create and change against the platform's plan.

The group's name is a DNS label of at most 36 characters: its pods' names, `hugr-node-<group>-<hash>-<id>`, are the
nodes' labels. `kubectl get hng` shows its replicas, ready replicas, size, the profile's target version and how many
nodes applied it.

```yaml
apiVersion: platform.hugr.io/v1alpha1
kind: HugrNodeGroup
metadata: {name: etl, namespace: hugr}
spec:
  platform: hugr
  replicas: 3
  size: large
  identity: {clientID: "<the group's workload identity>"}
  doors: {quack: true}
  tls: {csi: {issuerRef: {name: hugr-internal}}}
```

### HugrNodeGroup spec

| field | type | meaning |
| --- | --- | --- |
| `platform` | string, required | The namespace's `HugrPlatform`. |
| `replicas` | integer, required | The number of nodes. In `auto` scaling, the autoscaler writes it. |
| `size` | string, required | One of the platform's sizes, allowed by its plan. |
| `resourceGroup` | string | The policy's resource group the nodes serve (`acl_node_group`). A plain name: letters, digits, `_` and `-`, at most 63. Default: the group's name. |
| `identity.clientID` | string (`identity` required) | The group's workload identity in the IdP, federated from the group's ServiceAccount: the nodes' login to tresor. |
| `drainSeconds` | integer | How long a stopping node waits for its sessions (`HUGR_DRAIN_DEADLINE`). The pod's grace period is 30 seconds more. Default 300. |
| `doors.quack` | boolean | Opens the quack door beside Flight SQL, which is always open. |
| `tls` | object, required | The doors' certificate, one per group, for `hugr-node-<group>.<namespace>.svc`. Exactly one of `secretRef` and `csi`. |
| `tls.secretRef.name` | string | A `kubernetes.io/tls` Secret of the namespace, named `hugr-node-…`. Its key is kept in etcd. |
| `tls.csi.issuerRef` | `name`, `kind`, `group` | cert-manager's csi-driver issues each pod its own certificate from this issuer; the key is made on the pod's node and never written to a Secret. `kind` defaults to `Issuer`, `group` to `cert-manager.io`. |
| `tls.csi.duration` | duration (`720h`) | A certificate's life, at least 1 hour. Default the csi-driver's (720h). |
| `restartedAt` | string | Rolls the group when it changes: the console's restart button, or a `kubectl patch`. |
| `scaling.mode` | `manual` or `auto` | `manual` (the default): `replicas` as written. `auto`: the autoscaler writes `replicas` between `min` and `max`. |
| `scaling.min` | integer | 0 lets the group stop when nobody uses it. The policy's default group keeps at least 1. |
| `scaling.max` | integer | At least 1 for an auto group. The plan counts an auto group at its max. |
| `scaling.idle` | duration | A node with no session this long stops while the group is above `min`. 1 minute to 24 hours. Default 30m. |
| `scaling.cooldown` | duration | No second step for the group within it. At least 30 seconds. Default 2m. |
| `scaling.scaleUp.memoryUsed` | percent | Working memory against `memory_limit`. Default 80. |
| `scaling.scaleUp.tempUsed` | percent | Spill against `max_temp_directory_size`. Default 80. |
| `scaling.scaleUp.sessionsUsed` | percent | Live sessions against the node's `acl_max_sessions`. Default 90. |
| `scaling.scaleUp.seatsUsed` | percent | quack seats seated. Default 90. |
| `scaling.scaleUp.memoryAsked` | percent | How much of a node's room for statements they hold and ask, averaged over 30 seconds; above 100 they wait. A read counts, once started, for what it holds, against its session's `acl_read_max_percent` of `memory_limit`, a computation's `operator_memory_limit` against the whole. Default 90. |
| `scaling.scaleUp.cpuWaited` | percent | The share of the last minute in which a thread of the node was ready to run and had no CPU. Raise it for a group with more threads than cores. Default 50. |
| `scaling.scaleUp.streamsWaiting` | integer | Streams waiting for the stream budget. Default 1. |
| `scaling.scaleUp.for` | duration | How long every node must be past a threshold before a node is added. Default 60s. |
| `scaling.scaleDown.load` | percent | The group's load on one node fewer below which a node is drained. Below every `scaleUp` share but `cpuWaited`. Default 60. |
| `scaling.scaleDown.for` | duration | How long the load must fit before a node is drained. Default 5m. |
| `scaling.scaleDown.idle` | duration | How long the drained node waits with no session before it goes. Default 5m. |

How scaling works: [Scaling node groups](../operations/scaling.md).

### HugrNodeGroup status

Aggregated by the operator from the group's Deployment and its nodes' Leases.

| field | meaning |
| --- | --- |
| `observedGeneration`, `replicas`, `readyReplicas` | The Deployment's state. |
| `profile.target` | The highest cluster profile version a live node reports. |
| `profile.applied` | How many live nodes have applied the target. |
| `profile.needsRestart` | The nodes that report an item they can apply only at a restart or a drain. |
| `profile.failing[]`, `profile.failingMore` | What fails on the group's nodes and holds part of the profile: `node`, `kind` (`source` or `script`), `name`, `reason` (the error's class, never its text). At most 20, and how many more. |
| `lost` | The nodes whose Lease expired. |
| `resourceGroupKnown` | Whether the nodes find their resource group in the policy. Unset: no node reported. |
| `builds[]` | The live nodes per build they report: `build`, `duckdb`, `nodes`. During an upgrade, two. |
| `catalog.schema`, `catalog.minReader` | The policy catalog's schema as the live nodes report it. |
| `scaling.last` | The autoscaler's last change: `at`, `from`, `to`, `reason`. |
| `scaling.pressureSince` | Since when every placeable node has been past a threshold. |
| `scaling.underloadSince` | Since when the group's load has fitted in one node fewer. |
| `scaling.surplus`, `scaling.surplusMarkedAt`, `scaling.surplusDrainedSince` | The node drained for a scale-down, when it was picked, and when it first said it drains. |
| `scaling.resuming`, `scaling.resumingSince` | A node resumed from the scale-down that still says it drains. |
| `scaling.ignored` | A node that did not drain when marked; it is not picked again. |
| `scaling.defaultGroup` | The resource group this group served as the policy's default; it keeps a floor of one node while it serves it. |
| `conditions` | `Ready`; `Refused`: past the plan, with the reason; `Draining`: the resource group is gone from the policy. |
