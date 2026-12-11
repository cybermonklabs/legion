# hnsw-freeze-seed.sh

This is `cf-seed`: freeze the checkout's unmodified `cmd/dispatch-seed --scale 1` corpus, after its persisted background fills owe nothing.
It runs actual head and main servers, serially on one database, and preserves all logs and measurements.
Run it only in a builds Job, never in an issue pod.

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" \
  bash scripts/e2e/hnsw-freeze-seed.sh \
  --base-commit <full-40-hex-main-commit> --output /work/freeze-seed
```

The scratch server must be PostgreSQL 18 with pgvector and a login that can create databases and extensions.
The existing libpq guard requires `DATABASE_URL` to name exactly `127.0.0.1`, `localhost` or `::1` and refuses other inputs before any directory creation or build.
Give PostgreSQL disk-backed storage rather than the runner's small memory-backed default.
The server README's approximately 14 GB is an older size observation, not an assertion that this fixed fixture is ten times the current production database.
Size the disk for the actual corpus, its WAL and the fills; the proof reuses one seeded database rather than making scale-sized clones.
Record the disk allocation and inspect the reported actual row counts and heap/TOAST pages before comparing runs.
Keep durability enabled (`fsync`, `synchronous_commit` and `full_page_writes`) and pin `shared_buffers`, `maintenance_work_mem` and `effective_cache_size` for a comparable measurement.
The proof records these values and refuses seed measurements with durability disabled.
No corpus source overlay, different seed profile or scale adjustment is used.

The first head process uses a threshold above every possible transaction-ID age and warms the database.
The completion barrier requires all of these facts:

- `session_titles_backfill` and `issue_sessions_fill` have no rows.

- `EmbeddingProjectKeyFillDone` and `SearchItemsFillDone` return true.

- `text_tree_rebuild.done` is true at the command's current `pmdoc.DisplayTreeVersionNow()`.

- All four reference queues are empty: `refs_forms_owed`, `refs_decisions_forms_owed`, `refs_decisions_forms_seed_owed` and `refs_store_forms_owed`.

- `search_coverage_filled` has its row, and `search_coverage_deltas` and `search_items_queue` are empty.

- `PriorityMembersFillDone`, `PriorityMembersFieldsFillDone`, `PriorityMembersOrderFillDone` and `IssueResolvedFillDone` return true.

- `/healthz` includes a non-null numeric `decisions_step_owed` equal to zero.

The main-build control and a fresh high-threshold head control then run serially.
Each rechecks every completion probe, emits no freeze run line, and leaves the frozen xid of every HNSW heap unchanged.
The low-threshold head starts only after those persisted probes have passed and the controls have stopped; it rechecks the probes after restart as well.
It freezes each HNSW heap, and each completed log is checked against `pg_class`, the heap's VERBOSE report and zero index scans.
The proof disables ordinary autovacuum only on its own HNSW fixture tables so it cannot invalidate the controls; it never cancels a backend or changes an instance flag.

The [shared helper](lib/hnsw-freeze.md) builds the two actual server binaries and the unmodified seed command.
`--base-commit` must name the recorded main commit, not a feature-disabled head binary.
The output includes `source-identities.txt`, `binary-sha256.txt`, the seed's full row-count report, per-process logs, completion-probe JSON, `seed-size.json` with actual embeddings rows and heap/TOAST pages, and completed run lines with their measured durations.
High-threshold and main-control JSON records preserve before/after frozen xids.
`verdict.json` is successful only if the measurement and both controls succeed.
Retain it with the builds runner's `--artifacts /work/freeze-seed`.
