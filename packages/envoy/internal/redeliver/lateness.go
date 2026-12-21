package redeliver

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/metrics"
)

// widenAt is the lateness past which a running sweep widens the look-back (widenFor): half of
// listingLookback, so the look-back widens while every late failed attempt the sweeps have found is
// still inside it, before one falls outside it.
const widenAt = listingLookback / 2

// widenFor is how long the look-back stays widened after a sweep finds GitHub logging a failed
// attempt later than widenAt: every running sweep until then lists its newest attempts back to its
// cursor less cursorOverlap, the floor every listing's time bound keeps, which costs each sweep about
// cursorOverlap less listingLookback of listing more. Each late attempt found meanwhile moves it on.
const widenFor = 24 * time.Hour

// LateCaller is the caller label (RequestsMetric) of each redelivery request a sweep makes for a
// failed attempt the look-back missed, which only a widened sweep lists, so those requests are a
// series of their own. Every other request of the sweep counts under Caller.
const (
	Caller     = "webhook_redelivery"
	LateCaller = "webhook_redelivery_late"
)

// RequestsMetric counts every request the sweep sends GitHub, by call (list for a page of the
// listing, redeliver for a redelivery request) and caller (Caller or LateCaller), retries and
// requests GitHub refused among them.
const RequestsMetric = "envoy_webhook_redelivery_github_requests_total"

// NewRequestsCounter registers RequestsMetric on met, for Sweeper.Requests.
func NewRequestsCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter(RequestsMetric,
		"Requests the webhook redelivery sweep sent GitHub, by call (list, redeliver) and caller (webhook_redelivery, webhook_redelivery_late)")
}

// lateness measures how late GitHub logged the failed attempts a running sweep's head lists at or
// below the judged attempt, the newest one the sweep before listed (cursorRecord.Judged). Every
// attempt down to the head's end lay in the listing of a complete sweep since GitHub logged it on
// time, and that sweep decided each failed one and wrote it to its record (record.decidedFrom). So
// a failed attempt at or below the judged one that no sweep decided its delivery from was logged
// after the listing that covered its time: it is late.
//
// end is where listingLookback ends the head (segment.ends), judgedAt the judged attempt's time,
// and oldest the oldest time of the attempts the head returned at or below the judged one. judgedAt
// less oldest is the look-back the listing needed to reach a late attempt: the listing ends at the
// first attempt past its end, so an attempt listed below that one is missed whatever its own time.
// past is that the head has read past end, which only a widened head does: a late attempt past it
// is one the look-back missed.
type lateness struct {
	end      segment
	judgedAt time.Time
	oldest   time.Time
	past     bool
}

// listed takes in an attempt the head returned above its own end, of any status: one at or below
// the judged attempt moves oldest, and the first past the look-back's end sets past. A nil measure,
// a head that measures nothing, takes nothing.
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

// lateAttempt is what the measure says of a failed attempt the head listed at or below the judged
// one: past, that the attempt lies past the look-back's end, and needed, the look-back the listing
// needed to reach it.
type lateAttempt struct {
	past   bool
	needed time.Duration
}

// below answers what the measure says of a failed attempt the head just returned (listed), nil when
// the attempt lies above the judged one or the head measures nothing.
func (l *lateness) below(attempt githubapp.Delivery) *lateAttempt {
	if l == nil || attempt.ID > l.end.judged {
		return nil
	}
	return &lateAttempt{past: l.past, needed: l.judgedAt.Sub(l.oldest)}
}

// countLate counts a failed attempt at or below the judged one that no sweep had decided its
// delivery from: GitHub logged it late (lateness). One inside the look-back counts in LateCaught;
// one past it, which only a widened sweep lists, is one the look-back missed, counted in Late and
// logged at WARN with the look-back that would have listed it. MaxLateness keeps the most look-back
// any of them needed.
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

// widenedUntil is until when the look-back stays widened after this sweep: widenFor past its start
// when it found a late attempt that needed more than widenAt, else what the cursor said. The first
// sweep that widens it says so.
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

// stopShort keeps what a sweep that does not finish leaves the next: its listing progress
// (keepProgress) and the widening it measured (keepWidening).
func (r *sweepRun) stopShort(cursor cursorRecord, revision uint64) {
	r.keepProgress()
	r.keepWidening(cursor, revision)
}

// keepWidening writes the widening a sweep that does not finish measured into the cursor, which
// keeps the rest as it was: such a sweep writes no cursor of its own, and the failures it decided
// now hold their seen, so no later sweep would count them late and widen (widenCursor).
func (r *sweepRun) keepWidening(cursor cursorRecord, revision uint64) {
	if until := r.widenedUntil(cursor.WidenedUntil); revision != 0 && until.After(cursor.WidenedUntil) {
		r.s.widenCursor(until)
	}
}

// widenCursor makes the cursor the bucket holds say the look-back is widened until at least until,
// changing nothing else: a cursor another sweep wrote meanwhile is read again and widened, since the
// failure that measured the lateness now holds its seen and no later sweep would measure it again
// (updateState). A cursor already widened as long stands, and a bucket with no cursor gets none.
func (s *Sweeper) widenCursor(until time.Time) {
	if _, err := updateState(s, cursorKey, "cursor", widenedTo(until)); err != nil {
		s.Logger.Warn("webhook redelivery widening not written; the next sweep lists only 30 seconds below its judged attempt",
			append(s.hookAttrs(), "until", until.Format(time.RFC3339), "error", bucketErr(err))...)
	}
}

// widenedTo is updateState's revise for a cursor widened until until: the cursor the bucket holds
// when it is widened as long already or there is none, which stands, and otherwise that cursor
// widened until until.
func widenedTo(until time.Time) func(cursorRecord) (cursorRecord, bool) {
	return func(cursor cursorRecord) (cursorRecord, bool) {
		if cursor.At.IsZero() || !until.After(cursor.WidenedUntil) {
			return cursor, false
		}
		cursor.WidenedUntil = until
		return cursor, true
	}
}

// lateContext is ctx with the requests sent on it counted under LateCaller (observeLate), for a
// failed attempt the look-back missed (decide).
func (r *sweepRun) lateContext(ctx context.Context) context.Context {
	return githubapp.WithRequestObserver(ctx, r.observeLate)
}

func (r *sweepRun) observeLate(answer githubapp.RequestAnswer) { r.observeAs(answer, LateCaller) }

// lateAttrs are the attributes that say what one sweep measured of GitHub's lateness: whether its
// look-back was widened, the failed attempts the look-back missed and those it caught, and the most
// look-back any of them needed.
func (r Report) lateAttrs() []any {
	return []any{"widened", r.Widened, "late", r.Late, "late_caught", r.LateCaught, "max_lateness", r.MaxLateness}
}
