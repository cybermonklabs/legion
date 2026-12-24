package pgmigrate

import (
	"context"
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

const giveWayColumn = `,
		coalesce((
			select json_agg(json_build_object('pid', g.pid, 'index', g.index_name)) filter (where pg_cancel_backend(g.pid))
			from (
				select a.pid, coalesce(
					(select p.index_relid::regclass::text from pg_stat_progress_create_index p
						where p.pid = a.pid and p.datid = a.datid and p.index_relid <> 0),
					(select string_agg(l.relation::regclass::text, ', ' order by l.relation)
						from pg_locks l join pg_class c on c.oid = l.relation
						where l.pid = a.pid and l.database = a.datid and l.granted and l.locktype = 'relation'
							and c.relkind = 'i')) as index_name
				from pg_stat_activity a
				where w.locktype = 'relation'
					and a.datid = (select oid from pg_database where datname = current_database())
					and a.application_name = $2
					and a.pid = any((select pg_blocking_pids(w.pid))::int[])
				offset 0
			) g
		), '[]')`

const (
	giveWayLockWaitQuery   = lockWaitColumns + giveWayColumn + lockWaitRows
	giveWayCancelWaitQuery = lockWaitColumns + cancelWaitColumn + giveWayColumn + lockWaitRows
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

const giveWayDeadlockQuery = `select coalesce(bool_or(a.application_name = $2), false) or count(*) < cardinality($1::int[])
	from pg_stat_activity a
	where a.pid = any($1::int[]) and a.datid = (select oid from pg_database where datname = current_database())`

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
