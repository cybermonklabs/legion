// Package pgmigrate holds what Envoy's two PostgreSQL migration runners share:
// Dispatch's (internal/dispatch/store) and the secrets broker's (internal/cipher/store).
// Both record applied migrations by version and file identity, apply every pending version
// in numeric order, and bound the waits for locks that can hold up reads and writes.
// [Census] reads what pending migrations would lock and the rows their censuses count;
// it writes nothing and does not judge recorded identities.
//
// # Loading a migration set
//
// Before opening a migration transaction, the runners read their entire embedded set with
// [LoadBuilt]. [Load] refuses the set and reports the problems it finds when:
//
//   - Two forward files share a version. Keep the version on the file that merged to main
//     first, since a database may have applied it, and give the other files versions under
//     the set's naming rule (migrationid.Check or pgmigratetest.CheckNumberedOneToN).
//   - An entry is a directory or is not named <version>_<name>.up.sql, <version>_<name>.down.sql
//     or <version>_<name>.census.sql. A down file is a rollback script an operator runs by
//     hand, and a census file is for [Census]; neither is applied at boot. Both need an up
//     file with the same stem.
//   - A version is not decimal digits of a positive number that fits in a bigint.
//   - A forward or census file cannot be read. The loader does not read down files.
//   - A census is not one SELECT, contains a Unicode escape, or names a forbidden function
//     such as pg_sleep, an advisory-lock function or a function that runs SQL given as text
//     (checkCensus).
//   - A replaces line or non-transactional marker breaks the rules below, or the marked
//     statement is neither an admitted concurrent index build nor an admitted concurrent drop.
//
// [LoadBuilt] omits only the parse of each marked statement with libpg_query's WebAssembly.
// The stores' tests run [Load] on the embedded sets. At boot [ExecNonTransactional] parses a
// pending marked statement before running it, so a bad statement can fail at its turn after
// earlier pending migrations have applied. The broker refuses any marked file before applying
// anything because it applies its entire set in one transaction.
//
// Both stores embed with all:, which includes names starting with an underscore or a dot.
// An embedded editor swap file therefore fails the load until it is removed and the binary is
// rebuilt. Symlinks, .git and names that Go's embed rules exclude never reach the loader;
// the stores check those separately with pgmigratetest.CheckEmbedsEveryFile.
//
// # Recording versions and identities
//
// Dispatch records each applied version in schema_migrations; the broker uses
// broker_schema_migrations. Each row records when it was applied (applied_at), a file
// identity (name and checksum), and the checksum of the text that ran (applied_checksum).
// An [Identity] consists of the file name without its directory and the SHA-256 of its
// whole text in lower-case hex. [Migration.RecordedIdentity] uses the file's own identity
// if it has no replaces lines; otherwise it uses the first line's identity, the version's
// first file. The applied checksum is still that of the file that actually ran.
//
// Under the runner's advisory lock, the runner creates the version table if missing.
// [EnsureIdentityColumns] reads the existing columns before adding any missing ones in
// one ALTER TABLE. The columns are nullable text with no default, so adding them changes
// only the catalog. Older runners name their columns and can still insert rows without
// the new ones. The ALTER TABLE needs ACCESS EXCLUSIVE; [LockTimeout] bounds each wait
// for it. [RetryVersionTableLockTimeouts] rolls back and retries preparation on lock
// timeout (for example, behind pg_dump or a census); exhaustion is a lock error, not an
// identity refusal. Dispatch does this in prepareVersionTable. The broker first tries to
// add the columns in a separate, short transaction, then checks again in its migration
// transaction in case an old runner created the table in between.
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
// An identity refusal at preparation reads as follows (the checksums are substituted):
//
//	migrations refused, none applied: version 20261117022936 is recorded as 20261117022936_legion_current.up.sql sha256:<recorded>, and this build's file of version 20261117022936 is 20261117022936_legion_current.up.sql sha256:<file>: if this database ran another branch's or an earlier commit's migration, or an edited schema migration, reset it (drop it, create it empty and let the server migrate it); if the edit is intended (a replaces line accepts this database as it is, so it is safe only when the edit changes no schema (a comment, say) or every later release supports both schema histories, as the edited file's header says and its tests show; otherwise a database that ran an edited schema migration is reset instead), add this line to 20261117022936_legion_current.up.sql, after the replaces lines it has (its first replaces line names the identity version 20261117022936 first shipped with): -- replaces: 20261117022936_legion_current.up.sql sha256:<recorded>
//
// When the file has replaces lines, [Refusal] appends ", whose replaces lines name only
// <identities>" to the file's identity. When the recorded identity cannot be named in a
// replaces line, it quotes the recorded name and checksum separately and ends with
// "no replaces line can name what this row records, so a reset is the one remedy".
// A refusal of the applied text starts with:
//
//	version <v> is recorded as <identity>, which this build's file of version <v>, <file>, accepts, but the text applied under it has sha256 <text>, which neither that file nor its replaces lines name
//
// It gives the same reset advice, followed by ", which is also the remedy where a later release
// created this database from empty". It offers a line for the applied checksum when valid,
// preceded by a line for the current file's identity if there are no replaces lines yet.
// Otherwise it ends with "no replaces line can name that text, so a reset is the one remedy".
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
// For an intentional rename or edit that changes no schema, put the line the refusal names at
// the start of a line of its own, outside every literal and below the marker if present:
//
//	-- replaces: <version>_<name>.up.sql sha256:<hex>
//
// The line must name a forward file of the same version and a SHA-256 in lower-case hex
// (64 digits, twice sha256.Size). A trailing carriage return is ignored. An apparent replaces
// line inside a string literal, a dollar-quoted body or a continued string is refused, as is a
// malformed replaces comment, with the migration and line number. Keep existing lines in order
// and append the identity of the file before the edit. The first line stays the first shipped
// identity; the chain must also name every previously applied text.
//
// # Checking edits before merge
//
// The envoy-go-build job builds ./internal/pgmigrate/cmd/edited-migrations and runs it with
// --base <commit>. [CheckEdits] compares the base and head files of each version in both stores.
// It refuses a removed version or a changed file whose replaces lines do not begin with the
// base's lines in order followed by the base file's own name and checksum. This includes a
// comment edit or its revert: a database may already have applied the edited text. The compiled
// command exits 2 if it could not check; go run reports that as exit 1.
//
// .github/scripts/edited-migrations-base.sh uses the checked-out commit's first parent for a
// pull request or merge queue run. For a main-bypass-check.yaml dispatch, ci.yaml's migration-base
// is the commit main pointed at before the push, which may contain several commits. A dispatch
// on main without that input fails; one on another branch without it uses the merge base with main.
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
// [concurrentIndexOf] admits exactly one non-unique CREATE INDEX CONCURRENTLY IF NOT EXISTS,
// or one DROP INDEX CONCURRENTLY IF EXISTS of one index with RESTRICT, the default.
// A UNIQUE build, a CASCADE drop, a drop of multiple objects or of anything but an index,
// missing flags, multiple statements and every other command are refused.
// Dispatch commits an unmarked migration and its version together. For a marked migration,
// it holds the migration key's session advisory lock on an owned connection through the
// statement and separate version insert, then closes it. Both admitted statements are idempotent,
// so a successful statement whose version record failed can safely run again.
//
// Dispatch's lockMigrations (internal/dispatch/store/store.go) and the auto-deployer's
// schema_applied poll pg_try_advisory_lock in separate statements, with no transaction open
// between tries. A blocking statement holds its snapshot while it waits, so a concurrent
// index build holding the key can deadlock while waiting for that older snapshot. Dispatch
// polls in prepareVersionTable, applyMigrationOnce and applyNonTransactionalMigration.
// The broker has no concurrent builds and uses a transaction-level advisory lock (lockAndPin).
//
// [ExecNonTransactional] drops an INVALID index of the migration's own name on its target
// table with DROP INDEX CONCURRENTLY IF EXISTS, logs the drop at WARN and rebuilds it.
// An index of that name on another table in the schema, valid or invalid, is refused with a
// schema-qualified DROP INDEX CONCURRENTLY command to use if it is unwanted. A same-name
// relation that is not a plain index is reported by name and relkind for the operator to rename
// or remove. IF NOT EXISTS would otherwise silently skip the build. An index with a different
// name is neither dropped nor refused.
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
// Before the transactional statements, [Exec] first takes SHARE UPDATE EXCLUSIVE on each
// eligible existing table that the migration may lock against autovacuum. The runner orders
// the tables, including partitions, and takes each lock under [FirstLockTimeout], then restores
// [LockTimeout]. firstLockTables covers DDL targets (including REFERENCES), the tables of
// dropped or altered indexes, and the tables referenced by foreign keys of a dropped table.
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
// times out if a non-cancellable holder outlasts it; [Census] can refuse a conflicting holder,
// including an anti-wraparound autovacuum. A migration's own SET LOCAL lock_timeout changes
// the bound for its statements, not the first lock.
//
// [RetryLockTimeouts] tries again only on a lock timeout, at most [LockTimeoutAttempts] attempts.
// Dispatch rolls back or closes the attempt's connection before pausing, so queued work can run.
// After attempt n the pause is [LockTimeoutRetryPause] shifted left by n-1, doubling each time.
// Each timed-out attempt is logged at WARN. The broker does not retry individual migrations:
// rolling one back would roll back the whole set. Its separate version-table preparation can
// retry. The bounds apply per wait, including waits on a leftover drop, not to the total time
// to migrate or boot. [Census] judges concurrent builds' lock holders using [IndexBuildLockTimeout].
//
// An exhausted retry fails the boot. [LockTimeoutError] reports the migration, the diagnostic
// bound and, when observed, the lock, the holders and their diagnoses. Its pg_stat_activity query
// can miss a prepared transaction whose locks carry no PID. Let the holder finish or end it,
// then start the server again.
//
// # Text settings, name resolution and session cleanup
//
// The runners and [Census] use standard_conforming_strings on, backslash_quote safe_encoding and
// client_encoding UTF8 (textSettings in lock.go). This makes the server read SQL text as the
// census parser does, regardless of session settings, connection options or database defaults.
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
// from the connection options or the role or database defaults, not a session SET. Run [Census]
// and the runner with the same database login and connection options so those values agree.
//
// The runners pin these settings before checking the version table and again before writing to
// it after migration SQL ([Pin], or [PinSession] and restoration for non-transactional work).
// A migration can change them with SET or stored code calling set_config, for example from a
// column default or a check constraint or domain. There is no reset between statements of the
// same migration, so an earlier statement can affect a later statement's name resolution.
// For the census's catalog-only exemption, only an added column's default can run such code,
// via a cast of a constant through a user-written non-volatile function. Other admitted defaults
// are constants, SQL value functions and no-argument stable or immutable pg_catalog functions.
// A pending CREATE CAST turns off those catalog reads (catalogReadsOff).
//
// Dispatch ends the transaction, releases the advisory key, then calls [ResetSession] before it
// returns the connection to the pool. The broker does the same after its whole-set transaction,
// whose end already releases the transaction-level key. DISCARD ALL restores settings, ends
// SET ROLE and drops temporary tables and prepared statements. It runs after the unlock because
// it also releases session advisory locks. pgx's DeallocateAll then clears the local statement
// cache to avoid SQLSTATE 26000 on the next query. This prevents a migration's session SET, such
// as a statement_timeout override, from affecting later pool callers. A connection whose reset
// fails is closed instead of reused. A non-transactional migration closes its owned connection
// without returning it to the pool, so no session reset is needed there.
package pgmigrate
