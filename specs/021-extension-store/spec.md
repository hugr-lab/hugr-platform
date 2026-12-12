# Spec 021: the platform's extension store - a node loads only what the orchestrator verified and signed

- **Status**: implemented (2026-12-12; accepted 2026-12-11)
- **Date**: 2026-12-11

## Summary

A node installs nothing by itself. The orchestrator keeps the platform's **extension store**: a shared volume in
duckdb's own extension-directory layout. Every node pod mounts it **read-only** as its only extension directory, so
the node's `INSTALL` copies nothing and its `LOAD` reads the store's file.

The orchestrator fills the store from **sources**: external repositories the platform's configuration names (duckdb's
`core` and `community`, a kista channel, a mirror), with the authentication each needs. It fetches an extension once,
verifies its signature as duckdb would against that source's keys, **re-signs** it with the platform's own key, and
writes it into the store.

The nodes trust that one key, through the platform repository's discovery document mounted beside the store. What runs
on a node is what the orchestrator admitted (the owner, 2026-12-11: "a question of trust in the code that runs on the
nodes").

This replaces the previous draft's boot image. hugr-node spec 055's boot folder becomes the store.

## Problem

- **Every node fetches for itself.** Since hugr-node 054/055 a node installs its catalog's scanner and its profile's
  extensions from `core`, `community` or the repositories its pod names. That costs:
  - egress from every node;
  - each node's own copy;
  - a "latest" that differs between nodes started at different times;
  - the credentials of a protected repository on every node.
- **The nodes' trust is the union of every repository they create.** Each repository's keys are trusted for anything
  it serves.
- **A node needs its boot folder** (055: httpfs and `hugr_node`). The operator gives none, and a folder per pod is a
  copy per pod.
- **The upgrade (spec 008) is keyed on the node image.** Under 055 a new `hugr_node` is no longer a new image. Its
  repository check also looks for the catalog's scanner in kista, which since 054 is no longer there.
- **The console requires a VERSION.** It requires one for an extension item, but an item from `core` or `community`
  names none.

## Design

The owner's model, 2026-12-11:
- the nodes install only what the platform allows;
- the orchestrator keeps a repository for the nodes alone;
- sources are external, and the console or the configuration allows them explicitly;
- a volume with the extensions in duckdb's layout is mounted to every node, beside a discovery folder;
- an `INSTALL` on a node copies nothing;
- the orchestrator fetches once, checks the signature as duckdb does, and re-signs with its own key;
- which extensions may be installed at all is kista's to restrict: its channel is connected as a source;
- an install names its source explicitly, as the boot does now.

### What duckdb v2.0.1 does

Read in its source, and checked on 2026-12-11 on its own CLI (the node image of hugr-node 055, linux_arm64, no
network):
- **Extension directories.** `extension_directories` is a list. `INSTALL` writes into the first; `LOAD` looks in each
  in turn.
- **Layout.** An extension from a user-provided repository `r` lives at
  `<dir>/<duckdb>/<platform>/repositories/r/<name>.duckdb_extension`, with a `.info` beside it. The `.info` records:
  - the repository's prefix and name;
  - the version from the file's footer;
  - the signing key's fingerprint.
- **INSTALL of an installed file is a no-op.** When the file is present and its `.info` names the same repository
  prefix, nothing is read or written. A directory that already exists is not created again.
- **LOAD verifies the signature.** `LOAD x FROM r` checks the file against `r`'s keys. Those keys are pinned when `r`
  is created (`CREATE EXTENSION REPOSITORY r WITH PREFIX '<folder>'`, from
  `<folder>/.well-known/duckdb-extension-repo.json`). The `.info`'s version must match the footer. A bare `LOAD x`
  never finds a user-provided repository's file.
- **The check, store read-only, its repository a discovery document only:**
  - `INSTALL x FROM r` followed by `LOAD x FROM r` loads httpfs and `hugr_node`;
  - an extension absent from the store is refused, and `FORCE INSTALL` is refused;
  - `INSTALL postgres_scanner FROM core` with egress is refused: "Read-only file system";
  - a discovery document naming another key: "signature is either missing or invalid".

### Sources

`spec.extensions.sources` is an ordered list.
- **Fields of an entry:**
  - `name`: a plain name;
  - `url`: https only;
  - `keys`: `discovery` (the default) reads the source's own `.well-known/duckdb-extension-repo.json`, each time the
    orchestrator fetches from it; `core` or `community` use duckdb's keys of that name at the pinned duckdb version
    (for a mirror of duckdb's repositories);
  - `auth`: optional, the name of a **secret in tresor**, of duckdb's own type `http` (the owner, 2026-12-11:
    through tresor). Its parameters are the request's:
    - `bearer_token` is sent as `Authorization: Bearer`;
    - `extra_http_headers` carries Basic (`Authorization: Basic …`) or an API key in a header of its name. The secret
      lists that key in its `redact_keys`, so tresor never shows its values.
- **`core` and `community`** are known by name: duckdb's URLs (fetched over https) and keys. They are available only
  when listed. The
  chart's default lists both. An entry named `core` with a `url` re-points it to a mirror.
- **TLS.** Fetches use the platform's CA bundle (`spec.caBundle`, which holds the system roots).
- **How the orchestrator reads the credentials.**
  - The operator logs in to tresor with its own projected ServiceAccount token, as hugr-init does: sent as
    `Authorization: Bearer`, with no exchange, its audience the cluster issuer's in tresor's `config.issuers`. tresor
    already trusts that issuer.
  - tresor grants `use` to roles and groups, never to a client (tresor specs/009). So the operator gets a role
    of its own, `hugr-orchestrator` (`spec.operator.tresorRole`), through the cluster issuer's `role_rules`.
    The rule names the operator's ServiceAccount by its exact subject, `system:serviceaccount:<ns>:<sa>`.
  - The role is the orchestrator's for every tresor secret it reads: a source's auth here, and its telemetry
    destination's in spec 022.
  - Each protected source's secret grants that role `use`, and nothing else does. It is no use-by-type rule on
    `http`, which would give the orchestrator every `http` secret.
  - It reads a secret's material (`GET /v1/secrets/{name}`) for a fetch and keeps it in memory only. In tresor's
    protocol, `bearer_token` is text, and `extra_http_headers` is the typed form `{type: "MAP(VARCHAR, VARCHAR)",
    value}`.
  - A source whose secret the operator may not use says so in its status, and nothing is fetched from it.
  - Rotating the credentials is editing the secret in tresor; the next fetch reads the new value.
  - tresor is up before any node, since hugr-init needs it. While tresor is down nothing new is fetched, and what the
    store holds keeps loading.
- **Most sources need nothing.** Public sources carry no `auth`: a name and a URL. The rest is for protected ones (the
  owner, 2026-12-11: mostly public; creating a secret and granting it by hand is acceptable).
- **The console's Repositories section** lists the sources:
  - each with its URL and key mode;
  - its auth: public, or its secret's name and state (usable, no such secret, or not granted to the orchestrator);
  - its last fetch's result.

  Adding or editing a source writes the HugrPlatform resource, where a protected source names its secret only.
  - **Creating the secret.** "Create in tresor" opens tresor's own form for an `http` secret, the module the console
    already mounts, with the name filled in. The values go from the browser through the console's proxy to tresor;
    the console's server neither reads nor keeps them.
  - **Granting it.** "Grant to the orchestrator" is one tresor call made as the person through the same proxy:
    `PUT /v1/secrets/{name}/grants/hugr-orchestrator` with `{"principal": "role:hugr-orchestrator", "verbs":
    ["use"]}`. The grant's id is the console's own, never a `seed:` one, which the seed owns. The proxy forwards the
    person's own token, so the person needs `grant` on the secret: an administrator of every secret in tresor. A person
    who may not grant is shown the role, for a tresor administrator to grant by hand.
- **At deployment** (the chart's values): a source names its tresor secret (`auth.secret`).
  - **The role.** With its own tresor, the umbrella writes the cluster issuer's `role_rules` entry for the operator's
    ServiceAccount. With an external tresor, its administrator adds that rule.
  - **Seeding the secret is tresor-server's**: its spec 044, seeded secrets, released in tresor-server v0.11.0 (chart
    0.11.0) on 2026-12-11.
    - Its chart's hook Job (post-install and post-upgrade) runs `tresor-server seed` as an administrator, logged in
      with its own ServiceAccount's projected token through the cluster issuer.
    - The umbrella fills tresor-server's `seed` values:

      ```yaml
      tresor-server:
        seed:
          enabled: true
          issuer: "{{ .Values.global.clusterIssuer.url }}"   # as config.issuers lists it (templated)
          deleteHandoffs: true          # the hand-off Secret goes once the secret is in tresor
          secrets:
            - name: repo-kista
              type: http
              scope: ["https://kista.example/channels/prod/"]   # the source's URL
              handoff: repo-kista-handoff   # in tresor-server's namespace; each key a parameter, all redacted
              types: {extra_http_headers: "MAP(VARCHAR, VARCHAR)"}   # the hand-off's key holds the JSON map;
                                            # a key not listed (bearer_token) is text
              grants: ["role:hugr-orchestrator"]
      ```

    - The behaviour is 044's:
      - a secret is created only when absent and never overwritten, so rotation happens in tresor;
      - the `seed:` grants are re-applied every deploy, and one dropped from the values is removed;
      - a missing hand-off is skipped without failing the deploy;
      - no value is logged.
    - It needs the cluster issuer enabled in tresor-server, which the umbrella's own tresor already has for hugr-init.
      `seed.issuer` names it exactly as tresor's `config.issuers` lists it: written the same way, since tresor-server
      renders it as a template like `config`, and the render fails when it matches none. `seed.secrets` is not a
      template, so a source's URL and name are written there as they are.
    - It is general, not only for sources: a data source's credentials for the nodes are seeded the same way, granted
      to the nodes' role.
  - **Without seeding.** tresor-server's `material.k8s.allow` lets a parameter be `ref+k8s://<ns>/<name>/<key>`,
    resolved at use, so an installer who keeps the credential in a Kubernetes Secret writes only the reference.
  - Otherwise, with an external tresor that seeds nothing for the platform, the secret is made and granted by hand or
    in the console.
  - Until the secret exists and is granted, a source naming it says so in its status and nothing is fetched from it.
- **Which extensions a source may serve** is the source's business. A kista channel serves exactly what its curators
  admitted. The platform adds no allow-list of its own.

### The store

- **The volume.** One PVC: `spec.extensions.storage`, with `storageClassName` and `size`, or `existingClaim`. It needs
  ReadWriteMany: NFS, CephFS, EFS, Azure Files, Filestore. The operator mounts it read-write; node pods mount it
  read-only.
- **Sets.** The store holds **sets**. A set is one complete extension directory in duckdb's layout, for one duckdb
  version, holding every platform the fleet runs.
  - A group's pods mount one set (a `subPath`) at `/var/lib/hugr-node/extensions`. Their `extension_directories` is
    that directory alone.
  - A set only grows. Adding an extension that is absent is safe while nodes run.
  - Replacing a build makes a **new set** from the newest one: a new version (`UPDATE`), a new `hugr_node`, a new
    signing key. Unchanged files are hard links where the volume allows, otherwise copies. The groups move to it by a
    rollout or a restart.
  - A node therefore never sees a file change under it. Without sets:
    - a node of a group not yet rolled would load a newer `hugr_node` after any restart, outside the upgrade's canary;
    - a `LOAD` between the two renames of a replacement fails duckdb's version check.
  - A set no group and no upgrade target names is removed.
- **The platform repository.**
  - Nodes create a repository named `platform` from `/var/lib/hugr-node/repository`.
  - That folder is a ConfigMap holding only `.well-known/duckdb-extension-repo.json`, which names the platform's public
    key or keys.
  - Every `.info` in the store names that prefix and name, so a node's `INSTALL x FROM platform` is a no-op and its
    `LOAD x FROM platform` checks the platform's key.
  - **Every extension is re-signed, core and httpfs included** (the owner, 2026-12-11). A signature is what the
    platform's administrator approved, and even a core extension may carry an exploit.
    - So no file in the store loads by duckdb's own key, and httpfs cannot load before the platform's keys are known.
    - The keys therefore come from this local file, not from an https endpoint, which duckdb reads only through
      httpfs.
  - **How the file follows the keys.**
    - The operator rewrites the ConfigMap as soon as it sees the signing secrets' `public_keys` change. tresor computes
      them on each read, and they expire within about a minute.
    - The ConfigMap is mounted whole, not by `subPath`, so the kubelet also refreshes it in running pods. That refresh
      is not relied on: a node reads the file only at its start, and pins the keys there.
    - The node pod template carries the keys' hash as an annotation. A key change is therefore a template change, and
      the groups roll: the first step of a rotation. A new pod gets the current file when it is created.
    - So nothing syncs on a period. Within about a minute of a key change in tresor or the vault, the roll starts,
      and every node started after it trusts the new key.
- **The manifest.** Each entry's provenance is kept beside the sets on the volume:
  - name and platform;
  - source;
  - the version asked for;
  - the footer's version;
  - the fingerprint of the source key that verified it;
  - the stored file's sha256;
  - when it was fetched.

  The console shows the manifest.

### Ensure: fetch once, verify, re-sign

`ensure(name, source, version?, duckdb, platform)` is single-flight per key.
1. **Present?** If the pod's set holds `name` from `source` at that version, it is done.
2. **Conflict.** If the set holds `name` from another source or version, an install is refused with what is there.
   An update makes a new set.
3. **Trusted source?** The source must be in `spec.extensions.sources`, otherwise refused.
4. **Fetch.** The orchestrator fetches it from duckdb's URL template:
   `<url>/<duckdb>/<platform>/<name>.duckdb_extension.gz`, or `<url>/<name>/<version>/<duckdb>/<platform>/…` with a
   version. It sends the source's auth.
5. **Verify, as duckdb's `INSTALL` does:**
   - the footer's magic, platform, and duckdb or C API version match the target;
   - the signature: SHA-256 over 1 MiB chunks of the file without its last 256 bytes, then SHA-256 of the
     concatenated digests, checked with RSA PKCS#1 v1.5 against the source's keys.

   A failure stores nothing. The reason goes to the caller and to the source's status.
6. **Re-sign.** The orchestrator replaces the last 256 bytes with tresor's signature of the file's digest (see The
   signing key below), as hugr-node's `scripts/boot_repository.py` does with a local key. It checks the result against
   the secret's public key before writing.
7. **Write.** It writes the file and its `.info` into the pod's set, through a temporary name and a rename, and into
   every other set of that duckdb version in use. Then it updates the manifest.

**Who asks, and when:**
- **From the configuration**, before any pod of a group starts:
  - the boot entries: httpfs (`spec.extensions.httpfs`, source `core` by default) and `hugr_node`
    (`spec.node.extension`: source and version);
  - the catalog's extensions (`spec.catalog.extensions`).

  These are filled for every platform in `spec.extensions.platforms` (default: linux_amd64 and linux_arm64, what
  hugr-node releases).
- **From the nodes**, over the node API (`POST /v1/extensions`, the pod's Bearer token as today):
  - each profile item at the node's start;
  - an `ACL CLUSTER INSTALL | UPDATE EXTENSION` when it is run.

  The node answers its statement only after the store has the file.

**The node API's routes** (the pod's Bearer token; JSON, `version` empty when none is asked):

```text
POST /v1/extensions          {"name", "source", "version", "update", "duckdb", "platform"}
  200                        {"name", "source", "version", "set", "next_start"}
  403 | 409 | 502 | 503      text/plain: one sentence, the orchestrator's words (409 names what the set holds)
GET  /v1/extensions/sources  {"sources": [{"name", "url", "keys", "auth", "auth_state", "last_fetch"}]}
GET  /v1/extensions/store    {"set", "duckdb", "entries": [{"name", "platform", "source", "version",
                               "footer_version", "source_key", "sha256", "fetched_at"}]}
```

- `set` is the pod's set. `next_start` is true when an update made a new set: the item applies at the node's next
  start, once its group has moved.
- `auth` is empty for a public source, else the secret's name; `auth_state` is `public`, `usable`, `missing` or
  `not_granted`. `last_fetch` is `{"at", "outcome", "reason"}`, or null before the first.

### The signing key

The owner, 2026-12-11: the key is kept through tresor, rotated in the vault, and it never leaves it. The operator
holds no private key.
- **Signing secrets in tresor**, `spec.extensions.signing`: a list of names, one in steady state (default
  `[hugr-extension-signing]`).
  - **Their operation** is tresor's `sign`: the protocol's specs/060, `#### sign` and `#### Signing keys` in
    protocol.md (merged as tresor 7a3c263), served by tresor-server spec 045, released in v0.11.0. It is a general
    signing operation, which this platform uses with keys for this one purpose.
  - **Their type** is `hugr_extension_signing`.
  - **Each holds everything in one place**, so nothing links two secrets:
    - `algorithm`: `rsa-2048-pkcs1v15-sha256` (tresor's registry, specs/060 as amended by #119). The input is the
      32-byte SHA-256 digest, and the value is the PKCS#1 v1.5 signature, 256 bytes, as duckdb verifies. Every key in
      `public_keys` is RSA 2048;
    - `sign`: `mint+sign://generate`. tresor generates the key where its `sign.keys` setting says, signs with it,
      and never serves it:
      - `sealed`, the default: in the secret's own row, sealed under tresor's KEK, one key per secret;
      - `transit`: in Vault or OpenBao Transit, as `<prefix><random>` (`sign.transit`, prefix `tresor-sign-`), with
        `exportable` and `allow_plaintext_backup` false. The service's Vault policy grants that prefix only:
        `transit/keys/tresor-sign-*`, its `/config`, and `transit/sign/tresor-sign-*`;
    - `public_keys`: computed by tresor on each read, never written. They are base64 DER SPKI, as duckdb's discovery
      document writes them, and the only keys tresor signs with.
      - The secret is dynamic, its `expires_at` about a minute ahead, and the orchestrator reads it again when that
        passes.
      - It is served typed, `{"type": "VARCHAR[]", "value": [...]}`, and listed in the secret's `redact_keys`.
      - An empty list is never served. Transit refusing tresor answers `403 mint_refused`, Transit unreachable `503
        service_unavailable`, and a secret with no usable key `500 service_error`; under `sealed` only the last can
        happen. In each case the orchestrator keeps the discovery document it has, signs nothing, and says why in
        its status.
      - From Transit, only the versions it still signs with are listed: none below its minimum versions.
- **Signing.**
  - The orchestrator mints the secret with the file's digest, as duckdb computes it: `POST /v1/secrets/{name}/mint`
    with `{param: "sign", operation: "sign", input: <base64 of the digest>, context: {key: "sha256:<hex>"}}`.
  - It always names the key in the context `key`: `sha256:<hex>` of its DER. A secret with a `rotation_period`
    requires it, and naming it always is how the orchestrator never signs with a key the nodes do not trust yet.
  - The answer is the signature, `{value, cache_ttl}`, made by exactly the key named.
  - A key no longer listed answers `422 invalid_input`. The orchestrator reads `public_keys` again and signs with a
    key every group trusts; if none is left, it signs nothing.
  - `429 rate_limited` (tresor's `mint.burst` and `per_second`) is retried with backoff.
  - tresor verifies it against that key before answering. The orchestrator checks it again before writing.
  - Every signature is a call in tresor's audit.
- **`use` goes to the signer's role alone**, `role:hugr-orchestrator`: no use-by-type rule gives it. The orchestrator
  writes nothing in tresor.
- **The discovery ConfigMap** is the union of the listed secrets' `public_keys`, written by the operator.
- **Which key signs.**
  - The orchestrator notes when it first saw each key.
  - It signs with the newest key once every group runs a discovery document that has it. Until then it keeps signing
    with the one before.
  - So a node never meets a signature it does not trust.
- **Rotation with a vault** (`sign.keys: transit`) is the vault's.
  - The secret's optional param `rotation_period` (`[1-9][0-9]*[smhd]`, for example `90d`) becomes Transit's
    `auto_rotate_period`, or the vault's administrator rotates by hand. A replace that removes it turns rotation off.
  - `public_keys` lists every live version, so a new one shows at once.
  - The orchestrator follows:
    1. it lists the new key in the discovery document, and the groups roll, since a node pins the keys at its start;
    2. it signs a new set with the new key, and the groups roll to it;
    3. once no set in use holds a file signed with the old key, its status and the console say the old version can
       be retired in the vault, which removes it from `public_keys`.
- **Rotation without a vault** (`sign.keys: sealed`, one key per secret). `rotation_period` is refused there (422).
  1. An administrator creates a new signing secret (`mint+sign://generate`) and appends its name to
     `spec.extensions.signing`. The orchestrator lists both secrets' keys, and the groups roll.
  2. The orchestrator signs a new set with the new key, and the groups roll to it.
  3. Once no set in use needs the old key, as the console says, the administrator removes the old name from the list
     and deletes that secret. That destroys its key: there is no export.
- **Deleting a secret too early**, while a set still needs its key, loses that key.
  - The orchestrator keeps the public keys it last read in the discovery document, so the sets already signed still
    load.
  - A set that needs re-signing waits for a key the groups trust: the remaining one, or a new secret through the same
    steps.
- **Made at deployment** by tresor-server's seeded secrets (its spec 044), or by hand. The umbrella's seed entry:

  ```yaml
  - name: hugr-extension-signing
    type: hugr_extension_signing
    # with sign.keys: transit, optionally rotation_period: 90d among the params too
    params: {algorithm: rsa-2048-pkcs1v15-sha256, sign: "mint+sign://generate"}
    grants: ["role:hugr-orchestrator"]
  ```

  - With no `public_keys`, tresor generates the key. Under the seed's create-if-absent, a secret that exists already
    (412) makes no key, so a redeploy never adds one.
  - A replace that writes `public_keys` is refused (422): they are generated.
  - Seeding and `sign` are both in tresor-server v0.11.0, released 2026-12-11.
- **The platform's own tresor needs no vault** (the owner, 2026-12-11).
  - Without one (`sign.keys: sealed`, which the umbrella leaves as tresor's default), tresor-server generates the key
    and keeps it sealed in the secret's own row. The private half never exists outside tresor.
  - A vault (`sign.keys: transit`) is optional, and the stronger choice in production. The installer sets it in the
    umbrella's `tresor-server.config`, with the vault connection and the policy above.
  - Without a vault the key is as safe as tresor's KEK. On the stack with no cloud, that is a local key in a
    Kubernetes Secret (tresor-server spec 007). The chart says so, and asks for `etcdEncryptionAtRest` as kista does.
  - The demo runs this way: no vault, a key generated for the run.
- **While tresor or its key store is down** nothing is signed, so nothing new enters the store. What the store holds
  keeps loading.

### Audit

The owner, 2026-12-11: the orchestrator's events, its extension work among them, go to the OpenTelemetry audit too.
- **Where they go.** The orchestrator sends OTLP log records to the platform's telemetry destination. The exporter, the
  destination's configuration and the orchestrator's other events (upgrades, rolls, restarts, scaling, the console's
  changes) are **spec 022**: the orchestrator's audit. This spec adds the extension store's events to it.
- **The events.** Each names who asked: a person through the console, the resource, the upgrade, or a pod and its
  group.
  - `extension.source`: a source added, changed or removed, with its name, URL, key mode and its tresor secret's name;
  - `extension.fetch`, one per fetch:
    - what was asked: name, source, the version asked for, duckdb, platform;
    - the outcome: stored, refused or failed, with the reason;
    - for a stored entry: the footer's version, the source key's fingerprint, the file's sha256, its size and the
      time taken;
  - `extension.ensure`: a node's request answered with something other than "present": fetched, conflict or refused;
  - `extension.set`: a set created (from which set, why, the entries that changed) or removed;
  - `extension.key`: a new key seen, the signing moved to it, an old key no longer needed by any set, with the
    fingerprints;
  - `extension.source.unusable`: the operator may not use a source's secret in tresor.
- **Metrics:**
  - ensures by outcome, "present" included;
  - fetches by source and outcome;
  - the store's sets, entries and bytes.
- **No secret** (as acl's spec 069): never a credential, a header's value, a token or a URL's query. A source's URL
  with credentials in it is refused when the source is written.

### The node pod and the document

- **Volumes:** the group's set, read-only at `/var/lib/hugr-node/extensions`; the discovery ConfigMap, read-only at
  `/var/lib/hugr-node/repository`. No boot folder and no `HUGR_REPOSITORIES`.
- **The bootstrap document**, names only:
  - `extensions`: `{"repository": "platform", "sources": [<the sources' names>]}`, so a node refuses an unknown
    source at once;
  - `catalog.extensions`: `[{"name", "repository": <its source>, "version"}]`, from `spec.catalog.extensions`
    (optional: without it the node resolves the catalog's scanner from the secret's type, as today, and ensures it
    from `core`);
  - the document's `repository` (055's) goes.

  No URL and no credential.
- **hugr-node's side** is hugr-node spec 056 (accepted 2026-12-11):
  - **The start, in platform mode:**
    - the hardening sets `extension_directories` to the set before anything else, and the configuration lock keeps it;
    - it creates repository `platform` from the discovery folder;
    - it runs `LOAD httpfs FROM platform` and `LOAD hugr_node FROM platform`.
  - **Every catalog extension and profile item** is ensured first, then installed and loaded `FROM platform`, whatever
    source it names. The source is the orchestrator's business.
  - **`ACL CLUSTER INSTALL | UPDATE EXTENSION`** requires `FROM <source>` under the platform. The item keeps
    `{source, version}`.
  - **The SQL view of the store** (the owner, 2026-12-11: the cluster's SQL does what the console does), in the
    `platform` catalog under the `cluster` scope, read from the orchestrator through the node API:
    - `platform.extension_sources`: each source's name, URL, key mode, auth (public, or its secret's name and state)
      and last fetch;
    - `platform.extension_store`: the node's set and its entries, with the manifest's provenance.
  - **No SQL changes sources** (the owner, 2026-12-11; see Open).
  - **A node without the platform** gets the same two folders from hugr-node's `scripts/extension_store.py`.

### The upgrade (spec 008)

- **The target** is the pair `{image, set}`: duckdb's CLI, and the set holding the boot entries and the catalog's
  extensions for it.
- **Status.** `status.image` gets `status.extensionSet` beside it. A group is rolled when its Deployment runs the pair.
- **Preconditions.** The repository check becomes "the target set is filled": every boot and catalog entry fetched,
  verified and re-signed for the configured platforms. A failure is the precondition's, and no node moves.
- **Profile items for a new duckdb version** are ensured by the canary at its start. A source that has none for that
  version fails the canary, which stops the upgrade as today.

### The console

- **Sources:** as above.
- **The store:** the sets, which groups run each, and the manifest's entries.
- **The extension item editor:**
  - VERSION is optional for install and update, in the form and on the server, which writes ` VERSION '…'` only when
    one is given;
  - FROM is required, a choice among the platform's sources.

### The charts and the demo

- **hugr-platform chart:**
  - `platform.spec.extensions`: storage, sources (default `core`, `community`), and the tresor secret names for
    their auth;
  - `platform.spec.node.extension`;
  - the operator's PVC mount, and its projected token for tresor;
  - the umbrella passes the seeded secrets to tresor-server's chart (`seed.*`), granted to the operator's role.
- **Umbrella chart:** the hugr-node release that carries the node side and its catalog schema.
- **README:**
  - the ReadWriteMany requirement;
  - how to add a protected source: its `http` secret in tresor, `use` granted to the operator, and its name in the
    source;
  - that nodes need no egress for extensions, and the orchestrator needs egress to its sources.
- **The demo:**
  - the store on a hostPath PV marked ReadWriteMany: kind and minikube are single-node;
  - `hugr_node` from the demo's kista channel: the dist's `hugr_node` is unsigned, and kista signs it at intake, so
    `publish_extensions` publishes it there (today it skips `hugr_node`, which used to be linked into the node);
  - the platform's sources: `core`, `community`, `kista`;
  - the seed Jobs mount the set and the discovery folder like a node.

### When

- Code after this spec, hugr-node's and spec 022 (the orchestrator's audit) are accepted. 022's exporter lands first or
  with this one.
- It lands with the hugr-node release that carries the node side. The umbrella pins tresor-server v0.11.0 (seeding
  and `sign`, released 2026-12-11).
- No compatibility switch for v0.4.4: no backward compatibility before the release.

## Security

- **One trust anchor on the nodes.** A node trusts the platform's key alone. Its private half never leaves the vault,
  and the operator holds none: tresor signs for the role `hugr-orchestrator`. Everything signed with it was first
  verified against a source the configuration trusts, with that source's keys, by the same check duckdb makes.
- **A compromised operator** can sign while it is compromised, and every signature is in tresor's audit. It cannot
  take the key away, so revoking its role and rotating the key ends it.
- **A node installs nothing else.**
  - Its only extension directory is read-only, and is set before anything runs and locked with the configuration.
  - Checked: from `core` with egress, `FORCE INSTALL`, an absent extension, a foreign key.
  - A direct `LOAD '<file>'` is still checked against duckdb's own core keys. That is duckdb's rule, reachable only
    through `ACL NATIVE`, the break-glass.
- **Credentials.**
  - A source's credentials live only in tresor. The operator reads them when it fetches, holding `use` on those
    secrets and nothing else. Rotating them is editing the secret.
  - Never stored anywhere else: not in the resource, the bootstrap document, a node, the store, its manifest, the
    console's server or answers, a log or an event.
  - A seeded secret's hand-off Secret (tresor-server spec 044) lives in tresor-server's namespace only until its seed
    Job has written it. The umbrella sets `deleteHandoffs`.
  - Fetches are https only, against the platform's CA.
- **Who may fill the store.**
  - The operator writes the store. A node can only ask, and only for a trusted source. The `cluster` scope gates
    `CLUSTER INSTALL` on the node before it asks.
  - A compromised node could make the orchestrator fetch more from a trusted source, still verified and still
    signed. A source's own curation, a kista channel, bounds that.
- **The volume.** Someone who writes the volume without the key changes nothing a node loads: the signature fails.
  The key never leaves the vault, and it rotates.
- **The trust anchor is not on the volume.** The discovery document with the public key is a ConfigMap, apart from
  the store's volume.
  - On one volume, whoever can write the store could replace the key together with files signed by a key of their
    own, and every node would load them.
  - The volume is shared storage (NFS and the like), reachable by its storage administrators and by any pod that
    mounts the claim. The ConfigMap is behind Kubernetes RBAC and the private key in the vault, written by the operator
    alone.
  - So writing the store forges nothing.
- **Audited.** Every audit record above says who asked:
  - every fetch and its outcome, a refused signature included;
  - every change of a source;
  - every set created or removed;
  - every step of a key's rotation.

  So what reached the nodes, from where and at whose request, is in the audit, not only in the store's manifest.

## Testing

- **`internal/extstore`** (Go, unit):
  - a genuine `core` httpfs for v2.0.1 verifies with duckdb's core keys, for both platforms;
  - a flipped byte is refused, and so are a wrong platform or duckdb version in the footer;
  - a file re-signed through a fake tresor's sign operation verifies with the secret's `public_keys`, and one signed
    with a version no group's discovery document has yet is never written;
  - the `.info` writer's bytes equal duckdb's own for the same entry: a golden from the pinned CLI, as produced in this
    spec's check.
- **Sources** (Go, unit):
  - a tresor `http` secret's `bearer_token` and `extra_http_headers` are sent: Bearer, Basic, an API-key header;
  - a secret the operator may not use leaves the source unfetched, and says so in its status;
  - discovery keys are read with the same auth;
  - http is refused;
  - no credential reaches a log, an event or an error (a captured log).
- **Sets** (Go, unit):
  - an add reaches every set in use of its duckdb version;
  - a replacement makes a new set and leaves the old one untouched;
  - single flight: concurrent ensures of one key fetch once;
  - an unused set is removed.
- **`internal/build`:**
  - the node pod's goldens: the set's read-only subPath, the discovery ConfigMap mounted whole, the keys' hash
    annotation, no credential in the environment;
  - a changed `public_keys` rewrites the ConfigMap and the annotation, and so rolls the groups;
  - the operator's PVC mount;
  - the document's `extensions` and `catalog.extensions`.
- **`internal/upgrade`:**
  - a new `hugr_node` version makes a new set and starts a rollout;
  - a fetch failure fails the precondition, and no group moves.
- **The node API:** an unauthenticated ensure and an unknown source are refused; a conflict is answered with what is
  there.
- **The console:**
  - an install without a version, and FROM required;
  - sources added by a tresor secret's name, with no field for a credential;
  - "Grant to the orchestrator" sends the one grant, as the person;
  - a person without the right to grant is shown the principal.
- **The umbrella's render test:**
  - the `role_rules` entry names the operator's ServiceAccount exactly, with the role `hugr-orchestrator`;
  - the seeded secrets pass to tresor-server's `seed` values (its spec 044), granted to the role.
- **The demo:** a protected source (kista's channel behind a bearer token, if kista can require one) is fetched
  through its tresor secret granted to the role; without the grant, its status says so.
- **The demo** on kind (CI) and minikube:
  - nodes start from the store: every loaded extension's path is in their set, from repository `platform`;
  - a profile item from `core` arrives through ensure;
  - a node's `INSTALL` outside the store is refused;
  - a discovery document with a foreign key stops the node;
  - the demo's collector (spec 018) receives `extension.fetch` for the boot entries and the profile's item, and
    `check_no_secrets` finds no credential of the run in it.

## Alternatives considered

- **Keep each source's signature, and every node repeats each source's repository** (a discovery copy per source): no
  key in the cluster, and nodes re-check the original signer. But every node then trusts every source's keys, and
  `core` and `community` share the flat layout. The owner chose re-signing (2026-12-11).
- **The boot image and init container** (the previous draft): a copy per pod, and only for the boot.
- **The orchestrator serving a repository over https, nodes installing from it:** each node downloads and keeps its own
  copy.
- **Nodes installing from the sources themselves** (054/055): egress and credentials on every node, and a "latest" per
  node.
- **One directory replaced in place:** a node could load a build its group has not rolled to, and a `LOAD` racing a
  replacement fails.
- **duckdb itself writing the store**, a Job with the node image installing from a staging repository: duckdb writes
  the `.info`, but it needs a Job per architecture. The Go writer is held to duckdb's own bytes instead.
- **An image volume per change:** shared per Kubernetes node without a copy, but each change is an image build, and it
  needs a recent Kubernetes.
- **One volume holding both the set and the discovery document** (asked by the owner, 2026-12-11): one mount fewer,
  but then whoever writes the store also writes the key that checks it (Security).
- **The keys by discovery from an orchestrator endpoint** (weighed on 2026-12-11). duckdb reads an http or https prefix
  only through httpfs, so httpfs would have to load first with duckdb's own signature. The owner rejected that: every
  extension carries the platform's signature.
- **Keeping duckdb's signature on core and community extensions:** simpler, but a signature is what the administrator
  approved, and a core extension may carry an exploit too (the owner, 2026-12-11).
- **Keys given inline (`USING PUBLIC KEYS`):** an imprinted key, not discovery. The owner keeps keys by discovery.

## Open

The owner, 2026-12-11, on the draft's questions:
- sets as designed;
- ReadWriteMany storage required, with clusters without it not served by this spec;
- `hugr_node` from a repository that signs it (kista) for now;
- the sources' credentials read through tresor;
- **sources are not changed from a node's SQL**, which only reads them. A source decides what code the orchestrator
  signs for the whole fleet:
  - if a node could change sources, so could a compromised node, which today can only ask for what a trusted source
    serves;
  - even passing on the caller's token, the orchestrator could not tell an administrator's request from a
    compromised node replaying it.

  Sources change through the console, the resource or the chart, where the orchestrator authenticates the person
  itself. Doing all of the console's work through SQL is for after the release, and not a priority.

Still open:
- **`hugr_node` from the hugr-node release directly**, verified by its SHA256SUMS and provenance and signed at intake by
  the orchestrator: until then it comes from a repository that signs it (kista). This is hugr-node 055's open item on a
  release key.

## As built (2026-12-12)

Where the text above left a choice open, the code took these:
- **The claim is the chart's.** The operator's own pod mounts the store, so it cannot make the claim it mounts:
  the chart makes it from its values (`extensions.storage`: size and class, or `existingClaim`), and the resource
  names it, `spec.extensions.storage.claim`.
- **The release is a pair in one string.** The rollout (spec 008) compares `<image>#<set>`: a group's from its
  Deployment's template, a node's from its pod. `status.image` and `status.extensionSet` hold the two halves;
  `status.extensions.target` is the newest set, and the precondition is `status.extensions.missing` empty.
- **The store's state** is `status.extensions`: the target, what it lacks, the key that signs, every listed key
  (its secret, when first seen, whether it may be retired), each source's credential state and last fetch, and the
  reason the leader could not keep the store. Any replica fetches, so a source's last fetch is kept on the volume,
  and the leader copies it into the status.
- **A change of the sources is recorded where it is made:** `extension.source` by the console, with the person;
  `resource.change` through the API, with the Kubernetes user (spec 022). The leader records no second one.
- **A group from before the store** has no keys in its template: it does not hold back the choice of the signing
  key, and takes the current keys when it rolls.
- **The console's routes:** `GET extensions` (the fleet's readers) and `PUT extensions/sources` (the cluster
  bundle). "Create in tresor" opens tresor's own form (`/secrets/create/secret`); that form does not take the name
  from the address yet, which is asked of tresor-server.
- **The demo** gives each platform a hostPath volume offered as ReadWriteMany, publishes `hugr_node` to its kista
  channel, gives both operators the role in its tresor and seeds the signing key there. Its new checks
  (`check_extension_store`) need a node built from hugr-node spec 056; they are written and not run yet.
