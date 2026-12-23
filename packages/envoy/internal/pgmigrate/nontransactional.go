package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

type indexStatement struct {
	Idxname     string
	Concurrent  bool
	IfNotExists bool
	Unique      bool
	Relation    struct {
		Relname    string
		Schemaname string
	}
}

// concurrentStatement is the one statement of a non-transactional migration, as concurrentIndex
// admits it: a concurrent build of one index, whose index, table and flags Build holds, or a
// concurrent drop of one index, for which Drop is true and Build is the zero indexStatement.
// ExecNonTransactional runs a drop as it stands, so the drop's names are read nowhere. An
// IndexRebuild's statement, which no migration file holds, is a rebuild: Rebuild is true and Build
// names the index and its table.
type concurrentStatement struct {
	Build   indexStatement
	Drop    bool
	Rebuild bool
}

// The two statement shapes a non-transactional migration may hold, as concurrentIndex's
// refusals name them.
const (
	buildShape = "CREATE [UNIQUE] INDEX CONCURRENTLY IF NOT EXISTS"
	dropShape  = "DROP INDEX CONCURRENTLY IF EXISTS <one index>"
)

// oneStatementRefusal begins the refusal of a text that holds no statement or more than one, in
// concurrentIndex and scanConcurrentIndex alike.
const oneStatementRefusal = "non-transactional migration must contain exactly one statement, " + buildShape + " or " + dropShape

// concurrentIndex accepts exactly one idempotent concurrent index statement: a build of one index,
// unique or not, or a drop of one index. Keeping this mode idempotent makes a successful statement
// safe to repeat if recording its version fails: unlike a transactional migration, the statement
// and version cannot commit atomically. The build's IF NOT EXISTS skips an index already built,
// and the drop's IF EXISTS skips an index already dropped.
// It reads the statement with libpg_query, for Load. A runner reads a marked migration with
// scanConcurrentIndex instead (ExecNonTransactional says why).
// TestTheScannerReadsEachMarkedMigrationAsConcurrentIndexDoes holds the two readings to one answer
// on each marked migration of Dispatch's set, and
// TestTheScannerRefusesEachShapeConcurrentIndexRefuses holds both to refusing each shape it lists.
// The scanner reads a build's head alone, so Postgres refuses the rest of what this refuses when
// it runs the statement.
// This parser refuses, in this order: a text the parser refuses (concurrentIndexParseError);
// a count other than one, and a statement that is neither an IndexStmt nor a DropStmt, each naming
// both shapes; for a build, a build without CONCURRENTLY, without IF NOT EXISTS, or with no index
// name or no table name, keeping the fields read; for a drop, a drop of anything but an index, a
// drop of two or more indexes, a drop with CASCADE, and a drop without CONCURRENTLY or without IF
// EXISTS.
func concurrentIndex(sql string) (concurrentStatement, error) {
	tree, err := parseTree(sql)
	if err != nil {
		return concurrentStatement{}, concurrentIndexParseError(err)
	}
	// An unreadable tree gives nil statements, which the count refuses.
	statements, _ := statementsOf(sql, tree)
	var admitted concurrentStatement
	if len(statements) != 1 {
		return admitted, errors.New(oneStatementRefusal)
	}
	if drop := statements[0].GetDropStmt(); drop != nil {
		return concurrentStatement{Drop: true}, concurrentDropRefusal(drop)
	}
	build := statements[0].GetIndexStmt()
	if build == nil {
		return admitted, errors.New("non-transactional migration must be " + buildShape + " or " + dropShape)
	}
	index := &admitted.Build
	index.Idxname = build.GetIdxname()
	index.Concurrent = build.GetConcurrent()
	index.IfNotExists = build.GetIfNotExists()
	index.Unique = build.GetUnique()
	index.Relation.Relname = build.GetRelation().GetRelname()
	index.Relation.Schemaname = build.GetRelation().GetSchemaname()
	if !index.Concurrent || !index.IfNotExists || index.Idxname == "" || index.Relation.Relname == "" {
		return admitted, errors.New("non-transactional migration must be " + buildShape)
	}
	return admitted, nil
}

func concurrentIndexParseError(err error) error {
	if errors.Is(err, errParserPanicked) {
		return errors.New("cannot parse non-transactional migration")
	}
	return fmt.Errorf("parse non-transactional migration: %w", err)
}

// concurrentDropRefusal is why a non-transactional migration may not hold drop, nil for a
// concurrent drop of one index with RESTRICT, which IF EXISTS makes idempotent. CASCADE drops
// objects the statement does not name. Postgres refuses CASCADE and a second object beside
// CONCURRENTLY too, but only when the statement runs, so the loader refuses them first.
func concurrentDropRefusal(drop *pg_query.DropStmt) error {
	switch {
	case drop.GetRemoveType() != pg_query.ObjectType_OBJECT_INDEX:
		return errors.New("non-transactional migration may drop nothing but an index, as " + dropShape)
	case len(drop.GetObjects()) != 1:
		return errors.New("non-transactional migration must drop exactly one index, as " + dropShape)
	case drop.GetBehavior() != pg_query.DropBehavior_DROP_RESTRICT:
		return errors.New("non-transactional migration must drop with RESTRICT, the default, as " + dropShape + "; CASCADE drops objects the statement does not name")
	case !drop.GetConcurrent() || !drop.GetMissingOk():
		return errors.New("non-transactional migration must be " + dropShape)
	}
	return nil
}

// ExecNonTransactional is the zero Locking's ExecNonTransactional, production's: the statement's
// lock waits, and those of the drop of a build's leftover, bounded by IndexBuildLockTimeout, and
// the runner's timers on the wall clock.
func ExecNonTransactional(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	return Locking{}.ExecNonTransactional(ctx, conn, migration, signIn)
}

// ExecNonTransactional runs a marked migration's one statement on an idle connection: a
// concurrent index build, unique or not, or a concurrent drop of one index.
// It reads the statement with this package's own scanner (scanConcurrentIndex), not with
// libpg_query (concurrentIndex), whose WebAssembly module costs about 1.7 s of CPU and 220 MiB of
// heap to compile at its first parse in a process, and about ten times that time under -race: a
// runner reads its set with LoadBuilt, which parses nothing, so this is the only reading a marked
// migration gets at a boot. It refuses, before it touches the session, a text that holds no
// statement, every statement whose head is neither CREATE [UNIQUE] INDEX CONCURRENTLY IF NOT
// EXISTS <name> ON [ONLY] <table> nor DROP INDEX CONCURRENTLY IF EXISTS <one index> [RESTRICT], and
// every second statement. A build's head gives the index's name and table, and whether it is
// unique, for the leftover check below.
// The rest of what Load refuses, Postgres refuses when it runs the statement.
// It takes no first lock: neither statement can run inside a transaction that holds one.
// Its own lock waits, and those of the drop of a build's leftover below, run under l's
// IndexBuildTimeout (IndexBuildLockTimeout says why), which it sets for the session once the
// session is pinned (PinSession).
// Its caller must hold the runner's session-level advisory lock until the version is recorded,
// then close the connection: the statement and that record cannot be one transaction. A build that
// failed, or one still running, leaves an INVALID index of the migration's own name on the
// migration's own table; the next attempt drops that leftover with DROP INDEX CONCURRENTLY and
// builds the index again, so a timed-out or killed build does not stop every later boot. A unique
// build also fails, leaving the same leftover, when two rows of its table share a key; its error
// then names that key (uniqueBuildError), and the next attempt fails the same way until the rows
// no longer share it. A relation of that name that is not an index on the target table is refused
// instead, because the runner did not build it and IF NOT EXISTS would skip over it, and so, for a
// unique build, is a valid index of that name there that is not unique.
// A drop needs no such step, since it is idempotent as it stands. Its IF EXISTS makes a repeat
// after a failed version record a no-op. A drop that failed part-way, after Postgres committed the
// index's INVALID state in a transaction of its own, leaves the index standing, INVALID, and the
// next attempt's drop finishes it: Postgres lets a DROP INDEX CONCURRENTLY run again over an index
// that an earlier one left so (index_set_state_flags).
// The session takes PinSession's settings: lock_timeout at l's Timeout, which the statement's own
// lock_timeout then replaces, the text settings (textSettings), and session_authorization, role
// and search_path at the values that RESET gives them (resetSettings). A build also runs with
// indexBuildSettings, each stated with its reason there or at IndexBuildMaintenanceWorkMem; a drop
// builds nothing and leaves them as the session has them. Each takes its value whatever the session,
// a connection option or a database default set. Each setting it sets is read first and given its
// value back on return, so a caller that pinned the session before it (PinSession) has the pinned
// values on return too, lock_timeout at l's Timeout among them, whatever code the statement ran set.
// After a statement that succeeded, with a zero Deadline, that restore runs on ctx and arms no
// timer, as the caller's version record after it does: a slow restore delays the boot instead of
// failing a migration that applied. After an error, with a nonzero Deadline, or after a build that
// outlives ctx (ExecNonTransactionalOutlivingCancel), it runs on ctx without its cancellation,
// under diagnosisCleanupTimeout on l's Clock or by l's Deadline. The same lock watch observes waits
// of the leftover's drop and of the statement, reading every watchInterval of l's
// IndexBuildTimeout. A timed-out wait of either comes back as a *LockTimeoutError naming that bound;
// after the attempt releases its locks, RetryLockTimeouts diagnoses the holders and tries again
// within the run's budget. A wait that timed out after IndexBuildLockTimeout has spent more than
// LockTimeoutRetryBudget, so the next start runs the migration again. signIn has Exec's meaning.
// A Timeout or IndexBuildTimeout that Postgres cannot take (timeoutRefusal) is refused first,
// before the settings are read, the session is pinned, a leftover is dropped or a watch starts, so
// the session is left as it was found and nothing is built or dropped.
func (l Locking) ExecNonTransactional(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	return l.execNonTransactional(ctx, conn, migration, signIn, nil, false)
}

// ExecNonTransactionalWaiting builds an optional index without abandoning its
// snapshot cutoff and logs the blockers while waiting. The caller must run it
// outside readiness. A leftover's drop still has the ordinary lock timeout.
func (l Locking) ExecNonTransactionalWaiting(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	return l.execNonTransactional(ctx, conn, migration, signIn, nil, true)
}

// ExecNonTransactionalOutlivingCancel runs migration as ExecNonTransactional does, except that a
// build's own CREATE INDEX CONCURRENTLY outlives ctx's end.
//
// When a context ends during a statement, pgx breaks the statement's read, and a broken read makes
// it send Postgres a CancelRequest for the backend (pgconn's asyncClose), which stops the build and
// leaves its index INVALID. Here the build's statement runs on a context that ctx's end does not
// reach (context.WithoutCancel), so it reads on until Postgres answers, and the caller, which holds
// the connection, decides what becomes of it (store.Store's search index build leaves it to run
// past the process's exit). A timed-out wait's diagnosis is deferred until the caller releases its
// connection and locks (DiagnoseLockTimeout), and can run after ctx ends.
//
// Every step before that statement keeps ctx and its cancellation: reading and pinning the
// session's settings, its lock_timeout and build settings, and the drop of the build's INVALID
// leftover; so does a drop migration's statement, for which sent is never called. Where ctx has
// ended once those steps are done, it sends no statement and returns ctx's error, so a stop before
// the build starts nothing for a caller to leave running. sent is called just before the statement
// is sent, so it tells the caller the moment from which ctx's end no longer ends the call: a build
// that then succeeds gives the session's settings back past ctx's end too, within
// diagnosisCleanupTimeout on l's Clock, since no version record waits for that restore.
func (l Locking) ExecNonTransactionalOutlivingCancel(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error, sent func()) error {
	return l.execNonTransactional(ctx, conn, migration, signIn, sent, false)
}

// IndexBuild is a concurrent build of one non-unique index whose names its caller learns at run
// time, such as the index of a table made for a new project. The runner writes the statement from
// these parts, CREATE INDEX CONCURRENTLY IF NOT EXISTS Index ON Schema.Table Definition, so it
// knows the index and the table without reading the text with libpg_query. The parser's first call
// in a process compiles its WebAssembly module, and the process then holds that module, about
// 60 MiB of heap, for the rest of its life.
type IndexBuild struct {
	// Name names the build in its errors and log lines, as a migration's file name does.
	Name string
	// Schema, Table and Index are unquoted names: the table's schema, the table, and the index,
	// which Postgres makes in the table's schema. An empty Schema finds the table on the
	// search_path that RESET gives (resetSettings).
	Schema, Table, Index string
	// Definition is the statement's text after the table: the access method, the indexed columns
	// or expressions, the storage parameters and a predicate.
	Definition string
}

// migration is build as the marked migration that holds its statement, and that statement as
// concurrentIndex reads it.
func (b IndexBuild) migration() (Migration, concurrentStatement) {
	table := pgx.Identifier{b.Table}
	if b.Schema != "" {
		table = pgx.Identifier{b.Schema, b.Table}
	}
	sql := "create index concurrently if not exists " + pgx.Identifier{b.Index}.Sanitize() + " on " + table.Sanitize() + " " + b.Definition
	statement := concurrentStatement{Build: indexStatement{Idxname: b.Index, Concurrent: true, IfNotExists: true}}
	statement.Build.Relation.Relname, statement.Build.Relation.Schemaname = b.Table, b.Schema
	return Migration{Name: b.Name, SQL: sql, NonTransactional: true}, statement
}

// ExecIndexBuildOutlivingCancel runs build as ExecNonTransactionalOutlivingCancel runs a marked
// migration that builds one index: the same session settings, the same drop of the build's own
// INVALID leftover, the same lock watch, and a statement that outlives ctx's end once it is sent.
// It calls no parser (IndexBuild).
func (l Locking) ExecIndexBuildOutlivingCancel(ctx context.Context, conn *pgx.Conn, build IndexBuild, signIn func(context.Context, *pgx.ConnConfig) error, sent func()) error {
	migration, statement := build.migration()
	if err := l.timeoutRefusal(); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if conn.PgConn().TxStatus() != 'I' {
		return fmt.Errorf("migration %s must run outside a transaction", migration.Name)
	}
	return l.execConcurrent(ctx, conn, migration, statement, signIn, sent, nil, false)
}

// IndexDrop is a concurrent drop of one index whose name its caller holds as data, such as an index
// a release retires. The runner writes the statement from these parts, DROP INDEX CONCURRENTLY IF
// EXISTS Schema.Index, so it reads no text with libpg_query, whose cost to a serving process
// IndexBuild states.
type IndexDrop struct {
	// Name names the drop in its errors and log lines, as a migration's file name does.
	Name string
	// Schema and Index are unquoted names: the index's schema and the index. An empty Schema finds
	// the index on the search_path that RESET gives (resetSettings).
	Schema, Index string
	// Before, when set, runs on the drop's session once its settings are pinned and its lock_timeout
	// is the drop's bound, just before the drop is sent, so a caller's last check of the catalog
	// comes after every other step of the call. Its error is ExecIndexDrop's answer, which errors.Is
	// and errors.As find, joined to any error of the settings' restore, and the drop is not sent; the
	// session's settings are given back either way. Only one round trip, the drop's own, comes
	// between it and the drop.
	Before func(ctx context.Context, conn *pgx.Conn) error
}

// migration is drop as the marked migration that holds its statement, and that statement as
// concurrentIndex reads it.
func (d IndexDrop) migration() (Migration, concurrentStatement) {
	index := pgx.Identifier{d.Index}
	if d.Schema != "" {
		index = pgx.Identifier{d.Schema, d.Index}
	}
	sql := "drop index concurrently if exists " + index.Sanitize()
	return Migration{Name: d.Name, SQL: sql, NonTransactional: true}, concurrentStatement{Drop: true}
}

// ExecIndexDrop runs drop as ExecNonTransactional runs a marked migration that drops one index: the
// same pinned session, each lock wait bounded by l's IndexBuildTimeout, the same lock watch, a
// timed-out wait answered as a *LockTimeoutError marked Drop, and the session's settings given
// back. It calls no parser (IndexDrop). Its caller tries a timed-out drop again itself, so the
// error is marked CallerRetries too, and says so rather than that the service must start again.
func (l Locking) ExecIndexDrop(ctx context.Context, conn *pgx.Conn, drop IndexDrop, signIn func(context.Context, *pgx.ConnConfig) error) error {
	migration, statement := drop.migration()
	if err := l.timeoutRefusal(); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if conn.PgConn().TxStatus() != 'I' {
		return fmt.Errorf("migration %s must run outside a transaction", migration.Name)
	}
	err := l.execConcurrent(ctx, conn, migration, statement, signIn, nil, drop.Before, false)
	var timedOut *LockTimeoutError
	if errors.As(err, &timedOut) {
		timedOut.CallerRetries = true
	}
	return err
}

// IndexRebuild is a concurrent rebuild of one index whose names its caller learns at run time:
// REINDEX INDEX CONCURRENTLY Schema.Index. Postgres builds a copy of the index beside it, named
// <Index>_ccnew, swaps the two once the copy is valid, so the old one is <Index>_ccold, and drops
// the old one. Throughout, an index of the name stands valid with the definition and storage
// parameters it had, so a statement that names it finds it. A rebuild cut off before the swap
// leaves <Index>_ccnew INVALID, and one cut off after it leaves <Index>_ccold INVALID, each a
// number appended where the name is taken (Postgres's ChooseRelationName); a copy past its build
// is still written by every insert into the table. The runner writes the statement from these parts
// and calls no parser, as it writes an IndexBuild's.
type IndexRebuild struct {
	// Name names the rebuild in its errors and log lines, as a migration's file name does.
	Name string
	// Schema, Table and Index are unquoted names: the table's schema, the table, and the index.
	// An empty Schema finds the table on the search_path that RESET gives (resetSettings).
	Schema, Table, Index string
}

// rebuildCopySuffix is the longest suffix Postgres gives a rebuild's copy before it appends a
// number: _ccnew and _ccold are both six bytes.
const rebuildCopySuffix = len("_ccnew")

// maxIdentifierBytes is the most bytes Postgres keeps of a name (NAMEDATALEN less one).
const maxIdentifierBytes = 63

// migration is rebuild as the marked migration that holds its statement, and that statement.
func (r IndexRebuild) migration() (Migration, concurrentStatement) {
	index := pgx.Identifier{r.Index}
	if r.Schema != "" {
		index = pgx.Identifier{r.Schema, r.Index}
	}
	statement := concurrentStatement{Build: indexStatement{Idxname: r.Index, Concurrent: true}, Rebuild: true}
	statement.Build.Relation.Relname, statement.Build.Relation.Schemaname = r.Table, r.Schema
	return Migration{Name: r.Name, SQL: "reindex index concurrently " + index.Sanitize(), NonTransactional: true}, statement
}

// ExecIndexRebuildOutlivingCancel runs rebuild as ExecIndexBuildOutlivingCancel runs a build: the
// same session settings, the build settings among them, the same lock watch, and a statement that
// outlives ctx's end once it is sent. Where a build first drops the INVALID index of its own name,
// a rebuild first drops each INVALID copy an earlier rebuild of the index left on its table
// (IndexRebuildLeftovers), with DROP INDEX CONCURRENTLY, each wait under l's IndexBuildTimeout. It
// refuses an index whose name Postgres would shorten to make its copy's, since that copy's name
// would then not begin with the index's and no later rebuild could tell it for a leftover.
func (l Locking) ExecIndexRebuildOutlivingCancel(ctx context.Context, conn *pgx.Conn, rebuild IndexRebuild, signIn func(context.Context, *pgx.ConnConfig) error, sent func()) error {
	migration, statement := rebuild.migration()
	if err := l.timeoutRefusal(); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if len(rebuild.Index)+rebuildCopySuffix > maxIdentifierBytes {
		return fmt.Errorf("migration %s: index %s is longer than %d bytes, so Postgres would shorten its rebuild's copy's name", migration.Name, rebuild.Index, maxIdentifierBytes-rebuildCopySuffix)
	}
	if conn.PgConn().TxStatus() != 'I' {
		return fmt.Errorf("migration %s must run outside a transaction", migration.Name)
	}
	return l.execConcurrent(ctx, conn, migration, statement, signIn, sent, nil, false)
}

// RebuildLeftover is an INVALID index a cut-off rebuild of Index left (IndexRebuildLeftovers):
// Leftover is its name, schema-qualified and quoted.
type RebuildLeftover struct {
	Index, Leftover string
}

// IndexRebuildLeftovers reads, in one statement, each INVALID index on table (a name to_regclass
// reads) that a cut-off REINDEX INDEX CONCURRENTLY of one of indexes left: the index's copy,
// <index>_ccnew, or its old self, <index>_ccold, either with the number Postgres appends where the
// name is taken, in name order. The anchored suffix keeps out the copies of an index whose name
// only begins with another's, as search_items_bm25_document's begins with search_items_bm25.
func IndexRebuildLeftovers(ctx context.Context, q Querier, table string, indexes ...string) ([]RebuildLeftover, error) {
	rows, err := q.Query(ctx, `select x.name, format('%I.%I', n.nspname, c.relname)
		from unnest($2::text[]) x(name)
		join pg_class c on left(c.relname, length(x.name)) = x.name
		  and substr(c.relname, length(x.name) + 1) ~ '^_cc(new|old)[0-9]*$'
		join pg_index i on i.indexrelid = c.oid and i.indrelid = to_regclass($1) and not i.indisvalid
		join pg_namespace n on n.oid = c.relnamespace
		order by c.relname`, table, indexes)
	if err != nil {
		return nil, fmt.Errorf("read the leftovers of rebuilds of %v: %w", indexes, err)
	}
	leftovers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RebuildLeftover, error) {
		var leftover RebuildLeftover
		err := row.Scan(&leftover.Index, &leftover.Leftover)
		return leftover, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the leftovers of rebuilds of %v: %w", indexes, err)
	}
	return leftovers, nil
}

func (l Locking) execNonTransactional(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error, sent func(), waits bool) error {
	if err := l.timeoutRefusal(); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if !migration.NonTransactional {
		return fmt.Errorf("migration %s is not marked non-transactional", migration.Name)
	}
	if conn.PgConn().TxStatus() != 'I' {
		return fmt.Errorf("migration %s must run outside a transaction", migration.Name)
	}
	statement, err := scanConcurrentIndex(migration.SQL)
	if err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if waits && (statement.Drop || statement.Build.Unique) {
		return fmt.Errorf("migration %s: waiting requires a non-unique index build", migration.Name)
	}
	return l.execConcurrent(ctx, conn, migration, statement, signIn, sent, nil, waits)
}

// execConcurrent runs migration's one statement, read as statement, on conn.
// The drop's final catalog check, when given, runs just before the statement.
func (l Locking) execConcurrent(ctx context.Context, conn *pgx.Conn, migration Migration, statement concurrentStatement, signIn func(context.Context, *pgx.ConnConfig) error, sent func(), before func(context.Context, *pgx.Conn) error, waits bool) (err error) {
	// The settings are set before the leftover check so the drop below is bounded by l's
	// IndexBuildTimeout for every caller, whatever bound the caller's session carries (the
	// server's default is none at all), and resolves the index's names as the build does.
	pinned := l.pinSettings()
	names := make([]string, 0, len(pinned)+len(resetSettings)+len(indexBuildSettingNames))
	for _, s := range pinned {
		names = append(names, s.name)
	}
	if !statement.Drop {
		names = append(names, indexBuildSettingNames...)
	}
	// The restore below picks session_authorization and role out by name and gives each back as its
	// own statement, in the order resetSettings lists them, before the rest go back in one select.
	// The restore is deferred before the session is pinned, so a pin that fails after one of its
	// statements has run leaves the session as it found it too.
	previous, err := currentSettings(ctx, conn, append(names, resetSettings...))
	if err != nil {
		return fmt.Errorf("migration %s: read session settings: %w", migration.Name, err)
	}
	defer func() {
		// After a migration that succeeded the restore runs on ctx with no timer, as the version
		// record after it does. Every other restore, after an error, under a Deadline, or after a
		// build that outlived ctx (sent), runs without ctx's cancellation under its cleanup bound.
		cleanup := ctx
		if err != nil || !l.Deadline.IsZero() || sent != nil {
			var cancel context.CancelFunc
			cleanup, cancel = l.Deadline.WithTimeout(l.clock(), context.WithoutCancel(ctx), diagnosisCleanupTimeout)
			defer cancel()
		}
		// session_authorization and role go back first, each as its own statement and in the order
		// resetSettings lists them: setting session_authorization ends a SET ROLE, and a single
		// select does not promise the order its set_config calls run in, so giving role back inside
		// one select beside session_authorization could leave the wrong current_user. pin() sets
		// them as ordered separate statements for the same reason. The rest go back in one select.
		var rest []setting
		for _, s := range previous {
			if s.name != "session_authorization" && s.name != "role" {
				rest = append(rest, s)
				continue
			}
			one, args := setConfig(false, []setting{s})
			if _, restoreErr := conn.Exec(cleanup, one, args...); restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("migration %s: restore %s: %w", migration.Name, s.name, restoreErr))
			}
		}
		restore, args := setConfig(false, rest)
		if _, restoreErr := conn.Exec(cleanup, restore, args...); restoreErr != nil {
			err = errors.Join(err, fmt.Errorf("migration %s: restore session settings: %w", migration.Name, restoreErr))
		}
	}()
	if err := l.PinSession(ctx, conn); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	// Session-local, as PinSession's lock_timeout is, which this replaces, and as the build's
	// settings are (indexBuildSettings): the deferred restore above gives the caller's values back.
	bound, args := setConfig(false, []setting{{"lock_timeout", l.indexBuildTimeoutSetting()}})
	if _, err := conn.Exec(ctx, bound, args...); err != nil {
		return fmt.Errorf("migration %s: set the statement's lock_timeout: %w", migration.Name, err)
	}
	if !statement.Drop {
		if _, err := conn.Exec(ctx, indexBuildSettings, IndexBuildMaintenanceWorkMem); err != nil {
			return fmt.Errorf("migration %s: set the index build's settings: %w", migration.Name, err)
		}
		drop := l.dropOwnLeftover
		if statement.Rebuild {
			drop = l.dropRebuildLeftovers
		}
		if err := drop(ctx, conn, migration, statement.Build, signIn); err != nil {
			return err
		}
	}
	// A build's own statement alone outlives ctx's end, where the caller asked for it
	// (ExecNonTransactionalOutlivingCancel); the leftover's drop above and a drop migration's
	// statement keep ctx's cancellation.
	if statement.Drop {
		sent = nil
	}
	// An IndexDrop's caller checks the catalog last, here, after every other step of the call.
	if before != nil {
		if err := before(ctx, conn); err != nil {
			return err
		}
	}
	var execErr error
	if waits {
		if _, err := conn.Exec(ctx, `set lock_timeout = 0`); err != nil {
			return fmt.Errorf("migration %s: remove the lock timeout for the optional build: %w", migration.Name, err)
		}
		// This CREATE holds no lock that blocks ordinary reads or writes.
		l.run = nil
		execErr = l.execWatched(ctx, conn, migration, signIn, sent, waitingIndexBuild(migration.Name))
	} else {
		execErr = l.execWatched(ctx, conn, migration, signIn, sent)
	}
	// execWatched knows the migration and not its statement, so a drop's timed-out wait is marked
	// here, and LockTimeoutError names its bound as the concurrent drop's.
	var timedOut *LockTimeoutError
	if statement.Drop && errors.As(execErr, &timedOut) {
		timedOut.Drop = true
	}
	if statement.Build.Unique {
		return uniqueBuildError(execErr, statement.Build)
	}
	return execErr
}

// uniqueViolation is the SQLSTATE of a unique index build that met two rows sharing a key.
const uniqueViolation = "23505"

// uniqueBuildError is err, the error of a unique build's statement, with what the operator needs
// where the build met two rows that share a key: Postgres's detail, which names the key and which
// the error's text leaves out, and what becomes of the INVALID index the failed build left. The
// next attempt drops that index and builds it again (dropOwnLeftover), and fails the same way
// while the rows still share the key. Any other error, nil among them, is returned as it is.
func uniqueBuildError(err error, index indexStatement) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != uniqueViolation {
		return err
	}
	detail := pgErr.Detail
	if detail != "" {
		detail += " "
	}
	return fmt.Errorf("%w: %sThe build left the index %s INVALID, and the next attempt drops it and builds it again: delete or change the rows that share a key first", err, detail, pgx.Identifier{index.Idxname}.Sanitize())
}

// dropOwnLeftover reads the one relation of the index's name in the target table's schema and
// decides from the catalog alone. An INVALID index of that name on the target table is the
// runner's own leftover: it drops it, so the build that follows makes it again. A valid index of
// that name on that table is the index this migration builds, already built, and the build's
// IF NOT EXISTS skips over it; but where the migration builds a unique index and that one is not
// unique, it is refused, since the skip would leave no unique index of that name. Any other
// relation of that name is one the runner did not build, and it is refused. An index of another
// name is neither dropped nor refused.
// The caller must have bounded the session's lock_timeout already, at l's IndexBuildTimeout: the
// drop takes locks too, and execWatched reports its timeout with that bound.
func (l Locking) dropOwnLeftover(ctx context.Context, conn *pgx.Conn, migration Migration, index indexStatement, signIn func(context.Context, *pgx.ConnConfig) error) error {
	table := pgx.Identifier{index.Relation.Relname}
	if index.Relation.Schemaname != "" {
		table = pgx.Identifier{index.Relation.Schemaname, index.Relation.Relname}
	}
	target := table.Sanitize()
	// At most one relation of the index's name exists in the target table's schema, since
	// Postgres keeps relation names distinct within a schema. A relation that is no index has
	// no pg_index row, so coalesce reads its indisvalid, its table and its indisunique as false.
	var schema, relkind string
	var valid, onTarget, unique bool
	err := conn.QueryRow(ctx, `select n.nspname, c.relkind, coalesce(i.indisvalid, false),
			coalesce(i.indrelid = to_regclass($1), false), coalesce(i.indisunique, false)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		left join pg_index i on i.indexrelid = c.oid
		where c.relname = $2 and c.relnamespace =
			(select relnamespace from pg_class where oid = to_regclass($1))`, target, index.Idxname).
		Scan(&schema, &relkind, &valid, &onTarget, &unique)
	if errors.Is(err, pgx.ErrNoRows) {
		// Nothing of that name: the build has everything to do.
		return nil
	}
	if err != nil {
		return fmt.Errorf("migration %s: check for a relation named %s: %w", migration.Name, index.Idxname, err)
	}
	qualified := pgx.Identifier{schema, index.Idxname}.Sanitize()
	switch {
	case relkind != "i":
		// DROP INDEX CONCURRENTLY refuses a relation that is no index, so the remedy here is
		// the operator's own.
		return fmt.Errorf("migration %s: %s is a relation of relkind %q, not a plain index the runner can DROP INDEX CONCURRENTLY; the build's IF NOT EXISTS would skip over it and the index would never be built on %s. Rename or remove that relation, then retry the migration", migration.Name, qualified, relkind, target)
	case !onTarget:
		// On another table, VALID or INVALID alike: the runner did not build it, so it is not
		// this migration's to drop.
		validity := "an INVALID"
		if valid {
			validity = "a VALID"
		}
		return fmt.Errorf("migration %s: index %s is %s index on another table, so it is not this migration's to drop; the build's IF NOT EXISTS would skip over it and the index would never be built on %s. Rename it, or run DROP INDEX CONCURRENTLY %s outside a transaction if it is unwanted, then retry the migration", migration.Name, qualified, validity, target, qualified)
	case valid && index.Unique && !unique:
		return fmt.Errorf("migration %s: index %s on %s is a VALID index that is not UNIQUE; the build's IF NOT EXISTS would skip over it and the unique index would never be built. Rename it, or run DROP INDEX CONCURRENTLY %s outside a transaction if it is unwanted, then retry the migration", migration.Name, qualified, target, qualified)
	case valid:
		// The index this migration builds, already built: the build skips it.
		return nil
	}
	slog.Warn("pgmigrate: dropping an INVALID index of this migration's own name, then building it again",
		"migration", migration.Name, "index", qualified, "table", target)
	drop := Migration{Name: migration.Name, SQL: "drop index concurrently if exists " + qualified, NonTransactional: true}
	// Alone on the connection: Postgres refuses DROP INDEX CONCURRENTLY inside a transaction
	// block. execWatched reports a drop cancelled by lock_timeout as a *LockTimeoutError, which
	// RetryLockTimeouts finds with errors.As through this wrapping and runs the whole attempt
	// again.
	if err := l.execWatched(ctx, conn, drop, signIn, nil); err != nil {
		return fmt.Errorf("drop the INVALID index %s of this migration's own name, left by a build that failed or is still running: %w", qualified, err)
	}
	return nil
}

// dropRebuildLeftovers drops, one at a time with DROP INDEX CONCURRENTLY, each INVALID copy an
// earlier rebuild of index left on its table (IndexRebuildLeftovers), so the rebuild that follows
// makes its copy under <index>_ccnew again and no leftover goes on taking every insert. A copy
// another session's rebuild is still building is one the caller's key keeps out of reach: it holds
// that key while it rebuilds. The caller must have bounded the session's lock_timeout at l's
// IndexBuildTimeout, as for dropOwnLeftover.
func (l Locking) dropRebuildLeftovers(ctx context.Context, conn *pgx.Conn, migration Migration, index indexStatement, signIn func(context.Context, *pgx.ConnConfig) error) error {
	table := pgx.Identifier{index.Relation.Relname}
	if index.Relation.Schemaname != "" {
		table = pgx.Identifier{index.Relation.Schemaname, index.Relation.Relname}
	}
	target := table.Sanitize()
	leftovers, err := IndexRebuildLeftovers(ctx, conn, target, index.Idxname)
	if err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	for _, leftover := range leftovers {
		slog.Warn("pgmigrate: dropping an INVALID copy an earlier rebuild of this index left, then rebuilding it",
			"migration", migration.Name, "index", leftover.Leftover, "table", target)
		drop := Migration{Name: migration.Name, SQL: "drop index concurrently if exists " + leftover.Leftover, NonTransactional: true}
		if err := l.execWatched(ctx, conn, drop, signIn, nil); err != nil {
			return fmt.Errorf("drop the INVALID index %s, left by a rebuild of %s that failed or was cut off: %w", leftover.Leftover, index.Idxname, err)
		}
	}
	return nil
}
