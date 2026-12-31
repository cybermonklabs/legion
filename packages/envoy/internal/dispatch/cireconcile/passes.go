package cireconcile

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

const PassRetention = 48 * time.Hour

type PassState string

const (
	outcomeComplete  PassState = "complete"
	outcomeDeadline  PassState = "deadline"
	outcomeRateLimit PassState = "rate_limit"
	outcomeCancelled PassState = "cancelled"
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
	if _, err := r.Pool.Exec(ctx, prunePasses, PassRetention.Seconds()); err != nil {
		r.Logger.Warn("ci reconcile passes older than the retention were not pruned", "error", err)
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
