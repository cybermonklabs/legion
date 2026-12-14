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
It reads the base the run's tree lands onto (`DISPATCH_MIGRATION_BASE`, which the store unit of `envoy-go-race` fetches with `.github/scripts/edited-migrations-base.sh`) and the checked-out head (`DISPATCH_MIGRATION_HEAD`), logs both commits, and pairs each migration the head adds with each migration of the base above it.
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

**The transaction's statement class comes from its SQL text.**
`ClassOf` uses the same tokenizer as past-time reads, without sending anything to PostgreSQL.
A write confined to `request_keys`, `request_key_steps` and `doc_conditional_edit_queue` is bookkeeping unless it calls a writing function.
After editing a migration that creates, replaces or drops a SQL function, run `go generate ./internal/dispatch/store` from `packages/envoy` and include the generated file.
The generated list uses the migrations' apply order and treats a call as writing if any overload writes.

`Pool.Begin`, `Pool.BeginTx` and `BeginOn` return the same `pgx.Tx` wrapper.
It records writes in the active savepoint, keeps them on release, and drops them on rollback.
`WithBeforeCommit` appends a step; the steps run in order only when a recorded Write or Copy survives rollback.
A step's context carries the transaction's own attempt (`AttemptFrom`), the one of the context it began on, whatever context its commit is given.
The request-key mark checks for a transaction ID in its update and shares that answer with `Commit` (`RecordTransactionWrote`), which uses it in place of the recorded writes.
`Pool.Snapshot` and `SnapshotOn` open repeatable-read, read-only transactions that refuse non-read statements and transaction-mode changes before sending them.
The transaction refuses raw connection and prepared-statement access, rewritten SQL arguments, and transaction-control SQL; use its methods to begin, commit and roll back.
On the bare pool, a batch of `BEGIN`, reads or locks, and `COMMIT` is allowed for the event horizon.

`WithAttempt` starts a request's attempt record.
The store records committed writes, commits whose answer it lost, bare writes, and the SQLSTATE and the place of each serialization failure or deadlock.
`WithoutAttempt` derives a context with no attempt: a transaction begun on it marks no request key, makes nothing durable, and holds the request's next attempt for nothing it does.
`AsideFromAttempt` derives one for work a request waits for that is not its own write, such as the settlement a close runs first: its transactions are outside the attempt in the same way, but a document room they fail still registers its recovery on the request's attempt (`RoomWaitAttempt`), so the next attempt waits for that room.
`storetest.Run` checks committing transactions against a write oracle unless `DISPATCH_TEST_WRITE_ORACLE=off`.
For a SQL census, set `DISPATCH_TEST_CLASSED_TEXTS` to an output directory.
Set `DISPATCH_TEST_CLASSED_OBSERVE=1` as well to sample command tags, rows, transaction IDs, and locks while the statements run.
The census reads each statement's backend from a connection of its own, by the backend's pid (`internal/txsample`), and sends nothing on the statement's connection, so a test's own `statement_timeout` meets no statement of the census's.
It holds one such connection to each database it observes, and a pool's `Close` closes it and waits for its backend to end, since Postgres neither copies nor drops a database a session is connected to.
That connection cannot read a relation the observed transaction created and has not committed, so a lock on one is marked unresolved, with its OID in the lock's identity, and `classcorpus` labels a statement that holds such a `RowExclusiveLock` Write.
For a batch it samples, the census sends the items one at a time, in the transaction the pipeline would use, and takes each sample while no item runs.
It samples no batch under an as-of cut, which the cut's own path sends, and no bare batch other than a self-contained one that holds an item which is neither a read nor runs alike in a transaction, which goes out as a pipeline.
An item's failure stops later items, as in the pipeline.
A callback's or a scan's error stops the reads and the callbacks, not the items.
Each sample runs without the statement's cancellation; a sample that fails names its statement on stderr and fails the test binary.
From `packages/envoy`, use `go run ./internal/dispatch/store/cmd/classcorpus label --texts <dir> --out <tsv>` to compare the PostgreSQL parse-tree and observed classes.
The TSV has a `normalized` column with libpg_query's text after replacing literals with parameters; an unparseable statement has an empty value.
Settle the classes in the plain TSV before compressing it for `internal/dispatch/store/testdata/classof_sent.tsv.gz`.
Use `diff --texts <dir> --tsv internal/dispatch/store/testdata/classof_sent.tsv.gz` with the same command to find texts with no exact or normalized match.
Both commands read every `*.txt` file in the tree under `--texts`, subdirectories included, print how many texts and files they read, and refuse a tree that holds no text.
An unmatched text that libpg_query parses as a utility statement passes only if `ClassOf` gives it Write.

**Copied approvals retain the review's carried version.**
Migration `20261210180602_asks_fill_approved_carries_version` fills a missing `approval.approved.carries_version` from the one matching approved review.
It backfills existing requests and fills older builds' later writes, without overwriting an explicit member or rewriting events.
The Database migrations section of `../../../cmd/dispatch/README.md` describes the match, refusals, locks and rollback.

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
A batch that begins its own transaction queues a `begin`, which is refused at a cut.
`Bind` tells a read by the first word after the statement's WITH list, so a read that calls a function that writes, such as `nextval`, passes it.
So every statement under a cut runs in a read-only transaction, and PostgreSQL refuses that write (SQLSTATE `25006`).
A transaction that `Begin` or `BeginTx` opens under a cut is read-only, whatever access mode its options name.
A statement of `Query`, `QueryRow` or `Exec`, and a batch of `SendBatch`, run in a read-only transaction of their own on one pooled connection, and the pool rolls that transaction back when the statement or the batch ends.
That costs two round trips more for each such statement: the begin and the rollback.
A statement that `Bind` changes holds the cut in its text, so the pool sends it with `pgx.QueryExecModeCacheDescribe`, and it leaves no prepared statement on its connection.
pgx sends a batch in the mode of its connection's configuration, and has no mode for one batch, so the pool sends the statements of a batch under a cut one at a time, in order: one round trip for each statement, where pgx sends a batch in one.
The first error of a statement stops the batch, and `Close` runs the callbacks of the statements not read yet, as pgx does.
Under a cut the pool refuses each connection that it hands out and each copy, because a connection sends statements that nothing binds, and a copy writes (`RefusedAtCutError`).
`Acquire`, `AcquireFunc`, `Listener`, `Dedicated`, `CopyFrom`, `BeginTx` with a begin query of the caller's own (`pgx.TxOptions.BeginQuery`) and a transaction's `CopyFrom` and `Prepare` return that error; a transaction's `Conn` and `LargeObjects` panic with it, and `AcquireAllIdle` takes no connection.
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
A search of the present reads the table through its bm25, GIN and btree indexes (`../api/search_bm25.go`), refuses with `503 SEARCH_ITEMS_NOT_FILLED` until the fill is recorded done, and reads around any of those indexes still being built (below).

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
A process that stops in mid-build leaves the build running, as a killed one does: when its context ends once the build's `CREATE INDEX CONCURRENTLY` is sent, as the shutdown ends it, the statement reads on with no `CancelRequest` sent (`pgmigrate.Locking.ExecNonTransactionalOutlivingCancel`), and its connection leaves the pool, so the shutdown waits for none of it (`buildOutlivingContext`); it logs `dispatch: the search index build runs on past this process's stop; its backend finishes the index and then frees the build's advisory lock` with the index and the backend's pid.
A stop before the statement is sent, in the settings or the drop of a leftover, ends the call as any failed build does, and nothing runs on.
An outlived build that answers an error while the process still runs reads its index's state on a connection of the pool and logs, with the error, `dispatch: the search index build that ran on past this process's stop failed, and the index is not valid; the next build builds it again` at ERROR, or, where the index is valid and the error came after the build, as a failed restore of the session's settings does, `dispatch: the search index build that ran on past this process's stop built the index, then ended with an error` at WARN (`logOutlivedBuildEnd`).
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
For a concurrent build or drop, `ExecNonTransactional` restores session settings under `diagnosisCleanupTimeout` (1 s), and Dispatch's `closeAndDrop` closes its connection under `pgmigrate.LockTimeout`.

While any of the eleven is missing or not valid, a search of the present answers from the ones that are built (`MissingSearchIndexes`, `searchIndexesMissing` and `searchBM25ReadSQL` in `api/search_bm25.go`), with `keywords_only` too, and marks its answer `degraded: indexes_building` unless its meaning half already marked it.
It reads a kind's body list only once that kind's own `bm25` index is built, the title list once the three name indexes are, scores candidates on their own kind's index when available while the index over every kind is missing, counts only the hits it found while the GIN index is missing, and reads the newest items of a question of conditions alone once their btree index is built.
While the all-kind text index is missing, an ordered body scan supplies each body candidate's score from its kind's index without rereading the text; a title-only candidate is scored from text if its kind's text index is built.
Such an index score is a float4, which for a row still in the index's memtable is computed from the exact document length, where a text score and a spilled row use a fieldnorm-rounded length, exact only through 40 tokens: with an average length of 300 the two differ by about 1.3% at 95 tokens and 6% at 2,500 tokens, so a spill can move a row's rank without an edit.
Reading a missing index's items some other way costs too much at production's size: on a copy of production's shape (701,617 items), the comments' newest items read through the btree index against a word none of them holds took 60.4 s, and the GIN index answered the first 2,000 matches of `dispatch` among 430,395 in 1.3 s.
Under load the background build can take over an hour, 3.6 to 5 times its idle-host time.
A search at a past time reads none of the indexes.
Each process reads the catalog on each search of the present until it reads every index built, and then no more, since nothing drops one at run time.
A build holds `SHARE UPDATE EXCLUSIVE` on `search_items`, which no read or write waits on and which holds up an autovacuum, an `ANALYZE` and DDL of the table.

For a test, `DISPATCH_TEST_SEARCH_INDEX_BACKGROUND=1` has the boot read the table as past the limit and `DISPATCH_TEST_SEARCH_INDEX_RETRY` shortens the task's minute; both belong to `dispatchd-test`, built with `-tags testhooks`, whose `settings` command describes them.
The production build refuses both settings.
Open's template of `storetest` and the store package's own head template are built with the indexes, so every database a Go test clones from them holds them, and `dispatch-seed` builds them on its empty database before it seeds, unless `--no-migrate` leaves the schema and its indexes to its caller.
The local database script refuses a server with `pg_textsearch.compress_segments` on.

**Keyword search.**
A query Postgres's query parser cannot hold, more than about 30 dashes before one word, is refused `400 INVALID_QUERY` (`searchQueryTooComplex`), since that parser holds at most 32 pending operators.
A search of the present ranks its keyword half by BM25:
a question of plain words matches an item that holds any of them, and BM25 gives a rare word more weight than a common one and an item that holds more of the words a higher score, so the item that holds all of them leads.
The keyword candidates come from `bm25` indexes over `search_items`, each with the configuration `english`, k1 1.2 and b 0.75, pg_textsearch's defaults, one partial index a kind, which the boot builds after its migrations:
the read takes the best `contracts.SearchKindDepth` matches of each asked kind's `text` from that kind's index (`search_items_bm25_issue` to `search_items_bm25_message`), and the best of each issue's and document's `name` (`search_items_name_bm25_issue`, `search_items_name_bm25_document`).
One index a kind keeps each kind's own best matches when another kind holds many better ones, where one index over every kind filtered a rare kind out row by row.
Each kind's index scores on its own kind's statistics, so the read scores every candidate on the indexes over every kind's text and name (`search_items_bm25`, `search_items_name_bm25`), which index the expressions `text || ''` and `name || ''` so that no ordered scan can choose them; the title list also reads the name index by a Boolean scan.
The body list holds the candidates of the text scans by their text's score.
The title list holds every candidate whose name holds every word of the question, by its name's score and then its text's, so a match in a title weighs more than one in a body, and among names that score alike (every spec document is named spec) the best text leads.
It reads the question's words as `store.SearchNameWords` writes a name's, in lower case and apart at a dash, an underscore, a dot and any space, bound beside the question (`searchBM25ReadArguments`), so `SRCH-1042 controller` finds the name `srch 1042 controller`.
Where at most `contracts.SearchKindDepth` names hold every word, the read takes them from a Boolean scan of `search_items_name_bm25` (pg_textsearch's `@@`) rather than from the name scans, which read the names that hold any word in score order and hold back each that lacks one (`searchBM25FewTitlesScan`):
on a copy of production's shape, 701,617 items, the document name scan read 25,907 names for `write the spec for legion` to answer 3, 11.8 s from a cold cache, and the read then ran past the search's 15 s bound.
Where more names hold every word, the name scans run, and stop at their depth.
Scoring a candidate reads and parses its whole text, about 108 ns a character, so the read scores each candidate once from its text, whichever lists hold it (`bm25_text_bm25query_score`, `searchBM25ReadSQL` in `api/search_bm25.go`): that was 485 ms of a 500 ms read of `outbox latency` on the load test's seed, and 465 ms of a read of about 550 ms for `spec` on a copy of production's shape.
The read scans neither index over every kind in score order.
An ordered scan of `search_items_bm25` for candidate scores stays out of the read until new evidence shows that it answers the same rows in the same order as the text scores and costs less ([a measurement of such a scan on production](dispatch://INFRA-7302/artifact/bm25-read-diagnosis-md@v2)): the index's scores are the float4 scores described above, so they can order candidates apart from their texts.
The list's other keys (`written_at`, kind, id) order equal scores.
A name is short, and the title list scores names from their text too.
The read of those indexes is a statement of its own at the top level of its query, run before the statement that ranks the page in the same REPEATABLE READ transaction, so both read one snapshot (`searchBM25ReadSQL`, `readBM25`, `beginSearchScan`):
pg_textsearch 1.5.1, the version Cloud SQL offers, takes its ranked top-k path only there or in a subquery of its FROM, and the same ordered scan took 5.4 ms as a statement and 512 ms inside a CTE on a corpus of 74,500 items.
The read runs with the question as a literal and with sequential scans, bitmap scans and sorts off, set in the transaction's opening settings and set back to their defaults with the bound the read leaves (`beginSearchRead`, `readBM25`), since on another plan pg_textsearch answers non-matching rows at score 0 or sorts by a value one for every row;
each list holds only items whose vector holds a word of the question.
The same settings set `default_text_search_config` to `english`, the configuration pg_textsearch requires of a Boolean scan of its indexes, which parses the left side of `@@` with that setting.
Every server Dispatch runs on must set `pg_textsearch.compress_segments` off (production's Cloud SQL as a database flag, test servers on their command line) until Dispatch requires `pg_textsearch` 1.6.0: 1.5.1's compressed posting reader reads a fixed 898 bytes from where a posting block starts, past the end of a segment whose last block starts near it, and every search and vacuum that reads such an index then fails with `XX000 Invalid logical page` until a `REINDEX` ([timescale/pg_textsearch#584](https://github.com/timescale/pg_textsearch/issues/584), fixed in 1.6.0; `TestASearchReadsTheSegmentAPostingBlockNearItsEndIsSpilledTo`).
The read takes its candidates after every narrowing and the reader's visibility, so a narrowed search reads the best matches it keeps.
Search takes Postgres's own reading of a question's operators, not a rule of its own (`readSearchEngine`).
A question writes an operator where it writes a double quote, `websearch_to_tsquery`'s phrase mark, or where its `websearch_to_tsquery` is not the AND of each of its words read alone by `phraseto_tsquery`, as an exclusion or an `OR` makes it.
So a word Postgres reads as a phrase of its parts (`search_items`, `well-known`, `NAVI-1042`) is a plain word, and the same word in double quotes is the phrase.
One that writes a `"phrase"`, a `-word` or an `OR` matches what its `websearch_to_tsquery` matches, which `search @@` tests on the candidates of every list, the meaning list's too, and it ranks by its own words whose lexeme that tsquery's positive part (`querytree`) holds, since the English stemmer read twice changes a lexeme (`univers` becomes `univ`).
Postgres's reading ANDs the words beside an operator, so `alpha "beta gamma"` requires alpha as well as the phrase.
A question of conditions alone (`the -ferry`) lists the newest items of each kind that meet them, newest first and then by id.
Each asked kind's are read in that order through the btree index `search_items_kind_written_at` (kind, written time newest first, id) and the read stops at the kind's `contracts.SearchKindDepth`, so it tests the conditions and the reader's visibility only on the items it reads until then (`searchBM25NewestSQL`):
on a copy of production's shape, 701,617 items, `the -spec` read 1,420 items and tested 500 of them for visibility in 12 ms to 14 ms warm and 1.1 s from a cold cache, where one numbering of every match of every kind tested all 399,689 matches in 5.4 s to 6.1 s warm.
The answer names the forms it read (`query.operators`, `contracts.SearchOperator*`).
The answer's `total` counts, up to `contracts.SearchTotalCap` (1,000), the items that match the question under every narrowing of the search and the reader's visibility: those that hold a word the question ranks by and meet its conditions, which it reads through the GIN index on `search_items.search` (`search_items_search`), or, where it ranks by no word (`the -ferry`), those that meet its conditions, which it reads by a scan of `search_items` that stops at the cap, since the index has no word to look up.
A question with neither counts no item.
The total adds the hits that count leaves out and that the fused lists hold before the page is cut, so they are reachable:
an issue named by key alone, and a hit the meaning list alone found.
Past the cap `total_capped` is true, and the total is the cap and those hits, so it may be more than 1,000, which `dispatch search` shows with a `+` (`1034+`).
A search at a past time (`as_of`) runs statements of its own over the keyword table at its cut:
they AND the question's words and rank each kind by `ts_rank_cd`.
A search of the present reads the table through its search indexes, refuses with `503 SEARCH_ITEMS_NOT_FILLED` until the fill is recorded done (`searchItemsReady`), and reads around any of those indexes still being built (`searchIndexesMissing`).
It refuses the same way, and logs an error, while the fill's row in `search_items_fill` is missing, since nothing then says whether the table holds every item; inserting the row again with `done` false makes the next boot's fill write every item's row.
A search of the present answers and counts no comment or message a delete has marked: its keyword arms join only a post whose own row has no `deleted_at`, and its count and the newest items a question of conditions alone lists read that `deleted_at` by the post's primary key for each row they take (`searchBM25PostStands`), as a search at a past time leaves deleted posts out, since the worker rewrites a deleted post's row from the cleared body only a tick after the delete commits and the cleared row's empty vector still meets a question of conditions alone (`the -ferry`).

A search of the present fuses its three lists by reciprocal rank fusion (`searchBM25FusedSQL`): the body and title lists in BM25 order and the meaning list by cosine similarity, each hit placed in each list among that list's distinct hits, and scored the sum of 1/(60 + place) over the lists that hold it, so a hit more lists hold is above one fewer lists hold at the same places; an issue the question names by key leads, in the order of the keys, with a score above any sum of the lists.
A search at a past time weighs each leg's own score onto one scale instead — the keyword leg's `ts_rank_cd` with length normalisation (flag 32), the meaning leg's cosine similarity (`searchKeywordWeight` 1, `searchMeaningWeight` 0.4) — and divides the sum by 61, the scale `rank` is published on.

**Search records.**
`broadened` is false for every search, since a search runs no second search over fewer of the question's words;
it holds true in the records that older builds stored of searches that ran one.
A search that found no meaning-search slot free within its 2 s wait and answered by its keyword half alone, with `degraded: "embedder_unavailable"` or `503 SEARCH_BUSY` where that found nothing, holds no `fallback_reason`: the record names that fallback by its `shape`, `keyword-busy`, and its `meaning_slot` step, which ends `timed_out`.
Its answer carries the value an embedder failure's carries, which every released client reads as keyword-only, so the record's `shape` is what tells a busy search (`keyword-busy`) from one whose embedder failed (`keyword-degraded`).
`steps` lists each step that ran, in order, as `{name, us, outcome}`:
`search_indexes` (only while an index is missing, outcome `indexes_building`; its time covers the fill check, catalog read and queue drain), `keys`, `numnode`, `meaning_slot` (an interactive search's wait for a meaning slot, listed only where all four were held when it came: `ok` where one came free within 2 s, `timed_out` where none did and it searched by keywords alone), `embed`, `statement`, `keyword_fallback` (the keyword read right after a meaning statement its bound ended, whose own step ends `timed_out`), `post_marks`, and on a route `asks_at_cut` and `display`.
A record an older build stored can also hold `rarest_words` and `broadened_statement`, the steps of its second search over the question's rarest words.
The `fallback_reason=none` filter includes records of shape `keyword-busy`.
The access log's `search_shape` is `keyword-busy` for this fallback, including at a past time.
The search coverage statement's timeout leaves its counts unknown, not zero.
