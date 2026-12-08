# Dispatch store

**Name a new migration for the UTC instant it was created.**
Use `migrations/<UTC timestamp>_<name>.up.sql` and `migrations/<same timestamp>_<name>.census.sql`, with the timestamp in `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`).
Every numbered file keeps the number it merged with, and the numbered series closed at `0161_delivery_run_warnings.up.sql`, recorded in `migrationid`.
`TestMigrationSetTakesNumbersThenTimestamps` uses `migrationid.Check` to require each number through that file once, refuse higher numbered versions, and require a real UTC instant for every timestamp.
Two open pull requests that take the next number can collide without a Git conflict, whereas timestamps from distinct instants sort separately.
Give each migration's own `.up.sql` a header comment that describes it, as `0129_document_edit_notices.up.sql` does, and do not copy that description into another document.
This README sits beside the embedded directory because that directory admits only migration files and their companions.

Boot applies each embedded forward migration that `schema_migrations` lacks in numeric version order (`migrateThrough` in `store.go`).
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

`TestEveryMigrationFileIsEmbedded` checks the files on disk against the `all:` embedding, and `TestTheEmbeddedMigrationsPassEveryCheckLoadMakes` runs `pgmigrate.Load` on the embedded set.
The [package documentation of `internal/pgmigrate`](../../pgmigrate/doc.go) describes the loaders, version identities and verbatim refusals, retry and lock rules, and migration execution modes.
`laneDatabase` in `cmd/dispatch/twobuild_harness_test.go` and the browser harness in `packages/dispatch/e2e/harness-listeners.ts` put the previous release first on an empty database before migrating it forward.
`TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration` checks that order for an intentional edit with a replaces line, and its control checks that the earlier build refuses the applied edit on a database the newer build migrated from empty.

After migrations succeed, `cmd/dispatch/extension_log.go`'s `logExtensionVersions` logs `dispatch: pg_textsearch` with the default version (`offered`) and the installed version (`installed`), or `none` for an absent version.
Dispatch does not install the extension; a failed catalog read logs a warning and does not stop startup.

**A table past the census limit still takes a new index.**
`pgmigrate.CensusTableLimit` is 1 GiB of `pg_total_relation_size`, and the census refuses an ordinary migration that touches a table above it, unless every statement of it that touches the table is a bounded write: an insert of at most `pgmigrate.BoundedWriteRows` (1,000) literal rows, or an update of at most that many rows by their primary key (the [pre-deploy census guide](../../../../../docs/site/src/content/docs/dispatch/server/pre-deploy-census.md)), which is how a later migration seeds rows into `graph_tuples` or `graph_nodes`.
The concurrent mode is the way through: `pgmigrate/census.go`'s `ConcurrentIndex` flag exempts a marked build from the size limit by name, so a log that has grown past the limit is indexed by a migration whose whole body is one statement, in the shape `20261102233630_embeddings_window_owner.up.sql` uses:
a first line of exactly `-- pgmigrate:non-transactional`, then one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, non-unique and named.
`graph_tuples` and `graph_nodes` are unpartitioned for that reason, and a later index on either uses that mode.
The headers of [`20261116172615`](migrations/20261116172615_graph_nodes_proposed_index.up.sql) and [`20261122230407`](migrations/20261122230407_graph_nodes_interaction_live_index.up.sql) describe their targets and by-hand rollback scripts.
A UNIQUE build is refused, so a unique key on a table that size needs a stop-the-world migration instead.
A marked `DROP INDEX CONCURRENTLY IF EXISTS` needs no flag: the census exempts a `drop index` with `RESTRICT` as catalog-only work, which reads no row.
The census voids both exemptions, a marked build's and a catalog-only migration's such as a marked drop's, in three cases (`runsCode` in `pgmigrate/census.go`; the [pre-deploy census guide](../../../../../docs/site/src/content/docs/dispatch/server/pre-deploy-census.md) gives the statements of the second case):

- for every pending migration, while the database holds an enabled event trigger on `ddl_command_start`, `ddl_command_end` or `sql_drop` whose tags are unset or name one of the tags `ddlEventTriggersQuery` reads (`pgmigrate/exempt.go`);

- for every pending migration after one with a statement that creates or alters an event trigger, or that the census cannot rule out doing so: a DO block, a CALL, a statement of an extension or of any other kind off the census's list, or a statement that names a relation of `pg_catalog` or a relation whose rules read one (`takesLaterExemptions` in `pgmigrate/exempt_first_pass.go`);

- for every pending migration after one that does not parse in the census's Postgres 17 grammar, since the census cannot see whether it creates or alters an event trigger.

**A migration must leave the release before it able to read and write the schema.**
The app Deployment in `envoy-infra:gcp:Dispatch` rolls above one replica (`minDispatchReplicas` in `infra/gcp/dispatch.go`) unless `replaceUnderHold` selects `Recreate` in `infra/gcp/dispatch_kube.go`.
During a roll the new build migrates at boot while the previous build is still serving, and the previous build's queries also run against the new schema if that build is restarted for a compatible rollback.
Boot leaves versions it has no file for alone and supplies no compatibility shim (`migrateThrough` and `pgmigrate.Reconcile`).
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

Split a change that cannot be made this way across releases that can; do not add stop-the-world exceptions.
See the headers of migrations [`0113`](migrations/0113_repo_projects_default_and_issue_repo.up.sql), [`0117`](migrations/0117_architecture_sources_per_repo.up.sql) and [`20261111210103`](migrations/20261111210103_projects_default_assignee_not_null.up.sql) for the stop-the-world upgrade requirements when crossing them.

Run the pre-deploy `envoy-dispatch census` (`census` in `cmd/dispatch/census.go`, backed by `store.Census`) before any migration of the release applies, including a stop-the-world crossing.
If the census refuses, do not start the deployment.
Run it with the same login and connection options as the runner, using the same deployment `DATABASE_URL` Secret.
The census reports lock holders, relation sizes and counts of rows a migration would rewrite or refuse, not whether the previous build's queries work on the new schema.
The author must check that compatibility; the `twobuild` tests in `cmd/dispatch` boot and exercise the previous release on the migrated schema.
During a roll the old build's connections may still hold locks that the new build needs, so `pgmigrate.LockTimeout` can fail a boot that would succeed against an idle database after `Recreate` stopped the old pods.
The wait for a concurrent build or its leftover drop instead uses `pgmigrate.IndexBuildLockTimeout`, which allows for long-running serving queries such as those bounded by `api.SearchStatementBound`.
A series of waits and retries can still outlast the app's startup probe in `infra/gcp/dispatch_kube.go`, so the kubelet can restart the pod before migration finishes.

The same two-build rule applies to request bodies and routes, query values, socket frames, response members, stored documents, NATS stream and consumer settings and subjects, messages, and settings.

Runs of the command bar are [interaction nodes](../../../../../docs/site/src/content/docs/dispatch/server/answering-a-question.md) with `going_requests` and `going_events` projections.
The [backfill guide](../../../../../docs/site/src/content/docs/dispatch/server/backfills.md) describes their recovery across releases; each expanding migration describes its own schema and rollback in its header.
**Messages:** envelope and payload members are additive, and every consumer ignores a member it does not know;
a consumer ignores an event type or `kind` it does not know, and acks it;
a member or a kind is removed only after no running build reads it.
The decoders that make this true are the listener's (`cmd/listener/delivery.go`), the session plugins' (`packages/envoy-client/src/delivery.ts`, `renderInbound`), the Legion daemon's (`packages/daemon/internal/intake/decode.go`) and the delivery intakes' (`internal/dispatch/delivery/intake.go` and `jobs.go`).

[Two builds at once](../../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once) has the rule for each surface.

**Exclude credential columns from the read-only database login before deployment.**
When a migration adds a column holding a credential or its hash, name it in the pull request to whoever maintains the deployment's exclusion list.
Get the column on that list before the release reaches production, since a deployment's read-only login may otherwise read it as soon as the table or column exists.

See [migration `20261130131125`](migrations/20261130131125_pull_request_texts.up.sql) and its [census](migrations/20261130131125_pull_request_texts.census.sql) for the database encoding and collation requirements.

**A read at a past time binds each statement to the cut.**
Package `internal/dispatch/asof` reads Dispatch as it stood at a past time, the cut.
A route that answers `as_of` runs its present statements under a context that carries the cut (`asof.WithCut`).
Under such a context `Pool` binds each statement before it sends it (`asof.Bind`): a statement of `Query`, `QueryRow`, `Exec` or `SendBatch`, and each statement of a transaction that `Begin` or `BeginTx` opens and of its savepoints.
`Bind` puts the shadow of each shadowed table that the statement names in front of the statement, as a `WITH <table> AS NOT MATERIALIZED (…)` member of the same name.
PostgreSQL resolves the table's name to that member before the table, so the statement reads the table as it stood at the cut.
So a read at a cut runs the filters, the joins, the order and the pages of the read at the present.
A shadow answers the columns of its table at the cut (`asof.ShadowedTables`, `TestEveryShadowAnswersEveryColumnOfItsTable`).
It reads `events`, the append-only tables, `post_body_history`, `schema_migrations`, and the present rows of `issues`, `issue_links`, `issue_components`, `priority_tuples`, `projects`, `project_rank_orders`, `asks`, `comments`, `messages`, `comment_deliveries`, `message_deliveries` and `artifacts`.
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
A table that a read at a cut reads with no shadow is in `asof.MachineryTables`, the state of Dispatch's own machinery read as it is now, or in `asof.CutReadTables`, read under a predicate of its own that holds the read to the cut, each with its reason.

**Twelve indexes on `events` serve the reads at a cut.**
`events` is larger than the 1 GiB that a migration may touch (`pgmigrate.CensusTableLimit`), so each index is a migration of its own, marked `-- pgmigrate:non-transactional`.
Each holds one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, which the census exempts from its size limit, and a `.census.sql` of `select 0`.
The build takes `SHARE UPDATE EXCLUSIVE` on `events`, which no ordinary read or write of `events` waits on.
Each header names the read that it serves and the size of the index on a copy of production's event log; the headers of `events_issue_parent` and `events_issue_blocked_by` give instead the size and the build time of the index on the database `cmd/dispatch-seed` writes at `--scale 1`, since neither was measured on production.
The predicate of each partial index that serves a shadow matches the shadow's list of types because the planner uses a partial index only when the read's condition implies its predicate.
`asof.TestEachEventIndexNamesTheTypesItsShadowReads` compares the type list of each index whose predicate is `type in (…)` or `type not in (…)` with its shadow's list.
`events_created_at` has no predicate, and the predicates of `events_artifact_renamed` and `events_repo_project` each name one type.
`asof.TestTheShadowsUseTheirIndexes` checks that each of the twelve indexes appears in the plan of the read it serves.
A build that fails leaves an invalid index, which the planner does not use, and the next boot drops it and builds it again.
Reads at a cut stay correct until then, and slower.

- `20261120004315_events_issue_state`, `(issue_key, seq desc) include (created_at)` over `asof.IssueStateTypes`: the newest state of each issue at the cut (the `issues` shadow).

- `20261205233000_events_issue_parent`, `((payload->>'parent'), created_at)` over `asof.IssueStateTypes`, where the payload names a parent: the issues whose state events at or before the cut name a parent (`asof.IssuesNamingParent`), which `api`'s children read (`issueChildrenStatementAtCut`) and the children count of the issue's own row (`issueProgressLateralAtCut`) take before they build any issue's state.
  The `issues` shadow takes `parent_key` from a payload, so PostgreSQL pushes no filter on it into the shadow, and without these candidates such a read builds the state of every issue.
  Its predicate also holds `payload->>'parent' is not null`, which the read's `=` on the same expression proves, and which keeps the events of every root issue out of the index.

- `20261205233001_events_issue_blocked_by`, GIN on `((payload->'blocked_by') jsonb_path_ops)` with `fastupdate` off, over `asof.IssueStateTypes` and nothing else: the issues whose state events name a target in `blocked_by` (`asof.IssuesNamingBlocker`), which `api`'s read of the issues an issue blocks (`issueBlocksStatementAtCut`) takes before it builds any issue's state.
  The `issue_links` shadow takes `target_key` from a payload, so no filter on it reaches the shadow either.
  The read's type test proves the predicate, so the read tests the payload by its containment test alone, and the bitmap heap scan's recheck of each match reads the payload once; a clause on the payload in the predicate, which the read would have to repeat, is rechecked too, and two such clauses read a payload out of its row three times for each match (the migration's comment gives the measurement).
  The predicate keeps no event out for its payload, so each state event whose `blocked_by` is JSON null or `[]` adds one entry, under a key no read of a target uses.
  A GIN index has no order by time, so the read takes every state event that names the target and drops those after the cut by `created_at`.

- `20261120004316_events_ask_state`, `((payload->>'id'), id desc) include (created_at)` over `asof.AskStateTypes`: the newest state of each ask at the cut (the `asks` shadow), and each read at the cut built on `asof.AskEventsAtCut`: an ask's edits and answers (`api`'s `askEventsSource`), the asks' opening event ids (`events`' `openedEventIDsQuery`), a copied ask's history (`docs`' `copiedAskHistoryStatement`) and a session's answers (`sessionanswers`' `cutAnswerEvents`).
  Its predicate also holds `created_at is not null`, which each of its reads implies by comparing `created_at` with `'-infinity'` (`asof.askEvents`), a test every event passes, and a present read of an ask's events does not, so no present read takes it in place of `events_ask_payload_id` (the migration's comment gives the measurement).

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

- `20261120140008_events_project_setting`, `(project_key, seq desc) include (created_at)` over the project setting types: the default assignee and the gated steps of a project at the cut (the `projects` shadow).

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
Two concurrent partial indexes serve those anti-joins, each with a `select 0` census:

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
A row holds the item's project, issue, author, written time and the node that `refs.VisibleEnd` reads, its text as the functions of its kind's `search` column make it, its vector, and a name field (an issue's key and title as `SearchNameOfIssue` joins them, or a document's name and slug with the name's extension left out as `SearchNameOfDocument` joins them, in the words `SearchNameWords` makes); it holds no issue status, no issue `updated_at` and no visibility.
A row's vector is the vector today's arm of its kind matches, copied as it stands: an issue's, a comment's, an ask's and a message's is the item's own `search` column, and a document's is its `document_search` vector, so a document's name and slug are in its text and its name and not in its vector.
A trigger on `issues`, `artifacts`, `document_search`, `comments`, `asks` and `messages` writes at most one queue row inside the person's transaction, and nothing else; a message with no issue, which no arm searches, writes none.
The worker's batch (`Store.DrainSearchItemsQueue`) takes the oldest queue rows, reads each item's current row from the live tables, and writes the row, or deletes it where no arm searches the item any more.
The fill (`Store.FillSearchItems`) walks the five kinds in key order in committed batches, resumes from the cursor in `search_items_fill`, and records the fill done with `completed_at` after the message kind.
The migration records the fill done itself on a database that holds no searchable item.
Both writers take one transaction-scoped advisory lock before they read, so a row written from an older read never lands over one written from a newer read.
A fill batch reads at most `SearchItemsFillBatch` items: a pass starts at one item and each kind at one item again, and the size doubles after a batch that held that lock under half of `SearchItemsFillBatchTarget` and scales down by the target over the time held after a batch past it, since a worker batch waits behind the fill batch that holds it.
Nothing in this release reads the table: a later release builds its indexes on the filled table.
