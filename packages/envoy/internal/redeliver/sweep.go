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
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	Interval = 2 * time.Minute
	// Lookback is the age past which the index's marker sends a sweep back to read every record
	// of its hook (indexFresh, backfillIndex), and the age past which a running sweep's cursor
	// less cursorOverlap makes it warn that it is resuming after a gap (Sweep). The listing follows
	// the previous sweep's start less cursorOverlap and any saved continuation's time bound.
	//
	// Its value, maxBackoff and three sweep intervals, holds the whole-bucket read to one sweep in a
	// little over an hour for as long as the back-fills land (indexKey). An index entry due later
	// than that, as unprocessableMaxBackoff allows, needs no longer Lookback: a sweep reads the
	// entries that became due since its cursor, however long ago each was written. It is also how
	// long an open delivery whose record names an index entry that no sweep reads, one that is
	// missing or older than the sweeps' window, can wait to be indexed again.
	Lookback = maxBackoff + 3*Interval

	retention       = 72 * time.Hour
	cursorOverlap   = 2 * time.Minute
	listingLookback = 30 * time.Second
	firstBackoff    = 2 * time.Minute
	maxBackoff      = time.Hour
	defaultRequests = 300
	cursorKey       = "cursor"
	recordPrefix    = "guid."

	unprocessableMaxBackoff = 12 * time.Hour
	reconnectPause          = time.Second
	reconnectWait           = Interval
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
// Standby means another sweeper held the hook lease. LeaseLost means it took the lease during this pass.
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
	AnswerRequests     int
	DeliveriesInWindow int
	Resumed            bool
	AppCalls           int
	AppRate            githubapp.RateHeaders
	BudgetStop         bool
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
	Capped             bool
	Due                *KindCounts
	Unprocessable      int
	UnprocessableAt    time.Time
	Backlog            *Backlog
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

// DispatchService answers a sweep's requests to Dispatch (bus.DispatchRedeliveryRequest): the admit
// before a GitHub request, the App limits the sweep met, its GitHub reads and its GitHub calls. A
// *bus.Client asks a Dispatch server over NATS; an operator's command that runs with Dispatch's
// database and no Dispatch server answers them itself (cmd/dispatch, redeliver-webhooks).
type DispatchService interface {
	RequestDispatchRedelivery(ctx context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error)
}

// Sweeper sweeps one hook's failed deliveries. Holder, when set, names this sweeper in the hook's
// lease (lease.go), so that among every sweeper of the hook over one bucket, the listener's
// replicas, two listener Deployments and the old and new pods of a rollout, the one that holds the
// lease alone sends GitHub requests; a sweeper with no Holder takes no lease. EventWait is how long
// after a redelivery request the sweep leaves the request's answer to the listener, which closes
// the record as it accepts the redelivered event (Settle), before it reads GitHub's OK attempts for
// that answer; zero reads them at the next sweep. AwaitNATS waits for a live connection of the
// client whose bucket Open opens, or returns false when its context ends. Dispatch, when set,
// answers the sweep's requests to Dispatch (DispatchService).
type Sweeper struct {
	GitHub     GitHub
	Dispatch   DispatchService
	Hook       string
	Gate       bool
	Holder     string
	EventWait  time.Duration
	Open       func(ctx context.Context) (bus.KeyValue, error)
	AwaitNATS  func(context.Context) bool
	Logger     *slog.Logger
	Requests   *metrics.Counter
	Sweeps     *metrics.Counter
	ReportHold func(limitstate.Limit, int)
	// reportedHolds collects the holds reportHold reports during a sweep that reports its calls to
	// Dispatch (sweepAndReport), for Dispatch's GitHub rate counter; reports keeps, across sweeps,
	// the requests of those reports Dispatch did not answer, for the next send (reportQueue).
	reportedHolds   *sweepCalls
	reports         reportQueue
	Clock           clock.Clock
	Pace            time.Duration
	ListingPace     time.Duration
	HoldBackoff     time.Duration
	MaxRequests     int
	MaxDecisions    int
	MaxListingPages int

	// BeforeLeaseYield, when set, runs before the sweeper lets another process take the hook's
	// lease: in Run at the end of each pass, before it marks the lease idle (pauseHolding), and at
	// a stop, before it releases the lease (stopHolding); in RunUntilComplete before it releases the
	// lease. It runs with a context the stop does not cancel. The listener writes there the pages its
	// listing validator loaded (FlushListingValidator), so that no sweeper that takes the lease, and
	// with it the hook's sweeps and their Saves, saves a page between this sweeper's last read and
	// that write.
	BeforeLeaseYield func(context.Context)

	state             bucket
	unprocessable     int
	unprocessableAt   time.Time
	perRepeat         time.Duration
	firstPassAt       time.Time
	finishedAt        time.Time
	budgetUnknownSaid atomic.Bool
	gatedSince        time.Time
	leaseSaid         string
	dispatchHeldUntil time.Time
	unstoredAppHolds  map[githubrate.Cause]time.Time
	// unstoredAppStated is the end GitHub stated, on its own clock, of each App limit in
	// unstoredAppHolds; zero for a limit GitHub stated no end for.
	unstoredAppStated map[githubrate.Cause]time.Time
	// unstoredAppStarts is when the sweep met each App limit in unstoredAppHolds, on its clock.
	unstoredAppStarts map[githubrate.Cause]time.Time
	// unstoredAppDates is GitHub's Date on the refusal of each App limit in unstoredAppHolds; zero
	// where GitHub sent none.
	unstoredAppDates map[githubrate.Cause]time.Time
	// unstoredAppMet is the sweep's clock's own reading when the sweep met each App limit in
	// unstoredAppHolds (sinceMet).
	unstoredAppMet map[githubrate.Cause]time.Time
	// appMet is, for each cause, the sweep's clock's own reading when the sweep met the App limit
	// that this process last stored in the hold (sinceMet).
	appMet map[githubrate.Cause]appMet
}

const gateWarnAfter = 5 * time.Minute

var jittered = func(interval time.Duration) time.Duration {
	if interval < 10 {
		return interval
	}
	// #nosec G404 — jitter, not a secret.
	return interval - rand.N(interval/10)
}

// Run requests failed webhook redeliveries at startup and then waits between passes.
// A configured holder marks its lease idle between passes so an operator can take over.
// A capped pass leaves time for the operator's lease check before the holder resumes.
// Before it marks the lease idle, and before it releases the lease as ctx ends, it runs
// BeforeLeaseYield.
// While it waits, it forwards again each App limit a pass could neither store nor forward
// (awaitNextPass).
func (s *Sweeper) Run(ctx context.Context, interval time.Duration) {
	c := s.clock()
	for {
		report, err := s.sweepAndReport(ctx, false)
		capped := err == nil && report.Capped && !report.LeaseLost && !report.Gated
		if s.Holder == "" && capped && ctx.Err() == nil {
			continue
		}
		s.pauseHolding(ctx)
		wait := 2 * leaseRetry
		if !capped {
			wait = jittered(interval)
		}
		if !s.awaitNextPass(ctx, c, wait) {
			s.stopHolding(ctx)
			return
		}
	}
}

// appHoldForwardRetry is how often the running loop forwards again an App limit that a pass
// could neither store in the bucket nor forward to Dispatch (awaitNextPass).
const appHoldForwardRetry = 2 * time.Second

// awaitNextPass waits wait on c for the running loop's next pass, false where ctx ends first.
// Meanwhile, every appHoldForwardRetry, it forwards again each App limit a pass could neither
// store in the bucket nor forward (unstoredAppHolds), until Dispatch acknowledges it
// (forwardAppHolds). Such a limit is in no bucket that a Dispatch process watches and in no
// database row, so until it lands, Dispatch's App calls do not hold for it; the next pass, up to
// an Interval (two minutes) on, was the first to forward it again. Each retry is one request to
// Dispatch over NATS and sends GitHub nothing; none is sent while no such limit is owed.
func (s *Sweeper) awaitNextPass(ctx context.Context, c clock.Clock, wait time.Duration) bool {
	for {
		var retry clock.Timer
		var again <-chan time.Time
		if s.Dispatch != nil && len(s.unstoredAppHolds) > 0 {
			// Armed before the pass's timer, so the retry is due first whatever the wait.
			retry = c.NewTimer(appHoldForwardRetry)
			again = retry.C()
		}
		timer := c.NewTimer(wait)
		started := c.Now()
		select {
		case <-ctx.Done():
			timer.Stop()
			if retry != nil {
				retry.Stop()
			}
			return false
		case <-timer.C():
			if retry != nil {
				retry.Stop()
			}
			return true
		case <-again:
			timer.Stop()
			if err := s.forwardAppHolds(ctx, hold{}); err != nil {
				s.Logger.Error("webhook redelivery App hold not recorded in Dispatch", append(s.hookAttrs(), "error", err)...)
			}
			wait -= c.Now().Sub(started)
		}
	}
}

// SweepsMetric counts the sweeps of the running loop (Run) by result: complete, a sweep that read
// its whole listing; cut_short, one a cap, a rate limit, a failed page or the loss of the lease
// left unfinished, which the next sweep takes up; gated, one the gate stopped (Sweeper.Gate), which
// asks GitHub nothing, and no sweep after it anything, until a Dispatch of this release holds the
// lease of the sweep an earlier Dispatch ran; standby, one that found another sweeper's lease
// (Sweeper.Holder) and asked GitHub nothing, as every sweeper of the hook but one does; and failed,
// one that stopped at an error. It is the one series that says the sweep is alive: a sweep failing
// every run, on a NATS refusal or a key GitHub turns down, or gated every run, redelivers nothing
// and loses every delivery it has not asked for within GitHub's 72 hours.
const SweepsMetric = "envoy_webhook_redelivery_sweeps_total"

var sweepResults = []string{"complete", "cut_short", "gated", "standby", "failed"}

// NewSweepsCounter registers SweepsMetric on met, for Sweeper.Sweeps.
func NewSweepsCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(SweepsMetric,
		"Sweeps of the webhook redelivery loop, by result (complete, cut_short, gated, standby, failed)")
	for _, result := range sweepResults {
		counter.Declare([2]string{"result", result})
	}
	return counter
}

func (s *Sweeper) sweepAndReport(ctx context.Context, takeIdle bool) (Report, error) {
	started := s.now()
	if s.Dispatch != nil {
		caller := ctx
		var attempt *githubreads.Attempt
		ctx, attempt = githubreads.Begin(ctx, githubreads.WebhookRedelivery)
		defer githubreads.Finish(caller, attempt, s.recordAttempt, s.Logger)
		// The report sends each batch of calls as it fills, during the sweep, and the rest here.
		calls := s.newSweepCalls(caller)
		ctx = githubapp.WithRequestReport(ctx, calls.observe)
		s.reportedHolds = calls
		defer func() {
			s.reportedHolds = nil
			calls.finish()
		}()
	}
	s.sayUnfinished(ctx)
	report, err := s.sweep(ctx, takeIdle)
	if err != nil {
		s.Sweeps.Inc([2]string{"result", "failed"})
		s.Logger.Warn("webhook redelivery sweep failed", append(append([]any{"error", err}, s.hookAttrs()...),
			append(report.costAttrs(), report.lateAttrs()...)...)...)
		return report, err
	}
	if report.Standby {
		s.Sweeps.Inc([2]string{"result", "standby"})
		return report, nil
	}
	result := "cut_short"
	switch {
	case report.Gated:
		result = "gated"
		if s.gatedSince.IsZero() {
			s.gatedSince = started
		}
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
	if report.Due != nil {
		attrs = append(attrs, report.Due.attrs("due")...)
	}
	attrs = append(attrs, report.expired().attrs("expired")...)
	attrs = append(append(attrs, report.lateAttrs()...), "complete", report.Complete, "capped", report.Capped)
	if !report.UnprocessableAt.IsZero() {
		attrs = append(attrs, "open_answered_422", report.Unprocessable, "open_answered_422_at", report.UnprocessableAt.Format(time.RFC3339))
	}
	if !report.RateLimitedUntil.IsZero() {
		attrs = append(attrs, "rate_limited_until", report.RateLimitedUntil.Format(time.RFC3339))
		githubreads.NoteFailure(ctx, githubreads.OfKind(githubreads.RateLimited, fmt.Errorf("a GitHub rate limit stopped the webhook redelivery sweep; no sweep asks GitHub anything before %s", report.RateLimitedUntil.Format(time.RFC3339))))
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
	s.sayLate(report.Backlog)
	return report, nil
}

func (s *Sweeper) recordAttempt(ctx context.Context, _ githubreads.Read, succeeded bool, failure githubreads.Failure) error {
	_, err := s.Dispatch.RequestDispatchRedelivery(ctx, bus.DispatchRedeliveryRequest{
		Operation: bus.RedeliveryAttempt, Hook: s.Hook, Failed: !succeeded, Kind: string(failure.Kind), Cause: failure.Cause,
	})
	return err
}

// Sweep discovers and indexes failures and reads back answers before spending the request budget.
func (s *Sweeper) Sweep(ctx context.Context) (Report, error) {
	return s.sweep(ctx, false)
}

func (s *Sweeper) sweep(ctx context.Context, takeIdle bool) (Report, error) {
	if err := s.openState(ctx); err != nil {
		return Report{}, err
	}
	if s.Holder != "" {
		_, held, err := s.tryLease(ctx, takeIdle)
		if err != nil {
			return Report{}, err
		}
		if !held {
			return Report{Standby: true}, nil
		}
	}
	run := s.newRun(ctx)
	now := run.now
	floor := now.Add(-retention)
	cursor, cursorRevision, err := s.readCursor()
	if err != nil {
		return Report{}, err
	}
	run.judged = cursor.Judged
	olderBuild := cursorRevision != 0 && !cursor.Indexed
	if cursorRevision != 0 {
		if resume := cursor.At.Add(-cursorOverlap); resume.After(floor) {
			floor = resume
		}
	}
	held, err := s.readProgress(progressKey)
	if err != nil {
		return Report{}, err
	}
	head := segment{bound: floor, head: true}
	switch {
	case held.held():
		head.bound = later(held.At.Add(-cursorOverlap), now.Add(-retention))
		head.judged = held.Judged
	case cursor.Judged != nil:
		if cursor.Measured {
			head.late = &lateness{
				end:      segment{bound: later(cursor.Judged.DeliveredAt.Add(-listingLookback), floor), judged: cursor.Judged.ID},
				judgedAt: cursor.Judged.DeliveredAt,
			}
		}
		if now.Before(cursor.WidenedUntil) {
			run.report.Widened = true
		}
	}
	run.resume(held)
	if cursorRevision != 0 && !held.held() && floor.Before(now.Add(-Lookback)) {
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
	filled, err := s.backfillIndex(floor, now, false, olderBuild)
	if err != nil {
		return Report{}, err
	}
	if !filled {
		run.report.Complete = false
	}
	run.report.Unprocessable, run.report.UnprocessableAt = s.unprocessable, s.unprocessableAt
	unlisted, indexEntries, err := s.openDue(floor, now, false)
	run.report.IndexEntries = indexEntries
	if err != nil {
		run.keepProgress()
		return run.report, err
	}
	run.due = make(map[string]bool, len(unlisted))
	for _, open := range unlisted {
		run.due[open.guid] = true
	}
	limited, listErr := run.readListing(head, unlisted)
	if limited {
		run.report.Complete = false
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
	limited, err = run.requestDue(unlisted)
	// A pass that lost its lease did not finish: the delivery it stopped at went unsent, so it
	// counts in no backlog of a finished pass and writes no finished moment, as main's errLeaseLost
	// skipped finish.
	if err == nil && listErr == nil && !run.report.LeaseLost {
		run.finish()
	}
	if limited || err != nil || listErr != nil {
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
	case isLimit && limited.Held:
		// A hold the client met sent GitHub nothing, so it strikes nothing (main's Held case).
		report.Complete, report.RateLimitedUntil = false, s.now().Add(limited.Wait)
	case isLimit:
		s.rateLimited(ctx, report, limited)
	default:
		return false
	}
	return true
}

func (s *Sweeper) decide(ctx context.Context, candidate deliveryCandidate, delivered bool, now time.Time, late func(context.Context) context.Context, answers answerWindow, dryRun bool) (Decision, bool, error) {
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
			if !dryRun {
				if err := s.indexClaimEnd(guid, current, now); err != nil {
					return decision, false, err
				}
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
		if !dryRun {
			next := current
			if revision == 0 {
				next.Delivery = newest
			}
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
	if answers.pending && !candidate.listed && current.Attempts > 0 && now.Before(first.Add(retention-Interval)) {
		decision.held = true
		return decision, false, nil
	}
	answeredFailed := decision.unseen && newest.ID > current.Delivery.ID
	retryWithoutAnswer, markedAt := false, current.Unanswered
	if !since.IsZero() && (answeredFailed || !now.Before(current.NextAttemptAt) || !current.unanswered()) {
		outsideManualWindow := answers.manualOpen && answers.newest && !now.Before(current.NextAttemptAt) &&
			later(current.LastAttemptAt, since).Before(answers.low)
		switch {
		case answeredFailed:
			current.Awaiting, current.Unanswered = time.Time{}, time.Time{}
		case !outsideManualWindow && !answers.coversRequest(since, current.LastAttemptAt, current.NextAttemptAt, now, first):
			decision.held = true
			return decision, false, nil
		case now.Before(current.NextAttemptAt):
			current.Awaiting, current.Unanswered = since, answers.at
		default:
			retryWithoutAnswer = true
			current.Awaiting, current.Unanswered = time.Time{}, time.Time{}
		}
		current.Seen = max(current.Seen, current.Delivery.ID)
		seenStored = false
	}
	if !dryRun && revision != 0 && current.Pending == "" {
		indexed, written, err := s.writeRecord(guid, &current, revision, now)
		if err != nil {
			return decision, false, err
		}
		if written {
			revision, seenStored = indexed, true
		}
	}
	if now.Before(current.NextAttemptAt) {
		decision.Outcome = Waiting
		if !dryRun && !seenStored && revision != 0 {
			if _, _, err := s.writeRecord(guid, &current, revision, now); err != nil {
				return decision, false, err
			}
		}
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
	unsent := current
	if retryWithoutAnswer {
		unsent.Awaiting, unsent.Unanswered = since, markedAt
	}
	if err := ctx.Err(); err != nil {
		s.giveBackClaim(guid, unsent, claim, claimRevision)
		return decision, false, err
	}
	if err := s.owe(ctx, guid, claim.ClaimedAt); err != nil {
		s.undoClaim(guid, unsent, claim, claimRevision, decision)
		return decision, false, fmt.Errorf("owe the redelivery request in the hold: %w", bucketErr(err))
	}
	err = s.mayAsk(ctx)
	if err == nil && !s.now().Add(githubapp.RequestTimeout).Before(claim.claimEndsAt()) {
		err = errors.New("the webhook redelivery claim no longer covers the request timeout")
	}
	if err != nil {
		s.paid(ctx, guid)
		var held *heldLimit
		if errors.As(err, &held) {
			s.undoClaim(guid, unsent, claim, claimRevision, decision)
			decision.Outcome = RateLimited
			return decision, false, err
		}
		s.giveBackClaim(guid, unsent, claim, claimRevision)
		return decision, false, err
	}
	if !s.now().Before(first.Add(retention)) {
		s.paid(ctx, guid)
		decision.Outcome = Expired
		current.FirstDeliveredAt, current.Pending = first, claim.Pending
		return decision, false, s.expire(guid, current, time.Time{}, claimRevision, now, decision, "GitHub keeps a delivery 72 hours")
	}
	err = s.GitHub.Redeliver(ctx, newest.ID)
	var limited *githubapp.RateLimitError
	if errors.As(err, &limited) && limited.Held {
		// The client held the request and sent GitHub nothing: no strike, and the claim and its owed
		// entry go back unsent, as main undid the claim of a held request.
		s.paid(ctx, guid)
		s.undoClaim(guid, unsent, claim, claimRevision, decision)
		decision.Outcome = RateLimited
		return decision, false, err
	}
	if errors.As(err, &limited) {
		struck := s.strike(ctx, limited, guid)
		s.undoClaim(guid, unsent, claim, claimRevision, decision)
		decision.Outcome = RateLimited
		return decision, true, &struckLimit{limited: limited, hold: struck}
	}
	s.paid(ctx, guid)
	var cut *githubapp.ResponseReadError
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) && !errors.As(err, &cut) {
		// Stopped while its request was open, with no answer of GitHub's read: GitHub refused
		// nothing, so the delivery goes back to the next sweep at once, not after a back-off
		// (INFRA-7885).
		s.giveBackClaim(guid, unsent, claim, claimRevision)
		return decision, true, err
	}
	answered := current
	answered.LastAttemptAt = claim.ClaimedAt
	var refused *githubapp.StatusError
	if err == nil || !errors.As(err, &refused) || refused.Status >= http.StatusInternalServerError {
		answered.Awaiting = claim.ClaimedAt
	}
	candidate.attempt, candidate.first = newest, first
	answered.NextAttemptAt = candidate.nextAttemptAt(claim.ClaimedAt, requests+1, s.now())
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

// giveBackClaim writes the record as it was before the claim. Its error is not returned: writeRecord
// logs it, and a joined errNotWritten would let the sweep claim the next delivery after its context
// ended (INFRA-7885).
func (s *Sweeper) giveBackClaim(guid string, before, claim record, revision uint64) {
	before.Pending = claim.Pending
	_, _, _ = s.writeRecord(guid, &before, revision, s.now())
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

var (
	requestBackoff       = retry.Backoff{Base: firstBackoff, Cap: maxBackoff}
	unprocessableBackoff = retry.Backoff{Base: firstBackoff, Cap: unprocessableMaxBackoff}
)

func (d deliveryCandidate) nextAttemptAt(last time.Time, requests int, now time.Time) time.Time {
	delay := backoff(requests)
	if unprocessable(d.attempt) {
		delay = unprocessableBackoff.Ceiling(requests)
	}
	next := last.Add(delay - delay/10)
	if deadline, bounded := retryDeadline(d.attempt, d.first); bounded && deadline.Before(next) {
		return later(deadline, now)
	}
	return next
}

func backoff(tries int) time.Duration { return requestBackoff.Ceiling(tries) }

func (s *Sweeper) now() time.Time {
	return s.clock().Now().UTC()
}

func (s *Sweeper) clock() clock.Clock {
	if s.Clock != nil {
		return s.Clock
	}
	return clock.Real()
}
