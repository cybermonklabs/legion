package pgmigrate

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	oneQueryLockTimeout      = 50 * time.Millisecond
	oneQueryStatementTimeout = 150 * time.Millisecond
)

// ExecOneQuery applies one migration, its record in table and its commit in one simple query on conn, which is
// in no transaction, and holds no lock over a trip. It is for a table that other programs read within a short
// limit. Each of their reads stands behind a request for ACCESS EXCLUSIVE that waits, and behind one that is
// granted, also while the server waits for the next statement of a connection that has gone silent.
//
// The query first waits for the locks that stop no read and no write of a row: lock, the advisory lock of the
// table's runners, and SHARE UPDATE EXCLUSIVE on each table of FirstLockTables, which moves an autovacuum out of
// the way. Then it takes ACCESS EXCLUSIVE on those tables with NOWAIT. A lock that the text needs beside them ends
// it after 50 milliseconds, and each statement of the text after 150. So the text has to be short: a scan or a
// rewrite of a large table never ends within that.
//
// PostgreSQL 13 and later count statement_timeout for each statement of a query, older ones from its start.
//
// Where a lock is not free or a statement ran too long, the server has rolled everything back, and ExecOneQuery
// tries again after a pause, within l's RetryBudget, and logs which sessions held the locks. Any other error can
// also come from another runner that applied the migration first: the caller reads table again before it counts
// the error as a failure. ExecOneQuery leaves settings on conn's session (ResetSession).
func (l Locking) ExecOneQuery(ctx context.Context, conn *pgx.Conn, lock int64, table string, migration Migration) error {
	switch {
	case migration.NonTransactional:
		return fmt.Errorf("migration %s is non-transactional, so no one query can hold it", migration.Name)
	case migration.Baseline != nil:
		return fmt.Errorf("migration %s is a baseline; a runner runs one only on an empty version table (ExecBaseline)", migration.Name)
	case migration.StatementTimeout != 0:
		return fmt.Errorf("migration %s declares a statement timeout, and each statement of a migration in one query ends after %s, since it holds up every read of its tables: remove the declaration", migration.Name, oneQueryStatementTimeout)
	}
	l.Timeout = l.firstLockTimeout()
	if err := l.timeoutRefusal(); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if _, err := conn.Exec(ctx, resetSession); err != nil {
		return fmt.Errorf("migration %s: set session_authorization, role and search_path to their reset values: %w", migration.Name, err)
	}
	pin, args := setConfig(false, textSettings)
	if _, err := conn.Exec(ctx, pin, args...); err != nil {
		return fmt.Errorf("migration %s: pin the settings under which its text is read: %w", migration.Name, err)
	}
	return l.retryLockTimeouts(ctx, "a migration", "migration", migration.Name, func(err error) bool {
		return lockTimedOut(err) || ranPastStatementTimeout(err)
	}, func(ctx context.Context) error { return l.oneQuery(ctx, conn, lock, table, migration) })
}

func (l Locking) oneQuery(ctx context.Context, conn *pgx.Conn, lock int64, table string, migration Migration) error {
	tables, err := FirstLockTables(ctx, conn, migration.SQL)
	if err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	ended := markRunning(conn.PgConn(), migration.Name)
	_, err = conn.Exec(ctx, l.oneQueryText(tables, lock, table, migration))
	ended()
	if err == nil {
		return nil
	}
	if !conn.IsClosed() {
		ending, cancel := l.deadline().WithTimeout(l.clock(), context.WithoutCancel(ctx), LockTimeout)
		defer cancel()
		if _, rollback := conn.Exec(ending, "rollback"); rollback != nil {
			return fmt.Errorf("migration %s: %w (and its rollback: %v)", migration.Name, err, rollback)
		}
	}
	if !isLockNotAvailable(err) {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	return &LockTimeoutError{Migration: migration.Name, Timeout: l.timeout(), Err: err, diagnose: func(ctx context.Context) []string {
		return l.holdersNow(ctx, conn, lock, tables)
	}}
}

func (l Locking) oneQueryText(tables []FirstLockTable, lock int64, table string, migration Migration) string {
	bounds := setLocal(withTextSettings(
		setting{"lock_timeout", millisecondsSetting(oneQueryLockTimeout)},
		setting{"statement_timeout", millisecondsSetting(oneQueryStatementTimeout)},
	))
	var query strings.Builder
	fmt.Fprintf(&query, "begin isolation level read committed;\n%sselect pg_advisory_xact_lock(%d);\n",
		setLocal([]setting{{"lock_timeout", l.timeoutSetting()}}), lock)
	if len(tables) > 0 {
		fmt.Fprintf(&query, "%s;\n%s;\n", lockTables(tables, "share update exclusive mode"), lockTables(tables, "access exclusive mode nowait"))
	}
	fmt.Fprintf(&query, "%s%s\n;\n%s\n%s%s;\ncommit", bounds, migration.SQL, resetLocal, bounds, recordOrFail(table, migration))
	return query.String()
}

func setLocal(settings []setting) string {
	var text strings.Builder
	for _, s := range settings {
		fmt.Fprintf(&text, "set local %s = %s;\n", s.name, quoteLiteral(s.value))
	}
	return text.String()
}

func quoteLiteral(text string) string { return "'" + strings.ReplaceAll(text, "'", "''") + "'" }

func recordOrFail(table string, migration Migration) string {
	recorded := migration.RecordedIdentity()
	return fmt.Sprintf(`do $record$
declare
	wrote bigint;
begin
	insert into %s (version, name, checksum, applied_checksum) values (%d, %s, %s, %s);
	get diagnostics wrote = row_count;
	if wrote <> 1 then
		raise exception 'the insert of the migration''s record wrote %% rows, want 1: a trigger or rule on that table kept the row out', wrote;
	end if;
end
$record$`, pgx.Identifier{table}.Sanitize(), migration.Version, quoteLiteral(recorded.Name), quoteLiteral(recorded.Checksum), quoteLiteral(migration.AppliedChecksum()))
}

func (l Locking) holdersNow(ctx context.Context, conn *pgx.Conn, lock int64, tables []FirstLockTable) []string {
	ctx, cancel := l.deadline().WithTimeout(l.clock(), ctx, LockTimeout)
	defer cancel()
	relations := make([]uint32, len(tables))
	for i, table := range tables {
		relations[i] = table.OID
	}
	var holders []Session
	if err := conn.QueryRow(ctx, `select coalesce((`+selectSessions+`
			where a.pid <> pg_backend_pid() and exists (
				select from pg_locks h
				where h.pid = a.pid and h.granted and h.database = (select oid from pg_database where datname = current_database())
					and (h.relation = any($1) or h.locktype = 'advisory' and h.classid::bigint << 32 | h.objid::bigint = $2 and h.objsubid = 1))
		), '[]')`, relations, lock).Scan(&holders); err != nil {
		return []string{"the holders of the locks" + notCollected + err.Error()}
	}
	return []string{"the sessions that hold the locks now: " + sessionList(holders)}
}
