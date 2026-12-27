# hnsw-freeze-all.sh

This is `cf-freeze-all`: three cases against real `envoy-dispatch` processes that show the freeze covers every relation the server's login may vacuum, and four wrong builds that must fail their assigned behavioral checks.
Run it only in a builds Job, never in an issue pod.

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" \
  bash scripts/e2e/hnsw-freeze-all.sh \
  --base-commit <full-40-hex-main-commit> --output /work/freeze-all
```

The scratch server is the one [`hnsw-freeze-scenarios.sh`](hnsw-freeze-scenarios.md) names, with the same settings: PostgreSQL 18 with pgvector and pg_textsearch, `autovacuum_freeze_max_age=50010000`, `autovacuum_naptime=1s` and `max_connections` of 1255, CI's ceiling.
The resulting production threshold is 10000, and each case ages its database past it, so the threshold is below the age of every relation; no case sets a threshold override.
The login must own the databases it creates or be a superuser: case c reads every relation's age without the population's privilege test, which such a login passes for every relation.

The driver runs `Migrate` followed by `BuildSearchIndexes` on each empty case database before the case creates its fixtures, as the scenario driver does.

The cases check:

- a: a table with no HNSW index, a materialized view and `pg_catalog.pg_type`, each past the threshold, are frozen by the server's first pass, and each one's catalog `relfrozenxid` equals the removable cutoff its run line names.
  Every catalog the databases share, `pg_catalog.pg_database` among them, is past the threshold too; none gets a run line and none changes its `relfrozenxid`.
  The case runs the server with an hourly interval, so its first tick, at startup, is its one pass.

- b: the fixture ages the database, then freezes a table's heap alone with `VACUUM (FREEZE, PROCESS_TOAST FALSE)`, so the table's own age is below the threshold and its TOAST table's is past it; the case refuses a fixture that does not straddle the threshold.
  The fixture repeats that freeze until the table's own age is below the threshold, since a session that began before the database was aged can hold the removable cutoff back and leave the age where it was.
  The first pass freezes the table, its run line judges it at its TOAST table's age, and the TOAST table's `relfrozenxid` moves below the threshold.
  The case does not require the pass to report a new `relfrozenxid` for the heap, since the fixture froze it just before and a new value depends on the transaction IDs the server took meanwhile.

- c: the server passes every ten seconds, and the database is aged past the threshold before each of three passes, so each pass vacuums every relation.
  After each pass the harness takes the freeze's work lock, so no later pass vacuums while it reads `pg_class`, and gives the lock back only after it has aged the database again.
  The pass's oldest-relation line must name the relation `pg_class` then holds as the oldest, at no less than the logged age, and its reading time must be no earlier than the pass's last run line; the text handler floors both times to the millisecond.
  A pass that logs run lines and ends with no oldest-relation line fails at once; a read of a pass that vacuumed nothing is refused as a prerequisite failure, not counted as a confirmation.

The [shared build helper](lib/hnsw-freeze.md) builds head, asks the proof command to write the [wrong-build overlays](lib/hnsw-freeze.md#wrong-build-overlays), and builds these four wrong server binaries:

- `hnsw-only` reads only the relations with an HNSW index; case a must refuse it on `pg_type_frozen`.

- `main-age-only` judges each relation by its own age alone; case b must refuse it on `toast_age`.

- `shared-catalogs` drops the population's exclusion of shared catalogs; case a must refuse it on `shared_catalog`.

- `oldest-before` reads the oldest relation before the pass's table loop; case c must refuse it on `oldest_after_vacuum`.

A control counts only when its process exits 1 and its durable verdict names the expected failed predicate.
A build, migration, boot or fixture failure is not a rejected wrong build.

`--output` retains build logs, source and binary identities, each server's full log, each case's SQL-derived results, the exact wrong-build sources and overlays, and per-case `verdict.json` files.
The final `verdict.json` is `{"check":"cf-freeze-all","pass":true,"cases":3,"wrong_builds_rejected":4}`, written only after every case and control has been checked.
A missing result or any unexpected verdict makes the script exit nonzero.
The driver drops only databases it created and only after successful cases; a failed case's database name remains in `database.json` for diagnosis until the scratch PostgreSQL ends.
Use the builds runner's `--artifacts /work/freeze-all` to retain this directory.

In CI, the three cases run through `//packages/envoy/cmd/dispatch:dispatch_alone_test` as `TestTheFreezeCoversEveryTableItMayVacuumButNoSharedCatalog`, `TestTheFreezeJudgesATableByItsToastAge` and `TestTheOldestRelationLineFollowsThePass`, with isolated `storetest` databases and an absolute age threshold of 10000.
