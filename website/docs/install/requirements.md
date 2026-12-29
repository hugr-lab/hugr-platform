# Requirements

What the cluster and the organisation provide before the platform installs, and what to size. Each item says what the
platform uses it for. [Install with the charts](./charts.md) installs the platform onto them, and
[Identity](./identity.md) sets up the IdP.

## Kubernetes

- **Kubernetes 1.29 or later.** Both charts require it (`kubeVersion: ">=1.29.0-0"`). The optional admission policies
  (`admissionPolicies.enabled`) need 1.30 or later.
- **Helm 3.14 or later, or Helm 4.** Without Helm, `config/` installs the operator with kustomize
  ([Without Helm](./charts.md#without-helm)).
- **One namespace per platform, the platform's alone.** Whoever may create pods in it can run one as a group's
  ServiceAccount, and so act as that group. Several platforms in one cluster share only the CRDs, at one version.
- **Linux nodes, amd64 or arm64.** The operator's and hugr-node's images are published for both, and the extension
  store fills both by default (`spec.extensions.platforms`).
- **The ServiceAccount issuer's discovery.** hugr-init and the operator log in to tresor-server with projected
  ServiceAccount tokens, and the nodes log in to the IdP the same way. So tresor-server and the IdP trust the cluster's
  ServiceAccount issuer. Its URL is the `issuer` this command prints:

  ```sh
  kubectl get --raw /.well-known/openid-configuration
  ```

  - A managed cluster's issuer is public: AKS (created with `--enable-oidc-issuer`), EKS, GKE.
  - A private one, the API server's own (kind, a self-managed cluster), is read with a ServiceAccount token. tresor-server
    and Keycloak read it through the ClusterRole `system:service-account-issuer-discovery`, which Kubernetes binds to
    every ServiceAccount by default. A cluster that removed that binding needs one for them.
- **ReadWriteMany storage** for the extension store: NFS, CephFS, EFS, Azure Files or Filestore. The operator writes the
  volume, and every node pod mounts its group's set of it read-only. A cluster without ReadWriteMany is not served.
- **Egress for the operator** to the extension sources it fetches from. By default these are duckdb's `core` and
  `community` repositories, and with the umbrella chart `hugr` also hugr-lab's extension repository
  (`https://extensions.hugr-lab.com/stable`).
  The nodes need no egress and no credential for extensions. An air-gapped cluster mirrors that repository, or runs its
  own kista, and names that source instead.

## cert-manager and its csi-driver

The chart needs both in the cluster before it installs:

- **cert-manager** issues the operator's certificate, and the console's and the front's public certificates, from the
  platform's internal CA or from the organisation's issuer.
- **Its csi-driver** issues each node pod the certificate of its doors. The key is made on the pod's node and never
  written to a Secret.

The demo installs them at these versions, from `test/demo/lib/platform.sh`:

```sh
helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager --version v1.21.2 \
  -n cert-manager --create-namespace --set crds.enabled=true --wait
helm upgrade --install cert-manager-csi-driver oci://quay.io/jetstack/charts/cert-manager-csi-driver \
  --version v0.16.0 -n cert-manager --wait
```

## PostgreSQL for the policy catalog

The policy catalog holds the policy, the cluster profile and the resource groups. Every node reads it.

- **PostgreSQL 18 or later.** hugr-init refuses an older server before it makes anything.
- **An administrator's login, given once.** hugr-init makes the catalog's database and its login with it. You put it
  in a Secret of the platform's namespace, `hugr-init-db-admin` (keys `username` and `password`), and hugr-init deletes
  the Secret after use. A managed server's administrator is enough: the database stays the administrator's, and the
  catalog's login gets `CONNECT, CREATE, TEMPORARY` on it.
- **No password at rest.** hugr-init generates the catalog login's password and writes it into tresor only. The server
  gets the password's SCRAM-SHA-256 verifier, never the password.
- **TLS.** hugr-init and the nodes connect with `sslmode=verify-full` by default, against the platform's CA bundle. A
  server with a private CA gives that CA to the bundle ([The CA bundle](./charts.md#the-ca-bundle)).
- **Connections.** Every node keeps a pool of connections to the catalog. Size `max_connections` for it
  ([Sizing](#sizing)).

For trying the platform, the umbrella chart can run one PostgreSQL 18 pod of its own for the catalog
(`install.catalogDatabase`, [The umbrella's own parts](./charts.md#the-umbrellas-own-parts)).

## An identity provider

Keycloak or Microsoft Entra ID, at an https issuer. It issues:

- people's tokens: the console's, DBeaver's and the other tools';
- each node group's workload identity: the group's ServiceAccount token, federated into the IdP, with no secret;
- the tokens tresor-server exchanges for the doors' secret and for the nodes' sessions.

[Identity](./identity.md) sets each of them up.

## tresor-server

The platform keeps every credential in tresor-server: the policy catalog's login, the doors' secret, the extension
store's signing key, a protected source's credential, the native users. A platform always has tresor.

- **Version: 0.11.0 or later.** The extension store's signing key uses tresor-server's `sign` operation and its seeded
  secrets, both in 0.11.0. Under a node's delegation for a session, tresor-server passes on only the user's own rights
  from 0.10.1 on. The umbrella chart pins tresor-server's chart 0.11.4 (`charts/hugr/Chart.yaml`).
- **The nodes depend on it.** Every node reads its catalog's login from tresor when it starts, and revokes its
  sessions' delegation grants there when it stops. While tresor cannot answer, a node does not start, and the grants
  of a node that stops are left to expire with their ttl (tresor logs `session_grant` errors with the detail
  `revoked`).
- **Which one:**
  - tresor-server installed by its own chart (`oci://ghcr.io/hugr-lab/charts/tresor-server`, the version the umbrella
    pins), given to the platform by its address (`global.tresor.host`). This is the one for production.
  - Or the umbrella's own (`install.tresor`): one replica on SQLite, its key-encryption key in a Secret of its
    namespace. SQLite takes one writer, so the chart refuses more replicas (`tresor.replicas`).

### tresor-server in production

The demo installs tresor-server by its own chart (`tresor_values` in `test/demo/lib/services.sh`). That shape is the
one to start from:

- **`replicas: 2` or more.** Any replica answers any request. tresor-server's PodDisruptionBudget (`pdb`,
  `minAvailable: 1`, on with more than one replica) keeps one through a node's drain and an upgrade.
- **Its state in PostgreSQL**, SQL Server or the Kubernetes store (`config.state`). Log it in by the cloud's IAM
  (`auth: entra | aws | gcp`) or a vault lease where you can, by a password from a file otherwise (the demo's).
- **Its key-encryption key in a vault or a KMS** (`config.keys`: Vault transit, Azure Key Vault, AWS or GCP KMS), not a
  local Secret.
- **Its issuers, `policy.admins` and `policy.actors`** as [tresor-server's configuration](./charts.md#tresor-servers-configuration)
  lists them: hugr-init's entry, the nodes' entry for native users, the nodes' actor rule.

tresor-server's own site documents each of these: [its Kubernetes page](https://hugr-lab.github.io/tresor-server/kubernetes/)
and [its configuration](https://hugr-lab.github.io/tresor-server/configuration/).

## kista (optional)

kista, the extension repository, is optional. `hugr_node` comes from hugr-lab's extension repository, and
`core` and `community` from duckdb's.

- **With a kista of your own**, its channel is one more extension source for the orchestrator, and the console mounts
  kista's own console. Give the channel's https prefix, `<kista>/<tenant>/<channel>`, as `global.repository.prefix`.
- **The umbrella's own kista** (`install.kista`) keeps its channel key in a Secret. It requires
  `global.etcdEncryptionAtRest: true`: your statement that the cluster encrypts Secrets at rest.

## Sizing

### What to size

- **The nodes.** A size (`platform.spec.sizes.<name>`) sets each node's container resources, and the node sizes its
  engine from them:
  - **memory:** DuckDB's `memory_limit` is 90% of the container's memory limit less 2.5 GiB, for what a node holds
    outside DuckDB's pool: 4.7 GiB of 8, 6.5 of 10, 11.9 of 16. It is never under half of the limit, nor over 80% (from
    25 GiB up). Give a node with a large catalog at least 8 GiB;
  - **threads:** the CPU request in whole cores, or the size's `threads` (1 to 1024). A node waits on its sources more
    than it computes, so a size may give it more threads than cores;
  - **no CPU limit:** a size sets none, since a limit would only throttle;
  - **the spill volume, `temp`:** where a node writes what does not fit its memory; see
    [the disk for the spill](#the-disk-for-the-spill);
  - **placement:** `scheduling` (`nodeSelector`, `tolerations`, `affinity`).
- **The plan.** `platform.spec.plan` is what the operator will run: `maxNodes` over every group of the namespace, and
  the sizes allowed.
- **The policy catalog's connections.** Every node keeps a pool of connections to the catalog: 10 to 18 at rest, more
  under load. In the load test six nodes ran out of PostgreSQL's default `max_connections = 100`, and statements whose
  policy read needed a new connection failed (`the node cannot decide now`). The demo runs its server at 400. Size it at
  nodes × pool, plus the connections of tresor-server and kista when they share the server.
- **The operator.** It holds an extension in memory while it verifies and re-signs it. Its chart's memory limit is
  `1Gi` (`operator.resources`).
- **The extension store.** `10Gi` by default (`extensions.storage.size`). A set only grows, and a replacement (a new
  `hugr_node`, an update, a new key) makes a new set beside it until no group runs the old one.

From `charts/hugr-platform/ci/example-values.yaml`:

```yaml
platform:
  spec:
    sizes:
      large:
        resources:
          requests: {cpu: "8", memory: 32Gi}
          limits: {memory: 32Gi}
        temp: {medium: local, size: 200Gi}
    plan: {maxNodes: 6, sizes: [large]}
```

### What has been measured

The load test (spec 020) has run on minikube on one arm64 laptop, with every source and both groups on that machine.
Its numbers are a laptop's, not a benchmark. A run on AKS for a baseline is still to come.

- About 58 thousand statements in 5 minutes (40 readers, 2 other clients, 2 ETL users), each answered as its query
  class expects, with a p95 latency of 0.4 to 1.9 s.
- A group scaled to zero (`etl`) had a ready node about 30 s after its first statement, and was back at zero about 3
  minutes after the load ended.

### The network

Every result a client reads crosses the network twice: from its node to the front, and from the front to the client. A
group that serves large results is limited by the front's machine before its own.

- **Choose the machine by its baseline bandwidth, not by its "up to".** Clouds let small machines go faster for a while,
  then hold them to the baseline. On AWS an `m7i.xlarge` is "up to 12.5 Gbit/s" with a baseline of 1.562, an
  `m7i.2xlarge` has 3.125 and an `m7i.4xlarge` 6.25 ([AWS's table](https://docs.aws.amazon.com/ec2/latest/instancetypes/gp.html)).
- **Keep the policy catalog's PostgreSQL off the front's machine.** Every node reads the policy from it, a few round trips
  for each decision it has not cached. In a load run on EKS both replicas of the front and the catalog's PostgreSQL
  shared one `m7i.xlarge`. Large results went through at 2.5 Gbit/s until the machine was held to about 1.55, and with them the
  policy's reads: from 25 ms to 110-190 ms each, for every node and every client, with CPU to spare everywhere.
  - A managed PostgreSQL is off it already.
  - For one in the cluster, give its pod a pool of machines of its own, with a taint only that pod tolerates. The front
    then cannot land there.
- **Give the front's replicas different machines.** Two on one machine share its bandwidth. `spec.front` has no placement
  of its own; set it on the front's Deployment, with `kubectl` or in your cluster's console. The operator writes only its
  own fields there, so the placement stays through its changes and upgrades. It goes with the Deployment: set it again
  after `spec.front` was removed and put back.

  ```sh
  # each replica on a machine of its own where there is one, and all of them on the machines labelled pool=front
  kubectl -n hugr patch deployment hugr-front --type strategic -p '
  spec:
    template:
      spec:
        nodeSelector: {pool: front}
        affinity:
          podAntiAffinity:
            preferredDuringSchedulingIgnoredDuringExecution:
              - weight: 100
                podAffinityTerm:
                  topologyKey: kubernetes.io/hostname
                  labelSelector: {matchLabels: {app.kubernetes.io/component: front}}'
  kubectl -n hugr get pods -o wide | grep hugr-front
  ```

  The patch rolls the front: do it when a reconnect of its clients is no harm. Leave out `nodeSelector` if the front has
  no machines of its own.

- **How it shows.** Policy reads (`acl.policy.read_us`) and large fetches slow down on all nodes at once while the nodes'
  CPU falls, and `hugr.front.bytes` stays flat at one level. On AWS the machine counts it: `bw_out_allowance_exceeded` and
  `bw_in_allowance_exceeded` in `ethtool -S <interface>` grow.

### The disk for the spill

A statement that needs more memory than the node has - a large sort, join or aggregation - writes the rest to disk and
goes on. DuckDB calls this place `temp_directory`. In the platform it is the size's `temp`:

```yaml
temp: {medium: local, size: 200Gi}
```

- **What it is:** an `emptyDir` on the disk that holds the kubelet's directory, up to `size`. It is empty at a pod's start
  and goes with the pod.
- **What the node does with it:** the platform sets `temp_directory` to the volume, and `max_temp_directory_size` to 90% of
  `size` unless the policy's profile sets a smaller one. `temp_directory` itself is not a profile's to change.
- **How much:** several times the node's memory for a group that transforms data (ETL, dbt), about its memory for a BI group.
  A statement that fills it fails; the node goes on.
- **How fast:** give the nodes a pool of VMs with a **local NVMe disk**. On a network disk a spilling statement waits for the
  disk, and slows whatever else on the VM uses it.

The local disk alone is not enough: the kubelet's directory has to be on it.

| Cluster | VMs | The pool |
| --- | --- | --- |
| AKS | a size with a local NVMe disk, such as `Standard_D4ds_v6` (220 GiB); a size without the `d` has none | an ephemeral OS disk: `--node-osdisk-type Ephemeral --node-osdisk-size 200`. The OS disk is then on the NVMe disk, and the kubelet's directory with it |
| GKE | a machine type with Local SSD | `--ephemeral-storage-local-ssd` |
| EKS | an instance type with an instance store, such as `m6id` | the nodes' `NodeConfig`: `spec.instance.localStorage.strategy: RAID0` |

Keep `size` under what the pool's VM leaves free: images and logs share that disk. Then check where the volume is, with a
pod of the same `nodeSelector` that mounts an `emptyDir` at `/spill`:

```sh
# the disk under the volume
d=$(readlink -f /sys/dev/block/$(awk '$5 == "/spill" {print $3}' /proc/self/mountinfo))
while [ "$d" != / ] && [ ! -f "$d/device/model" ]; do d=$(dirname "$d"); done; cat "$d/device/model"
# its speed, past the page cache
dd if=/dev/zero of=/spill/f bs=1M count=4096 oflag=direct
```

The device's name is no proof: Azure's v6 sizes attach network disks as `/dev/nvme...` too. There the model of a local disk
is `Microsoft NVMe Direct Disk`, and of a network one `MSFT NVMe Accelerator`.

The console's fleet page shows each node's spill, and a group can grow by it
(`scaling.scaleUp.tempUsed`, [Scaling](../operations/scaling.md)).
