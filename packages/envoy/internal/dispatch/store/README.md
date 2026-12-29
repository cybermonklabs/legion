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

A failure on the schemas says nothing about the rows, because that test compares rows only where the schemas agree.
A failure that names no pair clears no pair: a third migration, or a later write to a differing table, can keep the replay of a guilty pair from reproducing the whole set's difference.
The replay of a pair can show a clock difference in a column that a later migration drops or rewrites, because the test reads each column of a table that the finished databases hold as it reads it there.
Keep the sequence number of a graph fact in the comparison unless its predicate's history holds only schema values with no source event: a finding's sequence number orders it within its lens.

**A migration that makes a table, a partition or a view gives it a class.**
Add its entry to `RowSecurityClasses` in [`row_security_classes.go`](row_security_classes.go): whose rows it holds, and which row gives each of them its project.
`TestEveryTableIsClassedForRowSecurity` compares the list with the catalog of a migrated database, and joins each table to the parents that its entry names.
`TestTheDatabaseHoldsWhatTheGeneratorRenders` compares each generated function and trigger with the one that a migrated database holds.
The triggers of a table are made from its entry.
After a change of an entry, write them with `go test ./internal/dispatch/store -run '^TestContentRowSecurityMigrationMatchesRegistry$' -update-content-row-security`.
A file that `main` holds stays as it is: the changed function goes into a new migration.

**A row whose source nobody stores is closed, and its save is never refused.**
An entry says in `Required` when a row names a source. Where no such row is stored, the trigger writes the closed mark `!` (`NobodyTarget`), which no reader has among their projects.
The closed mark `!` stands in a row's home key or among its target projects, and nowhere else: a row with `!` as its home has no owner and no parties, and neither `owner`, `parties` nor `target_parties` ever holds it.
`copied_project_keys` holds it only where the server wrote it, into a copy that nothing can work out again, as that of a Going run, request or plan. No trigger removes such a mark.
A trigger never copies the mark from a source, because the copy would keep it after the source has come. The copy stays unfinished instead, and the next trigger that runs for the row reads the source again.
A source that is stored and has no keys yet gives no mark: the row waits for its keys.
Set `Late` on an edge where a save can write the row before its source: the insert of the source then replaces the mark.

**Keys that the key fill gives are never decided from a row that is not there yet.**
In a table with `Writer`, an entry that names no project takes the project of a session: of the agent that wrote it, of the agent that a message goes to, or of the agent whose conversation a file is put into. A delivery also takes the project of the agent that wrote its error text (`awaitedErrorAuthorStep`). While that session has no row in `agent_sessions`, or a row without a project, the entry keeps no keys, and what its trigger found out about the recipient is not kept either (`awaitedSessionStep`).
The key fill makes the rows of the sessions and gives them their projects before it begins the entry's table. From that beginning on (`key_fills.started_at` of the table) a session without a project is known to have none, and the entry belongs to its writer alone.
A function that reads `agent_sessions` needs an entry in `sessionEntries` (`row_security_awaited_session_test.go`), or a reason why the lack of a row decides nothing.

**A transaction that deletes a row after the rows below it takes that row for itself first.**
A trigger shares the row that it takes keys from (`for key share`). That conflicts with the delete of the row and with a change of a unique key of it, and with no other update.
The removal of a document (`api/artifact_removal.go`) is the one place that deletes in this order.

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

Before cutting a baseline, run `baseline inventory` (`cmd/baseline`) on each deployed database's `schema_migrations`, and cut no higher than the highest cut eligible on all of them.
Cut the next baseline before a cold migration of the whole set passes `coldMigrationBound` (`cmd/coldmigration/cold_migration_time_test.go`), because each cold start of the store's tests pays for that work.
Preserve the replayed files' index-build order because PostgreSQL breaks equal-cost plan ties in index OID order.
`baseline prove` does not compare the order of an upgraded database's indexes, because an upgraded database builds a late migration of a lower version after those of higher versions; so a plan test on a fresh database does not settle which of two equal-cost indexes an upgraded one picks.
Keep the baseline's recomputing `UPDATE`s after index creation and before triggers: a HOT-updated row can give a later index `indcheckxmin`, excluding it from plans while an older transaction ID exists anywhere on the server, and the triggers must not fire on the recomputation.
If a run commits its baseline but fails or stops before finishing the subsequent vacuums, rerunning migration does not repeat them because the versions are already recorded.
With `statement_timeout` at 0, run `VACUUM (INDEX_CLEANUP ON) <table>` for each rewritten table whose vacuum did not finish, for this baseline of `embeddings_rate_limit`, `graph_nodes`, `graph_tuples` and `search_items_fill`: the run stops at its first failure and names only that table; pruning alone cannot free dead items, and a plain `VACUUM` can skip index cleanup while they sit on fewer than 2% of the table's pages.
PostgreSQL sets no page all-visible while it holds a dead item, so until that vacuum the table's index-only scans also read the heap.

The files the baseline names stay in the set, unchanged, and the edit rule holds them and the baseline as any landed file.
`cmd/baseline` makes each cut and proves it: `baseline inventory` judges a deployed database's `schema_migrations` against the set and names the highest eligible cut, `baseline cut` builds a baseline from a replay of a commit's files through the cut, and `baseline prove` compares a database built from each baseline with one its source commit's whole set built.
`baseline_prove_test` runs in the full suite.
For the Bazel proof, repository loading fetches the pinned history and verifies both archives and their Go dependencies.
An offline build action compiles the historical drivers.
The test runs these binaries against its own PostgreSQL server.
The cut builds each table's indexes in the order the files built them, since the planner reads them in that order and keeps the first of two plans of equal cost, and the history proof compares that order too.

Repeat an idempotent data repair after boot on an appropriate write or background path because an older build serving during a roll can undo a boot-time repair.
Keep `api.RunIssueAskRepair` off read paths because it can write documents; its leased passes repair older builds' close and reopen writes.
During a roll, such a write can stay unrepaired for `api.IssueAskRepairInterval` and one pass or more; meanwhile the Inbox and the list of open asks across issues still list no open ask of a closed issue as an ask, though a reader's Reply thread on it stays, and the issue's own ask list shows them.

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
It allows that lock to a migration that `testdata/lock_form_migrations.txt` names, which it runs beside a holder of each table that the migration locks.
It refuses such a migration that leaves a table as it was: Postgres takes the lock of `add column if not exists` before it looks for the column.
Such a migration that locks one table or view sets `lock_timeout` to at most 3 s first, because every later request for the table queues behind its wait.
One that locks several never waits: behind `set local lock_timeout` it opens with `lock table … nowait` for all of them, one statement for each mode, and the runner tries again after a refusal.
A partitioned table counts as several, and `lock table` on the parent takes its partitions.
A migration that stops the reads of a table in `busy_tables.txt` locks no other table, since those tables are seldom free together.
Many functions go into a file of their own ahead of the one that installs their triggers, as `20261225193611` and `20261225193612` do, since a function locks no table and would keep the tables locked while it is made.
That file only adds functions: one that a trigger calls already changes in the file that holds the locks.
The tables of `contentStampedAlone` get their triggers in a file each, from `20261225193620` on, since their writers seldom leave them free at one moment.
In the release of that code, do not drop or rename a table or column, change a column type in place, or tighten a constraint that a running build can violate.

- Add a `NOT NULL` column with a default and have the release that ships it write the column on every insert.
  A constant default does not rewrite the table.
  A later release can remove the default once every running build supplies the column.

- Give a new column a name that no other table has if the previous build joins the two tables and writes that name with no table in front.
  Postgres refuses such a statement as ambiguous (SQLSTATE `42702`), and in a sub-select the name can silently read the new column instead of the outer query's.
  A search for the name does not show this, because the join is often a constant of another file.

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
On an empty database that file runs before the removal and passes, but in production it runs after the removal and fails.

The lint and the runner's bounds do not check whether the previous build's queries still answer against the new schema, so the author must; the `twobuild` tests in `cmd/dispatch` boot and exercise the previous release on the migrated schema where `DISPATCH_PREVIOUS_BUILD` is set, and skip without it.
During a roll the old build's connections may still hold locks that the new build needs, so `pgmigrate.LockTimeout` can fail a step-off boot that would succeed against an idle database after `Recreate` stopped the old pods; a migrate run meets those locks under either strategy, since its Job runs before the Deployment changes.
With the step off, a release's required migrations and release passes, lock waits and retries included, must end within the app container's startup probe (`dispatchAppStartupPeriodSeconds` and `dispatchAppStartupFailures` in [`infra/gcp/dispatch_kube.go`](../../../infra/gcp/dispatch_kube.go)): the runner does not enforce it, and the kubelet restarts a container that outlasts it.
With the step on, the migrate Job's deadline bounds the run instead, but not a statement that PostgreSQL already runs.
Kubernetes marks a rollout as failed at the Deployment's progress deadline but takes no other action, so a migration, build or drop can still be running after that mark.

A read-only token can carry a cut, the past time that its reads answer as of (`internal/dispatch/asof`).
Under a cut the pool refuses each connection that it hands out and each copy, because a connection sends statements that nothing binds, and a copy writes: the pool asks its decorators first (`Conn.CheckContext`), and the cut decorator answers `asof.RefusedAtCutError`.
`Acquire`, `AcquireFunc`, `ReadSnapshot` on the system pool, `Listener`, `Dedicated`, `CopyFrom`, `BeginTx` with a begin query of the caller's own (`pgx.TxOptions.BeginQuery`, which sets its own access mode) and a transaction's `CopyFrom` and `Prepare` return that error, a transaction's `Conn` and `LargeObjects` panic with it, and `AcquireAllIdle` takes no connection.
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
The cutover grants a table only where it stands, so a release that first drops a table does not stop it.
A rollback that runs the down files of `20261224090108_issue_folds` and `20261224163837_issues_never_appended` must also delete the `schema_migrations` row of `20261226015608`: that migration grants the columns of both tables, each of its grants can be repeated, and while its row stays the next deploy makes the tables unreadable to the role.

A deployed database also keeps each column that only an earlier text of an edited migration made, and a fresh database never shows it: grant it where it stands, and add it to `readerColumnsOfReplacedTexts` and to the deployed-late case that adds those columns.

Use a UTF8 database whose `lower()` and `upper()` fold ASCII letters as collation `"C"` does, so pull-request attribution agrees across its comparisons.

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
A fresh database and a deployed one end with the same access, except where a migration with a lower number than `20261224052013` merges after it: a deployed database runs it after the cutover, and the columns it adds stay unreadable there until a later migration grants them.
The cutover grants a table only where it stands, so a release that first drops a table does not stop it. A column needs its own check in the cutover only where a migration with a higher number that drops it merges before the cutover does.
A rollback that runs the down files of `20261224090108_issue_folds` and `20261224163837_issues_never_appended` also deletes the `schema_migrations` row of `20261226015608`: that migration grants the columns of both tables, each of its grants can be repeated, and while its row stays the next deploy makes the tables unreadable to the role.

See [migration `20261130131125`](migrations/20261130131125_pull_request_texts.up.sql) for the database encoding and collation requirements.

**A request runs as `dispatch_app` under the viewer its context carries.**
`Open` opens the system pool, which runs as the login that owns the tables, so no policy holds it.
`OpenRequestPool` opens a request pool beside it, once the migrations have made the role.
The two divide the connections of `DISPATCH_POOL_SIZE_SHARED` (`divideShared`), so a deployment counts one shared pool.
A process with the role `api` or `rooms` gives the system pool 13 of the default 51, and the same share of another size.
A process with the role `worker` alone does only the server's own work, so its request pool keeps two connections and the system pool has the rest.
That process opens the request pool all the same, so its start checks the role too, and nothing in it can answer a reader from the owner's pool.
It refuses, and the server does not start, unless that role is `dispatch_app`, no superuser, cannot bypass row security, cannot create or administer roles, cannot replicate, holds no server-file or program role, cannot `CREATE` in schema `public`, has no direct or inherited ownership of any relation or function in schema `public`, and holds no `TRUNCATE`, `TRIGGER` or `REFERENCES` privilege on a row-secured relation in schema `public`.
On a deployment whose service login is `NOCREATEROLE`, a database administrator creates `dispatch_app` and `dispatch_row_limited` and grants `dispatch_app` to the service login (`WITH SET TRUE, INHERIT FALSE`) before migrations and startup.
Each connection of the request pool starts as `dispatch_app`, and each transaction sets the role again, so a reset of a connection gives no request the owner's rights.

Each transaction carries the viewer in the five `dispatch.viewer_*` settings, which end with it, and a policy reads them through the `dispatch_viewer_*` functions (migration `20261225163001_viewer_functions`).
`dispatch_viewer_projects()` answers the installed projects, and for an open viewer every project of the statement's snapshot while privacy is not active in it.
That is the condition under which the server skips its own hidden-row checks (`access.SeesEveryRow`), so a project made after a request read its grants hides nothing from it.
A policy or an owner-run function reads `dispatch_viewer_projects()` in a subquery, `project_key in (select unnest((select dispatch_viewer_projects())))`, which Postgres runs once for each place in a statement that reads the table, and keeps as a hash table.
Without the inner `select`, the planner also runs the function while it plans, to guess how many rows `unnest` gives.
`= any((select dispatch_viewer_projects())::text[])` also runs it once there, but compares each row with each project of the list in turn, so a read of the whole table takes time with the number of rows times the number of projects.

`dispatch_privacy_active()` answers whether privacy is active: a project is private, or some project's newest row of `project_privacy_preparations` is `preparing` or `committed`.
The grant read (`access.VisibleProjectsSQL`) calls it too, so from the start of a preparation every new request hides rows and reads a stored event's values as the owner, before any project turns private.
Both functions read `projects` as their owner: a policy on `projects` can call them, and such a policy cannot hide from `dispatch_app` the private project that `dispatch_privacy_active()` looks for.

`Query`, `QueryRow`, `Exec` and `SendBatch` each run in a transaction of their own, with settings in the statement's round trip; an explicit repeatable-read transaction also resolves its authoritative grants and installs the fresh settings before returning.
A statement whose arguments name an execution mode or a result format takes two more, since pgx puts neither in a batch.
A context with no viewer is refused before any SQL (`ErrNoViewer`).
A context marked as the server's own work (`WithSystemWork`) runs its statements on the system pool.
The request pool hands out no connection, copy or separate pool, since a statement on one would run outside the viewer.
It opens under the system pool's decorators, and the transaction that a read at a past time runs in (`Conn.BeginRead`) takes the viewer and the role as every other statement does.
A caller that holds a connection of either pool is refused one of the other.

**Every repeatable-read request transaction resolves its viewer inside that snapshot.**
`WithTransactionViewerSource` registers a callback that `BeginTx` invokes inside the opened repeatable-read transaction, before handing the transaction to the caller.
The callback resolves authoritative grants on that transaction, restores `dispatch_app` and returns the transaction's fresh raw viewer and context (`TransactionContext`); any grant or setting error rolls back the transaction before `BeginTx` returns.
`ReadSnapshot` opens the same way on a request pool, so it sends its first batch after the viewer is installed, in a round trip of its own.
`SetViewer` replaces all five `dispatch.viewer_*` settings on an already-open transaction without changing its role.
Ordinary reads and repeatable-read content snapshots install raw viewer projects only.
An existing project-listed write admitted by the project check retains its temporary listed-project hold inside its read-committed write transaction, not on standalone statements or content snapshots.
So a check that such a write makes before that transaction reads `issues` inside a transaction of its own, which `readIssueWritePreflight` (`api/issue_patch_rank.go`) opens for most of them: a pooled statement would find no row in the held project, and the admitted write would answer as for a missing issue.

**A policy also changes which index a request can search.**
Postgres tests a condition ahead of the policy only where it knows that the condition cannot disclose a hidden row, and only such a condition can search an index.
Such a condition uses a leakproof operator, as `=` on text is, and compares the column with another column, a parameter or a value that is already computed.
`issues.key = coalesce(a.issue_key, b.issue_key)` and `issues.key = payload->>'issue'` are not such conditions, so they search no index and can read every issue: compute the value first, in a subquery with `offset 0`, and compare the column with that.
A text match (`search @@ query`) is not leakproof in any form, so a request finds issues by text through `dispatch_issue_search_keys()` (migration `20261225194953_issue_search_function`), which searches as the owner and returns only the keys of issues the viewer can read.

**A function that a request's statement or a policy calls says whether it is `parallel safe`.**
Postgres takes a function with no parallel word as unsafe, and then runs no part of a statement that calls it in parallel.
A function is safe where it and each function it calls only read; `stable` does not say so.

Row-level security on `issues` (migration `20261225194950_issue_row_security`) is enabled without `FORCE`, with one policy admitting `dispatch_app` only to projects returned by `dispatch_viewer_projects()`, whose first condition spares an open viewer the look into that list while privacy is not active, and one compatibility policy (`not (select dispatch_request_role())`) preserving non-request logins.
`dispatch_request_role()` also reads `session_user`, because a function that runs as its owner sees neither `current_user` nor the `role` setting of a connection that logged in as `dispatch_app`.

**A request reads or writes as the tables' owner only under a rule that its route declares.**
Some statements of a request must reach rows that its caller does not see, such as the check that a new parent link makes no cycle or global board-rank placement.
`AsOwnerIn`, `QueueAsOwner` and `AsOwner` run them as the owner inside the request's transaction and then give it back to `dispatch_app`; a transaction they cannot give back is rolled back.
Each names an `OwnerRule`, whose comment gives the reason, and a rule that the route's declaration does not list is refused as it runs (`ErrOwnerRuleNotDeclared`).
An instrumented read decorator implements `OwnerReadProvider`, delegating to its underlying reader while preserving its counters, bounds and error injection around the authorized reader.
The answer of the request names nothing of a hidden row that it reached this way.
Raw inheritance traversal is not executable by `dispatch_app`.
Its request-readable counterpart, `dispatch_issue_inherited_values`, accepts only currently readable subjects and returns permitted derived values, never the hidden ancestor rowset.
The request pool holds each statement that calls it to `OwnerReadsIssueInheritance`, and a read at a cut gives it the cut through `asof.CutArgument`.

**A view reads as its caller, and an owner-run function is closed to `PUBLIC`.**
A view without `security_invoker` reads its tables as its owner, past every policy, so each view sets it, also one that a later migration replaces.
A `security definer` function reads past every policy too, and Postgres lets `PUBLIC` run each new function.
So a migration that makes one revokes `EXECUTE` from `PUBLIC`, grants it only where required (`dispatch_app`), and pins `search_path` to `pg_catalog, public, pg_temp`.

**Copied approvals retain the review's carried version.**
Migration `20261210180602_asks_fill_approved_carries_version` fills a missing `approval.approved.carries_version` from the one matching approved review.
It backfills existing requests and fills older builds' later writes, without overwriting an explicit member or rewriting events.
[The migration's header](migrations/20261210180602_asks_fill_approved_carries_version.up.sql) describes the match, refusals, locks and rollback.

**A migration that drops a table or column the session rule functions read, or retypes such a column, changes them around it.**
`session_clause_visible` and `session_content_visible` have SQL-standard bodies (`begin atomic … end`), which PostgreSQL stores parsed, binding each name once when a migration creates them (`20261212064519_rule_functions_standard_bodies`).
So PostgreSQL records their dependence on each table and column they read, and refuses to drop such a table or column, or to retype such a column, while they depend on it; a body that still reads it records the dependence again.
A `DROP … CASCADE` of such a table or column drops each function that reads it.
A migration that drops such a table or column first replaces the functions with bodies that do not read it.
One that retypes such a column drops the functions, or replaces them with bodies that do not read it, before the type change, and creates them again after it, in the same migration.

**`issue_last_event` holds the id of each issue's newest event.**
Migration `20261203094524_issue_last_event` creates the table: one row for each issue that has an event, and no row for an issue with none.
A row holds the issue's `key`, its primary key, which references `issues (key)` `on delete cascade`, so the row goes with its issue; the issue's `project_key`, which never changes; and `last_event_id`, the largest `events.id` of the issue's events.
The `/api/v2` issue list's `changed_after=` reads the issues changed after a cursor in the order of that id, and each `/api/v2` issue-list item carries it as `last_event_id`, so neither reads the event log.
The migration also creates the table's two indexes, `issue_last_event_last_event_id` on `(last_event_id, key)` and `issue_last_event_project_last_event_id` on `(project_key, last_event_id, key)`: the issues that have an event, in the order `changed_after=` reads them, across every project and within one.
The table is new and holds no row, so each index is a plain `create index` in the migration's transaction, which reads no row.
The foreign key takes `SHARE ROW EXCLUSIVE` on `issues` for the migration's short transaction, so a write of an issue waits for it, under `pgmigrate.LockTimeout`'s five seconds a try.

`issues` carries no `last_event_id`, so every write of `issues` stays as it was before the table.
The event append's update of `issues` (`events.Broker.QueueAppendWithLogins`) writes only `last_seq`, `last_event_at`, `last_event_at_seq` and `updated_at`, which no index of `issues` covers, so Postgres can make it a heap-only (HOT) update, which adds no entry to any index of `issues`.
An indexed `last_event_id` on `issues` made every append write into every index of `issues`, the search index among them.
In four load runs with one seed, one request mix and a 10-minute window, that column took the heap-only share of the updates of `issues` from 72.74% and 73.08% to 38.63% and 38.66%, and the WAL records from about 7.1 million to about 10.2 million.
`issue_last_event` takes the index writes of each append onto its own three small indexes: its primary key and its two indexes on `last_event_id`.
The append's upsert changes `last_event_id`, which those two indexes cover, so it is never heap-only: it writes an entry into each of the three, as a first insert does.

Migration `20261203094525_events_issue_last_event` creates three functions and three statement triggers on `events`, which keep `issue_last_event` for an insert, a delete and a truncate of `events`.
No trigger covers an update of `events.issue_key`, which would move an event to another issue, and the delete trigger takes no lock of the issue, so a delete that races an append of the same issue can leave the row below the issue's newest event.
No production statement updates `events.issue_key` or deletes an event.
The `after insert` trigger (`referencing new table as appended`) writes, for each issue the statement inserted events of, the largest id it inserted for that issue, only where the issue has no row or a lower id.
Where the issue has no row yet, it reads the events above the inserted id too, so an insert of a lower explicit id never leaves the row below an existing event.
An issue can have hundreds of thousands of events, and an append holds the issue's row while the trigger runs, so the trigger never reads them by the issue: it walks the primary key of `events` from the newest event down to the lowest id it needs, once for the whole statement.
The planner does not know that lowest id and would read the whole table where its rows lie far from the order of their ids, so the function runs with `enable_seqscan` off.
The `after delete` trigger (`referencing old table as removed`) reads again the largest remaining event id of each issue the statement deleted events of, writes it where it moved, and deletes the issue's row where no event remains, so a delete of an issue's newest event moves the row to the event before it, or removes the row.
The `after truncate` trigger deletes every row, so a reset of the event log (`truncate events restart identity cascade`) leaves no id above the new events.
Each project key a trigger writes is the issue's own, which it reads from `issues` by the issue's key.
The `after delete` trigger reads an issue's largest event id grouped by `issue_key`, which turns off the planner's min/max rewrite, whose backward scan of the primary key of `events` would pass every newer event of other issues.
They are triggers, rather than a write in the event append alone, because a process of an earlier release over this schema, a `COPY` with explicit ids and a test that seeds events with a bare insert all write events without that code.
The event append writes the table too, in the statement that inserts the event: it upserts the issue's row under the key and project key that its `update issues` returns, so the insert trigger finds the row current after the insert and writes nothing.
The migration's only statements are its functions and its triggers on `events`, and none of them reads a row of `events`.
`create trigger` takes `SHARE ROW EXCLUSIVE` on `events`, which waits for every transaction that has inserted an event and holds new inserts back while it waits, under `pgmigrate.LockTimeout`'s five seconds a try.

The fill of `issue_last_event` for the events stored before `20261203094525`'s triggers is `store.FillIssueLastEventIDs`, which the release pass `issue-last-event-fill` runs after the migrations, in `envoy-dispatch migrate` or before a server with the migrate step off listens (`../../../cmd/dispatch/release_passes.go`), not a migration.
Every new build runs the pass, so the fill first asks whether any issue with an event has no row, with one index probe of `events` for each issue without one, and ends there when none has.
Otherwise it reads `events` once, from the newest id down, at most `store.IssueLastEventIDFillEvents` (20,000) events to a statement, so the first id it meets for an issue is the issue's largest, and it leaves out each issue that has a row.
It locks no issue while it reads: the release before serves meanwhile, and a write of an issue waits for whoever holds the issue's row.
It counts events rather than issues, since one issue can have tens of thousands of events, and rather than ids, which can have gaps of any width: so no statement comes near the role's 30-second `statement_timeout` on a cold disk.
Each write is one statement and one transaction that locks up to `store.IssueLastEventIDFillBatch` (100) issues, `for no key update skip locked`, reads their project keys under that lock and upserts their rows under the triggers' guard, so a newer id that an append wrote since the read stays.
The fill keeps the id it met for an issue that another transaction held, since an older range offers a lower one, and offers it again with each later write; an issue deleted since the read is let go.
Once every event is read, it waits for the issues still held, from 100 ms doubling to 2 s, and it fails once none of them was let go for 5 minutes.
A fill that stops halfway keeps the rows it wrote, and the next one starts again from the newest event.
The fill logs its progress every 30 seconds, its wait for held issues included, and the total, and the pass records its end for this build in `release_pass_receipts`, which readiness reads.
A failure fails the pass, and with it `migrate` (exit 1) or the step-off start (`slog.Error`, then exit 1): a process that served `changed_after=` over an unfilled table would leave out every earlier issue that has no row.

Production runs two replicas under `strategy: RollingUpdate`, so the release before serves while this release's migrations and fill run, beside this release for the length of the rollout, and alone after a rollback ([Two builds at once](../../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once)).
That release neither reads nor writes `issue_last_event`, which changes no column of `issues`, and `20261203094525`'s insert trigger keeps the table for every event either build inserts, so the table stays right while the two builds write beside each other, and `changed_after=` reads the earlier release's changes too.

**Two indexes hold the `/api/v2` issue list's order.**
Migration `20261204123440_issues_list_order` builds `issues_list_order` on `issues`, keyed by the `case` that `issueStatusOrderSQL()` writes from `model.IssueStatuses`, then `rank`, `created_at` and `key`, with `include (project_key, status, parent_key)`, so the page across every project (`GET /api/v2/issues`) reads its keys in `issueListOrder` through it and answers the reader's access, a `status` filter and the Board's `roots=true` from the index alone: `roots=true` takes a parent's project from its key, which no write changes (the `issuecolumns` rule).
Migration `20261204123441_issues_project_list_order` builds `issues_project_list_order` on `issues`, keyed by `project_key`, then the same `case`, `rank`, `created_at` and `key`, with `include (status, parent_key)`, for the page of one project (`GET /api/v2/projects/{key}/issues`).
`TestTheListOrderIndexesHoldTheListOrder` in `internal/dispatch/api` fails where an index's expression and the listing's `order by` differ, so a status added to `model.IssueStatuses` comes with a migration that builds both again.
Each is built `concurrently` (`-- pgmigrate:non-transactional`), which takes `SHARE UPDATE EXCLUSIVE` on `issues`, and covers no column the event append writes, so the append's update of `issues` can stay heap-only: an earlier index covers each of their columns but `created_at`, which no update of an issue changes.
Neither holds `title` or `claimed_by`: a btree index row holds at most 2,704 bytes, a title may hold 1,000 characters of 4 bytes each, and `claimed_by` holds the claiming session's origin as its request sent it, so either in an index could make a valid create, rename or claim fail.

**The Board's `q=`, `claim=` and `unread=true` keep main's answers at less cost.**
`q=` keeps main's text, a substring of the key or the title after `lower(… collate "und-x-icu")`, and reads it from `issue_folds`, which migration `20261224090108_issue_folds` creates and fills in one transaction with its triggers.
The table holds one row for each issue: its `key`, its `project_key`, and its key and title folded by `issue_fold`, which folds a value whose bytes are all ASCII with `lower(… collate "C")`, the same string for ASCII, and the rest with ICU's fold.
Row triggers on `issues`, `enable always`, keep it for an insert, a delete and an update whose key, title or project changed, and a statement trigger empties it after a truncate, so the append, which writes `last_seq` alone, and an update that leaves those columns as they were write no row of it (`TestIssueFoldsHoldEveryIssuesReadTimeFoldThroughEachWrite`).
A `q=` read scans that narrow table under the projects it names and its reader's project clause, and the page walks the list-order index and probes the keys it matched, where it read every issue's key and title from the heap.
The stored fold is ICU's at the time of the write, and an upgrade of the ICU library the database server links can move it, as it can move the order of an ICU-collated index.
So where `pg_collation_actual_version` of `und-x-icu` differs from its recorded `collversion`, the maintenance that rebuilds the ICU-collated indexes also folds the rows again, in one transaction that first takes `lock table issues in share mode`: `begin; lock table issues in share mode; update issue_folds f set key_folded = issue_fold(i.key), title_folded = issue_fold(i.title) from issues i where i.key = f.key and (f.key_folded, f.title_folded) is distinct from (issue_fold(i.key), issue_fold(i.title)); commit;`.
Without the lock, a rename that commits while the update waits on the row its trigger locked leaves the update rechecking the new `issue_folds` row against the `issues` row it read first, so it writes the old title's fold back.
The lock holds every write of `issues`, the event append's among them, for the update's time, which a fill of 164,710 issues took about a second.
Migration `20261224025203_issues_claimed` builds `issues_claimed` on `issues (key) where claimed_by is not null`, concurrently: `claim=unclaimed` and `claim=takeable` walk the list-order index and leave out the claimed issues the filter refuses, read through it, where they read every issue's claim from the heap.
Its predicate reads `claimed_by`, so a claim, a release and a takeover are no longer heap-only; the append writes no column it reads.
`unread=true` walks the list-order index and leaves out the issues its reader's marks in `user_issue_state` say are read, reading each marked issue's `last_seq` by its key, and the issues at `last_seq` 0, which main's text answers unread to no reader, marked or not.
It reads those from `issues_never_appended`, which migration `20261224163837_issues_never_appended` creates and fills in one transaction with its triggers: one row for each issue whose `last_seq` is 0, kept by `ENABLE ALWAYS` row triggers on `issues` after an insert at 0, an update whose key changed or whose `last_seq` left or reached 0, and a delete at 0, and emptied after a truncate (`TestIssuesNeverAppendedHoldEveryIssueAtLastSeqZeroThroughEachWrite`).
The API create inserts an issue at 0 and appends its `issue.created` in the same transaction, so each create writes one row and deletes it before the commit, and a later append, whose `last_seq` goes from one value above 0 to another, runs no trigger function; seeds, fixtures and the card measurement's corpus insert issues with no event, which stay at 0.
No index of `issues` covers `last_seq`, in a key, an include or a predicate, since every event append writes it.

**One partial index finds the issues under a hidden parent.**
Migration `20261224142603_issues_cross_parents` builds `issues_cross_parents` on `issues (parent_key) include (key, project_key) where split_part(parent_key, '-', 1) <> project_key`, concurrently: every issue whose parent is in another project, the parent's project taken from its key, which no write changes.
The `/api/v2` list's cut of inherited `advances` starts at a reader's cut roots (`v2_cut_roots`), the issues it may read under a parent it may not, and such a parent is in a project the reader may not see, so it is in another project than the child: the cut reads this index alone, by an index-only scan, and tests each row's project and its parent's against the reader's project clause, where it probed the children of every issue of the projects the reader may not see.

**The database guards the key prefix that these reads use.**
Migration `20261225135946_issues_key_has_project_prefix` holds that rule; its header describes the trigger, the stored-row check and their locks.

**`issues` carries its own autovacuum settings.**
Migration `20261221144802_issues_autovacuum` sets `autovacuum_vacuum_scale_factor = 0` and `autovacuum_vacuum_threshold = 100` on `issues`, so autovacuum vacuums the table once 100 of its rows are dead, whatever its size.
The list-order indexes serve a page by an index-only scan, which reads an entry's heap page wherever the visibility map does not mark that page all-visible.
The append's heap-only updates clear each page's all-visible bit, which a vacuum sets again, while page pruning keeps the dead rows far below autovacuum's default trigger, 50 plus a fifth of the rows, so with the defaults autovacuum never runs on `issues`.
Once 25% to 30% of the pages are not all-visible, the planner leaves both indexes for a sequential scan and a sort: the page of every project took 723 ms at 175,020 issues with 49.8% of the pages not all-visible, against 160 ms at 0%.
The `alter table … set` takes `SHARE UPDATE EXCLUSIVE` on `issues`, which no read or write of an issue waits on, and writes the table's `pg_class` row alone.

**`priority_members_recompute` reads the `advances` facts of the issues its climb reaches, and of no other.**
Migration `20261214010117_priority_members_recompute_ancestors` replaces the function's body so that `seeds` reads the facts of each ancestor by its key, in a lateral subquery over `priority_tuples_current` with `from_id` in the index condition, and what a call reads does not grow with the facts the deployment holds.
The bodies before it, `20261203101732`'s, `20261206010100`'s and `20261206095642`'s, named the ancestors as `t.from_id in (select ancestor_key from ancestors)`, which the planner answered, on tables without statistics, with a hash semi-join over every `advances` fact of the database, so each write whose trigger called the function paid at its commit for every fact the deployment holds.
The rest of the body is `20261206095642`'s, byte for byte, so it writes the same rows and the same fields as the body it replaces, and a rollback to the release before leaves it in place.
It is a `set` and a `create or replace function` of the same signature, which lock no existing table (`TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables`).

**A read at a past time binds each statement to the cut.**
Package `internal/dispatch/asof` reads Dispatch as it stood at a past time, the cut.
A route that answers `as_of` runs its present statements under a context that carries the cut (`asof.WithCut`).
`Pool` sends each statement through its `Conn`: the pgx pools that it holds, under each decorator that it was opened with (`WithDecorator`, `NewPool`).
The cut decorator is package `asof`'s (`asof.Decorate`): `asof` imports `store`, and `store` imports no `asof`.
`cmd/dispatch` opens the pool that it serves from with it (`openServerStore`), and a package whose tests read at a cut hands it to `storetest` (`SetDefaultDecorators`); a pool opened with no decorator sends a statement under a cut as the caller wrote it.
Under a context that carries a cut the decorator binds each statement before it sends it (`asof.Bind`): a statement of `Query`, `QueryRow`, `Exec` or `SendBatch`, and each statement of a transaction that `Begin` or `BeginTx` opens and of its savepoints.
`Bind` puts the shadow of each shadowed table that the statement names in front of the statement, as a `WITH <table> AS NOT MATERIALIZED (…)` member of the same name.
PostgreSQL resolves the table's name to that member before the table, so the statement reads the table as it stood at the cut.
So a read at a cut runs the filters, the joins, the order and the pages of the read at the present.
`Bind` reads the statement's tokens through `pgmigrate.Tokens`, a transcription of PostgreSQL's lexer (`scan.l`), and refuses a text that this lexer refuses.
The reader's driver asks at each byte only the rules that can match there, and gives the tokens of a driver that asks every rule (`TestFastDriverMatchesReferenceOnEveryMigrationAndBindStatement`, `internal/pgmigrate/README.md`).
A shadow answers the columns of its table at the cut (`asof.ShadowedTables`, `TestEveryShadowAnswersEveryColumnOfItsTable`).
It reads `events`, the append-only tables, `post_body_history`, `schema_migrations`, and the present rows of `issues`, `issue_links`, `issue_components`, `priority_tuples`, `projects`, `asks`, `comments`, `messages`, `comment_deliveries`, `message_deliveries` and `artifacts`.
It keeps a present row only where the row existed at the cut, and takes the row's values at the cut from the events where they record them.
The cut is a `timestamptz` literal in each shadow, written from the parsed time and never from the text of a request.
Each base table in a shadow is named with the schema `public`, so no shadow reads another shadow.
`Bind` refuses a statement that is not a read, and a string that holds more than one statement, so the decorator sends nothing and returns the refusal (`*asof.RefusedError`).
A batch that begins its own transaction (`pgx.Batch.BeginTx`) queues a `begin`, which `Bind` refuses.
`Bind` tells a read by the first word after the statement's WITH list, so a read that calls a function that writes, such as `nextval`, passes it.
So every statement under a cut runs in a read-only transaction, and PostgreSQL refuses that write (SQLSTATE `25006`).
A transaction that `Begin` or `BeginTx` opens under a cut is read-only, whatever access mode its options name.
A statement of `Query`, `QueryRow` or `Exec`, and a batch of `SendBatch`, run in a read-only transaction of their own on one connection of the pool that sends it (`Conn.BeginRead`), and the decorator rolls that transaction back when the statement or the batch ends.
That costs two round trips more for each such statement: the begin and the rollback.
A statement that `Bind` changes holds the cut in its text, so the decorator sends it with `pgx.QueryExecModeCacheDescribe`, and it leaves no prepared statement on its connection.
pgx sends a batch in the mode of its connection's configuration, and has no mode for one batch, so the decorator sends the statements of a batch under a cut one at a time, in order: one round trip for each statement, where pgx sends a batch in one.
The first error of a statement stops the batch, and `Close` runs the callbacks of the statements not read yet, as pgx does.
Under a cut the pool refuses each connection that it hands out and each copy, because a connection sends statements that nothing binds, and a copy writes: the pool asks its decorators first (`Conn.CheckContext`), and the cut decorator answers `asof.RefusedAtCutError`.
`Acquire`, `AcquireFunc`, `ReadSnapshot` on the system pool, `Listener`, `Dedicated`, `CopyFrom`, `BeginTx` with a begin query of the caller's own (`pgx.TxOptions.BeginQuery`, which sets its own access mode) and a transaction's `CopyFrom` and `Prepare` return that error, a transaction's `Conn` and `LargeObjects` panic with it, and `AcquireAllIdle` takes no connection.
The pools that `Outbox` and `TextTrees` hand out, and the delivery relay's, send through the shared pool's decorators.
Every other pool that `Pool` opens hands out pgx connections that no decorator sees, so it gives none under a cut: it asks `Conn.CheckContext` at each acquire (`refusePrepared`), and a caller whose own bookkeeping needs one takes the cut off its context first (`asof.WithoutCut`).
Two rows of the table (`PoolTable`) are no pool: the health retirement is an allowance of connections that are closing, and the HNSW freeze's connection is one that `hnswfreeze` dials for its own loop, which runs under no cut.
`asof.TestEveryPoolRowAtACut` shows the shared, outbox, display tree and relay pools binding, and the rooms, room appends, compaction, horizon, lease, registry, health and GraphQL pools and the listeners refusing; a connection that `CheckContext` refuses in a test of `api` panics (`refusalPanics`), so work that outlives its answer cannot meet the refusal unseen.
Under a context with no cut, the decorator passes each statement on as the caller wrote it.
A table read without a shadow is listed with its reason in `asof.MachineryTables` or `asof.CutReadTables`.
The machinery tables are read as they stand now.
For a `CutReadTables` entry, content must be restricted to the cut.
Access predicates use current grants so an earlier cut cannot restore access the caller has lost.

**Each index on `events` built for a read at a cut is a migration of its own.**
It is marked `-- pgmigrate:non-transactional` and holds one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`.
The build takes `SHARE UPDATE EXCLUSIVE` on `events`, which no ordinary read or write of `events` waits on.
Its header names the read that it serves, and the size of the index where it was measured.
The predicate of each partial index that serves a shadow matches the shadow's list of types because the planner uses a partial index only when the read's condition implies its predicate.
`asof.TestEachEventIndexNamesTheTypesItsShadowReads` compares the type list of each index whose predicate is `type in (…)` or `type not in (…)` with its shadow's list.
`asof.TestTheShadowsUseTheirIndexes` checks that representative reads at a cut use these indexes in their plans.
A build that fails leaves an invalid index, which the planner does not use, and the next boot drops it and builds it again.
Reads at a cut stay correct until then, and slower.
`20261120140005_events_repo_project` serves no read: it stays with the table `repo_projects`, and the release that drops that table can also drop the index.

**The display-tree fill and retention** (`texttreefill.Run`, lease `text-tree-fill`) run once an hour.

The fill stores the tree of each stored text that has none at this build's display-parser version.
A pass walks the source kinds that hold stored texts one after another, including six kinds in `graph_nodes`, each in the order of its primary key, in batches of about 1,000 rows (`fillBatch`), and reads only the rows written before its time bound (`text_tree_rebuild.through`, the moment the pass began).
A batch reads its rows by keyset over the primary key's index, past the last key the batch before it stored; no time index covers all rows the pass reads, so a batch chosen by time would scan those rows.
The finding source can still build the full set of findings from lenses and their `part_of` tuples and probe each finding on every batch, even when the cursor is past most findings; its limit bounds the rows returned, not that work.
The pass's row of `text_tree_rebuild` keeps the kind it walks and the last key it stored (`kind`, `after_owner` and `after_id`, migration `20261210035042`).
After each batch the pass rests as long as the batch ran, so it works at most half of its time and holds a connection of the database for at most half of it at each of its two workers, and a batch the database is slow to answer is followed by a rest as slow.
Each of its statements runs under a `statement_timeout` of one minute (`store.TextTreeStatementTimeout`): a batch's statement past it fails the pass, which logs the error, and the next tick takes the batch up again past the last key stored.
The count of the rows left that a pass makes as it begins is the one exception: a count that fails, past the timeout or otherwise, is logged as a warning (`dispatch: display tree fill could not count the rows left`), and the pass goes on without it, its lines then giving no `rows_left` and no `left_seconds`.
A pass logs `dispatch: display tree fill began` with its version, its bound, its kind and the rows left past its key (`rows_left`, one count of each kind's rows, a read whose cost grows with the source tables), then `dispatch: display tree fill progress` at most every 30 s with the rows and texts it stored, its batches, its seconds, its rate over them, rests included (`rows_per_second`), the rows left and the seconds that rate leaves them (`left_seconds`), and at its end `dispatch: display tree fill`.
Only once this build's fill has finished does the same pass drop trees: those below this build's version and the most recently started other build recorded in `text_tree_builds`, so never this build's version or a newer one (`retainBoundQuery`).
Every process records its stamped build commit, display version and latest start at boot, including when its fill is off; an unstamped build records the empty commit.
While the build before this one is not known, retention keeps the two newest versions the table holds as well: when no other build is recorded, or when the most recently started other build has no recorded version.
A build that does not record itself, a release before `text_tree_builds`, gets a row with a null version when a boot or a retention pass finds it in either of two records.
One is `server_build_announcements`, where every server process of every release since the registry writes the commit the whole fleet serves once it serves it alone (internal/dispatch/startup's announcer); its rows are never deleted, and the build's `last_started` is its latest `announced_at`.
The other is `server_processes`, for a build in the fleet that no announcement names yet: a row whose heartbeat is within `store.OwnerLockLegacyWindow` of the database's `now()`, the window in which the fleet reads count a process of an earlier build (`processes.EarlierLegionIntake`), and the build's `last_started` is when its newest process there started.
So after a rollback to such a release the next deploy keeps the version it reads until a later deploy follows a recorded build, whether or not a process of the rolled-back build runs beside the next one: a one-pod stack's `Recreate` roll and a deploy through the stop path at zero replicas start the next build after every process of the one before has stopped.
Retention keeps the two newest versions too while a process of a build with no recorded version is in the fleet, even one that started before the most recently started other build.
Retention also keeps the two newest versions while the newest `server_build_announcements` row of another build names a build with no recorded version.
A rollback to that build writes no new announcement if the latest already names it, even when a newer build booted but never served fleet-wide; this build's own announcement does not end the fallback, but a later build's retention can end it once this build is announced.
`text_trees` is partitioned by range of version (migrations `20261221081300`, `20261221081301` and `20261221081302`, dispatch://INFRA-9244): `text_trees_legacy`, the table as it stood, holds every version below the bound its validated `text_trees_legacy_versions` check names (11 on production), and each later version N has a partition of its own, `text_trees_v<N>` for N to N+1.
Right after its migrations the boot checks `text_trees` (`store.CheckTextTreesPartitioned`), as `envoy-dispatch migrate` does and a step-on boot does with no migrations of its own: a plain table while `schema_migrations` records the three partitioning migrations is the state a rollback of INFRA-9244 leaves, in which no partition can be attached, so the boot refuses to start, and the step fails, with an error naming the state and printing `store.TextTreesRecoveryCommand`, the command after which this build's next migrations (`envoy-dispatch migrate`, or a step-off boot) partition the table again.
A step-off boot then makes the partition of its version right after it records its build, repairing it where it is detach-pending (below), trying again after a lock timeout, or while another process holds the partition key for a repair, for a minute and then logging `dispatch: make the display tree partition of this build's version; the first store at it makes a missing one, and the display tree fill repairs a pending one` and serving; a store at a version its pool has not made a partition of makes it first, and one whose insert finds none (23514) makes it again and stores once more (`store.EnsureTextTreePartition`, `store.InsertTextTrees`).
`envoy-dispatch migrate` runs the same ensure after the same check, logging a failure without failing the step, and a step-on boot runs no ensure of its own: where the step's ensure failed, the first store at the version makes a missing partition, whenever that store comes (a store of a row-writing loop can come before a step-on process's readiness gate opens, as one of a request can after), and the fill, which a step-on process starts once its gate has opened, repairs a pending one.
An ensure first reads the partitions from the catalog, and returns at once where an attached one covers its version.
Otherwise it takes an advisory key, reads them again under it, and makes the table with `create table ... (like public.text_trees including all)` and attaches it, the two in one pipelined batch so that the transaction's xid window holds that batch and its COMMIT, as the routes' xid-window tests require of a request-path ensure, and on a keyed request whose handler still runs one statement more, the request's commit step (`store.WithBeforeCommit`), which the detached store's context keeps; the attach takes SHARE UPDATE EXCLUSIVE on `text_trees`, conflicting with no read or write; it drops a standalone table of the partition's name, a cache, before it makes the partition again.
Where only a partition whose detach is pending covers its version - a newer build's retention was interrupted detaching it, and a rollback brought back a build at that version - a store never repairs it: `store.InsertTextTrees`, which serves every store of a tree (a request's, a row-writing loop's and the fill's), returns at once with an error that names the partition and says `envoy-dispatch migrate`, a step-off boot or the fill finishes it, since FINALIZE waits for every older snapshot in the database and would hold a connection of the shared pool for as long.
The repair - FINALIZE, then an attach of the same table for its bound, with its rows - runs only where the work is already single and off the request path: a step-off boot's ensure, `envoy-dispatch migrate`'s, the fill pass's ensure before its first store, and retention.
A repair holds the partition key at session level (`pg_try_advisory_lock`) on its one connection across the FINALIZE and the attach, so one process repairs at a time; a process that does not get the key skips the repair with `store.ErrTextTreePartitionRepairBusy`, and its caller tries again on its next try or pass (the fill logs that skip at INFO, `dispatch: display tree fill skipped its pass: …`, and every other failure of its ensure at ERROR).
`store.EnsureTextTreePartition` is the stores' plain ensure with the repair on top: it runs the plain ensure, repairs where that answers the version's partition pending, and runs it again, at most three repairs, after which it answers the plain ensure's last error.
Each plain ensure makes up to three tries, dropping a standalone table of the partition's name between them.
Retention drops every partition whose upper bound is at or below its bound and reads none of its rows (`store.DropTextTreePartitionsBelow`): first every standalone `text_trees_legacy` or `text_trees_v<N>` below the bound that a pass ending between a detach and its DROP left behind, then a partition whose detach is pending, finished with `detach partition ... finalize` under the partition key, then each partition to drop, detached with `detach partition ... concurrently`.
A finished pending partition the bound keeps - its detach was interrupted, and a rollback brought back a build that reads its version - is attached again with its rows: FINALIZE leaves a CHECK constraint matching its bound, so that ATTACH reads no row.
A pending partition whose key another process holds is left for the next pass, and the pass ends there: Postgres refuses to detach another partition while one is pending (55000, "already pending detach").
The detach and the FINALIZE run under a session `lock_timeout` of 14 s and `statement_timeout` of 55 s, set and reset on one connection, since neither runs in a transaction block; the lock timeout is set explicitly so a pool's own `lock_timeout` cannot cut a wait shorter.
Every wait of theirs is a lock wait, and the lock timeout bounds each one on its own: a lock on `text_trees` or the partition, and the wait for older transactions, a `ShareLock` on each one's `virtualxid` (FINALIZE behind an old snapshot waits as `Lock/virtualxid` on PostgreSQL 18.6).
Each single wait ends at the 14 s lock timeout with 55P03, which is retried: a step-off boot and `envoy-dispatch migrate` try their repair's FINALIZE again within their window (neither runs a detach), and the fill and retention try either on their next pass.
Besides their waits the two statements do catalog work only, so the statement timeout is long, 55 s, under the 60 s window in which a step-off boot or `envoy-dispatch migrate` tries its ensure again: it ends a statement stuck in its own catalog work, or a rare chain of four or more lock waits, each ending just under 14 s, that together pass 55 s, with 57014, which no caller tries again, since a statement timeout can be a genuinely slow statement; the next fill pass repairs a partition left pending that way.
At 15 s the statement timeout ended a FINALIZE that had waited 2 s for `text_trees` during its wait for an old transaction, and the boot gave up.
No read or store waits on them: the read of the partitions an ensure makes (`store.TextTreePartitions`) writes each bound with `pg_get_expr(relpartbound, 0)`, which opens no partition, so it does not queue behind FINALIZE's ACCESS EXCLUSIVE on the pending partition (with `pg_get_expr(relpartbound, <partition oid>)` it did, for as long as the FINALIZE waited).
An ensure that meanwhile needs the partition key or text_trees' SHARE UPDATE EXCLUSIVE times out at 500 ms and is tried again, by a step-off boot or `envoy-dispatch migrate` for a minute.
One that reaches either bound ends the pass with its error and leaves the partition pending for the next.
Every DROP is guarded, in one transaction under a 1 s lock timeout and a 10 min statement timeout: it locks the table ACCESS EXCLUSIVE and drops it only if `pg_inherits` does not hold it, so it never drops a table an ensure attached again; a guard that times out on its lock skips the table for the next pass.
The DROP itself then waits up to 10 s for the table's TOAST relation and indexes, which no reader reaches any more but an autovacuum of the detached table can hold: Postgres cancels a routine autovacuum for the waiter after `deadlock_timeout` (1 s), and never an anti-wraparound one, behind which the DROP is a skip too.
Then it deletes the cursors of the versions below its bound.
It logs `dispatch: display tree retention dropped older versions` with its bound (`kept_from`), the tables it dropped (`partitions`), the ones it skipped and the cursors it deleted.
A pass stopped before its fill finished drops no version; every tick after the fill finished runs the retention, which finds nothing to drop until a deploy leaves a version behind.
`DISPATCH_TEXT_TREE_FILL=off`, read once at boot, defers both: the process takes no lease of the fill's, stores no tree of the fill's, drops none and moves no cursor, and logs `dispatch: the display tree fill is deferred; this process fills and drops no display tree` once (`setting=DISPATCH_TEXT_TREE_FILL value=off`).
A process started later with the setting `on`, or unset, takes the pass up past its last key.
A read never waits on the fill, on or off: a text with no tree at the version the reading build runs at is read from its markdown on the request, answered, and its tree stored after the answer.
Each of the three partitioning migrations has a `.down.sql` that restores the schema from before its own up file, so a rollback runs them in the order `20261221081302`, `20261221081301`, `20261221081300`: the first takes `text_trees` back to the plain table with `text_trees_legacy_versions` validated, the second makes that check `NOT VALID` again, reading no row, and the third drops it.
None deletes a row of `schema_migrations`.
A revert of INFRA-9244 keeps the three up files, since the edit check refuses a head that drops a landed version, and ships one forward migration, above every other, whose text is the three down files in that order (not one migration per file, which could stop part-way or run out of order); `20261221081302`'s header gives what it does in each state of `text_trees`.
A rollback that ran M3's file and not M1's leaves `text_trees` plain with the check: validated after M3's file alone, `NOT VALID` after M3's and M2's; M2's and M1's files alone change nothing on the partitioned table.
The refusal of a boot or of `envoy-dispatch migrate` prints the recovery (`store.TextTreesRecoveryCommand`), which runs the three files and the delete of the three versions in one transaction and serves whichever of them already ran.
The recovery, with its delete, is only for when a build that holds the three migrations is the deployment's target, which is when its boot or its migrate step refuses and prints it, though pods of the revert may still serve while it rolls out; never while a revert build is the target: that build keeps the three up files, so after the delete its next migrations run them again and partition the table under a build that cannot make a partition for a new version.
A later redeploy of the revert runs the three down files in that order without the delete, by hand or as a forward migration of the revert under a new version.

**The keyword table holds each past version of the searchable text.**
Migration `20261120021308_search_text_versions` creates two tables, with no foreign key.
`search_text_versions` holds one row for each version of the text that keyword search reads of an issue, a comment, an issue message or an ask, with the vector of that text.
A new version is a new row, and a row is updated in three cases alone: the fill's re-read, after a fill of a lower rules version wrote (`textversions`' `rereadBatch`), writes again a post's row whose cut body that version read from another source than this build reads first, with its body, its `body_from` and its vector; the fill's spec vector pass narrows an issue version once a later version of the same issue has replaced it (below); and `envoy-dispatch keyword-versions-restore` writes a narrowed row whole again.
`search_text_versions_fill` holds the one cursor row of the keyword fill (`internal/dispatch/textversions`): every event at or below its `event_id` has its rows.
Its `rules` is the lowest rules version that wrote the rows up to the cursor; a batch of a higher version that finds a lower one stored reads again what that version passed over before it writes past the cursor, and only that re-read raises the column.
The fill writes both tables from the event log while Dispatch serves, in a process whose roles include `api`, under the hold `search-text-versions-fill`.
It pauses while an answers read that its process serves takes longer than 800 ms (`../textversions/pause.go`, `sessionanswers.SlowRead`).
No migration writes a row of either table, except migration `20261202072449`, whose volatile default on `search_text_versions_fill.token` rewrites the one cursor row to give it a token.

A replaced issue version can store its spec's vector once ([migration header](migrations/20261202072449_search_text_versions_spec.up.sql)).
An issue version's vector is its key and title at weight A and its spec version's text at weight C, and the spec version's own vector is already stored in `artifact_versions.search`, the row (`av`) that the version names by `spec_artifact_id` and `spec_version`.
The fill writes every version whole and marks none, so an issue's latest version is always whole and unmarked.
The fill's spec vector pass (`textversions`' `specvectors.go`) narrows each issue version that a later version of the same issue has replaced, where its vector equals `ts_filter(search, '{a}') || setweight(av.search, 'C')` byte for byte: it stores `ts_filter(search, '{a}') || strip(av.search)` in its place, the key and the title with their positions and the spec's lexemes without them, which the GIN index still holds.
`search_text_versions_spec` holds the marks, one row for each issue version the pass examined, keyed by the issue's key and the version's `event_seq` (`id`, `event_seq`), with no foreign key.
A mark is `'version'` for a narrowed row, with the bytes of the `av.search` it was compared with (`spec_vector_bytes`), and `'row'` for a row the pass keeps whole: one whose vector does not recompose, whose spec vector holds no lexeme or is too large to compare, or that names no spec version or one with no markdown.
The pass writes a narrowed row and its mark in one statement, and the restore writes the row whole again and deletes its mark in one statement, so a read in any snapshot sees an issue row whole and unmarked, whole and marked `'row'`, or narrowed and marked `'version'`.
The migration also creates `server_process_keyword_spec_vectors`, one row per process keyed by its instance, instead of adding a column to `server_processes`, so it takes no lock on that table ([migration header](migrations/20261202072449_search_text_versions_spec.up.sql) and [two-build guide](../../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once)).
It adds `search_text_versions_fill.token` too, new for each cursor row written (the column's default, `gen_random_uuid()`), and each mark carries the token of the cursor row the pass wrote it under (`fill_token`).
A mark counts only while the cursor row holds its token, so the marks a fill of an earlier build leaves where it empties the keyword table for a reset log count as none: the relation reads each row under them as unmarked, the pass deletes them at the start of each hold, and the restore deletes them and writes no row.
No migration writes a mark.

`TextVersions.SQL()` is the relation of the version of each item that held at `TextVersions.Cut`, for a statement to join as `from <SQL()> v`.
A version holds at the cut when it started at or before the cut, and no later version of the same item in its owner's `seq` order started at or before the cut.
So an item has at most one version at a time, and none before its first version started.
The SQL writes the cut as a literal in UTC to the microsecond, from the time value and never from the text of a request.
It names each table with the schema `public`, so a common table expression of the statement that joins it cannot replace them.
Its columns, in this order, are a contract (`TestTheKeywordRelationAnswersTheContractColumns`): `kind`, `id`, `issue_key`, `project_key`, `event_id`, `event_seq`, `started_at`, `body`, `spec_artifact_id`, `spec_version`, `search`, `deleted_at` and `match_search`.
`search` is each version's whole vector, which a reader ranks and rechecks a match on.
For an issue row marked `'version'` by a mark that counts it is `ts_filter(search, '{a}') || setweight(av.search, 'C')`, the value the pass proved equal to the vector it replaced, or the stored vector where no `av.search` is found; for every other row it is the stored vector.
The relation reads the cursor row's token once in each statement.
`deleted_at` is the post's own delete mark as the post stands now, `comments.deleted_at` or `messages.deleted_at`, on every version of a deleted comment or message at every cut, and null on every other version, so a reader leaves out or marks every version of a deleted post.
So a search at a cut hides a post deleted after the cut as soon as its delete commits, before the fill reads the delete.
`match_search` is the vector the row stores, which the GIN index `search_text_versions_search` holds, so a reader that matches through the index names `match_search`.
A stored vector holds the same lexemes as its whole vector, so it answers a query's words alone, the query's querytree with each phrase operator made `&` (lexemes, `&` and `|`), as the whole vector does.
So a search at a past time matches `match_search` through the index by the query's words alone (`searchAsOfQueryWords` in `../api/search_as_of.go`) and keeps and ranks the rows whose `search` matches the query, unless its querytree is T, which it tests on `search` with no index read.
The relation reads the mark and `av.search` each by a unique key in its select list, as it reads `deleted_at`, so a statement that never reads `search` reads neither.
A change of a stored `artifact_versions.search` changes the `search` of each `'version'` row that names it, whether it is an update of the version's `markdown`, which the trigger `artifact_versions_search` follows, or a write of the vector past that trigger, and each first sweep of the pass logs at ERROR the marked rows whose spec vector is gone or changed size since it compared them.

A past-time keyword search with no status, author or updated_since filter, and whose query has a word to rank by, ranks posts by their keyword rank before reading their issues at the cut (`searchAsOfBoundedPosts`).
To keep deleted posts out of that ranking without fetching the matched posts' rows, it anti-joins on `id` with `deleted_at is not null`.
A concurrent partial index `(id) where deleted_at is not null` on `comments` and one on `messages` serve the anti-join.

`Store.TextVersionsAt(ctx, cut)` answers the relation only for a cut at or before the reach.
For a later cut it answers `*TextVersionsNotReachedError`, whose `Error()` names the reach and the cut.
With no cursor row, the error has `Reached` false and says that the fill has reached no time yet.
The same is true while the cursor row records rules older than `TextVersionsRules` (2).
The first rules passed the edit of an issue message and the delete of a comment or a message, and the fill reads those events again before the row records the rules that read them.
Call `TextVersionsAt` and `TextVersionsReach` with a context that carries no cut (`asof.WithoutCut`): they read the fill's own row and `pg_stat_activity` now.

The reach is the latest time T such that every event whose `created_at` is at or before T has its rows.
This includes an event that a transaction still open will commit.
`ComputeTextVersionsReach` computes the reach in a READ COMMITTED transaction, one statement at a time, in this order:

1. T0, `clock_timestamp()`, and whether the cursor is at most 5,000 events behind the newest event and not past it.
   When it is not, no value is computed and no later step runs.

2. A, the oldest `xact_start` of another client backend of this database that can write an event.
   A backend can write an event when its login is a superuser, when its login or a role it is a member of has `INSERT` on `public.events`, or when its login is a role that the query cannot resolve.

3. B, the oldest `created_at` of the events above the cursor, read in a later statement with its own snapshot, which checks the cursor against the newest event again.

4. The reach: the earliest of A, B and T0 less the margin, 1 s, less 1 µs.

A transaction open at step 2 is in A.
A transaction that commits after step 2 and before step 3 is in B.
A transaction that starts after step 2 started after T0.
The margin covers the moment between the start of a transaction and its report of `xact_start`.
It is a parameter of `ComputeTextVersionsReach`: zero is 1 s, which every serving process uses.
A test may pass a shorter one, through `Store.TextVersionsReachMargin` and the fill's own field, so its waits on the database's clock pass it sooner; no deployment sets either.
No value is computed, and the stored reach stands, while a backend that can write an event is in a transaction whose start this role cannot read.
The same is true while the cursor is more than 5,000 events behind the newest event, and while it is past the newest event after a reset of the log that the fill has not found yet.
The fill stores the reach in each batch's transaction and never lowers it, and a reset of the event log sets it to null.
`Store.TextVersionsReach` computes the reach again and answers the later of the computed reach and the stored reach.
So a database whose fill is caught up and quiet is not refused a cut that the fill has reached.

**The search table holds one row for every item that today's keyword arms search.**
Migration `20261201082431_search_items` creates `search_items` and `search_items_fill`, and `20261201082432_search_items_queue` creates `search_items_queue` and its triggers, with no foreign key.
`search_items` holds one row for each issue, each document of kind `doc` in a project whose latest version holds markdown, each comment, each ask and each message on an issue, keyed by its kind and the id that today's arm answers for it (`buildSearchKeywordLegs` in `../api/search.go`).
A row holds the item's project, issue, author, written time and the node that `refs.VisibleEnd` reads (a document's by its `ref_key`), its text as the functions of its kind's `search` column make it, its vector, and a name field: an issue's key and title as `SearchNameOfIssue` joins them, or a document's name and slug as `SearchNameOfDocument` joins them, which leaves the name's extension out of the name and off the end of the slug and drops the slug's words where they are the name's.
Both put their words through `SearchNameWords`, which writes them in lower case and reads each `-`, `_` and `.` as a space, so `infra-controller.md` and `Infra_Controller` are the one name `infra controller`.
A row holds no issue status, no issue `updated_at` and no visibility, so a status change, and a change of who may see an item, write nothing to it.
A row's vector is the vector today's arm of its kind matches, copied as it stands: an issue's, a comment's, an ask's and a message's is the item's own `search` column, and a document's is its `document_search` vector, so a document's name and slug are in its text and its name and not in its vector.
A trigger on `issues`, `artifacts`, `document_search`, `comments`, `asks` and `messages` writes at most one queue row inside the person's transaction; a message with no issue, which no arm searches, writes none.
A statement that queued a row notifies `dispatch_events` with the empty payload at its commit (migration `20261222175301_search_items_queue_notify`), the notification every event insert sends, which Postgres folds into one per transaction; the worker (`api.RunSearchItemsWorker`), which runs in each process whose roles include `worker`, wakes on it, at most once a second.
The worker drains the queue in batches (`Store.TryDrainSearchItemsQueue`): a batch takes the oldest queue rows, reads each item's current row from the live tables, and writes the row, or deletes it where no arm searches the item any more, so an item's row follows its write within a second or two.
It first tries for the lease `search-items-worker` for its transaction alone (`duty.TryTransactionLease`), and ends at once where another process's worker batch holds it; the refused worker tries again a second later while the queue holds a row.
A batch takes at most `SearchItemsQueueBatch` rows, and the time that the last one held the lock sizes the next (`NextTimedBatch`, `SearchItemsQueueBatchTarget`); each process keeps that size between drains and starts at one row.
A worker's pass goes on while a batch takes every row it asked for, and makes one batch more after the first that took fewer.
A batch that the `statement_timeout` ends wrote nothing, so the pass goes on at once with at most half of its rows.
Where one row alone is ended, its batch moves that row to the queue's end under the same lease and lock, behind the rows it held up, and the worker logs its kind and id and tries again after its retry wait or at the next wake.
A search's own drain, where no worker runs, drains the queue in batches of the same size and tries for no lease (`Store.DrainSearchItemsQueue`).
Every writer of the table, the worker's batch and a search's own drain, takes one transaction-scoped advisory lock before it reads (`lockSearchItemsQuery`), so a row written from an older read never lands over one written from a newer read, and none runs in a person's or an agent's write (the code-rule analyzer `searchitemswriters` holds the Go code to that).
This release no longer runs the one-time fill recorded by `search_items_fill` or reads that record while serving.
Its historical migrations still write the record, and the previous release still reads it during a roll, so the table stays until a later release.
[Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md) says how a search of the present reads the table through its bm25, GIN and btree indexes (`../api/search_bm25.go`), and what it answers while any of those indexes is still being built.

**The search word counts keep, per project, each word's count of its rows of `search_items`.**
Migration `20261219040000_search_word_counts` creates `search_word_counts`, each project's count of the rows whose stored vector (`search`) holds each word, noise words too, and `search_word_projects`, each project's count of its rows that hold a word (`items`) and whether it is on the list the walk has not filled yet (`listed`), with the last key of `search_items` the walk has counted for it (`cursor_kind`, `cursor_id`, both `''` for the start of the table).
A row of no project and a row with no word count nowhere, and a count of 0 is deleted, so a reader reads a missing row as 0.
Three statement triggers on `search_items` with transition tables, one each for insert, update and delete (`search_items_word_counts_insert`, `_update`, `_delete`), keep them in the transaction of each statement that writes the table; the update trigger pairs its old and new rows by key and counts only the rows whose `search` or `project_key` changed.
They count every row of a project off the list, and of a listed project only the rows at or before its cursor in `(kind, id)` order (`search_word_counts_hold`, the one copy of that rule), and apply each statement's changes with one ordered `merge` into each table (`search_word_counts_add`): an `insert … on conflict` cannot carry a negative change, since Postgres checks the proposed row's `check (items >= 0)` before it finds the conflict.
The migration takes the search items lock, creates the triggers and lists every project of `projects` with its cursor at the start in one transaction, and reads no row of `search_items`; a project created later has no row of `search_word_projects`, so it is off the list and kept from its first row.
The walk (`Store.FillSearchWordCounts`) fills the listed projects in one pass over `search_items` in key order, by keyset, in batches sized as the BM25 counts fill's are (`NextTimedBatch`, at most `SearchWordCountsFillBatch` rows, and one row where a batch starts the table or a kind), but against a shorter hold of the lock, `SearchWordCountsFillBatchTarget` (150 ms), so that its holds stay within 250 ms at p95, each under the search items lock: a batch starts after the smallest listed cursor, adds each row to its own project's counts where that project is listed and the row lies past its cursor, moves every listed cursor behind the batch's end to it, and takes every project off the list once no row lies past the smallest cursor.
So a row is counted once, by the walk or by a trigger.
`Store.RecountSearchWordCounts` lists a project again under the lock, its word counts deleted, its item count 0 and its cursor at the start, and the next walk fills it, also while a walk of another project is partway: the route for counts a write made without the triggers left wrong.
A statement whose changes would take a project's item count or one of its word counts below zero takes that route itself and does not fail: `search_word_counts_add` lists the project the same way in the statement's transaction, which holds the search items lock, applies none of the statement's changes to it, applies them to its other projects, records the relist on the project's row (`relists` one more, `relisted_word` the word it found wrong, or `''` for the item count) and raises a warning in Postgres's own log naming the project and the count, so a wrong count never stops the worker, and the `check` stays as the backstop.
A recount by hand leaves `relists` and `relisted_word` as they are, so they count the projects that a statement relisted, since a warning in a log is no count a reader of the deployment can rely on.
The walk names each such project it fills, with both: at WARN, in one line `dispatch: the search word counts walk recounts a project that a statement listed again for a count it found wrong` as it begins or, for a relist while it runs, after its next batch, once for each growth of `relists` that the process has seen; and at its end in its `dispatch: the search word counts walk finished` line, as `relisted`.
`api.RunSearchWordCountsFill` walks under the lease `search-word-counts-fill` whenever a project is listed, looking every minute.
On its first look that finds no project listed, at its start and again after each look that found one listed, it logs `dispatch: no project is on the search word counts' list, so the triggers keep every project's counts` with `relists`, the sum of every project's `relists`, read in one statement with the list (`Store.SearchWordCountsOwed`), so that one line says both that every project is filled and whether a statement has ever relisted one.

**The file text table holds the text of each uploaded file's latest version.**
Migration `20261224024523_file_text` creates `file_text`, one row for each artifact of kind `file` that an issue or a project owns and that has a version, keyed by the artifact with a foreign key that its delete cascades to.
A file an agent session owns has no row: search reads the files of issues and projects alone (INFRA-9261's decision d-scope).
A row names the version it is about (`number`), its `state`, `pending`, `text` or `not_text`, the file text in state `text` alone, `owed_at`, when the row last became owed, and `claimed_at`, when an extractor last claimed it.
A file is text when all of its bytes are valid UTF-8 and none is NUL, whatever type its client declared, and its file text is its first 1 MiB cut back to the last whole character (`filetext.Text`, `filetext.ReadText`).
The extractor opens a file store's object through a function its caller passes (`store.FileObjectOpener`), so this package links none of the file store's S3 and Cloud Storage clients: `packages/envoy/infra`, a module of its own, builds it with no workspace.
A read that fails leaves the row owed, and after its nth failed read (`failures`) the extractor reads it again after 2^(n-1) minutes (1, 2, 4 and so on), at most a day, so a file whose bytes it can never read costs about a read a day; its first failure is logged as an error and each later one as a warning, and a new version starts the count again.
A file that becomes a document (a role name's upload, api's storeArtifact) loses its row in the same write, so the table holds a row for each artifact of kind `file` alone; a release before this one does not delete it during a roll, so a reader of the table still requires `kind = 'file'`.
The text is never put in `artifact_versions.markdown`, which other readers take as a document's.
Migration `20261224024627`'s trigger on `artifact_versions` marks the row `pending` at each new version of a file, from either build of a roll, only where that version is at least the one the row names, and clears its text and its claim and sets `owed_at` to its transaction's time; the same migration marks `pending` the latest version of each file stored before it, owed at the time that version was created (`artifact_versions.created_at`).
Two writers then write the result, each only `where number = <its version> and state = 'pending'` (`store.WriteFileText`), so a result read from an older version's bytes never lands over a newer version:
an upload of this build writes it after its version's insert, in that transaction, from the bytes it holds (`api`'s `storeArtifact`);
and the extractor (`Store.ExtractFileTexts`, which `api.RunFileTextExtractor` runs every second in every process whose roles include `worker`) claims up to `FileTextBatch` owed rows in one short statement, reads each version's bytes as serving the version reads them, from its row and otherwise from the file store by its hash, with no transaction open and no connection held during the read, and writes the result.
A batch claims the rows owed latest first (`owed_at desc`, then key order, through the partial index `file_text_pending`), so a version the release before inserts during the first deploy's backfill waits for one batch, not for every file stored before the migration, and the backfill reads those files newest first.
A claim keeps every other batch off the row for a minute, with `for update skip locked` between two batches at once, so two processes read no file twice within a minute, and a batch takes a row a stopped process left once its claim is a minute old; a row whose bytes could not be read stays `pending` and is claimed again only after its backoff (above).

**An ask's inbound count is kept across requests, and a read answers it only where it is exact.**
Migration `20261221015400_backlink_counts` creates `backlink_counts`, `backlink_marks`, `backlink_pending` and `backlink_count_epochs`, and `20261221015401` to `20261221015412` put four marking triggers on each of the twelve tables the count reads, one migration per table; its header gives the design.
A write marks, in its own transaction, each ask whose links its rows name (`backlink_marks`), and leaves a pending row for a change found only through other rows (`backlink_pending`), which the worker turns into marks after the commit.
Each process whose roles include `worker` runs the worker (`refs.KeptCounts`, the job `kept backlink counts`), which counts each marked ask again under REPEATABLE READ and stores its parts, and the read of an ask (`refs.QueueAskBacklinkCounts`) answers them only where its own snapshot holds no mark of the ask and no pending row that reaches it, which the read expands itself as the worker will, under this build's definition and the storage identity it reads (`store.StorageIdentity`); otherwise it counts live, as before.
Every transaction of the worker, each unit and its read of the asks left to fill, begins in one message whose statements after BEGIN set, without taking a snapshot, a 4.5 s `transaction_timeout`, set to 0 first, and a 3.5 s `statement_timeout` (`refs.keptCountBegin`), so no unit holds a migration's concurrent index build, which waits for every older snapshot up to its 5-minute `lock_timeout`, for long.
A unit those bounds end rolls back and is logged at WARN as a failed unit, and the worker rests 5 s (`refs.keptCountRetry`), or as long as the unit took where that is longer; the pending rows and marks it read stay for a later unit, a batch of asks to fill, taken off the list before its unit began, waits for the next read of that list, and a read of that list that they end is read again only after `refs.keptCountRoll`, 10 minutes.
From the first unit those bounds end, the worker counts one ask per unit, and a recount that cannot count its one ask within the bounds leaves it marked and goes on with the marked asks after it, so an ask that cannot be counted within the bounds holds back no other ask; it is tried again once per sweep of the marked asks, and its reads count live.
The two statements a unit runs for each ask, its reader keys and its count, read that ask's own links by an index on the target, never a whole counted table: a statement that scans one of them, tens of millions of rows at production's size, cannot finish within those bounds.
The triggers and the guards of the four tables fire in every session (ENABLE ALWAYS), and only the worker deletes a mark or a pending row, changes or deletes a count, raises the epoch or truncates any of the four.
A data-only restore with `--disable-triggers` leaves them in mode O, which empties the storage identity: every read counts live until each `alter table ... enable always trigger` statement of those migrations runs again, and the workers then count every ask.
A logical-replication apply into the twelve tables marks only through the row triggers of `graph_nodes` and `graph_tuples`, and leaves no mark of the other ten, so after one insert `('everything', '')` into `backlink_pending`, which has the workers count every ask again.
A schema change made outside Dispatch's migrations to one of the twelve tables (a child table attached, a column swapped) or to a function the count calls marks nothing either, so after one insert the same row.
A migration that changes the inheritance or columns of one of the twelve tables, or a function the count calls, inserts `('everything', '')` into `backlink_pending` in its last statement.
The worker stores nothing while the triggers and the functions they and the count call differ from this build's (`refs.keptCountManifest`): a migration that changes one sets the new value in the same pull request, which `TestTheKeptCountsManifestIsTheMigrations` names.
Rolled back past the release that added them, the triggers stay and write marks no worker takes.

**The search indexes are built after the migrations, not by one.**
The indexes a search of the present reads on `search_items` are a list in Go (`search_indexes.go`, `searchIndexes`), each with its `create index concurrently if not exists` statement, and `store.BuildSearchIndexes` builds them.
A database that ranks with PostgreSQL's built-in text search needs the GIN and btree indexes alone, and builds only those.
Built by the migration runner they held the boot:
at production's volume, 3.84 GB of text in 696,000 rows, through `store.Migrate` with its 1 GB `maintenance_work_mem` and no parallel maintenance worker, the ten builds of the `bm25` and GIN indexes took 18 min 22 s on a fast host (the `bm25` index over every kind 498.6 s, the documents' 350.0 s, the comments' 105.6 s, the GIN index 98.6 s, the issues' 36.5 s, the rest seconds), past the 10 minutes pulumi-kubernetes waits for the app Deployment's rollout.
And pg_textsearch 1.5.1 builds a `bm25` index serially under one LWLock it holds for the whole scan of the table (`src/access/build.c`), so Postgres holds every interrupt until the scan ends:
`pg_cancel_backend` and `pg_terminate_backend` stop it only once the scan is over, when the backend aborts and leaves the index `INVALID`.
A pod that stops or is killed in mid-build sends neither, and its backend finishes the build (below).

After the migrations, a step-off boot that finds every index valid builds nothing.
Otherwise it reads `pg_total_relation_size('search_items')`.
At most 64 MiB (`searchIndexSyncLimit`, `cmd/dispatch/startup_search_indexes.go`), it builds them before it serves, logging `dispatch: built the search indexes before serving`:
the ten builds of the `bm25` and GIN indexes took 1.0 s on a test's table of 16 kB, and 6.3 s on a synthetic table of 63 MB at the limit.
Past it, a process whose roles include `worker` logs `dispatch: search_items is too large to build the search indexes before serving; building them in the background while this process serves`, serves at once, and builds them in a background task (`api.RunSearchIndexBuild`).
A process of other roles logs `...; a worker process builds them in the background while this process serves` and serves at once, and a process whose roles include `worker`, where the deployment runs one, builds them.
A read or a build that fails before serving leaves them to that task too, logged at ERROR, rather than stop the boot.
Under `DISPATCH_MIGRATE_STEP=on` a serving process builds none before it is ready.
`envoy-dispatch migrate` makes the same reads and the same build after its release passes, logging `dispatch: built the search indexes in the migrate step` or, past the limit, `dispatch: search_items is too large to build the search indexes in the migrate step; the worker processes build them in the background once they are ready`.
A failed build is logged and does not fail `migrate`.
Once its readiness opens, a step-on process whose roles include `worker` checks the indexes and starts that task if any is missing or not valid, whatever the table's size, logging `dispatch: the search indexes are missing; this process builds them in the background now that it is ready`.

`store.BuildSearchIndexes` runs on one connection of the system pool, which it closes rather than give back.
There it first tries a session-level advisory lock of its own, `store.SearchIndexLockKey` (`SRCHIDXB`), and builds nothing where another session holds it.
Then, one index at a time in the list's order, it skips an index the catalog reads valid, ready and live (`pg_index`), and builds any other through the migration runner's own concurrent build (`pgmigrate.Locking.ExecNonTransactional`).
The list's order is the order a search of the present gets the indexes back in: the cheapest first, and last the `bm25` index over every kind's text.
No two builds run at once: each takes `SHARE UPDATE EXCLUSIVE`, which conflicts with itself.
Each build has the runner's build settings (`statement_timeout` and `transaction_timeout` at 0 among them, whatever a role or database default says), each lock wait bounded at 5 minutes, and an `INVALID` index of the same name dropped first with `DROP INDEX CONCURRENTLY`, the leftover of a build that failed.
It logs `dispatch: building a search index` and `dispatch: built a search index` with how long the build took, and frees the lock before it closes the connection.
A process that stops in mid-build leaves the build running, as a killed one does: when its context ends once the build's `CREATE INDEX CONCURRENTLY` is sent, as the shutdown ends it, the statement reads on with no `CancelRequest` sent (`pgmigrate.Locking.ExecNonTransactionalOutlivingCancel`), and its connection leaves the pool, so the shutdown waits for none of it (`buildOutlivingContext`); it logs `dispatch: the index build runs on past this process's stop; its backend finishes the index and then frees the build's advisory lock` with the index and the backend's pid.
A stop before the statement is sent, in the settings or the drop of a leftover, ends the call as any failed build does, and nothing runs on.
An outlived build that answers an error while the process still runs reads its index's state on a connection of the pool and logs, with the error, `dispatch: the index build that ran on past this process's stop failed, and the index is not valid; the next build builds it again` at ERROR, or, where the index is valid and the error came after the build, as a failed restore of the session's settings does, `dispatch: the index build that ran on past this process's stop built the index, then ended with an error` at WARN (`logOutlivedBuildEnd`).
pgx sends a `CancelRequest` whenever a statement's read breaks, at a context's end or a closed connection alike (pgconn's `asyncClose`), and that would stop the build and leave its index `INVALID`, so nothing of the process breaks that read: the process's exit closes the socket.
Postgres learns of that close only when it reads from the client or writes to it, and a backend that finds its client gone ends `FATAL` before the build commits and leaves the index `INVALID`.
So the build's session sets `client_connection_check_interval` to 0 whatever a default says, which stops Postgres polling the socket, and `client_min_messages` to `error`, which stops every NOTICE and WARNING the build would send (the messages pg_textsearch and pgvector send, and what each can do, are listed beside `indexBuildSettings` in `internal/pgmigrate/lock.go`): the build's first write to its client is its answer, once the index is valid.
A build is still lost, its index left `INVALID` for the next try to drop and build again, where the server stops, restarts or fails over before the build ends, an operator cancels or terminates its backend, one of its lock waits outlasts the 5 minutes, or the build fails with an error of its own.
The lock is held on the builds' own connection, so it outlives the process: the backend finishes the index, then ends and frees the lock, and every other process's try finds it held until then.
The background task logs `dispatch: another session holds the search index build's advisory lock` at INFO for such a try, or the error of a try that failed at ERROR, waits a minute (`api.SearchIndexBuildRetry`), reads whether another process built every index meanwhile, and tries again.
Once the backend has ended, the next try finds that index built.
The task stops with the server, or once every index is valid, logging `dispatch: built the search indexes in the background; a search of the present now reads them`.
A boot on a small table that finds the lock held waits for it, polling, since there the holder is another process building the same small table.

The search index build's lock watch, which reads what a build waits for from 12 s into its statement, and a holder's diagnosis after a lock timeout borrow a second connection of the system pool (`pgmigrate.Locking.WatchConn`), close it and release it, so the pool drops it and a build holds no connection outside `store.ConnectionsPerProcess` however long it waits (`TestALongSearchIndexBuildHoldsNoConnectionOutsideItsPool`).
A migration's own lock watch, given no such connection, still dials one of its own, outside every pool.
Where the system pool gives the search index build's watch no connection within `pgmigrate.LockTimeout` ([operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)), the watch counts that reading as failed and tries again at its next, and the build goes on (`searchIndexWatchConn`).
`pgmigrate` restores the session settings of a concurrent build or drop that fails, of every search index build, and of every build or drop under a nonzero `pgmigrate.Locking.Deadline` (only a test sets one) with the caller's cancellation removed, under `diagnosisCleanupTimeout` (1 s) or that deadline, and Dispatch's `closeAndDrop` closes the connection under `pgmigrate.LockTimeout`.
Only a migration or a retired index's drop (`pgmigrate.Locking.ExecIndexDrop`) that succeeds with the zero `Deadline`, as in every deployment, restores them with no timer, on its caller's context: the migrate run's, or a step-off boot's, for a migration, as the version record after it does, so a slow restore delays the migrate run, or a step-off boot's start, instead of failing a migration that applied, and a server's index retirement task's for a drop (`api.RunIndexRetirement`).

A build holds `SHARE UPDATE EXCLUSIVE` on `search_items`, which no read or write waits on and which holds up an autovacuum, an `ANALYZE` and DDL of the table.

For a test, `DISPATCH_TEST_SEARCH_INDEX_BACKGROUND=1` has a step-off boot and `envoy-dispatch migrate` read the table as past the limit and `DISPATCH_TEST_SEARCH_INDEX_RETRY` shortens the task's minute, both taken only by a test process and never by a real deployment; the configuration reference describes both settings.
Open's template of `storetest` and the store package's own head template are built with the indexes, so every database a Go test clones from them holds them, and `dispatch-seed` builds them on its empty database before it seeds, unless `--no-migrate` leaves the schema and its indexes to its caller.
The local database script refuses a server with `pg_textsearch.compress_segments` on.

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

## Row security

No server runs a statement as `dispatch_app` or `dispatch_open` yet: each request works on the system pool as the login that owns the tables, and the server's own access checks decide what an answer shows.
`Open` gives that pool the whole of `DISPATCH_POOL_SIZE_SHARED`, so a server that opens a request pool must first give its system pool the smaller part that `divideShared` names.

On a deployment whose service login is `NOCREATEROLE`, a database administrator creates `dispatch_app`, `dispatch_open` and `dispatch_row_limited` and grants the first two to the service login (`WITH SET TRUE, INHERIT FALSE`) before the migrations run.
Dump the database with `pg_dump --enable-row-security` as a login that does not own the tables: `pg_dump` switches row security off by default, and PostgreSQL then refuses such a login the table `issues`.
Row security on `issues` is enabled without `FORCE`, and a second policy gives every login but `dispatch_app` each row that it had, so that a server of the build before keeps working during a roll.
`dispatch_request_role()` also reads `session_user`, because a function that runs as its owner sees neither `current_user` nor the `role` setting of a connection that logged in as `dispatch_app`.
`20261225194950_issue_row_security` sets a `lock_timeout` of three seconds, because its exclusive lock on `issues` waits for each open read and later reads wait behind it.

Each connection of a request pool starts as `dispatch_app`, and each transaction sets the role again, so a reset of a connection gives no request the owner's rights.
A transaction takes the role that `dispatch_role_for_build()` names for the step of its build (`buildStep` in `viewer.go`), so that a later release can take a right from `dispatch_app` while servers of an earlier step still answer.
The request pool hands out no connection, copy or separate pool, because a statement on one would run outside the viewer.
A statement whose arguments name an execution mode or a result format costs two more round trips there, because pgx puts neither in a batch.
A repeatable-read transaction resolves its viewer inside its own snapshot (`WithTransactionViewerSource`), because grants read before it could admit a reader who had lost the access by then; so `ReadSnapshot` sends its first batch there in a round trip of its own.

In a policy or an owner-run function, read the viewer's projects as `project_key in (select unnest((select dispatch_viewer_projects())))`, which PostgreSQL runs once for each place in a statement that reads the table, and keeps as a hash table.
Without the inner `select`, the planner also runs the function while it plans, and `= any((select dispatch_viewer_projects())::text[])` compares each row with each project in turn.
`dispatch_viewer_projects()` and `dispatch_privacy_active()` read `projects` as their owner, so that a policy on `projects` can call them and cannot hide from them the private project that they look for.

Each table that requests use also has the policy `dispatch_open_role`, which admits `dispatch_open` to every row.
PostgreSQL drops a condition that is always true before it plans, so a request that works as `dispatch_open` keeps every index that the tables' owner has.
`dispatch_open` is no member of `dispatch_app`: the policies of a role reach its members too, and PostgreSQL would plan each of them for every read.
It has the same rights as `dispatch_app`, given to it by name, and the same default rights.
An up file names `dispatch_app` alone; a down file that gives a right back names both roles, since no runner follows it.
At the end of every run the runner calls `dispatch_equal_request_roles()`, which gives `dispatch_open` what differs and the open policy on each table with row security that `dispatch_app` may use (`request_role_rights.go`).
The run that makes `dispatch_open` calls it only there, because no server works as that role yet.
Each later run also calls it after each migration that names a right or a policy, in the migration's transaction, so a server of the release before, which may work as `dispatch_open`, never meets a table or a function that `dispatch_app` alone may use, and a migration whose rights cannot be made equal is undone.
The function waits for a table, and locks it against every read, only where it makes or drops that policy.
It takes each rule from `pg_policy` as PostgreSQL stores it (`dispatch_rule_is_false`), because `pg_get_expr` would open the table: so a start with nothing to change waits for no table that somebody holds.
Where it has to wait, the runner tries again as it does for a migration, for three minutes at most.
So a file that puts a table under row security makes the policy `dispatch_open_role` there itself, or the call at the end would hold all such tables at once; `20261225194954_issues_open_role` makes it for `issues`, which an earlier file secured.
A table whose only policy for `dispatch_app` is `false` is closed: the function gives `dispatch_open` no right and no policy there, and takes away what it has, also where a migration gave `dispatch_app` a right by mistake.
Such a right does not stop the release, since it shows a request no row.
A run ends with an error that names each table with row security which a request may read and no policy opens to `dispatch_open`.
Give a right by hand to both roles, or run `envoy-dispatch migrate` after it.
`dispatch_request_role()` is false for `dispatch_open`, since the functions that ask it hide nothing from that role.
On a table that is closed to requests, `dispatch_other_roles` therefore names `dispatch_open` as well, beside the rights that both roles lack.

PostgreSQL tests a condition ahead of a policy only where it knows that the condition cannot disclose a hidden row, and only such a condition can search an index: a leakproof operator, as `=` on text is, between the column and another column, a parameter or a value that is already computed.
`issues.key = coalesce(a.issue_key, b.issue_key)` and `issues.key = payload->>'issue'` are not such conditions and can read every issue: compute the value first, in a subquery with `offset 0`, and compare the column with that.
A text match (`search @@ query`) is not leakproof in any form, so a statement of a request pool finds issues by text through `dispatch_issue_search_keys()`, which searches as the owner and returns only the keys of issues that the viewer can read.
Declare a function `parallel safe` where it and each function that it calls only read, if a policy or a request pool's statement calls it: PostgreSQL takes a function with no parallel word as unsafe, and then runs no part of such a statement in parallel.

`AsOwnerIn`, `QueueAsOwner` and `AsOwner` run a statement of a request as the tables' owner, for rows that its caller does not see, such as the check that a new parent link makes no cycle; the answer must name nothing of a hidden row that was reached this way.
They run only under an `OwnerRule` that the route declares, and a transaction that they cannot give its role back is rolled back.
A decorator that wraps a transaction must implement `WrappedTx`, or the store cannot find the transaction's role and runs a rule without switching to the owner.
`dispatch_app` cannot execute the raw inheritance traversal, because that returns hidden ancestors; `dispatch_issue_inherited_values` returns only values derived for subjects that the viewer can read.

Set `security_invoker` on each view, also on one that a later migration replaces, because a view otherwise reads its tables as its owner, past every policy.
In a migration that makes a `security definer` function, revoke `EXECUTE` from `PUBLIC`, which PostgreSQL grants on each new function, and pin `search_path` to `pg_catalog, public, pg_temp`.

### How the triggers find and lock rows

These rules hold in the generator (`row_security_*.go`), and a change of it has to keep them.

- A migration takes the locks of several tables at once or none, and never waits for one while it holds another, because that could end a person's save as a deadlock (`lockAtOnce`). A file for one table may wait.
- The conditions that let an index find the rows of a propagation stand before the edge's own condition, because PostgreSQL can check conditions in the order in which they are written (`lookupHints`).
- The trigger reads an artifact by its address or by its id in one of two statements, chosen by the slash that every address has, because one condition for both reads the table through a bitmap (`eachSearch`).
- The markers of a row are decided before its sources are read. An item that is committed between the two reads then leaves the marker beside its keys, which hides the row until the next trigger; in the other order the row would have neither (`markerSteps`).
- A trigger takes the lock of a value, such as a commit or the number of a pull request, in a statement of its own, so that the reads after it see what the holder left (`stampValueSteps`).
- One new version of a conversation's file at a time passes its keys on, because two files whose comments link to each other would each hold a comment that the other one needs (`conversationFileLockSQL`).
- A new row whose primary key is stored already takes the stored keys, after a lock in a statement of its own. If the holder deleted the row, the new one gets keys of its own (`storedKeysSQL`).
- An insert of a link has a short way, for a row whose sources each stand once with one project and nothing else. At any doubt the full way judges the row from the start, and only the full way sets up its many variables (`plainStampSQL`).
- A link whose source has no keys is left to the key fill while the fill of its table has not begun. The source stays locked until the commit, so either the source's first keys reach the row or the fill still has to come (`withoutKeysSQL`).
- An update leaves a row that lacks its source rule to the fill, because its item can be in a transaction that is not committed yet (`leftToFill`).
- A table whose trigger needs what a later migration makes gets no trigger before that migration, because the key fill would pass over a row with the keys of an earlier form (`contentStampedLater`).
- What a writer sees is judged by the list of projects alone, because a session can name a project that Dispatch does not hold (`writerKeysSQL`).
- A policy reads the reader's projects in a subquery that names no column of the row: PostgreSQL then hashes the list once, and it can copy the policy of a partitioned table onto a partition (`seesProject`, `seesProjects`).
- A batch of the key fill carries conditions that are always true, because PostgreSQL expects half a percent of the table for a range of blocks and would read the sources whole at each batch (`fillRows`).
- No migration names a table of `RowSecurityClasses` that only marks a fill that has ended, because another migration can drop it first.

## Row security switch

`row_security_switch` holds one row, which says whether requests run under the row policies.
While it is off, no policy judges a request, unless something is hidden from somebody already.
A build of step 1 then runs its requests as the tables' owner, and one of step 2 as `dispatch_open` (`buildStep` in `viewer.go`).
Only `envoy-dispatch row-security` writes the row, on an operator's word: no server, no request and no later release changes it.

Nothing is hidden from anybody before the switch is on: `access.SetVisibility` refuses to make a project private, and `access.SetMemberKind` to limit a person (`store.RequireRowSecurity`).
They also refuse while a transaction is open that began before the switch was seen to be on, since that one can still read without the policies.
A write by plain SQL gets past this refusal. The next transaction then runs under the policies, because something is hidden, but one that is open already does not.

Run each command where the server's `DATABASE_URL` is set, with the release that serves:

1. Read how it stands with `envoy-dispatch row-security status`.
   It says since when row security is on, or that it is off, names each point in the way of the first private project that Dispatch can find by itself, and lists the rest for a person to check.

2. Make sure of what must be live before you turn it on, since no command can see it:

   - Every server runs a release that notes which item each kept answer for an idempotency key came from, and which items a kept refusal names.
     A refusal without that note counts as readable for 24 hours, and the 24 hours of step 4 cover it only if every server noted the items by the time row security was turned on.

   - Every server runs a release whose lists of agents and issues do not read `session_projects` and `session_reached_projects`.
     `dispatch_app` may not read these tables, so an older server's lists would answer 500.

   - Every server runs a release whose key fill includes `search_records` and `search_opened_hits`.
     The policies cannot tell who may see a record without keys, and a check of the fill does not ask about a table that the fill passes over.

   - Every server reads the block schema through its own pool (`getBlockSchema`).
     The rows of the schema belong to no project, so under the policies a limited person would get an incomplete one.

3. Turn it on with `envoy-dispatch row-security on`.
   It refuses, changes nothing and exits 1 while one of these holds, and says which:

   - A step of the key fill is not finished.

   - A partition has not the policies of its table (`protectPartition`).

   - `dispatch_app` has a right on a table that no request may use: one of class `RowSecurityServer` without `Requests`, or one whose entry says `ClosedLater`.
     No policy judges the rows of such a table.
     A later release closes the tables with `ClosedLater`, once none of their handlers reads or writes them in a request.

   - The database has no validated checks of the stored keys.

   No migration makes those checks yet, so it refuses always.
   If the command ends before it says since when row security is on, run it again: it finishes what the first run left.
The drop runs in the background once the registry has admitted the process and it serves, so it never holds the boot or readiness.
It is `DROP INDEX CONCURRENTLY IF EXISTS`, run through the migration runner's concurrent-index path (`pgmigrate.Locking.ExecIndexDrop`) on one connection of the system pool, under the advisory key `store.IndexRetirementLockKey`, so two processes of a roll never drop one index at once.
It holds off no read and no write of the table.
Each of its lock waits is bounded by `pgmigrate.IndexBuildLockTimeout` (five minutes) and watched by the runner's lock watch, so a vacuum of the table holds it up for at most that bound; the attempt is then deferred and tried again a minute later (`api.IndexRetirementRetry`).
A drop that a stop of the process, a lock timeout in its later waits, a restart of the database or a cancel of its backend cuts short leaves the index standing, not valid, and the next attempt, of this process or the next one to boot, finishes it: a stop ends the drop's context, and pgx then sends the backend a cancel.
A process killed outright does not cut it short: no cancel is sent, and the session reads nothing from its client (`client_connection_check_interval` at 0), so the backend finishes the drop, then ends and frees the retirement's key.

4. Read the status until Dispatch finds nothing open: it also waits for 24 hours with row security on.
   Then check what it lists for a person to check.
   An older transaction that it names has to end first. End one that does not end by itself with `select pg_terminate_backend(<process>);`.

5. Before the first private project or limited person, make sure of what must be live by then:

   - Every server has run for 7 days a release that notes which projects a run of the command bar read.
     An older run names only the projects of its own issues, and its author can read it for 7 days, also after losing a project that it read.

   - Every message server (the listener) runs a release that asks Dispatch's stored privacy answer whether anything is hidden.
     An older one knows only the list of private projects, which says nothing of a limited person or of a project that is being made private.

6. Before that too, say from when every use of a session is known, whichever credential brought it:
   `insert into session_history_complete (complete_from) values (now() + interval '1 minute')`.
   Without this row a new session does not count its person among its readers, so a limited person could not read their own agent.
   Inserted too early, it makes the one person that Dispatch knows of a reader of a session that somebody else used as well.
   So insert it only when all of this holds:

   - Every server records each use of a session.
     The database refuses the row while a session that it covers names one person although it was used before its row was made, and names that session (`session_history_complete_check`).
     Choose a later time then.

   - Every broker keeps for which session and person it issued a token, and each token from before has expired.

   - The hub admits clients through the auth service alone, and every message server checks its callers with the broker.

   - Dispatch reads the broker's record before it shows a session.

   A time still to come leaves out no session that begins before the row is there.

7. To turn it off, run `envoy-dispatch row-security off`.
   It refuses, changes nothing and exits 1 while a project is private or is being made private, or a person is limited, and names each.

Once something is hidden, no rollback goes back past the last release that protects rows.
An older server can name a hidden project in an event, keeps copies in the command bar without their sources, and answers 500 for the lists of agents.

Turning it on or off and a write that hides something wait for each other at the switch's row, so none of them passes another that has not committed.
The write shares the row until it commits (`store.RequireRowSecurity`), and turning it on or off changes the row before it asks whether it may; where it may not, it rolls that back.
Before the row, such a write takes `store.LockRestriction`, the first lock of its transaction, before the lock of any project; turning it on or off does not take that one.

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

## Key fill

One background job of the server (`api.RunKeyFill`) fills the keys of rows stored before their table had key columns.
The [backfill guide](../../../../../docs/site/src/content/docs/dispatch/server/backfills.md#filling-the-keys-of-stored-rows) describes its batches and the progress that `key_fills` holds.
A release that takes a step out of the fill deletes the step's row in a migration, because every row without a `done_at` keeps the fill from being done.

`key_fill_control` holds one row: `paused` says whether that job may run, `duty` and `wal_bytes_per_second` give its pace, and `watched_until` says how long somebody watches it.
Its migration makes the row: paused on a database where `projects`, `issues`, `events` or `agent_sessions` holds a row, and not paused on a new one.
A restart or a later release keeps what the operator chose: a server writes `paused` only where the fill stops itself, as below.
The job reads the row before each batch, so a pause or a new pace takes effect at the next batch, with no restart.
While the fill is paused, the job fills no row and reads the row again every five minutes, plus up to 10%; each process that runs it logs `dispatch: the key fill is paused` once for each pause.
A program that watches the fill sets `watched_until` and moves it on; once that time has passed, the job is paused as with `paused`, and the log says that its watch has ended.
An empty `watched_until`, the default, asks for no watch.
`first_started_at` and `size_at_first_start` (bytes) are for that program alone: the server neither reads nor writes them.
A full member who sees every project reads and writes a row without keys as before, so a paused fill hides nothing while every project is public.
`store.KeyFillsDone` answers false while `paused` is true, even where every table has its `done_at`; it does not look at `watched_until`, because the watch ends with the fill.
It says that the walks have ended, not that every row has its keys: a row that names a source which nothing knows yet stays without keys, and `key_fills.unsourced` counts it. The checks of the stored keys that a later release adds are the proof, once they are validated.
If the row is missing, the job logs an error and stops until the process restarts, and `store.KeyFillsDone` answers false.
The pause, the watch and the pace also hold the worker of the session tuple marks, below, while everything is public; a direct call of `Store.FillKeys` reads none of them.
A batch may take half of the server's `deadlock_timeout`, 500 ms by default, and one row of `search_items` that needs longer may take 5 seconds (`FillRowLimit` in `row_security_classes.go`, which says when a table may have one).

The fill changes nothing but keys, and it checks that in each of its transactions before it commits (`key_fill_guard.go`).
It locks its table and the tables that take keys from it in `ROW EXCLUSIVE`, so no trigger can be added to them until the transaction ends.
A save takes the same mode, so it never waits for this lock; a migration that changes one of these tables waits until the batch ends.
It then reads the triggers that run before an update of the keys, since only those can change another column of the same row, and takes only its own and the ones with a reason in the class list (`JudgedTriggers`).
Where a table has such a judged trigger, it compares each written row with the row before, without the key columns.
After its writes it runs every deferred trigger and compares PostgreSQL's counts of written rows with its own: its table has as many as the batch gave keys, each table that takes keys has as many as the propagations report (`dispatch.keys_passed_<table>`), and every other table has none.
PostgreSQL counts only with `track_counts` on, so the fill refuses to run without it.
A `NOTIFY` and a step of a sequence are not counted.

A batch gives way to the migrations.
It takes the key of the migration runner first, shared and without waiting (`key_fill_turn.go`); while a migration runs, the fill waits, says `a migration` in `key_fill_control.waits_for`, and tries again each second.
The runner itself never queues for its key: it tries, and sleeps up to a second between two tries.
So the fill and the workers of the session tuple marks share one turn in the whole cluster, and nobody begins a batch until a rest has passed that is as long as the last one took (`rest_until`, `rest_by`).
Whoever wrote the batch pauses at least as long too, so a `duty` above 0.5 has no further effect.
During the fill the runner's log can therefore say that another runner holds the migration lock, and its migration begins a few seconds later.
While anything is private, a session tuple worker takes neither turn nor key, because a mark that waits for a migration would show or hide its rows wrongly for that long.

A transaction that fails the check of its rows is rolled back, and the whole fill stops: the server sets `paused` and writes the reason, with the table, into `stopped_because` and the log, and `store.KeyFillsDone` answers false.
A step whose statement fails at three tries stops the fill in the same way, with the step and its SQLSTATE as the reason, unless the error can pass: a lock, a deadlock, a limit of time, memory or disk, a server that stops, or a broken connection.
Such an error leaves the step for the next round, five minutes later.
A step that writes the same number of rows in three passes over its table one after another does not stop the fill, but the log names it (`it may never end`): a person has to look at it.
Nobody can start the fill again while the reason stands, because the table refuses `paused = false`.
Whoever has repaired the cause clears the stop with `envoy-dispatch key-fill clear-stop --stop '<the text of stopped_because>' --repair '<what was repaired>'`, and then starts the fill as in step 3 below; `last_repair` keeps both texts.
The command refuses a text that is not the stop that stands.

An agent session that wrote before it had a row in `agent_sessions` gets its project from its earliest entry in `events` that notes one (`Store.PlaceSessions`).
Only a broker's token of exactly one project notes a project on an entry, so the entry proves what a use of that token would.
`target_project_keys` proves nothing by itself: it also lists the projects of a person's token and of a token of several projects.
Where an entry names no project and its session has no row, only that row could say the project, so the entry's trigger leaves its keys empty until the fill of its table has started (`key_fills.started_at`), and the fill then gives it its keys.
An entry that is written after the start, by a session that still has no row, belongs to its session alone.
A message to an agent waits in the same way for the agent's row, because it takes the agent's project where it names none, and the message's events wait for the message.
A search of an agent waits too: until the fill of `search_records` has started, its record has no `maker_key` while no session row names the agent's project.
After that start an agent without a row is unknown, and its searches get the project `*`, which only a reader who sees every project, or that agent, passes. The fill counts and logs those that it finds.
Two callers place such sessions: the step `agent_sessions_projects` of the fill, and `Store.FillSources`, which fills what a run of the command bar copies even while the fill is paused.
Both place a session before they fill a row that takes its project from it, because the fill passes by a row that has its keys.
A request waits for `Store.FillSources`, so that one stops after 5 seconds and says which sources still have no keys: one slow row alone can take three and a half, and the placing of a session that another transaction holds a minute.
It makes no row for an address that no session has written from, because such a row would say that Dispatch knows a session of that name.

The error text of a delivery belongs to whoever wrote it, and `error_author` says who that is.
A text from before that column gets its author from the newest receipt in `events` (`comment.delivery`, `message.delivery`) of the same attempt that has the same text.
The steps `comment_deliveries_error_author` and `message_deliveries_error_author` do that just before the step of their table, and so before `events`, which takes projects from the deliveries.
Nobody knows who wrote a text without such a receipt, so its delivery gets the project `*`, which only a reader who sees every project passes. The fill counts and logs those rows.
Where Dispatch wrote the text itself, the receipt names whoever asked for the delivery.
No comment list shows the author, so this leaves a list's mark and its ETag as they were (`comment_side_table_watermark`).

Session tuple marks have a worker of their own (`api.RunSessionTuples`), which checks `session_tuple_marks` every second for the process's lifetime, also after all fills end.
A mark keeps `made_at`, the start of the transaction that first made it, across a repeated session change and every committed step.
With no private project, no latest privacy preparation in `preparing` or `committed`, and no limited member, the worker takes turns with the key fill.
It begins once the fill has reached `graph_tuples`, its last table, and goes on after the fill has ended.
It reads `key_fill_control` before each step, so a pause stops it after the step that runs, and it keeps to the `duty` and the `wal_bytes_per_second` there.
A `watched_until` that has passed stops it too while a fill is left to do; once every fill is done, it works off marks whatever `watched_until` says.
The fill writes no batch of `graph_tuples` while a mark is left, also one that is made in the middle of the table, so one pace holds both.
A step writes every tuple of its session again, and the fill then passes over a tuple that has its key, so together they write each tuple once.
While it waits, the fill logs `dispatch: the key fill waits until no session tuple mark is left` each minute, with the number of marks and the session of the oldest.
A mark whose step fails each time holds the fill there; the worker logs `dispatch: session tuple step failed` with the session and the error.
In every other state the worker goes at once and without the pace, also while the key fill is paused.
`KeyFillsDone` also answers false while any mark exists, so its answer can go from true back to false: a session that names more than 200 tuples gets a mark each time its keys change, also long after the fill.

A session change counts up to 201 naming tuples under its row lock, then makes or resets its mark before it touches other tables, including its node.
Up to 200 tuples are stamped in that commit when no mark exists; a session's node leaves those tuples to the session once the session has a row.
Before the tuple fill starts, an existing unfilled session's first keys may pass over tuples, but a session-row insert never does.
`StepSessionTuples` locks the mark and advances a committed cursor over `graph_tuples_as_of_in`, then `graph_tuples_as_of_out` excluding values.
Both lists order by `kind, at desc, seq desc` after their fixed session address.
The step updates by `seq`, waits for concurrent tuple versions, and sets the fill's lock and transaction timeouts so it gives way before a deadlock check.
A step whose tuples take longer than that tries half as many on the same connection after one second, down to one tuple, which it tries eight times.

After each batch, one that failed included, the job sleeps as long as the `duty` and the `wal_bytes_per_second` that it read before the batch ask for.
`duty` is the share of its own time that the job spends in batches, from 0.001 to 1 (default `0.25`): the job sleeps at least the batch's duration times (1/duty − 1), and never less than the batch's duration, so a `duty` above 0.5 has no further effect.
`wal_bytes_per_second` is the write-ahead log (WAL) rate that the job paces to, above 0 (default `2097152`, 2 MiB).
WAL is measured for the whole cluster, including other writers.
The [meaning vector fill](#meaning-vectors) has a duty and a rate of its own, and neither fill knows of the other.
So with both running at their defaults, they can spend up to half of the time in batches and average up to 4 MiB of WAL a second between them.
Where their batches overlap, each also counts the other's WAL and sleeps longer, so both take longer to finish.
Run one at a time where the database has little room.

Start the fill on an existing database only once every server that runs records each session's use, with no older server left, and the triggers of the graph's tables are installed.
A server that records each use registers that in `server_process_session_recording`, so all of them do once this finds no row: `select instance, commit from server_processes p where not exists (select from server_process_session_recording r where r.instance = p.instance and r.session_recording = 1);`.
Both come in releases after the one that brings the fill.
A session that writes after the fill has read its entries, and before its use is recorded, would stay without a row, and `graph_tuples`, the last table, would stay without its keys.

A request records its session's use before it writes anything, because a row that names the session takes its project from that record.
A check that can still refuse the request records none.
While everything is public, a request whose session's use is not recorded within 200 ms of waiting for a lock, or within a second in all, goes on without the record, and the session's next use makes it.
What that request writes can keep the session alone as its owner, so each case is a warning, `dispatch: a session's use was not recorded, so the request goes on without the record`, with its `reason` (`lock`, `time` or `error`) and the `count` of such cases with that reason since the server started.
Once a project is private or a person is a limited member, such a request is refused instead.

A change that adds a step to the fill is released before the fill starts, or its migration sets `paused = true` in `key_fill_control`.
After the fill has ended the row is not paused, because the walk of later session tuple marks needs that, so the servers of such a release would begin the new step at once, with nobody watching it.

To run the fill, as the tables' owner:

1. Read `select paused from key_fill_control;` and `select count(started_at) from key_fills;`: the fill has not begun while they say true and 0.

2. If the meaning vector fill is running, pause it with `update meaning_vectors_fill set paused = true;`, which also holds back each partition's first index build.

3. Start the key fill at the pace that the row holds with `update key_fill_control set paused = false;`, or give the pace in the same statement:
   `update key_fill_control set duty = 0.25, wal_bytes_per_second = 2097152, paused = false;`.
   The first batch can start up to five and a half minutes later, when the job next reads the row.

4. Watch the `dispatch: key fill` log, replication lag and free storage, and read `select table_name, next_block, filled, unsourced, done_at from key_fills order by table_name;`.
   To change the pace, for example to half the default, run `update key_fill_control set duty = 0.125, wal_bytes_per_second = 1048576;`.
   It holds from the next batch; a sleep that has begun keeps its length.
   To pause the fill, run `update key_fill_control set paused = true;`.
   Set `paused = false` to go on from the last committed batch.
   If the log says that the watch has ended, run `update key_fill_control set watched_until = null;` to go on without one.
   If `select stopped_because from key_fill_control;` gives a text, the fill has stopped itself: repair the cause and clear the stop, as above.

5. Once every table has its `done_at`, set `paused = false` on `meaning_vectors_fill` if step 2 paused it.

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

