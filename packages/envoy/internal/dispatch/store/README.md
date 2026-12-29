# Dispatch store

**Name a new migration for the UTC instant it was created.**
Use `migrations/<UTC timestamp>_<name>.up.sql`, with the timestamp in `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`).
Every numbered file keeps the number it merged with, and the numbered series closed at `0161_delivery_run_warnings.up.sql`, recorded in `migrationid`.
`TestMigrationSetTakesNumbersThenTimestamps` uses `migrationid.Check` to require each number through that file once, refuse higher numbered versions, and require a real UTC instant for every timestamp.
Two open pull requests that take the next number can collide without a Git conflict, whereas timestamps from different seconds sort separately.
Give each migration's own `.up.sql` a header that describes it, as `0129_document_edit_notices.up.sql` does, rather than adding its description here, so concurrent migration authors do not edit one shared section.

Where two open pull requests each add a migration, T1 below T2, and T2 deploys before T1 merges, a deployed database applies T2 then T1, but a fresh database usually applies T1 then T2.
Do not depend on a migration in a concurrent pull request; write a migration that needs another's effect after that migration merges.

Two runs at once on an empty database that each ran `create table if not exists schema_migrations` outside the runner's advisory lock would race on the catalog, and the loser would fail on `pg_type`'s unique index.
Widening `schema_migrations.version` from `integer` to `bigint` rewrites the table, which holds at most one row for each version.
The table's identity columns (`pgmigrate.IdentityColumns`) are nullable text with no default, so adding the ones a table lacks changes only the catalog, and an older runner, which names its columns in its insert, still records its rows.
The `ALTER TABLE` that adds them takes ACCESS EXCLUSIVE, so a session that holds a lock on the table, such as a running `pg_dump`, can exhaust the lock-retry budget; that failure is no identity refusal and calls for no database reset.
`readSchemaVersion` casts `max(version)` to `bigint` because a connection that prepared the read before the column was widened would otherwise fail it with `cached plan must not change result type`.
`/healthz` reports `schema_version` as the highest applied version (`max(version)`), not proof that every lower version has applied.

The apply-order test's `gitfs.Read` batches missing blobs in a partial clone with `git diff-tree`, which ignores `diff.orderFile`; an unreadable order file can make the porcelain `git diff` fail.
To run that test by hand over other commits, set `DISPATCH_MIGRATION_BASE` and `DISPATCH_MIGRATION_HEAD` under `go test`; the head must hold no `.census.sql` file.
A pull request that leaves a table empty after the test's seed adds an entry to `applyOrderSeedValues` in `apply_order_test.go`, for the table or column that the failure names.
`graph_transactions` is seeded by a top-level open and seal because its deferred close trigger refuses an identity written inside a savepoint.

A failure on the schemas says nothing about the rows, because that test compares rows only where the schemas agree.
A failure that names no pair clears no pair: a third migration, or a later write to a differing table, can keep the replay of a guilty pair from reproducing the whole set's difference.
The replay of a pair can show a clock difference in a column that a later migration drops or rewrites, because the test reads each column of a table that the finished databases hold as it reads it there.
Keep the sequence number of a graph fact in the comparison unless its predicate's history holds only schema values with no source event: a finding's sequence number orders it within its lens.

The digests in `testdata/older_migration_bodies.txt` are `migrationBodyChecksum` of each file that `testdata/older_migrations.txt` lists, at commit `8e961beb11c11a026ebb7451afc514909a70033c`; never refresh one to make a changed migration pass.

`envoy-dispatch` must refuse a subcommand that it does not know rather than serve: an image that predates the subcommand would otherwise boot, and with the migrate step off migrate, when a deployment asks it for that subcommand.

Where a deployment runs the migrate step (`envoy-dispatch migrate` under `DISPATCH_MIGRATE_STEP=on`) as a Job before its rollout, the Job's `activeDeadlineSeconds` bounds the whole run, its retries included, and counts the pod's start too: the wait for a node, the image pull and the start of the cloud-sql-proxy sidecar.
It ends the pod and not a statement that PostgreSQL already runs: a concurrent index build runs on and holds its lock, and the next Job waits for that lock.
The run's own work has what is left of that deadline after its pod has started and after any earlier attempt in the same Job, so plan everything that one run does, every pending migration and release pass included, against the deadline less the slowest start of the migrate pod seen on earlier applies.
A run that outlasts the deadline fails the Job, so the apply fails without rolling the app, and the earlier build serves on.
Data work that could outlast it runs outside a migration, in committed batches that a later attempt resumes: as a background job of the server, as the boot repairs do (`bootRepairJobs` in `packages/envoy/cmd/dispatch/boot_repairs.go`, each attempt under its lease through `duty.Exclusive`), or, where the release must not serve before it is done, as a release pass (`releasePasses` in `packages/envoy/cmd/dispatch/release_passes.go`), which runs in the same `envoy-dispatch migrate` run and under the same deadline.

Use `public` as the effective migration schema because some migrations qualify names with `public`; creating other objects elsewhere can leave an incompatible schema.
Set or replace the `search_path` query parameter in `DATABASE_URL` with `public`, or use `search_path=public` in a keyword/value connection string.
Keep any other startup option that sets `search_path` consistent with it.
Without a connection override, the login's, the database's or else the server's default decides the path.
The default `"$user", public` selects the effective user's own schema first when it exists and is usable.
A session `SET search_path` is not a remedy because the runner resets it.
Check a fresh connection made as the service login with the same startup options:

```sql
begin read only;
set local session_authorization to default;
set local role to default;
set local search_path to default;
select current_user as effective_user, current_setting('search_path') as search_path, current_schema() as migration_schema;
rollback;
```

`migration_schema` must be `public`.
Correcting the connection does not move or remove objects left by an earlier partial migration.
A passing `envoy-dispatch versions` check does not establish this requirement: it checks recorded identities and can pass on an existing non-public schema.
That command exits 1 for a recorded version that its image has no file of, as after a rollback, although a boot of that image leaves such a row alone and is not refused for it.

## Migration guardrails

A reviewed statement-local exception to a Squawk finding uses Squawk's `-- squawk-ignore <rule>` comment on the line of the finding or the line before it.
The exception for a removal, a rename or a change of type also names a release ([Rolling releases](#rolling-releases)).

The migration-lock test's held list (`heldRelations`) names tables that long reads hold: add one that a long read comes to hold, if a migration in `testdata/older_migrations.txt` creates it.

The migration-lock test permits ACCESS EXCLUSIVE on the `graph_edges` view because a production sample found no holder in 66.5% of samples, with unheld gaps up to 9.2 seconds.
That test passes over an ordinary migration only when the older release held an identity that it accepts and the same body, because a replaces line alone also accepts rewritten SQL, whose locks the test must check.
It digests the body itself: `pgmigrate.WithoutComments` and `pgmigrate.Statements` read a dollar-quoted string as SQL and can erase a changed literal in it.
PostgreSQL ends a `--` comment at a carriage return too, so the digest treats what follows one as SQL.
PostgreSQL checks a deferred constraint at commit, after the apply-order test's seed has released its savepoints, so a seed that such a constraint refuses loses the whole table and not one row.

`go run` exits 1 whenever the program it runs fails, so under `go run` the pre-merge check `edited-migrations` reports its exit 2, a check it could not make, as 1.

Keep a landed Dispatch migration's statements and `-- pgmigrate:` directive lines unchanged; a replaces line accepts an existing schema and cannot supply a changed statement's effects.
A concurrent index build must say `IF NOT EXISTS`, because its version is recorded after it: where that record failed, the next run of the migrations builds again and must pass over the valid index.
For a rename, or an edit of a comment outside a `$$` body, keep existing replaces lines in order and append the previous file's identity, below every `-- pgmigrate:` line, because a database may have recorded or applied any of those texts.
After a duplicate version, keep the version that merged first because a database may already record it; rename the other file under the set's naming rule.
An editor swap file in `migrations` is embedded, since `all:` takes names that begin with a dot or an underscore, and stops the binary from booting: remove it and rebuild the binary.
Keep symlinks out of `migrations`: `go build`, which makes the released image, embeds none, so that image never runs the migration, while a Bazel build follows one and embeds its target's text.
In a checkout, `go test` also refuses a symlink; the Bazel test does not, because Bazel resolves it.

The runner bounds each lock wait of a transactional migration (`pgmigrate.LockTimeout`, `pgmigrate.FirstLockTimeout` for its first lock, or the `lock_timeout` that the migration sets itself) because PostgreSQL queues the later reads and writes of transactions that hold no lock on the table behind a waiting ACCESS EXCLUSIVE request for their table.
After a lock timeout it ends the attempt and releases its advisory key before it diagnoses the holders and pauses, so the queued requests can run.
A holder that is a prepared transaction goes unnamed, because `pg_stat_activity` lists none.
The creation of `pg_textsearch` has a retry budget of its own: a boot goes on without the extension, so a creation that waits must not spend the retries that a migration needs.
Past the retry budget's cut, its lock watch cancels only a wait that holds readers up: cancelling any other wait frees no reader and can keep the migration from ever applying.
It leaves out an ACCESS EXCLUSIVE lock on a relation that the attempt itself created, because no reader can see that relation before the commit.
It cancels only a wait that began before its last reading that answered with a row, or before its own connection, because a reading that it gave up on can still run in PostgreSQL and would otherwise cancel a later statement's wait.
That comparison uses the database's wall-clock times, so a clock that steps back can cancel a wait too early.
A lock granted just before the cancel can make it stop the statement's work, or the runner's next statement, instead; a transactional migration then rolls back.
Its dial for that cancel has no bound of its own, so that a machine that connects slowly still cancels the wait.
When the statement returns, the watch lets a cancelling reading in flight finish only where that reading's row can still change the error: after a `55P03`, whose error names the wait last read, and after a `57014` that is no statement timeout and that no row has yet shown to be the watch's own cancel.
That reading is a real query, so its bound runs on the wall clock whatever clock the `Locking` holds.

A vacuum holds a lock on each index of its table, which some forms of `ALTER INDEX` wait for, so the runner's first lock, the SHARE UPDATE EXCLUSIVE that it takes before a migration's own statements, covers the table of an index that such a statement names at the top level or in a `DO` body, outside dynamic SQL.
The first lock does not cover a table that only dynamic SQL names, nor one that `TRUNCATE … CASCADE` or `DROP TABLE … CASCADE` reaches only through that table's own foreign key, although PostgreSQL locks it ACCESS EXCLUSIVE, so an autovacuum of it can still hold up the migration.
A stronger lock that the migration then takes goes ahead of a request that its first lock holds up.
The first lock skips a table on which the runner's login holds none of `UPDATE`, `DELETE` and `TRUNCATE`, since PostgreSQL can refuse the lock to a login without such a privilege.

Each `<version>_<name>.down.sql` is a script an operator runs by hand, and no runner applies it.
Read its header first, since a down file can delete data for good, and run it only once no process serves a build that uses what it removes.

**A SQL function runs wherever a trigger calls it, not only for the table in its name.**
Before you say what a migration that replaces a function costs, search the migrations for the function's callers, up to the triggers and their tables.
Then count its calls with `set track_functions = 'pl'`, as `internal/dispatch/api/issue_components_test.go` does.
`comment_list_mark_scope`, for one, runs for the writes of asks, messages and documents and for some writes of graph nodes (`graph_nodes_scope_marks_*`) too, and twice for each document inserted (the trigger `artifacts_scope_marks`).

**A rollback run by hand is one transaction.**
Run a `.down.sql` file with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1 --single-transaction -f <file>`, as the login that runs the server's migrations, also where its header names another command, but for the `text_trees` recovery below, and again where it ends on the lock timeout.
For each `psql` command of this page, give the database in libpq's variables (`PGHOST`, `PGPORT`, `PGUSER`, `PGPASSWORD`, `PGDATABASE`, `PGSSLMODE`), not as `DATABASE_URL`: every process of the host can read the password in a program's arguments, and `psql` refuses the parameter `search_path` and lets an `options` parameter replace `PGOPTIONS` without an error.
Where the URL sets the search path, add `-c search_path=public` to `PGOPTIONS`.
The server's role ends a statement at `RoleStatementTimeout`, and a drop that waits for its lock without a bound holds back every later read and write of the table.
A rollback that a migration's comment prints runs the same way, copied into a file of its own without its `-- ` marks.
For a rollback file of several commands with no `BEGIN` and `COMMIT` of its own, omitting `--single-transaction` lets `psql` commit each command on its own, so a command that fails leaves the ones before it done and the version row still recorded: a recorded version whose schema is partly gone, which no boot puts back.
With `--single-transaction`, a failure rolls the whole file back; after a success that deletes no `schema_migrations` row, the next upgrade skips the migration.
Running its `.up.sql` by hand is no general way back: for some files it undoes a later migration's change.
A single `DO` block without transaction-control statements is atomic with or without `--single-transaction`.
One exception is a file that drops an index `concurrently`, which PostgreSQL refuses inside a transaction: run it with the same command without `--single-transaction` and with `lock_timeout=0`, since its waits hold back no read or write.
Run `grep -li 'drop index concurrently' internal/dispatch/store/migrations/*.down.sql` from `packages/envoy` to find these rollback files.
Such a file keeps the version row that a finished build recorded, and then no boot builds the index again; its `.up.sql` statement, run by hand with the same command outside a transaction, does.
Drop an INVALID index of that name `concurrently` first, because `IF NOT EXISTS` skips it.
For a file that contains its own `BEGIN` and `COMMIT`, which `grep -lix 'begin;' internal/dispatch/store/migrations/*.down.sql` finds, omit `--single-transaction`: psql's documentation says that the option does not have the desired effect on such a file.
With `ON_ERROR_STOP`, psql stops at the failed statement and the file's open transaction ends with the session, so nothing of it stays.

**A cold migration of the whole set stays under 20 s.**
`//packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test` counts the shared-buffer blocks that the migration of an empty database hits or reads, and fails above `coldMigrationBound`; it times nothing, and its result is cached on its inputs.
The bound is the 20 s figure of a calibration, rounded down to a thousand.
A calibration is `coldmigration --calibrate`, race-built and run against Bazel's PostgreSQL 18 in three CI jobs, each on an `ubuntu-24.04-arm` runner of its own, by pushing a branch whose name ends in `-cold-migration-calibration` and whose one extra commit copies `cmd/coldmigration/calibration.workflow.yaml` into `.github/workflows/`; the job with the lowest 20 s figure sets the figures.
The bound stands on the calibration of `42638c27` ([run 52123040831](https://github.com/cybermonklabs/legion/actions/runs/52123040831), job 161172135763): T 5.758143099 s and B 506,396 blocks for the 124 migrations of the set as built, T_r 13.406912364 s and B_r 744,304 blocks for the whole set's 845 files without its baselines, T_t 5.738568395 s and B_t 285,296 blocks for their newest 300 files, and c 2.011443692 × 10⁻⁵ s a block, the dearer of T_r / B_r and T_t / B_t.
The n s figure is the lower of B × n / T and B + (n − T) / c: 816,713 blocks for 12 s and 1,214,437 for 20 s, so the bound is 1,214,000.
The calibration of `77796506` ([run 52350308786](https://github.com/cybermonklabs/legion/actions/runs/52350308786)) gave higher figures, at the lowest (job 161915984832) 1,107,978 blocks for 12 s and 1,627,119 for 20 s; the earlier ones stay, since they are the stricter ones and runners of this class differ by about 30 %.
A new baseline needs a new calibration, and so do changes of the runner or of the tests' PostgreSQL since the last calibration that together make the target `coldmigration_test` run more than a quarter longer for the same migrations on the same machine; up to there the bound still stands for at most 20 s, by the calibration of `77796506`.
A change that only adds migrations needs none.
The next cut (`baseline cut`, below) is due by 2027-01-10, the day the count reaches the 12 s figure: at `b2f840f1`, on 2026-12-28, it was 568,398 blocks for 132 migrations, and the set adds about 18,340 blocks a day.
That rate is 19.29 files a day, from 560 ordinary files on `main` at `2a5eadb3` on 2026-12-12 and 830 at `5e9d58cd` on 2026-12-26, times 950.99 blocks a file, B_t / 300.

**An empty database starts from the newest baseline.**
A baseline is one schema file in place of the older files that it names: `20261223055711_baseline.up.sql` for 722 files through `20261222051742`; the older `20261222175100_baseline.up.sql` names 467 of them.
A database whose `schema_migrations` records no version runs the newest baseline's statements in one transaction, and then applies, in version order, each file that the baseline does not name, also one merged later with a lower version.
Every other database never runs the baseline's statements: it applies each file it lacks, and records the baseline once it records every file the baseline names.

Before cutting a baseline, run `baseline inventory` (`cmd/baseline`) on each deployed database's `schema_migrations`, and cut no higher than the highest cut eligible on all of them.
Cut the next baseline by the due date above, well before a cold migration of the whole set passes `coldMigrationBound` (`cmd/coldmigration/cold_migration_time_test.go`), because each cold start of the store's tests pays for that work.
The next cut ends no later than `20261224025203_issues_claimed`, until `cmd/baseline` carries what its dump leaves out.
`20261224031500_role_statement_timeout` gives the server's role a `statement_timeout` in its database, which the dump does not hold, and neither the cut nor its proof reports the loss.
`20261224052013_dispatch_reader_columns` grants columns to the role `dispatch_reader`, and the cut refuses each prefix that holds it.
The runner grants that role columns of `schema_migrations` after each run, and the cut refuses those grants too, so it needs a server that has no role `dispatch_reader`.
A cut replays on copies of `template0`, and a shipped cut's exact bytes come back only on a server whose `template0` has the encoding `UTF8` and the libc collation `en_US.utf8`.
Preserve the replayed files' index-build order because PostgreSQL breaks equal-cost plan ties in index OID order.
`baseline prove` does not compare the order of an upgraded database's indexes, because an upgraded database builds a late migration of a lower version after those of higher versions; so a plan test on a fresh database does not settle which of two equal-cost indexes an upgraded one picks.
Keep the baseline's recomputing `UPDATE`s after index creation and before triggers: a HOT-updated row can give a later index `indcheckxmin`, excluding it from plans while an older transaction ID exists anywhere on the server, and the triggers must not fire on the recomputation.
If a run commits its baseline but fails or stops before finishing the subsequent vacuums, rerunning migration does not repeat them because the versions are already recorded.
With `statement_timeout` at 0, run `VACUUM (INDEX_CLEANUP ON) <table>` for each rewritten table whose vacuum did not finish, for this baseline of `embeddings_rate_limit`, `graph_nodes` and `graph_tuples`: the run stops at its first failure and names only that table; pruning alone cannot free dead items, and a plain `VACUUM` can skip index cleanup while they sit on fewer than 2% of the table's pages.
PostgreSQL sets no page all-visible while it holds a dead item, so until that vacuum the table's index-only scans also read the heap.
The newest baseline, `20261223055711`, rewrites `meaning_vectors_fill` too.

The files the baseline names stay in the set, unchanged, and the edit rule holds them and the baseline as any landed file.
`cmd/baseline` makes each cut and proves it: `baseline inventory` judges a deployed database's `schema_migrations` against the set and names the highest eligible cut, `baseline cut` builds a baseline from a replay of a commit's files through the cut, and `baseline prove` compares a database built from each baseline with one its source commit's whole set built.
`baseline_prove_test` runs in the full suite.
For the Bazel proof, repository loading fetches the pinned history and verifies each pinned commit's archive and Go dependencies.
An offline build action compiles the historical drivers.
The test runs these binaries against its own PostgreSQL server.
The pins are in `cmd/baseline/history_pins.json`: `sources` holds the source commit of each baseline and `release` the release of the newest one, each with the SHA-256 that `git -c tar.umask=0002 archive --format=tar <commit> -- packages/envoy | sha256sum` prints.
The file's `main` is a commit of `main` whose history holds every pin, and its `depth` is one more than `git rev-list --count <oldest pin>..<main>`.
Each driver states its commit, and the test refuses a missing driver and one of another commit.
The upgrade proof first migrates database C with the newest baseline's pinned pre-baseline release, then moves C forward with this build and compares it with a fresh database of this build.
The cut builds each table's indexes in the order the files built them, since the planner reads them in that order and keeps the first of two plans of equal cost, and the history proof compares that order too.

Repeat an idempotent data repair after boot on an appropriate write or background path because an older build serving during a roll can undo a boot-time repair.
Keep `api.RunIssueAskRepair` off read paths because it can write documents; its leased passes repair older builds' close and reopen writes.
During a roll, such a write can stay unrepaired for `api.IssueAskRepairInterval` and one pass or more; meanwhile the Inbox and the list of open asks across issues still list no open ask of a closed issue as an ask, though a reader's Reply thread on it stays, and the issue's own ask list shows them.

Graph-writing migrations also have a static CI test, `TestEveryGraphWritingMigrationOpensAndSealsItsTransaction`.
Its graph-specific reader uses the surviving PostgreSQL parser to inspect every embedded migration, including untaken branches, for direct literal open/append/seal calls, bounded node writes, migration-file authority and protected helpers.
Only that CI test calls the reader; no boot or deployment path runs it.
"Graph-writing migrations use the transaction protocol", below, gives the required SQL form.
`TestTouchedTablesOfAGraphWritingMigrationAreTheTablesItLocks` observes each embedded migration as the deployed runner applies it, before transactional commit, and compares its locks with an operation/table matrix in both directions. This path observes the baseline's version record, not the execution of its dump on an empty database.
A migration at or above the protocol foundation, or a pinned legacy writer, with no row in that matrix fails the store's tests before any migration runs; "A later migration's matrix row", below, says how to write one.
A migration below the foundation with no row is held to graph safety alone, and with no historical receipt the reader admits it only when it writes no graph or protocol table ("A migration of a change opened before the foundation", below).
Concurrent index builds use their actual catalog target at `ddl_command_end`, and concurrent drops use their granted locks at `sql_drop`.
The observer's identity assertion compares the recorded service with the filename supplied by the runner, not just with the migration's own marker.

An executed protocol migration has two independent actual-effect limits: at most 1,000 tuple inserts and at most 1,000 distinct held node heads.
The open records the backend's starting tuple-insert and head-update counts in two migration-only identity columns, before any gate or head effect.
Counts carried from a previous transaction on that connection are not charged to the migration.
Clearing the noted tuple ids cannot reset a limit, and changing or deleting the identity cannot replace the close's original INSERT-event floors.
The close reconciles the exact noted tuples and held heads through primary-key reads, takes the required publication-table locks, and publishes nothing in this release.
Ordinary graph writers remain protocol 0; their identity floors are NULL and they run no migration accounting.

`track_counts` must be `on` throughout a protocol migration.
GX011 (`graph migration effects do not match the protocol's record`) refuses a migration when counting is unavailable, its identity changed or disappeared, or its notes, tuple provenance or held list do not match the effects.
GX007 refuses a migration budget or per-call bound violation.
A migration's tuple append or new lazy head lock inside a savepoint raises GX004; a rolled-back attempt still contributes heap-write counts and cannot be hidden from a later close.
These are not lock timeouts, so the runner does not retry them.
Correct the migration or restore counting before booting again; do not edit the floors or lists to make the close pass.
The refused migration and its version record roll back together.

A migration that gives up a lock wait can name the holders that its lock watch saw, with their queries redacted, so that the values in the query stay out of the log; a deadlock (`40P01`) names none.
For an operator's unredacted read of a holder `<pid>` on the live database, with a login in `pg_read_all_stats`:

```sql
select a.state, a.xact_start, a.backend_xid::text, a.wait_event_type, a.wait_event, a.query,
    l.locktype, l.mode, l.granted, l.relation::regclass::text
from pg_stat_activity a left join pg_locks l on l.pid = a.pid
where a.pid = <pid>
order by l.granted desc, l.locktype, l.relation::regclass::text, l.mode;
```

**An index on a large table can be built concurrently.**
The concurrent mode avoids holding off the table's ordinary writes during a build.
The runner leaves a concurrent index build without a statement or transaction timeout, because ending it before it commits can leave an INVALID index, and restarting the statement would take a new snapshot cutoff and could wait on a newer set of transactions.
Only `transaction_timeout` may be absent, because PostgreSQL 16, on which the broker can run, has no such setting.
PostgreSQL plans no read with an INVALID index, so after a failed build the reads that it serves stay right, but are slower and can time out until it is built again.
To retry a failed build of a deferred index, which a process with `DISPATCH_MIGRATE_STEP=off` builds once it serves (`deferredIndexVersion`), restart such a process whose roles include `worker`, or run `envoy-dispatch migrate`, and check in `pg_index` that the index is valid, ready and live.
Use a first line of exactly `-- pgmigrate:non-transactional`, then one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, named, in the shape [`20261102233630`](migrations/20261102233630_embeddings_window_owner.up.sql) uses.
PostgreSQL builds no index concurrently on a partitioned table, and `graph_tuples` and `graph_nodes` are unpartitioned, so an index on either can use this mode.
Give such a migration a header that says which read its index serves, and a `.down.sql` that drops the index with `DROP INDEX CONCURRENTLY IF EXISTS`.
For a performance index on which no constraint depends, rolling back its release needs only an image rollback, unless the index can refuse a write: one on an expression that can raise an error, or with a row past the index row's size limit, can refuse it, INVALID or not, until the index is dropped.

**A unique index on a large table is built concurrently too.**
`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS`, in a migration of its own with the same first line, takes `SHARE UPDATE EXCLUSIVE` on the table, which no ordinary read or write waits on, where a build inside a transaction takes `SHARE` and holds off every write for the whole build.
A unique build can fail with SQLSTATE `23505` and leave an INVALID index; remove the duplicate keys before retrying, or each build can fail again.
Postgres can go on refusing a write that repeats a key through that INVALID index (the `CREATE INDEX` documentation, "Building Indexes Concurrently"), so such a migration ships a `.down.sql` that drops its index with `DROP INDEX CONCURRENTLY IF EXISTS`, and when a release that failed so is rolled back, an operator runs it.

## Rolling releases

**A migration must leave the release before it able to read and write the schema.**
The app Deployment in `envoy-infra:gcp:Dispatch` rolls above one replica (`minDispatchReplicas` in `infra/gcp/dispatch.go`) unless `replaceUnderHold` selects `Recreate` in `infra/gcp/dispatch_kube.go`.
With `roles`, each entry has a Deployment of its own, so two builds can serve at once even at one replica each.
During a roll the new build's required migrations run, in `envoy-dispatch migrate` before the rollout or at the new build's boot with `DISPATCH_MIGRATE_STEP` off, while the previous build is still serving, and the previous build's queries also run against the new schema if that build is restarted for a compatible rollback.
Spread a schema change over two or more releases: the expanding migration adds with a default or a backfill, and its release writes both shapes.
Stop writing the old shape no earlier than the release after the one that stops reading it, and drop it no earlier than the release after that and once no running build uses it, because a migration runs while an earlier release still serves, and a run applies every migration that is pending.
In the same release as the code that depends on a migration, only add: a table, index, trigger, nullable or defaulted column, or a constraint declared `NOT VALID`.
`NOT VALID` skips only the scan of the stored rows, and a later update of a row that breaks the constraint fails, so a constraint or a unique index that a write of the release before can break comes in a later release.
The migration-lock test refuses ACCESS EXCLUSIVE, which a new column, a new check and `SET NOT NULL` take, on a table of its held list: keep the new data in a table of its own, as `issue_folds` does.
In the release of that code, do not drop or rename a table or column, change a column type in place, or tighten a constraint that a running build can violate.

- Add a `NOT NULL` column with a default and have the release that ships it write the column on every insert.
  A constant default does not rewrite the table.
  A later release can remove the default once every running build supplies the column.

- To rename a column, add the new column, backfill it and write both columns in the expanding release.
  The previous build writes only the old column during the roll, so read that one until a second backfill, which must also overwrite the rows where the two columns differ, and run again after a rollback to a build that writes only the old column; an in-place `ALTER TABLE … RENAME COLUMN` breaks the previous build's queries.

- To make a nullable column `NOT NULL` or add a check, first release code that writes only values that the narrower shape allows.
  Fill the stored rows and apply the narrowing in a later release.

- Drop an index the release before reads no earlier than the release after the one that stops reading it, in the store, in a process whose roles include `worker` once it serves, rather than in a migration ([Retired indexes](#retired-indexes)).

Split a change that cannot be made this way across releases that can; do not add stop-the-world exceptions.
See the headers of migrations [`0113`](migrations/0113_repo_projects_default_and_issue_repo.up.sql), [`0117`](migrations/0117_architecture_sources_per_repo.up.sql) and [`20261111210103`](migrations/20261111210103_projects_default_assignee_not_null.up.sql) for the stop-the-world upgrade requirements when crossing them.
With the migrate step on, or with `roles` on `gcp:Dispatch`, `Recreate` does not stop every old pod first: scale every Deployment that runs `envoy-dispatch` to zero.

**A migration that removes or renames a table or a column, or changes a column's type, names the release that stopped using it.**
Write that release in a comment line directly above the Squawk waiver, and the waiver directly above the clause that it covers.
For example:

```sql
alter table issues
  -- legion-envoy-v45.0.0 stopped using issues.old_rank.
  -- squawk-ignore ban-drop-column
  drop column old_rank;
```

Write the release on a line of its own: Squawk reads plain text after `squawk-ignore` on its line as names of rules.
Squawk does not read a `do` block or the body of a function, so write each removal as a statement of its own.
The reviewer checks that the named release has already shipped.
In CI, `//packages/envoy/cmd/dispatch:dispatch_previous_schema_test` starts the previous release on the new schema, and that release writes a project and an issue there and reads its main pages.
The previous release is the pinned one (`PREVIOUS_RELEASE_COMMIT`), and it can be older than the newest release.
A removal needs that pin at the release that its waiver names, or at a newer one.
If the pin is older, move it in the same pull request.
`bazel/dispatch_release_archives.bzl` then still holds the old release's archive, and Bazel builds the new release from Git until the archive step of [`CONTRIBUTING.md`](../../../../../CONTRIBUTING.md) is done for it.
For a table that no release ever used, the waiver names a release that has already shipped.
The author of the removal also runs `dispatch_twobuild_previous_test` [against the newest release](../../../cmd/dispatch/compatibility-testing.md), and names the result on the pull request.
Neither test uses every table and column, so a pass does not prove that no use is left.

Before the merge, search the migrations that open pull requests add, drafts included, for the name of the removed object.
The runner also applies a file that merges later with a lower version than the removal.
On an empty database that file runs before the removal and passes, except where the newest baseline covers the removal, but in production it runs after the removal and fails.

Sort the edits of a removal by when each line is true.
An edit that is true on `main` already goes first, in a small pull request of its own, because `main` can overtake a large one before its tests end.
An edit that only the removal makes true stays with the removal, and so does each line of `main` that the removal makes false.

Look for the readers that no check above sees.
A job outside this repository, such as an export of the database, can name the object in a list: change that job before the merge.
A function of the database can name the object in its body, and a drop does not fail on that: search `pg_proc.prosrc` of a migrated database for the name.

The lint and the runner's bounds do not check whether the previous build's queries still answer against the new schema, so the author must; the `twobuild` tests in `cmd/dispatch` boot and exercise the previous release on the migrated schema where `DISPATCH_PREVIOUS_BUILD` is set, and skip without it.
During a roll the old build's connections may still hold locks that the new build needs, so `pgmigrate.LockTimeout` can fail a step-off boot that would succeed against an idle database after `Recreate` stopped the old pods; a migrate run meets those locks under either strategy, since its Job runs before the Deployment changes.
With the step off, a release's required migrations and release passes, lock waits and retries included, must end within the app container's startup probe (`dispatchAppStartupPeriodSeconds` and `dispatchAppStartupFailures` in [`infra/gcp/dispatch_kube.go`](../../../infra/gcp/dispatch_kube.go)): the runner does not enforce it, and the kubelet restarts a container that outlasts it.
With the step on, the migrate Job's deadline bounds the run instead, but not a statement that PostgreSQL already runs.
Kubernetes marks a rollout as failed at the Deployment's progress deadline but takes no other action, so a migration, build or drop can still be running after that mark.

A read-only token can carry a cut, the past time that its reads answer as of (`internal/dispatch/asof`).
Under a cut the pool refuses each connection that it hands out and each copy, because a connection sends statements that nothing binds, and a copy writes: the pool asks its decorators first (`Conn.CheckContext`), and the cut decorator answers `asof.RefusedAtCutError`.
`Acquire`, `AcquireFunc`, `ReadSnapshot`, `Listener`, `Dedicated`, `CopyFrom`, `BeginTx` with a begin query of the caller's own (`pgx.TxOptions.BeginQuery`, which sets its own access mode) and a transaction's `CopyFrom` and `Prepare` return that error, a transaction's `Conn` and `LargeObjects` panic with it, and `AcquireAllIdle` takes no connection.
The pools that `Outbox` and `TextTrees` hand out, and the delivery relay's, send through the shared pool's decorators.

[Two builds at once](../../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once) gives the compatibility rules for the other shared surfaces.

**A migration that adds a column or a table grants the read role the columns it may read.**
The read role `dispatch_reader` reads by column, and only the columns a migration grants it by name (`20261224052013_dispatch_reader_columns`); a deployment makes its operators' read-only login a member.
A column a migration adds, and a table or a view it makes, are unreadable to the role until a migration grants them: write `grant select (<column>, ...) on <table> to dispatch_reader;` in the migration that adds them.
Grant no column that holds a credential, a key, a token or its hash, and name it in `dispatch_reader_test.go`'s `dispatchReaderNeverRead`; `TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema` checks withheld credentials and safe-column access in fresh and deployed-late migration order.
Grant the role nothing else: no table privilege, no write, no sequence, no default privilege and no membership, since each of those reaches a later column too.
`schema_migrations` is the runner's table, so the runner grants the role its named columns after each run's migrations (`read_role.go`).
The cutover grants the named columns of earlier migrations, and an approved later column where a deployed database has it already.
The later grant migrations grant the rest, `20261226015608_dispatch_reader_task_run_starts` and `20261227104800_dispatch_reader_run_report_columns` among them, and no grants Job runs after them.
A fresh database and a deployed one end with the same access, except where a migration with a lower number than `20261224052013` merges after it: a deployed database runs it after the cutover, and the columns it adds stay unreadable there unless it grants them itself where the role exists, as `20261223090100_event_recipients` does, or a later migration grants them.
A deployed database also keeps a column that only an earlier text of an edited migration made, and a fresh database never shows it: grant it where it stands, and test the grant on a database that holds the column.
The cutover grants a table only where it stands, so a release that first drops a table does not stop it.

Use a UTF8 database whose `lower()` and `upper()` fold ASCII letters as collation `"C"` does, so pull-request attribution agrees across its comparisons.

**Graph-writing migrations use the transaction protocol.**
Migration `20261228173258_graph_transaction_protocol` creates graph identity, gate, head, horizon and epoch side tables and the final-signature open, lock, append and seal functions.
No column, index, constraint, trigger or foreign key is added to `graph_nodes` or `graph_tuples`.
The close is deliberately inert: it checks the commit seal, top-level identity and migration effect record, takes the required publication-table locks, and publishes nothing.
No server code of this tree opens a graph identity, and no build of this tree writes either protocol column below, so every process and dashboard build advertises graph protocol 0.
Migration `20261228173300_graph_transaction_arrivals` adds the two constant-default protocol columns and BEFORE INSERT arrival triggers.
Each of the two grants the read role `dispatch_reader` every column it adds.
Every dashboard publish and process registration whose row advertises protocol 0, a heartbeat's readmission after a lapse included, records an arrival; a plain heartbeat does not.
The registration trigger only tries the gate and never waits for it, since a registration's insert runs under the registry lock that every heartbeat takes; the publish trigger waits for the gate with no bound of its own, and a publish keeps its boot deadline.
Every current build's publish (`dashboard.Publish`) takes the gate in its insert and holds it until its transaction commits, after its asset write.
A registration that finds the gate held gets GX012 at once, naming the graph arrival gate and explaining that another arrival, such as a dashboard publish, holds it.
Only that failed try of the gate becomes GX012; every other error propagates unchanged.
Registration treats GX012 as a refusal, logs every gate refusal at WARN, including the final one at the admission bound, and counts every refused try in the log's `refusals` field.
It retries every `HeartbeatInterval` within its existing `LiveWindow + HeartbeatInterval` admission bound.
Key-set refusal logging still suppresses consecutive duplicate text.
Admission after refusals logs their total at INFO; a gate refusal returned at the bound includes that total.
A deployed build without this retry stops on GX012 before serving whenever its registration overlaps a publish's hold of the gate, however short, and its pod restarts.
A lapsed heartbeat's readmission is refused the same way, fails that beat, and tries again on its next tick.
`processes.TestAHeartbeatIsStampedWhileRegistrationsRetryBehindTheGraphArrivalGate` stamps a live process's heartbeat within its two-second bound while two registrations retry behind a held gate.
The triggers are `dashboard_builds_z_graph_legacy_arrival` and `server_processes_z_graph_legacy_arrival`.
Postgres fires them in name order after the corresponding owner-lock arrival triggers: owner-lock protocol 0 is refused at once (SQLSTATE 23514), without taking either gate, even when the graph arrival gate is held. Owner-lock protocol 1 bypasses the owner-lock triggers.
`TestGraphArrivalTriggersFireAfterTheOwnerArrival` reads that order from `pg_trigger` on both tables; its negative control renames both triggers so each sorts before its owner-lock trigger.
`TestBothArrivalTriggersTakeTheGraphArrivalGate` observes the publish waiting on the exact two-key advisory lock named by `GraphArrivalGateNamespace` and `GraphArrivalGateKey`, and the registration refused at once with GX012, never seen waiting, while the publish still waits; `TestGraphArrivalFunctionBoundsMatchBoot` checks that neither function sets a bound of its own.

The twenty historical graph-writing files stay unlinked: the sixteen at main `db3dc1a40c24cf7cae401d611683e515de2ca8ad`, and the four main added below the foundation since, `20261210181500_graph_supertags_plan_task_size_skills_docs`, `20261211210457_graph_supertags_plan_task_issue`, `20261211221433_graph_supertags_check_branches` and `20261212000635_graph_supertags_plan_task_size_creatable_19`.
`TestEveryGraphWritingMigrationOpensAndSealsItsTransaction` pins those names and checksums, including `20261203111020_graph_supertags_ask_waits_on_person`, each admitting its file as a receipt does (below); no timestamp range admits another legacy writer.
Already-landed graph writers outside the frozen historical inventory, including the empty-database baseline's seed rows and `20261224021908_graph_supertags_change_request`, keep separate byte receipts in `landedBeforeProtocolGraphMigrations` and independent matrix rows.
`landedGraphSchemaReceipts` pins the backlink trigger migrations, whose definitions use functions installed by an earlier migration, without admitting graph writes.
The exemption applies only to the pinned filename and bytes its receipt admits. A comment-only edit under a `-- replaces:` line naming the merged text is admitted as for the historical receipts below. `//packages/envoy:edited_migrations` refuses a statement change.
A later graph-writing migration starts with `select set_config('dispatch.migration_file', '<its own full .up.sql filename>', true);`, then directly calls `graph_tx_open` with writer kind `migration`, service `migration:<filename>` and literal paired arrays.
It writes only declared or exclusively locked nodes, appends through `graph_tx_append_tuples` with at most 1,000 tuples in total, and ends with `graph_tx_seal()` followed by `set constraints graph_transactions_close immediate`.
Requesting an already-held head again is a no-op, even under a shared document gate or for a kind with no document; a newly requested head still requires its derived document's exclusive gate.
A bounded literal `graph_nodes` insert may use untargeted `ON CONFLICT DO NOTHING`.
The reader refuses conflict targets (columns, expressions, predicates and constraints), `DO UPDATE`, `WITH`, `RETURNING` and nonliteral rows.
Every literal candidate `(kind, id)` must be declared or exclusively locked, including candidates a conflict would skip.
The input-row bound applies before deduplication, and runtime effect accounting is unchanged.
The CI test's graph-specific SQL reader refuses a `copied_from` tuple to an `ask`, hidden graph writers in executable bodies, marker changes elsewhere and changes to the marker helper or its schema.
It reads every embedded migration, including untaken branches, through `graphmigrationtest.GraphMigrationRefusals`, a test-helper package of this store's, on the runner's surviving PostgreSQL parser (`pgmigrate.ParseTree`).
In graph-writing files it refuses transaction/savepoint controls and PL/pgSQL EXCEPTION blocks.
Every file above the foundation is refused for statistics resets or a write/reset of `track_counts`, including decoded setting names in executable bodies and role/database/system settings.
The reader also refuses graph-table DDL in graph-writing files (`CREATE INDEX` among it), protocol-table DDL in every later file, changes to the close trigger or protocol functions, and raw protocol-table DML, even when it would match no row.
In every later file it also refuses a change of the arrival protocol's named objects: `CREATE OR REPLACE`, `ALTER`, `DROP` or rename of `graph_legacy_process_arrival` or `graph_legacy_build_arrival`; replacing, dropping, renaming or disabling `server_processes_z_graph_legacy_arrival` or `dashboard_builds_z_graph_legacy_arrival`, or disabling all triggers of either table; altering, dropping or renaming either table's `graph_transaction_protocol` column or its default; and altering, dropping or renaming `graph_commit_position_seq`, or `setval` or `nextval` of it outside an approved protocol body.
It admits a `GRANT USAGE ON SCHEMA public`, which only adds access, and refuses a `REVOKE` on schema `public` and a grant of `CREATE` or `ALL` on it, which would let another role create objects under the migration file helper's names.
For a PL/pgSQL `EXECUTE`, the reader accepts one literal string or `format()` of a literal template with `%I`, `%L` and `%%`.
It reads the template with placeholders in place, refuses a placeholder where SQL names a relation, sequence or function, and reads each argument expression as ordinary SQL.
It refuses `%s` because it can insert whole statements as raw SQL. Only the two shipped `DO` statements in `historicalTextTreeRawFormats` can use it. The name, complete file checksum and statement position must match an exact pin. Each statement passes a local integer as a `text_trees` bound.
Other statements in those files still go through the same checks. The reader also refuses other computed `EXECUTE` expressions and computed setting names in `current_setting` or `set_config`.
In a later file that writes no graph data, it reads as schema, not a graph write, the DDL on `graph_nodes` or `graph_tuples` that writes no row, directly, in `DO` or in a defined function's body (`graphmigrationtest.GraphSchemaForms`):
- `ENABLE` or `FORCE ROW LEVEL SECURITY`, and `CREATE`, `ALTER` or `DROP POLICY`;
- `CREATE INDEX`, with or without `CONCURRENTLY`;
- `ADD COLUMN` of `text`, `smallint`, `integer`, `bigint`, `boolean`, `timestamptz`, `uuid` or `jsonb`, or a one-dimensional array of one, with no default or a constant one; in a file that changes `search_path`, only as written in `pg_catalog` (`pg_catalog.uuid`) or as the parser writes a keyword type, since another schema's type of the same name could come first;
- `CREATE TRIGGER`, not `OR REPLACE`, that executes a trigger function the same file defines, with no parameters and returning `trigger`, and the reader finds writes no graph data. A row-level `BEFORE` trigger is schema only on `INSERT` and `UPDATE`, and only when its function is PL/pgSQL, returns `new` from every `RETURN`, declares no variable named `new` or `old`, which would shadow the trigger's own, and assigns no field of NEW but a column the same file adds to that table, nor NEW itself, each target read from the PL/pgSQL parse, so NEW under an alias, quoted or qualified by the function's name is still NEW. A statement-level `BEFORE` trigger, `BEFORE TRUNCATE` among them, hands back no row, so it is read as an `AFTER` trigger is.
- `ALTER TABLE … ENABLE ALWAYS TRIGGER` of a trigger the same file creates on that table as the form above, in a top-level statement, which then also fires under `session_replication_role = replica` and writes no more than before. A trigger created only in a DO block or a function's body does not count, since that statement may never run and the `ENABLE ALWAYS` would then reach another trigger of that name.

Any other DDL on those tables stays a graph write: a rewrite; a column of any other type, which may be a domain whose default or check PostgreSQL applies to every row; a volatile, computed, identity, serial or generated column's value; a trigger of a function defined elsewhere, a `BEFORE` trigger that could drop or rewrite a row, or a replaced trigger; and `ENABLE ALWAYS` of a trigger the file does not create as schema at its top level, or any other `ENABLE` or `DISABLE TRIGGER`.
In every later file and every receipt-matched historical file outside the pinned graph writers, it refuses a view whose query reads one graph or protocol table with no set operation, `WITH`, `DISTINCT`, `GROUP BY`, `HAVING`, `LIMIT` or `OFFSET` clause and no select-list window function at the view query's own level.
An unused `WINDOW` clause does not prevent writes through the view.
A window function inside a scalar subquery does not prevent writes through the view either.
The reader also refuses a table made an inheritance child of a graph or protocol table (`CREATE TABLE … INHERITS` or `PARTITION OF`, `ALTER TABLE … INHERIT`).
A write through either route reaches the graph table under a name the reader does not match, so the file would pass as one that writes no graph table, and an untaken branch's write would pass the observer too.
It admits a view with one of those blocking clauses, a select-list window function at the view query's own level or more than one relation in `FROM`, including the `graph_edges` UNION view: PostgreSQL does not write through such a view.
`testdata/graph_migration_history.json` pins the names and whole-text SHA-256 checksums of the 637 forward migrations at [the frozen source commit](https://github.com/cybermonklabs/legion/commit/a12aec53bb4b069c4eba36f6db7f8276fd34a2ca).
`testdata/graph_migration_main_cut.json` pins the other 178 forward migrations at [the schema's main cut](https://github.com/cybermonklabs/legion/commit/5382fe412991f4feea88e2160d2e35b46640fd0f), through `20261224044413_parent_approval.up.sql`.
The supplemental inventory checks file identity. Only the frozen history and the explicitly pinned writers and schema migrations supply historical exemptions to the SQL reader.
Use the current foundation to classify migrations, not to regenerate this file. A migration absent from the frozen source does not gain a historical receipt because it sorts below the foundation.
A listed file is admitted when its bytes are the receipt's text, or when one of its own `-- replaces:` lines names that text under its name (`graphmigrationtest.ReceiptAdmits`); any other listed file is refused with its name, actual checksum and receipt checksum.
A replaces line marks an edit of a landed migration, and the pre-merge statement rule (`pgmigrate.StatementRule`, run by `//packages/envoy:edited_migrations`) refuses such an edit that changes a statement or a `-- pgmigrate:` directive line, so the receipted statements stand and only comments or the space between tokens differ.
The receipts are the command below's output; main has since edited many receipted files that way, #8205's `20261125125702_after_merge_states.up.sql` and #7055's migration headers among them, and each such file's replaces line names its receipt.
A receipt that admits its file admits graph-table DDL, including `CREATE INDEX`, directly, in `DO` or through a defined function or trigger.
It does not permit graph-data or protocol writes: both version modes use one classifier for writers and view or inheritance routes.
A file below the foundation with no receipt, as a change opened before the foundation holds, is read as a file above it: admitted when that classifier finds no graph or protocol write, which graph-table DDL is but for the schema forms above, and refused by name when it finds one. The refusal names each rule and table that refused it, its statements read as a later graph-writing file's, or the table a statement writes outside the protocol, and tells it to take a version after the foundation and the protocol, or, for protocol-table DDL, that such DDL is forbidden in any version.
The reader refuses an unreadable executable body or a definition whose body hides a graph or protocol writer, even without a call.
It reads SQL-standard bodies with or without explicit `LANGUAGE SQL`, and follows calls through wrapper and trigger functions at any depth.
It reads a PL/pgSQL variable of a `%ROWTYPE` as a record, since PostgreSQL's PL/pgSQL parser, which has no catalog, cannot read such a variable's field (`p.kind := …`).
Only a writer in the twenty pinned historical graph writers or `landedBeforeProtocolGraphMigrations`, after its receipt matches, is exempt from those writer checks.
`TestEveryGraphWritingMigrationOpensAndSealsItsTransaction` skips the protocol and arrivals migrations.
`TestEveryGraphMigrationReceiptMatchesItsEmbeddedFile` checks that each of the 815 committed receipts names an embedded file below the foundation and admits its contents.
`TestGraphMigrationHistoryInventoryRefusesChangedAndExtraReceipts` runs changed and extra receipt controls, and a file with no receipt, through the same comparison.
To regenerate the same 637 receipts, run this command from the repository root, not in CI. It reads all forward migrations at the frozen source commit and does not use the current foundation to pick files.

```sh
(
  set -o pipefail
  out=$(mktemp) || exit
  trap 'rm -f -- "$out"' EXIT
  git archive a12aec53bb4b069c4eba36f6db7f8276fd34a2ca packages/envoy/internal/dispatch/store/migrations |
    python3 -c 'import hashlib,json,sys,tarfile; t=tarfile.open(fileobj=sys.stdin.buffer,mode="r|"); print(json.dumps({m.name.rsplit("/",1)[-1]:hashlib.sha256(t.extractfile(m).read()).hexdigest() for m in t if m.isfile() and m.name.endswith(".up.sql")},indent=2,sort_keys=True))' > "$out" &&
    mv -- "$out" packages/envoy/internal/dispatch/store/testdata/graph_migration_history.json
)
```

Only CI tests call `GraphMigrationRefusals`: no runner, boot or deployment path does.
The marker is set by the file itself, never by its Go applier.
The reader's sole private name constant may only compare decoded SQL setting names; the Go source census refuses using it to construct or execute a setting operation.

Each migration may insert at most 1,000 tuples (T) and hold at most 1,000 distinct node heads (H).
These are independent limits: 1,000 tuples on one head and one tuple with 1,000 held heads are both admitted.
The open also limits documents and declared node pairs to 1,000 entries before deduplication, and each lazy-lock or append call has its own 1,000-entry limit.
Repeated requests for an already-held head perform no head update.

`graph_transactions.tuples_inserted_floor` and `heads_updated_floor` are nullable bigint columns.
Both are non-NULL exactly when discovery is `noted`; ordinary `scan` identities record NULL and run no migration counter or budget checks.
A migration's open samples `pg_stat_get_xact_tuples_inserted('public.graph_tuples'::regclass)` and `pg_stat_get_xact_tuples_updated('public.graph_node_heads'::regclass)` before its first gate or head effect.
T and H are the respective counter differences from those floors, not counts assumed to start at zero: a backend can carry counts from a previous committed or rolled-back transaction.
Only the open writes the floors.
The deferred close compares every column of the current identity with the immutable row from its INSERT event and uses that event's floors.

The noted sequence list transports ids; clearing or replacing it cannot reset the tuple budget.
Before parsing it, the close permits at most 21,002 bytes.
The list must contain exactly T distinct positive bigint numbers, each written as an integer of at most 19 digits.
For each id the close reads one tuple by primary key and verifies its top-level xmin, migration `who` and `source_event` 0.
The held list must contain exactly H strings, strictly ordered by `(kind, full id)` in C collation, with the first `/` separating kind from id.
It has no additional byte cap.
The close reads each listed head by primary key and verifies that the current transaction holds it, then checks every tuple's from-end against the held list.
The append makes its earlier ownership check against the actual head row, never against that writable list.
The inert close reads no sequence or event range and writes no publication row or head revision.

Migration accounting requires `track_counts = on`.
Open, lock, append and close use GX011, `graph migration effects do not match the protocol's record`, when counting is unavailable or the effect record is inconsistent.
Only a migration can receive GX011.
GX007 also covers the independent migration budgets and per-call caps; GX006 covers an unheld tuple from-end.
A migration's append or new lazy head lock inside a savepoint raises GX004.
Rolling back such an attempt does not remove its heap-write counts, so a later close refuses an unreconciled attempt.
Ordinary writers retain their existing identity behavior: a missing identity raises PostgreSQL's native `no_data_found` from both lazy lock and close, not GX011.

The static reader checks each protocol call's literal argument bounds, total appended tuples and distinct `(kind, id)` pairs across the open and lazy locks.
An empty document list names and locks no `graph_document_gates`.
`TestTouchedTablesOfAGraphWritingMigrationAreTheTablesItLocks` observes every embedded migration and the three `testdata/graph_migration/` fixtures through the runner's file-by-file path (`Store.MigrateVersions`).
The rows of the 540 files up to main `db3dc1a40c24cf7cae401d611683e515de2ca8ad` are in `testdata/graph_observer/historical.jsonl`, derived from those files' SQL by the rules `derivation.txt` names; `sources.txt` and `derivation.txt` hold the input hashes, extraction provenance and output digest.
Each later migration that has a row keeps it in a file of its own, `testdata/graph_matrix/<version>_<name>.json`, and each protocol operation has one in `graphOperationTables` in `graph_migration_matrix_test.go` ("A later migration's matrix row" below).
The foundation, the arrivals migration, every later file at or above the foundation, every pinned legacy writer and each file in `preFoundationMatrixRows` has a required row.
A file below the foundation with no row is held to graph safety alone: the observer refuses its lock above ACCESS SHARE on a graph or protocol table (`graphmigrationtest.GraphTable`), and its removal of an index of `graph_nodes` or `graph_tuples`, which it reads by name from `pg_index` before and after the file, and compares nothing else.
The locks of its schema forms on `graph_nodes` and `graph_tuples` (`graphSchemaFormLocks`) are the exception, so a row write, which takes ROW EXCLUSIVE, is still refused beside them.
A lock on an index the file itself creates is that index's own, not its table's, so the index form admits SHARE and the runner's first lock, SHARE UPDATE EXCLUSIVE, and not the ACCESS EXCLUSIVE that `DROP INDEX` takes on the table.
No test derives expectations from observed locks or invokes an extractor.
The comparison covers both directions for preexisting ordinary or partitioned tables in `current_schema()`, including non-graph tables and the zero-row update.
Runner first-lock touches and the version insert are separate additions; other relation locks are logged separately.
The transactional observer runs on the applying backend after the real version insert and before commit, preserving the separate pre/post-SQL hooks.
It checks the filename, marker, service, top-level xid and version checksums against the runner and file bytes, and reconciles the floors and actual effects.
Concurrent index builds are checked by their actual catalog target at `ddl_command_end`; concurrent drops are checked by their granted locks at `sql_drop`, since those operations finish their transactions before returning.
Both event triggers use a test-owned recording schema outside `current_schema()` and tag every row with the applying pid.
Each path reads and deletes only its own pid's rows; the transactional cleanup happens before commit.
The same-backend transactional-index/concurrent-index subcase and its omitted-cleanup control require exact target evidence with no stale target.
Cleanup drops only the recorder's named triggers, functions, table and schema.
`TestTouchedTablesOfAGraphWritingMigrationAreTheTablesItLocks` also compares embedded migration names with visits and checks that an omitted visit fails the comparison.
`TestGraphMigrationExpectationInventory` refuses a file that needs a row and has none, or an operation with no row, before execution; the refusal of a missing file names it, the file to add, a row's form and the section below.
`TestGraphMigrationIdentityMatchesTheRunnersFilename` covers a joint marker/service spoof, a renamed fixture, missing or mismatched markers, and each corrupted version checksum.
These observations prove the paths that ran, not every branch; the static reader holds the categorical claims.
`TestDocumentFreeGraphMigrationHasNoGateAndExactEffects` checks the empty-document fixture's nodes, tuples, heads, identity, absence of publication and absence of a document-gate lock in every mode.
`TestTheReviewedCloseIsTheInstalledInertBody` reads the installed trigger, function body and settings, with a removed-seal-check control.
`cmd/dispatch/graph_migration_lock_test.go` is the shared multiprocess harness for later migrations; add their arms there rather than copying the harness.

**A later migration's matrix row.**
`TestGraphMigrationExpectationInventory`, and every test that runs the observer, refuses before any migration runs an embedded `.up.sql` that has no row and needs one: a file at or above the foundation, or a pinned legacy writer.
`testdata/graph_observer/historical.jsonl` stays as its receipt records it: a frozen row's `source_sha256` admits its file as a receipt does (above), so a comment-only edit under a replaces line leaves the row as it is.
Each matrix row outside the frozen extraction is the file `testdata/graph_matrix/<version>_<name>.json`: one JSON object, read from the migration's SQL, never from what the observer saw.
Its file name names the migration, so concurrent changes add files rather than edit one list, and the build embeds the directory by glob.
A touch below is a table that one of the file's statements names in `alter table`, `create [unique] index [concurrently] … on`, `drop table`, `truncate`, `create trigger … on`, `drop trigger … on`, `update`, `delete from`, `insert into`, `lock table` or `references`, read outside comments, string literals and the body of a function the file creates, with a DO block's body read as statements.
Fill the members this way, and leave out one that is empty:

- `basis`: the statements of the file's SQL the row rests on; a row without one is refused.

- `mode`: `"nontransactional"` where the file's first line is `-- pgmigrate:non-transactional`, and `"transactional"` otherwise.

- `allowed`: every touch, every table a foreign key reaches from a row the file writes, and every table a DO block touches.

- `required`: every touch of a statement outside a DO block.

- `first`: the tables the runner's first lock takes before a transactional file's statements run (`pgmigrate.FirstLockTables`): every touch but a table the file only inserts into, updates or deletes from, the table of each index it drops or alters, and each table a foreign key of a table it drops references; none for a non-transactional file.

- `target`: for a non-transactional file, the table its index build or drop is on.

- `operations` and `declared_documents`: for a graph-writing file, the protocol operations it calls, by their names in `graphOperationTables`, and the number of documents its `graph_tx_open` declares.

A row names no `name`, `source_sha256` or `unresolved`: those are the frozen extraction's, and the decoder refuses any other member.
The observer requires a lock above ACCESS SHARE on each table of `required`, `first` and the operations that existed before the file, and refuses one on any other table that existed before it, outside `allowed`.
So a table the file creates may stay in its row, and the version table, which the observer adds to every transactional row itself, is never named.

**A migration of a change opened before the foundation.**
Give the change's migration what its kind asks, against foundation `20261228173258`. The schema forms on `graph_nodes` and `graph_tuples` above write no graph table:

- A new file that writes no graph or protocol table, with a version below the foundation: it needs neither a receipt nor a row.

- A file that writes no graph or protocol table, with a version above the foundation: its row file in `testdata/graph_matrix/`.

- A file that writes a graph or protocol table: a version above the foundation, the transaction protocol above, its row file with `operations` and `declared_documents`, and its arm in `cmd/dispatch/graph_migration_lock_test.go`.

`go test ./internal/dispatch/store/ -run '^(TestEveryGraphWritingMigrationOpensAndSealsItsTransaction|TestGraphMigrationExpectationInventory)$' -count=1`, from `packages/envoy`, names what a file still lacks; neither test needs a database.

**Capture migration accounting evidence from PostgreSQL.**
The counter and observer tests compare committed capture files unless their named record variable is set.
Recording must use the real test server, never authored or placeholder output.
Each output starts with the server's major version, `server_version_major` (`server_version_num` / 10000), and `track_counts`; a minor PostgreSQL release leaves every capture unchanged, and a major one fails them.
Keep the verbose test log as raw SQL/reply evidence beside the normalized capture files.
Only allocated identifiers, concurrent reply order and the server version, cut to its major version, are normalized; counter values and lock modes are retained.
Read-probe assertions sample backend-local counters before and after the operation on the same transaction and connection.
For simple index scans, PostgreSQL charges heap fetches and returned index entries to the index relation, so these assertions name the primary-key index; the table's fetched counter measures bitmap heap reads instead (`src/include/pgstat.h`, `PgStat_TableCounts`, and `src/backend/access/index/indexam.c`, `index_fetch_heap`, in PostgreSQL 18).
The tests require exact primary-key scan, entry and heap-fetch deltas, with unchanged table sequential-scan and bitmap-fetch counters.
Refused migrations must leave complete ordered row snapshots of identities, heads and tuples unchanged, including any committed foreign tuple seeded before the attempt.
The speculative-insert shape uses a disposable test index to hold both primary-key prechecks before either insert, and requires two physical inserts, one deleted loser and exactly one head update per writer.

From `packages/envoy`, with `DISPATCH_TEST_DATABASE_URL` naming the runner-owned PostgreSQL 18 server:

```sh
GRAPH_COUNTER_FIXTURES=record go test ./internal/dispatch/store -run '^TestTransactionEffectCounterSemanticsOnTheServerUnderTest$' -count=1 -v
psql "$DISPATCH_TEST_DATABASE_URL" --no-psqlrc --set=ON_ERROR_STOP=1 --tuples-only --no-align --file=internal/dispatch/store/testdata/graph_counters/json_text.sql > internal/dispatch/store/testdata/graph_counters/json_text.out
GRAPH_OBSERVER_FIXTURES=record go test ./internal/dispatch/store -run '^TestTouchedTablesOfAGraphWritingMigrationAreTheTablesItLocks$' -count=1 -v
go test ./internal/dispatch/store -run '^(TestTransactionEffectCounterSemanticsOnTheServerUnderTest|TestGraphAccountingJSONTextEncodingsOnTheServerUnderTest|TestTouchedTablesOfAGraphWritingMigrationAreTheTablesItLocks)$' -count=1 -v
```

The first command writes one `testdata/graph_counters/<shape>.out` per counter shape.
The second captures the three exact JSON encodings in `json_text.out`; the Go JSON test replays that same SQL as well as checking the installed protocol's held-list text.
The third writes the three `testdata/graph_observer/<fixture>.locks` files.
No record variable is needed for comparison, and a missing capture fails rather than skips.
These are test-data capture commands, not boot or deployment steps.

**Accounting rule and evidence labels.**
The accounting tests, SQL comments and diagnostics use these labels for distinct rules or evidence:

| Label | Meaning |
| --- | --- |
| F1 | Live transaction-effect counter captures cover inserts, existing and absent heads, repeated locks, committed-key conflicts, competing and lost speculative inserts, savepoint rollback, TRUNCATE, statistics resets, disabled counting and counts carried after commit or rollback. |
| F2 | PostgreSQL JSON-text captures cover bigint note formatting, escaped text-array elements and the installed protocol's distinct, ordered held list. |
| F3 | The three runner fixtures each have an independent lock capture with the actual server settings and relation lock modes. |
| O1 | The observer visits every embedded `.up.sql` and runner fixture exactly once through the transactional or nontransactional runner path, with controls for missing visits. |
| O2 | After the real version insert and before transactional commit, the observer compares the marker, service, top-level xid, identity xmin, filename and both checksums with the runner and file bytes. |
| O3 | The observer compares locks above ACCESS SHARE in both directions against the independent application-table and protocol-operation expectations, including non-graph tables and zero-row writes. |
| I1 | The expectation inventory requires one resolved row per migration, an explicit execution mode, every referenced operation row, matching source checksums where recorded and a target for each nontransactional index operation. |
| C1 | The close requires both immutable INSERT-event floors, enabled counting and current tuple-insert and head-update counters no lower than those floors. |
| C2 | The close subtracts those floors and independently refuses T or H above 1,000. |
| C3 | The close caps note text at 21,002 bytes, parses it as JSON without normalizing numeric spellings, and requires exactly T distinct positive bigint integers of at most 19 digits. |
| C4 | One primary-key read per noted tuple verifies its existence, top-level xmin, exact migration `who` and `source_event` 0. |
| C5 | The held list has exactly H string entries, each a nonempty kind/full-id pair split at the first slash, strictly ordered by that pair in C collation and backed by a head whose `locked_xid` is this transaction's xid. |
| C6 | Every noted tuple's from-end must belong to the verified held list; a slash in its kind cannot alias a slash in a full id. |
| S1 | In graph-writing files above the foundation, the static reader refuses transaction and savepoint controls and PL/pgSQL exception blocks, including executable bodies and untaken branches. |
| S2 | In every file above the foundation, the reader refuses statistics resets and changes or resets of `track_counts`, including decoded names in executable bodies and role, database or system settings. |
| S3 | Above the foundation, the reader protects protocol tables, functions and the close trigger from DDL changes; graph-writing files also cannot change the graph data tables. |
| S4 | Above the foundation, the reader refuses raw INSERT, UPDATE, DELETE, MERGE and COPY FROM on `graph_tuples` and protocol side tables, even when no row would be affected. |

Before dropping or retyping a table or column that `session_clause_visible` or `session_content_visible` reads, remove that dependency from the function and restore the function after a type change in the same migration.
PostgreSQL binds dependencies in their SQL-standard bodies (`BEGIN ATOMIC … END`), so it refuses such changes while the dependency remains; `DROP … CASCADE` can remove the function instead.

Keep the unused `events` index from `20261120140005_events_repo_project` with `repo_projects`; the release that drops that table can drop the index too.

Keep the columns that an event append writes (`last_seq`, `last_event_at`, `last_event_at_seq` and `updated_at`) out of every index of `issues`, so that its update of the issue can stay heap-only.
In four load runs with one seed and one request mix, an indexed newest-event id on `issues` cut the heap-only share of its updates from about 73% to about 38.6%, and raised the WAL records from about 7.1 million to about 10.2 million.
Put neither `title` nor `claimed_by` in a btree index of `issues`: an index row holds at most 2,704 bytes, which a title can exceed, and `claimed_by` holds a claiming session's origin, whose length has no cap, so a valid create, rename or claim could fail.

`issues` has autovacuum settings of its own, because the append's heap-only updates clear each page's all-visible bit while page pruning keeps the dead rows under the default trigger, so autovacuum would run on it too rarely.
Once 25% to 30% of the pages are not all-visible, the planner leaves the list-order indexes for a sequential scan: a page of every project took 723 ms at 175,020 issues with 49.8% of the pages not all-visible, against 160 ms at 0%.

Triggers on `events` keep `issue_last_event`, and not the event append alone, because a process of an earlier release, a `COPY` with explicit ids and a bare insert write events without the append's code.
The event append upserts the row itself, and the release pass `issue-last-event-fill` wrote it for the events stored before the triggers.
None of the triggers that keep it covers an update of `events.issue_key`, and the delete trigger takes no lock of the issue, so a delete that races an append can leave the row below the newest event: no production statement may do either.
Where an issue has no row yet, the insert trigger reads the events above the inserted id too, so that an insert of a lower explicit id never leaves the row below an existing event.
It never reads the events by the issue, because an issue can have hundreds of thousands while an append holds its row, and it runs with `enable_seqscan` off, because the planner does not know the lowest id that it needs.

`priority_members_recompute` must read the facts of an issue's ancestors by key: with the ancestors named by `in (select …)`, the planner on tables without statistics reads every `advances` fact of the database, and each write whose trigger calls the function pays for that at its commit.

An upgrade of the ICU library that the database server links can change the fold that `issue_folds` stores.
After a restore into a server with another ICU version, or where `pg_collation_actual_version` of `und-x-icu` differs from its recorded `collversion`, fold the rows again; a difference between the two stays after it:

```sql
begin;
lock table issues in share mode;
update issue_folds f set key_folded = issue_fold(i.key), title_folded = issue_fold(i.title)
from issues i
where i.key = f.key and (f.key_folded, f.title_folded) is distinct from (issue_fold(i.key), issue_fold(i.title));
commit;
```

Without the lock, a rename that commits while the update waits for its row can leave the old title's fold there.
The lock holds back every write of `issues`, event appends included, for the update's time, and while the lock itself waits behind an open write; a fill of 164,710 issues took about a second.

Display-tree retention takes the other build from stored rows and not from the running processes alone, because a `Recreate` roll stops every old process before the next one starts.
It also reads the newest announcement of another build, because a rollback to the build that the latest announcement names writes no new announcement.
So no release may prune `server_build_announcements`.

To undo the `text_trees` partitioning, run the down files in order `20261221081302`, `20261221081301`, `20261221081300`.
A release that reverts the partitioning keeps the three up files, since the edit check refuses a head that drops a landed version.
It ships one forward migration, above every other, whose text is the three down files in that order, not one migration per file, which could stop part-way or run out of order.
When boot or `envoy-dispatch migrate` refuses a plain `text_trees` with partitioning versions recorded, use its printed `store.TextTreesRecoveryCommand` to run the three files and delete those versions in one transaction before migrating again.
The recovery, with its delete, is only for when a build that stores `text_trees` in partitions is the deployment's target, though pods of the revert may still serve while it rolls out; a printed command is no proof of that.
Never run it while a revert build is the target: that build keeps the three up files, so after the delete its next migrations can run them again and partition the table under a build that cannot make a partition for a new version.
Once the table is partitioned again, a later redeploy of the revert runs the three down files in that order without the delete, by hand with the command of [Migration guardrails](#migration-guardrails) or as a forward migration of the revert under a new version.

A store on the request path may make a missing partition, because `ATTACH PARTITION` takes only SHARE UPDATE EXCLUSIVE on the parent, which blocks no read or write.
It sends the create and the attach in one batch, so that the transaction holds its transaction id only briefly.
Keep request-path stores from repairing detach-pending partitions because `FINALIZE` can wait for older snapshots across the database while holding a shared-pool connection.
Up to PostgreSQL 18, `FINALIZE` leaves a bound-matching CHECK, allowing the off-request repair to attach the table again without scanning its rows.
Finish a pending detach before another `DETACH … CONCURRENTLY`: PostgreSQL refuses the latter with SQLSTATE `55000`.
Keep `pg_get_expr(relpartbound, 0)` in the partition catalog read: passing the partition OID opens it and can queue behind `FINALIZE`'s ACCESS EXCLUSIVE lock.
Keep the detach lock bound separate from its longer statement bound, so ordinary lock waits remain retryable as `55P03` rather than becoming non-retried `57014` statement timeouts.
Keep that statement bound under the time in which a step-off boot or `migrate` tries its ensure again, because neither retries a statement timeout, and set both bounds for the session in statements of their own, since a pool's shorter lock bound would end a wait early: PostgreSQL refuses `DETACH … CONCURRENTLY` in a transaction block, and a string of several statements is one.
A bound of 15 s once ended a `FINALIZE` that had waited 2 s for `text_trees` while it waited for an old transaction, and the boot gave up.
Each wait of a detach or a `FINALIZE` is a lock wait, the one for older transactions too (`Lock/virtualxid`), so the lock bound times each on its own; a chain of them can still reach the statement bound (`57014`).
The standalone-drop lock bound must outlast `deadlock_timeout` to let PostgreSQL cancel routine TOAST autovacuum; anti-wraparound autovacuum is not cancelled this way.
Allow time for unlinking a detached table's files at commit: a 136 GB partition took 20.9 seconds in the measured copy.

A kept-count unit must reach an ask's links through an index on the target, because a scan of a counted table at production's size cannot end within the unit's bounds, and then no count is ever stored.
A migration that changes a counting trigger or a function that it or the count calls sets the new `refs.keptCountManifest` in the same pull request, because the worker stores no count while they differ.
Its worker sets its transaction and statement bounds with `SET` before its first read, because a `select set_config(…)` would take a snapshot before those bounds apply.

A data-only restore with `--disable-triggers` leaves the marking triggers and guards of an ask's kept inbound count (migrations `20261221015400` to `20261221015412`) in mode O, which empties the storage identity (`store.StorageIdentity`): every read counts live until each `alter table ... enable always trigger` statement of those migrations runs again, and the workers (`refs.KeptCounts`) then count every ask.
After logical replication applies INSERT, UPDATE or DELETE changes to counted tables other than `graph_nodes` and `graph_tuples`, run `insert into public.backlink_pending (kind, key) values ('everything', '')`, because replica apply does not fire their statement-level marking triggers.

Do not put extracted file text in `artifact_versions.markdown`, which readers treat as a document's content.
Require `kind = 'file'` when reading `file_text`: an older build can convert a file to a document without removing the extracted row.
A file that an agent session owns has no row there, because search is meant to read only the files of issues and projects.

**Build the search indexes outside schema migrations** because their measured builds over 3.84 GB of text in 696,000 rows took 18 min 22 s, which would hold startup.
Write a build as text that the migration runner's own scanner reads, or from its parts (`pgmigrate.IndexBuild`), and do not parse its text with libpg_query, because the serving process would then carry the cost of the parser's WebAssembly module, which `packages/envoy/ARCHITECTURE.md` gives.
`searchIndexSyncLimit` is a size that a boot can wait for: the builds over 63 MB took 6.3 s.
`searchIndexes` lists the cheapest index first and the bm25 index over every kind last, because a search of the present on a database that already ranks with BM25 gets the indexes back in that order, in a process that has not yet found them all built.
pg_textsearch 1.5.1 holds interrupts during its serial heap scan, so `pg_cancel_backend` and `pg_terminate_backend` can wait for that scan to finish before aborting the build and leaving an INVALID index.
A stop, restart or failover of the server, a lock wait past the build's bound and the build's own error can also leave an INVALID index, which the next try drops and builds again.
Once a search index CREATE has been sent, process shutdown leaves its backend to finish rather than cancelling it.
Break no read of that statement, because pgx then sends a cancel request, which stops the build and can leave its index INVALID.
A boot, or with the migrate step on the migrate run, waits where it finds the build lock of a small table held, because there the holder is another build of the same small table.
Keep `client_connection_check_interval = 0` and `client_min_messages = error` on that build's session: a backend that detects its departed client by polling or sending a notice aborts before commit.
A concurrent build's SHARE UPDATE EXCLUSIVE lock permits ordinary reads and writes but delays vacuum, `ANALYZE`, other builds and conflicting DDL.

A bm25 index keeps the `text_config` literal it was built with, so a change to `search_items_bm25_config()` reaches an index only when the builder builds it again.
After changing the parser, configuration or dictionaries, stop every server, drop each BM25 index, then start the servers: the builder runs at a server's start, and a server that has once found every index built does not look again.

**BM25 word counts.**
The counts in `search_items_bm25_terms` live in a table of their own because pg_textsearch keeps an old row version in its bm25 indexes' document count, total length and term frequencies: writing them into `search_items` would rewrite every long row, and move the scores and the ranks of the read.
The fill (`Store.FillBM25CountsWhen`) holds a batch's items `FOR SHARE` in a statement of its own before it counts their texts in a new snapshot, since counting in the statement that takes the lock would keep the old text's counts: PostgreSQL re-checks a row it waited on at its newest version but keeps what a function in `FROM` already computed from the row (`TestBM25CountsFillCountsTheTextAWriterCommittedWhileItWaited`).

**Search word counts.**
The three facts that these counts rest on are in [`packages/envoy/ARCHITECTURE.md`](../../../ARCHITECTURE.md).
`search_word_counts_add` changes them with `merge`, because an `insert … on conflict` cannot carry a negative change: PostgreSQL checks the proposed row's `check (items >= 0)` before it finds the conflict.
A worker's statement that would take a count below zero lists its project for a recount and does not fail, so that a wrong count never stops the worker.
The log line `dispatch: no project is on the search word counts' list, so the triggers keep every project's counts` says that every project is filled, and its `relists` how often a statement has listed one again.

The `public.issues` fillfactor reserves space for same-page updates: measured 336–352 B heap tuples leave room for about four more versions in the page's target free space.
It guarantees no page's free space and repacks no existing page, so an update on a packed page can still move the row and add `issues_search` GIN entries even with an unchanged vector.
An index expression or predicate's columns count as indexed columns when deciding whether an update can be HOT, except a BRIN index's.

The queue worker and a search's own drain must each take the same exclusive transaction advisory lock before they read source rows, so a write from an older read cannot overwrite a newer result.
The queue's trigger signals `dispatch_events` with the empty payload, as each event insert does: Postgres folds equal notifications of one transaction into one, so a channel of its own would add a second one to each write that both appends an event and queues a row.
Keep an issue's status and `updated_at`, and graph visibility and `made_by`, out of `search_items` and read them live, so changing them does not rewrite the item's row.
For each partial event index serving a shadow, keep a predicate the shadow's condition implies; PostgreSQL otherwise cannot use that partial index.

## Statement bounds

The role's default `statement_timeout` (`RoleStatementTimeout`) ends a statement that runs past it, so a statement known to run longer sets a bound of its own, unless its only work is to take a lock or to build an index concurrently.
Give a statement that Query Insights named past 30 s twice its longest measurement, rounded up to 10 s, or 140 s where Query Insights gives only a band, 16.8 to 67 s.
Some statements that production measured past 30 s have no such bound, because no Query Insights row names them: twelve rows of `pg_stat_statements` at 30 to 64 s, and one whose longest call took 141 s at a mean of 8 ms over 4,809,105 calls.
They run under the default.

The index of a whole document version has `wholeVersionStatementTimeout`, because its statements grow with the version's blocks: at 150,000 blocks the `graph_nodes` insert took 17.8 s and the `document_blocks` insert 23.1 s alone on a build runner, and past 30 s under load.
Begin a transaction with that bound only where none of its lock waits must stay unbounded, as in a document's settlement and the block-index reconciliation.
Their lock waits end at the same bound.
The settlement that shutdown starts for an open document ends sooner: it has at most `ShutdownDrainBudget`, and waits only 100 ms for the document's cursor lock.
`wholeVersionStatementTimeout` is more than three times the longest hold of a document's owner lock measured, 44 s, by a block-index pass.
Every other transaction of the server bounds the index alone, so that its lock waits keep the bound they had.
Queue `refs.ClearExcerpts` after the index gives its bound back, because it waits for row locks.

The stamp of a document's `block_refs` rows, `refs.RecordExcerpts` and `refs.MarkStaleExcerpts` have bounds of their own, because each can write every mention row of a document: at 150,000 rows the last two took up to 20.6 s and 12.0 s, past a third of the default.
The Inbox's mark-all, dismissal and `/api/v2/me/marks` writes end each statement, lock waits included, at `inboxReadStatementTimeout`, because they can hold owners' locks that other writes wait for.

## Retired indexes

Once no statement of a release reads an index, a later release can retire it, unless it is unique, backs a constraint or is on a partitioned table: the store drops it in the background, not a migration.
The release that stops reading it ships first and keeps the index valid and maintained, since a process of the build before it may still serve beside it and read it.
The retiring release lists the index in the store's retired-index list (`store.RetiredIndexes`, [`retired_indexes.go`](retired_indexes.go)), and one of its processes whose roles include `worker` drops the index after it serves (`api.RunIndexRetirement`, `store.RetireIndexes`).
Do not queue a concurrent drop behind an index build of the same table: the drop holds an older snapshot while waiting for the build's table lock, and the build can wait for that snapshot, forming a deadlock.
A build that starts after the retirement's last check for a running build can still meet the drop, so do not rebuild a retired index while a process that retires it runs.
`pg_stat_progress_create_index` lists a build only once it holds the table's lock, so an empty answer does not show that no build waits.

<a name="index-retirement-evidence-scope"></a>
Use this scope for steps 2 and 3 below and step 1 of [Retire the narrow Inbox indexes](#retire-the-narrow-inbox-indexes).
Count every container that runs a build before the applicable release, including containers a controller template or rollback target can start.
Exclude a container only with positive evidence that it cannot read the index.
Tie that evidence to its image digest and the command and arguments it runs.
If the pod sets `command`, use that command with the pod's `args`, if any. Ignore the image's entrypoint and default arguments.
If the pod sets only `args`, use the image's entrypoint with those arguments.
If the pod sets neither, use the image's entrypoint and default arguments.

The evidence must show one of these:

- The command cannot run a Dispatch database reader.
  For example, verify a probe-only script or confirm that the binary's source at that build has no Dispatch store or database dependency.
  Include every program it starts, even from the same image.
  Check any script or command text it gets from a mounted file, an environment variable, or a download.
  For a past pod, check the contents it actually used. For a future pod, check what its template or rollback target would supply.
  If any of this is unknown, the command does not justify an exclusion.
- The pod cannot reach the Dispatch database.

A database proxy container, a data source name (DSN) or database variable, or a mounted database secret or credential file is a reason to include a pod.
Their absence does not prove that the pod lacks access. A process can obtain credentials at runtime, for example through workload identity and Secret Manager.
Keep unresolved cases in scope. Unknown or contradictory state stops the release.

Retire `embeddings_cosine` only after the release that stops its readers has replaced every earlier process.

The release that drops it deploys in this order:

1. The release before it, in which a search at a past time stops reading the graph and which keeps the graph, is the build of every serving process.

2. Prove that every process of a build before that release has ended.
   Bind each container's evidence to its pod's unique identifier (UID) and the container's image digest.

   - In the node logs, find the start of every attempt, from the first start through the pod's termination.
     For each start, match the runtime's exit record and the kubelet's record of the container's death.
     All three records must name the same runtime container ID.
     The last death in the available log does not prove there was no later attempt.
     If the attempt history is incomplete, use one of the audit records below instead.
   - In the cluster audit log, find the kubelet status manager's final, successful delete of the same ordinary pod.
     Match the authenticated identity of the node that ran it (`system:node:<node>`), grace period `0`, and the pod UID as the delete precondition.
     This proves that every attempt of every container in the pod ended.
     Exclude mirror pods: the kubelet can delete a mirror with the same fields while its static pod still runs.
     Use the pod's create record or its owner reference to a ReplicaSet or Job to show that it was an ordinary pod.
     A complete create record for an ordinary pod has no `kubernetes.io/config.mirror` annotation.
   - In the Compute Engine audit log, find the final entry of the virtual machine deletion operation (`operation.last=true`).
     It must report no error and identify by instance ID the virtual machine that ran the pod.
     A deletion that only began proves nothing. A completed deletion covers every attempt on that instance.
   - Find the final Compute Engine audit entry (`operation.last=true`) for deletion of the entire managed instance group (`instanceGroupManagers.delete` or `regionInstanceGroupManagers.delete`). It must report no error.
     Prove that the pod's virtual machine was still a group member at deletion. The complete audit history from group creation through deletion must show no `instanceGroupManagers.abandonInstances` or `regionInstanceGroupManagers.abandonInstances` request naming that instance.
     Alternatively, match the instance ID, not the name, in a membership read at deletion. It must show the instance present without pending removal (`currentAction` is neither `ABANDONING` nor `DELETING`).
     Unless the deletion request set `noGracefulShutdown=true`, check each virtual machine's effective graceful shutdown setting at deletion using the template it actually ran, not the group's current template. If enabled or unknown, require that machine's own completed deletion or another listed record.
     A named-instance deletion request, a resize request, or a Google Kubernetes Engine `DeleteNodePool` request does not count.

   Abandonment leaves a virtual machine running. Abandonment, named-instance deletion, and resize can report `DONE` when work is only scheduled. An abandonment requested before a pod starts can therefore remove its machine later.
   `DeleteNodePool` logs the request, not the later group deletion's completion. Members can run older templates with different graceful shutdown settings.
   A member can keep running during graceful shutdown, and Compute Engine does not specify whether group completion waits for it. Completed group deletion deletes every machine still in the group. Once all these checks pass, it proves that every container attempt on those machines has ended.

   A pod delete by any other identity, including a person, the pod garbage collector or a controller, is a deletion request for this check, not proof.
   A pod that turned not ready, an endpoint removed, a deletion requested, a registry row expired or pruned, zero scans of the index and time elapsed are none of them that proof: a process whose registry heartbeat fails can go on serving (`processes.Registration`), and an idle one scans nothing.
   Do not use a stored pod phase of `Succeeded` in another client's response as proof: it shows what the API server held, not who set the phase or when the containers exited, and a privileged writer can set the phase without runtime evidence.
   Unknown or contradictory state stops the release.

3. While the release rolls out, no controller template or rollback target names a build before the reader release.

### Retire the narrow Inbox indexes

**`user_threads_unread` and `user_threads_dismissed` are retired.**
The migrations that created them, [`0095`](migrations/0095_user_threads.up.sql) and [`20261105093503`](migrations/20261105093503_user_threads_dismissed.up.sql), stay unchanged.
The store lists both names in [`retiredIndexes`](retired_indexes.go) and drops them concurrently in the background once it serves.
The Mark all read and filtered restore plan tests require the covering indexes.

Deploy the retiring release in this order:

1. On the primary, confirm that `user_threads_unread_covering` and `user_threads_dismissed_covering` are valid, ready and live in `pg_index`.
   Check that `pg_get_indexdef` returns the exact definitions below. They are the `replacementDefinition` values in [`retired_indexes.go`](retired_indexes.go) with the index names filled in.

   ```text
   CREATE INDEX user_threads_unread_covering ON public.user_threads USING btree (login, replied_at DESC, thread_id DESC) INCLUDE (project_key, issue_key, artifact_id) WHERE unread
   CREATE INDEX user_threads_dismissed_covering ON public.user_threads USING btree (login, dismissed_at DESC, thread_id DESC) INCLUDE (project_key, issue_key, artifact_id) WHERE (dismissed_at IS NOT NULL)
   ```

   Use the [shared scope and process-exit evidence](#index-retirement-evidence-scope) to confirm that every process whose build lacks `c964b742` has stopped.
   `legion-envoy` 40.53.0 is the first release that includes that commit.
   No controller template or rollback target may name one of those builds.

2. Roll out the retiring release and let the store drop the narrow indexes.

3. On the primary, check that both narrow indexes are absent and both covering indexes still have the expected definitions and are valid, ready and live.

A physical streaming replica replays the primary's write-ahead log in order.
It replays each covering index build before the corresponding narrow index drop, so no separate replica step is needed.

A rollback to a release that serves from the covering indexes does not require rebuilding either narrow index.
The down files of `20261221100612` and `20261221120305`, which drop the covering indexes, serve only a rollback below the rollback floor, which is not supported.

## Repacking search_items after a bm25 index build

pg_textsearch 1.5.1 can omit a term from a multi-word score after building over HOT-updated rows and later merging segments.
Its build records a HOT row under the chain root, whose position can put documents out of the CTID order the merge assumes.
An update of unindexed columns can create such a chain when the page has room; below 1.7.0, `REINDEX` reads the same heap and is not the repair.
Such an update can harm each later bm25 build over the same heap, not an index that exists, and a spill or a merge alone never brings the defect back.
Version 1.7.0 of the library stops new damage and repairs no index already damaged, so from it on the repair is a `REINDEX`; `SHOW pg_textsearch.library_version` answers the version that the server has loaded, which can be newer than the catalog's `extversion`.
Set `statement_timeout` to 0 in the session that runs a `REINDEX`, because the default of the server's role (`RoleStatementTimeout`) ends a long one.
Single-word scores and the scores that a search computes from text stay right.
Treat `dispatch: built a bm25 index over rows of search_items; until search_items is repacked, a segment merge can leave a query word out of some rows' multi-word scores`, from a build on a library older than 1.7.0, as a request to repack, unless `SHOW pg_textsearch.library_version` answers 1.7.0 or later, and including when it is logged as the process leaves a build running.
Below 1.7.0 the repair is a repack: `pg_repack` copies the rows to a new heap, which has no HOT chains, builds every index there, and swaps the tables.
It takes about as long as every search index build plus the copy.
On a server that offers no `pg_repack`, [rewrite the table with `VACUUM FULL`](#a-server-without-pg_repack).

Before it:

- Allow no other build or large rewrite, and no deploy that changes `search_items`, until repacking ends; pg_repack's lock between its exclusive phases does not prevent all DDL.

- Free disk is at least twice `pg_total_relation_size('search_items')`, read from Cloud Monitoring's disk bytes used against the disk's size: the new copy, and WAL of about its size.

- The login is a superuser or, on Cloud SQL, a member of `cloudsqlsuperuser` and of the role that owns `search_items` (`select tableowner from pg_tables where tablename = 'search_items'`), and itself the role that owns the extension `pg_repack`, where it exists (`select extowner::regrole from pg_extension where extname = 'pg_repack'`).
  After the run, revoke each membership granted for it.

- No index on `search_items` is `INVALID`: from 1.5.2 pg_repack refuses such a table.
  Let `api.RunSearchIndexBuild` finish its build; drop only a leftover that `store.SearchIndexes` does not list.

- The client is the extension's version: pg_repack refuses a client and a library that differ.
  Drop and create again an extension that is older than the server's library.

The command, from a host that reaches the instance, after `create extension if not exists pg_repack` as that login:

```
PGOPTIONS='-c max_parallel_maintenance_workers=0 -c maintenance_work_mem=1GB -c statement_timeout=0 -c idle_in_transaction_session_timeout=0' \
pg_repack --host=<instance> --username=<login> --dbname=<database> --no-superuser-check \
  --table=public.search_items --wait-timeout=10 --no-kill-backend --echo
```

`max_parallel_maintenance_workers=0` keeps the builds serial: pg_textsearch 1.5.1's parallel build has defects of its own with HOT chains and with partial indexes.
pg_repack takes ACCESS EXCLUSIVE briefly during setup, the swap and cleanup, with a weaker lock between phases; ordinary reads and writes can proceed between the exclusive locks.
It applies the writes made during the copy to the new table before the swap, so none of them is lost.
`--no-kill-backend` makes a lock attempt give up after its wait window, or at once while another session waits for ACCESS EXCLUSIVE, instead of cancelling conflicting queries.
A repack that is interrupted before the swap leaves the table's rows and indexes as they were.
If it leaves `repack_trigger`, it continues copying writes to the log table, and another run reports that the trigger already exists.
After confirming no repack is running, `DROP EXTENSION pg_repack CASCADE` then `CREATE EXTENSION pg_repack` removes those leftovers.
Set `lock_timeout = '1s'` for that cleanup and retry rather than queuing every search behind the trigger drop's ACCESS EXCLUSIVE request.

### A server without pg_repack

`VACUUM FULL` writes the live rows to a new heap, which has no HOT chains, and builds every index of the table on it.
It holds ACCESS EXCLUSIVE on `search_items` from its start to its end, so every search of the present and every write of `search_items` waits: run it in a maintenance window, with Dispatch stopped.
First check that no index build left running and no `pg_dump` holds `search_items`, because `VACUUM FULL` waits for them.
It needs free disk for a second copy of the table and its indexes, and for WAL of about that size.
An INVALID index that is not unique needs no drop first, unless its `indislive` is false: `VACUUM FULL` builds it again and leaves it valid.

```
PGOPTIONS='-c max_parallel_maintenance_workers=0 -c maintenance_work_mem=1GB -c statement_timeout=0' \
psql -c 'vacuum full public.search_items'
```

Run it as the login that owns `search_items`: for a login that may not vacuum the table, PostgreSQL only warns and skips it.

## Meaning vectors

Deleting, moving or re-embedding a vector can leave dead HNSW entries until vacuum index cleanup; PostgreSQL filters dead rows, but stale candidates can still reduce recall.
In one measurement with `hnsw.ef_search = 10` and no iterative scan, a walk gave no row at all once the 10 nearest rows were deleted, until a vacuum.
Once index maintenance sets `vacuum_index_cleanup = off` on a partition, a dead entry stays until the partition's graph is rebuilt or vacuumed with `INDEX_CLEANUP ON`.

Before a search arm that reads these graphs counts, ranks or re-ranks a graph hit, it must check the hit against its live table row: the row's owner's current `project_key` (`meaning_vectors_owner`) must be the walked partition's key, its source `embeddings` row must have `embedded_hash = content_hash`, and the arm's existing access and delete rules must admit it.
A row hidden from a reader must change no count and no rank that reader sees.
Continue past rejected stale or hidden candidates, with the live-row checks inside the scan, and test that placing those entries nearest the query leaves results unchanged.
Obtain a person's ruling before shipping an arm that cannot meet that rule.

No search reads `meaning_vectors` yet.
The default partition can hold multiple projects and has no HNSW index; a search routed there must use an exact project-filtered scan.
After a move to another project an owner's vectors stay in the old partition at least until the owner repair, or until a write of their source copies them, so until then an indexed search of the new project does not find them.

`select progress_at from meaning_vectors_fill;` answers when the fill's row last changed, by a batch, a pause or a resume: a resume that measures the database's load over a past hour reads it first, to tell whether that hour can hold the fill's own batches.
`progress_at` records changes of the row alone, not the partitions' first graph builds that run once the fill is done, or that a pause lets finish.
Until the fill first changes after migration `20261221001222`, it holds the time of that migration, which can be later than the last batch.

A fill batch planned against the old partition map can meet an attach of its destination partition and fail with SQLSTATE `23514`, naming the default partition's constraint.
Such a batch rolls back without advancing its cursor and is retried; investigate a recurring `23514` rather than assuming every instance is an attach race.

The fill takes each source owner's advisory key exclusively and locks no row of `embeddings`, because a row lock clears the page's all-frozen mark, and the next aggressive vacuum would have to read the page again.
The triggers that copy a change of `embeddings` take that key in shared mode before they read, so they wait for an uncommitted copy and then remove or replace it; an exclusive key could deadlock a document rewrite with an embedding commit that holds a window's row.
The key is one for each owner and not for each window, because each key takes a place in PostgreSQL's shared lock table.
Write vectors at READ COMMITTED, because a fixed snapshot can miss a copy that the fill committed while the writer waited for the key.

Queue an owner repair for every owner that an attach moves, because a delete planned before the attach can miss the moved copy.
Queue one for every owner that changes project too, because the delete and clear triggers read only the owner's project and the project that the row names.
Keep `force_custom_plan` on the sync and the delete and clear triggers of `embeddings`, because a generic plan locks every partition before it prunes them.
PostgreSQL allows no column list on a trigger with transition tables, so the clear trigger runs after every update of `embeddings` and must return at once when no vector was cleared.

The owner repair relies on the convention that the Dispatch login writes vectors; an operator's manual vector insert under another login is not waited for.

To run the first fill:

1. Read `select done, paused, requires_backup, backup_ref, kind, id from meaning_vectors_fill;`.

2. Take a backup after the deployment, and note its identifier and time.
   Before resuming the production fill, confirm that the shared index maintenance planned for these partitions is in place; Dispatch logs no line that shows it.

3. Record the backup and start the fill in one statement: `update meaning_vectors_fill set backup_ref = '<backup identifier and time>', paused = false;`.
   The table refuses an unpause when it requires a backup and no backup is recorded.

4. Watch the `worker` processes' log lines that hold `meaning vector fill`, replication lag and free storage.
   To pause the paced fill and each partition's first index build, run `update meaning_vectors_fill set paused = true;`.
   A sent concurrent index build runs on, and can still fail.
   Set `paused = false` to resume.
   A pause does not stop the partition and owner-repair passes.

Once a partition's graph exists, a vector copied by a write of its source also inserts into the graph inside that statement, holding the source row's locks until commit.
The queue uses `embedqueue.commitChunkRows` because a 96-row statement took 26.5 s on the loaded random-vector fixture, versus 0.85 s for three rows, and without a graph the whole batch in such chunks took only 0.18 s longer than one statement; the production-count prototype measured about 59 ms per vector.

Index the stored column `embedding_prefix` with no predicate, because other concurrent index builds in the database can wait for one on an expression or with a predicate.
Dispatch builds a partition's graph only where no valid one stands, so do not let a meaning arm read these graphs before a rebuilder exists.
Before shipping it, provide the embeddings cleanup, a 104 GiB database tier and the startup prewarming the cold path needs.
The stored prefix adds 2,052 bytes a row to the 3,076 of the full vector.
The meaning arm's pull request must demonstrate that the cold path meets the search bound, or keep the meaning half answering by keyword when that path would exceed it.
In the one-graph measurement, two fully cold meaning-arm queries took 59.2 and 21.8 seconds after a preceding query hit its 60-second statement timeout; warm runs alone do not establish the bound.

