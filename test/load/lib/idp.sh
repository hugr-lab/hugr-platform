# shellcheck shell=bash
# What the load asks of the run's IdP beside the demo's interface (spec 034): where its clients get their tokens, and
# how a reader's region is known. Keycloak's token carries it as a claim; an application's token of Entra carries none,
# so there the region is read off the application itself (azp): the policy is the same, its acl_claim('region') written out.
load_token_url() {
	if [ "$IDP_NAME" = Keycloak ]; then
		echo "https://keycloak.idp.svc:8443/realms/hugr/protocol/openid-connect/token"
	else
		echo "https://login.microsoftonline.com/$(entra_get tenant)/oauth2/v2.0/token"
	fi
}
load_token_scope() { [ "$IDP_NAME" = Keycloak ] || echo "api://$HUGR_AUDIENCE/.default"; }

# load_ids: the load's principals and their client ids, name=id
load_ids() {
	local p
	for p in $LOAD_PRINCIPALS; do printf '%s=%s ' "${p%%:*}" "$(principal_id "${p%%:*}")"; done
}

region_claim() { if [ "$IDP_NAME" = Keycloak ]; then echo region; else echo azp; fi; }
# region_sql: the SQL on stdin, the reader's region as this IdP tells it
region_sql() {
	if [ "$IDP_NAME" = Keycloak ]; then
		cat
	else
		python3 -c 'import sys
case = "(CASE acl_claim(\x27region\x27) WHEN \x27%s\x27 THEN \x27eu\x27 WHEN \x27%s\x27 THEN \x27us\x27 END)" % (sys.argv[1], sys.argv[2])
sys.stdout.write(sys.stdin.read().replace("acl_claim(\x27region\x27)", case))' "$(principal_id load-eu)" "$(principal_id load-us)"
	fi
}
