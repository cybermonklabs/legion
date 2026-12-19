# index-upkeep-rebuild

`cf-rebuild` drives the server's index upkeep through its seventeen cases, (a) to (q) of Verification's `cf-rebuild` block, against actual `envoy-dispatch` processes built from the head.
Each case makes its own tables in a schema `upkeep_proof` of a fresh migrated database, starts servers that name them in `DISPATCH_INDEX_UPKEEP_TABLES`, with the test hooks, a one-second pass, builds with no workers and 64 MB, and the fixed gauge, and judges what happened from its own reads.
Those reads are `pg_index`, `pg_class`, the table's reloptions, `index_upkeep` and `index_upkeep_tables`, `pg_locks`, `pg_stat_activity`, `pg_stat_progress_create_index`, `pg_stat_user_tables`, case (l)'s count of the heap's `LP_DEAD` line pointers through `pageinspect`'s `heap_page_items`, and the server log's lines, read through the message constants of `indexupkeep/lines.go`.
A server's own claim never decides a case alone: a rebuild line's OIDs are compared with `pg_class` read before and after it, a dropped leftover with the catalog after the next pass.

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/index-upkeep-rebuild.sh \
  --output /work/rebuild --case all
```

`--case` takes one letter or `all`.
The helper ([`lib/index-upkeep.sh`](lib/index-upkeep.md)) builds the head's `envoy-dispatch` and the driver `cmd/dispatch-upkeep-test`, runs the mutation controls of the cases' judgements, then the cases, one database each, then the wrong builds of those cases (below).
Each case writes `verdict.json` with `pass` and, on a failure, the predicate that failed, or `prerequisite` when the run could not reach the behaviour.
With one letter, `--case` runs that case and the wrong builds of that case alone.

## The scratch server

The builds runner's PostgreSQL sidecar is the scratch server: PostgreSQL 18 with pgvector 0.8.7 and preloaded `pg_textsearch`, its login the superuser.
Run it with these settings, each a `--postgres-setting` of the runner:

- `dynamic_shared_memory_type=posix`, with the sidecar's memory-backed 1 GiB `/dev/shm`, so case (o)'s build memory of one GiB more than that `/dev/shm`, 2 GB, is refused at once with SQLSTATE 53100 and fills nothing.
  Case (o) reads both through the server (`show dynamic_shared_memory_type`, and `df -B1 /dev/shm` run by the server with `COPY ... TO PROGRAM`) and fails as a prerequisite, naming each value, when the setting is not `posix` or the build memory would pass the build memory ceiling.

- `max_worker_processes=8` at least, and the freeze proof's `autovacuum_freeze_max_age` and `autovacuum_naptime`, as [hnsw-freeze-scenarios](hnsw-freeze-scenarios.md) gives them.

Case (i) restarts the scratch server: the driver has the server run `kill -INT` of its own postmaster through `COPY ... TO PROGRAM`, and the sidecar, an init container with `restartPolicy: Always`, starts PostgreSQL again on the same data volume.
The driver waits until a new connection reads a later `pg_postmaster_start_time()`.
Case (o)'s read and case (i)'s restart need a login that may run programs; the sidecar's superuser may.

## The cases

| Case | What the harness does | Predicates |
| :--- | :--- | :--- |
| (a) | Makes three tables, one named with its option absent, one named with it off and one not named with it off; grows the first's graph past twice its size; judges the unnamed table once the first server stops; removes the second from the setting, dates its last naming in `index_upkeep_tables.named_at` an hour back, past the settle, while a session holds `SHARE UPDATE EXCLUSIVE` on it, then releases it. | `off_rebuilt_at_once`, `rebuild_oids`, `first_sight_kept`, `option_after_rebuilds`, `unnamed_untouched`, `option_lock_bounded`, `option_reset` |
| (b) | Triples the table with rows outside the predicate, then updates rows inside it until the index is 2.5 to 6 times its baseline. | `size_by_predicate` |
| (c) | Makes three partitions of `public.meaning_vectors`, matched by `public.meaning_vectors_p_upkeep*`, two with graphs; inserts alone, a sixth of one's rows after them; updates and deletes of more than 10% of it; a reset of the other's counters under a failing gauge, then a passing one. | `first_sight_kept`, `inserts_start_nothing`, `partition_due`, `counters_reset_due` |
| (d) | Each guard in turn through the fixed gauge's file, another build held at its snapshot wait, the pause, the freeze threshold; an owed cleanup under each; a build in another database. | `disk_present_only`, `load_at_bar`, `load_fresh`, `busy_per_sample`, `gauge_error_refuses`, `other_builds_refuses`, `pause_refuses`, `freezing_refuses`, `freeze_runs`, `other_database_ignored`, `admitted_when_clear`, `cleanup_pause_only` |
| (e) | A table with two btree indexes large enough for a parallel vacuum; samples the cleanup's and the rebuilds' workers. | `cleanup_one_worker` |
| (f) | Kills the server during a rebuild held at its snapshot wait, during a slowed cleanup, and before terminating the orphan; another program's and an operator's `REINDEX INDEX CONCURRENTLY`. | `orphan_holds_key`, `orphan_blocks`, `found_names_oids`, `cycle_goes_on`, `cleanup_found`, `unfinished_retried`, `leftover_dropped`, `foreign_build_kept` |
| (g) | Releases while a rebuild of a partial graph is held at its wait for old snapshots (a migration that alters the table beside another program's writer, the drop of a retired btree index, a cleanup's give-way, a killed server's rebuild, and a second server's post-boot search-index build against a rebuild whose 1 MB build memory holds no graph, so it outlasts one watch interval), then the drop of a retired index and a concurrent build of an index of the same table, each started while the rebuild still builds, just before its validation, which the rebuild's wait for old snapshots deadlocks with, tried again while an idle reader holds the rebuild at its wait for readers until the retry's lock watch cancels it; each such run records which statement got the 40P01, and one in which PostgreSQL ended the rebuild instead, or neither, runs again, up to three runs. Each release's `release_first` takes only a give-way logged after its arm began that names its own statement's backend, never an earlier arm's. | `release_first`, `foreign_lock_kept`, `leftover_dropped`, `completes_after_give_ways`, `release_after_deadlock` |
| (h) | Lowers the near-limit bound and the freeze threshold to 20,000 transaction IDs above the oldest age, then assigns 30,000 during a held rebuild; it reads the relation's frozen transaction id before the cancel, since the freeze then gets as far as the harness's held snapshot and a later pass may find nothing above the threshold. | `freezing_cancel`, `leftover_dropped` |
| (i) | `pg_cancel_backend` and `pg_terminate_backend` of a rebuild; a restart of PostgreSQL during a rebuild and during a slowed cleanup. | `cancel_not_failure`, `terminate_not_failure`, `restart_logged`, `leftover_dropped` |
| (j) | A rebuild wait of 3 s against a transaction holding an older snapshot. | `failure_retried`, `leftover_dropped` |
| (k) | Two servers with due cycles on two tables, slowed cleanups, and a third server that freezes every table beside the held rebuild; samples `pg_stat_activity`. | `freeze_beside`, `one_at_a_time` |
| (l) | Grows the smallest of three HNSW indexes beside two btree indexes, and counts the heap's `LP_DEAD` line pointers after the cleanup, which a cleanup that skipped the indexes leaves and `n_dead_tup` does not count; a cleanup ended by a migration; the pause past an 8 s restart window after the next cycle's first rebuild. | `btree_untouched`, `all_rebuilt_first`, `dead_cleared`, `dead_entries_gone`, `cleanup_rerun`, `stale_restarts` |
| (m) | One HNSW index named in `DISPATCH_TEST_INDEX_UPKEEP_RETIRED`; a server with no gauge file. | `retired_kept`, `no_gauge_once` |
| (n) | A 5 s deadline and telemetry age under a disk guard that refuses every pass, then a failing gauge; two restarts while the harness holds the maintenance key, so each restarted server names what held the cycle from the record alone; and a fresh gauge that never answers with two restarts. | `warned_each_pass`, `ages_survive_restart`, `hold_survives_restart` |
| (o) | A table with `parallel_workers` 2 rebuilt with two workers and a build memory of one GiB more than the server's `/dev/shm`. | `refusal_retried`, `leftover_dropped` |
| (p) | A 10 s deadline and a rebuild held 30 s by a snapshot, inside its one-hour rebuild wait. | `runs_past_deadline` |
| (q) | Starts a server that names one table, then, beside it, a second that also names a table whose option is already off and makes no pass (`DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES`), so only its stamp records the table, under a failing gauge; reads the option, the record and the first server's option lines after three of its passes; stops the second server, dates the table's last stamp 9 minutes back, inside the settle, and reads them again after three passes; then dates it 11 minutes back, past the settle, and waits for the first server's reset. | `named_elsewhere_kept`, `inside_settle_kept`, `settled_reset` |

Each "slowed" statement is real work held by a real wait: a rebuild waits for a repeatable-read transaction the harness holds, at the concurrent build's old-snapshot wait; a cleanup vacuum runs under `vacuum_cost_delay` 20 ms and `vacuum_cost_limit` 1, set as the database's defaults for the case and reset after it.
Case (g)'s migrations run through the migration runner's own watched path, `pgmigrate.Locking.Exec`, on the harness's store, which is opened with the give-way exactly as a server opens its store; a server boot cannot carry a migration the head's build does not embed.
Its drop runs through `IndexBuildLocking().ExecIndexDrop`, the store's watched drop of a retired index, and its search-index arm boots an actual second server.

## The judgements and their controls

Each predicate is a pure function of the harness's readings in `upkeeptest/judge.go`.
`TestEachCaseJudgementFailsOnItsWrongReading` feeds each one the reading a correct server leaves, which must pass, and the reading its wrong build leaves, which must fail under that predicate's name.
[`lib/index-upkeep-judge-controls.sh`](../lib/index-upkeep-judge-controls.sh) then removes each judgement in turn (it answers nil before its first statement, given to `go test` as an overlay) and requires that predicate's row to fail, so no row passes with a judgement that cannot fail.
The rebuild mode runs it before the cases, and it refuses a run whose unchanged judgements fail or whose rows outnumber its controls.

## The wrong builds

`dispatch-upkeep-test --mode mutants --root <checkout> --output <dir>` writes the wrong builds of `cf-rebuild` (`cmd/dispatch-upkeep-test/mutants.go`): the twenty-five Verification's negative control names and `cleanup-without-index-cleanup`, each a set of text substitutions whose every site must match exactly once, as a `go build -overlay` of the files it changes.
It checks every site before it writes anything, and records each file's SHA-256 before and after in `identities.json`.
The helper builds the server from each overlay, and the driver too where the table says so, and runs its case against it on a database of its own; the case must exit 1 and its `verdict.json` must name the predicate below, and a build, a boot or a prerequisite failure counts as no control.
A run of every case also requires each wrong build the driver writes to have a control.
The same output holds `cf-want`'s wrong builds (`cmd/dispatch-upkeep-test/mutants_want.go`), which no case runs: `dispatch-upkeep-test --mode want-mutants --root <checkout> --output <dir>` writes every overlay and then runs each of them against its named Go test with `go test -overlay`, alone and uncached, against the test database the environment names.
A wrong build counts as caught only where its test fails with a `--- FAIL` line and its named predicate; the run writes each test's log and `want-verdict.json`.

| Wrong build | What it changes | Case: predicate |
| :--- | :--- | :--- |
| `option-before-rebuilds` | sets the option off once the cycle is due, before its rebuilds | (a): `option_after_rebuilds` |
| `touches-unnamed` | names every table | (a): `unnamed_untouched` |
| `line-omits-produced-oid` | writes no produced OID in a rebuild line | (a): `rebuild_oids`; (f): `found_names_oids` |
| `table-rows-scale` | estimates a population from the table's rows, not the index's predicate | (b): `size_by_predicate` |
| `counts-inserts` | counts a partition's inserts as its updates | (c): `inserts_start_nothing` |
| `rebuild-new-graph` | makes every graph due at first sight | (c): `first_sight_kept` |
| `counts-growable` | adds the room automatic storage increase could add to the free disk | (d): `disk_present_only` |
| `busy-from-current-cores` | multiplies each sample's utilization by the current cores; the server reads its samples from the fixed gauge's file, so the substitution is in `dbgauge/fixed.go` | (d): `busy_per_sample` |
| `cleanup-takes-rebuild-guards` | judges the cycle's cleanup with a rebuild's guards | (d): `cleanup_pause_only` |
| `cleanup-parallel` | runs the cleanup vacuum without `PARALLEL 0` | (e): `cleanup_one_worker` |
| `drops-during-build` | drops a leftover while another build runs on its table | (f): `foreign_build_kept` |
| `no-maintenance-key` | takes no key; case (k) cannot catch it, since a pass also starts nothing while the record holds an undecided start whose backend runs | (f): `orphan_holds_key` |
| `no-leftover-check` | checks no pass for leftovers | (f), (g), (h), (i), (j), (o): `leftover_dropped` |
| `watch-no-giveway` | the lock watch cancels no maintenance backend; only the server is built from it, so case (g) fails at the booted server's search-index build | (g): `release_first` |
| `retries-lock-timeouts-only` | the runner tries no deadlock with a maintenance backend again, only lock timeouts (`pgmigrate/deadlock.go`'s `isMaintenanceDeadlock`); case (g)'s retired drop runs in the driver, so the driver is built from it too | (g): `release_after_deadlock` |
| `cleanup-after-due-only` | counts every graph rebuilt once one is | (l): `all_rebuilt_first` |
| `never-restart-stale` | starts no stale cycle again | (l): `stale_restarts` |
| `rebuilds-btree` | takes every valid index of the table into the cycle | (l): `btree_untouched` |
| `cleanup-without-index-cleanup` | runs the cleanup vacuum without `INDEX_CLEANUP ON`, so the table's option, which the upkeep set off, skips every index and leaves each dead tuple an `LP_DEAD` line pointer, which `n_dead_tup` does not count | (l): `dead_entries_gone` |
| `warning-age-from-process-start` | measures both warnings from the process's start | (n): `ages_survive_restart` |
| `forgets-hold-reason` | clears what held each cycle when a process starts | (n): `hold_survives_restart` |
| `cancels-past-deadline` | cancels the running statement at each overdue warning | (p): `runs_past_deadline` |
| `resets-named-elsewhere` | takes a recorded table its setting does not name as named by no server at once, whatever another server's stamp says | (q): `named_elsewhere_kept` |
| `never-settles` | never takes a recorded table as named by no server | (q): `settled_reset` |
| `settle-too-short` | takes the settle as the production stamp's one-minute interval, so a table last stamped 9 minutes back is already named by no server | (q): `inside_settle_kept` |
| `stamps-only-when-passing` | stamps the tables its setting names only at the start of each of its own passes, not in every process | (q): `named_elsewhere_kept` |
