# Spec 024: hugr_node from hugr-node's repository on GitHub Pages; kista optional

- **Status**: accepted (2026-12-13)
- **Date**: 2026-12-13

## Summary

The platform's extension store (spec 021) takes `hugr_node` from a kista channel, the chart's only source for it. So
a platform cannot start without kista, and a demo `up` fails when kista does not install.

hugr-node spec 058 publishes `hugr_node` from each release as a signed repository on GitHub Pages. This spec makes it
the chart's default source and pins the extension's version with the image. kista stays an optional source for
whoever installs one.

The owner, 2026-12-13: kista should not affect the platform, "просто если есть ставится еще одним
репозиторием расширений"; "Ну да давай в Githubpages".

## Design

### The charts

- **The source.** `spec.extensions.sources` gains `hugr`: `https://hugr-lab.github.io/hugr-node/repository`, keys by
  discovery (the default). Its own kista is listed beside it only when `install.kista` is set or a prefix is given.
- **The node's extension.** `node.extension` becomes `{source: hugr, version: <the image's tag>}`. The version is
  pinned with the image (`v0.6.0` with `ghcr.io/hugr-lab/hugr-node:v0.6.0`): the image and the extension are one
  release, and the catalog schema the chart pins is that release's.
- **Air-gapped clusters.** An installer without internet access mirrors the Pages site, or runs its own kista, and
  names that source. This is spec 021's model unchanged.

### The demo

- **With a release node,** `hugr_node` comes from the Pages URL, which proves the default.
- **With a commit's dist** (`HUGR_NODE_DIST`), the demo builds the same static layout from the dist. It signs it with
  a run key, which it drops after signing, serves it from a pod in the cluster, and names that pod's URL as the source
  `hugr`.
- **kista stays installed** by default for its console checks. Nothing loads from it, and `HUGR_DEMO_KISTA=0` skips it
  with its checks, so an `up` does not depend on it.
- **A new check:** the nodes' `hugr_node` came from the source `hugr` (`platform.extension_store`), not from kista.

## Security

Unchanged from spec 021:
- a source's keys are read by discovery from its own origin;
- a fetched extension is verified against them, then re-signed with the platform's key;
- nothing a node loads is unsigned by the platform.

The Pages source needs no credential (`auth` empty).

## Testing

- **The chart's render test:** the default sources hold `hugr` with the Pages URL; `node.extension` names it with the
  image's tag.
- **The demo,** with a dist and, after hugr-node's first tag under spec 058, with the release.

## Alternatives considered

- **Keep kista required.** The platform would depend on a service only to host one file.
- **Bake `hugr_node` into the node image.** The store and its re-signing (spec 021) are how a node gets every
  extension, its own included. An image that carried it would bypass the platform's signature.
