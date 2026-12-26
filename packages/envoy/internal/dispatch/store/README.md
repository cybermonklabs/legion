# Dispatch store

**Name a new migration for the UTC instant it was created.**
Use `migrations/<UTC timestamp>_<name>.up.sql`, with the timestamp in `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`).
Two open pull requests that take the next number can collide without a Git conflict, whereas timestamps from distinct instants sort separately.
Give each migration's own `.up.sql` a header comment that describes it, as `0129_document_edit_notices.up.sql` does, and do not copy that description into another document.

Where two open pull requests each add a migration, T1 below T2, and T2 deploys before T1 merges, a deployed database applies T2 then T1, but a fresh database applies T1 then T2.
Do not depend on a migration in a concurrent pull request; write a migration that needs another's effect after that migration merges.

Two processes that boot at once on an empty database and each ran `create table if not exists schema_migrations` outside the runner's advisory lock would race on the catalog, and the loser would fail on `pg_type`'s unique index.
Widening `schema_migrations.version` from `integer` to `bigint` rewrites the table.
The table's identity columns (`pgmigrate.IdentityColumns`) are nullable text with no default, so adding the ones a table lacks changes only the catalog, and an older runner, which names its columns in its insert, still records its rows.
They are added in one `ALTER TABLE` under the migration lock timeout, and its ACCESS EXCLUSIVE lock on the table is short, since widening `version` to `bigint` rewrites a table of at most one row per migration.
That `ALTER TABLE` waits for ACCESS EXCLUSIVE on the table, so a session that holds a lock on it, such as a running `pg_dump`, makes the runner time out and try again within the retry budget.
`/healthz` reports `schema_version` as the highest applied version from `readSchemaVersion` (`max(version)`), not proof that every lower version has applied.

Where `DISPATCH_MIGRATION_BASE` or `DISPATCH_MIGRATION_HEAD` names a commit, `TestTheAddedAndMergedMigrationsAgreeInBothOrders` (`apply_order_test.go`) reads that commit's migrations from git (`gitfs.Read`).
In a partial clone, such as CI's checkout, git fetches each missing blob with a request of its own when a read reaches it.
`gitfs.Read` uses `git diff-tree -r --stat` from the empty tree to the directory to fetch its missing blobs in one batch before `gitblob.Read` reads them.
It runs the plumbing `git diff-tree` because, unlike the porcelain `git diff`, it reads no `diff.orderFile`, a setting that fails a diff when git cannot read its file.
A pull request after which that test's seed leaves a table empty must add its entry to `applyOrderSeedValues` in `apply_order_test.go`.
The entry identifies the constraint, trigger or unsupported column type it handles.

Where a deployment runs the migrate step (`envoy-dispatch migrate` under `DISPATCH_MIGRATE_STEP=on`) as a Job before its rollout, the Job's `activeDeadlineSeconds` bounds the whole run, its retries included, and counts the pod's start too: the wait for a node, the image pull and the start of the cloud-sql-proxy sidecar.
The run's own work has what is left of that deadline after its pod has started and after any earlier attempt in the same Job, so a migration's time is planned against the deadline less the slowest start of the migrate pod seen on earlier applies.
A run that outlasts the deadline fails the Job, so the apply fails without rolling the app, and the earlier build serves on.
So each migration's schema change must fit in what is left of the deadline.
Data work that could outlast it runs outside a migration, in committed batches that a later attempt resumes: as a leased background job of the server, as the boot repairs do (`bootRepairJobs` in `packages/envoy/cmd/dispatch/boot_repairs.go`, each attempt under its lease through `duty.Exclusive`), or, where the release must not serve before it is done, as a release pass (`releasePasses` in `packages/envoy/cmd/dispatch/release_passes.go`), which runs in the same `envoy-dispatch migrate` run and under the same deadline.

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

## Migration guardrails

A reviewed statement-local exception to a Squawk finding uses Squawk's `-- squawk-ignore <rule>` comment beside that statement.

The three `graph_edges` restatement migrations, `20261126050002_graph_edges_asks_and_store_class`, `20261126050007_graph_edges_store_class_last` and `20261218043224_graph_edges_block_ref_probe_by_source`, each take ACCESS EXCLUSIVE on the `graph_edges` view.
A sample of production's locks found no holder on `graph_edges` in 66.5% of samples, with gaps of up to 9.2 seconds, so `TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation` (`migration_locks_test.go`) leaves `graph_edges` off its list of held relations, which lets the three `graph_edges` restatement migrations take that lock.

`go run` exits 1 whenever the program it runs fails, so under `go run` the pre-merge check `edited-migrations` reports its exit 2, a check it could not make, as 1.

Each `<version>_<name>.down.sql` is a script an operator runs by hand, and no runner applies it.

**A rollback run by hand is one transaction.**
Run each `.down.sql` file with `psql -v ON_ERROR_STOP=1 --single-transaction -f <file>`.
A rollback that a migration's comment prints runs the same way, copied into a file of its own without its `-- ` marks.
For a rollback file with no `BEGIN` and `COMMIT` of its own, omitting `--single-transaction` lets `psql` commit each statement on its own, so a statement that fails leaves the ones before it done and the version row still recorded: a recorded version whose schema is partly gone, which no boot puts back.
With it, a failure rolls the whole file back.
The exception is a file that drops an index `concurrently`, which PostgreSQL refuses inside a transaction: run it with `psql -v ON_ERROR_STOP=1 -f <file>`.
Each such file is that one `drop index concurrently if exists` statement, and, run in `packages/envoy`, `grep -li 'drop index concurrently' internal/dispatch/store/migrations/*.down.sql` lists them.
Such a file keeps its version row, so no boot builds the index again; its `.up.sql` statement, run by hand with `psql -v ON_ERROR_STOP=1 -f <file>` outside a transaction, does.
The other exception is a file that holds its own `begin` and `commit`, as the rollback scripts of `20261222175300`, `20261222175301`, `20261222175302`, `20261222175306`, `20261222175307` and `20261222175308` do: it is one transaction already, so run it with `psql -v ON_ERROR_STOP=1 -f <file>`; psql's documentation says `--single-transaction` does not have the desired effect on a file that holds its own `BEGIN` and `COMMIT`.
With `ON_ERROR_STOP`, psql stops at the failed statement and the file's open transaction ends with the session, so nothing of it stays.

The set's baseline, `20261222175100_baseline.up.sql`, names only files that every deployed database records with an identity the file accepts, read from each one's `schema_migrations` before the merge.
The next baseline cut is due before a cold migration of the whole set passes `coldMigrationBound` (`cmd/coldmigration/cold_migration_time_test.go`).

A release repairs existing rows with an idempotent pass at boot and again on a later path that reaches them, so an earlier build still serving during a roll cannot undo the repair.
During a roll, a close or reopen by the earlier build can remain unconverged for one interval and one pass of the issue-ask repair (`api.RunIssueAskRepair`, `api.IssueAskRepairInterval`).
The Inbox, open-ask list and counts still hide open asks of a closed issue during that window.

For an operator's unredacted read, on the live database, of a lock holder `<pid>` that a migration's failed lock wait names:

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
PostgreSQL builds no index concurrently on a partitioned table, and `graph_tuples` and `graph_nodes` are unpartitioned, so an index on either can use this mode.
Give such a migration a header that says which read its index serves, and a `.down.sql` that drops the index with `DROP INDEX CONCURRENTLY IF EXISTS`.
No constraint depends on such an index, so rolling back past one needs only an image rollback.

Keep the narrow Inbox indexes `user_threads_unread` and `user_threads_dismissed` for the previous build during the roll of the release that adds `user_threads_unread_covering` and `user_threads_dismissed_covering`.
Use [the narrow Inbox index retirement procedure](#retire-the-narrow-inbox-indexes) in a later release.

**A unique index on a large table is built concurrently too.**
`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS`, in a migration of its own with the same first line, takes `SHARE UPDATE EXCLUSIVE` on the table, which no ordinary read or write waits on, where a build inside a transaction takes `SHARE` and holds off every write for the whole build.
Beyond what any build can fail on, a unique build checks the rows against its key: where two rows share a key, Postgres fails the build with a unique violation (SQLSTATE 23505, `could not create unique index` where the rows were there before the build), the runner's error adds the key from Postgres's detail, and the migration's version is not recorded.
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

- Drop an index the release before reads no earlier than the release after the one that stops reading it, in the store once the process serves rather than in a migration ([Retired indexes](#retired-indexes)).

Split a change that cannot be made this way across releases that can; do not add stop-the-world exceptions.
See the headers of migrations [`0113`](migrations/0113_repo_projects_default_and_issue_repo.up.sql), [`0117`](migrations/0117_architecture_sources_per_repo.up.sql) and [`20261111210103`](migrations/20261111210103_projects_default_assignee_not_null.up.sql) for the stop-the-world upgrade requirements when crossing them.

The author must check compatibility; the `twobuild` tests in `cmd/dispatch` boot and exercise the previous release on the migrated schema.
During a roll the old build's connections may still hold locks that the new build needs, so `pgmigrate.LockTimeout` can fail a step-off boot that would succeed against an idle database after `Recreate` stopped the old pods; a migrate run meets those locks under either strategy, since its Job runs before the Deployment changes.
With the step off, a series of waits and retries can still outlast the app's startup probe in [`infra/gcp/dispatch_kube.go`](../../../infra/gcp/dispatch_kube.go), so the kubelet can restart the pod before migration finishes; with the step on, the migrate Job's deadline bounds them instead.
The Deployment's progress deadline reports a failed rollout but does not itself cancel a build or drop.

The same two-build rule applies to request bodies and routes, query values, socket frames, response members, stored documents, NATS stream and consumer settings and subjects, messages, and settings.
**Messages:** envelope and payload members are additive.
Go struct decoders ignore unknown fields, while generic session rendering can retain and display payload members it does not recognize.
The Legion daemon ignores and acknowledges ordinary Dispatch event types and GitHub `kind`s it does not handle; the delivery intakes do the same for GitHub kinds they do not handle.
Session plugins can render unknown event types and kinds generically.
The Legion daemon records a give-up and terminates delivery of a GitHub stream message whose type cipher does not publish.
A member or a kind is removed only after no running build reads it.
These consumer paths implement those behaviors: the listener's `listenerDeliveryHandler` and `decodeStoredEnvelope` (`cmd/listener/delivery.go` and `session_relay.go`), the session plugins' `renderInbound` (`packages/envoy-client/src/delivery.ts`), the Legion daemon's intake (`packages/daemon/internal/intake/decode.go`) and the delivery intakes (`internal/dispatch/delivery/intake.go` and `jobs.go`).

[Two builds at once](../../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once) has the rule for each surface.

**Exclude credential columns from the read-only database login before deployment.**
When a migration adds a column holding a credential or its hash, name it in the pull request to whoever maintains the deployment's exclusion list.
Get the column on that list before the release reaches production, since a deployment's read-only login may otherwise read it as soon as the table or column exists.

See [migration `20261130131125`](migrations/20261130131125_pull_request_texts.up.sql) for the database encoding and collation requirements.

**A migration that drops a table or column the session rule functions read, or retypes such a column, changes them around it.**
`session_clause_visible` and `session_content_visible` have SQL-standard bodies (`begin atomic … end`), which PostgreSQL stores parsed, binding each name once when a migration creates them (`20261212064519_rule_functions_standard_bodies`).
So PostgreSQL records their dependence on each table and column they read, and refuses to drop such a table or column, or to retype such a column, while they depend on it; a body that still reads it records the dependence again.
A `DROP … CASCADE` of such a table or column drops each function that reads it.
A migration that drops such a table or column first replaces the functions with bodies that do not read it.
One that retypes such a column drops the functions, or replaces them with bodies that do not read it, before the type change, and creates them again after it, in the same migration.

For an `asof.CutReadTables` entry, a table that a read at a past time, the cut, may read with no shadow, content must be restricted to the cut.
Access predicates use current grants so an earlier cut cannot restore access the caller has lost.

The index of `events` that `20261120140005_events_repo_project` builds, `(created_at)` over `settings.repo_project.updated`, serves no read in this release.
The index stays with the table `repo_projects`, which this release still holds.
The release that drops `repo_projects` can also drop the index.

Each of the three migrations that partition `text_trees` has a `.down.sql` that restores the schema from before its own up file, so a rollback runs them in the order `20261221081302` (M3), `20261221081301` (M2), `20261221081300` (M1): the first takes `text_trees` back to the plain table with `text_trees_legacy_versions` validated, the second makes that check `NOT VALID` again, reading no row, and the third drops it.
None deletes a row of `schema_migrations`.
A release that reverts the partitioning keeps the three up files, since the edit check refuses a head that drops a landed version.
It ships one forward migration, above every other, whose text is the three down files in that order, not one migration per file, which could stop part-way or run out of order.
The header of `20261221081302_text_trees_partitioned.down.sql` gives what that text does in each state of `text_trees`.
A rollback that ran M3's file and not M1's leaves `text_trees` plain with the check: validated after M3's file alone, `NOT VALID` after M3's and M2's; M2's and M1's files alone change nothing on the partitioned table.
A boot or `envoy-dispatch migrate` that finds `text_trees` plain while `schema_migrations` records the three versions refuses (`store.CheckTextTreesPartitioned`) and prints the recovery (`store.TextTreesRecoveryCommand`), which runs the three files and the delete of the three versions in one transaction and serves whichever of them already ran.
The recovery, with its delete, is only for when a build that holds the three migrations is the deployment's target, which is when its boot or its migrate step refuses and prints it, though pods of the revert may still serve while it rolls out; never while a revert build is the target: that build keeps the three up files, so after the delete its next migrations run them again and partition the table under a build that cannot make a partition for a new version.
A later redeploy of the revert runs the three down files in that order without the delete, by hand or as a forward migration of the revert under a new version.

A data-only restore with `--disable-triggers` leaves the marking triggers and guards of an ask's kept inbound count (migrations `20261221015400` to `20261221015412`) in mode O, which empties the storage identity (`store.StorageIdentity`): every read counts live until each `alter table ... enable always trigger` statement of those migrations runs again, and the workers (`refs.KeptCounts`) then count every ask.
A logical-replication apply into the twelve tables the count reads marks only through the row triggers of `graph_nodes` and `graph_tuples`, and leaves no mark of the other ten, so after one insert `('everything', '')` into `backlink_pending`, which has the workers count every ask again.
A schema change made outside Dispatch's migrations to one of the twelve tables (a child table attached, a column swapped) or to a function the count calls marks nothing either, so after one insert the same row.
A migration that changes the inheritance or columns of one of the twelve tables, or a function the count calls, inserts `('everything', '')` into `backlink_pending` in its last statement.
The worker stores nothing while the triggers and the functions they and the count call differ from this build's (`refs.keptCountManifest`): a migration that changes one sets the new value in the same pull request, which `TestTheKeptCountsManifestIsTheMigrations` names.
Rolled back past the release that added them, the triggers stay and write marks no worker takes.

**The file text table holds the text of each uploaded file's latest version.**
The text is never put in `artifact_versions.markdown`, which other readers take as a document's.
A file that becomes a document loses its `file_text` row in the same write, but a build older than the table does not delete it, so a reader of the table requires `kind = 'file'`.
The extractor opens a file store's object through a function its caller passes (`store.FileObjectOpener`), so this package links none of the file store's S3 and Cloud Storage clients: `packages/envoy/infra`, a module of its own, builds it with no workspace.

**The search indexes are built after the migrations, not by one.**
Built by the migration runner they would hold the boot:
at production's volume, 3.84 GB of text in 696,000 rows, through `store.Migrate` with its 1 GB `maintenance_work_mem` and no parallel maintenance worker, the ten builds of the `bm25` and GIN indexes took 18 min 22 s on a fast host (the `bm25` index over every kind 498.6 s, the documents' 350.0 s, the comments' 105.6 s, the GIN index 98.6 s, the issues' 36.5 s, the rest seconds), and a process serves nothing until its migrations end.
And pg_textsearch 1.5.1 builds a `bm25` index serially under one LWLock it holds for the whole scan of the table (`src/access/build.c`), so Postgres holds every interrupt until the scan ends:
`pg_cancel_backend` and `pg_terminate_backend` stop it only once the scan is over, when the backend aborts and leaves the index `INVALID`.
A pod that stops or is killed in mid-build sends neither, and its backend finishes the build.

`pg_total_relation_size('search_items')`, which `searchIndexSyncLimit` (`cmd/dispatch/startup_search_indexes.go`) bounds, counts the table's TOAST data and its indexes with it.
On PostgreSQL 18.6 and pg_textsearch 1.5.1, a synthetic table at that limit held 22,000 items with 23 MB of text.
The databases that tests, developers and the browser harness boot hold far less than that limit, so each of them serves with search ready from its first request.

A build holds `SHARE UPDATE EXCLUSIVE` on `search_items`, which no read or write waits on and which holds up an autovacuum, an `ANALYZE` and DDL of the table.

A bm25 index keeps the `text_config` literal it was built with, so a change to `search_items_bm25_config()` reaches only an index the builder builds after the change.
After changing the parser, configuration or dictionaries, rebuild the BM25 indexes; the next boot reopens the count fill for the changed fingerprint.

**BM25 word counts.**
The counts in `search_items_bm25_terms` live in a table of their own because pg_textsearch keeps an old row version in its bm25 indexes' document count, total length and term frequencies: writing them into `search_items` would rewrite every long row, and move the scores and the ranks of the read.
Two AFTER triggers on `search_items` write them, so any writer of `search_items`, an older binary's worker included, keeps them current.
The fill (`Store.FillBM25CountsWhen`) holds a batch's items `FOR SHARE` in a statement of its own before it counts their texts in a new snapshot, since counting in the statement that takes the lock would keep the old text's counts: PostgreSQL re-checks a row it waited on at its newest version but keeps what a function of the row already computed (`TestBM25CountsFillCountsTheTextAWriterCommittedWhileItWaited`).

**`public.issues` keeps a fifth of each heap page free** (fillfactor 80, `20261205093459_issues_fillfactor.up.sql`), so an update can write its new row version on the old version's page.
In the reduced synthetic fixture, pageinspect measured a 352 B heap tuple for the busy issue and 336 B for the typical one, each with an 18 B pointer to its search vector in TOAST storage, so the 1,638 B of an 8 KiB page leave room for about four more versions of either row; nothing guarantees a page's free space.
The migration repacked no page: a row's first update on a packed page can still move it to another page, which adds `issues_search` GIN entries even when its vector is unchanged, and with `fastupdate = off` they go straight into the index.
A heap-only (HOT) update, which adds no GIN entry, needs room on the old version's page and changes no indexed column, an index expression's or predicate's included.

## Retired indexes

Once no statement of a release reads an index, a later release can retire it: the store drops it in the background, not a migration.
The release that stops reading it ships first and keeps the index valid and maintained, since a process of the build before it may still serve beside it and read it.
The retiring release lists the index in the store's retired-index list (`store.RetiredIndexes`, [`retired_indexes.go`](retired_indexes.go)), and each of its processes drops the index once it serves (`api.RunIndexRetirement`, `store.RetireIndexes`).

**`embeddings_cosine` is retired.**
It is the HNSW graph of the vectors of every kind in `embeddings`, which migration `0072` builds.
No statement of this release reads it: the issue, ask and message meaning arms walk their kind's own graph (`embeddings_cosine_issue`, `embeddings_cosine_ask_part`, `embeddings_cosine_message_block`), and no meaning statement holds a comment or document arm, since a search at a past time finds those kinds by their words alone (`asOfSearchAtACut` in `../api/read_classes.go`).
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
   Remove `user_threads_dismissed` from the filtered Reply restore's allowed indexes in `replies_plan_test.go`.
   Remove the narrow dismissed index from that test's index-drop control.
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

A `meaning_vectors` partition's HNSW graph keeps the entry of every row version it was given until a VACUUM index pass removes it; deleting or replacing the table row does not.
The delete trigger's removal of a deleted source's copy (a soft-deleted comment or message removes its windows' source rows, and the trigger takes their copies from the partition the rows' `project_key` names), an owner repair's move, and a re-embed's replacement of an older vector each leave the old entry in the graph.
Once the planned index maintenance sets `vacuum_index_cleanup = off` on these partitions, an entry stays until the next rebuild of its graph.
PostgreSQL returns no dead row from the index scan, but the walk still visits each stale entry, and each takes one of the walk's candidate places.
A moved row also stays live in its old partition until repair.

Before a search arm that reads these graphs counts, ranks or re-ranks a graph hit, it must check the hit against its live table row: the row's owner's current `project_key` (`meaning_vectors_owner`) must be the walked partition's key, its source `embeddings` row must have `embedded_hash = content_hash`, and the arm's existing access and delete rules must admit it.
These checks bound only what the arm returns: no row the reader may not read comes back.
They do not stop a stale entry, such as a soft-deleted row's, a row moved to a project the reader cannot read, or a re-embedded row's older vector, from taking a candidate place in the walk and so changing which rows a reader sees and in what order.
A row hidden from a reader must change no count and no rank that reader sees.
So the arm must also keep walking past the entries its checks drop, so that a dropped entry takes no candidate place (pgvector's iterative index scan, `hnsw.iterative_scan`, with the checks inside the scan, is one way).
A test must prove it: with stale or hidden entries nearest the query, the reader's results equal those without them.
An arm that cannot meet this rule needs a person's ruling on the case first.
Whether the walk's path through those entries alone changes which readable rows it finds is for that test to show.

The default partition can hold multiple projects and has no HNSW index; a search routed there must use an exact project-filtered scan.

`select progress_at from meaning_vectors_fill;` answers when the fill last moved: a resume that measures the database's load over a past hour reads it to tell whether that hour holds the fill's own batches.
`progress_at` records changes of the row alone, not the partitions' first graph builds that run once the fill is done, or that a pause lets finish.

A fill batch planned against the old partition map can meet an attach of its destination partition and fail with SQLSTATE `23514`, naming the default partition's constraint.
The batch rolls back without advancing its cursor; the fill logs `dispatch: meaning vector fill failed` and retries after a jittered 60–66 seconds.
A recurring `23514` can have another cause and needs investigation.

The owner repair relies on the convention that the Dispatch login writes vectors; an operator's manual vector write under another login is not waited for.

To run the first fill:

1. Read `select done, paused, requires_backup, backup_ref, kind, id from meaning_vectors_fill;`.

2. Take a backup after the deployment, and note its identifier and time.
   Before resuming the production fill, confirm that the shared index maintenance planned for these partitions is in place; Dispatch logs no line that shows it.

3. Record the backup and start the fill in one statement: `update meaning_vectors_fill set backup_ref = '<backup identifier and time>', paused = false;`.
   The table refuses an unpause when it requires a backup and no backup is recorded.

4. Watch the `dispatch: meaning vector fill is running` log, replication lag and free storage.
   To pause the paced fill and each partition's first index build, run `update meaning_vectors_fill set paused = true;`.
   A batch stops at its next boundary; a sent concurrent index build runs to completion.
   Set `paused = false` to resume.
   The partition and owner-repair passes still run while paused.

Once a partition's graph exists, every vector copied into it is also a graph insert inside the statement that writes its source, which holds the source rows' locks until it commits.
The embedding queue therefore commits at most three rows per statement (`embedqueue.commitChunkRows`).
On the CI Postgres image, with a partition of 149,057 random vectors and its graph (400 MB) built as `meaning_vectors_indexes.go` builds it, on a loaded host, a statement of 96 rows took 26.5 s (median, 276 ms a vector) and one of three rows took 0.85 s (median; p90 0.91 s; one of 160 took 2.02 s).
Nothing in the code bounds a statement's time.
The production-count prototype measured 59 ms a vector on the INFRA graph, about 0.18 s for three.
Before any graph exists, the 32 statements of a batch of 96 took 1.02 s in all against 0.84 s for one statement.

Dispatch builds each partition's first graph only; it runs no graph rebuild or index-cleanup tuning.
The meaning arm must not read the graphs before a rebuilder exists.

Do not ship the meaning arm until the embeddings cleanup, 104 GiB database tier and startup prewarming are in place.
Its pull request must demonstrate that the cold path meets the search bound, or keep the meaning half answering by keyword when that path would exceed it.
In the one-graph measurement, two fully cold meaning-arm queries took 59.2 and 21.8 seconds after a preceding query hit its 60-second statement timeout; warm runs alone do not establish the bound.

