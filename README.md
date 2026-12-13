# hugr-platform

The orchestrator of the hugr platform: a Kubernetes operator. It deploys the platform's node groups, is the place a
node starts from and reports to, and decides nothing for the nodes.

- **The node groups.** `HugrNodeGroup` is a pool of nodes, edited with standard tooling (the console, `kubectl`, the
  Azure Managed Application, GitOps) and checked against the installation's plan. The operator builds and scales its
  pods.
- **The entry.** A node presents its ServiceAccount token and is answered with its bootstrap document: pointers,
  never a secret.
- **The heartbeat.** Each node reports its state, and a lost node is an expired Lease. A group's status says who has
  applied the profile, who needs a restart, what fails on its nodes (a boot script awaiting its retry, a source a
  script holds detached: `ProfileHeld`) and who is gone.
- **The policy notices.** A node that writes the policy reports the version it made, and the orchestrator tells the
  platform's other nodes, which read what changed from the policy catalog at once instead of polling it every second
  (spec 023, duckdb-acl spec 213). A notice is a version only, never what changed.
- **A client of the nodes.** With an identity of its own, through SQL like any principal, reading only (provided for;
  it comes with the console).
- **Its own audit.** What it does and refuses (the console's sign-ins and writes, changes made with `kubectl`, its
  autoscaling, rollouts and upgrades, the nodes it refuses) goes to the platform's telemetry destination as OTLP
  records shaped like acl-otel's, with counters (spec 022).

What the orchestrator does not hold:

- the cluster profile, the policy and the resource groups: these live in the policy catalog, changed with SQL
  (`ACL CLUSTER …`, `CREATE RESOURCE GROUP …`) on any node. A group's three faces - its pool here, its resource
  group and its profile there - are joined by its name;
- secrets: these live in tresor-server;
- extensions: they come from repositories speaking duckdb's protocol (duckdb's own, kista, a mirror), which the
  orchestrator fetches from, verifies and re-signs into the platform's extension store (spec 021).

When the orchestrator is down, running nodes keep running and read the policy catalog every second until it is back;
new and restarted nodes wait for it.

The node is [hugr-node](https://github.com/hugr-lab/hugr-node), and the image is `ghcr.io/hugr-lab/hugr-node`. The
platform's design and status are in the phase 1 document, and the work here goes spec by spec (`specs/`).

> **Status:** spec 001, the operator, is built: the resources, the group's objects, the plan's checks, the entry
> and the heartbeat, with unit tests and envtest. The front (002) is built and the demo runs through it; the console
> (003) follows.

## Install

The chart `charts/hugr-platform` (spec 005) installs one platform per namespace: the operator, its rights and webhook,
the platform's internal CA (an Issuer of the namespace: only its pods are issued from it), the `HugrPlatform` and its
first node groups, each door's certificate issued into its pod by cert-manager's csi-driver. The operator writes the CA
bundle (`hugr-ca-bundle`: its image's public roots, the internal CA, the organisation's CAs). The cluster needs
cert-manager and its csi-driver first.

```sh
helm upgrade --install hugr oci://ghcr.io/hugr-lab/charts/hugr-platform --version <X.Y.Z> -n hugr \
  --create-namespace -f my-values.yaml --wait
# or from a checkout: helm upgrade --install hugr charts/hugr-platform ...
```

A release (a tag `vX.Y.Z`, spec 005) publishes the image `ghcr.io/hugr-lab/hugr-platform:vX.Y.Z` (amd64, arm64) and
the chart `X.Y.Z`, whose default image is that tag. It publishes them only after the demo has passed through the chart
on the tag's commit. Both are signed keylessly by the release workflow:

```sh
cosign verify ghcr.io/hugr-lab/hugr-platform:vX.Y.Z \
  --certificate-identity https://github.com/hugr-lab/hugr-platform/.github/workflows/release.yml@refs/tags/vX.Y.Z \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

`--wait` matters: the first groups are made after the operator - whose webhook judges a group - is ready. The values
hold no credential (`charts/hugr-platform/values.yaml` documents them; `ci/example-values.yaml` is a whole one). The
CRDs are in the chart's `crds/`: Helm installs them once and never upgrades them, so a chart whose CRDs changed is
applied first (`kubectl apply --server-side -f charts/hugr-platform/crds`).

Without Helm, `config/` is the same operator as kustomize (bring an `Issuer` named `hugr-platform` and a `caBundle`
ConfigMap holding the system roots plus its CA: a node's `HUGR_CA_FILE` replaces its roots):

```sh
kubectl create namespace hugr
kubectl apply -k config/default            # the CRDs, the operator, its rights, the webhook, its certificate
kubectl apply -f config/samples/platform.yaml   # a HugrPlatform and a HugrNodeGroup, edited for the cluster
```

`hugrInit` in the values runs the install Job `hugr-init` (spec 005) ahead of the first groups. It makes the policy
catalog's database and its login on PostgreSQL, with a generated password that goes to tresor only. It writes that
login into tresor as `hugr_policy_catalog`, grants it to the groups' identities, and deletes the database
administrator's one-time Secret (`hugr-init-db-admin`: `username`, `password`). tresor-server (0.7.0 or later)
trusts the cluster's ServiceAccount issuer for it and names it an administrator:

```yaml
# tresor-server's values
clusterIssuer: {enabled: true}   # an issuer of the API server; a public one (AKS, EKS, GKE) needs none of it
config:
  issuers:
    - issuer: https://kubernetes.default.svc.cluster.local   # kubectl get --raw /.well-known/openid-configuration
      audience: duckdb-secrets                               # = hugrInit.tresor.audience
      ca_file: /var/run/tresor/cluster/ca.crt
      discovery_token_file: /var/run/tresor/cluster/token
      service: {claim: kubernetes.io, client_claim: sub}
  policy:
    admins: ["subject:https://kubernetes.default.svc.cluster.local|system:serviceaccount:<namespace>:hugr-init"]
```

tresor-server's ServiceAccount reads the issuer's discovery by the ClusterRole `system:service-account-issuer-discovery`,
which Kubernetes binds to every ServiceAccount by default (a cluster that removed that binding needs one for it). A
run again (`helm upgrade`) only grants: the database and the secret stay as they are.

`hugr-init` also writes the doors' secret, `hugr_door` (spec 009): a quack secret whose token tresor mints for
whoever reads it, for the nodes' audience. The console's SQL page, DBeaver and the CLI pass the platform's quack doors
with it and hold no credential of their own. A platform always has tresor. The chart requires two values:

- `hugrInit.door.scopes`: the doors people reach, `quack:<host>:<port>` each - the console's and the front's public
  addresses, which the platform does not know;
- `hugrInit.door.grants`: who may use it, `role:…` or `group:…` in tresor - never the nodes' identities.

A scope's host is in lower case; a loopback host is refused (`hugrInit.door.allowLoopback` for a demo's stand). An
existing `hugr_door` is granted only while it is a `quack` secret within the scopes named. The grants are written
again at every run: revoke one in the values.

tresor-server mints by an exchange client at the IdP (its issuer's `exchange`; tresor-server's
[token exchange](https://hugr-lab.github.io/tresor-server/token-exchange)). On Keycloak:

- the client is named as tresor's audience - Keycloak exchanges only when the requesting client is in the caller's
  token's audience;
- it has standard token exchange enabled, and the nodes' audience available to it: an audience mapper naming a
  client of the realm (an exchange's audience is a client id; a custom audience string is refused);
- it authenticates by tresor's projected ServiceAccount token: tresor-server's `exchangeToken` (its audience the
  realm's issuer) and the issuer's `exchange: {client_auth: file, omit_client_id: true}` - no secret;
- tresor trusts a private IdP's CA for the token endpoint by `SSL_CERT_DIR` (the issuer's `ca_file` covers discovery
  and keys only).

On Entra the exchange is On-Behalf-Of, with tresor's application delegated the nodes' API, and `hugrInit.door.audience`
is that API's client id (a GUID; the chart refuses an `api://` URI).

A minted token's `azp` is that client's, so the policy needs a client for it: `spec.firstPolicy.clients:
[{name: tresor, clientID: <the exchange client>}]`. A catalog that already has its policy gets it by hand
(`CREATE CLIENT … AZP (…)`, then the administrators' `MAP CLAIM … FROM CLIENT`).

A node acts for its sessions at tresor (spec 019): when a session opens, the node exchanges the session's token at the
IdP, with its group's client there, for a token meant for tresor, and tresor grants it the delegation. With that grant
a session reads the user's own secrets (duckdb-acl spec 207: `acl_user_call`, a function granted `AS USER`). That needs
tresor-server 0.10.1 or later (its spec 043): under the grant a session uses only what its user may, never what the
nodes may, as 0.10.0 still allowed. So grant such a secret to the user or their roles, not to the nodes, and keep the
person's roles in the exchanged token. On Keycloak (standard token exchange):

- each group's client has the switch on (`standard.token.exchange.enabled`);
- the people's tokens name every group's client in their audience: an audience mapper per group's client on the
  people's applications (the console's, the tools'), or one client scope holding them as a default scope there. A group
  added later is added there too. acl still checks its own audience; the added ones count only for the exchange.

Without them every session's grant fails ("the identity provider refused to exchange this acl session's token" in
tresor's log), and a user's own secret is never read. Entra's On-Behalf-Of for the nodes is not covered yet.

Native users (spec 017; duckdb-acl spec 192: `CREATE USER … PASSWORD …`, no IdP) are secrets of type `acl_user` in
tresor. The node that runs `CREATE USER` writes the user as itself, and every node reads it at a sign-in. Two settings
of tresor-server (0.10.0 or later, its spec 042) let the nodes do so:

- **The type's administrators, in its configuration.** `policy.admins` lists the nodes' principal for that type alone.
  Such an administrator writes plain material and grants nothing:

  ```yaml
  policy:
    admins:
      - {principal: group:hugr-nodes, issuer: https://idp.example/realms/hugr, types: [acl_user]}
  ```

- **The use rule, in its state.** `hugrInit.tresor.nodesPrincipal` (`role:…` or `group:…`) makes `hugr-init` give
  that principal `use` of every `acl_user` secret, at every run (`PUT /admin/v1/types/acl_user/grants/<id>`).

Without the principal, no rule is written and `CREATE USER` is refused. The principal can read and replace every
native user's password verifier, so give it to the nodes' accounts only. A type is given whole: in a tresor-server
shared by several platforms, give it to one platform's nodes, or to platforms meant to share their users.

A platform installed from nothing has an empty policy catalog. `spec.firstPolicy` names what the first node writes
into it (spec 005, hugr-node spec 015): the IdP, the applications whose tokens count (the console's always), the
roles-claim value of the administrators and the default group. Its resource groups are the groups'. A node writes it
only into a catalog nobody administers yet, so a later edit of the field changes nothing.

A group's doors need a certificate for `hugr-node-<group>.hugr.svc`, named by exactly one of:

- `tls.secretRef`: a TLS Secret named `hugr-node-…`;
- `tls.csi`: cert-manager's csi-driver issues each pod its own certificate from the issuer named there. The key is
  made on the pod's node and never written to a Secret (spec 005). It needs the csi-driver in the cluster.

The namespace is the platform's alone: whoever may create pods in it can run one as a
group's ServiceAccount. `kubectl apply -k config/policy` (Kubernetes 1.30+) lets a group's pods, ReplicaSets and
Deployment come only from the operator and the cluster's own controllers.

The orchestrator's audit (spec 022) goes where `spec.telemetry` points: an https OTLP endpoint, `http/protobuf` or
`grpc`, verified by `caBundle`. Empty, nothing leaves the operator.

```yaml
platform:
  spec:
    telemetry:
      endpoint: https://otel-collector.observability.svc:4318
      auth: otel-destination        # optional: a tresor secret of type http (bearer_token or extra_http_headers)
      resourceAttributes: {deployment.environment: prod}
```

- **A credential stays in tresor.** The operator reads `auth` with its projected ServiceAccount token, and tresor gives
  it a role by the cluster issuer's `role_rules`: `{subject: system:serviceaccount:<ns>:hugr-platform, roles:
  [hugr-orchestrator]}`. The umbrella writes that rule for its own tresor. Grant the secret `use` to
  `role:hugr-orchestrator` (`spec.operator.tresorRole` names another role).
- **What a record holds.** Every record says who: a person (`<iss>|<sub>`, through the console), a Kubernetes user
  (through the API, recorded by a webhook that refuses nothing), the orchestrator, or a node. A change carries the
  fields it changed; nothing carries a token, a credential or statement text.
- **Linked to acl's.** A console action is one trace. The statements it runs on a node carry it, so acl's records of
  them share its trace id, and the console's answer names it in its `traceresponse` header.
- **Best effort, counted.** A full queue or a failed export drops records and counts them (`hugr.audit.dropped`).
  `status.telemetry` and the console's platform page say whether the export is healthy. The Kubernetes API's own audit
  log stays the authoritative trail of resource changes.

The extension store (spec 021) is what every node loads its extensions from, and the only place it may:

- **A ReadWriteMany volume.** The chart makes the claim (`extensions.storage`: size and class, or `existingClaim`)
  on NFS, CephFS, EFS, Azure Files or Filestore. The operator writes it; each node pod mounts its group's set of it
  read-only as its only extension directory. A cluster without ReadWriteMany is not served.
- **Sources.** `spec.extensions.sources` lists where the orchestrator fetches from: `core` and `community` by name,
  a kista channel, a mirror. It verifies each file as duckdb's `INSTALL` does, against the source's keys, re-signs it
  with the platform's key and writes it. The nodes need no egress and no credential for extensions; the operator needs
  egress to its sources.
- **A protected source.** Make a tresor secret of type `http` (`bearer_token`, or `extra_http_headers` for Basic or
  an API key's header), grant its `use` to `role:hugr-orchestrator`, and name it in the source's `auth`. The console's
  Repositories section does both through tresor as the person, or a tresor administrator does them by hand; the
  umbrella's own tresor can seed it (tresor-server's `seed`).
- **The signing key** lives in tresor (tresor-server 0.11.0): a secret of type `hugr_extension_signing` whose key
  tresor generated and never exports, used by the operator's role alone. The umbrella's own tresor seeds
  `hugr-extension-signing` at the first deploy. The nodes trust its public half through a discovery document the
  operator writes into a ConfigMap, apart from the store's volume. A new key is listed at once, signs once every group
  runs a document with it, and the console says when an old one may be retired: with a vault (`sign.keys: transit`)
  by the vault's rotation, without one by a new secret appended to `spec.extensions.signing`.
- **Sets.** A set only grows; a replacement (a new `hugr_node`, an update, a new key) is a new set, and the groups
  move to it by the rollout (spec 008), whose target is the node image and the set together.

A source's metadata caches (duckdb-acl spec 214) follow a principal's DDL through acl by themselves. A change made
outside acl - a migration, an ETL tool on another path - is reset on every node from the console's Policy → Sources
(the cluster bundle, spec 025), or by the pipeline that made it, as its last step, with its own token:

```sh
curl -fsS -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"schema": "public", "table": "orders"}' https://<console>/api/v1/console/policy/sources/sales/refresh
```

The console runs `platform.refresh_source` on one node; every node that attaches the source resets its cache as it
applies the policy's next version, and the orchestrator records `source.refresh` with who asked. What a node runs to
reset a catalog's cache at each level (TABLE, SCHEMA, SOURCE) is shown on the same page per group's node, and the
policy bundle sets a level's script or puts it back to the extension's default there (duckdb-acl spec 215). User
context scripts (duckdb-acl spec 212) are written in the session script dialog's User context tab, beside the session
scripts.

The front (spec 002) is the clients' one address: `spec.front` in the HugrPlatform makes the operator run it - the
operator's own image, a Service with the Flight SQL (32010) and quack (9494) doors, of `serviceType` `ClusterIP` or
`LoadBalancer`. It needs the public certificate's Secret (`hugr-front` by default; a cert-manager Certificate can
write it) and verifies the nodes by `caBundle`. It keeps no table of sessions: a connection stays on the node that
seated it by the label the node wrote into its cookie or connection id.

### The platform with its parts: the chart `hugr`

`charts/hugr` (spec 005) installs the platform and wires it to its parts: tresor-server (the secrets service), kista
(the extension repository) and the policy catalog's PostgreSQL server. These are products of their own, each installed
by its own recipe and possibly shared by several platforms, so **the chart takes them by their address**:

- `global.tresor.host` - tresor-server's `host:port`. It must trust the cluster's ServiceAccount issuer for `hugr-init`
  and list it among its administrators (`subject:<clusterIssuer.url>|system:serviceaccount:<namespace>:hugr-init`):
  `hugr-init` writes the catalog's secret there. It is 0.10.1 or later, which passes on only a user's own rights
  under a node's delegation (above). For native users it lists the nodes as the administrators of the type
  `acl_user` (above), with `global.idp.nodesPrincipal` set;
- `global.repository.prefix` - the https prefix of the channel serving the node's DuckDB (`global.duckdbVersion`);
- `global.database.host` - a PostgreSQL 18 or later. `hugr-init` makes the catalog's database and login there with the
  administrator's Secret (`hugr-init-db-admin` in the release's namespace, made once by the installer, deleted after
  use) and writes the login into tresor.

A private CA of any of them goes in its `caCert`, and into the platform's bundle.

**One place for what the chart runs itself**: `install: {tresor, kista, catalogDatabase}`, all `false` by default. A
part with neither an address nor its flag refuses the render. The chart's own parts are light, one replica each:
- tresor on SQLite, its KEK in a Secret;
- kista on SQLite, its channel key (RSA-2048) in a Secret. `global.etcdEncryptionAtRest` is the installer's statement,
  which kista requires;
- one PostgreSQL 18 pod for the catalog.

`hugr-init --phase secrets` makes those secrets once, in each part's namespace. Each part also gets a CA of its own
there. For anything wider (several replicas, a vault or a KMS, another database), install the product by its own recipe
and give its address.

**tresor-server in production.** The chart's own tresor is one replica on SQLite, which takes one writer: the chart
refuses more (`tresor.replicas`). Every node reads its catalog's login from tresor when it starts, and revokes its
sessions' delegation grants there when it stops. While tresor cannot answer, a node does not start, and the grants of a
node stopping are left to expire with their ttl (tresor logs `session_grant` errors with the detail `revoked`). So an
installation runs tresor-server by its own chart (`oci://ghcr.io/hugr-lab/charts/tresor-server`, the version this
chart pins) and gives `global.tresor.host`. The demo installs it that way (`tresor_values` in
`test/demo/lib/services.sh`), and that shape is the one to start from:

- `replicas: 2` or more: any replica answers any request. tresor-server's PodDisruptionBudget (`pdb`, `minAvailable: 1`,
  on with more than one replica) keeps one through a node's drain and an upgrade;
- its state in PostgreSQL (or SQL Server, or the Kubernetes store): `config.state`, its login by the cloud's IAM
  (`auth: entra | aws | gcp`) or a vault lease where you can, a password from a file otherwise (the demo's);
- its key-encryption key in a vault or a KMS (`config.keys`: vault transit, Azure Key Vault, AWS or GCP KMS), not a
  local Secret;
- its issuers, `policy.admins` and `policy.actors` as described above: hugr-init's entry, the nodes' entry for native
  users (spec 017), the nodes' actor rule.

The IdP and the cluster's issuer are `global.idp` (its private CA, if any, in `caCert`) and `global.clusterIssuer`,
whose URL `kubectl get --raw /.well-known/openid-configuration` gives. `global.idp.nodesPrincipal` is the nodes'
principal in tresor, for native users. With `install.tresor` it is required, and the chart lists it in its tresor's
configuration as the administrators of the type `acl_user` (tresor-server 0.10.0). An install that runs its own tresor
sets it at its next upgrade. Back up tresor's volume before that upgrade: its SQLite state migrates at the first
start, and an older tresor-server refuses it afterwards. The chart pins `hugr-node:v0.5.0`, which loads its extensions
from the platform's store (spec 021); its DuckDB is v2.0.1 (`global.duckdbVersion`'s default), and the two change
together.

```sh
helm dependency build charts/hugr
kubectl -n hugr create secret generic hugr-init-db-admin --from-literal=username=… --from-file=password=…
helm upgrade --install hugr charts/hugr -n hugr --create-namespace -f my-values.yaml --wait
```

`charts/hugr/ci/example-values.yaml` is a whole set of values given every part, and `own-values.yaml` runs them
itself. The values hold no credential. A node restarts until the channel holds the extensions its catalog needs
(postgres_scanner for a PostgreSQL catalog). The demo (`test/demo`) installs tresor-server and kista by their own
charts on its PostgreSQL and its OpenBao, and the platform through this chart with their addresses.

Contributing: see [CONTRIBUTING.md](CONTRIBUTING.md) - issues first for larger changes, and a signed CLA before a
first merge.

Business Source License 1.1 (see `LICENSE`): production use is allowed, except offering it to third parties as a
hosted or managed service. Each version changes to Apache-2.0 four years after its release.
