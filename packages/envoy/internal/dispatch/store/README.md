# Dispatch store

**Name a new migration for the UTC instant it was created.**
Use `migrations/<UTC timestamp>_<name>.up.sql`, with the timestamp in `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`).
Every numbered file keeps the number it merged with, and the numbered series closed at `0161_delivery_run_warnings.up.sql`, recorded in `migrationid`.
`TestMigrationSetTakesNumbersThenTimestamps` uses `migrationid.Check` to require each number through that file once, refuse higher numbered versions, and require a real UTC instant for every timestamp.
Two open pull requests that take the next number can collide without a Git conflict, whereas timestamps from different seconds sort separately.
Give each migration's own `.up.sql` a header that describes it, as `0129_document_edit_notices.up.sql` does, rather than adding its description here, so concurrent migration authors do not edit one shared section.

Where two open pull requests each add a migration, T1 below T2, and T2 deploys before T1 merges, a deployed database applies T2 then T1, but a fresh database usually applies T1 then T2.
Do not depend on a migration in a concurrent pull request; write a migration that needs another's effect after that migration merges.

The apply-order test's `gitfs.Read` batches missing blobs in a partial clone with `git diff-tree`, which ignores `diff.orderFile`; an unreadable order file can make the porcelain `git diff` fail.
To run that test by hand over other commits, set `DISPATCH_MIGRATION_BASE` and `DISPATCH_MIGRATION_HEAD` under `go test`; the head must hold no `.census.sql` file.
A pull request that leaves a table empty after the test's seed adds an entry to `applyOrderSeedValues` in `apply_order_test.go`, for the table or column that the failure names.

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

## Migration guardrails

A reviewed statement-local exception to a Squawk finding uses Squawk's `-- squawk-ignore <rule>` comment on the line of the finding or the line before it.
The exception for a removal, a rename or a change of type also names a release ([Rolling releases](#rolling-releases)).

Keep a landed Dispatch migration's statements and `-- pgmigrate:` directive lines unchanged; a replaces line accepts an existing schema and cannot supply a changed statement's effects.
A concurrent index build must say `IF NOT EXISTS`, because its version is recorded after it: where that record failed, the next run of the migrations builds again and must pass over the valid index.
For a rename, or an edit of a comment outside a `$$` body, keep existing replaces lines in order and append the previous file's identity, below every `-- pgmigrate:` line, because a database may have recorded or applied any of those texts.
After a duplicate version, keep the version that merged first because a database may already record it; rename the other file under the set's naming rule.
An editor swap file in `migrations` is embedded, since `all:` takes names that begin with a dot or an underscore, and stops the binary from booting: remove it and rebuild the binary.
Keep symlinks out of `migrations`: `go build`, which makes the released image, embeds none, so that image never runs the migration, while a Bazel build follows one and embeds its target's text.
In a checkout, `go test` also refuses a symlink; the Bazel test does not, because Bazel resolves it.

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
The author of the removal also runs `dispatch_twobuild_previous_test` against the newest release, and names the result on the pull request.
Neither test uses every table and column, so a pass does not prove that no use is left.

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
