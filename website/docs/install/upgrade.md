# Upgrade

How a platform moves to its next release. Helm moves the CRDs, the operator and the umbrella's own services; the
operator then moves the nodes in a safe order: the new extension set filled, the policy catalog migrated by one node of
the new build, the groups rolled one after another, pod by pod.

## One release at a time

- **A release pins every part.** The umbrella chart `hugr` at version V pins the platform chart V (the operator's image
  vV, which is also the front and hugr-init), the tresor-server and kista charts, the hugr-node image, its `hugr_node`
  extension's version and its DuckDB (`global.duckdbVersion`). The platform chart alone pins the operator and the node
  image.
- **From V-1 to V.** Skipping a release works only where every window allows it; each release's notes say so.
- **The release notes say what the upgrade does**: the catalog schema it needs, its window and whether a step is strict
  (old nodes stop serving once it is applied), each service's migrations, and the DuckDB change.
- **An upgrade is the administrator's act, and so is a rollback.** The operator never chooses a version, and nothing
  rolls back by itself.

## Before you upgrade

1. Read the release's notes.
2. Back up the policy catalog's database and tresor's state ([Backups](../operations/backups.md)). The umbrella's own
   tresor keeps its state on SQLite on a volume: back that volume up. Its state migrates at the first start of a newer
   tresor-server, and an older one refuses it afterwards.
3. An external tresor-server or kista is upgraded by its own recipe, not by these charts. A rollback of either is not
   supported once its migrations ran: restore from the backup.

## Run the upgrade

The umbrella, from a checkout of the new release's tag, with the values of the install:

```sh
helm dependency build charts/hugr
helm upgrade hugr charts/hugr -n hugr -f my-values.yaml --wait
```

The platform alone:

```sh
helm upgrade hugr oci://ghcr.io/hugr-lab/charts/hugr-platform --version <X.Y.Z> -n hugr -f my-values.yaml --wait
```

What moves, and how:

| Part | Moved by | How |
| --- | --- | --- |
| The CRDs | a pre-upgrade hook | applied from the new operator image before anything else ([The CRDs first](#the-crds-first)) |
| The operator | Helm | rolling, 2 replicas: old and new replicas serve the node API side by side |
| hugr-init | Helm, post-upgrade | it only grants again ([hugr-init](./charts.md#hugr-init)) |
| The umbrella's own tresor and kista | Helm | kista is one replica with `Recreate`: a short gap |
| The front | the operator, after its own upgrade | rolling; a stream longer than its 30 s graceful stop is cut, and the client resumes on another front |
| The policy catalog | one node of the new build | [The catalog](#the-catalog) |
| The nodes | the operator | [The nodes' rollout](#the-nodes-rollout) |

What an upgrade keeps, and what it puts back:

- **The groups stay.** The chart made them once, at install: a scale made in the console or with `kubectl` stays.
- **The platform's spec is the values'.** The `HugrPlatform` is rendered from the values, so a `helm upgrade` puts back
  what they say over an edit made elsewhere. Write a lasting change of the platform's spec into the values.

## The CRDs first

Helm installs the chart's `crds/` at the first install and never upgrades them. So before an upgrade, a pre-upgrade hook
Job of the new release's operator image (`hugr-init --phase crds`) applies the CRDs that image carries, server-side. It
takes the fields over from whoever wrote them: Helm's install, a `kubectl apply`.

- **Within a version the fields only grow.** A CRD that would drop a version the cluster serves or stores is refused
  before anything is applied, and the upgrade stops there. A breaking change is a new API version.
- **Its right** - get and patch of the platform's two CRDs, by name - exists only while the upgrade runs.
- **`crdUpgrade.enabled`** is on by default. With it off, apply the new chart's CRDs yourself first:

  ```sh
  kubectl apply --server-side -f charts/hugr-platform/crds
  ```

## The nodes' rollout

A change of the node image (`platform.spec.node.image`), by a new release or an edit, starts a rollout. The operator
does not move every group at once. It records where it stands in the `HugrPlatform`'s `status.upgrade` and goes
through these phases:

1. **Preconditions.** The target extension set is filled: httpfs, `hugr_node` and the catalog's extensions for the new
   DuckDB, fetched, verified and re-signed for every configured platform (`status.extensions.missing` is empty). The
   set must be of the spec as it stands: a release changes the image and `hugr_node`'s version at once, and the rollout
   waits until the store has made that set. A failure stops here, and no node moves.
2. **Canary.** The first group in order gets the new image. Its first new pod has to become ready before an old one
   drains. When the catalog needs it, this pod migrates the catalog ([The catalog](#the-catalog)).
3. **Groups.** The groups follow one after another, in order. Each group's roll waits for the previous one's to be
   complete and for every new node to report the target build. Within a group, pod by pod, each old node drained.
4. **Complete.**

The order is the default group first (the first policy's, else the one whose nodes report it), then the others by
name. The canary is the first group in that order that runs nodes; groups with no node before it are moved at once.
One group rolls at a time, so the rollout needs one spare node's worth of capacity, not one per group.

A profile's extensions for a new DuckDB version are ensured by the canary at its start. A source that has none for
that version fails the canary, which stops the rollout.

### Watching it

```sh
kubectl -n hugr get hp hugr -o jsonpath='{.status.upgrade}'
kubectl -n hugr get hng
```

`status.upgrade` holds `from`, `to`, `phase` (`Preconditions`, `Canary`, `Groups`, `Complete`, `Blocked`, `Paused`),
the `group` rolling, the groups `moved`, whether the canary migrates (`migrate`), the `reason` it stopped and
`startedAt`. `status.image` and `status.extensionSet` are what every group runs when no rollout is under way. A group's
status counts its live nodes per build and DuckDB release (`builds`).

### When it stops

- **A failure stops the rollout** with the phase `Blocked` and a reason: a pod not ready within the group's deadline, a
  node refusing the catalog, a new node reporting another build or another DuckDB release than the release says (a
  mistyped value in the chart is caught at the canary). Groups already moved stay moved; the rest keep their image.
- **A blocked rollout stays blocked.** After a fix, pause and resume it (`spec.upgrade.paused` true, then false), or set
  another image:

  ```sh
  kubectl -n hugr patch hp hugr --type merge -p '{"spec":{"upgrade":{"paused":true}}}'
  kubectl -n hugr patch hp hugr --type merge -p '{"spec":{"upgrade":{"paused":false}}}'
  ```

- **A new target starts over.** A new image mid-rollout (the old one set back, or another release) starts a rollout to
  it from `status.image`, and every group is rolled to it in order.

## The catalog

The operator compares the catalog's schema, as the nodes report it, with the new build's (`catalogSchema` and
`catalogMinReader` in `platform.spec.node`, which the release sets with the image):

- **The same schema:** nothing to migrate.
- **A newer schema inside the old build's window:** the canary's new pod migrates the catalog (`acl_migrate_catalog`)
  with the login it already holds, then serves. No other node migrates. Old nodes keep serving, read-only: their policy
  writes are refused until they move.
- **A strict step**, past the old nodes' window, needs `spec.upgrade.allowCatalogDowntime: true`. Without it the rollout
  is `Blocked` before any node moves. Set it with the release's values, or on the blocked rollout, and then pause and
  resume it. Once the catalog is migrated, the old nodes stop serving at their next check until they move too. It is a
  stated outage, written in the resource's history, never a surprise. An upgrade from the charts' v0.2.0 is such a step.

### One node prepares the catalog

Exactly one node prepares the catalog: it initializes an empty one at the first install, or migrates an older one at
an upgrade. Every other node waits for it before it opens the catalog.

- **The choice.** The first pod that asks for its bootstrap document while the catalog needs preparing takes a
  Kubernetes Lease of the platform, `hugr-catalog-<platform>`. Its document alone says `initialize` (or `migrate`),
  and it alone writes the first policy. At an upgrade, it is a pod of the canary group made from the new image.
- **The others wait.** A pod that asks meanwhile is answered `503` with `Retry-After: 10` and the sentence "the catalog
  is being prepared by `<pod>`". It asks again after that delay, for up to 10 minutes, not ready meanwhile, and does
  not exit; after that it exits. A pod of the new build outside the canary group - a scale-up, the autoscaler, a
  restart - waits for the canary the same way.
- **The end.** When the preparer reports the catalog made, or at the release's schema, the Lease is released, and the
  next bootstrap of every other pod is served. It is released too when the rollout moves to another release under a
  preparer that already serves.
- **A preparer that dies** stops renewing the Lease. After it lapses (180 s), the next pod that asks takes it over. acl's
  initialization and migration are idempotent, so a second preparer finishes what the first left.

This needs a node built with hugr-node's spec 059 (hugr-node v0.6.3 or later). A release that does not say its schema
keeps the canary's rule alone: the canary group's new pods migrate, and nobody waits.

## Rolling back

- **The node image:** set the old image back. That is a rollout like any other. It is possible while the catalog is
  still inside the old build's window; otherwise the operator refuses it, naming the catalog's schema.
- **The operator:** `helm rollback`. The CRDs only grew, so the old operator reads them.
- **tresor-server and kista:** not supported once their migrations ran. Restore from the backup, as each product
  documents.
