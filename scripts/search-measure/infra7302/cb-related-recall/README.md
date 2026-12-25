# Related-item recall measurement (`cb-related-recall`)

This directory prepares the retained related-item recall measurement against search head `cec62c7d00bba768f7f602e178f810bfc998d88e`.
It is an issue-pod measurement harness, not a repository test, and it never enters a production pull request.

## Boundary and privacy

Run this measurement in the issue pod only, never in a cluster Job or in CI.
Its input is a private Dispatch export restored to mode 600 inside the issue pod.
Keep exported corpus files, database dumps, and raw pair logs out of the repository and out of public artifacts.

`store-export.sh` takes the private storage prefix from `RECALL_EXPORT_PREFIX` rather than hardcoding a bucket path.

## Files

- `api__related_recall_measure_test.go`: the retained `//go:build measure` harness adapted to `cec62c7d`, keeping the scoring logic, frozen `main` ranking statement, corpus predicates, assertions, and added `TestLoadRelatedRecallCorpus`.

- `census.sql`: records and checks `recall_load.census` on the kept template database.

- `control-recency.patch`: head mutation removing word coordination weight in `related_statements.go`.

- `control-title-first.patch`: harness mutation swapping the target's title and spec writes in `recallStagePair`.

- `recall.sh`: archives `packages/envoy` at `<head>`, places the harness, applies an optional control patch, vets or builds with `flock` (`RECALL_BUILD_LOCK`), runs `load`, `run`, or `census`, and summarizes via `summary.py`.

- `summary.py` and `summary_test.py`: strips Go `0x16` test framing and `\r`, tracks `=== RUN|CONT|NAME|PAUSE` test ownership, rejects any skipped test, records `summary.json` and `main-count.txt`, and classifies control outcomes.

- `parent-sequence.sh`: executes the parent's serialized `checks` (`summary_test.py`, `bash -n`, vet/build of all three variants) and `measure` (`load`, `census`, `head`, `recency`, `title-first`) sequences while retaining exact commands, timestamps, exit codes, and logs.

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

2. Measurement sequence on a fresh restored export (after starting PostgreSQL 18 on port 5499 and restoring the corpus to mode 600):

```bash
RECALL_PARENT_OUT=/legion/scratch/tmp/recall-run-out \
DISPATCH_TEST_DATABASE_URL='postgres://recall@127.0.0.1:5499/recall_admin?sslmode=disable' \
DISPATCH_RECALL_CORPUS='/legion/scratch/tmp/recall-private/recall.jsonl' \
DISPATCH_RECALL_TEMPLATE='recall_infra_e40c56c6' \
  bash scripts/search-measure/infra7302/cb-related-recall/parent-sequence.sh measure
```

For a fresh export, `head` runs with `DISPATCH_RECALL_MAIN_RATIO=133/138` and `DISPATCH_RECALL_MAIN_COUNT` unset, recording measured `M` in `head/main-count.txt`.
Both controls then run with `DISPATCH_RECALL_MAIN_COUNT=$M` against the same kept template.
No pass is recorded until the census matches the export, both controls are caught, and the architect of `INFRA-7165` reads `M`.

## Unresolved control compatibility at `cec62c7d`

`store.newSearchItemSources` (`packages/envoy/internal/dispatch/store/search_items.go`) recomputes issue and document `search_items.search` vectors directly from live title and primary-document markdown, not from `issues.search` or `document_search.search`.
`recallStagePair` finishes both title and spec writes before `drainSearchItemsBeforeSearch`.
The title-first mutation therefore leaves the same indexed source text in place at drain time and can leave `M` unchanged.
Emptying the query's legacy `issues.search` and `artifact_versions.search` vectors is also overwritten on drain.
No historical-vector overlay is added here.
The control decision remains with the architect; a passing title-first mutation is inconclusive.
