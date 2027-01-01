package events

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// StallHolderSQL names the event writer of this database, a backend or a prepared transaction,
// whose transaction began first, whether or not it has a transaction id yet, with what it waits for
// and each process that blocks it (pg_blocking_pids, which answers 0 for a prepared transaction). It
// chooses among the transactions oldestEventWriterSQL reads. A pending observation can wait for
// another of them, one that began later and took its transaction id earlier. A prepared transaction
// counts from when it was prepared, since Postgres keeps no earlier time of it, and a writer whose
// start Postgres does not show comes after every other. warnStall reads it, and so does the account
// a test's wait on the horizon prints when it gives up (internal/dispatch/horizontest).
var StallHolderSQL = "with" + eventWritersFrom("pg_locks", "pg_snapshot_xmax(pg_current_snapshot())") + `
	select kind, pid, started, state, application_name, database, query,
		wait_event_type, wait_event, query_start, state_change, (
			select coalesce(jsonb_agg(jsonb_build_object(
				'pid', blocker.pid,
				'state', case when blocker.pid = 0 then 'prepared' else coalesce(b.state, '') end,
				'xact_start', b.xact_start,
				'query', left(coalesce(b.query, ''), 90)) order by blocker.pid), '[]')
			from (select distinct unnest(pg_blocking_pids(holder.pid)) as pid) blocker
			left join pg_stat_activity b on b.pid = blocker.pid
		) as blockers
	from (
		select 'backend' as kind, a.pid, a.xact_start as started, coalesce(a.state, '') as state,
			coalesce(a.application_name, '') as application_name, coalesce(a.datname::text, '') as database,
			left(coalesce(a.query, ''), 90) as query, w.xid,
			a.wait_event_type, a.wait_event, a.query_start, a.state_change
		from writers w join pg_stat_activity a on a.pid = w.pid
		union all
		select 'prepared', 0, p.prepared, 'prepared', '', p.database::text,
			left('prepared transaction ' || p.gid || ' owned by ' || p.owner::text, 90), w.xid,
			null, null, null, null
		from writers w join pg_prepared_xacts p on p.transaction::text::numeric = mod(w.xid, 4294967296)
		where w.pid is null and p.database = current_database()
		order by started nulls last, xid nulls last
		limit 1
	) holder
`

// SetStallWarning replaces two thresholds: stallAfter, how long a pending observation waits
// before warnStall logs it, and warnEvery, how often every warning this Horizon logs repeats -
// the stall warning while the stall stands, the failed-observation warning of run, and the
// failed-persist warning of writePersisted, which hold their own last-warned times but share
// this one rate. A zero argument leaves that threshold as it is, so a caller may set either
// alone and one that sets neither keeps horizonStallAfter and horizonWarnEvery. Call it before
// the Horizon is shared.
//
// A test process needs shorter ones: warnedAt is one field of the Horizon that a process's readers
// share, so at the production horizonWarnEvery a warning logged for one reader can hold the next one
// back for 30 s, and a test that keys on the warning would then see no signal while a transaction
// genuinely held the horizon.
func (h *Horizon) SetStallWarning(stallAfter, warnEvery time.Duration) {
	if stallAfter > 0 {
		h.stallAfter = stallAfter
	}
	if warnEvery > 0 {
		h.warnEvery = warnEvery
	}
}

// stalled returns the oldest pending observation when it has waited stallAfter, no warning has
// been logged within warnEvery and no diagnosis is in flight, and marks the warning logged and
// the diagnosis started. h.mu is held.
func (h *Horizon) stalled(now time.Time) *horizonObservation {
	if len(h.pending) == 0 || now.Sub(h.pending[0].at) < h.stallAfter {
		return nil
	}
	if h.diagnosing {
		return nil
	}
	if !h.warnedAt.IsZero() && now.Sub(h.warnedAt) < h.warnEvery {
		return nil
	}
	h.warnedAt, h.diagnosing = now, true
	oldest := h.pending[0]
	return &oldest
}

type stallBlocker struct {
	PID       int32      `json:"pid"`
	State     string     `json:"state"`
	XactStart *time.Time `json:"xact_start"`
	Query     string     `json:"query"`
}

type stallHolder struct {
	kind, state, application, database, query string
	pid                                       int32
	started, queryStarted, stateChanged       *time.Time
	waitEventType, waitEvent                  *string
	blockers                                  []stallBlocker
}

func (s stallHolder) attrs() []any {
	attrs := []any{"holder", s.kind, "pid", s.pid}
	attrs = appendTime(attrs, "xact_start", s.started)
	attrs = append(attrs, "state", s.state, "application_name", s.application, "database", s.database, "query", s.query)
	attrs = appendTime(attrs, "query_start", s.queryStarted)
	attrs = appendTime(attrs, "state_change", s.stateChanged)
	waits := s.waitEventType != nil && s.waitEvent != nil
	switch {
	case waits:
		attrs = append(attrs, "wait_event_type", *s.waitEventType, "wait_event", *s.waitEvent)
	case s.kind == "prepared":
		attrs = append(attrs, "waits_for", "commit prepared or rollback prepared")
	case s.state == "":
		attrs = append(attrs, "waits_for", "unknown: Postgres hides this backend's activity")
	case len(s.blockers) == 0:
		attrs = append(attrs, "waits_for", "nothing")
	}
	if len(s.blockers) == 0 {
		if waits {
			attrs = append(attrs, "blocked_by", "no backend")
		}
		return attrs
	}
	blockers := make([]any, 0, len(s.blockers))
	for index, blocker := range s.blockers {
		fields := appendTime([]any{"pid", blocker.PID, "state", blocker.State}, "xact_start", blocker.XactStart)
		blockers = append(blockers, slog.Group(strconv.Itoa(index+1), append(fields, "query", blocker.Query)...))
	}
	return append(attrs, slog.Group("blocked_by", blockers...))
}

func appendTime(attrs []any, name string, at *time.Time) []any {
	if at == nil {
		return attrs
	}
	return append(attrs, name, *at)
}

// warnStall logs that oldest has waited pendingFor to be proven safe, naming this Horizon and the
// event writer of this database that StallHolderSQL finds, with what it waits for: waits_for=nothing
// for one that runs, and blocked_by="no backend" for one that waits on no other process. It runs on a
// goroutine of its own (see run), and the diagnosis runs on a context of its own under a short
// deadline, never one derived from the caller's: that one carries the caller's store hold mark
// (poolguard.WithTransactionTracking, poolguard.ForConcurrentRead), with which a Horizon on the shared
// pool (the fallback when the horizon pool cannot open) would have the diagnosis's QueryRow refused as
// a nested acquire. A failed diagnosis is logged in the warning, never returned.
func (h *Horizon) warnStall(oldest horizonObservation, pendingFor time.Duration, safe int64) {
	// The clear is deferred so that it happens however this function ends, and under h.mu
	// because stalled reads the flag: a path that left diagnosing set would have stalled
	// return nil for ever and silence the stall warning for the rest of the process's life.
	defer func() {
		h.mu.Lock()
		h.diagnosing = false
		h.mu.Unlock()
	}()
	attrs := []any{
		"horizon", h.name, "pending_for", pendingFor, "observed_id", oldest.newest, "safe_horizon", safe,
		"observer_xid", oldest.xid,
	}
	diagnosis, cancel := context.WithTimeout(context.Background(), horizonDiagnosisTimeout)
	defer cancel()
	var holder stallHolder
	err := h.db.QueryRow(diagnosis, StallHolderSQL).
		Scan(&holder.kind, &holder.pid, &holder.started, &holder.state, &holder.application, &holder.database, &holder.query,
			&holder.waitEventType, &holder.waitEvent, &holder.queryStarted, &holder.stateChanged, &holder.blockers)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		attrs = append(attrs, "holder", "none open now")
	case err != nil:
		attrs = append(attrs, "diagnosis_error", err)
	default:
		attrs = append(attrs, holder.attrs()...)
	}
	h.log().Warn(StallWarning, attrs...)
}
