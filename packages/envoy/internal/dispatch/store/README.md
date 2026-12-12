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

An unmarked migration and its version record commit in one transaction.
A file whose first line is exactly `-- pgmigrate:non-transactional` must hold one statement: one non-unique `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, or one `DROP INDEX CONCURRENTLY IF EXISTS` of one index with `RESTRICT`, the default.
It runs outside a transaction under the same migration key's session-level advisory lock through its separate version insert.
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

**Graph-writing migrations use the transaction protocol.**
Migration `20261210183000_graph_transaction_protocol` creates graph identity, gate, head, horizon and epoch side tables and the final-signature open, lock, append and seal functions.
No column, index, constraint, trigger or foreign key is added to `graph_nodes` or `graph_tuples`.
The close is deliberately inert: it checks the commit seal, top-level identity and migration effect record, takes the required publication-table locks, and publishes nothing.
Queued document-ledger transactions open graph identities; other tracked transactions keep their existing writes.
No build of this tree writes either protocol column below, so every process and dashboard build advertises graph protocol 0.
Migration `20261210183001_graph_transaction_arrivals` adds the two constant-default protocol columns and BEFORE INSERT arrival triggers.
Every dashboard publish and process registration whose row advertises protocol 0, a heartbeat's readmission after a lapse included, records an arrival; a plain heartbeat does not.
The registration trigger waits at most five seconds for the gate (its function's `lock_timeout`); the publish trigger sets no bound of its own, and a publish keeps its boot deadline.
Every current build's publish (`dashboard.Publish`) takes the gate in its insert and holds it until its transaction commits, after its asset write.
A registration whose wait for this gate reaches five seconds gets GX012, naming the graph arrival gate and explaining that another arrival, such as a dashboard publish, holds it.
Only a `lock_not_available` (55P03) from acquiring that gate becomes GX012; every other error propagates unchanged.
Registration treats GX012 as a refusal, logs every gate refusal at WARN, including the final one at the admission bound, and counts every refused try in the log's `refusals` field.
It retries every `HeartbeatInterval` within its existing `LiveWindow + HeartbeatInterval` admission bound.
Key-set refusal logging still suppresses consecutive duplicate text.
Admission after refusals logs their total at INFO; a gate refusal returned at the bound includes that total.
A deployed build without this retry stops on GX012 before serving, and its pod restarts.
A lapsed heartbeat's readmission keeps its shorter heartbeat deadline and retries a failed readmission on its next tick.
The triggers are `dashboard_builds_z_graph_legacy_arrival` and `server_processes_z_graph_legacy_arrival`.
Postgres fires them in name order after the corresponding owner-lock arrival triggers, so an arrival waiting for the owner-lock gate holds no graph arrival gate.
`TestGraphArrivalTriggersFireAfterTheOwnerArrival` reads that order from `pg_trigger` on both tables; its negative control renames both triggers so each sorts before its owner-lock trigger.
`TestBothArrivalTriggersTakeTheGraphArrivalGate` observes both triggers waiting on the exact two-key advisory lock named by `GraphArrivalGateNamespace` and `GraphArrivalGateKey`, with the registration's five-second refusal and the publish's continuing wait.

The seventeen historical graph-writing files stay unchanged and unlinked: the sixteen at main `db3dc1a40c24cf7cae401d611683e515de2ca8ad`, and `20261210181500_graph_supertags_plan_task_size_skills_docs`, which main's commit `c45f34c8894d6a032bc1ceb82ce8cdf506eeb754` added below the foundation.
`TestEveryGraphWritingMigrationOpensAndSealsItsTransaction` pins those names, including `20261203111020_graph_supertags_ask_waits_on_person`; no timestamp range admits another legacy writer.
A later graph-writing migration starts with `select set_config('dispatch.migration_file', '<its own full .up.sql filename>', true);`, then directly calls `graph_tx_open` with writer kind `migration`, service `migration:<filename>` and literal paired arrays.
It writes only declared or exclusively locked nodes, appends through `graph_tx_append_tuples` with at most 1,000 tuples in total, and ends with `graph_tx_seal()` followed by `set constraints graph_transactions_close immediate`.
A bounded literal `graph_nodes` insert may use untargeted `ON CONFLICT DO NOTHING`.
The reader refuses conflict targets (columns, expressions, predicates and constraints), `DO UPDATE`, `WITH`, `RETURNING` and nonliteral rows.
Every literal candidate `(kind, id)` must be declared or exclusively locked, including candidates a conflict would skip.
The input-row bound applies before deduplication, and runtime effect accounting is unchanged.
The CI test's graph-specific SQL reader refuses a `copied_from` tuple to an `ask`, hidden graph writers in executable bodies, marker changes elsewhere and changes to the marker helper or its schema.
It reads every embedded migration, including untaken branches, through `pgmigrate.GraphMigrationRefusals` on the runner's surviving PostgreSQL parser.
In graph-writing files it refuses transaction/savepoint controls and PL/pgSQL EXCEPTION blocks.
Every file above the foundation is refused for statistics resets or a write/reset of `track_counts`, including decoded setting names in executable bodies and role/database/system settings.
The reader also refuses graph-table DDL in graph-writing files, protocol-table DDL in every later file, changes to the close trigger or protocol functions, and raw protocol-table DML, even when it would match no row.
In every later file and every receipt-matched historical file outside the pinned graph writers, it refuses a view whose query reads one graph or protocol table with no set operation, `WITH`, `DISTINCT`, `GROUP BY`, `HAVING`, `LIMIT` or `OFFSET` clause and no select-list window function at the view query's own level.
An unused `WINDOW` clause does not prevent writes through the view.
A window function inside a scalar subquery does not prevent writes through the view either.
The reader also refuses a table made an inheritance child of a graph or protocol table (`CREATE TABLE … INHERITS` or `PARTITION OF`, `ALTER TABLE … INHERIT`).
A write through either route reaches the graph table under a name the reader does not match, so the file would pass as one that writes no graph table, and an untaken branch's write would pass the observer too.
It admits a view with one of those blocking clauses, a select-list window function at the view query's own level or more than one relation in `FROM`, including the `graph_edges` UNION view: PostgreSQL does not write through such a view.
Below the foundation, `testdata/graph_migration_history.json` pins every forward migration's name and whole-text SHA256 at main `6cece6d2631cdcae657df24b08c873a9acc6e08d`.
An unlisted file is refused by name, whatever its contents, with an instruction to give it a version after the foundation.
A listed file whose bytes differ is refused with its name, actual checksum and receipt checksum; a reviewed edit under `-- replaces:` updates its receipt in the same change.
An exact receipt match admits graph-table DDL, including `CREATE INDEX`, directly, in `DO` or through a defined function or trigger.
It does not permit graph-data or protocol writes: both version modes use one classifier for writers and view or inheritance routes.
The reader refuses an unreadable executable body or a definition whose body hides a graph or protocol writer, even without a call.
It reads SQL-standard bodies with or without explicit `LANGUAGE SQL`, and follows calls through wrapper and trigger functions at any depth.
Only the seventeen pinned historical graph writers are exempt from those writer checks, after their receipt matches.
`TestEveryGraphWritingMigrationOpensAndSealsItsTransaction` skips the foundation's two files.
`TestGraphMigrationHistoryReceiptsCoverEveryEmbeddedPreFoundationFile` compares the committed receipts with every embedded historical file.
`TestGraphMigrationHistoryInventoryRefusesMissingChangedAndExtraReceipts` runs missing, changed and extra receipt controls through the same comparison.
To generate the receipt file from the authoritative base, run this command from the repository root, not in CI:

```sh
(
  set -o pipefail
  out=$(mktemp) || exit
  trap 'rm -f -- "$out"' EXIT
  git archive 6cece6d2631cdcae657df24b08c873a9acc6e08d packages/envoy/internal/dispatch/store/migrations |
    python3 -c 'import hashlib,json,sys,tarfile; t=tarfile.open(fileobj=sys.stdin.buffer,mode="r|"); print(json.dumps({m.name.rsplit("/",1)[-1]:hashlib.sha256(t.extractfile(m).read()).hexdigest() for m in t if m.isfile() and m.name.endswith(".up.sql") and int(m.name.rsplit("/",1)[-1].split("_",1)[0])<20261210183000},indent=2,sort_keys=True))' > "$out" &&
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
Every later migration, the foundation and arrivals migrations among them, has a literal row in `graphLaterMigrationRows`, and each protocol operation one in `graphOperationTables`, both in `graph_migration_matrix_test.go` ("A later migration's matrix row" below).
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
`TestGraphMigrationExpectationInventory` refuses a missing file or operation row before execution; the refusal of a missing file names it, the file that holds the rows, a row's form and the section below.
`TestGraphMigrationIdentityMatchesTheRunnersFilename` covers a joint marker/service spoof, a renamed fixture, missing or mismatched markers, and each corrupted version checksum.
These observations prove the paths that ran, not every branch; the static reader holds the categorical claims.
`TestDocumentFreeGraphMigrationHasNoGateAndExactEffects` checks the empty-document fixture's nodes, tuples, heads, identity, absence of publication and absence of a document-gate lock in every mode.
`TestTheReviewedCloseIsTheInstalledInertBody` reads the installed trigger, function body and settings, with a removed-seal-check control.
`cmd/dispatch/graph_migration_lock_test.go` is the shared multiprocess harness for later migrations; add their arms there rather than copying the harness.

**Document ledgers register one graph plan per transaction.**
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
`WithSummary` adds a summary.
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
The publisher's outcome and fallback records, and the role and session backfills, each send their arms on a batch inside one pool transaction.
They retain their existing non-opening behavior until enabled.

An edit or replacement upload pays an earlier version's owed block index before beginning its requested version's transaction.
The payment reuses `docs.indexOwedDocument` and `indexStoredVersion`, whose queued ledger declares the complete graph plan before its revision fence and graph writes.
It commits outside the request key's `BeforeCommit` hook, so maintenance cannot mark an unwritten requested version committed.
`docs#TestEveryDocsStoreWriterTakesTheStoreLockOrder` drives the payment's owner, graph-open, fence, node, projection and tuple steps.
`api#TestEveryApiStoreWriterTakesTheStoreLockOrder` also checks the payment's complete first plan through the edit and upload routes, before either writes its next version.

The deferred accepting pass and complete rendered block-index pass share `refs.planBlockFacts`.
Their `node_type` and integer sibling-rank values use the existing held write, so `QueueNodes` declares their tuple from-ends before a multi-batch drain's first graph open.
The accepting pass writes no block projection rows.
Its `facts_version` claim is metadata in the same transaction; the rendered setter runs after the winning revision fence.
The additive `20261212234652_document_block_facts` migration adds the nullable column without rewriting existing rows, invalidates claims at any binary's nonnull payment and makes every binary's version-insert function keep rule-2 debt.
The existing bounded stale-document backfill covers paid missing-facts rows and null-index-version/no-mark rows, rechecking under owner and document locks.
No graph-table migration, queue, seal or runtime activation is added.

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

Only `trackedTx`'s commit path seals an opened identity, after every `BeforeCommit` statement and immediately before `COMMIT`.
Between the `BeforeCommit` step and the seal it flushes the deferred constraint groups the transaction holds pending, so none of its deferred work runs after the seal.
It reads the groups from the current catalog on the transaction itself: each distinct schema-qualified group of deferrable constraints with a trigger on a relation the transaction holds locked, except the graph close, `public.graph_transactions_close`.
A constraint of that name in another schema is another group, and the flush names it.
It sets the groups `IMMEDIATE` in one `set constraints <schema>.<name>, … immediate` statement, each name quoted as an identifier, so no `search_path` decides what a name means.
An empty list sends no statement, and the flush never sends `SET CONSTRAINTS ALL`, which would fire the close before the seal.
A flushed trigger can write a relation whose group was not locked yet, so the flush reads the groups again and sets only the new ones, until a read finds none.
A discovery or a flush that fails rolls the transaction back, and `Commit` or `PrepareTransaction` returns its error, named as the seal's errors are (`ErrGraphClosedEarly` and the other refusals below), so nothing commits.
A transaction that never opened sends no discovery and no flush.
`PrepareTransaction(ctx, tx, gid)` is the prepared-transaction test helper: it takes those same steps immediately before `PREPARE TRANSACTION`.
A rollback never seals.
Ordinary batches never seal.
The close remains inert, so these commits allocate no position, publish no head revision and link no tuple or event.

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
`store#TestOnlyTheCommitPathsSealAGraphTransaction` inventories Go and SQL seal callers and rejects sender aliases; it walks packages/envoy and opens no database, so it runs with the module's tree among the store's module-wide source guards (`store_source_guards_test`), and refuses a tree in which it does not find the seal's one Go definition, Go sender and SQL definition.
`store#TestTheCommitPathsSealLastBeforeCommitOrPrepare` traces the real driver's commit, `pgx.BeginFunc`, prepare, rollback, failed `BeforeCommit` and no-open paths against a database.
`store#TestTheCommitFlushSelectsTheCurrentDeferrableGroups` traces which groups the flush names, in which statements and before which seal, and `store#TestACommitFlushesTheDeferredTailBeforeItsSeal` holds a commit inside its flush on a row lock while a disjoint graph transaction commits.
`store#TestBeginOnOpensASealingGraphTransactionOnAPinnedConnection` opens, flushes and seals a graph transaction on a pinned connection, and refuses a raw `conn.Begin` and a begin query under a cut.
Its `active raw`, `active raw under asof cut` and `aborted raw` arms prove that `BeginOn` refuses a transaction its owner already holds on the connection, and that the owner alone continues, commits or rolls back that transaction.
`cmd/dispatch#TestAGraphTransactionTakesGatesThenNodeLocksThenItsPosition`, under the build tag `multiprocess`, runs the same two schedules against the inert close through the store's exported API alone, as its subtests `deferred-flush-actual-groups` and `deferred-tail-before-position`.

`InstrumentTransactionForTest` instruments only a fresh top-level transaction the pool or `BeginOn` began, before any statement, raw connection escape or graph enabling.
It replaces only the private driver delegate; the caller keeps the same tracked transaction, graph state, `BeforeCommit` step, hold and commit-only seal.
Its named refusal, `ErrNotInstrumentableForTest`, also rejects cuts, savepoints, foreign transactions and nil.
Test adapters use it for synchronous statement faults and cancellation immediately after a successful driver commit; no production caller uses it.
`WriteBatchStatementsForTest` reads queued SQL without running a transaction, for the marking-rule digest.

**Rollback-only transactions execute writes but cannot commit.**
`WithRollbackOnly(ctx)` marks transactions begun through `Pool.Begin`, `Pool.BeginTx` or `BeginOn`, including `pgx.BeginFunc` over the pool.
The mark belongs to the transaction, not the context later passed to `Commit`.
`Commit` and `PrepareTransaction` roll it back and return `ErrRollbackOnly` before `BeforeCommit`, deferred-group discovery or flushing, the graph seal or a commit statement.
`RollbackOnly(tx)` identifies a top-level store transaction begun this way, not a savepoint.
The pre-mortem route and command use this contract for dry runs: they execute the real conversion at READ COMMITTED and return its report only after rolling back.
They use no read-only substitute or graph-writing savepoint.
The conversion declares its complete multi-batch union once, including the risk from-ends its document retirement retracts, and a changed retirement set abandons the transaction rather than adding a head to its open plan.

**A later migration's matrix row.**
`TestGraphMigrationExpectationInventory`, and every test that runs the observer, refuses an embedded `.up.sql` that has no row, before any migration runs.
`testdata/graph_observer/historical.jsonl` stays as its receipt records it.
The row of each later migration is a `graphMigrationExpectation` literal in `graphLaterMigrationRows` in `graph_migration_matrix_test.go`, read from the file's SQL, never from what the observer saw, with a comment that names the statements it rests on.
A touch below is a table that one of the file's statements names in `alter table`, `create [unique] index [concurrently] … on`, `drop table`, `truncate`, `create trigger … on`, `drop trigger … on`, `update`, `delete from`, `insert into`, `lock table` or `references`, read outside comments, string literals and the body of a function the file creates, with a DO block's body read as statements.
Fill the fields this way:

- `Name`: the file's whole name, `<version>_<name>.up.sql`.

- `Mode`: `"nontransactional"` where the file's first line is `-- pgmigrate:non-transactional`, and `"transactional"` otherwise.

- `Allowed`: every touch, every table a foreign key reaches from a row the file writes, and every table a DO block touches.

- `Required`: every touch of a statement outside a DO block.

- `First`: the tables the runner's first lock takes before a transactional file's statements run (`pgmigrate.FirstLockTables`): every touch but a table the file only inserts into, updates or deletes from, the table of each index it drops or alters, and each table a foreign key of a table it drops references; none for a non-transactional file.

- `Target`: for a non-transactional file, the table its index build or drop is on; empty otherwise.

- `Operations` and `DeclaredDocuments`: for a graph-writing file, the protocol operations it calls, by their names in `graphOperationTables`, and the number of documents its `graph_tx_open` declares; empty otherwise.

- `SourceSHA256` and `Unresolved`: fields of the frozen extraction, which a later row leaves empty.

The observer requires a lock above ACCESS SHARE on each table of `Required`, `First` and the operations that existed before the file, and refuses one on any other table that existed before it, outside `Allowed`.
So a table the file creates may stay in its row, and the version table, which the observer adds to every transactional row itself, is never named.

**Capture migration accounting evidence from PostgreSQL.**
The counter and observer tests compare committed capture files unless their named record variable is set.
Recording must use the real test server, never authored or placeholder output.
Each output starts with the actual `server_version_num` and `track_counts`.
Keep the verbose test log as raw SQL/reply evidence beside the normalized capture files.
Only allocated identifiers and concurrent reply order are normalized; counter values and lock modes are retained.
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
The state route and an untouched document's removal replan on the server for up to three total attempts (`api.statePlanAttempts`).
Only if every attempt meets a changed subtree do they answer `409 STATE_CONTENDED` with `Retry-After: 1` and nothing written; read again and retry under a new Idempotency-Key, since the key keeps this 409.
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
It reads `events`, the append-only tables, `post_body_history`, `schema_migrations`, and the present rows of `issues`, `issue_links`, `issue_components`, `priority_tuples`, `projects`, `project_rank_orders`, `asks`, `comments`, `messages`, `comment_deliveries`, `message_deliveries` and `artifacts`.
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

**Twelve indexes on `events` serve the reads at a cut.**
Each index is a migration of its own, marked `-- pgmigrate:non-transactional`, holding one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`.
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
A search of the present reads the table through its bm25, GIN and btree indexes (`../api/search_bm25.go`), and refuses with `503 SEARCH_ITEMS_NOT_FILLED` until the fill is recorded done and every one of those indexes is built.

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
Then, one index at a time in the list's order, it skips an index the catalog reads valid, ready and live (`pg_index`), and builds any other through the migration runner's own concurrent build (`pgmigrate.Locking.ExecNonTransactional`):
the runner's build settings (`statement_timeout` and `transaction_timeout` at 0 among them, whatever a role or database default says), each lock wait bounded at 5 minutes, and an `INVALID` index of the same name dropped first with `DROP INDEX CONCURRENTLY`, the leftover of a build that failed.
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

While any of the eleven is missing or not valid, a search of the present answers `503 SEARCH_ITEMS_NOT_FILLED`, saying the search indexes are still being built, that the build took 18 to 20 minutes at production's size, and to expect up to about 30 minutes after a first rollout (`searchIndexesReady`, `api/search_bm25.go`), with `keywords_only` too, since its keyword lists read the `bm25` indexes; a search at a past time reads none of them and is not refused.
Each process reads the catalog on each search of the present until it reads every index built, and then no more, since nothing drops one at run time.
A build holds `SHARE UPDATE EXCLUSIVE` on `search_items`, which no read or write waits on and which holds up an autovacuum, an `ANALYZE` and DDL of the table.

For a test, `DISPATCH_TEST_SEARCH_INDEX_BACKGROUND=1` has the boot read the table as past the limit and `DISPATCH_TEST_SEARCH_INDEX_RETRY` shortens the task's minute, both only under `DISPATCH_TEST_HOOKS=1`; the configuration reference describes both settings.
Open's template of `storetest` and the store package's own head template are built with the indexes, so every database a Go test clones from them holds them, and `dispatch-seed` builds them on its empty database before it seeds, unless `--no-migrate` leaves the schema and its indexes to its caller.
The local database script refuses a server with `pg_textsearch.compress_segments` on.

**Keyword search.**
A query Postgres's query parser cannot hold, more than about 30 dashes before one word, is refused `400 INVALID_QUERY` (`searchQueryTooComplex`), since that parser holds at most 32 pending operators.
A search of the present ranks its keyword half by BM25:
a question of plain words matches an item that holds any of them, and BM25 gives a rare word more weight than a common one and an item that holds more of the words a higher score, so the item that holds all of them leads.
The keyword candidates come from `bm25` indexes over `search_items`, each with the configuration `english`, k1 1.2 and b 0.75, pg_textsearch's defaults, one partial index a kind, which the boot builds after its migrations:
the read takes the best `contracts.SearchKindDepth` matches of each asked kind's `text` from that kind's index (`search_items_bm25_issue` to `search_items_bm25_message`), and the best of each issue's and document's `name` (`search_items_name_bm25_issue`, `search_items_name_bm25_document`).
One index a kind keeps each kind's own best matches when another kind holds many better ones, where one index over every kind filtered a rare kind out row by row.
Each kind's index scores on its own kind's statistics, so the read scores every candidate on the indexes over every kind's text and name (`search_items_bm25`, `search_items_name_bm25`), which index the expressions `text || ''` and `name || ''` so that no ordered scan can choose them.
The body list holds the candidates of the text scans by their text's score.
The title list holds every candidate whose name holds every word of the question, by its name's score and then its text's, so a match in a title weighs more than one in a body, and among names that score alike (every spec document is named spec) the best text leads.
It reads the question's words as `store.SearchNameWords` writes a name's, in lower case and apart at a dash, an underscore, a dot and any space, bound beside the question (`searchBM25ReadArguments`), so `SRCH-1042 controller` finds the name `srch 1042 controller`.
Where at most `contracts.SearchKindDepth` names hold every word, the read takes them from a Boolean scan of `search_items_name_bm25` (pg_textsearch's `@@`) rather than from the name scans, which read the names that hold any word in score order and hold back each that lacks one (`searchBM25FewTitlesScan`):
on a copy of production's shape, 701,617 items, the document name scan read 25,907 names for `write the spec for legion` to answer 3, 11.8 s from a cold cache, and the read then ran past the search's 15 s bound.
Where more names hold every word, the name scans run, and stop at their depth.
Scoring a candidate reads and parses its whole text, about 120 ns a character, so the read scores each candidate once, whichever lists hold it: the 700 candidates of `spec` on that copy hold 3.84 million characters, and scoring them is 465 ms of a read of about 550 ms warm.
The read of those indexes is a statement of its own at the top level of its query, run before the statement that ranks the page in the same REPEATABLE READ transaction, so both read one snapshot (`searchBM25ReadSQL`, `readBM25`, `beginSearchScan`):
pg_textsearch 1.5.1, the version Cloud SQL offers, takes its ranked top-k path only there or in a subquery of its FROM, and the same ordered scan took 5.4 ms as a statement and 512 ms inside a CTE on a corpus of 74,500 items.
The read runs with the question as a literal and with sequential scans, bitmap scans and sorts off inside a savepoint it rolls back, since on another plan pg_textsearch answers non-matching rows at score 0 or sorts by a value one for every row;
each list holds only items whose vector holds a word of the question.
The savepoint also sets `default_text_search_config` to `english`, the configuration pg_textsearch requires of a Boolean scan of its indexes, which parses the left side of `@@` with that setting.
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
A search of the present reads the table through its search indexes, and refuses with `503 SEARCH_ITEMS_NOT_FILLED` until the fill is recorded done (`searchItemsReady`) and while any of those indexes is still being built (`searchIndexesReady`).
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
`keys`, `numnode`, `meaning_slot` (an interactive search's wait for a meaning slot, listed only where all four were held when it came: `ok` where one came free within 2 s, `timed_out` where none did and it searched by keywords alone), `embed`, `statement`, `keyword_fallback` (the keyword read right after a meaning statement its bound ended, whose own step ends `timed_out`), `post_marks`, and on a route `asks_at_cut` and `display`.
A record an older build stored can also hold `rarest_words` and `broadened_statement`, the steps of its second search over the question's rarest words.
The `fallback_reason=none` filter includes records of shape `keyword-busy`.
The access log's `search_shape` is `keyword-busy` for this fallback, including at a past time.
The search coverage statement's timeout leaves its counts unknown, not zero.
