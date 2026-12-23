# Spec 036: the console sets a group's sources by its grants

- **Status**: implemented (2026-12-23)
- **Date**: 2026-12-23

## Summary

A group's source set may be `GRANTED` (hugr-node spec 071): its nodes hold the sources its roles are granted. The
console shows such a set and writes it.

## Problem

The console knows three sets: none, a list, every source lazy. It would show a granted set as an empty list, and
changing it there would replace it with one.

## Design

- **API**: `GET groups/{group}/sources` answers `set.granted`. `POST cluster/profile` takes `granted` with the action
  `sources`, alone or with `lazy` and `idle`; with `all` or a list it is refused. The statement is
  `CLUSTER SET SOURCES GRANTED [LAZY [IDLE '…']] IN GROUP g`.
- **Page**: a fourth choice in the set's dialog, "What its roles are granted". The check has no list to compare with
  (`listed` is NULL), so its rows say "by the grants" and offer no repair.
- **Charts**: hugr-node v0.6.13, the first release with `GRANTED`. An older node refuses the statement and the console
  shows its answer.

## Security

Nothing new: the node writes the set, with the person's token, and judges the right (`cluster`).

## Testing

`internal/console` (the statement, what is refused, the set as read) and `sources.test.tsx` (the dialog, the page).

## Alternatives considered

Making `GRANTED` the default of a new group: the owner chose to switch it on per group (hugr-node spec 071).
