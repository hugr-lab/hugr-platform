# shellcheck shell=bash
# The demo's shared helpers (spec 004): steps and checks, the run's CA, kubectl on the demo's context only.

step() { printf '\n== %s\n' "$*"; }
ok() { echo "ok: $*"; }
fail() {
	echo "FAIL: $*" >&2
	exit 1
}
skip() {
	echo "SKIP: $*"
	exit 0
}
# what reaches the terminal (or CI's log) is blanked: every value of the run's secrets, a JWT, a bearer header
redact() {
	python3 -c 'import os, re, sys
d = sys.argv[1]
values = []
if os.path.isdir(d):
    for name in os.listdir(d):
        v = open(os.path.join(d, name), errors="replace").read().strip()
        if len(v) >= 8:
            values.append((v, name))
text = sys.stdin.buffer.read().decode(errors="replace")
for v, name in sorted(values, key=lambda x: -len(x[0])):
    text = text.replace(v, "<secret " + name + ">")
text = re.sub(r"eyJ[A-Za-z0-9._-]*", "<token>", text)
text = re.sub(r"(Bearer )[A-Za-z0-9._~+/=-]+", r"\1<token>", text)
sys.stdout.write(text)' "$WORK/secrets"
}

need() {
	local tool
	for tool in "$@"; do
		command -v "$tool" >/dev/null || {
			[ -n "${CI:-}" ] && fail "$tool not found" || skip "$tool not found"
		}
	done
}

# bounded <seconds> <command...>: an external command that may not hang the run - ended and failed past its time
# where timeout(1) is at hand (Linux, CI; GNU coreutils' gtimeout on macOS), run as it is otherwise
bounded() {
	local secs="$1"
	shift
	if command -v timeout >/dev/null; then
		timeout "$secs" "$@"
	elif command -v gtimeout >/dev/null; then
		gtimeout "$secs" "$@"
	else
		"$@"
	fi
}

# kubectl on the demo's cluster only - never the caller's current context
k() { command kubectl --context "$DEMO_CONTEXT" "$@"; }
helm_() { command helm --kube-context "$DEMO_CONTEXT" "$@"; }

# eventually <seconds> <what> <command...>: the command succeeds within the time, else the run fails naming what. The
# command runs afresh at every try: a condition that reads state is a function (status_is, lease_is), never a test of
# a $(...) the caller's shell expanded once
eventually() {
	local within="$1" what="$2"
	shift 2
	local deadline=$((SECONDS + within))
	while [ "$SECONDS" -lt "$deadline" ]; do
		"$@" >/dev/null 2>&1 && return 0
		sleep 2
	done
	"$@" || fail "not within ${within}s: $what"
}

# diagnose: the cluster's state - pods, events, the platform's objects and logs - every value of the run's secrets and
# every token blanked
diagnose() {
	{
		# a diagnosis never stops at a command that fails (a pod with no previous run, a namespace not there): the run's
		# errexit and pipefail are off for it
		set +e +o pipefail
		k get pods -A -o wide
		k get events -A --sort-by=.lastTimestamp | tail -80
		k -n hugr get hng,hp -o yaml
		k -n hugr logs deploy/hugr-platform --tail 100
		# an operator that exited: how, and its last run's log
		k -n hugr get pods -l app.kubernetes.io/component=operator -o jsonpath='{range .items[*]}{.metadata.name}{" last: "}{.status.containerStatuses[0].lastState.terminated.reason}{" "}{.status.containerStatuses[0].lastState.terminated.exitCode}{"\n"}{end}'
		k -n hugr logs deploy/hugr-platform --previous --tail 60 2>/dev/null | sed 's/^/previous: /'
		k -n hugr logs -l app.kubernetes.io/component=init --tail 40 --prefix
		local ns
		for ns in "$TRESOR_NS" "$KISTA_NS"; do
			echo "== $ns"
			k -n "$ns" logs -l app.kubernetes.io/name --tail 40 --prefix
		done
		# tresor's audit on the collector: what it listed, gave and refused, to whom - never a secret's value
		echo "== tresor's audit (the collector)"
		otel_logs 2>/dev/null | python3 -c '
import json, sys
records = [json.loads(l) for l in sys.stdin.read().splitlines() if l.strip()]
mine = [r for r in records if r["resource"].get("service.name") == "tresor"]
for r in mine[-60:]:
    print(r["severity"], r["body"], json.dumps(r["attrs"], sort_keys=True)[:400])' || true
		# Keycloak: each node client's service account - its user, groups and realm roles - and every service-account
		# user, so a client whose token lacks the nodes' group shows why (the admin's password stays in the pod)
		if [ "${IDP_NAME:-}" = Keycloak ]; then
			echo "== Keycloak: the node clients' service accounts"
			k -n idp exec deploy/keycloak -c keycloak -- sh -c '
kc=/opt/keycloak/bin/kcadm.sh
$kc config credentials --server http://localhost:8080 --realm master --user "$KC_BOOTSTRAP_ADMIN_USERNAME" \
  --password "$KC_BOOTSTRAP_ADMIN_PASSWORD" --config /tmp/kcadm.config >/dev/null 2>&1 || { echo "kcadm: no login"; exit 0; }
k() { $kc "$@" --config /tmp/kcadm.config 2>/dev/null; }
k get clients -r hugr --fields id,clientId --format csv --noquotes | grep "system:serviceaccount:" |
while IFS=, read -r id client; do
  user=$(k get "clients/$id/service-account-user" -r hugr --fields id,username --format csv --noquotes)
  uid=${user%%,*}
  echo "$client -> $user groups: $(k get "users/$uid/groups" -r hugr --fields path --format csv --noquotes | tr "\n" " ")roles: $(k get "users/$uid/role-mappings/realm" -r hugr --fields name --format csv --noquotes | tr "\n" " ")"
done
echo "service-account users:"
k get users -r hugr -q username=service-account- --fields id,username,serviceAccountClientId --format csv --noquotes
echo "the last client logins (time, type, client, user):"
k get events -r hugr -q max=60 --fields time,type,clientId,userId --format csv --noquotes
rm -f /tmp/kcadm.config' || true
		fi
		# each node group's token as Keycloak issues it now, and how its claims went since Keycloak came up
		# (watch_node_claims): what tresor reads a node's principals from - a group whose nodes see no catalog secret
		# shows here whether its token lacked the group, and since when
		if [ "${IDP_NAME:-}" = Keycloak ]; then
			echo "== the node clients' tokens (their claims, never a token)"
			local kc sa
			kc="$(forward idp svc/keycloak 8443 2>/dev/null)"
			for sa in $(k -n hugr get sa -l platform.hugr.io/group -o jsonpath='{.items[*].metadata.name}'); do
				node_claims "$kc" "$sa"
			done
			echo "== the node clients' claims since Keycloak came up (a line when they change)"
			cat "$WORK/logs/node-claims.log" 2>/dev/null | tail -80
		fi
		echo "== openbao"
		k -n openbao logs -l app=openbao --tail 40 --prefix
		local pod
		for pod in $(k -n hugr get pods -l platform.hugr.io/group -o jsonpath='{.items[*].metadata.name}'); do
			echo "== $pod"
			k -n hugr logs "$pod" --tail 60
			# a node that exited once (its start before kista had the extensions, say): why, from the last run
			k -n hugr logs "$pod" --previous --tail 30 2>/dev/null | sed 's/^/previous: /'
		done
		local log
		# a pod already gone (rolled, scaled down, deleted): its followed log is all that is left of it
		for log in "$WORK"/logs/*.log; do
			[ -f "$log" ] || continue
			pod="${log##*/}"
			pod="${pod%.log}"
			k -n hugr get pod "$pod" >/dev/null 2>&1 && continue
			echo "== $pod (gone: its followed log)"
			tail -40 "$log"
		done
		for log in "$WORK"/forward.*.log; do
			[ -f "$log" ] || continue
			echo "== ${log##*/}"
			tail -20 "$log"
		done
		echo "== the run's processes"
		ps -eo pid,ppid,etime,command | grep -E 'kubectl|check|duckdb|run.sh' | grep -v grep
	} 2>&1 | redact
}

# rollout <namespace> <deployment>: it serves, or its pods' state and logs say why not
rollout() {
	if ! k -n "$1" rollout status "deploy/$2" --timeout "${3:-300s}" >/dev/null; then
		k -n "$1" get pods -o wide >&2 || true
		k -n "$1" logs "deploy/$2" --tail 80 2>&1 | redact >&2 || true
		fail "$1/$2 did not roll out"
	fi
}

# --- the run's CA: every https server here has a certificate of it ---------------------------------------------------
# The CA lasts 30 days and is made again two days before it ends (its certificates with it); a v3 CA, whatever openssl
# makes one (macOS's LibreSSL writes a v1 certificate without basicConstraints otherwise)
ca_make() {
	[ -f "$WORK/ca.crt" ] && openssl x509 -checkend 172800 -noout -in "$WORK/ca.crt" >/dev/null 2>&1 && return 0
	rm -f "$WORK"/*.crt "$WORK"/*.key "$WORK"/*.csr "$WORK"/*.ext "$WORK"/*.srl
	(umask 077 && openssl req -x509 -newkey rsa:2048 -nodes -keyout "$WORK/ca.key" -out "$WORK/ca.crt" -days 30 \
		-subj "/CN=hugr-platform demo CA" -addext basicConstraints=critical,CA:TRUE \
		-addext keyUsage=critical,keyCertSign,cRLSign 2>/dev/null) || fail "the run's CA"
}

# ca_cert <name> <dns>...: a server certificate in $WORK/<name>.{crt,key}, also for 127.0.0.1 and localhost (a
# port-forward reaches it there)
# A certificate still valid for a day, of the CA as it is, for the names asked, is kept: the services serving it keep
# running on it (a service that moved namespace gets a new one).
ca_cert() {
	local name="$1" san="IP:127.0.0.1,DNS:localhost" dns kept=1
	shift
	for dns in "$@"; do san="$san,DNS:$dns"; done
	if [ -f "$WORK/$name.crt" ] && openssl x509 -checkend 86400 -noout -in "$WORK/$name.crt" >/dev/null 2>&1 &&
		openssl verify -CAfile "$WORK/ca.crt" "$WORK/$name.crt" >/dev/null 2>&1; then
		for dns in "$@"; do
			openssl x509 -noout -ext subjectAltName -in "$WORK/$name.crt" 2>/dev/null | grep -q "DNS:$dns\(,\|$\)" ||
				kept=""
		done
		[ -z "$kept" ] || return 0
	fi
	(umask 077 && openssl req -newkey rsa:2048 -nodes -keyout "$WORK/$name.key" -out "$WORK/$name.csr" -subj "/CN=$1" \
		2>/dev/null) || fail "the key of $name"
	printf 'subjectAltName=%s\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\n' "$san" >"$WORK/$name.ext"
	openssl x509 -req -in "$WORK/$name.csr" -CA "$WORK/ca.crt" -CAkey "$WORK/ca.key" -CAcreateserial -days 29 \
		-extfile "$WORK/$name.ext" -out "$WORK/$name.crt" 2>/dev/null || fail "the certificate of $name"
}

# tls_secret <namespace> <name> <cert name>: a kubernetes.io/tls Secret of the certificate; prints "changed" when it
# was another one (the service serving it is restarted by its caller)
tls_secret() {
	local now
	now="$(openssl base64 -A <"$WORK/$3.crt")"
	[ "$(k -n "$1" get secret "$2" -o jsonpath='{.data.tls\.crt}' 2>/dev/null)" = "$now" ] && return 0
	k -n "$1" delete secret "$2" --ignore-not-found >/dev/null
	k -n "$1" create secret tls "$2" --cert "$WORK/$3.crt" --key "$WORK/$3.key" >/dev/null || fail "the Secret $1/$2"
	echo changed
}

# namespace <name>: made, once a deletion of it (a down just before) has finished
namespace() {
	local phase
	phase="$(k get namespace "$1" -o jsonpath='{.status.phase}' 2>/dev/null || true)"
	if [ "$phase" = Terminating ]; then
		k wait --for=delete "namespace/$1" --timeout=300s >/dev/null 2>&1 || fail "namespace $1 is still being deleted"
		phase=""
	fi
	[ -n "$phase" ] || k create namespace "$1" >/dev/null || fail "namespace $1"
}

# secret_file <name> <command...>: the file of a value of the run's, made once by the command and kept in its state
# (mode 0600, no newline: a Secret is made --from-file, never with the value on a command line); prints the path
secret_file() {
	local file="$WORK/secrets/$1"
	shift
	mkdir -p "$WORK/secrets" && chmod 700 "$WORK/secrets"
	if [ ! -s "$file" ]; then
		(umask 077 && "$@" | tr -d '\n' >"$file")
	elif [ -n "$(tail -c1 "$file" | tr -d '\n')" ]; then
		: # already without a newline
	else
		(umask 077 && tr -d '\n' <"$file" >"$file.new" && mv "$file.new" "$file")
	fi
	mask "$file"
	echo "$file"
}
# mask <file>: in CI, the value is masked in the job's log from here on (the runner reads its commands on stderr too)
mask() { [ "${GITHUB_ACTIONS:-}" != true ] || echo "::add-mask::$(cat "$1")" >&2; }
# secret_value <name>: a value of the run's, never printed
secret_value() { cat "$(secret_file "$1" openssl rand -hex 24)"; }
# secret_b64 <name> <bytes>: a key of the run's, base64
secret_b64() { cat "$(secret_file "$1" openssl rand -base64 "$2")"; }

# stop_forwards: the run's port-forwards and log followers end with it
stop_forwards() {
	[ -f "$WORK/forwards.pid" ] || return 0
	local p
	# a pid of a run killed before its exit may be somebody else's by now: only a port-forward or a log follower ends
	while read -r p; do
		ps -p "$p" -o command= 2>/dev/null | grep -Eq 'kubectl.*(port-forward|logs -f)' && kill "$p" 2>/dev/null || true
	done <"$WORK/forwards.pid"
	rm -f "$WORK/forwards.pid"
}

# forward <namespace> <target> <port>: a port-forward of the run's; prints the local port
forward() {
	local log port=""
	log="$WORK/forward.$1.$(echo "$2" | tr '/' '_').log"
	# kubectl itself in the background, never the function k: bash 5 runs a backgrounded function in a subshell that
	# keeps the descriptors it inherited - a caller's $(...) pipe among them - for as long as the port-forward lives,
	# and the $(...) never ends (main's demo run 39170307122 waited in check 3 for an hour); $! is then kubectl's
	# own pid, which stop_forwards recognises. Called in $(...) too: the pid goes to a file the run's exit reads.
	command kubectl --context "$DEMO_CONTEXT" -n "$1" port-forward "$2" ":$3" </dev/null >"$log" 2>&1 &
	echo "$!" >>"$WORK/forwards.pid"
	for _ in $(seq 60); do
		port="$(sed -n 's/^Forwarding from 127.0.0.1:\([0-9]*\) .*/\1/p' "$log" | head -1)"
		[ -n "$port" ] && break
		sleep 0.5
	done
	[ -n "$port" ] || fail "no port-forward to $1/$2"
	echo "$port"
}

# node_claims <keycloak port> <ServiceAccount>: the group's token as Keycloak issues it by the flow a node uses (the
# ServiceAccount's token as the client's assertion, on stdin) - one line of its claims: sub, azp, groups, the realm's
# roles, aud; never a token
node_claims() {
	local kc="$1" sa="$2" assertion
	assertion="$(k -n hugr create token "$sa" --audience "$IDP_ISSUER" --duration 10m 2>/dev/null)" || {
		echo "$sa: no token for the ServiceAccount"
		return 0
	}
	printf %s "$assertion" | curl -s --max-time 10 --cacert "$WORK/ca.crt" --resolve "keycloak.idp.svc:$kc:127.0.0.1" \
		"https://keycloak.idp.svc:$kc/realms/hugr/protocol/openid-connect/token" \
		--data-urlencode grant_type=client_credentials --data-urlencode "client_id=system:serviceaccount:hugr:$sa" \
		--data-urlencode client_assertion_type=urn:ietf:params:oauth:client-assertion-type:jwt-bearer \
		--data-urlencode client_assertion@- | python3 -c '
import base64, json, sys
sa = sys.argv[1]
try:
    answer = json.load(sys.stdin)
except Exception:
    print(sa + ": no answer from Keycloak"); sys.exit()
token = answer.get("access_token")
if not token:
    print(sa + ": refused - " + str(answer.get("error")) + " " + str(answer.get("error_description", ""))[:120]); sys.exit()
part = token.split(".")[1]
claims = json.loads(base64.urlsafe_b64decode(part + "=" * (-len(part) % 4)))
print(sa + ": sub=" + str(claims.get("sub")) + " azp=" + str(claims.get("azp")) + " groups=" + str(claims.get("groups")) +
      " roles=" + str((claims.get("realm_access") or {}).get("roles")) + " aud=" + str(claims.get("aud")))' "$sa"
}

# watch_node_claims: in the background for the run, each node group's token claims every 5 s from Keycloak's start, a
# line in $WORK/logs/node-claims.log when a group's claims change (a group whose nodes once saw no catalog secret: did
# Keycloak issue its tokens without the group, and for how long). Keycloak's only
watch_node_claims() {
	[ "${IDP_NAME:-}" = Keycloak ] || return 0
	mkdir -p "$WORK/logs"
	rm -f "$WORK"/logs/node-claims*
	local kc
	kc="$(forward idp svc/keycloak 8443)" || return 0
	(
		while true; do
			for sa in $(k -n hugr get sa -l platform.hugr.io/group -o jsonpath='{.items[*].metadata.name}' 2>/dev/null); do
				line="$(node_claims "$kc" "$sa")"
				[ "$(cat "$WORK/logs/node-claims.last.$sa" 2>/dev/null)" = "$line" ] && continue
				printf '%s\n' "$line" >"$WORK/logs/node-claims.last.$sa"
				echo "$(date -u +%H:%M:%S) $line" >>"$WORK/logs/node-claims.log"
			done
			sleep 5
		done
	) </dev/null >/dev/null 2>&1 &
	echo "$!" >>"$WORK/forwards.pid"
}
