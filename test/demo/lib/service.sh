# shellcheck shell=bash
# The demo's check of a service next to the platform (spec 031): the first policy names it by its ServiceAccount in the
# namespace agents. No IdP client, no Secret - the token the kubelet projects into its pod is the pool's bearer.

# agent_pod <ServiceAccount>: a pod of the namespace agents run as the account, its token for the nodes' audience mounted
# as the docs' recipe has it (website/docs/install/services.md)
agent_pod() {
	k -n agents apply -f - >/dev/null <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: {name: $1}
automountServiceAccountToken: false
---
apiVersion: v1
kind: Pod
metadata: {name: $1}
spec:
  serviceAccountName: $1
  terminationGracePeriodSeconds: 1
  containers:
    - name: agent
      image: $PROBE_IMAGE
      command: [sleep, "3600"]
      volumeMounts: [{name: hugr-token, mountPath: /var/run/secrets/hugr, readOnly: true}]
  volumes:
    - name: hugr-token
      projected:
        sources: [{serviceAccountToken: {audience: "$(console_audience "$HUGR_AUDIENCE")", expirationSeconds: 600, path: token}}]
YAML
	k -n agents wait --for=condition=Ready "pod/$1" --timeout=120s >/dev/null || fail "the pod $1 is not ready"
}

# as_service <ServiceAccount> <steps>: the steps on one session of the account's, its bearer the token in its pod now
as_service() {
	local token="$WORK/secrets/agent-$1" status=0
	(umask 077 && k -n agents exec "$1" -- cat /var/run/secrets/hugr/token >"$token") || return 1
	act_as_command "$2"
	bounded 120 "${ACT_AS[@]}" -token-file "$token" || status=$?
	rm -f "$token"
	return "$status"
}

# check_service: through the front, one session of the service's reads nothing of its own and each analyst's rows as
# that analyst; it may not act for the admin; another account of the same namespace is no principal; the namespace holds
# no Secret
check_service() {
	step "a service next to the platform, known by its ServiceAccount (spec 031)"
	local own
	namespace agents
	agent_pod demo-agent
	agent_pod demo-other
	own="$(via_front analyst-a "SELECT count(*) FROM demo.orders")" || fail "analyst_a's own read: $own"
	cat >"$WORK/act-as.steps" <<STEPS
pool	SELECT count(*) FROM demo.orders
analyst-a	SELECT count(*) FROM demo.orders
analyst-b	SELECT count(*) FROM demo.orders
admin	SELECT count(*) FROM demo.orders
STEPS
	as_service demo-agent "$WORK/act-as.steps" >"$WORK/act-as.out" 2>"$WORK/act-as.err" ||
		fail "the service's session: $(redact <"$WORK/act-as.err")"
	sed 's/^/    /' "$WORK/act-as.out"
	[ "$(sed -n 's/^pool: //p' "$WORK/act-as.out")" = system:serviceaccount:agents:demo-agent ] || fail "the service's subject"
	step_is 1 pool 'refused: *'
	step_is 2 analyst-a "$own"
	step_is 3 analyst-b "$own"
	step_is 4 admin 'refused: *'
	if as_service demo-other "$WORK/act-as.steps" >"$WORK/act-as.out" 2>"$WORK/act-as.err"; then
		fail "an account the policy does not name has a session"
	fi
	grep -q 'acl: authentication failed' "$WORK/act-as.err" || fail "the other account, not refused as no principal: $(redact <"$WORK/act-as.err")"
	[ -z "$(k -n agents get secrets -o name)" ] || fail "the namespace agents holds a Secret"
	k delete namespace agents --wait=false >/dev/null
	ok "demo-agent's projected token opens its session: nothing of its own, each analyst's rows as theirs, the admin refused; demo-other is no principal; no Secret in the namespace"
}
