# index-upkeep-rebuild

`cf-rebuild` drives the server's index upkeep through its sixteen cases, (a) to (p) of Verification's `cf-rebuild` block, against actual `envoy-dispatch` processes built from the head.
Each case makes its own tables in a schema `upkeep_proof` of a fresh migrated database, starts servers that name them in `DISPATCH_INDEX_UPKEEP_TABLES`, with the test hooks, a one-second pass, builds with no workers and 64 MB, and the fixed gauge, and judges what happened from its own reads.
Those reads are `pg_index`, `pg_class`, the table's reloptions, `index_upkeep` and `index_upkeep_tables`, `pg_locks`, `pg_stat_activity`, `pg_stat_progress_create_index`, `pg_stat_user_tables`, and the server log's lines, read through the message constants of `indexupkeep/lines.go`.
A server's own claim never decides a case alone: a rebuild line's OIDs are compared with `pg_class` read before and after it, a dropped leftover with the catalog after the next pass.

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/index-upkeep-rebuild.sh \
  --output /work/rebuild --case all
```

`--case` takes one letter or `all`.
The helper ([`lib/index-upkeep.sh`](lib/index-upkeep.md)) builds the head's `envoy-dispatch` and the driver `cmd/dispatch-upkeep-test`, runs the mutation controls of the cases' judgements, then the cases, one database each.
Each case writes `verdict.json` with `pass` and, on a failure, the predicate that failed, or `prerequisite` when the run could not reach the behaviour.

## The scratch server

The builds runner's PostgreSQL sidecar is the scratch server: PostgreSQL 18 with pgvector 0.8.7 and preloaded `pg_textsearch`, its login the superuser.
Run it with these settings, each a `--postgres-setting` of the runner:

- `dynamic_shared_memory_type=posix`, with the sidecar's memory-backed 1 GiB `/dev/shm`, so case (o)'s 2 GB segment is refused at once with SQLSTATE 53100 and fills nothing.
  Case (o) reads both through the server (`show dynamic_shared_memory_type`, and `df -B1 /dev/shm` run by the server with `COPY ... TO PROGRAM`) and fails as a prerequisite, naming each value, when either differs.

- `max_worker_processes=8` at least, and the freeze proof's `autovacuum_freeze_max_age` and `autovacuum_naptime`, as [hnsw-freeze-scenarios](hnsw-freeze-scenarios.md) gives them.

Case (i) restarts the scratch server: the driver has the server run `kill -INT` of its own postmaster through `COPY ... TO PROGRAM`, and the sidecar, an init container with `restartPolicy: Always`, starts PostgreSQL again on the same data volume.
The driver waits until a new connection reads a later `pg_postmaster_start_time()`.
Case (o)'s read and case (i)'s restart need a login that may run programs; the sidecar's superuser may.

## The cases

| Case | What the harness does | Predicates |
| :--- | :--- | :--- |
| (a) | Makes three tables, one named with its option absent, one named with it off and one not named; grows the first's graph past twice its size; removes the second from the setting while a session holds `SHARE UPDATE EXCLUSIVE` on it, then releases it. | `off_rebuilt_at_once`, `rebuild_oids`, `first_sight_kept`, `option_after_rebuilds`, `option_lock_bounded`, `option_reset`, `unnamed_untouched` |
| (b) | Triples the table with rows outside the predicate, then updates rows inside it until the index is 2.5 to 6 times its baseline. | `size_by_predicate` |
| (c) | Makes three partitions of `public.meaning_vectors`, matched by `public.meaning_vectors_p_upkeep*`, two with graphs; inserts alone; updates and deletes of 10% of one; a reset of the other's counters under a failing gauge, then a passing one. | `first_sight_kept`, `inserts_start_nothing`, `partition_due`, `counters_reset_due` |
| (d) | Each guard in turn through the fixed gauge's file, another build held at its snapshot wait, the pause, the freeze threshold; an owed cleanup under each; a build in another database. | `disk_present_only`, `load_at_bar`, `load_fresh`, `busy_per_sample`, `gauge_error_refuses`, `other_builds_refuses`, `pause_refuses`, `freezing_refuses`, `freeze_runs`, `other_database_ignored`, `admitted_when_clear`, `cleanup_pause_only` |
| (e) | A table with two btree indexes large enough for a parallel vacuum; samples the cleanup's and the rebuilds' workers. | `cleanup_one_worker` |
| (f) | Kills the server during a rebuild held at its snapshot wait, during a slowed cleanup, and before terminating the orphan; another program's and an operator's `REINDEX INDEX CONCURRENTLY`. | `orphan_holds_key`, `orphan_blocks`, `found_names_oids`, `cycle_goes_on`, `cleanup_found`, `unfinished_retried`, `leftover_dropped`, `foreign_build_kept` |
| (g) | Releases while a rebuild of a partial graph is held: a migration that alters the table beside another program's writer, the drop of a retired btree index, a cleanup's give-way, a killed server's rebuild, and a second server's post-boot search-index build. | `release_first`, `foreign_lock_kept`, `leftover_dropped`, `completes_after_give_ways` |
| (h) | Lowers the near-limit bound and the freeze threshold to 20,000 transaction IDs above the oldest age, then assigns 30,000 during a held rebuild. | `freezing_cancel`, `leftover_dropped` |
| (i) | `pg_cancel_backend` and `pg_terminate_backend` of a rebuild; a restart of PostgreSQL during a rebuild and during a slowed cleanup. | `cancel_not_failure`, `terminate_not_failure`, `restart_logged`, `leftover_dropped` |
| (j) | A rebuild wait of 3 s against a transaction holding an older snapshot. | `failure_retried`, `leftover_dropped` |
| (k) | Two servers with due cycles on two tables, slowed cleanups, and a third server that freezes every table beside the held rebuild; samples `pg_stat_activity`. | `freeze_beside`, `one_at_a_time` |
| (l) | Grows the smallest of three HNSW indexes beside two btree indexes; a cleanup ended by a migration; the pause past an 8 s restart window after the next cycle's first rebuild. | `all_rebuilt_first`, `btree_untouched`, `dead_cleared`, `cleanup_rerun`, `stale_restarts` |
| (m) | One HNSW index named in `DISPATCH_TEST_INDEX_UPKEEP_RETIRED`; a server with no gauge file. | `retired_kept`, `no_gauge_once` |
| (n) | A 5 s deadline and telemetry age under a disk guard that refuses every pass, then a failing gauge; two restarts each, and a fresh gauge that never answers with two restarts. | `warned_each_pass`, `ages_survive_restart`, `hold_survives_restart` |
| (o) | A table with `parallel_workers` 2 rebuilt with two workers and a build memory of 2 GB. | `refusal_retried`, `leftover_dropped` |
| (p) | A 10 s deadline and a rebuild held 30 s by a snapshot, inside its one-hour rebuild wait. | `runs_past_deadline` |

Each "slowed" statement is real work held by a real wait: a rebuild waits for a repeatable-read transaction the harness holds, at the concurrent build's old-snapshot wait; a cleanup vacuum runs under `vacuum_cost_delay` 20 ms and `vacuum_cost_limit` 1, set as the database's defaults for the case and reset after it.
Case (g)'s migrations run through the migration runner's own watched path, `pgmigrate.Locking.Exec`, on the harness's store, which is opened with the give-way exactly as a server opens its store; a server boot cannot carry a migration the head's build does not embed.
Its drop runs through `IndexBuildLocking().ExecIndexDrop`, the store's watched drop of a retired index, and its search-index arm boots an actual second server.

## The judgements and their controls

Each predicate is a pure function of the harness's readings in `upkeeptest/judge.go`.
`TestEachCaseJudgementFailsOnItsWrongReading` feeds each one the reading a correct server leaves, which must pass, and the reading its wrong build leaves, which must fail under that predicate's name.
[`lib/index-upkeep-judge-controls.sh`](../lib/index-upkeep-judge-controls.sh) then removes each judgement in turn (it answers nil before its first statement, given to `go test` as an overlay) and requires that predicate's row to fail, so no row passes with a judgement that cannot fail.
The rebuild mode runs it before the cases, and it refuses a run whose unchanged judgements fail or whose rows outnumber its controls.
