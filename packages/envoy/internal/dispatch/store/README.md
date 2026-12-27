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
`schema_migrations` is compared on each version, name and checksum; in each clone, each `applied_checksum` must be the checksum of the file that clone applied, or, for a file that a baseline among the migrations both orders share covers, the applied text that baseline pins, since the seeded database started from that baseline.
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
After resetting `session_authorization`, `role` and `search_path` to their connection defaults, the runner requires `current_schema()` to be `public`, and `search_path` to resolve to `pg_catalog` and then `public` alone, the session's temporary schema aside (`refuseAnotherSchema` in `store.go`).
It refuses another schema, SQL null or another resolved path before creating or changing `schema_migrations`, again right after pinning each migration, and once more after a migration's statements and before the runner records its version, so a migration that makes another schema usable is refused and, where it is transactional, rolled back with no version recorded.
The large-table guard judges each unqualified name of a migration as PostgreSQL resolves it in `pg_catalog` and `public`, so another schema on the path could hold the relation or the type a name resolves to, which the guard does not read.
Server startup, operator commands that migrate, and `dispatch-seed` without `--no-migrate` use this guard.
Deferred index-build sessions, the owed job's and the search index build's, pin their settings and check the same resolved schemas before each replay of a marked statement, not only when they acquire their session, and the owed/declaration reads bind their metadata to `public`.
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
select current_user as effective_user, current_setting('search_path') as search_path, current_schema() as migration_schema,
  current_schemas(true) as resolved_schemas;
rollback;
```

`migration_schema` must be `public`, and `resolved_schemas` must be `{pg_catalog,public}`.
Correcting the connection does not move or remove objects left by an earlier partial migration.
`envoy-dispatch versions` (`store.CheckVersions`) judges recorded identities, not this public-schema requirement.
It refuses a null `current_schema()` but can pass on an existing non-public schema, so check the effective schema separately.

After migrations succeed, `cmd/dispatch/extension_log.go`'s `logExtensionVersions` logs `dispatch: pg_textsearch` with the default version (`offered`) and the installed version (`installed`), or `none` for an absent version.
The store creates the extension `pg_textsearch`, not a migration: each boot creates it where the server loads the library, and leaves an existing installation at its current version (`decideSearchRanking` in `search_ranking.go`).
The runner leaves the statement `create extension if not exists pg_textsearch` out of the files that hold it (`20261208053027_pg_textsearch` and the baseline) and records each file at its own checksum, so a run succeeds on a server that does not offer the extension.
It also runs `20261220063613_vector_0_8_7` so that a login that may not update the extension `vector` leaves it at the version the database holds (`withVectorUpdateWhereAllowed`); the guard reads the file's text, which the list of admitted texts names, and the runner adds the exception handler only after the guard has read it.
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
Each Dispatch migration a change adds is held to the rule of the store's `TestAddedMigrations` tests, which `store_test` skips: the added-migrations parts (`added_migrations*_test`), small Postgres-backed targets of `//packages/envoy/internal/dispatch/store` with a short timeout, run them, and each pull request's own CI run reaches those targets, not only the merge group.
`//packages/envoy/internal/dispatch/store:added_migrations_test` is a test suite of every part, so `bazel test` on it runs every row of the rule, while CI selects each part by itself.
`added_migrations_change_base_test` copies the change base's seeded template, and `added_migrations_embedded_test` checks the embedded set's owed builds.
`added_migrations_restore_test` compares the selected embedded template with an independently migrated and seeded reference at the same transfer stage; `added_migrations_template_reuse_test` measures its first construction and later reuse in a process of its own.
`added_migrations_later_test` runs the later-migrations rule's rows on fresh databases.
The other parts that `ADDED_MIGRATIONS_PARTS` in `BUILD.bazel` names split crafted-base checks by runtime; `added_migrations_other_test` runs every remaining test of the prefix.
Each seeded template is built once for each set of its inputs, the store's test binary and, for the change base's, the base's state and set, by a Bazel action (`dispatch_seeded_template` in `bazel/dispatch_seeded_template.bzl`) that migrates and seeds it on a PostgreSQL server of its own (`bazel/postgres/pg_start.sh`), then dumps it with the made keys by name, database/login defaults and original index attributes.
A set restores that dump only when its statements' structured kinds and options are supported by the dump and restore's transfer contract.
The sidecar records each index's schema, name, relation kind, indexed table, partition-parent topology and ordered attributes, including each original attribute name and type.
After restoring the dump, the consumer checks that the complete index inventory and structure match before renaming any index attribute with PostgreSQL-supported `ALTER TABLE <schema>.<index> RENAME COLUMN`.
Temporary names avoid swaps and collisions; descendants first match their parent's current names so a recursive partitioned-index rename is valid, then each child's own names are restored.
Missing or mismatched metadata fails the consumer; only a validated topology that cannot support faithful renames uses the ordinary database-local migrated-and-seeded template cache.
Column renames alone remain dump-eligible, and restored made keys come from the original writer's sidecar, not a replay.
The fixture assertions derive restore versus private replay from the base and executable migration text and the supplied sidecar, independently of the consumer's reported route.
Only a selected restore consumes the writer's made keys; either route must reproduce the independently migrated schema, catalog, rows and keys at the same transfer stage.
Role selection, base ownership changes, shared-state work, an unsupported kind or option, or a dump sidecar's isolation flag require a private PostgreSQL cluster owned by the consumer.
Unknown callable placeholders and calls in `pgmigrate.QueryFunctions()`, including calls in dormant bodies or nested SQL, select private isolation before the base or additions run on a shared cluster.
The fixture alone admits one statement shape: a standalone top-level `SELECT` whose sole target is an unqualified or `pg_catalog`-qualified `gin_clean_pending_list` call with one nonempty string-literal index name, optionally cast to unqualified or `pg_catalog.regclass`.
It admits no named, extra or variadic argument, cast to another type, result alias, expression wrapper, function modifier or other query clause.
The discarded result counts physical pending pages, which logical dump and restore do not preserve; a count consumed by an insert, branch, expression or stored function still requires private replay.
GIN cleanup invokes operator-class comparator callbacks, so custom operator-class and operator-family definitions anywhere in the complete migration text still isolate, even when later dropped.
Extension transfer remains closed to the supported forms of `vector`, `btree_gin` and `pg_textsearch`.
Concurrent consumers keep their own roles, policies, ownership and memberships without importing credentials or changing a shared login's authority.
The routing reads the whole executable base and additions, including covered historical files and declared function and procedure bodies; it changes neither which baseline the migration runner executes nor the no-dump migrated-and-seeded cache path.
The statement reader supplies role changes, ownership changes and comment targets as structured fields.
The restore list drops only entries whose fixed TOC fields identify an extension comment, never an entry whose object name merely contains those words.
Under `go test`, which has no dump, and for a change base that `DISPATCH_MIGRATION_BASE` names, which the action did not read, the test migrates and seeds the template itself.
Every template copy reads database/login defaults from the source database's catalog and applies them before opening its sessions, including the counting copy's independently pinned scan settings.
The rule migrates a fresh database through the change base's set (`@dispatch_migrations_base`, which CI fills from `LEGION_MIGRATION_BASE_SHA`, falling back to its declared `LEGION_BASE_SHA` input), writes a row into every table, records each relation's oid, and applies the change's migrations through the runner and the guard at the store's real bound, one top-level statement at a time, reading the catalog after each, so PostgreSQL resolves each name and each fact the rule judges; cipherd's migrations are not judged.
Each statement's kind comes from the statement reader, and only its effect from the catalog.
A relation of the base is one whose oid the base's database held before the change, whatever name or schema the change gives it, and an index counts with its table.
A table the change creates counts as the base's when it is a partition or a child of a relation of the base, when the change attaches a table of the base to it or makes one its child, when it or a member of its tree holds a row at the statement, and once a statement whose written target resolves to it or its tree, at top level, in a `do` body or a called function's body, or through an updatable view, reads a relation of the base or a table that counts as the base's, as the difference of `seq_scan` and `idx_scan` in `pg_stat_xact_user_tables` across the statement shows, following each call with the definitions the catalog holds at the statement; where such a statement holds a write or a call the target cannot resolve, such as an `execute` template's `%I`, every table the change created counts as the base's; the change's statements run with partition pruning and constraint exclusion off, no parallel worker and `track_counts` on, and after each statement the target reads each of those settings on the statement's transaction and refuses a statement after which one differs from its pin.
On a relation of the base it refuses, with no waiver, a build of an index that is not unique without `concurrently`, other than `create index … on only` a partitioned table, and a `reindex` without `concurrently`, each of which has a marked build as its route, so a `-- squawk-ignore require-concurrent-index-creation` admits none.
It also refuses, with no waiver, each form the guard refuses at any size (`pgmigrate.AnySizeRefusal`, "The runner refuses a pending migration …" below), a statement of a `do` body, of a function's body or of an `execute` other than a data statement among them, except what an entry of `store.AdmittedAnySize` lifts where it names the migration's version and the checksum of its text's tokens at the head (`pgmigrate.TokenChecksum`).
A landed text's entry admits it as written; a new entry lifts only the refusal of its `do` bodies' DDL in the shape `pgmigrate.BodyDDL` reads ("The runner refuses …" below: a body in a dollar quote, outside any block with an `exception` clause, each statement written out or an `execute` with no `using` of a plain-shape template whose names are literal and whose arguments are variables or plain constants), which CI then judges as top-level statements under a waiver, the entry's reason standing as it; a function's body is never lifted.
A new entry is for DDL that depends on data or on the server, such as a bound computed from rows or an `alter extension … update` that runs only where the server has an update path, which needs a body: plain SQL has no variables, and `add constraint`, `attach partition` and `alter extension … update` have no `if` form.
The pull request that adds such a migration adds its entry beside it, with its version, the checksum of its text and a reason the review reads, as a waiver's: why the text needs a body, what each of its DDL statements changes, and that it builds no index on a table above the bound; an edit of a statement of a listed text fails until its entry moves with it, and an edit of a comment or of spacing moves no entry.
A unique index build without `concurrently`, a unique constraint and an inline `unique`, whose other route is a marked unique build, and a primary-key or exclusion constraint on a relation of the base merge only with `-- pgmigrate:large-table-reviewed <reason>` between the end of the statement before it and its first token.
So, on any table, one the change creates included, do each rewrite form the reader classifies (a column type change, an added column that is stored generated, an identity or serial, and one whose own or domain's default is volatile or whose domain carries a constraint, as the catalog reads it), each statement after which a table that held a row still holds one and has a new file (a table a `truncate` emptied excepted), `cluster`, each `attach partition`, `create table … partition of` and `reindex`, which build indexes from the definitions the catalog holds, and each statement after which the catalog holds an index's expression or predicate, an exclusion element, a constraint, a default, a generated column or a partition key that `pg_depend` ties to a function outside `pg_catalog`, through an operator, a cast, a domain or a parameter default included, or whose stored text (`pg_attrdef.adbin` for a default) calls one of `pgmigrate.QueryFunctions()`, which `pg_depend` never records for a function of `pg_catalog`, other than `nextval`, `currval` and `setval` (a policy's `using` and `with check` are not counted).
A column type change needs the waiver where the guard's own condition, read from the catalog right before the statement, counts it a rewrite form, or where the statement leaves its table with a new file.
Its reason says that the table stays below the guard's bound in production, through the statement for a rewrite, a `cluster`, a statement that names such a function or a build from stored definitions, or, for a table above the bound before the statement, that the release accepts the guard's refusal; CI does not read the reason, so it is the reviewer's to judge.
The guard judges each at the step either way, by the table's size right before the statement, while a rewrite or `cluster` can widen the rows and then rebuild every index of the table over the wider heap, so a table the change fills through a view or a function can pass the bound after the guard measured it.
Three fills and one setting stay uncaught before the merge and are left to the guard's measure at the step: a trigger's filtered write, a read whose scan PostgreSQL never starts, a read only through `tablesample` or a TID scan, and a pinned setting a statement moves and moves back within itself.
A key that a waived unique key of any form adds is one a later migration's foreign key, constraint `using index` or `on conflict` may rely on only where no marked build declares the same key: the target applies the set with every marked build owed and reads that reliance from the catalog.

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
The other exception is a file that holds its own `begin` and `commit`, as the rollback scripts of `20261222175300`, `20261222175301`, `20261222175302`, `20261222175306`, `20261222175307` and `20261222175308` do: it is one transaction already, so run it with `psql -v ON_ERROR_STOP=1 -f <file>`; psql's documentation says `--single-transaction` does not have the desired effect on a file that holds its own `BEGIN` and `COMMIT`.
With `ON_ERROR_STOP`, psql stops at the failed statement and the file's open transaction ends with the session, so nothing of it stays.
A down file that drops an index the release owes (`Store.OwableIndexes`, the index of a marked build) does not take it back: the background job builds it again, so the way back from such an index is its retirement ([Retired indexes](#retired-indexes)), after a release that lists it as no longer owed.

**A cold migration of the whole set stays under 20 s.**
`//packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test` times `Store.Migrate` of an empty database through the whole set in the race-built test binary of `cmd/coldmigration`, on a PostgreSQL 18 of its own, and fails above 20 s; the delivery target is at most 12 s.
It runs in `test-arm64` on `ubuntu-24.04-arm`, the class of the store's tests, which build their templates from such a migration, alone in its leg.
As an `external` test it runs again, never from a cached result, in every run that selects it and runs its legs; whether a pull request's run runs them is its gate's decision.
Its `test.log` prints the binary's embedded build information, the text `go version -m` reads, with `-race=true`, then the count of migrations, the time and the bound.

**An empty database starts from the baseline.**
`20261222175100_baseline.up.sql` is the set's baseline: its first line is `-- pgmigrate:baseline`, its next two name the commit of `main` whose files it was cut from and the release its proof migrates first, and each `-- pgmigrate:covers` line after them names one file of the set, 467 files through `20261202192055`, with the identity and applied text a runner records of it (`pgmigrate.Baseline`).
The release its header pins is one production runs, and the baseline covers only files that release holds: `baseline prove` refuses the newest baseline where it covers a file the pinned release's set lacks, since a later migration may rely on what a covered file made, such as a key, only where every deployed database has run that file.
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
The cut and the proofs set `index_build_declarations` aside with `schema_migrations`, as the runner's own tables: the dump leaves both out, and the proofs compare the declarations' rows apart, without `owed_since`, which each fresh database writes anew.
The cut builds each table's indexes in the order the files built them, since the planner reads them in that order and keeps the first of two plans of equal cost, and the history proof compares that order too.
The cut puts the baseline's `UPDATE` statements after the indexes and the constraints that build one, and before the triggers and foreign keys, so no trigger fires on them and no index is built over a row they updated; in this baseline they also come before the `NOT VALID` check constraints.
An index whose build meets a row a HOT update left dead, in the build's own transaction or while a running transaction may still see it, gets `indcheckxmin`, and the planner then leaves it out of a statement's plans while a transaction that holds a transaction ID older than the index's `pg_index` row runs, in any database of the server; the proof fails on an index that has `indcheckxmin` in a database a baseline built and not in one the files migrated.
The upgrade proof first migrates database C with the newest baseline's pinned pre-baseline release, then moves C forward with this build and compares it with a fresh database of this build.
It compares only which indexes each table has, since a database a release migrated builds a late lower-version file's index after the indexes of higher files.
The next cut covers every file through its own cut, the earlier baseline's among them; an empty database runs only the newest baseline at most its target and records the older ones.
The next cut is due by 2026-12-31: at `f1717f69` the cold migration took 3.21 s for the baseline and 212 files ([run 50584978437](https://github.com/cybermonklabs/legion/actions/runs/50584978437)), main adds 16.21 files a day (the migration directory's 454 up files at 2026-12-06T05:15:40Z to its 681 at 2026-12-20T05:15:40Z, counted at main's heads at those times in GitHub's activity log for refs/heads/main, 14 days before that run and at it), and each added file costs 46.3 ms (the larger of 22 ms, the spec's highest measured growth, and the slope of 8 readings of `coldmigration_test` on main from 2026-12-19 to 2026-12-20, spanning 679 to 681 files), so the time reaches the 12 s target after (12 − 3.21) × 1000 / (16.21 × 46.3) days.

See [Lock waits and retries](../../pgmigrate/doc.go) for the shared runner mechanism: transactional per-statement bounds, a migration's `SET LOCAL statement_timeout` override and its declared bound (`-- pgmigrate:statement-timeout`), and a non-transactional session's `statement_timeout`.
`PinSession` leaves that setting as it finds it; a concurrent drop sets it to its declared bound, or ten minutes (`pgmigrate.IndexBuildStatementTimeout`) where it declares none, and a concurrent build sets it to 0 with `transaction_timeout` and refuses a declared bound; both give the earlier values back on return.
That section also owns the shared retry budget and selective lock-watch semantics, including why the budget is not a whole-boot deadline.
The vacuum after a baseline sets `statement_timeout`, and `transaction_timeout` on a server that has it, to 0 on a session that the key's release resets (`vacuumRewritten` in `store.go`).
The [operating-limits reference](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) owns registered values; [`pgmigrate/lock.go`](../../pgmigrate/lock.go) owns other bounds, including `MigrationStatementTimeout`.

The runner takes the exclusive lock for `20261223223505_document_block_position` with `NOWAIT`.
If a transaction holds `document_blocks`, the attempt rolls back without queuing an exclusive lock and retries within the migration budget.
The recorded SQL and schema stay unchanged.

The Dispatch server starts serving before building the optional indexes that `deferredIndexVersion` names.
Until each is valid, the reads it serves use a narrower index or scan their table.
The background runner serializes these builds on their own advisory key, not the key other starting servers need to migrate.
It logs the session, redacted query and transaction age of a lock holder while waiting.
It keeps one `CREATE INDEX CONCURRENTLY` running until PostgreSQL finishes or the process stops: restarting the statement would take a new snapshot cutoff and could wait on a newer set of transactions.
Each is a marked build, so above the store's bound its version is recorded as owed and the background job builds it ([Background index builds](#background-index-builds)); at or below it, the migration version is recorded only after the index build succeeds.
A failed build is reported, but the runner still tries the other deferred indexes.

`Store.applyMigrationOnce` assigns the migration transaction's xid by a read of `pg_current_xact_id()` after the applied recheck and its early return, and before `Locking.ExecEach` takes any first-table lock or runs a migration statement; the same read takes `search_path` as `Locking.Pin` gave it and the schemas it resolves to, which the large-table guard's settings checks compare with.
An already-applied migration takes no xid at that recheck.
Recording the version already needs an xid, so this assigns it earlier rather than consuming another.
The xid remains visible through the first-table locks and statements of each attempt, including lock-timeout retries, so the event horizon (`events.Horizon`) cannot use its fast path while that attempt runs.
Older observers remain correct: the migration takes its xid before an event default can draw an id.
A baseline does not run that read: recorded on a table that records versions, it returns before it and runs none of its statements, and run where the version table records nothing (`executeBaselineWith`), it inserts no event.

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
At a marked build's turn the runner reads the size of its table on the migration's own connection, `pg_total_relation_size`, summed over `pg_partition_tree` for a partitioned table.
At or below `store.LargeTableBytes`, 64 MiB, it builds the index in the step and logs `dispatch: built an index in the step`.
Above it, it records the version without building and logs `dispatch: recorded an index build on a large table as owed; the background job builds it`, with the table's size and the bound, and the background job builds the index once the process serves ([Background index builds](#background-index-builds)).
A store opened with `store.WithIndexBuildBudget(store.SmallIndexBuildBudget)`, as the server's start, `envoy-dispatch migrate` and the operator's commands open theirs, gives the small builds of one run one budget, `store.SmallIndexBuildBudget` (30 s), which each build's whole statement spends, its waits and its work alike.
Right before a small build's statement, once the runner has set the session up, the step reads what is left of the budget and sets the session's `statement_timeout` to it, so PostgreSQL ends the build at the budget's end, in a lock wait or in any phase, before the build lists itself in `pg_stat_progress_create_index` too; `pgmigrate` gives the session's earlier `statement_timeout` back on return.
Where that read finds less than 100 ms left (`indexBuildBudgetFloor`), cut to whole milliseconds, the step sends no build: the three statements that give the session's settings back run under the same `statement_timeout`, the floor keeps them far from being cancelled, and a remainder of 0 ms, which `statement_timeout` reads as no bound, is never set.
A small build that the budget ends, one that the floor refuses, and each later small build of the run are recorded as owed, each with `dispatch: the step's index build budget is spent; recorded the index build as owed`; the run does not fail, and the background job drops the INVALID index a cancelled build leaves before it builds.
Under the budget, the concurrent executor's own catalog read leaves an INVALID index of the build's own name on its target table untouched and returns `pgmigrate.ErrIndexBuildLeftover`; the step records the build as owed at once, spending nothing of the budget, with `dispatch: recorded an index build as owed: an invalid index of its name stands; the background job drops it and builds it`.
No earlier probe authorizes a cleanup drop: each of that drop's lock waits could otherwise last the whole remainder before the step sets the build's `statement_timeout`.
Every other open, and a `Store` literal, builds each small build in the step with no budget.
The marked builds of `20261118011208` and `20261118011258` are built in the step, whatever the size of `embeddings` and with no budget, while `20261124011837` or `20261124011838` is pending, since those drop the two indexes with no `if exists`.
The step writes the build's row of `index_build_declarations` (its version, schema, table and index, whether the build is unique, owed since the version's `applied_at`) in the transaction that records each marked build, built or owed, unless the set it runs retires the index, lists it as no longer owed or drops it in a later migration.
A run that has a migration pending holds `store.MigrationRunLockKey` in shared mode, on one idle connection it dials outside every pool, from before its first migration until after its last, so the background job starts no build while a run goes on; a session that holds that key exclusively, which no runner does, fails the run, naming that session.
`graph_tuples` and `graph_nodes` are unpartitioned; an index on either can use this mode without a table-size exemption.
The headers of [`20261116172615`](migrations/20261116172615_graph_nodes_proposed_index.up.sql), [`20261122230407`](migrations/20261122230407_graph_nodes_interaction_live_index.up.sql), [`20261217112820`](migrations/20261217112820_issues_rank_order.up.sql) and [`20261217112821`](migrations/20261217112821_issues_project_rank_order.up.sql) describe their targets, and each migration has a `.down.sql` beside it.
Each `.down.sql` is an operator-run rollback script, not a migration boot applies.
Nothing depends on those indexes, so rolling back past one needs only an image rollback.

[`user_threads_unread_covering`](migrations/20261221100612_user_threads_unread_covering.up.sql) and [`user_threads_dismissed_covering`](migrations/20261221120305_user_threads_dismissed_covering.up.sql) include the project, issue, and document columns so unread counts and dismissed pages can filter by access and owner without fetching table rows.
Keep `user_threads_unread` and `user_threads_dismissed` during this release's roll for the previous build.
Use [the narrow Inbox index retirement procedure](#retire-the-narrow-inbox-indexes) in a later release.

**A unique index on a large table is built concurrently too.**
`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS`, in a migration of its own with the same first line, takes `SHARE UPDATE EXCLUSIVE` on the table, which no ordinary read or write waits on, where a build inside a transaction takes `SHARE` and holds off every write for the whole build.
Beyond what any build can fail on, a unique build checks the rows against its key: where two rows share a key, Postgres fails the build with a unique violation (SQLSTATE 23505, `could not create unique index` where the rows were there before the build), and the failed build leaves an INVALID index of the migration's name, which no read uses.
At or below `store.LargeTableBytes` the step builds it: the runner's error adds the key from Postgres's detail, the migration's version is not recorded, the migrate run, or a step-off boot, fails, and the next attempt drops that index before it builds again, so each later run fails the same way until the rows no longer share the key.
Postgres can go on refusing a write that repeats a key through that INVALID index (the `CREATE INDEX` documentation, "Building Indexes Concurrently"), so such a migration ships a `.down.sql` that drops its index with `DROP INDEX CONCURRENTLY IF EXISTS`, and when a release that failed so is rolled back, an operator runs it.
Above the bound, or where the step's budget left it owed, the background job builds it ([Background index builds](#background-index-builds)): a unique violation there is a failure no retry fixes, so the job writes `dispatch: an index build failed` with `sqlstate` 23505, drops the INVALID index at once where no other build of the table runs, and builds the index no more until another process of the job starts, which builds it once the rows no longer share the key.
Whatever its table's size, a marked unique build can be recorded as owed, by its size or by the budget, so two rules hold for every one.
The release before the one that declares it writes no duplicate of its key: that release serves during the roll, and the build refuses a duplicate write from its second scan on (the same documentation).
Code that relies on the index, such as an `on conflict` whose target is its key, keeps its earlier path until the catalog reads the index valid, and ships after the release that declares it, since an INVALID unique index is neither a conflict arbiter nor a foreign key's target.
A later migration adds no foreign key whose referenced key a marked unique build's index has, adds no constraint `using index` of that index, and runs no `insert … on conflict` that the index would arbitrate, on its table or through a view of it: PostgreSQL takes no INVALID index as a foreign key's target or a conflict's arbiter (SQLSTATE 42P10), and infers an updatable view's arbiter on the view's table, so the migration would fail while the build is owed, and a store task runs such a statement once the index is valid.
The store's later-migrations rule (the `TestAddedMigrations` tests, which run in the added-migrations parts) applies each added migration to a database with every marked build owed that the change base's `no_longer_owed_indexes.txt` does not list, as a deployed database stands where the table is large, and reads that reliance from the catalog, not from the text: right before each statement it builds each marked unique build's key in a trial it rolls back, and refuses a foreign key whose referenced key is that key, a constraint that takes that index, and an `on conflict` that PostgreSQL's plan (`explain`) arbitrates by it, in the statement, a `do` body, or the body of a function the statement calls or a `create trigger` names, and of each function those call.
The named bodies come from that trial's applied catalog after the statement succeeds, or after its inner savepoint rolls back on failure; a later statement reads the catalog afresh.
A call within an uncertain executing piece can reach an entry definition before a possible replacement, so that piece also retains its reached entry definitions and its complete possible-definition set.
Entry-reachable conflict sites are judged while their entry catalog bindings still stand, and post-piece sites use the actual post-piece catalog.
A possible intermediate rebind that cannot be established is refused rather than inferred safe from equal entry and exit targets.
The target-binding proof is separate from the survival of a known independent key: a drop proved CHECK-only by the entry catalog contributes to neither proof, even when another owed build has no independent key.
A `NO INHERIT` CHECK drop cannot reach a descendant's same-named key.
Other possible changes in the piece still invalidate that entry-catalog proof.
Possible key destruction or rebinding still refuses when a rollback restores the original constraint OID, since matching endpoints alone do not prove that the key held throughout the statement.
The offline `ReleaseOrderRefusals` check remains a text-only lifecycle check, separate from this database-backed reliance rule.
Only a primary key or a unique constraint that is not deferrable and that no guard can refuse holds the key for sure, so such a statement passes where one has that key: one that the baseline made, or one that a `create table` statement made when it created its table, in a landed migration or in the change, either while the same constraint, by oid, still stands at the statement that relies on it.
A key that an `alter table` adds, in the change or in a migration after the baseline, holds it for nobody, since the guard can refuse it on a table above the bound.
A marked build's key stays that build's whatever other unique key of the set also holds it, before or after the build, a waived plain unique build, unique constraint or primary key included, since the guard can refuse that key and a superseded entry then leaves only the marked one.

**The runner refuses a pending migration that would build or rebuild an index of a large table in the release path.**
Before a run applies any migration, its guard (`guardRun`, [`index_builds_guard.go`](index_builds_guard.go)) reads every pending migration, one top-level statement at a time (`pgmigrate.ReadPieces`): each statement, with whether a `do` body, a function's or a procedure's body, or an `execute`'s `format` template holds it, and the body of each function or procedure of `public` a statement calls, read from the catalog (`pg_get_functiondef`) where the migration that defines it is recorded and from the run's text where it is pending (`pgmigrate.FollowCalls`).
A run the guard refuses before it applies any migration applies nothing, so the database stays wholly on the earlier schema; the error, a `*store.LargeTableRefusal`, names the migration, the statement, its table and index, the table's size and the bound, and the fix.
A baseline runs only on a database whose `schema_migrations` records no version, whose tables hold no row, before the guard reads, and on any other database it is a step that records it and runs no statement, so the guard judges no baseline.
At any size it refuses each statement `pgmigrate.AnySizeRefusal` names: a statement other than a data statement in a `do` body, a function's or a procedure's body, or an `execute`; an `execute` of anything but a `format` template in the plain shape below that holds a data statement; a template's placeholder for a whole constraint (`add constraint k %s`) or for an `on conflict` table; a template's unqualified dynamic write, `truncate` or `lock table` target, which takes a literal `public.` qualifier (`public.%I`); a template's unknown final `%I` in dotted field notation (`a.%I`, `(expr).%I`), which PostgreSQL can read as a call of a function the template does not name; a temporary relation, a relation, a function, a type, a domain or a schema outside `public`; a change of `search_path`, `standard_conforming_strings`, or of one of the settings CI pins to read a statement's scans (`enable_partition_pruning`, `constraint_exclusion`, `max_parallel_workers_per_gather`, `debug_parallel_query` and `track_counts`), by `set`, `set local`, `reset`, `set_config`, `alter role`, `alter user` or `alter database … set` or `reset`, and a function's or a procedure's own `set` option or `alter function`, `alter procedure` or `alter routine … set` or `reset` of any of them but `search_path`, each name matched without regard to case; a change of a setting whose name is not one plain unquoted identifier, a `set_config` whose name is not one plain single-quoted constant (no `E'…'`, `U&'…'`, dollar quote or joined constants), and a `reset all` in each form, since the guard cannot tell which setting they change; a function, a procedure, a type or a domain under a `pg_catalog` name; a rename or schema move of a function or a procedure, and a rename of a schema; a composite type's attribute change; a body of a language the reader does not read; a `create domain` or `alter domain` whose check or default applies, by a call, an operator or a cast, a function outside `pg_catalog` or one of `pgmigrate.QueryFunctions()`, which run a query or read a relation given to them as a value, other than `nextval`, `currval` and `setval`, since PostgreSQL runs a domain's check wherever it converts a value to the domain; `create operator`, `alter operator`, `create operator class`, `create operator family`, `alter operator family`, `create cast`, `create aggregate` and a `create type` that names a function (a base type, or a range type with `canonical` or `subtype_diff`), through each of which a later statement runs a function it does not name; and a statement the reader does not classify (`Unclassified`), `create materialized view` and `refresh materialized view` among them, whose query PostgreSQL runs before it builds the view's indexes.
A data statement is a row write, a read, `truncate`, `lock table` or PL/pgSQL's own control and messages, and also `create role`, an `alter role` that sets none of those settings, and `grant` or `revoke` of a role, which name no relation.
The guard refuses at any size too a call of a function whose body, or the body of a function it calls, runs a statement other than a data statement, on a small table too, since the body may have been replaced outside the runner and a branch, a loop or an exception decides what it runs; an attach or a `create table … partition of` that makes a partition tree deeper than one level, whichever order the run builds the tree in, read from the catalog where that statement runs; a judged statement whose table or index an `execute` template's placeholder stands for, or for whose written relation the reader gives no name of `public`; and a marked build on a partitioned table, which the step also refuses where it reads the table's size, before it would record the build as owed, since PostgreSQL builds no index concurrently on a partitioned table (SQLSTATE 0A000).
A text on `store.AdmittedAnySize` ([`anysize_admitted.go`](anysize_admitted.go)) meets one of those rules and has its entry: its version, the checksum of its tokens (`pgmigrate.TokenChecksum`, comments and spacing set aside, so a changed comment keeps the entry and a changed statement loses it) and its reason (why the text needs a body, what each of its DDL statements changes, and that it builds no index on a table above the bound); the forward migration of the partitioning's revert (the three `text_trees` down files in the order below, as one text) is listed by checksum alone, under any version.
A landed text (`Landed`), which predates these rules, is admitted as written: the guard does not judge it, and each name its statements write counts as named for the rest of the run, so a later statement that reads it is judged where it runs.
DDL that depends on the data or on the server, such as a bound counted from rows, a bound read from the catalog or an `alter extension … update` that runs only where the server has an update path, needs a `do` body, since plain SQL has no variables and `add constraint`, `attach partition` and `alter extension … update` have no `if` form: the pull request that adds it adds its entry, and `TestEachAdmittedTextIsTheEmbeddedSetsOrTheRevertsText` holds each entry to its file and to a reason.
A new entry lifts only the refusal of a `do` body's DDL (`pgmigrate.BodyDDL`): a statement written out, or an `execute` with no `using` of a `format` template in the plain shape whose relation and object names are literal and whose arguments are each a declared variable or a string or number constant with no type name, `::`, `cast` or `collate`, in a body written in a dollar quote, outside any block with an `exception` clause, and outside any function's or procedure's body, which a trigger or a default can run at any later time; every other rule applies to the whole text, its top-level statements and their waivers included.
A template that holds a `%I` is never lifted, wherever the `%I` stands, since the name it gives can be the relation a foreign key references or the index a constraint takes, which no rule could then read: a `%L` or a `%s` stands only for a value.
The guard judges each lifted statement as it judges a top-level statement, and for one it judges by size the runner measures each table it names inside the body, right before the PL/pgSQL statement that runs it and at its nesting, with a block of its own that runs the verdict's query through `execute` into the block's own variable and raises unless that reads exactly the pass, so a null verdict refuses and no variable of the body stands for a name of the measure, and that leaves `FOUND` and every variable of the body as they were, so a loop or a branch runs the measure each time it runs the statement, and whatever the body ran before, a write, a `truncate`, a trigger, a call in a condition, a declaration or a domain's check, the measure reads the table as the statement finds it.
No handler of the body catches the measure's refusal, so it rolls back the whole migration.
Each name a lifted statement writes counts as named for the whole body and the rest of the run, since a loop or a branch decides whether and when it ran.
The reader refuses every other schema and every temporary relation, so the guard resolves a relation's name to `public`'s relation, and a type's, a domain's or a function's name to `public`'s or `pg_catalog`'s, a function by every overload of its name.
A qualifier supplied by a template placeholder cannot prove that a relation belongs to `public`, even when one caller supplies the literal `public`.
A write, `truncate` or `lock table` target of a template takes a literal `public.` qualifier: the reader keeps whether the text wrote `public` before name equality folds `public` and absence together, and it refuses an unqualified dynamic target at any size, after a placeholder `on conflict` table's refusal where both apply.
Literal `public.%I` proves the schema, not the relation, so the guard and the later-migrations rule still count it as an unknown relation; read-only sources (`update … from`, `delete … using`, `merge … using`, `from` and `join`) and other object placeholders keep their supported forms.
A template's unknown final `%I` in dotted field notation is refused as a possible callee, whatever the caller supplies; a column-only form such as `join … using (%I)` names no function.
Foreign-key reference targets retain the same schema confinement as written mutation targets, and outer complete-query parentheses do not hide a `SELECT INTO` creation.
A deterministic top-level definition of a function's name and argument types replaces an earlier one, as `create or replace` does, except where a rename, create or drop of a type, domain, table, view or materialized view one of those argument types names, or its array type, came between the two: PostgreSQL binds an argument to the type its name denoted when the definition ran, so the guard and the later-migrations rule keep both definitions and follow a call to each (`pgmigrate.Overloads`).
Executable bodies instead keep entry definitions alongside all possible definitions they declare, while dormant declarations register nothing until called.
One moved-aware definition owner in `pgmigrate` decides both deterministic replacement and possible-definition union, so reusing an argument type's old spelling after a move does not erase a still-callable body.
An argument type whose own name starts with an underscore counts as named by a move of any type, since PostgreSQL gives an array type a free name (`_t_1` where `_t` is taken), and an `alter domain` moves the domain's name unless it changes only the domain's constraints, default, not null or owner.
Write an array argument as `t[]`: the guard reads the catalog's definition as PostgreSQL writes it, `t[]`, so a definition that spells an array type by its internal name (`_t_1`) keys apart from it and can be refused at the step.
The guard is an allow-list (`sizeCheck`): on a table above the store's bound (`store.LargeTableBytes`, 64 MiB), a statement passes only where the reader consumed it whole (`pgmigrate.ReadInPart` reads nothing left over in a column definition, a default or a constraint) and the allow-list admits its kind, and every other statement is refused, so a form that rebuilds or rewrites and that no list here names is refused by construction.
It admits there a data statement and `call`, `truncate`, a trigger, a policy, `comment`, `grant`, `revoke`, `lock`, `analyze`, `alter index … set (…)` and `reset (…)`, a rename of a column, a constraint, a type or a relation, `drop constraint`, `drop index`, an `alter table` subcommand of the reader's closed list of those that build nothing (`pgmigrate.NoBuildAlterSubcommands`), a statement that names no table's storage, `create type` of an enum, composite or range type, and the creation or change of a table, a function or a domain.
It admits a marked build (`create index concurrently`, in a migration whose first line is `-- pgmigrate:non-transactional`), which the runner owes by its table's size, and `create index … on only` a partitioned table, which builds nothing.
It admits three kinds only under conditions PostgreSQL reads from the catalog.
An added column passes where it is not unique, a primary key, stored generated, an identity or serial, where its type, read in the schema written before it, or in `public` and `pg_catalog` where none is, is one `pg_type` holds there, and no domain of that name there has a chain holding a constraint or a default that calls a volatile function, and where its default, its own or its domain's, calls no function outside `pg_catalog`, none of `pgmigrate.QueryFunctions()` and none of which `pg_catalog` holds a volatile overload, each call read by its schema and its name as written, quoted or not, whatever the catalog marks a function, since a `stable` or `immutable` mark does not stop a nested volatile call.
A type change passes where it has no `using`, its target is another type written with no modifier whose every `pg_type` row is `pg_catalog`'s, the column's type casts to it binary-coercibly, its collation is the column's, and no index of the table, of a partition or of an inheritance child names the column (`indkey` or `pg_depend`).
An `attach partition` of a partition above the bound passes where, for each index of the parent, the partition holds a valid index of the same definition (PostgreSQL's `pg_get_indexdef` with the name and the table left out) that is not attached already and backs a constraint of the kind the parent's index backs, so PostgreSQL attaches each and builds none; it is refused where two of the parent's indexes have one definition, since the guard cannot tell which one a partition's index attaches to.
PostgreSQL resolves each name and holds each fact the guard judges by size: right before each such statement, the runner reads the relation behind the name the statement writes, its size and its entry's condition from the catalog (`guardPlan`, below), so whatever an earlier statement of the run did, the measure reads it as PostgreSQL then holds it, and two pending migrations that each add a nullable column to a large table both pass.
The guard's read before the run reads the same, as the catalog stands at the step, only for a statement whose relation and facts no earlier statement of the run named, and refuses there what it refuses, so such a refusal applies nothing; a statement it admits there above the bound, or at any size, carries no measure.
The guard compares possible earlier effects with the facts each measurement reads: an ordinary table's own storage, a partitioned table's partition total, or a recursive statement's inheritance tree.
Each effect keeps its own reach (the relation alone, its partition tree, its inheritance tree or every relation) and keeps storage effects separate from changes of relation identity, kind or topology, so touching an ordinary parent's storage never makes a later index build touch its descendants.
An index build on an ordinary inheritance parent changes that parent's storage, not its descendants; a partitioned parent's build reaches its partitions unless it uses `ON ONLY`.
Renaming an index known from the unchanged catalog to belong to an ordinary table invalidates both index identities and that table, not its inheritance descendants; unknown, stale or partitioned kinds retain conservative recursive reach.
An overlapping shared descendant invalidates a recursive measurement, not an ordinary parent's unchanged own-size measurement, while disjoint siblings keep their preflight reads.
Executing `do` bodies, followed calls and templates contribute effects, retaining explicit schema qualifiers on partial template names; executable body definitions union with entry definitions when following calls.
A function or procedure declaration names its function but does not execute its body or its body's calls.
A trigger registration retains its trigger function roots across the pending run and refreshes their call closure whenever a reachable later definition replaces a function in that closure, without treating registration as execution or matching later data statements to individual triggers.
`TRUNCATE ONLY` reaches the table alone; `TRUNCATE CASCADE` makes every relation's facts unknown until the statement's measurement.
The guard's reads before the run run on the run key's session under the runner's bound, `pgmigrate.MigrationStatementTimeout`, which the guard sets on that session before them and gives back after them, whatever they answer, so the role's default `statement_timeout` (`store.RoleStatementTimeout`) does not end them.
For a table or materialized view with no inheritance children whose actual size is at or below the bound, a batched catalog read proves that the pre-read cannot refuse it; its measure stays in the plan and reads its size again at the statement.
Only parsed function names are cached by immutable migration text; the guard still reads the catalog's current function bodies on every run.
The guard predicts no row the run writes.
Where a statement it judges by size runs a function, the guard does not read what the function does: it measures right before the statement, and CI asks for the waiver on each statement that stores an expression naming such a function.
A table the run creates is measured where the statement runs, as the run left it; the forms refused at any size are refused on it all the same.
The measure reads a partitioned table's size over its partition tree, and a swap of names or an `if not exists` create resolves as PostgreSQL resolves it, so a large table cannot pass as a small one.
It reads the size of an index as that of the table that owns it, and judges an `alter table` subcommand, which recurses into each inheritance child, by the size of the table's inheritance tree, the table's own and each child's at any depth.
The reader reads an `execute`'s `format` template only where it holds no quote of either kind, no backslash, no comment and no dollar quote, and each placeholder is a plain `%I`, a plain `%L`, or a plain `%s` of a variable or routine parameter whose complete type is one of the unquoted keyword types `smallint`, `integer`, `int` or `bigint`.
A placeholder stands between a space, `(`, `,` or `.` and a space, `)`, `,`, `.` or the template's end: a `%s` of any other value inserts raw SQL, and a placeholder with a position, a flag or a width, beside a quote or an identifier's character, or a negative integer after a `-`, can join or end a token.
Each placeholder also needs a proved identifier or value slot that preserves mandatory facts for every permitted rendering; an integer's NULL-empty rendering or an identifier that can be a keyword cannot hide a call, setting or conflict target.
A template query's clause production supplies both those facts and the placeholder permissions; a partial or failed read commits neither.
A statement judged by size accepts integer data outside its object-name and bound slots only where the complete value expression proves its role.
The binding is the innermost one: an exception handler's `SQLSTATE` and `SQLERRM` are text, while a copied, quoted, qualified, modified or array type establishes no integer-template permission.
A cursor alias keeps the bound cursor's loop-record behavior; a local `%TYPE` copy keeps scalar or record target eligibility without granting integer-template permission.
An unquoted SQL value-function keyword is the SQL expression, not a same-named integer variable.
Static SQL field notation can call the last name as an unqualified unary function when no column has that name, so the guard follows that possible call conservatively even when a real column would win.
Proven PL datum fields and column-only grammar positions do not contribute those calls.
`SET SCHEMA` followed by a string constant is a `search_path` setting in direct settings, role, user or database settings, and routine options.
In `ALTER FUNCTION`, `ALTER PROCEDURE` and `ALTER ROUTINE`, that string-valued option follows the admitted routine-local `search_path` policy; an identifier-valued `SET SCHEMA`, including a double-quoted identifier, moves the routine and is refused.
An unreadable value or a runtime template remains refused.
A keyword type always names `pg_catalog`'s type, while a name such as `int4` can name a type, a domain or a relation's row type of any schema, whose text `%s` writes as raw SQL.
The rule reads only an `execute`'s template: a `format` call elsewhere, such as a `raise`'s, runs nothing.
A `do` body, a function body or an `execute` string in which a plain string holds a backslash right before a `'` is SQL the reader cannot read too, since PostgreSQL reads it when it runs, with the `standard_conforming_strings` of that moment, and the backslash then ends the string elsewhere.
Each refused form names its fix:

- A plain build: a marked build in a migration of its own, whose first line is `-- pgmigrate:non-transactional`.

- A unique constraint, or an added column's inline `unique`: a migration that drops the constraint if it exists, then a marked unique build whose index holds the key, with no constraint.

- `reindex`, or an `alter index` other than `set`, `reset` or `rename`: a marked build of the same definition under a new name, and the retirement of the old index ([Retired indexes](#retired-indexes)).

- `attach partition`: a marked build of each of the parent's indexes on the partition, in an earlier release; where the parent's index backs a constraint, that release also adds the constraint to the partition `using index` the marked build's index.

- A primary-key or exclusion constraint: no route builds it off the release path; the superseded entry names it as a difference, and [Rolling releases](#rolling-releases) says how a person plans it.

- A column's type or expression: a new column, a backfill, writes to both columns, and a later drop of the old one, after a release that lists as no longer owed each index of a marked build that names that column.

- An added column that would rewrite the table: a nullable column with no volatile default, filled by a trigger and a batched backfill, as the landed search-column migrations do.

- `cluster`, `set logged`, `set unlogged` and `set access method`: no migration runs it on a table above the bound, and [Rolling releases](#rolling-releases) says how a person plans it.

- A build on a partitioned table: a background task of the store that builds the index on each partition, as `api.RunMeaningVectorIndexBuild` builds each partition's HNSW index, which for any other index is new work.

- A subcommand or a statement the reader does not classify: the reader's classification gains it first, with its test.

- A statement the reader read only in part, on a table above the bound: a form the reader consumes whole, or the reader's reading of the form first, with its test.

- A rename or schema move of a function: the function defined under its new name with a new `create function`, and the old one dropped in a later migration.

- A rename of a schema: no migration route exists; a person plans the change outside the migrations.

- A statement other than a data statement in a `do` body, a function's or a procedure's body or an `execute`: the statement moved to the top level of a migration, outside any body, where the guard judges it in the run's order and its own fix applies; for DDL of a `do` body that depends on the data or on the server, a new entry of `store.AdmittedAnySize` as above.

- A call of a function whose body runs a statement other than a data statement: the function defined again, before the call, with a body of data statements alone, and the other statement at the top level of a migration.

- Dynamic SQL: a `format` template in the plain shape above that holds a data statement, every other statement at the top level of a migration, and a string that holds a backslash before a `'` written as an `E'…'` literal with the backslash doubled, which reads alike whatever `standard_conforming_strings` says.

- A template's placeholder for a whole constraint: the constraint written out in the template's text, its kind and its columns.

- A judged statement whose table or index an `execute` template's placeholder stands for: the table or the index named in the text.

- A template's unqualified dynamic write, `truncate` or `lock table` target: a literal `public.` qualifier, as `public.%I`.

- A template's unknown final `%I` in dotted field notation: a static column name, or a column-only form such as `using (%I)`.

- A temporary relation, an object of another schema, a change of `search_path` or `standard_conforming_strings`, or a definition under a `pg_catalog` name: an object of `public`, reached by names that need no path, and another name.

- A partition of a partition: a partition of the tree's root, so every partition tree is one level deep.

- A composite type's attribute change: a new type, and a column of it by the new-column route ([Rolling releases](#rolling-releases)).

- An operator, an operator class or family, a cast, an aggregate or a type that names a function: the function called by its name in the statement that needs it, with `pg_catalog`'s operators, operator classes and families, casts, aggregates and types.

A form refused at any size, and an `alter table` subcommand the reader does not classify, never merges, since the guard refuses it on CI's test databases too, so its refusal names its fix before the merge and no superseded entry.
A migration refused for a table's size has merged already, since every test database is small, except where the run itself fills a test database's table past the bound and the measurement refuses it there; so a release carries the recovery: an entry of `store.SupersededMigrations` ([`superseded.go`](superseded.go)) for its version, which the runner records without running it (`dispatch: recorded a superseded migration without running it`) and the guard never judges, beside the later migration that carries its effect where one does, such as a marked build of the same index.
The entry names each object that may differ between a database that ran the superseded text and one that skipped it, a table, a column with its default, an index, a constraint or a sequence, such as the one a serial or identity column makes, and names no later migration where none carries the effect, as for a primary key or a rewrite.
`TestEachSupersededMigrationDiffersOnlyInItsNamedObjects` (`superseded_test.go`) migrates one seeded database with the entry ignored and one with it in force and requires the two to differ, schema and rows, in those objects alone, so an entry whose later migration does not carry the superseded effect, such as an index of another definition or another name, fails before the merge.
A migration's header that adds an index of a table above the bound states how the reads the index serves run without it, since the background job may build it long after the release that declares it.

**The runner reads each statement the guard judges by size right before it.**
The guard's plan (`guardPlan`) lists each pending migration with a measure of each statement the guard judges by size, but one its read at the step admitted above the bound or at any size; the runner applies each such migration as its statements' texts, in their order and in its one transaction, with a `do` block before each measured statement that has PostgreSQL resolve the name the statement writes (`to_regclass`, an index's to its table through `pg_index`), read its relkind and its size (`pg_total_relation_size`, summed over `pg_partition_tree` for a partitioned table and over the inheritance tree at any depth for a statement that recurses) and the statement's condition from the catalog, names every object schema-qualified, so no `search_path` changes what it reads, and raises SQLSTATE `DG001` where it refuses the statement there.
Before each top-level statement after the first, and inside a body right before each statement the guard lifts, whatever it measures of it, a block also refuses the statement at any size, with the same SQLSTATE, where `search_path` differs from the reset value `pgmigrate.Locking.Pin` gives it, or resolves to other schemas than at the migration's start, the session's temporary schema aside (as after a `set local role` whose role has a schema of its name, which leaves the setting's text as it was), or `standard_conforming_strings` differs from `pgmigrate.StandardConformingStrings`, or a temporary relation or type bears the name of one of a schema the path reaches, whatever route an earlier statement took, such as an update of a view over `pg_settings` or a `set_config` inside a query string, which the reader does not read.
The runner returns that as the statement's `*store.LargeTableRefusal`: the migration applies nothing, and the run's earlier migrations stay applied, so a table the run fills past the bound, through a join, a loop, a trigger or a view, is refused at the statement that would build or rewrite it there.
At top level a relation the catalog does not hold at that point is not judged, and PostgreSQL fails the statement itself; inside a body the measure refuses it, since its verdict reads null.
Each top-level block first reads whether it can pass from plain expressions and one row of `pg_class`, and runs its full read as a dynamic statement only where it cannot.
A missing relation, or a table or materialized view with no inheritance children whose own size (`pg_total_relation_size`, never the estimates in `pg_class`) is at or below the bound, passes a measure's block.
A settings block passes where the path text, strings setting, resolved schema names and their OIDs match the migration's pinned values and no temporary schema exists.
`TestEachBlocksFastPassAgreesWithItsFullRead` checks these shortcuts, including the pre-read's batch, against the full catalog verdict in both production and locally enabled diagnostic modes; a false pass in diagnostic mode raises `DG002`.
A migration of one statement runs its own text unchanged; a non-transactional migration keeps its own path.
For a body's DDL the measure is that block, which the runner writes into the body right before the PL/pgSQL statement that runs it, raising the same SQLSTATE.
A rewrite or `cluster` is measured right before it too, though it can widen the rows and then rebuild every index of the table over the wider heap, so CI asks for its waiver on every table and the reviewer judges its reason ([Migration guardrails](#migration-guardrails)).

## Background index builds

**An index of a marked build that the release path did not build is owed, and a background job of the serving process builds it.**
The owed set (`Store.OwedIndexes`) is each marked build of the store's set (`Store.OwableIndexes`, which leaves out the indexes `store.RetiredIndexes` retires, those `no_longer_owed_indexes.txt` lists (`store.NoLongerOwedIndexes`) and those a later migration of the set drops, which only four landed migrations do) whose version `schema_migrations` records, whose table stands, and of whose name the catalog reads no index on that table (`pg_index.indrelid`) as built: valid, ready, live and, for a unique build, unique (`pgmigrate.BuiltIndexSQL`, the test by which the runner's build skips an index).
So neither a valid index of the name on another table nor a valid index of a unique build's name that is not unique hides an owed build.
Each is owed since its version's `applied_at`, and its age is read on the database's clock, so a host whose clock is off neither hides nor invents one.
An index an operator built by hand is not owed where it is valid and, for a unique build, unique, and one dropped by hand is owed again.
A valid index of a unique build's name that is not unique stays owed: the job's build refuses it (`*pgmigrate.IndexNameTakenError`) and writes `dispatch: an index build failed`, and after 6 hours the check writes the overdue line.
A marked build whose version is not recorded is not owed.

**The declarations outlive a roll back.**
The step writes a row of `index_build_declarations` (the version, the index's schema, table and name, `unique_build`, whether the build is unique, and `owed_since`, the version's `applied_at`) in the transaction that records each marked build, built in the step or owed, unless the set it runs retires the index, lists it as no longer owed or drops it in a later migration.
A row records what a build declared and no state of the build: the catalog decides at each read whether the index is built, so a hand build, a restore or a clone cannot leave the table wrong.
Each read of the declarations (`Store.DeclaredIndexes`) first deletes, in one statement, each row whose table is gone or whose index the reading build lists as no longer owed, and then answers each row of whose index the catalog reads no index on the row's own table as built, unique where the row's `unique_build` is true, less the names the reading build's set retires or drops in a migration after the row's version.
So the overdue check of an earlier build reports an index that only a later build declared, after a roll back onto it, beside a migrating operator command from a newer image, or while a release's new pods never become ready, while only a build whose set declares the index builds it.
`owed_since` is kept apart from `applied_at` because a down file or a hand delete can remove the version's row while the earlier build must still read the declaration's age.
The table's shape is a contract between the two builds of a roll, as `schema_migrations`' is: every statement names its columns, and a column added later is nullable or has a default.

**The job holds a key of its own and builds one index at a time, on one session.**
`api.RunOwedIndexBuild` starts once the process serves, and each round calls `Store.BuildOwedIndexes`, which answers at once, taking no key, where nothing is owed.
Otherwise it tries `store.OwedIndexLockKey` once, session-level, on one connection of the shared pool, and builds nothing where another session holds it (`store.ErrOwedIndexBuildHeld`); it never waits for the key.
On that session alone it sets `application_name` to `store.IndexBuildApplication` (`dispatch-index-build`) and `statement_timeout` to 0, whatever the role's default, and it runs every build and every drop of the round there.
The connection never goes back to the pool: the round frees the key, closes the connection and drops it from the pool, so no pooled session carries the name.
Each build is the migration's own statement, through the runner's concurrent build (`pgmigrate.Locking.ExecNonTransactionalOutlivingCancelDeferringLeftover`), with each lock wait bounded at 2147483647 ms, the largest `lock_timeout` Postgres takes, so a build that waits behind a long transaction keeps its place and its scans; each drop waits at most `pgmigrate.IndexBuildLockTimeout`, five minutes, for each lock, as the retirement's drops do.
It builds in version order, and an index whose build failed in a way a retry may fix goes after the others at the next round, so one failing index holds no later one behind it.
It logs `dispatch: building an owed index` (`index`, `table`, `owed_since`) and `dispatch: built an owed index` (`index`, `table`, `took`).

**A build outlives its process.**
Once a build's statement is sent, an end of the job's context, as a process's stop ends it, leaves the build running in its backend (`buildOutlivingContext`), which holds the key until the build ends, so the next process finds the key held and leaves the build alone.
The build is still lost where the server stops, restarts or fails over, where an operator cancels its backend, and where a migration run cancels it (below).

**The job waits for a migration run and gives way to it.**
Before each drop of a leftover and before each build, it reads on its session, in the current database alone: whether a session holds `store.MigrationRunLockKey`, which every migration run holds shared from its guard's read to its last migration, so a build the step cancelled does not start again inside the run; whether a session holds `store.SearchIndexLockKey`, since a search index build, `envoy-dispatch migrate`'s among them, would otherwise wait on the job's partial scan; whether another session builds a partial or expression index (a progress row it cannot read counts as one), whose table scan a concurrent build's last wait would wait for; and whether another session builds an index of its table.
Any of them defers the index to a later round (`store.ErrIndexBuildDeferred`).
The search and meaning-vector index builds defer the same way while another session builds a partial or expression index, read on their own build session before each index they build.
A run's lock watch cancels the job's session where a migration of the run waits for a relation lock that session holds, by its build or by its drop (`pgmigrate.Locking.GiveWayTo`).
The cancel, `pg_cancel_backend`, needs the runner's login to be the job's role or a member of `pg_signal_backend`: today the migrate step and the app share one login, and a deployment that gives the migrate step a login of its own grants it `pg_signal_backend`, else each cancel is refused and the run ends at its retry budget.

**The job drops a leftover itself, on its own session, before it builds.**
An INVALID index of an owed name on its table, left by a build that failed, was cancelled or was cut short by the step's budget, is dropped first with `DROP INDEX CONCURRENTLY` (`pgmigrate.Locking.ExecIndexDrop`).
The build executor's own read never drops a newly observed leftover: it defers the build to the job's bounded cleanup.
The drop's last check, on its session just before sending the statement, repeats the run-key and build-progress checks; a permanently failed build's cleanup ignores the run key but still sends no drop while another session builds an index of the table, since a queued drop can deadlock that build.
A refused or timed-out drop defers the index, which that round does not build.

**A failure that no retry fixes is told and its index dropped.**
SQLSTATE classes 22, 23, 42 and 54, `0A000`, and the runner's refusal of a relation of the index's name that is not the index it would build (`*pgmigrate.IndexNameTakenError`) come back as a `*store.IndexBuildFailure`, at which the job writes `dispatch: an index build failed` (`index`, `table`, `sqlstate`, empty for the typed refusal, and `error`) and builds that index no more until another process of the job starts.
A failure whose table a later release dropped during the round is no failure, and the index leaves the owed set.
The job drops the INVALID index such a failure left on the owed index's table at once, on its session and whatever the run key, where no other build of the table is in progress, and otherwise at the first round in which none is; until then a failed unique index refuses each write that repeats its key.
The fix of the typed refusal is a release that declares the same index under a new name in a marked migration of its own and lists the old name in `no_longer_owed_indexes.txt`, renaming and dropping no other relation.
Any other failure, a lock timeout, a cancel and a broken connection among them, comes back as a `*store.OwedIndexRetry`, at which the job logs `dispatch: an owed index build did not finish; trying again later` at WARN and tries the index again after the others.

**Every process reports an index owed too long.**
`api.RunIndexBuildOverdueCheck` reads `Store.OwedIndexes` and `Store.DeclaredIndexes` once an hour (`api.IndexBuildOverdueEvery`) in every process, whether or not it runs the job, and writes `dispatch: an index build is overdue` (`index`, `table`, `owed_since`, `building`) once at each read for each index owed for more than six hours (`api.IndexBuildOverdueAfter`).
The failed and overdue lines are the contract with the deployment's alert policies `dispatch-index-build-failed` and `dispatch-index-build-overdue`, so their words, fields and rate change only with those policies.

**An operator reads a build's progress, and stops it, by its backend.**
This read-only query shows each build or drop of the job in the database:

```sql
select a.pid, a.query_start, p.phase, p.relid::regclass as "table", p.index_relid::regclass as index,
    p.lockers_done, p.lockers_total, p.blocks_done, p.blocks_total, p.tuples_done, p.tuples_total, a.query
from pg_stat_activity a left join pg_stat_progress_create_index p on p.pid = a.pid
where a.application_name = 'dispatch-index-build' and a.datname = current_database();
```

To stop a build, cancel its backend (`select pg_cancel_backend(<pid>)`): the job builds the index again at its next round, its WARN line and, past six hours, the overdue line show it, and only a release that lists the index in `no_longer_owed_indexes.txt` ends it for good.

**A later migration leaves a marked build's index alone while it is owed.**
During a roll the earlier build's job builds its own owed set, so `TestALaterMigrationKeepsOffAMarkedBuildsIndex` refuses, while a marked build's index is owed, each later drop, rename, `alter index`, `reindex`, `cluster … using` or `using index` whose written target is that index, and each text, dynamic SQL or call whose target it cannot read, but in four landed migrations, and the index goes in two releases ([Retired indexes](#retired-indexes)).

**What a roll back costs.**
After a roll back onto an earlier build that has the job, that build's check reports an index that only a later build declared, from `index_build_declarations`, while only a build whose set declares the index builds it.
`no_longer_owed_indexes.txt` only grows, since each later release's check reads each landed rename or column drop against it.
Each ordinary lifecycle entry is `schema.index`; a schema or index name with punctuation, whitespace or control characters is a JSON `[schema,index]` pair on one line.
The loader preserves both catalog names, including embedded dots and trailing whitespace, while the failed and overdue lines keep their raw `schema.index` display fields.
After a roll back to a build from before the job, which has no job and no overdue check, every index a later build recorded as owed stays unbuilt with no line, so the operator runs each owed marked migration's statement by hand, as [Migration guardrails](#migration-guardrails) says of an index a down file dropped.

**Tests set the bound and the job's times.**
Under `DISPATCH_TEST_HOOKS=1`, `cmd/dispatch`'s settings table takes `DISPATCH_TEST_LARGE_TABLE_BYTES` (`store.WithLargeTableBytes`), `DISPATCH_TEST_SMALL_INDEX_BUILD_BUDGET` (the budget `store.WithIndexBuildBudget` gives the server's start and `envoy-dispatch migrate` in place of `store.SmallIndexBuildBudget`), `DISPATCH_TEST_MIGRATIONS` (`store.WithExtraMigrations`) and `DISPATCH_TEST_NO_LONGER_OWED_INDEXES` (`store.WithNoLongerOwedIndexes`), which reach the store as options, since the store reads no environment, and `DISPATCH_TEST_INDEX_BUILD_RETRY`, `DISPATCH_TEST_INDEX_BUILD_OVERDUE`, `DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY` and `DISPATCH_TEST_INDEX_BUILD_JOB_OFF`, which reach the job's loop and the overdue check or switch the job off.
`DISPATCH_TEST_NO_LONGER_OWED_INDEXES` accepts comma-separated ordinary entries or a JSON array of `[schema,index]` pairs.
A store test shortens the job's lock bounds through the store's unexported fields.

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

- An index the release before reads is dropped no earlier than the release after the one that stops reading it, and by the store once the process serves rather than by a migration ([Retired indexes](#retired-indexes)).

Split a change that cannot be made this way across releases that can; do not add stop-the-world exceptions.
See the headers of migrations [`0113`](migrations/0113_repo_projects_default_and_issue_repo.up.sql), [`0117`](migrations/0117_architecture_sources_per_repo.up.sql) and [`20261111210103`](migrations/20261111210103_projects_default_assignee_not_null.up.sql) for the stop-the-world upgrade requirements when crossing them.

**A marked build's index changes only after a release that lists it as no longer owed.**
The release that stops reading such an index lists it in `no_longer_owed_indexes.txt` and ships first, and a later release retires the index, renames or moves its table, renames or drops a column it names, or drops its table and creates one of that name again, only once every serving process runs a release that lists it; the changelog fragment of each such release repeats that precondition of its deploy.
A deploy that skips the listing release lets the release before build the index again during the roll and report it overdue, and a column drop in the same release makes that build fail with SQLSTATE 42703 and write the failed line ([Retired indexes](#retired-indexes), [Background index builds](#background-index-builds)).

**A person plans a change that no migration runs on a table above the bound.**
The guard refuses a primary-key or exclusion constraint, a `cluster`, and a change of persistence (`set logged`, `set unlogged`) or of access method (`set access method`) on a table above the bound ([Migration guardrails](#migration-guardrails)): each builds the table's indexes or rewrites it under a lock that holds off its reads and writes for the whole build, and no marked build carries it.
A person plans such a change for each deployed database whose table is above the bound, outside every release: in a maintenance window that stops the table's writers, or on a new table that a backfill fills and that a later release reads in place of the old one, as a renamed column is replaced above.
Where a migration holding such a statement has merged, a release lists it in `store.SupersededMigrations`, naming the constraint or the table as what may differ, so the runner records it without running it.
Code does not rely on an object a superseded entry names, since that object differs between a database that ran the superseded migration and one that skipped it.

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

**Exclude credential columns from the read-only database login before deployment.**
When a migration adds a column holding a credential or its hash, name it in the pull request to whoever maintains the deployment's exclusion list.
Get the column on that list before the release reaches production, since a deployment's read-only login may otherwise read it as soon as the table or column exists.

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
A statement of `Query`, `QueryRow` or `Exec`, and a batch of `SendBatch`, run in a read-only transaction of their own on one pooled connection, and the pool rolls that transaction back when the statement or the batch ends.
That costs two round trips more for each such statement: the begin and the rollback.
A statement that `Bind` changes holds the cut in its text, so the pool sends it with `pgx.QueryExecModeCacheDescribe`, and it leaves no prepared statement on its connection.
pgx sends a batch in the mode of its connection's configuration, and has no mode for one batch, so the pool sends the statements of a batch under a cut one at a time, in order: one round trip for each statement, where pgx sends a batch in one.
The first error of a statement stops the batch, and `Close` runs the callbacks of the statements not read yet, as pgx does.
Under a cut the pool refuses each connection that it hands out and each copy, because a connection sends statements that nothing binds, and a copy writes (`RefusedAtCutError`).
`Acquire`, `AcquireFunc`, `Listener`, `Dedicated`, `CopyFrom`, `BeginTx` with a begin query of the caller's own (`pgx.TxOptions.BeginQuery`, which sets its own access mode) and a transaction's `CopyFrom` and `Prepare` return that error, a transaction's `Conn` and `LargeObjects` panic with it, and `AcquireAllIdle` takes no connection.
The separate pools that `Rooms`, `RoomAppends`, `Compaction` and `Horizon` hand out check no cut: a statement sent through one of them is sent as the caller wrote it, under a cut too.
Under a context with no cut, the pool sends each statement as the caller wrote it.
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
A build that fails leaves an invalid index, which the planner does not use, and the background job drops it and builds it again.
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
A statement that queued a row notifies `dispatch_events` with the empty payload at its commit (migration `20261222175301_search_items_queue_notify`), the notification every event insert sends, which Postgres folds into one per transaction; the worker (`api.RunSearchItemsWorker`) wakes on it, at most once a second.
The worker's batch (`Store.DrainSearchItemsQueue`) takes the oldest queue rows, reads each item's current row from the live tables, and writes the row, or deletes it where no arm searches the item any more, so an item's row follows its write within a second or two.
The fill (`Store.FillSearchItems`) writes the rows of the items stored before those triggers, once: it walks the five kinds in key order in committed batches, resumes from the cursor in `search_items_fill`, and records the fill done with `completed_at` after the message kind.
The migration records the fill done itself on a database that holds no searchable item.
Both writers take one transaction-scoped advisory lock before they read, so a row written from an older read never lands over one written from a newer read.
A fill batch reads at most `SearchItemsFillBatch` items: a pass starts at one item and each kind at one item again, and the size doubles after a batch that held that lock under half of `SearchItemsFillBatchTarget` and scales down by the target over the time held after a batch past it, since a worker batch waits behind the fill batch that holds it.
[Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md) says how a search of the present reads the table through its bm25, GIN and btree indexes (`../api/search_bm25.go`), when it refuses until the fill is recorded done, and what it answers while any of those indexes is still being built.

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
and the extractor (`Store.ExtractFileTexts`, which `api.RunFileTextExtractor` runs every second in every process) claims up to `FileTextBatch` owed rows in one short statement, reads each version's bytes as serving the version reads them, from its row and otherwise from the file store by its hash, with no transaction open and no connection held during the read, and writes the result.
A batch claims the rows owed latest first (`owed_at desc`, then key order, through the partial index `file_text_pending`), so a version the release before inserts during the first deploy's backfill waits for one batch, not for every file stored before the migration, and the backfill reads those files newest first.
A claim keeps every other batch off the row for a minute, with `for update skip locked` between two batches at once, so two processes read no file twice within a minute, and a batch takes a row a stopped process left once its claim is a minute old; a row whose bytes could not be read stays `pending` and is claimed again only after its backoff (above).

**An ask's inbound count is kept across requests, and a read answers it only where it is exact.**
Migration `20261221015400_backlink_counts` creates `backlink_counts`, `backlink_marks`, `backlink_pending` and `backlink_count_epochs`, and `20261221015401` to `20261221015412` put four marking triggers on each of the twelve tables the count reads, one migration per table; its header gives the design.
A write marks, in its own transaction, each ask whose links its rows name (`backlink_marks`), and leaves a pending row for a change found only through other rows (`backlink_pending`), which the worker turns into marks after the commit.
Every process runs the worker (`refs.KeptCounts`), which counts each marked ask again under REPEATABLE READ and stores its parts, and the read of an ask (`refs.QueueAskBacklinkCounts`) answers them only where its own snapshot holds no mark of the ask and no pending row that reaches it, which the read expands itself as the worker will, under this build's definition and the storage identity it reads (`store.StorageIdentity`); otherwise it counts live, as before.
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
At most 64 MiB (`store.LargeTableBytes`, [`index_builds.go`](index_builds.go)), it builds them before it serves, logging `dispatch: built the search indexes before serving`:
the ten builds of the `bm25` and GIN indexes took 1.0 s on a test's table of 16 kB, and 6.3 s on a synthetic table of 63 MB at the limit.
Past it, it logs `dispatch: search_items is too large to build the search indexes before serving; building them in the background while this process serves`, serves at once, and builds them in a background task (`api.RunSearchIndexBuild`).
Where another session builds a partial or expression index (`store.ErrIndexBuildDeferred`), whose table scan each build's last wait would wait for, it logs `dispatch: another session builds a partial or expression index, which the search index builds would wait behind; building them in the background while this process serves` at INFO, serves at once, and leaves them to that task.
A read or a build that fails before serving leaves them to that task too, logged at ERROR, rather than stop the boot.
Under `DISPATCH_MIGRATE_STEP=on` a serving process builds none before it is ready: `envoy-dispatch migrate` makes the same reads and the same build after its release passes, logging `dispatch: built the search indexes in the migrate step` or, past the limit, `dispatch: search_items is too large to build the search indexes in the migrate step; the serving processes build them in the background once they are ready`, and never fails for them, and a step-on process that finds any index missing or not valid once its readiness opens logs `dispatch: the search indexes are missing; this process builds them in the background now that it is ready` and starts that task, whatever the table's size.

`store.BuildSearchIndexes` runs on one connection of the shared pool, which it closes rather than give back.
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
At each boot, before it reads whether the fill is done, the server reopens a finished fill from the first key when the smallest or the largest stored stamp differs from the current fingerprint (`ReopenStaleBM25CountsFill`, two reads of the stamp index's ends), so the fill repairs counts a fingerprint change left stale; until it does, the read scores those items from their text.
A fill still running when the fingerprint changes is not reopened: the rows before its cursor keep the old stamp until the first boot after it finishes, which reopens it, and are scored from their text until then.

**The bm25 indexes' configuration.**
The index builder resolves `search_items_bm25_config()` into a schema-qualified literal for each build of a bm25 index, and only the builder does; the reloption must continue to name the index's metapage configuration.
After changing the parser, configuration or dictionaries, rebuild the BM25 indexes; the next boot reopens the count fill for the changed fingerprint.
Migration 20261217064910 dropped `search_items_bm25_counts`, the per-chunk vectors of cybermonklabs/legion#9412, which no read took; migration 20261218160046 counts each long text again in the form the read takes.

## Retired indexes

An index that no statement of a release reads any longer is dropped by a later release, never by a migration.
The release that stops reading it ships first and keeps the index valid and maintained, since a process of the build before it may still serve beside it and read it.
The retiring release lists the index in the store's retired-index list (`store.RetiredIndexes`, [`retired_indexes.go`](retired_indexes.go)), and each of its processes drops the index once it serves (`api.RunIndexRetirement`, `store.RetireIndexes`).
Where a marked build declares the index, CI's `//packages/envoy:edited_migrations` runs the release-order check ([`cmd/release-order`](cmd/release-order/main.go), `store.ReleaseOrderRefusals`), which refuses the retirement, a later drop, rename, `alter index` (or `alter table` of the index), `reindex`, `cluster … using` or `using index` of the index, and a later migration that renames the index's table or moves it to another schema, renames or drops a column the index names, or makes its dropped table again, unless the previous release lists the index in `no_longer_owed_indexes.txt` (`store.NoLongerOwedIndexes`): its refusal says that the listing ships in a release of its own first.
Release order reads a drop or rename of a column only on a marked build's own table, and the store test of a change's added migrations judges an index owed by the change base's list, so a drop or rename of the index's key column through an inheritance parent or a partitioned table passes both where the base already lists the index but no release has shipped that list: during the roll the earlier release's job then fails that build and writes its failed line until every serving process runs a release that lists the index.

**A marked build's index goes in two releases, in this order.**
The release that stops reading the index lists it in `no_longer_owed_indexes.txt` and ships first.
Only a later release retires it, renames its table, moves its table to another schema, renames a column it names, drops such a column, or drops its table and creates one of that name again, and it deploys only once every serving process runs a release that lists the index: that is its deploy's precondition, which the changelog fragment of each such release repeats.
A deploy that skips the listing release lets the release before build the index again during the roll, since its job owes the index, and report it overdue; a column drop in the same release makes that build fail with SQLSTATE 42703 and write `dispatch: an index build failed`.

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

