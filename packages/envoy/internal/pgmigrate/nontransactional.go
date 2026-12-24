package pgmigrate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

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

type concurrentStatement struct {
	Build indexStatement
	Drop  bool
}

const (
	buildShape = "CREATE [UNIQUE] INDEX CONCURRENTLY IF NOT EXISTS"
	dropShape  = "DROP INDEX CONCURRENTLY IF EXISTS <one index>"
)

const oneStatementRefusal = "non-transactional migration must contain exactly one statement, " + buildShape + " or " + dropShape

func concurrentIndex(sql string) (concurrentStatement, error) {
	tree, err := parseTree(sql)
	if err != nil {
		return concurrentStatement{}, concurrentIndexParseError(err)
	}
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

func (s concurrentStatement) declarationRefusal(declared time.Duration) error {
	if s.Drop || declared == 0 {
		return nil
	}
	return fmt.Errorf("non-transactional migration declares a statement timeout of %s on a concurrent index build, "+
		"which runs with no statement bound: only a concurrent drop takes -- pgmigrate:statement-timeout", declared)
}

func concurrentIndexParseError(err error) error {
	if errors.Is(err, errParserPanicked) {
		return errors.New("cannot parse non-transactional migration")
	}
	return fmt.Errorf("parse non-transactional migration: %w", err)
}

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
// instead (*IndexNameTakenError), because the runner did not build it and IF NOT EXISTS would skip
// over it, and so, for a unique build, is a valid index of that name there that is not unique.
// A drop needs no such step, since it is idempotent as it stands. Its IF EXISTS makes a repeat
// after a failed version record a no-op. A drop that failed part-way, after Postgres committed the
// index's INVALID state in a transaction of its own, leaves the index standing, INVALID, and the
// next attempt's drop finishes it: Postgres lets a DROP INDEX CONCURRENTLY run again over an index
// that an earlier one left so (index_set_state_flags).
// The session takes PinSession's settings: lock_timeout at l's Timeout, which the statement's own
// lock_timeout then replaces, the text settings (textSettings), and session_authorization, role
// and search_path at the values that RESET gives them (resetSettings). A drop also runs with
// statement_timeout at the migration's declared bound or else IndexBuildStatementTimeout
// (buildStatementTimeout), so it is bounded whatever the session starts with, the role's default
// in Dispatch's database or none. A build runs with indexBuildSettings instead, each stated with
// its reason there or at IndexBuildMaintenanceWorkMem, statement_timeout and transaction_timeout at
// 0 among them, so neither a bound nor the role's default ends it; a drop builds nothing and leaves
// the others as the session has them. Each takes its value whatever the session, a connection
// option or a database default set. Each setting it sets is read first and given its value back on
// return, so a caller that pinned the session before it (PinSession) has the pinned values on
// return too, lock_timeout at l's Timeout and its own statement_timeout among them, whatever code
// the statement ran set.
// After a statement that succeeded, with a zero Deadline, that restore runs on ctx and arms no
// timer, as the caller's version record after it does: a slow restore delays the boot instead of
// failing a migration that applied. After an error, with a nonzero Deadline, or after a build that
// outlives ctx (ExecNonTransactionalOutlivingCancel), it runs on ctx without its cancellation,
// under diagnosisCleanupTimeout on l's Clock or by l's Deadline. The same lock watch observes waits
// of the leftover's drop and of the statement, reading every watchInterval of l's
// IndexBuildTimeout. A timed-out wait of either comes back as a *LockTimeoutError naming that bound;
// after the attempt releases its locks, RetryLockTimeouts diagnoses the holders and tries again
// within the run's budget. A wait that timed out after IndexBuildLockTimeout has spent more than
// LockTimeoutRetryBudget, so the next start runs the migration again.
// A drop that outlasts its statement bound fails with Postgres's SQLSTATE 57014, prefixed with the
// migration's file name. signIn has Exec's meaning.
// A Timeout or IndexBuildTimeout (timeoutRefusal) or a Migration.StatementTimeout
// (statementTimeoutRefusal) that Postgres cannot take, and a statement bound declared on a build
// (declarationRefusal), are refused first, before the settings are read, the session is pinned, a
// leftover is dropped or a watch starts, so the session is left as it was found and nothing is
// built or dropped.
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
	Name                 string
	Schema, Table, Index string
	Definition           string
}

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
	Name          string
	Schema, Index string
	Before        func(ctx context.Context, conn *pgx.Conn) error
}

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

func (l Locking) execNonTransactional(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error, sent func(), waits bool) error {
	if err := l.timeoutRefusal(); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if err := migration.statementTimeoutRefusal(); err != nil {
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
	if err := statement.declarationRefusal(migration.StatementTimeout); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if waits && (statement.Drop || statement.Build.Unique) {
		return fmt.Errorf("migration %s: waiting requires a non-unique index build", migration.Name)
	}
	return l.execConcurrent(ctx, conn, migration, statement, signIn, sent, nil, waits)
}

func (l Locking) execConcurrent(ctx context.Context, conn *pgx.Conn, migration Migration, statement concurrentStatement, signIn func(context.Context, *pgx.ConnConfig) error, sent func(), before func(context.Context, *pgx.Conn) error, waits bool) (err error) {
	pinned := l.pinSettings()
	names := make([]string, 0, len(pinned)+len(resetSettings)+len(indexBuildSettingNames))
	for _, s := range pinned {
		names = append(names, s.name)
	}
	if statement.Drop {
		names = append(names, "statement_timeout")
	} else {
		names = append(names, indexBuildSettingNames...)
	}
	previous, err := currentSettings(ctx, conn, append(names, resetSettings...))
	if err != nil {
		return fmt.Errorf("migration %s: read session settings: %w", migration.Name, err)
	}
	defer func() {
		cleanup := ctx
		if err != nil || !l.Deadline.IsZero() || sent != nil {
			var cancel context.CancelFunc
			cleanup, cancel = l.Deadline.WithTimeout(l.clock(), context.WithoutCancel(ctx), diagnosisCleanupTimeout)
			defer cancel()
		}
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
	bounds := []setting{{"lock_timeout", l.indexBuildTimeoutSetting()}}
	if statement.Drop {
		bounds = append(bounds, setting{"statement_timeout", millisecondsSetting(migration.buildStatementTimeout())})
	}
	bound, args := setConfig(false, bounds)
	if _, err := conn.Exec(ctx, bound, args...); err != nil {
		return fmt.Errorf("migration %s: set the statement's lock_timeout and statement_timeout: %w", migration.Name, err)
	}
	if !statement.Drop {
		if _, err := conn.Exec(ctx, indexBuildSettings, IndexBuildMaintenanceWorkMem); err != nil {
			return fmt.Errorf("migration %s: set the index build's settings: %w", migration.Name, err)
		}
		if err := l.dropOwnLeftover(ctx, conn, migration, statement.Build, signIn); err != nil {
			return err
		}
	}
	if statement.Drop {
		sent = nil
	}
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
		l.run = nil
		execErr = l.execWatched(ctx, conn, migration, signIn, sent, waitingIndexBuild(migration.Name))
	} else {
		execErr = l.execWatched(ctx, conn, migration, signIn, sent)
	}
	var timedOut *LockTimeoutError
	if statement.Drop && errors.As(execErr, &timedOut) {
		timedOut.Drop = true
	}
	if statement.Build.Unique {
		return uniqueBuildError(execErr, statement.Build)
	}
	return execErr
}

func (m Migration) buildStatementTimeout() time.Duration {
	return cmp.Or(m.StatementTimeout, IndexBuildStatementTimeout)
}

const uniqueViolation = "23505"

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

// IndexNameTakenError is each of dropOwnLeftover's three refusals: a relation of the index's name
// that is not the index the migration would build, which the build's IF NOT EXISTS would skip
// over. Only an operator's rename or drop clears it, so a caller that tries other failures again
// tells it from them by its type. Index is the index the migration builds, and Reason says which
// of the three it is, in the refusal's words after the migration's name: a relation that is no
// index, an index the runner did not build (on another table), or, for a unique build, a valid
// index that is not unique; each names the relation and the way out.
type IndexNameTakenError struct {
	Migration, Index string
	Reason           string
}

func (e *IndexNameTakenError) Error() string {
	return "migration " + e.Migration + ": " + e.Reason
}

// BuiltIndexSQL is the catalog's test that the index whose pg_index row the SQL alias index names
// is the index a build of its name on its table already made, which the build's IF NOT EXISTS
// skips: valid, ready and live, and unique where unique, a SQL boolean expression, is true. The
// runner refuses a valid index of the build's name on its table that fails it, one that is not
// unique under a unique build's name (*IndexNameTakenError), so a caller that reads an index as
// built by this test reads it as the runner's build does.
func BuiltIndexSQL(index, unique string) string {
	return "(" + index + ".indisvalid and " + index + ".indisready and " + index + ".indislive and (" + index + ".indisunique or not (" + unique + ")))"
}

// runner's own leftover: it drops it, so the build that follows makes it again. An index of that
// name on that table that BuiltIndexSQL reads as built is the index this migration builds, and the
// build's IF NOT EXISTS skips over it; a valid one it does not read as built, one that is not
// unique for a unique build, is refused, since the skip would leave no unique index of that name.
// Any other relation of that name is one the runner did not build, and it is refused. An index of
// another name is neither dropped nor refused.
func (l Locking) dropOwnLeftover(ctx context.Context, conn *pgx.Conn, migration Migration, index indexStatement, signIn func(context.Context, *pgx.ConnConfig) error) error {
	table := pgx.Identifier{index.Relation.Relname}
	if index.Relation.Schemaname != "" {
		table = pgx.Identifier{index.Relation.Schemaname, index.Relation.Relname}
	}
	target := table.Sanitize()
	// no pg_index row, so coalesce reads its indisvalid, its table and its being built as false.
	var schema, relkind string
	var valid, onTarget, built bool
	err := conn.QueryRow(ctx, `select n.nspname, c.relkind, coalesce(i.indisvalid, false),
			coalesce(i.indrelid = to_regclass($1), false), coalesce(`+BuiltIndexSQL("i", "$3::boolean")+`, false)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		left join pg_index i on i.indexrelid = c.oid
		where c.relname = $2 and c.relnamespace =
			(select relnamespace from pg_class where oid = to_regclass($1))`, target, index.Idxname, index.Unique).
		Scan(&schema, &relkind, &valid, &onTarget, &built)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("migration %s: check for a relation named %s: %w", migration.Name, index.Idxname, err)
	}
	qualified := pgx.Identifier{schema, index.Idxname}.Sanitize()
	switch {
	case relkind != "i":
		return &IndexNameTakenError{Migration: migration.Name, Index: index.Idxname, Reason: fmt.Sprintf("%s is a relation of relkind %q, not a plain index the runner can DROP INDEX CONCURRENTLY; the build's IF NOT EXISTS would skip over it and the index would never be built on %s. Rename or remove that relation, then retry the migration", qualified, relkind, target)}
	case !onTarget:
		validity := "an INVALID"
		if valid {
			validity = "a VALID"
		}
		return &IndexNameTakenError{Migration: migration.Name, Index: index.Idxname, Reason: fmt.Sprintf("index %s is %s index on another table, so it is not this migration's to drop; the build's IF NOT EXISTS would skip over it and the index would never be built on %s. Rename it, or run DROP INDEX CONCURRENTLY %s outside a transaction if it is unwanted, then retry the migration", qualified, validity, target, qualified)}
	case built:
		// The index this migration builds, already built: the build skips it.
		return nil
	case valid:
		return &IndexNameTakenError{Migration: migration.Name, Index: index.Idxname, Reason: fmt.Sprintf("index %s on %s is a VALID index that is not UNIQUE; the build's IF NOT EXISTS would skip over it and the unique index would never be built. Rename it, or run DROP INDEX CONCURRENTLY %s outside a transaction if it is unwanted, then retry the migration", qualified, target, qualified)}
	}
	slog.Warn("pgmigrate: dropping an INVALID index of this migration's own name, then building it again",
		"migration", migration.Name, "index", qualified, "table", target)
	drop := Migration{Name: migration.Name, SQL: "drop index concurrently if exists " + qualified, NonTransactional: true}
	if err := l.execWatched(ctx, conn, drop, signIn, nil); err != nil {
		return fmt.Errorf("drop the INVALID index %s of this migration's own name, left by a build that failed or is still running: %w", qualified, err)
	}
	return nil
}
