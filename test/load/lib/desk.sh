# shellcheck shell=bash
# A person's own tools against the stand (spec 034): the web console, and DBeaver through the front, signed in at the IdP in
# a browser and as a native user with a password. On AKS at Azure's load balancers, open to one address alone (the owner,
# 2026-12-22: the cluster itself, not a tunnel to it); elsewhere by port-forwards.
#   desk        what both sign-ins need, checked, then the addresses to use
DESK_USER=load_native
DESK_FLIGHT_PORT="${DESK_FLIGHT_PORT:-32010}"
DESK_QUACK_PORT="${DESK_QUACK_PORT:-9494}"

# entra_desktop: a public client for the driver's sign-ins (a browser on a loopback port, a device code), and the nodes'
# app lets it ask for a person's token - no consent to click
entra_desktop() {
	entra_app desktop
	public_client() {
		graph PATCH "applications/$(entra_get object-desktop)" --headers Content-Type=application/json -o none --body \
			'{"isFallbackPublicClient": true, "publicClient": {"redirectUris": ["http://127.0.0.1/callback"]}}'
	}
	eventually 120 "the desktop client's sign-in" public_client
	eventually 120 "the desktop client may ask for a person's token" entra_allow hugr
}

# native_sql <sql>: the statement as the native user through the front: the password's sign-in, then its ticket
native_sql() { # [the password's file]
	[ -s "$WORK/ports/front" ] || forward hugr "pod/$(front_pod)" 32010 >"$WORK/ports/front" || return 1
	bounded 120 "$CHECKER" -user "$DESK_USER" -password-file "${2:-$WORK/secrets/person-native}" \
		-node "127.0.0.1:$(cat "$WORK/ports/front")" -server-name hugr-front.hugr.svc -ca "$WORK/ca.crt" -sql "$1"
}

install_desk() {
	local pod got region
	step "a person's own tools: the client a browser signs in with, and a native user"
	[ -n "$CHECKER" ] || checker_up
	pod="$(pods "${GROUPS_[0]}" | head -1)"
	if [ "$IDP_NAME" != Keycloak ]; then
		entra_desktop
		# the client the checks' tokens already match gets the id and the flows its door advertises
		as admin "$pod" "ACL ADMIN ALTER CLIENT demo SET CLIENT ID '$(entra_get app-desktop)' FLOWS (authcode, device)" >/dev/null ||
			fail "the client the door advertises"
		# the person who runs the stand is its administrator: every page of the console, tresor's mounted there, and the
		# plugin's Access control
		entra_assign "entra_get person" hugr platform_admin
		entra_assign "entra_get person" tresor secrets_admin
		entra_assign "entra_get person" hugr load_person
	fi
	secret_file person-native openssl rand -hex 16 >/dev/null
	if [ "$IDP_NAME" = Keycloak ]; then region=eu; else region="$(principal_id load-eu)"; fi
	as admin "$pod" "ACL ADMIN DROP USER IF EXISTS $DESK_USER" >/dev/null || fail "the native user's place"
	as admin "$pod" "ACL ADMIN CREATE USER $DESK_USER PASSWORD '$(secret_value person-native)' ROLES (load_reader, load_person)
		CLAIMS (region = '$region') COMMENT 'the load test: a native user'" >/dev/null || fail "the native user $DESK_USER"
	native_answers() { got="$(native_sql "SELECT count(*) > 0 FROM information_schema.tables")" && [ "$got" = true ]; }
	eventually 120 "$DESK_USER signs in through the front and sees its catalog" native_answers
	! native_sql "SELECT 1" <(echo wrong) >/dev/null 2>&1 || fail "$DESK_USER signs in with a wrong password"
	ok "the native user $DESK_USER signs in through the front, and not with a wrong password"
}

# desk_door <name> <DNS label> <selector> <ports>: a public address of the stand's for this machine alone
desk_door() {
	k apply -f - >/dev/null <<YAML || fail "the address $1"
apiVersion: v1
kind: Service
metadata:
  name: $1
  namespace: hugr
  annotations: {service.beta.kubernetes.io/azure-dns-label-name: "$2"}
spec:
  type: LoadBalancer
  loadBalancerSourceRanges: ["$DESK_FROM/32"]
  selector: $3
  ports: $4
YAML
}

# desk_open: the front and the console at Azure's own addresses, for this machine's address alone (DESK_FROM: another one)
desk_open() {
	step "the console and the front at public addresses, for one address alone"
	DESK_FROM="${DESK_FROM:-$(curl -fsS4 https://api.ipify.org)}"
	[[ "$DESK_FROM" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "this machine's public address: give it as DESK_FROM"
	desk_door desk-front "${FRONT_HOST%%.*}" "$(k -n hugr get svc hugr-front -o json | selector_of)" \
		"[{name: flight, port: 32010, targetPort: 32010}, {name: quack, port: 9494, targetPort: 9494}]"
	desk_door desk-console "${CONSOLE_HOST%%.*}" "$(k -n hugr get svc hugr-platform-console -o json | selector_of)" \
		"[{name: https, port: 443, targetPort: console}]"
	eventually 300 "the console answers at $CONSOLE_HOST" curl -fsS -m 10 -o /dev/null --cacert "$WORK/ca.crt" \
		"https://$CONSOLE_HOST/api/v1/console/config"
	front_open() { (echo | openssl s_client -connect "$FRONT_HOST:$1" -servername "$FRONT_HOST" -verify_hostname "$FRONT_HOST" \
		-CAfile "$WORK/ca.crt" -verify_return_error) >/dev/null 2>&1; }
	eventually 300 "the front answers at $FRONT_HOST:32010" front_open 32010
	eventually 60 "the front answers at $FRONT_HOST:9494" front_open 9494
	ok "open for $DESK_FROM: a machine whose address changed runs desk again; desk-close, or the stand's end, takes them away"
	desk_text "https://$CONSOLE_HOST" "$FRONT_HOST" 32010
}
selector_of() { python3 -c 'import json, sys; print(json.dumps(json.load(sys.stdin)["spec"]["selector"]))'; }
desk_close() { k -n hugr delete svc desk-front desk-console --ignore-not-found; }

desk_text() { # <the console> <the front's host> <its Flight port>
	cat <<TEXT
  the console: $1 (accept the browser's warning: its certificate is the run's own CA's)
  DBeaver: New Database Connection -> Hugr Platform, host $2, port $3
    driver property tlsRootCerts = $WORK/ca.crt
  1. at the IdP: user and password empty$([ "$IDP_NAME" = Keycloak ] || printf ', driver property scope =\n       api://%s/access openid offline_access' "$(entra_get app-hugr)")
  2. native: user $DESK_USER, the password in $WORK/secrets/person-native
TEXT
}

desk_stand() {
	install_desk
	if [ "$PROVIDER" = aks ]; then
		desk_open
		return
	fi
	step "the console and the front on this machine"
	stop_stand
	trap 'stop_stand; stop_forwards' EXIT
	local port p
	for port in "$DESK_FLIGHT_PORT" "$DESK_QUACK_PORT" "$STAND_CONSOLE_PORT"; do
		! (echo >"/dev/tcp/127.0.0.1/$port") 2>/dev/null || fail "port $port is taken: DESK_FLIGHT_PORT, DESK_QUACK_PORT"
	done
	stand_forward hugr svc/hugr-front "$DESK_FLIGHT_PORT" 32010 front-flight
	stand_forward hugr svc/hugr-front "$DESK_QUACK_PORT" 9494 front-quack
	stand_forward hugr svc/hugr-platform-console "$STAND_CONSOLE_PORT" 443 console
	eventually 30 "the console answers on this machine" curl -fsS -o /dev/null --cacert "$WORK/ca.crt" \
		"https://127.0.0.1:$STAND_CONSOLE_PORT/api/v1/console/config"
	port_open() { (echo >"/dev/tcp/127.0.0.1/$DESK_FLIGHT_PORT") 2>/dev/null; }
	eventually 30 "the front answers on this machine" port_open
	ok "the front: localhost:$DESK_FLIGHT_PORT (Flight SQL), localhost:$DESK_QUACK_PORT (quack)"
	desk_text "https://127.0.0.1:$STAND_CONSOLE_PORT" localhost "$DESK_FLIGHT_PORT"
	echo "  Ctrl-C ends the forwards"
	while true; do
		while read -r p; do
			kill -0 "$p" 2>/dev/null || fail "a forward ended (its front's pod rolled?): run desk again"
		done <"$WORK/stand.pid"
		sleep 2
	done
}
