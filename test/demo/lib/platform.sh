# shellcheck shell=bash
# The operator and the platform (spec 004): the operator from this checkout (its certificate the run's), the
# HugrPlatform pointing at the demo's services, the groups a and b.

# the node's catalog as its build says it (spec 008: the release names both, a node of one's own names them here):
# NODE_CATALOG_SCHEMA and NODE_CATALOG_MIN_READER, both or neither; neither: the chart's
NODE_CATALOG=""
if [ -n "${NODE_CATALOG_SCHEMA:-}${NODE_CATALOG_MIN_READER:-}" ]; then
	case "${NODE_CATALOG_SCHEMA:-}:${NODE_CATALOG_MIN_READER:-}" in
	[1-9]*:[1-9]*) ;;
	*) fail "NODE_CATALOG_SCHEMA and NODE_CATALOG_MIN_READER are named together, each a schema version" ;;
	esac
	case "$NODE_CATALOG_SCHEMA$NODE_CATALOG_MIN_READER" in
	*[!0-9]*) fail "NODE_CATALOG_SCHEMA and NODE_CATALOG_MIN_READER are numbers" ;;
	esac
	[ "$NODE_CATALOG_MIN_READER" -le "$NODE_CATALOG_SCHEMA" ] ||
		fail "NODE_CATALOG_MIN_READER is a build at most NODE_CATALOG_SCHEMA"
	NODE_CATALOG=", catalogSchema: $NODE_CATALOG_SCHEMA, catalogMinReader: $NODE_CATALOG_MIN_READER"
fi

# cert-manager and its csi-driver: the platform chart's prerequisites (spec 005), at pinned versions
CERT_MANAGER_VERSION="${CERT_MANAGER_VERSION:-v1.21.2}"
CSI_DRIVER_VERSION="${CSI_DRIVER_VERSION:-v0.16.0}"

install_cert_manager() {
	step "cert-manager and its csi-driver: the platform's certificates (spec 005)"
	local chart args force=()
	# AKS rewrites cert-manager's webhooks, and an up over an up conflicts with that (Helm 4's server-side apply)
	[ "$PROVIDER" != aks ] || [[ "$(helm version --short)" != v4* ]] || force=(--force-conflicts)
	for chart in "cert-manager $CERT_MANAGER_VERSION --set crds.enabled=true" "cert-manager-csi-driver $CSI_DRIVER_VERSION"; do
		# shellcheck disable=SC2086 # the chart, its version and its flags are words
		set -- $chart
		args=("${@:3}")
		if ! helm_ upgrade --install "$1" "oci://quay.io/jetstack/charts/$1" --version "$2" -n cert-manager \
			--create-namespace ${args[@]+"${args[@]}"} ${force[@]+"${force[@]}"} --wait --timeout 300s >"$WORK/$1-helm.log" 2>&1; then
			cat "$WORK/$1-helm.log" >&2
			fail "$1 did not install"
		fi
	done
	ok "cert-manager $CERT_MANAGER_VERSION, csi-driver $CSI_DRIVER_VERSION"
}

# spec 021: the extension store's volume on the demo's one machine - a hostPath PersistentVolume offered as
# ReadWriteMany, of a class of its own so the chart's claim binds to it alone, its directory made writable for the
# operator (a hostPath is root's). Every up starts it afresh, as the cluster.
STORE_CLASS=hugr-demo-store
STORE_PATH=/tmp/hugr-extension-store
# install_store_volume [<pv name> <path>]: platform A's by default
install_store_volume() {
	# a cloud's cluster has machines in the plural: its own shared storage, as an installation has (provider_store)
	if declare -F provider_store >/dev/null; then
		provider_store
		return
	fi
	local pv="${1:-hugr-extension-store}" path="${2:-$STORE_PATH}"
	k delete pv "$pv" --ignore-not-found --wait >/dev/null
	k -n default delete pod hugr-store-prep --ignore-not-found --wait >/dev/null
	k -n default apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: hugr-store-prep}
spec:
  restartPolicy: Never
  containers:
    - name: prep
      image: $PROBE_IMAGE
      command: [sh, -c, "rm -rf /store/* && chmod 0777 /store"]
      volumeMounts: [{name: store, mountPath: /store}]
  volumes: [{name: store, hostPath: {path: $path, type: DirectoryOrCreate}}]
YAML
	k -n default wait --for=jsonpath='{.status.phase}'=Succeeded pod/hugr-store-prep --timeout=120s >/dev/null ||
		fail "the store's directory was not made"
	k -n default delete pod hugr-store-prep --ignore-not-found >/dev/null
	k apply -f - >/dev/null <<YAML
apiVersion: v1
kind: PersistentVolume
metadata: {name: $pv}
spec:
  capacity: {storage: 10Gi}
  accessModes: [ReadWriteMany]
  persistentVolumeReclaimPolicy: Delete
  storageClassName: $STORE_CLASS
  hostPath: {path: $path, type: Directory}
YAML
	ok "the extension store's volume $pv: $path on the machine, ReadWriteMany"
}

# chart_values: the umbrella's values for this run - no credential (spec 005): the images, the IdP, the vault, the
# database, the sizes, the groups. The CAs (public certificates) are given as files (--set-file)
chart_values() {
	local operator g replicas audience="" private=false
	operator="$(img hugr-platform)"
	[ -z "$IDP_FEDERATION_AUDIENCE" ] || audience="
      idp: {federationAudience: \"$IDP_FEDERATION_AUDIENCE\"}"
	case "$CLUSTER_ISSUER" in https://kubernetes.default.svc*) private=true ;; esac
	# the platform given its parts (spec 005 step 3): tresor and kista installed by their own charts (services.sh), the
	# demo's PostgreSQL
	cat <<YAML
global:
  tresor: {host: "$TRESOR_HOST"}
  repository: {prefix: "$KISTA_PREFIX"}
  database: {host: pg.db.svc}
  idp:
    issuer: "$IDP_ISSUER"
    tresorScope: "$TRESOR_SCOPE"
    sessionsAudience: "$SESSIONS_AUDIENCE"
    # native users (spec 017): hugr-init writes the nodes' use rule; tresor's configuration (services.sh) lists them
    # as the type's administrators - platform A's alone: platform B shares this tresor
    nodesPrincipal: "$NODES_PRINCIPAL"
  clusterIssuer: {url: "$CLUSTER_ISSUER", private: $private}
  duckdbVersion: "$DUCKDB_VERSION"
hugr-platform:
  # spec 021: the extension store on the demo's hostPath volume (ReadWriteMany: the cluster is one machine)
  extensions:
    storage: {storageClassName: $STORE_CLASS, size: 10Gi}
  operator:
    image: {repository: "${operator%:*}", tag: "${operator##*:}", pullPolicy: $PULL}
    replicas: 1
  internalCA: {existingSecret: hugr-internal-ca}
  # the checks and the console stand reach the console through a port-forward, at 127.0.0.1
  console: {dnsNames: [localhost${CONSOLE_HOST:+, $CONSOLE_HOST}], ipAddresses: [127.0.0.1]}
  # spec 030: the address the console's Connect page shows - the stand's port-forward (a loopback host, which
  # hugrInit.door.allowLoopback lets through)
  front: {dnsNames: [localhost${FRONT_HOST:+, $FRONT_HOST}], ipAddresses: [127.0.0.1], address: {host: ${FRONT_HOST:-localhost}}}
  admissionPolicies: {enabled: true}
  platform:
    spec:
      node: {image: "$(img hugr-node)", imagePullPolicy: $PULL$NODE_CATALOG, extension: {source: hugr, version: "$NODE_EXT_VERSION"}}$audience
      heartbeat: {intervalSeconds: 5}
      # spec 021: the catalog's scanner filled into the store before any node starts, from duckdb's core; the store
      # filled for the cluster's architecture alone (the run publishes that one's hugr_node)
      catalog: {secret: hugr_policy_catalog, extensions: [{name: postgres_scanner, source: core}]}
      extensions:
        platforms: [linux_$ARCH]
        sources:
$(node_sources "          ")
      front: {replicas: 2}
      # the orchestrator's audit (spec 022): platform A's records and counters go to the collector (spec 018), whose
      # certificate the run's CA in the platform's bundle verifies
      telemetry: {endpoint: "$OTEL_ENDPOINT", protocol: http/protobuf}
      # the console (spec 003): the realm's public client hugr-console - a browser signs the person operator in through
      # the console stand (run.sh <provider> console); the checks call the API with a principal's token
      console:
        clientID: "$CONSOLE_CLIENT_ID"
        audiences: {nodes: "$(console_audience "$HUGR_AUDIENCE")", tresor: "$(console_audience "$TRESOR_AUDIENCE")"}
      # the first policy (spec 005, hugr-node spec 015): the first node writes it into the catalog hugr-init made - the
      # issuer, the console's client, platform_admin for the realm's platform_admin, the groups a and b. The demo's own
      # data (the source, the analysts, the catalog demo) is the seed's, after
      firstPolicy:
        issuer: {name: idp, rolesClaim: "$HUGR_ROLES_CLAIM", audiences: ["$HUGR_AUDIENCE"]}
        # spec 031: a service next to the platform, known by its ServiceAccount (check_service)
        services:
          - {name: demo_agent, namespace: agents, serviceAccount: demo-agent, actFor: [analyst_a, analyst_b], group: a}
        administrators: platform_admin$([ -z "$TRESOR_EXCHANGE_CLIENT" ] || printf '\n        %s\n        %s' \
	"# the doors' token tresor mints for a person (spec 009): its azp is tresor's exchange client" \
	"clients: [{name: tresor, clientID: \"$TRESOR_EXCHANGE_CLIENT\"}]")
      sizes:
        small:
          resources: {requests: {cpu: "$NODE_CPU", memory: 1Gi}, limits: {memory: 2Gi}}${NODE_THREADS:+
          threads: $NODE_THREADS}
          temp: {medium: local, size: 2Gi}
      plan: {maxNodes: 4, sizes: [small]}
  # hugr-init (spec 005): the catalog's secret in tresor for the groups' identities and the seeder (which writes the
  # demo's data into the catalog)
  hugrInit:
    tresor:
      grants: ["$NODES_PRINCIPAL", "role:demo_seeder"]
    # the doors' secret (spec 009): the console as the checks reach it (its Service's name) and as the stand serves it
    # to a person's browser (a loopback door: the stand's alone); the platform's administrators use it. Its audience is
    # the nodes' as tokens carry it (Entra: the API's client id, never its api:// URI)
    door:
      audience: "$HUGR_AUDIENCE"
      scopes: ["quack:hugr-platform-console.hugr.svc:443", "quack:127.0.0.1:$STAND_CONSOLE_PORT"${CONSOLE_HOST:+, "quack:$CONSOLE_HOST:443", "quack:$FRONT_HOST:9494"}]
      grants: [role:platform_admin${DOORS_ROLE:+, "role:$DOORS_ROLE"}]
      allowLoopback: true
  # the run's CA lives 30 days: the doors' certificates are a day's
  groupCertificateDuration: 24h
  groups:
YAML
	for g in "${GROUPS_[@]}"; do
		replicas=1
		[ "$g" = a ] && replicas=2
		echo "    - {name: $g, spec: {replicas: $replicas, size: small, identity: {clientID: \"$(group_client_id "$g")\"}, drainSeconds: 10}}"
	done
}

# teardown: a run installs the platform afresh - the groups and the release go (while the operator still serves them),
# then tresor's and kista's releases, the platform's and the services' namespaces with all they hold, and the three
# databases and logins; the cluster, the IdP, the vault, the PostgreSQL server and the images stay. An older run's
# layout (the umbrella's own services and its OpenBao, a kustomize install) goes too.
teardown() {
	# platform B (spec 014): its groups and its release, before A's - they share the CRDs
	if k get crd hugrnodegroups.platform.hugr.io >/dev/null 2>&1; then
		k -n hugr-b delete hng --all --wait --timeout=300s >/dev/null 2>&1 || true
		k -n hugr-b delete hugrplatform --all --wait --timeout=120s >/dev/null 2>&1 || true
	fi
	helm_ uninstall hugr-b -n hugr-b --wait --timeout 300s >/dev/null 2>&1 || true
	if k get crd hugrnodegroups.platform.hugr.io >/dev/null 2>&1; then
		k -n hugr delete hng --all --wait --timeout=300s >/dev/null 2>&1 || true
		k -n hugr delete hugrplatform --all --wait --timeout=120s >/dev/null 2>&1 || true
	fi
	if helm_ status hugr -n hugr >/dev/null 2>&1; then
		helm_ uninstall hugr -n hugr --wait --timeout 300s >"$WORK/uninstall.log" 2>&1 || {
			cat "$WORK/uninstall.log" >&2
			fail "the last run's release did not go"
		}
	fi
	helm_ uninstall tresor -n "$TRESOR_NS" >/dev/null 2>&1 || true
	helm_ uninstall hugr-kista -n "$KISTA_NS" >/dev/null 2>&1 || true
	helm_ uninstall tresor -n tresor >/dev/null 2>&1 || true
	k kustomize "$HERE/overlay" | k delete -f - --ignore-not-found --timeout=300s >/dev/null 2>&1 || true
	k delete -k "$ROOT/config/policy" --ignore-not-found >/dev/null 2>&1 || true
	k delete clusterrolebinding hugr-demo-tresor-issuer-discovery --ignore-not-found >/dev/null 2>&1 || true
	k delete namespace hugr hugr-b agents "$TRESOR_NS" "$KISTA_NS" hugr-openbao tresor kista --ignore-not-found --wait --timeout=300s \
		>/dev/null ||
		fail "the last run's namespaces are still being deleted"
	# a provider whose volumes outlive their claims (minikube) clears them: the next install starts empty
	! declare -F provider_volumes_gone >/dev/null || provider_volumes_gone hugr hugr-b "$TRESOR_NS" "$KISTA_NS" hugr-openbao tresor kista
	drop_databases
}

# chart_release: the umbrella's helm upgrade --install with the run's values - the install, and check 11's upgrade
chart_release() {
	# the database and Keycloak are the run's CA's (so are tresor and kista: the internal CA, in the platform's bundle);
	# Entra is the system roots'
	local cas=(--set-file "global.database.caCert=$WORK/ca.crt")
	[ "$IDP_NAME" != Keycloak ] || cas+=(--set-file "global.idp.caCert=$WORK/ca.crt")
	# this checkout's platform chart, packaged beside the pinned tresor-server and kista (not run here: install is off)
	helm_ dependency build "$ROOT/charts/hugr" >"$WORK/chart-deps.log" 2>&1 || {
		cat "$WORK/chart-deps.log" >&2
		fail "the umbrella's dependencies"
	}
	if ! helm_ upgrade --install hugr "$ROOT/charts/hugr" -n hugr -f "$WORK/chart-values.yaml" "${cas[@]}" \
		--wait --timeout 900s >"$WORK/chart-helm.log" 2>&1; then
		cat "$WORK/chart-helm.log" >&2
		k -n hugr get pods -o wide >&2 || true
		k -n hugr logs -l app.kubernetes.io/component=init --tail 40 --prefix 2>&1 | redact >&2 || true
		fail "the umbrella chart did not install"
	fi
}

install_chart() {
	install_cert_manager
	step "the umbrella chart hugr, given tresor, ${KISTA_PREFIX:+kista, }the database: the operator, hugr-init, the groups"
	teardown
	install_services
	namespace hugr
	# the run's CA is the platform's internal CA: what the platform's Issuer signs - the operator's certificate, the
	# console's and the front's, every door's - chains to the CA the checks trust
	k -n hugr delete secret hugr-internal-ca --ignore-not-found >/dev/null
	k -n hugr create secret tls hugr-internal-ca --cert "$WORK/ca.crt" --key "$WORK/ca.key" >/dev/null ||
		fail "the internal CA's Secret"
	# the database administrator's credential, once: hugr-init deletes it after use (spec 005)
	k -n hugr delete secret hugr-init-db-admin --ignore-not-found >/dev/null
	k -n hugr create secret generic hugr-init-db-admin --from-literal=username=postgres \
		--from-file=password="$(secret_file pg openssl rand -hex 24)" >/dev/null || fail "hugr-init's administrator Secret"
	CLUSTER_ISSUER="$(k get --raw /.well-known/openid-configuration |
		python3 -c 'import json, sys; print(json.load(sys.stdin)["issuer"])')" || fail "the cluster's ServiceAccount issuer"
	install_store_volume hugr-extension-store "$STORE_PATH"
	chart_values >"$WORK/chart-values.yaml"
	# the nodes' logs are kept from here on, each from its pod's start
	rm -rf "$WORK/logs"
	chart_release
	rollout hugr hugr-platform
	# a group the webhook judges answers through the operator's Service: a dry run of one
	webhook_answers() {
		k -n hugr apply --dry-run=server -f - >/dev/null 2>"$WORK/webhook.err" <<'YAML'
apiVersion: platform.hugr.io/v1alpha1
kind: HugrNodeGroup
metadata: {name: probe, namespace: hugr}
spec: {platform: hugr, replicas: 0, size: small, identity: {}, tls: {csi: {issuerRef: {name: hugr-internal}}}}
YAML
		! grep -q 'failed calling webhook' "$WORK/webhook.err"
	}
	eventually 60 "the webhook answers" webhook_answers
	ok "the release hugr: the operator serves (the node API, the webhook, the console), given tresor at https://$TRESOR_HOST${KISTA_PREFIX:+ and kista at $KISTA_PREFIX}, hugr_node from $HUGR_REPO_URL; hugr-init made the catalog's database and its secret"
}

install_platform() {
	step "the platform: HugrPlatform, the groups a (2 nodes) and b (1)"
	local g
	follow_logs
	for g in "${GROUPS_[@]}"; do
		eventually 60 "the operator makes group $g's Deployment" k -n hugr get "deploy/hugr-node-$g"
		if ! k -n hugr rollout status "deploy/hugr-node-$g" --timeout 300s >/dev/null 2>&1; then
			k -n hugr get pods -o wide >&2 || true
			k -n hugr logs -l "platform.hugr.io/group=$g" --tail 60 --prefix 2>&1 | redact >&2 || true
			fail "group $g's nodes are not ready"
		fi
	done
	eventually 60 "the operator makes the front's Deployment" k -n hugr get deploy/hugr-front
	if ! k -n hugr rollout status deploy/hugr-front --timeout 180s >/dev/null 2>&1; then
		k -n hugr logs -l app.kubernetes.io/name=hugr-front --tail 40 --prefix 2>&1 | redact >&2 || true
		fail "the front is not ready"
	fi
	follow_logs
	ok "both groups' nodes serve, and the front"
}

# restart_group <g>: the group's restartedAt, as an operator sets it, and the roll it makes - waited for once the
# operator has put it into the Deployment's pod template (a rollout status before that sees the last roll, finished)
restart_group() {
	local at
	at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	k -n hugr patch hng "$1" --type merge -p "{\"spec\":{\"restartedAt\":\"$at\"}}" >/dev/null || fail "restarting group $1"
	eventually 120 "the operator puts group $1's restart into its Deployment" template_restarted "$1" "$at"
	k -n hugr rollout status "deploy/hugr-node-$1" --timeout 300s >/dev/null || fail "group $1 did not roll"
	follow_logs
}

# follow_logs: every running node pod's log, kept in $WORK/logs/<pod>.log from the pod's start while the run lasts -
# the pods that go away included: the drain checks and the secrets scan read them
follow_logs() {
	mkdir -p "$WORK/logs"
	local pod pid
	for pod in $(k -n hugr get pods -l 'platform.hugr.io/group' --field-selector=status.phase=Running \
		-o jsonpath='{.items[*].metadata.name}') $(k -n hugr get pods -l app.kubernetes.io/name=hugr-front \
		--field-selector=status.phase=Running -o jsonpath='{.items[*].metadata.name}'); do
		pid="$(cat "$WORK/logs/$pod.pid" 2>/dev/null || true)"
		[ -n "$pid" ] && ps -p "$pid" -o command= 2>/dev/null | grep -q 'kubectl.*logs' && continue
		# kubectl itself, never the function k (forward says why)
		command kubectl --context "$DEMO_CONTEXT" -n hugr logs -f "$pod" </dev/null >"$WORK/logs/$pod.log" 2>&1 &
		echo "$!" >"$WORK/logs/$pod.pid"
		echo "$!" >>"$WORK/forwards.pid"
	done
}
template_restarted() {
	[ "$(k -n hugr get deploy "hugr-node-$1" -o jsonpath='{.spec.template.metadata.annotations.platform\.hugr\.io/restartedAt}')" = "$2" ]
}

# down_cluster_scoped: what the namespaces' deletion leaves in a kept cluster - the chart's cluster-scoped objects (its
# release went with the namespace's Secrets), its CRDs (crds/ is never deleted by Helm), the demo's own bindings
down_cluster_scoped() {
	k delete clusterrole hugr-hugr-platform-operator --ignore-not-found >/dev/null 2>&1 || true
	k delete clusterrolebinding hugr-hugr-platform-auth-delegator --ignore-not-found >/dev/null 2>&1 || true
	k delete validatingwebhookconfiguration hugr-hugr-platform --ignore-not-found >/dev/null 2>&1 || true
	k delete validatingadmissionpolicybinding hugr-hugr-platform-group-pods hugr-hugr-platform-group-replicasets \
		hugr-hugr-platform-group-deployments --ignore-not-found >/dev/null 2>&1 || true
	k delete validatingadmissionpolicy hugr-hugr-platform-group-pods hugr-hugr-platform-group-replicasets \
		hugr-hugr-platform-group-deployments --ignore-not-found >/dev/null 2>&1 || true
	# waited for: an up right after installs the CRDs again
	k delete -f "$ROOT/charts/hugr-platform/crds" --ignore-not-found --timeout=300s >/dev/null 2>&1 || true
	# before the chart: the kustomize install's own names
	k kustomize "$HERE/overlay" | k delete -f - --ignore-not-found --timeout=300s >/dev/null 2>&1 || true
	k delete -k "$ROOT/config/policy" --ignore-not-found >/dev/null 2>&1 || true
	k delete clusterrolebinding hugr-demo-openbao-tokenreview hugr-demo-kc-issuer-discovery \
		hugr-demo-tresor-issuer-discovery --ignore-not-found >/dev/null 2>&1 || true
}
