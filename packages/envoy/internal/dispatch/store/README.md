# Dispatch store

**Name a new migration for the UTC instant it was created.**
Use `migrations/<UTC timestamp>_<name>.up.sql`, with the timestamp in `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`).
Every numbered file keeps the number it merged with, and the numbered series closed at `0161_delivery_run_warnings.up.sql`, recorded in `migrationid`.
`TestMigrationSetTakesNumbersThenTimestamps` uses `migrationid.Check` to require each number through that file once, refuse higher numbered versions, and require a real UTC instant for every timestamp.
Two open pull requests that take the next number can collide without a Git conflict, whereas timestamps from distinct instants sort separately.
Give each migration's own `.up.sql` a header comment that describes it, as `0129_document_edit_notices.up.sql` does, and do not copy that description into another document.
This README sits beside the directory because the directory is embedded with `all:`.
Both readers, `pgmigrate.LoadBuilt` at boot and `pgmigrate.Load` in the store's tests, refuse a set holding anything but `<version>_<name>.up.sql` or `.down.sql`.

Boot applies each embedded forward migration that `schema_migrations` lacks in numeric version order (`Store.Migrate` and `migrateSet` in `store.go`).
Dispatch creates the table under its advisory lock so that simultaneous boots do not race to create it.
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
It reads the base the run's tree lands onto, the migrations of the change base `LEGION_BASE_SHA` that CI's test legs pass (`.github/scripts/with-legion-base.sh`), which the repository `@dispatch_migrations_base` holds as bytes (`bazel/change_base.bzl`), and the head, the migrations the test binary embeds; it logs each set's file count and digest, and pairs each migration the head adds with each migration of the base above it.
Its key holds the two sets of migrations and no commit, so a new base with the same migrations leaves its result cached.
`DISPATCH_MIGRATION_BASE` and `DISPATCH_MIGRATION_HEAD` are for a person's run by hand: each, only where it is set, names a commit whose migrations the test reads with git in place of the base's or the head's.
CI never sets them, and the Bazel target inherits neither.
Where a pair exists, it seeds every table of a database migrated through the migrations both orders share (`seedEveryTable`), applies the base's set and then the tree's to two clones of it, the order of a deployed database, and the tree's set in version order to a third, the order of a fresh one, and compares the schemas (`pg_dump --schema-only`) and the rows of every table.
A column whose values differ between the two clones of the deployed order, as one a migration fills with `now()` does, is compared only on whether each value is null, and the test logs it.
`schema_migrations` is compared on each version, name and checksum; in each clone, each `applied_checksum` must be the checksum of the file that clone applied.
A difference fails the test and names the pair and its two files, with the schemas' diff or the first table and row that differ; where no pair alone differs, it names every pair, with the difference of the whole orders.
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

`TestEveryMigrationFileIsEmbedded` checks the files on disk against the `all:` embedding, and `TestTheEmbeddedMigrationsPassEveryCheckLoadMakes` runs `pgmigrate.Load` on the embedded set.
The [package documentation of `internal/pgmigrate`](../../pgmigrate/doc.go) describes the loaders, version identities and verbatim refusals, retry and lock rules, and migration execution modes.
`laneDatabase` in `cmd/dispatch/twobuild_harness_test.go` and the browser harness in `packages/dispatch/e2e/harness-listeners.ts` put the previous release first on an empty database before migrating it forward.
Between those migrations the two-build tests' previous release writes rows through its own API (a project, two issues, the second's spec citing the first issue and that issue's spec, comments by a person and a session, an ask with a follower, a project document with a comment and a status change: `seedThroughTheEarlierBuild`, `cmd/dispatch/twobuild_seed_test.go`, which logs each table's added rows as `seeded rows: <table> <count>` and fails when a table those writes fill gained none), so this tree migrates forward over those rows.
`TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration` checks that order for an intentional edit with a replaces line, and its control checks that the earlier build refuses the applied edit on a database the newer build migrated from empty.
A migration that cannot run over the rows production holds, such as a `not null` column with no default on a table the seed fills, fails the lane.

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
Migration `20261208053027_pg_textsearch` creates the extension if absent and leaves an existing installation at its current version.
A failed catalog read logs a warning and does not stop startup.

## Migration guardrails

There is no pre-deploy migration census, and the loader refuses migration-census companions.
CI lints only added `.up.sql` files under `packages/envoy` migration directories outside `testdata`, not existing edits or `.down.sql` files.
The selector, [`.github/scripts/squawk-migrations.sh`](../../../../../.github/scripts/squawk-migrations.sh), uses the edited-migrations base and the first-line non-transactional marker, and refuses control characters in added file names before invoking Squawk.
A finding fails CI.
The root [`.squawk.toml`](../../../../../.squawk.toml) owns the rules and disabled-rule reasons.
A reviewed statement-local exception uses Squawk's `-- squawk-ignore <rule>` comment beside that statement.

What the pre-merge check refuses in a landed Dispatch migration, a change of a statement or a directive line whatever its replaces lines, is in [`pgmigrate`'s documentation](../../pgmigrate/doc.go), "Checking edits before merge": a change of behaviour is a new migration.

Each `<version>_<name>.down.sql` is a script an operator runs by hand, and no runner applies it.
`TestEveryDownFileRestoresTheSchemaBeforeItsUp` (`down_files_test.go`) applies each one right after its up file on a fresh database and requires the schema that stood before the up file; it holds the scripts it ran to the `*.down.sql` files of `migrations/`, so a new down file is tested with no change to the test.

**A rollback run by hand is one transaction.**
Run each `.down.sql` file with `psql -v ON_ERROR_STOP=1 --single-transaction -f <file>`.
A rollback that a migration's comment prints runs the same way, copied into a file of its own without its `-- ` marks.
Without `--single-transaction`, `psql` commits each statement on its own, so a statement that fails leaves the ones before it done and the version row still recorded: a recorded version whose schema is partly gone, which no boot puts back.
With it, a failure rolls the whole file back.
The exception is a file that drops an index `concurrently`, which PostgreSQL refuses inside a transaction: run it with `psql -v ON_ERROR_STOP=1 -f <file>`.
Each such file is that one `drop index concurrently if exists` statement, and, run in `packages/envoy`, `grep -li 'drop index concurrently' internal/dispatch/store/migrations/*.down.sql` lists them.
Such a file keeps its version row, so no boot builds the index again; its `.up.sql` statement, run by hand with `psql -v ON_ERROR_STOP=1 -f <file>` outside a transaction, does.

**A cold migration of the whole set stays under 20 s.**
`//packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test` times `Store.Migrate` of an empty database through the whole set in the race-built test binary of `cmd/coldmigration`, on a PostgreSQL 18 of its own, and fails above 20 s; the delivery target is at most 12 s.
It runs in `test-arm64` on `ubuntu-24.04-arm`, the class of the store's tests, which build their templates from such a migration, alone in its leg.
As an `external` test it runs again, never from a cached result, in every run that selects it and runs its legs; whether a pull request's run runs them is its gate's decision (`.github/ci-notes/ci-job-targets.md`, "The pull-request gate").
Its `test.log` prints the binary's embedded build information, the text `go version -m` reads, with `-race=true`, then the count of migrations, the time and the bound.
Past the bound, a baseline schema replaces a prefix of the set only when each deployed database records each version of the prefix with the identity the set's file is or names, read from that database's `schema_migrations`, and a test on a real dump of a database the pre-baseline set migrated shows that it upgrades onto the baseline with no migration applied twice and with a fresh database's schema.

See [Lock waits and retries](../../pgmigrate/doc.go) for the shared runner mechanism: transactional per-statement bounds, a migration's `SET LOCAL statement_timeout` override, and a non-transactional session's `statement_timeout`, which `PinSession` and a concurrent drop leave as they find it, and which a concurrent build sets to 0 with `transaction_timeout` and gives back on return.
That section also owns the shared retry budget and selective lock-watch semantics, including why the budget is not a whole-boot deadline.
The [operating-limits reference](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) owns registered values; [`pgmigrate/lock.go`](../../pgmigrate/lock.go) owns other bounds, including `MigrationStatementTimeout`.

Graph-writing migrations also have a static CI test, `TestEveryGraphWritingMigrationOpensAndSealsItsTransaction`.
Its graph-specific reader uses the surviving PostgreSQL parser to inspect every embedded migration, including untaken branches, for direct literal open/append/seal calls, bounded node writes, migration-file authority and protected helpers.
Only that CI test calls the reader; no boot or deployment path runs it.
"Graph-writing migrations use the transaction protocol", below, gives the required SQL form.
`TestTouchedTablesOfAGraphWritingMigrationAreTheTablesItLocks` independently observes every embedded migration through `Store.MigrateSet`, before transactional commit, and compares its locks with an operation/table matrix in both directions.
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

A release repairs existing rows with an idempotent pass at boot and again on a later path that reaches them, so an earlier build still serving during a roll cannot undo the repair.
[`docs.Service.RestoreDecidedWordings`](../docs/decided_wording.go) is one such repair: it runs at boot, and each document's settlement, a write, runs it again on that document's asks (`restoreDocumentDecidedWordings`).
[`api.RepairIssueAsks`](../api/issue_ask_repair.go) is the exception: it runs at boot and on `api.IssueAskRepairInterval`, never on a read, because it can write documents.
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

**A unique index on a large table is built concurrently too.**
`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS`, in a migration of its own with the same first line, takes `SHARE UPDATE EXCLUSIVE` on the table, which no ordinary read or write waits on, where a build inside a transaction takes `SHARE` and holds off every write for the whole build.
Beyond what any build can fail on, a unique build checks the rows against its key: where two rows share a key, Postgres fails the build with a unique violation (SQLSTATE 23505, `could not create unique index` where the rows were there before the build), the runner's error adds the key from Postgres's detail, the migration's version is not recorded, and the boot fails.
The failed build leaves an INVALID index of the migration's name, which no read uses and which the next attempt drops before it builds again, so each later boot fails the same way until the rows no longer share the key.
Postgres can go on refusing a write that repeats a key through that INVALID index (the `CREATE INDEX` documentation, "Building Indexes Concurrently"), so such a migration ships a `.down.sql` that drops its index with `DROP INDEX CONCURRENTLY IF EXISTS`, and when a release that failed so is rolled back, an operator runs it.

## Rolling releases

**A migration must leave the release before it able to read and write the schema.**
The app Deployment in `envoy-infra:gcp:Dispatch` rolls above one replica (`minDispatchReplicas` in `infra/gcp/dispatch.go`) unless `replaceUnderHold` selects `Recreate` in `infra/gcp/dispatch_kube.go`.
During a roll the new build migrates at boot while the previous build is still serving, and the previous build's queries also run against the new schema if that build is restarted for a compatible rollback.
Boot leaves versions it has no file for alone and supplies no compatibility shim (`migrateSet` and `pgmigrate.Reconcile`).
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

- An index the release before reads is dropped no earlier than the release after the one that stops reading it, and by the store once the process serves rather than by a migration ([Retired indexes](#retired-indexes)).

Split a change that cannot be made this way across releases that can; do not add stop-the-world exceptions.
See the headers of migrations [`0113`](migrations/0113_repo_projects_default_and_issue_repo.up.sql), [`0117`](migrations/0117_architecture_sources_per_repo.up.sql) and [`20261111210103`](migrations/20261111210103_projects_default_assignee_not_null.up.sql) for the stop-the-world upgrade requirements when crossing them.

The author must check compatibility; the `twobuild` tests in `cmd/dispatch` boot and exercise the previous release on the migrated schema.
During a roll the old build's connections may still hold locks that the new build needs, so `pgmigrate.LockTimeout` can fail a boot that would succeed against an idle database after `Recreate` stopped the old pods.
The wait for a concurrent build or its leftover drop instead uses `pgmigrate.IndexBuildLockTimeout`, which allows for long-running serving queries such as those bounded by `api.SearchStatementBound`.
A series of waits and retries can still outlast the app's startup probe in [`infra/gcp/dispatch_kube.go`](../../../infra/gcp/dispatch_kube.go), so the kubelet can restart the pod before migration finishes.
The Deployment's progress deadline reports a failed rollout but does not itself cancel a build or drop.

Runs of the command bar are [interaction nodes](../../../../../docs/site/src/content/docs/dispatch/server/answering-a-question.md) with `going_requests` and `going_events` projections.
The [backfill guide](../../../../../docs/site/src/content/docs/dispatch/server/backfills.md) describes their recovery across releases; each expanding migration describes its own schema and rollback in its header.

The same two-build rule applies to request bodies and routes, query values, socket frames, response members, stored documents, NATS stream and consumer settings and subjects, messages, and settings.
**Messages:** envelope and payload members are additive, and every consumer ignores a member it does not know;
a consumer ignores an event type or `kind` it does not know, and acks it;
a member or a kind is removed only after no running build reads it.
The decoders that make this true are the listener's (`cmd/listener/delivery.go`), the session plugins' (`packages/envoy-client/src/delivery.ts`, `renderInbound`), the Legion daemon's (`packages/daemon/internal/intake/decode.go`) and the delivery intakes' (`internal/dispatch/delivery/intake.go` and `jobs.go`).

[Two builds at once](../../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once) has the rule for each surface.

**Exclude credential columns from the read-only database login before deployment.**
When a migration adds a column holding a credential or its hash, name it in the pull request to whoever maintains the deployment's exclusion list.
Get the column on that list before the release reaches production, since a deployment's read-only login may otherwise read it as soon as the table or column exists.

See [migration `20261130131125`](migrations/20261130131125_pull_request_texts.up.sql) for the database encoding and collation requirements.

**Graph-writing migrations use the transaction protocol.**
Migration `20261221013128_graph_transaction_protocol` creates graph identity, gate, head, horizon and epoch side tables and the final-signature open, lock, append and seal functions.
No column, index, constraint, trigger or foreign key is added to `graph_nodes` or `graph_tuples`.
The close is deliberately inert: it checks the commit seal, top-level identity and migration effect record, takes the required publication-table locks, and publishes nothing.
A transaction opens a graph identity once its writer enables it (`EnableGraphTransaction`) and one of its batches registers graph work; a transaction no writer enables keeps its existing writes.
No build of this tree writes either protocol column below, so every process and dashboard build advertises graph protocol 0.
Migration `20261221013129_graph_transaction_arrivals` adds the two constant-default protocol columns and BEFORE INSERT arrival triggers.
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
Postgres fires them in name order after the corresponding owner-lock arrival triggers, so an arrival waiting for the owner-lock gate holds no graph arrival gate.
`TestGraphArrivalTriggersFireAfterTheOwnerArrival` reads that order from `pg_trigger` on both tables; its negative control renames both triggers so each sorts before its owner-lock trigger.
`TestBothArrivalTriggersTakeTheGraphArrivalGate` observes the publish waiting on the exact two-key advisory lock named by `GraphArrivalGateNamespace` and `GraphArrivalGateKey`, and the registration refused at once with GX012, never seen waiting, while the publish still waits; `TestGraphArrivalFunctionBoundsMatchBoot` checks that neither function sets a bound of its own.

The twenty historical graph-writing files stay unlinked: the sixteen at main `db3dc1a40c24cf7cae401d611683e515de2ca8ad`, and the four main added below the foundation since, `20261210181500_graph_supertags_plan_task_size_skills_docs`, `20261211210457_graph_supertags_plan_task_issue`, `20261211221433_graph_supertags_check_branches` and `20261212000635_graph_supertags_plan_task_size_creatable_19`.
`TestEveryGraphWritingMigrationOpensAndSealsItsTransaction` pins those names and checksums, including `20261203111020_graph_supertags_ask_waits_on_person`, each admitting its file as a receipt does (below); no timestamp range admits another legacy writer.
[`20261220103500_graph_supertags_version_19`](https://github.com/cybermonklabs/legion/pull/9919) merged before the protocol and sorts below the foundation. It keeps its independent matrix row and its own immutable receipt in `landedBeforeProtocolGraphMigrations`, separate from the 637 historical receipts.
The exemption applies only to the pinned filename and bytes its receipt admits. A comment-only edit under a `-- replaces:` line naming the merged text is admitted as for the historical receipts below. `//packages/envoy:edited_migrations` refuses a statement change.
A later graph-writing migration starts with `select set_config('dispatch.migration_file', '<its own full .up.sql filename>', true);`, then directly calls `graph_tx_open` with writer kind `migration`, service `migration:<filename>` and literal paired arrays.
It writes only declared or exclusively locked nodes, appends through `graph_tx_append_tuples` with at most 1,000 tuples in total, and ends with `graph_tx_seal()` followed by `set constraints graph_transactions_close immediate`.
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
A PL/pgSQL `EXECUTE` must run one literal string, or `format()` of a literal template whose specifiers are only `%I`, `%L` and `%%`: the reader puts a placeholder word in each argument's place and reads the result, refusing it where an argument stands where SQL names a relation, sequence or function, and it reads each argument expression as ordinary SQL too, so a protocol call, a sequence, a setting or a statistics reset among them is refused as a static one is.
A `%s` is refused, since it puts its argument in as raw SQL that can hold whole statements; so is any other computed `EXECUTE`, and a computed setting name in `current_setting` or `set_config`, each with the form to use.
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
Only the twenty pinned historical graph writers, after their receipt matches, and `20261220103500_graph_supertags_version_19`, after its receipt in `landedBeforeProtocolGraphMigrations` matches, are exempt from those writer checks.
`TestEveryGraphWritingMigrationOpensAndSealsItsTransaction` skips the protocol and arrivals migrations.
`TestEveryGraphMigrationReceiptMatchesItsEmbeddedFile` checks that each of the 637 committed receipts names an embedded file below the foundation and admits its contents.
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
`TestTouchedTablesOfAGraphWritingMigrationAreTheTablesItLocks` observes every embedded migration and the three `testdata/graph_migration/` fixtures through `Store.MigrateSet`.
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
`TestEveryEmbeddedGraphMigrationIsObserved` independently compares directory names with visits, each once, and has skipped-visit controls.
`TestGraphMigrationExpectationInventory` refuses a file that needs a row and has none, or an operation with no row, before execution; the refusal of a missing file names it, the file to add, a row's form and the section below.
`TestGraphMigrationIdentityMatchesTheRunnersFilename` covers a joint marker/service spoof, a renamed fixture, missing or mismatched markers, and each corrupted version checksum.
These observations prove the paths that ran, not every branch; the static reader holds the categorical claims.
`TestDocumentFreeGraphMigrationHasNoGateAndExactEffects` checks the empty-document fixture's nodes, tuples, heads, identity, absence of publication and absence of a document-gate lock in every mode.
`TestTheReviewedCloseIsTheInstalledInertBody` reads the installed trigger, function body and settings, with a removed-seal-check control.
`cmd/dispatch/graph_migration_lock_test.go` is the shared multiprocess harness for later migrations; add their arms there rather than copying the harness.

**Graph writers register one graph plan per transaction.**
`Pool.Begin` and `Pool.BeginTx` wrap every transaction, including transactions `pgx.BeginFunc` and `pgx.BeginTxFunc` begin over the pool.
`BeginOn(ctx, conn, options)` wraps a transaction it begins on a connection the caller holds pinned, such as one `Connect` opened, the same way: it takes the `BeforeCommit` step and the `as_of` cut its context carries, and its commit path flushes and seals as a pool transaction's does.
`BeginOn` requires an idle connection and refuses an active or aborted transaction with an error wrapping `ErrGraphForeignTransaction`.
The refusal sends no statement and leaves the existing transaction for its owner to commit or roll back, including under an `as_of` cut.
It marks no pool hold on the context, since the caller already holds the connection.
A transaction a raw `conn.Begin` begins on that connection stays foreign to the protocol (`ErrGraphForeignTransaction`).
`EnableGraphTransaction(tx, writer)` opts that transaction into the protocol without sending SQL.
Only the first batch that registers graph work opens it.
A transaction that is never enabled, or whose batches register no graph work, opens no identity and sends no seal.
Transactions begun under an `as_of` cut remain read-only.
A savepoint such a transaction opens (`tx.Begin`, or `pgx.BeginFunc` over the transaction) is the store's own.
`Commit` releases it, and `Rollback` rolls back to it and then releases it in one round trip, so the transaction continues at its own level either way.
pgx's nested transaction rolls back to its savepoint and keeps it, so every later statement of the transaction ran in a subtransaction.
A later graph open would then insert its identity under a subtransaction id, which the open's top-level check refuses (`GX004`).

`GraphWriter` has private fields and only person, session and service constructors: `PersonGraphWriter`, `SessionGraphWriter` and `ServiceGraphWriter`.
`WithGraphWriter` carries a writer on a context, and `GraphWriterFrom` reads it.
The document ledger captures that writer when it joins, or records service `docs` when none was supplied.
Foreground API joins pass `graphstore.WriterOf` the resolved write actor and carry its result through `WithGraphWriter`.
This keeps the known person or session, its proof mark and acting credential identifier without storing a credential secret.
An invalid nonzero writer is refused, not replaced with service `docs`.
No typed writer can select migration, noted discovery or a protocol above 0.

Graph writers register each node row they write and each tuple or claim from-end on the write batch through `RegisterGraphNode(kind, id)`.
A tuple's far end alone changes no node and adds no head.
`WriteArms` and `WriteArmsUncaused` take that batch as their first argument; their enclosing statement is queued on the same batch.
`RegisterGraphDocument(id, exclusive)` declares an additional gate or an exclusive mode, using the artifact's full `ref_key`.
Node registrations also declare their document shared: an artifact's id, or a block address before its first `#`, even when the block id itself contains `#`.
Before any batch statement, `Send` sends `graph_tx_open` with their union and strongest modes.
The SQL open takes each injective gate row at its place in document-id byte order, then the declared heads in `(kind,id)` byte order.

A multi-batch transaction declares its complete plan on its first graph batch.
Later batches reuse the one UUID and every held gate and head.
They may add a head only for an artifact or block inside an already-held exclusive document, through `graph_tx_lock_nodes`.
They cannot add a gate, upgrade a shared gate, or add an undeclared document-free node.
Issue creation declares its new spec exclusive before its inline node batch, so the ledger's later block batch needs no new gate.
It also calls `graphstore.RegisterWrite` with the planned block-index write before the inline batch opens the transaction.
This registers the author nodes of decisions and readings, which lie outside the spec, without writing them before the ledger's batch.
When issue creation opens a Legion outage, the same batch also declares the first comment and its author before the ledger writes that comment.
The publisher's outcome and fallback records, and the role and session backfills, each send their arms as the one batch of a pool transaction, which they enable first (the outbox as the service `outbox`, the backfills as the census's actor) and send with `SendLast`: the batch opens the graph transaction where its arms register a node and carries its commit tail.
Messages, broadcasts, session replies, ask follows and unfollows, decision Keeps and the orphan sweep enable their transactions too; a broadcast plans every copy's node at its open, a session reply plans the answered session's node with its message's, and a follow plans the ask's node beside the session's, since a later batch cannot lock a node of no document.
The census's block, block-reference, comment, ask, ask-follower, object and scope batches enable theirs as the census's actor; the object pass sends every run of its batch as one last batch, so its open plans every node of the batch.
The decisions step's catch-up declares every node its events write on a first batch before it applies them.
The lock-step drivers hold every writer they follow to this: a writer stopped at a node row or a tuple append must hold the lock its open's insert into `graph_transactions` took (`lockstep.RequireStoppedAt`, and `api`'s own step harness).

Prior-lock writers register their complete plan on the batch that takes their first row lock.
`Retarget` enables the tracked transaction, preserving an existing writer, and declares the near node and both far ends before `NodeRowLockSQL`.
For `has_kind`, the near node is also the lens row the pointer check locks; multi-lens writes retain ascending lens-id row order.
An already-open transaction refuses an undeclared end before taking that row lock.
Declaring the far ends writes no facts about them.

The answer producer starts only after `recordGoingRequest` commits the interaction node and its run row together.
Graph nodes are never deleted, so it passes `graphstore.HeldRunPlan` to the existing `appendGoingEvent` and `endGoingRun` writers without another plan read per frame.
Other callers use `graphstore.ReadRunPlan` without locking before beginning each transaction.
`RunPlan.Register` reuses the graph writer's registration of nodes and tuple from-ends, including author aliases, and queues no SQL.
`LockInteraction` registers that plan before the interaction row lock, and `WriteRun` before rereading `going_requests` under `for no key update`.
A changed author or materialization node set returns `ErrRunPlanChanged` before writing facts.
The caller rolls back the complete transaction, its identity and heads with it.
`appendGoingEvent`, which every frame and every run ending without a supplied plan goes through, then begins once more in a new transaction with a newly read plan; a second failure is its answer.
The backfill passes read a new plan on their next pass.
No changed-plan retry occurs inside the failed transaction.
The missing-node `skip locked` frame retry likewise rolls back its first open and starts a new transaction with a new open.
The order after opening remains interaction node, run row, then frame row.
`QueueFrameTuple` takes a `store.WriteBatch` and registers its interaction from-end before queueing the append.

The sweep's `goRunGone` and backfill's `writeGoneRun` also call `RunPlan.DeclaringGone` before beginning.
It uses the existing recursive subtree reader to declare every current non-gone descendant, including hidden nodes and their document gates, that `WriteState` takes gone.
`WriteState` rereads that subtree under the root lock.
A newly added descendant outside the opening plan returns its `GraphPlanError` and rolls back the entire attempt, not a subset of the state writes.
The sweep retains its existing pass failure handling and the backfill returns the failure; the next pass discovers the expanded plan.
Successful writes still retain graph nodes and frame tuples while removing only the run's projection rows.

The real eight-site opening and materialization proofs execute in the owning API test binary, `TestEveryPriorLockWriterOpensBeforeItsRowLock`.
`TestARunPlanDeclaresItsAuthorsBeforeTheRequestRow` observes author-alias from-ends there too.
The root graphstore binary intentionally loads no production author-only registry; its source/inventory rows are supplementary, and its ownerless lock-order fixture starts from an existing project-visible interaction.
`TestTheStoreRefusesAuthorOnAKindItDoesNotAdmit` remains unchanged.
`TestGoneRunPlansRefuseNewDescendantsAndReplan` exercises both real gone-run writers, and `TestAGoneRunPlanOmissionIsDetected` rejects the test-only omitted-descendant plan with the same complete-head assertion.

Only an opened identity's commit tail seals it, as the last statement before `COMMIT`: the head update, the flush of its deferred constraint groups, then the seal.
The tail goes at the end of the transaction's last write batch where its writer sends that batch with `WriteBatch.SendLast` (the document ledger's write phase when no `AfterWrites` step follows it, and a settlement's), so the write phase holds its transaction id for that one batch and its `COMMIT`, as INFRA-636's xid window asks; the commit then sends `COMMIT` alone, and any later batch is refused with `ErrGraphTransactionSealed`.
A transaction that takes a `BeforeCommit` step (a keyed request's mark, `api`'s `markRequestKeyCommitted`), or whose last batch was sent with `Send`, gets its tail from the commit path instead, after every `BeforeCommit` statement, as one batch: pgx ends a batch with one Sync and PostgreSQL runs no statement after a failed one until it, so a refused head update or flush ends the path before the seal runs, at one round trip more than the transaction had before it opened.
The flush fires the deferred work the transaction holds pending, so none of it runs after the seal.
It is one `DO` statement that reads the groups from the current catalog: each distinct schema-qualified group of deferrable constraints with a trigger, except the graph close, `public.graph_transactions_close`, and the groups of another session's temporary schema, whose `SET CONSTRAINTS` a role that is not a superuser may not name.
A constraint of that name in another schema is another group, and the flush sets it.
It sets every group `IMMEDIATE` in one `set constraints <schema>.<name>, … immediate`, each name quoted as an identifier, so no `search_path` decides what a name means, and never sets `ALL`, which would fire the close before the seal.
A group with no event pending fires nothing, so the flush reads neither `pg_locks` nor the relations the transaction touched, and it finds the groups from `pg_trigger`'s deferrable triggers rather than by scanning `pg_constraint`, which holds every key, check and not-null constraint; and since every group is `IMMEDIATE` from that statement on, the events a flushed trigger queues in another group fire at that trigger's statement end, still before the seal.
A head update or a flush that fails rolls the transaction back, and `Commit`, `PrepareTransaction` or `SendLast` returns its error, named as the seal's errors are (`ErrGraphClosedEarly` and the other refusals below), so nothing commits.
A transaction that never opened sends no tail.
The head update sets `last_transaction_id` to the transaction's identity, read from `graph_transactions` by the transaction's own id so it can follow the open in the same batch, and `last_changed_at` to the time it runs (`clock_timestamp()`, after the open took the head, so a head's time never moves back), on the head of every node the transaction changed: a node of whose `graph_nodes` row it wrote a version, or from which it appended a tuple.
It reads what changed from the rows, as the close does: a row version or tuple the transaction wrote carries its id as `xmin`, compared in 32 bits, and a tuple it appended has a `seq` above its open's `seq_floor`, so the read is one key range of the tuples appended since the open; a graph write is refused in a savepoint, so each carries the top-level id.
A head the transaction took only to hold a node, as a retarget holds both far ends of its pointer, or whose node an arm found made already and left, keeps its revision; it comes before the flush, so the flush also fires any deferred work that update queues.
Those are heads the open or a lazy lock already took, so the update waits on no other writer, and it commits or rolls back with the transaction.
`graphstore.NodeRevision` reads that identity as the node's revision, the last transaction that changed the node; a node no graph transaction changed has none.
A migration's own seal, `graph_tx_seal()`, writes no head: the close counts a migration's head updates against the heads it holds.
`PrepareTransaction(ctx, tx, gid)` is the prepared-transaction test helper: it takes those same steps immediately before `PREPARE TRANSACTION`.
A rollback never seals.
Batches sent with `Send` never seal.
The close remains inert, so these commits allocate no commit position and link no tuple or event.

`ErrGraphForeignTransaction` refuses opening or a registered graph batch on a transaction neither the pool nor `BeginOn` began.
`ErrGraphWriteInSavepoint` refuses every open in a nested transaction, and a registered graph batch there when its top-level transaction is enabled.
A non-enabled pool transaction keeps its existing savepoint writes: it opens no graph identity and runs no close.
For registered batches the foreign-transaction refusal precedes this legacy allowance, and the enabled-savepoint refusal follows it.
`GraphPlanError`, which unwraps to `ErrGraphPlanExpanded`, refuses a later batch that expands the plan.
`ErrGraphWriterMissing` refuses an empty typed writer.
`ErrGraphTransactionSealed` refuses a later batch after the seal.
`ErrGraphClosedEarly` names the close's `P0001` refusal when `SET CONSTRAINTS ALL IMMEDIATE` or the named close constraint fires before the commit seal.
Database refusals retain their original `*pgconn.PgError`; unrelated PostgreSQL errors are unchanged.
The batch keeps its callback order, bounded pipeline parts and first-error behavior, and clears its statements and registrations after sending.

The consumer invariants are in `graphstore/transaction_plan_test.go`.
The real-ledger identity proof is `docs#TestLedgerBatchesShareIdentity`; it stays outside graphstore's test binary so that importing the document service does not change that binary's closed read-registry fixture.
`store#TestOnlyTheCommitPathsSealAGraphTransaction` inventories Go and SQL seal callers and rejects sender aliases; it walks packages/envoy and opens no database, so it runs with the module's tree among the store's module-wide source guards (`store_source_guards_test`), and refuses a tree in which it does not find the seal's one Go definition, its one Go builder (`graphState.commitTail`) and its SQL definition.
`store#TestTheCommitPathsSealLastBeforeCommitOrPrepare` traces the real driver's commit, `pgx.BeginFunc`, prepare, rollback, failed `BeforeCommit` and no-open paths against a database.
`store#TestTheLastWriteBatchCarriesTheCommitTail` traces a last write batch carrying the tail before a `COMMIT` sent alone, the tail a `BeforeCommit` step leaves to the commit, the refusal of a batch after the last, and a transaction that is not enabled.
`store#TestTheCommitFlushSelectsTheCurrentDeferrableGroups` checks which groups the flush fires before the seal, and that the transaction sends no other `SET CONSTRAINTS`, and `store#TestACommitFlushesTheDeferredTailBeforeItsSeal` holds a commit inside its flush on a row lock while a disjoint graph transaction commits.
`store#TestBeginOnOpensASealingGraphTransactionOnAPinnedConnection` opens, flushes and seals a graph transaction on a pinned connection, and refuses a raw `conn.Begin` and a begin query under a cut.
Its `active raw`, `active raw under asof cut` and `aborted raw` arms prove that `BeginOn` refuses a transaction its owner already holds on the connection, and that the owner alone continues, commits or rolls back that transaction.
`cmd/dispatch#TestAGraphTransactionTakesGatesThenNodeLocksThenItsPosition`, under the build tag `multiprocess`, runs the same two schedules against the inert close through the store's exported API alone, as its subtests `deferred-flush-actual-groups` and `deferred-tail-before-position`.

`WithTransactionInstrumentForTest(ctx, wrap)` names an instrument that every transaction the pool or `BeginOn` begins under that context takes right after its `BEGIN`, so the instrument sees each later statement, the graph protocol's and the `COMMIT` included; a test passes that context to the one `Begin` it instruments, not to the code under test.
It replaces only the private driver delegate; the caller keeps the same tracked transaction, graph state, `BeforeCommit` step, hold and commit-only seal.
A wrap that answers nil instruments nothing.
Test adapters use it for synchronous statement faults and cancellation immediately after a successful driver commit; no production caller uses it.
`WriteBatchStatementsForTest` reads queued SQL without running a transaction, for the marking-rule digest.

**Rollback-only transactions execute writes but cannot commit.**
`WithRollbackOnly(ctx)` marks transactions begun through `Pool.Begin`, `Pool.BeginTx` or `BeginOn`, including `pgx.BeginFunc` over the pool.
The mark belongs to the transaction, not the context later passed to `Commit`.
`Commit` and `PrepareTransaction` roll it back and return `ErrRollbackOnly` before `BeforeCommit`, the commit tail or a commit statement, and its last write batch carries no tail.
`RollbackOnly(tx)` identifies a top-level store transaction begun this way, not a savepoint.
The pre-mortem route and command use this contract for dry runs: they execute the real conversion at READ COMMITTED and return its report only after rolling back.
They use no read-only substitute or graph-writing savepoint.
The conversion declares its complete multi-batch union once, including the risk from-ends its document retirement retracts, and a changed retirement set abandons the transaction rather than adding a head to its open plan.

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
Give the change's migration what its kind asks, against foundation `20261221013128`. The schema forms on `graph_nodes` and `graph_tuples` above write no graph table:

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

**Reasoning, state and run-only writers declare their first graph batch.**
Reasoning routes enable the store transaction with the request's typed writer.
The catalogue keeps its per-kind advisory lock and declares its two ownerless nodes in one write.
Recording a run declares its interaction and every author node its facts write.
A run-only object restatement declares both the restated node and its run's interaction on the first node batch, after its other row and document work and before its own event.

`graphstore.StateNodes` reads roots and, for a gone state, every current non-gone `part_of` descendant, including nodes hidden from the caller.
`WriteState` registers that set through the existing `graphstore.RegisterWrite` and queues the same recursive read and decoder on that batch.
The store takes the declared heads before the queued read runs.
Both state writes and document removal compare their planned and current node-key sets through `graphstore.CheckStatePlan`.
A changed set makes `WriteState` return `ErrStatePlanChanged` before any state write; the caller rolls back the whole transaction and a fresh attempt replans it.
The state route, an untouched document's removal and the pre-mortem conversion replan on the server for up to three total attempts, each through `api`'s `replanned` (`api.statePlanAttempts`).
Only if every attempt meets a changed plan do they answer `409 STATE_CONTENDED` with `Retry-After: 1` and nothing written; read again and retry under a new Idempotency-Key, since the key keeps this 409.
Background writers keep their existing failure paths and try again on a later pass.
An already-open transaction whose first plan omitted a hidden descendant is refused by the store's own `GraphPlanError`, without writing it.
Document removal declares its complete same-transaction lens cascade before writing the document node, then compares the placement and subtree again under the held plan before deleting the row.

`graphstore/integration#TestEveryReasoningStateAndRunWriterHasATransactionPlan` executes `WriteState` and all 14 reasoning, state and run-only call-site rows against real Postgres.
Its separate binary imports the real API and document service without changing graphstore's closed read-registry and author-only refusal fixtures.
The identically named root test retains the source registry partition and omitted-key control as supplementary coverage.
The graphstore, API and census lock drivers trace their real transactions with `lockstep.PlanTrace`, compare the first opening plan with the held and written node sets, and retain their `pg_locks` ordering assertions.
The hidden-node omission, late-prevention-owner, post-event restatement and omitted-registry-key controls must each be rejected by their corresponding assertion.
The state and removal race tests require a single request to replan a changed subtree, with one committed state tuple per node, and rollback of every graph identity, state change, event and deletion when every attempt meets a change.

**A read at a past time binds each statement to the cut.**
Package `internal/dispatch/asof` reads Dispatch as it stood at a past time, the cut.
A route that answers `as_of` runs its present statements under a context that carries the cut (`asof.WithCut`).
Under such a context `Pool` binds each statement before it sends it (`asof.Bind`): a statement of `Query`, `QueryRow`, `Exec` or `SendBatch`, and each statement of a transaction that `Begin` or `BeginTx` opens and of its savepoints.
`Bind` puts the shadow of each shadowed table that the statement names in front of the statement, as a `WITH <table> AS NOT MATERIALIZED (…)` member of the same name.
PostgreSQL resolves the table's name to that member before the table, so the statement reads the table as it stood at the cut.
So a read at a cut runs the filters, the joins, the order and the pages of the read at the present.
A shadow answers the columns of its table at the cut (`asof.ShadowedTables`, `TestEveryShadowAnswersEveryColumnOfItsTable`).
It reads `events`, the append-only tables, `post_body_history`, `schema_migrations`, and the present rows of `issues`, `issue_links`, `issue_components`, `priority_tuples`, `projects`, `asks`, `comments`, `messages`, `comment_deliveries`, `message_deliveries` and `artifacts`.
It keeps a present row only where the row existed at the cut, and takes the row's values at the cut from the events where they record them.
The cut is a `timestamptz` literal in each shadow, written from the parsed time and never from the text of a request.
Each base table in a shadow is named with the schema `public`, so no shadow reads another shadow.
`Bind` refuses a statement that is not a read, and a string that holds more than one statement, so the pool sends nothing and returns the refusal (`*asof.RefusedError`).
A batch that begins its own transaction (`pgx.Batch.BeginTx`) queues a `begin`, which `Bind` refuses.
`Bind` tells a read by the first word after the statement's WITH list, so a read that calls a function that writes, such as `nextval`, passes it.
So every statement under a cut runs in a read-only transaction, and PostgreSQL refuses that write (SQLSTATE `25006`).
A transaction that `Begin` or `BeginTx` opens under a cut is read-only, whatever access mode its options name.
So is a transaction that `BeginOn` begins under a cut on a pinned connection, whose statements the cut binds as well, and `BeginOn` refuses a begin query of the caller's own as `BeginTx` does.
A statement of `Query`, `QueryRow` or `Exec`, and a batch of `SendBatch`, run in a read-only transaction of their own on one pooled connection, and the pool rolls that transaction back when the statement or the batch ends.
That costs two round trips more for each such statement: the begin and the rollback.
A statement that `Bind` changes holds the cut in its text, so the pool sends it with `pgx.QueryExecModeCacheDescribe`, and it leaves no prepared statement on its connection.
pgx sends a batch in the mode of its connection's configuration, and has no mode for one batch, so the pool sends the statements of a batch under a cut one at a time, in order: one round trip for each statement, where pgx sends a batch in one.
The first error of a statement stops the batch, and `Close` runs the callbacks of the statements not read yet, as pgx does.
Under a cut the pool refuses each connection that it hands out and each copy, because a connection sends statements that nothing binds, and a copy writes (`RefusedAtCutError`).
`Acquire`, `AcquireFunc`, `Listener`, `Dedicated`, `CopyFrom`, `BeginTx` with a begin query of the caller's own (`pgx.TxOptions.BeginQuery`, which sets its own access mode) and a transaction's `CopyFrom` and `Prepare` return that error, a transaction's `Conn` and `LargeObjects` panic with it, and `AcquireAllIdle` takes no connection.
The separate pools that `Rooms`, `RoomAppends`, `Compaction` and `Horizon` hand out check no cut: a statement sent through one of them is sent as the caller wrote it, under a cut too.
Under a context with no cut, the pool sends each statement as the caller wrote it.
A table that a read at a cut reads with no shadow is in `asof.MachineryTables`, the state of Dispatch's own machinery read as it is now, or in `asof.CutReadTables`, read under a predicate of its own that holds the read to the cut, each with its reason.

**Thirteen indexes on `events` serve the reads at a cut.**
Each index is a migration of its own, marked `-- pgmigrate:non-transactional`, holding one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`.
The build takes `SHARE UPDATE EXCLUSIVE` on `events`, which no ordinary read or write of `events` waits on.
Each header names the read that it serves and the size of the index on a copy of production's event log; the headers of `events_issue_parent` and `events_issue_blocked_by` give instead the size and the build time of the index on the database `cmd/dispatch-seed` writes at `--scale 1`, since neither was measured on production.
The predicate of each partial index that serves a shadow matches the shadow's list of types because the planner uses a partial index only when the read's condition implies its predicate.
`asof.TestEachEventIndexNamesTheTypesItsShadowReads` compares the type list of each index whose predicate is `type in (…)` or `type not in (…)` with its shadow's list.
`events_created_at` has no predicate, and the predicates of `events_artifact_renamed` and `events_repo_project` each name one type.
`asof.TestTheShadowsUseTheirIndexes` checks that each of the thirteen indexes appears in the plan of the read it serves.
A build that fails leaves an invalid index, which the planner does not use, and the next boot drops it and builds it again.
Reads at a cut stay correct until then, and slower.

- `20261120004315_events_issue_state`, `(issue_key, seq desc) include (created_at)` over `asof.IssueStateTypes`: the newest state of each issue at the cut (the `issues` shadow).

- [`20261205233000_events_issue_parent`](migrations/20261205233000_events_issue_parent.up.sql): candidates for an issue's children and children count at a cut.

- [`20261205233001_events_issue_blocked_by`](migrations/20261205233001_events_issue_blocked_by.up.sql): candidates for the issues an issue blocks at a cut.

- [`20261120004316_events_ask_state`](migrations/20261120004316_events_ask_state.up.sql): ask state and ask-event reads at a cut.

- `20261120004317_events_created_at`, `(created_at, id)`: the largest id of the events at the cut, at which a page of `GET /api/v1/events/log` at the cut ends (`asof.NewestEventIDStatement`).

- `20261120140001_events_issue_claim`, `(issue_key, seq desc) include (created_at)` over `asof.IssueClaimTypes`: the claim of an issue at the cut (the `issues` shadow).

- `20261120140002_events_issue_activity`, `(issue_key, created_at) include (seq)` over each type but `asof.IssueStateTypes`, of the events that name an issue: the `updated_at` and the `last_seq` of an issue at the cut (the `issues` shadow).
  Its predicate also holds `issue_key is not null`, which the shadow's `e.issue_key = i.key` implies and a read with no condition on an issue's key does not, so a present read that names an event type but no issue cannot read the whole index (the migration's comment says how one did).

- `20261120140003_events_comment_state`, `((payload->>'id'), id desc) include (created_at)` over `asof.CommentStateTypes`: the events of a comment at or before the cut and its first edit or delete after it (the `comments` shadow), and the creating event of an ask's reply (the `asks` and `ask_followers` shadows).

- `20261120140004_events_message_state`, the same key over the message types: the `edited_at` and the body of a message at the cut (the `messages` shadow).

- `20261120140005_events_repo_project`, `(created_at)` over `settings.repo_project.updated`, serves no read in this release.
  The index stays with the table `repo_projects`, which this release still holds.
  The release that drops `repo_projects` can also drop the index.

- `20261120140006_events_ask_follower`, `((payload->>'ask_id'), id) include (created_at)` over `asof.AskFollowerTypes`: the follows and unfollows of an ask at the cut (the `ask_followers` shadow).

- `20261120140007_events_artifact_renamed`, `((payload->'artifact'->>'id'), id)` over `artifact.renamed`: the name of a document at the cut, the `previous_name` of its first rename after the cut (the `artifacts` shadow).

- `20261130142333_events_artifact_deleted`, `((payload->'artifact'->>'id'), id)` over `asof.ArtifactDeletedTypes`: the deleted mark of a document at the cut, the time and the actor of its newest `artifact.removed` at or before the cut where no `artifact.restored` follows it (the `artifact_deletions` shadow).

- `20261120140008_events_project_setting`, `(project_key, seq desc) include (created_at)` over the project setting types: the default assignee and the gated steps of a project at the cut (the `projects` shadow).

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
Only once this build's fill has finished does the same pass delete trees: those below this build's version and the most recently started other build recorded in `text_tree_builds`, so never this build's version or a newer one (`retainBoundQuery`).
Every process records its stamped build commit, display version and latest start at boot, including when its fill is off; an unstamped build records the empty commit.
While the build before this one is not known, retention keeps the two newest versions the table holds as well: when no other build is recorded, or when the most recently started other build has no recorded version.
A build that does not record itself, a release before `text_tree_builds`, gets a row with a null version when a boot or a retention pass finds it in either of two records.
One is `server_build_announcements`, where every server process of every release since the registry writes the commit the whole fleet serves once it serves it alone (internal/dispatch/startup's announcer); its rows are never deleted, and the build's `last_started` is its latest `announced_at`.
The other is `server_processes`, for a build in the fleet that no announcement names yet: a row whose heartbeat is within `store.OwnerLockLegacyWindow` of the database's `now()`, the window in which the owner lock counts a process of an earlier build, and the build's `last_started` is when its newest process there started.
So after a rollback to such a release the next deploy keeps the version it reads until a later deploy follows a recorded build, whether or not a process of the rolled-back build runs beside the next one: a one-pod stack's `Recreate` roll and a deploy through the stop path at zero replicas start the next build after every process of the one before has stopped.
Retention keeps the two newest versions too while a process of a build with no recorded version is in the fleet, even one that started before the most recently started other build.
Retention also keeps the two newest versions while the newest `server_build_announcements` row of another build names a build with no recorded version.
A rollback to that build writes no new announcement if the latest already names it, even when a newer build booted but never served fleet-wide; this build's own announcement does not end the fallback, but a later build's retention can end it once this build is announced.
It deletes at most 1,000 rows a statement (`retainBatch`), lowest version first by the version index, each batch but the last followed by the same rest, and then the cursors of the versions it dropped.
It logs `dispatch: display tree retention progress` at most every 30 s, and at its end `dispatch: display tree retention dropped older versions` with the trees and cursors it deleted, its batches and its longest batch.
A pass stopped before its fill finished drops no version, so the deletes never run beside the fill's inserts; every tick after the fill finished runs the retention, which finds nothing to delete until a deploy leaves a version behind.
`DISPATCH_TEXT_TREE_FILL=off`, read once at boot, defers both: the process takes no lease of the fill's, stores no tree of the fill's, deletes none and moves no cursor, and logs `dispatch: the display tree fill is deferred; this process fills and drops no display tree` once (`setting=DISPATCH_TEXT_TREE_FILL value=off`).
A process started later with the setting `on`, or unset, takes the pass up past its last key.
A read never waits on the fill, on or off: a text with no tree at the version the reading build runs at is read from its markdown on the request, answered, and its tree stored after the answer.

**The keyword table holds each past version of the searchable text.**
Migration `20261120021308_search_text_versions` creates two tables, with no foreign key.
`search_text_versions` holds one row for each version of the text that keyword search reads of an issue, a comment, an issue message or an ask, with the vector of that text.
A new version is a new row, and a row is updated in three cases alone: the fill's re-read, after a fill of a lower rules version wrote (`textversions`' `rereadBatch`), writes again a post's row whose cut body that version read from another source than this build reads first, with its body, its `body_from` and its vector; the fill's spec vector pass narrows an issue version once a later version of the same issue has replaced it (below); and `envoy-dispatch keyword-versions-restore` writes a narrowed row whole again.
`search_text_versions_fill` holds the one cursor row of the keyword fill (`internal/dispatch/textversions`): every event at or below its `event_id` has its rows.
Its `rules` is the lowest rules version that wrote the rows up to the cursor; a batch of a higher version that finds a lower one stored reads again what that version passed over before it writes past the cursor, and only that re-read raises the column.
The fill writes both tables from the event log while Dispatch serves, under the hold `search-text-versions-fill`.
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
Two concurrent partial indexes serve those anti-joins:

- `20261124162630_comments_deleted`, `(id)` on `comments` where `deleted_at is not null`.

- `20261124162631_messages_deleted`, `(id)` on `messages` where `deleted_at is not null`.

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
A trigger on `issues`, `artifacts`, `document_search`, `comments`, `asks` and `messages` writes at most one queue row inside the person's transaction, and nothing else; a message with no issue, which no arm searches, writes none.
The worker's batch (`Store.DrainSearchItemsQueue`, which `api.RunSearchItemsWorker` runs every second) takes the oldest queue rows, reads each item's current row from the live tables, and writes the row, or deletes it where no arm searches the item any more, so an item's row follows its write within a second or two.
The fill (`Store.FillSearchItems`) writes the rows of the items stored before those triggers, once: it walks the five kinds in key order in committed batches, resumes from the cursor in `search_items_fill`, and records the fill done with `completed_at` after the message kind.
The migration records the fill done itself on a database that holds no searchable item.
Both writers take one transaction-scoped advisory lock before they read, so a row written from an older read never lands over one written from a newer read.
A fill batch reads at most `SearchItemsFillBatch` items: a pass starts at one item and each kind at one item again, and the size doubles after a batch that held that lock under half of `SearchItemsFillBatchTarget` and scales down by the target over the time held after a batch past it, since a worker batch waits behind the fill batch that holds it.
[Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md) says how a search of the present reads the table through its bm25, GIN and btree indexes (`../api/search_bm25.go`), when it refuses until the fill is recorded done, and what it answers while any of those indexes is still being built.

**The search indexes are built after the migrations, not by one.**
The eleven indexes a search of the present reads on `search_items`, the nine `bm25` indexes, the GIN index `search_items_search` and the btree index `search_items_kind_written_at`, are a list in Go (`search_indexes.go`, `searchIndexes`), each with its `create index concurrently if not exists` statement, and `store.BuildSearchIndexes` builds them.
Built by the migration runner they held the boot:
at production's volume, 3.84 GB of text in 696,000 rows, through `store.Migrate` with its 1 GB `maintenance_work_mem` and no parallel maintenance worker, the ten builds of the `bm25` and GIN indexes took 18 min 22 s on a fast host (the `bm25` index over every kind 498.6 s, the documents' 350.0 s, the comments' 105.6 s, the GIN index 98.6 s, the issues' 36.5 s, the rest seconds), past the 10 minutes pulumi-kubernetes waits for the app Deployment's rollout.
And pg_textsearch 1.5.1 builds a `bm25` index serially under one LWLock it holds for the whole scan of the table (`src/access/build.c`), so Postgres holds every interrupt until the scan ends:
`pg_cancel_backend` and `pg_terminate_backend` stop it only once the scan is over, when the backend aborts and leaves the index `INVALID`.
A pod that stops or is killed in mid-build sends neither, and its backend finishes the build (below).

After the migrations, a boot that finds every index valid builds nothing.
Otherwise it reads `pg_total_relation_size('search_items')`.
At most 64 MiB (`searchIndexSyncLimit`, `cmd/dispatch/startup_search_indexes.go`), it builds them before it serves, logging `dispatch: built the search indexes before serving`:
the ten builds of the `bm25` and GIN indexes took 1.0 s on a test's table of 16 kB, and 6.3 s on a synthetic table of 63 MB at the limit.
Past it, it logs `dispatch: search_items is too large to build the search indexes before serving; building them in the background while this process serves`, serves at once, and builds them in a background task (`api.RunSearchIndexBuild`).
A read or a build that fails before serving leaves them to that task too, logged at ERROR, rather than stop the boot.

`store.BuildSearchIndexes` runs on one connection of the shared pool, which it closes rather than give back.
There it first tries a session-level advisory lock of its own, `store.SearchIndexLockKey` (`SRCHIDXB`), and builds nothing where another session holds it.
Then, one index at a time in the list's order, it skips an index the catalog reads valid, ready and live (`pg_index`), and builds any other through the migration runner's own concurrent build (`pgmigrate.Locking.ExecNonTransactional`).
The list's order is the order a search of the present gets the indexes back in, cheapest first: the btree index of each kind's newest items, the three name indexes, the asks', the messages', the issues', the comments' and the documents' text indexes, the GIN index, and last the `bm25` index over every kind's text.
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

The search index build's lock watch, which reads what a build waits for from 12 s into its statement, and a holder's diagnosis after a lock timeout borrow a second connection of the shared pool (`pgmigrate.Locking.WatchConn`), close it and release it, so the pool drops it and a build holds no connection outside `store.ConnectionsPerProcess` however long it waits (`TestALongSearchIndexBuildHoldsNoConnectionOutsideItsPool`).
A migration's own lock watch, given no such connection, still dials one of its own, outside every pool.
Where the shared pool gives the search index build's watch no connection within `pgmigrate.LockTimeout` ([operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)), the watch counts that reading as failed and tries again at its next, and the build goes on (`searchIndexWatchConn`).
`pgmigrate` restores the session settings of a concurrent build or drop that fails, of every search index build, and of every build or drop under a nonzero `pgmigrate.Locking.Deadline` (only a test sets one) with the caller's cancellation removed, under `diagnosisCleanupTimeout` (1 s) or that deadline, and Dispatch's `closeAndDrop` closes the connection under `pgmigrate.LockTimeout`.
Only a migration that succeeds with the zero `Deadline`, as in every deployment, restores them with no timer, on the boot's context, as the version record after it does, so a slow restore delays the start instead of failing a migration that applied.

A build holds `SHARE UPDATE EXCLUSIVE` on `search_items`, which no read or write waits on and which holds up an autovacuum, an `ANALYZE` and DDL of the table.

For a test, `DISPATCH_TEST_SEARCH_INDEX_BACKGROUND=1` has the boot read the table as past the limit and `DISPATCH_TEST_SEARCH_INDEX_RETRY` shortens the task's minute, both taken only by a test process and never by a real deployment; the configuration reference describes both settings.
Open's template of `storetest` and the store package's own head template are built with the indexes, so every database a Go test clones from them holds them, and `dispatch-seed` builds them on its empty database before it seeds, unless `--no-migrate` leaves the schema and its indexes to its caller.
The local database script refuses a server with `pg_textsearch.compress_segments` on.

**The bm25 indexes' configuration.**
The index builder resolves `search_items_bm25_config()` into a schema-qualified literal for each build of a bm25 index, and only the builder does; the reloption must continue to name the index's metapage configuration.
After changing the parser, configuration or dictionaries, rebuild the BM25 indexes.
Migration 20261217064910 dropped `search_items_bm25_counts`, the word counts of each long text, and the fill that wrote them: the read that was to score from them never shipped, so every write of a long item paid to tokenize its text for a table nobody read.

## Retired indexes

An index that no statement of a release reads any longer is dropped by a later release, never by a migration.
The release that stops reading it ships first and keeps the index valid and maintained, since a process of the build before it may still serve beside it and read it.
The retiring release lists the index in the store's retired-index list (`store.RetiredIndexes`, [`retired_indexes.go`](retired_indexes.go)), and each of its processes drops the index once it serves (`api.RunIndexRetirement`, `store.RetireIndexes`).
A recurring rebuild of the database's indexes rebuilds no listed index (`store.IndexRetired`, which takes the index's schema and name as the catalog spells them, unquoted, joined by a dot).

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

Migration `0072` still builds `embeddings_cosine` on a new database, and is not edited: `storetest`'s template, `processestest`'s databases and `dispatch-seed` (unless `--no-migrate`) drop the retired indexes after their migrations, as a server does once it serves.

**`embeddings_cosine` is retired.**
It is the HNSW graph of the vectors of every kind in `embeddings`, which migration `0072` builds.
No statement of this release reads it: the issue, ask and message meaning arms walk their kind's own graph (`embeddings_cosine_issue`, `embeddings_cosine_ask_part`, `embeddings_cosine_message_block`), and no meaning statement holds a comment or document arm, since a search at a past time finds those kinds by their words alone ([Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md)).
Once it is dropped, those three per-kind graphs are the only HNSW indexes of `embeddings`.

The release that drops it deploys in this order:

1. The release before it, in which a search at a past time stops reading the graph and which keeps the graph, is the build of every serving process.

2. The deployment proves that every process of a build before that release has ended: for each such container, the runtime's exit record and the kubelet's record of the container's death, bound to the container's identity and its pod's build, read from the cluster's node logs.
   A pod that turned not ready, an endpoint removed, a deletion requested, a registry row expired or pruned, zero scans of the index and time elapsed are none of them that proof: a process whose registry heartbeat fails goes on serving (`processes.Registration`), and an idle one scans nothing.
   Unknown or contradictory state stops the release.

3. While the release rolls out, no controller template or rollback target names a build before the reader release.

A rollback onto the release before this one needs nothing: that release neither reads nor builds the graph.
A rollback onto a build before that release needs the graph back first, since that build's search at a past time walks it and, without it, reads and sorts every comment and document vector:
first replace every process of this release with the release before it, since a process of this release drops the graph again;
then drop whatever graph of that name stands and build it again concurrently, neither of which holds off a read or a write;
then start the earlier build only once the catalog reads the graph valid, ready and live (`pg_index`).
The drop comes first whatever stands: a graph this release has not dropped yet has had no index cleanup since 2026-12-13, so an HNSW walk over it fails, and a drop or build cut short leaves it not valid, which `create index … if not exists` would leave as it is.

```sql
drop index concurrently if exists public.embeddings_cosine;
create index concurrently embeddings_cosine on public.embeddings
  using hnsw (embedding vector_cosine_ops) where embedding is not null;
```

Run each statement on its own, such as one `psql -c` each: psql runs a `-c` string of several statements in one transaction, which a concurrent drop or build refuses.

## Repacking search_items after a bm25 index build

pg_textsearch 1.5.1, the version Cloud SQL offers, has a defect, written up for the pg_textsearch project as "Multi-term scores leave out a term after a merge when the index was built over HOT-updated rows".
A build of a bm25 index reads the heap and records each HOT-updated row under its chain's root.
Where a root's line pointer comes after the row's live version on its page, the index's documents are out of CTID order.
A later segment merge assumes that order and writes some posting lists out of document order, and the multi-word scorer then leaves a query word out of those rows' scores.
Single-word scores stay right, and so do the scores a search computes from text.
An update that changes only columns no index holds (`project_key`, `issue_key`, `author`, `node_kind`, `node_id`) makes such a chain: harmless to an index that exists, it harms only the next build.
A spill or a merge on its own never brings the defect back, and a `REINDEX` reads the same heap and does.

So after `store.BuildSearchIndexes` builds a bm25 index over a `search_items` that held a row when its first bm25 build of the call began, it logs `dispatch: built a bm25 index over rows of search_items; until search_items is repacked, a segment merge can leave a query word out of some rows' multi-word scores` at ERROR, with the index, the defect's title and this section; a build that runs on past the process's stop logs it as the process leaves the build to its backend.
The repair is a repack: `pg_repack` (version 1.5.2 on Cloud SQL) copies the rows to a new heap, which has no HOT chains, builds every index there, and swaps the tables.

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

## Meaning vectors

`meaning_vectors` holds current vectors for issues, ask parts, message blocks, comment blocks and document blocks.
Each row carries its project, owner, author kind, model, a `halfvec(1536)` vector, and `embedding_prefix`, a stored generated column with the vector's first 1,024 dimensions, which the graph indexes.
The table is list-partitioned by project.
A background pass creates missing project partitions and moves their rows from the default partition before attaching them; project creation does not run partition DDL.
`dispatch-seed` runs this pass after creating its projects and before writing vectors, so the seeded rows need no attach-time repairs.
On an older schema without `meaning_vectors`, it skips the pass.
A project move leaves its vectors in the previous partition until repair, so the new project misses them in the meantime.
Moves are rare; repair normally runs on the next minute's maintenance pass after older transactions end, but a backlog or busy source can delay it.
No search reads this table yet.

A partition's HNSW graph keeps the entry of every row version it was given until a VACUUM index pass removes it; deleting or replacing the table row does not.
The delete trigger's removal of a deleted source's copy (a soft-deleted comment or message removes its windows' source rows, and the trigger takes their copies from the partition the rows' `project_key` names), an owner repair's move, and a re-embed's replacement of an older vector each leave the old entry in the graph.
INFRA-8789's planned maintenance sets `vacuum_index_cleanup = off` on these partitions, so an entry then stays until the next rebuild of its graph.
PostgreSQL returns no dead row from the index scan, but the walk still visits each stale entry, and each takes one of the walk's candidate places.
A moved row also stays live in its old partition until repair.
The final review's probe showed the effect: with `hnsw.ef_search = 10` and the iterative scan off, a walk returned 10 rows, then 0 once the 10 nearest rows were deleted, and 10 again after VACUUM.

Before the search arm (#9339) counts, ranks or re-ranks a graph hit, it must check the hit against its live table row: the row's owner's current `project_key` (`meaning_vectors_owner`) must be the walked partition's key, its source `embeddings` row must have `embedded_hash = content_hash`, and the arm's existing access and delete rules must admit it.
These checks bound only what the arm returns: no row the reader may not read comes back.
They do not stop a stale entry, such as a soft-deleted row's, a row moved to a project the reader cannot read, or a re-embedded row's older vector, from taking a candidate place in the walk and so changing which rows a reader sees and in what order.
INFRA-6722's spec (v4, R5) requires that a hidden row change no count and no rank a reader sees.
So #9339 must also keep walking past the entries its checks drop, so that a dropped entry takes no candidate place (pgvector's iterative index scan, `hnsw.iterative_scan`, with the checks inside the scan, is one way), and prove it with a test in which stale or hidden entries are nearest the query and the reader's results equal those without them; or bring the case to Sami for a ruling.
Whether the walk's path through those entries alone changes which readable rows it finds is for that test to show; this pull request does not.

The default partition can hold multiple projects and has no HNSW index; a search routed there must use an exact project-filtered scan.
The searchable document, comment, message and ask block kinds are registered as resolved kinds in `refs/visibility.go`; `graphstore/author.go`'s `CheckVisibilityAdmitted` does not admit author-only visibility for them.

The background fill walks existing embeddings in key order and records its cursor in `meaning_vectors_fill`.
It locks no source row: a row lock marks the tuple and clears its page's all-frozen bit, which the next vacuum of `embeddings` would then read again.
Each batch instead tries an exclusive transaction-level advisory lock on each source owner's key (the issue, or the document, comment, message or ask whose window it is; `hashtextextended('meaning_vectors:' || kind || '/' || split_part(id, '#', 1), 0)`).
The source triggers' sync, and the statement-level delete and clear triggers, take the same key in shared mode before they read.
A writer that deletes, clears or re-embeds a source while the fill's copy is uncommitted waits for the fill, then removes or replaces the copy.
A batch that meets a key a writer holds yields without waiting and leaves its cursor unchanged; the leased fill logs `dispatch: meaning vector fill yielded to a writer; retrying` and retries after a jittered 60–66 seconds (`TestMeaningVectorFillRaceLeavesNoStaleCopy`, `TestMeaningVectorFillLeavesEmbeddingsFrozen`).
Writers do not wait on one another through this key: shared locks avoid a deadlock between a document rewrite and an embedding commit that already holds a window's row lock (`TestMeaningVectorWindowRewriteAndEmbedDoNotDeadlock`).
One key per owner keeps the server's shared lock table small: a transaction that rewrites a document of 200 windows holds one advisory lock, where a key per window would hold 400 (`TestMeaningVectorDocumentRewriteHoldsOneKey`).
The fill sleeps between batches under `DISPATCH_MEANING_FILL_DUTY` (default `0.25`) and `DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND` (default `2097152` bytes).
WAL is measured for the whole cluster, including other writers.
A fresh database without existing vectors starts done.
A database with existing vectors starts paused.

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

To run the first fill:

1. Read `select done, paused, requires_backup, backup_ref, kind, id from meaning_vectors_fill;`.

2. Take a backup after the deployment, and note its identifier and time.
   Before resuming the production fill, confirm the server log shows the shared index-maintenance pass line with a gauge reading.

3. Record the backup and start the fill in one statement: `update meaning_vectors_fill set backup_ref = '<backup identifier and time>', paused = false;`.
   The table refuses an unpause when it requires a backup and no backup is recorded.

4. Watch the `dispatch: meaning vector fill is running` log, replication lag and free storage.
   To pause the paced fill and each partition's first index build, run `update meaning_vectors_fill set paused = true;`.
   A batch stops at its next boundary; a sent concurrent index build runs to completion.
   Set `paused = false` to resume.
   The partition and owner-repair passes still run while paused.

Once the fill is done, a background task builds one unqualified HNSW index per named partition, smallest partition first.
It indexes `embedding_prefix` with cosine distance, `m = 48` and `ef_construction = 400`; a reader orders by `embedding_prefix <=> <the query's first 1,024 dimensions>::halfvec(1024)` to use it.
The index is on a plain column with no predicate, so PostgreSQL marks its concurrent build safe, and no other concurrent index build in the database waits for it; an index on an expression would make every other one, such as a release's index migration or the search index build, wait for the whole graph build (`TestMeaningVectorIndexBuildLetsOtherConcurrentBuildsFinish`).
The stored prefix takes 2,052 bytes a row beside the full vector's 3,076.
A hash-only source update leaves the vector row and its graph entry untouched.
A re-embed replaces the stored vector.
Builds run concurrently, retry failed or invalid indexes, and keep checking for new project partitions.
Each minute's pass first reads, on a pooled connection, whether the fill is done and unpaused and whether a partition awaits its graph, and takes its build session only then.
The log `dispatch: meaning vector partitions awaiting indexes` names unready partitions before a build.
Each build goes through the migration runner's concurrent build with the statement written from its parts (`pgmigrate.IndexBuild`), not read with libpg_query: the parser's first call compiles its WebAssembly module, about 60 MiB of heap the serving process would then hold for good.

Once a partition's graph exists, every vector copied into it is also a graph insert inside the statement that writes its source, which holds the source rows' locks until it commits.
The embedding queue therefore commits at most three rows per statement (`embedqueue.commitChunkRows`).
On the CI Postgres image, with a partition of 149,057 random vectors and its graph (400 MB) built as above, on a loaded host, a statement of 96 rows took 26.5 s (median, 276 ms a vector) and one of three rows took 0.85 s (median; p90 0.91 s; one of 160 took 2.02 s).
Nothing in the code bounds a statement's time.
The production-count prototype measured 59 ms a vector on the INFRA graph, about 0.18 s for three.
Before any graph exists, the 32 statements of a batch of 96 took 1.02 s in all against 0.84 s for one statement.

This release builds first indexes only; it runs no graph rebuild or index-cleanup tuning.
The meaning arm must not read the graphs before a rebuilder exists.
The builder logs partitions awaiting their first indexes and warns when the default partition contains rows.
Neither the fill nor initial index builds block server startup.

Do not ship the meaning arm until the embeddings cleanup, 104 GiB database tier and startup prewarming are in place.
Its pull request must demonstrate that the cold path meets the search bound, or keep the meaning half answering by keyword when that path would exceed it.
In the one-graph measurement, two fully cold meaning-arm queries took 59.2 and 21.8 seconds after a preceding query hit its 60-second statement timeout; warm runs alone do not establish the bound.

