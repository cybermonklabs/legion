# Dispatch store

`migrations/` holds every `<version>_<name>.up.sql` boot applies in version order.
`<version>` is one of the numbers the set grew up with, each of whose files keeps the number it landed with, and for every migration added since the UTC moment its author created it, `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`):
two pull requests open at once cannot both claim one timestamp, while both would claim the next number.
This file sits beside that directory rather than in it because the directory is embedded with `all:`, and both readers of it, `pgmigrate.LoadBuilt` at boot and `pgmigrate.Load` in the store's tests, refuse a set holding a file named anything but `<version>_<name>.up.sql` or `.down.sql`, which would refuse every boot.

Boot applies every version `schema_migrations` lacks, in version order, so a fresh database applies the whole set in that order, and a migration that merges below one a database has already applied still runs there, once.
A deployed database applies a migration when the release carrying it deploys:
if T2's release deploys before T1 merges, that database applies T2 then T1 while a fresh one applies T1 then T2.
So a migration must not depend on its order relative to one written in a concurrent pull request, another branch open at the same time;
one that needs another's effect is written after that one has merged.
`max(version)`, the `schema_version` `/healthz` reports, is the highest version applied, not proof that every version below it is applied, which is why the auto-deployer's rollback guard compares the whole set of recorded versions.

`TestTheAddedAndMergedMigrationsAgreeInBothOrders` (`apply_order_test.go`) holds each pull request to the order rule above in CI.
It reads the base the run's tree lands onto (`DISPATCH_MIGRATION_BASE` where set, else the change base `LEGION_BASE_SHA` that CI's test legs pass and hold in their checkout, `.github/scripts/with-legion-base.sh`) and the head (`DISPATCH_MIGRATION_HEAD` where set, else the checkout's `HEAD`), logs both commits, and pairs each migration the head adds with each migration of the base above it.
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

An unmarked migration and its version record commit in one transaction.
A file whose first line is exactly `-- pgmigrate:non-transactional` must hold one statement: one non-unique `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, or one `DROP INDEX CONCURRENTLY IF EXISTS` of one index with `RESTRICT`, the default.
It runs outside a transaction under the same migration key's session-level advisory lock through its separate version insert.
At apply time the runner reads the statement with this repository's scanner of Postgres's SQL (`pgmigrate.scanConcurrentIndex`), not with libpg_query, whose WebAssembly module costs about 1.7 s of CPU and 220 MiB of heap to compile in a process.
For a build the scanner reads its head, index name and table; a drop runs as written and needs no name fields.
`pgmigrate.Load` reads the whole statement with libpg_query in the store's tests, and tests hold the two readings equal on every marked migration of the set and on crafted builds and drops.
An unmarked migration waits at most five seconds for each lock (`pgmigrate.LockTimeout`), and a marked one at most five minutes (`pgmigrate.IndexBuildLockTimeout`); both modes share the lock diagnostics.
Every wait for that key polls `pg_try_advisory_lock` with nothing open between two tries, because a blocking wait deadlocks with the concurrent index build that holds the key.
For a build, the concurrent mode drops an INVALID index of the migration's own name on its own table and builds it again, refuses an index of that name on another table with an explicit `DROP INDEX CONCURRENTLY` recovery command, and refuses a relation of that name that is no index by name, to be renamed or removed, instead of recording a skipped, incomplete build as success.
A drop needs neither step: its `IF EXISTS` makes a repeat drop nothing, and the next attempt finishes a drop that failed after Postgres had marked the index INVALID.
A plain `drop index` takes ACCESS EXCLUSIVE on the table, and every new read of the table queues behind its wait for that lock; the concurrent drop takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write waits on, so a drop of an index on a table every request reads is written this way (`20261207080201_drop_issues_in_flight.up.sql`).

The runner tries either mode again after a lock timeout while the run's three-minute retry budget (`pgmigrate.LockTimeoutRetryBudget`) holds the next pause.
Each unmarked migration also runs under a transaction-local `statement_timeout` of five minutes (`pgmigrate.MigrationStatementTimeout`).
A migration can change that bound with its own `SET LOCAL statement_timeout`.
A statement that runs past it fails the migration as a statement timeout, which the runner does not try again.
The runner sets no statement timeout for a concurrent index build or drop.
CI lints each added `<version>_<name>.up.sql` under a `migrations` directory of `packages/envoy`, outside `testdata`, with Squawk.
`.github/scripts/squawk-migrations.sh` selects the files against the edited-migrations check's base, excluding existing migrations and `.down.sql` files.
It uses the migration's first-line marker to select the transaction mode, and `.squawk.toml` holds its rules and disabled-rule reasons.
A finding fails CI, and so does an added migration whose name holds a control character, which the script refuses before Squawk runs, since Squawk's report prints each name raw.
There is no pre-deploy migration census.
`.census.sql` companions are refused.

`schema_migrations` records, beside each applied migration's version, an identity, a file's name (`name`) and the sha256 of its whole text (`checksum`), and the sha256 of the text the runner applied (`applied_checksum`); the runner adds the columns to a table an earlier runner made.
The identity is the one the file's first replaces line names, the version's first file, or the file's own where it has none (`pgmigrate.Migration.RecordedIdentity`).
Before it applies anything, under the migration key, the runner judges every recorded row against this build's file of its version (`pgmigrate.Reconcile`), and it judges them all again before each migration it applies, since it gives the key back in between and another process may have recorded a version.
A row whose name is null, as every row an earlier runner wrote, is filled and never refused, and each fill is logged.
A row whose identity is the file's own or one its `-- replaces: <name> sha256:<hex>` lines name, and whose applied text, where it records one, is the file's own text or one its lines name, passes and is left as it is, so the release that recorded it still boots.
A version with no file is left as it is.
Any other row refuses the boot, and nothing applies:
a database that ran another branch's or an earlier commit's migration, or an edit of one, is reset (dropped, created empty and migrated by the server), and a file edited or renamed on purpose gets the replaces line the refusal names, after the ones it has.
`../../../cmd/dispatch/README.md` ("A recorded version under another file") has the refusal word for word.
The pre-merge check holds a landed migration, a forward migration the base commit holds, to more than that: its statements, token for token as Postgres reads them, and its `-- pgmigrate:` directive lines, byte for byte on the same lines, never change, also with a replaces line (`pgmigrate.StatementRule`, the step "Check that no landed migration changes a statement and none is edited without its replaces line" of `envoy-go-build`).
So the replaces line a refusal names is for an edit of a comment or of the space between tokens alone that leaves every directive line as it is, on the same line; a change of behaviour is a new migration.

Each `<version>_<name>.down.sql` is a script an operator runs by hand, and no runner applies it.
`TestEveryDownFileRestoresTheSchemaBeforeItsUp` (`down_files_test.go`) applies each one right after its up file on a fresh database and requires the schema that stood before the up file; it holds the scripts it ran to the `*.down.sql` files of `migrations/`, so a new down file is tested with no change to the test.

**A cold migration of the whole set stays under 20 s.**
Leg 1 of `envoy-go-race`'s store unit, on `ubuntu-24.04-arm`, builds `cmd/coldmigration` with `-race`, times `Store.Migrate` of an empty database through the whole set on the leg's own Postgres before its tests, prints the time and the binary's `go version -m`, and fails above 20 s; the delivery target is at most 12 s, and the store's tests build their templates from such a migration in that same unit.
Past the bound, a baseline schema replaces a prefix of the set only when each deployed database records each version of the prefix with the identity the set's file is or names, read from that database's `schema_migrations`, and a test on a real dump of a database the pre-baseline set migrated shows that it upgrades onto the baseline with no migration applied twice and with a fresh database's schema.

**An index on a large table can be built concurrently.**
The concurrent mode avoids holding off the table's ordinary writes during a build.
Use a first line of exactly `-- pgmigrate:non-transactional`, then one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, non-unique and named, in the shape `20261102233630_embeddings_window_owner.up.sql` uses.
`20261116172615_graph_nodes_proposed_index` builds a partial index of the nodes at `proposed`, and `20261122230407_graph_nodes_interaction_live_index` builds a partial index of the interaction nodes of source `going_requests` that are not gone, which the sweep reads for runs past the hour whose row is gone.
Each has a `.down.sql`, the `DROP INDEX CONCURRENTLY` an operator runs by hand outside a transaction; nothing depends on any of these indexes, so rolling back past one is an image rollback alone.
The loader refuses a UNIQUE build in the concurrent mode.

**A migration must leave the release before it able to read and write the schema.**
A Dispatch release rolls, so the old build and the new build run against this schema at once, and nothing at boot refuses a schema newer than the binary knows.
A change is therefore expand-then-contract across two releases:
the expanding migration adds, with a default or a backfill, and the release that ships it writes both shapes, while the migration that drops, renames or narrows ships no earlier than the next release, once no running build reads the old shape.
No migration is an exception:
a change that cannot be written that way is split into releases that can, so no release stops every server process.
The node and tuple store's migrations of lenses and runs of the command bar expand alone:
`20261123174710_lens_catalogue` and `20261123174720_lens_catalogue_further_kinds` write type nodes and catalogue nodes with their tuples, `20261122230406_interaction_source` writes the interaction type's `source` attribute node with its tuples the same way, `20261116081010_block_pointer_targets_present` and `20261117042519_block_moved_to_lens` restate a function that answers every call the release before makes as it did, and `20261126050002_graph_edges_asks_and_store_class` and `20261126050007_graph_edges_store_class_last`, the view's last restatement, restate `graph_edges` with every arm the release before reads.
No migration writes a run's node: `envoy-dispatch backfill-graph-store` does that work in batches while the service runs.
So `envoy-dispatch backfill-graph-store` writes the interaction node and `frame` values of each run recorded before this release, row by row, once the roll that brings it is done.
During a roll the release before records a run with no node, appends its frames with no `frame` value and no lock on the node, and deletes a run's rows an hour old, leaving its node live.
This release keeps a run readable for one hour too; then its sweep states the run's node gone and removes its rows, and the node, its words and its frames stay in the store (`api/going.go`'s `sweepGoingRequests`), and it states gone the node of a run the release before deleted.
The sweep deletes no row of `graph_nodes` or `graph_tuples`.
A frame of this release takes the run's interaction node row `for no key update` before the run's `going_requests` row, so frames of one run queue at the node; a run with none gets its node from its row first, under that row, and no frame waits on a node's row while it holds the run's (`api/going.go`'s `lockGoingRun`).
The `going_events_terminal` index and the frame's `on conflict do nothing` settle a frame both releases write at one sequence, and `backfill-graph-store` mends what the release before wrote.
The same rule holds for everything else the two builds share (request bodies and routes, query values, socket frames, response members, stored documents, NATS stream and consumer settings and subjects, messages, and settings), and the two-build test checks it (`go test -tags twobuild ./cmd/dispatch`).
**Messages:** envelope and payload members are additive, and every consumer ignores a member it does not know;
a consumer ignores an event type or `kind` it does not know, and acks it;
a member or a kind is removed only after no running build reads it.
The decoders that make this true are the listener's (`cmd/listener/delivery.go`), the session plugins' (`packages/envoy-client/src/delivery.ts`, `renderInbound`), the Legion daemon's (`packages/daemon/internal/intake/decode.go`) and the delivery intakes' (`internal/dispatch/delivery/intake.go` and `jobs.go`).

`../../../cmd/dispatch/README.md` has the rule for each surface ("Two builds at once") and for migrations with their examples ("Database migrations"), the naming and the identifiers a set is refused for, and the migration lint and timeouts.

**Copied approvals retain the review's carried version.**
Migration `20261210180602_asks_fill_approved_carries_version` fills a missing `approval.approved.carries_version` from the one matching approved review.
It backfills existing requests and fills older builds' later writes, without overwriting an explicit member or rewriting events.
The Database migrations section of `../../../cmd/dispatch/README.md` describes the match, refusals, locks and rollback.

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
It pauses while an answers read that its process serves takes longer than 800 ms (`../../../cmd/dispatch/README.md`, "Background loops").
No migration writes a row of either table, except migration `20261202072449`, whose volatile default on `search_text_versions_fill.token` rewrites the one cursor row to give it a token.

Migration `20261202072449_search_text_versions_spec` lets a replaced issue version store its spec's vector once.
An issue version's vector is its key and title at weight A and its spec version's text at weight C, and the spec version's own vector is already stored in `artifact_versions.search`, the row (`av`) that the version names by `spec_artifact_id` and `spec_version`.
The fill writes every version whole and marks none, so an issue's latest version is always whole and unmarked.
The fill's spec vector pass (`textversions`' `specvectors.go`) narrows each issue version that a later version of the same issue has replaced, where its vector equals `ts_filter(search, '{a}') || setweight(av.search, 'C')` byte for byte: it stores `ts_filter(search, '{a}') || strip(av.search)` in its place, the key and the title with their positions and the spec's lexemes without them, which the GIN index still holds.
`search_text_versions_spec` holds the marks, one row for each issue version the pass examined, keyed by the issue's key and the version's `event_seq` (`id`, `event_seq`), with no foreign key.
A mark is `'version'` for a narrowed row, with the bytes of the `av.search` it was compared with (`spec_vector_bytes`), and `'row'` for a row the pass keeps whole: one whose vector does not recompose, whose spec vector holds no lexeme or is too large to compare, or that names no spec version or one with no markdown.
The pass writes a narrowed row and its mark in one statement, and the restore writes the row whole again and deletes its mark in one statement, so a read in any snapshot sees an issue row whole and unmarked, whole and marked `'row'`, or narrowed and marked `'version'`.
The migration also creates `server_process_keyword_spec_vectors`, one row per process keyed by its instance, instead of adding a column to `server_processes`, so it takes no lock on that table (`../../../cmd/dispatch/README.md`, "Database migrations" and "Two builds at once").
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
A row holds the item's project, issue, author, written time and the node that `refs.VisibleEnd` reads, its text as the functions of its kind's `search` column make it, its vector, and a name field (an issue's key and title as `SearchNameOfIssue` joins them, or a document's name and slug with the name's extension left out as `SearchNameOfDocument` joins them, in the words `SearchNameWords` makes); it holds no issue status, no issue `updated_at` and no visibility.
A row's vector is the vector today's arm of its kind matches, copied as it stands: an issue's, a comment's, an ask's and a message's is the item's own `search` column, and a document's is its `document_search` vector, so a document's name and slug are in its text and its name and not in its vector.
A trigger on `issues`, `artifacts`, `document_search`, `comments`, `asks` and `messages` writes at most one queue row inside the person's transaction, and nothing else; a message with no issue, which no arm searches, writes none.
The worker's batch (`Store.DrainSearchItemsQueue`) takes the oldest queue rows, reads each item's current row from the live tables, and writes the row, or deletes it where no arm searches the item any more.
The fill (`Store.FillSearchItems`) walks the five kinds in key order in committed batches, resumes from the cursor in `search_items_fill`, and records the fill done with `completed_at` after the message kind.
The migration records the fill done itself on a database that holds no searchable item.
Both writers take one transaction-scoped advisory lock before they read, so a row written from an older read never lands over one written from a newer read.
A fill batch reads at most `SearchItemsFillBatch` items: a pass starts at one item and each kind at one item again, and the size doubles after a batch that held that lock under half of `SearchItemsFillBatchTarget` and scales down by the target over the time held after a batch past it, since a worker batch waits behind the fill batch that holds it.
A search of the present reads the table through its bm25, GIN and btree indexes (`../api/search_bm25.go`), refuses with `503 SEARCH_ITEMS_NOT_FILLED` until the fill is recorded done, and reads around any of those indexes still being built; [the server README's Search section](../../../cmd/dispatch/README.md#search) says how it reads them and what it answers meanwhile.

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
A build that Postgres ends in a deadlock with a maintenance rebuild (`pgmigrate.DeadlockWithMaintenanceError`) is tried again, after the migration runner's pauses and within its retry budget (`pgmigrate.Locking.RetryMaintenanceDeadlocks`), so its lock watch then cancels the rebuild; any other failed build, a lock timeout among them, is not.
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
A watch that gets none within 5 seconds counts that reading as failed and tries again at its next, and the build goes on.
`pgmigrate` restores the session settings of a concurrent build or drop that fails, of every search index build, and of every build or drop under a nonzero `pgmigrate.Locking.Deadline` (only a test sets one) with the caller's cancellation removed, under `diagnosisCleanupTimeout` (1 s) or that deadline, and Dispatch's `closeAndDrop` closes the connection under `pgmigrate.LockTimeout`.
Only a migration that succeeds with the zero `Deadline`, as in every deployment, restores them with no timer, on the boot's context, as the version record after it does, so a slow restore delays the start instead of failing a migration that applied.

A build holds `SHARE UPDATE EXCLUSIVE` on `search_items`, which no read or write waits on and which holds up an autovacuum, an `ANALYZE` and DDL of the table.

For a test, `DISPATCH_TEST_SEARCH_INDEX_BACKGROUND=1` has the boot read the table as past the limit and `DISPATCH_TEST_SEARCH_INDEX_RETRY` shortens the task's minute, both only under `DISPATCH_TEST_HOOKS=1`; the configuration reference describes both settings.
Open's template of `storetest` and the store package's own head template are built with the indexes, so every database a Go test clones from them holds them, and `dispatch-seed` builds them on its empty database before it seeds, unless `--no-migrate` leaves the schema and its indexes to its caller.
The local database script refuses a server with `pg_textsearch.compress_segments` on.

**The bm25 indexes' configuration.**
The index builder resolves `search_items_bm25_config()` into a schema-qualified literal for each build of a bm25 index, and only the builder does; the reloption must continue to name the index's metapage configuration.
After changing the parser, configuration or dictionaries, rebuild the BM25 indexes.
Migration 20261217064910 dropped `search_items_bm25_counts`, the word counts of each long text, and the fill that wrote them: the read that was to score from them never shipped, so every write of a long item paid to tokenize its text for a table nobody read.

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
- No index on `search_items` is `INVALID`: pg_repack refuses such a table. Let `api.RunSearchIndexBuild` finish its build, or drop the leftover.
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
A write that hides an owner from the readers of its project leaves the owner's copies in that project's partition until the owner repair removes them, and their graph entries until the index upkeep's next rebuild of the graph leaves them out.
Those writes are an owner's project change, a document that stops being one or is marked deleted (a mark only a release before this one writes: this release's document delete removes the artifact row, a hard delete), a comment's or a message's soft delete, and a hard delete of an issue, a document, a comment, a message or an ask.
Repair normally runs on the next minute's maintenance pass after older transactions end, but a backlog or busy source can delay it, and a moved owner's new project misses its vectors in the meantime.
A repair of this release copies at most 100 of the owner's windows a call (`meaning_vectors_repair_owner_batch`, migration `20261215200438`) and keeps its queue row until a call copies the rest, so an owner of thousands of windows moved into a partition with a graph is repaired over several transactions, each within the repair's 5-second statement bound, where one call over all of them could run past the bound on every pass and never finish; `TestALargeOwnersRepairFinishesInBatches` repairs a comment of 3,100 windows that way.
A call that leaves windows to copy moves its repair behind the repairs queued after it (`order_at`, the queue's order), so a large owner does not take every pass's budget until it is done (`TestALargeRepairGoesBehindTheRepairsQueuedAfterIt`); `seen_at` keeps the first observation, so the wait for older transactions and the stall warning below still date the repair from then (`TestALargeRepairKeepsItsFirstObservation`).
`meaning_vectors_repair_owner(text, text)` still copies every window of the owner in one call: the release before this one calls it during a rolling deploy, or after a rollback that keeps this schema, and its worker deletes the queue row after each call, whatever was copied (`TestTheReleaseBeforesRepairCallStillCopiesALargeOwnerWhole`).
A search of the present reads the table for its document and comment arms ("The search arm and its residency precondition", below).

A partition's HNSW graph keeps the entry of every row version it was given until a VACUUM index pass or a rebuild of the graph removes it; deleting or replacing the table row does not.
The delete trigger's removal of a deleted source's copy (a soft-deleted comment or message removes its windows' source rows, and the trigger takes their copies from the partition the rows' `project_key` names), an owner repair's move, and a re-embed's replacement of an older vector each leave the old entry in the graph.
The server's index upkeep sets `vacuum_index_cleanup = off` on each partition that `DISPATCH_INDEX_UPKEEP_TABLES` names once it has rebuilt the partition's graph, so an entry then stays until the partition's next cycle, which rebuilds the graph and then runs one vacuum with index cleanup, or until a rebuild for a want (`docs/site/src/content/docs/dispatch/running-dispatch.md`, "Index upkeep").
PostgreSQL returns no dead row from the index scan, but the walk still visits each such entry, and a dense crowd of them nearer the query than the readable windows ends pgvector's walk before it reaches those windows at all, as near-duplicate vectors exhaust a graph (`searchMeaningScan`'s comment in `api/search.go`).
A moved row also stays live in its old partition until repair.
In a world of a handful of readable windows beside 3,100 deleted near-duplicate copies nearer the query, a walk forced through the graph returned no row under `relaxed_order` and under `strict_order`, with `hnsw.max_scan_tuples` up to 1,000,000, `hnsw.scan_mem_multiplier` at 100 or `hnsw.ef_search` at 1,000, and after a VACUUM it returned the readable windows: the graph's own reach among near-duplicates, which the planner does not meet in a partition that small, since it reads the rows without the graph (below).
The final review's probe showed the effect: with `hnsw.ef_search = 10` and the iterative scan off, a walk returned 10 rows, then 0 once the 10 nearest rows were deleted, and 10 again after VACUUM.
So rows outside a reader's access can change a search's answer for as long as the graph holds them, live or dead, once enough of them lie near one query.
Each hidden copy near a query takes one of the walk's 20,000 visits (`hnsw.max_scan_tuples`) before the walk reaches the readable windows, so the loss follows an absolute count of copies near one query, not a share of the partition.
Measured with this statement and its access checks on the production-shaped seeded corpus's INFRA partition (149,057 windows), with K copies of one hidden owner each nearer the query than every readable window, live or deleted and not vacuumed alike: top-100 recall held at 1.000 up to 16,000 copies, was 0.999 at 17,000, and collapsed at 19,000; the document walk's top 3,000, which the visit cap already holds to 0.65 with no copy, was 0.618 at 1,491 copies (decision record [meaning-arm-threshold-t.md](dispatch://INFRA-8556/artifact/meaning-arm-threshold-t-md)).
So a hide takes a partition's graph out of search only once the copies hidden in it since a build of its graph last passed them, summed over every hidden owner, reach `store.MeaningVectorHiddenCopiesCap`, 2,000; below it, the walk's live-row re-check keeps every hidden copy out of every answer, and the entries go at the upkeep's next routine rebuild.

So each of those writes marks its project's partition dirty in its own transaction (migration `20261215200438`, `meaning_vectors_dirty`), under its own transaction id, which is also the `queued_xid` of every owner repair it queues, with `copies`, the count of the hidden owner's copies in that partition at the write: an issue's own and those of its comments, messages and asks, a document's own and, when it moves or goes, those of the comments and asks of no issue's project it carries, and a post's own.
The write reads the count in its own transaction through the owner index (`meaning_vectors_owner_idx`, in `meaning_vectors_hidden_copies`, whose custom plan prunes to the one partition), under no row lock, so no owner write waits for it.
A copy another transaction commits after the count is not counted: the sync writes none for an owner its partition's readers cannot read, so only a fill or a sync already in flight adds one, and the cap's margin below the first loss (2,000 against 17,000) covers it.
The repair marks again each partition it deletes a copy from, under the repair's transaction id, with `copies` 0, since the hide counted them.
A row whose count is unknown carries null and keeps its partition out of search however few copies the other rows count: migration `20261216122529`'s rows, which cover the dead entries of copies deleted before it, and any row a path writes that does not count.
A dirty row's `xid` is its top-level transaction's id (`pg_current_xact_id()`), and so is a repair's `queued_xid`; the pass does not rely on either alone, since xids are not taken in commit order and a copy deleted inside a subtransaction would carry a newer subtransaction id than its dirty row (no caller deletes one inside a savepoint today): it requires the index upkeep's horizon past the xmax of the snapshot it marked the dirty rows in, which is past every transaction that committed before that mark.
The embeddings triggers that delete a copy, `meaning_vectors_sync` (when a new vector or a moved label finds the owner hidden) and the statement triggers of a windows delete and of a cleared vector, write no dirty row, and need none.
A copy they delete whose owner is hidden is one the hiding write queued a repair for, in the transaction that wrote its dirty row; they run in a write to the owner's embeddings rows, which holds those rows' lock from before it reads the owner until it commits, and the deleted copy's own row lock.
The repair locks the same embeddings rows `for share nowait` and deletes the owner's copies, so it meets both locks (55P03, within its 100 ms `lock_timeout` for the copy) and stays queued, and it also waits for older transactions of the dispatch login: it cannot sweep while the write is in flight.
The pass marks no row of the partition until that sweep, so it marks the dirty rows after the write commits, and the mark is past it; a copy deleted in the hiding transaction itself shares that transaction's dirty row.
`TestACopyDeleteInFlightKeepsItsOwnersRepairUnswept` holds this for each of the three triggers, written as the dispatch login and as another login.
A write that starts after the sweep finds no copy of the owner in any partition, so it deletes none, and the sync writes none for an owner the partition's readers cannot read: it leaves no dead graph entry for an older snapshot to keep, and nothing to mark (`TestAWriteAfterTheSweepDeletesNoCopyOfAHiddenOwner`, each trigger, with another login's snapshot from before the write open).
An `embeddings` row inserted already carrying a vector by another login, which only operator SQL does, has no row lock for the repair to meet, and lies outside this.
A move of an artifact that is no document on either side also queues the repairs of the comments and asks it owns, which `meaning_vectors_artifact_changed`, following documents alone, does not.
A search walks no partition of a project whose dirty rows, as its snapshot sees them, hold an uncounted row or count `store.MeaningVectorHiddenCopiesCap` copies or more: until the index upkeep has rebuilt the partition's graph past enough of those rows' transactions and a prewarm pass has read it ("The search arm and its residency precondition", below), the project's documents and comments are ranked as before the arms.
Below the cap it walks the partition, the hidden owners' copies, live or deleted and their entries dead, among its entries, and the walk's live-row re-check keeps each out of every answer and every count (`api.TestAHiddenOwnersNearestCopyIsInNoAnswerBelowTheCap`).
A search whose snapshot predates the write sees neither the write nor its dirty row, and walks the partition as it stood before both.
Migration `20261216122529`, after `20261215200438`, deletes every copy whose owner is not, as it is now, of its partition's project, and marks dirty every partition that has a graph when it runs, under its own transaction id and with no count: a graph built before it may hold the dead entries of a hidden owner's copies that an earlier repair deleted, which no dirty row covers and nothing counted.
A graph whose build is still running or failed and left it invalid counts as a graph, since a build that began before the migration's delete indexes the copies it deletes; a partition with no graph gets no row, since its first graph is built after the delete and indexes only the rows live then (`TestTheMigrationMarksEveryPartitionThatHasAGraph`).
It runs in a transaction of its own that creates no trigger and alters no table, so its delete, which reads every row of `meaning_vectors`, holds no lock a read or write of the owner tables waits for, where the trigger creations of `20261215200438` hold SHARE ROW EXCLUSIVE on each to the end of theirs (`TestTheStaleCopyDeleteHoldsNoLockAWriterWaitsFor`).
It does hold the row lock of each stale copy it deletes until it commits, so a write whose trigger deletes one of those same copies waits for the migration, up to about 90 s at production's size.
Over 1,010,147 synthetic copies the migration took 21.3 and 21.4 s, 21.1 to 21.2 µs a copy, on the loaded dev box (load average 760 to 1,000 on 288 CPUs): about 90 s at 4.25 million windows, under the runner's 5-minute statement bound.
The search arm also checks each graph hit against its live rows inside its walk, before the walk's limit counts it: the owner's current project must be the walked partition's key, the owner must not be deleted (a document must not be marked deleted), the source `embeddings` row must exist with `embedded_hash = content_hash` under the query embedder's model, and the arm's existing access and visibility rules must admit it.
The walk is an iterative index scan (`hnsw.iterative_scan = relaxed_order`), so a hit the checks drop takes none of the walk's 3,000 places, and the walk reads on past it, within pgvector's `hnsw.max_scan_tuples` of 20,000 visited entries.
That check is the access rule of a partition walked below the cap, and the defence for a write the dirty rows miss, such as one made with the triggers disabled, and for a text change, which hides no owner: its copy stays walked, and left out, until its new vector replaces it.
A re-embed's replacement of an older vector also leaves the old entry dead in the graph until a VACUUM with index cleanup or a rebuild of the graph; it hides no owner, and recall@100 after 182,000 replacements on the production-shaped seeded corpus of 2026-12-09 was 0.9849 mean and 0.9395 at the fifth percentile.
The index upkeep (INFRA-8789) sets `vacuum_index_cleanup = off` on these partitions, so an autovacuum then leaves every dead entry until the upkeep's next rebuild of the graph.
`api.TestAHideAtTheCapTakesItsGraphOutOfSearchUntilARebuildPassesIt` holds the cap's lifecycle with 3,100 copies of a hidden owner nearer the query than any readable window: right after the write the search answers what a server with no residency answers, every field but its time and its record's id; a search whose snapshot predates the write answers as before it; with another login's transaction in flight from before the write through the repair and the pass, the pass leaves the partition dirty and the search keeps that answer; and after the pass that runs once no such transaction is open, a walk forced through the rebuilt graph answers exactly what a scan that reads no graph answers.
Its walks are forced through the graph (`enable_sort = off`), for the reason above: the planner reads a partition that small without the graph and answered the exact answer at every phase, and forced through the graph the 3,100 near-duplicate copies end the walk before the readable windows at every walk setting tried.
The document walk of the production-shaped INFRA partition already ends at the 20,000 visits, with about 2,300 documents kept.

The default partition can hold multiple projects and has no HNSW index; the search arm never walks it, and a project whose rows are there keeps the meaning half it had before the arm.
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
The prewarm pass's own transactions are not counted: its partition and rows prewarms and its marks of dirty rows run under the application name `dispatch-maintenance:meaning-vector-pass` (`store.MeaningVectorPassApplicationName`), and none of them writes an embeddings row or a copy, while a prewarm of a large partition runs for minutes and would hold every repair observed after it began (`TestThePassesOwnSessionsHoldNoRepair`).
No maintenance backend is counted: every session whose application name begins with `dispatch-maintenance:` (`store.MaintenanceApplicationPrefix`), the pass's, the freeze's, the index upkeep's rebuilds, a server-side index build and a leftover's drop, writes no embeddings row or copy; an operator who gives such a name to a session that writes vectors steps outside this, as with a vector write under another login.
A backend running a command PostgreSQL refuses inside a transaction block is not counted either, found by what it runs, with its parallel workers: a `VACUUM` (`pg_stat_progress_vacuum`), and a `CREATE INDEX CONCURRENTLY` or `REINDEX CONCURRENTLY` (`pg_stat_progress_create_index`).
Its transaction is the command's own and writes no embeddings row or copy, while a freeze `VACUUM` or a concurrent rebuild of a graph runs for minutes to hours and would hold every repair observed after it began; the stall warning names none of them (`TestVacuumsAndConcurrentIndexBuildsHoldNoRepair`).
A plain `CREATE INDEX` or `REINDEX` is counted, since it can run in a transaction that wrote rows.
A command still waiting for its table's lock has not begun its progress report, so it is counted for that wait, which the command's `lock_timeout` bounds where it sets one.
A login needs neither superuser, which Cloud SQL's Dispatch login is not, nor `pg_read_all_stats` to read the command and the parallel workers of its own backends in these views, as it reads their `xact_start`.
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
   Before resuming the production fill, run `kubectl -n dispatch exec deploy/dispatch -c envoy-dispatch -- envoy-dispatch database-gauge`: it prints a reading.
   The server log since the deploy holds no `dispatch: database gauge failing` line and no `dispatch: index upkeep has no gauge; it starts no rebuild` line.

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

The server's index upkeep rebuilds the graph of each partition that `DISPATCH_INDEX_UPKEEP_TABLES` names when it falls due, then runs one vacuum with index cleanup of the partition; a partition's first graph is not due for being new.
A partition the setting does not name keeps autovacuum's ordinary index pass and gets no clean horizon, so a deployment that runs the meaning arm names the partitions (`public.meaning_vectors_p_*`).
The meaning arm reads `store.IndexUpkeepCleanHorizon`, beside its own first build's horizon, to settle a partition's dirty rows, and asks for the partition's rebuild with `store.WantIndexUpkeep` only once the copies hidden in it since a build last passed them reach `store.MeaningVectorHiddenCopiesCap` ("The search arm and its residency precondition", below); it runs no vacuum of a partition.
The builder logs partitions awaiting their first indexes and warns when the default partition contains rows.
Neither the fill nor initial index builds block server startup.

Do not ship the meaning arm until the embeddings cleanup, 104 GiB database tier and startup prewarming are in place.
Its pull request must demonstrate that the cold path meets the search bound, or keep the meaning half answering by keyword when that path would exceed it.
In the one-graph measurement, two fully cold meaning-arm queries took 59.2 and 21.8 seconds after a preceding query hit its 60-second statement timeout; warm runs alone do not establish the bound.
The startup prewarm and the cold path it gives are in "The search arm and its residency precondition", below.

### The search arm and its residency precondition

The document and comment meaning arms of a search of the present (`api/search_meaning_vectors.go`) walk the HNSW graphs of the partitions of the projects the search reads, ordered by `embedding_prefix <=>` the query's first 1,024 dimensions and merged across partitions, 3,000 windows deep, with the owner, access, current-project, source-hash, model and filter tests inside the walk.
They keep the 1,000 of those windows nearest by each window's full `halfvec(1536)` in the partition, so the re-rank reads no vector from `embeddings`.
The issue, ask and message arms are unchanged.
A search's record and access-log line name the shape followed by `+vectors` when its statement ran the arms.

Both arms walk the partition's one graph of every window kind, so a document walk passes over the other kinds' entries: on the production-shaped INFRA partition (synthetic vectors) it visited about 21,000 entries to keep 2,324 documents, stopping at pgvector's `hnsw.max_scan_tuples` of 20,000 before it reached its depth of 3,000.
A graph of each kind alone (a partial index on `kind`) walked 3,000 for 3,000 kept, in 108 ms against 175, at the same recall, but its build carries a predicate, so PostgreSQL no longer marks it safe and every other concurrent index build in the database would wait for it (`TestMeaningVectorIndexBuildLetsOtherConcurrentBuildsFinish`).
So the graph stays one of every kind, and its recall was measured as the other kinds grow.
On copies of INFRA's windows grown with synthetic windows of the same kinds (each an existing vector with noise, at cosine 0.9 to it), 20 queries, recall@100 of the walk and re-rank against an exact sort of the kind:

| Windows | Documents kept, mean (min) | Entries visited, mean | Document recall@100 mean / p5 | Comment recall@100 mean / p5 |
|---|---|---:|---|---|
| INFRA as it is (149,057) | 2,324 (2,036) | 20,977 | 1.0000 / 1.0000 | 1.0000 / 1.0000 |
| other kinds 2x (280,874) | 1,512 (1,109) | 21,339 | 1.0000 / 1.0000 | 1.0000 / 1.0000 |
| other kinds 4x (544,508) | 1,029 (688) | 22,164 | 1.0000 / 1.0000 | 1.0000 / 1.0000 |
| other kinds 4x, documents 2x (561,748) | 1,670 (1,238) | 23,226 | 1.0000 / 1.0000 | 1.0000 / 1.0000 |

The walk keeps fewer documents as the other kinds grow, but the nearest 100 come first, so recall held at 4x, above the 0.939 fifth percentile #9277 accepted at a depth of 3,000.
The instrument can read a fall: with `hnsw.max_scan_tuples` cut to 1,500, the walk kept about 340 documents and document recall fell to a p5 of 0.97 on INFRA as it is and 0.96 at 4x.
These vectors are synthetic and nearly orthogonal to each other (cosine about 0.016 between two windows); real windows that share a document's topic would crowd its walk more, so the curve is to be measured again on real embeddings before the other kinds grow past 4x.

A fully cold walk of the largest partition took 59 seconds on the production-shaped seeded corpus of 2026-12-09, four times the statement's 15-second bound.
So the arms walk a project's graph only where the serving process holds it warm:

- At start, and every minute after, each process with an embedder reads every named partition whose `<partition>_hnsw` index is valid, ready and live into shared buffers with `pg_prewarm`: the partition's heap, its TOAST table and that table's index, then the graph, smallest partition first.
  It then reads every row a search with the arms reads beside it: for each document and comment window, the window's source `embeddings` row, the owner's comment or artifact, the owner's issue, its document's search row, its `graph_nodes` row and the `graph_nodes` row of each block the window covers, each through the index a walk probes (the read runs with hash and merge joins off), and the owner item's `search_items` row and a document's artifact by its text key, which the page's count and visibility reads take.
  It reads those rows 2,000 windows a statement, each in a transaction of its own, so no pass holds a snapshot for minutes: the owner repair waits for every transaction older than its move, and vacuum keeps every row version a snapshot may still read.
  A pass reads the partitions no record names first and the recorded ones after them, at most every 10 minutes, so an evicted page comes back; a pass that begins that refresh starts the next 10 minutes, whatever stays cold.
  A pass is bounded at 10 minutes, its cleans included, each of which reads and writes a few rows.
  It logs `dispatch: prewarming meaning vector partitions` with the partitions and bytes it reads, and `dispatch: prewarmed meaning vector partitions; a search walks their graphs` with the projects warmed, those left cold, the blocks and windows read and how long it took.
- Once both reads of a partition finish, the pass records it in `meaning_vectors_residency` (migration `20261215174226`), by the partition's and the graph's OIDs and current files (`pg_relation_filenode`), under the epoch of the server's current start (`meaning_vectors_residency_epochs`), which the pass reads, or makes, before it reads anything.
  Both tables are unlogged, so crash recovery truncates them as it empties shared buffers: a backend's crash restarts every server process without a new `pg_postmaster_start_time()`, so the start time alone does not tell a crash.
  A clean restart keeps their rows and leaves an epoch whose start no longer matches, and the next pass replaces it.
  The record is written only where the pass's epoch still stands and both files are still the ones it read, so a crash or a rebuild during the pass records nothing.
- A search reads that record, and the dirty rows of its projects, in its own transaction (`internal/dispatch/api/search_meaning_vectors.go`, `meaningVectorProjects`), and walks only the graphs the record names by their current files under the current epoch, of projects whose dirty rows count copies, all of them, summing to less than `store.MeaningVectorHiddenCopiesCap`.
  A graph rebuilt since its prewarm (`REINDEX CONCURRENTLY` gives it another OID; a plain `REINDEX`, a `VACUUM FULL` or a `CLUSTER` another file), one dropped or made invalid, every graph after a crash or a restart, and the graph of a project whose dirty rows reach the cap or hold an uncounted row drop out until a pass reads them again.
  The search reads only what the walk turns on (`store.ReadWalkableMeaningVectorProjects`), the pass the whole record of each partition (`store.ReadMeaningVectorIndexes`); both test the rule in one SQL fragment (`meaningVectorInSearchSQL`).
  Before that read it plans a statement over those projects' partitions, which takes `ACCESS SHARE` on each partition and on each of its indexes to the search's end, so a `REINDEX`, a `VACUUM FULL` or a `CLUSTER` started after the read waits for the search rather than give the partition or the graph a new file between the read and the statement that walks it; the read's own `pg_relation_size` calls hold their locks only for the call.
  No lock a search can take holds off `REINDEX CONCURRENTLY`: its swap waits only for transactions whose snapshot predates its validation, and on PostgreSQL 18.6 it swapped a new graph in under a search that began after that validation and held those locks, and the search's walk then planned over the new graph.
  So the statement that walks reads again, once it is planned, whether the catalog names the graphs and files the search's repeatable-read snapshot named (`meaningVectorGraphsGate`); where a swap landed, no vector arm walks, and the own-window legs read the windows of every project's candidates, as the statement of before the arms does, though the search's record still names `+vectors`.
  On a test database of 22 projects in a local PostgreSQL 18.6 container (medians of 200 warm runs), the planned statement took 0.23 ms for one project and 0.91 ms for 22, round trip included, and the check 0.05 ms of one project's statement, whose median moved from 62.2 to 62.5 ms.
- A pass settles a partition's dirty rows once no owner repair queued by the transaction of one of them is unswept: a repair is swept (`swept_at`) once its first call has deleted the owner's copies that no longer belong where they stand, so a partition an owner left waits for that call alone, not for the later calls that copy the owner into its new partition, nor for any other project's repair.
  While one is unswept, the pass leaves the rows for a later pass; a partition below the cap stays walked meanwhile, and one at or above it stays out of search.
  The deleted copies' entries stay in the partition's graph until a VACUUM with index cleanup removes them or a rebuild of the graph leaves them out, and the index upkeep (INFRA-8789, `internal/dispatch/indexupkeep`) is the server's one owner of both on these partitions: it sets `vacuum_index_cleanup = off` on them and rebuilds each graph in its cycle, so a VACUUM of a partition whose cleanup is off repairs every dead entry since its last cleanup, re-embeds' among them, which took 2,656 s after 2,000 re-embedded rows on a 1.69M-row copy of a meaning-vector graph, with no bound a pass could wait on.
  So the pass runs no VACUUM of a partition: it settles the rows by the upkeep's own record (`store.CleanMeaningVectorPartition`).
  The first pass that finds the repairs swept sets each dirty row's `clean_after` to the xmax of its own snapshot, past every transaction that committed before it: a newer write that committed a copy's delete before an older hide committed its dirty row, or a delete in a statement after the one that found its owner readable, is below it too.
  A row keeps its mark, so a later pass, another process or a restart compares with the same one; the partition's mark is its rows' newest.
  The upkeep's horizon for a partition (`store.IndexUpkeepCleanHorizon`) is the oldest of the snapshot xmins its last rebuild of each graph began at, read on the upkeep's own connection just before it sends `REINDEX INDEX CONCURRENTLY`: a copy deleted by a transaction below it is in no graph of the partition, and there is none until each graph has been rebuilt once.
  The store's first build of a partition's graph (`BuildMeaningVectorIndexes`) gives a horizon of its own: the snapshot xmin its build connection reads just before its `CREATE INDEX CONCURRENTLY`, which it records once the graph is valid in `meaning_vectors_graph_builds` (migration `20261215200438`, the store's table, not the upkeep's) with the graph's OID and file node.
  It reads the xmin inside each try that `pgmigrate.Locking.RetryMaintenanceDeadlocks` runs, so a try run again after a deadlock with a maintenance rebuild records its own, not the first try's (`TestAFirstBuildTriedAgainAfterADeadlockRecordsItsLastTrysHorizon`).
  A concurrent build indexes the rows live in a snapshot it takes after that read, so the graph holds no entry of a copy whose delete committed before it.
  The clean takes the newer of the two horizons, each only while it names the graph as it stands: a graph the upkeep has rebuilt, or one rewritten in place (a plain `REINDEX`, another file node), no longer matches the first build's record (`TestAFirstBuildBegunAfterTheMarkCleansThePartition`).
  The pass reads only partitions with a graph, so to have a first build cover the rows written before it, each pass also marks every unmarked row of a partition with no valid graph yet, once no repair its own transaction queued is unswept (`store.MarkGraphlessMeaningVectorDirtyRows`, `TestTheGraphlessMarkWaitsForItsRowsRepairsAndLeavesGraphedPartitions`, `api.TestAPassMarksAGraphlessPartitionsRowsSoItsFirstBuildCoversThem`); a build begun once no transaction older than such a mark runs passes it, and the partition is walked from its first read.
  A VACUUM gives no horizon, though its report names a removable cutoff: a VACUUM that does not freeze leaves a page it cannot lock for cleanup unpruned (`lazy_scan_noprune`), and that page's dead copies keep their graph entries.
  Each pass deletes every row whose mark the horizon has reached, by the ids its read named: a dirty row committed since the pass read the table stays, whatever its id, since identity values are not taken in commit order.
  So the rows that stand are the hides since a build last passed them, and the cap counts those alone.
  Below the cap, the pass asks for no rebuild: the rows wait for the upkeep's own next rebuild of the graph, and the graph stays walked.
  At or above it, the partition is accepted once the horizon reaches its mark, read and recorded as above.
  Until then, once the oldest transaction still running (`pg_snapshot_xmin`) is at or past the mark, the pass asks the upkeep to rebuild the partition's graphs (`store.WantIndexUpkeep`, a row of its own in `index_upkeep_wants` each call, so the pass's transaction holds no lock a write waits on), which the upkeep does under its key, its guards and its pause, never interrupting a statement it runs: after any cycle cleanup it owes, and before its cycle's next rebuild, taking wants and the cycle's rebuilds in turn so neither starves; only a rebuild whose horizon is above the asking transaction's xid serves the want, so a rebuild already running when the pass asked does not, and the one that does starts at a snapshot xmin at or past the mark, and so cleans the partition.
  It asks once for each mark, and no more: where the partition already has a want at or past the mark, the rebuild that serves that want cleans the partition, so a later pass adds none (`TestAPassAsksForOneRebuildWhileItsRebuildRuns`).
  A want is a row for each asking transaction, and the upkeep deletes only the wants below the horizon it recorded, so a want made while that rebuild ran would outlive it and cost a second rebuild of the same graph, over half an hour of CPU on a partition the size of INFRA's, and the minute pass would make one on every pass.
  For the same reason a clean that finds the partition clean deletes the partition's remaining wants: this pass is the only caller that wants these partitions, so a want it does not need is one nothing needs, and this also covers the upkeep's own routine rebuild cleaning the partition before a want of ours was served.
  While a transaction older than the mark runs, of any login, the pass asks for no rebuild, which could not clean the partition, and leaves it held: such a transaction holds a transaction ID, as a write in flight does, and may still delete a copy after a rebuild's snapshot, and it keeps `pg_snapshot_xmin`, and so the horizon a rebuild would record, below the mark. A read-only snapshot takes no ID and holds neither: a rebuild builds from its own MVCC snapshot, so a copy whose delete committed before it is in no graph it makes, whatever read-only snapshots stay open (`TestAnOutOfSearchPartitionIsHeldThenWantedThenCleanedAtItsHorizon`, with its read-only control).
  Where the horizon passed some of an out-of-search partition's rows but not its mark, the pass deletes those and asks for no rebuild: the next pass counts the copies the rest hide (`dispatch: a rebuild of a meaning vector partition's graph passed some of the hidden copies that took it out of search`).
  A partition no index upkeep owns has no rebuild and no horizon but its first build's: once rows past that horizon reach the cap it stays out of search, and the pass warns of it once a process.
  A repair queued before migration `20261215200438` carries no `queued_xid`, so every dirty partition waits on it until it is swept.
  Such repairs exist only in the queue at the upgrade, and the first maintenance passes after it run them, each a batch of at most 100 windows.
  One stays queued only while its owner's source rows stay locked, which a writer holds for its own short transaction, while an older transaction of the dispatch login or a prepared transaction stays open, which already stalls every repair behind it, or while its own work keeps failing.
  A repair whose work fails with an error other than 55P03, such as 57014 from its 5-second statement bound, stays queued and is skipped for the rest of the pass, as a busy one is, so the repairs behind it go on; its failure is logged (`dispatch: a meaning vector owner repair failed`), and as a warning once it was queued more than 10 minutes ago (`dispatch: a meaning vector owner repair queued over 10 minutes ago still fails`).
  So a repair that never succeeds keeps its rows standing, and out of search the partitions whose rows reach the cap, and says so; below the cap the walk's live-row re-check keeps the hidden owner out of every answer meanwhile.
  A pass that leaves a partition out of search logs why, at INFO, since a pass meets these about once a minute for each partition and process: `dispatch: a meaning vector partition out of search is not clean yet` (a transaction older than its mark is open) or `dispatch: a meaning vector partition out of search waits for the rebuild of its graph it asked the index upkeep for`, each with the partition's hidden copies and whether a row is uncounted.
  A partition still held 10 minutes, the owner repair's stall bound, after the write that took it out of search (its newest dirty row's `marked_at`; an older row may have stood below the cap for days) is warned of instead (`dispatch: a meaning vector partition out of search is still not clean 10 minutes after the write that took it out`), as is one whose want has waited over 14 hours (`dispatch: a meaning vector partition out of search has waited over 14 hours for the rebuild it asked the index upkeep for`), counted from that want's own `wanted_at`: a wanted rebuild goes before the upkeep's other work but waits for the statement it was running and for the cleanup a due cycle owes, and the decision record's own worst legitimate wait, an `embeddings` cycle of 3.2 to 8.1 h at production's inferred factor and then the partition's rebuild, is about 11 h, so a longer wait is an upkeep that is paused, refused by a guard or failing.
  A clean that fails is warned of (`dispatch: cleaning a meaning vector partition out of search failed; it stays out of search and a later pass cleans it`), and so is a settle of a walked partition's rows that fails (`dispatch: settling the dirty rows of a walked meaning vector partition failed`); the graph keeps its state either way.
  The dirty table is logged, so a dirty row and its mark outlive a restart, where the residency record does not.
- A project whose graph is missing, not warm or out of search keeps the meaning half it had before the arms: its documents and comments are ranked by their keyword arms and the meaning of their own windows.
  In a walked project, a document or comment its keyword arm keeps that the walk cannot find - an owner moved in whose repair has not yet copied it into the partition, or one whose every window the reader may see changed text since it was embedded - keeps that meaning of its own windows, and one the walk can find takes its meaning from the walk alone (`searchOwnWindowLegs`).
  A search none of whose projects is walkable runs the statement of before the arms unchanged, with no degraded mark, as that statement answered before.

The precondition is that shared buffers hold every named partition, heap, TOAST and graph, and the rows the prewarm reads beside them, with the rest of the working set.
On the production-shaped seeded corpus of 2026-12-09 (350,809 windows, 22 named partitions) the partitions took 2,963 MB of shared buffers and the rows another 2,725 MB (`search_items` 748, `embeddings` and its key 755, `comments` 686, `graph_nodes` and its key 428, the rest 108).
After a restart with the corpus's files evicted from the page cache, a pass read both in 1 min 59 s to 2 min 5 s over 7 restarts on 16 guaranteed vCPU, and in 3 to 4 minutes on a loaded host.
The partitions are read in sequence and the rows by index probes, one random page a probe, so a pass's time grows with the rows' pages as much as with the partitions' bytes.
Production's estimated 4.25 million windows extrapolate to about 12 times as much, about 68 GB and about 30 minutes, so there the startup pass reads about a third within its bound and the next two passes the rest, cold partitions first.
Read an upper bound of both before the fill is resumed, and compare it with shared buffers: `select pg_size_pretty((select sum(pg_total_relation_size(inhrelid)) from pg_inherits where inhparent = 'meaning_vectors'::regclass) + (select sum(pg_relation_size(t) + pg_relation_size(i.indexrelid)) from unnest(array['embeddings', 'search_items', 'comments', 'artifacts', 'issues', 'document_search', 'graph_nodes']::regclass[]) t join pg_index i on i.indrelid = t and i.indisprimary)), current_setting('shared_buffers');`
The second term counts those tables' whole heaps and primary keys, where the prewarm reads only the pages of the document and comment windows' rows: on the production-shaped seeded corpus of 2026-12-09 it read 8,189 MB for the 2,725 MB the prewarm held.
Where shared buffers are too small, a prewarm evicts the pages it read before, and a walk can read from disk within the bound.

So a write that hides an owner takes its project's arms off only where the copies hidden since a build last passed them, its own among them, reach `store.MeaningVectorHiddenCopiesCap`, or one of those writes left its row uncounted.
Then the arms are off from its commit until the owner's repair has swept its copies (the next minute's maintenance pass once older transactions of the dispatch login end), the next prewarm pass has marked its dirty row and asked the index upkeep for a rebuild (within a minute, once no transaction older than the mark runs), the upkeep has finished the statement it was running and then rebuilt the partition's graph, and a pass has read the rebuilt partition and recorded it (within a minute, about 5 s to read).
Writes whose dirty rows are marked before that rebuild begins are cleaned by it; a write marked after it began waits for the next rebuild, which the pass asks for once the first has ended and its horizon has not reached the new mark.
A transaction of any login that took its ID before the mark and is still open holds the window open until it ends; a read-only snapshot does not.
That window is at most about 2 minutes, plus the upkeep's running statement, plus one rebuild of the graph: for INFRA, the corpus's largest partition, a graph at m 48, ef_construction 400 of about 1.7M windows in production, whose `REINDEX INDEX CONCURRENTLY` at 1,707,929 rows took 2,043.5 to 2,094.8 s over four runs on 8 CPUs (the decision record above).
Production's hiding writes over the 7 days to 2026-12-15 20:28:30Z, read through `legion-dispatch-read@` on release v37.0.0, which writes no document mark: INFRA 18 (17 comments and a message) in 13 of its hours, LINUX 13 in 11, BET 14 in 4, OSSV, SMOKE and SANDBOX 3 each, and VLX 1.
Each hides a post's few windows, so INFRA's arms go off at those writes only once the copies they hide since a build last passed them reach 2,000; below that the upkeep's routine rebuild of the graph passes them, and a smaller partition rebuilds in seconds.

`pg_prewarm` ships with PostgreSQL but is not a trusted extension.
A pass creates it where it is missing, which Cloud SQL's `dispatch` login, a member of `cloudsqlsuperuser`, may do.
Where the login may not, the pass logs `dispatch: meaning vector partitions cannot be prewarmed` once, no graph is warm, and every search runs the statement of before the arms; a superuser's `create extension pg_prewarm;` in the Dispatch database turns them on at the next pass.

Before the prewarm read the rows, the first search after a restart read them from disk: 20 INFRA queries took 9.4 s on average and up to 17.7 s, past the 15-second bound.
With them read, the walks of the first search after a restart read 2 blocks from disk.
On 16 guaranteed vCPU (CPU request equal to its limit, on an AMD EPYC 9B45 node at load average 1.0 to 1.7, a `select 1` round trip of 0.008 to 0.010 ms at the median), with the corpus's files evicted from the page cache before each restart, 20 INFRA queries' first runs with the arms had a p95 of 1.22 to 1.25 s and a maximum of 4.1 to 4.3 s over 5 restarts.
The maximum is each pass's first query, which pays the statement's own cold reads: the statement without the arms took 3.8 s on its first query and had a p95 of 0.78 to 0.79 s over 2 restarts.
Warm, the arms took 729 ms against 381 ms for INFRA and 1,131 ms against 604 ms for every project.
On the loaded dev box the same first runs had reached 15.1 s; that excess was the host's CPU contention, not cold pages: it does not appear on guaranteed CPU.
The embeddings cleanup and the 104 GiB tier remain preconditions of the release that turns the arms on in production.

