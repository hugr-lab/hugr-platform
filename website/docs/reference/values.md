# Chart values

The platform has two Helm charts. Each chart's `values.yaml` documents every value in its comments: read the file of
the release you install. This page lists the top-level keys and what each configures. The values hold no credential.

| chart | what it installs | values |
| --- | --- | --- |
| `hugr-platform` | the platform in one namespace: the operator, its webhook, the internal CA, the `HugrPlatform` and the first node groups | [`charts/hugr-platform/values.yaml`](https://github.com/hugr-lab/hugr-platform/blob/main/charts/hugr-platform/values.yaml) |
| `hugr` (the umbrella) | `hugr-platform`, wired to tresor-server, kista and the catalog's PostgreSQL by their addresses, or running light ones of its own | [`charts/hugr/values.yaml`](https://github.com/hugr-lab/hugr-platform/blob/main/charts/hugr/values.yaml) |

Whole examples, which CI lints and renders:

- [`charts/hugr-platform/ci/example-values.yaml`](https://github.com/hugr-lab/hugr-platform/blob/main/charts/hugr-platform/ci/example-values.yaml);
- [`charts/hugr/ci/example-values.yaml`](https://github.com/hugr-lab/hugr-platform/blob/main/charts/hugr/ci/example-values.yaml),
  every part given by its address;
- [`charts/hugr/ci/own-values.yaml`](https://github.com/hugr-lab/hugr-platform/blob/main/charts/hugr/ci/own-values.yaml),
  every part run by the umbrella.

The links point at `main`. For an installed release, read the files at its tag (`vX.Y.Z`). How to choose and fill
the values is in [Installing the charts](../install/charts.md).

## hugr-platform

| key | what it configures |
| --- | --- |
| `operator` | The operator's image (the tag defaults to the chart's `appVersion`), its replicas (2) and resources, and `tresor.audience`: the audience of the token the operator presents to tresor, the cluster issuer's in tresor-server's configuration. |
| `extensions` | The extension store's ReadWriteMany volume: `storage.size`, `storage.storageClassName`, or `storage.existingClaim`. |
| `internalCA` | The platform's internal CA and its Issuer `hugr-internal`, which issue the operator's and the doors' certificates: `existingSecret` to bring the organisation's own CA, or the chart makes a self-signed root of `duration`. |
| `caBundle` | `extra`: ConfigMaps of the namespace (an IdP's or a database's private CA) the operator adds to the CA bundle `hugr-ca-bundle`, which the nodes, the front and the console trust. |
| `console` | The console's public certificate: `dnsNames`, `ipAddresses`, `issuerRef` (empty: the internal CA), or `secretName` for a TLS Secret you bring. `enabled` (on by default) makes the console's Service, `hugr-platform-console`, and its certificate. |
| `front` | The front's public certificate, the same way as `console`. |
| `admissionPolicies` | `enabled`: the ValidatingAdmissionPolicies that let a group's pods come only from the operator's chain (Kubernetes 1.30 or later). Off by default. |
| `platform` | The `HugrPlatform`: its `name` and its `spec` as written (see [Resources](./resources.md#hugrplatform-spec)). The chart fills `caBundle` and the front's certificate when they are left unset. |
| `hugrInit` | The install Job `hugr-init`: the policy catalog's database and login (`catalog`), the login written into tresor and granted to the groups' identities (`tresor`), the nodes' principal for native users (`tresor.nodesPrincipal`), and the doors' secret (`door`: its `scopes` and `grants` are required). Off by default in this chart; the umbrella turns it on. |
| `crdUpgrade` | A pre-upgrade hook Job that applies the new release's CRDs, server-side. On by default. |
| `groups` | The first node groups, each a `name` and a `spec`. Created once, at install; an upgrade never touches them, so a change made in the console or with `kubectl` stays. |
| `groupCertificateDuration` | The life of the first groups' doors' certificates, which the csi-driver issues from the internal CA. Default `720h`. |

## hugr (the umbrella)

| key | what it configures |
| --- | --- |
| `install` | What the umbrella runs itself: `tresor`, `kista`, `catalogDatabase`, all `false` by default. A part given both an address under `global` and its flag refuses the render, and so does tresor or the catalog's database given neither. |
| `global.namespaces` | The namespaces of the umbrella's own parts (`hugr-tresor`, `hugr-kista`, `hugr-database`). They and their volumes stay when the release goes. |
| `global.tresor` | An external tresor-server: `host` (`host:port`) and `caCert` (its CA, when private). |
| `global.repository` | An external kista (optional): `prefix`, the https prefix of the platform's channel, and `caCert`. Empty, the platform has no kista. |
| `global.database` | The policy catalog's PostgreSQL server (18 or later): `host`, `port`, `sslmode`, the administrator's one-time Secret (`adminSecret`, default `hugr-init-db-admin`), `adminDatabase`, `caCert`. |
| `global.idp` | The organisation's IdP: `issuer` (required), `caCert`, the claims and audience tresor reads (`tresorAudience`, `tresorRolesClaim`, `tresorGroupsClaim`, `tresorServiceClaim` with `tresorServiceEquals` and `tresorServiceClientClaim`), the nodes' `tresorScope`, `sessionsAudience` (Entra: the nodes' API's client id, for the user's own secrets), and `nodesPrincipal`, the nodes' principal in tresor for native users. |
| `global.clusterIssuer` | The cluster's ServiceAccount issuer: `url` (required; `kubectl get --raw /.well-known/openid-configuration` gives it) and `private` (true for the API server's own issuer, false for a public one such as AKS, EKS or GKE). hugr-init, and the [services next to the platform](../install/services.md), prove themselves with its tokens. |
| `global.etcdEncryptionAtRest` | The installer's statement that the cluster encrypts Secrets at rest. An own kista requires it. |
| `global.duckdbVersion` | The node's DuckDB version, `v2.0.1` by default. It changes together with the node image. |
| `hugr-platform` | The platform chart's values, as [above](#hugr-platform). The umbrella sets the node image and its `hugr_node` extension, the extension sources (`core`, `community`, `hugr`, and kista when there is one), the CA bundle's extra entries and `hugrInit`. Among what you give here: `hugrInit.tresor.grants`, `hugrInit.door.scopes` and `hugrInit.door.grants`, the sizes, the plan and the groups. |
| `tresor` | The umbrella's own tresor-server (`install.tresor`): that chart's values. One replica on SQLite; more is refused. Its configuration lists hugr-init, the nodes' principal for native users and the operator's role. See tresor-server's [Kubernetes](https://hugr-lab.github.io/tresor-server/kubernetes/) page. |
| `kista` | The umbrella's own kista (`install.kista`): that chart's values. One replica on SQLite, its channel key in a Secret. |
| `catalogDatabase` | The umbrella's own PostgreSQL 18 (`install.catalogDatabase`): `image`, `storage`, `resources`. |
| `secrets` | The resources of `hugr-init`'s secrets phase, which makes the own parts' secrets once. |

The tresor-server and kista charts the umbrella runs are pinned by version in
[`charts/hugr/Chart.yaml`](https://github.com/hugr-lab/hugr-platform/blob/main/charts/hugr/Chart.yaml). For a
tresor-server, kista or database wider than the umbrella's light ones, install the product by its own recipe and give
its address under `global`.
