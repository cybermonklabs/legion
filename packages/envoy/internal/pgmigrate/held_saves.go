package pgmigrate

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// HeldSave is the session that had waited longest for a migration when the lock watch read it: a
// read or a save that wanted a table, a row or an advisory lock. Object is the table, or the kind
// of lock where PostgreSQL shows none, as for an advisory lock.
type HeldSave struct {
	PID    uint32
	Object string
	Waited time.Duration
}

// HeldSavesError is a migration that the lock watch broke off at its work, because a read or a save
// had waited for it past Locking.HoldLimit. RetryLockTimeouts does not try it again, since it would
// hold the same sessions up again. A migration that itself waited for a lock while that read or save
// waited ends as a *LockTimeoutError whose Held is set, and is tried again.
type HeldSavesError struct {
	Migration string
	Ran       time.Duration
	Held      HeldSave
	Err       error
}

func (e *HeldSavesError) Error() string {
	return fmt.Sprintf("migration %s was broken off after %s and applied nothing: %s for it on %s. The file stays pending, and each later run tries it again before any later file, so change this file, with its -- replaces: line: %v",
		e.Migration, e.Ran.Round(time.Millisecond), e.Held.waited(), e.Held.Object, e.Err)
}

func (e *HeldSavesError) Unwrap() error { return e.Err }

func (s HeldSave) waited() string {
	return fmt.Sprintf("a read or a save (pid %d) had waited %s", s.PID, s.Waited.Round(time.Millisecond))
}

const heldSaveQuery = `
	with held as materialized (
		select w.pid, clock_timestamp() - w.waitstart as waited,
			coalesce(w.relation::regclass::text,
				(select t.relation::regclass::text from pg_locks t where t.pid = w.pid and t.locktype = 'tuple' and t.granted limit 1),
				w.locktype) as object
		from (
			select l.pid, l.waitstart, l.relation, l.locktype
			from pg_locks l
			where not l.granted and l.waitstart < clock_timestamp() - interval '100 milliseconds'
				and (l.locktype in ('transactionid', 'tuple', 'advisory')
					or l.locktype = 'relation' and l.mode in ('AccessShareLock', 'RowShareLock', 'RowExclusiveLock'))
			order by l.waitstart
			offset 0
		) w
		where $1::int = any(pg_blocking_pids(w.pid))
		limit 1
	)
	select exists (select 1 from pg_locks q where q.pid = $1::int and not q.granted),
		case when h.waited > nullif($2::interval, interval '0') and exists (
				select 1 from pg_stat_activity a
				where a.pid = $1::int and a.state = 'active' and a.query_start = $3::timestamptz)
			then pg_cancel_backend($1::int) else false end,
		(select a.query_start from pg_stat_activity a where a.pid = $1::int),
		coalesce(h.pid, 0), coalesce(h.object, ''), coalesce(h.waited, interval '0')
	from (select 1) one left join held h on true`

type heldSaves struct {
	limit     time.Duration
	statement *time.Time
	longest   time.Duration
	queuedAt  time.Time
	queued    bool
	cut       *HeldSave
}

func (l Locking) heldSavesOf(migration Migration) *heldSaves {
	switch {
	case l.HoldLimit <= 0:
		return nil
	case migration.Baseline != nil:
		return &heldSaves{}
	case !migration.NonTransactional:
		return &heldSaves{limit: l.HoldLimit}
	case l.run != nil && migration.Version != 0:
		return &heldSaves{}
	}
	return nil
}

func withHeldSaves(held *heldSaves) watchOption {
	return func(w *watch) { w.held, w.reads = held, append(w.reads, held.read) }
}

func (h *heldSaves) read(ctx context.Context, conn *pgx.Conn, pid uint32) error {
	var queued, cancelled bool
	var statement *time.Time
	var save HeldSave
	if err := conn.QueryRow(ctx, heldSaveQuery, pid, h.limit, h.statement).Scan(&queued, &cancelled, &statement, &save.PID, &save.Object, &save.Waited); err != nil {
		return err
	}
	h.statement, h.longest = statement, max(h.longest, save.Waited)
	if queued {
		h.queuedAt = time.Now()
	}
	if cancelled && h.cut == nil {
		h.queued, h.cut = time.Since(h.queuedAt) < save.Waited, &save
	}
	return nil
}

func (h *heldSaves) cutOf(err error) *HeldSave {
	if h == nil || !mayBeTheCutsCancel(err) {
		return nil
	}
	return h.cut
}

const ranLine = "pgmigrate: a migration's statements ran"

func (h *heldSaves) logRan(migration string, ran time.Duration) {
	if h != nil {
		slog.Info(ranLine, "migration", migration, "took", ran.Round(time.Millisecond), "longest_wait", h.longest.Round(time.Millisecond))
	}
}
