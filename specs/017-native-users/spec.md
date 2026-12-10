# Spec 017: native users on the platform - the nodes administer the type acl_user, a use rule lets them read it

- **Status**: accepted (2026-12-10)
- **Date**: 2026-12-10

## Summary

A native user (duckdb-acl spec 192: `CREATE USER … PASSWORD …`, no IdP) is a secret of type `acl_user` in the
secrets service, named `acl_user_<login>`. The node that runs `CREATE USER` writes it as itself, and every node reads it
at a sign-in. Since duckdb-acl spec 208, acl grants nothing. After the write it reads the user back as a node, and
refuses the statement if that read fails. tresor-server 0.10.0 (its spec 042) gives the nodes these two rights:
- the nodes' principal is an **administrator of the type `acl_user`**: deployment configuration, `policy.admins`;
- a **use rule** on the type gives that principal `use` of every `acl_user` secret: policy kept in tresor's state.

This spec sets both on the platform. The platform gets one value, the nodes' principal in tresor. The umbrella chart
puts the type's administrator into its own tresor-server's configuration. hugr-init writes the use rule.

## Problem

Found 2026-12-09 in the minikube demo: `CREATE USER x ROLES (analyst_a)`, run as demo-admin through the front, is
refused. Nothing on the platform lets the nodes write or read an `acl_user` secret:
- the umbrella pins tresor-server 0.7.5, which has neither feature;
- the platform names the nodes' principal nowhere but in hugr-init's list of the catalog's grants.

That list is not the nodes' principal. It is the grants of the catalog's login, and it may hold principals that are not
the nodes (the demo's `role:demo_seeder`). Who holds `use` on a user's secret can read its password verifier, and the
type's administrator can replace it. So the principal must be the nodes and only the nodes. Picking one entry of that
list would be a guess.

The owner decided the shape on 2026-12-09 and 2026-12-10 (tresor-server spec 042):
- the configuration keeps only the root of trust, which is who administers what;
- who may use a secret is policy, kept in the state and set by an administrator of every secret.

## Design

- **The value.**
  - Form: `group:<name>` or `role:<name>`. It is the principal every node's identity carries in tresor, from the
    organisation's IdP. Keycloak's demo uses `group:hugr-nodes`; Entra's uses `role:hugr_node`.
  - Where it is set:
    - `hugrInit.tresor.nodesPrincipal` in hugr-platform's chart;
    - `global.idp.nodesPrincipal` in the umbrella `hugr`, which fills the first one and its own tresor's entry.
  - The form is checked by the chart and by hugr-init's config.
  - Every group shares it. A user may sign in at any node, and what the user may do there is decided by the resource
    group and the roles.
- **The umbrella's own tresor (`install.tresor`).**
  - The pin moves from 0.7.5 to 0.10.0. Its SQLite state takes migration `0008_secret_types` at the first start.
    tresor-server's notes from 0.8.0 to 0.10.0 ask nothing more of this configuration: no named sources, no
    Kubernetes store.
  - The default `tresor.config.policy.admins` gets the entry
    `{principal: <nodesPrincipal>, issuer: <global.idp.issuer>, types: [acl_user]}`, beside hugr-init's.
  - `global.idp.nodesPrincipal` is required with `install.tresor`. A list of your own must keep the entry, as it keeps
    hugr-init's (`checks.yaml`, which today reads every entry as a text and so learns the mapping form).
  - An install that runs its own tresor sets the value at its next upgrade, since the render refuses without it. It
    backs up tresor's volume first: an older tresor-server refuses the migrated database.
- **An external tresor-server.** The installer puts the same entry into its configuration by its own recipe, as the
  installer already lists hugr-init among its administrators. The values' comment says so. It must be 0.10.0 or later.
- **hugr-init.**
  - When `nodesPrincipal` is set, every run (install and upgrade) writes
    `PUT <tresor>/admin/v1/types/acl_user/grants/<id>` with `{"principal": <nodesPrincipal>, "verbs": ["use"]}`.
    The id is derived from the principal, as the catalog's grants are.
  - hugr-init already is an administrator of every secret, so it needs no new right.
  - A refusal fails the Job. A `404` names the cause: "tresor-server before 0.10.0: no use-by-type rules".
  - Unset: no rule is written. On that platform `CREATE USER` is refused: by tresor at the write without the type's
    entry, or by acl at the read-back with the entry alone.
  - hugr-init never removes a rule. A principal changed in the values leaves the old rule in place; an administrator
    takes it back on tresor's Access screen.
- **The nodes.**
  - They need duckdb-acl with spec 208 (in hugr-node after its re-pin past duckdb-acl #376), and nothing in their
    configuration.
  - The bootstrap document and the CRDs do not change.
- **The demo.**
  - Platform A only: its existing `NODES_PRINCIPAL` goes to tresor's configuration (`services.sh`, the type entry) and
    to `hugrInit.tresor.nodesPrincipal` (`platform.sh`).
  - Platform B (the federation pair) gets neither. See Security.

## Security

- **Names only.** The value names a principal, never a credential. The rule is written with hugr-init's projected
  token, as its grants are.
- **What the nodes' principal can do.** It can read every native user's password verifier (through `use`) and replace
  it (as the type's administrator). So it must hold no person: the same condition the actor rule on the nodes' role
  already sets.
- **What the nodes' principal cannot do.** It writes plain material only and grants nothing. It cannot reach another
  type's secrets, references or generated values (tresor-server spec 042).
- **One platform per tresor-server for native users.** A type is given whole. Every platform whose nodes administer
  `acl_user` in one tresor-server can read and replace every native user there, and a user of one platform signs in
  at the other. A tresor-server shared by several platforms gives the type to one of them, or to platforms meant to
  share their users. The values' comment says so, and so does the demo, which gives it to platform A only.

## Testing

- **`internal/initjob`** (the fake tresor):
  - the rule written with the principal at every run, and none without `nodesPrincipal`;
  - a `404` fails the run with the version's message;
  - the config refuses a principal that is not `group:<x>` / `role:<x>`.
- **The charts** (`helm template` over `ci/` values, as CI renders them):
  - the umbrella with `install.tresor` renders the type's entry;
  - `checks.yaml` refuses a missing `global.idp.nodesPrincipal` and an admins list that drops the entry;
  - hugr-init's ConfigMap carries the principal.
- **The demo** (a node image with duckdb-acl spec 208):
  - through the front, `CREATE USER x PASSWORD '…' ROLES (analyst_a)` as demo-admin;
  - x signs in with `account=native` on more than one connection (any node of group a);
  - `account=idp` with x's password is the IdP's refusal;
  - `DROP USER x` removes the secret.

## Alternatives considered

- **The nodes' principal in the bootstrap document, and acl granting each user to it** (this spec's first draft).
  Superseded by duckdb-acl spec 208 and tresor-server spec 042: the nodes would have to grant, and who uses a secret
  belongs in tresor's state.
- **Take the principal from `hugrInit.tresor.grants`.** That is a list, and it holds principals that are not the nodes
  (above).
- **Write the rule once, at install only.** The Job writes the catalog's grants at every run, and the rule follows them.
  A run again changes nothing when the rule is there.
- **The operator writes the rule.** The operator holds no administrator's identity in tresor; hugr-init does.

## Follow-ups

- The demo's check above (`test/demo/lib/checks.sh`) lands with the hugr-node release that carries duckdb-acl spec 208
  (a re-pin past duckdb-acl #376) and its version in the charts. A node before it grants each user itself and refuses
  `CREATE USER` without `acl_nodes_principal`.
