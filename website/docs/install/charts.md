# Install with the charts

How to install the platform with Helm: which chart to take, the values, what the install Job `hugr-init` makes, the
doors' secret, and the first policy that lets the first administrator in. Read [Requirements](./requirements.md) and
[Identity](./identity.md) first: the values name what they set up.

## Two charts

- **`hugr`, the umbrella.** The platform, wired to its parts: tresor-server (the secrets service), kista (the extension
  repository) and the policy catalog's PostgreSQL server. These are products of their own, each installed by its own
  recipe and possibly shared by several platforms, so the umbrella takes them by their address (`global.*`). By a flag
  each, it runs light ones of its own instead ([The umbrella's own parts](#the-umbrellas-own-parts)).
- **`hugr-platform`, the platform alone.** The operator, its rights and webhook, the platform's internal CA, the
  `HugrPlatform` and its first node groups. tresor-server, and kista if you have one, are releases of their own, in
  their own namespaces, installed first.

Both install one platform per namespace. The umbrella holds `hugr-platform` as a dependency: everything below about
`hugr-platform`'s values holds under the umbrella's `hugr-platform:` key.

A release (a tag `vX.Y.Z`) publishes:

- the operator's image `ghcr.io/hugr-lab/hugr-platform:vX.Y.Z`, for amd64 and arm64;
- the chart `oci://ghcr.io/hugr-lab/charts/hugr-platform`, version `X.Y.Z`, whose default image is that tag.

It publishes them only after the demo has passed through the chart on the tag's commit. Both are signed
([Verify the signatures](#verify-the-signatures)). The umbrella, `charts/hugr`, is installed from a checkout of the
repository at the release's tag.

## Before you install

1. **cert-manager and its csi-driver** are in the cluster ([Requirements](./requirements.md#cert-manager-and-its-csi-driver)).
2. **tresor-server** runs and is configured for the platform
   ([tresor-server's configuration](#tresor-servers-configuration)), unless the umbrella runs its own.
3. **The IdP** has the console's client, a client per node group and the nodes' principal ([Identity](./identity.md)).
4. **The namespace and the database administrator's Secret.** hugr-init reads the Secret once and deletes it:

   ```sh
   kubectl create namespace hugr
   kubectl -n hugr create secret generic hugr-init-db-admin \
     --from-literal=username=<admin-login> --from-file=password=<file-holding-the-password>
   ```

   With the umbrella's own database (`install.catalogDatabase`), hugr-init makes this Secret itself.
5. **The public names** people reach the console and the front by. The certificates are issued for them, and the doors'
   secret names them (`hugrInit.door.scopes`).

## tresor-server's configuration

An external tresor-server is configured by its own recipe. For the platform, its configuration holds:

- **the cluster's ServiceAccount issuer**, with the audience `duckdb-secrets` (`hugrInit.tresor.audience` and
  `operator.tresor.audience` name it), and a role rule that gives the operator its role, `hugr-orchestrator`;
- **hugr-init among its administrators**, by its subject: it writes the catalog's secret and the doors' secret;
- **the organisation's IdP**, with the claims it reads roles, groups and a service's identity from, and an `exchange`
  client ([Identity](./identity.md));
- **the nodes as the administrators of the type `acl_user`**, for native users
  ([The nodes' principal](./identity.md#the-nodes-principal));
- **the nodes' actor rule**, so a node acts for its sessions;
- **the extension store's signing key**, seeded at the first deploy.

For its own tresor (`install.tresor`), the umbrella writes the cluster's issuer with the operator's role rule,
hugr-init's and the nodes' entries and the signing key's seed. The actor rule (`tresor.config.policy.actors`) and the
exchange client are yours to add there. For a tresor-server installed by its own chart, this is the shape of the
demo's values (`tresor_values` in `test/demo/lib/services.sh`), trimmed to the platform's parts:

```yaml
# tresor-server's values, its own chart
clusterIssuer: {enabled: true}   # an issuer of the API server; a public one (AKS, EKS, GKE) needs none of it
config:
  issuers:
    - issuer: <the IdP's issuer>
      audience: <tresor's audience at the IdP>
      roles_claim: <the roles claim>
      groups_claim: <the groups claim, or empty>
      ca_file: <the IdP's CA file, when it is private>
      service: {claim: <a claim only a service's token carries>}   # not azp alone: a person's has it - see Identity
      service_flows: [client_credentials, private_key_jwt, federated]
      # exchange: the doors' secret and the sessions - see Identity
    - issuer: https://kubernetes.default.svc.cluster.local   # kubectl get --raw /.well-known/openid-configuration
      audience: duckdb-secrets                               # = hugrInit.tresor.audience
      ca_file: /var/run/tresor/cluster/ca.crt                # a private issuer only
      discovery_token_file: /var/run/tresor/cluster/token    # a private issuer only
      service: {claim: kubernetes.io, client_claim: sub}
      # the operator's role: the secrets it reads (the signing key, a source's credential, the audit destination's)
      role_rules:
        - {subject: "system:serviceaccount:<namespace>:hugr-platform", roles: [hugr-orchestrator]}
        # the front's: the telemetry destination's credential, when spec.telemetry.auth names one
        - {subject: "system:serviceaccount:<namespace>:hugr-front", roles: [hugr-front]}
  policy:
    admins:
      # hugr-init: it writes the catalog's secret
      - "subject:https://kubernetes.default.svc.cluster.local|system:serviceaccount:<namespace>:hugr-init"
      # native users: the nodes write them as themselves
      - {principal: <the nodes' principal>, issuer: <the IdP's issuer>, types: [acl_user]}
    # the nodes act for their sessions: one rule by the role every group's identity carries
    actors:
      - {principal: "role:<the nodes' role>", issuer: <the IdP's issuer>, verbs: [use]}
# the platform's signing key, made inside tresor at the first deploy and never exported
seed:
  enabled: true
  issuer: https://kubernetes.default.svc.cluster.local   # exactly as config.issuers lists it
  # ca: {configMap: <name>, key: ca.crt}               # the service's CA for the seed Job, when it is private
  deleteHandoffs: true
  secrets:
    - name: hugr-extension-signing
      type: hugr_extension_signing
      params: {algorithm: rsa-2048-pkcs1v15-sha256, sign: "mint+sign://generate"}
      grants: ["role:hugr-orchestrator"]
```

- **The cluster's issuer.** tresor-server's ServiceAccount reads a private issuer's discovery through the ClusterRole
  `system:service-account-issuer-discovery`, which Kubernetes binds to every ServiceAccount by default.
- **The actor rule** lets a client holding that role act for every user. Give the role to the nodes' accounts only.
- **The operator's role** is `spec.operator.tresorRole` in the `HugrPlatform`, `hugr-orchestrator` by default.
- **The front's role** is `hugr-front`. Grant it `use` on the telemetry destination's secret and nothing else.
- **Without seeding**, an administrator makes the signing secret by hand and grants its `use` to
  `role:hugr-orchestrator`.

## The values

`charts/hugr-platform/values.yaml` and `charts/hugr/values.yaml` document every value. The values hold no credential:
the catalog's login lives in tresor, a key in its key source. `charts/hugr/ci/example-values.yaml` is a whole set of
values for the umbrella given every part, and `charts/hugr-platform/ci/example-values.yaml` one for the platform alone.
`make chart` lints and renders both.

### The umbrella's global values

From `charts/hugr/ci/example-values.yaml`:

```yaml
global:
  tresor:
    host: tresor.example.net:443
  repository:
    prefix: https://kista.example.net/hugr/platform
  database:
    host: hugr-pg.example.net
  idp:
    issuer: https://login.microsoftonline.com/00000000-0000-0000-0000-000000000000/v2.0
    tresorScope: api://tresor/.default
    tresorServiceClaim: idtyp
    tresorServiceEquals: app
    tresorServiceClientClaim: azp
    nodesPrincipal: role:hugr_node
  clusterIssuer:
    url: https://kubernetes.default.svc.cluster.local
  duckdbVersion: v2.0.1
```

- **`global.tresor.host`**: tresor-server's `host:port`, no scheme. Its version is the one
  [Requirements](./requirements.md#tresor-server) names, and its configuration holds the platform's entries
  ([tresor-server's configuration](#tresor-servers-configuration)).
- **`global.repository.prefix`**: the https prefix of a kista channel serving the node's DuckDB, optional. Without one
  and without `install.kista`, the platform has no kista.
- **`global.database`**: the policy catalog's PostgreSQL server. `host`, `port` (5432), `sslmode` (`verify-full`), and
  `adminSecret`, the administrator's one-time Secret (`hugr-init-db-admin`).
- **`global.idp`**:
  - `issuer`, required, https;
  - `tresorScope`: the scope a node asks the IdP for, for tresor's token, if the IdP needs one (Entra:
    `api://<tresor>/.default`);
  - `nodesPrincipal`: the nodes' principal in tresor, `role:…` or `group:…`, for native users
    ([The nodes' principal](./identity.md#the-nodes-principal));
  - `tresorAudience`, `tresorRolesClaim`, `tresorGroupsClaim`, `tresorServiceClaim`, `tresorServiceEquals`,
    `tresorServiceClientClaim`: the umbrella's own tresor's issuer entry, used only with `install.tresor`. The service
    claim is required, and `azp` alone is refused: a person's token carries it too, and tresor would refuse people's
    grants. Keycloak: `client_id`, a claim mapper on the nodes' clients. Entra: `idtyp`, `equals` `app`, client claim
    `azp`;
  - `sessionsAudience`: the nodes' API's client id on Entra, for a user's own secrets
    ([A user's own access to Azure storage](./identity.md#a-users-own-access-to-azure-storage)). Empty on Keycloak.
    The umbrella's own tresor needs the same audience in its issuer's `sessions`
    (`charts/hugr/ci/entra-own-values.yaml`); the chart checks it.
- **`global.clusterIssuer`**: `url`, required, the cluster's ServiceAccount issuer. `private: true` (the default) for
  the API server's own issuer (kind, a self-managed cluster); `false` for a public one (AKS, EKS, GKE).
- **`global.duckdbVersion`**: the node's DuckDB version. The release pins the node image and its DuckDB together:
  change one, change the other.
- **`caCert`** under `tresor`, `repository`, `database` and `idp`: that part's CA as PEM, when it is private. It goes
  into the platform's CA bundle. Give it from a file:

  ```sh
  helm upgrade --install hugr charts/hugr ... --set-file global.database.caCert=<ca.pem>
  ```

### The platform

From `charts/hugr/ci/example-values.yaml`, under the umbrella's `hugr-platform:` key:

```yaml
hugr-platform:
  console:
    dnsNames: [console.hugr.example]
  front:
    dnsNames: [hugr.example]
  platform:
    spec:
      node: {image: ghcr.io/hugr-lab/hugr-node:v0.6.20}
      front: {replicas: 2}
      console:
        clientID: hugr-console
        audiences: {nodes: api://hugr, tresor: api://tresor}
      firstPolicy:
        issuer: {name: corp, rolesClaim: roles}
        administrators: hugr-admins
      sizes:
        large:
          resources:
            requests: {cpu: "8", memory: 32Gi}
            limits: {memory: 32Gi}
          temp: {medium: local, size: 200Gi}
      plan: {maxNodes: 6, sizes: [large]}
  hugrInit:
    tresor:
      grants: [role:hugr_node]
    door:
      audience: 00000000-0000-0000-0000-00000000a001 # Entra: the nodes' API's client id
      scopes: ["quack:console.hugr.example:443", "quack:hugr.example:9494"]
      grants: [role:hugr-admins]
  groups:
    - name: etl
      spec: {replicas: 2, size: large, identity: {clientID: 00000000-0000-0000-0000-000000000001}}
```

- **`platform.spec`** is the `HugrPlatform`'s spec as written ([Resources](../reference/resources.md)). The chart fills
  `caBundle` and the front's certificate when they are left unset.
- **`platform.spec.node`**: the hugr-node image. The umbrella also pins hugr_node's source and version
  (`extension: {source: hugr, version: …}`, the image's tag), the image's DuckDB (`duckdbVersion`) and the policy
  catalog's schema its build reads and writes (`catalogSchema`, `catalogMinReader`). Change them with the image: an
  upgrade orders the catalog's migration by them ([Upgrade](./upgrade.md)).
- **The console**:
  - `console.dnsNames`, `console.ipAddresses`: the names of its public certificate. `console.issuerRef` names the
    organisation's issuer for them (empty: the platform's internal CA), or `console.secretName` a TLS Secret you bring.
  - `platform.spec.console`: its public client at the IdP (`clientID`) and the audience of each token it asks for
    (`audiences.nodes`, `audiences.tresor`; `audiences.kista` when kista's console is mounted). Without it, the
    operator serves no console.
  - The console is served behind the Service `hugr-platform-console` (https, port 443). Point the installation's
    Ingress or load balancer at it.
- **The front**, the clients' one address:
  - `front.dnsNames`, `front.ipAddresses`, `front.issuerRef`, `front.secretName`: its public certificate, the same way
    as the console's. It is written into the Secret `hugr-front`. Given neither `secretName` nor `issuerRef`, the chart
    issues it from the internal CA and marks it so: the console's Connect page then offers that CA to the clients.
  - `front.address`: the host the clients reach the front by (`{host: hugr.example.org}`), and its ports when an outside
    load balancer's differ from the Service's (`flightPort`, `quackPort`, `tdsPort`). The platform cannot know it; the console's
    Connect page shows it. A loopback host is refused unless `hugrInit.door.allowLoopback`.
  - `platform.spec.front`: `replicas` (2), `serviceType` (`ClusterIP`, or `LoadBalancer` where the clients come from
    outside the cluster), `flightPort` (32010), `quackPort` (9494), `tdsPort` (none: no door for
    [SQL Server's clients](../connect/sql-server.md)). Without it, the operator runs no front. See
    [The front](../connect/front.md).
- **`platform.spec.firstPolicy`**: [The first policy](#the-first-policy-and-the-first-administrator).
- **`platform.spec.sizes`, `platform.spec.plan`**: [Sizing](./requirements.md#sizing).
- **`platform.spec.extensions`**: [The extension store](#the-extension-store).
- **`platform.spec.telemetry`**: where the orchestrator's audit and the front's telemetry go ([Observability](../operations/observability.md)).
- **`hugrInit`**: [hugr-init](#hugr-init) and [the doors' secret](#the-doors-secret).
- **`groups`**: the first node groups, created once at install as post-install hooks, after the operator - whose
  webhook judges a group - is ready. An upgrade never touches them, so a scale made in the console or with `kubectl`
  stays, and they stay when the release goes. Each group's `spec`:
  - `replicas`, `size` (one of the plan's sizes);
  - `identity.clientID`: the group's client at the IdP ([Identity](./identity.md));
  - `doors: {quack: true}` opens the quack door beside Flight, which is always open;
  - `resourceGroup`: the policy's resource group its nodes serve, by default the group's name;
  - `drainSeconds`: how long a stopping node waits for its sessions, 300 by default;
  - `tls`: by default a certificate the csi-driver issues into each pod from the internal CA, for
    `groupCertificateDuration` (`720h`) ([The doors' certificates](#the-doors-certificates)).
- **`admissionPolicies.enabled`**: [The namespace's boundary](#the-namespaces-boundary).

### The platform alone

The chart `hugr-platform` takes the same `platform`, `hugrInit` and `groups` values at the top level. It needs a few
that the umbrella fills from `global`:

- `platform.spec.idp.issuer` and `platform.spec.tresor.host`, both required;
- `hugrInit.enabled: true` (off by default), `hugrInit.tresor.url` (tresor-server's https base) and
  `hugrInit.catalog.host`;
- hugr_node's source. From `charts/hugr-platform/ci/example-values.yaml`, which takes it from a kista channel:

  ```yaml
  platform:
    spec:
      node:
        image: ghcr.io/hugr-lab/hugr-node:v0.6.20
        extension: {source: kista}
      extensions:
        sources:
          - {name: core}
          - {name: community}
          - {name: kista, url: https://kista.kista.svc/hugr/prod}
  ```

  Without a kista, name hugr-node's repository on GitHub Pages as the umbrella does (`charts/hugr/values.yaml`):

  ```yaml
  platform:
    spec:
      node:
        image: ghcr.io/hugr-lab/hugr-node:v0.6.20
        extension: {source: hugr, version: v0.6.20}
      extensions:
        sources:
          - {name: core}
          - {name: community}
          - {name: hugr, url: "https://hugr-lab.github.io/hugr-node/repository"}
  ```

### The CA bundle

The operator writes the CA bundle the nodes trust (their `HUGR_CA_FILE`, which replaces their system roots) and the
front and the console verify the nodes by, into the ConfigMap `hugr-ca-bundle`. It holds:

- the public roots of the operator's image;
- the platform's internal CA;
- the ConfigMaps of the namespace that `caBundle.extra` names, for a private CA of the IdP or a database:

  ```yaml
  caBundle:
    extra: [{name: corp-ca, key: ca.crt}]
  ```

The umbrella fills `caBundle.extra` from the `caCert` values. The internal CA is a self-signed root the chart makes, or
the organisation's own CA, given as a TLS Secret of the namespace (`internalCA.existingSecret`).

## Install

The umbrella, from a checkout of the release's tag:

```sh
helm dependency build charts/hugr
helm upgrade --install hugr charts/hugr -n hugr --create-namespace -f my-values.yaml --wait
```

The platform alone:

```sh
helm upgrade --install hugr oci://ghcr.io/hugr-lab/charts/hugr-platform --version <X.Y.Z> -n hugr \
  --create-namespace -f my-values.yaml --wait
```

`--wait` matters: the first groups are made after the operator, whose webhook judges a group, is ready. The demo gives
the umbrella's install `--timeout 900s`.

What happens, in order:

1. Helm installs the CRDs (`HugrPlatform`, `HugrNodeGroup`) from the chart's `crds/`, unless the cluster already has
   them from another platform's release.
2. The operator starts, with its webhook, the internal CA and its Issuer `hugr-internal`, and the certificates. It
   writes the CA bundle.
3. With the umbrella's own parts, `hugr-init --phase secrets` makes their secrets, once.
4. `hugr-init` runs as a post-install hook: the catalog's database, its secret in tresor, the doors' secret
   ([hugr-init](#hugr-init)).
5. A short-lived Job, `hugr-webhook-wait`, waits until the operator's webhook judges a group: cert-manager may write
   the webhook's CA a moment after the operator is ready. Then the first groups are created, and the operator builds
   their pods.
6. The nodes start once tresor holds the catalog's login (`hugr_policy_catalog`, granted to the groups' identities).
   Until then they exit and Kubernetes restarts them, and the console shows why.
7. One node writes the first policy into the empty catalog, and the administrators sign in to the console.

The chart's notes repeat where things are. To see the groups:

```sh
kubectl -n hugr get hng
```

## hugr-init

`hugrInit` in the values runs the install Job `hugr-init` ahead of the first groups, under a ServiceAccount of its own.
It:

1. makes the policy catalog's database and its login on PostgreSQL, with a generated password that goes to tresor
   only;
2. writes that login into tresor as `hugr_policy_catalog` (`platform.spec.catalog.secret`) and grants its `use` to
   `hugrInit.tresor.grants`: the groups' identities in tresor, `role:…` or `group:…`;
3. deletes the database administrator's one-time Secret (`hugr-init-db-admin`). It may delete that one Secret, by
   name, and nothing else;
4. writes the doors' secret, `hugr_door`, and grants it ([The doors' secret](#the-doors-secret));
5. gives the nodes' principal `use` of every native user, when `hugrInit.tresor.nodesPrincipal` is set.

It logs in to tresor with its projected ServiceAccount token, its audience `hugrInit.tresor.audience`
(`duckdb-secrets`). tresor-server trusts the cluster's ServiceAccount issuer for it and lists it among its
administrators ([tresor-server's configuration](#tresor-servers-configuration)).

A run again (`helm upgrade`) only grants: the database and the secret stay as they are. A principal added to the values
is granted; one removed is not revoked.

The values:

- `hugrInit.tresor.url`: tresor-server's https base (its discovery is `<url>/.well-known/duckdb-secrets`);
- `hugrInit.tresor.grants`: required, the groups' identities;
- `hugrInit.tresor.nodesPrincipal`: the nodes' principal, for native users;
- `hugrInit.catalog`: `host`, `port` (5432), `database` (`hugr`), `login` (`hugr_catalog`), `sslmode`
  (`verify-full`), `adminSecret` (`hugr-init-db-admin`), `adminDatabase` (`postgres`);
- `hugrInit.door`: below.

## The doors' secret

`hugr-init` also writes the doors' secret, `hugr_door`: a quack secret whose token tresor mints for whoever reads it,
for the nodes' audience. The console's SQL page, DBeaver and the CLI pass the platform's quack doors with it, and hold
no credential of their own. The chart requires two values:

- **`hugrInit.door.scopes`**: the doors people reach, `quack:<host>:<port>` each. These are the console's and the
  front's public addresses, which the platform does not know.
- **`hugrInit.door.grants`**: who may use it, `role:…` or `group:…` in tresor. Never the nodes' identities: under a
  delegation a node would mint a person's token, and hugr-init refuses the overlap with `hugrInit.tresor.grants`.

And two more:

- **`hugrInit.door.audience`**: the nodes' audience the reader's token is exchanged for. By default
  `platform.spec.console.audiences.nodes`. On Entra it is required, and it is the nodes' API's client id, a GUID: the
  chart refuses an `api://` URI.
- **`hugrInit.door.allowLoopback`**: a scope's host is in lower case, and a loopback host is refused unless this is set
  (a demo's stand on one machine).

What to know about it:

- **A scope is a prefix.** DuckDB matches a scope as a prefix of the address it looks up, so
  `quack:console.example.org:443` also covers ports 4430-4439 and 44300-44399 of that host, never another host.
- **An existing `hugr_door` is left as it is**, and granted only while it is a `quack` secret within the scopes named.
- **The grants are written again at every run.** Revoke one in the values.
- **tresor mints by an exchange client at the IdP**, and the minted token's `azp` is that client's. So the policy needs
  a client for it ([The first policy](#the-first-policy-and-the-first-administrator)), and the IdP needs the exchange
  set up ([Identity](./identity.md#tresors-exchange-client)).

## The first policy and the first administrator

A platform installed from nothing has an empty policy catalog: no token verifies, and a node whose group the policy
lacks refuses everyone. `platform.spec.firstPolicy` names what one node writes into it: names only, never SQL nor a
secret.

```yaml
platform:
  spec:
    firstPolicy:
      issuer: {name: corp, rolesClaim: roles}   # url: default idp.issuer; audiences: besides the console's
      clients: [{name: tresor, clientID: <the exchange client>}]   # tools' applications besides the console
      services:                                 # optional: services next to the platform, by their ServiceAccounts
        - {name: mcp, namespace: agents, serviceAccount: mcp-server, actFor: [analysts], group: etl}
      administrators: hugr-admins               # the roles claim's value of the platform's administrators
      defaultGroup: etl                         # optional: the resource group of a principal bound to none
```

- **It needs `platform.spec.console`.** The console's client (`console.clientID`, its tokens for
  `console.audiences.nodes`) is always one of its clients.
- **`clients`** lists the other applications whose tokens count: tresor's exchange client (for the doors' secret,
  named `tresor`) and a tool's application, such as DBeaver's.
- **`services`** lists the services that run beside the platform and act for its users: see
  [A service next to the platform](./services.md).
- **What it writes**:
  - the issuer, and a client per application, each accepting only that application's tokens;
  - the role `platform_admin` with the bundles `cluster`, `policy` and `passthrough`, mapped from the `administrators`
    value of the roles claim for each client;
  - a resource group per node group (the default one marked), bound to `platform_admin`.
- **Written once.** A node writes it only into a catalog nobody administers yet, and the mappings come last, so a start
  that stopped part-way is completed by the next one. A later edit of the field changes nothing.
- **One node writes it.** The operator names the one node that prepares an empty catalog; the others wait for it
  ([Upgrade](./upgrade.md#one-node-prepares-the-catalog)).
- **`passthrough` is the break-glass too.** It hands out administration and opens `ACL NATIVE`. Give the
  administrators' value to few.

Then:

1. A person whose roles claim holds the `administrators` value signs in to the console as `platform_admin`
   ([The console](../console.md)).
2. They write the rest of the policy: the roles, the catalogs and the grants, in SQL on any node
   ([duckdb-acl's management SQL](https://hugr-lab.github.io/duckdb-acl/management-sql/)) or on the console's policy
   pages.

Without `firstPolicy`, no token verifies until the catalog holds a policy. A catalog that already has its policy gets a
new client by hand: `CREATE CLIENT … AZP (…)`, then the administrators' `MAP CLAIM … FROM CLIENT`
([duckdb-acl's authentication](https://hugr-lab.github.io/duckdb-acl/authentication/)).

## The doors' certificates

A group's doors need a certificate for `hugr-node-<group>.<namespace>.svc`, named by exactly one of:

- **`tls.csi`**: cert-manager's csi-driver issues each pod its own certificate from the issuer named there. The key is
  made on the pod's node and never written to a Secret. The chart's groups use it by default, from the internal CA.
- **`tls.secretRef`**: a TLS Secret you bring, named `hugr-node-…`.

## The extension store

The extension store is what every node loads its extensions from, and the only place it may.

- **A ReadWriteMany volume.** The chart makes the claim (`extensions.storage`: `size` and `storageClassName`, or
  `existingClaim`). The operator writes it, and each node pod mounts its group's set of it read-only as its only
  extension directory.
- **Sources.** `platform.spec.extensions.sources` lists where the orchestrator fetches from: `core` and `community` by
  name, hugr-node's repository, a kista channel, a mirror. It verifies each file as duckdb's `INSTALL` does, against
  the source's keys, re-signs it with the platform's key and writes it. The nodes need no egress and no credential for
  extensions; the operator needs egress to its sources.
- **A protected source.**
  1. Make a tresor secret of type `http`: `bearer_token`, or `extra_http_headers` for Basic or an API key's header.
  2. Grant its `use` to `role:hugr-orchestrator`.
  3. Name it in the source's `auth`.

  The console's Repositories section does the first two through tresor as the person, or a tresor administrator does
  them by hand. The umbrella's own tresor can seed it (tresor-server's `seed`).
- **The signing key** lives in tresor: a secret of type `hugr_extension_signing` whose key tresor generated and never
  exports, used by the operator's role alone. The umbrella's own tresor seeds `hugr-extension-signing` at the first
  deploy; an external one seeds it as [tresor-server's configuration](#tresor-servers-configuration) shows. The nodes
  trust its public half through a discovery document the operator writes into a ConfigMap, apart from the store's
  volume.
- **Rotating the key.** A new key is listed at once, and signs once every group runs a discovery document with it. The
  console says when an old one may be retired. With a vault (tresor-server's `sign.keys: transit`), rotation is the
  vault's; without one, append a new secret to `platform.spec.extensions.signing`.
- **Sets.** A set only grows. A replacement (a new `hugr_node`, an update, a new key) is a new set, and the groups move
  to it by the rollout, whose target is the node image and the set together.
- **The catalog's extensions.** `platform.spec.catalog.extensions` (for example
  `[{name: postgres_scanner, source: core}]`) fills the catalog's scanner into the store before any node starts.
  Without it, a node resolves the scanner from the catalog secret's type and asks for it at its start.

The defaults, from `charts/hugr-platform/values.yaml`:

```yaml
extensions:
  storage:
    existingClaim: ""
    size: 10Gi
    storageClassName: "" # empty: the cluster's default class, which must offer ReadWriteMany
platform:
  spec:
    extensions:
      sources:
        - {name: core}
        - {name: community}
      #   - {name: kista, url: https://kista.example/hugr/platform, auth: kista-token}  # auth: a tresor http secret
      # signing: [hugr-extension-signing]
      # platforms: [linux_amd64, linux_arm64]
      # httpfs: {source: core}
```

## The umbrella's own parts

`install: {tresor, kista, catalogDatabase}`, all `false` by default, is the one place for what the umbrella runs
itself. A part given both an address and its flag refuses the render. The own parts are light, one replica each:

- **tresor**: its state on SQLite, its key-encryption key in a Secret. It needs `global.idp.nodesPrincipal`, which the
  chart lists among its administrators for the type `acl_user`. A list of admins of your own must keep hugr-init's and
  the nodes' entries; the render checks.
- **kista**: on SQLite, its channel key (RSA-2048) in a Secret. It needs `global.etcdEncryptionAtRest: true`, your
  statement that the cluster encrypts Secrets at rest.
- **the catalog's database**: one PostgreSQL 18 pod.

`hugr-init --phase secrets` makes those secrets once, in each part's namespace (`global.namespaces`: `hugr-tresor`,
`hugr-kista`, `hugr-database`), and never replaces one that exists. Each part also gets a CA of its own there. The
namespaces and their volumes stay when the release goes.

From `charts/hugr/ci/own-values.yaml`, over `example-values.yaml`:

```yaml
install: {tresor: true, kista: true, catalogDatabase: true}
global:
  tresor: {host: ""}
  repository: {prefix: "", own: true}
  database: {host: ""}
  etcdEncryptionAtRest: true
tresor:
  config:
    policy:
      actors:
        - {principal: "client:00000000-0000-0000-0000-000000000001", verbs: [use]}
```

For anything wider - several replicas, a vault or a KMS, another database - install the product by its own recipe and
give its address ([tresor-server in production](./requirements.md#tresor-server-in-production)).

## The namespace's boundary

The namespace is the platform's alone: whoever may create pods in it can run one as a group's ServiceAccount.
`admissionPolicies.enabled: true` (Kubernetes 1.30 or later) installs ValidatingAdmissionPolicies that let a group's
pods, ReplicaSets and Deployment come only from the operator and the cluster's own controllers.

## Verify the signatures

The release workflow signs the image and the chart keylessly. Verify the image:

```sh
cosign verify ghcr.io/hugr-lab/hugr-platform:vX.Y.Z \
  --certificate-identity https://github.com/hugr-lab/hugr-platform/.github/workflows/release.yml@refs/tags/vX.Y.Z \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The chart is signed by the same identity:

```sh
cosign verify ghcr.io/hugr-lab/charts/hugr-platform:X.Y.Z \
  --certificate-identity https://github.com/hugr-lab/hugr-platform/.github/workflows/release.yml@refs/tags/vX.Y.Z \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Without Helm

`config/` is the same operator as kustomize. Bring an `Issuer` named `hugr-platform`, and a `caBundle` ConfigMap holding
the system roots plus its CA: a node's `HUGR_CA_FILE` replaces its roots.

```sh
kubectl create namespace hugr
kubectl apply -k config/default                # the CRDs, the operator, its rights, the webhook, its certificate
kubectl apply -f config/samples/platform.yaml  # a HugrPlatform and a HugrNodeGroup, edited for the cluster
kubectl apply -k config/policy                 # optional (Kubernetes 1.30+): a group's pods only from the operator
```

:::warning
`config/` has not followed the extension store: its operator's Deployment mounts no store volume, and
`config/samples/platform.yaml` has no `spec.extensions`, which the `HugrPlatform` requires, and names an older node
image. It runs no hugr-init either. The chart has all three.
:::
