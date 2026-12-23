#!/usr/bin/env bash
# The platform in one cluster (spec 004): the umbrella chart hugr (spec 005) - the operator, tresor-server and kista -
# with two groups of hugr-node pods, the IdP logging the nodes in by their ServiceAccount tokens, the umbrella's own
# OpenBao as the key store (or the demo's as the organisation's) and PostgreSQL as the organisation's database - and the
# checks of what spec 001 and hugr-node spec 010 promise.
#
#   test/demo/run.sh minikube [up | check [<check>…] | down]   the main run, on a developer's machine (the profile
#                                                   hugr-demo); `check act_as` runs check_act_as only
#   test/demo/run.sh kind                           CI: makes the cluster, runs everything, deletes it
#   test/demo/run.sh aks [up | check | down | leftovers]   by hand: one run makes and deletes everything of Azure
#   test/demo/run.sh <provider> diagnose            the cluster's state, through the run's redaction (CI's on a failure)
#   test/demo/run.sh <kind | minikube> console      the console for a person's browser, after an up (lib/stand.sh)
#
# The IdP is Keycloak in the cluster on kind and minikube, Entra ID on AKS. The checks change the profile: they run
# once per up (a run without a command does both).
#
# Without a command a run does up and check (and, on kind and aks, down). The run's state - its CA, its secrets - is in
# ~/.cache/hugr-platform-demo/<provider> (mode 0700); nothing of a token or a secret is printed.
# The node is the hugr-node release the umbrella chart pins (charts/hugr/values.yaml): its image and its extensions.
#   HUGR_NODE_DIST    a node's assets of one's own (a release dry run's dist-linux_<arch>): the image is built from them
#   NODE_IMAGE        another hugr-node image (the extensions still come from the release or HUGR_NODE_DIST: they must
#                     be the image's duckdb's)
#   HUGR_NODE_DIR     a checkout of hugr-node instead of the release's tag (its scripts read the extensions; its
#                     Dockerfile builds HUGR_NODE_DIST's image)
#   NODE_CATALOG_SCHEMA, NODE_CATALOG_MIN_READER  what such a node's build says of the policy catalog (spec 008): the
#                     schema it reads and writes and the oldest build that reads it (duckdb-acl's migrations/vN.sql,
#                     `-- min_reader: M`). Both or neither; neither: the chart's, its release's. A rollout refuses a
#                     node whose build is not the platform's catalogSchema
#   HUGR_DEMO_ONLY    up to a step: images, db, idp, vault, chart, platform, seed, platform-b (for working on one); every run
#                     installs the chart afresh - the services' state and the catalog with it
#   OTEL_COLLECTOR_VERSION  the OpenTelemetry Collector (contrib) platform A's audit goes to (spec 018)
#   HUGR_DEMO_NODE_CPU  a node's CPU request (1; CI's 4-core runner: 250m - the node rounds it up to 1 thread)
#   HUGR_DEMO_NODE_THREADS  the size's DuckDB threads apart from its CPU (spec 027; empty: the CPU decides)
#   HUGR_DEMO_TRESOR_TAG  another tresor-server image tag than the chart's (e.g. sha-<commit> of its main)
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
HERE="$ROOT/test/demo"
export GOWORK=off
PROVIDER="${1:-}"
COMMAND="${2:-all}"
case "$PROVIDER" in
kind | minikube | aks) ;;
*)
	sed -n '6,12p' "$0" >&2
	exit 2
	;;
esac
CACHE="${HUGR_DEMO_CACHE:-$HOME/.cache/hugr-platform-demo}"
WORK="$CACHE/$PROVIDER"
mkdir -p "$WORK" && chmod 700 "$WORK"
# macOS's bash 3.2 ends with 0 on an unset variable when an EXIT trap is set: only a run that got to its end is good
FINISHED=
ended() { # <the exit code> [what else to do]
	stop_forwards
	[ -z "${2:-}" ] || "$2"
	[ -n "$FINISHED" ] || [ "$1" != 0 ] || exit 1
	exit "$1"
}
trap 'ended $?' EXIT

. "$HERE/lib/common.sh"
. "$HERE/lib/images.sh"
. "$HERE/lib/stack.sh"
. "$HERE/lib/services.sh"
. "$HERE/lib/seed.sh"
. "$HERE/lib/platform.sh"
. "$HERE/lib/checks.sh"
. "$HERE/lib/telemetry.sh"
. "$HERE/lib/extstore.sh"
. "$HERE/lib/notices.sh"
. "$HERE/lib/noderepo.sh"
. "$HERE/lib/callscripts.sh"
. "$HERE/lib/stand.sh"
. "$HERE/lib/federation.sh"
. "$HERE/lib/actas.sh"
. "$HERE/lib/service.sh"
. "$HERE/lib/userstorage.sh"
. "$HERE/lib/provider-$PROVIDER.sh"
if [ "$PROVIDER" = aks ]; then
	. "$HERE/lib/idp-entra.sh"
else
	. "$HERE/lib/idp-keycloak.sh"
fi

need docker kubectl helm go curl shasum openssl python3 git
provider_need

stage() { # <name>: false once the step HUGR_DEMO_ONLY names is done
	[ -z "${DONE_ONLY:-}" ] || return 1
	[ "${HUGR_DEMO_ONLY:-}" != "$1" ] || {
		DONE_ONLY=1
		return 1
	}
}

up() {
	provider_up
	build_images
	ca_make
	stage images || return 0
	install_db
	stage db || return 0
	install_idp
	watch_node_claims
	stage idp || return 0
	install_vault
	stage vault || return 0
	install_collector
	node_repository
	install_chart
	stage chart || return 0
	install_platform
	stage platform || return 0
	seed
	stage seed || return 0
	# platform B (spec 014): Keycloak's realm carries B's audience and nodes; on Entra (AKS) it is not set up yet
	if [ "$IDP_NAME" = Keycloak ]; then
		install_platform_b
		seed_b
	fi
	stage platform-b || return 0
}

case "$COMMAND" in
up) up ;;
check)
	provider_context
	if [ $# -gt 2 ]; then
		# some checks only (their names without check_), after an up whose checks ran once
		checker_up
		for c in "${@:3}"; do "check_$c"; done
	else
		run_checks
	fi
	;;
down) provider_down ;;
diagnose)
	provider_context
	diagnose
	;;
console)
	provider_context
	console_stand
	;;
leftovers)
	[ "$PROVIDER" = aks ] || {
		echo "leftovers is AKS's: kind and minikube keep nothing outside this machine" >&2
		exit 2
	}
	provider_leftovers
	;;
all)
	if [ "$PROVIDER" = minikube ]; then
		up
		[ -n "${DONE_ONLY:-}" ] || run_checks
	else
		trap 'ended $? provider_down' EXIT
		up
		[ -n "${DONE_ONLY:-}" ] || run_checks
	fi
	;;
*)
	echo "the command is up, check, down, diagnose, console, leftovers (aks) or nothing" >&2
	exit 2
	;;
esac
FINISHED=1
