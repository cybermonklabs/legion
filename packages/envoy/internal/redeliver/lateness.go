package redeliver

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/metrics"
)

const widenAt = listingLookback / 2

const widenFor = 24 * time.Hour

// LateCaller is the caller label (RequestsMetric) of each redelivery request a sweep makes for a
// failed attempt the look-back missed, which only a widened sweep lists, so those requests are a
// series of their own. Every other request of the sweep counts under Caller.
const (
	Caller     = "webhook_redelivery"
	LateCaller = "webhook_redelivery_late"
)

// RequestsMetric counts the requests the sweep sends GitHub, by call (list for a page of the
// listing, redeliver for a redelivery request) and caller (Caller or LateCaller), retries and
// requests GitHub refused among them. It counts each request once as the GitHub client answers it:
// a send net/http makes again of a request on a new connection, inside that one request, is not
// counted again, though the hook's hourly call allowance charges it (Sweeper.HourlyCalls).
const RequestsMetric = "envoy_webhook_redelivery_github_requests_total"

// NewRequestsCounter registers RequestsMetric on met, for Sweeper.Requests.
func NewRequestsCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter(RequestsMetric,
		"Requests the webhook redelivery sweep sent GitHub, by call (list, redeliver) and caller (webhook_redelivery, webhook_redelivery_late); a send net/http makes again of one request is not counted again")
}

type lateness struct {
	end      segment
	judgedAt time.Time
	oldest   time.Time
	past     bool
}

func (l *lateness) listed(attempt githubapp.Delivery) {
	if l == nil || attempt.ID > l.end.judged {
		return
	}
	if l.oldest.IsZero() || attempt.DeliveredAt.Before(l.oldest) {
		l.oldest = attempt.DeliveredAt
	}
	if !l.past && l.end.ends(attempt) {
		l.past = true
	}
}

type lateAttempt struct {
	past   bool
	needed time.Duration
}

func (l *lateness) below(attempt githubapp.Delivery) *lateAttempt {
	if l == nil || attempt.ID > l.end.judged {
		return nil
	}
	return &lateAttempt{past: l.past, needed: l.judgedAt.Sub(l.oldest)}
}

func (r *sweepRun) countLate(decision Decision, late lateAttempt) {
	r.report.MaxLateness = max(r.report.MaxLateness, late.needed)
	if !late.past {
		r.report.LateCaught++
		return
	}
	r.report.Late++
	r.s.Logger.Warn("webhook redelivery found a failed attempt the look-back missed",
		append(r.s.attrs(decision), "lateness", late.needed, "lookback", listingLookback, "outcome", string(decision.Outcome))...)
}

func (r *sweepRun) widenedUntil(was time.Time) time.Time {
	if r.report.MaxLateness <= widenAt {
		return was
	}
	until := r.now.Add(widenFor)
	if !r.now.Before(was) {
		r.s.Logger.Warn("webhook redelivery widened its look-back: GitHub logged a failed attempt later than the look-back allows for",
			append(r.s.hookAttrs(), "max_lateness", r.report.MaxLateness, "lookback", listingLookback, "widen_at", widenAt, "until", until.Format(time.RFC3339))...)
	}
	return until
}

func (r *sweepRun) stopShort(cursor cursorRecord, revision uint64) {
	r.keepProgress()
	r.keepWidening(cursor, revision)
}

func (r *sweepRun) keepWidening(cursor cursorRecord, revision uint64) {
	if until := r.widenedUntil(cursor.WidenedUntil); revision != 0 && until.After(cursor.WidenedUntil) {
		r.s.widenCursor(until)
	}
}

func (s *Sweeper) widenCursor(until time.Time) {
	if _, err := updateState(s, cursorKey, "cursor", widenedTo(until)); err != nil {
		s.Logger.Warn("webhook redelivery widening not written; the next sweep lists only 30 seconds below its judged attempt",
			append(s.hookAttrs(), "until", until.Format(time.RFC3339), "error", bucketErr(err))...)
	}
}

func widenedTo(until time.Time) func(cursorRecord) (cursorRecord, bool) {
	return func(cursor cursorRecord) (cursorRecord, bool) {
		if cursor.At.IsZero() || !until.After(cursor.WidenedUntil) {
			return cursor, false
		}
		cursor.WidenedUntil = until
		return cursor, true
	}
}

func (r *sweepRun) lateContext(ctx context.Context) context.Context {
	return githubapp.WithRequestObserver(ctx, r.observeLate)
}

func (r *sweepRun) observeLate(answer githubapp.RequestAnswer) { r.observeAs(answer, LateCaller) }

func (r Report) lateAttrs() []any {
	return []any{"widened", r.Widened, "late", r.Late, "late_caught", r.LateCaught, "max_lateness", r.MaxLateness}
}
