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

An unmarked migration and its version record commit in one transaction.
A file whose first line is exactly `-- pgmigrate:non-transactional` must hold one statement: one `CREATE INDEX CONCURRENTLY IF NOT EXISTS` or `CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS`, or one `DROP INDEX CONCURRENTLY IF EXISTS` of one index with `RESTRICT`, the default.
It runs outside a transaction under the same migration key's session-level advisory lock through its separate version insert.
At apply time the runner reads the statement with this repository's scanner of Postgres's SQL (`pgmigrate.scanConcurrentIndex`), not with libpg_query, whose WebAssembly module costs about 1.7 s of CPU and 220 MiB of heap to compile in a process.
For a build the scanner reads its head, index name and table, and whether it is unique; a drop runs as written and needs no name fields.
`pgmigrate.Load` reads the whole statement with libpg_query in the store's tests, and tests hold the two readings equal on every marked migration of the set and on crafted builds and drops.
An unmarked migration waits at most half a second for each lock (`MigrationLockTimeout`, the `Timeout` the runner gives its `pgmigrate.Locking`), its first lock two seconds (`pgmigrate.FirstLockTimeout`), and a marked one at most five minutes (`pgmigrate.IndexBuildLockTimeout`); both modes share the lock diagnostics.
Every wait for that key polls `pg_try_advisory_lock` with nothing open between two tries, because a blocking wait deadlocks with the concurrent index build that holds the key.
For a build, the concurrent mode drops an INVALID index of the migration's own name on its own table and builds it again, refuses an index of that name on another table with an explicit `DROP INDEX CONCURRENTLY` recovery command, and refuses a relation of that name that is no index by name, to be renamed or removed, instead of recording a skipped, incomplete build as success.
For a unique build it also refuses a valid index of that name on its own table that is not unique, with the same recovery command, since `IF NOT EXISTS` would skip over it and leave the table with no unique index of that name.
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
The store's tests build their templates from one cold migration, so each run of them pays its time before the tests that need the schema start: a change keeps it under 20 s, and the delivery target is at most 12 s.
No CI job times it.
To measure it, build `cmd/coldmigration` with `go build -race` and run it on a native arm64 machine, as CI's `ubuntu-24.04-arm` runners are, with `--bound 20s` and `--database-url` naming a Postgres server started with CI's service command line (`.github/scripts/postgres-service-settings.sh --command`).
It makes an empty database on that server, times `Store.Migrate` through the whole set, prints the time against the bound, drops the database, and exits 1 above the bound.
Under gVisor the same run takes about three times as long, so a time read there does not judge the bound.
Past the bound, a baseline schema replaces a prefix of the set only when each deployed database records each version of the prefix with the identity the set's file is or names, read from that database's `schema_migrations`, and a test on a real dump of a database the pre-baseline set migrated shows that it upgrades onto the baseline with no migration applied twice and with a fresh database's schema.

**An index on a large table can be built concurrently.**
The concurrent mode avoids holding off the table's ordinary writes during a build.
Use a first line of exactly `-- pgmigrate:non-transactional`, then one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, named, in the shape `20261102233630_embeddings_window_owner.up.sql` uses.
`20261116172615_graph_nodes_proposed_index` builds a partial index of the nodes at `proposed`, and `20261122230407_graph_nodes_interaction_live_index` builds a partial index of the interaction nodes of source `going_requests` that are not gone, which the sweep reads for runs past the hour whose row is gone.
`20261217112820_issues_rank_order` and `20261217112821_issues_project_rank_order` build the indexes of the one board order, `(rank, created_at, key collate "C")` and the same after `project_key`, which a page of `order=rank` or `sort=rank` reads in order instead of sorting every issue.
Each has a `.down.sql`, the `DROP INDEX CONCURRENTLY` an operator runs by hand outside a transaction; nothing depends on any of these indexes, so rolling back past one is an image rollback alone.

**A unique index on a large table is built concurrently too.**
`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS`, in a migration of its own with the same first line, takes `SHARE UPDATE EXCLUSIVE` on the table, which no ordinary read or write waits on, where a build inside a transaction takes `SHARE` and holds off every write for the whole build.
Beyond what any build can fail on, a unique build checks the rows against its key: where two rows share a key, Postgres fails the build with a unique violation (SQLSTATE 23505, `could not create unique index` where the rows were there before the build), the runner's error adds the key from Postgres's detail, the migration's version is not recorded, and the boot fails.
The failed build leaves an INVALID index of the migration's name, which no read uses and which the next attempt drops before it builds again, so each later boot fails the same way until the rows no longer share the key.
Postgres can go on refusing a write that repeats a key through that INVALID index (the `CREATE INDEX` documentation, "Building Indexes Concurrently"), so such a migration ships a `.down.sql` that drops its index with `DROP INDEX CONCURRENTLY IF EXISTS`, and when a release that failed so is rolled back, an operator runs it.

**A migration must leave the release before it able to read and write the schema.**
A Dispatch release rolls, so the old build and the new build run against this schema at once, and nothing at boot refuses a schema newer than the binary knows.
A change is therefore expand-then-contract across two releases:
the expanding migration adds, with a default or a backfill, and the release that ships it writes both shapes, while the migration that drops, renames or narrows ships no earlier than the next release, once no running build reads the old shape.
No migration is an exception:
a change that cannot be written that way is split into releases that can, so no release stops every server process.
The node and tuple store's migrations of lenses and runs of the command bar expand alone:
`20261123174710_lens_catalogue` and `20261123174720_lens_catalogue_further_kinds` write type nodes and catalogue nodes with their tuples, `20261122230406_interaction_source` writes the interaction type's `source` attribute node with its tuples the same way, `20261116081010_block_pointer_targets_present` and `20261117042519_block_moved_to_lens` restate a function that answers every call the release before makes as it did, and `20261126050002_graph_edges_asks_and_store_class`, `20261126050007_graph_edges_store_class_last` and `20261218043224_graph_edges_block_ref_probe_by_source`, the view's last restatement, restate `graph_edges` with every arm the release before reads, the last answering every row the one before it answered.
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
The worker's batch (`Store.DrainSearchItemsQueue`) reads the queue from its oldest row in chunks of 64 rows, at most `SearchItemsQueueBatch` rows in all, with the size of each item's text, which `octet_length` and `pg_column_size` read from each stored value's header without fetching it; it stops at the first item whose text would take the batch past `SearchItemsBatchBytes`, its first item whatever its size, so it sizes at most one chunk it does not write, takes the rows it read of the items it kept, reads each item's current row from the live tables, and writes the row, or deletes it where no arm searches the item any more; the rest wait for the next batch, which runs at once.
A batch's time follows the bytes of text it writes, not its count of items: with the bm25 indexes' compaction manual, a batch at the 250 KB budget, of long documents or of short comments, stayed under 1.5 s with every page it read charged at production's 0.687 ms, and one document of the largest size, which is a batch of its own, under 2.5 s (`SearchItemsBatchBytes` holds the figures).
The batch compacts no bm25 index: each compacts manually (migration `20261216004846`, and `searchIndexes`' build statements), so the insert that spills an index's memtable leaves a level-0 segment and runs no merge inside the batch's transaction.
The merges run apart, each `bm25_compact_step` a transaction of its own under a 4.5 s `statement_timeout` and a 100 ms `lock_timeout` (`Store.CompactBM25Step`, `BM25StepBounds`, `Store.ReadBM25Index`, driven by `api.RunBM25Compaction`), and an index whose merges stop finishing is rebuilt with `REINDEX INDEX CONCURRENTLY` through the search index build's key and session (`Store.RebuildSearchIndex`): at a debt of 8 once 24 hours have passed since its last rebuild, or of 48 once 6 hours have, by `search_index_rebuilds` (migration `20261216012128`); a cut-off rebuild's INVALID copies, `<index>_ccnew` and `<index>_ccold`, are dropped before the next rebuild of the index ([the server README's Background loops](../../../cmd/dispatch/README.md#background-loops)).
The fill (`Store.FillSearchItems`) walks the five kinds in key order in committed batches, resumes from the cursor in `search_items_fill`, and records the fill done with `completed_at` after the message kind.
The migration records the fill done itself on a database that holds no searchable item.
Both writers take one transaction-scoped advisory lock before they read, so a row written from an older read never lands over one written from a newer read.
A fill batch reads at most `SearchItemsFillBatch` items: a pass starts at one item and each kind at one item again, and the size doubles after a batch that held that lock under half of `SearchItemsFillBatchTarget` and scales down by the target over the time held after a batch past it, since a worker batch waits behind the fill batch that holds it.
A search of the present reads the table through its bm25, GIN and btree indexes (`../api/search_bm25.go`), refuses with `503 SEARCH_ITEMS_NOT_FILLED` until the fill is recorded done, and reads around any of those indexes still being built; [the server README's Search section](../../../cmd/dispatch/README.md#search) says how it reads them and what it answers meanwhile.

**The search indexes are built after the migrations, not by one.**
The eleven indexes a search of the present reads on `search_items`, the nine `bm25` indexes, the GIN index `search_items_search` and the btree index `search_items_kind_written_at`, and the three btrees the capped read of a search at a past time walks newest first, `search_text_versions_kind_started`, `search_text_versions_project_kind_started` and `document_search_created_at`, are a list in Go (`search_indexes.go`, `searchIndexes`), each with its table and its `create index concurrently if not exists` statement, and `store.BuildSearchIndexes` builds them.
`MissingSearchIndexes`, which a search of the present reads around, counts the eleven alone; `SearchIndexesReady`, which ends the background build, all fourteen; and the capped read takes its newest-first form only once `SearchIndexesBuilt` reads its three valid ([the server README's Search section](../../../cmd/dispatch/README.md#search)).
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
The list's order is the order a search of the present gets the indexes back in, cheapest first: the btree index of each kind's newest items, the three name indexes, the asks', the messages', the issues', the comments' and the documents' text indexes, the GIN index, and last the `bm25` index over every kind's text; the capped read's three btrees come after them, since no search of the present reads them.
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
A watch that gets none within 5 seconds counts that reading as failed and tries again at its next, and the build goes on.
`pgmigrate` restores the session settings of a concurrent build or drop that fails, of every search index build, and of every build or drop under a nonzero `pgmigrate.Locking.Deadline` (only a test sets one) with the caller's cancellation removed, under `diagnosisCleanupTimeout` (1 s) or that deadline, and Dispatch's `closeAndDrop` closes the connection under `pgmigrate.LockTimeout`.
Only a migration that succeeds with the zero `Deadline`, as in every deployment, restores them with no timer, on the boot's context, as the version record after it does, so a slow restore delays the start instead of failing a migration that applied.

A build holds `SHARE UPDATE EXCLUSIVE` on `search_items`, which no read or write waits on and which holds up an autovacuum, an `ANALYZE` and DDL of the table.

For a test, `DISPATCH_TEST_SEARCH_INDEX_BACKGROUND=1` has the boot read the table as past the limit and `DISPATCH_TEST_SEARCH_INDEX_RETRY` shortens the task's minute, both only under `DISPATCH_TEST_HOOKS=1`; the configuration reference describes both settings.
Open's template of `storetest` and the store package's own head template are built with the indexes, so every database a Go test clones from them holds them, and `dispatch-seed` builds them on its empty database before it seeds, unless `--no-migrate` leaves the schema and its indexes to its caller.
The local database script refuses a server with `pg_textsearch.compress_segments` on.

**The transaction observer reads a candidate on each side of 5 s.**
The transaction watch (`transaction_watch.go`) follows each connection's protocol, and the observer (`transaction_observer.go`) reads Postgres's view of a backend whose work is still open 4.5 s after it began (`firstLook`).
A read that finds a transaction not yet proven long makes one more look due 4.95 s after that transaction's earliest start (`beforeLook`), while that moment is still ahead, and then the read due 1 ms past the moment its proven age would reach 5 s (`thresholdMargin`); once it is proven long, reads come every 500 ms and 20 ms past each further 5 s (`markMargin`).
A transaction the look before 5 s finds gone, while the client's bound on its length is still within 5 s, is proven short and writes nothing.
A due time is a deadline, never evidence: a read is judged by when it was sent and answered and by the database's own timestamps, so a late look that finds the transaction gone past 5 s writes unresolved coverage, and one that finds it open with a proven age past 5 s writes its record.
A transaction that ends between the look before 5 s and the read after it, with no read proving either side, stays unresolved coverage: the looks narrow that interval and cannot close it.

Every read goes through the observer's one connection (`observerPoolSize`), and a read starts no sooner than 10 ms after the one before it started (`observerBatchInterval`).
The requests made meanwhile go in the next read together, one read of three statements asking about every backend in question, so the observer starts at most 100 reads, 300 statements and 200 scans of `pg_locks` a second, on no more connections, however many candidates ask.
A read that took longer than 10 ms lets the next start at once and makes up no missed interval, and with no request no read starts.
A process past that rate reads late, which writes coverage, never a looser verdict or another connection.

The observer never reads a backend through that backend's own connection: its own read still open at 4.5 s writes `own read` coverage and counts incomplete until it ends.
Each own connection reads its backend's start as it connects (`watchedConn.identify`), before the watch follows it unless the span threshold below is set, and fails to connect where it cannot.
When pgx closes an own connection with a read open, a FATAL answer of the server among the causes, which closes it with no Terminate, the candidate is retired (`watchedConn.retire`): it stays open and incomplete, and the observer reads the old backend through the replacement connection the pool opens.
The candidate ends only once a read finds that backend's pid gone or held by a backend of another start; a failed read, or the same backend still there, idle or not, keeps it incomplete and reads it again 250 ms later.
Its `own read` and `failed` records stay, it writes unresolved coverage where it ended past 5 s, and an acknowledgement after its end counts nothing incomplete.

**The watch leaves out the work the 5 s rule's non-goals name.**
A call under `withoutTransactionWatch` opens exempt candidates, which the observer never reads and the log never records: the migration runner's statements and a concurrent index build's call.
Every candidate the call opens before it returns is exempt, the prepare pgx sends first for a statement with arguments and the statement itself alike (`TestAnExemptCallWithAnArgumentLogsNothingPast5s`).
So does one statement with no mark, the HNSW freeze's VACUUM (`hnswFreezeVacuum`), left out as autovacuum is: `VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE)` of one quoted heap and nothing after it, on a backend whose `application_name` is `dispatch-hnsw-freeze` (`HNSWFreezeApplicationName`, `HNSWFreezeVacuum`).
Every other statement of the freeze's connection stays watched, and so does that statement on a connection of any other name (`hnswfreeze.TestTheLogLeavesOutTheFreezesVacuumAlone`).

**While the span threshold is set, the watch writes a record of each client span that reaches it.**
`DISPATCH_TRANSACTION_SPANS_AFTER` (`WithTransactionSpansAfter`, a duration under 5 s that only a measured run sets) gives every candidate a span, an exempt one (`withoutTransactionWatch`: the migration runner's statements, a concurrent index build's call; and the HNSW freeze's VACUUM) and the observer's own included (`transaction_spans.go`).
A span runs from the start of the traced call that opened its candidate, or else its first write that can open a transaction, to the ReadyForQuery that says no transaction is open and answers the client's last message, which Postgres sends only once the commit has ended and its locks are released.
A timer of the span's own writes `dispatch: transaction span open` once the span reaches the threshold, and its end writes `dispatch: transaction span ended`, with `end` `commit`, `rollback` or `unknown` at that answer, `closed` where the client wrote Terminate or its call's context ended, and `transport_error` with `error` where a read or a write of the connection failed, the server ended the session with a FATAL answer, or a read of the observer found the backend gone first.
Each record says whether its span is exempt (`exempt`), and the stop record names each span still open (`open_spans`, `open_span_ids`); a span under the threshold writes nothing, and `longtx`'s reader skips both records.
Each connection then reads its backend's start as it connects (`watchedConn.identify`), and that read is a candidate too: its own records name its pid and no backend start, which it is still reading.
Only the observer's own connection fails to connect where that read fails or runs past 2 s.
Any other connection still serves: at 2 s the watch sends the server a cancel request for the read, and where the read ends without the value, its span records name no backend start, which a reader ties by pid and the server's login line instead.

Every transaction of a search, by meaning or by keywords, at the present and at a cut, and the transaction of each related-item check, which opens through the same `beginSearchScan`, ends within 5 s: it sets `transaction_timeout` to 0 and then to 4.75 s, past its statements' 4.5 s bound (`api`'s `searchScanSettings`), so a login's or a database's default ends none of them with 25P04 sooner.
At the present those settings go in the one Exec of settings the transaction already sends; at a cut each setting is an Exec of its own, so there they cost round trips.

A serving connection sends these before the watch follows it, so no candidate covers them:

- With the span threshold unset, the observer's own connection's backend-start read (`transaction_spans.go:80`), sent from the pgconn AfterConnect the watch chains (`transaction_watch.go:179`).

- pgconn's `ValidateConnect`, which pgx sets only where the DSN names a `target_session_attrs` other than `any`: `show transaction_read_only` or `select pg_is_in_recovery()` (pgx v5.13.0, `pgconn/config.go:1291-1351`); no code of Dispatch's sets one.

The startup message's settings (`sessionSettings`, and the observer's and the text trees' timeouts) are no statement, and the pool's `AfterConnect` (`scanTimestampsInUTC`, `store.go:344`) registers codecs on the connection and sends nothing, once the watch follows it.
Once it follows a connection, the watch's writer still misses a batch on a connection whose `DefaultQueryExecMode` is `QueryExecModeExec`, which pgconn's `ExecBatch` writes past it; no pool of Dispatch's sets that mode, and only a DSN's `default_query_exec_mode` would.

**After a failover each pool replaces its dead connections, and a read the failover cut runs again.**
Every pool the server opens takes `PoolConfig`'s bound on pgxpool's ping of a connection idle more than a second before it hands it out: 1 s (`poolPingTimeout`).
The transaction observer's pool keeps the bound and pings nothing (`configureObserver`).
The ping is what finds a connection to a primary a failover stopped, since pgxpool's health check pings no connection; a ping that fails or reaches its bound destroys the connection, and the acquire takes or opens another.
`Open` refuses a connection string that sets `pool_ping_timeout`, as it refuses `pool_max_conns`.

The pool runs again work that a failover cut (`FailoverCut`: 57P01, 57P02, 57P03, SQLSTATE class 08, a connection that could not be made, or one that broke), on a new connection, after a wait of 100 ms doubled for each run up to 1 s, plus up to half of it, within the caller's deadline or, where the context has none, 5 s from the first failure.
It starts no wait and no run again that would not end within that bound: where the next wait and the longest run again so far would reach it, the work gives up at once, so it answers its error before the bound (`TestWorkAFailoverCutsAtEveryRunIsGivenUpWithinItsBound`).
Before, the last wait ran to the bound and a run began there, and the cold failover runs of LINUX-2878 logged work given up 1 to 11 ms past its bound.
A read runs again: a lone `Query`, `QueryRow`, `Exec` or `SendBatch` whose statements `asof.Reads` reads as reads, any statement under a cut, and a transaction of `RunReadOnly`, whose function runs again from its begin.
A lone read run again goes in a read-only transaction of its own, so a read that calls a function that writes and had committed before the cut fails with 25006 rather than write twice.
A write runs again only where `pgconn.SafeToRetry` shows that nothing of it was sent, and so does the begin of a transaction `Begin` or `BeginTx` opens, but for one opened read-only, whose begin runs again as a read does; a statement inside such a transaction never runs again.
`Query`'s rows and a batch's results run again only until they hand their caller a row or a result; after that, a failure is the caller's.
Each run again writes `dispatch: running again database work a failover cut` at INFO, with `path` (the function that asked for the work, as `api.(*server).issueCollaboratorsOf`), `route`, `work`, `read`, `code` (the SQLSTATE, or `connect`, `network` or `unsent`), `attempt` and `wait_ms`, and work that ran again writes once at its end `dispatch: database work a failover cut ended`, with `outcome` `answered` or `gave_up`, `attempts`, `elapsed_ms` and `bound_ms`.
Work that answers at its first run writes nothing and reads no stack.

**A connection whose statement PostgreSQL cancelled is closed at its release.**
PostgreSQL 18's `ProcessInterrupts` ([`src/backend/tcop/postgres.c`](https://github.com/postgres/postgres/blob/463cf78adb09bf1a2dfb54b5aa87d9f0e914e11a/src/backend/tcop/postgres.c#L3303-L3506), `REL_18_STABLE`) reads a pending cancel before a pending transaction timeout, and the cancel's ERROR leaves it with `InterruptPending` cleared and `TransactionTimeoutPending` still set past the transaction's end, which stops the timer and not the flag.
Both are pending where a statement passes its `statement_timeout` and its transaction's `transaction_timeout` while it checks for no interrupt, as a pgvector HNSW insert does, or while its backend waits on a write to its client.
The statement answers 57014, the transaction rolls back and the connection goes back to its pool holding the fired timeout; the next interrupt of any kind on that backend, a parallel worker's message or the idle statistics timer, ends the session with FATAL 25P04, "terminating connection due to transaction timeout", in whatever transaction it serves then.
Three cold runs of LINUX-2878's recipe, a restart and two failovers, at the head with the high-availability practice met it on 17 backends, each of which had answered a statement 57014 before: in the first failover run, a window prewrite or an embedding claim under its 2 s statement bound and 2.25 s transaction bound, and 1 to 53 s later the session ended in a transaction of milliseconds, an upload's of 37 ms and an edit's of 3 ms among them, failing that request, or while it idled.
So every pool `Open` configures closes, as it returns, a connection on which PostgreSQL cancelled a statement (`cancelledCloser`): an error `ProcessInterrupts` raised (`PgError.Routine`), a statement or lock timeout or a cancel request, and no NOWAIT refusal, in a transaction at least 4 s old (`cancelledTransactionAge`), its age counted from the first statement or batch sent while none was open.
Nothing tells the client whether the transaction timeout fired too, but none can have fired younger: 4 s is the shortest `transaction_timeout` Dispatch's transactions run under (the task progress batch's; every other bound it sets is 4.5 s, and a deployment's default is 0 or the 5 s every transaction keeps).
So a try of `SessionLockTry` that ends at its bound on a busy key keeps its connection (`TestAConnectionWhoseYoungTransactionPostgresCancelledStaysInItsPool`), and a transaction that sets a `transaction_timeout` under 4 s lowers `cancelledTransactionAge` with it.
The connection serves its holder to the end, the waits of a hold among them, and the pool opens another for the next acquire (`TestAConnectionWhoseStatementPostgresCancelledIsClosedAtItsRelease`).

**The cache replay loads the hot relations again after the database's postmaster starts.**
Cloud SQL offers no automatic prewarm, so `Store.RunCacheReplay` (lease `cache-replay`, every 30 s from a tick at start) reads `pg_postmaster_start_time()` and, for a start other than the one the one-row table `cache_replay` records, loads with `pg_prewarm` (migration `20261216173438_pg_prewarm`) a fixed list: the valid HNSW indexes, found by access method so the partitions of `meaning_vectors` are among them, the valid `bm25` indexes, then `embeddings_pending` (`cacheReplayIndexes`), which the embedding queue's batch read walks at each of its passes, then the primary keys of the hot tables (`cacheReplayTables`), each list from its smallest relation.
The search indexes come first because a search answers 503 until they are warm, while a batch read its bound ends leaves what it read in memory for the queue's next pass.
On the recipe's fixture, after a restart with the database's files dropped from the page cache, `embeddings_pending` was 166,674,432 bytes (20,346 blocks); the replay loaded it into `shared_buffers` in 0.87 s, 93 s after it began, behind the HNSW indexes (`embeddings_cosine` took 88.9 s of them), and ended at 105.7 s; the first batch read after it, which walked the whole index from the head the migration leaves, read 69 pages from storage and 32,098 from memory (57 ms), where cold it read 10,586 from storage.
It reads `shared_buffers` and each relation's size as it replays: taken from the smallest, the relations that fit together in a quarter of `shared_buffers` load into it (`buffer`), and each larger one into the page cache (`read`), so an index the size of the pool, as production's `embeddings_cosine`, pushes out no page a request reads.
It loads one relation at a time, 1,024 blocks a statement, each range one batch and so one implicit transaction whose first statement sets a 2 s `statement_timeout` and a 1 ms `lock_timeout`, and rests as long as the range ran before the next.
A range that fails gives up its relation; a failover's cut or the end of the process stops the replay before it records the start, so the next holder of the lease replays that start from the beginning.
It writes `dispatch: cache replay began`, `dispatch: cache replay loaded a relation` (with `relation`, `list`, `mode`, `bytes`, `blocks`, `ranges` and `elapsed_ms`) and `dispatch: cache replay ended` at INFO, and `dispatch: cache replay gave up a relation` and `dispatch: cache replay stopped` at WARN.
It holds its lease on the lease pool's connection reserved for R25's boot fix, which the boot finishes with before it starts any loop, so the replay adds no connection to a process; `DISPATCH_CACHE_REPLAY=off`, read once at boot, starts no replay.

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
A background pass, the index pass, creates and attaches each project's partition, at boot and each minute; project creation does not run partition DDL.
No write copies a vector into the default partition (migration `20261216010614`): the sync and the fill copy a source's vector only where its owner's project has a partition of its own attached, and for a project with none queue an owner repair awaiting that partition in its place, which the maintenance pass runs once the partition is attached; an owner repair leaves such an owner queued until then.
So a new project's vectors are missing from `meaning_vectors` until the next index pass attaches its partition, which starts a minute after the pass before it ended, that pass's graph builds included, and then for about one maintenance pass, a minute each, per 100 owners queued before the attach (`store.MeaningVectorOwnerRepairBatch`), once the transactions older than their entries end.
`dispatch-seed` attaches its projects' partitions after creating them and before writing vectors, so the seeded rows are copied as they are written.
On an older schema without `meaning_vectors`, it skips the pass.
The default partition holds only rows that a release before `20261216010614` or a writer outside Dispatch wrote; the attach moves a project's rows out of it before `ATTACH PARTITION`, and queues an owner repair for each owner it moved.
The attach takes the parent's and the default partition's locks NOWAIT and tries again the next minute when either is held.
Its transaction runs under a 4.5 s `transaction_timeout` and a 500 ms `idle_in_transaction_session_timeout`, and each of its statements under its own `statement_timeout`: 100 ms on each of the six before the move, 1.9 s on the move of the project's rows out of the default partition and 1.9 s on `ATTACH PARTITION`, which scans the default partition.
No timeout ends a commit whose flush the storage holds, so `transaction_timeout` bounds the transaction's work on the server, not when its commit returns or its locks go.
The attach, an owner repair's batch, a project-key fill batch and a task progress batch each set `transaction_timeout` to 0 just before their own value, in the same round trip: PostgreSQL arms the timer at the begin from the session's default, which a role, a database or a connection's options can make positive, leaves that timer running when a positive value replaces it, and arms one anew only from 0 (`textcheck`'s `TestEveryLocalTransactionTimeoutIsSetToZeroFirst`).
An attach that passes a bound rolls back, leaving the default partition as it was, logs `dispatch: a meaning vector partition attach passed its bound and rolled back` with the project, the statement, the timeout, the SQLSTATE that ended it (`code`: 57014, 25P04 or 25P03), its bound and the rows it was to move, and the next minute's pass tries again.
An attach that commits logs `dispatch: a meaning vector partition was attached` with the project, the rows it moved and how long it took.
A default partition of more than 32 pages (`meaningVectorsDefaultDrainPages`) is more than an attach moves and scans within those bounds cold: `ATTACH PARTITION` alone read 35,916 pages, about 24.7 s at 0.687 ms a page, over the 569,046 rows of one project the recipe's meaning smoke staged there, and no attach of any project committed while they stood.
So before it attaches, the index pass drains such a partition (`store.drainMeaningVectorsDefault`), each step a transaction of its own: it walks the partition's rows by its primary key, 1,000 a transaction under a 4.5 s `transaction_timeout`, a 3.5 s `statement_timeout` and a 1 ms `lock_timeout`, and queues an owner repair for the owner of each row, awaiting the row's project's partition, then truncates the partition, which takes no time whatever its size, so the attaches after it move nothing and scan an empty partition.
The rows are copies, each derived from its source in `embeddings`: the owners' copies come back as their repairs write them from those sources, with no call to the embedder, once each project's partition is attached.
No search reads `meaning_vectors` (the meaning arm of `api/search.go` orders `embeddings` by distance), so the time between the truncate and the repairs changes no search's answer.
A truncate drops every row, so the drain reads a count of the rows written into the partition, the sequence `meaning_vectors_default_writes`, of which the row trigger `meaning_vectors_default_written` takes a value before each insert and each update there (migration `20261218031417`): it marks the count before its walk in a transaction of its own that holds the partition in SHARE mode, so no write of it is open, and it truncates only where the count stands at the mark, in one short transaction that takes the partition ACCESS EXCLUSIVE NOWAIT, so a reader waits behind that transaction alone.
The mark's transaction first takes the partition SHARE UPDATE EXCLUSIVE, the lock a vacuum takes, under a 2 s `lock_timeout`, past the 1 s `deadlock_timeout` after which PostgreSQL cancels a routine autovacuum of the partition, which a large write into it starts and which would refuse a NOWAIT request for as long as it runs; no read or write conflicts with that lock, so none queues behind its wait.
It then asks for SHARE NOWAIT: a SHARE request that waited would queue behind it every write whose plan keeps the partition, an `UPDATE` or `DELETE` of `meaning_vectors` the planner does not prune from it among them, whether or not that write finds a row there.
A wait past the 2 s and a write in flight that refuses the SHARE request each end a try, and the drain tries the mark up to three times, one right after the other.
A drain stopped at any step loses nothing: the rows stay in the partition until the truncate, and the next pass walks again, queuing the repairs once more; a walk that ended but whose truncate a held lock refused leaves its mark with the process, whose next pass tries the truncate alone while the count stands there.
A pass whose drain stopped attaches nothing, since each of its attaches would hold the partition ACCESS EXCLUSIVE for up to its 1.9 s move bound, in front of every reader of `meaning_vectors`, and fail; except where a held lock refused the drain's read of the partition's size: only a transaction that holds or awaits the partition ACCESS EXCLUSIVE refuses that read, and each attach asks for that lock NOWAIT, so the attaches meet the same refusal and log it for their projects.
A drain that truncated logs `dispatch: the meaning vectors' default partition was drained` with the rows it walked, its batches, the partition's pages before and how long it took; one a held lock or a row written during its walk stopped logs `dispatch: a drain of the meaning vectors' default partition stopped; the next pass drains again` with the step and the reason, and one PostgreSQL ended at a bound logs `dispatch: a drain of the meaning vectors' default partition passed its bound and rolled back` at WARN with the step, the SQLSTATE (`code`) and the error; neither truncates anything, and the next minute's pass finishes the drain.
No Dispatch write of a source locks the default partition, so none waits for an attach or refuses one, with two exceptions, each a read in a short transaction where nothing names the partition of an owner's copies: the sync's delete of the copy of a source whose owner is gone and whose `embeddings` row names no project, and an owner repair's delete phase for an owner that is gone, each read every partition.
Each can refuse one attach, not every attach.
An owner repair's delete phase for an owner whose project is known reads only the attached partitions (`meaning_vectors_attached_projects`).
A project move leaves its vectors in the previous partition until repair, so the new project misses them in the meantime.
Moves are rare; repair normally runs on the next minute's maintenance pass after older transactions end, but a backlog or busy source can delay it.
A move into a project with no partition of its own has its stale copies deleted by that pass and its copies written once the partition is attached.
The embedding queue's owed issue write (`embedqueue`'s `writeOwed`) writes no copy in its transaction, whose two HNSW inserts into `embeddings`' own graphs are already its floor: it sets `dispatch.meaning_vectors_copy` to `repair` for that transaction, and the sync queues the owner's repair in place of the copy (migration `20261217104501`), so the copy arrives at the next maintenance pass, at most a minute after the write commits (21.0 to 60.0 s over eight writes under the real sweep, median 32.9 s).
No other writer sets the setting, so every other write copies as before.
A row the queue marks dead loses the vector of an earlier text it held, and the clear trigger deletes its copy.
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
The source triggers' sync, and the statement-level delete and clear triggers, take the same key in shared mode before they read (`store.MeaningVectorOwnerKey`).
No Dispatch writer waits for that key inside its transaction: a comment or message delete and an issue title change hold it before their transaction begins, wait there for the owner's source rows, and take the rows without waiting in the round trip of the write that needs them, since a row lock gives the transaction its xid; the embedding queue's statements, the coverage pass's vector clears, the block index's window writes, the project-key fill and a spec version's trigger try it in their statement and leave a busy owner for their next pass.
A refusal is logged at INFO as `dispatch: meaning vectors: a try was refused; the write is left for the next pass`, with its `site` and `owner`.
The trigger's own wait stays for a writer outside Dispatch, which deletes, clears or re-embeds a source while the fill's copy is uncommitted, waits for the fill, then removes or replaces the copy.
A batch that meets a key a writer holds, its progress row held, or a copy or a partition held past its 1 ms `lock_timeout` yields without waiting and leaves its cursor unchanged; the leased fill logs `dispatch: meaning vector fill yielded to a writer; retrying` and retries after a jittered 60–66 seconds (`TestMeaningVectorFillRaceLeavesNoStaleCopy`, `TestMeaningVectorFillLeavesEmbeddingsFrozen`).
Each batch runs under a 3.5 s `statement_timeout`, holding each owner's key until it ends; one that passes it rolls back, and the next reads half as many sources.
`DISPATCH_MEANING_FILL_BATCH` (default `200`) sets the first batch's size, which the fill logs as it begins.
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
A write of a source holding a vector whose owner's project has no partition of its own attached enqueues a repair with the project in `awaiting_partition` in place of a copy; a write enqueues no owner that an entry not yet observed already names, since that entry's repair waits for every transaction older than its observation.
A fill batch first enqueues such a repair for each owner of its sources whose project has no partition attached, then copies the sources whose project has one, each in a statement of its own; an attach that commits between the two leaves a source both queued and copied, which the upsert and the repair make harmless, and never neither.
A partition attach also queues one repair for each distinct owner whose vectors it moves from the default partition.
Normal owner inserts and text or author edits do not enqueue.
An embedded source without a visible owner, or an owner arriving after such a source, is an exceptional enqueue.
Enqueue triggers take no owner-row locks and write no vectors.
The maintenance pass records when it first sees each committed entry.
It repairs that owner only after earlier transactions of the Dispatch login in this database end and no prepared transactions remain.
Repair tries the owner's key exclusively at session level on a connection it holds, before any transaction, and leaves a busy owner queued.
Holding the key, it reads the owner's project and runs its delete phase; where the project has no partition of its own attached, it then records the project in `awaiting_partition`, logs `dispatch: meaning vector owner repair waits for its project's partition` at INFO with the owner and the project, and leaves the entry queued; no pass takes an entry whose project's partition is not attached.
The repair of the release before `20261216010614`, which calls `meaning_vectors_repair_owner`, reads such an owner as busy (55P03) before it writes anything and leaves it queued too.
It repairs in batches (`meaning_vectors_repair_owner_batch`, migration `20261215130306`), each a transaction of its own under a 4.5 s `transaction_timeout`, a 3.5 s `statement_timeout` and a 1 ms `lock_timeout`: first it deletes the stale copies among `DISPATCH_MEANING_REPAIR_BATCH` (default `1`) copies at a time in id order, then it writes the copies of as many sources at a time.
A batch reads the owner's sources by the owner's key, an issue's by the primary key and a window owner's by `embeddings_window_owner` (migration `20261218025452`), so each batch reads the owner's own windows and none of the rest of its kind.
A batch refused a lock leaves the owner queued, and one PostgreSQL ends at a bound logs `dispatch: a meaning vector owner repair batch passed its bound and rolled back` at WARN with the owner, its project, the phase, the SQLSTATE that ended it (`code`) and the error, and leaves it queued too; the batch sets no idle-in-transaction bound, so a 25P03 there is a role's.
Each batch records how far it reached in the queue entry, so a pass that stops resumes there, and logs `dispatch: meaning vector owner repair batch committed` at INFO with the owner, its project, the phase, the batch size, the ids it walked (`after`, `through`), the copies it deleted or wrote (`changed`) and its duration: the `insert` phase's lines of a new project's owners, after its attach, are its vectors arriving.
It takes no owner-row locks.
Where a backend of the login holds a transaction lock and shows no start, the pass reads the open transactions again every 20 ms for up to a second, since a backend whose transaction begins or ends between the read's look at `pg_stat_activity` and its look at `pg_locks` shows that for a moment; where the start stays hidden, as a backend that turned `track_activities` off hides it, the pass logs `dispatch: meaning vector owner repair failed` at WARN and leaves the observed entries queued for the next pass.
When an observed entry has waited ten minutes, it logs a prepared transaction blocking repairs, or an older transaction blocking the drain when no entry is eligible.
A busy source lock alone does not produce this warning.
This relies on the convention that the Dispatch login writes vectors; an operator's manual vector write under another login is not waited for.

The source triggers fire only on writes that can change a copy.
Per row: an insert of a row of one of the five kinds whose `embedding` is non-null, a write that sets or changes a vector (`embedding` and `model` both non-null afterwards), and a change of its key or `project_key` value.
Per statement, over the statement's transition tables: a delete, and an update that leaves rows without a vector (embedded before, `embedding` or `model` null after), such as the coverage pass's removal of another model's vectors.
PostgreSQL allows no column list on a trigger with transition tables, so the clear trigger runs after every update of `embeddings` and returns at once when the statement cleared no vector.
The enqueue functions list `project_key` on every text change and keep the vector, so a text edit runs no sync.
The per-row sync's deletes read only the partitions they name: the owner's current project and the project the source's `project_key` named before the write, each only where it has a partition of its own, and every partition only when neither is known.
A statement-level trigger takes one advisory lock, in shared mode, for each distinct owner of the rows it removes, then makes one owner lookup to list the partitions to visit and one delete, with its own owner lookup, per partition.
It visits each owner's current project and each project a removed row's `project_key` names, each only where it has a partition of its own, where an older copy sits when the owner is hidden or has moved: a post soft-deleted and stripped of its windows in one transaction (`api/post_history.go`) loses their copies when that transaction commits.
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
The embedding queue therefore commits one row holding a vector per statement (`embedqueue.statementEnd`), each under the server's statement bound (`embedqueue.statementBound`, 3.5 s).
On the CI Postgres image, with a partition of 149,057 random vectors and its graph (400 MB) built as above, on a loaded host, a statement of 96 rows took 26.5 s (median, 276 ms a vector) and one of three rows took 0.85 s (median; p90 0.91 s; one of 160 took 2.02 s).
The production-count prototype measured 59 ms a vector on the INFRA graph, about 0.18 s for three.
Before any graph exists, the 32 statements of a batch of 96 took 1.02 s in all against 0.84 s for one statement.

This release builds first indexes only; it runs no graph rebuild or index-cleanup tuning.
The meaning arm must not read the graphs before a rebuilder exists.
The builder logs partitions awaiting their first indexes and warns when the default partition contains rows.
Neither the fill nor initial index builds block server startup.

Do not ship the meaning arm until the embeddings cleanup, 104 GiB database tier and startup prewarming are in place.
Its pull request must demonstrate that the cold path meets the search bound, or keep the meaning half answering by keyword when that path would exceed it.
In the one-graph measurement, two fully cold meaning-arm queries took 59.2 and 21.8 seconds after a preceding query hit its 60-second statement timeout; warm runs alone do not establish the bound.

