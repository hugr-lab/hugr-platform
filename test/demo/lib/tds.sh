# shellcheck shell=bash
# The demo's check of the TDS door (spec 037, duckdb-acl spec 250): SQL Server's clients through the front.

# via_tds <principal | user:<login>> <sql> [flags…]: the statement through the front's TDS door, as the principal by its
# token or as a native user by its password (the run's secret tds-<login>)
via_tds() {
	local who="$1" sql="$2" login=()
	shift 2
	if [ ! -s "$WORK/ports/front-tds" ]; then
		forward hugr "pod/$(front_pod)" 1433 >"$WORK/ports/front-tds.new" &&
			mv "$WORK/ports/front-tds.new" "$WORK/ports/front-tds" || return 1
	fi
	case "$who" in
	user:*) login=(-tds-user "${who#user:}" -secret-file "$WORK/secrets/tds-${who#user:}") ;;
	*) login=(-client "$(principal_id "$who")" -secret-file "$WORK/secrets/principal-$who") ;;
	esac
	# shellcheck disable=SC2046 # the IdP's flags are words
	bounded "$((${VIA_WAIT:-60} + 60))" "$CHECKER" $(token_flags) "${login[@]}" -tds "127.0.0.1:$(cat "$WORK/ports/front-tds")" \
		-server-name hugr-front.hugr.svc -ca "$WORK/ca.crt" -sql "$sql" -timeout "${VIA_WAIT:-60}s" "$@"
}
# tds_refused <who> <text> [flags…]: a sign-in the door refuses, naming it
tds_refused() {
	local who="$1" text="$2" got
	shift 2
	if got="$(via_tds "$who" "SELECT 1" "$@" 2>&1)"; then return 1; fi
	grep -q "$text" <<<"$got"
}

# check_tds: the front's third door, on since the platform's values name its port.
#   - a role comes in only once its DOORS name tds; analyst_a (group a, the policy's default) and analyst_b (group b) read
#     what they read through Flight, over TDS 7.4 and TDS 8, each on its group's node; so does a native user
#   - with b at no node analyst_b hears 40613 at the end of the hold; once b may wake, a client that signs in again after
#     that error, as drivers do, is served by the node the operator started for it
check_tds() {
	step "4d. SQL Server's clients through the front: the TDS door (spec 037)"
	local admin a b q="SELECT count(*) FROM orders" want_a want_b got started took served
	admin="$(first_pod a)"
	rm -f "$WORK/ports/front-tds"
	want_a="$(via_front analyst-a "$q")" || fail "analyst_a through Flight: $want_a"
	want_b="$(via_front analyst-b "$q")" || fail "analyst_b through Flight: $want_b"
	# stated, not dropped: a first run has no doors to drop, a later one has tds from the last
	as admin "$admin" "ALTER ROLE analyst_a SET DOORS (flight, quack)" >/dev/null || fail "analyst_a's doors without tds"
	eventually 30 "a role whose DOORS do not name tds is refused at the door" tds_refused analyst-a 'error 18456'
	secret_file tds-alice openssl rand -hex 24 >/dev/null
	as admin "$admin" "ALTER ROLE analyst_a SET DOORS (flight, quack, tds)" >/dev/null || fail "analyst_a's doors"
	as admin "$admin" "ALTER ROLE analyst_b SET DOORS (flight, quack, tds)" >/dev/null || fail "analyst_b's doors"
	as admin "$admin" "DROP USER IF EXISTS alice" >/dev/null || fail "the last run's native user"
	as admin "$admin" "CREATE USER alice PASSWORD '$(secret_value tds-alice)' ROLES (analyst_b)" >/dev/null ||
		fail "the native user alice was not written"
	eventually 60 "analyst_a comes in once its doors name tds" via_tds analyst-a "SELECT 1" >/dev/null
	eventually 60 "analyst_b comes in once its doors name tds" via_tds analyst-b "SELECT 1" >/dev/null
	# b's node lists tresor's secrets anew every 30 s; tries before that would count as alice's failed sign-ins
	sleep 32
	for strict in -tds-strict=false -tds-strict=true; do
		got="$(via_tds analyst-a "$q" "$strict" 2>&1)" && [ "$got" = "$want_a" ] || fail "analyst_a over TDS ($strict): $got"
		got="$(via_tds analyst-b "$q" "$strict" 2>&1)" && [ "$got" = "$want_b" ] || fail "analyst_b over TDS ($strict): $got"
		got="$(via_tds user:alice "$q" "$strict" 2>&1)" && [ "$got" = "$want_b" ] || fail "alice over TDS ($strict): $got"
	done
	tds_refused admin 'error 18456' || fail "the administrator, whose DOORS say nothing, was not refused at the door"
	ok "tokens of analyst_a and analyst_b and the native user alice's password read through the front over TDS 7.4 and 8, each on its group's node; a role without the door is refused"

	# a node may start within the hold: 40613 is heard for sure of a group that stays at 0
	k -n hugr patch hng b --type=merge -p '{"spec":{"scaling":null,"replicas":0}}' >/dev/null || fail "group b to no node"
	eventually 120 "b has no node" no_pods b
	started=$SECONDS
	tds_refused analyst-b 'error 40613' || fail "analyst_b with no node of b did not hear 40613"
	took=$((SECONDS - started))
	[ "$took" -ge 7 ] && [ "$took" -le 15 ] || fail "analyst_b heard 40613 after $took s, the hold is 8"
	k -n hugr patch hng b --type=merge -p '{"spec":{"scaling":{"mode":"auto","min":0,"max":1}}}' >/dev/null ||
		fail "group b to auto, min 0"
	started=$SECONDS
	got="$(VIA_WAIT=300 via_tds analyst-b "$q" -tds-again 2>"$WORK/tds-again.err")" ||
		fail "analyst_b was not served once b's node started: $(cat "$WORK/tds-again.err")"
	served=$((SECONDS - started))
	[ "$got" = "$want_b" ] || fail "analyst_b read $got once b's node started, want $want_b"
	k -n hugr patch hng b --type=merge -p '{"spec":{"scaling":null,"replicas":1}}' >/dev/null || fail "group b back to manual"
	eventually 300 "group b serves again" group_ready b
	follow_logs
	ok "b at no node: analyst_b heard 40613 after $took s; b allowed to wake, it was served after $served s ($(cat "$WORK/tds-again.err"))"
}
