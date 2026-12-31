#!/usr/bin/env bash
# The umbrella's render tests (spec 005): what its values wire into the services' configs, and what its checks refuse.
# Run by `make chart` after `helm dependency build charts/hugr`.
set -euo pipefail
CHART="$(cd "$(dirname "$0")/.." && pwd)"
EXAMPLE="$CHART/ci/example-values.yaml"
OWN="$CHART/ci/own-values.yaml"
OUT="$(mktemp)"
trap 'rm -f "$OUT"' EXIT

render() { helm template hugr "$CHART" -n hugr -f "$EXAMPLE" "$@"; }
fail() {
	echo "FAIL: $*" >&2
	exit 1
}
# renders <what> <pattern> [helm args]: the render holds the line
renders() {
	local what="$1" pattern="$2"
	shift 2
	render "$@" >"$OUT" || fail "$what: the render failed"
	grep -Eq -- "$pattern" "$OUT" || fail "$what: no line matches $pattern"
	echo "ok: $what"
}
# refuses <what> <message> [helm args]: the render fails, naming why
refuses() {
	local what="$1" message="$2"
	shift 2
	if render "$@" >"$OUT" 2>&1; then
		fail "$what: rendered"
	fi
	grep -Fq -- "$message" "$OUT" || fail "$what: refused, but not with \"$message\": $(tail -1 "$OUT")"
	echo "ok: $what refused"
}

# --- the default: every part given by its address ---------------------------------------------------------------------
render >"$OUT" || fail "the external parts: the render failed"
! grep -Eq '^kind: (Namespace|StatefulSet)$' "$OUT" && ! grep -q 'hugr-init-secrets' "$OUT" ||
	fail "given every part, the umbrella runs one of its own"
echo "ok: given every part, the umbrella runs none of its own"
renders "the given tresor is the platform's" '^    host: tresor[.]example[.]net:443$'
renders "the given channel is the platform's repository" '^    prefix: https://kista[.]example[.]net/hugr/platform$'
renders "the first groups wait for the operator's webhook" 'command: \[/hugr-init, --phase, webhook, --platform, "hugr"\]'
renders "hugr-init writes into the given tresor" 'url: "https://tresor[.]example[.]net:443"'
renders "hugr-init makes the catalog on the given server" 'host: "hugr-pg[.]example[.]net"'
renders "the given parts' private CAs reach the platform's bundle" 'hugr-private-cas/repository[.]crt'
# spec 009: the doors' secret, its token minted for the nodes' audience (the console's), required
renders "hugr-init writes the doors' secret for the nodes' API's client id" '^      audience: "00000000-0000-0000-0000-00000000a001"$'
renders "the doors' secret names the doors" 'scopes: \["quack:console[.]hugr[.]example:443","quack:hugr[.]example:9494"\]'
refuses "an install naming no door" "hugrInit.door.scopes names the quack doors" --set 'hugr-platform.hugrInit.door.scopes=null'
refuses "an install naming nobody at the doors" "hugrInit.door.grants names who may use" \
	--set 'hugr-platform.hugrInit.door.grants=null'
refuses "Entra's api:// URI as the doors' audience" "not its api:// URI" --set 'hugr-platform.hugrInit.door.audience='
# spec 030: the front's address for the console's card; its certificate the internal CA's unless the installer brings one
renders "the front's certificate is the internal CA's when none is brought" '^      internalCA: true$'
renders "the front's address passes to the platform" '^      host: hugr[.]example[.]org$' --set 'hugr-platform.front.address.host=hugr.example.org'
refuses "a loopback front address" "is a loopback address" --set 'hugr-platform.front.address.host=127.0.0.1'
render --set 'hugr-platform.front.secretName=hugr-front-corp' >"$OUT" || fail "the administrator's certificate: the render failed"
! grep -Eq '^      internalCA: true$' "$OUT" || fail "the administrator's certificate is marked the internal CA's"
render --set 'hugr-platform.platform.spec.front.certificate.secretName=hugr-front-corp' >"$OUT" ||
	fail "the platform's own front Secret: the render failed"
! grep -Eq '^      internalCA: true$' "$OUT" || fail "a front Secret named in the platform's spec is marked the internal CA's"
echo "ok: a front Secret named in the platform's spec is not the internal CA's"
echo "ok: the administrator's own certificate is not the internal CA's"
# spec 017: the nodes use every native user, by the rule hugr-init writes; none without their principal
renders "hugr-init gives the nodes use of the native users" '^      nodesPrincipal: "role:hugr_node"$'
render --set global.idp.nodesPrincipal= >"$OUT" || fail "an external tresor without the nodes' principal: the render failed"
! grep -q 'nodesPrincipal' "$OUT" || fail "an external tresor without the nodes' principal: hugr-init writes a rule"
echo "ok: an external tresor without the nodes' principal: no rule"
refuses "a client as the nodes' principal" "is the nodes' role:... or group:..." --set global.idp.nodesPrincipal=client:x
renders "the doors' audience defaults to the nodes' (Keycloak)" '^      audience: "hugr"$' \
	--set 'hugr-platform.hugrInit.door.audience=' --set 'hugr-platform.platform.spec.console.audiences.nodes=hugr'
refuses "a tresor neither given nor its own" "global.tresor.host is required" --set global.tresor.host=
# spec 031: the cluster's issuer reaches the platform, private a boolean
renders "the platform knows the cluster's own issuer" '^    private: true$'
renders "...and its url" '^    url: https://kubernetes[.]default[.]svc[.]cluster[.]local$'
renders "a public cluster issuer is not private" '^    private: false$' \
	--set global.clusterIssuer.private=false --set tresor.clusterIssuer.enabled=false
renders "a service next to the platform is the first policy's" 'serviceAccount: mcp-server'
# spec 024: hugr_node from hugr-lab's extension repository, the image's release; kista optional
renders "hugr_node's source is hugr-lab's extension repository" '^    - name: hugr$'
renders "the source hugr is its stable channel" '^      url: https://extensions[.]hugr-lab[.]com/stable$'
# the release is the values' own: the image and the extension move together, whatever the number
node="$(sed -n 's|^ *image: ghcr[.]io/hugr-lab/hugr-node:\(v[0-9.]*\)$|\1|p' "$CHART/values.yaml")"
[[ "$node" =~ ^v[0-9]+[.][0-9]+[.][0-9]+$ ]] || fail "the values name no one release of hugr-node: '$node'"
renders "hugr_node comes from the source hugr, the image's release" "^      version: ${node//./[.]}\$"
render --set global.repository.prefix= >"$OUT" || fail "no kista: the render failed"
! grep -Eq '^    - name: kista$|^  repository:$' "$OUT" || fail "no kista: the platform still lists one"
grep -Eq '^      url: https://extensions[.]hugr-lab[.]com/stable$' "$OUT" || fail "no kista: no source hugr"
echo "ok: no kista given nor its own - the platform lists none, hugr_node from hugr-lab's extension repository"
refuses "its own kista not written again as global.repository.own" "global.repository.own must be install.kista" \
	-f "$OWN" --set global.repository.own=false
refuses "a database neither given nor its own" "global.database.host is required" --set global.database.host=
refuses "a tresor given and its own" "install.tresor runs the umbrella's own" --set install.tresor=true
refuses "a tresor host with a scheme" "host[:port], no scheme" --set global.tresor.host=https://tresor.example.net
refuses "a channel over http" "the channel's https prefix" --set global.repository.prefix=http://kista.example.net/x
# --- its own parts --------------------------------------------------------------------------------------------------
own() { renders "$@" -f "$OWN"; }
own "its own tresor tells a service by idtyp (Entra)" '^        equals: app$'
own "a claim only a service carries needs no value (Keycloak)" '^        claim: client_id$' \
	--set global.idp.tresorServiceClaim=client_id --set global.idp.tresorServiceEquals= \
	--set global.idp.tresorServiceClientClaim=
own "Keycloak: an application is named by client_id, never by the node that exchanged its token" \
	'^        client_claim: client_id$' \
	--set global.idp.tresorServiceClaim=client_id --set global.idp.tresorServiceEquals= \
	--set global.idp.tresorServiceClientClaim=
refuses "azp alone as the service's claim" "not azp alone" -f "$OWN" --set global.idp.tresorServiceClaim=azp \
	--set global.idp.tresorServiceEquals=
refuses "no service's claim" "not azp alone" -f "$OWN" --set global.idp.tresorServiceClaim=
# spec 033: the sessions' audience reaches the platform, and its own tresor has to take it
renders "the sessions' audience reaches the platform" '^    sessionAudience: nodes-api$' \
	--set global.idp.sessionsAudience=nodes-api
render >"$OUT" || fail "no sessions' audience: the render failed"
! grep -Eq 'sessionAudience: .*[a-z0-9]' "$OUT" || fail "no sessions' audience: the platform names one"
echo "ok: no sessions' audience, none in the platform"
refuses "a sessions' audience its own tresor does not take" "must give the issuer" -f "$OWN" \
	--set global.idp.sessionsAudience=nodes-api
own "a sessions' audience its own tresor takes" '^        audience: 00000000-0000-0000-0000-00000000a001$' \
	-f "$CHART/ci/entra-own-values.yaml"
own "its own tresor serves https on 443" 'port: 443, targetPort: http'
own "its own tresor keeps its state on SQLite" '^      kind: sqlite$'
own "its own tresor's KEK is its Secret" 'key_file: /var/run/tresor/kek/key'
own "a private IdP's CA is its own tresor's for that issuer" 'ca_file: /var/run/tresor/cas/idp.crt' \
	--set-string global.idp.caCert=PEM
own "the IdP's groups claim reaches its own tresor" 'groups_claim: groups' --set global.idp.tresorGroupsClaim=groups
own "its own kista signs with the key in its Secret" '^        kind: kubesecret$'
own "its own kista's channel names that key" 'key: keys:channel'
own "a release version is its own kista's release kind" '^ +- kind: release$'
own "a commit's version is its own kista's dev kind" '^ +- kind: dev$' --set global.duckdbVersion=f8f3f4dcd9
own "its own database is a PostgreSQL 18 pod" 'image: "postgres:18"'
own "its own database serves TLS" 'ssl_cert_file=/var/run/postgres/tls/tls.crt'
own "hugr-init makes the catalog on its own database" 'host: "postgres[.]hugr-database[.]svc"'
own "the secrets phase runs for its own parts" 'command: \[/hugr-init, --phase, secrets'
refuses "its own kista without the installer's statement" "global.etcdEncryptionAtRest" -f "$OWN" \
	--set global.etcdEncryptionAtRest=false
refuses "an admins list without hugr-init" "must keep hugr-init's entry" -f "$OWN" \
	--set 'tresor.config.policy.admins={role:x}'
# spec 017: its own tresor's nodes administer the type acl_user, from the IdP's issuer; the entry kept and required
render -f "$OWN" >"$OUT" || fail "the own parts: the render failed"
python3 - "$OUT" <<'PY1' || fail "its own tresor's entry for the nodes"
import sys
out = open(sys.argv[1]).read()
entry = ("      - issuer: https://login.microsoftonline.com/00000000-0000-0000-0000-000000000000/v2.0\n"
         "        principal: role:hugr_node\n        types:\n        - acl_user\n")
assert out.count(entry) == 1, "the nodes' entry"
PY1
echo "ok: its own tresor lets the nodes administer the native users"
# spec 022: its own tresor gives the operator its role, by the operator's exact subject at the cluster issuer
python3 - "$OUT" <<'PY022' || fail "its own tresor's role for the operator"
import sys
out = open(sys.argv[1]).read()
rule = ("      role_rules:\n      - roles:\n        - hugr-orchestrator\n"
        "        subject: system:serviceaccount:hugr:hugr-platform\n"
        "      - roles:\n        - hugr-front\n        subject: system:serviceaccount:hugr:hugr-front\n")
assert out.count(rule) == 1, "the operator's and the front's role rules"
assert "name: HUGR_TRESOR_AUDIENCE" in out, "the audience of the front's token (spec 035)"
PY022
echo "ok: its own tresor gives the operator and the front their roles"
# spec 021: its own tresor makes the store's signing secret at the first deploy - the key generated inside it - and
# grants its use to the operator's role alone
python3 - "$OUT" <<'PY021' || fail "its own tresor's signing secret"
import sys
out = open(sys.argv[1]).read()
entry = ("    - grants:\n      - role:hugr-orchestrator\n      name: hugr-extension-signing\n      params:\n"
         "        algorithm: rsa-2048-pkcs1v15-sha256\n        sign: mint+sign://generate\n"
         "      type: hugr_extension_signing\n")
assert out.count(entry) == 1, "the signing secret's seed entry"
PY021
echo "ok: its own tresor seeds the signing secret, granted to the operator's role"
grep -q 'name: hugr-tresor-ca' "$OUT" && grep -q 'value: /var/run/tresor/seed-ca/ca.crt\|seed-ca' "$OUT" ||
	fail "its own tresor's seed Job does not trust the service's CA"
echo "ok: its own tresor's seed Job trusts the service's own CA"
init_entry='subject:{{ .Values.global.clusterIssuer.url }}|system:serviceaccount:{{ .Release.Namespace }}:hugr-init'
nodes_entry='{"principal":"{{ .Values.global.idp.nodesPrincipal }}","issuer":"{{ .Values.global.idp.issuer }}","types":["acl_user"]}'
own "a list of its own keeping both entries" '^      - role:x$' \
	--set-json "tresor.config.policy.admins=[\"$init_entry\",$nodes_entry,\"role:x\"]"
refuses "its own tresor without the nodes' principal" "global.idp.nodesPrincipal is the nodes'" -f "$OWN" \
	--set global.idp.nodesPrincipal=
refuses "an admins list without the nodes" "must keep the nodes' entry" -f "$OWN" \
	--set-json "tresor.config.policy.admins=[\"$init_entry\"]"
refuses "the nodes given more than acl_user" "must keep the nodes' entry" -f "$OWN" \
	--set-json "tresor.config.policy.admins=[\"$init_entry\",${nodes_entry/\"acl_user\"/\"acl_user\",\"http\"}]"
refuses "a tresor namespace other than global's" "tresor.namespaceOverride must be global.namespaces.tresor" -f "$OWN" \
	--set tresor.namespaceOverride=elsewhere
# its own tresor is SQLite's one writer: more replicas are refused, never rendered as one
refuses "its own tresor on SQLite with two replicas" "which serves with one replica" -f "$OWN" --set tresor.replicas=2
# the secrets phase's right: each part's own Secret by name, and the database's administrator copy
render -f "$OWN" >"$OUT" || fail "the own parts: the render failed"
python3 - "$OUT" <<'PY2' || fail "the secrets phase's rights"
import sys
docs = open(sys.argv[1]).read().split("\n---")
roles = {d.split("namespace: ")[1].split("\n")[0]: d for d in docs if "kind: Role\n" in d and "name: hugr-init-secrets" in d}
assert set(roles) == {"hugr", "hugr-tresor", "hugr-kista", "hugr-database"}, sorted(roles)
for ns, name in [("hugr-tresor", "tresor-kek"), ("hugr-kista", "kista-channel-key"), ("hugr-database", "postgres-superuser"),
                 ("hugr", "hugr-init-db-admin")]:
    assert f"resourceNames: [{name}]" in roles[ns], (ns, name)
assert "verbs: [get, update]" in roles["hugr"], "the administrator's copy"
PY2
echo "ok: the secrets phase may read only its own Secrets by name in each part's namespace"
# spec 008: the CRDs applied before an upgrade, by a hook whose right is the two CRDs only
render >"$OUT"
python3 - "$OUT" <<'PY3' || fail "the CRDs' pre-upgrade hook"
import re, sys
docs = sys.argv[1] and open(sys.argv[1]).read().split("\n---")
job = [d for d in docs if "kind: Job" in d and "name: hugr-crds" in d]
assert len(job) == 1 and "helm.sh/hook: pre-upgrade" in job[0] and "--phase, crds" in job[0], "the Job"
role = [d for d in docs if "kind: ClusterRole\n" in d and "hugr-crds" in d]
assert len(role) == 1, "the ClusterRole"
assert "resourceNames: [hugrplatforms.platform.hugr.io, hugrnodegroups.platform.hugr.io]" in role[0], "its names"
assert "verbs: [get, patch]" in role[0] and role[0].count("verbs:") == 1, "its verbs"
PY3
echo "ok: the CRDs are applied before an upgrade by a hook whose right is the two CRDs only"
echo "PASS: the umbrella's renders"
