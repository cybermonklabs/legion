# Related-item recall measurement (`cb-related-recall`)

This directory prepares the retained related-item recall measurement against search head `cec62c7d00bba768f7f602e178f810bfc998d88e`.
It is an issue-pod measurement harness, not a repository test, and it never enters a production pull request.

## Boundary and privacy

Run this measurement in the issue pod only, never in a cluster Job or in CI.
Its input is a private Dispatch export restored to mode 600 inside the issue pod.
Keep exported corpus files, database dumps, and raw pair logs out of the repository and out of public artifacts.

`store-export.sh` takes the private storage prefix from `RECALL_EXPORT_PREFIX` rather than hardcoding a bucket path.

## Files

- `testdata/api__related_recall_measure_test.go`: the retained `//go:build measure` harness adapted to `cec62c7d`, with production owner exclusions in both compared paths, historical text staging, unchanged scoring formulas and corpus predicates, exact restoration assertions, and `TestLoadRelatedRecallCorpus`.

- `census.sql`: records and checks `recall_load.census` on the kept template database.

- `control-recency.patch`: head mutation removing word coordination weight in `related_statements.go`.

- `control-title-first.patch`: the predeclared `omit-target-markdown` control, which removes only the target's historical-markdown write in `recallStagePair`.
  The filename is retained; the patch does not swap title and markdown writes.

- `recall.sh`: archives `packages/envoy` at `<head>`, places the harness, applies an optional control patch, vets or builds with `flock` (`RECALL_BUILD_LOCK`), runs `load`, `run`, or `census`, and summarizes via `summary.py`.

- `summary.py` and `summary_test.py`: strips Go `0x16` test framing and `\r`, tracks `=== RUN|CONT|NAME|PAUSE` test ownership, rejects any skipped test, records `summary.json` and `main-count.txt`, and classifies actual control outcomes.
  Control (2) requires one numeric COUNT failure that agrees with the measured frozen-main count and differs from its pin; a floor failure may accompany it.

- `parent-sequence.sh`: executes the parent's serialized `checks` (`summary_test.py`, `bash -n`, vet/build of `head`, `recency`, and `omit-target-markdown`), `measure` (`load`, `census`, unpinned `head`), and separately authorized `controls` sequences while retaining exact commands, timestamps, exit codes, and logs.

- `store-export.sh`: stores or restores the private corpus export by exact GCS generation and SHA-256 into mode 600.

## Owned PostgreSQL 18 server

Run one owned PostgreSQL 18 server on `127.0.0.1:5499` with its data directory on the issue volume (not on `/var/run` tmpfs and not sharing the pod's port 5433 server).
Start it with `legion-testpg ensure` using `LEGION_TEST_PG_DSN=postgres://recall@127.0.0.1:5499/recall_admin?sslmode=disable` and `LEGION_TESTPG_DIR` on `/legion/scratch/tmp/...`.
The server requires `pg_textsearch` 1.5.1 in `shared_preload_libraries`, `pg_textsearch.compress_segments=off`, `vector` 0.8.7, `en_US.UTF-8` locale, and a non-superuser role (`recall`) with `CREATEDB`, `pg_signal_backend`, `pg_monitor`, `SET` on `session_replication_role`, and `vector`/`pg_textsearch` already installed in `template1` (which `legion-testpg` configures).

## Invocation

1. Pre-run checks and three-variant builds (serialized on `/legion/scratch/tmp/pod.lock`):

```bash
RECALL_PARENT_OUT=/legion/scratch/tmp/recall-run-out \
  bash scripts/search-measure/infra7302/cb-related-recall/parent-sequence.sh checks
```

2. Read the baseline on a fresh restored export, after starting PostgreSQL 18 on port 5499 and restoring the corpus to mode 600:

```bash
RECALL_PARENT_OUT=/legion/scratch/tmp/recall-run-out \
DISPATCH_TEST_DATABASE_URL='postgres://recall@127.0.0.1:5499/recall_admin?sslmode=disable' \
DISPATCH_RECALL_CORPUS='/legion/scratch/tmp/recall-private/recall.jsonl' \
DISPATCH_RECALL_TEMPLATE='recall_infra_e40c56c6' \
  bash scripts/search-measure/infra7302/cb-related-recall/parent-sequence.sh measure
```

The baseline runs with `DISPATCH_RECALL_MAIN_RATIO=133/138` and `DISPATCH_RECALL_MAIN_COUNT` unset, recording measured `M` in `head/main-count.txt`.
`measure` stops there and never runs controls.
Post `M`, the census, the harness revision and the owner-exclusion diff before controls.
Compare `M` with the historical 138; do not require it to equal 138.
If `M` changes, use it only after the architect of `INFRA-7165` reads it.

3. After that read and the parent's authorization, repeat the same environment and output directory with:

```bash
bash scripts/search-measure/infra7302/cb-related-recall/parent-sequence.sh controls
```

Both controls use the sound baseline's `M` as `DISPATCH_RECALL_MAIN_COUNT` against that same head, template and corpus.
`recency` must preserve `M` and fail the unchanged ratio floor.
`omit-target-markdown` must change the frozen-main count and fail COUNT; a floor failure in that run is allowed.
The summary keeps the test verdict `FAIL` for a caught control and records `control_outcome=caught` separately.
A passing control, a staging-contract failure, a missing COUNT failure or another failure is inconclusive.
No check pass is recorded until the census matches the export, both controls are caught, and the required architect's read has happened.

## Text-derived vectors and owner exclusion

`store.newSearchItemSources` (`packages/envoy/internal/dispatch/store/search_items.go`) computes the issue and document vectors from live title and primary-document markdown.
The sound `recallStagePair` writes historical markdown first, historical title second, and then `recallStageOne` drains the queue.
Restoration keeps the full original issue and document state, including the loaded legacy issue vector.
The legacy query-vector empty/restore steps remain unchanged, but they do not exclude the query from `search_items`.
Neither query rows nor indexed vectors are removed or overwritten to implement owner exclusion.

`recallStageOne` retains the production picker's `relatedExclusion` and passes `relatedInput.excluded()` to `relatedKeywordSearch`.
`recallMainSearch` uses the same production owner list in `relatedSearch`.
Production's excluding statement filters owners before the per-kind and fused depth cuts.
The picker's existing N and document-frequency rules remain unchanged, with the query's worded rows still indexed.
The frozen-main scoring statement and both scoring assertions are unchanged.

Control (2) applies `control-title-first.patch` before measuring anything.
Its only mutation omits the target's historical-markdown write.
The historical title is still staged, the loaded current markdown remains, and production vector generation and restoration are unchanged.
No replacement phrase, pair, vector overlay or outcome-selected mutation is used.

Run the helper checks only on the sound binary, separately from corpus control measurements:

```bash
(
  cd "$(cat "$RECALL_PARENT_OUT/build-head/source-dir.txt")/packages/envoy/internal/dispatch/api" &&
  "$RECALL_PARENT_OUT/build-head/api.test" \
    -test.run '^(TestRecallOldSearchReadsWhatTheRouteWroteBeforeIt|TestRecallStagePairStagesAndRestoresTheTargetsText|TestRecallRankingsExcludeQueryOwnersWithoutChangingWords)$' \
    -test.v -test.count=1 -test.parallel=1 -test.timeout=10m
)
```

The staging helper keeps the exact legacy-vector and restoration assertions and also checks both indexed text rows after drain.
The owner helper reads both raw result sets, the picker's N and DF, and unchanged loaded-row digests.
Do not run the staging helper as evidence that control (2) was caught: its intentional failure cannot replace a corpus COUNT failure.
The control command runs only the anchored corpus test:

```bash
DISPATCH_RECALL_MAIN_COUNT="$M" \
RECALL_BUILD_OUT="$RECALL_PARENT_OUT/build-omit-target-markdown" \
RECALL_OUT="$RECALL_PARENT_OUT/omit-target-markdown" \
  bash scripts/search-measure/infra7302/cb-related-recall/recall.sh run \
    --control omit-target-markdown cec62c7d00bba768f7f602e178f810bfc998d88e
```

Every harness change invalidates previous build keys.
The parent must rebuild before using the load or scoring binaries.
This source preparation establishes no run result, M, census match or caught control.
