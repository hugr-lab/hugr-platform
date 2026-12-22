#!/usr/bin/env bash
# Signs a person of the load test (spec 034) in, in a browser, in an az profile of their own beside the developer's: the
# run takes their tokens from it and never sees a password.
#   test/load/person-login.sh <hugr-load-1 | hugr-load-2>            sign in (choose "use another account")
#   test/load/person-login.sh <hugr-load-1 | hugr-load-2> logout     forget them: the profile deleted
set -euo pipefail
NAME="${1:-}"
[[ "$NAME" =~ ^hugr-load-[0-9]+$ ]] || {
	sed -n '4,5p' "$0" >&2
	exit 2
}
PEOPLE="${HUGR_LOAD_PEOPLE:-$HOME/.cache/hugr-platform-load/people}"
if [ "${2:-}" = logout ]; then
	rm -rf "${PEOPLE:?}/$NAME"
	echo "$NAME: signed out here"
	exit 0
fi
TENANT="$(az account show --query tenantId -o tsv)" # the developer's own profile: the same tenant
umask 077
mkdir -p "$PEOPLE/$NAME"
export AZURE_CONFIG_DIR="$PEOPLE/$NAME"
az config set core.login_experience_v2=off --only-show-errors
az login --tenant "$TENANT" --allow-no-subscriptions --output none
WHO="$(az account show --query user.name -o tsv)"
case "$WHO" in
"$NAME"@*) echo "signed in: $WHO" ;;
*)
	az logout >/dev/null 2>&1 || true
	rm -rf "${PEOPLE:?}/$NAME"
	echo "the browser signed in $WHO, not $NAME: forgotten here; run it again and choose \"use another account\"" >&2
	exit 1
	;;
esac
