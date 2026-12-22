# Spec 033: Azure storage as the user, on Entra

- **Status**: accepted (the owner, 2026-12-22); implemented but the live run and the pins of tresor-server and hugr-node
- **Date**: 2026-12-22
- **Asked by**: the owner: a user reads Azure storage from the user's context (`read_parquet('abfss://…')`), as it works
  with Keycloak
- **Goes with**: tresor-server spec 050, tresor spec 063, hugr-node spec 066, duckdb-acl spec 228

## Problem

1. On Entra a node cannot get a user's own secrets ([identity.md] says sessions are not covered), so a user's file is
   read with the node's access or not at all.
2. `global.idp.tresorServiceClaim` is `azp` by default, and the rule has no `equals`. A person's token carries `azp`
   too: tresor takes people for services and refuses their grants (422). Seen on tresor-server 684e3e0 with synthetic
   tokens. The Keycloak demo sets `client_id` and is not affected.

## How it works

The user's token for the nodes → the node hands it to tresor as it is → tresor-server exchanges it On-Behalf-Of, as the
nodes' API application, for the storage's token → the call reads the file with it. The storage decides by the user's
own roles and ACLs. No secret anywhere: tresor-server proves the application by its projected ServiceAccount token, which
the application trusts by a federated credential.

## Design

### Values

- `global.idp.sessionsAudience`: the nodes' API's client id. Empty, everything renders as today (Keycloak). Set, it
  renders the operator's `platform.spec.tresor.sessionAudience`, which the nodes get in their document
  (`tresor.session_audience`). The umbrella's own tresor takes `issuers[].sessions` in `tresor.config`, as it does an
  `exchange`: a Helm value cannot add or leave out a block of a subchart's list. The chart refuses `sessionsAudience`
  while its own tresor's issuer has no `sessions` of that audience; `ci/entra-own-values.yaml` is the whole entry.
- `global.idp.tresorServiceEquals`, `global.idp.tresorServiceClientClaim`, rendered as `equals` and `client_claim`. With
  `install.tresor` the chart refuses none, and `azp` without `equals`, naming what to set: Keycloak `client_id`; Entra `idtyp`
  with `equals: app` and `client_claim: azp`.

### What the administrator does once (identity.md, *Microsoft Entra ID*)

1. The nodes' API: the delegated permission Azure Storage `user_impersonation`, with admin consent; a federated
   credential for tresor-server's ServiceAccount (the cluster's OIDC issuer).
2. tresor's API **and the nodes' API**: the optional access token claim `idtyp`. The claim is set per registration, and
   tresor's `service` rule reads the tokens of both: an application's token for the nodes' API with no marker is taken
   for a person's (seen on tresor-server's test IdP), and the secrets granted to its roles are served to it.
3. The storage: a data role (`Storage Blob Data Reader`) or directory ACLs for the people.
4. A secret and the grants:

   ```sql
   CREATE PERSISTENT SECRET lake IN hugr_tresor (TYPE azure, PROVIDER access_token, ACCOUNT_NAME 'corplake',
     SCOPE 'abfss://data@corplake.dfs.core.windows.net/',
     ACCESS_TOKEN 'mint+exchange://https://storage.azure.com?scope=https://storage.azure.com/.default');
   CALL hugr_tresor.grant_secret('lake', 'role:analysts', ['use']);
   ACL ADMIN GRANT FUNCTION read_parquet TABLE TO ROLE analyst AS USER;
   ```

The page says what does not work, and why: a native user and a service's own token have no Entra user to exchange for;
a storage that asks for MFA the user's login did not have; a statement longer than the token's hour. And that secrets
are granted to roles and groups: a person's `sub` differs between the two applications.

### Not by a managed identity (found live, 2026-12-22)

The design had `client_auth: azure`: the application trusts tresor-server's managed identity. On AKS that identity's token
is itself got by a federated credential, and Entra refuses it as another's assertion (AADSTS700231). The application
trusts the cluster's issuer directly instead: `client_auth: file` with the chart's `exchangeToken`. One identity fewer, and
the cluster needs no workload-identity webhook.

### The doors' secret needs tresor's own exchange

`hugr_door` (spec 009) is read by a person directly, and minted by the issuer's `exchange`, never by `sessions.exchange`:
tresor's own application, a federated credential for tresor-server's ServiceAccount, the nodes' API's delegated
permission. Without it the secret is written and nobody can use it. tresor-server 0.11.3 is the first that takes a
secret for the sessions' audience (its spec 052): with 0.11.2 the platform does not install.

One `sessions` audience per issuer: two platforms on one tresor-server and one tenant cannot both use this, unless they
share the nodes' API.

### A session longer than its first token (found live, 2026-12-22)

A node asks tresor for the user's access once, when the session opens, for the life of the token it was opened with. The
client's renewed tokens never reach tresor. After 95 minutes a session still ran `SELECT 1`, and its read of the storage
was refused, `NoAuthenticationInformation`: with no access left tresor finds no secret, and the azure reader asks
without one. Nothing is read that the user may not read; the message does not say why. The fix is not here: the session
contract (duckdb-ext-common), duckdb-acl and tresor.

Fixed in hugr-node v0.6.10 (its spec 067; duckdb-acl 229, tresor 064). Checked live on AKS, 2026-12-22: past the first
token's end a session that renewed its token reads the open file and is refused the closed one, the access swapped while a
long read ran and the old one revoked. One that did not renew is refused with `… has expired - connect again`, runs
everything else, and reads again once it renews. Not tried there: a pool acting for a person across a renewal, quack.

## Testing

- Render: with and without `sessionsAudience`; the refusal of `azp` without `equals`; the Keycloak values unchanged.
- The Keycloak demo stays green: its path does not change.
- Live, a person's `hugr_door`: the token is the person's, for the nodes, and the console's node takes it.
- Live, the demo on AKS with Entra: two people, one file each may read; each reads their own by path and by mask, and is
  refused the other's, the second after the first has read it; a session longer than an hour goes on (above); a pool acting
  for a user; everything made is deleted after. **First of all**, a real token of
  each kind carries `idtyp: app`: a node's for tresor, and an application's for the nodes' API.

## Rollout

- `sessionsAudience` is set after every tresor-server replica runs a version with spec 050. Before a rollback it is
  removed and the nodes' grants are revoked.
- A person's `DELETE /v1/delegations` does not reach the grants made through a node: their `sub` differs. An
  administrator revokes those.

## Order

tresor-server 050 and tresor 063 (independent of each other) → their releases → hugr-node 066 → this → the live run.
The `equals` fix does not wait for any of them.

[identity.md]: ../../website/docs/install/identity.md
