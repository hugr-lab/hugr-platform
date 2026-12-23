# shellcheck shell=bash
# The IdP on kind and minikube (spec 004): Keycloak in the cluster. A node's client is authenticated by its
# ServiceAccount token (federated-jwt, no secret); the demo's principals are confidential clients.
#
# What every IdP file defines for the rest of the run:
#   IDP_NAME, IDP_ISSUER                    who issues the nodes' and the principals' tokens
#   IDP_FEDERATION_AUDIENCE                 a node's ServiceAccount token's audience (empty: the platform's default)
#   TRESOR_AUDIENCE, TRESOR_SCOPE           the nodes' and the seeder's tokens for tresor (the scope may be empty)
#   TRESOR_ROLES_CLAIM, TRESOR_GROUPS_CLAIM, TRESOR_SERVICE_CLAIM   how tresor reads them (the groups claim may be empty)
#   TRESOR_SERVICE_EQUALS                   the service claim's value (empty: the claim is on a service's tokens only)
#   DOORS_ROLE                              who else uses the doors' secret (Entra: the person who runs the demo)
#   SESSIONS_AUDIENCE                       the nodes hand their sessions' tokens to tresor as they are (spec 033; Entra)
#   NODES_PRINCIPAL                         the tresor principal every node's identity is: the nodes' secrets go to it
#   HUGR_AUDIENCE, HUGR_ROLES_CLAIM         the principals' tokens for the nodes
#   group_client_id <g>                     the group's identity.clientID
#   principal_id <p>                        a principal's client id (p: seeder, analyst-a, analyst-b, admin, pool)
#   console_audience <aud>                  how the console's browser names an audience it asks a token for (spec 003)
#   install_idp, idp_checker_up, token_flags   the install; the checker's way to the token endpoint
#
# A run of its own (the load test, spec 020) adds principals to the realm: HUGR_DEMO_EXTRA_PRINCIPALS lists them as
# `name:role[,role][:claim=value[,claim=value]]` separated by spaces - a confidential client demo-<name> (its secret in
# the run's secrets, principal-<name>), the realm roles, and each claim a constant of its tokens.
KEYCLOAK_IMAGE="${KEYCLOAK_IMAGE:-quay.io/keycloak/keycloak:26.6.4}"
IDP_NAME=Keycloak
IDP_ISSUER="https://keycloak.idp.svc:8443/realms/hugr"
# Keycloak's federated client authentication takes the realm's issuer as the assertion's audience
IDP_FEDERATION_AUDIENCE="$IDP_ISSUER"
TRESOR_AUDIENCE=duckdb-secrets
TRESOR_SCOPE=""
TRESOR_ROLES_CLAIM=realm_access.roles
TRESOR_GROUPS_CLAIM=groups
TRESOR_SERVICE_CLAIM=client_id
SESSIONS_AUDIENCE="" # the node exchanges a session's token itself
TRESOR_SERVICE_EQUALS="" # a person's token has no client_id
TRESOR_SERVICE_CLIENT_CLAIM=client_id # azp names the node in a token the node exchanged for an application
# the nodes' identities are one Keycloak group (the owner, 2026-10-18): tresor grants to role: and group: only
NODES_PRINCIPAL=group:hugr-nodes
HUGR_AUDIENCE=hugr
HUGR_ROLES_CLAIM=realm_access.roles
# a person's desktop tool (the DBeaver plugin, the JDBC driver - acl-clients specs 014/015): the public client the
# nodes' issuer names for a password sign-in through the front, which the node runs in the cluster (duckdb-acl spec
# 064), and for the browser and the device code, which need keycloak.idp.svc reachable from the person's machine
DEMO_DESKTOP_CLIENT=hugr-desktop
CONSOLE_CLIENT_ID=hugr-console
# tresor's exchange client (spec 009): the doors' token tresor mints carries it as its azp - the policy's client tresor
TRESOR_EXCHANGE_CLIENT=duckdb-secrets
DOORS_ROLE="" # the administrators use hugr_door
KC_PORT=""

# the client is named by its subject: the flow sends client_id, and Keycloak's federated authentication takes only
# the assertion's sub there
group_client_id() { echo "system:serviceaccount:hugr:hugr-node-$1"; }
principal_id() { echo "demo-$1"; }
# a Keycloak token carries its audiences by the client's mappers: the console's own token, named as it is
console_audience() { echo "$1"; }

idp_checker_up() { KC_PORT="$(forward idp svc/keycloak 8443)"; }
token_flags() {
	echo "-token-url https://127.0.0.1:$KC_PORT/realms/hugr/protocol/openid-connect/token -token-host keycloak.idp.svc"
}

install_idp() {
	step "Keycloak: the realm hugr - the nodes by their ServiceAccount tokens, no secret of theirs"
	namespace idp
	ca_cert keycloak keycloak.idp.svc
	local cert
	cert="$(tls_secret idp keycloak-tls keycloak)"
	local sa_issuer
	sa_issuer="$(k get --raw /.well-known/openid-configuration | python3 -c 'import json,sys; print(json.load(sys.stdin)["issuer"])')"
	local p
	for p in seeder analyst-a analyst-b admin breakglass pool; do secret_file "principal-$p" openssl rand -hex 24 >/dev/null; done
	local extra
	for extra in ${HUGR_DEMO_EXTRA_PRINCIPALS:-}; do secret_file "principal-${extra%%:*}" openssl rand -hex 24 >/dev/null; done
	# the console stand's person (spec 003: `run.sh <provider> console`) - a password made for the run, never printed
	secret_file person-operator openssl rand -hex 16 >/dev/null
	# the secrets are read from their files: neither an argument nor the environment carries one
	python3 - "$WORK/realm.json" "$WORK/secrets" "$sa_issuer" "https://127.0.0.1:$STAND_CONSOLE_PORT" \
		"system:serviceaccount:$TRESOR_NS:tresor" "${IDENTITIES_[@]}" "${B_GROUPS_[@]/#/$B_NS/}" <<'PY'
import json, os, sys
out, secrets, sa_issuer, console, tresor_sa, groups = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5], sys.argv[6:]
# console: the console stand's forwarded origin (stand.sh)
secret = lambda p: open(os.path.join(secrets, "principal-" + p)).read().strip()
aud = lambda audience: {"name": "aud-" + audience, "protocol": "openid-connect", "protocolMapper": "oidc-audience-mapper",
                        "config": {"included.custom.audience": audience, "access.token.claim": "true"}}
# the client's id as a claim, whatever scopes an imported service account gets (tresor's service claim)
client_id = {"name": "client_id", "protocol": "openid-connect", "protocolMapper": "oidc-usersessionmodel-note-mapper",
             "config": {"user.session.note": "client_id", "claim.name": "client_id", "access.token.claim": "true",
                        "jsonType.label": "String"}}
# spec 019: a node acts for its sessions at tresor - it exchanges the session's token with its own client, and Keycloak's
# standard exchange takes only a requester the subject token names: a person's token names the nodes' clients of the
# platforms it opens sessions on (acl still checks its own audience, hugr)
node_aud = lambda subject: {"name": "aud-" + subject.replace(":", "-"), "protocol": "openid-connect",
                            "protocolMapper": "oidc-audience-mapper",
                            "config": {"included.client.audience": subject, "access.token.claim": "true"}}
def caller(cid, secret, *audiences, nodes=()):
    return {"clientId": cid, "secret": secret, "publicClient": False, "standardFlowEnabled": False,
            "serviceAccountsEnabled": True,
            "protocolMappers": [aud(a) for a in audiences] + [node_aud(n) for n in nodes] + [client_id]}
# multivalued: Keycloak 26.6.4 writes it into the mapper's cached config at every token, with no lock. Two pods of a group
# signing in at once then got "groups": "hugr-nodes" (no list) or none, and the group's nodes were refused the catalog's
# secret. Written here, it is no longer added at run time
groups_claim = {"name": "groups", "protocol": "openid-connect", "protocolMapper": "oidc-group-membership-mapper",
                "config": {"claim.name": "groups", "full.path": "false", "access.token.claim": "true",
                           "multivalued": "true"}}
nodes, node_users, node_subjects = [], [], {}
for entry in groups:
    # a group of platform A's (namespace hugr), or <namespace>/<group> of platform B's (spec 014): B's nodes are a
    # Keycloak group of their own, so tresor never hands them A's catalog
    ns, g = entry.split("/", 1) if "/" in entry else ("hugr", entry)
    prefix = "hugr" if ns == "hugr" else ns
    subject = f"system:serviceaccount:{ns}:hugr-node-{g}"
    node_subjects.setdefault(ns, []).append(subject)
    # the client is named by its subject: the flow sends client_id, and Keycloak's federated authentication takes
    # only the assertion's sub there
    nodes.append({"clientId": subject, "publicClient": False, "standardFlowEnabled": False,
                  "serviceAccountsEnabled": True, "clientAuthenticatorType": "federated-jwt",
                  # spec 019: it exchanges its sessions' tokens for tresor's (ACT_FOR_SESSIONS)
                  "attributes": {"jwt.credential.issuer": "k8s", "jwt.credential.sub": subject,
                                 "standard.token.exchange.enabled": "true"},
                  "protocolMappers": [aud("duckdb-secrets"), groups_claim, client_id]})
    # every node's identity is in one group: tresor grants the nodes' secrets to it (the owner, 2026-10-18)
    # and holds the nodes' role, the one tresor's actor rule names (tresor-server 0.7.5): only these accounts hold it
    node_users.append({"username": f"service-account-{prefix}-node-{g}", "enabled": True, "serviceAccountClientId": subject,
                       "groups": [f"/{prefix}-nodes"], "realmRoles": ["hugr_node"]})
# spec 020: a run's own principals - name:role[,role][:claim=value[,claim=value]] - whose sessions the nodes act for
# (spec 019: their tokens name the nodes' clients)
extra_clients, extra_users, extra_roles = [], [], []
for spec in os.environ.get("HUGR_DEMO_EXTRA_PRINCIPALS", "").split():
    parts = spec.split(":")
    name, roles = parts[0], [r for r in parts[1].split(",") if r]
    claims = dict(c.split("=", 1) for c in parts[2].split(",") if c) if len(parts) > 2 else {}
    client = caller("demo-" + name, secret(name), "hugr", nodes=node_subjects["hugr"])
    client["protocolMappers"] += [{"name": "claim-" + k, "protocol": "openid-connect",
                                   "protocolMapper": "oidc-hardcoded-claim-mapper",
                                   "config": {"claim.name": k, "claim.value": v, "jsonType.label": "String",
                                              "access.token.claim": "true"}} for k, v in claims.items()]
    extra_clients.append(client)
    extra_users.append({"username": "service-account-demo-" + name, "enabled": True,
                        "serviceAccountClientId": "demo-" + name, "realmRoles": roles})
    extra_roles += [r for r in roles if r not in extra_roles]
realm = {
    "realm": "hugr", "enabled": True, "eventsEnabled": True, "enabledEventTypes": ["CLIENT_LOGIN", "CLIENT_LOGIN_ERROR"],
    "roles": {"realm": [{"name": n} for n in ["hugr_node", "analyst_a", "analyst_b", "platform_admin", "node_breakglass",
                                              "demo_seeder", "secrets_admin", "mcp_pool"] + extra_roles]},
    "groups": [{"name": "hugr-nodes", "path": "/hugr-nodes"}, {"name": "hugr-b-nodes", "path": "/hugr-b-nodes"}],
    # the cluster's ServiceAccount issuer: Keycloak reads its keys with its own ServiceAccount token
    "identityProviders": [{"alias": "k8s", "providerId": "kubernetes", "enabled": True, "config": {"issuer": sa_issuer}}],
    "clients": nodes + [
        caller("demo-seeder", secret("seeder"), "duckdb-secrets"),
        caller("demo-analyst-a", secret("analyst-a"), "hugr", nodes=node_subjects["hugr"]),
        caller("demo-analyst-b", secret("analyst-b"), "hugr", nodes=node_subjects["hugr"]),
        # the admin reads the doors' secret through the console's /tresor too, as the SQL page does (spec 009)
        # ... and administers platform B (spec 014): B's first policy's platform_admin, by B's audience - its sessions
        # run on both platforms' nodes
        caller("demo-admin", secret("admin"), "hugr", "duckdb-secrets", "hugr-b",
               nodes=[n for subjects in node_subjects.values() for n in subjects]),
        caller("demo-breakglass", secret("breakglass"), "hugr", nodes=node_subjects["hugr"]),
        # a service's pool (duckdb-acl spec 223): its own session acts for the analysts' statements
        caller("demo-pool", secret("pool"), "hugr", nodes=node_subjects["hugr"]),
        # the desktop tool's public client: the password grant the node runs, the browser's PKCE on a loopback port,
        # the device code; its tokens are for the nodes, and name them (spec 019: they act for its sessions)
        {"clientId": "hugr-desktop", "publicClient": True, "standardFlowEnabled": True, "directAccessGrantsEnabled": True,
         "redirectUris": ["http://127.0.0.1/*"],
         "attributes": {"pkce.code.challenge.method": "S256", "oauth2.device.authorization.grant.enabled": "true"},
         "protocolMappers": [aud("hugr")] + [node_aud(n) for n in node_subjects["hugr"]]},
        {"clientId": "hugr-console", "publicClient": True, "standardFlowEnabled": True, "directAccessGrantsEnabled": False,
         "redirectUris": [console + "/*"], "webOrigins": [console],
         "attributes": {"pkce.code.challenge.method": "S256", "post.logout.redirect.uris": console + "/*"},
         "protocolMappers": [aud("hugr"), aud("duckdb-secrets")] + [node_aud(n) for n in node_subjects["hugr"]]},
        # tresor-server's exchange client (spec 009): it mints the doors' token for its reader. Named as tresor's
        # audience - Keycloak exchanges only for a client the subject token is meant for - and authenticated by
        # tresor's projected ServiceAccount token (no secret; tresor sends no client_id). It may ask the nodes'
        # audience, the client hugr here: the minted token's azp is duckdb-secrets, the policy's client tresor
        {"clientId": "duckdb-secrets", "publicClient": False, "standardFlowEnabled": False,
         "serviceAccountsEnabled": False, "clientAuthenticatorType": "federated-jwt",
         # spec 014: the tokens it mints live 2 minutes - a link to platform B must outlive its token (reconnects)
         "attributes": {"jwt.credential.issuer": "k8s", "jwt.credential.sub": tresor_sa,
                        "standard.token.exchange.enabled": "true", "access.token.lifespan": "120"},
         "protocolMappers": [{"name": "aud-hugr-client", "protocol": "openid-connect",
                              "protocolMapper": "oidc-audience-mapper",
                              "config": {"included.client.audience": "hugr", "access.token.claim": "true"}},
                             # spec 014: platform B's audience, for the link A's node holds to B
                             {"name": "aud-hugr-b-client", "protocol": "openid-connect",
                              "protocolMapper": "oidc-audience-mapper",
                              "config": {"included.client.audience": "hugr-b", "access.token.claim": "true"}}]},
        {"clientId": "hugr", "publicClient": False, "standardFlowEnabled": False},
        {"clientId": "hugr-b", "publicClient": False, "standardFlowEnabled": False},
    ] + extra_clients,
    # the console's public client (spec 003): a browser signs a person in by PKCE on this machine's forwarded port; the
    # token carries the nodes' audience and tresor's (Keycloak puts both in one token)
    "users": node_users + [
        {"username": "service-account-demo-seeder", "enabled": True, "serviceAccountClientId": "demo-seeder", "realmRoles": ["demo_seeder"]},
        {"username": "service-account-demo-analyst-a", "enabled": True, "serviceAccountClientId": "demo-analyst-a", "realmRoles": ["analyst_a"]},
        {"username": "service-account-demo-analyst-b", "enabled": True, "serviceAccountClientId": "demo-analyst-b", "realmRoles": ["analyst_b"]},
        {"username": "service-account-demo-admin", "enabled": True, "serviceAccountClientId": "demo-admin", "realmRoles": ["platform_admin"]},
        {"username": "service-account-demo-breakglass", "enabled": True, "serviceAccountClientId": "demo-breakglass", "realmRoles": ["node_breakglass"]},
        {"username": "service-account-demo-pool", "enabled": True, "serviceAccountClientId": "demo-pool", "realmRoles": ["mcp_pool"]},
        # the platform's operator, a person: the cluster and policy bundles (the console's every page), an admin of
        # tresor's by a role of its own (its console mounted; never the seeder's, which holds the first deployment's
        # grants), offline_access for the console's refresh token
        {"username": "operator", "enabled": True, "email": "operator@example.test", "emailVerified": True,
         "firstName": "Platform", "lastName": "Operator",
         "credentials": [{"type": "password", "value": open(os.path.join(secrets, "person-operator")).read().strip(),
                          "temporary": False}],
         "realmRoles": ["platform_admin", "secrets_admin", "offline_access"]},
    ] + extra_users,
}
json.dump(realm, open(out, "w"))
PY
	# Keycloak's first admin is the run's: without one, its welcome page lets any local process through the
	# port-forward create it
	k -n idp delete secret kc-bootstrap --ignore-not-found >/dev/null
	k -n idp create secret generic kc-bootstrap --from-file=password="$(secret_file kc-bootstrap openssl rand -hex 24)" >/dev/null
	k -n idp delete secret kc-realm --ignore-not-found >/dev/null
	k -n idp create secret generic kc-realm --from-file=realm.json="$WORK/realm.json" >/dev/null
	# Keycloak imports a realm it does not have: a changed realm rolls its pod (start-dev keeps nothing)
	local realm_hash
	realm_hash="$(openssl dgst -sha256 -r "$WORK/realm.json" | cut -c1-16)"
	rm -f "$WORK/realm.json"
	k apply -f - >/dev/null <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: {name: keycloak, namespace: idp}
---
# Keycloak reads the cluster's ServiceAccount issuer (discovery, keys) with its own token
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: hugr-demo-kc-issuer-discovery}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: system:service-account-issuer-discovery}
subjects: [{kind: ServiceAccount, name: keycloak, namespace: idp}]
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: keycloak, namespace: idp}
spec:
  selector: {matchLabels: {app: keycloak}}
  template:
    metadata: {labels: {app: keycloak}, annotations: {hugr.demo/realm: "$realm_hash"}}
    spec:
      serviceAccountName: keycloak
      containers:
        - name: keycloak
          image: $KEYCLOAK_IMAGE
          args: [start-dev, --import-realm, --https-port=8443, --https-certificate-file=/tls/tls.crt,
                 --https-certificate-key-file=/tls/tls.key, --hostname=https://keycloak.idp.svc:8443,
                 --truststore-paths=/var/run/secrets/kubernetes.io/serviceaccount/ca.crt]
          env:
            - {name: KC_BOOTSTRAP_ADMIN_USERNAME, value: demo-admin}
            - name: KC_BOOTSTRAP_ADMIN_PASSWORD
              valueFrom: {secretKeyRef: {name: kc-bootstrap, key: password}}
          ports: [{containerPort: 8443}]
          readinessProbe: {httpGet: {path: /realms/hugr, port: 8443, scheme: HTTPS}, periodSeconds: 5, failureThreshold: 60}
          resources: {requests: {cpu: 100m, memory: 512Mi}}
          volumeMounts:
            - {name: tls, mountPath: /tls, readOnly: true}
            - {name: realm, mountPath: /opt/keycloak/data/import, readOnly: true}
      volumes:
        - {name: tls, secret: {secretName: keycloak-tls}}
        - {name: realm, secret: {secretName: kc-realm}}
---
apiVersion: v1
kind: Service
metadata: {name: keycloak, namespace: idp}
spec: {selector: {app: keycloak}, ports: [{port: 8443, targetPort: 8443}]}
YAML
	[ -z "$cert" ] || k -n idp rollout restart deploy/keycloak >/dev/null
	rollout idp keycloak 420s
	ok "Keycloak in idp: the realm hugr at $IDP_ISSUER, the ServiceAccount issuer $sa_issuer"
}
