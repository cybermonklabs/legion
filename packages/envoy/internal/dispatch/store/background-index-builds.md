# Background index builds

**An index of a marked build that the release path did not build is owed, unless the release retires it, and a background job of each process whose roles include `worker` builds it.**
The store's owable set (`Store.OwableIndexes`) is each marked build of its migration set, the embedded set, less those whose index `store.RetiredIndexes` retires.
In a build with `-tags testhooks`, `store.WithExtraMigrations` adds files to that set and `store.WithRetiredIndexes` retires more indexes.
Retirement takes an index out of that set ([Retired indexes](README.md#retired-indexes)), and so does a newest baseline that covers its migration: the job no longer builds such an index where it is absent or INVALID, so build it by hand by its definition in the baseline.
The store reads no later migration's SQL to find a drop, and the owed set has no filter on whether an index's table stands.
The owed set (`Store.OwedIndexes`) is each owable index whose version `schema_migrations` records and of whose name the catalog reads no index on its table (`pg_index.indrelid`) as built: valid, ready, live and, for a unique build, unique (`pgmigrate.BuiltIndexSQL`, the test by which the runner's build skips an index).
So neither a valid index of the name on another table nor a valid index of a unique build's name that is not unique hides an owed build, and the job's build refuses each (`*pgmigrate.IndexNameTakenError`).
Each is owed since its version's `applied_at`, and its age is read on the database's clock, so a host whose clock is off neither hides nor invents one.
An index an operator built by hand is not owed where the catalog reads it as built, and one dropped by hand or by its down file is owed again.
Run no statement of an owed index by hand, which would race the job's build.
A marked build whose version is not recorded is not owed.

**The job holds a key of its own and builds one index at a time, on one session.**
`platform.RunOwedIndexBuild` runs as the `owed index build` job of a process whose roles include `worker` (`jobs` in `cmd/dispatch/roles.go`), which every process is where no roles are set.
It starts once the process serves, never before, so it holds neither the boot nor readiness, and runs a round each minute (`platform.OwedIndexBuildRetry`) until the process stops.
Each round calls `Store.BuildOwedIndexes`, which answers at once, taking no key, where nothing is owed.
Each round also ends with a look at the [index of common word pairs](README.md#the-index-of-common-word-pairs), and turns its statistics off where they are on.
Otherwise it tries `store.OwedIndexLockKey` once, session-level, on one connection of the background index builds' pool (`Pool.IndexBuilds`), and builds nothing where another session holds it (`store.ErrOwedIndexBuildHeld`); it never waits for the key.
That pool holds `store.IndexBuildConnections` connections: two for each of the job and the search index build, the build's session and the lock watch that reads what that session waits for, and one for the session of the meaning graph pass, whose builds run on the system pool, the larger part of the shared pool (`Pool.SharedParts`).
In a process whose roles include `worker` the shared pool's setting (`DISPATCH_POOL_SIZE_SHARED`, 48 by default) counts those connections whether it is set or not: the shared pool holds the setting less them, 42 by default, and a setting below 11 is refused, so under one setting the two pools together hold what the shared pool alone holds where the roles leave out `worker`, and a store of those roles builds on the shared pool.
On that session alone it sets `application_name` to `store.IndexBuildApplication` (`dispatch-index-build`) and `statement_timeout` to 0, whatever the role's default, and it runs every build and every drop of the round there.
The connection never goes back to the pool: the round frees the key and closes the connection, so the session that set the name serves nothing else.
The name alone does not mark the job's session, since a connection setting or a role's default (`ALTER ROLE ... SET application_name`) can give it to any session: a migration run's cancel takes a session for the job's only where it also holds the job's key (below).
Each build is the migration's own statement, through the runner's concurrent build and its build settings (`pgmigrate.Locking.ExecNonTransactionalWith`), with each lock wait bounded at 2147483647 ms, the largest `lock_timeout` Postgres takes, so a build that waits behind a long transaction keeps its place and its scans.
It builds in version order.
An index whose build failed in a way a retry may fix goes after the others at each later round until a round builds it, so one failing index holds no later one behind it.
It logs `dispatch: building an owed index` (`index`, `table`, `owed_since`) right before the build's statement, and `dispatch: built an owed index` (`index`, `table`, `took`).
While the build waits, its lock watch reads once a minute what it waits for, and logs `dispatch: a session holds up an owed index build` at INFO (`migration`, `index`, `table`, `mode`, `object`, `pid`, `holder`) once for each session it finds in the way.
A round that another session held off or that deferred an index logs `dispatch: the owed index build waits; trying again later` at INFO, with why.

**A build outlives its process.**
Once a build's statement is sent, an end of the job's context, as a process's stop ends it, leaves the build running in its backend (`buildOutlivingContext`), which holds the key until the build ends, so the next process finds the key held and leaves the build alone.
Where such a build ends with a failure that no retry fixes while the process still runs, the process writes that failure's line, `dispatch: an index build failed` (below), in place of the line that ends an outlived build; another error gets that line, as a search index build's does (`logOutlivedBuildEnd`), except a proven early cancellation, which is logged at INFO for a later pass.
The build is still lost where the server stops, restarts or fails over, where an operator cancels its backend, and where a migration run cancels it (below).

**The job defers to other builds and gives way to a migration run.**
Before each drop of a leftover and before each build, it reads on its session, in the current database alone: whether a session holds `store.SearchIndexLockKey`, the meaning vector index build's key (`MVECIDXB`) or `store.MeaningGraphBuildsKey`, which the backend of each graph build holds to its end though its process has stopped, since a search index build, `envoy-dispatch migrate`'s among them, or a meaning graph build would otherwise wait in its last phase for the snapshot of the job's statement, which a build of any index holds while it queues for its lock; whether another session builds a partial or expression index (a progress row it cannot read counts as one), whose table scan a concurrent build's last wait would wait for; and whether another session builds an index of its table.
Any of them defers the index to a later round (`store.ErrIndexBuildDeferred`).
The build reads them again right before its statement, once the runner has set the session up and looked for a leftover (`pgmigrate.ExecOptions.Before`), since the leftover's drop can wait minutes, and defers the index the same way, as it does where an index of its name arrived in between.
Each read names the index's table as the migration's statement does, resolved through the session's `search_path`; where that is a relation other than the table the owed set names, the job builds nothing and fails the index (below).
The search and meaning-vector index builds defer the same way while another session builds a partial or expression index, by a read before the build and a read right before its statement; a graph build's reads pass over the sessions that hold `store.MeaningGraphBuildsKey`, so graphs build side by side.
A pass of graph builds that has built no graph yet starts none while the owed set holds an index owed for less than six hours (`platform.IndexBuildOverdueAfter`), or a search index has been missing for less than that.
Once it has built one, it starts no further graph while an index is owed or a search index is missing at any age.
So this job and the search index build get their turn between two graphs, and an index that never builds does not stop the graphs.
Each process counts how long a search index has been missing from when a pass of its own first found it so, not from the index's first-try row (below), so a restart starts those six hours again.
Each of the job, the search and meaning-vector index builds and the index retirement takes its own key, a graph build `store.MeaningGraphBuildsKey` on its own session, and then, before each of its builds or drops, reads keys of the others and defers where a session holds one: the job reads the search and meaning-vector builds' keys and the graph builds' (above); the search index build reads the job's and the graph builds', once for each index, before its first drop or build of that index and not again before the drop that follows a swap; a graph build reads the job's, the search build's (`store.SearchIndexLockKey`) and the retirement's (`store.IndexRetirementLockKey`); and the retirement reads the search build's and the graph builds', and for a retired graph of a partition the meaning-vector build's too.
The search index build takes the meaning-vector build's key (`MVECIDXB`) and the retirement's (`store.IndexRetirementLockKey`) as well, with a try on its session before its first build or drop, defers where another session holds either, and holds both until it ends, when it frees them on its session before it closes the session, as it frees its own key.
A build or a drop that queues for its table's lock holds a snapshot that the other's last wait would wait for, and each takes its key before it reads the other's, so of two that read each other's keys and overlap, one always finds the other's key held, and neither waits for the other's statement.
The retirement does not read the job's key, and the job does not read the retirement's, so a queued drop of the retirement can delay the last wait of one of the job's builds.
That build does not fail: the drop holds its snapshot only while it waits for its table's lock, at most `pgmigrate.IndexBuildLockTimeout`, and it began to wait before the build did, under a bound no longer than the build's.
On the table of a running build the retirement sends no drop at all ([Retired indexes](README.md#retired-indexes)).
A process of the release before this one reads none of these keys, and its meaning-vector build and its retirement take their own keys without reading the search build's: so the search index build takes those two keys rather than reading them, and such a process finds its key held and starts nothing while the search index build runs.
A migration run takes no key the job reads, so the job may start a build between two migrations of one run.
The run's lock watch cancels the job's session wherever `pg_blocking_pids` names it as blocking a migration's wait for a relation lock, by its build or by its drop, from the watch's first reading, and logs `pgmigrate: cancelled a background index build or vacuum that blocked the migration, which gives way to it` at WARNING (`migration`, `index`, `table`, `pid`, `mode`).
It takes a session for the job's only where the session carries the job's `application_name` and holds a key of `pgmigrate.Locking.GiveWayKeys`: the job's, the search, meaning-vector and retirement tasks', or `store.MeaningGraphBuildsKey`, which each graph build's own session holds.
A VACUUM of the HNSW freeze pass gives way in the same way: during it the pass's session carries that name, and for the whole pass it holds its work guard, which the run reads in its form of two ints.
The pass logs the heap with the outcome `gave_way`, and the next hourly pass takes it again if it is still due.
It cancels nothing at any other wait, so a small build of the run on another table that waits for the job's build to end its scan spends the run's budget and is recorded as owed (above), and the job's build goes on.
The vacuum after a baseline gives way the same way where it finds its table taken (`pgmigrate.Locking.GiveWayOn`).
An attempt of the run that loses a deadlock, whatever session it was with, whether a transactional migration's, its first lock, a marked drop or a marked build the step builds with no budget, is tried again within the run's retry budget; a small build under the budget that deadlocks with any session, the job's or another's, is recorded as owed instead (above).
The cancel, `pg_cancel_backend`, needs the runner's login to be the job's role or a member of `pg_signal_backend`; where the runner may not cancel the session, Postgres refuses the watch's reading and the wait keeps its own bound.

**The job drops a leftover itself, on its own session, before it builds.**
An INVALID index of an owed name on its table, left by a build that failed, was cancelled or was cut short by the step's budget, is dropped first with `DROP INDEX CONCURRENTLY` (`pgmigrate.Locking.ExecIndexDrop`), logging `dispatch: dropping the INVALID index of an owed build` and `dispatch: dropped the INVALID index of an owed build`.
Each of the drop's lock waits is bounded at `pgmigrate.IndexBuildLockTimeout`, five minutes, and its statement at `pgmigrate.IndexBuildStatementTimeout`, ten minutes, as the retirement's drops are.
The drop's last check, on its session just before it sends the statement, repeats the read above: a refused or timed-out drop defers the index, which that round does not build, and a table that now resolves to a relation other than the owed index's table fails the index (below), with nothing dropped.
A drop, or its last check, that fails in a class no retry fixes, such as 42501 where the job's login does not own the index, fails the index too.
A leftover that arrives after the job's read is not dropped by the build's own read: the build defers it to a later round's drop.

**A failure that no retry fixes is told and its index dropped.**
SQLSTATE classes 22, 23, 42 and 54, `0A000`, and the runner's refusal of a relation of the index's name that is not the index it would build (`*pgmigrate.IndexNameTakenError`) come back as a `*store.IndexBuildFailure`, at which the job writes `dispatch: an index build failed` at ERROR (`index`, `table`, `sqlstate`, empty for the typed refusal, and `error`) and builds that index no more until another process of the job starts.
A build whose table a later migration dropped or renamed fails so with SQLSTATE 42P01, and one whose column a later migration dropped with 42703.
So does a failure of those classes of the job's read of the index's state, such as 42501 where the job's login may not use the index's schema, or of the drop of its leftover, and a statement whose table the session resolves to a relation other than the owed index's table, with an empty `sqlstate`: for each, nothing is built or dropped, and at the later rounds of the process, which leave the index alone, the same failure defers it instead.
The job drops the INVALID index a failed build left, on its session, at once where no other build of the table is in progress, and otherwise at the first round whose reads before a leftover's drop (above) defer it no more: no other build of its table, no session that holds `store.SearchIndexLockKey`, `MVECIDXB` or `store.MeaningGraphBuildsKey`, and no partial or expression build; until then a failed unique index refuses each write that repeats its key.
A build that failed before its statement was sent, at its last check or by the runner's refusal, left no index, and nothing is dropped.
The fix of the typed refusal is a release that declares the same index under a new name in a marked migration of its own and retires the old name ([Retired indexes](README.md#retired-indexes)); no migration renames or drops the other relation.
Any other failure, a lock timeout, a cancel and a broken connection among them, comes back as a `*store.OwedIndexRetry`, at which the job logs `dispatch: an owed index build did not finish; trying again later` at WARNING and tries the index again after the others.
The job knows an index by its schema and its name held apart (`store.IndexName`), so no quoted name that holds a dot stands for another.

**Every process reports an index owed too long.**
`platform.RunIndexBuildOverdueCheck`, the `index build overdue check` job of every role, reads `Store.OwedIndexes` and `Store.DeclaredIndexes` as the process starts and then once an hour (`platform.IndexBuildOverdueEvery`), in every process, whether or not it runs the job.
At each read it writes `dispatch: an index build is overdue` at ERROR (`index`, `table`, `owed_since`, `building`) once for each index owed for more than six hours (`platform.IndexBuildOverdueAfter`), one line where both reads hold the index.
A read that fails logs `dispatch: reading the owed index builds failed` at ERROR, and the other read's lines are still written.
Before each read it settles the first-try rows (`Store.SettleFirstTries`, below).
Where that fails it logs `dispatch: clearing the first tries of settled index builds failed` at ERROR and reads all the same, so a line can then name an index whose row it would have deleted.
The failed and overdue lines are the contract with the deployment's two alert policies, which select a line by its level and its message alone, so their words, fields and rate change only with those policies.

**The declarations outlive a roll back.**
The runner creates `index_build_declarations` as it prepares `schema_migrations`, beside that table, so every run can write it; `pgmigrate`'s version tables, and so cipherd's, stay as they are.
The step writes a marked build's row, built in the step or owed, in the transaction that records its version: the version, the index's schema, table and name, `unique_build`, whether the build is unique, and `owed_since`, the version's `applied_at`.
It writes none for an index that the set it runs retires.
A row records what a build declared and no state of the build: the catalog decides at each read whether the index is built, so a hand build, a restore or a clone cannot leave the table wrong.
Each read of the declarations (`Store.DeclaredIndexes`) answers each row of whose index the catalog reads no index on the row's own table as built, by the row's `unique_build`, except a row whose index the reading build retires.
It writes nothing: `Store.SettleFirstTries` deletes the version-zero first-try rows of built indexes, and neither deletes a migration's declaration.
Where the table does not stand, as on a database no migration run of this build has reached yet, which a step-on process reads while it waits for its release prerequisites, the read answers no row and creates nothing, so the process's own owed set still writes its lines.
A migration declaration goes when a release retires its index: the retirement (`Store.RetireIndexes`) deletes the rows of the indexes its build retires, by schema and name, before its drops.
It also goes when a run finds the index built and its set holds no file of the migration, which the newest baseline covers: from then on a migration can drop that index, its column or its table as it can on a database made from the baseline.
So the overdue check of an earlier build reports an index that only a later build declared and that is not valid, after a roll back onto it, beside a migrating operator command from a newer image, or while a release's new pods never become ready, while only a build whose set declares the index builds it.
A database migrated from empty starts from the set's newest baseline, which covers all four landed marked builds whose indexes later migrations drop, and those drops: none of the four builds runs there.
The step writes no row for an index that the set retires (`TestAMigrationFromEmptyDeclaresNoIndexItsSetRetires`).
A database that still owes the build of a version that the baseline names, and whose file is gone from the set, is refused before a run changes anything ([Migrations](../../../../../docs/site/src/content/docs/dispatch/running-dispatch.md#migrations)).

**Search and meaning-vector builds record their first try.**
The row has version zero, and `owed_since` is the time of that first try.
A later try leaves that time unchanged, including one held back by another build or migration.
A search index pass records each missing index it would build before it reads a key or another build.
A meaning-vector pass has many graphs to build, one or a few at a time, so a graph's first try is its first turn: the pass records the graph when it is the next to build, before it reads the owed set, a key or another build for it.
So a graph does not count the time of the graphs before it, and a long queue that moves is not overdue.
A pass builds no graph without its row: where the project stays busy for 1 s, or the graph's partition for 500 ms, the pass leaves the graph out, says so at INFO and goes on to the next one, and a later pass takes it up.
The pass ends where no connection comes for the row within that second, and at any other failure to write it.
A search index whose definition changes is recorded under the name its replacement is built by, `<name>_next`, and the swap of the names deletes that row in its own transaction.
Where a finished `<name>_next` of another definition stands, the pass drops it and writes the row right after, before the new build, so the time before that drop is not counted.
The task and each process's overdue check delete the row once the catalog reads its index valid; a try after a later drop starts its own time.
A task also deletes a row it no longer needs, such as a BM25 index when neither the process's ranking nor the database's installed `pg_textsearch` needs it, or a partition that is gone.
A worker clears settled search rows at start even when it needs no build pass, and again once its build task finds every search index built.
A pass can write the row of `<name>_next` just after another worker swapped the names, and no index of that name would ever settle that row.
While the fill of `meaning_vectors` is paused or not done, no graph is built, so the pass and the overdue check delete the row of each graph and of their queue, and write none.

**One row stands for the queue of the meaning graphs.**
Graphs can wait while none of them has a row, since no worker process runs or since each pass ends before a graph has its turn.
The hourly check of every process then writes a row with the index `meaning_vectors_*_hnsw` and the table `meaning_vectors`, which name no graph.
The transaction that writes a graph's row deletes it, and so does the check once no graph waits; a pass that ends before a turn leaves it, with its time.
So an overdue line that names `public.meaning_vectors_*_hnsw` says that for six hours graphs have waited and none has had a turn: look for a running worker process, and for the INFO or ERROR line with which each of its passes ends.

**After a rollback to a release that writes no first tries, delete them by hand.**
Such a release deletes no row of version zero.
A graph's row names its partition, and so the project's key: where the project turns private on that release, the row stays and `dispatch_reader` can still read the key.
That release also writes the overdue line each hour for each such row whose index it does not find valid, such as the queue's row, the `<name>_next` of a changed definition or a graph whose partition it dropped.
So once no process of the newer release runs, delete every row of version zero, not only the queue's:

```sql
delete from public.index_build_declarations where version = 0;
```

A release that knows the rows writes those that it needs again, with a new time.

**The other tasks give way, except each BM25 scan.**
Search, meaning-vector and retirement sessions carry `dispatch-index-build`, keep their own advisory keys and close rather than return those named connections to a pool.
So does the session of each graph build, under `store.MeaningGraphBuildsKey`.
A migration cancels only the sessions that hold up its lock: the graph build on the partition it waits for, or the pass's own session, the coordinator, while that counts, marks or analyzes the partition.
The pass then starts no more graphs, lets its running ones end and answers `store.ErrIndexBuildGaveWay`, or a graph's failure alone where one failed.
The concurrent executor classifies SQLSTATE 57014 using the effective `statement_timeout` and the elapsed time of that SQL operation before settings restore, never PostgreSQL's localized error text.
The coordinator's plain statements, which that executor does not run, get the same test from `coordinatorStatement`.
Cancellation observed before a known bound, or with that bound disabled, is a give-way outcome, not a failure, and the task retries at its next pass.
An unknown or reached bound remains a failure.
The cancel can also land on a short statement of the task's session just before or after the build or drop, such as a `SET`, the delete of a first-try row or the read before a `bm25` build.
The task then writes its own failure line once, and its next pass takes up what is still left.
A delayed answer counts toward that elapsed time, so it can make an early cancellation a failure, never an own-bound failure a give-way.
Each BM25 statement sets `dispatch-search-bm25-build` after its leftover's drop and before reading the migration-run key, then restores the job's name after the statement.
A run holds that shared key on a connection outside the pool through every retry pause, renews it every 20 seconds, and sets a 60-second idle timeout.
The search session reads that key and lock waits on `search_items` before every BM25 statement, starting none while either stands.
A migration that uses up its tries behind a BM25 build names the build, its backend and the other BM25 builds still owed, a change of a definition among them; the running version keeps serving.

**An operator reads a build's progress, and stops it, by its backend.**
This read-only query shows each build or drop of the four tasks in the database, the job, the search and meaning-vector index builds and the index retirement:

```sql
select a.pid, a.query_start, p.phase, p.relid::regclass as "table", p.index_relid::regclass as index,
    p.lockers_done, p.lockers_total, p.blocks_done, p.blocks_total, p.tuples_done, p.tuples_total,
    pg_blocking_pids(a.pid) as held_up_by, a.query
from pg_stat_activity a left join pg_stat_progress_create_index p on p.pid = a.pid
where a.application_name in ('dispatch-index-build', 'dispatch-search-bm25-build') and a.datname = current_database()
  and exists (select from pg_locks k where k.pid = a.pid and k.database = a.datid and k.locktype = 'advisory'
    and k.granted and k.objsubid = 1 and (k.classid, k.objid) in (
      (1331119428, 1229215810), (1397900104, 1229215810), (1297499459, 1229215810), (1296519745, 1346912836), (1380275273, 1380272472)));
```

Its last condition asks for one of the tasks' advisory keys, the five of `pgmigrate.Locking.GiveWayKeys` that a build or a drop holds, in two halves each, because a role or database default can give another session the job's name.
A session that holds its key between two statements is listed too, with the last statement it ran.

To see what holds a build up, read `held_up_by`, the pids of the sessions it waits for: the build goes on by itself once their transactions end.
The job's `dispatch: a session holds up an owed index build` lines name each such session in `holder`, with its pid, user, application, state and the age of its transaction.
Only the process that started the build writes those lines, so for a build that runs on after its process stopped, read the query alone.

To stop a build, cancel its backend (`select pg_cancel_backend(<pid>)`): the job builds the index again at its next round, its WARNING line and, past six hours, the overdue line show it, and only a release that retires the index ends it for good.
Do not stop a build because of the line `dispatch: meaning vector owner repair stalled`, even where its `blocking_pid` is the build's backend: the repair goes on by itself once the build ends, and a stopped build starts again from its first row.

A roll back to a release that has no background index build stops the job and the overdue check: no process builds the owed indexes, and none reports them.
The next release that has both goes on with them, and an index's age still counts from the first record of its version (`owed_since`).

**A later migration leaves a marked build's index alone while the set holds the build's file.**
A later migration names an index of such a build only through `if exists`, and takes it away only by its retirement ([Retired indexes](README.md#retired-indexes)); no program reads a later migration's SQL.
`TestTheEmbeddedSetAppliesWithItsMarkedBuildsOwed` (`owed_set_migrations_test.go`) migrates an empty database, which starts from the set's baseline, and holds back every marked build that the baseline does not cover.
A later migration that relies on a held build fails to apply there, as it would in production (`TestALaterMigrationThatReliesOnAHeldBuildFails`): a foreign key, `using index` or `on conflict` on a held unique build's key, or an `alter index` of a held index.
The test then builds the whole owed set, and every index of that set has to be valid, so a later migration that renames or drops a table or a column that a build names fails there.
A change that drops such a table names the index in `indexesOfDroppedTables` ([`retired_indexes.go`](retired_indexes.go)), which retires it.
On a second database the step builds everything, and the owed set has to be empty, so a drop of the index of a build that the baseline does not cover, without its retirement, fails there.
The test cannot see a function body, or a branch of a `do` body, that no migration runs on an empty database, so the rule of [Migration guardrails](README.md#migration-guardrails), "A unique index on a large table is built concurrently too", covers only those.
In a deployment, a build whose table or column a later migration took away writes the failed line (above).

**Tests set the bound and the job's times.**
`dispatchd-test`, the Dispatch server built with `-tags testhooks`, takes `DISPATCH_TEST_LARGE_TABLE_BYTES` (`store.WithLargeTableBytes`), `DISPATCH_TEST_SMALL_INDEX_BUILD_BUDGET` (the budget `store.WithIndexBuildBudget` gives the server's start and `envoy-dispatch migrate` in place of `store.SmallIndexBuildBudget`; the operator's commands keep it) and `DISPATCH_TEST_MIGRATIONS` (`store.WithExtraMigrations`), which reach the store as options, since the store reads no environment.
It also takes `DISPATCH_TEST_INDEX_BUILD_RETRY`, `DISPATCH_TEST_INDEX_BUILD_OVERDUE` and `DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY`, which shorten the job's minute and the overdue check's age and interval, and `DISPATCH_TEST_INDEX_BUILD_JOB_OFF`, which starts no job in the process.
A store test shortens the job's lock bounds through the store's unexported fields.
