package cireconcile

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	PassWindow    = 24 * time.Hour
	PassRetention = 48 * time.Hour
)

type PassState string

const (
	outcomeComplete  PassState = "complete"
	outcomeDeadline  PassState = "deadline"
	outcomeRateLimit PassState = "rate_limit"
	outcomeCancelled PassState = "cancelled"

	PassStateRunning   PassState = "running"
	PassStateAbandoned PassState = "ended_without_completing"
)

var PassOutcomes = []PassState{outcomeComplete, outcomeDeadline, outcomeRateLimit, outcomeCancelled}

const insertPass = `
	insert into ci_reconcile_passes (instance, started_at) values ($1, now())
	returning id`

const updatePass = `
	update ci_reconcile_passes set
		ended_at = now(),
		outcome = $2,
		rest_requests = $3,
		records = $4,
		heads = $5,
		heads_known = $6,
		owed_read_at = $7,
		oldest_owed_event_at = $8,
		owed_undated = $9
	where id = $1`

const prunePasses = `delete from ci_reconcile_passes where started_at < now() - make_interval(secs => $1)`

func (r *Reconciler) beginPass() int64 {
	if r.Instance == nil {
		return 0
	}
	instance := r.Instance()
	if instance == "" {
		return 0
	}
	ctx, done := duty.LeaseCall()
	defer done()
	var id int64
	if err := r.Pool.QueryRow(ctx, insertPass, instance).Scan(&id); err != nil {
		r.Logger.Warn("ci reconcile pass recorded no start", "instance", instance, "error", err)
		return 0
	}
	return id
}

func (r *Reconciler) endPass(id int64, c *counts, at *stop, cancelled bool) {
	if id == 0 {
		return
	}
	ctx, done := duty.LeaseCall()
	defer done()
	var owedReadAt, oldestOwed *time.Time
	var owedUndated *int
	if c.owed != nil {
		owedReadAt, oldestOwed, owedUndated = &c.owed.readAt, c.owed.oldest, &c.owed.undated
	}
	if _, err := r.Pool.Exec(ctx, updatePass, id, string(passOutcome(c, at, cancelled)),
		c.restRequests, c.records, c.heads, c.unread, owedReadAt, oldestOwed, owedUndated); err != nil {
		r.Logger.Warn("ci reconcile pass recorded no end", "pass", id, "error", err)
	}
	r.prunePassHistory(ctx)
}

func (r *Reconciler) prunePassHistory(ctx context.Context) {
	if _, err := r.Pool.Exec(ctx, prunePasses, PassRetention.Seconds()); err != nil {
		r.Logger.Warn("ci reconcile passes older than the retention were not pruned", "error", err)
	}
}

func (r *Reconciler) recordIdleSchedule(ctx context.Context, owed *owedRead) {
	if r.Instance == nil {
		return
	}
	instance := r.Instance()
	if instance == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, scheduleRetry)
	defer cancel()
	inserted := false
	err := pgx.BeginFunc(ctx, r.Pool, func(tx pgx.Tx) error {
		took, err := duty.TryTransactionLease(ctx, tx, Lease)
		if err != nil || !took {
			return err
		}
		_, err = tx.Exec(ctx, `insert into ci_reconcile_passes
			(instance, started_at, ended_at, outcome, rest_requests, records, heads, heads_known,
			 owed_read_at, oldest_owed_event_at, owed_undated)
			values ($1, now(), now(), $2, 0, 0, 0, 0, $3, $4, $5)`,
			instance, string(outcomeComplete), owed.readAt, owed.oldest, owed.undated)
		inserted = err == nil
		return err
	})
	if err != nil {
		r.Logger.Warn("ci reconcile recorded no idle observation", "instance", instance, "error", err)
		return
	}
	if inserted {
		r.prunePassHistory(ctx)
	}
}

func passOutcome(c *counts, at *stop, cancelled bool) PassState {
	switch {
	case at != nil:
		return outcomeRateLimit
	case c.deadline:
		return outcomeDeadline
	case cancelled:
		return outcomeCancelled
	default:
		return outcomeComplete
	}
}

type PassRecord struct {
	ID        int64       `json:"id"`
	Instance  string      `json:"instance"`
	StartedAt time.Time   `json:"started_at"`
	EndedAt   *time.Time  `json:"ended_at"`
	State     PassState   `json:"state"`
	Counts    *PassCounts `json:"counts"`
}

type PassCounts struct {
	RESTRequests int `json:"rest_requests"`
	Records      int `json:"records"`
	Heads        int `json:"heads"`
	HeadsKnown   int `json:"heads_known"`
}

const recentPasses = `
	select p.id, p.instance::text, p.started_at, p.ended_at, p.outcome,
	       coalesce(p.rest_requests, 0), coalesce(p.records, 0), coalesce(p.heads, 0), coalesce(p.heads_known, 0),
	       coalesce(s.heartbeat_at > now() - make_interval(secs => $1), false)
	from ci_reconcile_passes p
	left join server_processes s on s.instance = p.instance
	where p.started_at > now() - make_interval(secs => $2)
	order by p.started_at desc, p.id desc`

func RecentPasses(ctx context.Context, pool *store.Pool, liveWindow time.Duration) ([]PassRecord, error) {
	held, err := duty.LeaseHeld(ctx, pool, Lease)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, recentPasses, liveWindow.Seconds(), PassWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	defer rows.Close()
	passes := []PassRecord{}
	for rows.Next() {
		pass, live, err := scanPass(rows)
		if err != nil {
			return nil, err
		}
		newest := len(passes) == 0
		pass.State = passState(pass, live && held && newest)
		passes = append(passes, pass)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	return passes, nil
}

const passesWithin = `
	select p.id, p.instance::text, p.started_at, p.ended_at, p.outcome,
	       coalesce(p.rest_requests, 0), coalesce(p.records, 0), coalesce(p.heads, 0), coalesce(p.heads_known, 0),
	       coalesce(s.heartbeat_at > now() - make_interval(secs => $1), false),
	       p.id = (select n.id from ci_reconcile_passes n order by n.started_at desc, n.id desc limit 1)
	from ci_reconcile_passes p
	left join server_processes s on s.instance = p.instance
	where p.started_at >= coalesce($2::timestamptz, now() - make_interval(secs => $4))
	  and ($3::timestamptz is null or p.started_at < $3)
	order by p.started_at desc, p.id desc`

func Passes(ctx context.Context, pool *store.Pool, liveWindow time.Duration, from, to *time.Time) ([]PassRecord, error) {
	held, err := duty.LeaseHeld(ctx, pool, Lease)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, passesWithin, liveWindow.Seconds(), from, to, PassWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	defer rows.Close()
	passes := []PassRecord{}
	for rows.Next() {
		var newest bool
		pass, live, err := scanPass(rows, &newest)
		if err != nil {
			return nil, err
		}
		pass.State = passState(pass, live && held && newest)
		passes = append(passes, pass)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	return passes, nil
}

func passState(pass PassRecord, running bool) PassState {
	switch {
	case pass.EndedAt != nil:
		return pass.State
	case running:
		return PassStateRunning
	default:
		return PassStateAbandoned
	}
}

func scanPass(row pgx.Row, more ...any) (pass PassRecord, live bool, err error) {
	var outcome *string
	var counts PassCounts
	columns := append([]any{&pass.ID, &pass.Instance, &pass.StartedAt, &pass.EndedAt, &outcome,
		&counts.RESTRequests, &counts.Records, &counts.Heads, &counts.HeadsKnown, &live}, more...)
	if err := row.Scan(columns...); err != nil {
		return PassRecord{}, false, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	if outcome != nil {
		pass.State = PassState(*outcome)
		pass.Counts = &counts
	}
	return pass, live, nil
}
