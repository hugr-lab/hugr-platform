# Backups

The platform keeps its lasting state in two places: the policy catalog's database and tresor's store. Back up both.
The rest is rebuilt from them, from the extension sources, or from Kubernetes.

| what | holds | back it up |
| --- | --- | --- |
| the policy catalog's database | the policy, the cluster profile, the resource groups | yes, as a PostgreSQL database |
| tresor's store and its key | every credential: the catalog's login, the doors' secret, the sources' secrets, the extension store's signing key, the native users | yes, by tresor-server's own procedure |
| the extension store | the extensions the nodes load | no: it is filled again from its sources |
| the operator | nothing: it has no database | no |
| a node pod | nothing: its home and spill volumes are emptyDirs, and it keeps no secret on its disk | no |

## The policy catalog

The policy catalog is a PostgreSQL database. `hugr-init` creates it on `hugrInit.catalog.host`, named by
`hugrInit.catalog.database` (default `hugr`), with the schema `acl` (`spec.catalog.schema`). It holds everything the
administrators wrote with SQL: the policy, the cluster profile with its sources and scripts, and the resource groups.

- **Back it up as the database it is** (`pg_dump`, or the managed service's backups). Keep the two `meta` rows: see
  duckdb-acl's [Backing up and moving a catalog](https://hugr-lab.github.io/duckdb-acl/policy-catalog/#backing-up-and-moving-a-catalog).
- **With the umbrella's own database** (`install.catalogDatabase`), the catalog runs in one PostgreSQL 18 pod with a
  volume, in the namespace `global.namespaces.database` (`hugr-database`). The namespace and its volume stay when the
  release goes. For anything wider, run a server of your own and give its address (`global.database.host`).
- **Before an upgrade.** An upgrade may migrate the catalog to a newer schema, through one node of the new build. An
  older node image is refused once the catalog is past its window: see [Upgrading](../install/upgrade.md).

### When the catalog does not answer

A node goes on with the rights it holds in memory; a statement that needs more of the policy than that fails. Once a node
is told of a policy write it cannot read, it goes on for one more minute and then refuses every user's statement until
the catalog answers, so a revoked right works for that minute at most. Plan the database's failover and
maintenance to end within the minute, or change it with `acl_policy_max_staleness` (seconds) in the cluster profile. See
duckdb-acl's [Policy catalog](https://hugr-lab.github.io/duckdb-acl/policy-catalog/#staleness-policy_version-and-acl_version_check_interval).

### After a restore

The nodes learn of policy writes through the orchestrator's notices, which count from the versions the nodes report.
When the catalog is replaced by one whose policy versions are lower, delete the notices' ConfigMap:

```sh
kubectl -n hugr delete configmap hugr-policy-notices-hugr   # hugr-policy-notices-<platform>
```

Until then the nodes read the catalog at every check, which is correct but costs reads. The next policy write makes
the ConfigMap again. See [The policy notices](../concepts.md#the-policy-notices).

## tresor's store

tresor-server holds every credential of the platform. Its database holds everything but its key-encryption key (KEK),
and without the KEK its material does not open: keep the KEK as carefully as the backups, and apart from them. What to
keep, a restore and its checks are tresor-server's
[Backup and restore](https://hugr-lab.github.io/tresor-server/administration/backup-restore/).

- **The extension store's signing key** is a tresor secret (`hugr-extension-signing`). Without a vault, tresor keeps
  the key sealed in the secret's own row, so tresor's backup holds it. With a vault (`sign.keys: transit`), the key is
  the vault's, and the vault's own backup keeps it.
- **With the umbrella's own tresor** (`install.tresor`), its state is SQLite on a volume and its KEK is the Secret
  `tresor-kek`, both in the namespace `global.namespaces.tresor` (`hugr-tresor`). Back up the volume before an
  upgrade: its state migrates at the first start, and an older tresor-server refuses it afterwards.
- **A tresor of its own recipe**, as a production installation runs it, keeps its state in PostgreSQL, SQL Server or
  the Kubernetes store and its KEK in a vault or a KMS. Back it up as tresor-server's page says.

## What is rebuilt

- **The extension store** is filled again from its sources (`spec.extensions.sources`). Its volume is kept when the
  release goes, so a set in use is not taken from running nodes. The nodes' trust in it is a discovery document the
  operator writes into a ConfigMap, apart from the volume, from the signing key in tresor.
- **The operator** keeps no database. Its state is the `HugrPlatform` and the `HugrNodeGroup`s, and the Leases the
  nodes' heartbeats renew. The policy notices' ConfigMap starts again from its first notice when it is deleted.
- **The node pods** hold nothing to keep: their home and spill volumes are emptyDirs, and every credential comes from
  tresor when it is used.

The `HugrPlatform` and the `HugrNodeGroup`s live in the cluster. The chart creates the first groups once, at install,
and an upgrade never touches them: a group made or changed in the console or with `kubectl` is in the cluster only, not
in your values.
