# hnsw-freeze-seed.sh

This is `cf-seed`: freeze the checkout's unmodified `cmd/dispatch-seed --scale 1` corpus, after its persisted background fills owe nothing.
It runs actual head and main servers, serially on one database, and preserves all logs and measurements.
Run it only in a builds Job, never in an issue pod.

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" \
  bash scripts/e2e/hnsw-freeze-seed.sh \
  --base-commit <full-40-hex-main-commit> --output /work/freeze-seed
```

The scratch server must be PostgreSQL 18 with the pgvector and pg_textsearch extension files installed.
Start that server with `pg_textsearch` in `shared_preload_libraries`.
Set `pg_textsearch.compress_segments=off` in that scratch server's startup command for pg_textsearch 1.5.1.
The login must be able to create databases and any required extensions not inherited from their template.
On plain PostgreSQL, creating `pg_textsearch` requires a superuser; an installed extension inherited from the template needs no extension-creation privilege.
These are scratch-server prerequisites; do not change production flags or restart a production server for the proof.
The existing libpq guard requires `DATABASE_URL` to name exactly `127.0.0.1`, `localhost` or `::1` and refuses other inputs before any directory creation or build.
Give PostgreSQL disk-backed storage rather than the runner's small memory-backed default.
The size of about 14 GB that [A large test database](../../../docs/site/src/content/docs/dispatch/server/large-test-database.md) gives for a full `--scale 1` run is an observation, not an assertion that this fixed fixture is ten times the current production database.
Size the disk for the actual corpus, its WAL and the fills; the proof reuses one seeded database rather than making scale-sized clones.
Record the disk allocation and inspect the reported actual row counts and heap/TOAST pages before comparing runs.
Keep durability enabled (`fsync`, `synchronous_commit` and `full_page_writes`) and pin `shared_buffers`, `maintenance_work_mem` and `effective_cache_size` for a comparable measurement.
The proof records these values and refuses seed measurements with durability disabled.
No corpus source overlay, different seed profile or scale adjustment is used.

`dispatch-seed --scale 1` runs with its normal migration and `BuildSearchIndexes` startup on the still-empty database before writing the corpus.
The driver leaves the seed's index bootstrap to that child.

The retained Job output streams each serial build, baseline fetch/archive, database setup and the unchanged seed child's stdout/stderr.
It then shows readiness and stop for `seed-warm`, `seed-main`, `seed-high-control` and `seed-low`, each with labelled begin/end, elapsed time and status.
The held-port discovery and actual listening log are distinguished from HTTP readiness.
Every existing completion-probe map and measurement/control record prints with its label; the driver's existing waits identify inventory or completed-run waits without another poller.
The seed child's output still goes to its nested `seed.log`, and the whole driver still goes to the outer `seed.log`.
These records locate an unfinished stage; they do not establish a seed, index, fill or VACUUM performance fault.

The first head process uses a threshold above every possible transaction-ID age and warms the database.
The completion barrier requires all of these facts:

- `SearchIndexesReady` returns true, recorded as `search_indexes`: every current search index exists on `search_items` and is valid, ready and live.

- `text_tree_rebuild.done` is true at the command's current `pmdoc.DisplayTreeVersionNow()`.

- All five reference queues are empty: `refs_forms_owed`, `refs_decisions_forms_owed`, `refs_decisions_forms_seed_owed`, `refs_store_forms_owed` and `refs_result_forms_owed`.

- `search_items_queue` is empty, and so is `search_coverage_deltas` while `search_upkeep_kept_triggers_stand()` answers true.
  Once the database has switched to search upkeep it answers false and no server folds `search_coverage_deltas`, so a row left there is no debt.

- No document owes this build a block index, as read through `refs.OwedBlockIndexDebts` at `refs.BlockIndexMarkingRule`.
  Retired documents and higher-rule marks whose store stand is current are not this build's debt.

- `block_grammar_owed` and `refs_grammar_owed` are empty, and no `comment_block_state`, `message_block_state` or `ask_block_state` row has a non-null `owed_at`.

- `doc_settlements_pending` is empty.

- `refs.DocumentsOwedWindows` and `refs.ItemsOwedWindows` find no owner owed embedding windows.
  The item reads cover comments, messages and asks with the window consumer's own predicates.

- `MeaningVectorWorkSettled` returns true, recorded as `meaning_vector_graphs`: every project has its `meaning_vectors` partition, except one that is private or whose privacy preparation stands, which has none; and the meaning vector fill is paused, or it is done and every graph of every partition is valid, ready and live.
  The seed copies its vectors into the partitions as it writes them, so the fill is done from the start, and the first server builds each partition's graphs on its own.
  A graph built while a control runs would add an HNSW heap to the set the control compares.

- `/healthz` includes a non-null numeric `decisions_step_owed` equal to zero.

- `legion_facts_quiet` is true and `legion_facts_owed` names no debt.

  - Each Warm tick reads `/healthz` once for its nullable commit and decisions counter.
    It resolves the server's identity once from the unique live `processes.Live` row matching that health commit.
    Missing or ambiguous identity, or an unavailable registry start, is an error.
    That row's immutable instance ID, commit and `StartedAt` identify the server; the database's clock need not match the process clock.
    Registry `StartedAt` is not the facts loop's private `schedule.started`, and neither registration nor private startup is assumed to happen first.
    Warm captures the first complete actual `dispatch: Legion facts pass started` row from that process's own `Process.Logs` once.
    It parses the `started` field, not the header's `time`, and adds one millisecond because the text log of an older build floors time values to milliseconds.
    It retains the raw field as `facts_pass_started_raw` and the result as `facts_loop_start_upper_bound`; it stops reading the growing log after capture.
    The pass is logged after the loop captures its private start, so the result bounds that private start from above rather than revealing it exactly.
    Until a complete first pass appears, Warm records not-quiet evidence with `facts_loop_start_missing`, no facts snapshot, and every other completion probe, then keeps polling.
    A malformed first pass errors; missing or malformed evidence never falls back to registry time, zero or observation time.

  - A project is eligible when it has a Legion setting, a recorded observation or a stored facts row, the consumer's own membership rule.
    Eligible projects require a nonempty health commit, recorded as `health_commit`.
    A database with no eligible project needs no stamp, but still needs its registry identity and first-pass bound.
    The facts observation uses the real consumer's private helpers in one repeatable-read, read-only transaction.
    Every bounded tick records a structured `legion_facts` observation with its registry identity/start, retained raw pass field and bound, observation time and projects keyed by name.
    Each project records its whole-read mark's build, time and row count, or a null mark, together with `whole` and `yielded` standing.
    Standing applies the consumer's strict `computed_at < start` rule with the loop-start upper bound only.
    This conservative comparison can add potential whole debt, never erase it; `whole` under the bound does not prove a whole computation occurred.
    A foreign mark in the uncertainty window can remain not quiet even if the actual loop yields; the proof does not bypass that result or claim a recomputation.
    The debt list and project map are recorded even when empty.

  - It requires recorded cursors, no lost delivery cursor, no project owed a whole read and no unrecorded stamped-build roll.
    A yielded standing alone is quiet: a mark another build wrote after the observed loop-start bound.
    The unmodified seed dates its `dispatch-seed` mark at the end of its span, before any server starts, so the server owes that project one whole read and the barrier waits until the consumer has computed it.
    The observer does not require a yielded mark to name the running build.
    It still requires no applicable rows or filings from another build and no workflow plan/run comparison debt.
    The events cursor must cover the maximum committed event id.
    The observations cursor must read through the observations head, not merely ahead to it.
    The delivery cursor must cover the change head, and `delivery_changes_pending` must be empty.
    The proof runs the seeder at its measured head and records the actual yielded or whole standing; it forces neither.
    Empty debt means no committed debt was observed, not that this build recomputed the project whole.

The warm process builds the meaning-vector graphs, so a partition can join the HNSW heaps after its first pass logged its inventory.
Each startup inventory check therefore takes the population that pass could read: the line must name, once and with its age, every HNSW heap present before the process started, and nothing the catalog lacks at the check.
After the warm process stops, the driver holds ordinary autovacuum off every HNSW heap again, those the seed's partitions added included, before it reads the baseline.

The main-build control and a fresh high-threshold head control then run serially.
Each rechecks every completion probe, emits no freeze run line, and leaves the frozen xid of every HNSW heap unchanged.
After the high control stops gracefully and passes its unchanged-frozen-XID check, the driver takes a new facts snapshot with that server's retained registry identity, health commit, raw first-pass field and loop-start upper bound.
It neither resolves the stopped server's identity again nor invents a new bound from registry time or the fence time.
The structured `seed-pre-low-facts` record must have empty debt before `seed-low` starts.
Any debt fails `seed_pre_low_facts` immediately, rather than waiting after the low process could already freeze.
The low-threshold head then starts and rechecks every Warm probe after restart as well.
It freezes each HNSW heap, and each completed log is checked against `pg_class`, the heap's VERBOSE report and zero index scans.
The proof disables ordinary autovacuum only on the HNSW heaps, on the migrated database before seeding and again before the baseline, so it cannot invalidate the controls; it never cancels a backend or changes an instance flag.

The [shared helper](lib/hnsw-freeze.md) builds the two actual server binaries and the unmodified seed command.
`--base-commit` must name the recorded main commit, not a feature-disabled head binary.
In a checkout with migration `20261228100954_drop_finished_fill_tables`, that commit must be `legion-envoy-v51.5.9` or later: every earlier release reads tables that the migration drops.
Only seed-mode server builds use production's `-ldflags "-X main.buildCommit=<full-source-SHA>"` mechanism.
The head binary is stamped with the checkout's `git rev-parse HEAD` value and is reused unchanged for warm, high and low.
The separate main binary is stamped with the validated `--base-commit` value.
No fallback identity, runtime switch or seed-generator change supplies either stamp.
The output includes `source-identities.txt`, `binary-sha256.txt`, the seed's full row-count report, per-process logs, completion-probe JSON, `seed-size.json` with actual embeddings rows and heap/TOAST pages, and completed run lines with their measured durations.
High-threshold and main-control JSON records preserve before/after frozen xids.
`verdict.json` is successful only if the measurement and both controls succeed.
The [shared helper's checkpoint contract](lib/hnsw-freeze.md) uses only a supplied optional `RT_STORE` to retain closed stage records, small JSON evidence, the closed seed report and produced verdicts before final artifact packing.
Live probes keep their existing one-second cadence; only their last closed-stage sample is checkpointed.
The barrier observes persisted debt and catalog index readiness at the existing one-second cadence.
Its facts transaction observes one committed snapshot, not a guarantee against writers that commit later.
It starts no consumer, issues no search request, drains no work and writes no completion marker.
Handler-only regression fixtures supply explicitly labelled canonical pass evidence produced by a real `slog.TextHandler`; live Warm fixtures and proof processes supply their own actual `Process.Logs`.
High-threshold head processes use a one-second duty period; the low-threshold head uses one hour.
The proof uses both controls and the unmodified scale-1 corpus.
The direct CLI default is four hours.
Only the shared helper's seed invocation passes `--timeout 7h`, bounding the entire driver, including database setup, seeding, drain, measurements and controls.
Use a builds Job with `--deadline 28800` and wrap the whole invocation with `timeout --kill-after=5m 450m` to leave shutdown and artifact-packing margin.
These are execution bounds, not a promise that the fixture and drain finish within them.
Retain the evidence directory with the builds runner's `--artifacts /work/freeze-seed`.
