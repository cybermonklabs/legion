# Dispatch store

**Name a new migration for the UTC instant it was created.**
Use `migrations/<UTC timestamp>_<name>.up.sql`, with the timestamp in `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`).
Two open pull requests that take the next number can collide without a Git conflict, whereas timestamps from different seconds sort separately.
Give each migration's own `.up.sql` a header that describes it, as `0129_document_edit_notices.up.sql` does, rather than adding its description here, so concurrent migration authors do not edit one shared section.

Where two open pull requests each add a migration, T1 below T2, and T2 deploys before T1 merges, a deployed database applies T2 then T1, but a fresh database usually applies T1 then T2.
Do not depend on a migration in a concurrent pull request; write a migration that needs another's effect after that migration merges.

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
In a table with `Writer`, an entry that names no project takes the project of a session: of the agent that wrote it, of the agent that a message goes to, or of the agent whose conversation a file is put into. A delivery also takes the project of the agent that wrote its error text, and a definition that of the agent that answered it (`awaitedTextAuthorStep`). While that session has no row in `agent_sessions`, or a row without a project, the entry keeps no keys, and what its trigger found out about the recipient is not kept either (`awaitedSessionStep`).
The key fill makes the rows of the sessions and gives them their projects before it begins the entry's table. From that beginning on (`key_fills.started_at` of the table) a session without a project is known to have none, and the entry belongs to its writer alone.
A function that reads `agent_sessions` needs an entry in `sessionEntries` (`row_security_awaited_session_test.go`), or a reason why the lack of a row decides nothing.
The source of an issue that an agent holds has no target projects while its request stores no source of the kind `session` (`unnamedHolderStep`): the answer can name that agent, and once the agent lets the issue go, no row says who held it.
A source that names an agent has to be written before the one of the issue, and a source that is finished stays finished when an agent takes the issue later.

**A transaction that deletes a row after the rows below it takes that row for itself first.**
A trigger shares the row that it takes keys from (`for key share`). That conflicts with the delete of the row and with a change of a unique key of it, and with no other update.
The removal of a document (`api/artifact_removal.go`) is the one place that deletes in this order.

Where a deployment runs the migrate step (`envoy-dispatch migrate` under `DISPATCH_MIGRATE_STEP=on`) as a Job before its rollout, the Job's `activeDeadlineSeconds` bounds the whole run, its retries included, and counts the pod's start too: the wait for a node, the image pull and the start of the cloud-sql-proxy sidecar.
It ends the pod and not a statement that PostgreSQL already runs: a concurrent index build runs on and holds its lock, and the next Job waits for that lock.
The run's own work has what is left of that deadline after its pod has started and after any earlier attempt in the same Job, so plan everything that one run does, every pending migration and release pass included, against the deadline less the slowest start of the migrate pod seen on earlier applies.
A run that outlasts the deadline fails the Job, so the apply fails without rolling the app, and the earlier build serves on.
Data work that could outlast it runs outside a migration, in committed batches that a later attempt resumes: as a background job of the server, as the boot repairs do (`bootRepairJobs` in `packages/envoy/cmd/dispatch/boot_repairs.go`, each attempt under its lease through `duty.Exclusive`), or, where the release must not serve before it is done, as a release pass (`releasePasses` in `packages/envoy/cmd/dispatch/release_passes.go`), which runs in the same `envoy-dispatch migrate` run and under the same deadline.

## Migration guardrails

A migration that has run in production is not changed; a later migration corrects it.
Where it has run on other deployed databases alone, an edit that keeps its first identity in a `replaces` line can be reviewed if a later migration restores each of them and a test reaches the same end from every history.
Before it has run on any, or where it fails on a deployed database, an edit with its `replaces` line is allowed, and its author says what a database keeps that ran the first text.
The author writes it in the header of the edited file, and the reviewer asks for a later migration that clears it where it matters.
An edit that repairs a failed concurrent index build keeps the line `-- pgmigrate:non-transactional`, the index's name and its table; otherwise the failed build's invalid index stays.
A run that was killed can leave a finished index that no version records, and an edit does not replace it: the author looks at the table's indexes first, and where it stands, a later migration corrects it.
That migration builds the index under another name and then drops the old one, or drops the old one first, because the runner skips or refuses a build whose index name is taken; with `concurrently`, each step is a file of its own.
The statements of a baseline, and of a file that it covers, are not edited.
An edit leaves `earlierTexts` as it is, so the version table names the first text as applied, whichever text ran.
Squawk reads added files only, so the reviewer looks at the locks of an edited one.
`/healthz` names the commit that production runs, and `git cat-file -e <commit>:<path of the file>` tells whether that commit holds the file.
If it does, the migration has run, unless it is a deferred index whose build failed.
If it does not, the migration has not run, unless a later release was rolled back or ran only a part of its migrations; `schema_version` does not always show that, since a file that merged late runs first and leaves the number as it was.
[`envoy-dispatch versions`](../../../../../docs/site/src/content/docs/dispatch/running-dispatch.md#migrations), run with an image that holds the file, settles both: a migration that it does not list as pending has run, and the log of a failed run names the one that failed.
The author puts the answer in the pull request.
The author runs `envoy-dispatch versions` before an edit is accepted, because a commit without the file does not show that the migration has not run: `envoy-dispatch migrate` applies the migrations first, and where a later step of it fails, the old build goes on serving.

The runner bounds each lock wait of a transactional migration (`pgmigrate.LockTimeout`, `pgmigrate.FirstLockTimeout` for its first lock, or the `lock_timeout` that the migration sets itself) because PostgreSQL queues the later reads and writes of transactions that hold no lock on the table behind a waiting ACCESS EXCLUSIVE request for their table.
After a lock timeout it ends the attempt and releases its advisory key before it diagnoses the holders and pauses, so the queued requests can run.

A migration that goes on although something is wrong raises a `WARNING`: the runner logs its text at WARN under the name of the file (`pgmigrate.LogWarning`), so the text holds no words of a row.

**A rollback run by hand is one transaction.**
Run a `.down.sql` file with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1 --single-transaction -f <file>`, as the login that runs the server's migrations, and again where it ends on the lock timeout.
One exception is a file that drops an index `concurrently`, which PostgreSQL refuses inside a transaction: run it with the same command without `--single-transaction` and with `lock_timeout=0`, since its waits hold back no read or write.
Run `grep -li 'drop index concurrently' internal/dispatch/store/migrations/*.down.sql` from `packages/envoy` to find these rollback files.
A rollback that runs the down file of `20261223070200` or `20261223070300` must also delete two `schema_migrations` rows.
One is the file's own, or the next deploy skips that migration and the columns stay gone.
The other is that of `20261228150500`, which grants the role the columns of both and can run again, or the role cannot read the columns that the deploy makes.
A down file that drops a table also deletes the `schema_migrations` row of each later grant migration that names the table, as `20261220171500_issue_list_times.down.sql` does: the grants of such a migration can be repeated, and while its row stays, the next deploy makes the table unreadable to the role.
It deletes the row of a later migration that revokes one of the table's columns too, as `20261228154500_request_invocations.down.sql` does: while that row stays, the next deploy makes the column readable to the role.
Never delete the cutover's row: it revokes every grant of the role before it grants its own columns, so the later ones would be gone.

**A cold migration of the whole set stays under 20 s.**
`//packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test` counts the shared-buffer blocks that the migration of an empty database hits or reads, and fails above `coldMigrationBound`; it times nothing, and its result is cached on its inputs.
The bound is the 20 s figure of a calibration, rounded down to a thousand.
A calibration is `coldmigration --calibrate`, race-built and run against Bazel's PostgreSQL 18 in three CI jobs, each on an `ubuntu-24.04-arm` runner of its own, by pushing a branch whose name ends in `-cold-migration-calibration` and whose one extra commit copies `cmd/coldmigration/calibration.workflow.yaml` into `.github/workflows/`; the job with the lowest 20 s figure sets the figures.
The bound stands on the calibration of `44d6183d` ([run 52492620068](https://github.com/cybermonklabs/legion/actions/runs/52492620068), job 162394294075): T 2.826302242 s and B 760,299 blocks for the 74 migrations of the set as built, T_r 14.811826300 s and B_r 917,643 blocks for the whole set's 955 files without its baselines, T_t 5.937797400 s and B_t 363,259 blocks for their newest 300 files, and c 1.634590581 × 10⁻⁵ s a block, the dearer of T_r / B_r and T_t / B_t.
The n s figure is the lower of B × n / T and B + (n − T) / c: 1,321,521 blocks for 12 s and 1,810,941 for 20 s, so the bound is 1,810,000.
A new baseline needs a new calibration, and so does a change of the runner or of the tests' PostgreSQL that makes the target `coldmigration_test` run longer for the same migrations on the same machine, by more than two runs differ anyway.
A change that only adds migrations needs none.

**An index on a large table can be built concurrently.**
The concurrent mode avoids holding off the table's ordinary writes during a build.
The runner leaves a concurrent index build without a statement or transaction timeout, because ending it before it commits can leave an INVALID index, and restarting the statement would take a new snapshot cutoff and could wait on a newer set of transactions.
Only `transaction_timeout` may be absent, because PostgreSQL 16, on which the broker can run, has no such setting.
PostgreSQL plans no read with an INVALID index, so after a failed build the reads that it serves stay right, but are slower and can time out until it is built again.
To retry a failed build of a deferred index, which a process with `DISPATCH_MIGRATE_STEP=off` builds in the background from its start (`deferredIndexVersion`), restart such a process whose roles include `worker`, or run `envoy-dispatch migrate`, and check in `pg_index` that the index is valid, ready and live.
Use a first line of exactly `-- pgmigrate:non-transactional`, then one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, named, in the shape [`20261102233630`](migrations/20261102233630_embeddings_window_owner.up.sql) uses.
PostgreSQL builds no index concurrently on a partitioned table, and `graph_tuples` and `graph_nodes` are unpartitioned, so an index on either can use this mode.
Give such a migration a header that says which read its index serves, and a `.down.sql` that drops the index with `DROP INDEX CONCURRENTLY IF EXISTS`.
For a performance index on which no constraint depends, rolling back its release needs only an image rollback, unless the index can refuse a write: one on an expression that can raise an error, or with a row past the index row's size limit, can refuse it, INVALID or not, until the index is dropped.

**A unique index on a large table is built concurrently too.**
`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS`, in a migration of its own with the same first line, takes `SHARE UPDATE EXCLUSIVE` on the table, which no ordinary read or write waits on, where a build inside a transaction takes `SHARE` and holds off every write for the whole build.
A unique build can fail with SQLSTATE `23505` and leave an INVALID index; remove the duplicate keys before retrying, or each build can fail again.
Postgres can go on refusing a write that repeats a key through that INVALID index (the `CREATE INDEX` documentation, "Building Indexes Concurrently"), so such a migration ships a `.down.sql` that drops its index with `DROP INDEX CONCURRENTLY IF EXISTS`, and when a release that failed so is rolled back, an operator runs it.

**A trigger function that keeps something for everybody runs as its owner.**
With the rights of the writer it misses each row that a row policy hides from the writer, and no error says so.
Such a function is `security definer`, has its `search_path` set to `pg_catalog, public, pg_temp`, and `PUBLIC` may not execute it.
Add its name to `ownerRunFunctions` in `owner_run_functions_test.go`.
Where a migration replaces such a function, write `security definer` and the `search_path` again, because `create or replace function` takes both back.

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
Its down file grants execution to the same list, and refuses while one of those functions runs as its owner.
The list does not cover a trigger function added afterward, including one from a migration that merges later with a lower version.

One migration is enough if the file that made the function also revoked `EXECUTE` from `PUBLIC`, or if `20261229060000` lists the function and no later file made it anew.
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

- Drop an index the release before reads no earlier than the release after the one that stops reading it, in the store, in a process whose roles include `worker` once it serves, rather than in a migration ([Retired indexes](#retired-indexes)).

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

**A migration that adds a table, a partition or a view states its class.**
Dispatch will let a person make a project private, and a table without a class gets no rule that hides the project's rows.
Update `table_classes.txt` in the same pull request.
Add new relation names, remove names that leave the schema, and update the class when an existing name changes to a view.
`TestEveryTableStatesItsClass` compares the file with the schema.
If you do not know the class, write `open`: the test passes, and a comment on #14294 tells those who decide it.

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
PostgreSQL ends the session of a step that sits idle inside its transaction for 30 seconds (`store.SearchIndexStepIdleTimeout`), so a frozen process keeps the lease no longer than that.
`pg_stat_activity` shows a running step by its `application_name`, `dispatch-search-index-compaction`.
Add nothing to a step's transaction that writes a row, because the reads that wait for each open writer of events pass over a session with that name and that lease (`textVersionsOpenWritersQuery`).

A step of more than five seconds logs `dispatch: joined segments of a search index`, with its time and the index's segments at each level before and after it.
A step that is cut off logs a warning, and its join starts again from the beginning.
After two in a row on one index, an ERROR line names the index and the time, and that process leaves the index alone for an hour.
A step that fails otherwise logs an ERROR line, and the process goes on with the other indexes.

PostgreSQL ends an automatic `VACUUM` or `ANALYZE` that blocks another session for longer than `deadlock_timeout` (1 second by default), unless it prevents a transaction ID wraparound, and the next one starts from the beginning.
A `VACUUM` of `search_items` takes a bm25 index's lock for each round of dead rows and in the clean-up of the index, and an `ANALYZE` takes it in the same clean-up.
It does not have the lock for the whole clean-up: it writes the index's memory out before it takes the lock, and frees old pages after it has given the lock back.
So a step first looks in `pg_locks`, and leaves an index to a `VACUUM` or an `ANALYZE` that has the index's lock or waits for it; the job goes on with the other indexes, and with this one at a later poll.
Such a step does not wait for the index's lock; its two reads of the segment counts can wait a moment for a page that the `VACUUM` changes, which ends no `VACUUM`.
A step can still end an automatic one in two moments, and a later poll then sees its successor:
- When the `VACUUM` or the `ANALYZE` takes the lock between the look and the step's own request.
- When it writes the index's memory out in its clean-up, which takes about a second, while a step that has joined waits to publish.

After 30 minutes in which a process has left one index to them, a WARN line `dispatch: this process has long left a search index to a VACUUM or an ANALYZE of search_items` names the index and how long ago the process first found one of them there, which need not be the same one all that time.

A `VACUUM` or an `ANALYZE` of `search_items` waits for a running step, and a concurrent index build of any table does too, so a step ends before such a build gives up (`store.SearchIndexStepTimeout`).
Before a `REINDEX` by hand of one of these indexes without `CONCURRENTLY`, take the lease in the same session, with `statement_timeout` at 0: `select pg_advisory_lock(1280266064, hashtext('search-index-compaction'))`.
Without it the `REINDEX` can wait for a step for minutes, and every search and every write of `search_items` waits behind it.

**An index whose definition changes keeps its name.**
A search of this release or the one before reads an index by its name and reads around a name it finds missing, so the builder makes the new index as `<name>_next` while the old one serves, and swaps the names in one transaction.
The drop of the old index runs under `store.SearchIndexLockKey`, because a `DROP INDEX CONCURRENTLY` that queues behind another process's build of the table ends that build with "deadlock detected" ([Retired indexes](#retired-indexes)).
Between the new `bm25` index's build and the swap's commit two valid `bm25` indexes stand on one column, and pg_textsearch refuses a read whose planner chose the other one (SQLSTATE 42809).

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

## Row security

No server runs a statement as `dispatch_app` yet: each request works on the system pool as the login that owns the tables, and the server's own access checks decide what an answer shows.
`Open` gives that pool the whole of `DISPATCH_POOL_SIZE_SHARED`, so a server that opens a request pool must first give its system pool the smaller part that `divideShared` names.

On a deployment whose service login is `NOCREATEROLE`, a database administrator creates `dispatch_app` and `dispatch_row_limited` and grants `dispatch_app` to the service login (`WITH SET TRUE, INHERIT FALSE`) before the migrations run.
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

PostgreSQL tests a condition ahead of a policy only where it knows that the condition cannot disclose a hidden row, and only such a condition can search an index: a leakproof operator, as `=` on text is, between the column and another column, a parameter or a value that is already computed.
`issues.key = coalesce(a.issue_key, b.issue_key)` and `issues.key = payload->>'issue'` are not such conditions and can read every issue: compute the value first, in a subquery with `offset 0`, and compare the column with that.
A text match (`search @@ query`) is not leakproof in any form, so a statement of a request pool finds issues by text through `dispatch_issue_search_keys()`, which searches as the owner and returns only the keys of issues that the viewer can read.
Declare a function `parallel safe` where it and each function that it calls only read, if a policy or a request pool's statement calls it: PostgreSQL takes a function with no parallel word as unsafe, and then runs no part of such a statement in parallel.

`AsOwnerIn`, `QueueAsOwner` and `AsOwner` run a statement of a request as the tables' owner, for rows that its caller does not see, such as the check that a new parent link makes no cycle; the answer must name nothing of a hidden row that was reached this way.
They run only under an `OwnerRule` that the route declares, and a transaction that they cannot give back to `dispatch_app` is rolled back.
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
- An update that only completes a row's keys passes nothing on, and takes no stronger lock on the row, while no fill of the tables below has begun: a row below that reads those keys waits for them itself, and its fill reads them. Such an update gives a row its first home or owner, or its first list of second projects while its home, its owner, its parties and the columns by which other rows find it stay as they are. Every other change of keys passes on at once (`firstKeys`).
- While `dispatch.key_fill` is set and `JudgedTriggers` names a trigger of the table, the propagation also counts the rows in which more than the keys changed. It reads each row as it stood before with a query in `returning` (`storedRow`): PostgreSQL 17 has no `old` there.
- While the key fill works, it locks those rows in a separate statement before comparing them, so a change that another writer commits during the wait is not counted as the fill's own.
- An update leaves a row that lacks its source rule to the fill, because its item can be in a transaction that is not committed yet (`leftToFill`).
- A table whose trigger needs what a later migration makes gets no trigger before that migration, because the key fill would pass over a row with the keys of an earlier form (`contentStampedLater`).
- What a writer sees is judged by the list of projects alone, because a session can name a project that Dispatch does not hold (`writerKeysSQL`).
- A policy reads the reader's projects in a subquery that names no column of the row: PostgreSQL then hashes the list once, and it can copy the policy of a partitioned table onto a partition (`seesProject`, `seesProjects`).
- A batch of the key fill carries conditions that are always true, because PostgreSQL expects half a percent of the table for a range of blocks and would read the sources whole at each batch (`fillRows`).
- No migration names a table of `RowSecurityClasses` that only marks a fill that has ended, because another migration can drop it first.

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
Version 1.7.0 of the library stops new damage and repairs no index already damaged, so from it on the repair is a `REINDEX`; `SHOW pg_textsearch.library_version` answers the version that the server has loaded, which can be newer than the catalog's `extversion`.
Set `statement_timeout` to 0 in the session that runs a `REINDEX`, because the default of the server's role (`RoleStatementTimeout`) ends a long one.
Treat `dispatch: built a bm25 index over rows of search_items; until search_items is repacked, a segment merge can leave a query word out of some rows' multi-word scores`, from a build on a library older than 1.7.0, as a request to repack, unless `SHOW pg_textsearch.library_version` answers 1.7.0 or later, and including when it is logged as the process leaves a build running.
Below 1.7.0 the repair is a repack: `pg_repack` copies the rows to a new heap, which has no HOT chains, builds every index there, and swaps the tables.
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
