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
The login must be able to create databases and any required extensions not inherited from their template, and to run `CHECKPOINT` (superuser, or a member of `pg_checkpoint`).
On plain PostgreSQL, creating `pg_textsearch` requires a superuser; an installed extension inherited from the template needs no extension-creation privilege.
These are scratch-server prerequisites; do not change production flags or restart a production server for the proof.
The existing libpq guard requires `DATABASE_URL` to name exactly `127.0.0.1`, `localhost` or `::1` and refuses other inputs before any directory creation or build.
Start that scratch server with `autovacuum_freeze_max_age=50010000` and `autovacuum_naptime=1s`.
The resulting production threshold is 10000, so the proof exercises the real subtraction of 50000000 without consuming 150 million transaction IDs or changing a production flag.
No threshold override is set in cases a–e and g.
Case f sets an absolute threshold above every table's age.
Allow at least two full-size Dispatch processes plus the proof's clients in `max_connections`; 1055 also supports the named Go tests.
Use disk-backed PostgreSQL storage; the two slowed-autovacuum cases each build about 4000 heap pages and their HNSW index.

The driver runs `Migrate` followed by `BuildSearchIndexes` on each empty scenario database before the harness creates controlled fixtures, locks or snapshots.
As in `storetest`, the real search indexes are built before the case starts.
Case e then holds one repeatable-read snapshot across both freeze passes.

The cases check:

- a: two HNSW heaps and one plain heap, each with live rows and dead row versions committed before the pass, including two indexes on one HNSW heap: the HNSW heaps freeze with zero index scans, and each one's catalog `relfrozenxid` equals the removable cutoff its run line names; the plain heap does not change.
  The live rows matter: only tuples that survive pruning can hold a vacuum without `FREEZE` short of the cutoff.
  The case takes a checkpoint before it creates its tables and refuses a run in which another checkpoint is performed before the pass (predicate `checkpoint`): PostgreSQL also freezes a page without `FREEZE` when the vacuum writes its first full-page image after a checkpoint, so only then does the no-`FREEZE` wrong build fail.

- b: a heap created after the first completed pass is discovered by a later pass.
  Before that heap is created, the case waits for the second pass to end and requires exactly one run for the first heap: each pass rereads the catalog, where that heap is now far below the threshold.
  A build that reuses its first inventory, ages included, vacuums it again at its next pass, so it is refused on `stale_inventory` however fast the process boots; a build that rereads only the ages of the heaps it first found passes that check and is refused on `rediscovery`.

- c: PostgreSQL cancels a slowed ordinary autovacuum when the freeze requests its lock; the worker exits without an autovacuum completion and the freeze completes.

- d: a slowed wraparound autovacuum, forced with the table's `autovacuum_freeze_max_age=100000`, remains alive after the real 30-second lock timeout; a later pass succeeds after it finishes and the table is aged again.

- e: a repeatable-read snapshot bounds the removable cutoff and actual frozen xid; another completed pass under that snapshot may omit the new-xid line.

- f: a complete startup inventory arrives, but no table gets a run line when none qualifies.

- g: one process queues its vacuum while a second process skips the normal duty lease; only one vacuum is active and one run completes.

Each case also checks a completed startup inventory, including below-threshold tables, against the population its first pass could read: every HNSW heap present before the process started, and nothing the catalog lacks at the check.
The fixed inventory regression in `cmd/dispatch` separately checks each sampled age against its catalog bounds without shortening the production hourly interval.
The process tests reuse these cases with isolated `storetest` databases, `startDispatchProcessWith`, `testwait` and an absolute age threshold of 10000.
In CI, the inventory regression and process cases a–e and g run sequentially through `//packages/envoy/cmd/dispatch:dispatch_alone_test`, an `exclusive` target that Bazel runs alone in its test leg with the Postgres its services start, on a pull request whose change reaches it as on every merge group and daily run.
`dispatch_test` itself leaves them out.
This placement keeps other tests from changing PostgreSQL's server-wide XID counter or snapshot horizon during the freeze fixtures.
Each case also waits, after the last burn before a pass it judges, until no transaction of any database on the server, a prepared one included, holds an xid as old as half the threshold (`freezetest.QuietWait`); while a running process's next pass is owed, the case holds the work lock, so that pass waits too.
A snapshot's xmin is the oldest xid running in any database, and the pass's VACUUM freezes no further than the oldest xmin of its own database's sessions, so such an xid, held by another package's test binary on the same server, would leave the aged heap past the threshold for the next pass to vacuum again.
A new table starts at that same oldest xid, so the inventory regression freezes its young table, a VACUUM that counts only its own database's sessions.
`TestHNSWFreezeWaitsOutAnXidAnotherDatabaseHolds` runs case b, and the inventory regression its fixture, with a transaction of another database holding an xid.
Case f remains in the regular `dispatch_test` target.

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
