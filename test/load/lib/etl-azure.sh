# shellcheck shell=bash
# The ETL's own files on Azure storage (spec 034; AKS alone): load-etl reads its container through a node in its own
# context. Its token for the storage is its application's own: tresor-server gets it for the application, which trusts
# tresor-server's ServiceAccount - no secret, no On-Behalf-Of (Entra exchanges a person's token alone). The people's
# container beside it stays closed to it.
ETL_CONTAINER=landing
# HUGR_DEMO_TRESOR_IMAGE  another build of tresor-server for this step, <repository>:<tag> - a grant for an application's
#                         session needs tresor-server's spec 054

# etl_azure_values: tresor's release values with the application load-etl as an identity it may make tokens for - the
# storage's scope alone, sent nowhere but this container
etl_azure_values() {
	helm_ get values tresor -n "$TRESOR_NS" -o json | python3 -c '
import json, sys
values, (tenant, client, own, url, image) = json.load(sys.stdin), sys.argv[1:6]
env = [e for e in values.get("env", []) if not e["name"].startswith("AZURE_")]
values["env"] = env + [{"name": "AZURE_TENANT_ID", "value": tenant},
                       {"name": "AZURE_AUTHORITY_HOST", "value": "https://login.microsoftonline.com/"},
                       {"name": "AZURE_FEDERATED_TOKEN_FILE", "value": "/var/run/tresor/idp-token/token"}]
config = values["config"]
config["azure"] = {"identity": "workload", "client_id": own}
config["dynamic"] = {"identities": [{"name": "load-etl", "kind": "azure", "client_id": client,
                                     "scopes": ["https://storage.azure.com/.default"], "destinations": [url]}]}
if image:
    repository, _, tag = image.rpartition(":")
    values["image"] = {**values.get("image", {}), "repository": repository, "tag": tag}
json.dump(values, sys.stdout)' "$(entra_get tenant)" "$(entra_get app-load-etl)" "$(entra_get app-tresor)" "$1" \
		"${HUGR_DEMO_TRESOR_IMAGE:-}"
}

# tresor_put <name>: a secret's document (stdin) written as the seeder, tresor's administrator. The token goes to curl
# in its configuration on a descriptor, never an argument
tresor_put() {
	local port token doc
	doc="$(cat)"
	port="$(forward "$TRESOR_NS" svc/tresor 443)" || fail "a way to tresor"
	token="$(python3 -c 'import sys, urllib.parse
print(urllib.parse.urlencode({"grant_type": "client_credentials", "client_id": sys.argv[1],
                              "client_secret": open(sys.argv[2]).read().strip(), "scope": sys.argv[3]}))' \
		"$(principal_id seeder)" "$WORK/secrets/principal-seeder" "$TRESOR_SCOPE" |
		curl -sf --data-binary @- "https://login.microsoftonline.com/$(entra_get tenant)/oauth2/v2.0/token" |
		python3 -c 'import json, sys; print(json.load(sys.stdin)["access_token"])')" || fail "the seeder's token"
	curl -sS -o "$WORK/tresor-put.json" -w '%{http_code}' --cacert "$WORK/ca.crt" -X PUT --data-binary "$doc" \
		--connect-to "${TRESOR_HOST%:*}:443:127.0.0.1:$port" -H 'Content-Type: application/json' \
		-K <(printf 'header = "Authorization: Bearer %s"\n' "$token") "https://${TRESOR_HOST%:*}/v1/secrets/$1" |
		grep -q '^20' || {
		redact <"$WORK/tresor-put.json" >&2
		fail "tresor took no secret $1"
	}
}

install_etl_azure() {
	step "the ETL's own files on Azure storage: read through a node as the application load-etl"
	[ "$PROVIDER" = aks ] || fail "etl-azure is for aks: another IdP has no Azure storage"
	local lake="hugrdemo${RUN_ID}lake" url issuer pod
	url="abfss://$ETL_CONTAINER@$lake.dfs.core.windows.net"
	[ -s "$WORK/secrets/lake-key" ] || fail "the storage account $lake is made by the step pools"
	issuer="$(k get --raw /.well-known/openid-configuration |
		python3 -c 'import json, sys; print(json.load(sys.stdin)["issuer"])')" || fail "the cluster's ServiceAccount issuer"

	# the application trusts tresor-server's ServiceAccount
	[ -n "$(az ad app federated-credential list --id "$(entra_get app-load-etl)" --query "[?name=='tresor'].name" -o tsv)" ] ||
		az ad app federated-credential create --id "$(entra_get app-load-etl)" -o none --parameters "{\"name\": \"tresor\",
			\"issuer\": \"$issuer\", \"audiences\": [\"api://AzureADTokenExchange\"],
			\"subject\": \"system:serviceaccount:$TRESOR_NS:tresor\"}" || fail "load-etl trusts tresor-server's ServiceAccount"

	# its container: the files written by the account's key in a Job, then read by the application alone
	(
		export AZURE_STORAGE_ACCOUNT="$lake" AZURE_STORAGE_KEY
		AZURE_STORAGE_KEY="$(secret_value lake-key)"
		az storage fs exists -n "$ETL_CONTAINER" --query exists -o tsv | grep -q true ||
			az storage fs create -n "$ETL_CONTAINER" -o none
	) >"$WORK/etl-lake.log" 2>&1 || fail "the container $ETL_CONTAINER"
	cat >"$WORK/load-etl-lake.sql" <<SQL
INSTALL azure; LOAD azure;
CREATE SECRET lake (TYPE azure, CONNECTION_STRING 'DefaultEndpointsProtocol=https;AccountName=$lake;AccountKey=$(secret_value lake-key);EndpointSuffix=core.windows.net');
COPY (SELECT i AS payment_id, (i % 5000) + 1 AS physician_id, DATE '2024-03-01' + CAST(i % 30 AS INTEGER) AS paid_on,
             round(random() * 10000, 2) AS amount, ['food', 'travel', 'consulting', 'education'][(i % 4) + 1] AS nature
      FROM range(300000) t(i))
    TO '$url/payments' (FORMAT parquet, PARTITION_BY (paid_on), OVERWRITE_OR_IGNORE);
SQL
	load_job load-etl-lake "$WORK/load-etl-lake.sql"
	(
		export AZURE_STORAGE_ACCOUNT="$lake" AZURE_STORAGE_KEY
		AZURE_STORAGE_KEY="$(secret_value lake-key)"
		acl="user::rwx,group::r-x,other::---,user:$(principal_sp load-etl):r-x"
		az storage fs access set-recursive -f "$ETL_CONTAINER" -p / --acl "$acl" -o none
	) >"$WORK/etl-lake.log" 2>&1 || {
		redact <"$WORK/etl-lake.log" >&2
		fail "load-etl's rights in $ETL_CONTAINER"
	}

	etl_azure_values "$url/" >"$WORK/tresor-etl-values.json" || fail "tresor's values"
	helm_ upgrade tresor oci://ghcr.io/hugr-lab/charts/tresor-server --version "$(chart_pin tresor-server)" \
		-n "$TRESOR_NS" -f "$WORK/tresor-etl-values.json" --wait --timeout 300s >"$WORK/tresor-helm.log" 2>&1 || {
		redact <"$WORK/tresor-helm.log" >&2
		k -n "$TRESOR_NS" logs -l app.kubernetes.io/instance=tresor --tail 20 --prefix 2>&1 | redact >&2 || true
		fail "tresor-server with the identity load-etl"
	}
	# the login and the secret: the ETL's role alone may use either - the token is the application's, whoever reads it
	echo "{\"type\": \"tresor_service_login\", \"provider\": \"config\", \"scope\": [\"$url/\"],
		\"params\": {\"flow\": \"rule\", \"identity\": \"load-etl\", \"scope\": \"https://storage.azure.com/.default\"}}" |
		tresor_put load_etl_login
	[ -n "$CHECKER" ] || checker_up
	pod="$(pods "${GROUPS_[0]}" | head -1)"
	[ "$(as admin "$pod" "SELECT count(*) FROM platform.cluster_items WHERE kind = 'extension' AND name = 'azure'")" != 0 ] ||
		as admin "$pod" "ACL CLUSTER INSTALL EXTENSION azure FROM core" >/dev/null || fail "CLUSTER INSTALL EXTENSION azure"
	cat >"$WORK/load-etl-azure.in.sql" <<SQL
INSTALL azure FROM platform; LOAD azure FROM platform;
CREATE OR REPLACE PERSISTENT SECRET load_etl_lake IN owner (TYPE azure, PROVIDER access_token, ACCOUNT_NAME '$lake',
    SCOPE '$url/', ACCESS_TOKEN 'mint+rule://load_etl_login#access_token');
CALL owner.grant_secret('load_etl_login', 'role:load_etl', ['use']);
CALL owner.grant_secret('load_etl_lake', 'role:load_etl', ['use']);
SELECT 'etl-azure done';
SQL
	tresor_job load-etl-azure "$WORK/load-etl-azure.in.sql"
	grep -q 'etl-azure done' "$WORK/load-etl-azure.log" || fail "the ETL's secret was not written ($WORK/load-etl-azure.log)"
	ok "the ETL's own files: $url, its token made by tresor-server for the application load-etl"
}
