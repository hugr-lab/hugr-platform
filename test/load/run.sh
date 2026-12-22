#!/usr/bin/env bash
# The load test (spec 020): many clients at once over real sources, the resource groups users and etl - etl scaling
# from zero - on the demo's cluster (test/demo/run.sh), whose libraries it reuses.
#
#   test/load/run.sh <minikube | aks> [up | sources | policy | big | pools | tpch | groups | load | all]
#     up        the demo's up, with the load's principals and groups' identities at its IdP (no platform B, no checks);
#               on aks its deletion is the demo's: test/demo/run.sh aks down, then leftovers
#     sources   the sources in the namespace sources, and their data (lib/sources.sh)
#     policy    the sources' secrets, the profile, the roles, groups and catalogs (lib/policy.sh)
#     big       the big catalog and its roles (lib/big.sh: LOAD_OBJECTS, LOAD_ROLES)
#     pools     the people signed in by person-login.sh and their files; whom a service's pools act for (lib/pools.sh)
#     tpch      TPC-H on Azure storage and in PostgreSQL, with its answers (lib/tpch.sh: LOAD_SF, LOAD_PG_SF)
#     disk      (aks, LOAD_SIZE=full) the nodes' spill volume is on the VM's own NVMe disk, and its speed (lib/aks.sh)
#     groups    the node groups users (auto 1..3) and etl (auto 0..2) (lib/groups.sh)
#     desk      DBeaver at the front: a browser's sign-in and a native user, then their addresses (lib/desk.sh); desk-close takes them away
#     load      the clients (lib/clients.sh) and their report, in the run's state (load/)
#     all       every step in this order (the default)
#   on aks also (lib/aks.sh: LOAD_SIZE=small | full):
#     leftovers       what the runs left in Azure, the telemetry included
#     telemetry-down  the group of the runs' telemetry deleted, once they were looked into
#
# The run's state is the demo's: ~/.cache/hugr-platform-demo/<provider> (its CA, its secrets, the logs, the report).
#   LOAD_MSSQL=0         no SQL Server (its image is amd64 only: emulated on an arm64 machine)
#   LOAD_TAXI_MONTHS     the months of 2024's taxi trips in the DuckLake (default 2)
#   HUGR_DEMO_*          as the demo reads them (HUGR_NODE_DIST, NODE_IMAGE, ...)
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
HERE="$ROOT/test/demo"
LOAD="$ROOT/test/load"
export GOWORK=off
PROVIDER="${1:-}"
COMMAND="${2:-all}"
case "$PROVIDER" in
minikube | aks) ;;
*)
	sed -n '5,12p' "$0" >&2
	exit 2
	;;
esac

. "$LOAD/lib/policy.sh"
# the realm's additions (the demo's IdP library reads them at its up): the load's principals and its groups' identities
export HUGR_DEMO_EXTRA_PRINCIPALS="$LOAD_PRINCIPALS"
export HUGR_DEMO_EXTRA_GROUPS="users etl"
# a laptop: a node asks a quarter of a CPU, and runs 4 threads (spec 027): it waits on its sources more than it computes,
# and one thread queues every client behind another
export HUGR_DEMO_NODE_CPU="${HUGR_DEMO_NODE_CPU:-250m}"
export HUGR_DEMO_NODE_THREADS="${HUGR_DEMO_NODE_THREADS:-4}"

CACHE="${HUGR_DEMO_CACHE:-$HOME/.cache/hugr-platform-demo}"
WORK="$CACHE/$PROVIDER"
mkdir -p "$WORK" && chmod 700 "$WORK"
# macOS's bash 3.2 ends with 0 on an unset variable when an EXIT trap is set: only a run that got to its end is good
FINISHED=
trap 'code=$?; stop_forwards; [ -n "$FINISHED" ] || [ "$code" != 0 ] || code=1; exit "$code"' EXIT
. "$HERE/lib/common.sh"
. "$HERE/lib/images.sh"
. "$HERE/lib/stack.sh"
. "$HERE/lib/services.sh"
. "$HERE/lib/seed.sh"
. "$HERE/lib/platform.sh"
. "$HERE/lib/telemetry.sh"
. "$HERE/lib/checks.sh"
. "$LOAD/lib/aks.sh"
. "$HERE/lib/provider-$PROVIDER.sh"
if [ "$PROVIDER" = aks ]; then . "$HERE/lib/idp-entra.sh"; else . "$HERE/lib/idp-keycloak.sh"; fi
. "$LOAD/lib/idp.sh"
. "$LOAD/lib/big.sh"
. "$LOAD/lib/sources.sh"
. "$LOAD/lib/groups.sh"
. "$LOAD/lib/pools.sh"
. "$LOAD/lib/etl-azure.sh"
. "$LOAD/lib/tpch.sh"
. "$LOAD/lib/events.sh"
. "$LOAD/lib/clients.sh"
. "$HERE/lib/stand.sh"
. "$LOAD/lib/desk.sh"
need docker kubectl helm go curl shasum openssl python3 git
provider_need

# a step after the up: the cluster's context (the node's image is the demo's, $(img hugr-node))
context() { provider_context; }

up() {
	HUGR_DEMO_ONLY=seed "$HERE/run.sh" "$PROVIDER" up
	provider_need # the run the up made
	context
	install_pools
	install_telemetry
}

case "$COMMAND" in
up) up ;;
telemetry)
	context
	install_telemetry
	;;
telemetry-down) telemetry_down ;;
leftovers) load_leftovers ;;
sources)
	context
	install_sources
	load_sources
	;;
policy)
	context
	install_policy
	;;
big)
	context
	install_big
	;;
principals)
	context
	install_idp
	;;
pools)
	context
	install_people
	install_pools_policy
	;;
etl-azure)
	context
	install_etl_azure
	;;
tpch)
	context
	install_tpch
	;;
disk)
	context
	check_spill_disk
	;;
groups)
	context
	install_groups
	;;
desk)
	context
	desk_stand
	;;
desk-close)
	context
	desk_close
	;;
load)
	context
	run_load
	;;
all)
	up
	context
	install_sources
	load_sources
	install_policy
	install_big
	install_people
	install_pools_policy
	[ "$PROVIDER" != aks ] || install_tpch
	check_spill_disk
	install_groups
	install_desk
	run_load
	;;
*)
	sed -n '5,12p' "$0" >&2
	exit 2
	;;
esac
FINISHED=1
