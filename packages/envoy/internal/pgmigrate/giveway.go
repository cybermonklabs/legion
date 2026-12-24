package pgmigrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const giveWayMessage = "pgmigrate: cancelled a background index build that blocked the migration, which gives way to it"

const giveWayIndexName = `coalesce(
					(select p.index_relid::regclass::text from pg_stat_progress_create_index p
						where p.pid = a.pid and p.datid = a.datid and p.index_relid <> 0),
					(select string_agg(l.relation::regclass::text, ', ' order by l.relation)
						from pg_locks l join pg_class c on c.oid = l.relation
						where l.pid = a.pid and l.database = a.datid and l.granted and l.locktype = 'relation'
							and c.relkind = 'i'))`

// giveWayJobSession is a session of the application that gives way ($2), in the current database,
// and not the runner's own. runner names the runner's pid: the lock watch reads on a connection of
// its own, so it names the runner by the pid it watches, where the runner's own reads name
// pg_backend_pid().
func giveWayJobSession(runner string) string {
	return `a.datid = (select oid from pg_database where datname = current_database())
				and a.application_name = $2::text
				and a.pid <> ` + runner
}

func giveWayCancel(runner, blockers string) string {
	return `coalesce((
		select json_agg(json_build_object('pid', g.pid, 'index', g.index_name)) filter (where pg_cancel_backend(g.pid))
		from (
			select a.pid, ` + giveWayIndexName + ` as index_name
			from pg_stat_activity a
			where ` + giveWayJobSession(runner) + `
				and (` + blockers + `)
			offset 0
		) g
	), '[]')`
}

var (
	giveWayColumn = `,
	` + giveWayCancel("$1", `w.locktype = 'relation' and a.pid = any((select pg_blocking_pids(w.pid))::int[])`)
	giveWayLockWaitQuery   = lockWaitColumns + giveWayColumn + lockWaitRows
	giveWayCancelWaitQuery = lockWaitColumns + cancelWaitColumn + giveWayColumn + lockWaitRows
	giveWayOnQuery         = `select ` + giveWayCancel("pg_backend_pid()", `exists (select 1 from pg_locks h
					where h.pid = a.pid and h.database = a.datid and h.locktype = 'relation' and h.relation = to_regclass($1::text))`)
	giveWayDeadlockQuery = `select coalesce(bool_or(` + giveWayJobSession("pg_backend_pid()") + `), false) or count(*) < cardinality($1::int[])
	from pg_stat_activity a
	where a.pid = any($1::int[]) and a.datid = (select oid from pg_database where datname = current_database())`
)

type gaveWay struct {
	PID   uint32 `json:"pid"`
	Index string `json:"index"`
}

type giveWay struct {
	migration, application string
	logged                 map[uint32]bool
}

func withGiveWay(migration, application string) watchOption {
	return func(w *watch) {
		w.giveWay = &giveWay{migration: migration, application: application, logged: map[uint32]bool{}}
	}
}

func (g *giveWay) log(wait LockWait, signalled []gaveWay) {
	for _, s := range signalled {
		if g.logged[s.PID] {
			continue
		}
		g.logged[s.PID] = true
		slog.Warn(giveWayMessage, "migration", g.migration, "index", s.Index, "table", wait.Object, "pid", s.PID, "mode", wait.Mode)
	}
}

// A LockMode is a table lock mode as pg_locks names it. LockTableGivingWay writes it as LOCK TABLE
// does, AccessExclusiveLock as "access exclusive".
type LockMode string

const (
	AccessExclusiveLock      LockMode = "AccessExclusiveLock"
	ShareUpdateExclusiveLock LockMode = "ShareUpdateExclusiveLock"
)

func (m LockMode) statement() string {
	name := strings.TrimSuffix(string(m), "Lock")
	var words []string
	start := 0
	for i := 1; i <= len(name); i++ {
		if i == len(name) || 'A' <= name[i] && name[i] <= 'Z' {
			words = append(words, strings.ToLower(name[start:i]))
			start = i
		}
	}
	return strings.Join(words, " ")
}

// GiveWayOn gives way, under GiveWayTo, to the sessions of that application that hold or wait for a
// lock on table in the current database: it cancels each through q and logs it once at WARN as the
// lock watch logs a session it cancels, with mode the lock the migration asked for. Where a lock
// the lock watch does not read finds table taken (SQLSTATE 55P03), a migration's NOWAIT lock
// (LockTableGivingWay) or a lock_timeout that refuses a statement's own lock, the caller gives way
// here and tries again within its budget. With no GiveWayTo it cancels nobody.
func (l Locking) GiveWayOn(ctx context.Context, q Querier, migration, table string, mode LockMode) error {
	if l.GiveWayTo == "" {
		return nil
	}
	var raw []byte
	if err := q.QueryRow(ctx, giveWayOnQuery, table, l.GiveWayTo).Scan(&raw); err != nil {
		return fmt.Errorf("cancel the sessions of %s that hold a lock on %s: %w", l.GiveWayTo, table, err)
	}
	var signalled []gaveWay
	if err := json.Unmarshal(raw, &signalled); err != nil {
		return fmt.Errorf("read the sessions of %s cancelled on %s: %w", l.GiveWayTo, table, err)
	}
	(&giveWay{migration: migration, application: l.GiveWayTo, logged: map[uint32]bool{}}).log(LockWait{Mode: string(mode), Object: table}, signalled)
	return nil
}

// LockTableGivingWay takes mode on table in tx with NOWAIT, for a migration that locks a table
// before its statements, outside the statements the lock watch reads. Where the lock is refused
// (SQLSTATE 55P03), it rolls back to the savepoint it set before the lock, so tx stays usable, gives
// way on table (GiveWayOn) and returns the refusal, which RetryTableLockTimeouts tries again within
// the run's budget.
func (l Locking) LockTableGivingWay(ctx context.Context, tx pgx.Tx, migration, table string, mode LockMode) error {
	if _, err := tx.Exec(ctx, "savepoint nowait_lock"); err != nil {
		return fmt.Errorf("set the savepoint before the lock of %s: %w", table, err)
	}
	_, err := tx.Exec(ctx, "lock table "+pgx.Identifier{table}.Sanitize()+" in "+mode.statement()+" mode nowait")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != lockNotAvailable {
		return err
	}
	if _, rollbackErr := tx.Exec(ctx, "rollback to savepoint nowait_lock"); rollbackErr != nil {
		return errors.Join(err, rollbackErr)
	}
	return errors.Join(err, l.GiveWayOn(ctx, tx, migration, table, mode))
}

const deadlockDetected = "40P01"

// GiveWayDeadlockError is a marked build's or drop's deadlock under Locking.GiveWayTo with a
// session that gives way, or with one that has ended (giveWayDeadlock). A concurrent build of a
// session that gives way can begin its wait for older snapshots after the runner's build or drop
// has taken its snapshot and queued behind that build's SHARE UPDATE EXCLUSIVE on the table:
// Postgres ends the one of the two whose deadlock check runs first, and where that is the runner's,
// the other runs on to its end, so the next attempt meets it no more. RetryLockTimeouts tries it
// again within the run's retry budget, as it does a lock timeout.
type GiveWayDeadlockError struct {
	Migration string
	PIDs      []uint32
	Err       error
}

func (e *GiveWayDeadlockError) Error() string {
	pids := make([]string, len(e.PIDs))
	for i, pid := range e.PIDs {
		pids[i] = strconv.FormatUint(uint64(pid), 10)
	}
	with := "process " + strings.Join(pids, ", ") + ", a session that gives way to the runner's migrations or has ended"
	if len(pids) > 1 {
		with = "processes " + strings.Join(pids, ", ") + ", at least one of them a session that gives way to the runner's migrations or has ended"
	}
	return fmt.Sprintf("migration %s deadlocked with %s, so the runner tries it again: %v", e.Migration, with, e.Err)
}

func (e *GiveWayDeadlockError) Unwrap() error { return e.Err }

var deadlockProcess = regexp.MustCompile(`(?i)\bprocess (\d+)`)

func (l Locking) giveWayDeadlock(ctx context.Context, conn *pgx.Conn, migration string, err error) error {
	var pgErr *pgconn.PgError
	if l.GiveWayTo == "" || !errors.As(err, &pgErr) || pgErr.Code != deadlockDetected {
		return err
	}
	var pids []uint32
	for _, match := range deadlockProcess.FindAllStringSubmatch(pgErr.Detail, -1) {
		pid, parseErr := strconv.ParseUint(match[1], 10, 31)
		if parseErr != nil || uint32(pid) == conn.PgConn().PID() || slices.Contains(pids, uint32(pid)) {
			continue
		}
		pids = append(pids, uint32(pid))
	}
	if len(pids) == 0 {
		return err
	}
	named := make([]int32, len(pids))
	for i, pid := range pids {
		named[i] = int32(pid)
	}
	var givesWay bool
	if readErr := conn.QueryRow(ctx, giveWayDeadlockQuery, named, l.GiveWayTo).Scan(&givesWay); readErr != nil || !givesWay {
		return err
	}
	return &GiveWayDeadlockError{Migration: migration, PIDs: pids, Err: pgErr}
}
