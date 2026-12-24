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

func ExecNonTransactional(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	return Locking{}.ExecNonTransactional(ctx, conn, migration, signIn)
}

func (l Locking) ExecNonTransactional(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	return l.execNonTransactional(ctx, conn, migration, signIn, nil, false)
}

func (l Locking) ExecNonTransactionalWaiting(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	return l.execNonTransactional(ctx, conn, migration, signIn, nil, true)
}

func (l Locking) ExecNonTransactionalOutlivingCancel(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error, sent func()) error {
	return l.execNonTransactional(ctx, conn, migration, signIn, sent, false)
}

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

func (l Locking) dropOwnLeftover(ctx context.Context, conn *pgx.Conn, migration Migration, index indexStatement, signIn func(context.Context, *pgx.ConnConfig) error) error {
	table := pgx.Identifier{index.Relation.Relname}
	if index.Relation.Schemaname != "" {
		table = pgx.Identifier{index.Relation.Schemaname, index.Relation.Relname}
	}
	target := table.Sanitize()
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
		return nil
	}
	if err != nil {
		return fmt.Errorf("migration %s: check for a relation named %s: %w", migration.Name, index.Idxname, err)
	}
	qualified := pgx.Identifier{schema, index.Idxname}.Sanitize()
	switch {
	case relkind != "i":
		return fmt.Errorf("migration %s: %s is a relation of relkind %q, not a plain index the runner can DROP INDEX CONCURRENTLY; the build's IF NOT EXISTS would skip over it and the index would never be built on %s. Rename or remove that relation, then retry the migration", migration.Name, qualified, relkind, target)
	case !onTarget:
		validity := "an INVALID"
		if valid {
			validity = "a VALID"
		}
		return fmt.Errorf("migration %s: index %s is %s index on another table, so it is not this migration's to drop; the build's IF NOT EXISTS would skip over it and the index would never be built on %s. Rename it, or run DROP INDEX CONCURRENTLY %s outside a transaction if it is unwanted, then retry the migration", migration.Name, qualified, validity, target, qualified)
	case valid && index.Unique && !unique:
		return fmt.Errorf("migration %s: index %s on %s is a VALID index that is not UNIQUE; the build's IF NOT EXISTS would skip over it and the unique index would never be built. Rename it, or run DROP INDEX CONCURRENTLY %s outside a transaction if it is unwanted, then retry the migration", migration.Name, qualified, target, qualified)
	case valid:
		return nil
	}
	slog.Warn("pgmigrate: dropping an INVALID index of this migration's own name, then building it again",
		"migration", migration.Name, "index", qualified, "table", target)
	drop := Migration{Name: migration.Name, SQL: "drop index concurrently if exists " + qualified, NonTransactional: true}
	if err := l.execWatched(ctx, conn, drop, signIn, nil); err != nil {
		return fmt.Errorf("drop the INVALID index %s of this migration's own name, left by a build that failed or is still running: %w", qualified, err)
	}
	return nil
}
