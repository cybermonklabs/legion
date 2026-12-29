# Dispatch store

**Name a new migration for the UTC instant it was created.**
Use `migrations/<UTC timestamp>_<name>.up.sql`, with the timestamp in `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`).
Every numbered file keeps the number it merged with, and the numbered series closed at `0161_delivery_run_warnings.up.sql`, recorded in `migrationid`.
`TestMigrationSetTakesNumbersThenTimestamps` uses `migrationid.Check` to require each number through that file once, refuse higher numbered versions, and require a real UTC instant for every timestamp.
Two open pull requests that take the next number can collide without a Git conflict, whereas timestamps from distinct instants sort separately.
Give each migration's own `.up.sql` a header comment that describes it, as `0129_document_edit_notices.up.sql` does, and do not copy that description into another document.
This README sits beside the directory because the directory is embedded with `all:`.
Both readers, `pgmigrate.LoadBuilt` at boot and `pgmigrate.Load` in the store's tests, refuse a set holding anything but `<version>_<name>.up.sql` or `.down.sql`.

`envoy-dispatch migrate` applies each embedded forward migration that `schema_migrations` lacks in numeric version order (`Store.Migrate` and `migrateSet` in `store.go`), and so does the boot with `DISPATCH_MIGRATE_STEP` off, but for the optional index migrations (`deferredIndexVersion`), which it builds once it serves; a database that records no version starts from the baseline and then applies the files it does not name in version order (below, "An empty database starts from the baseline").
A release's migrate run must fit in what is left of its Job's deadline after the pod's start and any earlier attempt, and data work that could outlast it runs outside a migration, in committed batches that a later attempt resumes: the paragraph below that begins "Under `DISPATCH_MIGRATE_STEP=on`" gives the bound and where that work runs.
Dispatch creates the table under its advisory lock so that any two runs at once, of one kind or of two (`envoy-dispatch migrate`, a step-off boot, or a database subcommand that migrates), do not race to create it.
It records each version once even if that version merges below one already applied (`TestMigrateAppliesAMigrationThatArrivedBelowOneAlreadyApplied`).
If T2 deploys before T1 merges, that database applies T2 then T1, but a fresh database applies T1 then T2.
Do not depend on a migration in a concurrent pull request; write a migration that needs another's effect after that migration merges.
See [migration `0008`](migrations/0008_legacy_documents.up.sql) for why version 8 has no SQL.

The version is the number from the leading digits, so timestamps sort after the numbered files and in chronological order.
The timestamp format exceeds PostgreSQL's `integer` range, so new `schema_migrations` tables use `bigint`.
`prepareVersionTable` widens an existing `integer` column only when the embedded set contains a version greater than `math.MaxInt32`.
It widens the column in the locked preparation transaction, using the same `ALTER TABLE` that adds any missing identity columns, if both changes are due.
The widening rewrites the version table.
`/healthz` reports `schema_version` as the highest applied version from `readSchemaVersion` (`max(version)`), not proof that every lower version has applied.
The auto-deployer's `schema_applied` and `schema_changed` compare the recorded set rather than just its maximum when deciding whether to roll back.

`TestTheAddedAndMergedMigrationsAgreeInBothOrders` (`apply_order_test.go`) holds each pull request to the order rule above in CI.
It compares the migrations embedded in the test binary with the migrations at `LEGION_BASE_SHA`.
CI stages those base files once and passes them to Bazel via `LEGION_BASE_SNAPSHOTS`; see [`bazel/change_base.bzl`](../../../../../bazel/change_base.bzl) for a local Bazel invocation.
The test logs each set's file count and digest, and pairs each migration the head adds with each migration of the base above it.
Its key holds the two sets of migrations and no commit, so a new base with the same migrations leaves its result cached.
`DISPATCH_MIGRATION_BASE` and `DISPATCH_MIGRATION_HEAD` are for a person's run by hand: each, only where it is set, names a commit whose migrations the test reads with git in place of the base's or the head's.
CI never sets them, and the Bazel target inherits neither.
Where a pair exists, it seeds every table of a database migrated through the migrations both orders share (`seedEveryTable`), applies the base's set and then the tree's to two clones of it, the order of a deployed database, and the tree's set in version order to a third, the order of a fresh one, and compares the schemas (`pg_dump --schema-only`) and the rows of every table.
A column whose values differ between the two clones of the deployed order, as one a migration fills with `now()` does, is compared only on whether each value is null, and the test logs it.
For a graph predicate whose history contains only schema attribute values with no source event, the comparison uses each value's position in that history in place of its global `seq`.
It preserves the sequence numbers on other graph facts, including findings that use the sequence to order their presentation within a lens.
`schema_migrations` is compared on each version, name and checksum; in each clone, each `applied_checksum` must be the checksum of the file that clone applied, or, for a file that a baseline among the migrations both orders share covers, the applied text that baseline pins, since the seeded database started from that baseline.
A failure reports the whole migration set's schema difference or the first differing row of each differing table.
For a schema comparison, a replay whose prefixes leave different schemas applies the remaining migrations in the same order to both databases.
The test names the pair if the resulting schema dumps match the corresponding whole-set dumps.
This attributes the schema difference alone. When the schemas differ, the test does not compare row contents.
A difference that depends on a third migration can remain unattributed.
For example, a later `CREATE TABLE u (LIKE t)` can copy a different column type if the added migration changes `t` before the copy.
For a row comparison, the shorter replay must match both digests of every differing table.
Later changes to the contents of a differing table in both orders can leave a row difference unattributed.
The replay tries pairs with newer merged versions first, logs each result, and stops starting new pairs after two minutes or when the test must give up to leave time for cleanup.
Cleanup failures are reported separately from replay results.
The replay reads the run-varying columns learned from the whole set on whether each value is null.
A table the whole set does not hold has none there: `20261217064910_drop_search_items_bm25_counts.up.sql` drops `search_items_bm25_fill`, whose `completed_at` `20261213152844_search_items_bm25_counts.up.sql` fills with `now()` in a database with no search items.
Where a replay's databases hold such a table, a third copy, migrated in the deployed order, names its run-varying columns, and the replay reads those on whether each value is null too, and logs them.
A column of a table the whole set holds is read as the whole set reads it, so a replay still reads by value a clock column that a later migration drops or rewrites, and on null a column that varies only after the replay's migrations.
The seed writes each table after every table its foreign keys take a parent row from, but a key whose columns the table's entry gives in every row orders nothing (`seedWritesKey`).
Among the tables whose parents are written, it takes first tier 0, a table with a non-internal INSERT trigger, then tier 1, a table that a tier-0 table needs through those keys at any depth, then tier 2, the rest, and within a tier the first by name (`seedOrder`).
Every table that a table of tier 0 or 1 needs is in tier 0 or 1 too, so every table of those tiers comes before every table of tier 2.
The order reads the catalog alone and does not know which table a trigger fills.
A table with no INSERT trigger that an INSERT trigger fills, and that no tier-0 table needs, is in tier 2, so it holds the trigger's rows when the seed reaches it.
A table that an INSERT trigger fills but that has an INSERT trigger of its own, or that a tier-0 table needs, can be reached before the trigger's table.
An entry whose literal reads another table through a subquery, as `(select id from artifacts order by id limit 1)` does, reads that table as the seed has left it.
That table is written first where it, and each table it needs through those keys at any depth, is either a table the entry's table needs or in a lower tier than the entry's table, or in its tier and before it by name; elsewhere the entry can read it empty.
`artifacts`, which has an INSERT trigger, is written before each table whose entry reads it.
`comments` needs it through `asks`, and `definitions` through its artifact foreign key.
`question_owner_revisions`, with no foreign key and no trigger, is in tier 2.
The seed skips tables that already hold rows and logs their row counts.
Such tables need no seed entry.
It writes each remaining table in one transaction, with a savepoint for each row.
After one row succeeds, it drops a later row refused by the table's own unique or check constraint.
The error must name a constraint and match the table's schema and relation name.
The seed logs each dropped row.
Any other refusal rolls back the table's transaction and is logged.
A deferred constraint trigger fires at commit, after the row savepoints, so its refusal rolls back the table rather than one row.
A table left with one row is compared on that row alone, with no null row for its nullable columns.
The seed judges empty tables after all tables are processed, because a later trigger can still fill a table.
`TestTheApplyOrderSeedWritesRowsIntoEveryTable` reports every empty table with the refusal that prevented its seed rows.
A pull request that leaves a table empty must add its entry to `applyOrderSeedValues` in `apply_order_test.go`.
The entry identifies the constraint, trigger or unsupported column type it handles.
A `text` or `varchar` column whose own checks list the values it allows, as `kind in ('a', 'b')` or `kind = 'a'`, needs no entry for those checks: the seed reads the lists from the catalog and writes the first value that fits the column's width and that every such list allows (`checkListed`).
Another check on the column, such as one that spans two columns, can still need an entry.

`TestEveryMigrationFileIsEmbedded` checks the files on disk against the `all:` embedding, and `TestTheEmbeddedMigrationsPassEveryCheckLoadMakes` runs `pgmigrate.Load` on the embedded set.
The [package documentation of `internal/pgmigrate`](../../pgmigrate/doc.go) describes the loaders, version identities and verbatim refusals, retry and lock rules, and migration execution modes.
The two-build rollout harness (`cmd/dispatch/twobuild_harness_test.go`) and the browser harness (`packages/dispatch/e2e/harness-listeners.ts`) use a starting schema the earlier executable migrated from empty.
Before the later executable migrates forward, the two-build harness seeds through the earlier executable's own API (`seedThroughTheEarlierBuild`).
The seed logs growth in logical tables as `seeded rows: <table> <count>` and requires growth in each of the twelve tables its writes must fill.
`TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration` checks that order for an intentional edit with a replaces line, and its control checks that the earlier build refuses the applied edit on a database the newer build migrated from empty.
A migration that cannot run over the rows production holds, such as a `not null` column with no default on a table the seed fills, fails the lane.

Under `DISPATCH_MIGRATE_STEP=on`, one `envoy-dispatch migrate` run applies a release's pending migrations, then runs its release passes, the last of which publishes the dashboard assets, then builds the search indexes where `search_items` is small; under the default `off`, the server does this work at boot, before it listens.
Where a deployment runs that step as a Job before its rollout, the Job's `activeDeadlineSeconds` bounds the whole run, its retries included, and counts the pod's start too: the wait for a node, the image pull and the start of the cloud-sql-proxy sidecar.
`gcp:Dispatch` with `migrateStep` renders that Job's `activeDeadlineSeconds` as 1800 unless `migrateDeadlineSeconds` sets it (`defaultDispatchMigrateDeadlineSeconds` in `packages/envoy/infra/gcp/dispatch.go`).
The run's own work has what is left of that deadline after its pod has started and after any earlier attempt in the same Job, so a migration's time is planned against the deadline less the slowest start of the migrate pod seen on earlier applies.
A run that outlasts the deadline fails the Job, so the apply fails without rolling the app, and the earlier build serves on.
The next run applies only the versions not yet recorded, because each migration is recorded as it completes.
So each migration's schema change must fit in what is left of the deadline.
Data work that could outlast it runs outside a migration, in committed batches that a later attempt resumes: as a leased background job of the server, as the boot repairs do (`bootRepairJobs` in `packages/envoy/cmd/dispatch/boot_repairs.go`, each attempt under its lease through `duty.Exclusive`), or, where the release must not serve before it is done, as a release pass (`releasePasses` in `packages/envoy/cmd/dispatch/release_passes.go`), which runs in the same `envoy-dispatch migrate` run and under the same deadline.

**Migrations require the public schema.**
After resetting `session_authorization`, `role` and `search_path` to their connection defaults, the runner requires `current_schema()` to be `public` (`refuseAnotherSchema` in `store.go`).
It refuses another schema or SQL null before creating or changing `schema_migrations` or applying a migration.
Server startup, operator commands that migrate, and `dispatch-seed` without `--no-migrate` use this guard.
Some migrations name `public` explicitly; creating the unqualified objects elsewhere could leave a partial migration before one of those statements fails.

Set or replace the `search_path` query parameter in `DATABASE_URL` with `public`, or use `search_path=public` in a keyword/value connection string.
Keep any other startup option that sets `search_path` consistent with it.
Without a connection override, the login and database defaults decide the path.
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
`envoy-dispatch versions` (`store.CheckVersions`) judges recorded identities, not this public-schema requirement.
It refuses a null `current_schema()` but can pass on an existing non-public schema, so check the effective schema separately.

After migrations succeed, `cmd/dispatch/extension_log.go`'s `logExtensionVersions` logs `dispatch: pg_textsearch` with the default version (`offered`) and the installed version (`installed`), or `none` for an absent version.
The store creates the extension `pg_textsearch`, not a migration: each boot creates it where the server loads the library, and leaves an existing installation at its current version (`decideSearchRanking` in `search_ranking.go`).
The runner leaves the statement `create extension if not exists pg_textsearch` out of the files that hold it (`20261208053027_pg_textsearch` and the baseline) and records each file at its own checksum, so a run succeeds on a server that does not offer the extension.
It also runs `20261220063613_vector_0_8_7` so that a login that may not update the extension `vector` leaves it at the version the database holds (`withVectorUpdateWhereAllowed`).
A database that holds the extension on a server that does not load the library is refused before any migration (`TextsearchNotLoadedError`).
The table `search_builtin_ranking` holds a row once a boot has ranked with PostgreSQL's built-in text search, and only that row makes a later boot with BM25 answer from the built-in read until every search index is built ([Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md#moving-a-database-to-bm25)).
A failed catalog read logs a warning and does not stop startup.

## Migration guardrails

There is no pre-deploy migration census, and the loader refuses migration-census companions.
CI lints only added `.up.sql` files under `packages/envoy` migration directories outside `testdata`, not existing edits or `.down.sql` files.
The selector, [`squawk-migrations.sh`](../../../scripts/squawk-migrations.sh), uses the edited-migrations base and the first-line non-transactional marker, and refuses control characters in added file names before invoking Squawk.
A finding fails CI.
The root [`.squawk.toml`](../../../../../.squawk.toml) owns the rules and disabled-rule reasons.
A reviewed statement-local exception uses Squawk's `-- squawk-ignore <rule>` comment beside that statement.
The exception for a removal, a rename or a change of type also names a release ([Rolling releases](#rolling-releases)).

What the pre-merge check refuses in a landed Dispatch migration, a change of a statement or a directive line whatever its replaces lines, is in [`pgmigrate`'s documentation](../../pgmigrate/doc.go), "Checking edits before merge": a change of behaviour is a new migration.

Each `<version>_<name>.down.sql` is a script an operator runs by hand, and no runner applies it.
`TestEveryDownFileRestoresTheSchemaBeforeItsUp` (`down_files_test.go`) applies each one right after its up file on a fresh database and requires the schema that stood before the up file; it holds the scripts it ran to the `*.down.sql` files of `migrations/`, so a new down file is tested with no change to the test.

**A rollback run by hand is one transaction.**
Run each `.down.sql` file with `psql -v ON_ERROR_STOP=1 --single-transaction -f <file>`.
A rollback that a migration's comment prints runs the same way, copied into a file of its own without its `-- ` marks.
Without `--single-transaction`, `psql` commits each statement on its own, so a statement that fails leaves the ones before it done and the version row still recorded: a recorded version whose schema is partly gone, which no boot puts back.
With it, a failure rolls the whole file back.
A file that does not delete its version row from `schema_migrations` leaves the migration recorded, so no boot applies it again: to put it back, run its `.up.sql` by hand the same way.
The exception is a file that drops an index `concurrently`, which PostgreSQL refuses inside a transaction: run it with `psql -v ON_ERROR_STOP=1 -f <file>`.
Each such file is that one `drop index concurrently if exists` statement, and, run in `packages/envoy`, `grep -li 'drop index concurrently' internal/dispatch/store/migrations/*.down.sql` lists them.
Such a file keeps its version row, so no boot builds the index again; its `.up.sql` statement, run by hand with `psql -v ON_ERROR_STOP=1 -f <file>` outside a transaction, does.
The other exception is a file that holds its own `begin` and `commit`, as the rollback scripts of `20261222175300`, `20261222175301`, `20261222175302`, `20261222175306`, `20261222175307` and `20261222175308` do: it is one transaction already, so run it with `psql -v ON_ERROR_STOP=1 -f <file>`; psql's documentation says `--single-transaction` does not have the desired effect on a file that holds its own `BEGIN` and `COMMIT`.
With `ON_ERROR_STOP`, psql stops at the failed statement and the file's open transaction ends with the session, so nothing of it stays.

**A cold migration of the whole set stays under 20 s.**
`//packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test` times `Store.Migrate` of an empty database through the whole set in the race-built test binary of `cmd/coldmigration`, on a PostgreSQL 18 of its own, and fails above 20 s; the delivery target is at most 12 s.
It runs in `test-arm64` on `ubuntu-24.04-arm`, the class of the store's tests, which build their templates from such a migration, alone in its leg.
As an `external` test it runs again, never from a cached result, in every run that selects it and runs its legs; whether a pull request's run runs them is its gate's decision.
Its `test.log` prints the binary's embedded build information, the text `go version -m` reads, with `-race=true`, then the count of migrations, the time and the bound.

**An empty database starts from the baseline.**
`20261222175100_baseline.up.sql` is the set's baseline: its first line is `-- pgmigrate:baseline`, its next two name the commit of `main` whose files it was cut from and the release its proof migrates first, and each `-- pgmigrate:covers` line after them names one file of the set, 467 files through `20261202192055`, with the identity and applied text a runner records of it (`pgmigrate.Baseline`).
It names only files that every deployed database records with an identity the file accepts, read from each one's `schema_migrations` before the merge.
A database whose `schema_migrations` records no version runs the baseline's statements and records each file it names, and itself, in one transaction under the migration key, after reading the table empty again under that key.
Once that transaction commits, the runner vacuums each table the transaction updated or deleted rows of, under the migration key, with `INDEX_CLEANUP ON` and no `ANALYZE`: for this baseline, `embeddings_rate_limit`, `graph_nodes`, `graph_tuples` and `search_items_fill`, whose varying cells its `UPDATE` statements compute again.
A row an `UPDATE` sets anew by an update that is not HOT, one that changes an indexed column or finds no room on the row's page, leaves a dead version, which pruning makes a dead item that only a vacuum that also vacuums the table's indexes frees; once the table grows, a plain `VACUUM` skips index vacuuming while such items sit on fewer than 2% of its pages, and a page that holds one is not set all-visible.
A vacuum the run does not complete after the baseline's commit, because it or one before it failed, the process stopped or the run was cancelled, or the commit's answer was lost, is not done again: the next run finds versions recorded and runs no baseline, so the dead items stay until a vacuum of the table with index cleanup frees them; a failed vacuum fails the run.
After the vacuum, the run applies, in version order, each file the baseline does not name, including a file merged later with a lower version; a run through `Store.MigrateForServing` leaves the optional index migrations (`deferredIndexVersion`) to the background runner below.
Every other database never runs the baseline's statements: it applies each file it lacks, as before, and records the baseline once it records every file the baseline names.
A run of exactly the versions a caller lists (`Store.MigrateVersions`, `cmd/dispatch-migrate`) starts from the baseline only where the list holds the baseline, every file it names and each older baseline, since the baseline records all of them; a copy of a database that records no baseline row applies the files one by one.
The files the baseline names stay in the set, unchanged, and the edit rule holds them and the baseline as any landed file.
`cmd/baseline` makes each cut and proves it: `baseline inventory` judges a deployed database's `schema_migrations` against the set and names the highest eligible cut, `baseline cut` builds a baseline from a replay of a commit's files through the cut, and `baseline prove`, which `baseline_prove_test` runs in every merge group, compares a database built from each baseline with one its source commit's whole set built.
The cut builds each table's indexes in the order the files built them, since the planner reads them in that order and keeps the first of two plans of equal cost, and the history proof compares that order too.
The cut puts the baseline's `UPDATE` statements after the indexes and the constraints that build one, and before the triggers and foreign keys, so no trigger fires on them and no index is built over a row they updated; in this baseline they also come before the `NOT VALID` check constraints.
An index whose build meets a row a HOT update left dead, in the build's own transaction or while a running transaction may still see it, gets `indcheckxmin`, and the planner then leaves it out of a statement's plans while a transaction that holds a transaction ID older than the index's `pg_index` row runs, in any database of the server; the proof fails on an index that has `indcheckxmin` in a database a baseline built and not in one the files migrated.
The upgrade proof first migrates database C with the newest baseline's pinned pre-baseline release, then moves C forward with this build and compares it with a fresh database of this build.
It compares only which indexes each table has, since a database a release migrated builds a late lower-version file's index after the indexes of higher files.
The next cut covers every file through its own cut, the earlier baseline's among them; an empty database runs only the newest baseline at most its target and records the older ones.
The next cut is due by 2026-12-31: at `f1717f69` the cold migration took 3.21 s for the baseline and 212 files ([run 50584978437](https://github.com/cybermonklabs/legion/actions/runs/50584978437)), main adds 16.21 files a day (the migration directory's 454 up files at 2026-12-06T05:15:40Z to its 681 at 2026-12-20T05:15:40Z, counted at main's heads at those times in GitHub's activity log for refs/heads/main, 14 days before that run and at it), and each added file costs 46.3 ms (the larger of 22 ms, the spec's highest measured growth, and the slope of 8 readings of `coldmigration_test` on main from 2026-12-19 to 2026-12-20, spanning 679 to 681 files), so the time reaches the 12 s target after (12 − 3.21) × 1000 / (16.21 × 46.3) days.

See [Lock waits and retries](../../pgmigrate/doc.go) for the shared runner mechanism: transactional per-statement bounds, a migration's `SET LOCAL statement_timeout` override and its declared bound (`-- pgmigrate:statement-timeout`), and a non-transactional session's `statement_timeout`.
`PinSession` leaves that setting as it finds it; a concurrent drop uses its declared bound, then `Locking.StatementTimeout`, or ten minutes (`pgmigrate.IndexBuildStatementTimeout`) where neither sets one.
The template's bounded copy supplies its statement allowance without changing the production store.
A concurrent build sets it to 0 with `transaction_timeout` and refuses a declared bound; both give the earlier values back on return.
That section also owns the shared retry budget and selective lock-watch semantics, including why the budget is not a whole-boot deadline.
The vacuum after a baseline sets `statement_timeout`, and `transaction_timeout` on a server that has it, to 0 on a session that the key's release resets (`vacuumRewritten` in `store.go`).
The [operating-limits reference](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) owns registered values; [`pgmigrate/lock.go`](../../pgmigrate/lock.go) owns other bounds, including `MigrationStatementTimeout`.

The runner takes the exclusive lock for `20261223223505_document_block_position` with `NOWAIT`.
If a transaction holds `document_blocks`, the attempt rolls back without queuing an exclusive lock and retries within the migration budget.
The recorded SQL and schema stay unchanged.

A Dispatch process whose roles include `worker` builds the optional indexes that `deferredIndexVersion` names after it starts serving.
Until each is valid, the reads it serves use a narrower index or scan their table.
The background runner serializes these builds on their own advisory key, not the key other starting servers need to migrate.
It logs the session, redacted query and transaction age of a lock holder while waiting.
It keeps one `CREATE INDEX CONCURRENTLY` running until PostgreSQL finishes or the process stops: restarting the statement would take a new snapshot cutoff and could wait on a newer set of transactions.
The migration version is recorded only after the index build succeeds.
A failed build is reported, but the runner still tries the other deferred indexes.

`Store.applyMigrationOnce` assigns the migration transaction's xid with `select pg_current_xact_id()` after the applied recheck and its early return, and before `Locking.Exec` takes any first-table lock or runs a migration statement.
An already-applied migration takes no xid at that recheck.
Recording the version already needs an xid, so this assigns it earlier rather than consuming another.
The xid remains visible through the first-table locks and statements of each attempt, including lock-timeout retries, so the event horizon (`events.Horizon`) cannot use its fast path while that attempt runs.
Older observers remain correct: the migration takes its xid before an event default can draw an id.
A baseline does not run `select pg_current_xact_id()`: recorded on a table that records versions, it returns before it and runs none of its statements, and run where the version table records nothing (`executeBaselineWith`), it inserts no event.

A release repairs existing rows with an idempotent pass at boot and again on a later path that reaches them, so an earlier build still serving during a roll cannot undo the repair.
[`docs.Service.RestoreDecidedWordings`](../docs/decided_wording.go) is one such repair: a one-shot job under its own lease runs it once the registry of live servers admits the process (a step-on process: once its readiness gate opens) (`bootRepairJobs` in `cmd/dispatch/boot_repairs.go`), and each document's settlement, a write, runs it again on that document's asks (`restoreDocumentDecidedWordings`).
[`api.RunIssueAskRepair`](../api/issue_ask_repair.go) is the exception: it runs a full pass under its lease at that same point and then one on each `api.IssueAskRepairInterval`, never on a read, because it can write documents.
During a roll, a close or reopen by the earlier build can remain unconverged for one interval and one pass.
The Inbox, open-ask list and counts still hide open asks of a closed issue during that window.

A failed lock wait reports each holder's state, transaction start, `backend_xid`, wait event and redacted query, with its granted and waiting locks.
The diagnosis is read when the migration gives up; literals, numbers and comments are replaced before logging, hidden fields say `not visible`, and an unreadable diagnosis reports its SQLSTATE.
For an operator's unredacted read of a session `<pid>` on the live database:

```sql
select a.state, a.xact_start, a.backend_xid::text, a.wait_event_type, a.wait_event, a.query,
    l.locktype, l.mode, l.granted, l.relation::regclass::text
from pg_stat_activity a left join pg_locks l on l.pid = a.pid
where a.pid = <pid>
order by l.granted desc, l.locktype, l.relation::regclass::text, l.mode;
```

**An index on a large table can be built concurrently.**
The concurrent mode avoids holding off the table's ordinary writes during a build.
Use a first line of exactly `-- pgmigrate:non-transactional`, then one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, named, in the shape [`20261102233630`](migrations/20261102233630_embeddings_window_owner.up.sql) uses.
The loader also admits one `DROP INDEX CONCURRENTLY IF EXISTS` with `RESTRICT`, the default, in a marked migration.
`graph_tuples` and `graph_nodes` are unpartitioned; an index on either can use this mode without a table-size exemption.
The headers of [`20261116172615`](migrations/20261116172615_graph_nodes_proposed_index.up.sql), [`20261122230407`](migrations/20261122230407_graph_nodes_interaction_live_index.up.sql), [`20261217112820`](migrations/20261217112820_issues_rank_order.up.sql) and [`20261217112821`](migrations/20261217112821_issues_project_rank_order.up.sql) describe their targets, and each migration has a `.down.sql` beside it.
Each `.down.sql` is an operator-run rollback script, not a migration boot applies.
Nothing depends on those indexes, so rolling back past one needs only an image rollback.

[`user_threads_unread_covering`](migrations/20261221100612_user_threads_unread_covering.up.sql) and [`user_threads_dismissed_covering`](migrations/20261221120305_user_threads_dismissed_covering.up.sql) include the project, issue, and document columns so unread counts and dismissed pages can filter by access and owner without fetching table rows.
Keep `user_threads_unread` and `user_threads_dismissed` during this release's roll for the previous build.
Use [the narrow Inbox index retirement procedure](#retire-the-narrow-inbox-indexes) in a later release.

**A unique index on a large table is built concurrently too.**
`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS`, in a migration of its own with the same first line, takes `SHARE UPDATE EXCLUSIVE` on the table, which no ordinary read or write waits on, where a build inside a transaction takes `SHARE` and holds off every write for the whole build.
Beyond what any build can fail on, a unique build checks the rows against its key: where two rows share a key, Postgres fails the build with a unique violation (SQLSTATE 23505, `could not create unique index` where the rows were there before the build), the runner's error adds the key from Postgres's detail, the migration's version is not recorded, and the migrate run, or a step-off boot, fails.
The failed build leaves an INVALID index of the migration's name, which no read uses and which the next attempt drops before it builds again, so each later run fails the same way until the rows no longer share the key.
Postgres can go on refusing a write that repeats a key through that INVALID index (the `CREATE INDEX` documentation, "Building Indexes Concurrently"), so such a migration ships a `.down.sql` that drops its index with `DROP INDEX CONCURRENTLY IF EXISTS`, and when a release that failed so is rolled back, an operator runs it.

## Rolling releases

**A migration must leave the release before it able to read and write the schema.**
The app Deployment in `envoy-infra:gcp:Dispatch` rolls above one replica (`minDispatchReplicas` in `infra/gcp/dispatch.go`) unless `replaceUnderHold` selects `Recreate` in `infra/gcp/dispatch_kube.go`.
During a roll the new build's migrations run, in `envoy-dispatch migrate` before the rollout or at the new build's boot with `DISPATCH_MIGRATE_STEP` off, while the previous build is still serving, and the previous build's queries also run against the new schema if that build is restarted for a compatible rollback.
The runner leaves versions it has no file for alone and supplies no compatibility shim (`migrateSet` and `pgmigrate.Reconcile`).
A later build records the first file's identity for a version, which an earlier file in the replaces chain accepts, but an older build can still refuse a different applied checksum.
Make a schema change in two releases: the expanding migration adds with a default or a backfill, and its release writes both shapes.
In the same release as the code that depends on a migration, only add: a table, index, trigger, nullable or defaulted column, or a constraint declared `NOT VALID`.
Do not then drop or rename a table or column, change a column type in place, or tighten a constraint that a running build can violate.
Ship the contraction no earlier than the following release, once no running build uses the old shape.

- Add a `NOT NULL` column with a default and have the release that ships it write the column on every insert.
  A constant default does not rewrite the table.
  A later release can remove the default once every running build supplies the column.

- To rename a column, add the new column, backfill it and write both columns in the expanding release.
  Drop the old column in a later release; an in-place `ALTER TABLE … RENAME COLUMN` breaks the previous build's queries.

- To narrow a type, make a nullable column `NOT NULL` or add a check, first release code that writes only values the narrower shape allows.
  Apply the narrowing in a later release.

- An index the release before reads is dropped no earlier than the release after the one that stops reading it, and by the store, in a process whose roles include `worker` once it serves, rather than by a migration ([Retired indexes](#retired-indexes)).

- The release whose issue, ask and message meaning arms read `meaning_vectors` keeps `embeddings_cosine_issue`, `embeddings_cosine_ask_part` and `embeddings_cosine_message_block` valid and maintained: the release before it walks those graphs of `embeddings`, and may still serve beside it during the roll or after a rollback.
  Its own searches walk them too, of the present and at a past time, while `DISPATCH_MEANING_VECTOR_ARMS` is off or the `meaning_vectors` fill is not done ([The arms switch](#the-arms-switch)).
  A later release retires them, no earlier than the one after the release that drops that mode ([Retired indexes](#retired-indexes)).

Split a change that cannot be made this way across releases that can; do not add stop-the-world exceptions.
See the headers of migrations [`0113`](migrations/0113_repo_projects_default_and_issue_repo.up.sql), [`0117`](migrations/0117_architecture_sources_per_repo.up.sql) and [`20261111210103`](migrations/20261111210103_projects_default_assignee_not_null.up.sql) for the stop-the-world upgrade requirements when crossing them.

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
For a table that no release ever used, the waiver names a release that has already shipped.
The author of the removal also runs `dispatch_twobuild_previous_test` [against the newest release](../../../cmd/dispatch/compatibility-testing.md), and names the result on the pull request.
Neither test uses every table and column, so a pass does not prove that no use is left.

Before the merge, search the migrations that open pull requests add, drafts included, for the name of the removed object.
The runner also applies a file that merges later with a lower version than the removal.
On an empty database that file runs before the removal and passes, but in production it runs after the removal and fails.

The author must check compatibility; the `twobuild` tests in `cmd/dispatch` boot and exercise the previous release on the migrated schema.
During a roll the old build's connections may still hold locks that the new build needs, so `pgmigrate.LockTimeout` can fail a step-off boot that would succeed against an idle database after `Recreate` stopped the old pods; a migrate run meets those locks under either strategy, since its Job runs before the Deployment changes.
The wait for a concurrent build or its leftover drop instead uses `pgmigrate.IndexBuildLockTimeout`, which allows for long-running serving queries such as those bounded by `api.SearchStatementBound`.
With the step off, a series of waits and retries can still outlast the app's startup probe in [`infra/gcp/dispatch_kube.go`](../../../infra/gcp/dispatch_kube.go), so the kubelet can restart the pod before migration finishes; with the step on, the migrate Job's deadline bounds them instead.
The Deployment's progress deadline reports a failed rollout but does not itself cancel a build or drop.

Runs of the command bar are [interaction nodes](../../../../../docs/site/src/content/docs/dispatch/server/answering-a-question.md) with `going_requests` and `going_events` projections.
The [backfill guide](../../../../../docs/site/src/content/docs/dispatch/server/backfills.md) describes their recovery across releases; each expanding migration describes its own schema and rollback in its header.

The same two-build rule applies to request bodies and routes, query values, socket frames, response members, stored documents, NATS stream and consumer settings and subjects, messages, and settings.
**Messages:** envelope and payload members are additive, and every consumer ignores a member it does not know;
a consumer ignores an event type or `kind` it does not know, and acks it;
a member or a kind is removed only after no running build reads it.
The decoders that make this true are the listener's (`cmd/listener/delivery.go`), the session plugins' (`packages/envoy-client/src/delivery.ts`, `renderInbound`), the Legion daemon's (`packages/daemon/internal/intake/decode.go`) and the delivery intakes' (`internal/dispatch/delivery/intake.go` and `jobs.go`).

[Two builds at once](../../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once) has the rule for each surface.

**A migration that adds a column or a table grants the read role the columns it may read.**
The read role `dispatch_reader` reads by column, and only the columns a migration grants it by name (`20261224052013_dispatch_reader_columns`); a deployment makes its operators' read-only login a member.
A column a migration adds, and a table or a view it makes, are unreadable to the role until a migration grants them: write `grant select (<column>, ...) on <table> to dispatch_reader;` in the migration that adds them.
Grant no column that holds a credential, a key, a token or its hash, and name it in `dispatch_reader_test.go`'s `dispatchReaderNeverRead`; `TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema` checks withheld credentials and safe-column access in fresh and deployed-late migration order.
Grant the role nothing else: no table privilege, no write, no sequence, no default privilege and no membership, since each of those reaches a later column too.
`schema_migrations` is the runner's table, so the runner grants the role its named columns after each run's migrations (`read_role.go`).
The cutover grants the named columns of earlier migrations, and an approved later column where a deployed database has it already.
The later grant migrations grant the rest, `20261226015608_dispatch_reader_task_run_starts`, `20261227104800_dispatch_reader_run_report_columns` and `20261228150500_dispatch_reader_search_columns` among them, and no grants Job runs after them.
A fresh database and a deployed one end with the same access, except where a migration with a lower number than `20261224052013` merges after it: a deployed database runs it after the cutover, and the columns it adds stay unreadable there until a later migration grants them.
The cutover grants a table only where it stands, so a release that first drops a table does not stop it. A column needs its own check in the cutover only where a migration with a higher number that drops it merges before the cutover does.
A rollback that runs the down files of `20261224090108_issue_folds` and `20261224163837_issues_never_appended` also deletes the `schema_migrations` row of `20261226015608`: that migration grants the columns of both tables, each of its grants can be repeated, and while its row stays the next deploy makes the tables unreadable to the role.
A rollback that runs the down file of any of `20261221080933`, `20261222230001`, `20261222230009`, `20261223070000`, `20261223070001`, `20261223070200` and `20261223070300` deletes the row of `20261228150500` for the same reason.

See [migration `20261130131125`](migrations/20261130131125_pull_request_texts.up.sql) for the database encoding and collation requirements.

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
So a read that takes a time bound of its own goes through `asof.SendBoundedRead`, which writes the bound into the `begin` under a cut, and costs the round trips of the bare read either way.
The first error of a statement stops the batch, and `Close` runs the callbacks of the statements not read yet, as pgx does.
Under a cut the pool refuses each connection that it hands out and each copy, because a connection sends statements that nothing binds, and a copy writes: the pool asks its decorators first (`Conn.CheckContext`), and the cut decorator answers `asof.RefusedAtCutError`.
`Acquire`, `AcquireFunc`, `Listener`, `Dedicated`, `CopyFrom`, `BeginTx` with a begin query of the caller's own (`pgx.TxOptions.BeginQuery`, which sets its own access mode) and a transaction's `CopyFrom` and `Prepare` return that error, a transaction's `Conn` and `LargeObjects` panic with it, and `AcquireAllIdle` takes no connection.
One transaction at a cut reads another transaction's snapshot: `asof.BeginImport`, which each helper connection of a search's meaning queue at a cut opens (`meaningQueue.openHelper` in `../api/search_meaning_vectors_parallel.go`), so that every connection of one search reads the same rows.
It waits for a connection for at most the time its caller gives.
It then sends, in one round trip under the caller's own context, the `begin` of a read-only REPEATABLE READ transaction, the import of the snapshot another transaction exported (`set transaction snapshot`) as its first statement, and the caller's settings, and binds every later statement of the transaction to the cut, as in any transaction `BeginTx` opens at a cut.
It alone sends an import at a cut: `Bind` refuses a `set transaction`, the import among them, and `BeginTx` refuses a begin query at a cut, since such a query could set its own access mode.
It refuses, before it takes a connection, a context with no cut (`asof.ErrImportNeedsACut`), a snapshot that is not of `pg_export_snapshot`'s form, and a setting that is not one `set` statement `Bind` passes (`TestATransactionImportedAtACutReadsTheExportedSnapshotBoundToTheCut`).
`SET TRANSACTION SNAPSHOT` takes no parameter, so `asof.BeginImport` writes the snapshot's id into the statement's text, and the check of the id's form (`snapshotID`) is what keeps any other text out of it.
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
An ensure first reads the partitions from the catalog, and returns at once where an attached one covers its version. Otherwise it takes an advisory key, reads them again under it, and makes the table with `create table ... (like public.text_trees including all)` and attaches it, the two in one pipelined batch so that the transaction's xid window holds that batch and its COMMIT, as the routes' xid-window tests require of a request-path ensure, and on a keyed request whose handler still runs one statement more, the request's commit step (`store.WithBeforeCommit`), which the detached store's context keeps; the attach takes SHARE UPDATE EXCLUSIVE on `text_trees`, conflicting with no read or write; it drops a standalone table of the partition's name, a cache, before it makes the partition again.
Where only a partition whose detach is pending covers its version - a newer build's retention was interrupted detaching it, and a rollback brought back a build at that version - a store never repairs it: `store.InsertTextTrees`, which serves every store of a tree (a request's, a row-writing loop's and the fill's), returns at once with an error that names the partition and says `envoy-dispatch migrate`, a step-off boot or the fill finishes it, since FINALIZE waits for every older snapshot in the database and would hold a connection of the shared pool for as long.
The repair - FINALIZE, then an attach of the same table for its bound, with its rows - runs only where the work is already single and off the request path: a step-off boot's ensure, `envoy-dispatch migrate`'s, the fill pass's ensure before its first store, and retention.
A repair holds the partition key at session level (`pg_try_advisory_lock`) on its one connection across the FINALIZE and the attach, so one process repairs at a time; a process that does not get the key skips the repair with `store.ErrTextTreePartitionRepairBusy`, and its caller tries again on its next try or pass (the fill logs that skip at INFO, `dispatch: display tree fill skipped its pass: …`, and every other failure of its ensure at ERROR).
`store.EnsureTextTreePartition` is the stores' plain ensure with the repair on top: it runs the plain ensure, repairs where that answers the version's partition pending, and runs it again, at most three repairs, after which it answers the plain ensure's last error. Each plain ensure makes up to three tries, dropping a standalone table of the partition's name between them.
Retention drops every partition whose upper bound is at or below its bound and reads none of its rows (`store.DropTextTreePartitionsBelow`): first every standalone `text_trees_legacy` or `text_trees_v<N>` below the bound that a pass ending between a detach and its DROP left behind, then a partition whose detach is pending, finished with `detach partition ... finalize` under the partition key, then each partition to drop, detached with `detach partition ... concurrently`.
A finished pending partition the bound keeps - its detach was interrupted, and a rollback brought back a build that reads its version - is attached again with its rows: FINALIZE leaves a CHECK constraint matching its bound, so that ATTACH reads no row. A pending partition whose key another process holds is left for the next pass, and the pass ends there: Postgres refuses to detach another partition while one is pending (55000, "already pending detach").
The detach and the FINALIZE run under a session `lock_timeout` of 14 s and `statement_timeout` of 55 s, set and reset on one connection, since neither runs in a transaction block; the lock timeout is set explicitly so a pool's own `lock_timeout` cannot cut a wait shorter.
Every wait of theirs is a lock wait, and the lock timeout bounds each one on its own: a lock on `text_trees` or the partition, and the wait for older transactions, a `ShareLock` on each one's `virtualxid` (FINALIZE behind an old snapshot waits as `Lock/virtualxid` on PostgreSQL 18.6).
Each single wait ends at the 14 s lock timeout with 55P03, which is retried: a step-off boot and `envoy-dispatch migrate` try their repair's FINALIZE again within their window (neither runs a detach), and the fill and retention try either on their next pass.
Besides their waits the two statements do catalog work only, so the statement timeout is long, 55 s, under the 60 s window in which a step-off boot or `envoy-dispatch migrate` tries its ensure again: it ends a statement stuck in its own catalog work, or a rare chain of four or more lock waits, each ending just under 14 s, that together pass 55 s, with 57014, which no caller tries again, since a statement timeout can be a genuinely slow statement; the next fill pass repairs a partition left pending that way. At 15 s the statement timeout ended a FINALIZE that had waited 2 s for `text_trees` during its wait for an old transaction, and the boot gave up.
No read or store waits on them: the read of the partitions an ensure makes (`store.TextTreePartitions`) writes each bound with `pg_get_expr(relpartbound, 0)`, which opens no partition, so it does not queue behind FINALIZE's ACCESS EXCLUSIVE on the pending partition (with `pg_get_expr(relpartbound, <partition oid>)` it did, for as long as the FINALIZE waited). An ensure that meanwhile needs the partition key or text_trees' SHARE UPDATE EXCLUSIVE times out at 500 ms and is tried again, by a step-off boot or `envoy-dispatch migrate` for a minute. One that reaches either bound ends the pass with its error and leaves the partition pending for the next.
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
`search_items` holds one row for each issue, each document of kind `doc` in a project whose latest version holds markdown, each comment, each ask and each message on an issue, keyed by its kind and the id that a keyword arm answers for it (`searchBM25Legs` in `../api/search_bm25.go`).
A row holds the item's project, issue, author, written time and the node that `refs.VisibleEnd` reads (a document's by its `ref_key`), its text as the functions of its kind's `search` column make it, its vector, and a name field: an issue's key and title as `SearchNameOfIssue` joins them, or a document's name and slug as `SearchNameOfDocument` joins them, which leaves the name's extension out of the name and off the end of the slug and drops the slug's words where they are the name's.
Both put their words through `SearchNameWords`, which writes them in lower case and reads each `-`, `_` and `.` as a space, so `infra-controller.md` and `Infra_Controller` are the one name `infra controller`.
A row holds no issue status, no issue `updated_at` and no visibility, so a status change, and a change of who may see an item, write nothing to it.
A row's vector is the vector today's arm of its kind matches, made from the item's own text with the functions its kind's `search` trigger uses, and never read from a vector a trigger keeps: an issue's is `issue_search_vector` of its key, its title and the newest version of its primary document, a comment's, an ask's and a message's is `search_vector` of its text, and a document's is `search_vector` of the text of the version that its `document_search` row names, so a document's name and slug are in its text and its name and not in its vector.
A document's name and slug stay out of its vector because the vector of a name, a slug and the markdown can pass the 1,048,575 bytes PostgreSQL allows where the markdown's alone does not, and `search_vector` would then keep only the first half of the text.
So the triggers that keep the `search` columns of `issues`, `comments`, `asks` and `messages` are no input of the table, and `artifact_versions_document_search`, which search at a past time keeps, is an input only through the version that `document_search` names.
A trigger on `issues`, `artifacts`, `document_search`, `comments`, `asks` and `messages` writes at most one queue row inside the person's transaction; a message with no issue, which no arm searches, writes none.
A trigger on `artifact_versions` (migration `20261224203453_artifact_versions_search_items_queue`) queues an issue at each new version of its primary document, whose newest version is part of the issue's text.
A statement that queued a row notifies `dispatch_events` with the empty payload at its commit (migration `20261222175301_search_items_queue_notify`), the notification every event insert sends, which Postgres folds into one per transaction; the worker (`api.RunSearchItemsWorker`), which runs in each process whose roles include `worker`, wakes on it, at most once a second.
The worker drains the queue in batches (`Store.TryDrainSearchItemsQueue`): a batch takes the oldest queue rows, reads each item's current row from the live tables, and writes the row, or deletes it where no arm searches the item any more, so an item's row follows its write within a second or two.
It first tries for the lease `search-items-worker` for its transaction alone (`duty.TryTransactionLease`), and ends at once where another process's worker batch holds it; the refused worker tries again a second later while the queue holds a row.
A batch takes at most `SearchItemsQueueBatch` rows, and the time that the last one held the lock sizes the next (`NextTimedBatch`, `SearchItemsQueueBatchTarget`); each process keeps that size between drains and starts at one row.
A worker's pass goes on while a batch takes every row it asked for, and makes one batch more after the first that took fewer.
A batch that the `statement_timeout` ends wrote nothing, so the pass goes on at once with at most half of its rows.
Where one row alone is ended, its batch moves that row to the queue's end under the same lease and lock, behind the rows it held up, and the worker logs its kind and id and tries again after its retry wait or at the next wake.
A search's own drain, where no worker runs, drains the queue in batches of the same size and tries for no lease (`Store.DrainSearchItemsQueue`).
Each searchable write and its take are logged once their commits return: the constraint trigger `search_items_queue_stamp` (migration `20261224201702`) sends, at the commit of a transaction that queued rows, one notice per row to a session that set `dispatch.search_write_stamps`, as every pool of the store does at connect, and the process then logs `dispatch: committed a searchable write` for each item; the worker logs `dispatch: the keyword index took a write` for each item its batch applied (`search_write_stamps.go`).
PostgreSQL answers the `COMMIT` of a transaction that an error ended with the tag `ROLLBACK` and no error, so `settleQueuedSearchItems` reads the tag as well as the error, or it would log the items of a batch that was never committed.
Both lines carry `kind`, `id` and `committed_at`, the moment the commit returned, and the taken line also carries `read_at`, the moment before its batch read its first item's text.
A write pairs with the first taken line of its item whose `read_at` is after the write's `committed_at`, and where there is none, with the last whose `committed_at` is; that line's `committed_at` less the write's is how long the keyword index took to answer the write.
So an item edited again after a batch read its text pairs with a later batch, though the first one commits after the edit (`api.TestTheWorkerLogsEachItemItTookOnceItsBatchHasCommitted`).
The rule can read a lag too long and never too short: where the batch that holds the write began to read before the write's own process had its commit's answer, no `read_at` is after it, and the last taken line is that batch's or a later one's.
A write whose item has no taken line after its `committed_at` was taken before that answer came, provided the queue is empty by then.
A write from outside the store's pools, such as the release before's during a roll, logs no committed line.
Every writer of the table, the worker's batch and a search's own drain, takes one transaction-scoped advisory lock before it reads (`lockSearchItemsQuery`), so a row written from an older read never lands over one written from a newer read, and none runs in a person's or an agent's write (the code-rule analyzer `searchitemswriters` holds the Go code to that).
This release no longer runs the one-time fill recorded by `search_items_fill` or reads that record while serving.
Its historical migrations still write the record, and the previous release still reads it during a roll, so the table stays until a later release.
[Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md) says how a search of the present reads the table through its bm25, GIN and btree indexes (`../api/search_bm25.go`), and what it answers while any of those indexes is still being built.

**The search word counts keep, per project, each word's count of its rows of `search_items`.**
Migration `20261219040000_search_word_counts` creates `search_word_counts`, each project's count of the rows whose stored vector (`search`) holds each word, noise words too, and `search_word_projects`, each project's count of its rows that hold a word (`items`) and whether it is on the list the walk has not filled yet (`listed`), with the last key of `search_items` the walk has counted for it (`cursor_kind`, `cursor_id`, both `''` for the start of the table).
The term picker (`../api/related_terms.go`) reads them; a row of no project and a row with no word count nowhere, and a count of 0 is deleted, so a reader reads a missing row as 0.
Three statement triggers on `search_items` with transition tables, one each for insert, update and delete (`search_items_word_counts_insert`, `_update`, `_delete`), keep them in the transaction of each statement that writes the table; the update trigger pairs its old and new rows by key and counts only the rows whose `search` or `project_key` changed.
They count every row of a project off the list, and of a listed project only the rows at or before its cursor in `(kind, id)` order (`search_word_counts_hold`, the one copy of that rule), and apply each statement's changes with one ordered `merge` into each table (`search_word_counts_add`): an `insert … on conflict` cannot carry a negative change, since Postgres checks the proposed row's `check (items >= 0)` before it finds the conflict.
The migration takes the search items lock, creates the triggers and lists every project of `projects` with its cursor at the start in one transaction, and reads no row of `search_items`; a project created later has no row of `search_word_projects`, so it is off the list and kept from its first row.
The walk (`Store.FillSearchWordCounts`) fills the listed projects in one pass over `search_items` in key order, by keyset, in batches sized as the BM25 counts fill's are (`NextTimedBatch`, at most `SearchWordCountsFillBatch` rows, and one row where a batch starts the table or a kind), but against a shorter hold of the lock, `SearchWordCountsFillBatchTarget` (150 ms), so that its holds stay within 250 ms at p95, each under the search items lock: a batch starts after the smallest listed cursor, adds each row to its own project's counts where that project is listed and the row lies past its cursor, moves every listed cursor behind the batch's end to it, and takes every project off the list once no row lies past the smallest cursor.
So a row is counted once, by the walk or by a trigger.
`envoy-dispatch recount-search-words <KEY>` (`Store.RecountSearchWordCounts`) lists a project again under the lock, its word counts deleted, its item count 0 and its cursor at the start, and the next walk fills it, also while a walk of another project is partway: the route for counts a write made without the triggers left wrong.
A statement whose changes would take a project's item count or one of its word counts below zero takes that route itself and does not fail: `search_word_counts_add` lists the project the same way in the statement's transaction, which holds the search items lock, applies none of the statement's changes to it, applies them to its other projects, records the relist on the project's row (`relists` one more, `relisted_word` the word it found wrong, or `''` for the item count) and raises a warning in Postgres's own log naming the project and the count; the term picker counts that project's rows itself until the walk has filled it again, so a wrong count never stops the worker, and the `check` stays as the backstop.
A recount by hand leaves `relists` and `relisted_word` as they are, so they count the projects that a statement relisted, since a warning in a log is no count a reader of the deployment can rely on.
The walk names each such project it fills, with both: at WARN, in one line `dispatch: the search word counts walk recounts a project that a statement listed again for a count it found wrong` as it begins or, for a relist while it runs, after its next batch, once for each growth of `relists` that the process has seen; and at its end in its `dispatch: the search word counts walk finished` line, as `relisted`.
`api.RunSearchWordCountsFill` walks under the lease `search-word-counts-fill` whenever a project is listed, looking every minute.
On its first look that finds no project listed, at its start and again after each look that found one listed, it logs `dispatch: no project is on the search word counts' list, so the triggers keep every project's counts` with `relists`, the sum of every project's `relists`, read in one statement with the list (`Store.SearchWordCountsOwed`), so that one line says both that every project is filled and whether a statement has ever relisted one.
Until that fill ends, every project stays listed; the boot says so in one line, `dispatch: the search word counts' walk waits for the BM25 counts fill`.
Read the list and the relists from `search_word_projects`, not from the newest such line, which a later relist makes stale.
A `relists` total above 0 says that a statement once found a count below zero, which a write made without the triggers causes.
The walk has then counted that project again, and nothing resets the total, so only its growth is news.
No line says that a count is too high: before a release that reads the counts for the first time, and after a restore or a repair by hand, compare them with their rows in one snapshot.
This query answers one row for each count that differs in a project off the list, and none where all are right; recount each project that it names:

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
  select c.project_key, c.word, c.items from search_word_counts c join search_word_projects p using (project_key) where not p.listed
)
select project_key, word, o.items as rows_hold, k.items as kept
  from owed o full join kept k using (project_key, word)
 where o.items is distinct from k.items;
commit;
```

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
The eleven indexes a search of the present reads on `search_items`, the nine `bm25` indexes, the GIN index `search_items_search` and the btree index `search_items_kind_written_at`, and the three btree indexes the count pass of a filtered document or comment search reads there, `search_items_project_kind_author`, `search_items_project_kind_written_at` and `search_items_project_kind_issue_key` (Meaning vectors, "Filtered document and comment slices"), are two lists in Go (`search_indexes.go`, `searchIndexesOfThePresent` and `searchFilteredPassIndexes`), each index with its definition as `pg_get_indexdef` writes it, from which the builder writes its `create index concurrently if not exists` statement, and `store.BuildSearchIndexes` builds all fourteen (`searchIndexes`).
`store.SearchIndexesReady` reads all fourteen, but `store.MissingSearchIndexes` and the bits of a `store.SearchIndexSet` read the eleven alone, so a pass index that is missing marks no search `indexes_building`: the pass reads whether its indexes are valid, ready and live in its own statement (`store.FilteredPassIndexesCurrentSQL`).
The pass's fourth index, `issues_project_status` on `issues (project_key, status)`, is built by migration `20261223213700_issues_project_status`, since the builder builds indexes of `search_items` alone.
Postgres takes `issues_project_list_order`, keyed by the project and including the status, in its place for a status that many of a project's issues hold.
`search_items_search` is `gin (project_key, kind, search)` (`btree_gin`, migration `20261125125703`), so a lookup of a word in one project's rows of one kind, as the near-copy gate and the related-item check make, reads that project's entries alone.
Its `fastupdate` is off, so no search reads a pending list beside the index and no batch of the worker pays to empty one.
A database that ranks with PostgreSQL's built-in text search needs the GIN and btree indexes alone, and builds only those.
Built by the migration runner they held the boot:
at production's volume, 3.84 GB of text in 696,000 rows, through `store.Migrate` with its 1 GB `maintenance_work_mem` and no parallel maintenance worker, the ten builds of the `bm25` and GIN indexes took 18 min 22 s on a fast host (the `bm25` index over every kind 498.6 s, the documents' 350.0 s, the comments' 105.6 s, the GIN index 98.6 s, the issues' 36.5 s, the rest seconds), past the 10 minutes pulumi-kubernetes waits for the app Deployment's rollout.
And pg_textsearch 1.5.1 builds a `bm25` index serially under one LWLock it holds for the whole scan of the table (`src/access/build.c`), so Postgres holds every interrupt until the scan ends:
`pg_cancel_backend` and `pg_terminate_backend` stop it only once the scan is over, when the backend aborts and leaves the index `INVALID`.
A pod that stops or is killed in mid-build sends neither, and its backend finishes the build (below).

After the migrations, a step-off boot that finds every index valid with its definition, and none under a swap's other names (below), builds nothing (`store.SearchIndexesReady`).
Otherwise it reads `pg_total_relation_size('search_items')`.
At most 64 MiB (`searchIndexSyncLimit`, `cmd/dispatch/startup_search_indexes.go`), it builds them before it serves, logging `dispatch: built the search indexes before serving`:
the ten builds of the `bm25` and GIN indexes took 1.0 s on a test's table of 16 kB, and 6.3 s on a synthetic table of 63 MB at the limit.
Past it, a process whose roles include `worker` logs `dispatch: search_items is too large to build the search indexes before serving; building them in the background while this process serves`, serves at once, and builds them in a background task (`api.RunSearchIndexBuild`).
A process of other roles logs `...; a worker process builds them in the background while this process serves` and serves at once, and a process whose roles include `worker`, where the deployment runs one, builds them.
A read or a build that fails before serving leaves them to that task too, logged at ERROR, rather than stop the boot.
A try that finds meaning graph builds running (`store.ErrMeaningGraphBuildsRunning`, below) leaves them to that task at once, logged at INFO as `dispatch: meaning graph builds are running; building the search indexes in the background`, or, in a process of other roles, `...; a worker process builds the search indexes in the background once they end`, since a graph build can run for hours.
Under `DISPATCH_MIGRATE_STEP=on` a serving process builds none before it is ready.
`envoy-dispatch migrate` makes the same reads and the same build after its release passes, logging `dispatch: built the search indexes in the migrate step` or, past the limit, `dispatch: search_items is too large to build the search indexes in the migrate step; the worker processes build them in the background once they are ready`.
A try there that finds meaning graph builds running logs `dispatch: meaning graph builds are running; the worker processes build the search indexes in the background once they are ready`.
A failed build is logged and does not fail `migrate`.
Once its readiness opens, a step-on process whose roles include `worker` checks the indexes and starts that task if any is missing or not valid, whatever the table's size, logging `dispatch: the search indexes are missing; this process builds them in the background now that it is ready`.

`store.BuildSearchIndexes` runs on one connection of the shared pool, which it closes rather than give back.
There it first tries a session-level advisory lock of its own, `store.SearchIndexLockKey` (`SRCHIDXB`), and builds nothing where another session holds it.
Then, one index at a time in the list's order, it skips an index the catalog reads valid, ready and live (`pg_index`) and that `pg_get_indexdef` writes as its definition, and builds one missing or not valid through the migration runner's own concurrent build (`pgmigrate.Locking.ExecNonTransactional`).
Before it builds, drops or swaps an index, it reads whether a session holds `store.MeaningGraphBuildsKey`, as each running meaning graph build's connection does, and while one does it changes nothing more and answers `store.ErrMeaningGraphBuildsRunning` with the indexes it built before (Meaning vectors, "Graph builds and the search index build keep out of each other").
A `bm25` index's `text_config` is compared by the configuration it names, as a `regconfig`, since `pg_get_indexdef` writes the option as it was given: an index built with `text_config=english` and one built with `'pg_catalog.english'`, as the builder writes it, have one definition.
An index valid under its name with another definition, as an earlier build left it where this build changes it, is replaced under that name, since a search of either build reads it by its name and reads around a name it finds missing:
the builder builds the new definition under `<name>_next` while the old index serves, moves the old index to `<name>_old` and the new one onto the name in one transaction, and drops the old one with `DROP INDEX CONCURRENTLY`.
A reader finds an index under the name at every moment, and a builder that tells an index by its name alone, as the earlier build's does, finds it valid and builds nothing.
A later call that finds the new index valid under `<name>_next` finishes the swap without building it again, one that finds it not valid there drops it and builds it again, and an index left under `<name>_old`, or under `<name>_next` beside one of the right definition, it drops.
Those drops run under `store.SearchIndexLockKey` too, since a `DROP INDEX CONCURRENTLY` that queues behind another process's build of the table ends that build with "deadlock detected" ([Retired indexes](#retired-indexes)).
The returned `SearchIndexBuildResult` names each completed index and its outcome: `built` for a fresh or repeated build, including one followed by a swap, and `swap_finished` when it reused a valid temporary index without building it again.
Already-correct indexes and leftover-only cleanup add no result; a failure keeps the results completed before it.
Two `bm25` indexes of one column stand valid together only between the new one's build and the swap's commit, where pg_textsearch refuses a read whose planner chose the other (SQLSTATE 42809).
The order of the eleven is the order a search of the present gets them back in: the cheapest first, and last the `bm25` index over every kind's text.
The three pass indexes follow them, since no search of the present reads them, so each of the eleven keeps its place and its bit in a `SearchIndexSet`.
No two builds run at once: each takes `SHARE UPDATE EXCLUSIVE`, which conflicts with itself.
Each build has the runner's build settings (`statement_timeout` and `transaction_timeout` at 0 among them, whatever a role or database default says), each lock wait bounded at 5 minutes, and an `INVALID` index of the same name dropped first with `DROP INDEX CONCURRENTLY`, the leftover of a build that failed.
It logs `dispatch: building a search index` and `dispatch: built a search index` with how long the build took, and frees the lock before it closes the connection.
A process that stops in mid-build leaves the build running, as a killed one does: when its context ends once the build's `CREATE INDEX CONCURRENTLY` is sent, as the shutdown ends it, the statement reads on with no `CancelRequest` sent (`pgmigrate.Locking.ExecNonTransactionalOutlivingCancel`), and its connection leaves the pool, so the shutdown waits for none of it (`buildOutlivingContext`); it logs `dispatch: the index build runs on past this process's stop; its backend finishes the index and then frees the build's advisory lock` with the index and the backend's pid.
Until its backend ends or the process exits, such a build holds its connection above `store.ConnectionsPerProcess`: one for the search index build, and one for each meaning graph build in flight, at most twice `DISPATCH_MEANING_GRAPH_BUILD_CPUS`.
Only a process that is stopping passes that ceiling this way.
A stop before the statement is sent, in the settings or the drop of a leftover, ends the call as any failed build does, and nothing runs on.
An outlived build that answers an error while the process still runs reads its index's state on a connection of the pool and logs, with the error, `dispatch: the index build that ran on past this process's stop failed, and the index is not valid; the next build builds it again` at ERROR, or, where the index is valid and the error came after the build, as a failed restore of the session's settings does, `dispatch: the index build that ran on past this process's stop built the index, then ended with an error` at WARN (`logOutlivedBuildEnd`).
pgx sends a `CancelRequest` whenever a statement's read breaks, at a context's end or a closed connection alike (pgconn's `asyncClose`), and that would stop the build and leave its index `INVALID`, so nothing of the process breaks that read: the process's exit closes the socket.
Postgres learns of that close only when it reads from the client or writes to it, and a backend that finds its client gone ends `FATAL` before the build commits and leaves the index `INVALID`.
So the build's session sets `client_connection_check_interval` to 0 whatever a default says, which stops Postgres polling the socket, and `client_min_messages` to `error`, which stops every NOTICE and WARNING the build would send: the build's first write to its client is its answer, once the index is valid.
pg_textsearch 1.5.1 sends three NOTICEs as a `bm25` build begins and a WARNING for each row whose TID it cannot read, and pgvector 0.8.7 sends one NOTICE when an HNSW graph outgrows `maintenance_work_mem`.
The kernel accepts the first message after the client has closed, and the next one ends the backend, so a `bm25` build that sends them can leave its index `INVALID`.
A build is still lost, its index left `INVALID` for the next try to drop and build again, where the server stops, restarts or fails over before the build ends, an operator cancels or terminates its backend, one of its lock waits outlasts the 5 minutes, or the build fails with an error of its own.
The lock is held on the builds' own connection, so it outlives the process: the backend finishes the index, then ends and frees the lock, and every other process's try finds it held until then.
The background task logs `dispatch: another session holds the search index build's advisory lock` at INFO for such a try, `dispatch: meaning graph builds are running; the search index build waits for them` at INFO for a try stopped while graph builds run, or the error of a try that failed at ERROR, waits a minute (`api.SearchIndexBuildRetry`), reads whether another process built every index meanwhile, and tries again.
Once the backend has ended, the next try finds that index built.
The task stops with the server, or once every index is valid, logging `dispatch: built the search indexes in the background; a search of the present now reads them`.
A boot on a small table that finds the lock held waits for it, polling, since there the holder is another process building the same small table.

**Only the meaning graph builds take memory and workers of their own.**
Every concurrent index build of a migration (`pgmigrate.Locking.ExecNonTransactional`) and every build of `store.BuildSearchIndexes` runs with `maintenance_work_mem` at 1 GB or its session's own, whichever is larger, and with no parallel maintenance worker (`pgmigrate.IndexBuildMaintenanceWorkMem`).
They keep these settings because pg_textsearch 1.5.1's parallel build has defects with HOT chains and partial indexes ("Repacking search_items after a bm25 index build", below), because a parallel build asks the host for a shared-memory segment that a container's 64 MB `/dev/shm` refuses, and because the migration runner and `store.BuildSearchIndexes` each run one build at a time under an advisory key of its own.
Only the HNSW graphs of `store.BuildMeaningVectorIndexes` get memory and workers of their own (`pgmigrate.IndexBuild`'s `Settings`; Meaning vectors, "The graph build is sized"), and `pgmigrate` refuses either on a build that is not `using hnsw` (`pgmigrate.ErrBuildSettingsRefused`; `TestOnlyGraphBuildsGetSizedMemoryOrWorkers` in `store` and in `pgmigrate`).

The search index build's lock watch, which reads what a build waits for from 12 s into its statement, and a holder's diagnosis after a lock timeout borrow a second connection of the shared pool (`pgmigrate.Locking.WatchConn`), close it and release it, so the pool drops it and a build holds no connection outside `store.ConnectionsPerProcess` however long it waits (`TestALongSearchIndexBuildHoldsNoConnectionOutsideItsPool`).
A migration's own lock watch, given no such connection, still dials one of its own, outside every pool.
Where the shared pool gives the search index build's watch no connection within `pgmigrate.LockTimeout` ([operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)), the watch counts that reading as failed and tries again at its next, and the build goes on (`searchIndexWatchConn`).
`pgmigrate` restores the session settings of a concurrent build or drop that fails, of every search index build, and of every build or drop under a nonzero `pgmigrate.Locking.Deadline` (only a test sets one) with the caller's cancellation removed, under `diagnosisCleanupTimeout` (1 s) or that deadline, and Dispatch's `closeAndDrop` closes the connection under `pgmigrate.LockTimeout`.
Only a migration or a retired index's drop (`pgmigrate.Locking.ExecIndexDrop`) that succeeds with the zero `Deadline`, as in every deployment, restores them with no timer, on its caller's context: the migrate run's, or a step-off boot's, for a migration, as the version record after it does, so a slow restore delays the migrate run, or a step-off boot's start, instead of failing a migration that applied, and a server's index retirement task's for a drop (`api.RunIndexRetirement`).

A build holds `SHARE UPDATE EXCLUSIVE` on `search_items`, which no read or write waits on and which holds up an autovacuum, an `ANALYZE` and DDL of the table.

For a test, `DISPATCH_TEST_SEARCH_INDEX_BACKGROUND=1` has a step-off boot and `envoy-dispatch migrate` read the table as past the limit and `DISPATCH_TEST_SEARCH_INDEX_RETRY` shortens the task's minute, both taken only by a test process and never by a real deployment; the configuration reference describes both settings.
Open's template of `storetest` and the store package's own head template are built with the indexes, so every database a Go test clones from them holds them, and `dispatch-seed` builds them on its empty database before it seeds, unless `--no-migrate` leaves the schema and its indexes to its caller.
The local database script refuses a server with `pg_textsearch.compress_segments` on.

**BM25 word counts.**
`search_items_bm25_terms` holds the BM25 word counts of each search item whose text exceeds `search_items_bm25_min_bytes()` (4096 bytes): each lexeme of the text once with its count, added over the chunks pg_textsearch 1.5.1 cuts the text into (`search_items_bm25_terms_of`), the text's length as pg_textsearch's fieldnorm quantizes it, and the fingerprint they were computed under, keyed as `search_items` is and deleted with its row (on delete cascade).
The keyword read scores a candidate from them where their stamp is the current fingerprint, and from its text otherwise (`api.searchBM25TermsScore`).
The counts live in a table of their own because pg_textsearch keeps an old row version in its bm25 indexes' document count, total length and term frequencies: writing them into `search_items` would rewrite every long row, and move the scores and the ranks of the read.
A check (`search_items_bm25_terms_elements`) refuses a NULL lexeme or count, and a row whose counts are not as many as its lexemes.
Two AFTER triggers on `search_items` write the table: an insert of a long text writes its counts, and an update that changes the text replaces them, or deletes them where the new text is at or below the threshold.
An upsert that leaves the row as it was fires neither, so a text is counted once when it is written and once each time it changes, and never by an unchanged write.
Any other writer of `search_items`, an older binary's worker included, fires them the same way.
The fill (`FillBM25CountsWhen`) writes the counts of each long text that has none or whose stamp is not the current fingerprint, every long text when its record says `force`, and deletes those of each text at or below the threshold.
It walks `search_items` in key order from the cursor in `search_items_bm25_terms_fill`, under the worker's lock, and commits each batch with the cursor; a batch writes at most the size the last one's time allows, the first item of each kind alone, rests as long as it took, and waits while answers reads are slow.
Each batch first holds the items it writes `FOR SHARE` in a statement of its own, then counts their texts in a new snapshot of its READ COMMITTED transaction, so a writer that holds no search items lock and changes a text meanwhile either committed first, and its text is the one the fill counts, or waits for the fill's commit, and its trigger then replaces the fill's counts.
Counting in the statement that takes the lock would keep the old text's counts: PostgreSQL re-checks a row it waited on at its newest version but keeps what a function of the row already computed (`TestBM25CountsFillCountsTheTextAWriterCommittedWhileItWaited`).
A fill already finished costs one read of its record, takes no lease and writes no line.
The fingerprint covers the configuration's and the parser's names, the ordered dictionary mappings with their options and templates, PostgreSQL's major version, pg_textsearch's version, and the database's `LC_CTYPE` and collation version.
At each boot of a process that runs the BM25 counts fill, before it reads whether the fill is done, the process reopens a finished fill from the first key when the smallest or the largest stored stamp differs from the current fingerprint (`ReopenStaleBM25CountsFill`, two reads of the stamp index's ends), so the fill repairs counts a fingerprint change left stale; until it does, the read scores those items from their text.
A fill still running when the fingerprint changes is not reopened: the rows before its cursor keep the old stamp until the first boot of such a process after it finishes, which reopens it, and are scored from their text until then.

**The bm25 indexes' configuration.**
The index builder resolves `search_items_bm25_config()` into a schema-qualified literal for each build of a bm25 index, and only the builder does; the reloption must continue to name the index's metapage configuration.
After changing the parser, configuration or dictionaries, rebuild the BM25 indexes; the next boot of a process that runs the BM25 counts fill reopens it for the changed fingerprint.
Migration 20261217064910 dropped `search_items_bm25_counts`, the per-chunk vectors of cybermonklabs/legion#9412, which no read took; migration 20261218160046 counts each long text again in the form the read takes.

## Retired indexes

An index that no statement of a release reads any longer is dropped by a later release, never by a migration.
The release that stops reading it ships first and keeps the index valid and maintained, since a process of the build before it may still serve beside it and read it.
The retiring release lists the index in the store's retired-index list (`store.RetiredIndexes`, [`retired_indexes.go`](retired_indexes.go)), and each of its processes whose roles include `worker` drops the index once it serves (`api.RunIndexRetirement`, `store.RetireIndexes`).

The drop runs in the background once the registry has admitted the process and it serves, so it never holds the boot or readiness.
It is `DROP INDEX CONCURRENTLY IF EXISTS`, run through the migration runner's concurrent-index path (`pgmigrate.Locking.ExecIndexDrop`) on one connection of the shared pool, under the advisory key `store.IndexRetirementLockKey`, so two processes of a roll never drop one index at once.
It holds off no read and no write of the table.
Each of its lock waits is bounded by `pgmigrate.IndexBuildLockTimeout` (five minutes) and watched by the runner's lock watch, so a vacuum of the table holds it up for at most that bound; the attempt is then deferred and tried again a minute later (`api.IndexRetirementRetry`).
A drop that a stop of the process, a lock timeout in its later waits, a restart of the database or a cancel of its backend cuts short leaves the index standing, not valid, and the next attempt, of this process or the next one to boot, finishes it: a stop ends the drop's context, and pgx then sends the backend a cancel.
A process killed outright does not cut it short: no cancel is sent, and the session reads nothing from its client (`client_connection_check_interval` at 0), so the backend finishes the drop, then ends and frees the retirement's key.

The removal also drops each verified leftover of a concurrent rebuild of the retired index, such as REINDEX CONCURRENTLY leaves under the names `<index>_ccnew` and `<index>_ccold`: an index of the same table whose definition is the retired index's under its own name (`pg_get_indexdef`), and which is not valid, ready and live.
A name alone identifies no leftover, and a valid index is never dropped.
The retired index itself is dropped by its name: the release retires that name, so whatever index of the table holds it is what the release no longer reads.
Each drop is picked from a read of the catalog made just before it, the retired index first and then its leftovers, so a leftover a rebuild finished meanwhile is left alone and one left meanwhile is dropped in the same attempt; a name that stands again after its drop is left for the next attempt.
Each drop's last check runs on the drop's own session once it is set up, just before the drop is sent: while an index build of the table (`pg_stat_progress_create_index`) is in progress it sends no drop at all, the retired index's own included, and tries again a minute later; where the index is no longer owed a drop, it skips it and reads the catalog again.
A build may own an index the catalog reads as not valid, and a `DROP INDEX CONCURRENTLY` takes a snapshot before it queues for the table's lock, which the build holds for its whole run, while the build waits for every older snapshot: a drop queued behind a build would end the build with "deadlock detected".
A build that starts in the one round trip between that check and the drop, or waits for the table's lock behind another session (which the progress view lists only once it holds it), can still meet that; its owner then sees a failed build.

The removal writes these lines:

- `dispatch: dropping a retired index concurrently` and `dispatch: dropped a retired index`, with the index and how long its drop took.

- `dispatch: the retirement of an index is deferred behind maintenance of its table; trying again later`, at WARN, with why: the timed-out lock wait, the index builds in progress, or an index that stands again after its drop; a lock wait that timed out is also diagnosed with its holders, as a migration's is, and says that the next attempt drops the index and that the drop is tried again later.

- `dispatch: the retirement of the retired indexes failed; trying again later`, at ERROR, with the error, for any other failure of an attempt.

- `dispatch: another session holds the index retirement's advisory lock …`, at INFO, while another process retires the same indexes.

- `dispatch: retired the indexes this release no longer reads`, with the indexes dropped, once the removal is complete; a process that finds nothing retired standing writes nothing.

Migration `0072` still builds `embeddings_cosine` on a new database, and is not edited: `storetest`'s template, `processestest`'s databases and `dispatch-seed` (unless `--no-migrate`) drop the retired indexes after their migrations, as a server process whose roles include `worker` does once it serves.

**`embeddings_cosine` is retired.**
It is the HNSW graph of the vectors of every kind in `embeddings`, which migration `0072` builds.
No statement of this release reads it: the issue, ask and message meaning arms read `meaning_vectors`, or `embeddings` through the graph of their own kind or exactly ([Meaning vectors](#meaning-vectors)); no meaning statement holds a comment or document arm over `embeddings`'s graphs, since a search at a past time finds those kinds by their words alone ([Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md)) and a search of the present reads them from `meaning_vectors` ("The meaning queue").
Once it is dropped, those three per-kind graphs are the only HNSW indexes of `embeddings`.

The release that drops it deploys in this order:

1. The release before it, in which a search at a past time stops reading the graph and which keeps the graph, is the build of every serving process.

2. The deployment proves that every process of a build before that release has ended: for each such container, the runtime's exit record and the kubelet's record of the container's death, bound to the container's identity and its pod's build, read from the cluster's node logs.
   A pod that turned not ready, an endpoint removed, a deletion requested, a registry row expired or pruned, zero scans of the index and time elapsed are none of them that proof: a process whose registry heartbeat fails goes on serving (`processes.Registration`), and an idle one scans nothing.
   Unknown or contradictory state stops the release.

3. While the release rolls out, no controller template or rollback target names a build before the reader release.

A rollback onto the release before this one needs nothing: that release neither reads nor builds the graph.
A rollback onto a build before that release needs the graph back first, since that build's search at a past time walks it and, without it, reads and sorts every comment and document vector:
first replace every process of this release with the release before it, since a process of this release whose roles include `worker` drops the graph again;
then drop whatever graph of that name stands and build it again concurrently, neither of which holds off a read or a write;
then start the earlier build only once the catalog reads the graph valid, ready and live (`pg_index`).
The drop comes first whatever stands: a graph this release has not dropped yet has had no index cleanup since 2026-12-13, so an HNSW walk over it fails, and a drop or build cut short leaves it not valid, which `create index … if not exists` would leave as it is.

```sql
drop index concurrently if exists public.embeddings_cosine;
create index concurrently embeddings_cosine on public.embeddings
  using hnsw (embedding vector_cosine_ops) where embedding is not null;
```

Run each statement on its own, such as one `psql -c` each: psql runs a `-c` string of several statements in one transaction, which a concurrent drop or build refuses.

**`<partition>_hnsw` is retired.**
It is the one HNSW graph of every kind on a partition of `meaning_vectors`, which no statement of this release reads: each meaning arm walks its partition's graph of its own kind ([Meaning vectors](#meaning-vectors)).
It is retired in the release that stops reading it, against the rule above, since no deployed database holds one that a running release reads: the release before builds it only once the `meaning_vectors` fill is done, and reads none.
Each process whose roles include `worker` drops it on every partition that holds it, with each verified leftover of a concurrent rebuild of it, once it serves (`retiredPartitionIndexes` in [`retired_indexes.go`](retired_indexes.go)).
It is found through `pg_inherits` by its partition's name and never by a pattern on its own name: in `LIKE`, `_` matches any character, so `meaning_vectors_p_%_hnsw` would match each graph of one kind too.

### Retire the narrow Inbox indexes

1. Confirm that `user_threads_unread_covering` and `user_threads_dismissed_covering` are valid, ready and live in `pg_index`.
   Use the process-exit evidence above to confirm every build that needs a narrow index has stopped.
   No controller template or rollback target may name one of those builds.
2. In the retiring release, add `public.user_threads_unread` and `public.user_threads_dismissed` to `retiredIndexes` in [`retired_indexes.go`](retired_indexes.go).
   Use each narrow index's catalog definition with `%I` in place of the index name, and its build clause from the migration that created it.
   Leave those migrations unchanged.
   Remove the narrow-index allowances from the Mark all read and filtered restore plan tests, and remove the narrow dismissed index from the restore test's index-drop control.
   Update the covering indexes' [unread](migrations/20261221100612_user_threads_unread_covering.down.sql) and [dismissed](migrations/20261221120305_user_threads_dismissed_covering.down.sql) rollback scripts so they no longer say the narrow indexes are available.
3. Let the retiring release drop the narrow indexes in the background, not in a drop migration.
   Check that both narrow indexes are absent and both covering indexes remain valid, ready and live.

Before rolling back to a build that needs the narrow indexes, first replace all retiring processes with a build that keeps the covering indexes and does not retire the narrow ones.
Rebuild the narrow indexes with `CREATE INDEX CONCURRENTLY` outside a transaction, using the definitions in [the unread migration](migrations/0095_user_threads.up.sql) and [the dismissed migration](migrations/20261105093503_user_threads_dismissed.up.sql).
Start the earlier build, or drop a covering index, only after the catalog shows both narrow indexes valid, ready and live.

## Repacking search_items after a bm25 index build

pg_textsearch 1.5.1, the version Cloud SQL offers, has a defect, written up for the pg_textsearch project as "Multi-term scores leave out a term after a merge when the index was built over HOT-updated rows".
A build of a bm25 index reads the heap and records each HOT-updated row under its chain's root.
Where a root's line pointer comes after the row's live version on its page, the index's documents are out of CTID order.
A later segment merge assumes that order and writes some posting lists out of document order, and the multi-word scorer then leaves a query word out of those rows' scores.
Single-word scores stay right, and so do the scores a search computes from text.
An update that changes only columns no index holds (`project_key`, `issue_key`, `author`, `node_kind`, `node_id`) makes such a chain: harmless to an index that exists, it harms only the next build.
A spill or a merge on its own never brings the defect back, and a `REINDEX` reads the same heap and does.

Version 1.7.0 fixes the defect.
So after `store.BuildSearchIndexes`, with a pg_textsearch below 1.7.0, builds a bm25 index over a `search_items` that held a row when its first bm25 build of the call began, it logs `dispatch: built a bm25 index over rows of search_items; until search_items is repacked, a segment merge can leave a query word out of some rows' multi-word scores` at ERROR, with the index, the defect's title and this section; a build that runs on past the process's stop logs it as the process leaves the build to its backend.
The repair is a repack: `pg_repack` (version 1.5.2 on Cloud SQL) copies the rows to a new heap, which has no HOT chains, builds every index there, and swaps the tables.
On a server that offers no `pg_repack`, rewrite the table with `VACUUM FULL` ([below](#a-server-without-pg_repack)).

Before it:

- No other build on `search_items` runs, nor any other large rewrite of the database, and no deploy that changes `search_items` runs until the repack ends: pg_repack 1.5.2 holds only `ACCESS SHARE` between its two locks, so DDL can run beside it.

- Free disk is at least twice `pg_total_relation_size('search_items')`, read from Cloud Monitoring's disk bytes used against the disk's size: the new copy, and WAL of about its size.

- The login is a member of `cloudsqlsuperuser` and of the role that owns `search_items` (`select tableowner from pg_tables where tablename = 'search_items'`).

- No index on `search_items` is `INVALID`: pg_repack refuses such a table.
  Let `api.RunSearchIndexBuild` finish its build, or drop the leftover.

- The client is the extension's version: pg_repack refuses a client and a library that differ.

The command, from a host that reaches the instance, after `create extension if not exists pg_repack` as that login:

```
PGOPTIONS='-c max_parallel_maintenance_workers=0 -c maintenance_work_mem=1GB -c statement_timeout=0 -c idle_in_transaction_session_timeout=0' \
pg_repack --host=<instance> --username=<login> --dbname=<database> --no-superuser-check \
  --table=public.search_items --wait-timeout=10 --no-kill-backend --echo
```

`max_parallel_maintenance_workers=0` keeps the builds serial: pg_textsearch 1.5.1's parallel build has defects of its own with HOT chains and with partial indexes.
pg_repack holds `ACCESS EXCLUSIVE` on `search_items` twice, briefly, to add its log trigger and to swap the tables, and `ACCESS SHARE` in between, so searches and writes go on; it replays the writes made meanwhile before the swap.
`--no-kill-backend` has it give up, having changed nothing, where it cannot take that lock within 10 s, rather than cancel the queries that hold it.
It takes about as long as building every search index (above) plus the copy.
Stopped mid-way, it leaves the table's rows and indexes as they were, but its trigger stays on `search_items` and copies every write into its log table until it is cleared; a later run that finds it says so (`the table "search_items" already has a trigger called repack_trigger`).
`drop extension pg_repack cascade` then `create extension pg_repack` clears it; dropping the trigger takes `ACCESS EXCLUSIVE` on `search_items`, so run it under `set lock_timeout = '1s'` and try again until it goes through, rather than queue every search behind it.
After it, the scores of multi-word queries on the bm25 indexes equal the scores from text, and the indexes stay so until the next build over a heap with such chains.

### A server without pg_repack

`VACUUM FULL` writes the live rows to a new heap, which has no HOT chains, and builds every index of the table on it.
It holds `ACCESS EXCLUSIVE` on `search_items` from its start to its end, so every search and every write of an item waits: run it in a maintenance window, with Dispatch stopped.
It needs free disk for a second copy of the table and its indexes, and no index on `search_items` may be `INVALID`.

```
PGOPTIONS='-c max_parallel_maintenance_workers=0 -c maintenance_work_mem=1GB -c statement_timeout=0' \
psql "$DATABASE_URL" -c 'vacuum full public.search_items'
```

Dispatch's own login may run it, since it owns the table.

## Meaning vectors

`meaning_vectors` holds current vectors for issues, ask parts, message blocks, comment blocks and document blocks.
Each row carries its project, owner, author kind, model and a `halfvec(1536)` vector, and three stored generated columns that the graphs index (migration `20261223070000`): `embedding_prefix`, the vector's first 1,024 dimensions, on issue, ask-part and message-block rows alone, and `document_bits` and `comment_bits`, the binary quantization of those dimensions (`binary_quantize`), each on its own kind's rows alone and null on a row marked `text_repeat` ("Windows that repeat another window of their owner", below).
The table is list-partitioned by project.
A background pass creates missing project partitions and moves their rows from the default partition before attaching them; project creation does not run partition DDL.
`dispatch-seed` runs this pass after creating its projects and before writing vectors, so the seeded rows need no attach-time repairs.
On an older schema without `meaning_vectors`, it skips the pass.
A project's partition holds only copies every reader of that project may read: a write that hides an owner from the readers of its project deletes the owner's copies in its own transaction, not by a later repair (migration `20261222230001`, `meaning_vectors_owner_hidden`).
A comment that Dispatch's status rule wrote names issues of other projects and is shown to a reader without the ones it may not read, while its vector is made from the whole text, so this release writes no copy of it (`meaning_vectors_owner`), and a search finds it by its words.
Those writes are a comment's or a message's soft delete, a hard delete of an issue, a document, a comment, a message or an ask, and a document's deleted mark (`artifact_deletions`).
No route of this build writes a mark: a document's delete removes the artifact row, and the mark's row goes with it (`on delete cascade`).
The mark's triggers and the owner rule's mark test guard the two-build window and a database that still holds a mark an earlier build wrote.
No route moves an item between projects, and no searchable kind holds a node reserved for its author (`api.TestNoMeaningVectorKindCoversANodeReservedForItsAuthor`), so those writes are every write that takes a copy from a reader of its partition.
Each is a deferred constraint trigger: at the writer's commit it takes the owner's advisory key exclusively, the key the sync holds shared and the fill tries exclusively, and deletes the owner's copies through the owner index (`meaning_vectors_owner_idx (kind, owner_id)`) in the partition of the project the owner had, under a custom plan that prunes to that partition alone.
The functions are migration `20261222230001`'s; each owner table's triggers are a migration of its own (`20261222230002` issues, `…003` artifacts, `…004` comments, `…005` messages, `…006` asks, `…007` artifact_deletions), so no migration holds SHARE ROW EXCLUSIVE on one owner table while it waits for another, and a write waits behind a migration for at most its 500 ms lock_timeout (`TestTheHidingTriggerMigrationsApplyBesideWritesInBothLockOrders`, a comment write and an ask write each beside an issue write in the other lock order; `TestEachHidingTriggerMigrationLocksItsOwnerTableAlone`).
Deferred, the delete runs after a soft delete has also deleted the post's windows (`refs.TombstoneItem`), whose own trigger deletes their copies after the rows' locks, the order the embed worker takes them in; run inside the soft delete's UPDATE, it took a copy's lock first and deadlocked with a worker writing one of the post's vectors (`TestAHideBesideAnInFlightVectorWriteOfItsPostDoesNotDeadlock`).
For a comment's or a message's soft delete the windows' trigger has already deleted their copies, so the owner trigger finds none of its own to delete in production; it stays for documents and asks, and for a write made with the windows kept.
A snapshot taken before the commit sees the owner and its copies, and one taken after sees neither (`TestAHidingWriteDeletesItsOwnersCopiesInItsOwnTransaction`, each hiding write, each with its trigger disabled as the control).
The delete's cost, measured on 2026-12-18 (HideCost2, the production-shaped seeded corpus's INFRA partition): about 7.5 µs a copy with warm pages and 15 to 25 µs after a checkpoint; a committed hiding transaction took 33.8 ms at 1,000 copies, 43 to 68 ms at 2,000, 209 ms at 10,000 and 899 ms at 50,000.
Production's largest owner, a document, holds 1,834 windows, so the worst hide there adds about 50 ms.
Without the owner index every hide would read the whole partition: 40 to 95 ms on 271,000 rows, even for one copy.
The owner repair queue stays for what hides nothing: a re-embed, an undelete, a document's cleared mark, and a move made by hand (`meaning_vectors_owner_changed`), each of which the repair copies where it belongs.
Repair normally runs on the next minute's maintenance pass after older transactions end, but a backlog or busy source can delay it, and an undeleted owner's copies are missing from its partition in the meantime.
A repair of this release copies at most 100 of the owner's windows a call (`meaning_vectors_repair_owner_batch`, migration `20261222230001`) and keeps its queue row until a call copies the rest, so an owner of thousands of windows copied into a partition with a graph is repaired over several transactions, each within the repair's 5-second statement bound, where one call over all of them could run past the bound on every pass and never finish; `TestALargeOwnersRepairFinishesInBatches` repairs a comment of 3,100 windows that way.
The 100 (`meaningVectorOwnerRepairWindows`) rests on a measurement: 100 inserts into INFRA's graph took 1.75 to 1.82 s on a dedicated bed.
A call that leaves windows to copy moves its repair behind the repairs queued after it (`order_at`, the queue's order), so a large owner does not take every pass's budget until it is done (`TestALargeRepairGoesBehindTheRepairsQueuedAfterIt`); `seen_at` keeps the first observation, so the wait for older transactions and the stall warning below still date the repair from then (`TestALargeRepairKeepsItsFirstObservation`).
A repair that fails goes behind the others too, in a transaction of its own after the attempt's is rolled back, since an attempt that runs to the 5-second bound leaves its pass no time for another repair (`TestARepairEndedByItsStatementBoundGoesBehindTheOthers`).
It keeps `queued_at` and `seen_at` and is tried again in its turn, and one that still fails 10 minutes after it was queued is logged at WARN at each attempt.
`meaning_vectors_repair_owner(text, text)` still copies every window of the owner in one call: the release before this one calls it during a rolling deploy, or after a rollback that keeps this schema, and its worker deletes the queue row after each call, whatever was copied (`TestTheReleaseBeforesRepairCallStillCopiesALargeOwnerWhole`).
Search's meaning arms read this table one slice at a time, a project's copies of the arm's kind, walking the project's graph of that kind or reading the slice exactly ("The meaning queue", below).
The related-item check's issue, ask and message arms and its cross-project leg read it the same way.
Until `meaning_vectors_fill` records itself done, this table lacks every vector written before its migration, so every arm reads `embeddings` instead, as it does while `DISPATCH_MEANING_VECTOR_ARMS` is off ("The arms switch", below).
Its issue, ask and message arms then walk that table's graph of their kind, `embeddings_cosine_issue`, `embeddings_cosine_ask_part` or `embeddings_cosine_message_block`.
The queue's exact read at a past time takes its rows from `embeddings` too, and orders them by the distance plus 0 (`meaningItemArm.statement`), since the planner can answer an order by the bare distance from the kind's graph, which is an approximate walk.
A process reads the fill's record as it reads the server's other fills' records: a done record holds for the life of the process, and any other is read again at most once a second (`api.fillRecordRead`).
A read that fails says nothing of the fill, so until one answers, a search and the related-item check leave their meaning half out, marked, and do not walk the graphs of `embeddings`, whose vectors are every project's (`api.TestASearchReadsEmbeddingsUntilTheVectorFillRecordsDone`).

The copies an earlier release's repair queue left unreadable, each copy whose owner is not, as it is now, of its partition's project, go in a background sweep (`store.SweepStaleMeaningVectorCopies`, one bounded pass at each maintenance pass, its progress in `meaning_vectors_stale_sweep`, migration `20261222230009`).
The sweep reads owners after its cursor in `(kind, owner_id)` order through the owner index, at most 2,000 copies a batch and 10 batches a pass, each batch a transaction of its own, so it holds no transaction open between batches; once a batch finds no owner after the cursor it marks itself done, and costs one read a pass after that (`TestTheStaleCopySweepDeletesUnreadableCopiesAndLeavesTheRest`).
A batch tries its owners' keys and waits for none, since each write to an owner whose key it holds waits for the batch.
It sweeps the owners before the first one whose key another session holds, and a pass that comes to such an owner first ends there, so the next pass goes on from that owner and none is passed over (`TestTheStaleCopySweepWaitsForNoOwnersKey`).
A batch of 2,000 copies (`meaningVectorStaleSweepCopies`) takes about 90 ms, so its row locks hold no write for long.
The sweep also deletes a status comment's copy that an earlier release made; until it does, no search finds the comment by the copy, since the comment arm and the own-window read each test the comment's author (`api.TestAStatusCommentsCopyOfTheReleaseBeforeIsFoundByNoMeaningArm`).

Each meaning arm also checks each graph hit against its live rows inside its walk, before the walk's limit counts it: the owner's current project must be the walked partition's key, the owner must not be deleted (a document must not be marked deleted) nor be a comment that Dispatch's status rule wrote, the source `embeddings` row must exist with `embedded_hash = content_hash` under the query embedder's model, and the arm's existing access and visibility rules must admit it.
The walk is an iterative index scan (`hnsw.iterative_scan = relaxed_order`), so a hit the checks drop takes none of the walk's places, and the walk reads on past it, within pgvector's `hnsw.max_scan_tuples` of 20,000 visited entries.
That check is the defence for a write made with the hiding triggers disabled, and for a text change, which hides no owner: its copy stays walked, and left out, until its new vector replaces it.
The arms write a test that compares two columns, and the document arm its deletion-mark test, as a null test of its value (`meaningVectorTestNeutral`), since the planner guesses that the bare test passes few rows and plans the read around that guess.
Over an `artifact_deletions` with no statistics it took a bare `not exists`, which it plans as an anti join, to pass 80 of 17,490 document windows, and read and sorted every window in place of the graph walk: 798 ms of the arm's 1,328 ms (2026-12-09, the production-shaped seeded corpus).

A partition's HNSW graph keeps the entry of every row version it was given until a VACUUM index pass or a rebuild of the graph removes it; deleting or replacing the table row does not.
So a hide's delete, a soft-deleted post's windows' delete, and a re-embed's replacement of an older vector each leave the old entry dead in the graph: an owner of N copies leaves exactly N dead entries, and no element is marked deleted (counted on every graph page with pageinspect, 2026-12-18).
Each partition sets `vacuum_index_cleanup = on` (migration `20261223070000` gives it to the default partition, and the partition pass, `EnsureMeaningVectorPartitions`, to each other that lacks it), so every vacuum of it removes the dead entries of its graphs, but the HNSW freeze's, which runs with `INDEX_CLEANUP OFF`.
By default a vacuum skips a table's indexes where dead rows stand on fewer than 2% of its pages, and would then leave them.
A hidden row must change no count and no rank that a reader sees.
A dead entry a hide leaves is the delete of a row every reader of the partition could read until then: a twin of the database that removed the same row by an ordinary delete at the same step carries the same dead entries, so it changes no reader's results by what that reader may not read.
That is proved with a test in which hidden entries are nearest the query and each reader's results equal those of a twin without them (`api.TestAHiddenRowChangesNoReadersMeaningResults`): the twin is a file copy of the database taken before the hidden rows are written (`storetest.Twin`), since pgvector draws each element's level at random and only a copy of the graph's files holds the same graph; for a row that leaves the reader's access the twin removes it by an ordinary delete at the same step, and for a row added while the reader may not read it the twin never holds it; and its control leaves one hidden copy in the graph, which the test must see.

Dead entries do cost recall near the deleted rows' topic, whoever may read them.
PostgreSQL returns no dead row from the index scan, but pgvector's walk still visits each such entry, and a dense group of dead entries with no live member among them, as a deleted owner's copies are, traps the walk: their neighbour lists point at each other, and the walk finds no way out.
Measured on 2026-12-18 and 2026-12-19 on the production-shaped seeded corpus's INFRA windows (149,457 with 200 readable document and 200 readable comment windows around one topic), graph at m 48 and ef_construction 400, with the arm's walk (`hnsw.ef_search` 400, `relaxed_order`, `hnsw.max_scan_tuples` 20,000, 3,000 deep, re-ranked by the full vector, top 100), 20 queries near the topic, and one hidden owner's N document copies each nearer the queries than every readable window, inserted through the graph and deleted in one committed transaction, against the same rows after a REINDEX:

| dead copies near the queries | top-100 recall | rows the walk returns (of 100) |
| --- | --- | --- |
| 0 (control, 4 trials, one a CREATE INDEX graph) | 1.000 | 100 |
| 10, 50, 100 (100 in 3 trials) | 1.000 | 100 |
| 110 | 1.000 (comments), 0.994 (documents) | 100 |
| 150 | 0.00 (comments), 0.01 (documents) | 0 and 1 |
| 200 | 0.20 to 0.21 in one trial; 0.00 and 0.01 in another | about 20; 0 and 1 |
| 500 (4 trials), 2,000 (3 trials) | 0.00 (comments), 0.01 (documents) | 0 and 1 |
| 50 + 50 in two hides | 1.000 | 100 |
| 4 x 50 in four hides | 0.00 (comments), 0.01 (documents) | 0 and 1 |

At 500 the walk 20,000 deep, and pgvector alone with a plain `ORDER BY … LIMIT 100` and no arm code, with or without the kind filter, returned the same one row, the live window at the topic's centre; raising `hnsw.max_scan_tuples` to 200,000 and `hnsw.scan_mem_multiplier` to 20 changed nothing.
Dead entries add up across hides: four hides of 50 near one topic trap the walk as one hide of 200 does.
Re-embeds do not trap it: re-embedding all 200 topic windows to cosine 0.99 from their old vectors ten times over, 2,000 dead entries each beside its live near-duplicate, left top-100 recall at 1.000; churn at production's rate spread over the partition (2.29% of windows a day, 72% re-embeds and 28% deletes each with a replacement nearby) wore issue and ask recall to about 0.99 in a day and 0.95 in a week against a fresh graph, with no collapse.
So a hide of a large owner, or several hides near one topic, costs the meaning hits near that topic, for every reader alike, until autovacuum's index pass over the partition or a rebuild of its graph removes the dead entries; no part of the server rebuilds a graph, and a change to the walk is no remedy.

The default partition can hold multiple projects and has no HNSW graph; no search arm walks it: a slice of a project whose rows are there is read exactly where it is within its kind's exact-read bound, and where it is larger, read exactly by the issue, ask and message arms and left out, marked `meaning_partial` with the cause `graph_missing`, by the document and comment arms (`store.MeaningReachMissing`).
The searchable document, comment, message and ask block kinds are registered as resolved kinds in `refs/visibility.go`; `graphstore/author.go`'s `CheckVisibilityAdmitted` does not admit author-only visibility for them.
A server refuses to start where the store admits, for a node kind that a graph or the word counts hold, a visibility other than `project` (`api.indexesSplittingReaders`).

The background fill walks existing embeddings in key order and records its cursor in `meaning_vectors_fill`.
It locks no source row: a row lock marks the tuple and clears its page's all-frozen bit, which the next vacuum of `embeddings` would then read again.
Each batch instead tries an exclusive transaction-level advisory lock on each source owner's key (the issue, or the document, comment, message or ask whose window it is; `hashtextextended('meaning_vectors:' || kind || '/' || split_part(id, '#', 1), 0)`).
For a comment's window that first part of the id is `comment/` and the comment's id, while `owner_id` holds the id alone, so a key made from `owner_id` locks nothing that a writer holds (`markOwnerRepeats` adds the prefix).
The source triggers' sync, and the statement-level delete and clear triggers, take the same key in shared mode before they read.
A writer that deletes, clears or re-embeds a source while the fill's copy is uncommitted waits for the fill, then removes or replaces the copy.
A batch that meets a key a writer holds yields without waiting and leaves its cursor unchanged; the leased fill logs `dispatch: meaning vector fill yielded to a writer; retrying` and retries after a jittered 60–66 seconds (`TestMeaningVectorFillRaceLeavesNoStaleCopy`, `TestMeaningVectorFillLeavesEmbeddingsFrozen`).
Writers do not wait on one another through this key: shared locks avoid a deadlock between a document rewrite and an embedding commit that already holds a window's row lock (`TestMeaningVectorWindowRewriteAndEmbedDoNotDeadlock`).
One key per owner keeps the server's shared lock table small: a transaction that rewrites a document of 200 windows holds one advisory lock, where a key per window would hold 400 (`TestMeaningVectorDocumentRewriteHoldsOneKey`).
The fill sleeps between batches under `DISPATCH_MEANING_FILL_DUTY` (default `0.25`) and `DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND` (default `2097152` bytes).
WAL is measured for the whole cluster, including other writers.
A fresh database without existing vectors starts done.
A database with existing vectors starts paused.
Migration `20261223070000` empties `meaning_vectors` where the fill has never run (`done` is false and the cursor is empty), so it changes the layout of an empty table, and the fill then writes every vector from the start.
It locks the fill's row before it reads the cursor, as a batch does, and keeps every row where the fill has begun (`TestTheBitsMigrationEmptiesTheVectorsOnlyWhereTheirFillNeverRan`).

`meaning_vectors_fill.progress_at` is the database's time of the fill's last change.
The trigger `meaning_vectors_fill_progress` sets it to `clock_timestamp()` before each update that changes the cursor (`kind`, `id`), `done` or `paused`, whatever writes the row: a batch, an operator's update or a command.
An update that changes none of the four, such as one of `backup_ref` alone or a pause of a paused fill, leaves it as it was (`TestMeaningVectorFillProgressAtMovesWithEveryChangeOfTheFill`).
Until the fill's first change after the column was added, `progress_at` holds the time the column was added, which is no earlier than the fill's last change; an insert of the row takes the time of the insert.
So `select progress_at from meaning_vectors_fill;` answers when the fill last moved: a resume that measures the database's load over a past hour reads it to tell whether that hour holds the fill's own batches.
It records changes of the row alone, not the partitions' first graph builds that run once the fill is done, or that a pause lets finish.

A fill batch planned against the old partition map can meet an attach of its destination partition and fail with SQLSTATE `23514`, naming the default partition's constraint.
The batch rolls back without advancing its cursor; the fill logs `dispatch: meaning vector fill failed` and retries after a jittered 60–66 seconds.
A recurring `23514` can have another cause and needs investigation.

Project and effective parent-link moves, and owner deletions whose source rows remain, enqueue repair entries in the same transaction.
A partition attach also queues one repair for each distinct owner whose vectors it moves from the default partition.
Normal owner inserts and text or author edits do not enqueue.
An embedded source without a visible owner, or an owner arriving after such a source, is an exceptional enqueue.
Enqueue triggers take no owner-row locks and write no vectors.
The maintenance pass records when it first sees each committed entry.
It repairs that owner only after earlier transactions of the Dispatch login in this database end and no prepared transactions remain.
The prewarm pass's own transactions are not counted: its partition and rows prewarms run under the application name `dispatch-maintenance:meaning-vector-pass` (`store.MeaningVectorPassApplicationName`, which `TestMaintenanceIdentitiesShareThePrefixAndFit` holds to the maintenance prefix), and none of them writes an embeddings row or a copy, while a prewarm of a large partition runs for minutes and would hold every repair observed after it began.
No maintenance backend is counted: every session whose application name begins with `dispatch-maintenance:` (`store.MaintenanceApplicationPrefix`), the pass's and a server-side index build's, writes no embeddings row or copy; an operator who gives such a name to a session that writes vectors steps outside this, as with a vector write under another login.
A backend running a command PostgreSQL refuses inside a transaction block is not counted either, found by what it runs, with its parallel workers: a `VACUUM` (`pg_stat_progress_vacuum`), and a `CREATE INDEX CONCURRENTLY` or `REINDEX CONCURRENTLY` (`pg_stat_progress_create_index`).
Its transaction is the command's own and writes no embeddings row or copy, while a freeze `VACUUM` or a concurrent rebuild of a graph runs for minutes to hours and would hold every repair observed after it began; the stall warning names none of them (`TestVacuumsAndConcurrentIndexBuildsHoldNoRepair`).
A plain `CREATE INDEX` or `REINDEX` is counted, since it can run in a transaction that wrote rows.
A command still waiting for its table's lock has not begun its progress report, so it is counted for that wait, which the command's `lock_timeout` bounds where it sets one.
A login needs neither superuser, which Cloud SQL's Dispatch login is not, nor `pg_read_all_stats` to read the command and the parallel workers of its own backends in these views, as it reads their `xact_start`.
The repair reads `pg_stat_activity` and the progress views in one statement (`meaningVectorRepairWaitsFor`), so that both show the same copy of each backend: read apart, the two could show one backend at two moments.
Repair takes source embedding locks without waiting and leaves a busy owner queued.
It takes no owner-row locks and warns rather than repairing if transaction activity is hidden.
When an observed entry has waited ten minutes, it logs a prepared transaction blocking repairs, or an older transaction blocking the drain when no entry is eligible.
A busy source lock alone does not produce this warning.
This relies on the convention that the Dispatch login writes vectors; an operator's manual vector write under another login is not waited for.

The source triggers fire only on writes that can change a copy.
Per row: an insert of a row of one of the five kinds whose `embedding` is non-null, a write that sets or changes a vector (`embedding` and `model` both non-null afterwards), and a change of its key or `project_key` value.
Per statement, over the statement's transition tables: a delete, and an update that leaves rows without a vector (embedded before, `embedding` or `model` null after), such as the coverage pass's removal of another model's vectors.
PostgreSQL allows no column list on a trigger with transition tables, so the clear trigger runs after every update of `embeddings` and returns at once when the statement cleared no vector.
The enqueue functions list `project_key` on every text change and keep the vector, so a text edit runs no sync.
The per-row sync's deletes read only the partitions they name: the owner's current project and the project the source's `project_key` named before the write, and every partition only when neither is known.
A statement-level trigger takes one advisory lock, in shared mode, for each distinct owner of the rows it removes, then makes one owner lookup to list the partitions to visit and one delete, with its own owner lookup, per partition.
It visits each owner's current project and each project a removed row's `project_key` names, where an older copy sits when the owner is hidden or has moved: a post soft-deleted and stripped of its windows in one transaction (`api/post_history.go`) loses their copies when that transaction commits.
A bulk delete or clear of N windows of one document costs one lock and two owner lookups rather than N per-row syncs.
A copy in any other partition belongs to an owner whose project changed after its row's `project_key` was written, and the owner repair that change queued removes it; a source with no visible owner and no `project_key` leaves its copy to that repair too.
A source delete or vector clear planned before an attach can miss a copy moved by that attach; the attach's queued owner repair removes it after the older writer ends.
The sync and the statement-level triggers plan their statements with their values (`plan_cache_mode = force_custom_plan`), so PostgreSQL prunes the other partitions at plan time and locks none of them; a generic plan would lock every partition.

Vector synchronization and the fill require PostgreSQL `READ COMMITTED` isolation.
At `REPEATABLE READ` or `SERIALIZABLE` the sync refuses every write that runs it, and the statement-level triggers refuse every statement that deletes or clears an embedded row of the five kinds, with 25001: a fixed snapshot could miss a copy committed by the fill while the writer waited for its owner key.
A statement that removes no vector, such as a delete of rows without one or a text edit, passes at any isolation level.
Every connection Dispatch opens sends `default_transaction_isolation = 'read committed'` in its startup message (`sessionSettings` in `store.go`), so a transaction that names no level runs at `READ COMMITTED` even on a database whose default is `REPEATABLE READ`.
Only a transaction that asks for another level meets these refusals.

To run the first fill:

1. Read `select done, paused, requires_backup, backup_ref, kind, id from meaning_vectors_fill;`.

2. Take a backup after the deployment, and note its identifier and time.

3. Record the backup and start the fill in one statement: `update meaning_vectors_fill set backup_ref = '<backup identifier and time>', paused = false;`.
   The table refuses an unpause when it requires a backup and no backup is recorded.

4. Watch the `dispatch: meaning vector fill is running` log, replication lag and free storage.
   To pause the paced fill and the graph builds, run `update meaning_vectors_fill set paused = true;`.
   A batch stops at its next boundary; a sent concurrent index build runs to completion.
   Set `paused = false` to resume.
   The partition and owner-repair passes still run while paused.

Once the fill is done, a background task builds five HNSW graphs on each project's partition, one of each kind of `store.MeaningGraphKinds`, named for the partition and the kind (`store.MeaningGraphName`, such as `meaning_vectors_p_infra_issue_hnsw`), each at `m = 16` and `ef_construction = 64`, also where a slice is small enough to be read exactly; the default partition gets none.
At `m = 48` and `ef_construction = 400` a build took about ten times as long and a walk was 1.6 to 2.3 times slower, at the same recall.
The issue, ask-part and message-block graphs index `embedding_prefix` with cosine distance and are partial on their kind (`where kind = 'issue'`); a reader orders by `embedding_prefix <=> <the query's first 1,024 dimensions>::halfvec(1024)`, under a condition on the kind, to use one.
The document- and comment-block graphs index `document_bits` and `comment_bits` with Hamming distance and no predicate; pgvector's HNSW skips a null at build and at insert, so each holds only its kind's rows not marked `text_repeat`, and a reader orders by `document_bits <~> <the query's bits>::bit(1024)` to use one.
A search makes the query's bits in Go (`meaningWalkVector`), and they must follow pgvector's `binary_quantize`: a bit is one only where the value is above zero.
A partial graph is not a safe concurrent build, so every other concurrent build in the database, a migration's among them, waits for one before it turns valid; that is accepted for the issue, ask and message graphs, whose builds take minutes.
A graph on a plain column with no predicate is a safe build, so no other build waits for a document or comment graph's, which takes hours at ten times production's rows.
The stored prefix takes 2,052 bytes a row beside the full vector's 3,076, and a bits column 136 bytes, in the row.
A hash-only source update leaves the vector row and its graph entry untouched.
A re-embed replaces the stored vector.
Each minute's pass first reads, on a pooled connection, whether the fill is done and unpaused and whether a project's partition lacks one of its graphs valid, ready and live, and goes on only then; it logs `dispatch: meaning vector graphs awaiting their builds` with the graphs it then builds, builds a failed or invalid graph again, and finds the partitions of projects created since.

**The graph build is sized.**
Each graph build gets a `maintenance_work_mem` of its partition's rows of its kind times the bytes a row its graph was measured to need, 2,769 for a prefix graph and 845 for a bit graph, times 1.25, in whole MB and at least 64 MB (`store.MeaningGraphKind.BytesPerRow`, `meaningGraphNeed`).
The factor 1.25 rests on the measured builds: each was given 1.25 to 1.33 times the memory it then used, and none outgrew it.
A pass starts its builds side by side, largest need first, while four rules hold: no two build on one partition; the memory of the builds in flight stays within `DISPATCH_MEANING_GRAPH_BUILD_MEMORY` (default `1GB`); their CPUs, one and `DISPATCH_MEANING_GRAPH_BUILD_WORKERS` (default `0`) each, stay within `DISPATCH_MEANING_GRAPH_BUILD_CPUS` (default `1`); and at most twice those CPUs are in flight (`graphScheduler`).
The largest goes first because a slice of issues, asks or messages is read exactly until its graph is built, and the largest slice costs the most to read so.
So the defaults build one graph at a time, serially, at up to 1 GB.
A build's CPU claim ends once `pg_stat_progress_create_index`, read every 10 s, shows it waiting for old snapshots or past that, and its memory, its partition and its place in flight end when its statement returns.
The partition and the memory stay claimed until then because the build holds `SHARE UPDATE EXCLUSIVE` on its partition to its end, and nothing shows that its backend has given the graph's memory back to the system before that.
A build that fails holds no other back: the pass builds the other graphs, then logs the failure with the names of the graphs it built, and the next pass tries the failed one again (`TestAGraphBuildThatFailsHoldsNoGraphBehindIt`).
A graph that needs more than the memory budget builds last and alone, at the budget, and outgrows into pgvector's slower build on disk, logged at WARN (`dispatch: a meaning graph needs more memory than the graph builds' budget; it builds alone at the budget and outgrows into pgvector's slower build on disk`).
Each build runs with `max_parallel_maintenance_workers` at the budget's workers, so a value above 0 says the database's dynamic shared memory holds the whole memory budget at once and `max_worker_processes` and `max_parallel_workers` have room for the workers; with workers above 0, a memory budget above 44 GiB refuses the boot.
Set the memory to the smaller of a quarter of the database's memory and 7/12 of it less `shared_buffers`, and the CPUs to an eighth of its vCPUs; the configuration reference gives each setting's refusals.
Each build goes through the migration runner's concurrent build with the statement written from its parts (`pgmigrate.IndexBuild`, its `Settings` the build's memory and workers), not read with libpg_query: the parser's first call compiles its WebAssembly module, about 60 MiB of heap the serving process would then hold for good.
It logs `dispatch: building a meaning graph` with its memory and workers, and `dispatch: built a meaning graph` with how long it took.
Each lock wait of a graph build is bounded at 24 hours (`meaningGraphLockTimeout`), past `pgmigrate.IndexBuildLockTimeout`'s 5 minutes: before it turns valid, a graph build waits for every partial graph build still in its build phase, the longest a project's message graph, about 16 minutes at ten times production's rows.
Once its statement is sent, a build runs on in its backend past the stop of its process, as a search index build does (`buildOutlivingContext`, above).
The pass holds one connection of the shared pool for its coordinator and one for each build in flight, and each build's lock watch borrows another; a pass that gets no connection for a build within the store's lock timeout starts nothing more and ends once its builds in flight return (`TestAGraphPassThatGetsNoConnectionEnds`).

**Graph builds and the search index build keep out of each other.**
A pass holds its coordinator key on a pinned connection for as long as it runs, so one pass runs at a time across processes and releases, and the connection of each of its builds holds `store.MeaningGraphBuildsKey` in shared mode from before its statement is sent until the connection closes, also past the stop of its process.
A pass takes the coordinator key before it lists the graphs, counts their rows and marks repeats, so a pass that finds the key held reads no partition (`TestAGraphPassReadsNoPartitionWhileAnotherHoldsItsKey`).
A pass that finds that key held, another process's builds running on, builds nothing and drops no leftover of theirs (`TestAPassStartsNothingBesideAnotherProcesssBuilds`).
Before each build, the pass reads whether the search index build's key (`store.SearchIndexLockKey`) is held, and while it is, it starts nothing more and ends once its builds in flight return, logging `dispatch: the meaning graph pass starts no more builds; it ends once its builds in flight return` with the reason (`TestGraphPassStartsNothingWhileASearchIndexBuildRuns`).
These reads look in `pg_locks` and never try the key (`advisoryKeyHeld`): a probe that took a key, even for a moment, would make another session's try of it fail.
`store.BuildSearchIndexes` changes no index while `store.MeaningGraphBuildsKey` is held ("The search indexes are built after the migrations, not by one", above; `TestSearchIndexBuildStopsWhileGraphBuildsRun`): a concurrent build waits for a running partial graph build and fails at its own lock timeout.
The search index build takes its key before it reads the graph builds', and a graph build takes `store.MeaningGraphBuildsKey` before it reads the search index build's, so of the two started together, one sees the other.
Ship no index migration while graphs build: a migration's concurrent build waits for a running partial graph build up to `pgmigrate.IndexBuildLockTimeout`, 5 minutes, then fails, and the migrate run or the step-off boot fails with it.

Once a partition's graphs exist, every vector copied into it is also an insert into its kind's graph inside the statement that writes its source, which holds the source rows' locks until it commits.
The embedding queue therefore commits at most three rows per statement (`embedqueue.commitChunkRows`).
On the CI Postgres image, with a partition of 149,057 random vectors and its graph (400 MB) built at `m = 48` and `ef_construction = 400`, on a loaded host, a statement of 96 rows took 26.5 s (median, 276 ms a vector) and one of three rows took 0.85 s (median; p90 0.91 s; one of 160 took 2.02 s).
Nothing in the code bounds a statement's time.
The production-count prototype measured 59 ms a vector on the INFRA graph, about 0.18 s for three.
Before any graph exists, the 32 statements of a batch of 96 took 1.02 s in all against 0.84 s for one statement.

The builder builds graphs that are missing or not valid, and no part of the server rebuilds a valid one.
Every autovacuum of a partition runs its index pass (`vacuum_index_cleanup = on`, above).
A hiding write's copies leave the partition in its own transaction, and their dead entries stay in the graph until that index pass ("Dead entries do cost recall", above).
The builder logs the graphs awaiting their builds, and warns `dispatch: meaning vector default partition contains rows; use an exact scan` while the default partition holds rows.
Neither the fill nor initial index builds block server startup.

### Windows that repeat another window of their owner

A document or comment window repeats where its source is current and an earlier window of the same owner and model, by id, has a current source with the same `content_hash`; current means that the source's vector is of its present text, under the copy's model (`meaning_vectors_set_repeats`, migration `20261223070001`).
A search answers one window an item, so a repeat changes no answer, and in a graph it only takes a place in the walk.
So `text_repeat` marks it, the bits columns are null on a marked row, and neither bit graph holds it; the row stays in the table.
Whether a window repeats depends on its owner's other windows, which no index predicate can read, so the mark is a column.

Before a partition's first graph build, the pass sets every mark of the partition over 256 ranges of owners, each in a REPEATABLE READ transaction of its own under a 2-second `lock_timeout` that also deletes those owners' queue rows, and logs `dispatch: marked a meaning vector partition's repeated windows before its first graph build` (`markPartitionRepeats`).
After that, a row trigger on `meaning_vectors` queues the owner of each document or comment copy a write inserts, deletes or changes in its vector, model or owner, and one on `embeddings` (migration `20261223070002`) the owner of a window whose text changed, in `meaning_vectors_repeat_queue`, in the writer's transaction; the queue has no key on the owner, so two writers of one owner never wait on each other through it (`TestEachWriteThatCanMakeAWindowARepeatQueuesItsOwner`).
Each maintenance pass, after the owner repair, runs the repeat pass (`store.MarkMeaningVectorRepeats`) for up to 50 s over the queued owners of each partition that has had its first graph build: one short transaction an owner, which tries the owner's key without waiting, as the fill does, and leaves an owner a writer holds queued (`TestTheRepeatPassMarksEachQueuedOwnerAndLeavesABusyOneQueued`).
An owner whose marking fails stays queued with a warning, and the pass goes on with the owners after it (`TestAnOwnerWhoseMarkingKeepsFailingHoldsNoOwnerBehindIt`).
`envoy_dispatch_meaning_vector_repeat_queue_rows` is the queue rows the last pass of the process left for a later one, with no sample before its first pass.
A mark the pass changes leaves the row's old graph entry dead until a vacuum index pass or a rebuild of the graph removes it (above), and a new repeat stays in its graph until the next pass.
The partition move carries each row's mark (`attachMeaningVectorPartitionInTx`): the new partition has no trigger yet, and a mark left out would put a repeat back in its bit graph.

### The arms switch

`DISPATCH_MEANING_VECTOR_ARMS` is one switch over every meaning arm of search, read once at boot and `off` by default; turning it on or off rolls the server's pods one at a time, with no rebuild of the image.
With it `on` and the `meaning_vectors` fill done, every arm a search ranks runs as its meaning queue (below): the five at the present, and the issue, ask and message arms at a past time, which has no document or comment arm.
With it `off`, or `on` before the fill, a search sends one meaning statement on one connection and exports no snapshot (`api.TestASearchBeforeTheVectorArmsRunAnswersMainsRows`, `api.TestTheArmsSettingOffDarkensTheReadSideAlone`).
Its issue, ask and message arms, at the present and at a past time, walk the graphs of `embeddings` of their kind, `embeddings_cosine_issue`, `embeddings_cosine_ask_part` and `embeddings_cosine_message_block` (`internal/dispatch/api/search_meaning_before_arms.go`), under `hnsw.ef_search = 400` and `hnsw.iterative_scan = relaxed_order`.
At the present a walk that hands up fewer rows than its depth and leaves out one that qualifies gives way to an exact read of the arm's scope; at a past time the arm keeps the rows its walk found.
The document and comment arms do not run, and documents and comments are found by their keyword arms and, at the present, the meaning of their own windows.
Each of those graphs holds every project's vectors of its kind, so a window the reader may not read is never returned or counted, but it can change which readable items a walk finds (`api.TestASearchBeforeTheVectorArmsRunNamesNoHiddenRow`).
The related-item check of one project and its cross-project leg take the same test of the switch and the fill, and hold no document or comment arm: with the switch `on` and the fill done their arms run as a meaning queue (below), and otherwise walk the graphs of `embeddings` (`api.relatedMeaningSearch`, `api.relatedOtherProjects`).
A deployment turns the switch on once its fill is done and its graphs are built and recorded warm, and can turn it off again.
It turns the read side alone: the copies, a hiding write's delete of its owner's copies, the owner repair, the repeat pass, the stale-copy sweep, the graph builds and the prewarm run either way, so the partitions are current and their graphs warm when the arms are turned on.

While the switch is `off`, a search of the present whose request sends the header `Dispatch-Meaning-Vector-Arms: on` runs the arms for itself alone once the fill is done, so a deployment can compare its answers with the same search's without the header before it turns the switch on (`meaningVectorArmsHeader`, `api.TestTheArmsHeaderTurnsTheVectorArmsOnForItsOwnSearchAlone`).
A search at a past time, the answerer's searches and the related-item checks do not read the header.
A search that sends it starts no hedge (`DISPATCH_SEARCH_HEDGE_AFTER`), for the reason the boot refuses the hedge beside the switch (below), and `envoy_dispatch_search_degraded_total` counts none of its marks.
The header is no part of the HTTP API's contract, and is removed with the switch.

### The meaning queue

A search's meaning arms run as a queue of small statements, one for each slice an arm reads, a project's copies of the arm's kind (`meaningQueue`, `internal/dispatch/api/search_meaning_vectors_parallel.go`).
One statement over every partition would read them all under one plan, which the planner can turn into a sort of every row, and no limit in it would hold for one graph alone.
The arms are one list (`meaningVectorArmKinds`), joined from two in its own initializer, and not a registry that other initializers append to: Go initializes a package variable only after each variable its initializer refers to, so a statement written at package initialization holds every arm.
The projects are the search's own, each kept where its caller may read it, or for a search of every project each project the caller may read (`meaningVectorReadProjects`), so no item reads the partition of a project the caller may not read.
Every statement of a search that reads `meaning_vectors` runs under `plan_cache_mode = force_custom_plan` and names its projects as values the plan can see: PostgreSQL then plans and locks those partitions alone, where a generic plan locks every partition and makes a rebuild of a graph the search does not walk wait for it.
PostgreSQL prunes no partition by a value it takes from a row, nor by an `or` of two `= any` tests where one array is empty, so the candidate statement and the own-window probe (`meaningVectorArmFinds`) name the projects in one array beside the join's own project test, which looks redundant and is not.
A search at a past time takes its projects the same way, so one that names a project reads that project alone.
The reach read takes, for each of those projects and each kind the search ranks, the slice's copies and the state of its graph, in the search's own snapshot (`store.ReadMeaningReach`): the copies are the partition's statistics' estimate, which reads no row, or, for a partition never analyzed and for copies in the default partition, a count of them capped at the kind's bound and one more.
The graph pass analyzes a partition before the partition's first graph build where one of its slices is past its kind's exact-read bound: the fill copies issues and messages last, too few of a partition's rows for an autovacuum to analyze it again, and by the older statistics a search would read such a slice exactly in place of walking its graph (`TestAPartitionsFirstGraphBuildRefreshesItsStatistics`).
An analyze that fails is logged at WARN, and the pass goes on to its builds.
Each slice is read by one item, or by none, and the small slices of a kind share theirs:

- An exact read, of the slices within their kind's exact-read bound: below the kind's crossover, below which an exact read is the faster, 5,100 issue, 6,590 ask-part or 11,669 message-block copies, or at most 10,000 document- or comment-block copies (`store.MeaningGraphKind.ExactBound`).
  One item reads as many of them as hold no more copies together than that bound (`meaningExactItems`), since a statement costs its planning and a round trip however few copies it reads, and a deployment has many small projects.
  It orders its slices' copies by their full `halfvec(1536)` distance and keeps the arm's candidates of them that pass the arm's tests.

- A walk, of a larger slice whose graph is recorded warm ("The prewarm", below), which hands up the slice's nearest L rows by its graph's distance: 150 issues, 150 ask parts, 200 message blocks, 1,000 document blocks or 3,000 comment blocks, or in a search of one project 400, 400, 1,000, 1,700 or 3,000 (`store.MeaningGraphKind`'s `L` and `OneProjectDepth`).
  Its batch sets `hnsw.ef_search` to that depth, at most pgvector's 1,000, past which the iterative scan carries the walk on, and turns sorts off, so the walk is the plan whatever the planner's costs say, and sets both back after the walk.
  After the walk, the batch reads whether the slice's graph is still the one the search's snapshot names: a `REINDEX CONCURRENTLY` can swap a new graph in under a search that holds its locks, and where one did, an issue, ask or message slice is read exactly instead, and a document or comment slice is left out, marked `graph_held`.
  The walk's own statement makes the same test (`meaningGraphCurrentSQL`), and both are needed: a test in an earlier statement can still see the old graph once after a swap, and only the test after the walk sees a swap that landed once the walk was planned.

- A short read, after an issue, ask or message walk that handed up fewer rows than its depth: a count of the rows that pass the walk's tests, at most one more than the walk handed up, which reads no vector, and where it finds more, the slice's exact read in the walk's place.
  Near-duplicate vectors can end a graph's walk before its limit whatever its settings, so a short walk does not show that the slice holds no more rows.
  The document and comment arms keep a short walk's rows: at ten times, a whole-slice read sorts tens of millions of copies.

A slice whose graph is cold or missing is walked within a budget, read exactly or left out ("A cold or missing graph", below).
Once every item has ended, Go merges each kind's walks by their walk distance and keeps D of them, 400 issues, ask parts or message blocks and 3,000 document or comment blocks, or the one-project depth, and keeps the exact reads' rows up to the arm's 1,000 candidates; one candidate statement for each kind then reads the kept walk rows by key in their own partitions for their full distance and projects the arm's rows, which the page statement binds as jsonb (`meaningQueue.merge`, `meaningArmsBoundSQL`).
The rerank's distance is the stored vector's, at half precision: on the production-shaped seeded corpus (2026-12-09) it differed from the `vector(1536)` distance read off `embeddings`, as the own-window terms read it, by at most 1.7e-5, so both stand on the one scale that the fusion's meaning list and the meaning floor read.
The candidate statement tests nothing again: each item tested every row on the same snapshot.
At a past time the exact read takes its rows, and the candidate statement its vectors, from `embeddings`, so each distance is the full `vector(1536)`'s, as that search measured it then.
The walk at a past time reads the present `meaning_vectors`, which holds every vector that a window at the cut may keep, so the fill's record is read as it stands now and not at the cut (`meaningVectorsFillOn`).
Each statement that binds a parameter it does not use names it in a CTE that nothing reads (`meaning_arms_unread`): PostgreSQL gives a parameter its type where the statement names it, and refuses a statement that names a higher parameter and leaves a lower one out.

The search fixes one deadline before its transaction begins, and its keyword read, every item on every connection and its page run within it, each item under a `statement_timeout` of the time left.
It reads the fills' records and makes its helpers' marks (`meaningHelperMarks`) before that transaction opens, since each needs a pooled connection beside the search's own, and `poolguard` refuses one to a caller that already holds one.
After it opens, a record not yet read as done would count as not done, and no helper would start.
That bound and the item's savepoint (below) go in one round trip before the item's batch, and on conn 0 the lowering and restore of `lock_timeout` (below) go before both; the bound of the lock batch before the reach read goes ahead of it too (`meaningQueue.runItem`, `meaningQueue.conn0Lock`, `meaningQueue.readReach`).
PostgreSQL takes a statement's locks as it parses it, and pgx parses every new statement of a batch before it runs the first, so an item can wait for a lock, and end there, before a setting or a savepoint queued in its own batch would stand.
Its own connection, conn 0, and up to four helper connections, one in a search of one project, serve the queue, costliest item first by an estimate of each item's time (`meaningQueue.cost`), all under the search's one meaning slot, so a slot costs up to five of the pool's connections.
The estimates (`meaningWalkCost` and the two beside it) are measured milliseconds; a document or comment item has no measured time and goes first.
Every connection reads one snapshot: conn 0 exports it as its transaction's first statement (`pg_export_snapshot`), and each helper, once the query's vector exists, takes a connection within 5 ms (`meaningArmsAcquireWait`) and opens, in one round trip, a `REPEATABLE READ READ ONLY` transaction that imports it, under the meaning scan's settings and what is left of the bound; at a past time it opens through `asof.BeginImport` ("A read at a past time binds each statement to the cut", above).
So every item, the keyword read and the page read one snapshot (`api.TestAHideBetweenTheExportAndAHelperChangesNoItem`).
A helper that gets no connection stays out, and the search goes on with fewer: conn 0 serves the queue alone where none opens (`api.TestASearchWithNoHelperConnectionServesItsQueueAlone`), and where the export fails, after the search begins again (`api.TestASearchWhoseExportFailsServesItsQueueAlone`).
The export comes first because a failed one aborts the transaction, which is cheap to begin again only before any read, and because PostgreSQL refuses an export inside a savepoint (SQLSTATE 25001), which a failed read can leave open.
The 5 ms cannot be zero: `pgxpool` has no try-acquire, and it refuses a context that has already ended even while a connection is idle.
Five milliseconds are ten times the p95 (0.50 ms) of the ping `pgxpool` sends on a connection idle for more than a second, the slowest part of an acquire from a pool with idle connections, and it keeps a helper from waiting in the pool's line beside other requests.
The 5 ms bound the wait for a connection alone, at the present and at a past time: a context that ended during the opening round trip would make pgx close the connection.
Conn 0 runs its keyword (BM25) read and its count first, holding no partition lock, and joins the queue once its count has answered and its vector is in hand.
The first helper to open takes `ACCESS SHARE` on every partition the search reads, with each of its graphs, and on every other relation the items read, then reads the reach and builds the queue (`meaningQueueLocks`); where no helper opens, conn 0 does.
Conn 0 takes that read only once every helper has opened or stayed out, since no helper joins after it: a search at a past time has no keyword read to do first, and without that wait it would serve its queue alone.
A table that an arm's reads name stands in the arm's `relations` too: on a lock the first helper does not hold, an item can time out there as well, which ends every helper and leaves the rest of the queue to conn 0.
While a helper holds a connection, every connection of the queue waits at most 50 ms for a lock (`meaningArmsLockWait`), and an item a lock wait ends elsewhere, in its parse or in its plan, runs on the first helper, which holds every lock an item takes: an exclusive request queued behind one connection of the search, such as a plain `REINDEX` of a graph or an `ALTER TABLE`, would otherwise hold another connection of the same search behind it while the first waits for the search in Go, a cycle Postgres cannot see (`api.TestATimedOutItemRunsOnTheFirstHelper`).
Conn 0 and the first helper run each item in a savepoint, so a failed item rolls back and the connection goes on, and an item a helper fails runs on conn 0 (`api.TestItemsAHelperFailsRunOnConn0`).
Where that rollback fails, the connection's transaction is lost (`meaningQueue.settle`): a helper ends and leaves its items to conn 0, and on conn 0 the search ends there and its keyword fallback answers, marked `meaning_timeout` (`api.TestASearchThatLosesItsTransactionToAnItemAnswersByKeywords`).
Where the first helper ends with items left, every helper ends, since its locks end with its transaction, and conn 0 takes the rest only once each has returned, under the lock wait it had before.
A rollback to a savepoint and its release go as two statements (`meaningUndo`): in one batch PostgreSQL reads the release while the transaction still stands failed, and refuses it before the rollback runs.
Where Postgres ends an item at the search's deadline, the search ends there and its keyword fallback answers, marked `meaning_timeout` (`api.TestAHelperEndedAtTheBoundEndsTheSearchThere`).
A search whose embedding fails answers by its keyword statement, marked `embedder_unavailable`, and its helpers open no transaction (`api.TestASearchWhoseEmbeddingFailsAnswersByKeywordWithItsHelpersStarted`); one that ends while its helpers run cancels them and waits for them.
The boot refuses `DISPATCH_SEARCH_HEDGE_AFTER` beside `DISPATCH_MEANING_VECTOR_ARMS=on`: the hedge's keyword read would repeat the meaning transaction's on another connection.
A search's record and access-log line name its shape followed by `+vectors` where its arms ran as its queue (`searchShapeVectors`).

The related-item check of one project, with the switch `on` and the fill done, runs its issue, ask and message arms as such a queue on the one connection of its meaning stage, with no helper, at the one-project depths, all within a search statement's bound from the queue's start, and its statement binds the rows their candidate statements answered (`api.runRelatedMeaningQueue`, `api.relatedMeaningBoundStatement`); its documents and comments take the meaning of their own windows.
Its cross-project leg runs, on the leg's own connection, the ask items of each other project its caller may read, at the depths of a search of several projects, then reads back what their candidate statement answered (`api.relatedOtherProjectsQueued`, `api.relatedOtherProjectsBoundSQL`).

The exact-read bound of the document and comment kinds is 10,000 copies: ordering that many of a project's comment copies by their full distance takes about 43 ms, and 20,000 about 194 ms.

### Filtered document and comment slices

A search of the present that sets `status`, `author` or a written-time window (`since` or `until`) and ranks documents or comments reads each slice of those kinds above the exact-read bound, 10,000 copies, through one count pass per kind (`internal/dispatch/api/search_meaning_filtered.go`); every such slice of the search, a dependent slice, shares its kind's pass.
A walk with the filter inside it can end long before its limit where few windows pass, and no filter field is copied onto `meaning_vectors` for a graph to serve.
An unfiltered search, and a slice within the bound, read as "The meaning queue" says.

Each kind has a filtered allowance A_f, the fraction f of it that the pass takes, and two row bounds sized from the largest warm measured cost, rounded up, of a live row the pass reads (c_pass) and of a window the code read ranks (c_code): the pass reads at most R = ⌊f·A_f/c_pass⌋ live rows, and the code read ranks at most T = ⌊(1−f)·A_f/c_code⌋ windows, declared on the graph kind (`store.MeaningGraphKind`'s `FilteredPassRows` and `FilteredExactWindows`) and held to A_f, f and the costs by `api.TestTheFilteredKindsDeclareTheBoundsTheirAllowancesAndCostsGive`.
A search of one project and a search of every project take the same values:

| kind | A_f | f | c_pass | c_code | R | T |
| --- | --- | --- | --- | --- | --- | --- |
| document | 1 s | 3/4 | 404 µs | 5 µs | 1,856 | 50,000 |
| comment | 4 s | 7/8 | 108 µs | 7 µs | 32,407 | 71,428 |

**One place per process.**
Before any pass, the search tries once, without waiting, to take the process's one extended-budget place (`meaningSlots.tryFilteredPlace`, from `meaningQueue.build`), and that one try serves both kinds; a search with no dependent slice tries none.
A search that holds the place gives it back only once its meaning queue has stopped (`meaningQueue.stop`), after every helper has returned and given back its connection, whatever ended the search.
A search refused the place runs no pass: each dependent slice whose graph is recorded warm takes a first-search walk (below) within its share of the time left, and a cold or missing one is left out, marked `graph_cold` or `graph_missing`.
The place adds no meaning slot and no helper connection.
It exists because a filtered search spends up to 1 s on documents and 4 s on comments while it holds a meaning slot and its helpers' connections, so a few such searches at once would otherwise hold every slot.

**The pass.**
A kind's pass is one item of the queue over its dependent slices' projects alone, in the search's snapshot (`meaningItemArm.passStatement`).
It first reads whether each of its four indexes is valid, ready and live, the three on `search_items` and `issues_project_status` ("The search indexes are built after the migrations, not by one", above), and every later step runs only where they are.
It reads the kind's rows of `search_items` that pass every filter the search sets, through the index of the first it sets of `status`, `author` and the written time, and tests the others on each row: for `status`, the projects' issues in that status through `issues_project_status`, or through `issues_project_list_order`, which includes the status, where many of a project's issues hold it, then their items through `search_items_project_kind_issue_key`; for `author`, `search_items_project_kind_author`; for the written time, `search_items_project_kind_written_at`.
It keeps an item only where its owner is live as the arm tests it, a comment with no `deleted_at` and a document whose artifact has no deletion mark, so it reads a deleted passing row and does not count it, and it stops at R + 1 live rows, each issue a `status` pass reads counted among them.
Within R, it reads each kept item's windows of the kind by `meaning_vectors_owner_idx (kind, owner_id)` in the dependent projects, and keeps each window that has a code, its kind's bits column not null, so a window marked `text_repeat` is not counted, and that passes every test of the walk.
The lateral reads of the pass keep their `offset 0`, and the arms' owner reads their `limit 1`: without it PostgreSQL can flatten the read into a plain join, and then scans or hashes a whole table where each row needs one probe of a key.
It answers each project's window count, with the windows' ids where the count is at most the larger of T and the walk's depth (`meaningQueue.recordPass`).
It ends `ok`, a complete count; `row_bound`, its read passed R; `indexes_missing`, one of its indexes was not valid, ready and live; or `timed_out`, its deadline ended it (below), with its partial count discarded.
Only a complete count proves a slice's windows.
In a filtered search the first helper also takes `ACCESS SHARE` on `search_items` (`meaningQueue.lockRelations`).

**The path of each slice.**
Once its kind's pass has ended, each dependent slice takes one item (`meaningQueue.queueDependents`):

- A code read, where the complete count is at most T, whatever the state of the slice's graph.
  It reads the counted windows by the partition's primary key and keeps the walk's depth of them nearest the query's bits by Hamming distance, ordered by the distance plus 0, an expression no graph serves, so the read stays exact; it tests nothing again, since the pass tested every window on the same snapshot (`meaningItemArm.codeStatement`).
  Its rows join the kind's walk rows, so the merge keeps D of them and the candidate statement reranks them by key.

- A walk, where the complete count is above T, the pass stopped at R or one of its indexes was missing: the slice's graph walked with the filter before its limit, where the graph is recorded warm; a cold or missing graph leaves the slice out, marked `graph_cold` or `graph_missing`.

- A fallback walk, where the pass timed out: the same walk, where the graph is recorded warm.

Every filtered walk, a fallback and a first-search walk among them, sets `hnsw.max_scan_tuples` to its graph kind's `FilteredScanTuples`, 1, after any test's setting, so no test raises it, and back to pgvector's default of 20,000 after the walk in the same batch: the walk keeps what its graph's first search finds that passes the filter and scans no further, so its time bound, not a visit cap, limits it.
Its `hnsw.ef_search`, L and D are an unfiltered walk's, and a walk whose graph a rebuild swapped is left out, marked `graph_held`.

**Time.**
Each item's work starts within its share of the search's time left: the time left less 1 s, divided by ⌈items not yet started, this one among them, ÷ connections taking items⌉, at most the time left (`meaningQueue.shareLocked`), read at every start.
The 1 s (`meaningShareReserve`) is kept for the work after the items, the merge, the candidate statements and the page; it leaves them that time and does not promise that they end within it.
The pass's statements, a retry among them, run to one deadline, fixed at its first start at f × min(A_f, share) from then and moved earlier, never later, by the share at each retry; its time P runs from its first statement's start to its end, and is 0 where none started.
A dependent slice's statements, a retry, a hand-off to another connection and a fallback among them, run to one deadline, fixed at its first start at max(0, min(A_f − P, share)) from then, or at max(0, share) for a first-search walk, and moved earlier, never later, by the share at each later start (`meaningQueue.filteredTimeout`).
So the pass's time counts once against each slice, and waiting before a slice's first start spends the search's time, not the slice's allowance.
Work that finds no time left before its deadline starts nothing.
Each statement runs under a `statement_timeout` of what is left to its deadline, in a savepoint on whichever connection runs it, and one that bound ends before the search's deadline rolls back to its savepoint while its connection goes on (`meaningQueue.filteredTimedOut`).
A pass that ends so, or finds no time to start, ends `timed_out`, and each dependent slice takes a fallback walk, which starts only where its own deadline leaves it time.
A slice's read that ends so, or finds no time to start, is discarded, and the slice is left out, marked `filter_budget`, with no fallback.
A statement ended at the search's own deadline still ends the search, and a caller's cancellation ends it first.

**The marks.**
A completed code read is unmarked, also where the slice's graph is cold, missing or held.
A completed filtered walk keeps its rows, and marks the answer `degraded: meaning_partial` with cause `filter_budget` (`meaningQueue.markFiltered`):

- always after a pass that timed out, and in a search refused the place, whatever it finds;

- after a complete count above T, a pass stopped at R or a missing pass index, only where it hands up fewer rows than its depth and no complete count proves that it holds every counted window: the test compares the ids the pass counted with the walk's, since equal counts prove no equal rows.
  At the values above, T is larger than every walk's depth, so the pass keeps no ids for a count above T, and a short walk after one is marked.

A walk the pass chose that fills its depth is unmarked.
The page takes a marked walk's project as one the arm did not reach (`meaningQueue.reach`), so a document or comment that the walk missed and a keyword arm found keeps the meaning of its own windows.
A search that held the place records one `filtered_pass` step for each kind whose pass ended, with its graph kind, P and its end ([Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md), "Search records").

### The prewarm

A walk is fast only while its graph and the relations it reads beside it are in shared buffers, so a search walks a graph above its kind's exact-read bound only once the prewarm has recorded it warm, and walks one it has not only within a budget ("A cold or missing graph", below).
Each process that has an embedder and whose roles include `worker` runs the prewarm (`api.RunMeaningVectorPrewarm`) whatever `DISPATCH_MEANING_VECTOR_ARMS` says: it reads every minute whether the `meaning_vectors` fill is done, and once it is, runs a pass every minute, each bounded at 10 minutes (`api.TestThePrewarmStartsOnceTheFillIsDoneWithTheArmsOff`).
A pass reads, for each graph the catalog holds valid, ready and live that the database does not record warm, the set `DISPATCH_MEANING_PREWARM_SCOPE` names into shared buffers with `pg_prewarm`, and then the graph itself:

- `graphs`, the default: the primary keys of the tables a walk probes for each row it visits (`embeddings`, `artifacts`, `issues`, `projects`, `document_search`, `artifact_deletions`, `comments`, `messages`, `asks`, `graph_nodes` and `search_items`) and `artifacts_id_text`, and the partition's heap and btrees, its primary key among them; the owner rows those probes reach and the vectors' TOAST are read on demand.

- `rerank`: also the partition's TOAST relation and its index, which the rerank and the exact reads detoast, and for a document or comment graph every row a walk of its kind probes, 2,000 windows a statement, each in a transaction of its own, with hash and merge joins off, so each row is reached by the probe a walk makes (`api.TestAPrewarmReadsTheRowsAWalkReads`).
  Each batch is a transaction of its own so that no pass holds a snapshot for minutes, since a vacuum keeps every row version that an open snapshot may still read.
  The read counts a column of every row it joins (`rowsCounted`), so that PostgreSQL drops no join as unused and leaves its rows unread.

Its sessions, `DISPATCH_MEANING_PREWARM_SESSIONS` of them (default 1), each on a connection of its own held for the pass, take ranges of 2,048 blocks (16 MiB) and batches of rows from one queue, the graphs last and smallest first, so the graphs are the last pages read and stay in shared buffers wherever the set fits.
A session gives its connection back only after its last read of the backend's statistics, since another caller's reads on that backend would count as the session's.
Set the sessions to the largest count whose reads stay within a quarter of the database disk's read IOPS and a quarter of its read throughput; one session reads about 92 MB/s.
A pass keeps its place in each relation, by its OID at its file node, and in each partition's rows, across passes under the epoch of the database server's current start, so a set larger than one pass is read over several (`api.TestAGraphLargerThanOnePassBecomesWalkable`); a new epoch, or a relation whose file node changed, starts over.

It records a graph warm as soon as the graph's whole set has been read in this epoch (`store.RecordMeaningVectorResidency`): a row of `meaning_vectors_residency`, keyed by the graph's OID (migration `20261223070100`), with the graph's and its partition's current file nodes, under the epoch of the server's current start (`meaning_vectors_residency_epochs`), written only where that epoch still stands and both files are the ones the pass read, so a crash or a rebuild during the pass records nothing.
In the same statement it removes each row of the partition whose graph is no longer one of its valid, ready and live indexes, such as the graph a `REINDEX INDEX CONCURRENTLY` replaced (`store.TestARebuiltGraphsResidencyRowReplacesItsOldOne`).
Both tables are unlogged, so crash recovery truncates them as it empties shared buffers, and a clean restart leaves an epoch whose start no longer matches, which the next pass replaces: after either, every built graph is cold until a pass reads it again (`store.TestARecordedGraphGoesColdWhenItsFilesOrTheServersStartChange`).
A recorded graph is read again only once its file changes, as after a rebuild (`api.TestARecordedGraphIsReadAgainOnlyOnceItsFileChanges`); a finished `REINDEX INDEX CONCURRENTLY` leaves every page of the new graph in shared buffers (GraphRebuilder: 584,670 of 584,670 pages of a 4.46 GiB graph, runs `20261218T200940Z-f70e66631bc1-ddd5` and `-5d5c`), so that read finds its pages there.
After each pass, the prewarm reads, for each graph recorded warm, the blocks of the graph and of its partition's heap read from outside shared buffers since the reading before (`pg_statio_all_indexes`, `pg_statio_all_tables`), publishes the sum of each kind's graphs as `envoy_dispatch_meaning_graph_misses{kind}`, since a graph's name holds its project's key and `/metrics` asks for no credential, and logs the graphs that missed (`dispatch: recorded meaning vector graphs missed shared buffers since the last reading`); it reads nothing into shared buffers (`api.TestTheMissCheckSumsRecordedGraphsMissesByKindAndReadsNothing`).
A graph that keeps missing is one that shared buffers, beside the rest of the working set, no longer hold.
Each session logs one line at the end of each pass, also where it read nothing, `dispatch: meaning vector prewarm session read`: the pass, the session's ordinal from zero and the scope, the bytes and seconds of its `pg_prewarm` ranges (`sequential_bytes`, `sequential_seconds`) and of its row reads (`probe_bytes`, `probe_seconds`), what its backend read from storage over the pass (`read_bytes` and `read_ms`), the graphs the pass recorded (`graphs_recorded`) and how many slices above their kind's bound still have a graph built and not recorded warm (`graphs_left`).
The same ordinal and scope label `envoy_dispatch_meaning_prewarm_bytes_total{read="sequential"|"probe"}`, `envoy_dispatch_meaning_prewarm_read_seconds_total` and `envoy_dispatch_meaning_prewarm_passes_total`.
The byte counter accumulates the range and row-read bytes, the time counter accumulates backend I/O time, and the pass counter advances even for an idle or failed pass (`api.TestThePrewarmPassReportsEachSessionsBytesTimeAndScope`).
With `track_io_timing` off, the backend reports zero I/O time.
Where the backend statistics cannot be read, the line has `read_error` instead of `read_bytes` and `read_ms`, and the time counter does not advance for that missing measurement.

`pg_prewarm` ships with PostgreSQL but is not a trusted extension.
A pass creates it where it is missing, which Cloud SQL's `dispatch` login, a member of `cloudsqlsuperuser`, may do.
Where the login may not, the pass logs `dispatch: meaning vector graphs cannot be prewarmed: pg_prewarm is not installed and this login may not create it; every graph above its kind's exact-read bound stays cold` once, and a superuser's `create extension pg_prewarm;` in the Dispatch database lets the next pass read them.
There is no readiness gate: readiness is the server's `/healthz`, and a cold graph is the database's state, not the server's.

### A cold or missing graph

A slice above its kind's exact-read bound whose graph is valid, ready and live but not recorded warm is cold, and one whose graph is not built, or whose copies sit in the default partition, is missing (`store.MeaningReachCold`, `store.MeaningReachMissing`):

- An issue, ask or message slice whose graph is cold is walked only within its item's share of the search's deadline, the time left less 1 s, divided by ⌈items not yet started, this one among them, ÷ connections taking items⌉, and within what is left of the search's cold budget, 1 s from the queue's start (`meaningQueue.coldTimeout`).
  The cold walk runs in a savepoint under that bound, and one the bound ends, in its parse or later, or one not started within the budget, drops that slice alone, marked `graph_cold`, while its connection goes on (`api.TestAColdGraphsWalkEndsAtItsShare`).
  Without the budget, a queue after a restart, every graph cold, would hold its meaning slot about 13.7 s, and the 4 slots would fill within about 2 s at 2 searches a second (`meaningColdBudget`).

- An issue, ask or message slice whose graph is missing is read exactly, and the answer is not marked.

- A document or comment slice whose graph is cold is left out, marked `graph_cold`, and one whose graph is missing is left out, marked `graph_missing`; its documents and comments take the meaning of their own windows where their keyword arms keep them.
  A filtered slice whose complete count is at most T is read by its windows' codes whatever its graph's state, and that read, once completed, is unmarked ("Filtered document and comment slices", above).

An exact read, and a short read after a cold walk, run under the time left, so a cold graph's budget does not bound them.
A reach read that fails on the first helper is read again on conn 0, and one that fails there too leaves every slice out, marked `reach_failed`, and logs `dispatch search: reading how the meaning arms reach their projects failed, so the search ranks without them, marked degraded`.
A slice left out marks the answer `degraded: meaning_partial` with its cause; [Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md) says how the request line, the search record and `envoy_dispatch_search_degraded_total` name it.

