# hnsw-freeze-scenarios.sh

This is `cf-scenarios`: seven cases against real `envoy-dispatch` processes and seven wrong builds that must fail their assigned behavioral checks.
Run it only in a builds Job, never in an issue pod.

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" \
  bash scripts/e2e/hnsw-freeze-scenarios.sh \
  --base-commit <full-40-hex-main-commit> --output /work/freeze-scenarios
```

The scratch server must be PostgreSQL 18 with the pgvector and pg_textsearch extension files installed.
Start that server with `pg_textsearch` in `shared_preload_libraries`.
Set `pg_textsearch.compress_segments=off` in that scratch server's startup command for pg_textsearch 1.5.1.
The login must be able to create databases and any required extensions not inherited from their template.
On plain PostgreSQL, creating `pg_textsearch` requires a superuser; an installed extension inherited from the template needs no extension-creation privilege.
These are scratch-server prerequisites; do not change production flags or restart a production server for the proof.
The existing libpq guard requires `DATABASE_URL` to name exactly `127.0.0.1`, `localhost` or `::1` and refuses other inputs before any directory creation or build.
Start that scratch server with `autovacuum_freeze_max_age=50010000` and `autovacuum_naptime=1s`.
The resulting production threshold is 10000, so the proof exercises the real subtraction of 50000000 without consuming 150 million transaction IDs or changing a production flag.
No threshold override is set in cases a–e and g.
Case f sets an absolute threshold above every table's age.
Allow at least two full-size Dispatch processes plus the proof's clients in `max_connections`; 1255, CI's ceiling, also supports the named Go tests.
Use disk-backed PostgreSQL storage; the two slowed-autovacuum cases each build about 4000 heap pages and their HNSW index.

The driver runs `Migrate` followed by `BuildSearchIndexes` on each empty scenario database before the harness creates controlled fixtures, locks or snapshots.
As in `storetest`, the real search indexes are built before the case starts.
Case e then holds one repeatable-read snapshot across both freeze passes.

The cases check:

- a: two HNSW heaps and one plain heap, each with live rows and dead row versions committed before the pass, including two indexes on one HNSW heap: the HNSW heaps freeze with zero index scans, and each one's catalog `relfrozenxid` equals the removable cutoff its run line names; the plain heap does not change.
  The live rows matter: only tuples that survive pruning can hold a vacuum without `FREEZE` short of the cutoff.
  Before the pass, a transaction deletes one live row of each HNSW heap and stays open until the case ends.
  PostgreSQL also freezes a page without `FREEZE` when the vacuum writes the page's first full-page image after a checkpoint, for its prune or for a hint bit under data checksums, and the page would then be all-frozen.
  The row being deleted keeps its page from becoming all-visible, so no vacuum freezes that page on its own: only `FREEZE` freezes the row's committed `xmin`, which is older than the cutoff, and the no-`FREEZE` wrong build fails `frozen_to_cutoff` whether or not a checkpoint runs before the pass.
  Each HNSW heap's run must name a removable cutoff at or before that transaction's xid, and after every run is judged the transaction must still be open as the same transaction; either failure is a fixture failure.

- b: a heap created after the first completed pass is discovered by a later pass.
  Before that heap is created, the case waits for the second pass to end and requires exactly one run for the first heap: each pass rereads the catalog, where that heap is now far below the threshold.
  A build that reuses its first inventory, ages included, vacuums it again at its next pass, so it is refused on `stale_inventory` however fast the process boots; a build that rereads only the ages of the heaps it first found passes that check and is refused on `rediscovery`.

- c: PostgreSQL cancels a slowed ordinary autovacuum when the freeze requests its lock; the worker stops vacuuming that heap without an autovacuum completion and the freeze completes.
  The case does not ask whether the worker's process still runs: a cancelled worker goes on with the next table on its list.

- d: a slowed wraparound autovacuum, forced with the table's `autovacuum_freeze_max_age=100000`, remains alive after the freeze's lock timeout passes; a later pass succeeds after it finishes and the table is aged again.
  This driver sets no lock wait, so its servers keep production's real 30-second lock timeout, and the case judges the `lock_not_taken` wait against its own figure for that wait (`freezetest.productionLockWait`), not against the product's constant.
  A case that sets a shorter wait (`freezetest.Harness.LockWait`) is judged against that wait, and the case refuses a wait above 7 seconds, which keeps a case from waiting production's timer out again.

- e: a repeatable-read snapshot bounds the removable cutoff and actual frozen xid; another completed pass under that snapshot may omit the new-xid line.

- f: a complete startup inventory arrives, but no table gets a run line when none qualifies.

- g: one process queues its vacuum while a second process skips the normal duty lease; only one vacuum is active and one run completes.

Each case also checks a completed startup inventory, including below-threshold tables, against the population its first pass could read: every HNSW heap present before the process started, and nothing the catalog lacks at the check.
Every run line a case reads for a heap must also carry `lock_timeout`, the value the freeze's own session reported for its lock timeout when it set it for its VACUUM, and that value must be the wait the case gave its servers: production's 30 seconds (`freezetest.productionLockWait`) where the case set none, or its own wait where it did.
Any other value fails the case on `lock_timeout`.
The lines logged before the outcome a case waits for are judged as well, since a wrong wait can keep that outcome from being logged within the case's time: with a 1 second wait in a deployment's wiring, case c's freeze logged no `done` line within its target's 120 seconds.
So every case whose servers run with no `DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT` refuses a server whose wiring would give a deployment's freeze any wait but 30 seconds, through `cmd/dispatchd`'s startup, its boot settings and `hnswfreeze.LockTimeout` alike, without waiting that wait out.
The fixed inventory regression in `cmd/dispatchd` separately checks each sampled age against its catalog bounds without shortening the production hourly interval.
The process tests reuse these cases with isolated `storetest` databases, `startDispatchProcessWith`, `testwait` and an absolute age threshold of 10000.
There case d's server waits 5 seconds for its lock (`freezetest.Harness.LockWait`, which sets `DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT`); the process test refuses a wait of zero or less for it, which would leave its server production's 30 seconds to wait out.
Every other process case, case c in case d's own target among them, starts its server with no such setting and so refuses, through the run line's `lock_timeout`, a server that would give a deployment any wait but 30 seconds; `hnswfreeze.TestTheFreezesLockTimeoutIsThirtySecondsUnlessATestShortensIt` holds the same 30 seconds for the worker on its own.
In CI, the inventory regression and process cases a, b, e and g, with case a run a second time with a `CHECKPOINT` just before its server starts, run one at a time (`-test.parallel=1`) through `//packages/envoy/cmd/dispatchd:dispatch_alone_test`, on its `postgres` service; cases c and d run the same way through `//packages/envoy/cmd/dispatchd:dispatch_autovacuum_test`, on its `postgres_autovacuum` service.
Both are parts of `dispatchd_test`, each medium with a moderate timeout and a 120-second deadline.
The shards `dispatchd_test_shard_<n>` leave them out.
This placement keeps other tests from changing PostgreSQL's server-wide XID counter or snapshot horizon during the freeze fixtures.
Case f remains in those shards.

The [shared build helper](lib/hnsw-freeze.md) builds head, asks the proof command to write the [wrong-build overlays](lib/hnsw-freeze.md#wrong-build-overlays), and builds their seven server binaries.
A control counts only when its process exits 1 and its durable verdict names the expected failed predicate: `index_scans`, `frozen_to_cutoff`, `lock_timeout`, `stale_inventory`, `rediscovery`, `threshold` or `cutoff`.
Case e must also reject the deliberately wrong expectation that the frozen xid reaches a transaction ID that committed after the old snapshot was taken and before the pass.
A run without the snapshot's hold would reach it, so the comparison can fail.
Its JSON records the measured comparison as `relfrozenxid_reaches_aged_xid`, beside that transaction ID as `aged_xid`, and the wrapper requires the comparison to be `false`.
A build, migration, boot or fixture failure is not a rejected mutant.

`--output` retains build logs, source and binary identities, each server's full log, each case's SQL-derived results, the exact mutant source and overlay, and per-case `verdict.json` files.
The final `verdict.json` is written with `pass=true` only after every case and control has been checked.
A missing result or any unexpected verdict makes the script exit nonzero.
The driver drops only databases it created and only after successful cases; a failed case's database name remains in `database.json` for diagnosis until the scratch PostgreSQL ends.
Use the builds runner's `--artifacts /work/freeze-scenarios` to retain this directory.
