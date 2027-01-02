# Dispatch store

**Name a new migration for the UTC instant it was created.**
Use `migrations/<UTC timestamp>_<name>.up.sql`, with the timestamp in `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`).
Two open pull requests that take the next number can collide without a Git conflict, whereas timestamps from different seconds sort separately.
Give each migration's own `.up.sql` a header that describes it, as `20261231060000_one_plan.up.sql` does, rather than adding its description here, so concurrent migration authors do not edit one shared section.

Where two open pull requests each add a migration, T1 below T2, and T2 deploys before T1 merges, a deployed database applies T2 then T1, but a fresh database usually applies T1 then T2.
Do not depend on a migration in a concurrent pull request; write a migration that needs another's effect after that migration merges.
A file that replaces a function of `onePlanFunctions` names both of its settings in its text (`TestNoLaterFileTakesTheSettingsOfAKeyFunction`), because `create or replace` drops the settings that the text leaves out. A file with a lower number than `20261231060000_one_plan` would drop them in production alone: a fresh database runs `one_plan` after it and has them again.
Where an open pull request already adds the index that you need, carry its migration file with the same name and the same bytes: whichever merges second then adds nothing, and a copy that gives the index another name would build a second index on the same rows.

**A migration that makes a table, a partition or a view gives it a class.**
Add its entry to `RowSecurityClasses` in [`row_security_classes.go`](row_security_classes.go): whose rows it holds, and which row gives each of them its project.
`TestEveryTableIsClassedForRowSecurity` compares the list with the tables, partitions and views that a migrated database holds outside PostgreSQL's own schemas and no extension owns, and plans a join of each keyed table that is not a view to each parent and target that its entry names.
`TestTheDatabaseHoldsWhatTheGeneratorRenders` compares each generated function, and each generated `create or replace trigger`, with the one that a migrated database holds.
The triggers of a table are made from its entry.
After a change of an entry, write them with `go test -tags testhooks ./internal/dispatch/store -run '^TestContentRowSecurityMigrationMatchesRegistry$' -update-content-row-security`.
A file that `main` holds stays as it is: the changed function goes into a new migration.
When a pull request that changes this package is ready for review, the required `ci` runs these three tests and the other checks on two lists in [`BUILD.bazel`](BUILD.bazel), each list in its own small target.
A check of the entries on neither list runs only in the medium `store_test`, which the required `ci` does not run.
`store_generated_sql_test` (`_GENERATED_SQL`) runs the checks that parse or render SQL: the two tests above that compare the triggers with the generator, the checks of the propagation and stamp SQL that the entries render, and the two that check the function list: `sqlfunctions_generated.go` against the migrations, and the classes the migrations give their functions against a migrated database.
It runs the plain build, because the server runs neither the parser nor the renderer, and the race detector slows these checks down: it makes the SQL parser slow ([`ARCHITECTURE.md`](../../../ARCHITECTURE.md)), and `TestEveryTableWhoseRowsAWriteLocksHasAPlaceAndItsPrimaryKey`, which installs the propagation and the stamps that the entries render, took 22.2 s under it against 8.9 s in the plain build.
`store_table_classes_test` (`_TABLE_CLASSES`) runs `TestEveryTableIsClassedForRowSecurity`, `TestEveryTableStatesWhatItHolds` and the other tests in its list under the race detector.
A new check of the entries that the required `ci` must run goes on one of these lists: on `_GENERATED_SQL` when it parses or renders SQL, and else on `_TABLE_CLASSES`.

**A new migration runs the checks of the migration set in the required `ci`.**
`store_migration_files_test` (`_MIGRATION_FILES` in [`BUILD.bazel`](BUILD.bazel)) runs the checks of the set of migrations in `migrations/` that need no database, such as `TestNoMigrationWritesAgainWhatAnotherWrote`.
It is small and starts no PostgreSQL server, so the required `ci` runs it for each change of this package, a new migration too.
A new check of the migration set that needs no database goes on that list.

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

**A row of the command bar that nobody can place is closed.**
Every other table leaves a row without second projects until its source has keys, and every full member reads a row without them.
In the tables of the command bar (`ClosedUnplaced`) the source of some rows never comes, so such a row takes the closed mark when it is written: the source of an issue that an agent holds while its request names no agent (`unnamedHolder`), what a run stored before runs noted their sources (`GoingRunShapeWithSources`), and each row that copies a closed one (`closedCopies`).
A source that names an agent has to be written before the one of the issue, and a source that is finished stays finished when an agent takes the issue later.

**The event of a reply that the build before release 1 writes holds the first words of the message that it answers (`reply_body`), so it takes that message's keys beside those of the reply.**
The step `messages_reply_previews` of the key fill adds them to the events from before, because the step of `events` passes over an event that has keys.
Release 1 writes a reply as `comment.created`, which has no such field.

**A message reaches the agent that it is addressed to, also where its writer may not see that agent.**
A message that names no project takes the project of the agent only where its writer may see the agent.
Where they may not, it stays without a project, and its `parties` hold, beside its writer, `conversation:session:<agent>` and `conversation:project:<project of the agent>`, or the agent's one user where the agent has no project (`row_security_unseen_readers.go`).
`dispatch_viewer_parties()` gives each reader the same names, so the agent and the readers of its project read the message, and its replies.
The names begin with `conversation:` because a node of the graph names those whom its reader has to be allowed to see as `session:<id>`.
`recipient_decided` keeps that the writer could not see the agent, so no later write of the message gives it the agent's project.

**A transaction that deletes a row after the rows below it takes that row for itself first.**
A trigger shares the row that it takes keys from (`for key share`). That conflicts with the delete of the row and with a change of a unique key of it, and with no other update.
The removal of a document (`api/documents/artifact_removal.go`) is the one place that deletes in this order.

Where a deployment runs the migrate step (`envoy-dispatch migrate` under `DISPATCH_MIGRATE_STEP=on`) as a Job before its rollout, the Job's `activeDeadlineSeconds` bounds the whole run, its retries included, and counts the pod's start too: the wait for a node, the image pull and the start of the cloud-sql-proxy sidecar.
It ends the pod and not a statement that PostgreSQL already runs: a concurrent index build runs on and holds its lock, and the next Job waits for that lock.
The run's own work has what is left of that deadline after its pod has started and after any earlier attempt in the same Job, so plan everything that one run does, every pending migration and release pass included, against the deadline less the slowest start of the migrate pod seen on earlier applies.
A run that outlasts the deadline fails the Job, so the apply fails without rolling the app, and the earlier build serves on.
Data work that could outlast it runs outside a migration, in committed batches that a later attempt resumes: as a background job of the server, as the boot repairs do (`bootRepairJobs` in `packages/envoy/cmd/dispatch/boot_repairs.go`, each attempt under its lease through `duty.Exclusive`), or, where the release must not serve before it is done, as a release pass (`releasePasses` in `packages/envoy/cmd/dispatch/release_passes.go`), which runs in the same `envoy-dispatch migrate` run and under the same deadline.
An index build on a table larger than 64 MiB runs outside the run too: the run records the marked build as owed, and a background job of the processes whose roles include `worker` builds it ([Background index builds](background-index-builds.md)).

## Migration guardrails

A migration that has run in production is not changed; a later migration corrects it.
Where it has run on other deployed databases alone, an edit that keeps its first identity in a `replaces` line can be reviewed if a later migration restores each of them and a test reaches the same end from every history.
Before it has run on any, or where it fails on a deployed database, an edit with its `replaces` line is allowed, and its author says what a database keeps that ran the first text.
The author writes it in the header of the edited file, and the reviewer asks for a later migration that clears it where it matters.
An edit that repairs a failed concurrent index build keeps the line `-- pgmigrate:non-transactional`, the index's name and its table; otherwise the failed build's invalid index stays.
A run that was killed can leave a finished index that no version records, and an edit does not replace it: the author looks at the table's indexes first, and where it stands, a later migration corrects it.
That migration builds the index under another name, because the runner skips or refuses a build whose index name is taken.
A release then retires the old index ([Retired indexes](#retired-indexes)): one that a migration drops is owed again, and the background job builds it again.
The statements of a baseline, and of a file that it covers, are not edited.
The version table names the first text of an edited file as applied, whichever text ran.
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

The runner bounds each lock wait of a transactional migration (`pgmigrate.LockTimeout`, `pgmigrate.FirstLockTimeout` for its first lock, or the `lock_timeout` that the migration sets itself) because PostgreSQL queues the later reads and writes of transactions that hold no lock on the table behind a waiting ACCESS EXCLUSIVE request for their table.
After a lock timeout it ends the attempt and releases its advisory key before it diagnoses the holders and pauses, so the queued requests can run.

**A migration lets go once a read or a save has waited 3 s for it** (`migrationHoldLimit` in [`startup_database.go`](../../../cmd/dispatch/startup_database.go)).
While the statements of an ordinary file run, the lock watch looks about every 200 ms for a session that waits for the runner: for a table in a mode that a read or a save takes, for a row, or for an advisory lock.
If the file was at work, the watch cancels it, the file rolls back, and the run fails with an error that names the file, how long it ran, the longest wait and the table; the earlier build goes on serving.
If the file itself waited for a lock during that wait, it steps aside, whatever `lock_timeout` it sets, and the runner tries it again as after a lock timeout.
The limit is on that wait and not on the file's own time, so a long fill or a long check that nobody waits for runs on within its `statement_timeout`.
A read or a save of a background worker counts like a person's.
The limit leaves alone a baseline, a concurrent index build, and the file's first lock, which has a bound of its own.
It does not see what a file does at its commit, such as the work of a deferred trigger, and nothing watches where the watch gets no connection.
For each file that runs to its end, the runner logs `pgmigrate: a migration's statements ran` with its name (`migration`), how long it ran (`took`) and the longest such wait that the watch saw (`longest_wait`).
The watch passes over a wait shorter than 100 ms, so `longest_wait=0s` does not say that nobody waited.

To repair a file that was broken off, change that file, and keep its first identity in a `-- replaces:` line.
A later file alone does not help, because the broken-off file stays pending and runs first in every release.
Staging has normally run the first text already, so the changed text and what follows it must do no harm there.
Make the trigger or the column in one file and fill in a later one, so that the fill no longer runs under the strong lock, or do the work in small batches that commit on their own, outside the migration.

A migration that goes on although something is wrong raises a `WARNING`: the runner logs its text at WARNING under the name of the file (`pgmigrate.LogWarning`), so the text holds no words of a row.

**Time the commit at 100, 1,000 and 10,000 rows in one transaction before you choose a deferred `for each row` trigger.**
PostgreSQL runs it once for each row, also when its first run does the work of the whole transaction.
Where each later run still reads past the rows that the first one deleted, the time of the commit grows faster than the number of rows.

**A down file deletes the row of a later migration that has no down file and has to run again with it.**
The down file of `20270101061117` does so for `20270101061119`, which fills the column that `20270101061117` makes.
Do this only where the later migration can run a second time and brings back no older text of a function.

**A cold migration of the whole set stays under `calibration.Limit`.**
`cmd/coldmigration/calibration/calibration.go` holds that time (`Limit`) and the time at which a new baseline is due (`Mark`).
`//packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test` counts the shared-buffer blocks that the migration of an empty database hits or reads; it times nothing, and its result is cached on its inputs.
It fails above the bound, which is the figure of the recorded calibration (`cmd/coldmigration/calibration/calibration.json`) for that time, rounded down to a thousand.
It fails too while that calibration measured another baseline than the newest of the set, because a block of a baseline takes less time than a block of the files that it replaces.
`store_calibration_test` refuses such a set too, because the required check `ci` runs only the small tests of the packages that a change touches, and a new baseline touches this package and not that of `coldmigration_test`.
`calibration_test` makes the same check for a change of `calibration.json` alone, which touches the package of the calibration and not this one.
`ci` does not run `coldmigration_test` for a new migration, because a count above the bound would then stop every author of one.
A calibration times the migration in three CI jobs, each on a runner of its own, with the race detector on as in the store's tests (`cmd/coldmigration/calibration.workflow.yaml`); the job with the lowest figure counts.
The jobs run on `ubuntu-24.04`, the runner of the job `ci`, also while `ci` sends those tests to the build service.
The correction gives each record the pace of `ci`, and `ciOverReference` is that of its slower place.
No test target runs a calibration, because it replays every migration file, and its time grows with each one.
Where the set lacks files that its newest baseline covers, the lines that the command prints put them back on the scratch branch from Git history, and a calibration of a set that still lacks one is refused.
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

A waiver of Squawk's `require-concurrent-index-creation`, `-- squawk-ignore require-concurrent-index-creation` beside a build without `concurrently`, gives in its reason the table's size in production, summed over its partitions for a partitioned table, and a reviewer accepts it for at most 64 MiB (`store.LargeTableBytes`).
No program refuses a plain build after the merge.
One that gets past Squawk and its review, through a wrong waiver or in a function or `do` body, holds the writes to its table for each statement and each try, up to the runner's statement bound of 5 minutes (`pgmigrate.MigrationStatementTimeout`) or the longer bound its migration sets.
A build on a table larger than 64 MiB is a marked build in a migration of its own ("An index on a large table can be built concurrently", below).

**An index on a large table can be built concurrently.**
The concurrent mode avoids holding off the table's ordinary writes during a build.
The runner leaves a concurrent index build without a statement or transaction timeout, except a small build under the step's budget (below), because ending it before it commits can leave an INVALID index, and restarting the statement would take a new snapshot cutoff and could wait on a newer set of transactions.
Only `transaction_timeout` may be absent, because PostgreSQL 16, on which the broker can run, has no such setting.
PostgreSQL plans no read with an INVALID index, so after a failed build the reads that it serves stay right, but are slower and can time out until a later build drops the INVALID index and builds it again: the background job's, where the index is owed ([Background index builds](background-index-builds.md)), or the next run's, where the step builds it with no budget.
Use a first line of exactly `-- pgmigrate:non-transactional`, then one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, named, in the shape [`20261223213700`](migrations/20261223213700_issues_project_status.up.sql) uses.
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
Put no marked build on a table that a release's own pass vacuums, as `store.FillPersonNodes` vacuums `person_nodes`, while that pass stands: the vacuum waits for the build, and nothing makes the build give way to it.
A store opened with `store.WithIndexBuildBudget` gives the small builds of one run one budget, which each build's whole statement spends, its waits and its work alike.
The server's start and `envoy-dispatch migrate` open theirs with it (`storeOpenOptions` in `cmd/dispatch/startup_database.go`), and so do the operator's commands that migrate (`openMigratedWithoutBlockSchema` in `cmd/dispatch/subcommands.go`), each with `store.SmallIndexBuildBudget`, 30 s.
Before the runner sets the session up for a small build, the step bounds each of the build's lock waits by what is left of the budget.
Right before the build's statement, it reads what is left again and sets the session's `statement_timeout` to it, so PostgreSQL ends the build at the budget's end, in a lock wait or in any phase; `pgmigrate` gives the session's earlier `statement_timeout` back on return.
Where less than 100 ms is left (`indexBuildBudgetFloor`), the step sends no build: the statements that give the session's settings back run under the same `statement_timeout`, and a remainder of 0 ms, which `statement_timeout` reads as no bound, is never set.
A small build that the budget ends, one whose lock wait times out or that deadlocks with another session (40P01), the job's or any other, one the floor refuses, and each later small build of the run are recorded as owed, each with `dispatch: the step's index build budget is spent; recorded the index build as owed` (`budget`).
The runner does not try such a build again, the run does not fail, and the background job drops the INVALID index a cancelled build leaves before it builds.
Under the budget, the concurrent executor's own catalog read leaves an INVALID index of the build's own name on its target table untouched (`pgmigrate.ErrIndexBuildLeftover`): the step records the build as owed at once, spending nothing of the budget, with `dispatch: recorded an index build as owed: an invalid index of its name stands; the background job drops it and builds it`.
Every other open, a test's or a tool's, and a `Store` literal build each small build in the step with no budget.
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
A migration does not rely on a marked unique build either, since a migration of any later release can run before the build ends, and PostgreSQL 18 takes no INVALID unique index as a foreign key's target or a conflict's arbiter.
So three statements run in a task of the store once the catalog reads the index valid: a foreign key whose referenced key a marked build's unique index covers, a constraint `using index` it, and an `insert … on conflict` whose conflict target that index covers, through a view of its table included, which fails with SQLSTATE 42P10 while the index is not valid.
`TestTheEmbeddedSetAppliesWithItsMarkedBuildsOwed` fails on such a migration ([Background index builds](background-index-builds.md), "A later migration leaves a marked build's index alone"), so this rule covers only a function body, or a branch of a `do` body, that no migration runs on an empty database.

**A CHECK constraint is held to its Go code only where a test names it.**
`storetest.HoldCheckRows` inserts rows under the constraint of a migrated database, and fails where PostgreSQL does not answer as the Go code does, or as the exception that the row states.
It sees only the values in its rows, so a migration that changes a list adds each changed value to the rows of `TestTheCheckRowsAgreeWithTheirGoCode`, or of the test beside the Go code, in the pull request that changes that code.
No test looks for a constraint that has no such rows.

## Rolling back a migration by hand

**To go back to an earlier release that the [rollback floor](../../../../../docs/site/src/content/docs/dispatch/server/processes.md#running-more-than-one-process) allows, run no down file, unless an index of the newer release refuses writes ([Migration guardrails](#migration-guardrails)).**
No rollback goes below that floor, so none needs the down file of a migration that the release at the floor holds.

**A rollback run by hand is one transaction.**
Run a `.down.sql` file with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1 --single-transaction -f <file>`, as the login that runs the server's migrations, and again where it ends because it did not get a lock.
One exception is a file that drops an index `concurrently`, which PostgreSQL refuses inside a transaction: run it with the same command without `--single-transaction` and with `lock_timeout=0`, since its waits hold back no read or write.
Run `grep -li 'drop index concurrently' internal/dispatch/store/migrations/*.down.sql` from `packages/envoy` to find these rollback files.
Read the header of the file before you run it: it can name the only case in which you may run the file or its command.
Where the header gives a command for your case, such as one without `--single-transaction`, run that one, and keep the timeouts that the lines above give unless the header or the file sets its own: a wait for a lock with no limit can hold back every later read and write of the table.
The header also decides whether the migration's own row in `schema_migrations` stays: where it says so, as that of `20261230080000_search_items_unwritten.down.sql` does, leave the row.
Where the header says nothing about the row and the file does not delete it, delete it too: while the row stays, the next deploy skips the migration.

**Run a down file only where no later migration has changed an object that it drops, replaces or alters, or whose rights it changes.**
Else that change is lost, because `migrate` skips the later migration while its row stays: a table can come back open to `dispatch_app`, and an older function can show a row to somebody who may not read it.
A down file can also delete rows, or drop a table or a column with what it holds, and it gives a reader back what its own migration took away.
Run it only once no process serves a build that uses what it drops.

Hold every deploy, server start and command that migrates, from before the search below until the down file has run and its row is deleted or left as above: the search does not show a migration that runs in between.
Before you run a down file, look for each such object, for example a table, a view, a column with its constraints, a function or a policy.
Where it only changes a part of a table, such as a column with `alter table … drop column`, a constraint, a setting, an index, a trigger or a policy, look for that part, not for the table.
Run `grep -lw '<name>' internal/dispatch/store/migrations/*.up.sql` from `packages/envoy` in a checkout of the newest release that migrated this database, with the bare name, without its schema and without quotes, since the files write a name in more than one way.
For a column, a trigger, a policy or a constraint, only the files that name its table too count.
Of the files with a higher number than the down file, read each one that has a row in `schema_migrations`, a baseline left out.
Such a file counts where one of its statements changes the object, and not where it only reads or calls the object.
Nor does it count where the down file that you want to run deletes the later migration's row, because `migrate` then runs it again.
Where you are not sure, count it as a change.

Where a later migration has changed the object, or PostgreSQL refuses the down file because another object depends on what it drops, do not run the down file, undo no later migration first, and delete no row.
Write a new migration instead, which takes back what you wanted to roll back and keeps what the later ones did.

Where the header names a later down file to run first, this rule holds for both files: where one of them may not run, run neither.

Delete no row of a version that the newest baseline names: the next start then refuses the database.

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

2. The second one takes three looks and then says `security definer`, as [`20261230112931`](migrations/20261230112931_search_upkeep_function_owners.up.sql) does.
   Each look is a statement of its own, and the migration changes nothing beside what one of them finds.
   The first look is for a role that may execute any trigger function of `public` by name, and for `PUBLIC` on the functions that this file turns over.
   It comes first, because such a role could make a binding after the other looks.
   The second look is for an open or prepared transaction that holds a `SHARE ROW EXCLUSIVE` lock on a table that is not the owner's own, or whose owner nobody can read yet, because `create trigger` takes that lock.
   It raises `lock_not_available`, so the runner tries again within its budget.
   The third look is for a trigger on another owner's table, a temporary one included, that runs a function of `public`.
   Through such a trigger, the table's owner could run code with the rights of the function's owner.

In one migration, a trigger that an open transaction has made is in no catalog that the migration can read, and it gets the owner's rights when that transaction commits.

One migration is enough if the file that made the function also revoked `EXECUTE` from `PUBLIC`, or if the newest baseline revokes it.
It takes the three looks for a function of the newest baseline, because `PUBLIC` could bind some of those before a later file closed them.
Every other function takes two.

## Rolling releases

**A migration must leave the release before it able to read and write the schema.**
The app Deployment in `envoy-infra:gcp:Dispatch` rolls above one replica (`minDispatchReplicas` in `infra/gcp/dispatch.go`) unless `replaceUnderHold` selects `Recreate` in `infra/gcp/dispatch_kube.go`.
With `roles`, each entry has a Deployment of its own, so two builds can serve at once even at one replica each.
During a roll the new build's required migrations run, in `envoy-dispatch migrate` before the rollout or at the new build's boot with `DISPATCH_MIGRATE_STEP` off, while the previous build is still serving, and the previous build's queries also run against the new schema if that build is restarted for a compatible rollback.
Spread a schema change over two or more releases: the expanding migration adds with a default or a backfill, and its release writes both shapes.
Stop writing the old shape no earlier than the release after the one that stops reading it, and drop it no earlier than the release after that and once no running build uses it, because a migration runs while an earlier release still serves, and a run applies every migration that is pending.
An old place that only triggers keep can go earlier, as the list below says.
In the same release as the code that depends on a migration, only add: a table, index, trigger, nullable or defaulted column, or a constraint declared `NOT VALID`.
`NOT VALID` skips only the scan of the stored rows, and a later update of a row that breaks the constraint fails, so a constraint or a unique index that a write of the release before can break comes in a later release.
The migration-lock test refuses ACCESS EXCLUSIVE, which a new column, a new check and `SET NOT NULL` take, on a table of its held list: keep the new data in a table of its own, as `issue_folds` does.
It allows that lock to a migration that has an empty file of its name in `testdata/lock_form_migrations.d/`, such as `<version>_<name>.up.sql`, and runs it beside a holder of each table that the migration locks.
Two pull requests that each add such a file do not conflict.
`testdata/lock_form_migrations.txt` names the older ones, and a new migration adds no line there.
It refuses such a migration that leaves a table as it was, unless it drops a table that points to that one: Postgres takes the lock of `add column if not exists` before it looks for the column.
Such a migration that locks one table or view sets `lock_timeout` to at most 3 s first, because every later request for the table queues behind its wait.
It waits for that one table and does not ask with `nowait`: a table such as `artifacts` is so seldom free that a release that never waits for it does not get through.
Only `20261229071433_document_block_texts_kept_text` is exempt, by the mark `nowait` in `testdata/lock_form_migrations.txt`, because its table is free in about 71% of the samples.
A file in `testdata/lock_form_migrations.d/` can hold the same mark: the word `nowait`, with the reason in lines that begin with `#`.
`lock table` on a view also locks the tables under it, so a migration that replaces a view waits for it with no such statement.
One that locks several waits for none of them, except in the form for a busy table below: behind `set local lock_timeout` it opens with one `lock table … nowait` for all of them, in one mode, and the runner tries again after a refusal.
No such migration gives a lock back through a savepoint, since the test cannot see what it waits for after that.
A partitioned table counts as several, and `lock table` on the parent takes its partitions.
A migration that stops the reads of a table in `busy_tables.txt` locks no other table that stays, since those tables are seldom free together.
A table that the migration drops does not count as busy.
Where another relation takes its name, such as a view, it counts as a table that stays.
Such a migration may also drop tables that point to the busy one, because that drop locks both.
It first waits at most 500 ms for the busy table alone, and then takes the tables that it drops with `nowait`, with no other command before or between:

```sql
set local lock_timeout = '500ms';
lock table public.<busy> in access exclusive mode;
lock table public.<dropped>, public.<dropped too> in access exclusive mode nowait;
```

Behind `nowait` for the busy table, the runner could use up its retries, since that table is seldom free at any one moment.
While the migration waits, it holds nothing that a save wants, so it closes no circle with one, and a read of the busy table waits at most 500 ms for each try.
Files that run one after another can hold back one request in turn, and then their waits add up: three of them take up to 1.5 s.

Many functions go into a file of their own ahead of the one that installs their triggers, since a function locks no table and would keep the tables locked while it is made.
That file only adds functions: one that a trigger calls already changes in the file that holds the locks.
In the release of that code, do not drop or rename a table or column, change a column type in place, or tighten a constraint that a running build can violate, except for the derived-table replacement below.

- Add a `NOT NULL` column with a default and have the release that ships it write the column on every insert.
  A constant default does not rewrite the table.
  A later release can remove the default once every running build supplies the column.

- Give a new column a name that no other table has if the previous build joins the two tables and writes that name with no table in front.
  Postgres refuses such a statement as ambiguous (SQLSTATE `42702`), and in a sub-select the name can silently read the new column instead of the outer query's.
  A search for the name does not show this, because the join is often a constant of another file.

- To rename a column, add the new column, backfill it and write both columns in the expanding release.
  The previous build writes only the old column during the roll, so read that one until a second backfill, which must also overwrite the rows where the two columns differ, and run again after a rollback to a build that writes only the old column; an in-place `ALTER TABLE … RENAME COLUMN` breaks the previous build's queries.

- To rename a table or a column with no second column and no double write, first ship a plain view over the table that already has the new names (`20261229010500_document_block_text_store`).
  Send every write through that view, and every read through a name that also stands after the rename: that view or another view of the table.
  A later release renames the table's column while keeping the view (`20261229071433_document_block_texts_kept_text`), and a server of the release before still reads and saves.
  Set `security_invoker = on`, or the view judges the table's rights and row policies for its owner and not for the caller.
  PostgreSQL refuses `COPY … FROM`, and so Go's `CopyFrom`, on a plain view: such a writer keeps the table's name and changes with the rename.
  Rename in a migration that locks the table alone: a view follows a renamed column by itself, and a rename that also waited for a view could deadlock with a reader that holds the view and waits for the table.
  Replace a view in a later migration of its own.
  In the release that ships the view, add a test that applies the rename by hand and then runs each write and read of that build, since a text search misses SQL that a program puts together from parts.

- To make a nullable column `NOT NULL` or add a check, first release code that writes only values that the narrower shape allows.
  Fill the stored rows and apply the narrowing in a later release.

- A migration that raises the block schema raises `version` alone, by the rule in [`processes.md`](../../../../../docs/site/src/content/docs/dispatch/server/processes.md), under "Stored documents: the block schema".
  Name a migration that writes a block type in `quietTypeMigrations`, so that no running server reads the types while the release rolls out.

- Drop an index the release before reads no earlier than the release after the one that stops reading it, in the store, in a process whose roles include `worker` once it serves, rather than in a migration ([Retired indexes](#retired-indexes)).

- Keep `embeddings_cosine_issue` and `embeddings_cosine_ask_part` valid and maintained while a search can walk them: this release does while `DISPATCH_MEANING_VECTOR_ARMS` is off or the `meaning_vectors` fill is not done, and so does the release before it, which also walks `embeddings_cosine_message_block`.
  No statement of this release reads `embeddings_cosine_message_block`.
  Retire the three no earlier than the release after the one that drops that way of searching ([Retired indexes](#retired-indexes)).

- Nothing reads or writes `route_roster_session_projects`, and the function `record_project_made_private` with its trigger `projects_made_private_reached` on `projects` does nothing.
  Drop all three in the release after the one with `20270101080200_listed_projects_unused`, when no server of an earlier release still reads the table.

- The release with `20270102030620_drop_unused_tables` is the first that neither reads nor writes the table `project_rank_orders` and the column `server_processes.legion_state_intake`.
  Drop both once production runs that release alone, and with the table its trigger and the trigger's function, `delivery_rank_setting_revision`.

- A table that only database triggers write may become a same-name view in one release if running builds neither write it nor take row locks on it.
  Replace the table and remove or update every database function that uses the physical table in one transaction that refuses a held lock.
  Keep the column names, order, types, collations and grants, make it a `security_invoker` view, and mark its entry in `RowSecurityClasses` as a view.
  Test the roll and image rollback with a shipped build that reads the relation, including a read through a prepared statement opened before the migration.
  Plan the shipped reader's queries against the view with representative parameters and verify that their filters still bound the scans of the underlying tables.

- A table that running builds write and lock may become a same-name view in one release too, if the view is plain: columns of one table without an expression, and at most a condition on its rows.
  PostgreSQL then passes each insert, update, delete, `on conflict` and row lock of those builds on to the table.
  The view has `security_invoker` and each column that those builds name, and the table keeps a unique constraint for each of their conflict targets.
  The row policies go with the table to its new name, so where its class changes, the same migration replaces them with those of `rowSecurityPolicySQL`.
  A test runs a shipped build on the view: its statements are prepared before the migration, it writes while the migration runs, and no write fails or waits over 3 seconds (`TestThePreviousReleaseAgreesAcrossTheMigration`, for `answer_agreements`).

- An old place may go in the release after the one that stops using it, if production cannot go back behind that first release, the program of the first release neither reads nor writes the place, and no job or login outside the server names it.
  The key fill of the first release may still list the place, if no fill runs from the merge of the release that deletes it until every server runs that release.

- Until the release that deletes them, `decision_keeps`, the link `kept_by` and the value `kept_text_sum` show one agreement of each decision to a build that does not know `agreements`.
  The triggers `agreements_state_old_decision_written`, `agreements_state_old_decision_removed` and `decision_keeps_make_agreement` keep them in step with `agreements` at each commit, whichever build writes.
  They name the newest agreement with the words that somebody agreed with last, because no trigger knows the present words: the program makes those from the document.
  So after the text changes, and until somebody agrees again, such a build can differ in two cases.
  Where the text returns to words that only an earlier agreement has, it says that the decision waits for review, and this build says that somebody agreed.
  Where nobody agreed with the present words, both say that it waits, but the two can name different people.
  Neither ever says that somebody agreed with the present words when nobody did.

Split a change that cannot be made this way across releases that can; do not add stop-the-world exceptions.

**The release that reads a new attribute of a node in `graph_nodes` or `priority_nodes` ships before anything writes it.**
A read into a Go struct refuses a node that holds a name the struct does not have (`TestReadNodeRefusesAnUnknownAttribute`), except in a block schema newer than the server's own, and servers of the earlier release still run while a migration applies.
A new supertag in `graph_nodes` also needs one struct that declares it (`TestEverySupertagHasATypedStruct`) and a `supertag` node: without that node `graphstore.Write` and `QueueNodes` refuse its nodes (`ErrSupertagNotHeld`), and `WriteArms` does not.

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
In CI, `//packages/envoy/cmd/dispatch:dispatch_previous_schema_test` starts an older release on the new schema.
It takes the newest published release that is at least a day older than the tested commit, or the one that `PREVIOUS_RELEASE_COMMIT` in `packages/envoy/scripts/dispatch-build-pins.txt` names where that one is newer.
So a removal whose waiver names a younger release pins that release, and merges once production runs it.
For a same-name view replacement, the waiver names a shipped release whose reads the view preserves.

**A change after which an older release no longer works on the schema raises the rollback floor in the same pull request.**
`ROLLBACK_FLOOR_COMMIT` in the same file names the oldest release that still works beside this one, and the two-build tests start that release.
The deployment reads the line at each release's commit, and moves production to the release only while production runs a build that contains the floor.

**A copy of rows the build before still writes runs in committed batches, never in a migration.**
A migration commits as one transaction, so a migration that reads rows `for share` or writes them holds each row's lock until it commits, and the build before, which serves through the roll, waits that long to write any of those rows.
Such a copy is a release pass (`releasePasses` in `packages/envoy/cmd/dispatch/release_passes.go`) that commits each batch, under a `lock_timeout` below `deadlock_timeout`, with its cursor moved in the batch's own transaction, and with each batch sized to hold its rows for about half a second, a batch after a slower one being half its size.
Release 1's copy of the moved posts is one ([Every stored message is a comment with the same id](#every-stored-message-is-a-comment-with-the-same-id)).

No shadow of a table at a cut reads a message table: a moved post at a cut is its comment, whose shadow reads that post's `message.*` events beside its `comment.*` events (`commentStates` and `commentReceipts`, `asof/shadows_posts.go`), since a build before release 1 appends them under the same id.

**A migration that adds or drops a table changes that table's line in `table_statements.txt`.**
Each line says in one sentence what its table holds, and no two tables hold the same thing.
Before you add a table, look in that file for one that already holds it.
If two tables hold one thing, merge them ([Merging two tables](#merging-two-tables)).
The head of the file gives the form of a line, and `TestEveryTableStatesWhatItHolds` compares the file with the schema.
The test compares words, so only a reader can see that two sentences mean one thing.
A dropped table also leaves `RowSecurityClasses`.
If the tests of the migrations that are made from that list then find a difference, move its entry to `droppedTables` (`row_security_migrations.go`), because those migrations never change.

**Before you add a table that keeps a list's answer, write down each input of the list's access rule.**
Where a row of the table lacks one, such as the session that received a message, the table can answer only while `access.SeesEveryRow` holds.
That is false for almost every reader as soon as one project is private, also for that project's members.
So keep the read from the sources for them, with its tests and its time limits.

**A migration drops a table that the key fill walks only while no step of the fill has begun, or once the table's own row in `key_fills` has a `done_at`.**
A step has begun once its row has a `started_at` that differs from its `done_at`.
The migration that makes a table can set both to one time, because a new table has no row to fill, and that is no beginning.
`select table_name from key_fills` in production and `keyFills()` (`key_fill.go`) in the release that runs name the tables that it walks; read both again right before the merge.
Leave the rows of `check_ins`, `embedding_issue_sources` and `search_coverage_issues` out of the first condition, because each has a `started_at` also where the fill has not begun: the migration of `check_ins` writes its row, and [the removal of the older search upkeep](#removing-the-older-search-upkeep) writes the other two.
In the first case the migration also ends the table's row there: it sets `done_at`, inserts the row where there is none, and leaves `started_at` empty.
It does not delete the row, because an older server adds a missing one again at each start (`NameKeyFillSteps`), and a row without a `done_at` keeps the fill from being done.
From the merge until every server runs the new build, start no fill and let no paused one go on: a server of the release before still lists the table, and its fill would stop with SQLSTATE 42P01.

**A table that takes keys from another one leaves the key fill a release before the one that drops it.**
Its entry in `RowSecurityClasses` names that release's migration in `Leaving`, and the key fill and the propagations then pass it by.
That migration writes each propagation that named the table again without it, and ends the table's row in `key_fills` with the statement of `endKeyFillStep`.
The key fill ends such a row again wherever a restore has opened it, and no other step waits for it.
When the next release drops the table, no function of the database and no server that still runs gives it keys from another table any more.
The migration that drops it also deletes its row in `key_fills`: no release knows the row after that, so nothing would end it once a restore had opened it again.
That release moves the table's entry to `droppedTables` with the form that the `init` functions gave it, and keeps `Leaving` in it, so the migration of the release before still renders as it did.
It also takes the table out of `contentRelations`, and the table's stamp out of `onePlanFunctions`, which leaves it in `firstOnePlanFunctions`.
Where the table holds direct posts, the files `direct_post_columns_other`, `direct_post_policy_other` and `direct_post_stamps` name it in a list, and `standingContentTables` has to keep it there.
Two migrations with which tables leave can write one function again, and the later one leaves out the tables of both.
So give yours the highest number, and after each merge of `main` render it again with `go test -tags testhooks ./internal/dispatch/store -run '^TestContentRowSecurityMigrationMatchesRegistry$' -update-content-row-security`.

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
None of these forms helps where the table was analyzed after its first rows were written and before they were committed.
Its statistics then say that it has pages and no row, so the plan kept for lists of every length expects one stored row and compares each row with each entry: 13,107 links took 22 s.
So a `WriteBatch` queues such a statement with `QueueList`, and a batch of its own plans it with `QueueListPlan`: from 100 entries on, PostgreSQL makes a plan for that list, which knows its length.
A statement that also writes a column of a foreign key ends its `where` with `EndListPlan`, because PostgreSQL would otherwise plan the check of the key again for each row.
A read takes each entry's row in a `cross join lateral` with `limit 1` instead, as `respelledBlocks` does: every plan then looks each entry up by itself, by its key or, in a table of a few pages, in the whole table.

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
By its default, the write that spills makes that join itself.
The write holds the search items lock meanwhile, so nothing else is written to `search_items` until the join ends, and the role's default `statement_timeout` ends a long join unfinished.
With `DISPATCH_SEARCH_INDEX_JOINS=steps` the worker's job `search index compaction` therefore sets the option `compaction` of each index to `manual` (`store.LeaveSearchIndexJoinsToSteps`, [the rules](#rolling-releases)), which stays, and from then on no write joins anything.
Where no process with the role `worker` runs, nothing joins the segments, and searches read more of them each hour.

The job `search index compaction` (`search.RunSearchIndexCompaction`), in the processes whose roles include `worker`, makes joins in transactions of their own (`store.CompactSearchIndex`).
A write that spills while a step of the job runs or waits on that index passes over its own join.
A new index has the default until the next poll of that job, a few seconds later, so a write can still join there.
An index that is built while it has the option keeps every part of its build as a segment of its own, and the steps then join those, up to 16 GB in one step: a `REINDEX`, a repack and a restore copy the option, so take it off before one (`alter index <name> reset (compaction)`). First set `DISPATCH_SEARCH_INDEX_JOINS=writes` for every worker, or take the lease `search-index-compaction` by hand and hold it until the rebuild has ended: a worker with `steps` sets the option again at its next poll, seconds later.

Each process reads every few seconds how many segments each index has. With `DISPATCH_SEARCH_INDEX_JOINS=steps` it steps on an index only where one of its levels has eight or more: a search waits while a step publishes its join, and a join of fewer segments is not worth that wait.
Segments of more than 512 MB are then not joined with each other: each makes a search up to about 1.5 ms slower, and a build of the index anew makes one segment of them (without the option).
The step after a join first gives the old pages back, and searches and saves of that index wait for each 16 MB of them. With `steps`, where the join made a segment of more than 64 MB, it therefore runs in many short steps of a second each, and of five seconds for every eighth of the first 32 and for every 32nd after them (`searchIndexCompaction.step`). Until they have ended, a step is taken only where eight of the smallest segments stand, because a short step cannot end a larger join.
A process takes no step where another one has joined segments since it counted them: it would not know of the old pages of that join, and would give them back at once. It counts again at its next poll.
After pg_textsearch has said that an index has none to join, the process asks it again only once those counts have changed or ten minutes have passed, because on a large index the answer is slow.

One step runs at a time over all the indexes and all the processes, under the lease `search-index-compaction`, which each step takes for its own transaction.
PostgreSQL ends the session of a step that sits idle inside its transaction for 15 seconds, as it does each session of the store (`store.IdleTransactionTimeout`), and a session whose statement still runs is not idle.
So a process that freezes between two statements of a step keeps the lease for about 15 seconds, and one that freezes while a statement runs keeps it until 15 seconds after that statement ends, up to about 20 minutes and 15 seconds in all, and longer by the clean-up of a step that its `statement_timeout` ended.
`pg_stat_activity` shows a running step by its `application_name`, `dispatch-search-index-compaction`.
A write-out between two steps has that name too, and `envoy-dispatch end-search-index-step` leaves it alone and says that there is no step to end.
Add nothing to a step's transaction that writes a row, because the reads that wait for the open transactions of all clients, or count them, pass over a session with that name and that lease (`store.WritingClientBackend`), and the owner repair of the meaning vectors passes over one with that name (`store.MaintenanceBackend`).

A step of more than five seconds logs `dispatch: joined segments of a search index`, with its time and the index's segments at each level before and after it.
A step that its limit cuts off logs a warning, and its join starts again from the beginning.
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

Run a `VACUUM` of `search_items` by hand as `PGOPTIONS='-c statement_timeout=0' psql -c 'vacuum (parallel 0) public.search_items'`.
It can take minutes, and the limit of the server's login for one statement would end it after 30 seconds.
Where a session sets `max_parallel_maintenance_workers` above 0, a `VACUUM` without `PARALLEL 0` starts parallel workers, and pg_textsearch 1.5.1 then keeps the segments whose rows are all dead, so a bm25 index goes on growing.
An automatic `VACUUM` starts no parallel workers.
The table sets `vacuum_index_cleanup = on`, because by default a `VACUUM` skips the indexes where dead rows stand on fewer than 2% of the table's pages.

A join has at most 15 minutes (`store.SearchIndexStepTimeout`), and a step holds a snapshot all that time.
Meanwhile nothing that was deleted or updated after the step began can be vacuumed, so each read and each update of the small busy tables (`issue_facts_cursor`, `backlink_pending`, `check_states_owed`, `search_coverage_deltas`, `dpop_proofs`) passes over the dead rows too, and takes the longer the longer the step runs.
A concurrent build of an index of any table waits for that snapshot, each kind for as long as it may:
- The build of an owed index waits with the longest bound that PostgreSQL takes, almost 25 days ([Background index builds](background-index-builds.md)).
- A small build of a migration run waits no longer than what is left of the run's 30-second budget (`store.SmallIndexBuildBudget`), and is then recorded as owed.
- A meaning graph build waits up to 24 hours for each lock (`meaningGraphLockTimeout`).
- Every other concurrent build gives up after 5 minutes (`pgmigrate.IndexBuildLockTimeout`).

A drop does not wait for it: only a drop of the very index that the step joins waits, for the index's lock, which no look sees.
So the step's process looks every 2 seconds, and cancels the step at its limit, or before it as soon as a session waits for the step's transaction.
The step gives back the pages that it wrote before its transaction ends, and the build waits for that too: after 110 seconds of work it took about a second, and after 625 seconds of work and 10 GB it took 107.
A step that was cancelled before its limit logs `dispatch: a step that joins segments of a search index was cancelled`, does not count towards the two cuts in a row, and starts from the beginning at a later poll.

The limit is measured for a step that writes one segment, which has at most 4,095 MB.
A step takes 8 segments of a level that holds 8, and writes several where they do not fit into one.
That needs 8 segments of more than 512 MB, which is 8 at the fourth place of `bm25_level_counts`.
The clean-up after the cancel of such a step took 88 to 139 seconds, and the search items worker's writes beside it took up to 27 seconds of the 30 that they have.
So before an index comes to 8 there, measure again.

No limit holds for the whole step: the 15 minutes hold for its join, 20 minutes for each of its statements, 40 seconds for each wait for a lock, and 15 seconds for each gap between two statements.

A process that stops leaves its step to PostgreSQL, which goes on with it as with the step of a process that was killed.
The step keeps the lease until it ends, so no other process begins one, and its join stands once it is published.
Each process with the role `worker` looks at each of its polls, about every 5 seconds and up to a minute apart while it cannot list the indexes, whether a session waits for the running step, of whichever process, and cancels it then (`store.EndSearchIndexStepWaitedFor`).
No process cancels a step that is older than 16 minutes (a minute past the limit), its own process included.
The step's `statement_timeout`, at 20 minutes, also counts through the clean-up after a cancel and would end it, so an older step is left to that timeout.
An index build that comes to wait for so old a step waits for up to 4 minutes and the clean-up, or until its own limit.
Nor does a process cancel one of the short steps that `DISPATCH_SEARCH_INDEX_JOINS=steps` takes after a join that made a segment of more than 64 MB: its own limit, of 1 or 5 seconds, ends it anyway, and would end the clean-up after a cancel too.
With `io_method = sync` no step is short, so an index build that waits can cancel a step that gives old pages back, and up to 16 MB of them are then lost to the index until a `REINDEX`.
Where no process with the role `worker` runs, nobody looks: the step ends by itself, or after 20 minutes (its `statement_timeout`, a third longer than the limit) and its clean-up, and an index build waits for that or until its own limit.
A `VACUUM` or an `ANALYZE` of `search_items` waits for a running step to its end, and so does `pg_repack`, which waits for old snapshots by asking for them again and again, where no look can see it.
The script in agent-infra that repacks `search_items` (`legion/search-items-repack.sh`) first takes the lease `search-index-compaction` in shared mode and gives it back once it has ended, so no step begins meanwhile.

To end a step by hand, run `envoy-dispatch end-search-index-step` with the server's `DATABASE_URL`.
It cancels the running step as the processes do, whoever waits for it, and returns once the step has ended.
Do not use `pg_cancel_backend` for that.
After a cancel pg_textsearch gives back the pages that the join wrote, and a second cancel in the middle of that ends it, so the rest of those pages is lost to the index until a `REINDEX`.
A process that finds a build waiting would send that second cancel, because a cancel by hand takes no lease.
`pg_terminate_backend` loses all of the pages at once.
The command and the processes cancel under the lease `search-index-compaction-end`, which the session that cancelled holds until the step has ended (20 minutes at most, also where its process stops or is killed).
Each look of a process has that lease for a moment too, so the command tries for it for about five seconds before it says that another session has cancelled the step already.
Like the processes, the command cancels no short step and none that is older than 16 minutes, and says then that there is no step to end: the older one ends at its `statement_timeout`, after 20 minutes, which would end the clean-up after a cancel too.

Nothing bounds the clean-up after that timeout, and a disk that stands still can keep it from its end.
After 30 minutes each `worker` process logs one WARN line for such a step, `dispatch: a step that joins segments of a search index still runs long after its time limit`, with the `pid` of its session.
First read which index it is, for the `REINDEX` afterwards: `select distinct relation::regclass from pg_locks where locktype = 'relation' and pid = <pid>`.
Then `select pg_terminate_backend(<pid>)` ends the step, and the pages that it has not given back by then are lost to the index until a `REINDEX`.
A step that fails by itself, as at a lock timeout, gives its pages back in the same way, and a process that cancels it in that time ends this too: nothing shows from outside that it is no longer joining.

Before a `REINDEX` by hand of one of these indexes without `CONCURRENTLY`, take both leases in the same session, with `statement_timeout` at 0: `select pg_advisory_lock_shared(1280266064, hashtext('search-index-compaction')), pg_advisory_lock_shared(1280266064, hashtext('search-index-write-out'))`.
In shared mode they keep every step and every write-out away too, and whoever ends a step to make room for them does not wait behind them.
Taking them can wait for a step as long as a join may take, and without them the `REINDEX` waits that long, or for a write-out, and every search and every write of `search_items` waits behind it.

**The notes of rows that an index still holds in its memory.**
Statement triggers on `search_items` note each saved row in `search_items_unwritten`, in the transaction of the save, and the one keyword list scores every noted row by its text.
A row saved before the migration that made them has no note, so that migration moves the sequence `search_items_moved` on, and the first pass of each later worker process with `DISPATCH_SEARCH_KEYWORD_LIST=one` tries to write the indexes out.
Until a pass has written them out, the one keyword list can score such a row too low, as below after a key fill; a held lease, a busy index or an error leaves the write-out to a later pass.
The migration writes no index out itself, because a write-out waits for the searches that read the index, no `lock_timeout` ends that wait, and every write of `search_items` would wait with it.
An update that changes no indexed column and leaves each row on its page gives no index an entry, so it is not noted, though an earlier update of the session that moved rows can get it noted; where one row of the statement moves, all its rows are.
The trigger learns this from PostgreSQL's own counts of the session, so with `track_counts` off it notes every update.
A key fill leaves no note, because its check before each commit refuses a write to any other table, in an earlier release too.
Where a key fill moves rows, the trigger moves the sequence `search_items_moved` on, which that check does not count, and a worker with `DISPATCH_SEARCH_KEYWORD_LIST=one` writes the indexes out at its next pass.
Until then, about five seconds, the one keyword list can score such a row up to one ninth too low.

The processes whose roles include `worker` write every bm25 index of `search_items` out and then clear the notes (`store.WriteOutSearchIndexes`), with `DISPATCH_SEARCH_INDEX_JOINS=writes`, the default, in the job `search index compaction`: before its joins and after each of their steps, at 200 notes or ten minutes after the first, under the lease of the steps.
A step takes up to 15 minutes, and the notes of all saves gather meanwhile.
pg_textsearch ends such a write-out with a join where one is due, unless the index has the option below.
Each statement of a write-out has 4 minutes (`store.searchIndexWriteOutTimeout`), so that join can be cut off, and no process ends it for an index build that waits.
With `steps` the job `search index write-out` (`search.RunSearchIndexWriteOut`) does it beside the steps, at 250 notes, under the lease `search-index-write-out`.
Before each of its passes the job `search index compaction` then sets the option `compaction` to `manual` on each bm25 index that lacks it, under the lease of the steps, so an index that was built anew gets it without a hand. Until then nothing is written out.
Back at `writes` the option stays, and the steps make every join. A person takes it off with `alter index <name> reset (compaction)`.
A server of an earlier release, from `legion-envoy-v74.1.0` on, leaves the option as it is and joins by its steps; an older one takes such an index for another one and builds it again, so reset the option before a roll that far back.
Whoever rebuilds `search_items` with `pg_repack` holds the lease `search-index-compaction` for the whole run, so the option does not change meanwhile: Cloud SQL's pg_repack ends without its exchange where an old index and its new one differ in their options.
Nothing is written out during the rebuild either, and the notes stay: the rows saved since the copy stand in the memory of the new indexes, whose files take the old ones' place at the end.
The worker sees a rebuild by its trigger (`repack%`) on the table together with a session that holds SHARE UPDATE EXCLUSIVE or a stronger lock on it, which pg_repack does from version 1.5.3 on.
pg_repack with `--index` or `--only-indexes` and a `CREATE INDEX CONCURRENTLY` by hand put rows into the memory of a new index and write nothing out, so after one of them run `select bm25_spill_index('<index>')`.
A note can be cleared once no transaction holds the snapshot horizon back to its save, so one transaction that stays open and holds it back keeps the notes of all later saves, and searches score more rows by their text.
The index builder writes a new bm25 index out before it goes on, because a concurrent build puts rows into its memory whose notes can be gone.
Where that write-out fails, or where a build outlives the process that began it, nobody writes the new index out, and until the next write-out the one keyword list can score rows of that index too low: in a worker with `DISPATCH_SEARCH_KEYWORD_LIST=one` the job writes the indexes out normally within about ten minutes of first seeing a note it can clear, or later where a write-out fails and a later poll tries again.

While no worker runs, nobody clears a note, and each search of the one keyword list scores every noted row by its text.
It misses no row for that and gives no wrong score, but it gets slower as notes gather; saves of one item keep one note.
After an hour without a worker, a search for one word takes about 0.5 s at the middle rate of saves (about 2,300 notes) and about 1 s at the busiest (about 6,100 notes), and one for two words about 0.7 s and 1.4 s.
These times are of made-up rows on a build machine, read off a straight line between measured counts of notes.
The lists of each kind read no note, so a server without `DISPATCH_SEARCH_KEYWORD_LIST=one` keeps its speed.
Do not let the count of notes choose between the two ways: it counts rows that the reader may not see, so hidden rows would then change what a search answers.

The job `search index report` (`search.RunSearchIndexReport`), in each process whose roles include `worker` and with no lease, writes every five minutes what makes searches slow or late without an error: a line `dispatch: segments of a search index` for each index, one for the notes, one for the search items queue, and then `dispatch: segments of the search indexes reported`.
`small` counts the segments on the three lowest levels, and is a warning once each report that could read found more than 100 for 20 minutes: the joins do not keep up, or nobody makes any.
Each process counts for itself, and a release often ends a worker after little more than half an hour, so a longer time would leave some workers that can never warn.
At ten times production's usual saves an index had at most 84 of them, and fewer than 20 again 40 seconds later.
Beside a join of several gigabytes, which takes minutes, several hundred can gather without a fault, so the first sight of 100 is no warning.
At 1.48 million characters saved in a second an index gets 10 to 16 more a minute while a large join is open, so a join of more than about ten minutes passes 100.
Levels are no sizes: after a build of an index its large segments stand on the lowest level until eight are there, and count as `small` until their first join.
Each index is written out by itself, and one that fails gets no segment.
The others do, and every note stays where an index of the texts failed.
So the notes have a count of their own, a warning above 2,000 in two reports in a row with `DISPATCH_SEARCH_KEYWORD_LIST=one`.
It counts every note up to 5,000 (`store.SearchItemsUnwrittenRows`), since a search scores the row of a note too that an open transaction keeps from being cleared.
The queue has no column of time, so the report remembers the smallest id that names no text file (`store.SearchItemsQueueHead`), and `stands=true` says that the next round found the same one: the worker takes that row first, and has not.
`large` counts the segments on the fourth level or above, and above 100 in an index the report writes the warning `dispatch: too many large segments of a search index`.
The joins do not bring their number down for good: a new segment has at most 4,095 MB, so an index with much more than 20 GB always has six or more.
A join also writes a large segment anew once half of its texts or more are dead, which makes it smaller and leaves it on its level.
So that warning asks a person to build the index anew.
An operator's alerts read these lines, so change the alerts before you change the words or the fields ([the operator's page](../../../../../docs/site/src/content/docs/dispatch/server/search.md)).

**The count of the texts' lengths.**
The job `search item lengths` counts how many items of each kind `search_items` holds and how many words their texts have, and writes one row for each kind to `search_item_lengths` (`store.CountSearchItemLengths`).
It runs in a worker with `DISPATCH_SEARCH_KEYWORD_MEAN=live` alone, one process at a time, and only the one keyword list of a server with that setting reads the table.
[The search guide](https://github.com/cybermonklabs/legion/blob/main/docs/site/src/content/docs/dispatch/server/search.md) says what the list takes from it and how to compare the count with the index's own mean.
The count takes no lock that a write waits for, and no trigger keeps it, so a save of an item does nothing for it.
It sums the stored lengths of the long texts (`search_items_bm25_terms`), and of the texts without one, which are the short ones, it reads a sample of 4,000 to 8,000 of each kind.
On 1.38 million and on 13.8 million made-up rows, 21 samples of 4,000 each put the mean at most 1.2% off for all kinds together and 3.9% for one kind. At the median a count took 1.4 s and 5.9 s.
Between two counts the job waits for a minute, or for 20 times what the last one took.
Files that are written one after the other at full speed move the mean by less than 3% in a minute, so it stays within about 5%.
After one deletion of a large part of the rows it can be further off, until the next count.
A count that fails is logged as `dispatch: counting the lengths of the search items failed; …`, and the last one holds for an hour (`store.SearchItemLengthsKept`).
To turn `live` on, set it for the `worker` role first, and for the other roles after its first count. To turn it off, set the `worker` role last.

**An index whose definition changes keeps its name.**
A search of this release or the one before reads an index by its name and reads around a name it finds missing, so the builder makes the new index as `<name>_next` while the old one serves, and swaps the names in one transaction.
The drop of the old index runs under `store.SearchIndexLockKey`, because a `DROP INDEX CONCURRENTLY` that queues behind another process's build of the table ends that build with "deadlock detected" ([Retired indexes](#retired-indexes)).
Between the new `bm25` index's build and the swap's commit two valid `bm25` indexes stand on one column, and pg_textsearch refuses a read whose planner chose the other one (SQLSTATE 42809).
So put nothing that can defer between that build, the swap and the drop: the builder takes the keys and reads the other builds before the first of them, and where it finds `<name>_next` already built, it swaps the names before it takes a key.
Two cases can still refuse a read for longer, so check them before you change a `bm25` definition.
The swap does not end the refusal where the replaced index has a narrower predicate than the new one, so a drop of `<name>_old` that defers, or that gives way to a migration of the table, prolongs it.
A swap waits for a later pass where an earlier index of the list defers.

**An index on an expression needs an `ANALYZE` of its own.**
PostgreSQL keeps the statistics of an expression with the index, so a new index has none, whatever its definition, and the planner guesses that each value holds 0.5% of the rows.
The builder runs `ANALYZE` on `search_items` while an index on an expression has no statistics: before it swaps the names, and at the end of each pass for an index that an earlier release left without them.
It passes over the `bm25` indexes: no search compares the value of their expression, and an `ANALYZE` before their swap would prolong the refusal above.

**A search word count that is too high logs nothing.**
A `relists` above 0 in `search_word_projects` says that a statement once found a count below zero, which a write made without the triggers causes; nothing resets it, so only its growth is news.
`envoy-dispatch recount-search-words <KEY>` lists one project for a recount by hand.
Before a release that reads the counts for the first time, and after a restore or a repair by hand, run this query, which answers one row for each count that differs from its rows in a project off the list, and recount each project it names:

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

### Merging two tables

Two tables that hold the same stored values become one over three releases.
The shorter way for an old place ([Rolling releases](#rolling-releases)) does not fit here: the build of the first release still reaches old, through the triggers and the function of step 6.
Only the main form, with triggers on both tables, was run through its three releases.
[A new table that gets no trigger](#a-new-table-that-gets-no-trigger) and [a large old table](#a-large-old-table) were not run through their three releases.
In every form, a test of the merge makes each kind of write that a build makes to the table, and each delete and each change of a parent's key, in each of the three releases and from each build that can still run, one build after the other on the same row.
After each one it checks that every such build reads the whole row as all the writes so far left it.
Below, "old" is the table that goes, "new" is the one that stays, and two builds can write at each step.
If another table stores the number that old gives its own rows, with a foreign key, without one, or inside a JSON value, the two tables do not merge by any form of this guide: new can give a row another number, and the stored one then names another row, with no error.
The same holds where the rows of old name each other by that number.
Triggers keep the two tables equal, and never the program, so the new build has one way to write from the first release on.
Every write, and every delete of a parent row, takes the row in old first and the row in new after it, so two builds do not wait for each other, but for the saves that step 7 names.

**In the first release, the new build reads and writes new alone.**
New has each foreign key that old has, with the same actions on a delete and on an update of the key, and each default that a column of old has.
Without the default, step 5 writes null into old for a column that the save does not name, and both tables lose the value with no error.
No build changes the key of an item by itself: only the `on update cascade` of a parent may.
A table whose builds change it does not merge by this guide, because the triggers do not see such a change, and from the second release on that of an older build is lost with no error.
The migration of this release takes these steps in one transaction and in this order:

1. Lock both tables, and each parent table that the migration touches, in `share row exclusive` mode with `nowait` ([The locks of a merge](#the-locks-of-a-merge)).
   Writers wait until the commit.

2. Copy the values from old to new.
   For each pair that differs, the header of the migration names the rule that decides, and both tables get the value that it picks.
   Otherwise an older build reads the other value from old, and its next save writes it over the one in new.
   Then give old each item of its kind that only new has: an item with a row in new alone makes the function of step 6 fail, and with it each later write of that item.
   If old cannot hold an item of its own kind, such tables do not merge by this guide.
   For items of another kind, see "New can hold rows of a kind that old never had" below.
   If old numbers its own rows, new numbers them again in the same order, and a column of new keeps old's number until the third release: the triggers and the comparisons match rows by that column.

3. Compare the two tables in both directions.
   Raise an exception if a row is missing or a value differs, unless a rule in the header covers it or the owner of the deployment accepted the loss.
   No rule covers an item of old's kind that old lacks.

4. Make a trigger on each table, `after insert or update of <value columns> or delete`, that makes the same change in the other one.
   It does nothing if the other one has the change already.
   Its name sorts before the name of each other `after` trigger of its table: PostgreSQL runs them by name, and where another one changed the row first, this one would write the row as it was before that change over it, in both tables.
   For an update, it first updates the row in the other table, and inserts only if there is none.
   An insert runs the `before insert` triggers of that table also where it meets a stored row, and one of them can lock a parent, as the stamp of the project keys does (`zz_row_security_stamp`).
   The plain update of an older build, which nobody can change, holds the row in old by then, and deadlocks with a move or a delete of that parent.
   The value columns are all columns but the project keys and the key of the item, by which the triggers match the rows.
   PostgreSQL looks only at the columns that a statement names: where a `before` trigger of the table sets a value column, name also the columns whose update makes it do that.

5. Make a trigger on new, before insert, that first locks the row in old or makes it, and never updates it:

   ```sql
   for i in 1..100 loop
     perform from <old> where <key> = new.<key> for update;
     exit when found;
     insert into <old> (…) values (…) on conflict (<key>) do nothing;
     if found then
       select * into made from <old> where <key> = new.<key>;
       new.<filled column> := made.<filled column>;
       exit;
     end if;
     if i = 100 then raise exception 'the row % comes and goes', new.<key>; end if;
   end loop;
   ```

   `made` has the type of a row of old, and the function takes from it each value column that a trigger of old sets at an insert.
   It reads the row again for that, because `returning` gives the row as it was before the `after` triggers.
   Such a trigger fills the row in old alone: without the copy, the row in new has no value there, and step 4 writes that over the value in old with no error.

   The key is the one that the save names in its own `on conflict`.
   A table can have several unique keys, such as an id and a post with its attempt: by the id, a second save of the same item with a new id fails on old.
   With `on conflict … do update`, step 4 writes the row a second time in the same transaction, and PostgreSQL then checks its foreign keys again: the save waits for the parent row while a delete of that parent waits for the save.
   While the trigger runs, a setting of the transaction tells the trigger of step 4 on old to do nothing.

6. Make a function that the new build asks before each write whether the item exists.
   It locks the row in old, `for update`, and answers yes.
   If old has no row, it looks at new: it answers no if new has none either, and starts again if new has one, because that row appeared a moment ago.
   After 100 tries it raises an exception, because the two tables differ.

7. Make a trigger on each parent of the two tables whose delete changes their rows, `before delete` for each row, that locks those rows in old, `for update` and in the order of the older build.
   Where a foreign key has `on update cascade`, it is `before delete or update of <key>`: otherwise a change of the parent's key deadlocks with a save.
   In its function, `old.` is the row of the parent:

   ```sql
   perform from <old> where <its parent column> = old.<key> order by <the order of the older build> for update;
   if tg_op = 'UPDATE' then return new; end if;
   return old;
   ```

   It only locks: if it deleted the rows, a trigger of old that changes the parent would make the delete of that parent fail.
   For a parent that only new has, it finds the rows of old through new.
   PostgreSQL runs the actions of the foreign keys after it, in the order of the names of their triggers, which end in numbers that it gives out itself.
   So without this step the delete can take new before old, and deadlock with a save.
   Making the trigger locks the parent in `share row exclusive` mode: for a busy parent, such as `issues` or `comments`, it is a migration of its own, before this one.
   A save that needs the parent again after it holds a row still deadlocks with the delete of that parent, as it does without a merge: one that writes a row twice, deletes a row and inserts it again, or adds another row of the same parent.
   Where a trigger of old sets a value column at an update, a save of the new build writes its row twice, because step 4 brings that value back to new.
   Such a save locks the parent `for key share` before it asks the function of step 6, and saves nothing if the parent is gone.
   So does each save that inserts, an upsert too, where a trigger of the table locks the parent at an insert, as `zz_row_security_stamp` does.
   Without that lock, the save holds the row in old when the trigger asks for the parent, while a move or a delete of that parent holds the parent and waits for the row.

The functions of steps 4 to 7 run as their owner ([Background index builds](#background-index-builds), "A trigger function that keeps something for everybody runs as its owner").
Otherwise they miss each row that a row policy hides from the writer, and the tables differ or the builds deadlock.
By that rule `PUBLIC` may not execute them, and the new build calls the function of step 6 itself, so the migration grants `execute` on that one to `dispatch_app`.

Steps 4 to 6 come after the comparison.
A trigger that exists before the copy writes a wrong copy back over the true value, and the comparison then finds no difference.

Each write of the new build goes in this order:

1. Lock the parent, if step 7 asks it of this save.
   Then take each lock that the older build takes, in its order, and ask the function of step 6 where that build first locks or writes the row in old.
   A save that also adds a row with a foreign key to the item asks before that insert, which locks the item `for key share`: two such saves that ask after it wait for each other.

2. If the answer is no, only insert, with the save's own `on conflict`, and with a count as in point 4.
   Another session can make the same item after the answer, and the trigger of step 5 locks the row in old before the insert meets that item in new.
   An update, a delete or a lock has no such trigger: it would meet the row that appeared a moment ago, and take new before old.

3. If the answer is yes, lock the row in new, `for update`, before the program reads a value from it.
   Read values from new alone, and write new alone.

4. If the answer is yes, write so that a missing row is made too: `insert … on conflict … do update`, and never an update alone.
   From the second release on the function always answers yes, also for a new item, and the build of the first release still runs then: an update alone would change no row, give no error and lose the value.
   The insert names every column that a new row needs, because PostgreSQL checks them also where the row exists.
   It gives a value to each column that a trigger of old sets at an insert and that the `do update` takes from `excluded`: where old has the row, that trigger does not run, and the save would write an empty value over the stored one.
   A value that depends on the stored one, such as a count, comes from the row that the insert meets: `do update set <count> = <new>.<count> + 1`.
   Where new has no row yet, point 3 locks nothing, and two sessions that each compute the value before they insert keep one of the two.

**New can hold rows of a kind that old never had.**
They stay in new alone, if one condition on new tells them apart and no write changes its answer for a row, for example because the condition reads a column of the key.
The header of the migration names the condition.
Each comparison, and each trigger and function of steps 4 to 7, the trigger on old too, leaves exactly these rows out, and the new build does not ask the function of step 6 for them.
Every other row follows all steps.
Each function, view, row policy and query that reads or writes new in place of old has the condition too, and so does each statement of the new build that means the rows of old's kind alone.
Without it, a sum counts the rows that old never had, and a delete takes them away with no error.
An insert sets the kind.
Where the key of old alone is not unique in new, a foreign key that moves to new names the kind too, in a column of its own, `not null` and with the kind of old as its default.
The build of the first release does not fill that column, and PostgreSQL does not check a foreign key that has a null in it.
The trigger of step 4 also runs on a delete, where a `when` cannot read `new`, so the condition goes into its function:

```sql
if (case when tg_op = 'DELETE' then old.kind else new.kind end) is distinct from '<the kind of old>' then return null; end if;
```

Without the parentheses, plpgsql ends the `if` at the first `then`.
With `<>`, a row whose kind is null counts as one of old's, and its delete takes a row of old away.

This form is tested for a table whose own triggers do only this: set values of the row that is written, before or after an insert or before an update, add a row to another table after an insert, or stamp the project keys and lock the parent for it.
A table with any other trigger merges by it only after its own triggers have run through the three releases in a test.
One that changes other rows of old leaves new behind, one that stands on both tables and adds something, such as a count on the parent, runs twice for one row, and one on `update of` a single column runs for every change, because step 4 names every value column.
A table whose rows name each other with a key that has no action does not merge by it: step 4 deletes the rows one by one, and a delete of all of them fails on the same key of new.

Some tables need more:

- If old numbers its own rows, both builds hold one lock while they add a row, for example on the node that it is about.
  Otherwise two rows that come at the same time can get one order in old and the other in new.

- If several rows of old fall on one row of new, the function locks all of them, in the order of the older build, and each trigger changes only the columns that come from its own table.

- If old is so large that the copy or the comparison would hold writers for seconds, do both in batches ([A large old table](#a-large-old-table)).

- If a trigger on new would cost too much, because new is large and always written, take the form with one trigger ([A new table that gets no trigger](#a-new-table-that-gets-no-trigger)).

**One lock can stand in place of steps 5 and 6.**
Each of the two tables gets a trigger `before insert or update or delete` for each statement, which takes one advisory lock until the end of the transaction.
The first write of a transaction then waits for every other writer before it locks a row, in the older build too, and the new build calls no function first.
Take this form only if all of this holds:

- The tables get few writes, in short transactions, because every writer waits for every other one.

- No transaction locks a row of these tables with a read, such as `for update`, before its first write to them.

- No foreign key deletes or changes a row of these tables when its parent goes.
  Such a delete holds the parent and waits for the advisory lock, while a save holds that lock and waits for the parent.

- Each transaction that takes another lock as well takes the two in the same order, and a test keeps that order true.

- No trigger of these tables locks a parent at an insert, as `zz_row_security_stamp` does on many tables that have a project key.
  Such a save takes the one lock and then the parent, while a move holds the parent and waits for the one lock.

The second release drops these two triggers with those of step 4, because every build then writes new alone: on new, such a trigger would go on making each writer wait for every other one.

Two rules come from the project keys of the rows, which Dispatch itself changes in both tables when an item moves to another project:

- Each trigger that fires on an update names the value columns, in the first release and in the second, but for the trigger that takes the one lock.
  A move has to take that lock too: without it, the move changes both tables while a save holds the lock, and the two deadlock.
  A trigger on old that refuses every update also refuses the new keys, and with them the move.
  The key fill stops at a trigger before an update of each row that names no columns, unless it knows the trigger (`triggersBeforeKeys` in `key_fill_guard.go`).

- Old and new each have a `LockOrder` in `RowSecurityClasses`, in the order in which every other write takes them: in this form, old has the smaller one.
  A move changes the tables in that order, and then the tables without one by name, so otherwise it can take new before old and deadlock with the other writes.
  Several old tables get the order in which the older build takes them.

**The second release comes once production cannot go back to a build that reads old.**
The oldest build that it may go back to is `ROLLBACK_FLOOR_COMMIT` in [`dispatch-build-pins.txt`](../../../scripts/dispatch-build-pins.txt).
Before it, search all functions, views and row policies of the database for old's name, and point each one to new, but for those of the merge itself and the functions of old's own triggers, which go to new with their triggers.
A function that writes old fails from this release on, because old refuses the write, and so does the act that called it.
One that only reads old gives values that have fallen behind, and in the third release such a view or policy stops the drop of old, and such a function fails after it.
A function that now writes new follows the order of a write in the first release, because the triggers of steps 4 and 5 still stand: with an update or a delete alone it takes new before old, and deadlocks.
Where new holds rows of a kind that old never had, each one that now names new gets the condition that leaves them out.
Its migration drops triggers of old and new, each foreign key that names old, and each foreign key of old that is `no action` or `restrict` on a delete, or on an update of a parent's key that a build changes.
So it first locks these two, each table with a key that names old, and the parent of each key of old that goes, in `access exclusive` mode ([The locks of a merge](#the-locks-of-a-merge)).
Old keeps each row that a build deletes from now on, so with such a key the later delete of its parent, or the change of its key, fails.
The same key of new still refuses both while the parent has an item.
It compares the tables for the last time and moves each foreign key that names old to new.
It also moves each other trigger of old that new does not have yet, with its function pointed to new and with a condition for the rows of old where new holds rows of another kind: nothing writes old any more, so on old the trigger would never run again, and no error would say so.
List these triggers from `pg_trigger` (`not tgisinternal`), because the function of a trigger often does not name its own table.
Until then they stay on old alone: the trigger of step 4 runs them there, and on both tables they would run twice.
It replaces the function of step 6 with one that always answers yes, drops the triggers of steps 4 and 5 on both tables, and puts two triggers on old that refuse every insert, every update of a value and every delete:

```sql
create trigger <name> before insert or update of <value columns> on <old>
  for each statement execute function <refuse>();
create trigger <name>_delete before delete on <old>
  for each statement when (pg_trigger_depth() = 0) execute function <refuse>();
```

They run for each statement, because a trigger for each row does not run where old has no such row, and the write would be lost in silence.
A trigger of steps 4 and 5 that stays on new writes old, which refuses it, and each save of the new build fails.

Old keeps its other foreign keys and the triggers of step 7 until the third release, because dropping a foreign key alone stops the reads of its parent.
The condition of the second trigger lets the action of such a key pass when a parent row goes, and without it that delete would fail.
It also passes a delete that another table's trigger makes, which the search for old's name in the functions finds.
If a foreign key of old has `on delete set null` or `on update cascade`, the update of its column moves into the second trigger.

Where old still takes a column, such as a mark of owed work, and this release drops a key of old with `on update cascade`, the table does not merge by this guide: the mark would stay at the former key of the parent.

If old still takes one column, such as a mark of owed work, the first trigger is too strict: PostgreSQL runs a statement trigger `before insert` also for an insert with `on conflict` that only updates a row.
Then two triggers take its place, which let each mark through and refuse each value:

```sql
create trigger <name> before update of <value columns> on <old>
  for each statement execute function <refuse>();
create trigger <name>_insert before insert on <old>
  for each row when (new.<value> is not null) execute function <refuse>();
```

Where a value column has a default, the condition compares with the default, because the insert of a mark has it too.

From then on old falls behind, so the build of the first release must not ask it any more, and a process of an older build that still runs gets an error instead of losing its write.
The build of the second release asks the function of step 6 no more, and touches old only where a move changes the project keys.
It still locks the row in new before it reads a value from it, because the build of the first release runs beside it.

**The third release comes once production cannot go back to a build that reads or writes old, or that asks the function of step 6.**
A build that only names old in a list, such as `RowSecurityClasses`, does no harm, unless the key fill walks old ([Rolling releases](#rolling-releases), "A migration drops a table that the key fill walks only while").
Before it, no function of the database asks the function of step 6 any more.
This release first ends each trigger of step 7, also the one on a parent that only new has: without old, its function would make each delete of that parent fail.
To end it, a migration of its own gives its function the body of step 7 without the `perform`, which takes no lock on the parent, and a later one can drop the trigger:

```sql
if tg_op = 'UPDATE' then return new; end if;
return old;
```

With `begin end` alone each delete of a parent row fails, and with `return null` it deletes nothing and gives no error.
In one migration with the drop of old, a delete of the parent at that moment still runs the old body, and fails once old is gone.
Only where the drop locks the parent anyway can its migration drop the trigger first.
The next migration drops old with its foreign keys, the function of step 6, and the column with old's number ([The locks of a merge](#the-locks-of-a-merge)).
It compares nothing, because old has fallen behind since the second release.

**Race the writes of your own tables in this form before you build it.**
Let a dozen connections of both builds write the same few items at once, some that have a row and some that have none yet.
Each build writes as an upsert, as a read with a write after it, as a delete, and as a delete with an insert after it in one transaction, and some transactions delete a parent row, or change its key where a foreign key has `on update cascade`.
The tables of the race have each trigger that the real ones have, the stamp of the project keys among them: a trigger that locks a parent changes which saves deadlock.
Each writer locks the parent first where step 7 says so.
At the end both tables hold what the last write of each item left, and each added one counts.
Without the trigger of step 5 or of step 7, without the lock on the row in old, or with an update or a delete where old has no row, the builds deadlock.
Without the lock on the row in new, writes are lost.
PostgreSQL finds a deadlock only after a second, and other writes wait behind it, so far fewer writes than usual are a fault too.
Under constant moves of one parent, about one write in 7,000 still ends as a deadlock and has to run again: a move that changed the parent in between makes the stamp wait for it.
That is no fault of your form, but many more are.
`for share` on the parent is no repair: two saves can hold it at once, and then wait for each other when each updates that parent.
With triggers that ignore a delete, the function of step 6 finds that the tables differ.
Then, in each release, write an item that has no row yet, delete a parent row that has items and one whose items are deleted already, move an item that has a row in old to another project, and read both tables after it, with each value that a trigger sets.

**Values that a trigger cannot keep equal, such as the text of a document, move in one cutover.**
The migration moves and compares the values, and the database refuses every later write of an older build to the old place.
Production cannot go back to such a build, so the owner of the deployment agrees before anybody builds the cutover.

#### A new table that gets no trigger

`graph_tuples` is large and gets writes of every kind all the time.
A trigger there runs on each of them, and adding it takes a lock that stops those writes.
Without it, one trigger on old works in one direction, and the releases are these:

| Release | The new build writes | It reads | The trigger on old |
| --- | --- | --- | --- |
| 1, with the copy and the comparison | old alone | new alone | writes new at the commit, for both builds |
| 2, once production cannot go back to a build that reads old | new alone | new alone | stays, for a build of the first release that still runs |
| 3, once production cannot go back to a build that writes old | new alone | new alone | goes with the table |

- For an update, the trigger first updates the row in new, and inserts only if there is none, for the reason in step 4 of the first release.

- The trigger compares the times of the two records, and the later one wins.
  Otherwise a late write of the older build takes a newer value away.

- Each act writes a row in old, the opposite act too: an unfollow writes a row that says "no".
  If it only deleted a row, no trigger would end what a build of the second release wrote.

- This form is only for a table in which each act saves the whole row with an upsert.
  Old falls behind in the second release, so a save of a part, or an update alone, by a build of the first release that still runs would take a newer value away or find no row, with no error.

- New has the value only from the commit on.
  A program that reads it again in the same transaction first runs `set constraints <trigger> immediate`.

- Each function, view and row policy of the database that reads old reads new before the second release, because old falls behind from then on.
  Each function that writes old writes new only with the second release, because no trigger brings an earlier write from new to old.

- A foreign key of new with no action on a delete is `deferrable initially deferred`, because a build that deletes a row and then its parent deletes the row in new only at the commit.
  So is each foreign key of another table that names new: a build of the first release that saves an item and a row that names it in one transaction writes the item to new only at the commit.

- Before the second release, a migration drops each foreign key of old that the second release of the main form drops: no trigger brings a delete in new back to old.
  A table whose key of that kind has `on update cascade` does not merge by this form: a change of the parent's key would then reach new alone, while a build still writes old.

- The other triggers of old do not run for a save of the second release, and no error says so.
  The new build does their work itself, or the second release moves them to new with a condition for the rows of old, at a part of the cost that this form saves.
  Moved, they run once for a write of the first release's build too, which the trigger on old brings to new, and on both tables they would run twice for it.

#### A large old table

Steps 2 and 3 of the first release hold both tables while they copy and compare.
Where a write would wait for seconds, use this order instead, and only for a new table that the release itself makes: where new has rows of its own, the early trigger can write a value of old over a truer one.
Only the trigger from new to old waits for the comparison, because only that one can write a wrong copy back over the true value.

1. A short migration makes new and puts the trigger on old, `after insert or update of <value columns> or delete`.
   For an update, it only updates the row in new, and does nothing if there is none.
   The pass brings that row later with its newest value, because it locks the row in old before it reads it.
   An insert here would lock the parent while the row in old is held, and deadlock with a move (step 4 of the first release).
   Its name sorts first, as in step 4 of the first release.
   It names the columns, because on every update it would also run when the key fill writes keys, and the fill stops where a trigger writes another table.

2. A release pass (`cmd/dispatch/release_passes.go`) copies in batches, in the order of the key, each batch in its own transaction.
   If an `on update cascade` can change that key, the order takes a key that no parent changes: a row that moves behind the pass is never copied, and the comparison stops the release.
   It first takes the lock that each save of these rows takes, such as `refs.LockItemOwner` or `lockArtifactOwner` of package `docs`, and locks `for key share` each parent that a trigger of new locks at an insert: otherwise a save of several rows, or a move, can deadlock with the batch.
   Then it locks the rows of the batch in old, `for share`, and inserts with `on conflict do nothing`: otherwise a row that somebody deletes meanwhile comes back in new.

3. The pass compares in batches, without a lock.
   One statement reads the same keys in both tables, so both are of one moment, and it looks for rows that only old has, rows that only new has, and values that differ.
   It does not use the function of the trigger, and a difference stops the release.

4. The last transaction of the pass locks new, and adds the trigger from new to old with steps 5 and 6 of the first release.
   The triggers of step 7 stand before it.

5. No process of the new build answers before the pass is done.
   Until then only the older build writes, and it writes old.

The pass writes down how far it came, so it can stop and go on at any batch, and that record goes with the third release.
If the trigger on old marks rows in that record, the migration makes the record before the trigger: otherwise the trigger fails inside somebody's save.

#### A view with the old name

The old name can become a view on new.
Then the values have one place from that moment on, nothing keeps two places equal, and no release refuses a write.
Take this form only if all of this holds, and test it with the previous release and with the build that production can go back to:

- New can hold each row of old, and an older build reads old by no `ctid` or `xmin`, copies nothing into it with `COPY`, and does not lock the whole table.

- The view is a plain one on one table, with a condition that shows only the rows of old, if an older build writes with `on conflict`.
  Through an `instead of` trigger PostgreSQL finds no unique index for that.
  Such a build names columns in its `on conflict` and not a constraint, because a view has none.
  New has a unique index on these columns alone: PostgreSQL takes none that is partial or holds the kind too.

- The older build's reads through the view stay fast at the size of production.
  Where the view and the read both name the kind, PostgreSQL counts that condition twice, expects far too few rows and can leave the index out.
  `where coalesce(kind in (…), false)` in the view keeps the condition out of its estimate, which makes some reads faster and others slower, so measure each.
  Otherwise the oldest build that will read through the view gets a new form of the slow read.

- The view has `security_invoker`, and each role that reads the old name has the right to every column that the view names.
  One missing right closes the whole view to the role.

- The defaults of the columns are the same.
  A number that new gives by itself has no default in the view, so that the sequence of new numbers the row.

- No key fill writes old after the change, because the fill finds its rows by `ctid`.
  The migration refuses unless every step of the fill is done, because an open step of another table can write keys into old too, or the fill has never started, which it asks as [Rolling releases](#rolling-releases) says.
  In the second case it also takes old out of the fill.
  It does not ask for a paused fill, because a new database runs every migration with the fill not paused.
  The row of old stays in `key_fills` with its `done_at`, because an older build adds a missing row again at each start (`NameKeyFillSteps`), and nobody starts the step of old again while such a build can run.
  The view shows the key columns under their old names, because the fill of an older build can count the rows of old after a later step (`countAfterTheLastSource`).
  A test that starts an older build on a new database pauses the fill before that build starts, as production does, because a step that the older build opens makes the migration refuse.

- The foreign keys and indexes of old stand on new before the change.
  Its triggers come to new in the migration that makes the view, each with a condition for the rows of old: earlier, each write that a trigger or the pass copies would run them twice.
  Each foreign key, view and row policy that names old names new before the migration drops old, because each of them stops the drop.
  A job outside this repository that builds an index on old stops at a view, so it goes first.

An empty table moves in one migration, which copies, compares, drops and makes the view.
A table with rows takes these steps:

1. A trigger copies each new write of old into new, and a pass copies the older rows and compares them, as for [a large old table](#a-large-old-table).
   The limit there to a new table that the release itself makes does not apply if only this trigger and the pass write rows of old into new until the view comes.
   The comparison then leaves out the rows of another kind.
   The pass does nothing once the old name is a view: a build that production goes back to runs its passes again, and would copy each row a second time.

2. Each transaction that was open when the last copied row was committed ends before the view comes, because it would read none of the copied rows and get no error.
   The pass waits for them after its comparison and finds them in `pg_locks` (`virtualxid`, `ExclusiveLock`), which every login can read; `pg_stat_activity` hides the start of other logins' transactions.
   A merge without a pass waits for them in a migration of its own, before the one of step 3.

3. One migration for each table refuses unless the pass has finished or old has no row, as in a new database, where every migration runs before the pass.
   It locks old, new and each parent ([The locks of a merge](#the-locks-of-a-merge)), compares what can change, drops old and makes the view.

4. The view goes once no older build, no job of the deployment and no login that reads through `dispatch_reader` names it.

#### The locks of a merge

A change to a foreign key locks its parent table too.
Each parent that a migration touches therefore belongs in the locks at its start, in the mode of this table:

| The migration | Lock on the parent |
| --- | --- |
| adds a foreign key, also one that is `not valid` | `share row exclusive` |
| makes a trigger on the parent | `share row exclusive` |
| drops a foreign key, or a table that has one | `access exclusive` |
| drops a trigger of the parent, or of another table that stays | `access exclusive` on that table |
| changes a row policy | `access exclusive` on the table that has it |
| gives the function of a trigger a new body | none |

Without it, the migration waits for the parent while it holds the other tables, and deadlocks with a request that took the parent first.
With `nowait`, the migration fails at once, and the runner tries it again.

`access exclusive` on a table of `busy_tables.txt` needs another form, because such a table seldom has a moment without readers and the runner gives up after a few minutes ([Rolling releases](#rolling-releases), "A migration that stops the reads of a table in `busy_tables.txt`").
The migration waits for the busy table alone, for at most 500 ms and while it holds nothing, and then takes each table that it drops with `nowait`, in the form shown there.
It locks no other table that stays, so the column with old's number goes in a migration of its own.
A migration that drops only a trigger of a busy table locks that table alone.
A migration that only drops a foreign key of old waits for that busy parent alone and takes old with `nowait`, and it is a case of its own for `migration_lock_forms_test.go`, because old stays.
It belongs to the second release for a key that this release takes from old, in a file just before its main migration: while a build that reads old still runs, a change of the parent's key by `on update cascade` would reach new alone.
If old has foreign keys to several tables and one of them is busy, all others but one go in the third release, before the migration that drops old, and the one that stays until then is a busy one.

The main form has no order for the second release where old, new or a table with a key that names old is itself in `busy_tables.txt`, or where its last comparison would hold the tables for seconds.
That migration stops the reads of each of them, and they stay, so `migration_lock_forms_test.go` refuses it for a busy one.
The change that merges such a table brings its own order, with a test.

Run `analyze` only on a table that got rows.
On an empty table it records that there are none, and PostgreSQL can then leave out the index that a query needs, also once rows come.

## Row security

On a route that sets `OnRequestPool`, what the handler reads and writes for its caller runs on the server's request pool (`OpenRequestStore`, `Deps.Requests`).
A live socket reads content there for a reader who does not see every row.
In the events view those reads are the events of a page with what the server adds to them (`ReadEventRowsFor`), which of them the reader may see (`hiddenEvents`) and what they name (`ReadEventNames`).
In the two Legion views they are the rows of a build: of a project's board (`ReadLegionBoard`) and of an issue's Legion part (`ReadLegionIssue`).
Both functions take the pool from their caller, and a route gives them the system pool.
A page's events are read in one transaction, whose viewer is fixed (`WithViewer`), and so is each snapshot of a Legion view.
Whom the `thread_logins` of a page may name, the events that the server reads, which events the reader may see and what the events name are read by other statements.
Positions, counts and the check for a gap stay on the system pool, because a hidden row is no gap.
A question whose answer turns round when a row is hidden stays with the owner too: on the system pool, or in the reader's transaction under an owner rule (`OwnerReadsAskOpenings`, `OwnerCountsAskMentions`, `OwnerReadsPostMarks`, `OwnerFiltersIssueKeys`, `OwnerCountsIssueRuns`, `OwnerJudgesChecks`).
An issue's priority is such a question, because it can come from a hidden issue above: on the request pool the board reads it once more as the owner (`resolvePriorities`), and leaves out whose it is.
Where row security is on or a person is limited, the pool's statements run in the database role of requests, which the policies hold.
In every other state they run as the tables' owner, since this build is of step 1 (`buildStep`).
Every other statement runs on the system pool as the login that owns the tables, and the server's own access checks decide what an answer shows.
The document socket (`/ws/doc/{room}`) reads nothing on the request pool.
Its text is loaded once for all sockets of the document, and each of its other reads decides who may open or write the document, or gives a fact that is the same for every socket.
The check of an open document runs as the owner, so its statement holds the whole rule: it reads the access of the socket's credential and judges the document by it (`socketProjectAccessSQL`).

Two functions give a rule a fact about a row that the reader may not see: `dispatch_conversation_first`, which post began a direct conversation, and `dispatch_session_of_another`, whether a session belongs to another person than the named one.
A rule that read those tables itself would take a hidden post for the end of the conversation, and a hidden person for none.
`access.SessionOfAnotherPersonSQL` calls the second, and each later route that asks whose a session is asks there.
The build before release 1 calls the first; release 1 does not, since each answer in a direct conversation names the first post itself (`comments.reply_to`).

The two pools divide the shared pool (`DISPATCH_POOL_SIZE_SHARED`, less `IndexBuildConnections` where the roles include `worker`), so the request pool adds no connection to a process.
`divideShared` gives the request pool 4 connections where the roles include `api` or `rooms`, fewer in a shared pool of less than 7, and 2 in any other process, and the system pool the rest.
A server opens its store `WithSystemPart`.
A command opens no request pool, so its system pool is the whole shared pool.
Check each size against the part that it bounds.
Searches read on the system pool, so `DISPATCH_MEANING_SLOTS` is checked against the system part.
The meaning graphs build there too, and none builds in fewer than 3 connections, so the system part has a floor of 3 and the request part one of 2.

A server gets no request pool where a role of requests is missing, may not be taken by the server's login, or can pass the policies (`ErrRequestRolesUnusable`).
While row security is off and nobody is limited, such a server logs `dispatch: requests run as the tables' owner until this server starts again` with each fault, and serves: those statements then run on the system pool.
In every other state it refuses to start.

On a deployment whose service login is `NOCREATEROLE`, a database administrator creates `dispatch_app`, `dispatch_open` and `dispatch_row_limited` and grants the first two to the service login (`WITH SET TRUE, INHERIT FALSE`) before the migrations run.
Dump the database with `pg_dump --enable-row-security` as a login that does not own the tables: `pg_dump` switches row security off by default, and PostgreSQL then refuses such a login every table that has it.
A dump login that inherits `dispatch_reader` or `dispatch_row_limited` also needs the role `dispatch_dump_reader`, or its dump lacks rows of three tables without an error while a project is private or is being made private ([the roles of a database](../../../infra/docs/gcp-dispatch-inputs.md#database-roles-on-an-instance-of-your-own)).
Row security on `issues` is enabled without `FORCE`, and a second policy gives every login but `dispatch_app` each row that it had, so that a server of the build before keeps working during a roll.
`dispatch_request_role()` also reads `session_user`, because a function that runs as its owner sees neither `current_user` nor the `role` setting of a connection that logged in as `dispatch_app`.

Each connection of a request pool starts as `dispatch_app`, and each transaction sets the role again, so a reset of a connection gives no request the owner's rights.
A transaction takes the role that `dispatch_role_for_build()` names for the step of its build (`buildStep` in `viewer.go`), so that a later release can take a right from `dispatch_app` while servers of an earlier step still answer.
The request pool hands out no connection, copy or separate pool, because a statement on one would run outside the viewer.
It gives `AcquireJudged` and `ReadSnapshot` of the system pool to the server's own work (`WithSystemWork`).
It sends each statement in one batch with its viewer, so it opens in `pgx`'s default query mode alone.
A statement whose arguments name an execution mode or a result format costs two more round trips there, because pgx puts neither in a batch.
A transaction sends its viewer in the message of its begin, behind the settings of `BeginSet`, which may set none of the transaction's modes there.
The viewer's statement takes the snapshot of a repeatable-read transaction, so a lock that the transaction reads under goes in front of it: `Pool.BeginLocked` has the tables' owner take the lock there, under an owner rule that the route declares.
A repeatable-read transaction resolves its viewer inside its own snapshot (`WithTransactionViewerSource`), because grants read before it could admit a reader who had lost the access by then; so `ReadSnapshot` sends its first batch there in a round trip of its own.
Without that source it opens only under a fixed viewer (`WithViewer`).

In a policy or an owner-run function, read the viewer's projects as `project_key in (select unnest((select dispatch_viewer_projects())))`, which PostgreSQL runs once for each place in a statement that reads the table, and keeps as a hash table.
Without the inner `select`, the planner also runs the function while it plans, and `= any((select dispatch_viewer_projects())::text[])` compares each row with each project in turn.
`dispatch_viewer_projects()` and `dispatch_privacy_active()` read `projects` as their owner, so that a policy on `projects` can call them and cannot hide from them the private project that they look for.
`dispatch_viewer_projects()` also answers the mark `*` to an open viewer whose list names every project, so that this viewer reads the rows that are for readers of every project: compare the list with a row's projects, and never count it or show it.
`dispatch_viewer_parties()` names a party for each entry, so such a viewer also has `conversation:project:*`, which no row holds.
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
A `case` over columns of a row that is already read is such a condition, where `coalesce` over the same columns is not: `root.id = case when post.reply_to is null then post.id else post.reply_to end`.
A text match (`search @@ query`) is not leakproof in any form, so a statement of a request pool finds issues by text through `dispatch_issue_search_keys()`, which searches as the owner and returns only the keys of issues that the viewer can read.
Declare a function `parallel safe` where it and each function that it calls only read, if a policy or a request pool's statement calls it: PostgreSQL takes a function with no parallel word as unsafe, and then runs no part of such a statement in parallel.

`AsOwnerIn`, `QueueAsOwner` and `AsOwner` run a statement of a request as the tables' owner, for rows that its caller does not see, such as the check that a new parent link makes no cycle; the answer must name nothing of a hidden row that was reached this way.
In a request they run only under an `ownerrule.Rule` that the route declares; a live view has no route, so its rules stand only in the code that names them.
A transaction that they cannot give its role back is rolled back.
A decorator that wraps a transaction must implement `WrappedTx`, or the store cannot find the transaction's viewer and role and runs a rule without switching to the owner.
`dispatch_app` cannot execute the raw inheritance traversal, because that returns hidden ancestors; `dispatch_issue_inherited_values` returns only values derived for subjects that the viewer can read.
It cannot execute `search_upkeep_issue_classes` either, which answers keys of issues: only the search upkeep's worker, the report of search coverage and the trigger function `search_upkeep_truncated()` call it, each as the tables' owner.

The functions that leave the search upkeep's worker its work after a write run as their owner.
Those that mark a change leave no mark and raise no error where they do not see the row of `search_upkeep_state`, so with a policy that hid it from the writer, search would keep the old text.
A request writes the windows of a text through `search_upkeep_slot`, `search_upkeep_touch_slots`, `embedding_windows_enqueue` and `embedding_windows_dequeue`, so it needs no right on `embedding_queue` or `search_upkeep_window_slots`.

Set `security_invoker` on each view, also on one that a later migration replaces, because a view otherwise reads its tables as its owner, past every policy.
In a migration that makes a `security definer` function, revoke `EXECUTE` from `PUBLIC`, which PostgreSQL grants on each new function, and pin `search_path` to `pg_catalog, public, pg_temp`.

Record in an event the stored number of a delivery rank, `StoredIssueRankRevision` or `StoredProjectRankRevision` (`rank_revisions.go`).
Under the policies, while a project is private, the one who creates another project does not see the new one yet, so the event of its creation would fail.

A release that replaces `dispatch_role_for_build` waits for each transaction of the server's login that began before (`20261229080404_role_for_build_wait`), because it keeps the role of a request that it began with.
It waits for 10 minutes, as long as a write may run, and then fails with the process, the start and the application of each such transaction.
A warning names them when the wait begins, since a deployment can end the process before the error comes.
A transaction whose start PostgreSQL does not show counts too: it keeps none while `track_activities` is off.
The release before serves on.
Start the release again once they have ended. End one that does not end by itself with `select pg_terminate_backend(<process>);`.

### The policies and the look-ups

- Each table of content has the policy that its class in `RowSecurityClasses` says (`rowSecurityPolicies`). The files `*_content_policy_*`, `*_search_records_policies` and `*_other_policies` are rendered from the list, and `TestContentRowSecurityMigrationMatchesRegistry` compares them with it, of `*_search_records_policies` only the newest file.
- A table that no request may use has the policy `false`, and its file takes the rights of `dispatch_app` away too, so a request that names it fails instead of reading nothing.
- A table whose entry says `ClosedLater` still has a handler that reads or writes it in a request. Close it in the change that moves the last such handler, and take its line out of [`row_security_closed_later.go`](row_security_closed_later.go) there. The switch refuses until then (`tablesLeftOpen`).
- PostgreSQL applies the policies of a partitioned table only to a statement that names that table, so each partition carries them too, from the transaction that makes it (`protectPartition`). A server closes a partition that a server of the release before made (`protectPartitions`).
- Where no leakproof condition finds the rows that a request needs, it takes their keys from a function that runs as the owner. Such a function applies the policy's own rule before any limit, and answers nothing of a hidden row. `RowSecurityPredicate` renders the rule into it, and the test beside each compares its answers with what the policy lets through.
- Seven functions tell a hidden name from one that nothing has: `dispatch_hidden_projects`, `dispatch_project_hidden_private` and `dispatch_projects_unseen` for a project's key and `dispatch_role_held_hidden` for a role, because an access rule asks for the difference, and three for an agent: `session_title_readable` and `dispatch_session_recorded`, because the list of agents has to tell an agent without a title from one whose title is hidden, and one that never used Dispatch from one whose entries are hidden, and `dispatch_session_hidden`, because an agent's answers leave out the posts on a hidden agent's files and keep those on the files of an agent that nothing places. Each answers only about the names that it is given.
- `dispatch_meaning_owners_queued` answers for each item whose copies in `meaning_vectors` wait for a repair, hidden ones too, and so it answers a hash of the name and not the name, which for an issue is its key. `search_texts_copied` compares the hashes with those of the copies and then reads the full vector of a text, so what it learns reaches no answer. An issue's key can be guessed, so a caller can test a guess against the hashes. A match tells it that the item waits for a repair, and so that the item exists, hidden or not.
- `dispatch_session_visible`, `dispatch_session_content_visible` and `session_title_readable` take their reader from the settings of the transaction, so a caller cannot name another one. `session_clause_visible` and `session_content_visible` take it as an argument, because servers of earlier builds call them so. `dispatch_session_hidden` has both: for `dispatch_app` the settings decide, and each agent counts as hidden where the transaction has none; any other role names the reader in the argument.
- A row in `agent_sessions` is no proof that the agent used Dispatch, because a migration gave one to each agent of the listener's list. A rule that asks for a record of an agent asks `dispatch_session_recorded`.
- The policy of `legion_fences` hides the fence of a project from a writer that may not see that project, such as the agent whose token a daemon borrowed. So each check of the fence, and its raise, runs as an owner rule (`legion.OwnerReadsFence`, `legion.OwnerRaisesFence`): a hidden fence would read as 0, and the late write of a replaced daemon would pass.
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

- On the full way of a stamp whose table has `primaryKeyRead` set (the stamps of `20261231231143_primary_key_stamp_read` and the later ones that the generator renders, but not `check_result_supersessions`, whose file is older), a source joined only by the source's `id` (`p.id = t.<column>`) that the stamp locks where a lock is owed is read by that `id` in a statement of its own, after the stamp's conditional `for key share` statement, in place of the search that gathers the source's rows (`primaryKeyReadSQL`).
  Where that source is the row's one parent and gives it only its project, the stamp sets the key from that read, without the query that chooses the keys (`projectAssignment`).

- An insert of a link has a short way, for a row whose sources each stand once with one project and nothing else. At any doubt the full way judges the row from the start, and only the full way sets up its many variables (`plainStampSQL`).
- A link whose source has no keys is left to the key fill while the fill of its table has not begun. The source stays locked until the commit, so either the source's first keys reach the row or the fill still has to come (`withoutKeysSQL`).

- The insert of an event, a document, a comment or a message passes its keys on along `Late` edges alone (`NarrowInsert`).
  In the tables whose rules are installed, every other row that names the item is written after it, and its own trigger reads the keys.
  Only a broadcast is written before the row whose keys it takes, a message.
  So a message with a `broadcast_id` passes its keys on at its insert, by a trigger of its own (`insertTriggerSQL`).
  A node of the graph is written before its item too, and its edges are `Late`, but the rules of the relationships are not installed yet.
  An edge of these four tables that is not `Late`, also one of `Changes`, needs a foreign key or a reason in `judgedEdges`
  (`TestALateParentsInsertReachesItsRowsAlone`).

- An update that only completes a row's keys passes nothing on, and takes no stronger lock on the row, while no fill of the tables below has begun: the fill of a row below reads those keys. Until then such a row has no keys, or its owner alone where it finds its parent by one of the parent's keys. Such an update gives a row its first home or owner, or its first list of second projects while its home, its owner, its parties and the columns by which other rows find it stay as they are. Every other change of keys passes on at once (`firstKeys`).
- From the start of a table's fill on, such an update passes the keys on at once, because the fill may have walked past the rows below. So while the fill of `messages` has not reached a message, the deletion of that message and the relay of its delivery can meet in a deadlock. The delete is a write like any other, so it runs again as a new attempt, at most three times in all. If PostgreSQL ends the relay, the relay tries again by itself. The tables below `messages` are filled after it, and not while it is unfinished (`holdDependents`), so they bring no such case of their own.
- While `dispatch.key_fill` is set and `JudgedTriggers` names a trigger of the table, the propagation also counts the rows in which more than the keys changed. It reads each row as it stood before with a query in `returning` (`storedRow`): PostgreSQL 17 has no `old` there.
- While the key fill works, it locks those rows in a separate statement before comparing them, so a change that another writer commits during the wait is not counted as the fill's own.
- An update leaves a row that lacks its source rule to the fill, because its item can be in a transaction that is not committed yet (`leftToFill`).
- An update of a row of `document_blocks` or `document_block_texts` leaves a row without keys to the fill of that table until the fill has begun, because one write changes many rows of these tables, and an edit does it while it holds the lock of its issue. A trigger of the whole statement reads the beginning once, and the condition of the row's trigger reads what it found (`UpdatesLeaveUnfilled`).
- The trigger that stamps a row without keys at each update (`zz_row_security_stamp_unfilled`) cannot go from either table: an update can bring the row to a page that the fill has passed, and the fill ends after a walk that finds nothing, so without the stamp the row would stay without keys for good.
- A table without a row in `key_fills` has a fill that has not begun: the fill stores that row before its first block, and then waits for each transaction that could have missed it.
- A function that gives a row its keys plans each statement once in a connection (`plan_cache_mode = force_generic_plan`) and searches an index where there is one (`enable_seqscan = off`). PL/pgSQL would otherwise plan a statement anew at each of its first five runs, which costs a connection's first saves more than the statements themselves. The one plan is made without the row's values and kept until a table is analyzed. Made on a table of a few rows it would read the whole table, also when the table has grown, which the second setting prevents. A new function names both settings in its own text and joins `onePlanFunctions`, once `TestOnePlanForEveryRowReadsNoMoreThanARowsOwnPart1` or its `Part2` covers it, or it stands with a reason in `withoutOnePlan`. The list of `20261231060000_one_plan` itself (`firstOnePlanFunctions`) stays as it is. It must look no whole key up that another index serves in part (`TestAFunctionWithOnePlanLooksUpNoKeyThatALooserIndexServes`): on a small table both cost the same, and the one plan can take the wrong one. It must write nothing, because the triggers of others would run under its settings, and it must not read a partitioned table, because one plan locks every partition.
- A table whose trigger needs what a later migration makes gets no trigger before that migration, because the key fill would pass over a row with the keys of an earlier form (`contentStampedLater`).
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

## The connection a function takes

**A function that needs only the rows of its statement takes `store.Queryer`, not the pool.**
The pool, a transaction and a `ReadSnapshot` all have its methods, so the caller chooses the connection, and a statement inside a transaction sees what that transaction wrote.
A function that takes the pool asks for a second connection there, which can use up the pool, so a request that holds one is refused the other (`poolguard.ErrNestedAcquire`).

## What a transaction wrote

Each transaction that `Begin` or `BeginTx` of a `Pool` gives, and each savepoint of one, is one type (`classedTx`), which keeps whether it wrote: a statement of the class `Write` or `Copy`, alone or in a batch, sets the record.
A read, a lock and a write of a bookkeeping table leave it as it is.
The release of a savepoint hands its record to the level outside, and a rollback to it drops the record.
An end of a savepoint that failed keeps the record, because the server may have rolled nothing back.
On a request pool the same type carries the viewer and the role, and takes its steps as the role that `dispatch_role_for_build` names.
The statements by which the store sets them are reads, and the text of a begin, which holds the viewer's names, reaches no class and no cache.
A begin query or a commit query of a caller's own (`pgx.TxOptions`) is refused, and so is an `IsoLevel`, an `AccessMode` or a `DeferrableMode` that is none of `pgx`'s constants, since `pgx` sends each as it stands.
Begin a transaction that needs a setting before its first statement with `Pool.BeginSet`, which sends the settings in one message behind the begin.
Under a cut (`internal/dispatch/asof`), a `BeginSet` with settings is refused (`asof.RefusedAtCutError`), and a `BeginSet` with none opens the cut's read-only transaction, as `Begin` does.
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
The type and the pool let pass the arguments that `advisorystore` puts on its own statements around a lock (`advisorystore.OwnRewriter`), since none changes a statement.
A batch that begins a transaction (`pgx.Batch.BeginTx`) is refused as well, on the pool and in a transaction.
A test sends a script that begins or ends a transaction with `storetest.RunScript`.
The pool and a transaction send a batch as copies of its items, so set each callback before the send: one set later is never called.
An argument that calls its own transaction, or the `JudgedConn` that sends it, while `pgx` encodes it is refused: the statement is judged and recorded by then, and a savepoint rolled back in between would take its write out of the record.
Use `TxStatus` and `ConnClosed` for what a caller reads from the connection, and `Begin`, `Commit`, `Rollback` and `RollbackAndRelease` for a savepoint.
A statement on the pool itself, or on a connection that `Acquire` or a separate pool gives, reaches no record and marks no key.

### Where Postgres reads the text otherwise

A class is right only where Postgres reads the text as `sqlclass.Inspect` did, with `standard_conforming_strings` on and `client_encoding` `UTF8`: under another value a backslash can end a string elsewhere, and the rest of the string runs.
Before each send, the pool and the transaction compare the values that Postgres last reported for the connection, which takes no round trip.
Where one differs, the transaction refuses the statement (`TextSettingError`), and the pool closes the connection and takes another one.

A setting that a batch itself changes is not reported before the batch is sent.
So a batch of several statements needs a connection in `pgx`'s query mode `cache_statement`, the default, in which Postgres parses each new text of the batch before it runs the first statement.
In `cache_describe`, `describe_exec` and `exec` Postgres parses a text after it ran the statements before it, and `simple_protocol` joins the texts to one.
The store refuses such a batch there, and `PoolConfig` and `ConnConfig` refuse a database URL that sets another mode.
A mode that is an argument of one statement stays allowed, since that statement is a send of its own, but in `simple_protocol` only without other arguments: `pgx` writes those into the text, and its reader of the text can take a string's end for an escape.
In a batch `pgx` reads such a mode as the first value and not as an option, so on a connection in `simple_protocol` a batch takes no argument at all.
A test writes a value that has to stand in the text with `WithLiterals`, which only a build with the tag `testhooks` has: it finds the parameters with PostgreSQL's lexer, and the text that it gives is judged whole.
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

### The attempt that a transaction writes to

Each run of a write route's handler is an `Attempt`, which its context carries (`WithAttempt`) and the type and the `Pool` write to: each serialization failure (40001) and deadlock (40P01) that Postgres answered, wherever the caller read it, and each reason why the handler must not run again.
Such a reason is a commit that wrote or that had no answer, a write on the pool itself, work that goes on without the request (`RecordDurable`), and a read that still runs when the handler returns (`StartRead`).
The Legion fence's step (`WithFenceStep`) runs in the transactions of each run, so a fence raised between two runs refuses the second. That refusal is an answer, and no run follows it.
`AsideFromRequest` leaves the attempt too, so a new attempt makes that write again: say in the pull request why that is safe.
Two things that such work leaves still count: a document room that it failed holds the next attempt until the room is back, and no attempt follows while a read that it started still runs (`RoomAttemptFrom`).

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

   - Every server runs a release that judges a kept answer for an idempotency key when it is repeated, because an older one repeats it as it was stored.

   - Every server runs a release that asks about agents as the tables' owner.
     `dispatch_app` may not read `session_projects`, `session_reached_projects` and `route_roster_session_projects`, so an older server would answer 500 for the lists of agents and issues and for an agent's answers.

   - Every server runs a release whose key fill includes `search_records` and `search_opened_hits`.
     The policies cannot tell who may see a record without keys, and a check of the fill does not ask about a table that the fill passes over.

   - Every server reads the block schema through its own pool (`getBlockSchema`).
     The rows of the schema belong to no project, so under the policies a limited person would get an incomplete one.

   - Each server that logged at its start that requests run as the tables' owner has started again since, and did not log it.
     Such a server opened no request pool, so it runs its requests as the owner until it starts again, also once the roles are repaired.

3. Turn it on with `envoy-dispatch row-security on`.
   It refuses, changes nothing and exits 1 while one of these holds, and says which:

   - A role of requests (`dispatch_app` or `dispatch_open`) is missing, may not be taken by the login of this command, or can pass the policies (`requestRolesUnusable`).
     The refusal names each fault.

   - A step of the key fill is not finished.

   - A partition has not the policies of its table (`protectPartition`).

   - A request may read or write a table or a view whose rows no policy judges (`tablesLeftOpen`).
     It asks the database, and names each table once, under one of these reasons:

     - A handler still uses it, as its field `ClosedLater` says. A later release closes it, once no handler reads or writes it in a request.
     - Nobody has decided yet whose rows it holds (`RowSecurityOpen`). Decide its class in `RowSecurityClasses`, and bring its policy or take the right away.
     - No class says whose rows they are, as with a table that has no entry or a partition that was detached from its table.
     - Its rows belong to a project or a person, or no request may use it. Bring its policy, or take the right of `dispatch_app` away.

     Three kinds do not count: a table of class `RowSecurityNone`, a view that reads with its reader's rights, and a table of the server's own work that requests use (`Requests` without `ClosedLater`), whose rows hold no words of an item.

   - The database has no validated checks of the stored keys.

   No migration makes those checks yet, so it refuses always.
   If the command ends before it says since when row security is on, run it again: it finishes what the first run left.

4. Before the first limited person, read the status until Dispatch finds nothing open.
   An older transaction that it names has to end first.
   End one that does not end by itself with `select pg_terminate_backend(<process>);`.
   With row security on, one complete pass of the check that reads every table with rules as a request has to report in production the row that was planted for it, and no other.
   The times of one busy hour have to stand beside those of the same hour before.

   Every pod of Dispatch that ran when row security went on has to have ended, in each of its deployments, which no command checks.
   A rollout of all of them does that.

5. Before the first limited person, and before the first private project too, whether or not row security is on, make sure of what must be live by then:

   - Every server runs a release that notes which projects a run of the command bar read, and keeps back a run without that note.
     An older server gives its author such a run for 7 days, also after they lost a project that it read.

   - Every message server (the listener) runs a release that judges each copy by its field `protected_projects`, the entry that starts with `login:` included.
     An older one knows only the list of private projects, which says nothing of a limited person or of a project that is being made private.

   - Every server runs a release that asks `dispatch_session_recorded` whether an agent ever used Dispatch, and no image rollback goes back past it.
     An older one takes each row in `agent_sessions` as the proof, also a row that a migration made, and shows an agent of a private project that never used Dispatch to everybody.

   - Each row of `agent_sessions` that is older than migration `20261229080512` says `seen_before` where somebody used the agent before its row was made.
     That migration marks only the rows that it makes itself and later ones, and Dispatch would count the one person of an unmarked row among the readers of what somebody else did with the agent.
     `session_history_complete_check` holds the query that finds these rows.

6. To turn it off, run `envoy-dispatch row-security off`.
   It refuses, changes nothing and exits 1 while a person is limited, and names each.

Once a project is private, a person is limited or row security is on, no rollback goes back past the last release that protects rows.
An older server can name a hidden project in an event and keeps copies in the command bar without their sources, and under the policies it answers 500 for the lists of agents.

Turning it on or off and a write that limits a person wait for each other at the switch's row, so none of them passes another that has not committed.
The write shares the row until it commits (`store.RequireRowSecurity`), and turning it on or off changes the row before it asks whether it may; where it may not, it rolls that back.

## Every stored message is a comment with the same id

A bridge carries what the build before release 1 writes to a message.
The build before release 1 writes messages, beside release 1 during a rollout and after a rollback.
Release 1 reads and writes comments alone.
The keys that the sends of this build's attempts go under come from the mention and the attempt's number alone (`model.CommentMentionIdempotencyKey`), whether the comment was a message or not.
An attempt that the build before release 1 opened for a message goes under the message's key (`model.MessageIdempotencyKey`): its intent holds that key, and where it has no intent yet, the outbox writes one with that key (`owedAttempt.intent` in `outbox/intents_adoption.go`).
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
An edit puts the comment's own text in its history and takes the message's new text.
A delete empties the comment, its blocks and their texts.
The texts that the post had stay in `post_body_history`, and the history of a deleted post answers each of them empty (`postHistory` in `api/conversations/post_history.go`).
What release 1 knows and the build before did not see stays:

- An attempt of the comment keeps the first answer that it got, and with an answer it keeps its state and its error, so an error report of the build before does not fail it.
- The first outcome of a command that either build writes stays on the comment and on the message, whatever answer each of them names.
- A dismissal hides the whole conversation in release 1, whatever its time.
  So a dismissal on the build before reaches the comment only where each session's reply has a message, which that build's page showed, or where the person has dismissed the conversation in release 1 already; it never moves a later dismissal back.

A session's reply brings back a direct conversation that a person dismissed.
The blocks, references, search and windows of a comment come from its own text, so no later index of the message reaches it.
A row that names a message and is written once names the comment too: a person named in the text, the key of a send, the source of a side question and the question of a rewrite.

A person's reply on an issue goes to each agent that it names, and to the recipient of its thread where the request has no `mentions` (`addressReply` in `api/core/conversationkit`).
An empty list, or one that names another agent, leaves the recipient out.
Only release 1 finds that recipient for a reply below a comment.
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

### The copy of the moved posts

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
A post still held after that minute stays pending with the cursor unchanged, and the next migrate run retries it.
The error names the post and its issue or session only where the batch held one row of the step that copies the posts.
A step's first batch and largest batch is its size in `movedPostsCopySteps`: 200 messages, which took about 3 ms each on 2 CPUs.
A later batch is half the one before after a hold past 500 ms (`movedPostsCopyHold`), never below a sixteenth of the step's size, and up to double after a hold under 250 ms (`nextMovedPostsCopyBatch`); each step logs its batch count, its smallest and largest batch and its longest hold.
Once every step has ended, the pass records the block texts the copy queued (below), gives the messages' rows of `search_items` to their comments (`store.FileMovedPosts`), and marks the copy done (`store.MarkMovedPostsCopyDone`), which refuses while a message has no comment or has a row of `search_items`.
One transaction writes the comments' rows of a batch and deletes the messages', so a search finds each post by its words at each moment, with no worker and whatever waits in `search_items_queue`.
The worker then writes a copied comment's row again as it takes the queue, which changes nothing.
Readiness holds a process of this build until then, whatever its roles (`readiness.PassMovedPostsCopy`), so the copy is no role's job.
A run after the copy is done reads that record alone and sends no statement to a message table, so a process of this build still boots after the message tables are dropped.

The two builds can lock one moved post's two rows in either order, since the base locks the message row first on its message routes and the comment row first on its comment routes; Postgres aborts one transaction of such a cycle with no change, and its writer's retry applies it once.
This build's Go code reads and writes no message table and no column that names a message, but the copy and the release pass `moved-post-writers-copy`, which run before any process of this build serves, and the key fill, which goes on while they serve.
Each build records that in its fleet announcement (`server_build_announcements.reads_no_message_table`), which the release that drops the message tables reads.
"Before you drop the message tables" below says what else that release asks.

### The comment pass

**The graph census's comment pass states the nodes the bridge leaves.**
A trigger writes no graph node, since every graph write goes on a write phase's batch (`graphstore/write.go`), so the bridge makes each comment with no node and no facts.
The object pass (`graphcensus.WriteOwedObjectNodes`) runs a comment pass (`writeCommentPass`), which reads rows, not events, and writes at most four batches of 200 comments a run, so a first deploy's backlog spreads over runs.
It runs under a lease of its own, `object-nodes`: while another build serves, once a debt is recorded, while no pass of this build has ended, and ten minutes after the last one ended (`docs.Service.ReconcileObjectNodes`).
It states the node, the facts and the author of each comment that names no node.
It also gives the node of a direct post that a build before this one stated with no parties the parties of its conversation (`graphstore.ThreadParties`), walking the direct posts from a cursor of its own (`comment_parties_cursor`).
Until the pass states a post's node, the post resolves by its owner row's read rule and lacks its node's facts: its author, its state and its project or parties.

### The windows and block texts of a moved post

**A moved post's windows are its comment's own.**
A comment made from a message written during the rollout owes its windows at once, as a new comment does, and one the copy makes owes none.
A delete that crosses the bridge deletes the other record's windows of the post, their texts that still wait and their stamp (`embeddings`, `embedding_queue`, `embedding_window_states`), so neither keeps a deleted text.
It takes the owner's search upkeep slot first.
Where a build that does not know `embedding_queue` deletes a message, the bridge takes the message's own waiting texts out of it too.
A comment with no issue and no document owes no windows: `comment_block_state_owner` clears the mark whichever writer sets it, so such a comment, whose text its conversation alone may read, gets no window and no vector from either build.

**The copied posts get their windows behind the texts that people write now.**
The moved posts' tick (`docs.Service.ReconcileMovedPosts`), which the block-index loop runs, marks the copied posts owed their windows once the copy is done, 32 posts at a time in id order under their owners' locks (`oweMovedWindows`).
Its owner locks have the bound of a batch of the copy (`store.MovedPostsLockBound`): past 500 ms of waiting for all its locks together it gives back every lock it holds and tries again, for a minute at most.
The tick writes the windows of each 32 posts before it marks the next ones, one post in a transaction, as the block-index tick does (`windowItem`), so the old posts do not wait for a block-index tick, which comes every 30 seconds while little is owed.
A tick marks at most 160 posts, and the next one comes 2 seconds after it, until every post is reached.
`moved_posts_copy.windows_cursor` holds the last post it reached, and null once it has reached every one.
A later release may drop the table only then.

The embedding queue takes its texts in the order in which they fell due, so a text written now waits for every old post's text that is in the queue before it.
Two rules keep that wait short:

- The tick marks no post while 480 texts of comments wait for their vectors, counting a comment that waits for its windows as one.
  The last 32 posts can take the number past that by their own windows, about two for each post.
- The tick marks no post while a newly written text has waited for its vector for over a minute, and then looks again after 30 seconds.
  The text of a copied post is not a newly written one where it is over an hour older than its entry in the queue, so an old post whose text the model service refuses does not hold the others back.
  Both rules read the index `embedding_queue_waiting`, the age by one read for each kind.

A text that a failed call put off still counts from when it was queued, so during an outage of the model service the marks stop, and they go on once the newly written texts have their vectors.
A newly written text that the service refuses each time holds the marks back for about eight minutes, until it is dead.
On a deployment with no embedder no text leaves the queue, so the marks stop, and the cursor stays where it is until the deployment has one.
A copied post whose windows cannot be written is logged at ERROR and stays owed, and each block-index tick tries it again; 480 of those hold the others back until they are repaired.

The tick runs in `worker`, in the job `block index reconciliation`, on that job's one lease connection.
Its lease is its own, `moved-posts`, which the release before never takes: under the shared `block-index` lease, a process of that release that served each period first would hold the marks back for as long as it serves.

**A copied post's block texts are recorded before this build serves.**
SQL cannot split a body as `itemblocks.Split` does, so a comment made from an indexed message queues its blocks in `comment_block_texts_owed`.
The release pass records their texts in `comment_block_texts` from the body they were indexed from, the comment's current body or one that `post_body_history` keeps (`docs.DrainCopiedBlockTexts`), up to 200 posts in one transaction under their owner locks.
That transaction has the bound of a batch of the copy (`store.InMovedPostsBatch`): past 500 ms of waiting for all its locks together it gives back every lock it holds and runs again with half the posts, for a minute at most, so busy issues do not hold back the writes of the others.
A deleted post's row is deleted with no text recorded, and so is one whose body matches none, which it logs at WARN.
A drain that fails fails the pass, and the next run goes on from the posts still queued.
No later write queues a row, since every message has its comment by then.

## Retired indexes

Once no statement of a release reads an index, a later release can retire it, unless it backs a constraint or is on a partitioned table: the store drops it in the background, not a migration.
A unique index can go this way only where another unique index keeps its rule, which its entry then names as its `replacement`.
No running server, and none that can come back, may name its columns as a conflict target: once it is gone, such a write fails with SQLSTATE `42P10`.
The release that stops reading it ships first and keeps the index valid and maintained, since a process of the build before it may still serve beside it and read it.
The retiring release lists the index in the store's retired-index list (`store.RetiredIndexes`, [`retired_indexes.go`](retired_indexes.go)), and one of its processes whose roles include `worker` drops the index after it serves (`indexretirement.Run`, `store.RetireIndexes`), having first deleted the index's row of `index_build_declarations` ([Background index builds](background-index-builds.md)).
`<partition>_hnsw`, the one graph of every kind on a partition of `meaning_vectors`, is retired in the release that stops building it, against this rule, because no release reads it: the release before builds it only once the `meaning_vectors` fill is done.
Find it by its partition's name and not by a pattern, because in `LIKE` an underscore matches any character, so `meaning_vectors_p_%_hnsw` matches the graph of one kind too.
No migration builds such a graph, so it has no row of `index_build_declarations` to delete.
Do not queue a concurrent drop behind an index build of the same table: the drop holds an older snapshot while waiting for the build's table lock, and the build can wait for that snapshot, forming a deadlock.
A build that starts after the retirement's last check for a running build can still meet the drop, so do not rebuild a retired index while a process that retires it runs.
A meaning graph build cannot meet it: it takes `store.MeaningGraphBuildsKey` before it reads the retirement's key, and the retirement takes its own key before it reads the graph builds', so one of the two always finds the other and waits.
`pg_stat_progress_create_index` lists a build only once it holds the table's lock, so an empty answer does not show that no build waits.
An index whose named replacement is unusable waits alone, whatever runs: the retirement goes on with the others, and tries that one again a minute later.
Before each drop of another index it also reads whether a build of that index's table runs, and whether a session holds `store.SearchIndexLockKey` or `store.MeaningGraphBuildsKey`; while one does, it ends its round, sends no further drop, the retired index's own included, and tries again a minute later.
For a retired graph of a `meaning_vectors` partition it reads the graph pass's key (`MVECIDXB`) too, because its drop between two graphs of a pass would end that pass.
The read of those keys follows the rule of [Background index builds](background-index-builds.md), "The job defers to other builds and gives way to a migration run": the last wait of a search index build or a graph build would wait for the snapshot a queued drop holds.
While a session holds one of them, the retirement's line `dispatch: the retirement of an index is deferred behind maintenance of its table or an unavailable replacement; trying again later` names it in its `error`, at INFO, because that wait ends with the build.
It is at INFO too where each index that waits does so for a replacement whose build `index_build_declarations` still declares, unless another index stands under the replacement's name.
A wait that no build ends keeps the line at WARNING, also where a held key ends the round.
For every other reason to wait, the retirement writes that line at WARNING.
The retirement writes `dispatch: another session holds the index retirement's advisory lock …` at INFO while another process retires the same indexes, or while a search index build runs, since that build holds the retirement's key (`store.IndexRetirementLockKey`) while it builds.
The retirement's session carries `dispatch-index-build`, so a migration that needs its table cancels the drop and the retirement tries it again at its next pass.

Retirement takes a marked build's index out of the set that can be owed (`Store.OwableIndexes`, [Background index builds](background-index-builds.md)), and so does a newest baseline that covers its migration.
`store.RetiredIndexes` lists, beside `embeddings_cosine`, four indexes of marked builds that migrations of the newest baseline drop: `issues_in_flight`, `delivery_run_jobs_failed`, `embeddings_window_embedded` and `embeddings_window_unembedded`.
So the background job builds none of them again.
It also names the index of each marked build whose table a later migration drops (`indexesOfDroppedTables`): of such an index only its row in `index_build_declarations` is left, which `store.RetireIndexes` deletes.
It lists four indexes of the older search upkeep too, which no landed migration drops: `embeddings_pending`, `embeddings_window_unembedded_since` (built by `20261124011835`), `embeddings_window_embedded_since` (`20261124011836`) and `embeddings_dead_model` (`20261204071105`).
`store.RetireIndexes` leaves these four in place, because the coverage report reads two of them until the database has switched; `store.RetireSearchUpkeep` drops them ([Removing the older search upkeep](#removing-the-older-search-upkeep)).
It also lists the narrow Inbox indexes `user_threads_unread` and `user_threads_dismissed`, which no marked build makes: each names its covering replacement, and the retirement drops it only once that replacement matches its definition and is valid, ready and live ([Retire the narrow Inbox indexes](#retire-the-narrow-inbox-indexes)).
It lists `issues_rank_order` too, which a marked build makes and no migration drops, and the retirement drops it under the same conditions on its replacement, `issues_rank_list_order`.
The replacement has the same keys and also includes `project_key` and `status`, so since commit `e86cf48847`, which added it, no read needs the old index.
This index does not need the proof below that every earlier process has ended: without `issues_rank_order`, a process of an earlier build gives the same answers, only more slowly.
It lists `comments_artifact_id` in the same way, which no marked build makes: its replacement `comments_artifact_created` (`20270101040900`) has the same first column and the same condition, so each read of a document's comments uses it, also in a process of an earlier build.
It lists `user_threads_login_thread_project` as it lists `issues_rank_order`: a marked build makes it (`20270101011039`) and no migration drops it.
Its replacement `user_threads_login_thread_part` (`20270101060329`) has the same keys in the same order and also includes `read_through`, so it can serve each read of the old index, also in a process of an earlier build.
It lists `check_states_unpublished` and `check_state_sets_unpublished` too, which the newest baseline makes and no migration drops.
No release from the rollback floor on reads them, so they have no replacement, and they do not need that proof either.
The two older repeat keys of `graph_tuples` wait in the same way for `graph_tuples_repeat_key`, which a marked build makes, so they stand while that build is owed ([Retire the two older repeat keys of graph_tuples](#retire-the-two-older-repeat-keys-of-graph_tuples)).
During the roll of a release that retires an owed index, and after a rollback to the release before, that release still owes it: its job builds the index again, and each of its processes can write the overdue line at its start and every hour, until it stops.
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

### Retire the two older repeat keys of graph_tuples

**`graph_tuples_once` and `graph_tuples_value_once` are retired.**
The newest baseline creates them.
`graph_tuples_repeat_key` keeps their rule, one row for each thing that an event says, and is the `replacement` of both in [`retired_indexes.go`](retired_indexes.go).

Deploy the retiring release in this order:

1. Use the [shared scope and process-exit evidence](#index-retirement-evidence-scope) to confirm that every process has stopped whose build writes `graph_tuples` with a conflict target other than `seq`, its primary key.
   `92a17173` is the first commit whose writes name no other.
   No controller template or rollback target may name an earlier build.
   Beside the new index such a build's write can fail with SQLSTATE `23505`, and after the drop each of its writes fails with `42P10`.

2. Confirm that the server has free disk for the new index, since the two older ones stand until it is built.

3. Roll out the retiring release.
   [`20261231003000`](migrations/20261231003000_graph_tuples_repeat_key.up.sql) declares the new index, and on a table over 64 MiB the background job builds it while the release serves ([Background index builds](background-index-builds.md)).
   Until it is valid, the retirement drops neither older index: it goes on with the other retired indexes, logs at INFO which ones wait, and tries again each minute.
   A migration that waits for a lock on `graph_tuples` cancels that build, which then begins again from the table's first row, or a drop, which the next pass finishes.
   So ship no such migration until step 4 holds.
   The new index is partial and on an expression, so the builds of the search and meaning-vector indexes wait while its build runs.

4. On the primary, check that both older indexes are absent, and that `graph_tuples_repeat_key` is valid, ready and live.

A rollback to a build whose writes name no conflict target other than `seq` needs neither index back.
The migration's down file refuses to drop `graph_tuples_repeat_key` until both older indexes stand again, because no other index keeps a repeated fact out.
It also refuses while a server drops retired indexes or builds a search index: run it again after that.

## Removing the older search upkeep

`store.RetireSearchUpkeep` drops the triggers, functions, tables, columns and indexes of the older search upkeep.
A process whose roles include `worker` calls it after it serves (`indexretirement.Run`), each minute until nothing is left.
It begins only when every [retired index](#retired-indexes) is gone, so an index that waits for its replacement holds it back.
Meanwhile the older objects stand, and the server works the same with them.
It is no migration, because the drop of a trigger or a column on a busy table waits for every open write, and a migration that waits holds the release up.

**What it leaves.**
`search_upkeep_enqueues`, `embedding_window_membership_repair` and `embedding_window_membership_owed` stay for a later release to drop.
The release before this one still writes the first, and this one neither writes nor clears it.
The one-time repair of the windows still uses the other two.

**What it refuses.**
It drops nothing until the database has switched and search upkeep is active.
On a database that has not switched it returns `ErrOlderUpkeepOwed` while a window's text waits, or an item's failure stands, in `embeddings` alone, and names the release that must run first.
Migration `20270101230811` refuses a database where such work waits, so a migrated database has some only where a restore of single tables brought it.
The named release cannot write on this schema, so the error asks to run it on the database that the rows came from.
The activation returns the same error (`RequireOlderUpkeepSettled`), since the switch would leave that work behind.

**Its steps.**
The four indexes go first, each with a concurrent drop by the code that drops the other retired indexes.
Then each step drops the objects of one busy table in one transaction, with a lock wait of one second and a deadline of five seconds, on the server and in the client.
A step that meets either bound rolls back, and the next try goes on from it.
The step of `embeddings` also waits while an index that the store does not retire reads one of its columns, because PostgreSQL would drop that index with the column.
The log then names the index (`ErrUpkeepColumnIndexed`), and someone has to drop it.
The advisory key of the index retirement keeps two processes from working at once.

**The order of its locks.**
Each step takes `search_upkeep_switched` in `exclusive` mode before any other table, reads under it that search upkeep is active, and keeps it until the commit.
A server transaction that uses an older object takes that table in `row share` mode first, so it either ends before the step or finds the object gone when it looks.
An activation locks its input tables first and then writes `search_upkeep_switched`.
While an activation waits for that table, search upkeep is not active, so the step reads that under its lock and ends before it asks for a table that the activation holds.

**The key fill.**
`embedding_issue_sources` and `search_coverage_issues` are steps of the key fill, which would stop at a table that is gone.
So the transaction that drops such a table also records its step in `key_fills` as started and ended, for this release and for the one before it after a rollback.
It drops first and writes that row second, because a batch of the fill locks its table before it takes the row.
A batch that waited for the table fails, reads the row on its next try and passes the step over.

**The columns.**
`drop column` also drops every index that reads the column.
A job of the release before can build one of the three marked indexes again until its processes stop, so the step reads the indexes of the five columns under its lock on `embeddings`, and defers while one stands.

`embedding_issue_sources` goes last, so a database without it holds nothing of the older upkeep.
`kepttriggers/drop.sql` gives tests the same schema in one script; change the script and the steps together.
Some databases hold these objects and others do not, and the migrations still create them, so a later migration asks whether an object stands before it names it.
`TestEachMigrationMergedAfterTheRetirementApplies` applies every migration that `testdata/migrations_before_the_upkeep_retirement.txt` does not list to a database without them.

## Repacking search_items after a bm25 index build

pg_textsearch 1.5.1 can omit a term from a multi-word score after building over HOT-updated rows and later merging segments.
Version 1.7.0 of the library stops new damage and repairs no index already damaged, so from it on the repair is a `REINDEX`; `SHOW pg_textsearch.library_version` answers the version that the server has loaded, which can be newer than the catalog's `extversion`.
Set `statement_timeout` to 0 in the session that runs a `REINDEX`, because the default of the server's role (`RoleStatementTimeout`) ends a long one.
Treat `dispatch: built a bm25 index over rows of search_items; until search_items is repacked, a segment merge can leave a query word out of some rows' multi-word scores`, from a build on a library older than 1.7.0, as a request to repack, unless `SHOW pg_textsearch.library_version` answers 1.7.0 or later, and including when it is logged as the process leaves a build running.
Below 1.7.0 the repair is a repack: `pg_repack` copies the rows to a new heap, which has no HOT chains, builds every index there, and swaps the tables.
On a server that offers no `pg_repack`, [rewrite the table with `VACUUM FULL`](#a-server-without-pg_repack).

Before it:

- Allow no other build or large rewrite, and no deploy that changes `search_items`, until repacking ends; pg_repack's lock between its exclusive phases does not prevent all DDL.

- One session takes the lease `search-index-compaction` in shared mode and stays open until pg_repack has ended: `select pg_advisory_lock_shared(1280266064, hashtext('search-index-compaction'))`, with `statement_timeout` at 0.
  No step joins segments meanwhile, and no worker changes the option `compaction` of an index.
  Once that session has the lease, take the option off each index that has `compaction=manual` ([the keyword indexes](#rolling-releases)).
  Without the lease a worker with `DISPATCH_SEARCH_INDEX_JOINS=steps` sets it again within seconds, on the old indexes alone, and pg_repack ends without its exchange after it has built everything.

- Free disk is at least twice `pg_total_relation_size('search_items')`, read from Cloud Monitoring's disk bytes used against the disk's size: the new copy, and WAL of about its size.

- The login is a superuser or, on Cloud SQL, a member of `cloudsqlsuperuser` and of the role that owns `search_items` (`select tableowner from pg_tables where tablename = 'search_items'`), and itself the role that owns the extension `pg_repack`, where it exists (`select extowner::regrole from pg_extension where extname = 'pg_repack'`).
  After the run, revoke each membership granted for it.

- No index on `search_items` is `INVALID`: from 1.5.2 pg_repack refuses such a table.
  Let `search.RunSearchIndexBuild` finish its build; drop only a leftover that `store.SearchIndexes` does not list.

- The client is the extension's version: pg_repack refuses a client and a library that differ.
  Both are 1.5.3 or newer: an older one holds a weaker lock on the table, by which the worker does not see the rebuild, and then searches can pass over rows saved during it.
  Drop and create again an extension that is older than the server's library.

The command, from a host that reaches the instance, after `create extension if not exists pg_repack` as that login:

```
PGOPTIONS='-c max_parallel_maintenance_workers=0 -c maintenance_work_mem=1GB -c statement_timeout=0 -c idle_in_transaction_session_timeout=0' \
pg_repack --host=<instance> --username=<login> --dbname=<database> --no-superuser-check \
  --table=public.search_items --wait-timeout=10 --no-kill-backend --echo
```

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

The [backfill guide](../../../../../docs/site/src/content/docs/dispatch/server/backfills.md#filling-the-keys-of-stored-rows) describes the key fill and has the operator's steps.

Before each batch the fill asks whether every row of `server_processes` has its row in `server_process_session_recording`, and stops, with the reason in `stopped_because`, where one has not.
The reason has that server's `instance`, `commit` and start (`ErrKeyFillOlderServer`).
A row counts also after its server went away without a goodbye, because that server can come back.
A step that has ended asks nothing, so an older server that comes after the whole fill stops nothing.

The pause, the watch and the pace of the fill also hold the worker of the session tuple marks (`usecases.RunSessionTuples`) while row security is off and nobody is limited, and the worker takes turns with the fill.
Once row security is on or a person is limited, the worker goes at once and without the pace, also while the key fill is paused.
It then takes neither turn nor key, because a mark that waits for a migration would show or hide its rows wrongly for that long.
A private project alone changes nothing here, because the server's own checks hide it and no answer reads these keys while row security is off.

An agent's answer to a definition gets the project of the definition's `writer` from the step `definitions_answer_author`.

The fill and the triggers also need the indexes `events_act_session`, `events_user_agent_session` and `check_states_artifact`: `select indexrelid::regclass, indisvalid from pg_index where indexrelid in ('public.events_act_session'::regclass, 'public.events_user_agent_session'::regclass, 'public.check_states_artifact'::regclass);` has to show all three as valid.
A release leaves an index on a large table to a background job.
Until that job has built `events_act_session`, each request of a session that has no row yet can take up to a second longer, whether or not the fill is paused.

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

While row security is off and nobody is limited, a request whose session's use is not recorded within 200 ms of waiting for a lock, or within a second in all, goes on without the record, and the session's next use makes it.
Once row security is on or a person is limited, such a request is refused instead.

### Direct posts

A direct post is a comment with a `direct_session_id`, without an issue and a document.
Its writer, the agent and the post that it answers say who reads it,
as they do for a message (`placeDirectPosts` in [`row_security_direct_posts.go`](row_security_direct_posts.go)).
`comments` therefore has two stamps, and the condition of its triggers says which one a row takes.
PostgreSQL loads a trigger's function only when the trigger runs, so a comment of an issue or a document never pays for the long one.
Keep the two apart when you change either.

A comment that Dispatch makes from a message takes what the message knows about its writer and its agent, also while both wait for the key fill.
That shows the comment to nobody.
The release pass `moved-post-writers-copy` does the same for the comments from before, and writes the row `moved_post_writers` in `key_fills`.
Its `done_at` says that nothing was left when the pass ran.
What the key fill teaches a message after that comes to its comment in the step `comments`.

Before a release lets somebody edit a direct post, the stamp has to take the keys from the edit, and the older texts in `comment_block_texts` have to keep theirs.

The steps `direct_posts_broadcasts`, `direct_posts_request_keys` and `direct_posts` come after the walks over the tables.
They stamp each row again that took its keys while the post had none, because a walk passes by a row that looks whole.
The row of `direct_posts` says that every direct post, and every row that takes keys from one, has them.

A row takes no keys from a row that has none yet.
So the key fill walks over a table after the tables in `takesKeysFrom`, and leaves it out of a round that could not finish one of them.
Where a table finds a parent by one of the parent's keys, as `agreements` finds a question, a row written before the parent had that key has its owner and no project.
So the walk over such a table also reads each row without a project, and writes the row if its keys differ (`fillRows`).
When a change gives a table a new source, a fill that is under way can have passed the table already.
The change's migration then begins that step again unless the step of the source has ended, or where a stored row still lacks the keys of the new source, as `20270101140100_direct_posts_fill` does.

That file pauses each fill of which it begins a step again.
It leaves a fill that has not begun as it is, and what follows is not for that one: the same update would start it.
The server of the release before goes on with a fill until the release has replaced it, and past the comments it does not come back to them in that round.
So let the fill go on with `update key_fill_control set paused = false;` once no such server runs.
One that comes to `comments` stops the fill by itself, because it does not know the stamp of direct posts.
Nothing of that batch is written, `stopped_because` names the trigger, and `envoy-dispatch key-fill clear-stop --stop <that text> --repair <what was repaired>` comes before the update.

Before you drop the message tables:

- Ask whether every message has its comment, and whether `moved_post_writers` has its `done_at`.
- Drop them after the steps `comments`, `comment_deliveries_error_author`, `comment_deliveries` and `messages_reply_previews` of the key fill have ended.
  Until the first three have, a message can know more than its comment.
  The last one walks `messages` to give the event of a reply the projects of the message that it answers.
- Compare each message and each attempt with its comment in the transaction that drops the tables, and keep the tables at a difference.
  The release pass `moved-post-writers-copy` ends well when the tables go while it runs, because it relies on this.
- Replace every function that reads them first.
  The stamps of `broadcasts`, `comments`, `comment_deliveries` and `events` do, and so does `dispatch_conversation_first`, which finds the first post of a direct conversation.
- Set the `done_at` of a step only where its own table goes too.
  A step with a `done_at` never runs again, in a later build either.
- Leave `comment_deliveries_error_author` and `comment_deliveries_error_receipts` as they are, although they read `messages`.
  The second one gives an error's text in `events` the projects of whoever wrote it, and without it people read that text who may not read the delivery.
  The key fill of a server that goes back to this build stops there for the missing table and opens nothing.

## Meaning vectors

Deleting, moving or re-embedding a vector can leave dead HNSW entries until vacuum index cleanup; PostgreSQL filters dead rows, but stale candidates can still reduce recall.
In one measurement with `hnsw.ef_search = 10` and no iterative scan, a walk gave no row at all once the 10 nearest rows were deleted, until a vacuum.
A dense group of dead entries with no live one among them traps the walk, because their neighbour lists point at each other.
On a seeded partition of 149,457 windows, whose graph was built at `m = 48`, 110 deleted copies near the queries left the top-100 recall at 0.99 or more, 150 left it at 0.01 or less, and four deletes of 50 near one topic did the same (`dispatch://INFRA-8556/artifact/dead-graph-entries-recall-2026-12-19-md`, "measure8").
Raising `hnsw.max_scan_tuples` to 200,000 and `hnsw.scan_mem_multiplier` to 20 did not help; re-embeds that left each dead entry beside its live successor cost no recall.
So each partition sets `vacuum_index_cleanup = on`, because by default a vacuum skips a table's indexes where dead rows stand on fewer than 2% of its pages.
Each also sets `autovacuum_vacuum_scale_factor = 0.05`, because at PostgreSQL's default of 20% dead rows the vacuums of the largest partition can come more than a day apart (`dispatch://INFRA-8556/artifact/meaning-vector-vacuum-test-md`).
The partition pass sets both on each partition that lacks one of them, so a value that someone else sets does not last.
In a smaller partition 5% of the rows can take weeks to die, and 150 of them are enough for a trap.
So the hourly HNSW freeze pass also vacuums each partition that holds 150 dead rows or more and has had no vacuum for 20 hours, and it freezes a partition only together with its graphs (`hnswfreeze/clean.go`).
It also vacuums a partition for which the statistics hold no vacuum, because a crash of the database takes the count of dead rows away too.
The reads that wait for the open transactions of all clients pass over a VACUUM and a concurrent index build (`store.WritingClientBackend`), so one that runs for an hour holds back no search at a past time.
PostgreSQL does not cancel that VACUUM for another session's lock: a step of the partition pass that meets it gives up, and a later pass goes on.
A migration run does cancel it, as it cancels a background index build ([`background-index-builds.md`](background-index-builds.md)), and the next hourly pass takes the partition again if it is still due.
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
Once a database has switched (`search_upkeep_switched`), a changed text waits in `embedding_queue` alone and its `embeddings` row stays as it was, so each arm also leaves out a vector for which the queue holds the same `kind` and `id` with another `content_hash` (`meaningVectorTextUnchanged`).
The test asks for the first `id` from the vector's own on, in the order of `embedding_queue_pkey`, and compares that one.
With a plain lookup of the `id`, an empty queue and no statistics on `embeddings`, the planner ran the test for each row that the search passed, not once for each vector.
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
So the first two of them end the vacuum in a transaction of its own, which holds no owner lock and ends before they wait for the project (`store.Pool.InBackground`).
Do not make one transaction of it: a step that has waited takes its owner lock first when it opens its next transaction, so it would hold up every write of the project for as long as it then waits for a vacuum.
The second transaction locks both tables in that mode again, within 500 ms: another server's attach then waits in its first transaction, where it holds nothing, and no routine autovacuum starts before the exclusive lock.
The wait for the project ends after 5 s, and a later pass goes on, because the same pass takes away the partition of a project that became private.
While the project is busy in the same process the step waits with no connection, and behind another process it stands in PostgreSQL's line at one of the process's places (`TurnLimits.Places`).
The second transaction asks again under the owner lock whether the project is hidden, before it makes a name.
The step that records the first try takes no other advisory lock: the key of the attach is one for all projects, so a step on another project's partition would keep the row from being written.
It waits for the project for 1 s at most, since its pass keeps the session of the builds meanwhile, and a later pass tries again.
The first try is a row of `index_build_declarations`, which the read login can read, so the transaction that drops the partition deletes the rows of its graphs too.
A process of a release that records no first try drops the partition and leaves its rows: `MeaningVectorNamesHoldKey` answers yes until the next build pass deletes them.
Under that lock the attach moves at most one batch, and with more left it goes back to the batches.
It counts what is left in the first transaction, so that a large project gets its table without waiting and no writer waits for the count.
Count only after that transaction's table lock: the count's own lock on the default partition stays until the transaction ends, and the step would then wait for another server's attach while that one waits for it.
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
Migrations `20261223070000` and `20270101053000` rewrite the table under ACCESS EXCLUSIVE, which every vector write waits for.
So where the fill has never run they empty the table first, and the fill then writes every vector; where the fill has begun, they keep every row and rewrite it.
A rewrite also builds each graph of the table again under that lock, and searches and writes wait for it, so drop large graphs first, by the steps in [The graphs](#the-graphs).
With `DISPATCH_MEANING_VECTOR_ARMS` on and the fill done, a search takes its snapshot before it locks the table, and PostgreSQL shows a rewritten table as empty to a snapshot from before the rewrite.
So a search that waits for the migration can lose its results by meaning, and its answer does not say so.
With the arms off, a search of the present reads the table only where its request sends the header `Dispatch-Meaning-Vector-Arms` with `on` or `all`.
A search by meaning at a past time reads it whatever the setting says, for each kind that the fill has left.
It waits for the migration too, but its answer stays whole, because it compares a text without a copy by its vector in `embeddings`.

Lock the rows of `embeddings` in the order of `kind` and `id` before a statement writes several of them, as `lockVectors` in [`embedqueue/store.go`](../embedqueue/store.go) does.
A writer of windows takes the owner's search upkeep slot before these rows, because the embedder does.
The embedder and search upkeep wait for no slot: they leave the items of a held one to a later pass, because a transaction that writes for two owners takes their slots in the order of its statements.
Search upkeep keeps an issue's owner lock and slot from the statement that reads the hash of an edit's text to the statement that computes that text again and queues it, because the worker never loads the text: a writer between the two could queue a text under another text's hash.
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
The claim leaves out of its wait for older transactions a `VACUUM`, a concurrent index build and its parallel workers, and each session of the claim's own login with no assigned transaction id whose application name begins with `store.MaintenanceApplicationPrefix` or is `store.IndexBuildApplication`, `store.SearchBM25BuildApplication` or `store.SearchIndexStepApplicationName`, because these maintenance operations write no vectors and can run for minutes or hours.
A step of the search index compaction gets such an id only as it publishes its join, so a claim waits for no more than the end of a step.
A claim waits for a session of the other login under such a name as for any other session of that login.
Give such a name to no session that writes vectors.

### The fill of `meaning_vectors`

The fill copies each vector that stood in `embeddings` before `meaning_vectors` did; a vector written since has its copy from the write.
It needs no command: a `worker` process begins it once the migrations have run, goes on from the last batch after a restart, and builds the graphs of each public project once the fill is done.
Until it is done, a search by meaning of the present walks the indexes of `embeddings`, whatever `DISPATCH_MEANING_VECTOR_ARMS` says.
A fill that is done stays done, and a database without vectors has nothing to copy.

The fill and the graphs take about 5 KB of disk for each vector, and the write-ahead log grows with the copies.
So before the first start of a release with this table on a database that holds many vectors, read `select count(*) from embeddings where embedding is not null;` and have that much free.
A batch holds 200 vectors, and after each one the worker waits three times as long as the batch took, and longer where the batches would write more than 2 MiB of log a second (`DISPATCH_MEANING_FILL_DUTY`, `DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND`).

To watch it, read `select done, paused, kind, id, progress_at from meaning_vectors_fill;` and the `worker` processes' log lines that hold `meaning vector fill`.
To stop the fill and the graph builds, for instance while storage is short, run `update meaning_vectors_fill set paused = true;`, and `paused = false` to go on.
A sent concurrent index build runs on, and can still fail.
A pause does not stop the partition and owner-repair passes.
Two more columns can hold the fill back, and once the migrations have run nothing sets them: where `pause_before` names a kind, the fill pauses itself once before that kind and empties the column, and while `requires_backup` is true and `backup_ref` is empty, the table refuses `paused = false`.

The fill takes the kinds in the order of `meaning_vectors_fill_order()`.
A kind counts as copied from the batch that leaves it (`meaning_vectors_kind_filled`), and every later save writes its own copy.
A copy can still be missing while a project's table stands apart or its owner waits for a repair, so a search at a past time must take the vector of a text without a copy from `embeddings`.

### A copy written beside its source

Once a partition's graphs exist, a vector copied by a write of its source also inserts into its kind's graph inside that statement, holding the source row's locks until commit.
The queue uses `embedqueue.commitChunkRows` because a 96-row statement took 26.5 s on the loaded random-vector fixture, whose graph was built at `m = 48`, versus 0.85 s for three rows, and without a graph the whole batch in such chunks took only 0.18 s longer than one statement; the production-count prototype measured about 59 ms per vector.

### The graphs

Each project's partition holds one graph for each kind of `store.MeaningGraphKinds`.
The issue, ask and message graphs are partial on their kind, so a concurrent build of another index would wait for theirs before it turns valid, and they take minutes.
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

`item_vector` is the vector of a part of an ask, an issue or a message once more, inside its row, for a read that compares every vector of these kinds.
Such a read takes the vectors with the pages of the rows, two rows to a page, where `embedding` stands outside the row and costs three or more pages for each vector.
It is null on the document and comment kinds, because their rows would then fill a page in pairs too, in place of about 25, and every read of their bits would go through those pages.
It is null for a vector whose length is below 0.1 or above 1000 too, because half precision can round such a vector worse than the margin that a search allows for: a search at a past time takes that text's vector from `embeddings`.
With the meaning arms on and the fill done, a search of the present ranks by `coalesce(item_vector, embedding)` where it compares whole vectors: both columns hold the same numbers, and it reads `embedding` for documents, comments and each vector without an `item_vector`.
Keep `storage main` on `id`, `owner_id` and `model`: PostgreSQL may not move `item_vector` out of the row, so it would move these texts out in its place, and each read of them would go outside the row.
Set no `toast_tuple_target` for it: a target above 2 kB would keep `embedding` in the rows of documents and comments.
A new partition takes the storage from its parent (`like … including all`), and a later column of more than 24 bytes needs `storage main` too if such a read uses it.

The graph pass analyzes a partition before its first graph build where one of its slices, a project's copies of one kind, is too large to read exactly.
The last rows that the fill copies can be too few for an autovacuum to analyze the partition again, and by the older statistics a search would read such a slice exactly in place of walking its graph.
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

To deploy a migration that rewrites the table, such as `20270101053000`, where the fill is done:

1. Where `DISPATCH_MEANING_VECTOR_ARMS` is on, turn it off in a deployment of its own and let that finish, because the servers of the release before still answer searches while the migration runs.
   Until step 6, a search does not find a comment or a document that shares no word with it, and its answer does not say so.
   A search by meaning at a past time reads the table with the arms off too, so it waits while the migration runs.

2. Do steps 1 to 3 of dropping a graph, above, for the large graphs.
   Leave the fill paused, because the worker would build them again before the migration.

3. Deploy the release that carries the migration.

4. Run `update meaning_vectors_fill set paused = false;`, because no migration lifts the pause of step 2.

5. Wait until `select indexrelid::regclass from pg_index where indrelid = 'public.<partition>'::regclass and indisvalid;` names every graph of each partition again.
   Without `indisvalid` the query also names a graph whose build still runs.
   Then wait until a later log line `dispatch: meaning vector prewarm session read` says `graphs_left` 0: that number counts the graphs that are built and not yet warm, and leaves a missing graph out.

6. Turn the arms on again, where step 1 turned them off.
   With the arms on before the graphs are warm, a search can run out of its time for walks of cold graphs, leave large slices of issues or asks out and mark its answer `meaning_partial`.

While a document or comment graph is missing and the arms are on, a search that would walk it leaves that slice out and marks its answer `meaning_partial`.
It reads a slice whose issue or ask graph is missing exactly instead, which takes longer.

### The test of a search's condition

A search with quotes, an OR or an excluded word keeps the rows that meet its condition and hold a word that it ranks by.
Where it ranks by every word that the condition asks for, a row that meets the condition holds such a word, and PostgreSQL drops the second test while it plans.
That test opens the stored word list of each row. A condition without an order of words is answered by the index by words alone, and a phrase has opened the list once already.

### The pages of a phrase after a restart

A search with quotes tests the words of every row that holds them all, and long texts lie apart from the table, so it can read hundreds of thousands of pages.
After a restart of the database's machine all of them are on the disk.
On a copy of production without uploaded files, two such searches then took 12 s with four worker processes, and about 1 s with the pages in memory.

With `DISPATCH_SEARCH_KEYWORD_LIST=one`, one `worker` process reads these pages once after each start of the database (`RunSearchPagesWarm`): the index of the long texts, the table, the long texts and `search_items_search`, in this order.
It reads them with the mode `read` of `pg_prewarm`, which fills the memory of the machine and leaves shared buffers to the graphs.
`search_items_search` comes last, because a phrase reads only a few hundred of its pages.
The pass reads no more than `DISPATCH_SEARCH_PAGES_WARM_BYTES`, or than `effective_cache_size` where that is not set: it reads the relation that no longer fits from its start as far as there is room, and none after it.
`effective_cache_size` counts shared buffers too, and these pages have no place there, so it can be more than the machine has for them.
Then the last pages read push out the first ones: set the setting to the memory that the machine has left for its page cache, less a reserve.
It stops after 10 minutes, or where it has more than 24 GB to read, after the time that they take at 40 MB/s.
It holds its lease as long as it runs: the lease belongs to its session and has no limit of time, and no other process begins a pass meanwhile.
A pass in which a read fails is not recorded: the process tries again a minute later, three times at most for one start of the database.
It cannot tell whether the machine restarted or PostgreSQL alone, so it also reads pages that are still in memory.

The pass needs the extension `pg_prewarm`, as the prewarm below does.
Where Dispatch's login may not create it, the pass logs that and reads nothing.
At its end it logs `dispatch: read the pages of search_items into the memory of the database's machine`, with the bytes and the seconds.
Its field `complete` is true when the pass read all four relations to their ends.
Otherwise `left_out` names each relation that it did not, with the bytes left and the reason: `no room in memory` where the limit of bytes leaves them out, `out of time` where the limit of time does.
A pass in which a read failed does not write this line.
After the third failed pass the process logs `dispatch: reading the pages of search_items failed too often for this start of the database; this process does not try again before the next one`.

### Shared buffers and the prewarm

A walk is fast only while its graph and the rows it reads beside it are in shared buffers: in the one-graph measurement, two fully cold meaning-arm queries took 59.2 and 21.8 seconds after a preceding query hit its 60-second statement timeout.
Before you turn `DISPATCH_MEANING_VECTOR_ARMS` on in production, provide the embeddings cleanup and a 104 GiB database tier, and wait until the prewarm has recorded the graphs warm.
The prewarm needs the extension `pg_prewarm`, which is not a trusted one.
Where Dispatch's login may not create it, the pass logs that once and every large graph stays cold, until a superuser runs `create extension pg_prewarm;` in Dispatch's database.

While the switch is off, a search of the present whose request sends the header `Dispatch-Meaning-Vector-Arms: on` runs the arms for itself alone once the fill is done, so a deployment can compare its answers with the same search's without the header before it turns the switch on.
With the header's value `all`, whatever the switch says, the search also runs the arms of comments and documents, which the switch leaves out.
`envoy_dispatch_search_degraded_total` counts none of such a search's marks.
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
PostgreSQL prunes no partition by a value it takes from a row, nor by an `or` of two `= any` tests, so the candidate statement names the projects in one array beside the join's own project test, which looks redundant and is not.
Near-duplicate vectors can end a walk before its limit whatever its settings, so a short walk does not show that a slice holds no more rows.
Test whether a rebuild swapped the graph both in the walk's statement and after it: a test in an earlier statement can still see the old graph once after a swap, and only the later one sees a swap that came once the walk was planned.
Keep the `+ 0` on the distance in the exact read of `embeddings` at a past time, because the planner can answer an order by the bare distance from the kind's graph, which is an approximate walk.
Keep the `limit` or `offset 0` of the count pass's lateral reads and the `limit 1` of the arms' owner reads, because PostgreSQL can otherwise flatten such a read into a plain join, and scan or hash a whole table where each row needs one probe.
A slice of comments or documents is read exactly up to 10,000 copies: to order that many comment copies by their full distance took about 43 ms, and 20,000 about 194 ms.
PostgreSQL refuses a statement that names a higher parameter and leaves a lower one out, so a bound parameter that a statement does not use stands in `meaning_arms_unread`.
Keep `meaningVectorArmKinds` joined in its own initializer, not filled by other initializers: Go initializes a package variable only after the variables that its initializer refers to, so a statement written at package initialization could otherwise miss an arm.

A search filtered by status, author or date first counts the passing windows of its large comment and document slices, because a walk with a filter in it can end long before its limit where few windows pass, and no filter field is copied to `meaning_vectors`.
The count lists each project's items by an index that starts with the project, and stops after `FilteredPassRows` of them; keep its test that an item is live inside that limit, because the items of deleted documents and comments would otherwise use it up.
The count runs with `enable_bitmapscan` off, because a bitmap scan reads every index entry that matches before it returns a row, so the row limit could not stop it: on 31 December 2026, in a test project of 413,492 comments, it read all 83,210 entries of one author for a limit of 32,408.
Only a complete count shows that a short walk missed nothing, and only by the windows' ids, because equal counts prove no equal rows.

In a filtered search of issues or asks, a vector read by its item costs as much as 2.0 to 3.8 vectors that a walk tests, measured on 30 December 2026 in projects of 10,396 and 103,960 issues, 21,454 and 214,537 asks, and 53,000 and 525,642 messages.
`meaningKeptVectorWalkRows` holds that cost as 3, so measure it again when the vectors' width, their storage or the statement that reads them changes.
Issues filtered by dates alone cost more than that, because no index holds an issue's last change and the list reads every issue of the project.
A list of asks by a status that most asks have is given up late, because it looks them up issue by issue: with nothing cached, 95 of 100 such lists ended within about 0.15 s in the smaller of these projects and within 0.6 s in the larger, and with cached pages within 0.05 s.

Read a project's items by author or date with a range over the index's columns (`MeaningItemsOfAuthor`, `meaningItemsWritten`), not with one test for the project and one for the kind.
The primary key of `search_items` starts with the kind, and PostgreSQL chose it for two separate tests where one author wrote most items: it read the items of every project and then dropped the others.
PostgreSQL estimates such a range by its first column alone, so it cannot tell which of an author's items, the items of some dates and the issues in a status are the fewest.
`keptItems` therefore fixes the order of a filter that tests items and their issues: it starts from the author's items if they are no more than the list may hold, otherwise from the asks of the dates if they are, and otherwise from the issues.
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

## The locks of a delivery attempt

An attempt to deliver a post is a row of `comment_deliveries`.
Its row in `delivery_intents` queues it for the relay, and a row of `kept_delivery_expiries` records that a copy kept for a role ran out.
Each write of them takes its locks in this order, and skips those that it does not need:

1. the issue or document of the post (`LockOwners`)

2. the post

3. the attempt, and several attempts in the order of post, target and number

4. the attempt's row in `delivery_intents`, or the notice in `kept_delivery_expiries`

5. the publisher hold's row in `duty_holds`

The post comes before the attempt because a Stop of a session locks its posts first (`lockWithdrawnPosts`).

- A write of a row in `delivery_intents` or of a notice locks the attempt also where it leaves the attempt as it is, where the attempt has ended, and where a transaction before it deleted the attempt: the lock then finds no row, and the write goes on.
  The transaction that opens an attempt holds it already.

- Take the lock in a statement of its own, such as `lockIntentAttemptTx` and `LockRoleAttempts` do.
  A statement that waits for a row reads that row anew and every other row as it was before the wait, so a lock inside the write would judge what the holder left by the old rows.
  In the opening of a write that takes its turn, `LockRows` only tries the lock and the opening runs again, so the end of a kept copy holds no issue while it waits for an attempt.

- A statement that writes attempts of several issues holds the lock of each issue, or writes one attempt for each commit, as the renewal of claims does (`renewPendingIntentClaims`).
  At the commit, each change of an attempt writes its issue's row of `comment_watermarks` (`comment_deliveries_watermark`), in an order that the order of the attempts does not decide.

- The rule is for the statements of the Go code.
  A trigger of the database that writes either table does not lock the attempt: `comments_row_security_propagate`, for one, passes a post's keys on to its notices behind the lock of the post alone.

- `PruneKeptDeliveryExpiries` takes no lock of an attempt: it deletes only notices that no attempt can need any more.

## Event delivery state

`event_delivery_state` owns `published_at`, `attempt_count`, `next_attempt_at`, `published_destinations`, `publish_error`, `refused_destinations`, `owed_keys` and `owed_seq`.
Its primary key is the event id, and no other index depends on those changing values.
`event_delivery_queue` owns the indexed outstanding schedule, while `event_delivery_publications` owns the publication order of people's words.

What each table holds, and why the nearest other table cannot hold it:

- `event_delivery_state`: how far the outbox is with one event.
  `events` cannot hold it, because each send would then write a new version of the event's row and of every index entry of it.

- `event_delivery_queue`: the events still to be sent, in the order of sending.
  `event_delivery_state` has neither the event's owner nor its time, and an index there on the time of the next try would end the update of its rows in place.

- `event_delivery_publications`: when an event with a person's words went out, for a session to resume its answers by.
  `event_delivery_state` has neither the event's type nor its author, so an index there would hold every event, and a resume would read through all of them.

The three `event_delivery*` views take every delivery value from those tables.
A null `owed_keys` means that no snapshot is known.

The outbox's two owed reads, of the oldest owed event and of the count by destination, list their events from `event_delivery_outstanding`, then look each one up by its id in `event_delivery` (`outbox/owed.go`).

An append writes its event's state row in its own statement.
Two triggers on `events` do the rest:

- `event_delivery_inserted` queues a new event, unless it is pending or published already, from the inserted row, and gives an event that the database writes itself, such as a controller feed of `append_controller_feed`, its state row.
  It runs `event_delivery_schedule`, which reads the event and its state back, only for a pending or a published event, or where a queue row of that id stood before.

- `event_delivery_source_changed` refreshes the schedule after a change of an event's payload, type, author, owner or time, which are what the schedule depends on.
  It locks the event's state row first, so it waits for a settlement of the same event that has not committed, and it replaces no delivery value.

The five trigger functions of the delivery state run as their owner, so a write by a role from which a row policy hides the event still schedules it.
The publisher's `event_delivery_record` function keeps settlement, recipients and graph rows atomic, locks event ids in order and writes no unchanged delivery state.
The outbox adds a late copy's session to an event that is published already, so it locks the state rows through `event_delivery_lock`, in the same order, and writes the destinations itself.

A build from before `legion-envoy-v102.0.0` does not run on this schema, because it reads or writes delivery columns of `events` that migration `20270101230812` dropped, and going back to one needs a backup from before that migration.
Migration `20270101185000` refuses a database that holds an event without a state row, with SQLSTATE `55000`: [Running Dispatch](../../../../../docs/site/src/content/docs/dispatch/running-dispatch.md#migrations) says how to finish the copy first.
Its `.down.sql` cannot run on this schema, because it reads the columns and the table that `20270101230812` and `20270101230813` drop: going back past `legion-envoy-v102.0.0` needs a backup.

The physical-write harness in `outbox/delivery_write_cost_test.go` runs the actual product entry points with 1,000 and 10,000 completed history events, twenty owners and forty foreground events.
Compare the logged workload digests of two runs before comparing their costs.
The history sizes describe this fixture's populations, not a production population or a shared ten-times load run.
The history type distribution is skewed: all completed person messages belong to T-10 and T-20, while T-1's holder query sees no completed person-message history.
This fixture does not claim balanced person-message history across owners.

`outbox_delivery_cost_current_test` and `outbox_delivery_cost_ten_times_test` each run one history size serially with their own PostgreSQL service.
Run the two with `bazel test` on their labels in `//packages/envoy/internal/dispatch/outbox`.
Each root keeps the default 60-second case cap, and each part has a 60-second deadline.

Each physical interval records every public table's inserts, updates, deletes, HOT and new-page updates, live/dead estimates, heap/index/total bytes and maintenance counters, with aggregate totals.
It separates history import, broker append with its insert trigger, deterministic timestamp setup, catch-up writes and each settlement phase.
It preserves table reloptions and reports the settings that affect WAL, insert-LSN distance, `pg_stat_wal`, checkpoint counts, autovacuum workers and other active or uninspectable clients.
Before the initial physical check, a bounded wait lets other clients, including a previous fixture's asynchronous database drop, become idle.
Each Before snapshot is read inside that bounded wait until the accepted snapshot sees no active or uninspectable client.
The After snapshot still fails on an active or uninspectable client; the wait does not widen the 60-second case cap.
WAL is a bounded server aggregate that includes background work; endpoint observations cannot exclude a client or maintenance operation that begins and ends between them.
Use an isolated server for each selected part, retain that isolation evidence, and read checkpoint and maintenance changes with the result.
The test server sets `full_page_writes=off`, so these WAL figures exclude full-page images.
Table counters and dead/live rows are cumulative statistics and estimates, while relation sizes change in page-sized steps.
One 40-event settlement interval is a fixed workload observation, with no warm/cold or sustained-throughput claim.

The tracer labels calls at their production entry points and captures query and batch statements.
Custom and generic plans run in separate fresh databases with matching history and replay the captured statements in order, committing their effects there.
They never replay writes on the physical-measurement database.
The replay uses named prepared statements, PostgreSQL-inferred parameter OIDs and `EXPLAIN (ANALYZE, BUFFERS, WAL, FORMAT JSON) EXECUTE`.
It retains one plan per distinct SQL statement per entry-point label and executes repetitions in order.
Plans include ordinary fresh, future and due retry/owner-window claims, next retry, oldest unsent, both owed reads, the combined mention-copy rule, answers position, published/unpublished recipient catch-up, append and settlement.
Nested function and trigger statements are charged to physical intervals but do not receive independent plans from this tracer.
An entry point outside these families needs a measurement of its own.

`TestTheOwedReadsLookUpTheirOwnEventsAsHistoryGrows` holds both owed reads to one keyed lookup in `events` and in `event_delivery_state` for each owed event, over 1,000 and 10,000 published events, under custom and generic plans.
`TestTheOwedCursorsAvoidPublishedHistoryScans` checks the plans of the two cursors that the reads declare.
Both run in `//packages/envoy/internal/dispatch/outbox:outbox_owed_test`.

Each settlement phase checks committed events' `xmin`, `ctid` and full row values, and all-table counters reject any update to `events` in it.
Unchanged release and owed snapshots must leave all tables write-free and authoritative row versions unchanged.
Repeating a completed outcome writes no row.
The idle fixture asserts no claim scan and no delivery-table write during twelve seconds at rest, counts the five-second oldest-unsent reader separately, and proves its counters with a later commit/settlement.
It registers no metrics, so the count by destination does not run there.
Expiry passes keep their thirty-second cadence; intent adoption is not wired by that fixture and remains a separate production periodic path.
The idle fixture never advances its fake hold clock, so lease renewal activity and cost are unmeasured.
`outbox/fault_resend_test.go` loses a send, its answer or the record of a batch on a real NATS server.
It proves that a retry stores a lost copy once and in order, that a resend after the stream's duplicate window keeps its event id and sequence, and that an event past the dead-letter threshold is still published.
It requires each committed event row unchanged after each fault.
`outbox/delivery_state_faults_test.go` covers failed records, takeovers and a death between acknowledgement and record.
`store/delivery_state_only_migration_test.go` holds migration `20270101185000` to its refusal of an event without state.
`store/delivery_columns_gone_test.go` holds the two triggers, and the schema to the absence of what the two migrations after it drop.
