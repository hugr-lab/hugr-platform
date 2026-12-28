# shellcheck shell=bash
# The platform's extension store in the demo (spec 021, hugr-node spec 056): the nodes load from their set and nothing
# else, a profile item from duckdb's core arrives through the orchestrator's ensure, a node's own INSTALL is refused,
# and the orchestrator's fetches are audit records on the collector (spec 022).

# check_extension_store: the store as the nodes see it and as the orchestrator records it
check_extension_store() {
	step "the extension store (spec 021): the nodes load from their set, an item from core arrives through the orchestrator"
	local pod out set
	pod="$(first_pod a)"
	set="$(k -n hugr get hp -o jsonpath='{.items[0].status.extensionSet}')"
	[ -n "$set" ] || fail "the platform's groups run no set of the store"
	[ "$(k -n hugr get pod "$pod" -o jsonpath='{.metadata.annotations.platform\.hugr\.io/extension-set}')" = "$set" ] ||
		fail "$pod does not mount the set $set"
	# every extension a node loaded from a file is its set's, from repository platform; httpfs and hugr_node among them
	out="$(as breakglass "$pod" "ACL NATIVE SELECT count(*) FROM duckdb_extensions() WHERE loaded AND install_path NOT IN ('(BUILT-IN)', '') AND (NOT starts_with(install_path, '/var/lib/hugr-node/extensions/') OR installed_from <> 'platform')")" ||
		fail "the extensions $pod loaded"
	[ "$out" = 0 ] || fail "$pod loaded $out extension(s) from outside its set"
	out="$(as breakglass "$pod" "ACL NATIVE SELECT count(*) FROM duckdb_extensions() WHERE loaded AND installed_from = 'platform' AND extension_name IN ('httpfs', 'hugr_node')")" ||
		fail "the boot extensions on $pod"
	[ "$out" = 2 ] || fail "$pod did not load httpfs and hugr_node from the platform's set ($out)"
	ok "$pod loads from the set $set alone: httpfs and hugr_node from repository platform, nothing from elsewhere"
	# spec 024: the store took hugr_node from the source hugr (hugr-lab's extension repository, or the run's from a dist), never
	# from kista
	out="$(as admin "$pod" "SELECT source || ' ' || version FROM platform.extension_store WHERE name = 'hugr_node'")" ||
		fail "hugr_node in the platform's store"
	[ "$out" = "hugr $NODE_EXT_VERSION" ] || fail "hugr_node in the store is not hugr $NODE_EXT_VERSION's: $out"
	ok "the store took hugr_node $NODE_EXT_VERSION from the source hugr ($HUGR_REPO_URL)"

	# a node installs nothing by itself: its only extension directory is read-only
	if out="$(as breakglass "$pod" "ACL NATIVE INSTALL fts FROM core" 2>&1)"; then
		fail "$pod installed fts from core by itself"
	fi
	ok "a node's own INSTALL is refused ($(head -c 120 <<<"$out" | tr '\n' ' '))"

	# a profile item from core: the writing node asks the orchestrator, which fetches, verifies and re-signs it into the
	# set, and the node loads it from there
	profile_set '{"action": "install", "extension": "inet", "repository": "core"}' || fail "the item inet from core"
	eventually 120 "inet loaded on a node of the cluster" inet_loaded
	out="$(console_api admin GET extensions)" || fail "the console's Repositories section"
	json_true "$out" "any(e['name'] == 'inet' and e['source'] == 'core' for s in r['sets'] if s['id'] == a[0] for e in s['entries'])" "$set" ||
		fail "the set $set holds no inet from core: $out"
	eventually 90 "the orchestrator's fetch of inet on the collector" otel_has_log \
		'r["resource"].get("service.name") == "hugr-orchestrator" and r["attrs"].get("hugr.kind") == "extension.fetch" and r["attrs"].get("hugr.extension") == "inet" and r["attrs"].get("hugr.outcome") == "done"'
	otel_has_log 'r["attrs"].get("hugr.kind") == "extension.fetch" and r["attrs"].get("hugr.extension") == "hugr_node"' ||
		fail "no extension.fetch record of hugr_node"
	profile_set '{"action": "remove", "extension": "inet"}' || fail "the item inet removed"
	ok "the item inet from core arrived through the orchestrator's ensure into the set; its fetch and the boot entries' are records on the collector"
}

# inet_loaded: a node of group a loaded inet, from the platform's set
inet_loaded() {
	local pod
	for pod in $(pods a); do
		[ "$(as breakglass "$pod" "ACL NATIVE SELECT count(*) FROM duckdb_extensions() WHERE extension_name = 'inet' AND loaded AND installed_from = 'platform'")" = 1 ] &&
			return 0
	done
	return 1
}
