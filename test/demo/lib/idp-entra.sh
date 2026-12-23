# shellcheck shell=bash
# The IdP on AKS (spec 004): Entra ID, as the Azure Managed Application will.
#   - a user-assigned managed identity per group, federated from the group's ServiceAccount by the cluster's OIDC
#     issuer: a node logs in to tresor with no secret anywhere;
#   - tresor's app and the node's app (hugr), each with the app roles its callers hold, on v2 tokens;
#   - the demo's principals as app registrations, their client secrets two days long and in the run's state only.
# Made by up (install_idp), deleted by down (idp_down); provider_leftovers lists what a run left. The ids are kept in
# the run's state ($WORK/entra, nothing secret there). The interface is idp-keycloak.sh's.
ENTRA_PREFIX=hugr-platform-demo
IDP_NAME=Entra
IDP_FEDERATION_AUDIENCE="" # the platform's default, api://AzureADTokenExchange
TRESOR_ROLES_CLAIM=roles
TRESOR_GROUPS_CLAIM=""
# spec 033: an application's token says idtyp app; azp alone is on a person's too
TRESOR_SERVICE_CLAIM=idtyp
TRESOR_SERVICE_EQUALS=app
TRESOR_SERVICE_CLIENT_CLAIM=azp
NODES_PRINCIPAL=role:hugr_node
DOORS_ROLE=demo_doors # a role of tresor's app for the person: hugr_door is theirs to use (spec 009)
HUGR_ROLES_CLAIM=roles

entra_get() { cat "$WORK/entra/$1" 2>/dev/null || true; }
entra_put() { mkdir -p "$WORK/entra" && echo "$2" >"$WORK/entra/$1"; }
entra_vars() {
	IDP_ISSUER="https://login.microsoftonline.com/$(entra_get tenant)/v2.0"
	TRESOR_AUDIENCE="$(entra_get app-tresor)"
	TRESOR_SCOPE="api://$TRESOR_AUDIENCE/.default"
	HUGR_AUDIENCE="$(entra_get app-hugr)"
	CONSOLE_CLIENT_ID="$(entra_get app-console)"
	TRESOR_EXCHANGE_CLIENT="$TRESOR_AUDIENCE" # the doors' secret (spec 009): On-Behalf-Of as tresor's own app
	SESSIONS_AUDIENCE="$HUGR_AUDIENCE" # spec 033: people's tokens for the nodes go to tresor as they are
}
entra_vars

group_client_id() { entra_get "identity-$1"; }
principal_id() { entra_get "app-$1"; }
# Entra issues a token per resource: the console asks for api://<app>/.default (spec 003)
console_audience() { echo "api://$1"; }
idp_checker_up() { :; }
token_flags() {
	echo "-token-url https://login.microsoftonline.com/$(entra_get tenant)/oauth2/v2.0/token -scope api://$HUGR_AUDIENCE/.default"
}

# days_from_now <n> [date]: an instant n days ahead (UTC), or its day
days_from_now() {
	python3 -c 'import datetime, sys
t = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(days=int(sys.argv[1]))
print(t.strftime("%Y-%m-%d" if sys.argv[2:] else "%Y-%m-%dT%H:%M:%SZ"))' "$@"
}

graph() { az rest --uri "https://graph.microsoft.com/v1.0/$2" --method "$1" "${@:3}"; }

# entra_app <name> [app role...]: the run's app registration $ENTRA_PREFIX-<run>-<name> with its service principal.
# Made once and its ids recorded (app-<name>, object-<name>, sp-<name>): a run never takes an app it did not make.
entra_app() {
	local name="$1" app object roles
	shift
	app="$(entra_get "app-$name")"
	if [ -z "$app" ]; then
		roles="$(python3 -c 'import json, sys, uuid
print(json.dumps([{"allowedMemberTypes": ["Application", "User"], "description": r, "displayName": r, "isEnabled": True,
                   "value": r, "id": str(uuid.uuid4())} for r in sys.argv[1:]]))' "$@")"
		app="$(az ad app create --display-name "$ENTRA_PREFIX-$RUN_ID-$name" --sign-in-audience AzureADMyOrg \
			--app-roles "$roles" --query appId -o tsv)" || fail "the app registration $ENTRA_PREFIX-$RUN_ID-$name"
		entra_put "app-$name" "$app"
	fi
	app_object() { object="$(az ad app show --id "$app" --query id -o tsv)" && [ -n "$object" ]; }
	eventually 120 "the app $name in Graph" app_object
	entra_put "object-$name" "$object"
	# a role a later run of the same stand asks for, beside those the app was made with
	roles="$(graph GET "applications/$object" --query appRoles -o json | python3 -c 'import json, sys, uuid
have = json.load(sys.stdin)
new = [r for r in dict.fromkeys(sys.argv[1:]) if r not in {h["value"] for h in have}]
if new:
    print(json.dumps({"appRoles": have + [{"allowedMemberTypes": ["Application", "User"], "description": r, "displayName": r,
                                           "isEnabled": True, "value": r, "id": str(uuid.uuid4())} for r in new]}))' "$@")" ||
		fail "the roles of the app $name"
	[ -z "$roles" ] || graph PATCH "applications/$object" --headers Content-Type=application/json --body "$roles" -o none ||
		fail "the new roles of the app $name"
	# its tokens are v2 (the issuer .../v2.0, the audience the app id), its identifier api://<app id>; an application's
	# say idtyp app (tresor's service rule, spec 033)
	patched() {
		graph PATCH "applications/$object" --headers Content-Type=application/json --body "{
			\"identifierUris\": [\"api://$app\"], \"api\": {\"requestedAccessTokenVersion\": 2},
			\"optionalClaims\": {\"accessToken\": [{\"name\": \"idtyp\"}]},
			\"tags\": [\"purpose=$ENTRA_PREFIX\", \"run=$RUN_ID\", \"expires=$(days_from_now 1 date)\"]}" -o none
	}
	eventually 120 "the app $name's identifier and token version" patched
	sp() { [ -n "$(az ad sp show --id "$app" --query id -o tsv 2>/dev/null)" ] || az ad sp create --id "$app" -o none; }
	eventually 120 "the service principal of $name" sp
	entra_put "sp-$name" "$(az ad sp show --id "$app" --query id -o tsv)"
}

# entra_resource <name>: only the principals assigned one of the app's roles get a token for it
entra_resource() {
	required() { az ad sp update --id "$(entra_get "app-$1")" --set appRoleAssignmentRequired=true -o none; }
	eventually 120 "the app $1 requires an assignment" required "$1"
}

# entra_assign <principal> <app name> <app role>: the principal (a service principal's object id, or the command that
# prints it) holds the app's role; retried, a principal made a moment ago reaches Graph in a while
entra_assign() {
	local who="$1" resource role principal
	resource="$(entra_get "sp-$2")"
	role="$(az ad sp show --id "$(entra_get "app-$2")" --query "appRoles[?value=='$3'].id | [0]" -o tsv)"
	[ -n "$resource" ] && [ -n "$role" ] || fail "the app role $3 of $ENTRA_PREFIX-$RUN_ID-$2"
	assign() {
		principal="$($who)" && [ -n "$principal" ] || return 1
		[ -n "$(graph GET "servicePrincipals/$resource/appRoleAssignedTo" \
			--query "value[?principalId=='$principal' && appRoleId=='$role'] | [0].id" -o tsv)" ] && return 0
		graph POST "servicePrincipals/$resource/appRoleAssignedTo" --headers Content-Type=application/json \
			--body "{\"principalId\": \"$principal\", \"resourceId\": \"$resource\", \"appRoleId\": \"$role\"}" -o none
	}
	eventually 180 "the role $3 of $2 assigned" assign
}
# entra_person_app <name> <the cluster's issuer> <the API it exchanges for: a service principal's object id> <scope>: the
# app exchanges one person's tokens On-Behalf-Of. It is proven by tresor-server's ServiceAccount token (the app trusts the
# cluster's issuer; a managed identity between them is refused, AADSTS700231: its token was got by a federated credential
# itself). The person is whoever runs the demo, signed in with az - the consent is theirs alone, not the tenant's.
ENTRA_STORAGE=e406a681-f3d4-42a8-90b6-c2b029497af1 # Azure Storage, Microsoft's own application
ENTRA_AZ_CLI=04b07795-8ddb-461a-bbee-02f9e1bf7b46  # the Azure CLI's, which asks for the person's token
# entra_scope <name>: the id of the app's delegated permission `access`
entra_scope() { az ad app show --id "$(entra_get "app-$1")" --query "api.oauth2PermissionScopes[?value=='access'].id | [0]" -o tsv; }
# entra_allow <name>: the Azure CLI, the console and a person's desktop tool - those there are - may ask for a person's
# token for the app; nobody is asked to consent
entra_allow() {
	local scope
	scope="$(entra_scope "$1")" && [ -n "$scope" ] || return 1
	# shellcheck disable=SC2046 # the ids are words
	graph PATCH "applications/$(entra_get "object-$1")" --headers Content-Type=application/json -o none --body "$(python3 -c '
import json, sys
print(json.dumps({"api": {"preAuthorizedApplications": [
    {"appId": app, "delegatedPermissionIds": [sys.argv[1]]} for app in sys.argv[2:]]}}))' "$scope" "$ENTRA_AZ_CLI" \
		$(entra_get app-console) $(entra_get app-desktop))"
}
# entra_console: the console's public client - a browser signs a person in on this machine's forwarded port (stand.sh); it
# asks for both APIs' `/.default`, so their permissions are listed in the app itself
entra_console() {
	local hugr tresor
	hugr="$(entra_scope hugr)" tresor="$(entra_scope tresor)"
	[ -n "$hugr" ] && [ -n "$tresor" ] || fail "the APIs' scopes for the console"
	console_client() {
		graph PATCH "applications/$(entra_get object-console)" --headers Content-Type=application/json -o none --body "{
			\"spa\": {\"redirectUris\": [\"https://127.0.0.1:$STAND_CONSOLE_PORT/callback\", \"https://$CONSOLE_HOST/callback\"]},
			\"requiredResourceAccess\": [
				{\"resourceAppId\": \"$(entra_get app-hugr)\", \"resourceAccess\": [{\"id\": \"$hugr\", \"type\": \"Scope\"}]},
				{\"resourceAppId\": \"$(entra_get app-tresor)\", \"resourceAccess\": [{\"id\": \"$tresor\", \"type\": \"Scope\"}]}]}"
	}
	eventually 120 "the console's client" console_client
}
entra_person_app() {
	local app object scope
	app="$(entra_get "app-$1")" object="$(entra_get "object-$1")"
	[ -n "$(az ad app federated-credential list --id "$app" --query "[?name=='tresor'].name" -o tsv)" ] ||
		az ad app federated-credential create --id "$app" -o none --parameters "{\"name\": \"tresor\",
			\"issuer\": \"$2\", \"audiences\": [\"api://AzureADTokenExchange\"],
			\"subject\": \"system:serviceaccount:$TRESOR_NS:tresor\"}" ||
		fail "the app $1 trusts tresor-server's ServiceAccount"
	scope="$(az ad app show --id "$app" --query "api.oauth2PermissionScopes[?value=='access'].id | [0]" -o tsv)"
	if [ -z "$scope" ]; then
		scope="$(python3 -c 'import uuid; print(uuid.uuid4())')"
		graph PATCH "applications/$object" --headers Content-Type=application/json -o none --body "{\"api\": {
			\"requestedAccessTokenVersion\": 2, \"oauth2PermissionScopes\": [{\"id\": \"$scope\", \"value\": \"access\",
			\"type\": \"Admin\", \"isEnabled\": true, \"adminConsentDisplayName\": \"access\",
			\"adminConsentDescription\": \"access\"}]}}" || fail "the app $1's scope"
	fi
	# the scope reaches Graph's own check in a while
	eventually 120 "the Azure CLI may ask for a person's token for $1" entra_allow "$1"
	[ -n "$(graph GET "servicePrincipals/$(entra_get "sp-$1")/oauth2PermissionGrants" --query 'value[0].id' -o tsv)" ] ||
		graph POST oauth2PermissionGrants --headers Content-Type=application/json -o none --body "{
			\"clientId\": \"$(entra_get "sp-$1")\", \"consentType\": \"Principal\", \"principalId\": \"$(entra_get person)\",
			\"resourceId\": \"$3\", \"scope\": \"$4\"}" || fail "the person's consent for $1"
}
# entra_sessions <the cluster's issuer>: a session's token exchanged, as the nodes' app, for Azure storage's (spec 033)
entra_sessions() {
	local person storage
	person="$(az ad signed-in-user show --query id -o tsv)" || fail "the person signed in with az"
	entra_put person "$person"
	storage="$(az ad sp show --id "$ENTRA_STORAGE" --query id -o tsv)" || fail "Azure Storage's service principal"
	entra_person_app hugr "$1" "$storage" user_impersonation
	entra_assign "entra_get person" hugr analyst_a
}
# entra_doors <the cluster's issuer>: the person's token for tresor exchanged, as tresor's app, for the nodes' (spec 009)
entra_doors() {
	entra_person_app tresor "$1" "$(entra_get sp-hugr)" access
	entra_assign "entra_get person" tresor "$DOORS_ROLE"
}
# person_token [the app, its role]: the signed-in person's token for the nodes in the run's secrets (for another app: that
# one's, person-token-<app>), once it carries the role
person_token() {
	local app="${1:-hugr}" file="$WORK/secrets/person-token${1:+-$1}"
	(umask 077 && az account get-access-token --tenant "$(entra_get tenant)" --scope "api://$(entra_get "app-$app")/access" \
		--query accessToken -o tsv 2>/dev/null | tr -d '\n' >"$file.new")
	python3 -c 'import base64, json, sys
part = open(sys.argv[1]).read().split(".")[1]
claims = json.loads(base64.urlsafe_b64decode(part + "=" * (-len(part) % 4)))
sys.exit(0 if sys.argv[2] in claims.get("roles", []) and "idtyp" not in claims else 1)' "$file.new" "${2:-analyst_a}" 2>/dev/null &&
		mv "$file.new" "$file"
}
identity_principal() { azs identity show -g "$AKS_RG" -n "hugr-node-$1" --query principalId -o tsv; }
principal_sp() { entra_get "sp-$1"; }

# entra_principal <p>: a principal's app registration and its client secret (two days), written to the run's state
entra_principal() {
	local file="$WORK/secrets/principal-$1"
	entra_app "$1"
	if [ ! -s "$file" ]; then
		mkdir -p "$WORK/secrets" && chmod 700 "$WORK/secrets"
		(umask 077 && az ad app credential reset --id "$(entra_get "app-$1")" --append --display-name demo \
			--end-date "$(days_from_now 2)" --query password -o tsv 2>/dev/null | tr -d '\n' >"$file") ||
			fail "the client secret of $ENTRA_PREFIX-$RUN_ID-$1"
		[ -s "$file" ] || fail "the client secret of $ENTRA_PREFIX-$RUN_ID-$1"
	fi
	mask "$file"
}

# entra_token_has <p> <scope> <role>: the principal's token for the scope is v2 and carries the role (assignments
# reach the tokens in a while). The secret goes to curl on stdin, the token is read here and never printed.
entra_token_has() {
	python3 -c 'import sys, urllib.parse
print(urllib.parse.urlencode({"grant_type": "client_credentials", "client_id": sys.argv[1],
                              "client_secret": open(sys.argv[2]).read().strip(), "scope": sys.argv[3]}))' \
		"$(principal_id "$1")" "$WORK/secrets/principal-$1" "$2" |
		curl -sf --data-binary @- -H 'Content-Type: application/x-www-form-urlencoded' \
			"https://login.microsoftonline.com/$(entra_get tenant)/oauth2/v2.0/token" |
		python3 -c 'import base64, json, sys
part = json.load(sys.stdin)["access_token"].split(".")[1]
claims = json.loads(base64.urlsafe_b64decode(part + "=" * (-len(part) % 4)))
sys.exit(0 if sys.argv[1] in claims.get("roles", []) and claims.get("iss", "").endswith("/v2.0") else 1)' "$3"
}

install_idp() {
	step "Entra ID: the groups' managed identities federated from their ServiceAccounts, tresor's and the node's apps, the principals"
	local oidc g principal
	entra_put tenant "$(az account show --query tenantId -o tsv)"
	oidc="$(azs aks show -g "$AKS_RG" -n "$AKS_CLUSTER" --query oidcIssuerProfile.issuerUrl -o tsv)"
	[ -n "$oidc" ] || fail "the cluster has no OIDC issuer"
	entra_app tresor hugr_node demo_seeder secrets_admin "$DOORS_ROLE"
	entra_app console
	# the load's principals (HUGR_DEMO_EXTRA_PRINCIPALS, as idp-keycloak.sh reads it): their roles are the nodes' app's.
	# A claim=value of theirs is Keycloak's: an application's token takes none here (test/load/lib/idp.sh)
	local extra roles=()
	for extra in ${HUGR_DEMO_EXTRA_PRINCIPALS:-}; do
		roles+=($(cut -d: -f2 <<<"$extra" | tr ',' ' '))
	done
	# shellcheck disable=SC2046 # the roles are words, each once
	entra_app hugr analyst_a analyst_b platform_admin node_breakglass mcp_pool \
		$([ "${#roles[@]}" = 0 ] || printf '%s\n' "${roles[@]}" | sort -u)
	entra_resource tresor
	entra_resource hugr
	for g in "${IDENTITIES_[@]}"; do
		if ! azs identity show -g "$AKS_RG" -n "hugr-node-$g" -o none 2>/dev/null; then
			# shellcheck disable=SC2046 # the tags are words
			azs identity create -g "$AKS_RG" -n "hugr-node-$g" --tags $(aks_tags) -o none ||
				fail "the managed identity hugr-node-$g"
		fi
		entra_put "identity-$g" "$(azs identity show -g "$AKS_RG" -n "hugr-node-$g" --query clientId -o tsv)"
		azs identity federated-credential show -g "$AKS_RG" --identity-name "hugr-node-$g" -n serviceaccount -o none 2>/dev/null ||
			azs identity federated-credential create -g "$AKS_RG" --identity-name "hugr-node-$g" -n serviceaccount -o none \
				--issuer "$oidc" --subject "system:serviceaccount:hugr:hugr-node-$g" \
				--audiences api://AzureADTokenExchange || fail "the federated credential of hugr-node-$g"
		entra_assign "identity_principal $g" tresor hugr_node
	done
	for principal in seeder analyst-a analyst-b admin breakglass pool; do
		entra_principal "$principal"
	done
	entra_assign "principal_sp seeder" tresor demo_seeder
	entra_assign "principal_sp analyst-a" hugr analyst_a
	entra_assign "principal_sp analyst-b" hugr analyst_b
	entra_assign "principal_sp admin" hugr platform_admin
	entra_assign "principal_sp breakglass" hugr node_breakglass
	entra_assign "principal_sp pool" hugr mcp_pool
	local role
	for extra in ${HUGR_DEMO_EXTRA_PRINCIPALS:-}; do
		entra_principal "${extra%%:*}"
		for role in $(cut -d: -f2 <<<"$extra" | tr ',' ' '); do
			entra_assign "principal_sp ${extra%%:*}" hugr "$role"
		done
	done
	entra_sessions "$oidc"
	entra_doors "$oidc"
	entra_console
	entra_vars
	# an assignment reaches the tokens in a while: every principal's is waited for
	eventually 300 "the seeder's token for tresor carries demo_seeder" entra_token_has seeder "$TRESOR_SCOPE" demo_seeder
	eventually 300 "analyst_a's token carries analyst_a" entra_token_has analyst-a "api://$HUGR_AUDIENCE/.default" analyst_a
	eventually 300 "analyst_b's token carries analyst_b" entra_token_has analyst-b "api://$HUGR_AUDIENCE/.default" analyst_b
	eventually 300 "the admin's token carries platform_admin" entra_token_has admin "api://$HUGR_AUDIENCE/.default" platform_admin
	eventually 300 "the break-glass token carries node_breakglass" \
		entra_token_has breakglass "api://$HUGR_AUDIENCE/.default" node_breakglass
	for extra in ${HUGR_DEMO_EXTRA_PRINCIPALS:-}; do
		role="$(cut -d: -f2 <<<"$extra" | cut -d, -f1)"
		eventually 300 "${extra%%:*}'s token carries $role" \
			entra_token_has "${extra%%:*}" "api://$HUGR_AUDIENCE/.default" "$role"
	done
	ok "Entra: hugr-node-a and -b federated from the cluster's issuer, the apps tresor and hugr (assignment required), the principals"
}

# idp_down: the apps this run recorded - deleted, then purged from the recycle bin with their service principals,
# each until it is gone (the identities go with the resource group). Nothing found by a name is touched.
idp_down() {
	local f name object sp
	for f in "$WORK"/entra/object-*; do
		[ -f "$f" ] || continue
		name="${f##*/object-}"
		object="$(cat "$f")"
		sp="$(entra_get "sp-$name")"
		app_gone() { ! graph GET "applications/$object" -o none 2>/dev/null || graph DELETE "applications/$object" -o none; }
		eventually 120 "the app $name deleted" app_gone
		# a deleted app reaches the recycle bin in a while: it is waited for there, then purged (a 404 right after the
		# delete is a bin not caught up, not a purge)
		purged() {
			[ -f "$WORK/entra/purged-$object" ] && return 0
			graph GET "directory/deletedItems/$object" -o none 2>/dev/null || return 1
			graph DELETE "directory/deletedItems/$object" -o none 2>/dev/null || return 1
			: >"$WORK/entra/purged-$object"
		}
		eventually 300 "the app $name purged from the recycle bin" purged
		# its service principal, if the bin holds it (leftovers lists one that arrives later)
		if [ -n "$sp" ] && graph GET "directory/deletedItems/$sp" -o none 2>/dev/null; then
			graph DELETE "directory/deletedItems/$sp" -o none 2>/dev/null || true
		fi
		rm -f "$f"
	done
	rm -rf "$WORK/entra"
}

# idp_leftovers: every run's apps, live or in the recycle bin, by the name prefix
idp_leftovers() {
	local kind
	echo "Entra app registrations:"
	az ad app list --filter "startswith(displayName,'$ENTRA_PREFIX-')" --query '[].{name:displayName, appId:appId}' -o table
	for kind in application servicePrincipal; do
		echo "deleted ${kind}s, still in the recycle bin:"
		graph GET "directory/deletedItems/microsoft.graph.$kind?\$filter=startswith(displayName,'$ENTRA_PREFIX-')&\$count=true" \
			--headers ConsistencyLevel=eventual --query 'value[].{name:displayName, deleted:deletedDateTime}' -o table
	done
}
