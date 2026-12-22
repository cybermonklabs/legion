package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// deadlockDetected is the SQLSTATE Postgres's deadlock check ends a statement with.
const deadlockDetected = "40P01"

// DeadlockWithMaintenanceError is a watched statement that Postgres's deadlock check ended in a
// cycle with a maintenance backend of its GiveWay's, before its lock watch's first reading could
// cancel that backend. A concurrent index build or drop, or a marked migration, whose lock waits are
// bounded at IndexBuildLockTimeout, is watched every 12 s, far past deadlock_timeout (1 s): when it
// starts while a maintenance REINDEX CONCURRENTLY still waits for the table's writers, it waits for
// the REINDEX's table lock, and the REINDEX's later wait for older snapshots waits for it. The
// REINDEX's wait has taken its list of older transactions by then, so the next attempt, a
// transaction that list does not hold, waits for the REINDEX alone, and its watch cancels it.
// RetryLockTimeouts and RetryMaintenanceDeadlocks try the statement again after it.
type DeadlockWithMaintenanceError struct {
	Migration string
	// PID and Application are the maintenance backend in the cycle, as the lookup after the
	// deadlock read it.
	PID         uint32
	Application string
	// Err is Postgres's own error, SQLSTATE 40P01.
	Err error
}

func (e *DeadlockWithMaintenanceError) Error() string {
	return fmt.Sprintf("migration %s ended in a deadlock with maintenance backend %d (%s) before its lock watch could cancel that backend; the next attempt waits for it under the watch: %v",
		e.Migration, e.PID, e.Application, e.Err)
}

func (e *DeadlockWithMaintenanceError) Unwrap() error { return e.Err }

// isMaintenanceDeadlock reports whether err is a watched statement's deadlock with a maintenance
// backend, the one deadlock the retries try again after (retriable, RetryMaintenanceDeadlocks).
func isMaintenanceDeadlock(err error) bool {
	var deadlock *DeadlockWithMaintenanceError
	return errors.As(err, &deadlock)
}

// retriable is what RetryLockTimeouts tries a step again after: a lock wait that timed out, or a
// deadlock with a maintenance backend.
func retriable(err error) bool {
	var lockTimeout *LockTimeoutError
	return errors.As(err, &lockTimeout) || isMaintenanceDeadlock(err)
}

// RetryMaintenanceDeadlocks runs attempt, a concurrent index build or drop named name that its
// caller makes once and does not retry after a lock timeout (store.Store's search index and meaning
// vector index builds), again after a deadlock with a maintenance backend
// (DeadlockWithMaintenanceError), with RetryLockTimeouts' pauses, budget and WARN lines. Any other
// error, a lock timeout among them, comes back from the attempt that met it.
func (l Locking) RetryMaintenanceDeadlocks(ctx context.Context, name string, attempt func(context.Context) error) error {
	return l.retryLockTimeouts(ctx, "an index build or drop", "build", name, isMaintenanceDeadlock, attempt)
}

// deadlockProcess matches each process a deadlock's DETAIL names: "Process 755 waits for ...;
// blocked by process 800."
var deadlockProcess = regexp.MustCompile(`(?i)\bprocess (\d+)`)

// deadlockPIDs is every process a 40P01's DETAIL names, once each, in order.
func deadlockPIDs(detail string) []uint32 {
	var pids []uint32
	for _, m := range deadlockProcess.FindAllStringSubmatch(detail, -1) {
		pid, err := strconv.ParseUint(m[1], 10, 32)
		if err != nil {
			continue
		}
		if !slices.Contains(pids, uint32(pid)) {
			pids = append(pids, uint32(pid))
		}
	}
	return pids
}

// maintenanceQuery reads, of the backends $1, the first that is a maintenance backend by
// giveWayQuery's test: of this login in this database, its application_name beginning with $4,
// holding the granted session advisory lock ($2, $3) of the two-int form.
const maintenanceQuery = `
	select a.pid, a.application_name
	from pg_stat_activity a
	where a.pid = any($1::int[])
		and a.datname = current_database() and a.usename = current_user
		and starts_with(a.application_name, $4)
		and exists (select 1 from pg_locks k
			where k.pid = a.pid and k.locktype = 'advisory' and k.granted
				and k.classid::bigint = $2 and k.objid::bigint = $3 and k.objsubid = 2)
	order by a.pid
	limit 1`

// maintenanceParty reads, on a connection from dial, whether a backend of pids other than own is a
// maintenance backend of g's, and which. The backend is read after the deadlock, so one that has
// ended since is no party: that deadlock is answered as any other is.
func maintenanceParty(ctx context.Context, dial func(context.Context) (*pgx.Conn, func(), error), g *GiveWay, own uint32, pids []uint32) (pid uint32, application string, found bool) {
	others := make([]int32, 0, len(pids))
	for _, p := range pids {
		if p != own {
			others = append(others, int32(p))
		}
	}
	if len(others) == 0 {
		return 0, "", false
	}
	conn, release, err := dial(ctx)
	if err != nil {
		return 0, "", false
	}
	defer func() {
		_ = conn.Close(context.WithoutCancel(ctx))
		if release != nil {
			release()
		}
	}()
	err = conn.QueryRow(ctx, maintenanceQuery, others, int64(uint32(g.Namespace)), int64(uint32(g.Key)), g.ApplicationPrefix).Scan(&pid, &application)
	return pid, application, err == nil
}
