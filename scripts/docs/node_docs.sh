#!/usr/bin/env bash
# spec 029: the node's pages of the docs site come from hugr-node, at the release the umbrella chart pins.
#
#   scripts/docs/node_docs.sh <docs folder> [<git ref>]
#
# Reads the pinned hugr-node tag from charts/hugr/values.yaml - the working tree's, or the ref's (a release tag, when
# pages.yml snapshots a version) - fetches hugr-node's docs/ at that tag, and writes them into <docs folder>/node/:
# each page with front matter naming its place in the section and its file in hugr-node at the tag (the edit link),
# and VERSION with the tag (sidebars.ts names the section by it). Run from the repository's root.
set -euo pipefail

dest="${1:?the docs folder, e.g. website/docs}"
ref="${2:-}"
repo="${HUGR_NODE_REPO:-https://github.com/hugr-lab/hugr-node.git}"

if [ -n "$ref" ]; then
	values="$(git show "$ref:charts/hugr/values.yaml")"
else
	values="$(cat charts/hugr/values.yaml)"
fi
# the image's tag is the release: `image: ghcr.io/hugr-lab/hugr-node:vX.Y.Z`
tag="$(printf '%s\n' "$values" | sed -n 's#^[[:space:]]*image:[[:space:]]*ghcr\.io/hugr-lab/hugr-node:\(v[0-9][0-9A-Za-z.+-]*\)[[:space:]]*$#\1#p' | sort -u)"
case "$tag" in
	v[0-9]*.[0-9]*.[0-9]*) ;;
	*) echo "node_docs: the umbrella chart pins no single hugr-node release (found: ${tag:-nothing})" >&2; exit 1 ;;
esac
case "$tag" in
	*$'\n'*) echo "node_docs: the umbrella chart pins more than one hugr-node release: $tag" >&2; exit 1 ;;
esac

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
# a tag, never a branch: the site describes what a release published
git -c advice.detachedHead=false clone -q --depth 1 --branch "$tag" "$repo" "$work/hugr-node"
[ "$(git -C "$work/hugr-node" describe --tags --exact-match HEAD)" = "$tag" ] || {
	echo "node_docs: $tag is not a tag of hugr-node" >&2
	exit 1
}

out="$dest/node"
rm -rf "$out"
mkdir -p "$out"
# the section's order: the node, its groups and profile, then another platform as a source; a page hugr-node adds
# later comes after them
position=10
for f in node.md cluster.md federation.md $(cd "$work/hugr-node/docs" && ls -1 *.md | grep -vxE 'node\.md|cluster\.md|federation\.md' || true); do
	src="$work/hugr-node/docs/$f"
	[ -f "$src" ] || continue
	if head -1 "$src" | grep -q '^---$'; then
		echo "node_docs: hugr-node's docs/$f has front matter of its own - not expected" >&2
		exit 1
	fi
	{
		printf -- '---\n'
		printf 'sidebar_position: %d\n' "$position"
		printf 'custom_edit_url: https://github.com/hugr-lab/hugr-node/blob/%s/docs/%s\n' "$tag" "$f"
		printf -- '---\n\n'
		cat "$src"
	} > "$out/$f"
	position=$((position + 10))
done
printf '%s\n' "$tag" > "$out/VERSION"
echo "node_docs: hugr-node $tag's docs/ -> $out ($(ls -1 "$out"/*.md | wc -l | tr -d ' ') pages)"
