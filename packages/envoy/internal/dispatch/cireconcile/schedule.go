package cireconcile

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// WakeChannel announces committed changes that can move a legacy CI head's next read.
const WakeChannel = "dispatch_ci_reconcile"

const scheduleRetry = 5 * time.Second

const readSchedule = `
	with unread as (
		select h.event_at, greatest(now(), h.event_at + make_interval(secs => $1),
			now() + make_interval(secs => w.wait_seconds),
			now() + (h.ci_reconcile_retry_at - coalesce($7::timestamptz, now()))) as due_at
		from pull_request_heads h
		left join unnest($2::text[], $3::bigint[], $4::text[], $5::bigint[], $6::float8[]) as w(repo, number, sha, version, wait_seconds)
		  on w.repo = h.repo and w.number = h.number and w.sha = h.head_sha
		  and w.version is not distinct from h.ci_head_version` + headsOpen + headsUnread + `
	)
	select now(), least(min(due_at), (select min(coalesce(h.ci_record_expires_at, now()))` + expiryHeads + `)),
		min(event_at) filter (where due_at <= now()),
		count(*) filter (where due_at <= now() and event_at is null),
		count(*) filter (where due_at <= now())
	from unread`

type readScheduleResult struct {
	owed    owedRead
	wait    time.Duration
	started time.Time
	pending bool
}

func (r *Reconciler) schedule(ctx context.Context) (readScheduleResult, error) {
	now := r.clock()
	pending := r.waitingHeads(now, r.besideMarks(now))
	var next pgtype.Timestamptz
	result := readScheduleResult{started: time.Now()}
	ctx, cancel := context.WithTimeout(ctx, scheduleRetry)
	defer cancel()
	err := r.Pool.QueryRow(ctx, readSchedule, UnreadGrace.Seconds(), pending.waitRepos, pending.waitNumbers,
		pending.waitSHAs, pending.waitVersions, pending.waitSeconds, r.retryClock()).
		Scan(&result.owed.readAt, &next, &result.owed.oldest, &result.owed.undated, &result.owed.enumerated)
	if err != nil {
		return readScheduleResult{}, err
	}
	result.pending = next.Valid && next.InfinityModifier != pgtype.Infinity
	if result.pending && next.InfinityModifier == pgtype.Finite {
		result.wait = max(0, next.Time.Sub(result.owed.readAt))
	}
	return result, nil
}

func (s readScheduleResult) ready() bool { return s.pending && s.wait == 0 }

func (s readScheduleResult) next(earliest time.Time) time.Time {
	if !s.pending {
		return time.Time{}
	}
	if at := s.started.Add(s.wait); at.After(earliest) {
		return at
	}
	return earliest
}

// RunReconcile keeps the startup rollup on the first successful leased listing. After that
// listing it discovers work on database notifications and at known deadlines.
func (r *Reconciler) RunReconcile(ctx context.Context, leases duty.Leases, wake <-chan struct{}, startup *clock.Ticker) {
	r.runStartup(ctx, leases, startup)
	duty.RunWoken(ctx, duty.WokenLoop{Wake: wake, Pass: func(ctx context.Context) time.Time {
		return r.runScheduled(ctx, leases)
	}})
}

func (r *Reconciler) runStartup(ctx context.Context, leases duty.Leases, startup *clock.Ticker) {
	defer startup.Stop()
	for !r.startRead {
		select {
		case <-ctx.Done():
			return
		case due := <-startup.C():
			if ctx.Err() != nil {
				return
			}
			startup.Took()
			duty.ExclusiveFenced(ctx, r.Logger, leases, Lease, due, r.period(), r.Pass)
		}
		if !r.startRead {
			startup.Next()
		}
	}
}

func (r *Reconciler) runScheduled(ctx context.Context, leases duty.Leases) time.Time {
	started := time.Now()
	work, err := r.schedule(ctx)
	if err != nil {
		return r.scheduleAgain(ctx, err)
	}
	if !work.ready() {
		r.recordIdleSchedule(ctx, &work.owed)
		r.report(&counts{owed: &work.owed}, nil, time.Since(started))
		return work.next(time.Time{})
	}

	period := r.period()
	due := time.Now()
	periodEnd := time.Unix(0, due.UnixNano()/int64(period)*int64(period)).Add(period)
	ran := duty.ExclusiveFenced(ctx, r.Logger, leases, Lease, due, period, func(ctx context.Context) {
		r.Pass(ctx)
		work, err = r.schedule(ctx)
	})
	if ctx.Err() != nil {
		return time.Time{}
	}
	if !ran {
		served, err := duty.PeriodServed(ctx, r.Pool, Lease, due, period)
		switch {
		case err != nil:
			return r.scheduleAgain(ctx, err)
		case served:
			return periodEnd
		default:
			return time.Now().Add(duty.Jittered(scheduleRetry))
		}
	}
	if err != nil {
		return r.scheduleAgain(ctx, err)
	}
	return work.next(periodEnd)
}

func (r *Reconciler) scheduleAgain(ctx context.Context, err error) time.Time {
	if ctx.Err() != nil {
		return time.Time{}
	}
	r.Logger.Warn("ci reconcile did not read its next owed head or record expiry", "error", err)
	return time.Now().Add(scheduleRetry)
}
