package redeliver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	Interval = 2 * time.Minute
	// Lookback is the age past which the index's marker sends a sweep back to read every record
	// of its hook (indexFresh, backfillIndex), and the age past which a running sweep's cursor
	// less cursorOverlap makes it warn that it is resuming after a gap (Sweep). It does not bound
	// the listing: a running sweep lists back to its cursor less cursorOverlap.
	//
	// Its value, maxBackoff and three sweep intervals, holds the whole-bucket read to one sweep in a
	// little over an hour for as long as the back-fills land (indexKey). An index entry due later
	// than that, as unprocessableMaxBackoff allows, needs no longer Lookback: a sweep reads the
	// entries that became due since its cursor, however long ago each was written. It is also how
	// long an open delivery whose record names an index entry that no sweep reads, one that is
	// missing or older than the sweeps' window, can wait to be indexed again.
	Lookback = maxBackoff + 3*Interval

	retention     = 72 * time.Hour
	cursorOverlap = 2 * time.Minute
	firstBackoff  = 2 * time.Minute
	maxBackoff    = time.Hour

	unprocessableMaxBackoff = 12 * time.Hour

	defaultRequests = 300
	cursorKey       = "cursor"
	recordPrefix    = "guid."

	reconnectPause = time.Second
	reconnectWait  = Interval

	redeliveryScope = "redelivery"
)

type GitHub interface {
	DeliveryPage(ctx context.Context, link string) (githubapp.DeliveryPage, error)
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
	// WouldRedeliver: a dry run would have requested a redelivery.
	WouldRedeliver Outcome = "would-redeliver"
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
	Redelivered, WouldRedeliver, RequestRefused, RateLimited, Waiting, Delivered, Expired, Closed,
	ClaimedElsewhere,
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
}

// KindCounts counts deliveries by the order a sweep asks for them in: every event that is no CI
// result, then the CI results (check_run, check_suite and workflow_job), then each delivery last
// answered 422, whatever its event.
type KindCounts struct {
	Events, CIResults, Unprocessable int
}

func (c *KindCounts) add(event string, status int) {
	switch groupOf(event, status) {
	case unprocessableGroup:
		c.Unprocessable++
	case ciResultGroup:
		c.CIResults++
	default:
		c.Events++
	}
}

func (c KindCounts) attrs(what string) []any {
	return []any{what + "_events", c.Events, what + "_ci_results", c.CIResults, what + "_answered_422", c.Unprocessable}
}

// Report describes one pass over the listing and queue.
// Due counts the open deliveries whose next request was due when the pass began to ask, and is nil
// where the pass ended before that.
// Capped is true where the pass spent all the requests it may make with a request still due, and
// the App's budget did not stop it.
// Unprocessable is how many open deliveries were last answered 422 when this Sweeper last read
// every record, at UnprocessableAt, which is zero before its first such read.
// Backlog is nil where the pass left no due delivery unsent, or ended in its listing or an error.
type Report struct {
	Since              time.Time
	Listed             int
	ListingRequests    int
	DeliveriesInWindow int
	Resumed            bool
	AppCalls           int
	AppRate            githubapp.RateHeaders
	BudgetStop         bool
	IndexEntries       int
	Decisions          []Decision
	Complete           bool
	RateLimitedUntil   time.Time
	Capped             bool
	Due                *KindCounts
	Unprocessable      int
	UnprocessableAt    time.Time
	Backlog            *Backlog
}

func (r Report) costAttrs() []any {
	attrs := []any{
		"listing_requests", r.ListingRequests,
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
	return append(attrs, "budget_stop", r.BudgetStop)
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

func (r Report) expired() KindCounts {
	var expired KindCounts
	for _, decision := range r.Decisions {
		if decision.Outcome == Expired {
			expired.add(decision.Event, decision.StatusCode)
		}
	}
	return expired
}

type Options struct {
	Since  time.Time
	DryRun bool
}

// Sweeper asks GitHub again for the deliveries of one webhook that failed.
// AwaitNATS waits for a live connection of the client whose bucket Open opens, and answers false
// where its context ends first. With none, a sweep that finds the connection down breaks off and
// leaves the rest to the next one.
type Sweeper struct {
	GitHub       GitHub
	Hook         string
	Open         func(ctx context.Context) (bus.KeyValue, error)
	AwaitNATS    func(ctx context.Context) bool
	Limits       *ratelimit.Store
	ReportHold   func(limit ratelimit.Limit, struck int)
	AppScope     string
	Logger       *slog.Logger
	Clock        clock.Clock
	Pace         time.Duration
	MaxRequests  int
	MaxDecisions int
	GitHubReads  githubreads.Recorder
	// Unreadable is the process's envoy_unreadable_subject_total counter
	// (bus.RegisterUnreadableSubjects), which a cursor's or record's first write counts on through
	// its guard (bus.CreateIfAbsent), and a read that finds no cursor or record through its leader
	// reads (bus.ReadSubject), under the writer webhook_redelivery. A process that runs the sweep
	// names that series (UnreadableSeries) when it registers the counter, so it reads 0 from the
	// process's start; the sweep exports it at 0 too when it opens its bucket. Nil counts nothing.
	Unreadable *metrics.Counter

	state             bucket
	guardRequests     guardRequests
	unprocessable     int
	unprocessableAt   time.Time
	perRepeat         time.Duration
	firstPassAt       time.Time
	finishedAt        time.Time
	leaseHeld         func() error
	budgetUnknownSaid atomic.Bool
}

const webhookRedeliveryLease = "webhook-redelivery"

var jittered = duty.JitteredWithin

func (s *Sweeper) Run(ctx context.Context, interval time.Duration, leases duty.Leases) {
	s.run(ctx, interval, leases, duty.Exclusive)
}

func (s *Sweeper) run(ctx context.Context, interval time.Duration, leases duty.Leases, exclusive duty.ExclusiveFunc) {
	c := s.clock()
	due := c.Now()
	for {
		capped := false
		ran := exclusive(ctx, nil, leases, webhookRedeliveryLease, due, duty.LeasePeriod(interval), func(ctx context.Context) {
			report, _ := s.sweepAndReport(ctx)
			capped = report.Capped
		})
		if ran && capped {
			due = c.Now()
			continue
		}
		timer := c.NewTimer(jittered(interval))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case due = <-timer.C():
		}
	}
}

func (s *Sweeper) sweepAndReport(ctx context.Context) (Report, error) {
	caller := ctx
	ctx, attempt := githubreads.Begin(ctx, githubreads.WebhookRedelivery)
	defer githubreads.Finish(caller, attempt, s.GitHubReads, s.Logger)
	s.sayUnfinished(ctx)
	report, err := s.Sweep(ctx, Options{})
	if err != nil {
		s.Logger.Warn("webhook redelivery sweep failed", append(append([]any{"error", err}, s.hookAttrs()...), report.costAttrs()...)...)
		return report, err
	}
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
	if report.Due != nil {
		attrs = append(attrs, report.Due.attrs("due")...)
	}
	attrs = append(attrs, report.expired().attrs("expired")...)
	attrs = append(attrs, "complete", report.Complete, "capped", report.Capped)
	if !report.UnprocessableAt.IsZero() {
		attrs = append(attrs, "open_answered_422", report.Unprocessable, "open_answered_422_at", report.UnprocessableAt.Format(time.RFC3339))
	}
	if !report.RateLimitedUntil.IsZero() {
		attrs = append(attrs, "rate_limited_until", report.RateLimitedUntil.Format(time.RFC3339))
		githubreads.NoteFailure(ctx, githubreads.OfKind(githubreads.RateLimited, fmt.Errorf("a GitHub rate limit stopped the webhook redelivery sweep; no sweep asks GitHub anything before %s", report.RateLimitedUntil.Format(time.RFC3339))))
	}
	s.Logger.Info("webhook redelivery sweep", append(s.hookAttrs(), attrs...)...)
	s.sayLate(report.Backlog)
	return report, nil
}

// Sweep discovers failures before spending its redelivery budget.
func (s *Sweeper) Sweep(ctx context.Context, opts Options) (Report, error) {
	if err := s.openState(ctx); err != nil {
		return Report{}, err
	}
	s.state.reconnected = s.reconnects(ctx)
	run := s.newRun(ctx, opts)
	now := run.now
	floor := now.Add(-retention)
	var cursorRevision uint64
	olderBuild := false
	var head segment
	if run.continuous {
		cursor, revision, err := s.readCursor()
		if err != nil {
			return Report{}, err
		}
		cursorRevision = revision
		if revision != 0 {
			olderBuild = !cursor.Indexed
			if resume := cursor.At.Add(-cursorOverlap); resume.After(floor) {
				floor = resume
			}
		}
		held, err := s.readProgress(progressKey)
		if err != nil {
			return Report{}, err
		}
		bound := floor
		if held.held() {
			bound = later(held.At.Add(-cursorOverlap), now.Add(-retention))
		}
		head = run.resume(held, bound)
		if revision != 0 && !held.held() && floor.Before(now.Add(-Lookback)) {
			s.Logger.Warn("webhook redelivery sweep resuming after a gap", append(s.hookAttrs(), "cursor", cursor.At.Format(time.RFC3339), "since", floor.Format(time.RFC3339))...)
		}
	} else {
		held, err := s.readProgress(sinceProgressKey)
		if err != nil {
			return Report{}, err
		}
		head = run.resume(held, opts.Since)
	}
	read, recorded, err := s.readBackoff(ctx)
	if err != nil {
		return Report{}, err
	}
	if run.continuous {
		filled, err := s.backfillIndex(floor, now, opts.DryRun, olderBuild)
		if err != nil {
			return Report{}, err
		}
		run.report.Unprocessable, run.report.UnprocessableAt = s.unprocessable, s.unprocessableAt
		if !filled {
			run.report.Complete = false
		}
	}
	var unlisted []openRecord
	if run.continuous {
		var whole bool
		unlisted, run.report.IndexEntries, whole, err = s.openDue(floor, now, opts.DryRun)
		if !whole {
			run.report.Complete = false
		}
	} else {
		unlisted, err = s.scanOpenRecords()
	}
	if err != nil {
		run.keepProgress()
		return run.report, err
	}
	run.due = make(map[string]bool, len(unlisted))
	for _, open := range unlisted {
		run.due[open.guid] = true
	}
	limited, listErr := run.readListing(head)
	if limited {
		run.keepProgress()
		return run.report, listErr
	}
	if listErr != nil {
		run.report.Complete = false
	}
	limited, err = run.requestDue(unlisted)
	if err == nil && listErr == nil {
		run.finish()
	}
	if limited || err != nil {
		run.keepProgress()
		return run.report, errors.Join(listErr, err)
	}
	if listErr != nil {
		run.keepProgress()
		return run.report, listErr
	}
	if recorded && !opts.DryRun {
		s.clearBackoff(ctx, read)
	}
	switch {
	case run.continuous && run.report.Complete && !opts.DryRun:
		s.writeCursor(now, cursorRevision)
		run.dropProgress()
	case !run.continuous && run.headAdvanced && !run.owesPages():
		run.dropProgress()
	default:
		run.keepProgress()
	}
	return run.report, nil
}

func (s *Sweeper) stoppedAtLimit(ctx context.Context, report *Report, err error, dryRun bool) bool {
	var held *heldLimit
	limited, isLimit := githubapp.AsRateLimit(err)
	switch {
	case errors.As(err, &held):
		report.Complete, report.RateLimitedUntil = false, held.until
	case isLimit && limited.Held:
		report.Complete, report.RateLimitedUntil = false, s.now().Add(limited.Wait)
	case isLimit:
		s.rateLimited(ctx, report, limited, dryRun)
	default:
		return false
	}
	return true
}

func (s *Sweeper) rateLimited(ctx context.Context, report *Report, limited *githubapp.RateLimitError, dryRun bool) {
	next := ratelimit.Limit{Until: s.now().Add(max(limited.Wait, time.Minute)), Strikes: 1}
	if s.Limits != nil {
		strike := s.Limits.Strike
		if dryRun {
			strike = s.Limits.PreviewStrike
		}
		struck, err := strike(ctx, s.backoffScope(), limited.Wait, githubrate.CauseOwnBackoff)
		if err != nil {
			s.Logger.Error("webhook redelivery rate limit not recorded; the next sweep may ask GitHub before it passes", "until", next.Until.Format(time.RFC3339), "error", err)
		} else {
			next = struck
			if !dryRun {
				s.reportHold(struck, struck.Strikes)
			}
		}
	}
	report.Complete, report.RateLimitedUntil = false, next.Until
	s.Logger.Warn("webhook redelivery rate-limited by GitHub", append(s.hookAttrs(), "status", limited.Status, "until", next.Until.Format(time.RFC3339), "strikes", next.Strikes, "error", limited.Error())...)
}

func (s *Sweeper) decide(ctx context.Context, delivery deliveryCandidate, delivered bool, now time.Time, dryRun bool) (Decision, bool, error) {
	newest := delivery.attempt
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
			if !dryRun {
				if err := s.indexClaimEnd(guid, current, now); err != nil {
					return decision, false, err
				}
			}
			return decision, false, nil
		}
		current.InFlight, current.ClaimedAt = false, time.Time{}
	}
	requests := current.Attempts + current.Refusals
	first := firstDeliveredAt(current, delivery.first)
	if delivered {
		decision.Outcome = Delivered
		if revision != 0 && !dryRun {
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
		if !dryRun {
			next := current
			next.FirstDeliveredAt = first
			if err := s.expire(guid, next, time.Time{}, revision, now, decision, "GitHub keeps a delivery 72 hours"); err != nil {
				return decision, false, err
			}
		}
		return decision, false, nil
	}
	if !dryRun && revision != 0 && current.Pending == "" {
		indexed, written, err := s.writeRecord(guid, &current, revision, now)
		if err != nil {
			return decision, false, err
		}
		if written {
			revision = indexed
		}
	}
	if now.Before(current.NextAttemptAt) {
		decision.Outcome = Waiting
		return decision, false, nil
	}
	if dryRun {
		decision.Outcome = WouldRedeliver
		return decision, false, nil
	}

	claim := current
	claim.InFlight = true
	claim.Delivery = newest
	claimRevision, claimed, err := s.claim(ctx, guid, &claim, revision, now)
	if err != nil {
		return decision, false, err
	}
	if !claimed {
		decision.Outcome = ClaimedElsewhere
		return decision, false, nil
	}
	if !s.now().Before(first.Add(retention)) {
		decision.Outcome = Expired
		current.FirstDeliveredAt, current.Pending = first, claim.Pending
		return decision, false, s.expire(guid, current, time.Time{}, claimRevision, now, decision, "GitHub keeps a delivery 72 hours")
	}
	if err := s.mayAsk(ctx); err != nil {
		if ctx.Err() != nil {
			s.giveBackClaim(guid, current, claim, claimRevision)
			return decision, false, err
		}
		s.undoClaim(guid, current, claim, claimRevision, decision)
		decision.Outcome = RateLimited
		return decision, false, err
	}
	err = s.GitHub.Redeliver(s.whileLeased(ctx), newest.ID)
	var limited *githubapp.RateLimitError
	if errors.As(err, &limited) {
		s.undoClaim(guid, current, claim, claimRevision, decision)
		decision.Outcome = RateLimited
		return decision, true, err
	}
	if errors.Is(err, errLeaseLost) {
		s.giveBackClaim(guid, current, claim, claimRevision)
		return decision, false, err
	}
	var refused *githubapp.ResponseReadError
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) && !errors.As(err, &refused) {
		s.giveBackClaim(guid, current, claim, claimRevision)
		return decision, true, err
	}
	answered := current
	answered.LastAttemptAt = claim.ClaimedAt
	delivery.first = first
	answered.NextAttemptAt = delivery.nextAttemptAt(claim.ClaimedAt, requests+1, s.now())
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
		githubreads.NoteFailure(ctx, err)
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

func (s *Sweeper) claim(ctx context.Context, guid string, claim *record, revision uint64, now time.Time) (uint64, bool, error) {
	for {
		claim.ClaimedAt = s.now()
		written, claimed, err := s.writeRecord(guid, claim, revision, now)
		if err != nil || !claimed || ctx.Err() != nil || s.now().Before(claim.ClaimedAt.Add(githubapp.RequestTimeout)) {
			return written, claimed, err
		}
		revision = written
	}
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
	if !listed.IsZero() && (first.IsZero() || listed.Before(first)) {
		return listed
	}
	return first
}

func (s *Sweeper) recordOutcome(guid string, answered record, claimedAt time.Time, claimRevision uint64, now time.Time, decision Decision) error {
	_, written, err := s.writeRecord(guid, &answered, claimRevision, now)
	if err != nil || !written {
		s.outcomeNotRecorded(claimedAt, decision)
	}
	return err
}

func (s *Sweeper) outcomeNotRecorded(claimedAt time.Time, decision Decision) {
	s.Logger.Error("webhook redelivery outcome not recorded; the delivery is decided again once its claim expires",
		append(s.attrs(decision), "outcome", string(decision.Outcome), "claim_expires_at", claimEndsAt(claimedAt).Format(time.RFC3339))...)
}

func (s *Sweeper) giveBackClaim(guid string, before record, claim record, claimRevision uint64) {
	before.Pending = claim.Pending
	_, _, _ = s.writeRecord(guid, &before, claimRevision, s.now())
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

type heldLimit struct{ until time.Time }

func (e *heldLimit) Error() string {
	return "GitHub rate-limited the App until " + e.until.Format(time.RFC3339)
}

func (s *Sweeper) backoffScope() string {
	if s.Hook == "" {
		return redeliveryScope
	}
	return redeliveryScope + "." + s.Hook
}

func (s *Sweeper) reportHold(limit ratelimit.Limit, struck int) {
	if s.ReportHold != nil {
		s.ReportHold(limit, struck)
	}
}

func (s *Sweeper) appScope() string {
	if s.AppScope == "" {
		return githubapp.AppScope
	}
	return s.AppScope
}

func (s *Sweeper) mayAsk(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.Limits != nil {
		limit, found, err := s.Limits.InForce(ctx, s.backoffScope(), s.appScope(), githubapp.AppScope)
		if err != nil {
			return err
		}
		if found {
			return &heldLimit{until: limit.Until}
		}
	}
	return nil
}

func (s *Sweeper) whileLeased(ctx context.Context) context.Context {
	held := s.leaseHeld
	if held == nil {
		return ctx
	}
	return githubapp.WithRESTRequestPermit(ctx, func(context.Context, githubapp.RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
		return func(bool) {}, nil, held()
	})
}

func (s *Sweeper) readBackoff(ctx context.Context) (backoff ratelimit.Limit, recorded bool, err error) {
	if s.Limits == nil {
		return ratelimit.Limit{}, false, nil
	}
	return s.Limits.Get(ctx, s.backoffScope())
}

func (s *Sweeper) clearBackoff(ctx context.Context, backoff ratelimit.Limit) {
	if err := s.Limits.Clear(ctx, backoff); err != nil {
		s.Logger.Warn("webhook redelivery rate limit not cleared", "error", err)
	}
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

var (
	requestBackoff       = retry.Backoff{Base: firstBackoff, Cap: maxBackoff}
	unprocessableBackoff = retry.Backoff{Base: firstBackoff, Cap: unprocessableMaxBackoff}
)

func (d deliveryCandidate) nextAttemptAt(last time.Time, requests int, now time.Time) time.Time {
	schedule, untilExpiry := requestBackoff, !ciResult(d.attempt.Event)
	if unprocessable(d.attempt) {
		schedule, untilExpiry = unprocessableBackoff, true
	}
	next := last.Add(duty.LeasePeriod(schedule.Ceiling(requests)))
	if deadline := d.first.Add(retention - Interval); untilExpiry && deadline.Before(next) {
		return later(deadline, now)
	}
	return next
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
