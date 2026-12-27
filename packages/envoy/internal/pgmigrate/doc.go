// Package pgmigrate holds what Envoy's two PostgreSQL migration runners share:
// Dispatch's (internal/dispatch/store) and the secrets broker's (internal/cipher/store).
// Both record applied migrations by version and file identity, apply every pending version
// in numeric order, and bound the waits for locks that can hold up reads and writes. Dispatch's
// starts a database that records no version from its set's baseline instead, as Baselines below
// says.
//
// # Loading a migration set
//
// Before opening a migration transaction, the runners read their entire embedded set with
// [LoadBuilt]. [Load] refuses the set and reports the problems it finds when:
//
//   - Two forward files share a version. Keep the version on the file that merged to main
//     first, since a database may have applied it, and give the other files versions under
//     the set's naming rule (migrationid.Check or pgmigratetest.CheckNumberedOneToN).
//   - An entry is a directory or is not named <version>_<name>.up.sql or
//     <version>_<name>.down.sql. A down file is a rollback script an operator runs by hand,
//     is not applied at boot and needs an up file with the same stem.
//     Migration-census companions are not admitted.
//   - A version is not decimal digits of a positive number that fits in a bigint.
//   - A forward file or a rollback script cannot be read. The loader reads each down file onto
//     its forward migration (Migration.Down) and applies none.
//   - A replaces line or non-transactional marker breaks the rules below, or the marked
//     statement is neither an admitted concurrent index build nor an admitted concurrent drop.
//
// [LoadBuilt] omits only the parse of each marked statement with libpg_query's WebAssembly,
// which costs about 1.7 s of CPU and 220 MiB of heap to compile in a process, ten times that
// time under -race. The stores' tests run [Load] on the embedded sets. At boot
// [ExecNonTransactional] reads a pending marked statement with this package's own scanner of
// Postgres's SQL (scanConcurrentIndex) when its turn comes, so a bad statement can fail at its
// turn after earlier pending migrations have applied.
//
// Both stores embed with all:, which includes names starting with an underscore or a dot.
// An embedded editor swap file therefore fails the load until it is removed and the binary is
// rebuilt. Symlinks, .git and names that Go's embed rules exclude never reach the loader;
// the stores check those separately with pgmigratetest.CheckEmbedsEveryFile.
//
// # Baselines
//
// A baseline is a file of a set whose first line is -- pgmigrate:baseline: it holds the schema and
// rows a prefix of the set builds, for a database whose version table records no version. Its
// next two lines name the commit of main whose files it was cut from (-- pgmigrate:from) and the
// release its proof migrates first (-- pgmigrate:release), and each -- pgmigrate:covers line after
// them names one file it covers, in version order, with the identity and applied text a runner
// records of that file ([CoveredRecord]). The files it covers stay in the set, unchanged: it names
// them, never a range of versions, so a file merged later with a lower version stays an ordinary
// file it does not cover. [Load] refuses a header out of that form, any of its directives on
// another line of any file, a covered file the set lacks or whose file refuses its pinned identity
// or applied text, a covered version at or above the baseline's own, and a newer baseline that does
// not cover each file an older one covers with the same pinned record. All are directive lines, so
// the statement rule (below) holds them byte for byte once the baseline lands.
//
// [PlanRun] decides a run over the versions it selects: those through a target, exactly the
// versions a caller lists, or every version but those a serving start defers (dispatch's
// Store.MigrateForServing). Where the version table records no version, the newest baseline the run
// selects with every version it records runs: its statements, the record of each file it covers,
// each older baseline and its own, in one transaction ([Locking.ExecBaseline], [RecordBaseline]),
// then each selected file it does not cover in version order. Every other table never runs a
// baseline's statements: it applies each selected file it lacks, as before, and records each
// selected baseline once every file the baseline covers is recorded. The version table decides,
// never a look at the schema, so a table that records only a version a later release wrote runs no
// baseline. Dispatch's runner reads the table again under its advisory lock before it runs a
// baseline, and, once the baseline's transaction commits, vacuums each table it rewrote under that
// lock ([Locking.RetryTableLockTimeouts], dispatch's store.applyPending). [Exec] refuses a
// baseline, so the broker's runner, which plans none, applies none.
//
// # Recording versions and identities
//
// Dispatch records each applied version in schema_migrations; the broker uses
// broker_schema_migrations. Each row records when it was applied (applied_at), a file
// identity (name and checksum), and the checksum of the text that ran (applied_checksum).
// An [Identity] consists of the file name without its directory and the SHA-256 of its
// whole text in lower-case hex. [Migration.RecordedIdentity] uses the file's own identity
// if it has no replaces lines; otherwise it uses the first line's identity, the version's
// first file. The applied checksum is that of the file that ran ([Migration.AppliedChecksum]),
// but where its store names an earlier text of the version whose statements the file's are. A
// baseline's covered rows hold the values it pins, which mean what an ordinary run's rows mean.
//
// A comment edit of a shipped file changes no statement, so a database that applied the edit
// holds what one that applied the earlier text holds. A release before the edit cannot name the
// edit's text, so it would refuse a database the edit's runner created from empty, as a rolling
// update, a rollback and the two-build checks need it to boot on, if that runner recorded the
// edit's own text. So each store's runner records, for its embedded set, the earlier text its
// [EarlierTexts] names ([RecordEarlierTexts], [Migration.AppliedAs]), a text the file's replaces
// lines name, and every release whose file is that text, or names it, accepts the row. A runner
// holds only the checksums its replaces lines name, not those texts, so the store says which text
// has the file's statements. Dispatch's pre-merge check refuses an edit of a landed migration that
// changes a statement (StatementRule, below), so its runner records each edited file's first text,
// but for the few files edited in a statement before that rule, which it lists with the earliest
// text of their chain whose statements they hold. The broker's check keeps the replaces rule
// alone, so its runner records a file's own text but where it lists an earlier one.
//
// Under the runner's advisory lock, the runner creates the version table if missing.
// [EnsureIdentityColumns] reads the existing columns before adding any missing ones in
// one ALTER TABLE. The columns are nullable text with no default, so adding them changes
// only the catalog. Older runners name their columns and can still insert rows without
// the new ones. The ALTER TABLE needs ACCESS EXCLUSIVE; [LockTimeout] bounds each wait
// for it. [RetryVersionTableLockTimeouts] rolls back and retries preparation on lock
// timeout (for example, behind pg_dump); exhaustion is a lock error, not an
// identity refusal. Dispatch does this in prepareVersionTable. The broker first tries to
// add the columns in a separate, short transaction, then checks again in each transactional
// batch in case an old runner created the table in between.
//
// # Judging recorded rows
//
// Before applying anything, the runner reads the table and calls [ReconcileRecorded], which
// uses [Reconcile] to judge every row against this build's file of the same version:
//
//   - A version with no file in the set is left alone, as in a rollback to an older image.
//   - A row whose name is NULL is filled with the recorded identity and no applied checksum;
//     the runner cannot know which text ran. An empty but non-NULL name is judged as an
//     identity. Each committed fill is logged at INFO with the table, version, name and
//     checksum: pgmigrate: recorded the identity of a migration applied before the runners recorded identities
//   - A row whose identity is neither the file's own nor one of its replaces identities
//     is refused.
//   - A row whose identity passes but whose applied checksum, if present, matches neither
//     the file's text nor a replaces checksum is refused.
//   - All other rows pass unchanged, so a release that accepted them before still does.
//
// A refusal at preparation applies no migration and writes no fills. Dispatch skips the
// versions preparation already judged. For each other version, it takes the key again and
// calls [RecheckRecorded] in both apply modes. If another process has recorded that version,
// the runner judges just that row and does not reapply it. Otherwise it judges the whole
// table again before applying the migration. A refusal then starts with
// "apply migration <version>: check migration: version …"; earlier migrations stay applied.
// [Labelled] distinguishes a failed read or write during initial reconciliation from a
// refusal: "read or record what schema_migrations records, none applied: …" for Dispatch,
// with no direction to reset the database.
//
// # Refusal messages and recovery
//
// [Refusal.Error] owns the identity and applied-text refusal messages and their variants.
// A refusal names the recorded identity, this build's file and the accepted replaces identities.
// It offers valid replaces lines in the order required below, or says that no such line can name
// the recorded identity or applied text and a reset is the only remedy.
//
// Reset a disposable database that ran another branch's or commit's migration text that this
// build refuses. A replaces line accepts the existing schema and repairs none of it. A schema
// edit can name an earlier text only where every later release supports both schema histories,
// as the edited file's header explains and its tests demonstrate. Otherwise reset the database.
// In one history the database ran the earlier text, and in the other it ran the edit. A separate
// forward migration can support both by supplying the edit's new schema while keeping the
// earlier schema and preserving every earlier reader and writer. Accepting a checksum supplies
// none of that schema: without such support a database that ran the earlier text must be reset.
// Roll production back only to a release that ran against it. Dispatch's auto-deployer returns
// to the previous image only if no version changed (deploy/scripts/autodeploy.sh, roll_back_or_stop).
//
// For an intentional rename or edit that changes no statement (a comment, or the space between
// tokens), put the line the refusal names at the start of a line of its own, outside every literal
// and below the marker if present:
//
//	-- replaces: <version>_<name>.up.sql sha256:<hex>
//
// The line must name a forward file of the same version and a SHA-256 in lower-case hex
// (64 digits, twice sha256.Size). A trailing carriage return is ignored. An apparent replaces
// line inside a string literal, a dollar-quoted body or a continued string is refused, as is a
// malformed replaces comment, with the migration and line number. Keep existing lines in order
// and append the identity of the file before the edit. The first line stays the first shipped
// identity; the chain must also name every previously applied text. In Dispatch's store, the
// pre-merge check below refuses an edit of a landed migration that changes a statement, whatever
// its replaces lines: a change of behaviour there is a new migration.
//
// # Checking edits before merge
//
// The Bazel test //packages/envoy:edited_migrations runs the Bazel-built
// ./internal/pgmigrate/cmd/edited-migrations with --base-state, the change-base repository that
// holds each store's files at the base commit (bazel/change_base.bzl). [CheckEdits] compares the
// base and head files of each version in each store. It refuses a removed version or a changed
// file whose replaces lines do not begin with the base's lines in order followed by the base
// file's own name and checksum. This includes a comment edit or its revert: a database may already
// have applied the edited text. The built command exits 2 if it could not check; go run reports
// that as exit 1.
//
// Dispatch's store is held to the statement rule there ([StatementRule]): a head file that
// changes a statement of the base's file, token for token as Postgres reads it (a string, a quoted
// identifier and a dollar-quoted body each one token), or one of its -- pgmigrate: directive
// lines, the whole line byte for byte with each carriage return in it, or the line it stands on,
// is refused whatever replaces lines it holds. The refusal names the file, the line, and the token
// or directive line that differs, with the base's where it has one, asks for a new migration and
// offers no replaces line. So a marker line that changes from a line feed to CRLF is refused,
// although the runner reads both as marked: it reads line 1 up to its line feed less one carriage
// return (nonTransactionalHeader), so a second carriage return, or another byte after one on that
// line, makes it read the file as unmarked. The broker's store keeps the replaces rule alone
// ([ReplacesRule]), so an edit there passes with its replaces lines. Edits of Dispatch migrations
// that changed a statement and took replaces lines, such as
// 20261204090404_message_send_request_key, landed before Dispatch's store took the statement rule.
//
// The migrations a change adds to Dispatch's store are judged by the store, not here: its
// added_migrations*_test parts of //packages/envoy/internal/dispatch/store apply them through the
// runner and the guard to a database migrated from the change's base, with a row in every table,
// and read the catalog after each statement (internal/dispatch/store/README.md, "Migration
// guardrails"). This package gives that rule the guard's reader and list: [ReadPieces] for each
// statement's kind, its written target and its place, [AnySizeRefusal] for the forms refused at any
// size, [BodyDDL] for what a new entry of a list of [AdmittedTexts] lifts, and [TokenChecksum] for
// the entry's text. A format template that holds a %I is never lifted: a name a placeholder gives
// can be the relation a foreign key references or the index a constraint takes, which no rule
// could then read, so a %L or a %s stands only for a value. Among the forms refused at any size are
// a change of search_path, standard_conforming_strings or a setting the store's CI pins to read a
// statement's scans (enable_partition_pruning, constraint_exclusion,
// max_parallel_workers_per_gather, debug_parallel_query and track_counts), a change of a setting
// whose name is not one plain name, a reset all, and create or refresh materialized view, which the
// reader leaves unclassified since PostgreSQL runs the view's query before it builds its indexes.
//
// //packages/envoy:edited_migrations then runs Dispatch's store's release-order command
// (./internal/dispatch/store/cmd/release-order) with --previous-release-state, the state file of
// the change-base repository previous_release_lists, which reads the newest legion-envoy-v*
// release in the base's history (LEGION_PREVIOUS_RELEASE_SHA), whatever edited-migrations returned
// (packages/envoy/scripts/edited-migrations-step.sh), and fails where either command fails. It
// refuses a retirement of a marked build's index, a drop, rename, alter index or reindex of it, a
// rename or schema move of its table, a rename or drop of a column the index names and a table made
// again under its dropped table's name, unless
// that release lists the index as no longer owed (internal/dispatch/store/README.md, "Retired
// indexes"). It is the store's command, so this package imports nothing of Dispatch.
//
// Bazel reads the comparison commit from LEGION_BASE_SHA. The Actions job uses the pull
// request's merge base or the previous main tip on a push.
//
// CI also runs packages/envoy/scripts/squawk-migrations.sh against that base. It selects only
// added .up.sql files under packages/envoy migrations directories, outside testdata,
// not existing edits or .down.sql files. The first line selects the transaction mode
// or marks a baseline dump to skip. The script refuses control characters in added
// file names before invoking Squawk. The repository's .squawk.toml owns the lint rules.
//
// # Limits of identity checking and the versions command
//
// A release cannot accept later text that it has never seen. It can refuse a database a later
// release migrated from empty or a database that skipped the release which shipped the first
// text and is rolled back to that release. A database migrated forward in release order keeps
// the applied checksums that the earlier releases accepted. A later fill records the first
// identity and no applied checksum, so an older release in that chain can boot against it.
// This also means the first identity-aware boot cannot detect an edit applied before identities
// were recorded. If a branch's edited file does not declare main's first identity, its first boot
// fills a NULL name with the branch's own identity, which main can refuse. If the edit declares
// main's first identity, main accepts the fill because it records that identity and no applied text.
//
// Run DATABASE_URL=<url> envoy-dispatch versions as a one-off task with the image about to roll
// out. envoy-broker versions uses the broker's database sign-in. Both use [CheckVersions] to
// report, in a read-only transaction, what the next boot would do with each row. They exit 1 if
// any recorded version has no file, any row is refused, or the table has no rows or does not
// exist on the connection's search_path (NOTHING CHECKED). A search_path that names no existing
// schema is an error, exit 2. A recorded version with no file is reported here even though boot
// leaves it alone.
//
// # Non-transactional migrations
//
// The marker -- pgmigrate:non-transactional must be exactly the first line. A marker on a line
// of its own elsewhere is refused because the file would otherwise run in a transaction.
// [concurrentIndex] admits exactly one CREATE INDEX CONCURRENTLY IF NOT EXISTS or CREATE UNIQUE
// INDEX CONCURRENTLY IF NOT EXISTS, or one DROP INDEX CONCURRENTLY IF EXISTS of one index with
// RESTRICT, the default. A build without CONCURRENTLY, IF NOT EXISTS or a name, unique or not,
// a drop without CONCURRENTLY or IF EXISTS, a CASCADE drop, a drop of multiple objects or of
// anything but an index, multiple statements and every other command are refused.
// At a migration's turn [ExecNonTransactional] refuses an empty file or a file with multiple
// statements before it runs SQL, and its scanner requires the build head CREATE [UNIQUE] INDEX
// CONCURRENTLY IF NOT EXISTS <name> ON [ONLY] <table>, from which it takes the index's name and
// table and whether it is unique, or one DROP INDEX CONCURRENTLY IF EXISTS <one index>
// [RESTRICT], which runs as written. Postgres refuses the rest of what [Load] refuses when it runs
// the statement, after a build's leftover check below.
// TestTheScannerReadsEachMarkedMigrationAsConcurrentIndexDoes holds that reading to libpg_query's
// on every marked migration of Dispatch's set and on unique builds, and
// TestTheScannerRefusesEachShapeConcurrentIndexRefuses holds the scanner to refusing each shape
// libpg_query's reading refuses that it lists.
// [ReadStatements], the statement reader, runs on the same scanner and calls no libpg_query; the
// broker's runner calls none of it. TestReadStatementsReadsEachMigrationAsLibpgQueryDoes holds its
// reading to libpg_query's on every migration of Dispatch's set, bodies included.
// The target reader consumes each mandatory write, TRUNCATE, LOCK TABLE or ANALYZE target or
// classifies the statement as Unclassified; it never admits a statement after losing a target.
// ONLY parentheses, inheritance stars and qualified keyword names remain distinct from command
// option tails. A partial template name keeps a literal schema qualifier or an unknown schema
// placeholder, which cannot prove public confinement. Unqualified and literal-public object
// placeholders remain supported, except that a write, TRUNCATE or LOCK TABLE target takes a
// literal public qualifier (public.%I): the reader keeps that qualifier's provenance before name
// equality folds public and absence together, and an unqualified dynamic target is refused at
// any size. Complete-query parentheses retain SELECT INTO creation identity;
// subqueries and PL/pgSQL variable INTO do not become creations. PL lookup and INTO ownership
// use raw lexical categories before Unicode identifier decoding. Classification, calls and
// setting arguments then consume the same surviving SQL. Original token identities keep
// declaration and object marks valid across preparation; duplicate or malformed targets are
// Unclassified. Calls exclude placeholders only in proved object-name slots.
// An unknown final %I in dotted field notation (a.%I, (expr).%I) is refused as a possible callee.
// Cursor aliases share the scoped cursor capability; a local %TYPE copy keeps target kind but
// grants no declared-integer template permission. Bare SQL value-function keywords are SQL
// expressions rather than references to same-named variables. Static SQL field projections add
// possible unqualified unary calls; proven PL datum fields and column-only positions do not.
// A cached body reading is keyed by language, body, parameter facts, trigger context and routine
// qualifier; the body's lexical bindings are derived when it is read.
// Referenced tables remain structured targets of CREATE TABLE and ALTER TABLE column or
// constraint additions.
// Clause recognition distinguishes qualified identifiers, aliases and nested expressions from
// syntax keywords. Routine headers establish the body boundary before delimiter matching, so
// argument signatures and option values cannot open a SQL body. A Unicode literal's optional
// UESCAPE is part of its extent even where the reader does not decode it; undecoded language and
// body values yield a refusal, not a definition with missing decoded facts. SELECT and RETURNING
// output items prove a continuation's grammatical role before consuming it: a legal
// keyword-shaped label stays a label, a started mandatory production must complete, and completed
// forms share bounded postfix syntax, preserving conflict and creation targets. An INSERT's source
// ends before its separate conflict tail; joins and qualified names keep their roles there.
// A template query's clause production establishes mandatory facts and placeholder permissions
// together for every permitted rendering, including nullable integer gaps and keyword-shaped
// identifiers. A partial or failed production withdraws both. Judged statements admit integer
// data outside their object-name and bound slots only through a complete value production.
// FLOAT precision uses PostgreSQL's integer-literal syntax and the range 1..53; an incomplete or
// invalid precision supplies no overload identity and cannot replace a definition.
// The setting reader canonicalizes string-valued SET SCHEMA to search_path for settings, role,
// user and database changes, and routine options. A routine's option follows its search_path
// policy; identifier-valued SET SCHEMA moves the routine. Unreadable values and templates refuse.
// Expression and SQL BEGIN ATOMIC scopes share one bounded reader: a complete scope ends after
// its matching closer within the caller's interval; an unfinished scope never becomes a successful overrun.
// Partial expression classification preserves mandatory relation, schema and partition facts;
// an unread mandatory fact makes the statement Unclassified at every table size. The generated
// oracle compares mandatory facts even where size classification remains partial. A named type
// remains distinct from a compound built-in unless its full syntax matches.
// [Overloads.Read] keeps deterministic top-level replacement semantics. [FunctionDefinitions] owns
// possible executable-body candidates and type-name moves as an unordered set for each executing
// piece. A later deterministic definition replaces a candidate only while its argument-type
// bindings are unchanged; dormant declarations contribute none until called.
// [FunctionBodies] keys each cached body reading by the complete routine scope it consumes,
// not overload identity: parameter names, modes and types, trigger records and the qualifier.
// Integer eligibility requires a complete built-in type and the innermost binding; handler
// SQLSTATE and SQLERRM are text, and cursor-loop variables retain record-field targets.
// [FunctionBodies.FollowedRetainedCalls] exposes roots a trigger registration retains, allowing
// the guard to refresh their future effects after later definitions in the run.
// [Touches] keeps storage effects separate from changes of relation identity, kind or topology, so
// touching an ordinary parent's storage does not make its next index build touch descendants.
// Dispatch commits an unmarked migration and its version together. For a marked migration,
// it holds the migration key's session advisory lock on an owned connection through the
// statement and separate version insert, then closes it. Both admitted statements are idempotent,
// so a successful statement whose version record failed can safely run again.
// The broker also applies marked statements outside a transaction. It commits each contiguous
// transactional batch before the next concurrent statement, then records that statement's version
// in a separate transaction. A set with no marked file keeps one all-or-nothing transaction.
//
// Dispatch's lockMigrations (internal/dispatch/store/store.go) and the auto-deployer's
// schema_applied poll pg_try_advisory_lock in separate statements, with no transaction open
// between tries. A blocking statement holds its snapshot while it waits, so a concurrent
// index build holding the key can deadlock while waiting for that older snapshot. Dispatch
// polls in prepareVersionTable, applyMigrationOnce and applyNonTransactionalMigration.
// A mixed broker run polls for a separate session key (lockMixedMigrations in
// internal/cipher/store/store.go) and holds it across the run. Each transaction also takes the
// older broker's transaction-level key (lockAndPin). An older runner can therefore finish while
// the concurrent build runs, instead of waiting with a snapshot the build needs.
//
// [ExecNonTransactional] drops an INVALID index of the migration's own name on its target
// table with DROP INDEX CONCURRENTLY IF EXISTS, logs the drop at WARN and rebuilds it.
// An index of that name on another table in the schema, valid or invalid, is refused with a
// schema-qualified DROP INDEX CONCURRENTLY command to use if it is unwanted. A same-name
// relation that is not a plain index is reported by name and relkind for the operator to rename
// or remove. IF NOT EXISTS would otherwise silently skip the build. A unique build also refuses,
// with the same command, a valid index of that name on its target table that is not unique, which
// IF NOT EXISTS would skip over as if it were the unique index. An index with a different name is
// neither dropped nor refused.
//
// A unique build that meets two rows sharing a key fails with Postgres's unique violation, to
// which the runner adds Postgres's detail naming the key (uniqueBuildError). Its version is not
// recorded, and the INVALID index it leaves is the leftover the next attempt drops, so every
// attempt fails the same way until the rows no longer share the key. How a migration that builds a
// unique index ships is in internal/dispatch/store/README.md, "A unique index on a large table is
// built concurrently too".
//
// A marked concurrent drop needs no leftover-index check: IF EXISTS skips an index already
// gone, and another attempt finishes a drop that failed after marking the index INVALID.
//
// # Lock waits and retries
//
// Once the advisory lock is held, [Exec] sets [LockTimeout] for each transactional statement's
// lock waits, and [ExecNonTransactional] sets [IndexBuildLockTimeout] for every wait of a
// concurrent build or drop, including the drop of a build's leftover. The former is transaction-local;
// the latter is a session setting restored on return. Concurrent operations take no first lock.
// A concurrent build waits for older snapshots, and a concurrent drop for transactions holding
// locks on the table, as ShareLock waits on virtual transaction IDs. These waits do not bound whole
// transactions or attempts. The concurrent operations do not block plain reads or writes on
// the table, but can make vacuum, ANALYZE, other builds and DDL wait.
//
// [Locking.ExecNonTransactionalWaiting] keeps this bound for leftover drops, but runs the
// optional CREATE without lock_timeout and reports its holders while it waits.
// It is for a build that does not gate serving: keeping it alive avoids starting over with
// a different set of older snapshots.
//
// Before the transactional statements, [Exec] first takes SHARE UPDATE EXCLUSIVE on each
// eligible existing table that the migration may lock against autovacuum. It locks the tables
// in sorted name order and normally includes their descendants. A table touched only by
// standalone ALTER TABLE ONLY … ENABLE ROW LEVEL SECURITY gets a parent-only first lock.
// The runner takes each lock under [FirstLockTimeout], then restores [LockTimeout].
// [FirstLockTables] covers DDL targets (including REFERENCES), the tables of dropped or altered
// indexes, and the tables referenced by foreign keys of a dropped table.
// It skips new tables, tables for which the login lacks all of UPDATE, DELETE and TRUNCATE,
// and tables that a CASCADE reaches only through an inbound foreign key. DML alone takes no
// first lock. ALTER INDEX can wait on a vacuum of its table, so all its forms get the first lock.
//
// The first lock conflicts with vacuum, ANALYZE (including Dispatch's graphcensus backfill),
// index builds and some DDL, not plain reads or writes. If [FirstLockTimeout] exceeds
// deadlock_timeout, PostgreSQL can cancel routine autovacuum for the first lock, even if the
// migration's own statements use a shorter bound. Routine autovacuum skips a table already
// first-locked; anti-wraparound autovacuum waits and cannot be cancelled this way. A stronger
// lock from the migration can go ahead of a waiter blocked by the first lock. A first lock
// times out if a non-cancellable holder outlasts it. A migration's own SET LOCAL lock_timeout
// changes the bound for its statements, not the first lock.
//
// [RetryLockTimeouts] tries again only on a lock timeout, with one exception, the opt-in
// [Locking.GiveWayTo]: under it, a marked build's or drop's deadlock (SQLSTATE 40P01) with a
// session of that application, or with one that has ended, is a [GiveWayDeadlockError], which it
// tries again as a lock timeout. [Locking.ForRun] shares one
// [LockTimeoutRetryBudget] across the run's steps. Dispatch's creation of the extension
// pg_textsearch, before those steps, has a budget of its own: a boot goes on without the
// extension, so a creation that waits spends none of the retries that a migration needs. Each
// timed-out attempt, including its diagnosis, and each pause spends its elapsed time; a
// successful attempt spends none. Dispatch rolls back or closes the attempt's connection and
// releases the advisory key before diagnosis and the pause, so queued work can run. The pause
// doubles from [LockTimeoutRetryPause] up to [LockTimeoutRetryPauseMax]. The next attempt runs
// only while the spent budget plus the pause fits; a pause that wakes past the budget ends the
// step with its last error. Each timed-out attempt is logged at WARN with its number, spent time
// and budget.
//
// Each attempt's cut is its start plus the run's remaining budget. From that cut on,
// while the lock watch can read, it cancels only the runner's backend waiting for
// ACCESS EXCLUSIVE on a relation, or waiting for any lock while it holds ACCESS EXCLUSIVE
// on a committed relation ([cancelWaitQuery]). A relation created by the attempt is
// not visible to the watch and does not count. Other waits retain their own bounds,
// including a concurrent build's waits for older snapshots and a concurrent drop's waits.
// Without [Locking.GiveWayTo], the watch never cancels another session.
// It cancels only a wait that began before the later of the start of the last reading the
// watch answered with a row and its connection's
// backend start: the watch sends one reading at a time, each after both, and the runner
// sends its next statement only after the watch has stopped, so a reading the stop ended
// never chooses a later statement's wait, however late Postgres runs it. A wait that began
// after both is cut one or two readings later. These comparisons rest on the server's clock not
// stepping back: statement_timestamp(), backend_start and waitstart are wall-clock times, and a
// step back can give a later wait an earlier waitstart. The reading checks the wait again just
// before it cancels; a lock granted between that check and the cancel can let the cancel interrupt
// the statement's work instead or, where the runner has already gone on, its next statement,
// and a transactional attempt rolls back. Each dial the watch makes from the cut on lasts
// until it connects, fails or the watch stops, so a machine that dials slowly still gets
// the cancel; each reading that fails before the one that cancels adds its own bound, the
// close of its connection, the next interval and the dial after it. A cutting reading's own bound
// is deadlineCancelTimeout, 1 s, where the Locking's Deadline is zero, as in production. A nonzero
// Deadline bounds it at that Deadline instead, on the wall clock whatever the Locking's Clock,
// since the reading is a real query, and an unbounded Deadline leaves it none. The Deadline
// replaces the bounds of the holders' diagnosis ([DiagnoseLockTimeout]) and of a
// non-transactional migration's settings restore the same way, on the Locking's Clock. Where no
// reading past the cut sends its query, the wait keeps its own bound.
// When the runner's statement returns, the watch stops. A cutting reading's query runs
// detached from the watch's own cancel, so a stop after a fast cancel does not abort the
// Scan whose row makes the statement's error the cut. The stop lets the reading in flight
// finish only where its row can still change the error: after a 55P03, whose error reports
// and diagnoses the wait the watch read last, which may be a later lock of the same
// statement; or after a 57014 that may be the cut's, before any row has said the backend
// was signalled. After any other end it ends that reading at once, unless GiveWayTo is set:
// that reading finishes so the WARN records each background session it cancelled.
// A watch cancellation returns [LockTimeoutError] with RunDeadline, spends the attempt's
// time and ends the retries. A statement timeout without a watch cancellation is not
// retried. The budget is not a whole-boot deadline: successful attempts spend none,
// and waits that hold no readers can outlast the attempt's cut.
//
// Under [Locking.GiveWayTo], each reading of the watch, before the cut and from it, cancels each
// session of that application that blocks the runner's wait for a relation lock, its first lock
// among them, whether that session builds or drops an index, and logs each at WARN. At a wait of
// any other locktype it cancels nobody, so a long build on another table, which a concurrent
// build's wait for older snapshots waits for, goes on.
//
// The broker applies each contiguous transactional batch once: retrying a batch would roll back
// its earlier migrations too. It diagnoses a batch's lock timeout after BeginFunc rolls it back.
// It retries a marked concurrent build or drop when pgmigrate reports a lock timeout; a failed
// separate version record leaves the statement to be retried at the next start.
// During retry diagnoses and pauses, the broker keeps its acquired connection and mixed-run
// session key. Its separate version-table preparation can retry too; if its pause wakes past
// the run's budget, it returns the last lock timeout and the start fails before any batch begins.
// [Locking.BeforeStep] gives each transactional batch its own cut as it begins.
//
// [Pin] sets transaction-local statement_timeout to [MigrationStatementTimeout],
// bounding each statement, not the whole migration or boot. A migration can override
// it with SET LOCAL statement_timeout, or declare its own bound on a line of its own before its
// first statement (-- pgmigrate:statement-timeout <Go duration>, [Migration.StatementTimeout]),
// which [Locking.Exec] sets for the migration's statements alone. [PinSession] leaves the
// session's statement_timeout unchanged. For a concurrent drop, [ExecNonTransactional] sets the
// session's statement_timeout to the migration's declared bound, or [IndexBuildStatementTimeout]
// where it declares none. For a concurrent build, it sets the session's statement_timeout to 0
// and, on a server that has it, transaction_timeout to 0 (indexBuildSettings in lock.go), and
// [Load] and [ExecNonTransactional] refuse a build that declares a bound. Either restores the
// earlier values on return. transaction_timeout alone is optional because PostgreSQL 16 has no
// such setting. [Locking.ExecNonTransactionalBefore] calls its caller's function on the session
// after these settings, right before the statement, so a statement_timeout that function sets
// bounds the build, and the same restore gives the earlier value back.
// Registered operating limits are at
// https://cybermonklabs.github.io/legion/dispatch/reference/limits/;
// lock.go owns the other bounds, including [MigrationStatementTimeout].
//
// An exhausted retry fails the boot. [LockTimeoutError] reports the migration, the diagnostic
// bound and, when observed, the lock, the holders and their diagnoses. Its pg_stat_activity query
// can miss a prepared transaction whose locks carry no PID. Let the holder finish or end it,
// then start the server again.
//
// # Text settings, name resolution and session cleanup
//
// The runners use standard_conforming_strings on, backslash_quote safe_encoding and
// client_encoding UTF8 (textSettings in lock.go). This makes the server read SQL text as the
// runner's parser does, regardless of session settings, connection options or database defaults.
// Otherwise a backslash can escape a quote in a plain string, an escaped quote in an E string can
// be refused, or a different client encoding can absorb a backslash into a multibyte character.
// PostgreSQL converts UTF8 client text to the database encoding and can refuse a character it
// cannot represent. [Exec] sets these options transaction-locally; [ExecNonTransactional] sets
// them for the session and restores them on return.
//
// At the start of each migration, resetSettings gives session_authorization, role and search_path
// their RESET values, in that order. Setting session_authorization ends SET ROLE and changes the
// user that "$user" in the search path refers to; role determines the privileges of the current
// user. Together the settings determine where unqualified names resolve. The reset values come
// from the connection options or the role or database defaults, not a session SET.
//
// The runners pin these settings before checking the version table and again before writing to
// it after migration SQL ([Pin], or [PinSession] and restoration for non-transactional work).
// A migration can change them with SET or stored code calling set_config, for example from a
// column default or a check constraint or domain. There is no reset between statements of the
// same migration, so an earlier statement can affect a later statement's name resolution.
// A column default, constraint, domain, cast or function can therefore change how a
// later statement in the same migration resolves a name.
//
// Dispatch ends the transaction, releases the advisory key, then calls [ResetSession] before it
// returns the connection to the pool. The broker resets its connection after the complete run,
// including concurrent statements and transactional batches, after releasing the mixed-run
// session key. DISCARD ALL restores settings, ends SET ROLE and drops temporary tables and
// prepared statements. It runs after the unlock because it also releases session advisory locks.
// pgx's DeallocateAll then clears the local statement
// cache to avoid SQLSTATE 26000 on the next query. This prevents a migration's session SET, such
// as a statement_timeout override, from affecting later pool callers. A connection whose reset
// fails is closed instead of reused. Dispatch's path that applies a non-transactional migration
// closes its owned connection without returning it to the pool, so that path needs no session
// reset; Dispatch's vacuum after a baseline gives its connection back through this reset.
package pgmigrate
