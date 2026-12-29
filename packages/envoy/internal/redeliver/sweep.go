//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7179
package redeliver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	Interval = 2 * time.Minute
	// Lookback is the age past which the index's marker sends a sweep back to read every record
	// of its hook (indexFresh, backfillIndex), and the age past which a running sweep's cursor
	// less cursorOverlap makes it warn that it is resuming after a gap (Sweep). It does not bound
	// the listing: a running sweep lists back to the newest attempt the sweep before judged less
	// listingLookback.
	//
	// Its value, the longest backoff and three sweep intervals, holds the whole-bucket read to one
	// sweep in a little over an hour for as long as the back-fills land (indexKey).
	Lookback = maxBackoff + 3*Interval

	retention       = 72 * time.Hour
	cursorOverlap   = 2 * time.Minute
	listingLookback = 30 * time.Second
	firstBackoff    = 2 * time.Minute
	maxBackoff      = time.Hour
	defaultRequests = 300
	// refusedRetryAfter is the soonest a delivery the listener answered 400 or 422 is asked for
	// again, after its newest attempt, and the wait after a first request for it; the wait doubles
	// with each request up to refusedRetryMax. The listener answers 422 to a refusal that holds
	// until a state or a setting changes, such as a head's CI record past its bound, and 400 to a
	// refusal of the delivery as sent, so a request soon after either is refused again; but a
	// listener of an older build, or a proxy in front of it, answers 400 to a body it did not
	// receive whole too, which a redelivery gets through, so no 400 closes a delivery
	// (refusedByListener). A sweep sends at most refusedRequests such requests; each delivery over
	// that number waits refusedRetryAfter more. The slow schedule ends expiringWithin before GitHub
	// stops keeping the delivery (refusedUntil).
	refusedRetryAfter = time.Hour
	refusedRetryMax   = 24 * time.Hour
	refusedRequests   = 2
	cursorKey         = "cursor"
	recordPrefix      = "guid."
)

type GitHub interface {
	DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error)
	Redeliver(ctx context.Context, deliveryID int64) error
}

// OpenState opens the sweep's KV bucket on conn, through js, creating it on first use with
// replicas copies, the deployment's ENVOY_NATS_REPLICAS, and raising a bucket found with fewer
// (bus.EnsureKeyValue), for as long as ctx, the sweep's, lasts.
func OpenState(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, replicas int) (bus.KeyValue, error) {
	kv, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bus.WebhookRedeliveryBucket, TTL: retention, Storage: nats.FileStorage, Replicas: replicas})
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open %s KV bucket: %w", bus.WebhookRedeliveryBucket, err)
	}
	return kv, nil
}

type Outcome string

const (
	Redelivered Outcome = "redelivered"
	// RequestRefused: GitHub refused the redelivery request; it is asked again after the backoff.
	RequestRefused Outcome = "request-refused"
	// Waiting: the delivery has had a request and its next one is not due yet.
	Waiting Outcome = "waiting"
	// Expired: GitHub no longer has the delivery (72 hours since its first failed attempt, or a
	// 404 to the request); it is never asked for again.
	Expired Outcome = "expired"
	// Closed: an earlier sweep settled the delivery (GitHub recorded it OK, or it expired). Its
	// failed attempt is still listed, and counted, until it is older than the window.
	Closed Outcome = "closed"
	// ClaimedElsewhere: another sweeper claimed the delivery first, or holds a claim younger than
	// claimDeadline: its request to GitHub may still be in flight, and it records GitHub's answer
	// when it has one.
	ClaimedElsewhere Outcome = "claimed-elsewhere"
	// Delivered: GitHub recorded an OK attempt under the delivery's GUID, so it is done whatever
	// its failures, and its record is closed.
	Delivered Outcome = "delivered"
	// RateLimited: GitHub answered the redelivery request over a rate limit. Nothing is counted
	// against the delivery; it is asked again once the limit has passed.
	RateLimited Outcome = "rate-limited"
)

// Outcomes is every outcome, in the order a sweep's summary counts them.
var Outcomes = []Outcome{
	Redelivered, RequestRefused, RateLimited, Waiting, Delivered, Expired, Closed, ClaimedElsewhere,
}

func (o Outcome) logKey() string { return strings.ReplaceAll(string(o), "-", "_") }

type Decision struct {
	GUID         string
	DeliveryID   int64
	DeliveredAt  time.Time
	Event        string
	Action       string
	RepositoryID int64
	StatusCode   int
	Attempts     int
	Outcome      Outcome
	unseen       bool
	held         bool
}

// Report is one sweep's listing and decisions: the deliveries the listing named, newest first,
// then the open deliveries it did not name that the index says are due: still owed a request, or
// claimed by a sweeper that never recorded GitHub's answer. Standby says the sweep found the
// hook's lease another sweeper's (Sweeper.Holder) and did nothing else; LeaseLost says another
// sweeper took the lease during the sweep, which stopped before its next request to GitHub.
// AllowanceStop says why the sweep stopped at the hook's hourly call allowance, empty when it did
// not: AllowanceSpent, AllowanceUnread, AllowanceListing, AllowanceReadBack or AllowanceRequests
// (calls.go).
type Report struct {
	Since              time.Time
	Listed             int
	ListingRequests    int
	AnswerRequests     int
	DeliveriesInWindow int
	Resumed            bool
	AppCalls           int
	AppRate            githubapp.RateHeaders
	BudgetStop         bool
	AllowanceStop      string
	IndexEntries       int
	Widened            bool
	Late               int
	LateCaught         int
	MaxLateness        time.Duration
	Decisions          []Decision
	Complete           bool
	RateLimitedUntil   time.Time
	Gated              bool
	Standby            bool
	LeaseLost          bool
}

func (r Report) costAttrs() []any {
	attrs := []any{
		"listing_requests", r.ListingRequests,
		"answer_requests", r.AnswerRequests,
		"deliveries_in_window", r.DeliveriesInWindow,
		"app_calls", r.AppCalls,
	}
	if r.AppRate.HasResource {
		attrs = append(attrs, "rate_resource", r.AppRate.Resource)
	}
	if r.AppRate.HasLimit {
		attrs = append(attrs, "rate_limit", r.AppRate.Limit)
	}
	if r.AppRate.HasRemaining {
		attrs = append(attrs, "rate_remaining", r.AppRate.Remaining)
	}
	allowance := r.AllowanceStop
	if allowance == "" {
		allowance = "none"
	}
	return append(attrs, "budget_stop", r.BudgetStop, "allowance_stop", allowance)
}

func (r Report) Count(outcome Outcome) int {
	n := 0
	for _, decision := range r.Decisions {
		if decision.Outcome == outcome {
			n++
		}
	}
	return n
}

// Sweeper sweeps one hook's failed deliveries. Holder, when set, names this sweeper in the hook's
// lease (lease.go), so that among every sweeper of the hook over one bucket, the listener's
// replicas, two listener Deployments and the old and new pods of a rollout, the one that holds the
// lease alone sends GitHub requests; a sweeper with no Holder takes no lease. EventWait is how long
// after a redelivery request the sweep leaves the request's answer to the listener, which closes
// the record as it accepts the redelivered event (Settle), before it reads GitHub's OK attempts for
// that answer; zero reads them at the next sweep.
type Sweeper struct {
	GitHub          GitHub
	Hook            string
	Gate            bool
	Holder          string
	EventWait       time.Duration
	Open            func(ctx context.Context) (bus.KeyValue, error)
	Logger          *slog.Logger
	Requests        *metrics.Counter
	Sweeps          *metrics.Counter
	ReportHold      func(limitstate.Limit, int)
	Clock           clock.Clock
	Pace            time.Duration
	ListingPace     time.Duration
	HoldBackoff     time.Duration
	MaxRequests     int
	MaxDecisions    int
	MaxListingPages int
	// HourlyCalls caps the requests the hook's sweeps send GitHub in any 60 minutes, listing pages
	// and redelivery requests together, across every sweeper of the hook (calls.go); zero means
	// defaultHourlyCalls.
	HourlyCalls int

	state             bus.KeyValue
	kept              keptState
	budgetUnknownSaid atomic.Bool
	gatedSince        time.Time
	leaseSaid         string
	// bucketStamped stands in for the clock of the bucket's server in tests (StampBucketBy); nil
	// reads the stamp the server put on a write of the call allowance (bucketStamp).
	bucketStamped func() time.Time
}

const gateWarnAfter = 5 * time.Minute

var jittered = func(interval time.Duration) time.Duration {
	if interval < 10 {
		return interval
	}
	// #nosec G404 — jitter, not a secret.
	return interval - rand.N(interval/10)
}

// Run requests failed webhook redeliveries at startup and then waits jittered(interval) after each
// sweep, until ctx ends. Each sweep logs the counts of failed attempts, deliveries and outcomes. A
// sweeper with a Holder sweeps only while it holds the hook's lease (leased), and a pass it finds
// another's lease on sends GitHub nothing and logs nothing but the line that says who holds it,
// once each time that holder changes. A holder whose ctx ends releases the lease as it returns
// (releaseLease), so another sweeper takes it at its next sweep. Every redelivery is still claimed
// by a compare-and-set on the delivery's record, so a sweeper with no Holder beside another asks
// GitHub for no delivery twice.
func (s *Sweeper) Run(ctx context.Context, interval time.Duration) {
	c := s.clock()
	for {
		s.sweepAndReport(ctx)
		timer := c.NewTimer(jittered(interval))
		select {
		case <-ctx.Done():
			timer.Stop()
			s.releaseLease(ctx)
			return
		case <-timer.C():
		}
	}
}

// SweepsMetric counts the sweeps of the running loop (Run) by result: complete, a sweep that read
// its whole listing; cut_short, one a cap, a rate limit, a failed page or the loss of the lease
// left unfinished, which the next sweep takes up; gated, one the gate stopped (Sweeper.Gate), which
// asks GitHub nothing, and no sweep after it anything, until a Dispatch of this release holds the
// lease of the sweep an earlier Dispatch ran; standby, one that found another sweeper's lease
// (Sweeper.Holder) and asked GitHub nothing, as every sweeper of the hook but one does;
// allowance_spent, one the hook's hourly call allowance stopped, which a later sweep takes up once
// calls free; allowance_unread, one that stopped because the bucket did not read or write that
// allowance, or the sweep could not read the bucket's clock, which goes on every run the bucket
// fails that way; and failed, one that stopped at an error. It is the one series that says the
// sweep is alive: a sweep failing every run, on a NATS refusal or a key GitHub turns down, or gated
// or allowance_unread every run, redelivers nothing and loses every delivery it has not asked for
// within GitHub's 72 hours.
const SweepsMetric = "envoy_webhook_redelivery_sweeps_total"

var sweepResults = []string{"complete", "cut_short", "gated", "standby", "allowance_spent", "allowance_unread", "failed"}

// NewSweepsCounter registers SweepsMetric on met, for Sweeper.Sweeps.
func NewSweepsCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(SweepsMetric,
		"Sweeps of the webhook redelivery loop, by result (complete, cut_short, gated, standby, allowance_spent, allowance_unread, failed)")
	for _, result := range sweepResults {
		counter.Declare([2]string{"result", result})
	}
	return counter
}

func (s *Sweeper) sweepAndReport(ctx context.Context) {
	started := s.now()
	report, err := s.Sweep(ctx)
	if err != nil {
		s.Sweeps.Inc([2]string{"result", "failed"})
		s.Logger.Warn("webhook redelivery sweep failed", append(append([]any{"error", err}, s.hookAttrs()...),
			append(report.costAttrs(), report.lateAttrs()...)...)...)
		return
	}
	if report.Standby {
		s.Sweeps.Inc([2]string{"result", "standby"})
		return
	}
	result := "cut_short"
	switch {
	case report.Gated:
		result = "gated"
		if s.gatedSince.IsZero() {
			s.gatedSince = started
		}
	case report.AllowanceStop == AllowanceSpent, report.AllowanceStop == AllowanceUnread:
		result = "allowance_" + report.AllowanceStop
	case report.Complete:
		result = "complete"
	}
	if !report.Gated {
		s.gatedSince = time.Time{}
	}
	s.Sweeps.Inc([2]string{"result", result})
	attrs := append([]any{
		"since", report.Since.Format(time.RFC3339),
		"failed_attempts", report.Listed,
		"deliveries", len(report.Decisions),
		"index_entries", report.IndexEntries,
		"resumed", report.Resumed,
	}, report.costAttrs()...)
	for _, outcome := range Outcomes {
		attrs = append(attrs, outcome.logKey(), report.Count(outcome))
	}
	attrs = append(append(attrs, report.lateAttrs()...), "complete", report.Complete)
	if !report.RateLimitedUntil.IsZero() {
		attrs = append(attrs, "rate_limited_until", report.RateLimitedUntil.Format(time.RFC3339))
	}
	if report.LeaseLost {
		attrs = append(attrs, "lease_lost", true)
	}
	level := slog.LevelInfo
	if report.Gated {
		attrs = append(attrs, "gated", true, "gated_since", s.gatedSince.Format(time.RFC3339))
		if started.Sub(s.gatedSince) > gateWarnAfter {
			level = slog.LevelWarn
		}
	}
	s.Logger.Log(ctx, level, "webhook redelivery sweep", append(s.hookAttrs(), attrs...)...)
}

// Sweep discovers and indexes failures and reads back answers before spending the request
// budget. Of the live deliveries, pull requests and workflow runs closest to expiry go first.
func (s *Sweeper) Sweep(ctx context.Context) (Report, error) {
	if err := s.openState(ctx); err != nil {
		return Report{}, err
	}
	if s.Holder != "" {
		_, held, err := s.leased(ctx)
		if err != nil {
			return Report{}, err
		}
		if !held {
			return Report{Standby: true}, nil
		}
	}
	run := s.newRun(ctx)
	defer run.settleCalls()
	now := run.now
	floor := now.Add(-retention)
	cursor, durable, cursorRevision, err := s.cursor()
	if err != nil {
		return Report{}, err
	}
	run.judged = cursor.Judged
	olderBuild := cursorRevision != 0 && !cursor.Indexed
	if !cursor.At.IsZero() {
		if resume := cursor.At.Add(-cursorOverlap); resume.After(floor) {
			floor = resume
		}
	}
	held, stored, err := s.progress(durable.At)
	if err != nil {
		return Report{}, err
	}
	heldAnswers, err := s.readAnswersProgress()
	if err != nil {
		return Report{}, err
	}
	head := segment{bound: floor, head: true}
	switch {
	case held.held():
		head.bound = later(held.At.Add(-cursorOverlap), now.Add(-retention))
		head.judged = held.Judged
	case cursor.Judged != nil:
		head.bound = later(cursor.Judged.DeliveredAt.Add(-listingLookback), floor)
		head.judged = cursor.Judged.ID
		if cursor.Measured {
			head.late = &lateness{end: segment{bound: head.bound, judged: head.judged}, judgedAt: cursor.Judged.DeliveredAt}
		}
		if now.Before(cursor.WidenedUntil) {
			head.bound = floor
			run.report.Widened = true
		}
	}
	run.resume(held, stored)
	if !cursor.At.IsZero() && !held.held() && floor.Before(now.Add(-Lookback)) {
		s.Logger.Warn("webhook redelivery sweep resuming after a gap", append(s.hookAttrs(), "cursor", cursor.At.Format(time.RFC3339), "since", floor.Format(time.RFC3339))...)
	}
	run.report.Since = head.bound
	for _, owed := range run.owed {
		if bound := later(owed.Bound, now.Add(-retention)); bound.Before(run.report.Since) {
			run.report.Since = bound
		}
	}
	startHold, holdRevision, err := s.readHold()
	if err != nil {
		return Report{}, err
	}
	if len(startHold.Owed) > 0 {
		s.settleVoid(ctx, now)
		holdRevision = 0
	}
	filled, err := s.backfillIndex(now, olderBuild)
	if err != nil {
		return Report{}, err
	}
	if !filled {
		run.report.Complete = false
	}
	unlisted, indexEntries, err := s.openDue(floor, now)
	run.report.IndexEntries = indexEntries
	if err != nil {
		run.keepProgress()
		return run.report, err
	}
	run.due = make(map[string]bool, len(unlisted))
	for _, open := range unlisted {
		run.due[open.guid] = true
	}
	limited, listErr := run.readListing(head, unlisted, heldAnswers)
	if limited {
		run.stopShort(cursor, cursorRevision)
		return run.report, listErr
	}
	if ctx.Err() != nil {
		run.stopShort(cursor, cursorRevision)
		return run.report, errors.Join(listErr, ctx.Err())
	}
	if listErr != nil {
		run.report.Complete = false
	}
	if limited, err := run.requestDue(unlisted); limited || err != nil || listErr != nil {
		run.stopShort(cursor, cursorRevision)
		return run.report, errors.Join(listErr, err)
	}
	if holdRevision != 0 {
		s.clearHold(ctx, startHold)
	}
	if run.report.Complete {
		widened := run.widenedUntil(cursor.WidenedUntil)
		s.writeCursor(now, run.judged, widened, cursorRevision)
		if widened.After(cursor.WidenedUntil) {
			s.widenCursor(widened)
		}
		run.dropProgress()
	} else {
		run.stopShort(cursor, cursorRevision)
	}
	return run.report, nil
}

func (s *Sweeper) stoppedAtLimit(ctx context.Context, report *Report, err error) bool {
	var held *heldLimit
	var struck *struckLimit
	var lost *lostLease
	limited, isLimit := githubapp.AsRateLimit(err)
	switch {
	case errors.As(err, &held):
		report.Complete, report.RateLimitedUntil, report.Gated = false, held.until, held.gateClosed
	case errors.As(err, &lost):
		report.Complete, report.LeaseLost = false, true
	case errors.As(err, &struck):
		s.reportStruck(report, struck.limited, struck.hold)
	case isLimit:
		s.rateLimited(ctx, report, limited)
	default:
		return false
	}
	return true
}

// refusedByListener reports whether the listener answered status, an attempt's or a request's, as
// a refusal a redelivery soon after meets again: 422, a refusal for a state or a setting that can
// change, or 400, a refusal of the delivery as sent. Neither closes the delivery: a listener of an
// older build, or a proxy in front of it, answers 400 to a body it did not receive whole too, which
// a redelivery gets through, as this build answers 408 (bodybudget.BodyCutShort). Each is asked for
// again, slowly (refusedRetryAfter), at most refusedRequests a sweep, until expiringWithin before
// GitHub stops keeping the delivery (refusedUntil), and then on the ordinary schedule.
func refusedByListener(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusUnprocessableEntity
}

// decide settles one delivery and asks GitHub to redeliver it when its next request is due.
// refusedAllowed says whether the sweep may still send a request for a delivery the listener
// answered 400 or 422 (refusedRequests). mayCall says whether the hook's hourly call allowance
// leaves the sweep a request to send (sweepRun.mayRequest), a last call for a delivery GitHub keeps
// no longer than expiringWithin more, and answers ctx with the permit of that request; a due
// delivery it leaves none is held, undecided and unclaimed, for a later sweep, as is one whose
// request the allowance refused (callsRefused).
func (s *Sweeper) decide(ctx context.Context, candidate deliveryCandidate, delivered bool, now time.Time, late func(context.Context) context.Context, answers answerWindow, refusedAllowed bool, mayCall func(ctx context.Context, last bool) (context.Context, bool)) (Decision, bool, error) {
	newest := candidate.attempt
	guid := newest.GUID
	decision := Decision{
		GUID:         guid,
		DeliveryID:   newest.ID,
		DeliveredAt:  newest.DeliveredAt,
		Event:        newest.Event,
		Action:       newest.Action,
		RepositoryID: newest.RepositoryID,
		StatusCode:   newest.StatusCode,
	}
	current, revision, err := s.readRecord(guid)
	if err != nil {
		return decision, false, err
	}
	decision.Attempts = current.Attempts
	if current.closed() {
		decision.Outcome = Closed
		return decision, false, nil
	}
	if current.InFlight {
		if s.now().Before(current.claimEndsAt()) {
			decision.Outcome = ClaimedElsewhere
			if err := s.indexClaimEnd(guid, current, now); err != nil {
				return decision, false, err
			}
			return decision, false, nil
		}
		current.Awaiting = later(current.Awaiting, current.ClaimedAt)
		current.LastAttemptAt = later(current.LastAttemptAt, current.ClaimedAt)
		current.InFlight, current.ClaimedAt = false, time.Time{}
	}
	since := current.awaitingSince(now)
	decision.unseen = !current.decidedFrom(newest.ID)
	seenStored := !decision.unseen
	if decision.unseen {
		current.Seen = newest.ID
		if late != nil {
			ctx = late(ctx)
		}
	}
	requests := current.Attempts + current.Refusals
	first := firstDeliveredAt(current, candidate.first)
	if delivered {
		decision.Outcome = Delivered
		if revision != 0 {
			next := current
			next.Delivered = true
			next.FirstDeliveredAt = first
			_, written, err := s.writeRecord(guid, &next, revision, now)
			if err != nil {
				return decision, false, err
			}
			if written && requests > 0 {
				s.Logger.Info("webhook delivery recovered", append(s.attrs(decision), "requests", requests)...)
			}
		}
		return decision, false, nil
	}
	if !s.now().Before(first.Add(retention)) {
		decision.Outcome = Expired
		next := current
		next.FirstDeliveredAt = first
		if err := s.expire(guid, next, time.Time{}, revision, now, decision, "GitHub keeps a delivery 72 hours"); err != nil {
			return decision, false, err
		}
		return decision, false, nil
	}
	answeredFailed := decision.unseen && newest.ID > current.Delivery.ID
	readBackFoundNone, markedAt := false, current.Unanswered
	if !since.IsZero() && (answeredFailed || !now.Before(current.NextAttemptAt) || !current.unanswered()) {
		switch {
		case answeredFailed:
			current.Awaiting, current.Unanswered = time.Time{}, time.Time{}
		case !answers.covers(current.LastAttemptAt), !now.Before(current.NextAttemptAt) && !answers.reachedBack(since, current.NextAttemptAt):
			decision.held = true
			return decision, false, nil
		case now.Before(current.NextAttemptAt):
			current.Awaiting, current.Unanswered = since, answers.at
		default:
			readBackFoundNone = true
			current.Awaiting, current.Unanswered = time.Time{}, time.Time{}
		}
		current.Seen = max(current.Seen, current.Delivery.ID)
		seenStored = false
	}
	if newest.ID > current.Delivery.ID {
		// The record names the newest failed attempt from here on, whether the delivery waits or is
		// asked for, so a sweep that takes it from the index decides it from that attempt: an
		// attempt the listener refused 400 or 422 after an earlier one failed another way is asked
		// for on the refusal's slower schedule, and the request names it.
		current.Delivery, current.FirstDeliveredAt = newest, first
		seenStored = false
	}
	if revision != 0 && current.Pending == "" {
		indexed, written, err := s.writeRecord(guid, &current, revision, now)
		if err != nil {
			return decision, false, err
		}
		if written {
			revision, seenStored = indexed, true
		}
	}
	due := current.NextAttemptAt
	if refusedByListener(newest.StatusCode) {
		due = later(due, newest.DeliveredAt.Add(refusedRetryAfter))
		if !now.Before(due) && !refusedAllowed {
			due = now.Add(refusedRetryAfter)
		}
		if until := refusedUntil(first); due.After(until) {
			// A refusal's cause can clear, as a setting set right, and the slow schedule would
			// outlast the delivery: it is due on the ordinary schedule from here on.
			due = later(until, ordinaryNext(current, requests))
		}
	}
	if now.Before(due) {
		decision.Outcome = Waiting
		if !due.Equal(current.NextAttemptAt) {
			current.NextAttemptAt = due
			seenStored = false
		}
		if !seenStored {
			if _, _, err := s.writeRecord(guid, &current, revision, now); err != nil {
				return decision, false, err
			}
		}
		return decision, false, nil
	}

	callCtx, may := mayCall(ctx, !s.now().Before(first.Add(retention-expiringWithin)))
	if !may {
		decision.held = true
		return decision, false, nil
	}

	claim := current
	claim.InFlight = true
	claim.ClaimedAt = s.now()
	claim.Delivery = newest
	claimRevision, claimed, err := s.writeRecord(guid, &claim, revision, now)
	if err != nil {
		return decision, false, err
	}
	if !claimed {
		decision.Outcome = ClaimedElsewhere
		return decision, false, nil
	}
	unsent := current
	if readBackFoundNone {
		unsent.Awaiting, unsent.Unanswered = since, markedAt
	}
	if err := s.owe(ctx, guid, claim.ClaimedAt); err != nil {
		s.undoClaim(guid, unsent, claim, claimRevision, decision)
		return decision, false, fmt.Errorf("owe the redelivery request in the hold: %w", bucketErr(err))
	}
	if err := s.limitHeld(ctx); err != nil {
		s.paid(ctx, guid)
		s.undoClaim(guid, unsent, claim, claimRevision, decision)
		decision.Outcome = RateLimited
		return decision, false, err
	}
	sendCtx, cancel := s.callContext(callCtx)
	err = s.GitHub.Redeliver(sendCtx, newest.ID)
	cancel()
	if callsRefused(err) {
		// The hook's hourly call allowance refused a transport attempt of the request, as a
		// redirect at its last call: GitHub took no request, so the claim is undone and the
		// delivery stays due.
		s.paid(ctx, guid)
		s.undoClaim(guid, unsent, claim, claimRevision, decision)
		decision.held = true
		return decision, false, nil
	}
	var limited *githubapp.RateLimitError
	if errors.As(err, &limited) {
		struck := s.strike(ctx, limited, guid)
		s.undoClaim(guid, unsent, claim, claimRevision, decision)
		decision.Outcome = RateLimited
		return decision, true, &struckLimit{limited: limited, hold: struck}
	}
	s.paid(ctx, guid)
	answered := current
	answered.LastAttemptAt = claim.ClaimedAt
	var refused *githubapp.StatusError
	if err == nil || !errors.As(err, &refused) || refused.Status >= http.StatusInternalServerError {
		answered.Awaiting = claim.ClaimedAt
	}
	next := backoff(requests + 1)
	answered.NextAttemptAt = claim.ClaimedAt.Add(next - next/10)
	if refusedByListener(newest.StatusCode) {
		answered.NextAttemptAt = later(answered.NextAttemptAt, earliest(claim.ClaimedAt.Add(refusedBackoff.Ceiling(requests+1)), refusedUntil(first)))
	}
	if deadline, priority := retryDeadline(newest.Event, first); priority && deadline.Before(answered.NextAttemptAt) {
		// Leave at least one interval for this retry, or make it due now if it is
		// already inside the last interval that GitHub keeps the delivery.
		answered.NextAttemptAt = later(deadline, s.now())
	}
	answered.FirstDeliveredAt = first
	answered.Delivery = newest
	answered.Pending = claim.Pending
	if err != nil {
		answered.Refusals++
		if errors.Is(err, githubapp.ErrNoDelivery) {
			decision.Outcome = Expired
			if err := s.expire(guid, answered, claim.ClaimedAt, claimRevision, now, decision, "GitHub no longer has the delivery"); err != nil {
				return decision, true, err
			}
			return decision, true, nil
		}
		decision.Outcome = RequestRefused
		recorded := s.recordOutcome(guid, answered, claim.ClaimedAt, claimRevision, now, decision)
		s.Logger.Warn("webhook redelivery request refused", append(s.attrs(decision), "error", err.Error())...)
		return decision, true, recorded
	}
	answered.Attempts++
	decision.Attempts = answered.Attempts
	decision.Outcome = Redelivered
	recorded := s.recordOutcome(guid, answered, claim.ClaimedAt, claimRevision, now, decision)
	s.Logger.Info("webhook redelivered", append(s.attrs(decision), "attempt", answered.Attempts)...)
	return decision, true, recorded
}

func (s *Sweeper) expire(guid string, next record, claimedAt time.Time, revision uint64, now time.Time, decision Decision, reason string) error {
	next.Expired = true
	next.ExpiredReason = reason
	_, written, err := s.writeRecord(guid, &next, revision, now)
	switch {
	case written:
		s.Logger.Error("webhook delivery expired undelivered", append(s.attrs(decision),
			"requests", next.Attempts+next.Refusals,
			"first_delivered_at", next.FirstDeliveredAt.Format(time.RFC3339),
			"reason", reason)...)
	case !claimedAt.IsZero():
		s.outcomeNotRecorded(claimedAt, decision)
	}
	return err
}

func firstDeliveredAt(current record, listed time.Time) time.Time {
	first := current.FirstDeliveredAt
	if first.IsZero() {
		first = current.Delivery.DeliveredAt
	}
	return earliest(first, listed)
}

// recordOutcome writes GitHub's answer over the claim. A write that loses to a record closed
// meanwhile, by the listener that accepted the redelivery before the answer to the request was
// written (Settle), leaves the record closed and drops the index entry the answer's write put.
func (s *Sweeper) recordOutcome(guid string, answered record, claimedAt time.Time, claimRevision uint64, now time.Time, decision Decision) error {
	_, written, err := s.writeRecord(guid, &answered, claimRevision, now)
	if err == nil && !written && s.settledMeanwhile(guid) {
		if answered.Pending != "" {
			s.dropPending(answered.Pending)
		}
		return nil
	}
	if err != nil || !written {
		s.outcomeNotRecorded(claimedAt, decision)
	}
	return err
}

func (s *Sweeper) outcomeNotRecorded(claimedAt time.Time, decision Decision) {
	s.Logger.Error("webhook redelivery outcome not recorded; the delivery is decided again once its claim expires",
		append(s.attrs(decision), "outcome", string(decision.Outcome), "claim_expires_at", claimEndsAt(claimedAt).Format(time.RFC3339))...)
}

func (s *Sweeper) undoClaim(guid string, before record, claim record, claimRevision uint64, decision Decision) {
	before.Pending = claim.Pending
	_, written, err := s.putRecord(guid, before, claimRevision)
	if written {
		return
	}
	attrs := append(s.attrs(decision), "claim_expires_at", claim.claimEndsAt().Format(time.RFC3339))
	if err != nil {
		attrs = append(attrs, "error", err)
	}
	s.Logger.Error("webhook redelivery claim not undone after a rate limit; the delivery is decided again once its claim expires", attrs...)
}

func (s *Sweeper) keyRefusal(guid string, now time.Time) error {
	return bucketErr(s.state.RefusesWrite(pendingKey(s.pendingPrefix(), now, guid)))
}

func (s *Sweeper) hookAttrs() []any {
	if s.Hook == "" {
		return nil
	}
	return []any{"hook", s.Hook}
}

func (s *Sweeper) attrs(decision Decision) []any {
	return append(s.hookAttrs(),
		"guid", githubapp.ShownBody(decision.GUID),
		"delivery_id", decision.DeliveryID,
		"event", githubapp.ShownBody(decision.Event),
		"action", githubapp.ShownBody(decision.Action),
		"repository_id", decision.RepositoryID,
		"status_code", decision.StatusCode,
		"delivered_at", decision.DeliveredAt.Format(time.RFC3339),
	)
}

var requestBackoff = retry.Backoff{Base: firstBackoff, Cap: maxBackoff}

var refusedBackoff = retry.Backoff{Base: refusedRetryAfter, Cap: refusedRetryMax}

func backoff(tries int) time.Duration {
	return requestBackoff.Ceiling(tries)
}

// refusedUntil is when the slow schedule of a delivery the listener refused 400 or 422
// (refusedByListener) ends, for a delivery first delivered at first: expiringWithin before GitHub
// stops keeping it, so a refusal whose cause cleared is asked for again before the delivery
// expires, on the ordinary schedule and before the others (sweepRun.requestDue).
func refusedUntil(first time.Time) time.Time { return first.Add(retention - expiringWithin) }

// ordinaryNext is when the ordinary schedule makes current due again after its requests so far,
// the zero time before its first request.
func ordinaryNext(current record, requests int) time.Time {
	if current.LastAttemptAt.IsZero() || requests == 0 {
		return time.Time{}
	}
	next := backoff(requests)
	return current.LastAttemptAt.Add(next - next/10)
}

func (s *Sweeper) now() time.Time {
	return s.clock().Now().UTC()
}

func (s *Sweeper) clock() clock.Clock {
	if s.Clock != nil {
		return s.Clock
	}
	return clock.Real()
}
