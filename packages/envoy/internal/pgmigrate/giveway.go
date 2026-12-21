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

// giveWayMessage is the WARN line a lock watch under Locking.GiveWayTo writes once for each
// session it cancels (giveWay.log).
const giveWayMessage = "pgmigrate: cancelled a background index build that blocked the migration, which gives way to it"

// giveWayColumn is the column a reading under Locking.GiveWayTo, $2, adds to lockWaitQuery's or
// cancelWaitQuery's. Where the runner's ungranted lock is a relation's, it calls pg_cancel_backend
// on each session of the current database that pg_blocking_pids names and whose application_name
// is $2, and answers each session it signalled, in a JSON array, with the index that session
// builds or drops: a build's from pg_stat_progress_create_index, since a concurrent build that
// waits holds no lock on its index, and a drop's from that session's lock on a relation of relkind
// i. A wait of any other locktype cancels nobody: a concurrent build waits for older snapshots on
// a virtualxid, which a partial or expression build on another table holds for as long as its
// scan runs, and that build must go on. The read and the cancels are one statement, so a cancel
// goes only to a session that blocks the wait as the statement reads it. offset 0 keeps the
// subquery from being pulled up, so each session's index is read before its cancel, while a
// drop's lock on its index is still there to read.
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

// giveWayLockWaitQuery and giveWayCancelWaitQuery are lockWaitQuery and cancelWaitQuery with
// giveWayColumn: a watch's readings under Locking.GiveWayTo, before an attempt's cut and from it.
const (
	giveWayLockWaitQuery   = lockWaitColumns + giveWayColumn + lockWaitRows
	giveWayCancelWaitQuery = lockWaitColumns + cancelWaitColumn + giveWayColumn + lockWaitRows
)

// gaveWay is a session a reading under Locking.GiveWayTo signalled, as giveWayColumn answers it:
// its pid, and the index it builds or drops, "" where the reading found neither a progress row of
// it nor its lock on an index.
type gaveWay struct {
	PID   uint32 `json:"pid"`
	Index string `json:"index"`
}

// giveWay is what a watch under Locking.GiveWayTo reads and logs with: the migration its WARN
// lines name, the application whose sessions its readings cancel, and the pids it has logged,
// which only the watch's goroutine touches.
type giveWay struct {
	migration, application string
	logged                 map[uint32]bool
}

// withGiveWay has a watch take each reading with giveWayColumn, cancelling application's sessions
// that block a relation lock its backend waits for, and log each one it cancels for migration.
func withGiveWay(migration, application string) watchOption {
	return func(w *watch) {
		w.giveWay = &giveWay{migration: migration, application: application, logged: map[uint32]bool{}}
	}
}

// log writes giveWayMessage for each session of signalled that no earlier reading of the watch
// signalled, with the migration, the index, the table and the mode the runner waits for (wait's
// Object and Mode) and the session's pid. A session that still blocks the wait at the next reading
// is signalled again, and logged once.
func (g *giveWay) log(wait LockWait, signalled []gaveWay) {
	for _, s := range signalled {
		if g.logged[s.PID] {
			continue
		}
		g.logged[s.PID] = true
		slog.Warn(giveWayMessage, "migration", g.migration, "index", s.Index, "table", wait.Object, "pid", s.PID, "mode", wait.Mode)
	}
}

// deadlockDetected is the SQLSTATE of a statement that Postgres's deadlock check ended.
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
	PIDs      []uint32 // the other processes the deadlock's detail names
	Err       error    // Postgres's 40P01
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

// deadlockProcess is each process a deadlock's detail names, as Postgres writes it under an
// English lc_messages: "Process 123 waits for ShareLock on virtual transaction 4/12; blocked by
// process 456." A detail in another language names none, and its deadlock returns as it is.
var deadlockProcess = regexp.MustCompile(`(?i)\bprocess (\d+)`)

// giveWayDeadlockQuery answers whether a process of $1, a list with no pid twice, carries
// application_name $2 or is no longer a session of the current database.
const giveWayDeadlockQuery = `select coalesce(bool_or(a.application_name = $2), false) or count(*) < cardinality($1::int[])
	from pg_stat_activity a
	where a.pid = any($1::int[]) and a.datid = (select oid from pg_database where datname = current_database())`

// giveWayDeadlock is err, the error of a non-transactional attempt's statement on conn, as l reads
// it: under GiveWayTo, a *GiveWayDeadlockError where err is SQLSTATE 40P01 and a process its
// detail names, other than conn's own, carries GiveWayTo or is no longer a session of the current
// database; err itself otherwise, and where the read fails. It reads pg_stat_activity on conn,
// which the failed statement has left idle, so it takes no other connection. A transactional
// attempt needs no such read: its watch cancels a session of GiveWayTo that blocks it at its first
// reading, 80 ms or 200 ms in, before Postgres's deadlock check at deadlock_timeout, 1 s by
// default.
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
