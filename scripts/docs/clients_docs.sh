#!/usr/bin/env bash
# spec 032: the clients' pages of the docs site come from acl-clients, at the release website/acl-clients.version names.
#
#   scripts/docs/clients_docs.sh <docs folder> [<git ref>]
#
# Reads the pinned acl-clients tag - the working tree's, or the ref's (a release tag, when pages.yml snapshots a
# version; one from before this section has no pin, and gets no section) - fetches acl-clients' docs/ at that tag, and
# writes them into <docs folder>/clients/: each page with front matter naming its place in the section and its file in
# acl-clients at the tag (the edit link), and VERSION with the tag (sidebars.ts names the section by it). Run from the
# repository's root.
set -euo pipefail

dest="${1:?the docs folder, e.g. website/docs}"
ref="${2:-}"
repo="${ACL_CLIENTS_REPO:-https://github.com/hugr-lab/acl-clients.git}"
pin=website/acl-clients.version
out="$dest/clients"
rm -rf "$out"

if [ -n "$ref" ]; then
	if [ -z "$(git ls-tree --full-tree "$ref" -- "$pin")" ]; then
		echo "clients_docs: $ref pins no acl-clients release - no clients' section"
		exit 0
	fi
	tag="$(git show "$ref:$pin")"
else
	tag="$(cat "$pin")"
fi
if ! [[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([-.+][0-9A-Za-z.+-]+)?$ ]]; then
	echo "clients_docs: $pin holds no single release tag (found: ${tag:-nothing})" >&2
	exit 1
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
# a tag, never a branch: the site describes what a release published
git -c advice.detachedHead=false clone -q --depth 1 --branch "$tag" "$repo" "$work/acl-clients"
[ "$(git -C "$work/acl-clients" describe --tags --exact-match --match "$tag" HEAD)" = "$tag" ] || {
	echo "clients_docs: $tag is not a tag of acl-clients" >&2
	exit 1
}
[ -f "$work/acl-clients/docs/clients.md" ] || {
	echo "clients_docs: acl-clients $tag has no docs/clients.md" >&2
	exit 1
}

mkdir -p "$out"
# the section's order; a page acl-clients adds later comes after them
order="clients.md sign-in.md dbeaver.md jdbc.md adbc.md pools.md"
position=10
for f in $order $(cd "$work/acl-clients/docs" && ls -1 *.md | grep -vxF "$(tr ' ' '\n' <<<"$order")" || true); do
	src="$work/acl-clients/docs/$f"
	[ -f "$src" ] || continue
	if head -1 "$src" | grep -q '^---$'; then
		echo "clients_docs: acl-clients' docs/$f has front matter of its own - not expected" >&2
		exit 1
	fi
	{
		printf -- '---\n'
		printf 'sidebar_position: %d\n' "$position"
		printf 'custom_edit_url: https://github.com/hugr-lab/acl-clients/blob/%s/docs/%s\n' "$tag" "$f"
		printf -- '---\n\n'
		# a file of the repository beside docs/ (an example) is no page: its link is GitHub's, at the tag
		sed "s#](\.\./#](https://github.com/hugr-lab/acl-clients/tree/$tag/#g" "$src"
	} > "$out/$f"
	position=$((position + 10))
done
printf '%s\n' "$tag" > "$out/VERSION"
echo "clients_docs: acl-clients $tag's docs/ -> $out ($(ls -1 "$out"/*.md | wc -l | tr -d ' ') pages)"
