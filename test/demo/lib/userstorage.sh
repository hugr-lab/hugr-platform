# shellcheck shell=bash
# A person's own access to Azure storage (spec 033; AKS and Entra only): whoever runs the demo, signed in with az, reads
# abfss:// through the front as themselves. The storage decides: the folder open is theirs to read, closed is not.
#   HUGR_DEMO_LONG_SESSION  minutes one session stays open before it reads again (0: not checked; over 90 to outlive
#                           the storage's token; it fails until a session's renewed token reaches tresor: spec 033)
SEVEN_ROWS=UEFSMRUAFXwVfCwVDhUAFQYVBgAAAgAAAA4BAAAAAAAAAAABAAAAAAAAAAIAAAAAAAAAAwAAAAAAAAAEAAAAAAAAAAUAAAAAAAAABgAAAAAAAAAVAhksNQAYDWR1Y2tkYl9zY2hlbWEVAgAVBCUCGAFpJSQAFg4ZHBkcJgAcFQQZFQAZGAFpFQAWDhaeARaeASYIPBgIBgAAAAAAAAAYCAAAAAAAAAAAFgAoCAYAAAAAAAAAGAgAAAAAAAAAABERABkcFQAVABUCAAAAFp4BFg4mCBaeAQAoMUR1Y2tEQiB2ZXJzaW9uIHYyLjAuMC1kZXY4OTc4MiAoYnVpbGQgOGQ3ODExNGU5MCkZHBwAAAC9AAAAUEFSMQ==

# user_storage_up: the run's storage account (in the run's group, deleted with it), a file in open/ and one in closed/
user_storage_up() {
	local dir person
	LAKE="hugrdemo${RUN_ID}lake"
	person="$(entra_get person)"
	azs storage account show -g "$AKS_RG" -n "$LAKE" -o none 2>/dev/null ||
		azs storage account create -g "$AKS_RG" -n "$LAKE" --sku Standard_LRS --kind StorageV2 --hns true \
			--min-tls-version TLS1_2 --allow-blob-public-access false -o none || fail "the storage account $LAKE"
	secret_file lake-key azs storage account keys list -g "$AKS_RG" -n "$LAKE" --query '[0].value' -o tsv >/dev/null
	python3 -c 'import base64, sys; open(sys.argv[1], "wb").write(base64.b64decode(sys.argv[2]))' "$WORK/seven.parquet" "$SEVEN_ROWS"
	(
		export AZURE_STORAGE_ACCOUNT="$LAKE" AZURE_STORAGE_KEY
		AZURE_STORAGE_KEY="$(secret_value lake-key)"
		az storage fs create -n data -o none 2>/dev/null || true
		for dir in open closed; do
			az storage fs file upload -f data -s "$WORK/seven.parquet" -p "$dir/f.parquet" --overwrite -o none || exit 1
		done
		# the person may walk both folders and list them; the file in open alone is theirs to read
		az storage fs access set -f data -p / --acl "user::rwx,group::r-x,other::---,user:$person:--x" -o none &&
			az storage fs access set -f data -p open --acl "user::rwx,group::r-x,other::---,user:$person:r-x" -o none &&
			az storage fs access set -f data -p closed --acl "user::rwx,group::r-x,other::---,user:$person:r-x" -o none &&
			az storage fs access set -f data -p open/f.parquet --acl "user::rw-,group::r--,other::---,user:$person:r--" -o none
	) >"$WORK/lake.log" 2>&1 || {
		redact <"$WORK/lake.log" >&2
		fail "the files in $LAKE"
	}
	LAKE_URL="abfss://data@$LAKE.dfs.core.windows.net"
}

azure_loaded() {
	local g pod
	for g in "${GROUPS_[@]}"; do
		for pod in $(pods "$g"); do
			[ "$(as breakglass "$pod" "ACL NATIVE SELECT count(*) FROM duckdb_extensions() WHERE extension_name = 'azure' AND loaded AND installed_from = 'platform'")" = 1 ] ||
				return 1
		done
	done
}

# lake_steps <steps file> <out> <the pool or the person>: one session through the front, the checker's -steps
lake_steps() {
	front_port || fail "the front's port"
	local who=(-token-file "$WORK/secrets/person-token")
	# shellcheck disable=SC2046 # the IdP's flags are words
	[ "$3" = person ] || who=($(token_flags) -client "$(principal_id pool)" -secret-file "$WORK/secrets/principal-pool"
		-act "person=:$WORK/secrets/person-token")
	"$CHECKER" "${who[@]}" -node "127.0.0.1:$(cat "$WORK/ports/front")" -server-name hugr-front.hugr.svc \
		-ca "$WORK/ca.crt" -steps "$1" -timeout "${LAKE_WAIT:-600}s" >"$2" 2>"$2.err"
}
# lake_is <out> <n> <pattern>: the step's answer matches the glob
lake_is() {
	local got
	got="$(sed -n "s/^$2 [a-z]*: //p" "$1")"
	# shellcheck disable=SC2053 # the pattern is a glob
	[[ "$got" == $3 ]] || fail "step $2: '$got', not '$3' ($(redact <"$1.err" | head -3))"
}
lake_reads() {
	printf "pool\tSELECT count(*) FROM read_parquet('%s/open/f.parquet')\n" "$LAKE_URL" >"$WORK/lake.probe"
	lake_steps "$WORK/lake.probe" "$WORK/lake.probe.out" person && grep -q '^1 pool: 7$' "$WORK/lake.probe.out"
}
node_reads_closed() {
	[ "$(as breakglass "$1" "ACL NATIVE SELECT count(*) FROM read_parquet('$LAKE_URL/closed/*.parquet')")" = 7 ]
}

# check_user_door: the doors' secret (spec 009) read by the person through the console's /tresor is a token tresor minted
# for them On-Behalf-Of, for the nodes; the console's node takes it as theirs
check_user_door() {
	step "the doors' secret on $IDP_NAME: a person's token for tresor, exchanged On-Behalf-Of for the nodes'"
	local me port
	eventually 300 "the person's token for tresor carries $DOORS_ROLE" person_token tresor "$DOORS_ROLE"
	port="$(console_port)" || fail "the console's port"
	user_door() {
		me="$(bounded 60 "$CHECKER" -token-file "$WORK/secrets/person-token-tresor" -server-name hugr-platform-console.hugr.svc \
			-ca "$WORK/ca.crt" -console "https://127.0.0.1:$port" -door hugr_door 2>"$WORK/user-door.err")"
	}
	# a new federated credential reaches all of Entra in minutes (AADSTS700211 until then)
	eventually 300 "the person reads hugr_door" user_door
	json_true "$me" "r['rights']['bundles'] == []" || fail "the person at the console by hugr_door: $me"
	ok "hugr_door read by the person: tresor's token for the nodes, in the person's name; the console's node takes it as theirs (no bundle)"
}

# check_user_storage: the person reads the open file by its path and by a mask and is refused the closed one - also
# after the node read it with a secret of its own; a pool acting for the person gets the person's answers
check_user_storage() {
	step "a person reads Azure storage as themselves (spec 033): the session's token to tresor as it is, On-Behalf-Of there"
	local g pod out="$WORK/lake.out" n last
	eventually 300 "the person's token for the nodes carries analyst_a and no idtyp" person_token
	user_storage_up
	azure_loaded || profile_set '{"action": "install", "extension": "azure", "repository": "core"}' || fail "the item azure from core"
	eventually 180 "azure loaded on every node" azure_loaded
	cat >"$WORK/lake.in.sql" <<SQL
INSTALL postgres_scanner FROM platform;
LOAD postgres_scanner FROM platform;
INSTALL azure FROM platform;
LOAD azure FROM platform;
CREATE OR REPLACE PERSISTENT SECRET lake IN owner (TYPE azure, PROVIDER access_token, ACCOUNT_NAME '$LAKE',
    SCOPE '$LAKE_URL/', ACCESS_TOKEN 'mint+exchange://https://storage.azure.com?scope=https://storage.azure.com/.default');
CALL owner.grant_secret('lake', 'role:analyst_a', ['use']);
CREATE OR REPLACE PERSISTENT SECRET lake_nodes IN owner (TYPE azure, SCOPE '$LAKE_URL/closed/', CONNECTION_STRING
    'DefaultEndpointsProtocol=https;AccountName=$LAKE;AccountKey=$(secret_value lake-key);EndpointSuffix=core.windows.net');
CALL owner.grant_secret('lake_nodes', '$NODES_PRINCIPAL', ['use']);
ATTACH '' AS pg (TYPE postgres, SECRET hugr_policy_catalog);
SELECT acl_use_db('pg', 'acl');
SET GLOBAL acl_allow_anonymous_admin = true;
ACL ADMIN GRANT FUNCTION read_parquet TABLE TO ROLE analyst_a AS USER;
ACL ADMIN CREATE ROLE IF NOT EXISTS mcp_pool;
ACL ADMIN GRANT RESOURCE GROUP a TO ROLE mcp_pool;
ACL ADMIN ALTER ROLE mcp_pool SET ACT FOR ROLES (analyst_a);
SELECT 'version:' || acl_cluster_version();
SET GLOBAL acl_allow_anonymous_admin = false;
SQL
	tresor_job lake "$WORK/lake.in.sql"
	grep -q '^"\{0,1\}version:' "$WORK/lake.log" || fail "the storage's secrets and grants were not written"
	eventually 120 "the person reads the open file" lake_reads

	printf "pool\tSELECT count(*) FROM read_parquet('$LAKE_URL/%s')\n" \
		closed/f.parquet 'closed/*.parquet' open/f.parquet 'open/*.parquet' >"$WORK/lake.steps"
	lake_steps "$WORK/lake.steps" "$out" person || fail "the person's session: $(redact <"$out.err")"
	sed 's/^/    /' "$out" | redact | cut -c1-240
	lake_is "$out" 1 'refused: *'
	lake_is "$out" 2 'refused: *'
	lake_is "$out" 3 7
	lake_is "$out" 4 7
	ok "the person reads open/ by path and by mask, and the storage refuses closed/ to them"

	for g in "${GROUPS_[@]}"; do
		for pod in $(pods "$g"); do
			eventually 90 "$pod reads the closed file with the nodes' own secret" node_reads_closed "$pod"
		done
	done
	lake_steps "$WORK/lake.steps" "$out" person || fail "the person's session: $(redact <"$out.err")"
	for n in 1 2; do lake_is "$out" "$n" 'refused: *'; done
	for n in 3 4; do lake_is "$out" "$n" 7; done
	ok "every node read the closed file with the nodes' secret: the person is still refused it, by path and by mask"

	{
		cat "$WORK/lake.steps"
		sed 's/^pool/person/' "$WORK/lake.steps"
	} >"$WORK/lake-pool.steps"
	eventually 90 "the nodes know mcp_pool may act for the person" lake_pool_acts
	lake_steps "$WORK/lake-pool.steps" "$out" pool || fail "the pool's session: $(redact <"$out.err")"
	for n in 1 2 3 4 5 6; do lake_is "$out" "$n" 'refused: *'; done
	for n in 7 8; do lake_is "$out" "$n" 7; done
	ok "a pool reads nothing of its own there; acting for the person it gets the person's answers"

	[ "${HUGR_DEMO_LONG_SESSION:-0}" -gt 0 ] || return 0
	# the session is used every five minutes (an idle one is closed), its token renewed as a driver renews it: az gives a
	# new one near the old one's end
	rm -f "$WORK"/lake.later-*
	last=$((HUGR_DEMO_LONG_SESSION / 5))
	{
		sed -n 3p "$WORK/lake.steps"
		for n in $(seq "$last"); do printf 'wait\t%s\npool\tSELECT 1\n' "$WORK/lake.later-$n"; done
		sed -n '3p;1p' "$WORK/lake.steps"
	} >"$WORK/lake-long.steps"
	lake_clock "$last" &
	LAKE_WAIT=$((HUGR_DEMO_LONG_SESSION * 60 + 600)) lake_steps "$WORK/lake-long.steps" "$out" person ||
		fail "the long session: $(redact <"$out.err")"
	sed 's/^/    /' "$out" | redact | cut -c1-240
	lake_is "$out" 1 7
	lake_is "$out" "$((2 * last + 2))" 7
	lake_is "$out" "$((2 * last + 3))" 'refused: *'
	ok "the same session after $HUGR_DEMO_LONG_SESSION minutes: the open file reads, the closed one is refused"
}
# lake_clock <n>: every five minutes the person's token renewed, and the long session's next step let go
lake_clock() {
	local n
	for n in $(seq "$1"); do
		sleep 300
		person_token >/dev/null 2>&1 || true
		touch "$WORK/lake.later-$n"
	done
}
lake_pool_acts() {
	printf 'person\tSELECT 1\n' >"$WORK/lake.probe"
	lake_steps "$WORK/lake.probe" "$WORK/lake.probe.out" pool && grep -q '^1 person: 1$' "$WORK/lake.probe.out"
}
