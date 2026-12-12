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

**CI runs each forward migration that a change adds on its merge base's schema while sessions hold the newest release's locks.**
The CI router's job `dispatch-migration-locks` runs on a pull request wherever the configured plan reaches its targets, every migration under `internal/dispatch/store/migrations` among them, and in every merge group, which requests each configured population whole; `ci-ok` passes only when it passes.
It runs the steps of `.github/workflows/ci-job-dispatch-multiprocess.yaml` with `job: dispatch-migration-locks`, and `.github/ci/pull-request-held-back.json` holds no part of it back on a pull request.
Its configuration in `.github/ci/configurations.json` holds `//packages/envoy/cmd/dispatch-migration-locks:dispatch-migration-locks_test` and `//.github/ci/jobs:dispatch-migration-locks_steps`, which declare the check's source closure, embedded migrations and step inputs.
The job builds and runs the native check, then runs its reached test targets through `.github/actions/bazel-test`, including after a failed check.
Its base is `git merge-base HEAD origin/main`, on a pull request and in a merge group alike, never `merge_group.base_sha`.
It judges each `.up.sql` file that the change adds under `internal/dispatch/store/migrations` since that base.
Where the change adds none, it prints `no forward migration added` with the two commits it compared and passes without opening a database.
Otherwise it applies every migration file of the base, read from the base commit, to an empty PostgreSQL 18 database through the runner (`MigrateSet`), as setup:
the log names each setup file, and the job judges none of their locks.
Then it runs each added migration, one at a time and in the runner's order, on file copies of that schema with the added migrations before it applied.

The newest release is the commit that `packages/envoy/scripts/build-dispatch-build.sh --previous-release --resolve` prints:
the newest `legion-envoy-v*` tag that is an ancestor of the merge base, which CI job `dispatch-two-builds` builds as its previous release.
Sessions hold each existing table that the migration touches and that the release uses.
The typed reader of `internal/pgmigrate` and the locks of a first run with no holder give the tables the migration touches, with their views, column defaults, inheritance, triggers and foreign keys.
The release's non-test Go and SQL function bodies under `cmd/dispatch` and `internal/dispatch`, read at its commit, give the tables it uses through the same catalog reader.
Each operation follows its own inheritance and partition rules; an UPDATE that moves a row includes its DELETE and INSERT trigger effects, and MERGE follows its UPDATE and DELETE foreign-key actions separately.
Relation selection keeps all potential foreign-key dependencies.
Static row counting for `one-table` excludes only automatic foreign-key paths ruled out by a plain top-level UPDATE's assigned columns.
An earlier write of the same resolved table, including an indirect write, keeps later UPDATE foreign-key row evidence because PostgreSQL can recheck an unchanged key written in the same transaction.
Triggers, rules, generated columns, schema changes and unknown operations keep that counting conservative, even on empty tables.
The reader follows PostgreSQL 18's rewrite of direct, undecorated, unqualified multi-array `unnest(...)` items in `FROM` into single-array `pg_catalog.unnest(...)` calls.
It still follows dependencies inside every argument and resolves other call forms normally.
An unresolved function still keeps every existing table and reports the fallback reason.
The reader keeps relation lookup precise for settings known to leave name lookup and SQL text parsing unchanged: `lock_timeout`, `statement_timeout` and `synchronous_commit`.
That list applies to `SET` and `RESET`, PostgreSQL's builtin `set_config` with a constant setting name, and function configuration.
`synchronous_commit` changes WAL durability and commit waiting only.
Unknown or lookup-changing settings, computed `set_config` names, `RESET ALL` and `DISCARD` keep every existing table and report the fallback reason, even if a later setting is known safe.
Relation precision does not establish a lock bound: every runtime builtin `set_config` call still makes that bound unknown.
A call that the catalog resolves to PostgreSQL's own `nextval(regclass)` requests `ROW EXCLUSIVE` on the sequence that its constant argument names, resolved as a `regclass` input reads the text, quoting, schema and OID included, without running the migration or its DDL event triggers.
A function of another schema or argument type that is named `nextval` is read by its own body alone.
An argument that is not a constant, or text that names no relation the catalog holds, one the migration itself creates among them, keeps every existing table and reports the fallback reason.
`CREATE TABLE` and `ALTER COLUMN SET DEFAULT` store column defaults without running them, so a `nextval` there advances nothing and takes no `ROW EXCLUSIVE`.
They take `ACCESS SHARE` on a relation that a default names as a `regclass` constant, and the reader requests that lock on the sequence of a `nextval` whose argument is a string bare or cast to `regclass`.
A string cast to `text` first, or an argument computed at run time, names its sequence only when the default runs, so the definition adds no sequence lock or fallback; a later write reads the stored calls as calls that run.
A relation name that the release builds at run time keeps every existing table.
Go string constants are folded in their lexical scope and through unshadowed package imports; runtime parameters, variables and fields cannot borrow a same-name constant to hide an unresolved relation.
The reader resolves the index of a marked `DROP INDEX CONCURRENTLY IF EXISTS` by its exact name, quoting and schema included, so an index of that name in another schema is not its target.
A target that exists gives the drop `SHARE UPDATE EXCLUSIVE` on the index's table.
A target name that resolves to a relation other than an index keeps every existing table and reports the fallback reason.
Where the schema holds no relation of the target's name, the drop requests no lock of its own, but the statement still runs in every run.
Its other effects, such as the SQL of a DDL event trigger that it fires, still give their existing tables through the reader and the first run's locks, and those tables get their runs and verdicts as any other.
A table that the migration creates gets no session.
The log lists the selector's inputs and the tables it kept.
Each kept table gets two runs, each with fresh runner processes:
a holder run, in which a READ COMMITTED reader holds `ACCESS SHARE` and a writer holds `ROW EXCLUSIVE` on the table from before the migration starts, and an unheld run with no holder.
In both runs, reader and writer probes run back to back until the migration's transaction ends, each probe a short transaction of its own, timed from its send to its return.
Each granted-lock probe stream sends one terminal probe after the observer sees the transaction end only when its latest completed probe timed out.
That terminal probe keeps the probe's unchanged lock timeout and is never retried.
This records the release after a timeout without treating a probe first sent after the end as evidence of the hold.
A terminal probe that times out, fails or is observed waiting keeps its measurement and verdict but names no ended transaction, since a later transaction can already hold a lock there.

Each added migration gets five verdicts for four rules, since the read bound has two:

- `one-table`: no transaction holds or waits for `SHARE` or a stronger lock on more than one kept table, or writes or locks rows of more than one, its fills and the writes of its tables' triggers included.

- `every-page-list`: no `ACCESS EXCLUSIVE` lock, requested or held, on a table of `../../../cmd/dispatch-migration-locks/every_page_tables.json`, the committed list of the tables every page reads, each with its source.
  The list holds `messages`, `server_processes` and `projects`;
  the tables the Inbox count and unread replies read (`asks`, `issues`, `artifacts`, `user_ask_snooze`, `user_agent_read`, `user_agent_state` and `user_agent_reply_read`);
  and `people` and `user_sessions`, which the identity path reads on every signed-in browser request.
  The common live socket checks whether the page build is retired through `processes.Live`/`selectLive`, which also reads `server_process_excerpts_owed_by_document` and `server_process_keyword_spec_vectors`.
  The browser suite's `packages/dispatch/e2e/every-page-tables.e2e.ts` replays every request common to two pages sharing only the shell through `POST /api/v1/statements/_test/read`, and fails, naming the request and table, where a table the request reads is not on the list.

- `read-probe`: no reader probe waits, in one attempt, longer than the request's lock bound plus 500 ms.
  Each reader probe's own `lock_timeout` is that bound plus 1.5 s, so a longer wait is seen.

- `hold-timer`: no lock that blocks the release's reads or writes is held more than 500 ms from its grant to the end of its transaction, by commit or rollback, apart from the wait before the grant.
  Each transaction of the migration is timed on its own, each batch of a fill among them.
  The grant is bracketed by observations every 10 ms, and the job judges the upper bound of the hold, with no allowance.

- `write-bound`: no request that blocks writers runs under a lock bound that is unknown, zero or above 500 ms, and no writer probe, whose own `lock_timeout` is 500 ms, times out, also while the migration holds a granted lock until its transaction ends.

PostgreSQL can clear a transaction's local id before releasing its last locks, leaving `pg_locks.virtualtransaction` rows ending in `/0`.
`observerSQL` materializes `pg_locks` once per observation and reads each backend's granted `virtualxid` `ExclusiveLock` target (`pg_locks.virtualxid`), which identifies `<slot>/0` rows from that same snapshot when the backend slot matches unambiguously without conflicting live identities on that backend.
Samples taken after `virtualxid` cleanup keep the existing continuous-identity and raw-drop-track rules.
The observer and hold reducer read a remaining granted cleanup row as part of the preceding identified transaction only for a lock that transaction was observed holding granted, with the same relation, lock type and mode.
Its backend pid, backend slot and nonempty `xact_start` must match across consecutive observations.
A sample that mixes the transaction's own valid virtual transaction with its cleanup rows is read the same way, including locks its own valid rows show granted in that sample.
A different real virtual transaction or conflicting identities prevent correlation.
The transaction's end includes eligible cleanup, and its held locks and acquisition waits stay measured.
Distinct real virtual transactions remain separate even when they share a backend or statement start.
Every unmatched cleanup row keeps its raw key and conservative lock evidence; it starts no probe stream as an independent attempt.
Unresolved cleared relation `ACCESS EXCLUSIVE` rows and drop-target evidence are never correlated across observations, including readings whose drop-target state is unknown.

The rules read a lock on an index, a TOAST table or an owned sequence as a lock on its table.
One hold is read on the index instead: a marked concurrent drop's `ACCESS EXCLUSIVE` on its own target index, in one transaction of one backend (its pid and virtual transaction), once that hold is confirmed.
PostgreSQL commits the index dead (`pg_index.indislive` false) in the drop's second transaction and takes that lock only in its third, so it is the drop's last `ACCESS EXCLUSIVE`, on an index no session can use any more.
Either of two records confirms the hold.
The scratch database's drop audit, an event trigger on `sql_drop`, runs inside the drop's last transaction and records that backend and transaction holding the lock on that exact index; its own time is inside the hold the job measures.
Or one observation, a statement whose catalog snapshot precedes its read of `pg_locks`, finds that hold granted with the index dead or gone.
Once either confirms the hold, the whole hold is read on the index: an observation of it that found the index live read a snapshot taken before the dead state's commit.
An observation that finds that lock with the index live or of unknown state is followed at once by one more whole observation, never by a catalog query of its own.
A hold that neither confirms stays on the table, even beside a confirmed hold of another transaction or backend, before it or after it.
A drop audit record of another index, another mode or a lock not granted confirms nothing, and neither does an observation that finds the request still waiting.
An observation whose virtual transaction is empty or ends in `/0` and that no granted `virtualxid` `ExclusiveLock` target of its own read resolves names no hold the drop audit can confirm; it is read on the index only where it finds the lock granted with the index dead or gone itself.
One residual commit-cleanup sample can still reach that state: a poll whose `pg_locks` read lands after PostgreSQL's `VirtualXactLockTableCleanup` clears the backend's `virtualxid` row and before `LockReleaseAll` finishes releasing its relation locks, while that statement's snapshot still precedes the drop's commit of the dead index.
Without a `virtualxid` row in that same snapshot, no evidence from that read names the transaction, and confirming it from the drop audit or from a second catalog read would correlate across time and weaken the check, so the job still judges it on the table.
That limit closes safe: in that rare case a compliant concurrent drop can be refused, while an unsafe hold still never passes.
A live or unknown cleanup sample cannot borrow or veto the identified transaction's drop confirmation, and a dead or absent cleanup sample cannot confirm another track.
The commit audit's records are kept apart from the drop audit's: none confirms a hold or vetoes one a drop audit record or granted dead-or-gone observation confirms.
Every other lock on an index stays on its table: another mode on the target, any lock on another index, and every index lock of a migration that is not a marked concurrent drop.

A request's lock bound is the last `set` or `set local` of `lock_timeout` before its statement in the migration, else the runner's five seconds (`pgmigrate.LockTimeout`), or a concurrent build's or drop's five minutes (`pgmigrate.IndexBuildLockTimeout`).
A `reset`, a `set … to default`, a `discard`, a `set_config` call, a dynamic `execute`, or called code that can change `lock_timeout` leaves the bound of each later request unknown until a later `set`.
Each failure names the migration, table, lock mode and rule, with its remedy:
`set local lock_timeout = '500ms'` in the migration before the statement for the write bound, and one transaction per table, or a table of its own, for the other three rules.
The step summary names the base, newest release's commit, setup files and, for each added migration, each table, lock mode, request's bound, wait and verdict.

With one session holding its lock, the job proves at least three distinct target-migration attempts and every further attempt the shared production `LockTimeoutRetryBudget` allows, until the runner's own terminal budget refusal and failed process exit.
The three-minute budget uses the real clock and is shared by version-table preparation and all migration steps through one invocation-selected `Locking.ForRun`.
Timed-out attempts, their diagnoses and pauses spend it; successful work does not.
Pauses start at two seconds, double to four and eight seconds, then stay at ten seconds.
A refusal can mean the next pause would exceed the budget, or that a pause woke after it.
The latter logs the previous attempt again, not a new attempt.
The proof counts distinct attempt numbers and matches the terminal reason, valid spent/budget evidence and last target lock failure to the final process error.
Caller cancellation after three attempts while budget remains, watchdog termination and observer failure never prove exhaustion.
The child watchdog fails a hung run rather than releasing a holder to make a retry pass.
The summary keeps each distinct attempt's number, phase, effective timeout, spent and remaining budget, terminal reason, failed exit and elapsed wall time.
Elapsed wall time is reported separately, never as budget spent; measured added CI time per bounded-retry run belongs in the pull request body.

A transactional migration takes its proof from a holder run that already exhausted the production retry budget.
Where release traffic blocks none of its statements, the proof blocks the statement directly where its shape allows, otherwise holding an existing touched relation `ACCESS EXCLUSIVE` in a transaction it rolls back.
The retry proof prefers top-level SQL targets over dependency-inventory neighbors; called-code-only migrations keep the conservative fallback.
It picks the holder's statement by relation kind:
`LOCK TABLE` for a table, foreign table or view, `REFRESH MATERIALIZED VIEW … WITH NO DATA` for a materialized view, which runs none of its query, and `ALTER SEQUENCE … OWNER TO` its catalog owner for a sequence.
Keeping the sequence's owner preserves its ownership link while PostgreSQL takes `ACCESS EXCLUSIVE`; plain reads, `nextval` and early-bound default references then wait.
Safety rules still map an owned sequence to its table, but the retry proof holds the actual sequence where the SQL requests no lock on that table.
The log names each holder's role (`current_user`).
A refused holder statement fails the run with PostgreSQL's error and that role.
A transactional migration whose only existing relation is `schema_migrations` fails its proof, since a holder there blocks version-table preparation rather than the target migration.
An `ACCESS EXCLUSIVE` holder can block the runner's first lock before migration SQL is sent; the log names that phase and does not claim the later SQL ran.
A concurrent build's proof, and an existing-target concurrent drop's proof, hold a writer on the index's table.
An absent-target drop's proof holds an existing relation other than `schema_migrations` that the statement's other effects touch, blocking their SQL inside the drop's attempts.
Only the separate concurrent-index retry proof's failed process sets `IndexBuildTimeout` to one second (`apply --index-build-timeout`).
It leaves the transactional timeout, real clock and production retry budget unchanged.
Every safety run and every fresh ordinary restart keeps production settings, including the five-minute index bound.
The log names `safety_index_timeout` and `proof_index_timeout` apart, and labels `index-build` and `concurrent-drop` phases with the actual invocation bound.
This proves retries and restart, plus INVALID-index cleanup for a build, without measuring production's five-minute wait.

After the failed child and before holder release, the job requires no row of the target version in `schema_migrations`, no schema-fingerprint change for a transactional migration, and the original concurrent-drop target still present by OID, possibly INVALID.
Only then does it release the holder and start a fresh ordinary process on that exact failed-attempt database, without rebuilding it or removing partial state.
The fresh child must execute the migration and record exactly one complete version row with its recorded identity, checksum, applied checksum and applied time.
A build also requires its finished `CREATE INDEX` event audit and no INVALID index left.
A drop requires the version commit audit and target absence by name and original OID, not a CREATE INDEX audit.
Where discovery finds no existing touched relation, the job takes no retry proof and requires the complete statement, including called effects, to apply and record its complete version.
An absent-target drop with no discovered other effects must also leave the schema unchanged.
Existing effects with no supported SQL blocker distinct from version-table preparation fail the retry proof.

The test hook `POST /api/v1/statements/_test/read`, mounted only with `DISPATCH_TEST_HOOKS=1`, accepts `{method, path, frames}` and replays one local GET with the caller's credentials through the real handler chain.
It answers `{method, path, status, error_code, statements, relations, reasons}`.
The statement texts omit argument values, include request-derived detached work, and exclude unrelated server work.
Relations include reads, writes and locks through views, functions, triggers and foreign keys; an unresolved statement selects every existing table and reports why.
For `GET /ws/live`, a temporary loopback listener uses the already-created router, including its outer middleware and real GET route matching, replays every captured subscribe frame and waits for its first answer.
A redirect or missing route is not an upgrade.
Socket replay supports only `events` subscriptions with distinct nonempty `sub` identifiers, whose initial SQL finishes before `events_start`.
Malformed frame JSON, non-subscribe frames, other view kinds, and missing or duplicate `sub` values are `400 INVALID_BODY` before a socket opens.
Delivery-view SQL runs on the shared hub's lifetime outside the replay recorder, so the hook refuses it instead of reporting partial reads as complete.
This restriction changes no real `/ws/live` view.
The browser must discover every common request and subscribe kind and replay every captured frame; an unsupported common kind fails the check rather than being filtered out.
A method other than GET, a nonlocal path or replay of the hook itself is `400 INVALID_BODY`; an `Idempotency-Key` keeps nothing.
The returned status and error code are the replayed request's own.

From `packages/envoy`, `go run ./cmd/dispatch-migration-locks check --database-url <url> [--repository <dir>] [--summary <file>]` checks the checkout at `<dir>` (default `.`), which needs `origin/main` and release tags fetched.
The URL names a PostgreSQL 18 server whose superuser can install the scratch event-trigger audits; the job also needs the base migrations' vector and btree_gin extensions.
The check creates and drops its own databases; a change with no added migration needs none.
`--summary` appends Markdown to a file such as `$GITHUB_STEP_SUMMARY`.
The check exits 0 when every added migration passed or none was added, 1 when a rule or migration failed with its cause, and 2 when it could not take the check.
`apply` is the child runner process, not a command to run by hand.
The job reads nothing of production and judges added forward migrations only.
The separate `edited-migrations` check requires a file for every base version and permits edits preserving its first identity and ordered compatible `replaces` history (`../../../cmd/dispatch/README.md`, "A recorded version under another file").
Production can lag the base and apply its pending migrations before the added one; each migration added after this job became required passed it.
Production can also drift from the base, for example by an INVALID index, or serve another build.
That drift, that build, real data and production's hold times stay the rollout's checks.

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
Each kind's index scores on its own kind's statistics, so the read scores candidates on indexes over every kind's text and name (`search_items_bm25`, `search_items_name_bm25`), which index the expressions `text || ''` and `name || ''` rather than the columns. The score scan orders by `text || ''` to select the all-kinds text index; the title list uses the name index for a Boolean scan and for scores computed from names.
The body list holds the candidates of the text scans by their text's score.
The title list holds every candidate whose name holds every word of the question, by its name's score and then its text's, so a match in a title weighs more than one in a body, and among names that score alike (every spec document is named spec) the best text leads.
It reads the question's words as `store.SearchNameWords` writes a name's, in lower case and apart at a dash, an underscore, a dot and any space, bound beside the question (`searchBM25ReadArguments`), so `SRCH-1042 controller` finds the name `srch 1042 controller`.
Where at most `contracts.SearchKindDepth` names hold every word, the read takes them from a Boolean scan of `search_items_name_bm25` (pg_textsearch's `@@`) rather than from the name scans, which read the names that hold any word in score order and hold back each that lacks one (`searchBM25FewTitlesScan`):
on a copy of production's shape, 701,617 items, the document name scan read 25,907 names for `write the spec for legion` to answer 3, 11.8 s from a cold cache, and the read then ran past the search's 15 s bound.
Where more names hold every word, the name scans run, and stop at their depth.
The read can take a candidate's text score from an ordered scan of `search_items_bm25` (`bm25_get_current_score()`), or score its text directly (`api/search_bm25.go`, `searchBM25ReadSQL`). Computing a score from text reads and parses all of it, about 108 ns a character, and that was 485 ms of a 500 ms read of `outbox latency` on the load test's seed and 465 ms of a read of about 550 ms for `spec` on a copy of production's shape.
The index stores scores as float4. For a row still in the memtable it uses the exact document length; for a spilled row and for text rescoring it uses a fieldnorm-rounded length, exact only through 40 tokens. Scores can differ by percent, so a spill can change a row's rank without an edit. With an average length of 300, the difference is about 1.3% at 95 tokens and 6% at 2,500 tokens. The list's other keys (`written_at`, kind, id) order equal scores.
A name is short, so the title list still scores names from their text.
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
