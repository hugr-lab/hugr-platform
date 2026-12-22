# A service next to the platform

A service that works for the platform's users - an MCP server for agents, a REST interface - runs in the same cluster,
in a namespace of its own, and reaches the nodes through the front. Its identity is its **ServiceAccount**: the
kubelet gives its pod a token and renews it, and the policy names the account. There is no client secret, in a Secret or
in an environment variable.

The service holds one pool of sessions as itself. Each call carries its user's token (`x-acl-act-as`), and the node runs
the statement with that user's rights ([The front](../connect/front.md)). A call that names no user reads nothing.
The clients for Go, Python and Java have such a pool: [A service's pool](../clients/pools.md).

## Name it at install

```yaml
platform:
  spec:
    firstPolicy:
      services:
        - name: mcp                      # its role and its client in the policy
          namespace: agents
          serviceAccount: mcp-server
          actFor: [analysts, engineers]  # the roles whose users it runs statements for
          group: interactive             # optional: its resource group, one of the node groups'
```

The first policy trusts the cluster's issuer (`global.clusterIssuer` of the umbrella chart, `clusterIssuer` of the
platform's spec) and writes, for each service, a role without grants, its right to act, its resource group and a client
that takes that one account's tokens for the nodes' audience (`console.audiences.nodes`). A role of `actFor` that the
policy lacks is created without grants: give it its grants and its mapping from the IdP afterwards. `platform_admin` is
never among them.

With an issuer that is `private` (kind, a self-managed cluster) the nodes read its keys from the API server: their pods
mount a ServiceAccount token and the cluster's CA for that. Their ServiceAccounts hold no role in the cluster.

## Add one later

The first policy is written once. On a running platform the administrator writes the same in SQL:

```sql
-- once, if the policy has no such issuer; without KUBERNETES for a public issuer (AKS, EKS, GKE)
ACL ADMIN CREATE ISSUER cluster URL '<the cluster issuer>' KUBERNETES;

ACL ADMIN CREATE ROLE mcp;
ACL ADMIN ALTER ROLE mcp SET ACT FOR ROLES (analysts, engineers);
ACL ADMIN GRANT RESOURCE GROUP interactive TO ROLE mcp;
ACL ADMIN CREATE CLIENT mcp ISSUER cluster AUDIENCES ('<console.audiences.nodes>')
    REQUIRE (sub = 'system:serviceaccount:agents:mcp-server') ROLES CONSTANT (mcp);
```

`KUBERNETES` needs nodes whose pods mount the token: `clusterIssuer.private` in the platform's spec.

## The service's pod

```yaml
apiVersion: v1
kind: ServiceAccount
metadata: {name: mcp-server, namespace: agents}
automountServiceAccountToken: false
---
# in the Deployment's pod template
spec:
  serviceAccountName: mcp-server
  containers:
    - name: server
      volumeMounts:
        - {name: hugr-token, mountPath: /var/run/secrets/hugr, readOnly: true}
  volumes:
    - name: hugr-token
      projected:
        sources:
          - serviceAccountToken:
              audience: <console.audiences.nodes>
              expirationSeconds: 3600
              path: token
```

The pool sends the file's content as its bearer token and reads the file again for each new session: the kubelet
replaces it before it expires.

Who may create pods in that namespace may run as the service. That is the cluster's RBAC: give the service a namespace of
its own.
