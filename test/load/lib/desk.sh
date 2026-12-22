# shellcheck shell=bash
# A person's own tools against the stand (spec 034): DBeaver through the front, signed in at the IdP in a browser, and as
# a native user with a password. The front is reached by a port-forward: nothing of the stand is opened to the internet.
#   desk        what both sign-ins need, checked, then the front on this machine until Ctrl-C
DESK_USER=load_native
DESK_FLIGHT_PORT="${DESK_FLIGHT_PORT:-32010}"
DESK_QUACK_PORT="${DESK_QUACK_PORT:-9494}"

# entra_desktop: a public client for the driver's sign-ins (a browser on a loopback port, a device code), and the nodes'
# app lets it ask for a person's token - no consent to click
entra_desktop() {
	local scope app
	entra_app desktop
	app="$(entra_get app-desktop)"
	public_client() {
		graph PATCH "applications/$(entra_get object-desktop)" --headers Content-Type=application/json -o none --body \
			'{"isFallbackPublicClient": true, "publicClient": {"redirectUris": ["http://127.0.0.1/callback"]}}'
	}
	eventually 120 "the desktop client's sign-in" public_client
	scope="$(az ad app show --id "$(entra_get app-hugr)" --query "api.oauth2PermissionScopes[?value=='access'].id | [0]" -o tsv)"
	[ -n "$scope" ] || fail "the nodes' app has no scope access: run the demo's up"
	desktop_allowed() {
		graph PATCH "applications/$(entra_get object-hugr)" --headers Content-Type=application/json -o none --body "{\"api\": {
			\"preAuthorizedApplications\": [{\"appId\": \"$ENTRA_AZ_CLI\", \"delegatedPermissionIds\": [\"$scope\"]},
			                                {\"appId\": \"$app\", \"delegatedPermissionIds\": [\"$scope\"]}]}}"
	}
	eventually 120 "the desktop client may ask for a person's token" desktop_allowed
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
		# the person who runs the stand, beside the test people: the policy's administrator, for the plugin's Access control
		entra_assign "entra_get person" hugr load_admin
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

desk_stand() {
	install_desk
	step "the front for this machine's tools"
	stop_stand
	trap 'stop_stand; stop_forwards' EXIT
	local port p
	for port in "$DESK_FLIGHT_PORT" "$DESK_QUACK_PORT"; do
		! (echo >"/dev/tcp/127.0.0.1/$port") 2>/dev/null || fail "port $port is taken: DESK_FLIGHT_PORT, DESK_QUACK_PORT"
	done
	stand_forward hugr svc/hugr-front "$DESK_FLIGHT_PORT" 32010 front-flight
	stand_forward hugr svc/hugr-front "$DESK_QUACK_PORT" 9494 front-quack
	port_open() { (echo >"/dev/tcp/127.0.0.1/$DESK_FLIGHT_PORT") 2>/dev/null; }
	eventually 30 "the front answers on this machine" port_open
	ok "the front: localhost:$DESK_FLIGHT_PORT (Flight SQL), localhost:$DESK_QUACK_PORT (quack)"
	cat <<TEXT
  DBeaver: New Database Connection -> Hugr Platform, host localhost, port $DESK_FLIGHT_PORT
    driver property tlsRootCerts = $WORK/ca.crt
  1. at the IdP: user and password empty$([ "$IDP_NAME" = Keycloak ] || printf ', driver property scope =\n       api://%s/access openid offline_access' "$(entra_get app-hugr)")
  2. native: user $DESK_USER, the password in $WORK/secrets/person-native
  Ctrl-C ends the forwards.
TEXT
	while true; do
		while read -r p; do
			kill -0 "$p" 2>/dev/null || fail "a forward ended (its front's pod rolled?): run desk again"
		done <"$WORK/stand.pid"
		sleep 2
	done
}
