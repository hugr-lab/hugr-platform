# shellcheck shell=bash
# The load's pools and people (spec 034). A service - the demo's own, the principal pool, role mcp_pool - holds a pool of
# each of acl-clients' packages: Go's aclpool, Python's hugr-acl, Java's AclPool. Each acts for the load's applications
# and, on Entra, for people: users of the tenant signed in once by person-login.sh, whose files Azure itself guards.
# Every answer names whom it was for (probe.whoami: the subject the node saw), and the client compares.
LOAD_POOLS="${LOAD_POOLS:-go python java}" # none: no pool
LOAD_POOL_USERS="${LOAD_POOL_USERS:-12}"   # a pool's threads
LOAD_POOL_SIZE="${LOAD_POOL_SIZE:-4}"      # its sessions: fewer than its threads, so a session changes users all the time
LOAD_PEOPLE_DIR="${HUGR_LOAD_PEOPLE:-$HOME/.cache/hugr-platform-load/people}"
if [ "${LOAD_SIZE:-small}" = full ]; then
	LOAD_PERSON_FILES="${LOAD_PERSON_FILES:-200}" LOAD_PERSON_ROWS="${LOAD_PERSON_ROWS:-60000000}"
else
	LOAD_PERSON_FILES="${LOAD_PERSON_FILES:-10}" LOAD_PERSON_ROWS="${LOAD_PERSON_ROWS:-200000}"
fi
LAKE_CONTAINER=people

# load_people: the people signed in on this machine - none on Keycloak
load_people() {
	[ "$IDP_NAME" != Keycloak ] && [ -d "$LOAD_PEOPLE_DIR" ] || return 0
	local dir name
	for dir in "$LOAD_PEOPLE_DIR"/*/; do
		name="$(basename "$dir")"
		[[ "$name" =~ ^hugr-load-[0-9]+$ ]] || continue
		# a profile is there from the login's start: a person counts once the browser signed them in
		[ -n "$(AZURE_CONFIG_DIR="$LOAD_PEOPLE_DIR/$name" az account show --query user.name -o tsv 2>/dev/null)" ] && echo "$name"
	done
	return 0
}
person_oid() { entra_get "person-$1"; }

# person_run_token <name>: the person's token for the nodes, in the run's secrets once it carries load_person
person_run_token() {
	local file="$WORK/secrets/person-$1"
	(umask 077 && AZURE_CONFIG_DIR="$LOAD_PEOPLE_DIR/$1" az account get-access-token --tenant "$(entra_get tenant)" \
		--scope "api://$(entra_get app-hugr)/access" --query accessToken -o tsv 2>"$WORK/person-$1.err" | tr -d '\n' >"$file.new")
	python3 -c 'import base64, json, sys
part = open(sys.argv[1]).read().split(".")[1]
claims = json.loads(base64.urlsafe_b64decode(part + "=" * (-len(part) % 4)))
sys.exit(0 if "load_person" in claims.get("roles", []) and "idtyp" not in claims else 1)' "$file.new" 2>/dev/null &&
		mv "$file.new" "$file" && mask "$file"
}

# people_secret: every person's token into the clients' namespace - again every few minutes while the load runs; az gives
# a new one near the old one's end
people_secret() {
	local p args=()
	for p in $(load_people); do
		person_run_token "$p" || return 1
		args+=(--from-file="$p=$WORK/secrets/person-$p")
	done
	k -n "$LOAD_NS" create secret generic people ${args[@]+"${args[@]}"} --dry-run=client -o yaml | k apply -f - >/dev/null
}

# install_people: each person holds load_person at the nodes' app, and consented - the grant is made for them alone - to
# the nodes' app reading Azure storage in their name; their folder in the run's storage account is theirs to read, the
# others' are not
install_people() {
	local people p oid storage
	people="$(load_people)"
	[ -n "$people" ] || {
		ok "nobody is signed in (person-login.sh): the load runs without people"
		return 0
	}
	step "the people: $(echo $people) - their role, their consent, their files on Azure storage"
	storage="$(az ad sp show --id "$ENTRA_STORAGE" --query id -o tsv)" || fail "Azure Storage's service principal"
	for p in $people; do
		oid="$(az ad user show --id "$(AZURE_CONFIG_DIR="$LOAD_PEOPLE_DIR/$p" az account show --query user.name -o tsv)" --query id -o tsv)" &&
			[ -n "$oid" ] || fail "$p in the tenant"
		entra_put "person-$p" "$oid"
		entra_assign "person_oid $p" hugr load_person
		[ -n "$(graph GET "servicePrincipals/$(entra_get sp-hugr)/oauth2PermissionGrants" \
			--query "value[?principalId=='$oid' && resourceId=='$storage'].id | [0]" -o tsv)" ] ||
			graph POST oauth2PermissionGrants --headers Content-Type=application/json -o none --body "{
				\"clientId\": \"$(entra_get sp-hugr)\", \"consentType\": \"Principal\", \"principalId\": \"$oid\",
				\"resourceId\": \"$storage\", \"scope\": \"user_impersonation\"}" || fail "$p's consent"
	done
	for p in $people; do eventually 600 "$p's token carries load_person" person_run_token "$p"; done

	LAKE="hugrdemo${RUN_ID}lake"
	azs storage account show -g "$AKS_RG" -n "$LAKE" -o none 2>/dev/null ||
		azs storage account create -g "$AKS_RG" -n "$LAKE" --sku Standard_LRS --kind StorageV2 --hns true \
			--min-tls-version TLS1_2 --allow-blob-public-access false -o none || fail "the storage account $LAKE"
	secret_file lake-key azs storage account keys list -g "$AKS_RG" -n "$LAKE" --query '[0].value' -o tsv >/dev/null
	LAKE_URL="abfss://$LAKE_CONTAINER@$LAKE.dfs.core.windows.net"
	# the files are written in the cluster, by a Job with the account's key: they do not cross this machine's network
	{
		echo "INSTALL azure; LOAD azure;"
		echo "CREATE SECRET lake (TYPE azure, CONNECTION_STRING 'DefaultEndpointsProtocol=https;AccountName=$LAKE;AccountKey=$(secret_value lake-key);EndpointSuffix=core.windows.net');"
		for p in $people shared; do
			echo "COPY (SELECT '$p' AS who, i AS id, i % 1000 AS k, (i * 7919) % 100003 / 100.0 AS amount, i % $LOAD_PERSON_FILES AS part
			      FROM range($LOAD_PERSON_ROWS) r(i))
			      TO '$LAKE_URL/$p' (FORMAT parquet, PARTITION_BY (part), OVERWRITE_OR_IGNORE);"
		done
	} >"$WORK/load-people.sql"
	(
		export AZURE_STORAGE_ACCOUNT="$LAKE" AZURE_STORAGE_KEY
		AZURE_STORAGE_KEY="$(secret_value lake-key)"
		az storage fs create -n "$LAKE_CONTAINER" -o none 2>/dev/null || true
		az storage fs exists -n "$LAKE_CONTAINER" --query exists -o tsv
	) >"$WORK/people-lake.log" 2>&1 && grep -q true "$WORK/people-lake.log" || fail "the container $LAKE_CONTAINER"
	load_job load-people "$WORK/load-people.sql"
	(
		export AZURE_STORAGE_ACCOUNT="$LAKE" AZURE_STORAGE_KEY
		AZURE_STORAGE_KEY="$(secret_value lake-key)"
		walk="" # everybody walks the container's root, each their own folder and the shared one
		for p in $people; do walk="$walk,user:$(person_oid "$p"):--x"; done
		az storage fs access set -f "$LAKE_CONTAINER" -p / --acl "user::rwx,group::r-x,other::---$walk" -o none || exit 1
		for p in $people; do
			az storage fs access set-recursive -f "$LAKE_CONTAINER" -p "$p" \
				--acl "user::rwx,group::r-x,other::---,user:$(person_oid "$p"):r-x" -o none || exit 1
		done
		az storage fs access set-recursive -f "$LAKE_CONTAINER" -p shared \
			--acl "user::rwx,group::r-x,other::---${walk//--x/r-x}" -o none
	) >"$WORK/people-lake.log" 2>&1 || {
		redact <"$WORK/people-lake.log" >&2
		fail "the folders' rights in $LAKE"
	}
	ok "the people: $LOAD_PERSON_FILES files of $LOAD_PERSON_ROWS rows each person's own, as many shared"
}

# install_pools_policy: the catalog probe, whom the service may act for, and the people's rights - after install_policy
# and install_big, whose roles it names
install_pools_policy() {
	step "the pools' policy: the catalog probe, mcp_pool acting for the load's roles, the people's own storage"
	local r lake=""
	# the extension azure through a node first, as install_extensions has the others
	if [ -n "$(load_people)" ]; then
		[ -n "$CHECKER" ] || checker_up
		local pod
		pod="$(pods "${GROUPS_[0]}" | head -1)"
		[ "$(as admin "$pod" "SELECT count(*) FROM platform.cluster_items WHERE kind = 'extension' AND name = 'azure'")" != 0 ] ||
			as admin "$pod" "ACL CLUSTER INSTALL EXTENSION azure FROM core" >/dev/null || fail "CLUSTER INSTALL EXTENSION azure"
		LAKE="hugrdemo${RUN_ID}lake" LAKE_URL="abfss://$LAKE_CONTAINER@hugrdemo${RUN_ID}lake.dfs.core.windows.net"
		lake="INSTALL azure FROM platform; LOAD azure FROM platform;
CREATE OR REPLACE PERSISTENT SECRET load_people IN owner (TYPE azure, PROVIDER access_token, ACCOUNT_NAME '$LAKE',
    SCOPE '$LAKE_URL/', ACCESS_TOKEN 'mint+exchange://https://storage.azure.com?scope=https://storage.azure.com/.default');
CALL owner.grant_secret('load_people', 'role:load_person', ['use']);"
	fi
	{
		cat <<SQL
INSTALL postgres_scanner FROM platform; LOAD postgres_scanner FROM platform;
$lake
ATTACH '' AS pg (TYPE postgres, SECRET hugr_policy_catalog);
SELECT acl_use_db('pg', 'acl');
SET GLOBAL acl_allow_anonymous_admin = true;
ACL ADMIN ALTER CLIENT demo SET ATTRIBUTES (region = '$(region_claim)', sub = 'sub');
ACL ADMIN CREATE ROLE IF NOT EXISTS mcp_pool;
ACL ADMIN CREATE ROLE IF NOT EXISTS load_person;
ACL ADMIN GRANT RESOURCE GROUP users TO ROLE load_person;
ACL ADMIN GRANT RESOURCE GROUP users TO ROLE mcp_pool;
ACL ADMIN CREATE VIRTUAL CATALOG IF NOT EXISTS probe COMMENT 'spec 034: whom an answer is for';
ACL ADMIN CREATE OR REPLACE VIRTUAL VIEW probe.whoami (sub VARCHAR) AS SELECT acl_claim('sub') AS sub;
SQL
		for r in load_reader load_other load_person mcp_pool; do
			echo "ACL ADMIN GRANT CATALOG probe TO ROLE $r WITH (select);"
		done
		echo "ACL ADMIN GRANT FUNCTION read_parquet TABLE TO ROLE load_person AS USER;"
		# the roles a user is taken for: the big catalog's ones the users hold too, or they would act without them
		echo "ACL ADMIN ALTER ROLE mcp_pool SET ACT FOR ROLES (analyst_a, load_reader, load_other, load_person$(
			for r in $(seq 0 $((BIG_HELD - 1))); do printf ', big_%04d' "$r"; done));"
		echo "SELECT 'pools done';"
		echo "SET GLOBAL acl_allow_anonymous_admin = false;"
	} >"$WORK/load-pools.in.sql"
	tresor_job load-pools "$WORK/load-pools.in.sql"
	grep -q 'pools done' "$WORK/load-pools.log" || fail "the pools' policy was not written ($WORK/load-pools.log)"
	ok "the pools' policy"
}

# pool_users: whom the pools act for - name|group|area|client id, or @token file
pool_users() {
	local p
	echo "load-eu|reader|eu|$(principal_id load-eu)"
	echo "load-us|reader|us|$(principal_id load-us)"
	echo "load-other|other||$(principal_id load-other)"
	echo "load-person|big||$(principal_id load-person)"
	for p in $(load_people); do echo "$p|person|$p|@/people/$p"; done
}
# pool_classes: name|weight|group|check|sql. A reader's area is read off the rows themselves: the row filters and the
# claims inside a view must be the user's, not a neighbour's
pool_classes() {
	local lake="abfss://$LAKE_CONTAINER@hugrdemo${RUN_ID:-}lake.dfs.core.windows.net"
	cat <<TXT
pool_whoami|2|*|me|SELECT sub FROM probe.whoami
pool_sales|4|reader|area|SELECT w.sub, CASE WHEN o.ship_country IN ($EU_COUNTRIES) THEN 'eu' ELSE 'us' END AS area, count(*) FROM sales.orders o CROSS JOIN probe.whoami w GROUP BY ALL
pool_taxi|2|reader|area|SELECT w.sub, CASE t.VendorID WHEN 1 THEN 'eu' ELSE 'us' END AS area, count(*), sum(fare_amount) FROM taxi.trips t CROSS JOIN probe.whoami w GROUP BY ALL
pool_payments|2|reader|area|SELECT w.sub, p.region AS area, sum(p.amount) FROM files.payments p CROSS JOIN probe.whoami w WHERE p.month = {rand:1:12} GROUP BY ALL
pool_refused|2|other|!sales|SELECT count(*) FROM sales.orders
TXT
	[ -z "$(load_people)" ] || cat <<TXT
pool_my_files|4|person|area|SELECT (SELECT sub FROM probe.whoami) AS sub, who, count(*), sum(amount) FROM read_parquet('$lake/{user}/*/*.parquet') WHERE k = {rand:0:999} GROUP BY ALL
pool_shared_files|2|person|me|SELECT (SELECT sub FROM probe.whoami) AS sub, count(*), sum(amount) FROM read_parquet('$lake/shared/*/*.parquet')
pool_others_files|3|person|!uthoriz|SELECT count(*) FROM read_parquet('$lake/{other}/*/*.parquet')
TXT
}

# pool_job <go | python | java>
pool_job() {
	local image="load-pool-$1" command=""
	[ "$1" != java ] || image=load-jdbc command='command: [java, "--add-opens=java.base/java.nio=ALL-UNNAMED", -cp, "/opt/acl-jdbc.jar:/opt/classes", PoolWorker]'
	k -n "$LOAD_NS" delete job "pool-$1" --ignore-not-found --wait >/dev/null
	placed <<YAML | k apply -f - >/dev/null
apiVersion: batch/v1
kind: Job
metadata: {name: pool-$1, namespace: $LOAD_NS}
spec:
  backoffLimit: 0
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: pool
          image: $(img "$image")
          imagePullPolicy: $PULL
          $command
          env:
            - {name: LOAD_DOOR, value: "hugr-front.hugr.svc:32010"}
            - {name: LOAD_CA, value: /load/ca.crt}
            - {name: LOAD_TOKEN_URL, value: "$(load_token_url)"}
            - {name: LOAD_TOKEN_SCOPE, value: "$(load_token_scope)"}
            - {name: LOAD_CLIENT, value: "$(principal_id pool)"}
            - {name: LOAD_SECRET_FILE, value: /principals/principal-pool}
            - {name: LOAD_SECRETS, value: /principals}
            - {name: LOAD_USERS, value: "$LOAD_POOL_USERS"}
            - {name: LOAD_POOL_SIZE, value: "$LOAD_POOL_SIZE"}
            - {name: LOAD_POOL_USERS, value: /load/pool-users.txt}
            - {name: LOAD_CLASSES, value: /load/pool-classes.txt}
            - {name: LOAD_SECONDS, value: "$LOAD_SECONDS"}
          resources: {requests: {cpu: 250m, memory: 256Mi}, limits: {memory: 1Gi}}
          volumeMounts:
            - {name: load, mountPath: /load, readOnly: true}
            - {name: principals, mountPath: /principals, readOnly: true}
            - {name: people, mountPath: /people, readOnly: true}
      volumes:
        - {name: load, configMap: {name: load}}
        - {name: principals, secret: {secretName: principals}}
        - {name: people, secret: {secretName: people, optional: true}}
YAML
}
