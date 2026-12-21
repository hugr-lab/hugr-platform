# Spec 031: a service next to the platform - its identity is its ServiceAccount's

- **Status**: implemented (the demo's check on a real cluster waits for a node with hugr-node spec 065)
- **Date**: 2026-12-20

## Summary

The services around the platform - the MCP server for agents first, a GraphQL or REST interface next - run in the
platform's cluster (or the same cloud), in namespaces of their own, and reach the nodes through the front with a pool
that acts for their users (acl-clients spec 018, duckdb-acl spec 223). The owner, 2026-12-20: no credential pinned in
an environment variable or anywhere else, rotation where a secret is unavoidable, the service's identity managed in
the cloud it runs in. In the platform's cluster that identity is the service's **ServiceAccount**: its projected
token, renewed by the kubelet, is the pool's bearer, and the policy names the account. This spec makes the platform
trust its cluster's issuer on the nodes and lets the installer name its services.

## Problem

- The nodes trust the IdP's tokens only: a service needs an IdP client and its secret, in the service's manifests or
  in a vault, rotated by someone.
- The cluster's issuer (`global.clusterIssuer.url`) is already trusted by tresor-server (hugr-init, the operator); the
  nodes cannot read a private issuer's keys - their pods mount no ServiceAccount token (`build.go`:
  `AutomountServiceAccountToken: false`) and acl had no way to read with one (duckdb-acl spec 225).
- Nothing in the first policy names a service: each install writes its clients and pool roles by hand.

## Design

- **The nodes trust the cluster's issuer.** The first policy writes it: `CREATE ISSUER cluster URL
  '<global.clusterIssuer.url>'` - with duckdb-acl spec 225's `KUBERNETES` when the issuer is private
  (`global.clusterIssuer.private`, as tresor-server reads it).
- **A private issuer's keys**: the nodes' pods mount a projected ServiceAccount token for the API server and the
  cluster's CA (`kube-root-ca.crt`) at the standard path (`/var/run/secrets/kubernetes.io/serviceaccount`), only when
  the issuer is private. The nodes' ServiceAccount is given no role: the default `system:service-account-issuer-discovery`
  binding is all it needs. A public issuer (AKS, EKS, GKE) changes nothing on the pods.
- **A service, named at install** - the platform's values (`platform.spec.firstPolicy.services`, at most 16):

  ```yaml
  firstPolicy:
    services:
      - name: mcp                     # the client and the pool role's name in the policy
        namespace: agents
        serviceAccount: mcp-server
        actFor: [analysts, engineers] # ALTER ROLE mcp SET ACT FOR ROLES (...): never an administering role
        group: interactive            # optional: the pool's resource group (one of the namespace's groups')
  ```

  The first policy writes for each: a role (no data grants - a call that forgets `x-acl-act-as` reads nothing) with
  its `ACT FOR ROLES` and resource group, and a client of the cluster's issuer: `AUDIENCES (<the nodes' audience>)`
  (`console.audiences.nodes`), `REQUIRE (sub = 'system:serviceaccount:<namespace>:<account>')`, `ROLES CONSTANT
  (<the role>)`. The written statements are the first policy's (hugr-node spec 015: names from the values, never SQL);
  hugr-node gains the items (a spec of its own there).
- **As implemented** (2026-12-21): the platform's resource gains `clusterIssuer: {url, private}`, which the umbrella fills
  from `global.clusterIssuer`; the document's first policy carries `cluster_issuer` and `services` (hugr-node spec 065).
  The node creates a role of `actFor` that the catalog lacks, without grants - acl refuses to act for a role that does
  not exist, and an empty catalog has none.
- **A service added later** is the administrator's: the same three statements in the console's SQL page (the docs give
  them); a console page for services is a follow-up.
- **The service's side** (the docs' recipe, acl-clients spec 018): a ServiceAccount, a projected token volume with the
  nodes' audience (`expirationSeconds` 600-3600), the pool's principal that file, used directly; the front's address
  and CA as for any client. No Secret, no environment variable holding a credential.

## Security

- The cluster's issuer signs a token for any ServiceAccount in the cluster; the policy trusts only the accounts it
  names (`REQUIRE sub = …`, one client per service), for the nodes' audience only. A pod that runs as a service's
  account acts as that service: who may create pods in its namespace is the cluster's RBAC, the boundary the owner
  asked to keep in the cloud.
- A service's role is a pool role: no data grants, no administration (`ACT FOR` refuses an administering role, and a
  constant role never reaches an admin scope - duckdb-acl spec 095).
- The nodes' mounted token is read by acl alone (spec 225) and grants nothing beyond issuer discovery; a principal's
  file reads stay gated.

## Testing

- **The operator**: the nodes' pods carry the projected token and the CA only with a private issuer; the first policy's
  rendering of `services` (the role, `ACT FOR`, the group, the client); validation (`actFor` non-empty, names, at most
  16).
- **The demo** (`test/demo`): a namespace `agents` with a ServiceAccount and a pod whose
  projected token is the pool's bearer (`check_service`: the checker of `check_act_as` with `-token-file`; acl-clients'
  Go pool in the pod once it is released) - the users' slices through one pool session, the pool's
  own lease reading nothing, a ServiceAccount the policy does not name refused; no Secret in that namespace.

## Alternatives considered

- **An IdP client per service with a secret in a vault**: rotation solved by the vault, but a secret still exists and
  the identity lives in the IdP, not where the service runs - kept for a service outside any cluster the platform
  trusts.
- **The token as client assertion at the IdP** (Keycloak's Kubernetes identity provider): the roles then live in the
  IdP; possible with the same pool (acl-clients spec 018), not needed for the platform's own cluster.
- **A HugrService custom resource reconciled into the policy**: the services as cluster objects, but the operator does
  not write the policy today; the first policy and the console cover install and later.

## Follow-ups

- A console page for services (add, change `actFor`, remove).
- Another cluster's services: its public issuer in the policy, the same client shape.
