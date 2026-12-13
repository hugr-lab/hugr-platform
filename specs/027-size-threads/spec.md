# Spec 027: a size's thread count

- **Status**: implemented (accepted 2026-12-13)
- **Date**: 2026-12-13

## Summary

A group's size sets its nodes' resources. Each node runs DuckDB with as many threads as its CPU request in whole cores
(hugr-node spec 010), so the demo's and load test's nodes, at 250m, run one thread. A size now may say its nodes'
thread count apart from its cores: `sizes.<name>.threads`. The operator hands it to the node as `HUGR_POD_THREADS`
(hugr-node spec 060).

The owner, 2026-12-13: "в нагрузочный тест нужно увеличить количество потоков (это не обязательно количество ядер)";
"Да давай".

## Design

- **The API.** `SizeSpec.Threads`, optional, from 1 to 1024. Unset means as today: the CPU decides.
- **The pod.** With `threads` set, the node container's environment gains `HUGR_POD_THREADS` with that value, beside
  `HUGR_POD_CPU`. The Deployment's template changes with it, so a change of a size's threads rolls its groups as any
  change of a size does.
- **The load test** gives `users` and `etl` 4 threads at their 250m request, so its numbers no longer reflect one
  thread per node. The demo keeps the default.

## As built

- **The console** lists a plan's sizes by name only (no CPU or memory beside them), so it shows no threads either.
- **The demo** takes `HUGR_DEMO_NODE_THREADS` (empty by default: the CPU decides). Check 3, the engine, expects the
  size's threads when set. The load test sets 4.
- A node of a release before hugr-node spec 060 ignores `HUGR_POD_THREADS` and runs its CPU's threads.

## Security

None: a count. A size is the installer's (the resource's or the chart's), and nothing a principal writes.

## Testing

- **Unit** (`internal/build`): the env var with `threads` set and absent; the golden files.
- **The CRD's validation:** 0 and 1025 refused.
- **The load test's report** names the threads per group.

## Alternatives considered

- **A profile item `threads` per group:** the node caps it at the CPU (hugr-node spec 010). Raising that cap needs a
  number the platform stands behind, which is the size's.
