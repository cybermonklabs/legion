# Dispatch store

**Name a new migration for the UTC instant it was created.**
Use `migrations/<UTC timestamp>_<name>.up.sql`, with the timestamp in `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`).
Two open pull requests that take the next number can collide without a Git conflict, whereas timestamps from different seconds sort separately.
Give each migration's own `.up.sql` a header that describes it, as `0129_document_edit_notices.up.sql` does, rather than adding its description here, so concurrent migration authors do not edit one shared section.

Where two open pull requests each add a migration, T1 below T2, and T2 deploys before T1 merges, a deployed database applies T2 then T1, but a fresh database usually applies T1 then T2.
Do not depend on a migration in a concurrent pull request; write a migration that needs another's effect after that migration merges.
A file that replaces a function of `onePlanFunctions` names both of its settings in its text (`TestNoLaterFileTakesTheSettingsOfAKeyFunction`), because `create or replace` drops the settings that the text leaves out. A file with a lower number than `20261231060000_one_plan` would drop them in production alone: a fresh database runs `one_plan` after it and has them again.
Where an open pull request already adds the index that you need, carry its migration file with the same name and the same bytes: whichever merges second then adds nothing, and a copy that gives the index another name would build a second index on the same rows.

Two runs at once on an empty database that each ran `create table if not exists schema_migrations` outside the runner's advisory lock would race on the catalog, and the loser would fail on `pg_type`'s unique index.
Widening `schema_migrations.version` from `integer` to `bigint` rewrites the table, which holds at most one row for each version.
The table's identity columns (`pgmigrate.IdentityColumns`) are nullable text with no default, so adding the ones a table lacks changes only the catalog, and an older runner, which names its columns in its insert, still records its rows.
The `ALTER TABLE` that adds them takes ACCESS EXCLUSIVE, so a session that holds a lock on the table, such as a running `pg_dump`, can exhaust the lock-retry budget; that failure is no identity refusal and calls for no database reset.
`readSchemaVersion` casts `max(version)` to `bigint` because a connection that prepared the read before the column was widened would otherwise fail it with `cached plan must not change result type`.
`/healthz` reports `schema_version` as the highest applied version (`max(version)`), not proof that every lower version has applied.

`baseline prove` compares graph facts by `dbcompare.GraphFactPosition`: an insert that selects its facts with no `order by` numbers them in the order in which it reads the rows, and an upgraded database can hold the same rows in another order than a new one.
It keeps the sequence number of a graph fact in the comparison unless its predicate's history holds only schema values with no source event: a finding's sequence number orders it within its lens.

**A migration that makes a table, a partition or a view gives it a class.**
Add its entry to `RowSecurityClasses` in [`row_security_classes.go`](row_security_classes.go): whose rows it holds, and which row gives each of them its project.
`TestEveryTableIsClassedForRowSecurity` compares the list with the tables, partitions and views that a migrated database holds in `public` and no extension owns, and plans a join of each keyed table that is not a view to each parent and target that its entry names.
`TestTheDatabaseHoldsWhatTheGeneratorRenders` compares each generated function, and each generated `create or replace trigger`, with the one that a migrated database holds.
The triggers of a table are made from its entry.
After a change of an entry, write them with `go test ./internal/dispatch/store -run '^TestContentRowSecurityMigrationMatchesRegistry$' -update-content-row-security`.
A file that `main` holds stays as it is: the changed function goes into a new migration.
When a pull request that changes this package is ready for review, the required `ci` runs these three tests and the other checks on two lists in [`BUILD.bazel`](BUILD.bazel), each list in its own small target.
A check of the entries on neither list runs only in the medium `store_test`, which the required `ci` does not run.
`store_generated_sql_test` (`_GENERATED_SQL`) runs the checks that parse or render SQL: the two tests above that compare the triggers with the generator, the checks of the propagation and stamp SQL that the entries render, and the two that check the function list: `sqlfunctions_generated.go` against the migrations, and the classes the migrations give their functions against a migrated database.
It runs the plain build, because the server runs neither the parser nor the renderer, and the race detector slows these checks down: it makes the SQL parser slow ([`ARCHITECTURE.md`](../../../ARCHITECTURE.md)), and `TestEveryTableWhoseRowsAWriteLocksHasAPlaceAndItsPrimaryKey`, which installs the propagation and the stamps that the entries render, took 22.2 s under it against 8.9 s in the plain build.
`store_table_classes_test` (`_TABLE_CLASSES`) runs `TestEveryTableStatesItsClass` and the other tests in its list under the race detector.
A new check of the entries that the required `ci` must run goes on one of these lists: on `_GENERATED_SQL` when it parses or renders SQL, and else on `_TABLE_CLASSES`.

**A row whose required source nobody stores is closed, and its trigger never refuses its save.**
A foreign key that holds the source still refuses it, as for an entry with `Unfound: heldByForeignKey`.
An entry says in `Required` when a row names a source. Where no such row is stored, the trigger writes the closed mark `!` (`NobodyTarget`), which no reader has among their projects.
It writes the same mark into a row of `issue_facts` or `issue_filings` whose root or filer is no issue (`NobodyWhen`).
Under the row policies nobody reads such a row once something is private, and it is missing from the numbers of its project for everybody until it is written again with the issue there.
The closed mark `!` stands in a row's home key or among its target projects, and nowhere else: a row with `!` as its home has no owner and no parties, and neither `owner`, `parties` nor `target_parties` ever holds it.
`copied_project_keys` holds it only where the server wrote it, into a copy that nothing can work out again, as that of a Going run, request or plan. No trigger removes such a mark.
A trigger never copies the mark from a source, because the copy would keep it after the source has come. The copy stays unfinished instead, and the next trigger that runs for the row reads the source again.
A source that is stored and has no keys yet gives no mark: the row waits for its keys.
Set `Late` on an edge where a save can write the row before its source: the insert of the source then replaces the mark.

**Keys that the key fill gives are never decided from a row that is not there yet.**
In a table with `Writer`, an entry that names no project takes the project of a session: of the agent that wrote it, of the agent that a message goes to, or of the agent whose conversation a file is put into. A delivery also takes the project of the agent that wrote its error text, and a definition that of the agent that answered it (`awaitedTextAuthorStep`). While that session has no row in `agent_sessions`, or a row without a project, the entry keeps no keys, and what its trigger found out about the recipient is not kept either (`awaitedSessionStep`).
The key fill makes the rows of the sessions and gives them their projects before it begins the entry's table. From that beginning on (`key_fills.started_at` of the table) a session without a project is known to have none, and the entry belongs to its writer alone.
A function that reads `agent_sessions` needs an entry in `sessionEntries` (`row_security_awaited_session_test.go`), or a reason why the lack of a row decides nothing.
The source of an issue that an agent holds has no target projects while its request stores no source of the kind `session` (`unnamedHolderStep`): the answer can name that agent, and once the agent lets the issue go, no row says who held it.
A source that names an agent has to be written before the one of the issue, and a source that is finished stays finished when an agent takes the issue later.

**A transaction that deletes a row after the rows below it takes that row for itself first.**
A trigger shares the row that it takes keys from (`for key share`). That conflicts with the delete of the row and with a change of a unique key of it, and with no other update.
The removal of a document (`api/documents/artifact_removal.go`) is the one place that deletes in this order.

The digests in `testdata/older_migration_bodies.txt` are `migrationBodyChecksum` of each file that `testdata/older_migrations.txt` lists, at commit `8e961beb11c11a026ebb7451afc514909a70033c`; never refresh one to make a changed migration pass.

`envoy-dispatch` must refuse a subcommand that it does not know rather than serve: an image that predates the subcommand would otherwise boot, and with the migrate step off migrate, when a deployment asks it for that subcommand.

Where a deployment runs the migrate step (`envoy-dispatch migrate` under `DISPATCH_MIGRATE_STEP=on`) as a Job before its rollout, the Job's `activeDeadlineSeconds` bounds the whole run, its retries included, and counts the pod's start too: the wait for a node, the image pull and the start of the cloud-sql-proxy sidecar.
It ends the pod and not a statement that PostgreSQL already runs: a concurrent index build runs on and holds its lock, and the next Job waits for that lock.
The run's own work has what is left of that deadline after its pod has started and after any earlier attempt in the same Job, so plan everything that one run does, every pending migration and release pass included, against the deadline less the slowest start of the migrate pod seen on earlier applies.
A run that outlasts the deadline fails the Job, so the apply fails without rolling the app, and the earlier build serves on.
Data work that could outlast it runs outside a migration, in committed batches that a later attempt resumes: as a background job of the server, as the boot repairs do (`bootRepairJobs` in `packages/envoy/cmd/dispatch/boot_repairs.go`, each attempt under its lease through `duty.Exclusive`), or, where the release must not serve before it is done, as a release pass (`releasePasses` in `packages/envoy/cmd/dispatch/release_passes.go`), which runs in the same `envoy-dispatch migrate` run and under the same deadline.
An index build on a table larger than 64 MiB runs outside the run too, except the few that the step makes whatever the size of their table: the run records the marked build as owed, and a background job of the processes whose roles include `worker` builds it ([Background index builds](background-index-builds.md)).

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

The required `ci` job uses Squawk to check new, non-baseline Envoy migrations in `migrations/` directories outside `testdata/`.
A reviewed statement-local exception in a new migration uses Squawk's `-- squawk-ignore <rule>` comment on the line of the finding or the line before it.
An exception in a new migration that removes, renames or changes a type also names a release ([Rolling releases](#rolling-releases)).
The [Squawk driver](../../../scripts/squawk-migrations.sh) applies its historical exceptions to the linter's input by file, checksum, line and rule, leaving each migration's bytes intact.

A waiver of Squawk's `require-concurrent-index-creation`, `-- squawk-ignore require-concurrent-index-creation` beside a build without `concurrently`, gives in its reason the table's size in production, summed over its partitions for a partitioned table, and a reviewer accepts it for at most 64 MiB (`store.LargeTableBytes`).
No program refuses a plain build after the merge.
One that gets past Squawk and its review, through a wrong waiver or in a function or `do` body, holds the writes to its table for each statement and each try, up to the runner's statement bound of 5 minutes (`pgmigrate.MigrationStatementTimeout`) or the longer bound its migration sets.
A build on a table larger than 64 MiB is a marked build in a migration of its own ("An index on a large table can be built concurrently", below).

The migration-lock test's held list (`heldRelations`) names tables that long reads hold: add one that a long read comes to hold, if a migration in `testdata/older_migrations.txt` creates it.

The migration-lock test permits ACCESS EXCLUSIVE on the `graph_edges` view because a production sample found no holder in 66.5% of samples, with unheld gaps up to 9.2 seconds.
That test passes over an ordinary migration only when the older release held an identity that it accepts and the same body, because a replaces line alone also accepts rewritten SQL, whose locks the test must check.
It digests the body itself: `pgmigrate.WithoutComments` reads a dollar-quoted string as SQL and can erase a changed literal in it, while `pgmigrate.Statements` preserves quoted bodies.
PostgreSQL ends a `--` comment at a carriage return too, so the digest treats what follows one as SQL.

A migration that creates, replaces, renames or drops a function can change which functions write or lock: run `go generate ./internal/dispatch/store` from `packages/envoy` and commit `sqlfunctions_generated.go` ([Statement classes](#statement-classes)).

`go run` exits 1 whenever the program it runs fails, so under `go run` the pre-merge check `edited-migrations` reports its exit 2, a check it could not make, as 1.

A migration that has run in production is not changed; a later migration corrects it.
Where it has run on other deployed databases alone, an edit that keeps its first identity in a `replaces` line can be reviewed if a later migration restores each of them and a test reaches the same end from every history.
Before it has run on any, or where it fails on a deployed database, an edit with its `replaces` line is allowed, and its author says what a database keeps that ran the first text.
The author writes it in the header of the edited file, and the reviewer asks for a later migration that clears it where it matters.
An edit that repairs a failed concurrent index build keeps the line `-- pgmigrate:non-transactional`, the index's name and its table; otherwise the failed build's invalid index stays.
A run that was killed can leave a finished index that no version records, and an edit does not replace it: the author looks at the table's indexes first, and where it stands, a later migration corrects it.
That migration builds the index under another name, because the runner skips or refuses a build whose index name is taken.
A release then retires the old index ([Retired indexes](#retired-indexes)): one that a migration drops is owed again, and the background job builds it again.
The statements of a baseline, and of a file that it covers, are not edited.
An edit leaves `earlierTexts` as it is, so the version table names the first text as applied, whichever text ran.
Squawk reads added files only, so the reviewer looks at the locks of an edited one.
`/healthz` names the commit that production runs, and `git cat-file -e <commit>:<path of the file>` tells whether that commit holds the file.
If it does, the migration has run, but the index that it builds can still be owed ([Background index builds](background-index-builds.md)).
If it does not, the migration has not run, unless a later release was rolled back or ran only a part of its migrations; `schema_version` does not always show that, since a file that merged late runs first and leaves the number as it was.
[`envoy-dispatch versions`](../../../../../docs/site/src/content/docs/dispatch/running-dispatch.md#migrations), run with an image that holds the file, settles both: a migration that it does not list as pending has run, and the log of a failed run names the one that failed.
For a marked index build, a version that it does not list as pending is recorded, but its index can still be owed.
The author puts the answer in the pull request.
The author runs `envoy-dispatch versions` before an edit is accepted, because a commit without the file does not show that the migration has not run: `envoy-dispatch migrate` applies the migrations first, and where a later step of it fails, the old build goes on serving.
For a marked index build, the author also reads in the catalog whether the index is valid.
Where the build of that index failed on a deployed database and the index is not valid, an edit of the file with a `replaces` line is allowed if it keeps the index's name, its table and whether it is unique, and the job of the next release builds the edited text.
The row of the build in `index_build_declarations` keeps the first text's answer to whether the index is unique, so an index that lost its `unique` would read as overdue for good.
To change any of the three, a marked migration of its own declares the index under a new name, and the release retires the old name ([Retired indexes](#retired-indexes)).
The job of the running release can still finish the old text after that look, so the author reads the index's definition in the catalog again after the release, and a later migration corrects it where it is the old one.
Where the index is valid, the job leaves it as it is, so a later migration corrects it.

A concurrent index build must say `IF NOT EXISTS`, because the version of a build that the step makes is recorded after it: where that record failed, the next run of the migrations builds again and must pass over the valid index.
For a rename or an edit, keep existing replaces lines in order and append the previous file's identity, below every `-- pgmigrate:` line, because a database may have recorded or applied any of those texts.
After a duplicate version, keep the version that merged first because a database may already record it; rename the other file under the set's naming rule.
An editor swap file in `migrations` is embedded, since `all:` takes names that begin with a dot or an underscore, and stops the binary from booting: remove it and rebuild the binary.
Keep symlinks out of `migrations`: `go build`, which makes the released image, embeds none, so that image never runs the migration, while a Bazel build follows one and embeds its target's text.
In a checkout, `go test` also refuses a symlink; the Bazel test does not, because Bazel resolves it.

The runner bounds each lock wait of a transactional migration (`pgmigrate.LockTimeout`, `pgmigrate.FirstLockTimeout` for its first lock, or the `lock_timeout` that the migration sets itself) because PostgreSQL queues the later reads and writes of transactions that hold no lock on the table behind a waiting ACCESS EXCLUSIVE request for their table.
After a lock timeout it ends the attempt and releases its advisory key before it diagnoses the holders and pauses, so the queued requests can run.
A lock that is refused at once (`nowait`) is tried again after 200 ms (`pgmigrate.LockRefusedRetryPause`), unless the lock watch saw that attempt wait.
The pause after such an attempt, after a wait that timed out or after a lost deadlock starts at 2 s and doubles up to 10 s (`pgmigrate.LockTimeoutRetryPause`, `pgmigrate.LockTimeoutRetryPauseMax`).
A holder that is a prepared transaction goes unnamed, because `pg_stat_activity` lists none.
The creation of `pg_textsearch` has a retry budget of its own: a boot goes on without the extension, so a creation that waits must not spend the retries that a migration needs.
Past the retry budget's cut, its lock watch cancels the runner's own wait only where that wait holds readers up: cancelling any other wait frees no reader and can keep the migration from ever applying.
It leaves out an ACCESS EXCLUSIVE lock on a relation that the attempt itself created, because no reader can see that relation before the commit.
It cancels the runner's own wait only where that wait began before the watch's last reading that answered with a row, or before the watch's own connection, because a reading that it gave up on can still run in PostgreSQL and would otherwise cancel a later statement's wait.
That comparison uses the database's wall-clock times, so a clock that steps back can cancel a wait too early.
A lock granted just before the cancel can make it stop the statement's work, or the runner's next statement, instead; a transactional migration then rolls back.
Its dial for that cancel has no bound of its own, so that a machine that connects slowly still cancels the wait.
Each reading of the watch in one of Dispatch's runs can cancel a background index build, and the watch logs that cancel from the reading's answer.
So when the statement returns, the watch lets a reading in flight finish within its bound.
That reading is a real query, so its bound runs on the wall clock whatever clock the `Locking` holds.

A vacuum holds a lock on each index of its table, which some forms of `ALTER INDEX` wait for, so the runner's inferred SHARE UPDATE EXCLUSIVE lock covers the table of an index that such a statement names at the top level or in a `DO` body, also in a dollar-quoted text directly after `EXECUTE`.
If the first statement is `LOCK TABLE … IN ACCESS SHARE MODE NOWAIT`, the runner executes it before taking the inferred locks and infers those locks from the remaining statements.
The first lock does not cover a table that only SQL built at run time names, nor one that `TRUNCATE … CASCADE` or `DROP TABLE … CASCADE` reaches only through that table's own foreign key, although PostgreSQL locks it ACCESS EXCLUSIVE, so an autovacuum of it can still hold up the migration.
A routine autovacuum skips a table on which the first lock is held, and an `ANALYZE` waits for that lock.
A stronger lock that the migration then takes goes ahead of a request that its first lock holds up.
`nowait` is refused beside a vacuum and never cancels it, so a migration that locks its tables that way rests on the first lock to cancel a routine autovacuum.
The first lock skips a table on which the runner's login holds none of `UPDATE`, `DELETE` and `TRUNCATE`, since PostgreSQL can refuse the lock to a login without such a privilege.

Each `<version>_<name>.down.sql` is a script an operator runs by hand, and no runner applies it.
Read its header first, since a down file can delete data for good, and run it only once no process serves a build that uses what it removes.

**A SQL function runs wherever a trigger calls it, not only for the table in its name.**
Before you say what a migration that replaces a function costs, search the migrations for the function's callers, up to the triggers and their tables.
Then count its calls with `set track_functions = 'pl'`, as `internal/dispatch/api/tests/projects/issue_components_test.go` does.
`comment_list_mark_scope`, for one, runs for the writes of asks, messages and documents and for some writes of graph nodes (`graph_nodes_scope_marks_*`) too, and twice for each document inserted (the trigger `artifacts_scope_marks`).

**A rollback run by hand is one transaction.**
Run a `.down.sql` file with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1 --single-transaction -f <file>`, as the login that runs the server's migrations, also where its header names another command, but for the `text_trees` recovery and the `issues.search` rollback below, and again where it ends on the lock timeout.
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
Such a file keeps its version row, so no run builds the index again in the step.
Where the file drops the index of a marked build that the release does not retire, the index is owed again, and the background job of each process whose roles include `worker` builds it ([Background index builds](background-index-builds.md)): such a down file does not take the index back, and the way back from it is its retirement ([Retired indexes](#retired-indexes)).
Run no statement of an owed index by hand, which would race that build.
For a file that contains its own `BEGIN` and `COMMIT`, which `grep -lix 'begin;' internal/dispatch/store/migrations/*.down.sql` finds, omit `--single-transaction`: psql's documentation says that the option does not have the desired effect on such a file.
With `ON_ERROR_STOP`, psql stops at the failed statement and the file's open transaction ends with the session, so nothing of it stays.
The `issues.search` rollback, `20261231101500_issues_search_spec_trigger_off.down.sql`, commits inside its `DO` block, which PostgreSQL refuses inside a transaction: run it with the command its header gives, without `--single-transaction`.
A run of it that stops keeps what it committed and leaves its version row, so run it again until that row is gone.

**A cold migration of the whole set stays under 20 s.**
`//packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test` counts the shared-buffer blocks that the migration of an empty database hits or reads; it times nothing, and its result is cached on its inputs.
It fails above the bound, which is the 20 s figure of the recorded calibration (`cmd/coldmigration/calibration/calibration.json`), rounded down to a thousand.
It fails too while that calibration measured another baseline than the newest of the set, because a block of a baseline takes less time than a block of the files that it replaces.
`store_calibration_test` refuses such a set too, because the required check `ci` runs only the small tests of the packages that a change touches, and a new baseline touches this package and not that of `coldmigration_test`.
`calibration_test` makes the same check for a change of `calibration.json` alone, which touches the package of the calibration and not this one.
`ci` does not run `coldmigration_test` for a new migration, because a count above the bound would then stop every author of one.
A calibration times the migration in three CI jobs, each on a runner of its own, with the race detector on as in the store's tests (`cmd/coldmigration/calibration.workflow.yaml`); the job with the lowest 20 s figure counts.
The jobs run on `ubuntu-24.04`, the runner of the job `ci`, also while `ci` sends those tests to the build service.
The correction gives each record the pace of `ci`, and `ciOverReference` is that of its slower place.
No test target runs a calibration, because it replays every migration file, and its time grows with each one.
The n s figure is the lower of B × n / T and B + (n − T) / c: the set as built takes B blocks in T s, and c is the time that one more block takes, from a replay of the whole set without its baselines, or of its newest 300 files where those cost more.
Both T and c count for a machine as slow as those of `ci`, because other work on a machine makes each block slower: one set took 7.72 s to 10.35 s on three machines with the same processor and the same count of CPUs.
The reference is a replay on the busiest machine that a calibration met, at a load average of 112: 1,241,008 blocks in 26.65 s, on which the set as built took 10.35 s for 1,037,501 blocks (`reference` in `cmd/coldmigration/calibration/calibration.go`).
Each read of a record corrects its T and c with the ratio `ciOverReference` (`LoadFactor` in the same file), so a new ratio changes the bound in force with no new calibration.
The replay runs no baseline, so a new baseline does not change this correction; but it grows with each migration, so files whose blocks cost another time than those before them move the correction too.
No later record replaces the reference, and the command never writes the ratio, which is 1 or more.
Measure the ratio again, before the next cut, after a change of the runner or of the tests' PostgreSQL that changes the time of a block, or when `ci` moves these tests to another class of machine.
A new calibration does not show such a change, because the correction divides by the record's own time for a block.
For that, read the time of the case in every `ci` run of a span of days that really ran it, and in the failed runs too, because they are `ci` under load.
The ratio of one run is its time, less 0.4 s for the copy and the test, over the time of the reference for the same count of blocks.
Take that time from the record in force: its T, less c for each block that the run's set lacks, or plus c for each that it has more, both times the reference's time for a block over that of the record's own replay.
For each class of machine, take the ratio that 95 of 100 runs do not pass; the higher of these, and at least 1, is `ciOverReference`.
The highest ratio is no measure of `ci`, because it only grows with each run that is read.
A new baseline needs a new calibration.
A change that only adds migrations needs none.
A cut is due when the count in the log of `coldmigration_test` reaches the 12 s figure, which the log gives too: above the bound, `coldmigration_test` fails in `main`'s own run (`.github/workflows/main-cache.yaml`) for each change that reaches the store, and a cut can have to wait for a deploy.
A baseline takes many blocks of its own, so a cut gains little until many files stand after the newest baseline.

**An empty database starts from the newest baseline.**
A baseline is one schema file in place of the older files that it names.
A database whose `schema_migrations` records no version runs the newest baseline's statements in one transaction, and then applies, in version order, each file that the baseline does not name, also one merged later with a lower version.
Every other database never runs the baseline's statements: it applies each file it lacks, and records the baseline once it records every file the baseline names.

To make the next baseline, or to calibrate the newest one again, run this command from the root of a checkout, and do what it prints:

```sh
go run ./packages/envoy/internal/dispatch/store/cmd/baseline cut
```

Each run first fetches `main` and the release tags from `origin`, because an older copy of `main` would give a smaller cut, or hide that `main` changed a covered file.
A baseline covers only files that every deployed database ran, because a file that one of them still lacks can need an edit, and the baseline would keep the result of the older text.
So the source of a cut is the newest commit of `main` whose files all of them record, and a file that merged late with a low number stays out of it until a release ran it.
The proof of a new baseline compares it with the texts of that commit, and does not see an edit that a covered file got on `main` later.
So each later run on the branch names the covered files in which `main` changed a statement after that commit, and a change that alters the schema or the rows of a new database needs a new cut.
A baseline carries the rights that its files give.
`pg_dump` writes each row policy, and each `GRANT` and `REVOKE` on an object in the database that a clean server shows, with the exceptions below.
The baseline repeats from the files what no dump holds, such as the statements that make the roles `dispatch_reader`, `dispatch_app` and `dispatch_row_limited` where the server has none, the one that lets the server's role act as `dispatch_app`, those that revoke rights from these roles, the one of `20261224031500_role_statement_timeout` that gives the server's role its `statement_timeout` in the database, the one of `20261230125920_one_process_maintenance` that gives the database its `max_parallel_maintenance_workers` (from the first cut that covers that file), and those of `20261130131125_pull_request_texts` that refuse a database whose encoding is not `UTF8` or whose collation folds ASCII letters in another way than `C`.
Those that make a role, with the other statements of the same entries of `guards`, come before the baseline's first object; after its data, indexes, triggers and policies come the others, then the dumped rights, and last the blocks of `20261229060001_check_scope_trigger_owners` and `20261230112931_search_upkeep_function_owners`.
So the two that revoke the rights of `dispatch_reader` on the tables and sequences of schema `public` run after every object and before the dumped rights, because a default right that names this schema opens each table to the role as it is made.
Where default rights that name this schema (`IN SCHEMA public`) already open its tables to `dispatch_reader`, therefore, a table that a covered file makes after `20261224052013_dispatch_reader_columns` keeps the right that they give in a database that the files built, and lacks it in one that the baseline built.
The grants of `20261225163000_request_roles` to `dispatch_app` on all tables and all sequences run before the baseline's first object, so the only tables of Dispatch that they reach are `schema_migrations` and `index_build_declarations`, whose rights the baseline's dump does not hold: the cut leaves those two tables out of it, because the runner makes them.
The default rights that this file gives `dispatch_app` are repeated too, after every object, because an object made after them would take rights that the files do not give it; the cut takes them out of the dump: `pg_dump` writes them `FOR ROLE` the role that the cut runs as, which another server can lack.
A clean server shows nothing of a statement that acts on what a server or a deployment had before, or that gives a right which the default already gives, so no comparison of two databases there shows that a baseline lacks it.
Of the statements that neither `guards` nor `dumpedBlocks` declares, the cut therefore takes only the kinds that `carried` lists (`cmd/baseline/varying.go`), and refuses every other one, with its file, before it replays anything.
Add a kind to `carried` where `pg_dump` writes its work, or else declare the statement in `guards`, which makes the baseline repeat it.
In `guards`, an entry with `afterRights` runs after the dumped rights; of the others, one that names a `role` runs before the baseline's first object, and one that names none after the baseline's objects and before those rights.
The proof refuses a baseline that does not repeat a statement which `guards` declares for one of its files.
Those two blocks refuse a server where another role holds `EXECUTE` on a trigger function of schema `public`, or `PUBLIC` holds it on one of the block's own functions.
They stand last in the baseline that the cut writes, after the dumped rights: before them these functions are still open to `PUBLIC`.
So they judge the end state: where a later covered file opens one of their functions, or gives a role any trigger function of schema `public`, the baseline refuses every empty database, and the proof fails.
Declare a block in `dumpedBlocks` instead where the dump holds all of its work and a repeat would do harm: the block of `20261228210345_dispatch_reader_task_workflow_columns` could give back a right that a later covered file takes.
A statement that the cut's parser cannot read, such as a form that PostgreSQL 18 brought, passes only where `guards` or `dumpedBlocks` declares it, or where it begins with `ALTER TABLE`, `CREATE FUNCTION` or `CREATE OR REPLACE FUNCTION`.
An undeclared `GRANT` outside a block passes only in the forms `ON TABLE`, with or without that word, `ON SCHEMA` and `ON FUNCTION`, never on `schema_migrations` or `index_build_declarations`, and only to roles that the baseline makes: `pg_dump` writes no grant that gives an owner what it holds by default, and the role that the cut runs as owns every object that the files make, so such a grant to it would be lost.
An undeclared `REVOKE` outside a block passes only on named tables, columns of tables or functions, from `PUBLIC` or roles that the baseline makes, and without `GRANT OPTION FOR` or `CASCADE`.
One from a role on a function must also give the function's arguments, because the cut cannot follow a function by its name alone.
The cut refuses an undeclared function or procedure whose text holds the word `REVOKE`, because a migration that calls it takes a right away unseen.
`pg_dump` writes the rights that a role has, and never one that a file took away, so on a server whose default rights open new objects to the role, the baseline would leave the object open.
The cut therefore repeats each such `REVOKE` after the baseline's objects and before the dumped rights, so a right that a later file gives back stays (`cmd/baseline/revokes.go`).
It leaves `PUBLIC` out of one on a function, because the dump writes that itself.
It follows a later rename of the object or the column, and leaves out an object that a later file drops.
Where a `DO` block holds the name of such an object, in capitals or not, and the words `DROP`, `RENAME` or `SET SCHEMA`, the cut refuses and asks for a decision: `guards` if the object still has that name after the block, else `dumpedBlocks`, with a new migration that repeats the `REVOKE` where the block only gave the object another name or schema.
It does not follow `SET SCHEMA` or `DROP SCHEMA` outside a block, or an object that goes with another one through `CASCADE`: the first replay of the baseline then fails, or, where a later file makes an object of the same name, the baseline repeats one `REVOKE` too many.
Three more objects can be gone in the same way: a partition that goes with its parent, the sequence of a serial column that goes with its table, and a column that an `ALTER TABLE` drops in a form that the parser cannot read.
Where the first replay then stops with `does not exist`, declare the `REVOKE` in `dumpedBlocks` and not in `guards`, which would repeat it too, also if the command names `guards`.
Then add its file to the list in `TestEachDeclaredStatementStandsInItsFileAndTheCutNeedsIt`, and to the names after `roles` in that test's call of `declaredForNothing`, because the cut does not ask for this declaration.
The proof refuses a baseline that lacks one of these statements.
`pg_dump` writes one `GRANT` for each column; the cut writes the columns of one table with the same right and role as one statement, in the order of the dump, because each statement costs a new database blocks.
`pg_dump` writes nothing that a file does in `information_schema`.
Outside a block the cut refuses each undeclared `GRANT` and `REVOKE` on this schema, or on an object that the statement names with this schema, but it can take another statement that acts on an object there, such as `CREATE TABLE` or `CREATE POLICY`, and the baseline then lacks its work.
Inside a `DO` block that neither `guards` nor `dumpedBlocks` declares, the cut takes one form of `GRANT`: `GRANT SELECT (<columns>) ON <table> TO <role>;`, to one role that the baseline makes, named in small letters and without quotes.
The names of the columns can stand in quotes, and so can the table's, which holds only ASCII letters, digits, underscores and dots, does not begin with `information_schema.` and does not end in `schema_migrations` or `index_build_declarations`.
The cut refuses such a block where it holds any other `GRANT`, a `REVOKE`, the words `DEFAULT PRIVILEGES`, `POLICY`, `ROW LEVEL SECURITY`, `DROP OWNED` or `REASSIGN OWNED`, or one of `CREATE`, `ALTER` and `DROP` directly before `ROLE`, `USER`, `GROUP`, `DATABASE` or `SYSTEM`, in capitals or not.
It looks for nothing else in a block, so before the replay it misses, among others:

- a statement that holds none of those words whole, because the block builds it from parts, or one that stands between `grant select (` in a quoted text or a comment and the next `)`, where that belongs to such a grant;

- a right on an object of `information_schema` that a statement names without its schema, after a change of the search path, or with the name of the database before that of the schema;

- a comment that a block puts on an extension or an object that belongs to one, on a role, on a database or on a built-in object;

- whatever a function does that a file makes and then calls, but for a `REVOKE` in its text;

- a block that changes nothing and only refuses some servers;

- a `GRANT` that a block makes only under a condition that a clean server does not meet, other than that the role exists;

- a grant to `dispatch_app` or `dispatch_row_limited` that a block makes if the role exists, in a file numbered below `20261225163000`: whether the replay makes it depends on the server that cuts.

After the replay the cut also refuses, by the object and the role, each right on a table, a column other than a system column, a sequence, a function, a type or a schema that names a role other than `PUBLIC`, the object's owner and the roles that the baseline makes, and each change of the owner's own rights on such an object, since a server can lack the one role and give the other another name.
It refuses each row policy that names a role other than `PUBLIC` and the roles that the baseline makes.
It refuses comments on the objects that the files make, save on an extension, on an object that belongs to one, or on a role.
It refuses a right on the database, and a relation, a function, a type or a schema that the files make and that belongs to another role than the one that the cut runs as.
In its looks at rights, comments and owners it passes over the objects of PostgreSQL's own schemas and of extensions.
It refuses default rights that differ from those that the declared `ALTER DEFAULT PRIVILEGES` statements give on an empty database.
It reads no right on `schema_migrations` or `index_build_declarations`: those come from the runner after each run, and from the declared grants to `dispatch_app`.
The dump leaves out everything else on those two tables too, so the cut refuses a replay where either is not as the runner makes it: one with a constraint, a row policy, a trigger, an index or a setting of its own; it can miss a change in the order of a table's columns, in its tablespace or in its access method.
The dump leaves out the rows of those two tables too.
The proof finds a row that a covered file adds to `schema_migrations` or deletes from it.
Neither the cut nor the proof reads the rows of `index_build_declarations`, so a baseline loses unseen each row that a covered file writes there, and each one that the runner writes for a marked index build that the baseline covers.
The proof compares the rights that `pg_dump` writes, those on `schema_migrations` and `index_build_declarations`, and the roles' settings in the database, in both of its halves.
It does not compare a row policy, a constraint, an index or a trigger that a file which the baseline does not name puts on one of those two tables, so it can miss one that such a file makes in only one of the databases.
On those two tables it leaves out which columns `dispatch_reader` may read, since the runner of each build that knows the role gives those itself.
It also leaves out each right on a system column of those two tables, such as `ctid`.
In the history half, the runner of an older source commit can make no `index_build_declarations`: the proof then compares no right on that table there, and its log says so.
The upgrade half compares them, because this build's runner makes the table in each of its databases that lacks it; where one of them no longer has it when the proof compares, the log says that its rights are not compared.
A cut replays on copies of `template0`, and a shipped cut's exact bytes come back only on a server whose `template0` has the encoding `UTF8` and the libc collation `en_US.utf8`.
Preserve the replayed files' index-build order because PostgreSQL breaks equal-cost plan ties in index OID order.
`baseline prove` does not compare the order of an upgraded database's indexes, because an upgraded database builds a late migration of a lower version after those of higher versions; so a plan test on a fresh database does not settle which of two equal-cost indexes an upgraded one picks.
The runner adds the update of the extension `vector` to the end of a baseline that covers it, since an empty database can already hold an older `vector`, which `create extension if not exists` leaves as it is.
Keep the baseline's recomputing `UPDATE`s after index creation and before triggers: a HOT-updated row can give a later index `indcheckxmin`, excluding it from plans while an older transaction ID exists anywhere on the server, and the triggers must not fire on the recomputation.
If a run commits its baseline but fails or stops before finishing the subsequent vacuums, rerunning migration does not repeat them because the versions are already recorded.
With `statement_timeout` at 0, run `VACUUM (INDEX_CLEANUP ON) <table>` for each table that an `UPDATE` of the newest baseline rewrites and whose vacuum did not finish: the run stops at its first failure and names only that table; pruning alone cannot free dead items, and a plain `VACUUM` can skip index cleanup while they sit on fewer than 2% of the table's pages.
PostgreSQL sets no page all-visible while it holds a dead item, so until that vacuum the table's index-only scans also read the heap.
The runner's vacuum also leaves dead rows, without an error, while a snapshot that reaches back before the baseline's commit is open in the database, such as one of an automatic `ANALYZE`: at most the rows that the newest baseline rewrites.
No answer changes by it, and a later autovacuum or the `VACUUM` above removes them.

The runner makes `dispatch_reader`, where the role is absent, on a database that records `20261224052013`, before it applies a later migration, so a database restored into a server without the role migrates; a login that may not make roles stops there, before any migration.
The runner does not make the role on a database that has not run `20261224052013`: that migration makes the role when it runs, and so does a baseline that covers it.
[Running Dispatch](../../../../../docs/site/src/content/docs/dispatch/running-dispatch.md#migrations) says what a restore needs.

The files the baseline names stay in the set, and neither their statements nor the baseline's are edited (above, "Migration guardrails").
`baseline cut` proves a new baseline before it writes it, and `baseline_prove_test` proves every baseline of the set again in the full suite: it compares a database built from each baseline with one that its source commit's whole set built.
The proof compares each database's schema after a `pg_dump` and one load of its own, because PostgreSQL parses some dumped expressions back into another form of the same meaning.
The upgrade proof first migrates database C with the newest baseline's pinned pre-baseline release, then moves C forward with this build and compares it with a fresh database of this build.
For the Bazel proof, repository loading fetches the pinned history and verifies each pinned commit's archive and Go dependencies.
An offline build action compiles the historical drivers.
The test runs these binaries against its own PostgreSQL server.
`baseline cut` writes the pins, `cmd/baseline/history_pins.json`, from the headers of the baselines.
`baseline_prove_test` lists that file, `history-fixture.sh` and `history_fixture.bzl` in its `data`, so a change to one of them reaches the test.
Each driver states its commit, and the test refuses a missing driver and one of another commit.
The cut builds each table's indexes in the order the files built them, since the planner reads them in that order and keeps the first of two plans of equal cost, and the history proof compares that order too.

Repeat an idempotent data repair after boot on an appropriate write or background path because an older build serving during a roll can undo a boot-time repair.
Keep `api.RunIssueAskRepair` off read paths because it can write documents; its leased passes repair older builds' close and reopen writes.
During a roll, such a write can stay unrepaired for `api.IssueAskRepairInterval` and one pass or more; meanwhile the Inbox and the list of open asks across issues still list no open ask of a closed issue as an ask, though a reader's Reply thread on it stays, and the issue's own ask list shows them.

A migration that gives up a lock wait can name the holders that its lock watch saw, with their queries redacted, so that the values in the query stay out of the log; a deadlock (`40P01`) names none of them.
A migration that goes on although something is wrong raises a `WARNING`: the runner logs its text at WARNING under the name of the file (`pgmigrate.LogWarning`), so the text holds no words of a row.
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
The runner leaves a concurrent index build without a statement or transaction timeout, except a small build under the step's budget (below), because ending it before it commits can leave an INVALID index, and restarting the statement would take a new snapshot cutoff and could wait on a newer set of transactions.
Only `transaction_timeout` may be absent, because PostgreSQL 16, on which the broker can run, has no such setting.
PostgreSQL plans no read with an INVALID index, so after a failed build the reads that it serves stay right, but are slower and can time out until a later build drops the INVALID index and builds it again: the background job's, where the index is owed ([Background index builds](background-index-builds.md)), or the next run's, where the step builds it with no budget.
Use a first line of exactly `-- pgmigrate:non-transactional`, then one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, named, in the shape [`20261102233630`](migrations/20261102233630_embeddings_window_owner.up.sql) uses.
PostgreSQL builds no index concurrently on a partitioned table, and `graph_tuples` and `graph_nodes` are unpartitioned, so an index on either can use this mode.
Give such a migration a header that says which read its index serves, and a `.down.sql` that drops the index with `DROP INDEX CONCURRENTLY IF EXISTS`.
For a performance index on which no constraint depends, rolling back its release needs only an image rollback, unless the index can refuse a write: one on an expression that can raise an error, or with a row past the index row's size limit, can refuse it, INVALID or not, until the index is dropped.
At a marked build's turn the runner reads the size of its table on the migration's own connection, `pg_total_relation_size` (`tableSize` in [`index_builds.go`](index_builds.go)), naming the table as the migration's statement does, so a table the statement names without a schema resolves through the session's `search_path`, as the statement's does.
Where that resolves to a relation other than the table the owed set names, the statement's schema and table, `public` where it names none, it refuses the migration before any change, naming both: the migration is not recorded and nothing is built.
It refuses a marked build on a partitioned table before it reads a size, since PostgreSQL builds no index concurrently on a partitioned table (SQLSTATE 0A000): the migration is not recorded, and the error (`store.PartitionedIndexBuildError`) names the fix, a background task of the store that builds the index on each partition, as `search.RunMeaningVectorIndexBuild` builds each partition's HNSW index, which for any other index is new work.
At or below `store.LargeTableBytes`, 64 MiB, it builds the index in the step and logs `dispatch: built an index in the step` (`migration`, `index`, `table`, `took`).
Above it, it records the version without building and logs `dispatch: recorded an index build on a large table as owed; the background job builds it`, with the table's size (`table_bytes`) and the bound (`limit_bytes`), and the background job builds the index once the process serves, unless the release retires the index ([Background index builds](background-index-builds.md)).
So in the release that declares a marked index, unique or not, no other migration and no statement with a time limit may need that index for its speed: the migrations run before the job builds the index, so such a migration can fail at each try, and the release with it.
A background statement that is tried again, and whose delay gives no wrong answer, may need the index, as the write of a repository's default branch does ([`delivery/repository_branches.go`](../delivery/repository_branches.go)).
Put no marked build on a table that a release's own pass vacuums, as `store.FillPersonAnswers` vacuums `person_answers`, while that pass stands: the vacuum waits for the build, and nothing makes the build give way to it.
A store opened with `store.WithIndexBuildBudget` gives the small builds of one run one budget, which each build's whole statement spends, its waits and its work alike.
The server's start and `envoy-dispatch migrate` open theirs with it (`storeOpenOptions` in `cmd/dispatch/startup_database.go`), and so do the operator's commands that migrate (`openMigratedWithoutBlockSchema` in `cmd/dispatch/subcommands.go`), each with `store.SmallIndexBuildBudget`, 30 s.
Before the runner sets the session up for a small build, the step bounds each of the build's lock waits by what is left of the budget.
Right before the build's statement, it reads what is left again and sets the session's `statement_timeout` to it, so PostgreSQL ends the build at the budget's end, in a lock wait or in any phase; `pgmigrate` gives the session's earlier `statement_timeout` back on return.
Where less than 100 ms is left (`indexBuildBudgetFloor`), the step sends no build: the statements that give the session's settings back run under the same `statement_timeout`, and a remainder of 0 ms, which `statement_timeout` reads as no bound, is never set.
A small build that the budget ends, one whose lock wait times out or that deadlocks with another session (40P01), the job's or any other, one the floor refuses, and each later small build of the run are recorded as owed, each with `dispatch: the step's index build budget is spent; recorded the index build as owed` (`budget`).
The runner does not try such a build again, the run does not fail, and the background job drops the INVALID index a cancelled build leaves before it builds.
Under the budget, the concurrent executor's own catalog read leaves an INVALID index of the build's own name on its target table untouched (`pgmigrate.ErrIndexBuildLeftover`): the step records the build as owed at once, spending nothing of the budget, with `dispatch: recorded an index build as owed: an invalid index of its name stands; the background job drops it and builds it`.
Every other open, a test's or a tool's, and a `Store` literal build each small build in the step with no budget.
The marked builds of `20261118011208` and `20261118011258` are built in the step, whatever the size of `embeddings` and with no budget, in a run where `20261124011837` or `20261124011838` is pending, since those drop the two indexes with no `if exists`.
In the transaction that records each marked build, built in the step or owed, the step writes the build's row of `index_build_declarations` ([Background index builds](background-index-builds.md)), unless the set it runs retires the index.
Where another process recorded the version after the run read it as not recorded, as a process of the build before this one can during the roll onto it, recording an index it built itself, the record meets the version table's own key (SQLSTATE 23505): the run reads the recorded row's identity as the runner reads a recorded version (`pgmigrate.RecheckRecorded`), takes the version as recorded, as if its read had found it, only where this build's file accepts that row, writes no row, logs `dispatch: another process recorded the migration's version first; the run takes it as recorded` (`migration`, `index`, `table`), and goes on; a row of another name or checksum fails the migration with the runner's refusal (`check migration: …`).

**A unique index on a large table is built concurrently too.**
`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS`, in a migration of its own with the same first line, takes `SHARE UPDATE EXCLUSIVE` on the table, which no ordinary read or write waits on, where a build inside a transaction takes `SHARE` and holds off every write for the whole build.
A unique build can fail with SQLSTATE `23505` and leave an INVALID index; remove the duplicate keys before retrying, or each build can fail again.
Where the step builds it, the migration's version is not recorded and the migrate run, or a step-off boot, fails; at the next attempt a run with no budget drops that index and builds it again, and a run with the budget finds that index standing and records the build as owed (above), so the background job builds it.
Postgres can go on refusing a write that repeats a key through that INVALID index (the `CREATE INDEX` documentation, "Building Indexes Concurrently"), so such a migration ships a `.down.sql` that drops its index with `DROP INDEX CONCURRENTLY IF EXISTS`, and when a release that failed so is rolled back, an operator runs it.
Where the background job builds it, a unique violation is a failure no retry fixes: the job writes `dispatch: an index build failed` with `sqlstate` 23505, drops the INVALID index at once where no other build of the table runs, and builds the index no more until another process of the job starts ([Background index builds](background-index-builds.md)).
Whatever its table's size, a marked unique build can be recorded as owed, by its size or by the budget, so two rules hold for every one.
The release before the one that declares it writes no duplicate of its key: that release serves during the roll, and the build refuses a duplicate write from its second scan on (the same documentation).
Code that relies on the index, such as an `on conflict` whose target is its key, keeps its earlier path until the catalog reads the index valid, and ships after the release that declares it.
`neededByTheirRelease` (`index_builds.go`) lists the one migration that broke this rule, `20261229000827_pull_request_heads_one_row`: its index is the conflict target of each insert into `pull_request_heads` in the release that declares it, so while the build is owed each such insert fails with SQLSTATE 42P10.
The step therefore builds it whatever the size of its table and with no budget, and first drops an INVALID index that a failed build left: the release waits for it, and it is never owed.
No later migration gets this exception: the code that relies on its index ships one release later.
One more name in that list changes a rule that a person approved, so it needs a person's approval first.
A migration does not rely on a marked unique build either, since a migration of any later release can run before the build ends, and PostgreSQL 18 takes no INVALID unique index as a foreign key's target or a conflict's arbiter.
So three statements run in a task of the store once the catalog reads the index valid: a foreign key whose referenced key a marked build's unique index covers, a constraint `using index` it, and an `insert … on conflict` whose conflict target that index covers, through a view of its table included, which fails with SQLSTATE 42P10 while the index is not valid.
`TestTheEmbeddedSetAppliesWithItsMarkedBuildsOwed` fails on such a migration ([Background index builds](background-index-builds.md), "A later migration leaves a marked build's index alone"), so this rule covers only a function body, or a branch of a `do` body, that no migration runs on an empty database.

## Background index builds

An index of a marked build that the release path did not build is owed, unless the release retires it, and a background job of the processes whose roles include `worker` builds it: [background-index-builds.md](background-index-builds.md) holds the owed set, the job and its key, how it gives way to a migration run, its failures, the overdue check, the declarations and the operator's view.

**A trigger function that keeps something for everybody runs as its owner.**
With the rights of the writer it misses each row that a row policy hides from the writer, and no error says so.
Such a function is `security definer`, has its `search_path` set to `pg_catalog, public, pg_temp`, and `PUBLIC` may not execute it.
Add its name to `ownerRunFunctions` in `owner_run_functions_test.go`.
Where a migration replaces such a function, write `security definer` and the `search_path` again, because `create or replace function` takes both back.
Where the replacing migration can run before or after the one that turned the function over, give the rights again only if `schema_migrations` holds that one, as [`20261222230008`](migrations/20261222230008_meaning_vectors_hides_queue_no_repair.up.sql) does.

**A migration that makes a trigger function should revoke `EXECUTE` on it from `PUBLIC`; one that runs as its owner must.**
`create function` grants it, and a role that may execute the function can bind it to a table of its own.
A trigger bound to a function that runs with the writer's rights stays when a later migration turns that function over to its owner.
A trigger fires for a writer that may not execute its function.
Turning an existing trigger function over to its owner takes two migrations, because the runner commits each file by itself:

1. The first one only revokes `EXECUTE` on the function from `PUBLIC`.
   From its commit on only a role that holds the right by name makes a new binding.

2. The second one takes three looks and then says `security definer`, as [`20261229060001`](migrations/20261229060001_check_scope_trigger_owners.up.sql) does.
   Each look is a statement of its own, and the migration changes nothing beside what one of them finds.
   The first look is for a role that may execute any trigger function of `public` by name, and for `PUBLIC` on the functions that this file turns over.
   It comes first, because such a role could make a binding after the other looks.
   The second look is for an open or prepared transaction that holds a `SHARE ROW EXCLUSIVE` lock on a table that is not the owner's own, or whose owner nobody can read yet, because `create trigger` takes that lock.
   It raises `lock_not_available`, so the runner tries again within its budget.
   The third look is for a trigger on another owner's table, a temporary one included, that runs a function of `public`.
   Through such a trigger, the table's owner could run code with the rights of the function's owner.

In one migration, a trigger that an open transaction has made is in no catalog that the migration can read, and it gets the owner's rights when that transaction commits.
[`20261229060000`](migrations/20261229060000_trigger_functions_closed.up.sql) names the trigger functions of Dispatch's own migrations that `PUBLIC` could execute in the schema immediately before it.
It leaves out `workflow_step_order_changed()`, because `20261229230807` drops that one and has run first in production, where a `revoke` on it would fail.
Its down file grants execution to the same list, and refuses if a trigger function of `public` that runs as its owner would then be open to `PUBLIC`.
The list does not cover a trigger function added afterward, including one from a migration that merges later with a lower version.

One migration is enough if the file that made the function also revoked `EXECUTE` from `PUBLIC`, or if `20261229060000` or `20261230094000` lists the function and no later file dropped it and created it again.
It needs no look of its own, except for a function that `20261230094000` lists: `20261229060001` looked at every trigger function of `public`, and nobody could bind any of the others since.
`PUBLIC` could bind the functions of `20261230094000` until that file, so a migration that turns one of them over takes the three looks.
Every other function takes two.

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
Many functions go into a file of their own ahead of the one that installs their triggers, as `20261229080210` and `20261229080211` do, since a function locks no table and would keep the tables locked while it is made.
That file only adds functions: one that a trigger calls already changes in the file that holds the locks.
The tables of `contentStampedAlone` get their triggers in a file each, from `20261229080212` on, since their writers seldom leave them free at one moment.
In the release of that code, do not drop or rename a table or column, change a column type in place, or tighten a constraint that a running build can violate, except for the derived-table replacement below.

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

- A migration that raises the block schema raises `version` alone, by the rule in [`processes.md`](../../../../../docs/site/src/content/docs/dispatch/server/processes.md), under "Stored documents: the block schema".
  Name a migration that writes a block type in `quietTypeMigrations`, so that no running server reads the types while the release rolls out.

- Drop an index the release before reads no earlier than the release after the one that stops reading it, in the store, in a process whose roles include `worker` once it serves, rather than in a migration ([Retired indexes](#retired-indexes)).

- Keep `embeddings_cosine_issue` and `embeddings_cosine_ask_part` valid and maintained while a search can walk them: this release does while `DISPATCH_MEANING_VECTOR_ARMS` is off or the `meaning_vectors` fill is not done, and so does the release before it.
  Retire them no earlier than the release after the one that drops that way of searching ([Retired indexes](#retired-indexes)).
- A table that only database triggers write may become a same-name view in one release if running builds neither write it nor take row locks on it.
  Replace the table and remove or update every database function that uses the physical table in one transaction that refuses a held lock.
  Keep the column names, order, types, collations and grants, and list the `security_invoker` view as an asker repository in `table_classes.txt`.
  Test the roll and image rollback with a shipped build that reads the relation, including a read through a prepared statement opened before the migration.
  Plan the shipped reader's queries against the view with representative parameters and verify that their filters still bound the scans of the underlying tables.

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
For a same-name view replacement, the waiver names a shipped release whose reads the view preserves.
In CI, `//packages/envoy/cmd/dispatch:dispatch_previous_schema_test` starts the previous release on the new schema, and that release writes a project and an issue there and reads its main pages.
The previous release is the pinned one (`PREVIOUS_RELEASE_COMMIT`), and it can be older than the newest release.
A removal needs that pin at the release that its waiver names, or at a newer one.
If the pin is older, move it in the same pull request.
`bazel/dispatch_release_archives.bzl` then still holds the old release's archive, and Bazel builds the new release from Git until the archive step of [`CONTRIBUTING.md`](../../../../../CONTRIBUTING.md) is done for it.
For a table that no release ever used, the waiver names a release that has already shipped.
The author of the removal also runs `dispatch_twobuild_previous_test` against the newest release, with `--repo_env=TWO_BUILDS_PREVIOUS=<full commit>`, and names the result on the pull request.
For a same-name view replacement, run the `previous-release` subtest with a shipped build that uses the view's read interface.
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
A small build under the step's budget waits at most what is left of that budget ([Migration guardrails](#migration-guardrails), "An index on a large table can be built concurrently").
With the step off, a release's required migrations and release passes, lock waits and retries included, must end within the app container's startup probe (`dispatchAppStartupPeriodSeconds` and `dispatchAppStartupFailures` in [`infra/gcp/dispatch_kube.go`](../../../infra/gcp/dispatch_kube.go)): the runner does not enforce it, and the kubelet restarts a container that outlasts it.
With the step on, the migrate Job's deadline bounds the run instead, but not a statement that PostgreSQL already runs.
Kubernetes marks a rollout as failed at the Deployment's progress deadline but takes no other action, so a migration, build or drop can still be running after that mark.

**A copy of rows the build before still writes runs in committed batches, never in a migration.**
A migration commits as one transaction, so a migration that reads rows `for share` or writes them holds each row's lock until it commits, and the build before, which serves through the roll, waits that long to write any of those rows.
Such a copy is a release pass (above) that commits each batch, under a `lock_timeout` below `deadlock_timeout`, with its cursor moved in the batch's own transaction, and with each batch sized to hold its rows for about half a second, a batch after a slower one being half its size.
Release 1's copy of the moved posts is one ("Every stored message is a comment with the same id", below).

A read-only token can carry a cut, the past time that its reads answer as of (`internal/dispatch/asof`).
Under a cut the pool refuses each connection that it hands out and each copy, because a connection sends statements that nothing binds, and a copy writes: the pool asks its decorators first (`Conn.CheckContext`), and the cut decorator answers `asof.RefusedAtCutError`.
`Acquire`, `AcquireFunc`, `AcquireJudged`, `ReadSnapshot`, `TakeReadSnapshot`, `ImportSnapshot`, `ImportSnapshotWithin`, `ImportSnapshotAtOnce`, `Listener`, `Dedicated`, `CopyFrom`, `BeginSet`, `BeginTx` with a begin query of the caller's own (`pgx.TxOptions.BeginQuery`, which sets its own access mode) and a transaction's `CopyFrom` and `Prepare` return that error, and a transaction's `Conn` and `LargeObjects` panic with it.
The pools that `Outbox` and `TextTrees` hand out, and the delivery relay's, send through the shared pool's decorators.
No shadow of a table at a cut reads a message table: a moved post at a cut is its comment, whose shadow reads that post's `message.*` events beside its `comment.*` events (`commentStates` and `commentReceipts`, `asof/shadows_posts.go`), since a build before release 1 appends them under the same id.
At a cut, two functions open a transaction that reads another transaction's snapshot: `asof.BeginImport` for a helper connection of a search ([How a search reads the vectors](#how-a-search-reads-the-vectors)), and `asof.BeginImportAtOnce` for the second connection of a search by meaning.
`SET TRANSACTION SNAPSHOT` takes no parameter, so keep the check of the snapshot id's form in `ImportSnapshot`, which keeps any other text out of the statement.

[Two builds at once](../../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once) gives the compatibility rules for the other shared surfaces.

**A migration that adds a table, a partition or a view states its class.**
Dispatch will let a person make a project private, and a table without a class gets no rule that hides the project's rows.
Update `table_classes.txt` in the same pull request.
Add new relation names, remove names that leave the schema, and update the class when an existing name changes to a view.
`TestEveryTableStatesItsClass` compares the file with the schema, and `TestTheTwoListsOfClassesAgree` compares it with `RowSecurityClasses` (`row_security_classes.go`).
If you do not know the class, write `open` in the file and `RowSecurityOpen` in `RowSecurityClasses`: both tests pass, and a comment on #14294 tells those who decide it.

**A migration that adds a column or a table grants the read role the columns it may read.**
The read role `dispatch_reader` reads by column, and only the columns a migration grants it by name (`20261224052013_dispatch_reader_columns`); a deployment makes its operators' read-only login a member.
A column a migration adds, and a table or a view it makes, are unreadable to the role until a migration grants them: write `grant select (<column>, ...) on <table> to dispatch_reader;` in the migration that adds them.
Grant no column that holds a credential, a key, a token or its hash, and name it in `dispatch_reader_test.go`'s `dispatchReaderNeverRead`; the tests of that file whose names start with `TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema` check withheld credentials and safe-column access in fresh and deployed-late migration order, and with the cutover before a migration that has a lower number.
Grant the role nothing else: no table privilege, no write, no sequence, no default privilege and no membership, since each of those reaches a later column too.
`schema_migrations` and `index_build_declarations` are the runner's tables, so the runner grants the role their named columns after each run's migrations, also a run that applies none (`read_role.go`).
It grants only the columns it holds with grant option, so a migrating login that neither owns a runner table nor holds its columns with grant option grants nothing on it, rather than failing the run.
The cutover grants the named columns of earlier migrations, and an approved later column where a deployed database has it already.
The later grant migrations grant the rest, `20261226015608_dispatch_reader_task_run_starts`, `20261227104800_dispatch_reader_run_report_columns` and `20261228233500_dispatch_reader_meaning_vector_columns` among them, and no grants Job runs after them.
The newest baseline holds the cutover, so a fresh database and a deployed one both run a migration that merges late, with a lower number than `20261224052013`, after the cutover.
The cutover grants nothing of what such a migration adds, so the migration grants its columns itself where the role exists, as `20261223090100_event_recipients` does, or a later migration grants them.
A deployed database also keeps a column that only an earlier text of an edited migration made, and a fresh database never shows it: grant it where it stands, and test the grant on a database that holds the column.
The cutover grants a table only where it stands, so a release that first drops a table does not stop it.
A rollback that runs the down file of `20261223070200` or `20261223070300` must also delete two `schema_migrations` rows.
One is the file's own, or the next deploy skips that migration and the columns stay gone.
The other is that of `20261228150500`, which grants the role the columns of both and can run again, or the role cannot read the columns that the deploy makes.
A rollback that runs the down file of `20261221080933`, `20261222230009`, `20261223070000` or `20261223070001` must also delete the `schema_migrations` row of `20261228233500`: that migration grants the columns that the file drops, each of its grants can be repeated, and while its row stays the next deploy makes the columns unreadable to the role.

A down file that drops a table also deletes the `schema_migrations` row of each later grant migration that names the table, as `20261220171500_issue_list_times.down.sql` does: the grants of such a migration can be repeated, and while its row stays, the next deploy makes the table unreadable to the role.
It deletes the row of a later migration that revokes one of the table's columns too, as `20261228154500_request_invocations.down.sql` does: while that row stays, the next deploy makes the column readable to the role.
Never delete the cutover's row: it revokes every grant of the role before it grants its own columns, so the later ones would be gone.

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

Triggers on `issues` keep `issue_list_times`, and not the code that writes issues, because a process of an earlier release writes issues too during a rolling release.
A write of `issues` that fires no trigger, under `session_replication_role = replica` or with the triggers of `issues` disabled, leaves the table behind, and a continued `/api/v2` issue list with a time window then answers by the old times.
After such a write, run `envoy-dispatch refill-issue-list-times`: it holds off the writes of `issues` until it ends, and the lists answer throughout.

`priority_members_recompute` must read the facts of an issue's ancestors by key: with the ancestors named by `in (select …)`, the planner on tables without statistics reads every `advances` fact of the database, and each write whose trigger calls the function pays for that at its commit.

A statement that finds rows by a list of two or more columns takes the table's whole key from the list, also a column that is the same for each entry, such as the document's id, as `namedLinks` in `internal/dispatch/refs` does.
After five executions on one connection PostgreSQL can keep one plan for lists of every length, which expects ten entries and, where most documents have few rows, one stored row.
With the document's id beside the list, that plan reads the document's rows and compares each with the whole list: for 3,900 stored and 3,900 new references one such delete took 5 s, and 15 to 76 ms for each of the first five executions.
Such a statement compares the target columns that end the key as one row, with `>=` and `<=`, and the target's id once more as an expression, as `isLinkOfItsBlock` and `isNamedTarget` do.
On tables without statistics PostgreSQL rates an index on the target as highly as the primary key and takes it where it is smaller, and then reads the rows of every document that names the same target.
That index serves the row comparison too, but PostgreSQL expects many rows from it there, and only the primary key narrows them by the source or the document first; a hash join of long lists uses the expression.
Where the source alone precedes the target in the key, as in `refs`, the statement compares it with `= any(array[…])`, as `isNamedReference` does.
With `=`, PostgreSQL can sort the list and join it with the key's index on the source alone, and then it compares each of the document's references with each entry.
A condition that a stored column is empty is written with `num_nulls` and counts a column of the list beside the stored one, as in `num_nulls(r.node_kind, p.block_id) = 1`.
With `is null` PostgreSQL can take an index that begins with that column, and without statistics it expects one row in 200 to meet the condition, so it compares each row of a small table with each entry.
Where a statement must keep both the list and the stored rows, it takes a full join, as `recordRuleWrites` does, because PostgreSQL never runs one by comparing each row with each entry.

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
When boot or `envoy-dispatch migrate` refuses a plain `text_trees` with partitioning versions recorded, use the command that ends its refusal, `store.TextTreesRecoveryCommand`, to run the three files and delete those versions in one transaction before migrating again.
A server writes that refusal in the `error` of its log line, and `jq -r .error` prints it with the command as it runs; `migrate` prints it as text.
The recovery, with its delete, is only for when a build that stores `text_trees` in partitions is the deployment's target, though pods of the revert may still serve while it rolls out; a refusal that names the command is no proof of that.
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
This release's count reads ten of the twelve tables that those migrations put triggers on, all but `message_block_refs` and `message_blocks`: every stored message is a comment with the same id, so the count reads a moved post's citation once, from its comment, and reads no `refs` row from a message (`refs.askCountedItems`).
The triggers of those two tables mark for the count of a build before this release, and this build's storage identity and manifest leave them out.

Do not put extracted file text in `artifact_versions.markdown`, which readers treat as a document's content.
Require `kind = 'file'` when reading `file_text`: an older build can convert a file to a document without removing the extracted row.
A file that an agent session owns has no row there, because search is meant to read only the files of issues and projects.
The write of a text file's search item holds the lock that every search write waits for: one to three seconds for each MiB of prose or of a log, and longer where no two words are alike.
So the backlog lanes of all processes share one turn (`file_text_backlog_turn`), take one file in it, and pause 30 s for each MiB of its text, which keeps the backlog under a tenth of that lock's time, whatever the number of app pods.
The search items worker of the release before reads no file, so during a roll it deletes the item of a file whose queue row it takes.
So the backlog lane runs only while every live process serves its build, and then owes the item of each text file that the search table lacks (`file_text_search_owed`).
It owes and queues those items only where the store's `FileSearch` is `FileSearchAll` (`DISPATCH_FILE_SEARCH=all`), so rows can stay in that table at another value.
At `FileSearchOff` the search items worker takes a file's queue row as that of an item that is gone, so no path to `search_items` needs a test of its own.

**Search upkeep keeps the embedding queue and the coverage counts outside the request's transaction.**
While marking is on, a write records a mark in its own transaction, and the worker applies each committed mark and deletes it in one later transaction.
The delete of a comment or a message is an exception: it removes the item's waiting windows in its own transaction.
Until the permanent switch (`search_upkeep_switched`), while the kept triggers (`kepttriggers/drop.sql`) stand and a process of a build from before search upkeep runs, marking is off: a write records no mark, and the worker deletes the waiting marks without applying them.
`embedding_queue` holds waiting text and retry state apart from `embeddings`, so that a retry does not write the row that holds the vector again.
Until the permanent switch, the older triggers write a changed text to that row too, for a rollback.
Use `DELETE` on `embedding_queue`: its trigger refuses a truncate.
`server_process_search_upkeep` is a table of its own and no column of `server_processes`, so that its migration takes no lock on that table.
Until the permanent switch, the kept triggers still do that work in the write's transaction; `kepttriggers/drop.sql` gives tests the schema that their removal leaves.

**Build the search indexes outside schema migrations** (`store.BuildSearchIndexes`): over 3.84 GB of text in 696,000 rows, their measured builds took 18 min 22 s.
Write a build as text that the migration runner's own scanner reads, or from its parts (`pgmigrate.IndexBuild`), and do not parse its text with libpg_query, because the serving process would then carry the cost of the parser's WebAssembly module, which `packages/envoy/ARCHITECTURE.md` gives.
The store's bound (`Store.LargeTableBytes`, 64 MiB by default, `store.LargeTableBytes` in [`index_builds.go`](index_builds.go)) is a size that a boot can wait for: the builds over 63 MB took 6.3 s.
`searchIndexes` lists the cheapest index first and the bm25 index over every kind last, because a search of the present on a database that already ranks with BM25 gets the indexes back in that order, in a process that has not yet found them all built.
The three indexes by which a [filtered search](#how-a-search-reads-the-vectors) counts or lists its items come after them, because no other search needs them; a missing one marks no answer `indexes_building`.
Their author index holds `author #>> '{id}'`, the same text as `author ->> 'id'`, so that it serves no test of `author ->> 'id'`.
This matters beside `search_items_author`, the index on the author alone: a word count of one author and one kind reads that index and the words' index together.
PostgreSQL does not combine two bitmaps that share a condition, and the words' index tests `kind` as well, so a count that took the pass's index for the author would leave out one of the two.
Keep every concurrent build but the meaning graphs' serial: pg_textsearch 1.5.1's parallel build has defects of its own with HOT chains and with partial indexes, and a parallel build asks the host for a shared-memory segment that a container's 64 MB `/dev/shm` refuses.
pg_textsearch 1.5.1 holds interrupts during its serial heap scan, so `pg_cancel_backend` and `pg_terminate_backend` can wait for that scan to finish before aborting the build and leaving an INVALID index.
A stop, restart or failover of the server, a lock wait past the build's bound and the build's own error can also leave an INVALID index, which the next try drops and builds again.
Small-table boot and migrate call `Store.BuildSearchIndexesInStep`, which drops no index, because a concurrent drop can wait behind any open transaction that read the table.
It leaves an INVALID leftover and each change of a definition, whose swap ends in a drop, to the background task.
Once a search index CREATE has been sent, process shutdown leaves its backend to finish rather than cancelling it, and the lock and the keys the build took stay held on its own connection until the backend finishes the index and ends, so every other process's try finds them held until then.
Break no read of that statement, because pgx then sends a cancel request, which stops the build and can leave its index INVALID.
Past its process's exit, the backend of such a build is a connection above `store.ConnectionsPerProcess`: one for the search indexes, and at most twice `DISPATCH_MEANING_GRAPH_BUILD_CPUS` for the meaning graphs.
Keep `client_connection_check_interval = 0` and `client_min_messages = error` on that build's session: a backend that detects its departed client by polling or sending a notice aborts before commit.
A concurrent build's SHARE UPDATE EXCLUSIVE lock permits ordinary reads and writes but delays vacuum, `ANALYZE`, other builds and conflicting DDL.

`store.BuildSearchIndexes` builds and drops on one connection, which it closes once it has held its key, and its lock watch takes a second one of the same pool.
That pool is the background index builds' (`Pool.IndexBuilds`, [Background index builds](background-index-builds.md)) in a process whose roles include `worker`, which every process is where `DISPATCH_ROLES` is unset, and the shared pool in a process whose roles leave out `worker`, such as `envoy-dispatch migrate` run with `DISPATCH_ROLES=api`.
Before its first build or drop it tries, on that session, the keys that [Background index builds](background-index-builds.md), "The job defers to other builds and gives way to a migration run", names for the search index build to take, and holds them until it ends; before the first build or drop of each index it reads the keys that section names for it to read; it defers where another session holds one.
There it also reads whether another session of the database builds a partial or expression index, whose table scan the build's last wait would wait for, and reads it again right before the build's statement, once the runner has set the session up and dropped any leftover (`pgmigrate.ExecOptions.Before`).
Where any of these tries or reads finds such a session, it builds and drops nothing more and answers `store.ErrIndexBuildDeferred`.
It frees its lock, `store.SearchIndexLockKey`, and the keys it took before it closes the connection: a close frees them only once Postgres has ended the backend, which pgx's close does not wait for, so a retirement or a meaning-vector build that the same process starts next would find them held.
Its session carries `dispatch-index-build` for each non-`bm25` build and every drop, so a migration that needs the table cancels that work and the next pass starts it again.
Before each `bm25` statement it sets `dispatch-search-bm25-build` and reads the migration run's shared session key: a run keeps that key through its retry pauses, so no next `bm25` build starts while it tries.
A failed migration that still meets a `bm25` build names that build and the other `bm25` builds still owed; [Background index builds](background-index-builds.md), "The other tasks give way, except each BM25 scan", describes the retry.
Before checking keys or other builds, each pass records its missing indexes' first tries in `index_build_declarations`; the overdue check counts from that time across retries and restarts, and the row goes once its index is valid or neither the process's ranking nor the database's installed `pg_textsearch` needs it.
The first try of a changed definition stands under `<name>_next`, since the index under `<name>` serves meanwhile, and goes in the transaction that swaps the names.

Where the builds would wait (`store.ErrIndexBuildDeferred`), or another session holds `store.SearchIndexLockKey` (`store.ErrSearchIndexBuildHeld`), a step-off boot logs `dispatch: the search index builds would wait; building them in the background while this process serves` at INFO, with why, serves at once, and leaves them to the background task (`api.RunSearchIndexBuild`).
A process whose roles do not include `worker` runs no such task: the line reads `a worker process builds` in place of `building`, and a worker process's task builds the indexes (`buildSearchIndexesAtBoot` in `cmd/dispatch/startup_search_indexes.go`).
In the same case `envoy-dispatch migrate` logs `dispatch: the search index builds would wait; the worker processes build them in the background once they are ready` and leaves the indexes it has not built to the worker processes.
A boot or `envoy-dispatch migrate` on a small table that finds the lock held does not wait for it: it logs the deferral line above, whose `why` names `store.SearchIndexLockKey`, serves at once or exits 0, and leaves the builds to the background task.
For a try that defers (`store.ErrIndexBuildDeferred`), the background task logs `dispatch: the background build of the search indexes waits; trying again later` at INFO, and tries again a minute later.

**An index whose definition changes keeps its name.**
A search of this release or the one before reads an index by its name and reads around a name it finds missing, so the builder makes the new index as `<name>_next` while the old one serves, and swaps the names in one transaction.
The drop of the old index runs under `store.SearchIndexLockKey`, because a `DROP INDEX CONCURRENTLY` that queues behind another process's build of the table ends that build with "deadlock detected" ([Retired indexes](#retired-indexes)).
Between the new `bm25` index's build and the swap's commit two valid `bm25` indexes stand on one column, and pg_textsearch refuses a read whose planner chose the other one (SQLSTATE 42809).
So put nothing that can defer between that build, the swap and the drop: the builder takes the keys and reads the other builds before the first of them, and where it finds `<name>_next` already built, it swaps the names before it takes a key.
Two cases can still refuse a read for longer, so check them before you change a `bm25` definition.
The swap does not end the refusal where the replaced index has a narrower predicate than the new one, so a drop of `<name>_old` that defers, or that gives way to a migration of the table, prolongs it.
A swap waits for a later pass where an earlier index of the list defers.
Keep `fastupdate` off on `search_items_search`, because a search would read its pending list, and a batch of the worker would pay to empty it.

A bm25 index keeps the `text_config` literal it was built with, so a change to `search_items_bm25_config()` reaches an index only when the builder builds it again.
After changing the parser, configuration or dictionaries, stop every server, drop each BM25 index, then start the servers: the builder runs at a server's start, and a server that has once found every index built does not look again.

**The search tables hold a moved post as its comment, and hold no direct post.**
The keyword fill starts a version of the comment at each of a message's events and writes no row of kind `message` (`textversions`' `versionRules`).
A row of `search_text_versions` of that kind is one that a build before release 1 wrote, and the relation answers it as the comment's, the rows of both kinds under one id being the versions of one item (`store.TextVersionKinds`).
No source of `search_items` reads the kind `message`: a queue row of that kind, which a write of a build before release 1 makes, deletes the item's row of that kind (`DrainSearchItemsQueue`).
A row of that kind beside the comment's would count the post's words twice in `search_word_counts` and in the bm25 indexes' statistics, so `search_items` holds none once a process of release 1 serves.
The trigger `search_items_no_message` drops each write of one whose comment stands and deletes the row that holds the words of before, because the worker of a build before release 1 writes them, and the release pass gives the rows that are left to their comments (`store.FileMovedPosts`).
A message that the copy has not reached has no comment, so its row is written until then.
It is made after the bridge (`20261230200105_search_items_no_message`), so a build before release 1 on a database that the bridge refuses still finds its messages by those rows.
A build before release 1 then finds a moved post by its words as its comment alone, beside release 1 and after a rollback.
A comment with no issue and no document is in no search source: the `comments_search` trigger's condition leaves its `search` null and `search_items_queue_by_id` queues nothing for it (`20261230200014_comments_search_owned`).
The trigger `search_items_comment_owner` drops each write of a `search_items` row for such a comment, because the worker of a build before release 1 files every comment that `search_items_queue` names, and an operator can queue any (`20261230200015_search_items_comment_owner`).

**Joins of the bm25 indexes' segments.**
A write that finds an index's list of new entries full writes them out as a segment (a spill), and pg_textsearch then joins several segments into one.
By its default, which these indexes keep, the write that spills makes that join itself.
The write holds the search items lock meanwhile, so nothing else is written to `search_items` until the join ends, and the role's default `statement_timeout` ends a long join unfinished.

The job `search index compaction` (`api.RunSearchIndexCompaction`), in the processes whose roles include `worker`, makes joins in transactions of their own (`store.CompactSearchIndex`).
A write that spills while a step of the job runs or waits on that index passes over its own join.
So the job makes joins inside writes rarer, and does not end them: a write can still spill and join before a step is there.

Each process reads every few seconds how many segments each index has.
After pg_textsearch has said that an index has none to join, the process asks it again only once those counts have changed or ten minutes have passed, because on a large index the answer is slow.

One step runs at a time over all the indexes and all the processes, under the lease `search-index-compaction`, which each step takes for its own transaction.
PostgreSQL ends the session of a step that sits idle inside its transaction for 15 seconds, as it does each session of the store (`store.IdleTransactionTimeout`), and a session whose statement still runs is not idle.
So a process that freezes between two statements of a step keeps the lease for about 15 seconds, and one that freezes while a statement runs keeps it until 15 seconds after that statement ends, up to about 4 minutes and 15 seconds in all.
`pg_stat_activity` shows a running step by its `application_name`, `dispatch-search-index-compaction`.
Add nothing to a step's transaction that writes a row, because the reads that wait for the open transactions of all clients, or count them, pass over a session with that name and that lease (`store.WritingClientBackend`).

A step of more than five seconds logs `dispatch: joined segments of a search index`, with its time and the index's segments at each level before and after it.
A step that is cut off logs a warning, and its join starts again from the beginning.
After two in a row on one index, an ERROR line names the index and the time, and that process leaves the index alone for an hour.
A step that gives up on a lock before it joins anything logs an INFO line, and a later poll tries again.
Where an index's segments cannot be counted, or its question or its step fails otherwise, an ERROR line names the index, and the process goes on with the other indexes.
It leaves the failed index alone for a minute and takes it up again at its next read of the counts, also while other indexes still have segments to join.

PostgreSQL ends an automatic `VACUUM` or `ANALYZE` that blocks another session for longer than `deadlock_timeout` (1 second by default), unless it prevents a transaction ID wraparound, and the next one starts from the beginning.
A `VACUUM` of `search_items` takes a bm25 index's lock for each round of dead rows and in the clean-up of the index, and an `ANALYZE` takes it in the same clean-up.
It does not have the lock for the whole clean-up: it writes the index's memory out before it takes the lock, and frees old pages after it has given the lock back.
So a step first looks in `pg_locks`, and leaves an index to a `VACUUM` or an `ANALYZE` that has the index's lock or waits for it; the job goes on with the other indexes, and with this one at a later poll.
Such a step does not wait for the index's lock; its two reads of the segment counts can wait a moment for a page that the `VACUUM` changes, which ends no `VACUUM`.
A step can still end an automatic one in two moments, and a later poll then sees its successor:
- When the `VACUUM` or the `ANALYZE` takes the lock between the look and the step's own request.
- When it writes the index's memory out in its clean-up, which takes about a second, while a step that has joined waits to publish.

After 30 minutes in which a process has left one index to them, a WARNING line `dispatch: this process has long left a search index to a VACUUM or an ANALYZE of search_items` names the index and how long ago the process first found one of them there, which need not be the same one all that time.

A `VACUUM` or an `ANALYZE` of `search_items` waits for a running step, and a concurrent index build of any table does too.
The build of an owed index waits with the longest bound that PostgreSQL takes, almost 25 days ([Background index builds](background-index-builds.md)).
A small build of a migration run waits no longer than what is left of the run's 30-second budget, and is then recorded as owed.
A meaning graph build waits up to 24 hours for each lock (`meaningGraphLockTimeout`).
Every other concurrent build gives up after 5 minutes (`pgmigrate.IndexBuildLockTimeout`), and a step normally ends before that, because its join has at most 4 minutes (`store.SearchIndexStepTimeout`).
But no limit holds for the whole step: the 4 minutes hold for each of its statements alone, 40 seconds for each wait for a lock, and 15 seconds for each gap between two statements.
So in a rare case a step lasts longer than 5 minutes, and a build that has that limit and waits for the step gives up.
Before a `REINDEX` by hand of one of these indexes without `CONCURRENTLY`, take the lease in the same session, with `statement_timeout` at 0: `select pg_advisory_lock(1280266064, hashtext('search-index-compaction'))`.
Without it the `REINDEX` can wait for a step for minutes, and every search and every write of `search_items` waits behind it.

**The notes of rows that an index still holds in its memory.**
pg_textsearch 1.5.1 scores a row in an index's memory by its exact length, and a written row by its rounded length.
So a scan of the index can pass over a row that was saved last, although its text scores high enough.
Statement triggers on `search_items` note each saved row in `search_items_unwritten`, in the transaction of the save, and the one keyword list scores every noted row by its text.
The triggers note the saves of a server of an earlier release too.
A row saved before the migration that made them has no note, so that migration moves the sequence `search_items_moved` on, and the first pass of each later worker process with `DISPATCH_SEARCH_KEYWORD_LIST=one` writes the indexes out.
Until the first of these passes has ended, the one keyword list can score such a row too low, as below after a key fill.
The migration writes no index out itself, because a write-out waits for the searches that read the index, no `lock_timeout` ends that wait, and every write of `search_items` would wait with it.
Only the job below clears the notes, so while no server of this release or a later one runs, the table keeps a note for each item saved since, of deleted items too.
An update that changes no indexed column and leaves each row on its page gives no index an entry, so it is not noted; where one row of the statement moves, all its rows are.
The trigger learns this from PostgreSQL's own counts of the session, so with `track_counts` off it notes every update.
A key fill leaves no note, because its check before each commit refuses a write to any other table, in an earlier release too.
Where a key fill moves rows, the trigger moves the sequence `search_items_moved` on, which that check does not count, and in a worker with `DISPATCH_SEARCH_KEYWORD_LIST=one` the job below writes the indexes out at its next pass.
Until then, about five seconds, the one keyword list can score such a row up to one ninth too low.
A write-out writes the rows of an open transaction too, so the pass need not wait for the fill's commit (`TestTheRowsThatAKeyFillMovesAreWrittenOutAtTheNextPass`).

The job `search index compaction` writes every bm25 index of `search_items` out and then clears the notes (`store.WriteOutSearchIndexes`).
In a worker with `DISPATCH_SEARCH_KEYWORD_LIST=one` it does so once 200 notes can be cleared, or ten minutes after it first saw one, or at once where `search_items_moved` has moved on, also between two steps of its joins.
With `kinds` no search reads the notes, and a write-out that waits for a long search makes each new search of that index wait behind it.
So the job then writes out only at 5,000 notes, whatever the sequence says, which keeps the table small (`store.SearchItemsUnwrittenKept`).
To turn `one` on, set it for the `worker` role first, and for the other roles once the first pass of that worker has ended, which writes out what has gathered: `search_items_unwritten` then holds the rows of the last moments alone.
To turn it off, set `kinds` for the `worker` role last.
While another role has `one` and the worker has `kinds`, a search can score a row without a note too low and miss it, such as one that a key fill moved or that was saved before the migration, and it scores up to 5,000 noted rows by their text.
A note can be cleared once every transaction as old as its save has ended, so one transaction that stays open keeps the notes of all later saves, and searches score more rows by their text.
A write-out that fails on one index goes on with the others.
Where an index of the texts fails, every note stays, and the job logs `dispatch: writing the search indexes out failed; a later poll tries again`.
Where only an index of the names fails, the notes are cleared all the same, since none stands for a name, and each write-out logs `dispatch: writing a search index of the names out failed; the next write-out tries again` with the index.
The index builder writes a new bm25 index out before it goes on, because a concurrent build puts rows into its memory whose notes can be gone.
Where that write-out fails, or where a build outlives the process that began it, nobody writes the new index out, and until the next write-out the one keyword list can score rows of that index too low: in a worker with `DISPATCH_SEARCH_KEYWORD_LIST=one` the write-out comes within ten minutes of the next save.
On a database without the table, as the down file leaves it, the job writes nothing out and goes on with its joins.

While no worker runs, nobody clears a note, and each search of the one keyword list scores every noted row by its text.
It misses no row for that and gives no wrong score, but it gets slower with each save.
After an hour without a worker, a search for one word takes about 0.5 s at the middle rate of saves (about 2,300 notes) and about 1 s at the busiest (about 6,100 notes), and one for two words about 0.7 s and 1.4 s.
These times are of made-up rows on a build machine, read off a straight line between measured counts of notes.
The lists of each kind read no note, so a server without `DISPATCH_SEARCH_KEYWORD_LIST=one` keeps its speed.
Do not let the count of notes choose between the two ways: it counts rows that the reader may not see, so hidden rows would then change what a search answers.

**BM25 word counts.**
The counts in `search_items_bm25_terms` live in a table of their own because pg_textsearch keeps an old row version in its bm25 indexes' document count, total length and term frequencies: writing them into `search_items` would rewrite every long row, and move the scores and the ranks of the read.
The fill (`Store.FillBM25CountsWhen`) holds a batch's items `FOR SHARE` in a statement of its own before it counts their texts in a new snapshot, since counting in the statement that takes the lock would keep the old text's counts: PostgreSQL re-checks a row it waited on at its newest version but keeps what a function in `FROM` already computed from the row (`TestBM25CountsFillCountsTheTextAWriterCommittedWhileItWaited`).

**Search word counts.**
The three facts that these counts rest on are in [`packages/envoy/ARCHITECTURE.md`](../../../ARCHITECTURE.md).
`search_word_counts_add` changes them with `merge`, because an `insert … on conflict` cannot carry a negative change: PostgreSQL checks the proposed row's `check (items >= 0)` before it finds the conflict.
A statement that finds no count wrong fetches the count of each word it changes by the primary key, at most twice, and no other count (migration `20261227223138_search_word_counts_by_key`), also in a session that planned its statements while the table was almost empty, as during a recount of a large project.
A worker's statement that would take a count below zero lists its project for a recount and does not fail, so that a wrong count never stops the worker.
The log line `dispatch: no project is on the search word counts' list, so the triggers keep every project's counts` says that every project is filled, and its `relists` how often a statement has listed one again.
Read the list itself from `search_word_projects`, because a later relist makes the newest such line stale.
The worker's job walks before it fills the BM25 word counts, and a pass of that fill ends once a look, about one a minute, finds a project on the list, so the walk never waits for the fill.
While a project is on the list, the near-copy check and the related-item check count the words of a new text in `search_items` itself, each for at most half a second (`RelatedCountBound`), so a new issue, which runs both, waits for these counts for a second at most.
That count reads rows of this project alone, since the planner's statistics of `search_items` cover every project, and with them a row that the reader may not read would change the reader's answer.
It counts up to 3,001 items for each word, the title's words first and then the longest first, and last the items of the project, up to 30,001 (`relatedItemsCountMax`).
So a larger project weighs as one of 30,001 items: from there on a word is common once it is in more than 3,000 items, which is also the most that a check matches.
When that limit ends the count, each word that it reached keeps its count, and the project weighs as one of 30,001 items.
Such weights are too rough for a refusal, since the words of a template can weigh as much as the name that tells two of its issues apart.
So the near-copy check then refuses only a copy of an open issue with the same title and text, and it looks for that one first.
Where there is none, it scores the project's issues for at most half a second (`DuplicateCutScoreBound`), with the words that the count did not reach as common ones after the counted ones, and the closest issue is only named.
The related-item check leaves such words out, and takes three of them where it has no other word.
A `relists` above 0 says that a statement once found a count below zero, which a write made without the triggers causes; nothing resets it, so only its growth is news.
`envoy-dispatch recount-search-words <KEY>` lists one project for a recount by hand.
No line says that a count is too high: before a release that reads the counts for the first time, and after a restore or a repair by hand, run this query, which answers one row for each count that differs from its rows in a project off the list, and recount each project it names:

```sql
begin transaction isolation level repeatable read, read only;
set local statement_timeout = '15min';
with rows as (
  select s.project_key, s.search from search_items s
   where s.project_key is not null and length(s.search) > 0
     and not exists (select from search_word_projects p where p.project_key = s.project_key and p.listed)
), owed as (
  select project_key, '' as word, count(*) as items from rows group by project_key
  union all
  select r.project_key, w.word, count(*) from rows r cross join lateral unnest(tsvector_to_array(r.search)) w (word)
   group by r.project_key, w.word
), kept as (
  select project_key, '' as word, items from search_word_projects where not listed and items <> 0
  union all
  select c.project_key, c.word, c.items from search_word_counts c left join search_word_projects p using (project_key) where p.listed is not true
)
select project_key, word, o.items as rows_hold, k.items as kept
  from owed o full join kept k using (project_key, word)
 where o.items is distinct from k.items;
commit;
```

The `public.issues` fillfactor reserves space for same-page updates: measured 336–352 B heap tuples leave room for about four more versions in the page's target free space.
It guarantees no page's free space and repacks no existing page, so an update on a packed page can still move the row and add `issues_search` GIN entries even with an unchanged vector.
An index expression or predicate's columns count as indexed columns when deciding whether an update can be HOT, except a BRIN index's.

The queue worker and a search's own drain must each take the same exclusive transaction advisory lock before they read source rows, so a write from an older read cannot overwrite a newer result.
The worker makes each item's vector from the item's own text and reads no `search` column, so a later release can drop those columns; `document_search` still names the version of a document that search reads.
A document's name and slug stay out of its vector, because with them the vector can pass the 1,048,575 bytes PostgreSQL allows where the text's alone does not, and `search_vector` would then keep at most the first half of the text.

**How long the keyword index took to answer a write** is read from two log lines, `dispatch: committed a searchable write` and `dispatch: the keyword index took a write`, each stamped once its commit returned.
Pair a write with the first taken line of its item whose `read_at` is after the write's `committed_at`, and where there is none, once `search_items_queue` holds no row of the item, with the last whose own `committed_at` is; the lag is the difference of the two `committed_at`.
An item edited again after a batch read its text pairs with a later batch, though the first one commits after the edit, so this rule can read a lag too long and never too short.
A write from outside the store's pools, such as the release before's during a roll, logs no committed line.
The rule assumes that each line reaches the log, but a full log queue drops lines: `envoy_dispatch_diagnostic_lines_total{outcome="dropped"}` counts them, and the WARN `dispatch: a full queue dropped log writes` reports them.
A write whose committed line was dropped has no answer.
A write whose taken line was dropped pairs with another batch of its item, so its lag can read shorter or longer than it is, or it has no answer when there is no other batch.

The queue's trigger signals `dispatch_events` with the empty payload, as each event insert does: Postgres folds equal notifications of one transaction into one, so a channel of its own would add a second one to each write that both appends an event and queues a row.
The loops that read the queue listen for neither: the process's own read finds the row and wakes them (`events.LogWaker`).
Keep an issue's status and `updated_at`, and graph visibility and `made_by`, out of `search_items` and read them live, so changing them does not rewrite the item's row.
For each partial event index serving a shadow, keep a predicate the shadow's condition implies; PostgreSQL otherwise cannot use that partial index.

## Row security

No server runs a statement as `dispatch_app` or `dispatch_open` yet: each request works on the system pool as the login that owns the tables, and the server's own access checks decide what an answer shows.
`Open` gives that pool the whole shared pool (`DISPATCH_POOL_SIZE_SHARED`, less `IndexBuildConnections` where the roles include `worker`), so a server that opens a request pool must first give its system pool the smaller part that `divideShared` names.
That server must then check each size against the part that it bounds: the floor of 3 (the shared pool's `Floor` in `role_pools.go`) against the system part, where the meaning graphs build, and `DISPATCH_MEANING_SLOTS` against the request part, where searches read.
In a system part of fewer than 3 connections, no meaning graph builds.

On a deployment whose service login is `NOCREATEROLE`, a database administrator creates `dispatch_app`, `dispatch_open` and `dispatch_row_limited` and grants the first two to the service login (`WITH SET TRUE, INHERIT FALSE`) before the migrations run.
Dump the database with `pg_dump --enable-row-security` as a login that does not own the tables: `pg_dump` switches row security off by default, and PostgreSQL then refuses such a login every table that has it.
A dump login that inherits `dispatch_reader` or `dispatch_row_limited` also needs the role `dispatch_dump_reader`, or its dump lacks rows of three tables without an error while a project is private or is being made private ([the roles of a database](../../../infra/docs/gcp-dispatch-inputs.md#database-roles-on-an-instance-of-your-own)).
Row security on `issues` is enabled without `FORCE`, and a second policy gives every login but `dispatch_app` each row that it had, so that a server of the build before keeps working during a roll.
`dispatch_request_role()` also reads `session_user`, because a function that runs as its owner sees neither `current_user` nor the `role` setting of a connection that logged in as `dispatch_app`.
`20261225194950_issue_row_security` sets a `lock_timeout` of three seconds, because its exclusive lock on `issues` waits for each open read and later reads wait behind it.

Each connection of a request pool starts as `dispatch_app`, and each transaction sets the role again, so a reset of a connection gives no request the owner's rights.
A transaction takes the role that `dispatch_role_for_build()` names for the step of its build (`buildStep` in `viewer.go`), so that a later release can take a right from `dispatch_app` while servers of an earlier step still answer.
The request pool hands out no connection, copy or separate pool, because a statement on one would run outside the viewer.
It gives `AcquireJudged` and `ReadSnapshot` of the system pool to the server's own work (`WithSystemWork`).
It sends each statement in one batch with its viewer, so it opens in `pgx`'s default query mode alone.
A statement whose arguments name an execution mode or a result format costs two more round trips there, because pgx puts neither in a batch.
A transaction sends its viewer in the message of its begin, behind the settings of `BeginSet`, which may set none of the transaction's modes there.
A repeatable-read transaction resolves its viewer inside its own snapshot (`WithTransactionViewerSource`), because grants read before it could admit a reader who had lost the access by then; so `ReadSnapshot` sends its first batch there in a round trip of its own.
Without that source it opens only under a fixed viewer (`WithViewer`).

In a policy or an owner-run function, read the viewer's projects as `project_key in (select unnest((select dispatch_viewer_projects())))`, which PostgreSQL runs once for each place in a statement that reads the table, and keeps as a hash table.
Without the inner `select`, the planner also runs the function while it plans, and `= any((select dispatch_viewer_projects())::text[])` compares each row with each project in turn.
`dispatch_viewer_projects()` and `dispatch_privacy_active()` read `projects` as their owner, so that a policy on `projects` can call them and cannot hide from them the private project that they look for.
Never let `dispatch_privacy_active()` ask the row security switch: the server's own access checks ask it too, and they alone hide a private project while the switch is off.
Open it to no login but one that inherits `dispatch_dump_reader`: a deployment can refuse a read login that may run a function of the tables' owner.
So the policy `dispatch_read_logins_evidence`, which hides the evidence of a run from `dispatch_reader` and `dispatch_row_limited` while a project is private, asks the function's two tables itself, with the rights of the login that reads: a rule that hides a private project from one of these roles would also end that limit.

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
So a file that puts a table under row security makes the policy `dispatch_open_role` there itself, or the call at the end would hold all such tables at once; `20261229080401_issues_open_role` makes it for `issues`, which an earlier file secured.
That file stands before every file that locks other tables: a run that starts after a failed one calls the function inside those files, and would wait for `issues` with their tables locked.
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
A decorator that wraps a transaction must implement `WrappedTx`, or the store cannot find the transaction's viewer and role and runs a rule without switching to the owner.
`dispatch_app` cannot execute the raw inheritance traversal, because that returns hidden ancestors; `dispatch_issue_inherited_values` returns only values derived for subjects that the viewer can read.
It can execute `search_upkeep_issue_classes`, which answers keys of issues and so must keep its caller's rights: as its owner it would answer the keys of hidden issues.

The functions that leave the search upkeep's worker its work after a write run as their owner.
Those that mark a change leave no mark and raise no error where they do not see the row of `search_upkeep_state`, so with a policy that hid it from the writer, search would keep the old text.
A request writes the windows of a text through `search_upkeep_slot`, `search_upkeep_touch_slots`, `embedding_windows_enqueue` and `embedding_windows_dequeue`, so it needs no right on `embedding_queue` or `search_upkeep_window_slots`.

Set `security_invoker` on each view, also on one that a later migration replaces, because a view otherwise reads its tables as its owner, past every policy.
In a migration that makes a `security definer` function, revoke `EXECUTE` from `PUBLIC`, which PostgreSQL grants on each new function, and pin `search_path` to `pg_catalog, public, pg_temp`.

Read a delivery-rank revision with `IssueRankRevisionOf` or `ProjectRankRevisionOf` (`rank_revisions.go`): the two tables hold no project, so no policy can judge their rows, and these answer a request only for what its viewer sees, and null otherwise.
A list that is read only at a past time takes the stored number, `StoredIssueRankRevision`, because the shadow of the table answers there.
Record in an event the stored number, `StoredIssueRankRevision` or `StoredProjectRankRevision`, because a null there makes the whole payload null.
Under the policies, while a project is private, the one who creates another project does not see the new one yet, so the event of its creation would fail.

A release that replaces `dispatch_role_for_build` then waits for each transaction of the server's login that began before (`20261229080404_role_for_build_wait`), because it keeps the role of a request that it began with.
It waits for 10 minutes, as long as a write may run, and then fails with the process, the start and the application of each such transaction.
A warning names them when the wait begins, since a deployment can end the process before the error comes.
A transaction whose start PostgreSQL does not show counts too: it keeps none while `track_activities` is off.
The release before serves on.
Start the release again once they have ended. End one that does not end by itself with `select pg_terminate_backend(<process>);`.

### The policies and the look-ups

- Each table of content has the policy that its class in `RowSecurityClasses` says (`rowSecurityPolicies`). The files `*_content_policy_*`, `*_search_records_policies` and `*_other_policies` are rendered from the list, and `TestContentRowSecurityMigrationMatchesRegistry` compares them with it.
- A table that no request may use has the policy `false`, and its file takes the rights of `dispatch_app` away too, so a request that names it fails instead of reading nothing.
- A table whose entry says `ClosedLater` still has a handler that reads or writes it in a request. Close it in the change that moves the last such handler, and take its line out of [`row_security_closed_later.go`](row_security_closed_later.go) there. The switch refuses until then (`tablesLeftOpen`).
- PostgreSQL applies the policies of a partitioned table only to a statement that names that table, so each partition carries them too, from the transaction that makes it (`protectPartition`). A server closes a partition that a server of the release before made (`protectPartitions`).
- Where no leakproof condition finds the rows that a request needs, it takes their keys from a function that runs as the owner. Such a function applies the policy's own rule before any limit, and answers nothing of a hidden row. `RowSecurityPredicate` renders the rule into it, and the test beside each compares its answers with what the policy lets through.
- Five functions tell a hidden name from one that nothing has: `dispatch_hidden_projects` and `dispatch_project_hidden_private` for a project's key and `dispatch_role_held_hidden` for a role, because an access rule asks for the difference, and `session_title_readable` and `dispatch_session_recorded` for an agent, because the list of agents has to tell an agent without a title from one whose title is hidden, and one that never used Dispatch from one whose entries are hidden. Each answers only about the names that it is given.
- `dispatch_session_visible`, `dispatch_session_content_visible` and `session_title_readable` take their reader from the settings of the transaction, so a caller cannot name another one. `session_clause_visible` and `session_content_visible` take it as an argument, because servers of earlier builds call them so.
- A row in `agent_sessions` is no proof that the agent used Dispatch, because a migration gave one to each agent of the listener's list. A rule that asks for a record of an agent asks `dispatch_session_recorded`.
- The policy of `legion_fences` also hides the fence of a project from a daemon that may not see that project. Such a daemon would read a fence of 0, so its late write would pass, and it could not raise the fence. Move both reads and the raise to an owner rule before a request works as `dispatch_app` (`legion/fence.go`).
- The down files of `20261229080200_projects_cover_all` and `20261229080307_check_result_supersession_keys` fail once the policies are there, which use the function and the columns that they drop.
- Each function that a request may run as the owner stands in the catalogue of `storetest/request_calls.go` with a call that finds a row, and a test runs each call and refuses one that reads a growing table whole.

### How the triggers find and lock rows

These rules hold in the generator (`row_security_*.go`), and a change of it has to keep them.

- A migration takes the locks of several tables at once or none, and never waits for one while it holds another, because that could end a person's save as a deadlock (`lockAtOnce`). A file for one table may wait.
- The conditions that let an index find the rows of a propagation stand before the edge's own condition, because PostgreSQL can check conditions in the order in which they are written (`lookupHints`).
- The trigger reads an artifact by its address or by its id in one of two statements, chosen by the slash that every address has, because one condition for both reads the table through a bitmap (`eachSearch`).
- The markers of a row are decided before its sources are read. An item that is committed between the two reads then leaves the marker beside its keys, which hides the row until the next trigger; in the other order the row would have neither (`markerSteps`).
- A trigger takes the lock of a value, such as a commit or the number of a pull request, in a statement of its own, so that the reads after it see what the holder left (`stampValueSteps`).
- A new row whose primary key is stored already takes the stored keys, after a lock in a statement of its own. If the holder deleted the row, the new one gets keys of its own (`storedKeysSQL`).

- On the full way of a stamp whose table has `primaryKeyRead` set (the stamps of `20261231231143_primary_key_stamp_read` and the later ones that the generator renders), a source joined only by the source's `id` (`p.id = t.<column>`) that the stamp locks where a lock is owed is read by that `id` in a statement of its own, after the stamp's conditional `for key share` statement, in place of the search that gathers the source's rows (`primaryKeyReadSQL`).
  Where that source is the row's one parent and gives it only its project, the stamp sets the key from that read, without the query that chooses the keys (`projectAssignment`).

- An insert of a link has a short way, for a row whose sources each stand once with one project and nothing else. At any doubt the full way judges the row from the start, and only the full way sets up its many variables (`plainStampSQL`).
- A link whose source has no keys is left to the key fill while the fill of its table has not begun. The source stays locked until the commit, so either the source's first keys reach the row or the fill still has to come (`withoutKeysSQL`).
- The insert of an event, a document, a comment or a message passes its keys on along `Late` edges alone (`NarrowInsert`): in the tables whose rules are installed, every other row that names the item is written after it, and its own trigger reads the keys. Only a broadcast is written before the row whose keys it takes, a message, so a message with a `broadcast_id` passes its keys on at its insert, by a trigger of its own (`insertTriggerSQL`). A node of the graph is written before its item too, and its edges are `Late`, but the rules of the relationships are not installed yet. An edge of these four tables that is not `Late`, also one of `Changes`, needs a foreign key or a reason in `judgedEdges` (`TestALateParentsInsertReachesItsRowsAlone`).
- An update that only completes a row's keys passes nothing on, and takes no stronger lock on the row, while no fill of the tables below has begun: a row below that reads those keys waits for them itself, and its fill reads them. Such an update gives a row its first home or owner, or its first list of second projects while its home, its owner, its parties and the columns by which other rows find it stay as they are. Every other change of keys passes on at once (`firstKeys`).
- From the start of a table's fill on, such an update passes the keys on at once, because the fill may have walked past the rows below. So while the fill of `messages` has not reached a message, the deletion of that message and the relay of its delivery can meet in a deadlock. The delete runs its whole transaction again after `40P01`, at most five attempts, and writes no error response before deciding whether to retry. If PostgreSQL ends the relay, the relay tries again by itself. The tables below `messages` are filled after it, and not while it is unfinished (`holdDependents`), so they bring no such case of their own.
- While `dispatch.key_fill` is set and `JudgedTriggers` names a trigger of the table, the propagation also counts the rows in which more than the keys changed. It reads each row as it stood before with a query in `returning` (`storedRow`): PostgreSQL 17 has no `old` there.
- While the key fill works, it locks those rows in a separate statement before comparing them, so a change that another writer commits during the wait is not counted as the fill's own.
- An update leaves a row that lacks its source rule to the fill, because its item can be in a transaction that is not committed yet (`leftToFill`).
- An update of a row of `document_blocks` or `document_block_texts` leaves a row without keys to the fill of that table until the fill has begun, because one write changes many rows of these tables, and an edit does it while it holds the lock of its issue. A trigger of the whole statement reads the beginning once, and the condition of the row's trigger reads what it found (`UpdatesLeaveUnfilled`).
- The trigger that stamps a row without keys at each update (`zz_row_security_stamp_unfilled`) cannot go from either table: an update can bring the row to a page that the fill has passed, and the fill ends after a walk that finds nothing, so without the stamp the row would stay without keys for good.
- A table without a row in `key_fills` has a fill that has not begun: the fill stores that row before its first block, and then waits for each transaction that could have missed it.
- A function that gives a row its keys plans each statement once in a connection (`plan_cache_mode = force_generic_plan`) and searches an index where there is one (`enable_seqscan = off`). PL/pgSQL would otherwise plan a statement anew at each of its first five runs, which costs a connection's first saves more than the statements themselves. The one plan is made without the row's values and kept until a table is analyzed. Made on a table of a few rows it would read the whole table, also when the table has grown, which the second setting prevents. A new function names both settings in its own text and joins `onePlanFunctions`, once `TestOnePlanForEveryRowReadsNoMoreThanARowsOwnPart1` or its `Part2` covers it, or it stands with a reason in `withoutOnePlan`. The list of `20261231060000_one_plan` itself (`firstOnePlanFunctions`) stays as it is. It must look no whole key up that another index serves in part (`TestAFunctionWithOnePlanLooksUpNoKeyThatALooserIndexServes`): on a small table both cost the same, and the one plan can take the wrong one. It must write nothing, because the triggers of others would run under its settings, and it must not read a partitioned table, because one plan locks every partition.
- A table whose trigger needs what a later migration makes gets no trigger before that migration, because the key fill would pass over a row with the keys of an earlier form (`contentStampedLater`).
- The registry that renders the content stage's files leaves `doc_room_state` and `issue_role_holder_revisions` open, because those files are older than their keys. A later file each has the columns and the trigger, and that of `doc_room_state` passes a document's keys on to it (`contentMigrationRegistry`, `RowSecurityDocumentRoomsSQL`, `RowSecurityRoleHolderRevisionsSQL`).
- A table that has a column `owner` for something else keeps the owner of a row under another name (`OwnerKey`): `doc_room_state.owner` is the server process that holds the document, and `owner_key` is whose document it is.
- What a writer sees is judged by the list of projects alone, because a session can name a project that Dispatch does not hold (`writerKeysSQL`).
- A policy reads the reader's projects in a subquery that names no column of the row: PostgreSQL then hashes the list once, and it can copy the policy of a partitioned table onto a partition (`seesProject`, `seesProjects`).
- A batch of the key fill carries conditions that are always true, because PostgreSQL expects half a percent of the table for a range of blocks and would read the sources whole at each batch (`fillRows`).
- No migration names a table of `RowSecurityClasses` that only marks a fill that has ended, because another migration can drop it first.

## Columns that repeat a fact of the graph

`graph_nodes` and `graph_tuples` hold each fact once.
A table repeats one only where a list, a limit, a foreign key or the row's protection needs it in the row.
`statedColumns` in [`one_source_test.go`](one_source_test.go) says of each column of these tables what it is, and `TestEachCopiedColumn` fails on a column that has no class there.

Three parts of the database keep such a column, and all three call the first:

- **The derivation**, such as `going_request_copies`, takes the id of a row and returns its repeated values from the graph.
  It takes only a node of its own source, so a node has a row in one table at most.
  No other SQL works one out, so one change of a rule changes the fill, the guard and the migrations together.

- **The fill**, a trigger named `item_fill`, puts the derivation's value in a column that the insert leaves null.
  A value that the statement gives stays, because a server of the release before gives each value itself.
  PostgreSQL runs the triggers of a table by name, and `zz_row_security_stamp` makes the row's protection keys from the filled values, so the fill's name must sort before it.

- **The guard**, constraint triggers on the table and on `graph_nodes` and `graph_tuples`, compares the row with the derivation at the end of the transaction, and refuses a row that differs or has no node.
  It waits for the end because a server of the release before can write a row before its node.
  It first takes a lock on the item's id, and reads the row and the graph in the next statements.
  Each transaction that changes one side runs the guard after its change and keeps that lock until it ends, so the second of two such transactions sees what the first left.
  The lock is on the id, because neither the row nor the node can stand for it: one that is not committed yet is invisible to another transaction, and a lock on one that another transaction replaces meanwhile holds nothing.
  The guard locks neither of them, so it waits for another guard alone.
  It refuses a transaction that is not `READ COMMITTED`, because under a fixed snapshot the next statement does not see what another transaction committed.
  On the two tables of the graph the condition stands in the trigger's `when`, because every save writes them, and PostgreSQL calls and queues nothing where it is false.

To add such a column, in two migrations:

1. Add it to the result columns of the derivation, to the assignments of the fill, and to the comparison and the message of the guard.
   PostgreSQL gives a function no other result columns in place, so drop the derivation and create it again with the column.
   Replace the functions of the fill and the guard in place.

2. Start the guard for every column that the derivation newly reads, also for one that only picks the fact that counts, such as `seq`.
   PostgreSQL cannot change the `when` of a constraint trigger in place, and dropping the trigger stops the reads of its table.
   So keep the trigger that is there, and create one more update trigger beside it, with a name of its own and a `when` that compares the new columns.
   The fill's trigger can be replaced in place, with the new column in its `when`.

3. Take the locks of the tables that get a trigger in one statement with `nowait`, in a mode that lets reads go on.

4. Compare every row with the graph in the second file, in one statement and with no lock that stops a write: the guard judges each write from the commit of the first file on.
   The file stops at a row that differs and lists each one.
   Repair nothing there: a row that differs is a defect of a writer.

5. State the column as `derived` in `statedColumns`, and let the server write null for it after the node.

The guard refuses a row that a test writes by hand without a node.
`storetest/facts` runs the statement and makes the graph follow the rows in the same transaction; its `RowWithoutFacts` stores a row that the guard refuses, for a test whose subject is such a row.

## Statement classes

`ClassOf` says from a statement's text alone what the statement does to rows: it reads, locks, writes, copies in, or writes only the tables of a request's own bookkeeping.
It reads the text with the lexer that `asof.Bind` uses, and a text that it cannot read, or a statement that it does not know, is a write.

A select of a function that writes is a write, and one of a function that locks is a lock.
`cmd/sqlfunctions` lists both kinds from the `create`, `alter ... rename` and `drop function` statements of the migrations, and passes over the baselines, whose files it reads.
`TestTheFunctionListIsTheMigratedDatabases` reads each function of a migrated database with libpg_query, so it fails where a migration makes or replaces a function in another way, such as an `EXECUTE` of a built string, and the list lacks it or has another class for it.

A bookkeeping table (`sqlclass.BookkeepingTables`) has no trigger whose function writes a table that is not on that list, and no delete or update of its rows cascades to a table that is not on that list: such a write would not show in the statement's class.

`testdata/classof_sent.tsv.zst` holds the statements that the server sent while its tests ran, each with its class, but none that differs from a shorter one only in a constant or a repeated clause, and no utility statement, such as a `create` or a `savepoint`, that is a write.
A test holds `ClassOf` to the class and to libpg_query's parse of each one.
Where that test and `ClassOf` disagree, change the reader and not the record.
`cmd/classcorpus` writes the file from a list of statements and names the statements that it lacks.

## What a transaction wrote

Each transaction that `Begin`, `BeginTx` or `BeginTxWithAcquireBound` of a `Pool` gives, and each savepoint of one, is one type (`classedTx`), which keeps whether it wrote: a statement of the class `Write` or `Copy`, alone or in a batch, sets the record.
A read, a lock and a write of a bookkeeping table leave it as it is.
The release of a savepoint hands its record to the level outside, and a rollback to it drops the record.
An end of a savepoint that failed keeps the record, because the server may have rolled nothing back.
On a request pool the same type carries the viewer and the role, and takes its steps as the role that `dispatch_role_for_build` names.
The statements by which the store sets them are reads, and the text of a begin, which holds the viewer's names, reaches no class and no cache.
A begin query or a commit query of a caller's own (`pgx.TxOptions`) is refused, and so is an `IsoLevel`, an `AccessMode` or a `DeferrableMode` that is none of `pgx`'s constants, since `pgx` sends each as it stands.
Begin a transaction that needs a setting before its first statement with `Pool.BeginSet`, which sends the settings in one message behind the begin.
`Snapshot` opens that type read-only at repeatable read and refuses every non-Read statement, every setting that `asof.Bind` does not admit, and changes of `transaction_isolation` before sending them.
Its savepoints keep those refusals.
`ImportSnapshot` opens a Snapshot of the view that another transaction exported, and imports it in the message of the begin.
`ImportSnapshotWithin` also bounds the wait for its connection and sends settings in that message.
`ImportSnapshotAtOnce` takes only a connection that is free at once.
`ReadSnapshot` shares its begin and commit round trips with its first and last batches, judging all their items before either batch is sent.
Its middle batches and rows have the same refusals.
Where a request's viewer is resolved in the snapshot, the first batch takes a round trip of its own.
`Commit` and `Rollback` return the connection.
`TakeReadSnapshot` takes the checked connection first and `Begin` sends the opening batch; there `Commit` ends only the transaction.
`Release` returns the connection, so a streamed issue list shapes its final display trees under its connection hold and gives the connection back before writing its final block.
`InSnapshot` commits a read callback only when it succeeds.
`ConnectSnapshots` owns a dedicated connection that exposes only Snapshot transactions.
`Pool.Rooms`, `Pool.DocumentChecks` and `Pool.Compaction` return a `SeparatePool`, which gives document work judged single reads, Snapshots and background transactions without the shared pool's nested-acquire guard.
`SeparatePool.Snapshot` sends its idle bound in the begin message; zero keeps the session's bound.
`SeparatePool.Acquire` marks its raw loan for retirement before any judged reuse, while ordinary reads, Snapshots and the loans of `SeparatePool.AcquireJudged` reuse clean connections.
`SeparatePool.Begin` inherits no request commit steps.

`DECLARE` carries the class of its query, and `WITH HOLD` is a Write because it can run the query during commit; `FETCH`, `MOVE` and `CLOSE` are Read because the declaration already carried the query's effects.
An unknown cursor form is a Write.

At `COMMIT` the type takes the steps of the context (`WithBeforeCommit`) only where the record holds a write, and the mark of a request's `Idempotency-Key` is such a step.
So a transaction of bookkeeping alone marks no key.
The question whether the credential of the request still stands (`WithBeforeWrite`) is one too, and comes before that mark.
The check before a request's write (`WithBeforeWrite`) follows no record: it runs before the transaction takes a connection, unless the transaction begins read-only.
The step of the Legion fence (`WithFenceStep`) does not follow the record: it runs first, in each transaction that did not begin read-only, and asks PostgreSQL whether the transaction wrote, so a transaction of bookkeeping alone is fenced too.
The transaction stays open until `COMMIT` returns, so where a step panics the caller's deferred `Rollback` still ends it and gives its connection back.
A write beside the request, which must not mark its key, begins under `AsideFromRequest`, which leaves the fence's step and takes off the others and the check.
A key that a write left unmarked lets the repeat write a second time, and a key marked for nothing answers the repeat `409 KEY_COMMITTED`: so a statement in doubt counts as a write.
The mark itself also asks whether Postgres gave the transaction an id, so an update that changed no row marks nothing unless a row lock or another statement took one.

A statement that the type does not see would leave the record wrong, so the type refuses what goes past it: `Conn`, `LargeObjects`, `Prepare` and the `Conn` of its rows, an argument that rewrites the statement (`pgx.QueryRewriter`), and a statement that begins or ends a transaction or a savepoint.
The pool refuses such an argument and such a statement too, alone or in a batch, since a transaction that a text begins keeps no record.
It takes one form of it: a batch of reads and locks alone whose first statement is `begin` and whose last is `commit`.
The type and the pool let pass the two arguments that `advisorystore` puts on the statements around a lock (`advisorystore.OwnRewriter`), since neither changes a statement.
A batch that begins a transaction (`pgx.Batch.BeginTx`) is refused as well, on the pool and in a transaction.
A test sends a script that begins or ends a transaction with `storetest.RunScript`.
The pool and a transaction send a batch as copies of its items, so set each callback before the send: one set later is never called.
An argument that calls its own transaction, or the `JudgedConn` that sends it, while `pgx` encodes it is refused: the statement is judged and recorded by then, and a savepoint rolled back in between would take its write out of the record.
Use `BackendPID`, `TxStatus` and `ConnClosed` for what a caller reads from the connection, and `Begin`, `Commit`, `Rollback` and `RollbackAndRelease` for a savepoint.
A statement on the pool itself, or on a connection that `Acquire` or a separate pool gives, reaches no record and marks no key.

### Where Postgres reads the text otherwise

A class is right only where Postgres reads the text as `ClassOf` did, with `standard_conforming_strings` on and `client_encoding` `UTF8`: under another value a backslash can end a string elsewhere, and the rest of the string runs.
Before each send, the pool and the transaction compare the values that Postgres last reported for the connection, which takes no round trip.
Where one differs, the transaction refuses the statement (`TextSettingError`), and the pool closes the connection and takes another one.

A setting that a batch itself changes is not reported before the batch is sent.
So a batch of several statements needs a connection in `pgx`'s query mode `cache_statement`, the default, in which Postgres parses each new text of the batch before it runs the first statement.
In `cache_describe`, `describe_exec` and `exec` Postgres parses a text after it ran the statements before it, and `simple_protocol` joins the texts to one.
The store refuses such a batch there, and `PoolConfig` and `ConnConfig` refuse a database URL that sets another mode.
A mode that is an argument of one statement stays allowed, since that statement is a send of its own, but in `simple_protocol` only without other arguments: `pgx` writes those into the text, and its reader of the text can take a string's end for an escape.
In a batch `pgx` reads such a mode as the first value and not as an option, so on a connection in `simple_protocol` a batch takes no argument at all.
Write a value that has to stand in the text with `WithLiterals`: it finds the parameters with PostgreSQL's lexer, and the text that it gives is judged whole.
Send such a text in `simple_protocol`: it seldom comes twice, and in the pool's mode `Query` would prepare it, which takes one more round trip and pushes a statement that does come again out of the connection's cache.

`pgx` looks each text up among the names of the connection's prepared statements, its own cache's among them.
So a borrower that has the connection itself can leave a statement there that runs for a later transaction's text, and one that `pgconn` or a `DO` block prepared shows in nothing that `pgx` keeps.
Therefore the pool marks each connection that `Acquire` or `AcquireFunc` lends, and closes a marked one where a transaction or a statement of the pool would take it next.
Another borrower may have it again.
Such a loan costs the pool up to one new connection, so take none on the path of a request: `AcquireJudged` gives one connection for several statements and judges each, and the pool keeps it.
A background step that gives its loan back with `ReleaseAsNew`, `FreeLockAsNew` or `FreeUnlockAsNew` spares the pool that: they run `DISCARD ALL`, forget `pgx`'s prepared statements, record the session's default `statement_timeout` again, and only then take the mark off.
A new connection was never lent, so a begin always finds one, even where the whole pool was lent.
A text setting can be wrong on new connections too, in a pool that was opened without the store's session settings, so there the pool gives up with `TextSettingError` once it has closed one connection more than it may hold.
The pool and a transaction refuse a SQL `PREPARE` under a name that `pgx` gives its own statements; under any other name it stays allowed.
They refuse every `DO` block: the store cannot read what the block runs, and a statement that it prepares outlives even the rollback of its transaction.
A command or a test that needs one, such as to send the file of a migration, sends it on a raw loan (`storetest.RunScript` in a test); no request takes that way.

A one-trip batch at a cut keeps no prepared statement (`SendTxBatchUnnamed`), so Postgres parses it text by text.
It goes only in a transaction that began read-only, where Postgres refuses a write that a text hides, and such a transaction refuses a `SET` of its modes, which could make it writable before its first read.

### How the tests hold the record

The tests hold the record to the database: under the write oracle (`storetest.UnderWriteOracle`), each commit whose record holds no write asks `pg_locks` for a table that it wrote, and a test program that finds one names the transaction's statements and fails.
`storetest.SentStatements` leaves out the oracle's own statement, so a test that counts what the code sends counts the same with it.
`DISPATCH_TEST_WRITE_ORACLE=off` turns the oracle off.
A write in a function that the test itself creates is a miss too, since the record knows the functions of the migrations alone: run such a call on a connection from `Acquire`.

## Row security switch

`row_security_switch` holds one row, which says whether requests run under the row policies.
While it is off and nobody is limited, no policy judges a request: a build of step 1 runs its requests as the tables' owner, and one of step 2 as `dispatch_open` (`buildStep` in `viewer.go`).
In every other state each request runs as `dispatch_app`, under the policies.
Only `envoy-dispatch row-security` writes the row, on an operator's word: no server, no request and no later release changes it.

A project can turn private before the switch is on, and the switch goes on and off while one is private.
While it is off, the server's own access checks alone hide such a project.

Nobody is limited before the switch is on: `access.SetMemberKind` refuses to limit a person (`store.RequireRowSecurity`).
It also refuses while a transaction is open that began before the switch was seen to be on, since that one can still read without the policies.
A write by plain SQL gets past this refusal.
The next transaction then runs under the policies, because somebody is limited, but one that is open already does not.

Run each command where the server's `DATABASE_URL` is set, with the release that serves:

1. Read how it stands with `envoy-dispatch row-security status`.
   It says since when row security is on, or that it is off, and names each point in the way of the first limited person that Dispatch can find by itself.
   It also lists what a person has to check before row security is turned on, before the first limited person, and before the first private project.

2. Check what it lists for turning row security on, and make sure of what must be live by then, since no command can see it:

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

   - A request may read or write a table or a view whose rows no policy judges (`tablesLeftOpen`).
     It asks the database, and names each table once, under one of these reasons:

     - A handler still uses it, as its field `ClosedLater` says. A later release closes it, once no handler reads or writes it in a request.
     - Nobody has decided yet whose rows it holds (`RowSecurityOpen`). Decide its class in `RowSecurityClasses` and in `table_classes.txt`, and bring its policy or take the right away.
     - No class says whose rows they are, as with a table that has no entry or a partition that was detached from its table.
     - Its rows belong to a project or a person, or no request may use it. Bring its policy, or take the right of `dispatch_app` away.

     Three kinds do not count: a table of class `RowSecurityNone`, a view that reads with its reader's rights, and a table of the server's own work that requests use (`Requests` without `ClosedLater`), whose rows hold no words of an item.

   - The database has no validated checks of the stored keys.

   No migration makes those checks yet, so it refuses always.
   If the command ends before it says since when row security is on, run it again: it finishes what the first run left.

4. Before the first limited person, read the status until Dispatch finds nothing open but the time that step 6 sets: it also waits for 24 hours with row security on.
   Every route has to meet its time limits for these 24 hours, which no command checks.
   An older transaction that it names has to end first.
   End one that does not end by itself with `select pg_terminate_backend(<process>);`.

5. Before the first limited person, and before the first private project too, whether or not row security is on, make sure of what must be live by then:

   - Every server has run for 7 days a release that notes which projects a run of the command bar read.
     An older run names only the projects of its own issues, and its author can read it for 7 days, also after losing a project that it read.

   - Every message server (the listener) runs a release that asks Dispatch's stored privacy answer whether anything is hidden.
     An older one knows only the list of private projects, which says nothing of a limited person or of a project that is being made private.

6. Before the first limited person, say from when every use of a session is known, whichever credential brought it:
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
   Limit nobody before that time has passed: until then `envoy-dispatch row-security status` names it.

7. To turn it off, run `envoy-dispatch row-security off`.
   It refuses, changes nothing and exits 1 while a person is limited, and names each.
   While row security is off, a use of a session can go unrecorded, so the time of step 6 holds no longer: run `delete from session_history_complete` afterwards, and do step 6 again after the next `on`.
   A session's stored readers (`agent_sessions.parties`, and the rows that take them from there) then have to be worked out again too, before anybody is limited: a new time changes no row, and no command does this yet.

Once a project is private, a person is limited or row security is on, no rollback goes back past the last release that protects rows.
An older server can name a hidden project in an event and keeps copies in the command bar without their sources, and under the policies it answers 500 for the lists of agents.

Turning it on or off and a write that limits a person wait for each other at the switch's row, so none of them passes another that has not committed.
The write shares the row until it commits (`store.RequireRowSecurity`), and turning it on or off changes the row before it asks whether it may; where it may not, it rolls that back.

## Statement bounds

The role's default `statement_timeout` (`RoleStatementTimeout`) ends a statement that runs past it, so a statement known to run longer sets a bound of its own, unless its only work is to take a lock or to build an index concurrently.
In a transaction, send a statement whose only work is to take a lock through a lock-wait helper such as `ExecLockWait` or `QueueLockWait`, unless a `lock_timeout` of its own bounds it.
An advisory lock whose key has a row in the registry goes through its take in `advisorystore` instead, on a transaction and on a session alike ([the registry](advisorystore/README.md)), except the callers that still take through store's helpers until they move to the registry: the take lifts the default by itself.
Send any other lock of a session, on a connection that holds no transaction, through `ExecSessionLockWait`.
The move of the delivery changes (`DrainPending` in `internal/dispatch/delivery`) queues its lock wait itself, in a pipeline that runs outside a transaction block and whose lock ends with it: `SaveStatementTimeout`, `LiftDefaultStatementTimeout`, the statement of the registry's take (`Take.SQL`) and `RestoreStatementTimeout`, and then the move, which so runs under the bound that was in force before the wait.
Queue a lock wait that way only where no statement of the pipeline names a table, because pgx prepares them all before the lift runs, and the prepare of a statement that names a table can wait for that table's lock.
A lock inside a statement that also reads or writes rows keeps that statement's timeout, the default or its own, unless the statement goes through such a helper, as `keptHeadRead` in `internal/dispatch/delivery` and `search_upkeep_touch_slots` do.
No lint finds a new lock wait that misses this rule, so a review has to.
Give a statement that Query Insights named past 30 s twice its longest measurement, rounded up to 10 s, or 140 s where Query Insights gives only a band, 16.8 to 67 s.
Some statements that production measured past 30 s have no such bound, because no Query Insights row names them: twelve rows of `pg_stat_statements` at 30 to 64 s, and one whose longest call took 141 s at a mean of 8 ms over 4,809,105 calls.
They run under the default.

The index of a whole document version has `wholeVersionStatementTimeout`, because its statements grow with the version's blocks: at 150,000 blocks the `graph_nodes` insert took 17.8 s and the `document_blocks` insert 23.1 s alone on a build runner, and past 30 s under load.
Begin a transaction with that bound only where none of its lock waits must stay unbounded, as in a document's settlement and the block-index reconciliation.
Their lock waits end at the same bound.
The settlement that shutdown starts for an open document ends sooner: it has at most `ShutdownDrainBudget`, and waits only 100 ms for the document's cursor lock.
Every other transaction of the server bounds the index alone, so that its lock waits keep the bound they had.
Queue `refs.ClearExcerpts` after the index gives its bound back, because it waits for row locks.

The stamp of a document's `block_refs` rows, `refs.RecordExcerpts` and `refs.MarkStaleExcerpts` have bounds of their own, because each can write every mention row of a document: at 150,000 rows the last two took up to 20.6 s and 12.0 s, past a third of the default.
The Inbox's mark-all, dismissal and `/api/v2/me/marks` writes end each statement, lock waits included, at `inboxReadStatementTimeout`, because they can hold owners' locks that other writes wait for.

The counts fill of an activation of search upkeep (`fillCounts`) locks its tables with `upkeep.LockInputs` before its first read, because that read takes the one snapshot of the whole fill.
Before them it takes `search_upkeep_switched` (`upkeep.HoldUpkeepSwitch`), because its commit records the switch there, and a removal of the older upkeep locks that table first and the inputs after it.
Keep that order.
With the read first, the fill would miss what another session commits between the snapshot and the lock, and a table that the session truncates, or rewrites with `alter table`, would read as empty.

**Every stored message is a comment with the same id, and a bridge carries what the build before release 1 writes to a message.**
The build before release 1 writes messages, beside release 1 during a rollout and after a rollback.
Release 1 reads and writes comments alone.
The keys that a comment's sends go under come from its mention and the attempt's number alone (`model.CommentMentionIdempotencyKey`), whether the comment was a message or not.
Migration `20261230200104_message_bridge` holds every function and trigger that knows both.
It first counts the messages that have no issue and name no session, which no build writes and no comment can be made of, and stops where one stands, having changed nothing.
`message_comments_make` makes the comment of a message, whole and with its thread, under the message's id, and marks it `comments.moved`.
The copy calls it for the messages already stored, and each trigger calls it for a message that has no comment yet.
An older session's answer keeps `messages.target` in `comments.answer_target`, written with the comment, including an answer with no delivery.
This target is not a mention and creates no delivery; an ordinary message or a person's reply keeps no answer target.
An answer's mention comes with a Retry of it, so it has the time of that attempt (`message_retry_mention_added`), and a read at an earlier time shows none.
The older build's comment callback stores an answer with no `answer_target`; a read then takes the target of the attempt whose `reply_id` is that answer.
The live `user_threads_message` trigger uses the same unlimited root lookup (`message_thread_head`), so a new message brings its issue conversation back even beyond 64 parents.
The comment made by the historical copy records no second reply, so it changes neither that conversation's version nor its dismissal.

After that a trigger carries the act, and only what the statement changed.
An edit puts the comment's own text in its history and takes the message's new text, and a delete leaves no text of the comment.
What release 1 knows and the build before did not see stays:

- An attempt of the comment keeps the first answer that it got, and with an answer it keeps its state and its error, so an error report of the build before does not fail it.
- The first outcome of a command that either build writes stays on the comment and on the message, whatever answer each of them names.
- A dismissal hides the whole conversation in release 1, whatever its time.
  So a dismissal on the build before reaches the comment only where each session's reply has a message, which that build's page showed, or where the person has dismissed the conversation in release 1 already; it never moves a later dismissal back.

A session's reply brings back a direct conversation that a person dismissed.
The blocks, references, search and windows of a comment come from its own text, so no later index of the message reaches it.
A row that names a message and is written once names the comment too: a person named in the text, the key of a send, the source of a side question and the question of a rewrite.

A person's reply on an issue goes to the recipient of its thread and to each agent that it names, and only release 1 finds that recipient for a reply below a comment (`addressReply` in `api/core`).
A line of the issue's tree (`under`) goes only to the agents that it names.
So `name_recipient_of_older_reply` (`20261230200106_older_reply_recipient`) writes the mention, its attempt, the attempt's intent and one more of the event's `mentions` for such a reply of the build before, as its `comment.created` is stored, and leaves a line of the tree as it is.
It leaves out a recipient that the reply names itself, and it cannot tell why a reply names somebody else or nobody, so a recipient that the writer took out gets the reply too.
It runs before the insert of the event, because the outbox of either build sends a mention, and leaves out the ordinary copy to the same session, only where the event names one.
Every `comment.created` of release 1 holds the key `direct_session_id`, null on an issue, and none of the build before does: the trigger's condition reads that key, so no write of release 1 starts it.

Two things go from the comment to the message: a delete, and an attempt at the message's own target with its state, its take and its withdrawal.
So the build before release 1 shows no deleted text and runs no taken command again.
Every other write of release 1 stays on the comment, so the two records differ on purpose.
An attempt has one number: `message_deliveries.attempt` is `comment_deliveries.attempt` at the message's target.
Where both builds open an attempt under one number at one moment, the unique key refuses the later writer, whose caller gets an error, and nothing of that write is stored.
`comment_acceptances` lets a post be taken once, whichever build's attempt carried it.

The bridge sets the transaction-local setting `dispatch.mirroring` to `on` while it makes a comment, so the comment's triggers owe nothing the message did not owe (`20261230200021`) and count no reply twice (`20261230200022`), and while it writes an attempt, so the other side's trigger writes nothing back.
Each function names every table, function and type by its schema, since a data-only restore runs the triggers of the rows it writes with an empty `search_path`.

The copy of the moved posts (`store.CopyMovedPosts`, `moved_posts_copy.go`) is the release pass `moved-posts-copy`, the first that `envoy-dispatch migrate` or a step-off boot runs after every migration.
It makes the comment of each message in id order, then has each shared record that names a message name its comment: the posts of a going request, the question of a rewrite and the answer of a word question.
It locks no message.
A write of the build before release 1 to a message whose comment a batch has made waits for that batch's commit, then reaches the comment; a write to a message no batch has reached makes the comment itself.
A batch takes the copy's one record, `moved_posts_copy`, `for update` before any other row, and records its last key there in its own transaction, so two runs take turns and a stopped run goes on from the last commit.
The record holds the step and the last key, never a post's content.
A batch's `lock_timeout` is 500 ms, below `deadlock_timeout`, so a lock cycle ends the batch with a lock timeout (55P03) or a deadlock (40P01).
Its one write statement, with the waits for all its locks, has 500 ms in all (`store.MovedPostsLockBound`), which the server enforces, since a write to a post the batch has locked waits for the rest of its locks too.
`comments_search` files each comment as it is written (`fastupdate = off`, `20261231192801`), so no batch files the pending entries of the batches before it while it holds its rows.
A batch that meets one of these rolls back and runs again from the last commit, for a minute (`movedPostsPatience`), with half the rows after each time the 500 ms passed, and, where one row alone took longer than that, under the `lock_timeout` alone; any other error fails the pass, so the release fails and the build before serves on.
The bound is a time and no count of tries, since under a load of writes many short holds of different transactions can meet one batch in turn.
A post still held after that minute stays pending with the cursor unchanged; the error names the post and its issue or session, and the next migrate run retries it.
A step's first batch and largest batch is its size in `movedPostsCopySteps`: 200 messages, which took about 3 ms each on 2 CPUs.
A later batch is half the one before after a hold past 500 ms (`movedPostsCopyHold`), never below a sixteenth of the step's size, and up to double after a hold under 250 ms (`nextMovedPostsCopyBatch`); each step logs its batch count, its smallest and largest batch and its longest hold.
Once every step has ended, the pass records the block texts the copy queued (below), gives the messages' rows of `search_items` to their comments (`store.FileMovedPosts`), and marks the copy done (`store.MarkMovedPostsCopyDone`), which refuses while a message has no comment or has a row of `search_items`.
One transaction writes the comments' rows of a batch and deletes the messages', so a search finds each post by its words at each moment, with no worker and whatever waits in `search_items_queue`.
The worker then writes a copied comment's row again as it takes the queue, which changes nothing.
Readiness holds a process of this build until then, whatever its roles (`readiness.PassMovedPostsCopy`), so the copy is no role's job.
A run after the copy is done reads that record alone and sends no statement to a message table, so a process of this build still boots after the message tables are dropped.

The two builds can lock one moved post's two rows in either order, since the base locks the message row first on its message routes and the comment row first on its comment routes; Postgres aborts one transaction of such a cycle with no change, and its writer's retry applies it once.
This build's Go code reads and writes no message table and no column that names a message, but the copy, which ends before any process of this build serves, and the key fill, which goes on while they serve.
Each build records that in its fleet announcement (`server_build_announcements.reads_no_message_table`), which the release that drops the message tables reads.
That release also waits until each step of the key fill that reads a message table is done.

**The graph census's comment pass states the nodes the bridge leaves.**
A trigger writes no graph node, since every graph write goes on a write phase's batch (`graphstore/write.go`), so the bridge makes each comment with no node and no facts.
The block-index tick's object pass (`graphcensus.WriteOwedObjectNodes`) runs a comment pass on every tick (`writeCommentPass`), which reads rows, not events, and writes at most four batches of 200 comments a run, so a first deploy's backlog spreads over ticks.
It states the node, the facts and the author of each comment that names no node.
It also gives the node of a direct post that a build before this one stated with no parties the parties of its conversation (`graphstore.ThreadParties`), walking the direct posts from a cursor of its own (`comment_parties_cursor`).
Until the pass states a post's node, the post resolves by its owner row's read rule and lacks its node's facts: its author, its state and its project or parties.

**A moved post's windows are its comment's own.**
A comment made from a message written during the rollout owes its windows at once, as a new comment does, and one the copy makes owes none.
A delete that crosses the bridge deletes the other record's windows of the post, their texts that still wait and their stamp (`embeddings`, `embedding_queue`, `embedding_window_states`), so neither keeps a deleted text.
It takes the owner's search upkeep slot first.
Where a build that does not know `embedding_queue` deletes a message, the bridge takes the message's own waiting texts out of it too.
A comment with no issue and no document owes no windows: `comment_block_state_owner` clears the mark whichever writer sets it, so such a comment, whose text its conversation alone may read, gets no window and no vector from either build.
The moved posts' tick (`docs.Service.ReconcileMovedPosts`), which the block-index loop runs at the block index's pace, marks the copied posts owed their windows once the copy is done, 32 posts at a time in id order under their owners' locks (`oweMovedWindows`).
Its owner locks share the same 500 ms server-enforced bound and retry pauses as the copy and the block-text drain.
It marks only while no embedding waits and fewer than 32 comments wait for windows, so the text written now waits behind one group at most; `moved_posts_copy.windows_cursor` holds the last post it reached, and null once it has reached every one.
It runs in `worker`, in the job `block index reconciliation`, on that job's one lease connection.
Its lease is its own, `moved-posts`, which the release before never takes: under the shared `block-index` lease, a process of that release that served each period first would hold the marks back for as long as it serves.

**A copied post's block texts are recorded before this build serves.**
SQL cannot split a body as `itemblocks.Split` does, so a comment made from an indexed message queues its blocks in `comment_block_texts_owed`.
The release pass records their texts in `comment_block_texts` from the body they were indexed from, the comment's current body or one that `post_body_history` keeps (`docs.DrainCopiedBlockTexts`), up to 200 posts in one transaction under their owner locks.
That transaction has the bound of a batch of the copy (`store.InMovedPostsBatch`): past 500 ms of waiting for all its locks together it gives back every lock it holds and runs again with half the posts, for a minute at most, so busy issues do not hold back the writes of the others.
A deleted post's row is deleted with no text recorded, and so is one whose body matches none, which it logs at WARN.
A drain that fails fails the pass, and the next run goes on from the posts still queued.
No later write queues a row, since every message has its comment by then.

## Retired indexes

Once no statement of a release reads an index, a later release can retire it, unless it is unique, backs a constraint or is on a partitioned table: the store drops it in the background, not a migration.
The release that stops reading it ships first and keeps the index valid and maintained, since a process of the build before it may still serve beside it and read it.
The retiring release lists the index in the store's retired-index list (`store.RetiredIndexes`, [`retired_indexes.go`](retired_indexes.go)), and one of its processes whose roles include `worker` drops the index after it serves (`indexretirement.Run`, `store.RetireIndexes`), having first deleted the index's row of `index_build_declarations` ([Background index builds](background-index-builds.md)).
`<partition>_hnsw`, the one graph of every kind on a partition of `meaning_vectors`, is retired in the release that stops building it, against this rule, because no release reads it: the release before builds it only once the `meaning_vectors` fill is done.
Find it by its partition's name and not by a pattern, because in `LIKE` an underscore matches any character, so `meaning_vectors_p_%_hnsw` matches the graph of one kind too.
No migration builds such a graph, so it has no row of `index_build_declarations` to delete.
Do not queue a concurrent drop behind an index build of the same table: the drop holds an older snapshot while waiting for the build's table lock, and the build can wait for that snapshot, forming a deadlock.
A build that starts after the retirement's last check for a running build can still meet the drop, so do not rebuild a retired index while a process that retires it runs.
A meaning graph build cannot meet it: it takes `store.MeaningGraphBuildsKey` before it reads the retirement's key, and the retirement takes its own key before it reads the graph builds', so one of the two always finds the other and waits.
`pg_stat_progress_create_index` lists a build only once it holds the table's lock, so an empty answer does not show that no build waits.
Before each drop the retirement also reads whether a session holds `store.SearchIndexLockKey` or `store.MeaningGraphBuildsKey`; while one does, as while a build of the table runs or a named replacement is unusable, it sends no drop at all, the retired index's own included, and tries again a minute later.
For a retired graph of a `meaning_vectors` partition it reads the graph pass's key (`MVECIDXB`) too, because its drop between two graphs of a pass would end that pass.
The read of those keys follows the rule of [Background index builds](background-index-builds.md), "The job defers to other builds and gives way to a migration run": the last wait of a search index build or a graph build would wait for the snapshot a queued drop holds.
While a session holds one of them, the retirement's line `dispatch: the retirement of an index is deferred behind maintenance of its table or an unavailable replacement; trying again later` names it in its `error`, at INFO, because that wait ends with the build.
For every other reason to wait, the retirement writes that line at WARNING.
The retirement writes `dispatch: another session holds the index retirement's advisory lock …` at INFO while another process retires the same indexes, or while a search index build runs, since that build holds the retirement's key (`store.IndexRetirementLockKey`) while it builds.
The retirement's session carries `dispatch-index-build`, so a migration that needs its table cancels the drop and the retirement tries it again at its next pass.

Only retirement takes a marked build's index out of the set that can be owed (`Store.OwableIndexes`, [Background index builds](background-index-builds.md)).
`store.RetiredIndexes` lists, beside `embeddings_cosine`, the four indexes of marked builds that landed migrations drop, each with the migration that drops it (`droppedBy`): `issues_in_flight` (built by `20261206010103`, dropped by `20261207080201`), `delivery_run_jobs_failed` (`20261126203311`, dropped by `20261211125128`), `embeddings_window_embedded` (`20261118011208`, dropped by `20261124011837`) and `embeddings_window_unembedded` (`20261118011258`, dropped by `20261124011838`).
So the background job builds none of them again.
It also lists the narrow Inbox indexes `user_threads_unread` and `user_threads_dismissed`, which no marked build makes: each names its covering replacement, and the retirement drops it only once that replacement matches its definition and is valid, ready and live ([Retire the narrow Inbox indexes](#retire-the-narrow-inbox-indexes)).
It lists `issues_rank_order` too, which a marked build makes (`20261217112820`) and no migration drops, and the retirement drops it under the same conditions on its replacement, `issues_rank_list_order` (`20261218234549`).
The replacement has the same keys and also includes `project_key` and `status`, so since commit `e86cf48847`, which added it, no read needs the old index.
This index does not need the proof below that every earlier process has ended: without `issues_rank_order`, a process of an earlier build gives the same answers, only more slowly.
It lists the indexes that only a search for messages read, `embeddings_cosine_message_block` and `search_items_bm25_message`, and retires the graph `<partition>_message_hnsw` of each `meaning_vectors` partition.
No statement of this release or of the one before it reads them, since a search finds the comment that each message became.
Once `embeddings_cosine_message_block` is gone, the search upkeep deletes the rows that it held ([Backfills](../../../../../docs/site/src/content/docs/dispatch/server/backfills.md)).
During the roll of a release that retires an owed index, the release before still owes it: its job builds the index again, and its overdue check can write the overdue line, until its processes stop.
Where the retiring release also drops the index's column or table, that build fails, and the job of the release before writes `dispatch: an index build failed` in place of the build.
An index built again in that way stands until a later start of a process whose roles include `worker` retires it after it starts to serve.
A test built with `-tags testhooks` retires a marked build of its own extra migrations with `store.WithRetiredIndexes("schema.table.index")`, beside the list; `store.CheckRetiredIndexes` refuses an entry written otherwise, as that option's open does.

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

## Key fill

One background job of the server (`search.RunKeyFill`) fills the keys of rows stored before their table had key columns.
The [backfill guide](../../../../../docs/site/src/content/docs/dispatch/server/backfills.md#filling-the-keys-of-stored-rows) describes its batches and the progress that `key_fills` holds.
A release that takes a step out of the fill deletes the step's row in a migration, because every row without a `done_at` keeps the fill from being done.

`key_fill_control` holds one row: `paused` says whether that job may run, `duty` and `wal_bytes_per_second` give its pace, and `watched_until` says how long somebody watches it.
Its migration makes the row: paused on a database where `projects`, `issues`, `events` or `agent_sessions` holds a row, and not paused on a new one.
A restart or a later release keeps what the operator chose: a server writes `paused` only where the fill stops itself, as below.
The job reads the row before each batch, so a pause or a new pace takes effect at the next batch, with no restart.
While the fill is paused, the job fills no row and reads the row again every five minutes, plus up to 10%; each process that runs it logs `dispatch: the key fill is paused` once for each pause.
A program that watches the fill sets `watched_until` and moves it on.
Once that time has passed, the fill stops on purpose, as with `paused`, because nobody looks at the load that it puts on the database any more; the log says that its watch has ended.
Repair or restart the program that watches: it moves `watched_until` on, and the fill goes on by itself from its last committed batch when the job next reads the row.

An empty `watched_until`, the default, asks for no watch.
That is for a small installation where no program is meant to watch the fill, which `update key_fill_control set watched_until = null;` says.
Nothing measures the load of the fill there, and apart from the fill's own checks only a person who sets `paused = true` stops it.

`first_started_at` and `size_at_first_start` (bytes) are for the program that watches alone: the server neither reads nor writes them.
So is `graph_tuples_paused_at`, when the fill first stood paused with `graph_tuples` begun: the program sets it once and never empties or moves it, so that it pauses before that table no second time after somebody let the table go on.
`go_on` records the last resume number consumed by the watcher, so a replacement cannot reuse an earlier request to lift a later pause.
The server neither reads nor changes it.
A full member who sees every project reads and writes a row without keys as before, so a paused fill hides nothing while every project is public.
`store.KeyFillsDone` answers false while `paused` is true, even where every table has its `done_at`; it does not look at `watched_until`, because the watch ends with the fill.
It says that the walks have ended, not that every row has its keys: a row that names a source which nothing knows yet stays without keys, and `key_fills.unsourced` counts it. The checks of the stored keys that a later release adds are the proof, once they are validated.
Where two tables take keys from each other, a row of the one that is filled first can wait for the other, so its number is counted once the other one's step has ended (`countAfterTheLastSource`).
That count is a statement of its own, because the check of a batch lets the batch write one row of `key_fills`.
Each start takes the count again, also where every step has ended, and passes over it where a later release has dropped a table that it reads.
An answer of the command bar about an issue that an agent held waits for good where no source names that agent, and the expected keys of its row do not know that rule.
So the fill, which walks a table until no row differs from its expected keys, gives the row its project, then passes over it and counts it (`unnamedHolderWaits`).
If the row is missing, the job logs an error and stops until the process restarts, and `store.KeyFillsDone` answers false.
The pause, the watch and the pace also hold the worker of the session tuple marks, below, while row security is off and nobody is limited; a direct call of `Store.FillKeys`, which only tests make, reads none of them.
A batch may take half of the server's `deadlock_timeout`, 500 ms by default, and one row of `search_items` that needs longer may take 5 seconds (`FillRowLimit` in `row_security_classes.go`, which says when a table may have one).

Set `fastupdate = off` on each GIN index of a table that the fill writes, itself or by passing keys on (`TestNoGINIndexOfATableThatTheKeyFillWritesQueuesItsEntries`).
With the default, new entries go into a queue, and the write that takes the queue past `gin_pending_list_limit` (4 MB) moves all of it into the index before it returns.
On a copy of production that took from half a second to several seconds, which no transaction of the fill has, and a save that meets the full queue waits as long.

The fill changes nothing but keys, and it checks that in each of its transactions before it commits (`key_fill_guard.go`).
It locks its table and the tables that take keys from it in `ROW EXCLUSIVE`, so no trigger can be added to them until the transaction ends.
A save takes the same mode, so it never waits for this lock; a migration that changes one of these tables waits until the batch ends.
It then reads the triggers that run before an update of the keys, since only those can change another column of the same row, and takes only its own and the ones with a reason in the class list (`JudgedTriggers`).
Where a table has such a judged trigger, it compares each written row with the row before, without the key columns.
After its writes it runs every deferred trigger and compares PostgreSQL's counts of written rows with its own: its table has as many as the batch gave keys, each table that takes keys has as many as the propagations report (`dispatch.keys_passed_<table>`), and every other table has none.
PostgreSQL keeps what a session's earlier transactions wrote in these counts until the session reports it, so the check compares two readings of one transaction.
PostgreSQL counts only with `track_counts` on, so the fill refuses to run without it.
A step that can write `embeddings`, itself or by passing keys on, may add rows to `embeddings_write_counts`: a running server installs triggers on `embeddings` that count each write there.
No migration makes those triggers, so the guard names them (`serverTriggers`).
A `NOTIFY` and a step of a sequence are not counted.
A trigger that logs each changed column of its table therefore has to leave the keys out before the table gets them, as those of `delivery_runs` and `delivery_run_jobs` do not do yet.

A batch gives way to the migrations.
It takes the key of the migration runner first, shared and without waiting (`key_fill_turn.go`); while a migration runs, the fill waits, says `a migration` in `key_fill_control.waits_for`, and tries again each second.
The runner itself never queues for its key: it tries, and sleeps up to a second between two tries.
So the fill and the workers of the session tuple marks share one turn in the whole cluster, and nobody begins a batch until the rest has passed that the pace asks for after the last one (`rest_until`, `rest_by`).
Whoever wrote the batch pauses at least as long too, so a `duty` above 0.5 has no further effect.
During the fill the runner's log can therefore say that another runner holds the migration lock, and its migration begins a few seconds later.
Once row security is on or a person is limited, a session tuple worker takes neither turn nor key, because a mark that waits for a migration would show or hide its rows wrongly for that long.
A private project alone changes nothing here, because the server's own checks hide it and no answer reads these keys while row security is off.

`waits_for` has one line for each thing that the fill waits for.
A program that watches the fill takes the column for a wait that ends by itself only while it is exactly `a migration`, so keep that text.
Where the fill passes over a row that it cannot finish, a line names the row's table, its place, its primary key, the reason and the table that the fill leaves out.
`dispatch_reader` reads the column, so the line leaves out each column of the key that this role may not read.
The line stays there through batches of other tables, migrations and restarts, and goes once the fill has got through the row's whole block.
A table that the fill leaves out for another reason, such as a deadlock, has no line there: the job's log names it.

A transaction that fails the check of its rows is rolled back, and the whole fill stops: the server sets `paused` and writes the reason, with the table, into `stopped_because` and the log, and `store.KeyFillsDone` answers false.
A step whose statement fails at three tries stops the fill in the same way, with the step and its SQLSTATE as the reason, unless the error can pass: a lock, a deadlock, a limit of time, memory or disk, a server that stops, or a broken connection.
The reason has the server's message only for an error about names in the schema (class 42), because another message can quote the words of a row; the log has the whole error.
Such an error leaves the step for the next round, five minutes later.

Before each batch the fill asks whether every row of `server_processes` has its row in `server_process_session_recording`, and stops in the same way where one has not.
The reason has that server's `instance`, `commit` and start (`ErrKeyFillOlderServer`).
A row counts also after its server went away without a goodbye, because that server can come back.
A step that has ended asks nothing, so an older server that comes after the whole fill stops nothing.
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
The step `agent_sessions_projects` of the fill places such sessions, and so does `Store.FillSources`, which fills the sources that its caller names even while the fill is paused.
No production code calls `Store.FillSources` yet: it is for a run of the command bar, before the run copies those sources.
Both place a session before they fill a row that takes its project from it, because the fill passes by a row that has its keys.
A request waits for `Store.FillSources`, so that one stops after 5 seconds and says which sources still have no keys: one slow row alone can take three and a half, and the placing of a session that another transaction holds a minute.
It makes no row for an address that no session has written from, because such a row would say that Dispatch knows a session of that name.

The error text of a delivery belongs to whoever wrote it, and `error_author` says who that is.
A text from before that column gets its author from the newest receipt in `events` (`comment.delivery`, `message.delivery`) of the same attempt that has the same text.
An attempt of a comment that was made from a message finds its receipts under `message.delivery`, because the message wrote them.
A receipt keeps a text that a later state of the attempt cleared or replaced, and takes its projects from the delivery, so the delivery gets the project of everybody who wrote an error of that attempt.
The steps `comment_deliveries_error_author` and `message_deliveries_error_author` do that just before the step of their table, and so before `events`, which takes projects from the deliveries.
An agent's answer to a definition gets the project of the definition's `writer` in the same way, from the step `definitions_answer_author`.
A server from before `error_author` wrote such a receipt with its keys, but without the project of the text's author, and the step of `events` passes over it.
The steps `comment_deliveries_error_receipts` and `message_deliveries_error_receipts`, just after the step of their table, give it the projects of its delivery.
They write `events`, so `key_fills` has that table as started before its own step begins.
Nobody knows who wrote a text without such a receipt, so its delivery gets the project `*`, which only a reader who sees every project passes. The fill counts and logs those rows.
Where Dispatch wrote the text itself, the receipt names whoever asked for the delivery.
No comment list shows the author, so this leaves a list's mark and its ETag as they were (`comment_side_table_watermark`).

A direct post is a comment with a `direct_session_id`: it belongs to a conversation with an agent and has no issue and no document.
Its writer, the agent and the post that it answers say who reads it, as they do for a message (`placeDirectPosts` in [`row_security_direct_posts.go`](row_security_direct_posts.go)).
`comments` therefore has two stamps, and the condition of its triggers says which one a row takes.
PostgreSQL loads a trigger's function only when the trigger runs, so a comment of an issue or a document never pays for the long one. Keep the two apart when you change either.
The key columns that such a comment does not need have a constant default, which is what its row holds, so no stored one is filled again.
The tables that hold rows of one comment and name nothing else copy its keys (`KeysOfParent`).

A comment that Dispatch makes from a message says neither who wrote it nor with which credential.
Its stamp takes both from the message of the same id, in the statement that stores the comment.
The stamp of an attempt takes from the message's attempt who wrote the error, with the projects of everybody who wrote one and the mark (`*`) of an error whose author nobody knows.
It leaves that mark with the message where the comment's attempt names the author of the same error (`errorProjectsOf`). Dispatch writes its own errors to the comment, and their events carry the comment's name, so the key fill finds no author for the message's attempt.
A message that the key fill has yet to reach leaves its comment without keys, and the walk over `comments`, which follows the one over `messages`, gives them. So Dispatch can make comments from messages beside a running key fill and after a finished one (`TestTheCopyOfMessagesLeavesNoPostWithoutItsKeys`).
Such a comment still keeps what its message knows about its writer and its recipient. That shows it to nobody: until it has its keys, it is for every full member, as each row without keys is.
The release pass `moved-post-writers-copy` does the same for the comments and attempts that were stored before those stamps. It does not wait for the key fill, and its receipt comes only when nothing is left.
A batch that meets the time limit of its statement is tried again at half its size. Where one post alone meets it, the pass stops: `migrate` goes on and its log names the post (`stopped_at`), the next release runs the pass again, and until then there is no receipt.
A post meets the limit at each release only where it passes its keys on to more rows than fit into the limit. Write that one by hand, while its message stands and with `statement_timeout` off: `update comments set writer_recorded = case when writer_recorded is null then false end where id = '<id>'`.
 `/readyz` does not wait for what is left, because nothing that the server does needs it.
It writes the row `moved_post_writers` in `key_fills`. Its `done_at` says that each comment and each attempt said what its message, or the message's attempt, did when the pass ran. An empty column counts as well: the agent had no project.
What the key fill teaches a message after that comes to its comment in the step `comments`.
Where the message tables are gone, the pass ends at once. It runs at each start of a release, so a server could not go back to this build if it failed there.

Before you drop the message tables, ask whether every message has its comment, and whether `moved_post_writers` has its `done_at`.
Drop them before the key fill begins the step `messages`, or after the steps `comments` and `comment_deliveries` have ended. In between a message can know more than its comment.
A comment that has no keys by then works them out from its own row (`TestAPostThatWaitsForItsKeysKeepsWhatItsMessageKnows`). Without the facts it would take them from today's sessions, and an agent that had another project then, or did not exist yet, gives it another project than the message has.
Set `done_at` of each row of `key_fills` whose step walks a dropped table or a row below one, or the key fill of a server that goes back to this build stops there.
Replace every function that reads the two tables first. `comments_direct_row_security_stamp` and `comment_deliveries_row_security_stamp` are two of them.
The stamps of `broadcasts` and `events` read them too: without that, a new broadcast fails, and so does the key fill of an event of a message.

A broadcast is stored before its copies and takes the projects of its agents from them, so each copy passes its projects on when it is stored.
No foreign key makes a comment wait for its broadcast yet: `TestABroadcastIsStoredBeforeItsCopies` holds that order for the server.

Three steps of the key fill follow the walks over the tables: `direct_posts_broadcasts`, `direct_posts_request_keys` and `direct_posts`.
Each goes through the direct posts and stamps a row again that took its keys while the post had none, because a walk passes by a row that looks whole.
`direct_posts` ends last. Its row in `key_fills` says that every direct post, and every row that takes keys from one, has them.
It waits for the steps of all tables that take keys from a comment, and for the end of `moved_post_writers` while the database holds a direct post. The log says what it waits for.
On a database without a direct post it waits for no pass, and ends after the other steps and one walk over `comments`.
A fill that had ended before the direct posts got their keys walks five tables again: `comments` and the tables that copy keys from a comment (`stepsThatBeginAgain`). It walks `comment_deliveries` three times, since the two steps for the errors of attempts go through it as well.
The first keys of a comment pass on to every other row below it, and `direct_posts` finds the events by their comment, so no walk reads all events again.

Session tuple marks have a worker of their own (`usecases.RunSessionTuples`), which checks `session_tuple_marks` every second for the process's lifetime, also after all fills end.
A mark keeps `made_at`, the start of the transaction that first made it, across a repeated session change and every committed step.
While row security is off and nobody is limited, the worker takes turns with the key fill.
It begins once the fill has reached `graph_tuples`, its last table, and goes on after the fill has ended.
It reads `key_fill_control` before each step, so a pause stops it after the step that runs, and it keeps to the `duty` and the `wal_bytes_per_second` there.
A `watched_until` that has passed stops it too while a fill is left to do; once every fill is done, it works off marks whatever `watched_until` says.
The fill writes no batch of `graph_tuples` while a mark is left, also one that is made in the middle of the table, so one pace holds both.
A step writes every tuple of its session again, and the fill then passes over a tuple that has its key, so together they write each tuple once.
While it waits, the fill logs `dispatch: the key fill waits until no session tuple mark is left` each minute, with the number of marks and the session of the oldest.
A mark whose step fails each time holds the fill there; the worker logs `dispatch: session tuple step failed` with the session and the error.
Once row security is on or a person is limited, the worker goes at once and without the pace, also while the key fill is paused.
`KeyFillsDone` also answers false while any mark exists, so its answer can go from true back to false: a session that names more than 200 tuples gets a mark each time its keys change, also long after the fill.

A session change counts up to 201 naming tuples under its row lock, then makes or resets its mark before it touches other tables, including its node.
Up to 200 tuples are stamped in that commit when no mark exists; a session's node leaves those tuples to the session once the session has a row.
Before the tuple fill starts, an existing unfilled session's first keys may pass over tuples, but a session-row insert never does.
`StepSessionTuples` locks the mark and advances a committed cursor over `graph_tuples_as_of_in`, then `graph_tuples_as_of_out` excluding values.
Both lists order by `kind, at desc, seq desc` after their fixed session address.
The step updates by `seq`, waits for concurrent tuple versions, and sets the fill's lock and transaction timeouts so it gives way before a deadlock check.
A step whose tuples take longer than that tries half as many on the same connection after one second, down to one tuple, which it tries eight times.

After each batch, one that failed included, the job sleeps as long as the `duty` and the `wal_bytes_per_second` that it read before the batch ask for.
It stores the end of that rest in `key_fill_control.rest_until`, with the worker and its process in `rest_by`, and until then no other worker begins a batch or a step of the session tuples, in the same process neither, so all servers together keep to one pace.
`duty` is the share of its own time that the job spends in batches, from 0.001 to 1 (default `0.25`): the job sleeps at least the batch's duration times (1/duty − 1), and never less than the batch's duration, so a `duty` above 0.5 has no further effect.
`wal_bytes_per_second` is the write-ahead log (WAL) rate that the job paces to, above 0 (default `2097152`, 2 MiB).
WAL is measured for the whole cluster, including other writers.
The [meaning vector fill](#meaning-vectors) has a duty and a rate of its own, and neither fill knows of the other.
So with both running at their defaults, they can spend up to half of the time in batches and average up to 4 MiB of WAL a second between them.
Where their batches overlap, each also counts the other's WAL and sleeps longer, so both take longer to finish.
Run one at a time where the database has little room.

Start the fill on an existing database only once every server that runs records each session's use, with no older server left, and the triggers of the graph's tables are installed.
A server that records each use registers that in `server_process_session_recording`, so all of them do once this finds no row: `select instance, commit from server_processes p where not exists (select from server_process_session_recording r where r.instance = p.instance and r.session_recording = 1);`.
The record of a session's use comes with the release that brings the fill, and the graph's triggers in a later one.
The fill and the triggers also need the indexes `events_act_session`, `events_user_agent_session` and `check_states_artifact`: `select indexrelid::regclass, indisvalid from pg_index where indexrelid in ('public.events_act_session'::regclass, 'public.events_user_agent_session'::regclass, 'public.check_states_artifact'::regclass);` has to show all three as valid.
A release leaves an index on a large table to a background job.
Until that job has built `events_act_session`, each request of a session that has no row yet can take up to a second longer, whether or not the fill is paused.
A session that writes after the fill has read its entries, and before its use is recorded, would stay without a row, and `graph_tuples`, the last table, would stay without its keys.
Begin a rollback with pausing the fill (`update key_fill_control set paused = true;`), before any older server starts.
A server of the release before this one records no session's use, and one of a later release that has the fill too would go on with it by its own rules.

Once a server has run that records no session's use, begin the steps below again, also where the fill was paused at that time or had ended:

```sql
update key_fills set next_block = 0, stale = 0, done_at = null where table_name in (
    'agent_sessions', 'agent_sessions_projects', 'agent_sessions_keys', 'session_titles_writer',
    'comment_deliveries_error_author', 'comment_deliveries_error_receipts',
    'message_deliveries_error_author', 'message_deliveries_error_receipts',
    'definitions_answer_author');
```

Run it after the last such server has ended, with the fill paused and no batch running, and before `clear-stop` and `paused = false`.
A worker that has just read `paused` still finishes its batch, and that could end a later step before the steps that it reads from, so a `rest_until` in the past does not show that it has stopped.
No batch runs once the server that holds the lease `key-fill` has logged `dispatch: the key fill is paused`, or once nobody holds that lease.
The job looks for such steps every five minutes and sets `done_at` again as each one ends.
The statement leaves `started_at`, because the triggers read from it that a table's fill has begun.
A row that such a server wrote behind the fill has whole keys, and every other step passes over it:

- An entry of an agent whose session had no project belongs to that agent alone, and stays so.

- The text of a delivery's error and an agent's answer to a definition stand in the row of somebody else's item. Without the agent's project, whoever sees the item reads them. The steps above add that project.

- A row that only names a session gets its project from the session's own row, by trigger.

A server that writes in a request's name needs no second run, also where it could not record the agent's session in time: the trigger takes the project from the request's own credential (`dispatch_viewer_project`), and a credential that is held to no single project gives the session none either.

A server that records each use and writes without a viewer, as the owner of the tables, needs one more run.
There `dispatch_viewer_project` gives nothing, so where the session's use could not be recorded in time, an agent's answer to a definition stays without its project, and no step looks at it again.
Run the same statement after the last such server has ended, and before `envoy-dispatch row-security on`.
That run finds the project only where something else names it: such an answer stores no event, so if the session never uses that credential again, its answer stays without the project.

A request records its session's use before it writes anything, because a row that names the session takes its project from that record.
A session that the caller's token proves is recorded before the route's own checks.
A session that the body names is recorded only where the request goes on as that session, so a check that still refuses it records none.
A name longer than 1,024 bytes is no session that Dispatch records.
While row security is off and nobody is limited, a request whose session's use is not recorded within 200 ms of waiting for a lock, or within a second in all, goes on without the record, and the session's next use makes it.
What that request writes can keep the session alone as its owner, so each case is a warning, `dispatch: a session's use was not recorded, so the request goes on without the record`, with its `reason` (`lock`, `time` or `error`) and the `count` of such cases with that reason since the server started.
Once row security is on or a person is limited, such a request is refused instead.
It is refused too while the token lists a project that is not public and the session's record lacks that project, because the record alone places an agent in a project, and without it the agent shows to a reader who may not see that project.
Where the token is held to that one project, the record also has to place the session in a project (`agent_sessions.project_key`), because a list of projects alone hides no agent in `envoy-dispatch issue-records`.
It is refused too where an agent of which Dispatch has no record reads its own answers with a personal token while a project is private: the record decides whether the agent finds its direct messages, and the cursor of a list that left one out would pass over it.
The error says that a retry helps, and a later read with the same cursor gives the messages.
Every other request goes on beside a private project, so a record that cannot be written holds up no agent of another project.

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
   If the log says that the watch has ended, repair or restart the program that watches the fill, as above: the fill then goes on by itself.
   If `select stopped_because from key_fill_control;` gives a text, the fill has stopped itself: repair the cause and clear the stop, as above.

5. Once every table has its `done_at`, set `paused = false` on `meaning_vectors_fill` if step 2 paused it.

## Meaning vectors

Deleting, moving or re-embedding a vector can leave dead HNSW entries until vacuum index cleanup; PostgreSQL filters dead rows, but stale candidates can still reduce recall.
In one measurement with `hnsw.ef_search = 10` and no iterative scan, a walk gave no row at all once the 10 nearest rows were deleted, until a vacuum.
A dense group of dead entries with no live one among them traps the walk, because their neighbour lists point at each other.
On a seeded partition of 149,457 windows, whose graph was built at `m = 48`, 110 deleted copies near the queries left the top-100 recall at 0.99 or more, 150 left it at 0.01 or less, and four deletes of 50 near one topic did the same.
Raising `hnsw.max_scan_tuples` to 200,000 and `hnsw.scan_mem_multiplier` to 20 did not help; re-embeds that left each dead entry beside its live successor cost no recall.
So each partition sets `vacuum_index_cleanup = on`, because by default a vacuum skips a table's indexes where dead rows stand on fewer than 2% of its pages.
The partition pass sets it on each partition that lacks it, so a value that someone else sets does not last.
Until a vacuum's index pass, such a group of deletes costs every reader alike the meaning hits near its topic, because no part of the server rebuilds a valid graph.

A row hidden from a reader must change no count and no rank that reader sees.
So a write that hides an owner from the readers of its project deletes the owner's copies in its own transaction (`meaning_vectors_owner_hidden`), not by a later repair, and a partition holds only copies that every reader of its project may read.
Give a new way to hide an owner such a trigger too.
`TestAHiddenRowChangesNoReadersMeaningResults` in `api/tests/search` compares a reader's results with those of a file copy of the database (`storetest.Twin`), because pgvector draws each element's level at random, so that only a copy of the graph's files holds the same graph.
Keep these triggers deferred to the commit: inside a post's soft delete, the delete took a copy's lock before its windows' rows, and deadlocked with a worker that was writing one of the post's vectors.
Put the triggers of each owner table in a migration of its own, so that no migration holds one owner table's lock while it waits for another's.
Keep `meaning_vectors_owner_idx`, without which each hide reads the whole partition: 40 to 95 ms on 271,000 rows, even for one copy.
With it, a hide of 1,000 copies took 33.8 ms to commit and one of 10,000 took 209 ms; production's largest owner held 1,834 windows.
No route writes a document's deleted mark (`artifact_deletions`); the triggers and the tests of that mark are for one that an earlier build wrote.
A comment that Dispatch's status rule wrote gets no copy, because its vector is made from its whole text, which can name issues that a reader may not see; a search finds it by its words.
A background sweep deletes the copies that an earlier release left unreadable (`store.SweepStaleMeaningVectorCopies`).

Each meaning arm tests a graph hit against its live rows inside the walk, before the walk's limit counts it: the row's owner's current `project_key` must be the walked partition's key, its source `embeddings` row must have `embedded_hash = content_hash`, and the arm's access and delete rules must admit it.
Keep these tests beside the hiding triggers, because a changed text keeps its old copy until its new vector replaces it, and a write can run with the triggers disabled.
Keep `meaningVectorTestNeutral` around a test that compares two columns and around the test of a document's deleted mark: the planner takes the bare test to pass few rows, and then reads and sorts every window in place of the walk, which took 798 ms of a document arm's 1,328 ms.

The default partition can hold multiple projects, a private project's vectors among them, and has no HNSW graph, so no arm walks it: a project's issue and ask copies there are read exactly at any number (in a filtered search, after a list of the filter's items that passed its bound; within the bound the list replaces that read), and its comment or document copies up to their kind's exact bound (`MeaningGraphKind.ExactBound`).
Above that bound a search leaves the project's copies of the kind out and is marked `meaning_partial`, except a filtered search whose complete count is small enough to read the passing windows by their ids.
After a move to another project an owner's vectors stay in the old partition at least until the owner repair, or until a write of their source copies them, so until then an indexed search of the new project does not find them.

Every database login can read the names, bounds and constraints of all tables, and those of a partition hold its project's key.
So a project that is private, or whose latest privacy preparation is not cancelled, has no partition, and its vectors stand in the default partition.
The pass that makes the partitions moves such a project's vectors out to the default partition, and back into a partition once the project may have one.
Both ways go in steps that commit on their own, and a later pass goes on from the step where one stopped, also after a switch halfway.
After 5 s on one project a pass looks after the others, in both directions.
Do not let it stop for the build of a graph: until that build ended, a half-moved private project would keep its key in names, and the moved vectors of a half-moved public one would stay out of reach.
A walk through a project's vectors passes over those that a writer holds, and the next walk takes them.
A walk that moved nothing ends the project's turn if more vectors are left than the last step may take: any at all on the way out, and more than a batch on the way back, where the attach takes the rest.
A later pass goes on. Without that rule the walks would follow each other for as long as the writer holds the vectors, and the pass would not end.
During a move out, a read of `meaning_vectors` finds only the vectors that have moved; during a move back, it finds only those that have not, until the partition is attached with all of them.
`ReadMeaningReach` answers `MeaningReachMoving` for such a project, and each search that reads it in `meaning_vectors` is marked `meaning_partial` with the cause `graph_missing`.
The search reads the reach of its reader's projects alone, so the mark tells a reader without access nothing of the move.
Each step that makes a name with the project's key holds the project's owner lock (`LockOwner`) from its question whether the project is hidden to its commit, because a switch takes that lock too: once no name holds the key of a private project, no later step may make one.
A move back takes the lock on the default partition only for its last few vectors and the attach, which reads the default partition once.
A step that needs an exclusive lock on the partition or the default partition first locks both `in share update exclusive mode`, before any advisory lock and with a `lock_timeout` above `deadlock_timeout`, so that PostgreSQL cancels a routine autovacuum there.
Only then does it take its advisory locks and ask for the exclusive lock within 500 ms.
Keep that order, although advisory locks come first elsewhere: every write of the project waits for its owner lock, and none waits for a lock in that mode, which conflicts with a vacuum and with no write.
The three steps that make a name, the one that makes the table, the attach and the one that records a graph's first try (`recordMeaningGraphFirstTry`), take the project's owner lock among them; the detach and the drop of the graphs take none.
The step that records the first try takes no other advisory lock: the key of the attach is one for all projects, so a step on another project's partition would keep the row from being written.
The first try is a row of `index_build_declarations`, which the read login can read, so the transaction that drops the partition deletes the rows of its graphs too.
A process of a release that records no first try drops the partition and leaves its rows: `MeaningVectorNamesHoldKey` answers yes until the next build pass deletes them.
Under that lock the attach moves at most one batch, and with more left it goes back to the batches.
It counts what is left between that first lock and the owner lock, so that a large project gets its table without waiting and no writer waits for the count.
Do not count earlier: the count's own lock on the default partition stays until the step commits, and the step would then wait for another server's attach while that one waits for it.
The statement that moves them counts again under the lock, and moves none if more than a batch is left, because a writer can have committed vectors during the wait.
On the way back look for the project's vectors in the default partition with a range of `project_key`, not with `project_key = $1`, and `order by project_key, kind, id`, which only the primary key can answer in order.
The table's statistics are from before the batches and promise many vectors, so with `=` the planner can take the index on `(kind, id)`, or no index, and read the vectors of every other project before it finds the few that are left, while writers wait for the step's locks.
A batch starts behind the last vector of the batch before, by a row comparison that begins with `project_key`.
The planner estimates that comparison by `project_key` alone, so its choice hangs on the sizes of the other projects: in a small partition it collected and sorted all vectors of the project for each batch.
So a batch runs with `enable_seqscan` and `enable_bitmapscan` off.
The drop of an emptied partition does not lock the table first and asks for its exclusive lock with the longer limit, because autovacuum cleans the partition's TOAST table on its own, `lock table` cannot reach that table, and nobody else waits for a detached one.
An autovacuum against wraparound is not cancelled, nor is the build of a graph: the step gives up, and a later pass goes on from there.
So the key of a project made private while its graph is built stands in names until that build ends.
While a release rolls out, a server of a release without this rule can make the partition again; the next pass of a newer server takes it away.

`select progress_at from meaning_vectors_fill;` answers when the fill's row last changed, by a batch, a pause or a resume: a resume that measures the database's load over a past hour reads it first, to tell whether that hour can hold the fill's own batches.
`progress_at` records changes of the row alone, not the graph builds that run once the fill is done, or that a pause lets finish.
Until the fill first changes after migration `20261221001222`, it holds the time of that migration, which can be later than the last batch.

A fill batch planned against the old partition map can meet an attach of its destination partition and fail with SQLSTATE `23514`, naming the default partition's constraint.
Such a batch rolls back without advancing its cursor and is retried; investigate a recurring `23514` rather than assuming every instance is an attach race.

The fill takes each source owner's advisory key exclusively and locks no row of `embeddings`, because a row lock clears the page's all-frozen mark, and the next aggressive vacuum would have to read the page again.
The triggers that copy a change of `embeddings` take that key in shared mode before they read, so they wait for an uncommitted copy and then remove or replace it; an exclusive key could deadlock a document rewrite with an embedding commit that holds a window's row.
The key is one for each owner and not for each window, because each key takes a place in PostgreSQL's shared lock table.
Write vectors at READ COMMITTED, because a fixed snapshot can miss a copy that the fill committed while the writer waited for the key.
The key of a comment's window is made from `comment/` and the comment's id, while `owner_id` holds the id alone, so a key made from `owner_id` locks nothing that a writer holds.
Migration `20261223070000` rewrites the table under ACCESS EXCLUSIVE, which every vector write waits for.
So where the fill has never run it empties the table first, and the fill then writes every vector; where the fill has begun, it keeps every row and rewrites it.

Lock the rows of `embeddings` in the order of `kind` and `id` before a statement writes several of them, as `lockVectors` in [`embedqueue/store.go`](../embedqueue/store.go) does.
A writer of windows takes the owner's search upkeep slot before these rows, because the embedder does.
The embedder and search upkeep wait for no slot: they leave the items of a held one to a later pass, because a transaction that writes for two owners takes their slots in the order of its statements.
Two transactions that lock the same rows in different orders can each hold a row that the other waits for, and PostgreSQL ends one of them.
An insert of several rows takes their keys in the same order, because another insert of the same key waits for it.
A statement that locks with `skip locked` waits for no row and needs no order.

While a vector stands in a detached partition, the triggers that delete or clear its copy, and the repair of its owner, do not reach it.
So each move compares the vectors with their sources and queues an owner repair where the source or the owner's place in the project is gone.
On the way out a batch does so for the vectors that it moves, and on the way back the comparison follows the attach.
The comparison asks for the owner and its kind of author too: an owner can go while its vector is detached and be made again after the attach, and a writer that brings its old vector back leaves the copy as it stands.
A batch out also leaves out a vector whose source is gone or has no vector, because no writer can change that while the batch holds the owner's key.
Let it leave out a vector for no other reason: a move of an issue to another project and the deletion of a comment take no owner key, so the batch moves those vectors and queues the repair of their owner.
It first tries the owners' keys, exclusively, and compares in a later statement, because a statement that did both would compare with a snapshot from before the keys.
On the way out the vectors of an owner whose key a writer holds stay for the next walk: the batch would wait for the copy that the writer has written, while the writer can wait for the key of another owner that the batch holds.
Every writer of a source takes the owner's key first, and a batch of the owner repair tries it too, so a batch out and a repair leave each other's owner for a later turn.
On the way back the batches take no owner key and pass over only the rows that another transaction has locked; a repair that waits for such a batch gives way after 100 ms and tries again.
After the attach nothing moves any more, so the comparison queues each owner whose key it does not get.
Do not queue every owner that moves: the repair job takes `MeaningVectorOwnerRepairBatch` owners a minute, oldest first, so a large project would hold up the repairs of all others.
The table `<partition>_unchecked` keeps the place of the comparison on the way back, from the attach to its end, so a stop does not lose it.
Requests get every right on a new table by default, so the step that makes one closes it: the partition gets the policies of its table before it holds a vector (`protectPartition`), as soon as that table has some, and `<partition>_unchecked` shows its row to every login but the two roles of a request, so that a dump keeps it.
The last step of an attach queues each owner that it moves under its lock, because a delete planned before the attach can miss the moved copy; those are at most the few vectors that were left.
Queue one for every owner that changes project too, because the delete and clear triggers read only the owner's project and the project that the row names.
Keep `force_custom_plan` on the sync and the delete and clear triggers of `embeddings`, because a generic plan locks every partition before it prunes them.
PostgreSQL allows no column list on a trigger with transition tables, so the clear trigger runs after every update of `embeddings` and must return at once when no vector was cleared.

The owner repair first reads, without the owner's key, which copies of the owner are stale and which are missing or differ from their source, and then repairs those in batches of one transaction each.
A batch holds the owner's key for about 150 ms and one step more, which is a page of deletes with the question after it or one write, so a write of a vector waits for one batch and not for the whole owner.
So a read can meet an owner whose vectors are repaired in part: a search that reads this table has to expect that.
The claim takes only entries that were seen before its bound: the start of the oldest open transaction that can write vectors, of a login that works as the tables' owner, and never later than the claim's own look at those transactions.
Without the second half a claim that sees no open transaction would also take an entry that another server saw a moment later, while a transaction that this entry has to wait for is still open.
So by the read every such transaction that was open when the entry was seen has ended, and none of them still brings a copy of an older project.
Servers of two releases can write under two logins side by side, so these are the claim's own login and each one that has the rights of the tables' owner or may take its role.
Ask for `USAGE, SET` and not for `MEMBER`, which also counts a login that may only grant the role, and leave out a superuser of another name: PostgreSQL counts it as a member of every role, and the claim would wait for the sessions of the database's host.
While a prepared transaction stands in the database, of any login, no claim takes an entry.
A session in the state `idle` does not count, although `pg_stat_activity` can show an `xact_start` for it: PostgreSQL then takes in a `NOTIFY` or changes of the catalog in a short transaction of its own, and gives it the start of the session's last statement, which can be hours old.
A client's write is never open in that state; between the statements of a transaction the session is `idle in transaction`.
Ask with `is distinct from`, because the state is null where the reader may not see it, and such a session has to count.
A copy that is right at the read needs no second look: a move of the owner queues an entry, and so does a new owner that has a source, a deletion of the owner removes the copies at its own commit, and a writer of a source repairs its copy.
A copy that is wrong at the read is decided again under the key: a writer compares the model and the vector alone, so a source that comes back with the same vector leaves the copy as an earlier owner had it.
So after each page of deletes the batch asks which of the page's ids have a source now, whatever the read found, and writes those too, each id once.
It asks for the owner in the same statement, because the sources of a deleted document can outlive it, and each of its windows would otherwise cost a write that does nothing.
The claim takes the owner's other entries before the bound along, and the end of the repair deletes those by their ids and leaves every other one.
The claim looks for them among the 1,000 entries from the owner's oldest one on, because the queue can hold hundreds of thousands; one further back waits for a later claim.
Do not ask for all stale copies of the owner in each batch: without statistics, and beside many other documents also with them, PostgreSQL answers whether each copy has a source by one lookup for each copy, and for an owner of many thousand windows that takes longer than the batch, so it would never end.
The read goes by the owner's indexes, and its comparison looks up the 100 ids of a page one by one (`lateral … limit 1`), because a join on them can read the whole table for each page, with statistics and without.
The comparison takes pages into one transaction only until 150 ms have passed, because one transaction for the whole read would be the oldest open one for every other server, and their claims would wait for it.
A batch looks up the source of each id too, but of at most 500 ids at a time, and the delete asks for it in a subquery that PostgreSQL cannot turn into a hash of all sources.
Between the read and a batch other transactions change the owner, so each delete asks its whole condition again, and each write reads the source and the owner again and leaves a copy alone that is right by then.
Do not let a batch work without the key, or try the key in the statement that deletes: it could read that a source is gone, wait for a writer that restores the source with the same vector, and then delete that vector and its own queue entry.
A write needs the key as well: a removal of an owner that leaves its sources meets no row lock of the batch, so without the key it could commit beside the write, and the copy would come back.
The claim tries the key too, because a pass would otherwise read a long owner and then find a writer on it.
It passes over a busy owner in the same transaction, for one round trip to the database: with a claim for each of them, dozens of busy owners take the pass's time where the database answers slowly, and a long owner behind them never gets through its read.
An owner with nothing to repair needs no key to end: a writer that comes after the read repairs its own copy.
An owner gets one turn in a pass, which is its read and then about a second of batches, and further turns only once no other owner waits or the pass has taken its limit of owners.
An owner that a writer keeps out of its turn does not count towards the limit, and its entries keep their place and their times.
After the read a batch that finds a writer on the key is tried again after 20 ms, until the turn ends.
So is a batch that PostgreSQL refuses with SQLSTATE `23514` and no constraint's name: a partition was attached after the write had chosen the default partition, and the next try finds the new one.
Entries that are gone mean that another server has finished the owner, and it counts as done.
An error from PostgreSQL in one owner does not end the pass: the pass goes on with the next owner and returns the errors at its end.
A lost connection ends it.
When the turn of an unfinished or a failed owner ends, its entries go to the end of the queue at once, also when the pass is cancelled during that turn.
That write has 2 s of its own, also after the end of the repair's own pass, and waits up to a second for the entries' rows, because a cancelled batch lets go of them a moment after the cancel, and `skip locked` would leave the owner first.
They get a new `queued_at` too, because the warning about a stalled repair takes an old one as a sign that an open transaction holds it up.
No statement of the repair starts after its caller's deadline, which is one interval of the maintenance sweep after the pass began.
So the turns end at least 4.5 s before that deadline: the last batch can take 2 s, and the write that puts its owner last 2 s more.
A repair that begins with less time than that starts nothing and leaves the queue to the next pass.
An owner whose read the end of the pass cuts off keeps its place, so that a later pass has more time for it.
If the read had half of the pass already, the owner goes last and the pass ends with an error, because an owner whose read never fits into a pass would keep all others out.
How far a pass reads a long owner depends on what the database has in its cache.
The repair deletes only copies whose own id belongs to the owner that is queued, because `owner_id` alone does not tell: a source with a mistake in its id, such as `comment/<id>/x#1`, queues an owner that names no comment, and the part behind the slash is still the id of one.
Every writer of `meaning_vectors` gives a copy the id of its source, so an entry still reaches all copies of its owner.
The function `meaning_vectors_repair_owner` stays for the servers of each release that still calls it.
It tries no key: its locks on the source rows hold it apart from the product's deletes of posts and removal of documents, which delete those rows, but not from a manual SQL statement that hides an owner.
So during a rolling release an older server can leave a copy of an owner that such a statement hides at that moment.
The background sweep passes each owner once and is then done, so it does not delete a copy that an older server leaves behind its cursor.
No search finds or counts such a copy, because each meaning arm tests the copy's owner and its source row.
The owner repair relies on the convention that only these logins write owners and vectors, so an operator's manual write of an owner or a vector under another login is not waited for.
With a second such login the tables' owner needs `pg_read_all_stats`: without it PostgreSQL hides the start of the other login's transaction, and a claim that finds the start of the same transaction hidden twice takes nothing and ends the pass with an error.
A transaction that is just beginning shows its lock before its start, so a claim that meets a hidden start looks again after 20 ms.
It compares the transactions (`virtualxid`) and not the sessions, because one session can begin several short transactions in that time.
It keeps the bound of the first look, because a transaction that only the second look finds hidden took its snapshot after the first.
The claim leaves out of its wait for older transactions a `VACUUM`, a concurrent index build and its parallel workers, and each session of the claim's own login with no assigned transaction id whose application name begins with `store.MaintenanceApplicationPrefix` or is `store.IndexBuildApplication`, because these maintenance operations write no vectors and can run for hours.
A claim waits for a session of the other login under such a name as for any other session of that login.
Give such a name to no session that writes vectors.

To run the first fill:

1. Read `select done, paused, requires_backup, backup_ref, kind, id from meaning_vectors_fill;`.

2. Take a backup after the deployment, and note its identifier and time.

3. Record the backup and start the fill in one statement: `update meaning_vectors_fill set backup_ref = '<backup identifier and time>', paused = false;`.
   The table refuses an unpause when it requires a backup and no backup is recorded.

4. Watch the `worker` processes' log lines that hold `meaning vector fill`, replication lag and free storage.
   To pause the paced fill and the graph builds, run `update meaning_vectors_fill set paused = true;`.
   A sent concurrent index build runs on, and can still fail.
   Set `paused = false` to resume.
   A pause does not stop the partition and owner-repair passes.

Once a partition's graphs exist, a vector copied by a write of its source also inserts into its kind's graph inside that statement, holding the source row's locks until commit.
The queue uses `embedqueue.commitChunkRows` because a 96-row statement took 26.5 s on the loaded random-vector fixture, whose graph was built at `m = 48`, versus 0.85 s for three rows, and without a graph the whole batch in such chunks took only 0.18 s longer than one statement; the production-count prototype measured about 59 ms per vector.

### The graphs

Each project's partition holds one graph for each kind of `store.MeaningGraphKinds`.
The issue and ask graphs are partial on their kind, so a concurrent build of another index would wait for theirs before it turns valid, and they take minutes.
The document and comment graphs take hours at ten times production's size, so keep them without a predicate, so that no build which runs beside them waits for them: each indexes a bits column that is null on every other row.
Each graph build's session holds `store.MeaningGraphBuildsKey` until its backend ends, also where its process has stopped, and while a session holds it the search index build, the owed index build and the index retirement start nothing ([Background index builds](background-index-builds.md)).
Before each graph build, and again right before its statement, the build's session reads whether a session holds the owed index build's key, the search index build's or the index retirement's, and whether another session of the database builds a partial or expression index, whose table scan its last wait would wait for.
It passes over the sessions that hold `store.MeaningGraphBuildsKey`, so two graphs build at one time.
Where either read finds such a session, the pass starts no more builds and logs `dispatch: the meaning graph pass starts no more builds; it ends once its builds in flight return` with the reason, and once those builds have ended the task (`search.RunMeaningVectorIndexBuild`) logs `dispatch: the meaning vector index build waits; trying again at the next pass` with that reason (`why`), both at INFO.
The pass's own session, which counts, marks and analyzes a partition before its graphs, and each graph build's session carry `dispatch-index-build`, so a migration that needs a partition cancels the work that holds it and no other build of the pass.
The pass then starts no more graphs, as above, not even one whose session it is still setting up, and logs `dispatch: the meaning vector index build gave way to a migration; trying again at the next pass` at INFO.
Where a graph of the pass also failed, the task logs that failure at ERROR in place of the last line.
Each minute's pass takes its own session under the meaning-vector build's key (`MVECIDXB`): a pass that finds that key held, or `store.MeaningGraphBuildsKey`, builds nothing and logs `dispatch: another session holds the meaning vector index build's advisory lock …` at INFO, since another process's pass or a search index build holds the first key, and a graph build whose process has stopped holds the second.
Before it takes `MVECIDXB`, and again before each graph, a pass reads whether the `owed index build` job owes an index and whether an index of `store.SearchIndexes` is missing; one with an older definition is not missing.
It reads this before it takes the key because the job and the search index build wait for their next round, a minute later, where they find that key held.
A graph's turn begins with its first-try row, which the pass writes before this read; [Background index builds](background-index-builds.md), "Search and meaning-vector builds record their first try", says what the row is for, and which row stands while no graph has had a turn.
Where one has been so for less than six hours (`platform.IndexBuildOverdueAfter`), the pass starts no more graphs and ends as above, with that index in the reason, because its graphs would hold the index's build back for hours.
Once the pass has built a graph, an index owed or missing at any age ends it in the same way, because the index can have waited longer than those hours behind that graph.
So the index gets its turn after each graph, and one that never builds still lets each pass build a graph.
A graph that failed does not count as built, because a graph that always fails and an index that never builds would otherwise stop all other graphs.
A marked index migration that ships while graphs build is recorded as owed where its table is large, and the job builds it once no session holds the key; on a small table the step's build waits for a running partial graph build within the step's budget and is then recorded as owed too.
A build at `m = 48` and `ef_construction = 400` took about ten times as long as one at 16 and 64, and a walk 1.6 to 2.3 times as long, at the same recall.
The stored prefix adds 2,052 bytes a row to the 3,076 of the full vector, and a bits column 136.
`meaningWalkVector` must make a query's bits as pgvector's `binary_quantize` makes the stored ones: a bit is one only above zero.

The graph pass analyzes a partition before its first graph build where one of its slices, a project's copies of one kind, is too large to read exactly.
The fill copies issues and messages last, too few rows for an autovacuum to analyze the partition again, and by the older statistics a search would read such a slice exactly in place of walking its graph.
That `analyze` ends after five minutes (`meaningPartitionAnalyzeBound`), not at the role's default.

Two waits for a lock may outlast that default: a build's wait for its session lock (`readyMeaningGraphBuildSession`), and the stale-copy sweep's wait for its progress row (`lockStaleSweepProgress`).

A window that repeats an earlier window of its owner word for word is marked `text_repeat`, which leaves it out of its graph, because a search answers one window for each item, so a repeat only takes a place in the walk.
The mark is a column because it depends on the owner's other windows, which no index predicate can read.
Each move of rows into or out of a partition carries the mark, because a detached partition has no trigger that would queue the owner.
The marking takes the key of each owner whose marks it changes, because without the key it and a removal of the same document can each hold a row that the other waits for, and PostgreSQL then ends one of them.
It only tries the key, also before the first graph build, and leaves an owner that a writer holds in `meaning_vectors_repeat_queue` for the repeat pass.
The gauge `envoy_dispatch_meaning_vector_repeat_queue_rows` has no sample in a process that has run no repeat pass.
It counts the rows of a public project whose first graph is not built yet too: no repeat pass takes them, so they stand until that graph's build has marked the project.
A private project has no graph, so the repeat pass takes its rows.

To drop a graph, for instance to free its disk or to have it built again:

1. Run `update meaning_vectors_fill set paused = true;` first, also where the fill is done.
   The worker builds a missing graph again by itself, and only this pause holds it off.
   A search still counts a done fill as done while it is paused.

2. Read `select pid, query from pg_stat_activity where query ilike '%create index concurrently%';` and wait until it names no build of that graph, because the pause does not stop a build that was sent.

3. Run `drop index concurrently public.<graph>;` outside a transaction.
   `select indexrelid::regclass from pg_index where indrelid = 'public.<partition>'::regclass;` names the graphs of a partition.

4. Run `update meaning_vectors_fill set paused = false;` to have the graph built again.

While a document or comment graph is missing and the arms are on, a search that would walk it leaves that slice out and marks its answer `meaning_partial`.
It reads a slice whose issue or ask graph is missing exactly instead, which takes longer.

### Shared buffers and the prewarm

A walk is fast only while its graph and the rows it reads beside it are in shared buffers: in the one-graph measurement, two fully cold meaning-arm queries took 59.2 and 21.8 seconds after a preceding query hit its 60-second statement timeout.
Before you turn `DISPATCH_MEANING_VECTOR_ARMS` on in production, provide the embeddings cleanup and a 104 GiB database tier, and wait until the prewarm has recorded the graphs warm.
The prewarm needs the extension `pg_prewarm`, which is not a trusted one.
Where Dispatch's login may not create it, the pass logs that once and every large graph stays cold, until a superuser runs `create extension pg_prewarm;` in Dispatch's database.

While the switch is off, a search of the present or at a past time whose request sends the header `Dispatch-Meaning-Vector-Arms: on` runs the arms for itself alone once the fill is done, so a deployment can compare its answers with the same search's without the header before it turns the switch on.
Such a search starts no hedge, for the reason the boot refuses the hedge beside the switch, and `envoy_dispatch_search_degraded_total` counts none of its marks.
The header is no part of the HTTP API's contract, and is removed with the switch.

After a restart of the database every graph is cold until a pass has read it again: the tables that record warm graphs are unlogged, so crash recovery empties them as it empties shared buffers, and after a clean restart their epoch no longer matches.
Without `meaningColdBudget`, a search in that state would hold its meaning slot for about 13.7 s, and the four slots that a process has by default would fill within about 2 s at 2 searches a second.
That second runs only while such a walk does (`coldTimeSpent`): a list of a filter's items, a count or an exact read takes none of it, and walks side by side use it once.
So all walks of cold graphs of one search take at most one second together.
A list may take half of its share of the search's time (`filteredTimeout`), and the search by meaning ends at the search's limit (`SearchStatementBound`).
After that limit, the search by words may still take one second of its own (`SearchTimeoutFallbackBudget`).
An `envoy_dispatch_meaning_graph_misses{kind}` that stays above 0 says that shared buffers no longer hold the recorded graphs beside the rest of the working set.
It names a kind and not a graph, because a graph's name holds its project's key and `/metrics` asks for no credential.
The log line `dispatch: recorded meaning vector graphs missed shared buffers since the last reading` names the graphs.
The prewarm's read seconds are the time that its sessions waited for reads, so a read that ended before its session asked for it adds almost none.
With the database's `track_io_timing` off, they stay at 0.
Before PostgreSQL 18, which first reports the reads of one backend, a prewarm pass adds no read seconds and no `probe` bytes, although it reads the rows.

The prewarm reads a partition's rows in many short transactions, because a vacuum keeps every row version that an open snapshot may still read.
It counts a column of each table it joins (`rowsCounted`), so that PostgreSQL drops no join as unused and leaves its rows unread.

### How a search reads the vectors

A search reads each large slice in a statement of its own, because one statement over every partition would have one plan, which the planner can turn into a sort of every row.
Keep `force_custom_plan` on these statements and name their projects as values: a generic plan locks every partition, so a rebuild of a graph that the search does not walk would wait for it.
PostgreSQL prunes no partition by a value it takes from a row, nor by an `or` of two `= any` tests, so the candidate statement and the own-window probe (`meaningVectorArmFinds`) name the projects in one array beside the join's own project test, which looks redundant and is not.
Near-duplicate vectors can end a walk before its limit whatever its settings, so a short walk does not show that a slice holds no more rows.
Test whether a rebuild swapped the graph both in the walk's statement and after it: a test in an earlier statement can still see the old graph once after a swap, and only the later one sees a swap that came once the walk was planned.
Keep the `+ 0` on the distance in the exact read of `embeddings` at a past time, because the planner can answer an order by the bare distance from the kind's graph, which is an approximate walk.
Keep the `limit` or `offset 0` of the count pass's lateral reads and the `limit 1` of the arms' owner reads, because PostgreSQL can otherwise flatten such a read into a plain join, and scan or hash a whole table where each row needs one probe.
A slice of comments or documents is read exactly up to 10,000 copies: to order that many comment copies by their full distance took about 43 ms, and 20,000 about 194 ms.
PostgreSQL refuses a statement that names a higher parameter and leaves a lower one out, so a bound parameter that a statement does not use stands in `meaning_arms_unread`.
Keep `meaningVectorArmKinds` joined in its own initializer, not filled by other initializers: Go initializes a package variable only after the variables that its initializer refers to, so a statement written at package initialization could otherwise miss an arm.

A search filtered by status, author or date first counts the passing windows of its large comment and document slices, because a walk with a filter in it can end long before its limit where few windows pass, and no filter field is copied to `meaning_vectors`.
The count lists each project's items by an index that starts with the project, and stops after `FilteredPassRows` of them; keep its test that an item is live inside that limit, because the items of deleted documents and comments would otherwise use it up.
Only a complete count shows that a short walk missed nothing, and only by the windows' ids, because equal counts prove no equal rows.

In a filtered search of issues, asks or messages, a vector read by its item costs as much as 2.0 to 3.8 vectors that a walk tests, measured on 30 December 2026 in projects of 10,396 and 103,960 issues, 21,454 and 214,537 asks, and 53,000 and 525,642 messages.
`meaningKeptVectorWalkRows` holds that cost as 3, so measure it again when the vectors' width, their storage or the statement that reads them changes.
Issues filtered by dates alone cost more than that, because no index holds an issue's last change and the list reads every issue of the project.
A list of asks or messages by a status that most items have is given up late, because it looks them up issue by issue: with nothing cached, 95 of 100 such lists ended within about 0.15 s for asks and 0.45 s for messages in the smaller of these projects and within 0.6 s and 2.8 s in the larger, and with cached pages within 0.05 s.
A deleted message keeps its item, and a list counts that item for its bound before the read of the rows drops it, so among many deleted messages the search passes to the walk a little earlier.

Read a project's items by author or date with a range over the index's columns (`MeaningItemsOfAuthor`, `meaningItemsWritten`), not with one test for the project and one for the kind.
The primary key of `search_items` starts with the kind, and PostgreSQL chose it for two separate tests where one author wrote most items: it read the items of every project and then dropped the others.
PostgreSQL estimates such a range by its first column alone, so it cannot tell which of an author's items, the items of some dates and the issues in a status are the fewest.
`keptItems` therefore fixes the order of a filter that tests items and their issues: it starts from the author's items if they are no more than the list may hold, otherwise from the asks or messages of the dates if they are, and otherwise from the issues.
While a move takes a project's vectors apart (`MeaningReachMoving`), a list finds only the vectors that are in `meaning_vectors`, as does the exact read after a list that passes its bound, and the search is marked before either runs.

A search reads the fill's record and marks its helpers' connections before its transaction opens, because `poolguard` refuses a second connection to a caller that holds one.
It exports its snapshot as the transaction's first statement: a failed export aborts the transaction, which is cheap to begin again only before any read, and PostgreSQL refuses an export inside a savepoint.
A helper waits `meaningArmsAcquireWait` for a connection and not zero, because `pgxpool` refuses a context that has already ended even while a connection is idle; the wait is ten times the p95 of its ping of an idle connection.
Bound that wait alone and not the round trip that opens the transaction, because a context that ends in that round trip makes pgx close the connection.
The first helper locks every relation that the search's statements read, so name each table that an arm reads in its `relations`.
Where its transaction ends before the queue's last read, as when its session is lost, a move of a project's vectors can commit under a later read, which then finds none of the project and does not fail.
So once the page is read, such a search compares the partitions of its snapshot's catalog with those of now, and is marked `graph_missing` where one moved.
A statement whose wait for a lock ends on another connection runs on that helper: an exclusive request queued behind one connection of the search, such as a plain `REINDEX`, would otherwise hold another connection of the same search behind it, a cycle that PostgreSQL cannot see.
Send a statement's savepoint and `statement_timeout` in round trips before its batch, because pgx parses every new statement of a batch before it runs the first, and PostgreSQL takes a statement's locks as it parses it.
End the savepoint of a failed statement with `store.RollbackAndRelease`, because in one batch PostgreSQL refuses the release before the rollback runs.

