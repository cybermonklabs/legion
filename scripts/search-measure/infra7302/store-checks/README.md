# Store before-merge evidence

This directory supplies source for Verification v66's `cb-index-swap` and `cb-graph-build` checks.
It does not report a run.
The deployment runner checks out the measurement commit at `RT_ROOT` and the selected search head at `RT_SECOND_ROOT` through `--second-ref HEAD_REF`.
No production test target includes these files.

## Coverage

| Requirement | Source execution |
| --- | --- |
| `cb-index-swap` (1), (3) | `run.sh`: `TestTheWordIndexTakesItsNewDefinitionUnderItsOwnName`, including all four named subtests |
| Index controls (a), (b), (d) | Each corresponding patch alone, the same test, and the specified missing-index, not-ready or wrong-outcome assertion |
| `cb-graph-build` (1) | `TestMeaningGraphSchedulerKeepsItsBudgets` and `TestMeaningGraphNeedIsCountTimesBytesWithMargin` |
| Graph (2) | Store `TestOnlyGraphBuildsGetSizedMemoryOrWorkers`, including the existing raising event trigger and held snapshot |
| Graph (3) | Separate pgmigrate invocation: `TestALockingPinsItsTimeoutOnTheMigration`, including `concurrent_build`, and pgmigrate `TestOnlyGraphBuildsGetSizedMemoryOrWorkers` |
| Graph controls (a)–(g) | Each required wrong input or shipped-code mutation alone; exact assertion expressions in `requirements.json` |
| Index (2), positive and controls (b), (c) | `index-two-build.sh`, separate server measurement processes and complete catalog snapshots across base → head → base boots |
| Graph (4) | Intentionally not repeated; no measurement command for it is included here |

The source head's store `BUILD.bazel` declares 30 shards, not the six written in Verification's target range.
The runner queries the actual current graph, requires contiguous targets, runs every returned shard, and checks the binary's independent deal against that graph.
It also queries pgmigrate and handles shards if that package gains them.
A test must have exactly one own `=== RUN` and terminal result in its dealt shard, and the wrapper's `shard-tests.txt` must list it.
Positive runs require each selected test and required subtest to pass, with no skipped, incomplete or duplicate case.
An empty shard's existing no-completed-tests diagnostic is retained and identified separately; it is not a test pass.
No compilation, provisioning, panic, race or unexplained wrapper failure counts as a caught control.

`cb-totals/local-mutation.sh` is the shared mutation recorder.
The harness does not implement another recorder.
Every control retains the helper's `mutation.commit`, tree, commit object, binary diff, pack, `raw.exit` and `restore.exit` without moving a checkout HEAD or ref or pushing a commit.
Every Bazel invocation retains its original exit, complete raw log, BEP, target summaries, test logs and undeclared outputs.
`summary.md` quotes the own result lines and matching assertion lines; `verdict.json` records the same attribution.
The head's source identity is checked before and after the run.

## Two-build distinction

The existing `two-build/measure.sh` runs `TestMeasureTheWordIndexAcrossARollback` only for the positive case and does not evaluate its catalog readings as a check.
That test waits for `SearchIndexesReady` after the head boot.
A name-only control deliberately leaves it false, so that test cannot collect the required complete (b) reading and rollback.
The existing launcher does not apply index controls (b) or (c).
It therefore is not evidence for those controls.

`index_measure_test.go.txt` reuses the existing two-build helpers, catalog reader and real server boot fixture.
It waits for the boot builder's actual completion log instead of requiring a correct definition before collecting a control's reading.
It prints every index's name, `pg_get_indexdef`, oid and validity after each boot, together with each server's health commit and build log lines.
The positive verdict requires the scoped GIN under `search_items_search`, no other GIN on `search`, unchanged index objects across rollback and no base build.
Control (b) must leave the legacy GIN definition after the head boot.
Control (c) builds under another name, removes the old canonical index, leaves `searchBM25CountIndex` unchanged, and requires the rollback to add the legacy canonical index and change the inventory.
All three complete measurements must run successfully; an unreachable phase is not a caught control.
The mutated server is stamped with the helper's local mutation commit, while the checkout HEAD stays at the candidate.
The base is checked against the selected head/main merge base, never a guessed prior release.

## Parent checks


For this handoff, `HEAD_REF=cec62c7d00bba768f7f602e178f810bfc998d88e`.
`MEASURE_REF` is the parent's eventual committed measurement source, not the earlier measurement head.
`RUNNER_SHA256` remains an explicit input even after runner `509b7a52` is approved.
No syntax checks, evaluator tests, builds or Jobs were run while preparing this source.
Run these in the measurement checkout after all writers finish:

```sh
for file in scripts/search-measure/infra7302/store-checks/*.sh; do bash -n "$file" || exit; done
PYTHONDONTWRITEBYTECODE=1 python3 -B scripts/search-measure/infra7302/store-checks/evidence_test.py
```

Use a throwaway checkout of the selected head for patch application checks:

```sh
for patch in /absolute/measurement/checkout/scripts/search-measure/infra7302/store-checks/*.patch; do
  git -C "$THROWAWAY_HEAD" apply --check "$patch" || exit
done
```

The native runner entry commands are:

```sh
bash scripts/search-measure/infra7302/store-checks/run.sh "$HEAD_REF" "$BAZEL_MEMORY_MIB"
bash scripts/search-measure/infra7302/store-checks/index-two-build.sh "$HEAD_REF" "$BASE_REF" "$MAIN_REF"
```

`launch.sh behavior [--dry-run]` and `launch.sh index-two-build [--dry-run]` use the existing deployment runner, not an embedded Job manifest.
They require explicit `LEGION_REMOTE_TEST`, reviewed `RUNNER_SHA256`, `MEASURE_REF`, `HEAD_REF`, and measured `TEST_CPUS`, `TEST_CPU_REQUEST`, `TEST_MEMORY`, `TEST_MEMORY_REQUEST`, `WORK_DISK`, `POSTGRES_CPUS`, `POSTGRES_MEMORY`, `POSTGRES_DISK`, `DEADLINE`, and `EXPECT_SECS`.
The behavior mode also requires `BAZEL_MEMORY_MIB`.
The two-build mode requires `BASE_REF` and the exact `MAIN_REF` used to resolve it.
The launcher verifies the committed measurement files match the local files before handing them to the runner.
Do not render or launch until the parent has reviewed the current runner and approved the envelope.

## Envelope evidence and forecast proposal

These are previous-run readings, not timings of this new harness:

- `cb-totals-16b43d72e1cc.log`, run `20261225T144649Z-ea84ece54e3a-38a1`: command usage 585 s, busiest minute 9.55 cores, test-container peak 19.56 GiB, 14 GiB under `/work/tmp`, PostgreSQL data 0.04 GiB.
- `cb-create-tests-16b43d72e1cc.log`, run `20261225T144649Z-ea84ece54e3a-5b81`: command usage 1,458 s, busiest minute 9.96 cores, test-container peak 17.99 GiB, 14 GiB under `/work/tmp`, PostgreSQL data 0.04 GiB.
- `two-build/remote-two-build-a92940e03d08.log`, run `20261225T140947Z-ea84ece54e3a-7b18`: command usage 546 s, busiest minute 3.15 cores, test-container peak 10.33 GiB, PostgreSQL data 0.23 GiB; that run includes additional unrelated measurements.

For behavior, the prior named-test launch envelope was 16 CPUs, 48 GiB test memory, 128 GiB work disk, and PostgreSQL 1 CPU / 2 GiB / 2 GiB disk; Bazel planned for 36,864 MiB.
For two-build, the previous launcher used 4 CPUs (3 requested), 16 GiB memory (12 GiB requested), 64 GiB work disk, and PostgreSQL 1 CPU / 6 GiB / 8 GiB disk.
Those are candidate envelopes for the parent to evaluate against the current runner, not new measured requirements.
The behavior harness has ten isolated control invocations after its two positive invocations; two-build has three isolated measurements and one base build.
The cited runs do not supply per-control timings for this combination, so no numeric completion forecast is asserted here.
Retain the prior safety deadlines rather than raising them; the launcher requires the parent's forecast and deadline explicitly.
