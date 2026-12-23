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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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

	// retention is the bucket's TTL, GitHub's own horizon: past three days GitHub neither lists
	// nor redelivers an attempt, so nothing older is worth remembering, and a delivery still
	// failing that long after its first failed attempt is expired.
	retention = 72 * time.Hour
	// cursorOverlap is how far before its cursor a sweep starts reading its index, and it covers
	// two things. One is the clock skew between sweepers, the margin claimDeadline's comment calls
	// far above it. The other is the most an entry nothing has acted on can fall behind the cursor
	// of the sweep that wrote it, which is under a minute: an entry is only ever keyed at the
	// minute of a moment at or after its own write (pendingFor). A running sweep's listing of the
	// newest attempts ends there by time when its cursor names no judged attempt, and its time
	// bound never goes below there when it names one; an attempt GitHub lists above the judged one
	// is read whatever its time.
	cursorOverlap = 2 * time.Minute
	// listingLookback is how far below the newest attempt the sweep before judged a running sweep
	// lists, by GitHub's delivered_at (cursorRecord.Judged), unless the cursor less cursorOverlap
	// comes first: an attempt that reached GitHub's log after a newer one, below it, is listed by
	// the next sweep. GitHub gives each attempt at most ten seconds for its answer, and this is
	// three times that. The look-back compares GitHub's own times; the floor its time bound never
	// passes, the cursor less cursorOverlap, is the sweeper's.
	listingLookback = 30 * time.Second
	// firstBackoff and maxBackoff bound the pause between two redelivery requests for one
	// delivery GitHub keeps failing, doubling from the first to the longest (requestBackoff).
	// firstBackoff is one Interval, so a failed redelivery is asked for again at the next sweep.
	// maxBackoff bounds what a delivery that never succeeds costs, about one request an hour, so
	// fewer than a hundred across the 72 hours GitHub keeps it. Each is a whole number of Interval
	// (decide).
	firstBackoff    = 2 * time.Minute
	maxBackoff      = time.Hour
	defaultRequests = 300
	cursorKey       = "cursor"
	recordPrefix    = "guid."
)

type GitHub interface {
	// DeliveryPage reads one page of the hook's attempts of status, newest first: the first page
	// when link is empty, else the page link names, in its own listing
	// (githubapp.Client.DeliveryPage).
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
	// unseen is a decision from a failed attempt no sweep had decided the delivery from before
	// (record.decidedFrom), read from the record decide reads: at or below the judged attempt, a
	// late one (lateness).
	unseen bool
	// held is a delivery whose last request's answer no sweep has read yet, which the listing of
	// failed attempts does not hold: decide settles nothing and writes nothing, and the sweep decides
	// it again once its listing of OK attempts has read for the answer (answerWindow).
	held bool
}

// Report is one sweep's listing and decisions: the deliveries the listing named, newest first,
// then the open deliveries it did not name that the index says are due: still owed a request, or
// claimed by a sweeper that never recorded GitHub's answer.
type Report struct {
	// Since is where the oldest stretch the sweep listed ends.
	Since time.Time
	// Listed counts the failed attempts the listing returned.
	Listed int
	// ListingRequests counts the listing requests the sweep sent GitHub, one for each page of up
	// to 100 attempts, which is what the listing cost the App's rate limit: its listing of failed
	// attempts and its listing of OK ones for the answers to its requests. A request a recorded
	// limit held back was never sent, and is not counted.
	ListingRequests int
	// AnswerRequests counts those of ListingRequests that read GitHub's OK attempts for the answers
	// to the sweep's requests (answerWindow), none when no request awaited its answer.
	AnswerRequests int
	// DeliveriesInWindow counts the attempts the listing returned above the end of the stretch it
	// was reading (segment.ends): the newest attempt the sweep before judged less listingLookback,
	// the cursor less cursorOverlap when the cursor names no judged attempt or the look-back is
	// widened, the 72 hours GitHub keeps with no cursor, the end an earlier sweep set for a stretch
	// this one took up, and the bound its read of OK attempts went down to (readAnswers).
	DeliveriesInWindow int
	// Resumed is a sweep that took up a listing an earlier sweep left unfinished.
	Resumed bool
	// AppCalls counts the requests the sweep's client sent GitHub, every one signed with the
	// App's JWT: its listing requests, its redelivery requests and any the client sent again.
	AppCalls int
	// AppRate is the App's budget as the last of those answers named it, Resource, Limit and
	// Remaining among them; every Has field is false when no answer named a remaining count.
	AppRate githubapp.RateHeaders
	// BudgetStop is a sweep that stopped at the floor of the App's budget (appBudgetReserve).
	BudgetStop bool
	// IndexEntries counts the entries the sweep's index watch delivered, which is the work that
	// window cost it.
	IndexEntries int
	// Widened is a sweep whose look-back was widened (cursorRecord.WidenedUntil); Late counts the
	// failed attempts it found past where listingLookback would have ended its listing that no
	// sweep had decided their delivery from, each logged; LateCaught counts those a sweep found
	// inside the look-back; and MaxLateness is the most look-back any of them needed (lateness).
	Widened     bool
	Late        int
	LateCaught  int
	MaxLateness time.Duration
	Decisions   []Decision
	// Complete is false when the sweep stopped before deciding every delivery: at its request
	// cap, at its decision cap, at the floor of the App's budget or at a rate limit; or when it
	// left a delivery to the next sweep.
	Complete bool
	// RateLimitedUntil is set when GitHub rate-limited the App: the sweep stopped, and no sweep
	// sends GitHub anything before it.
	RateLimitedUntil time.Time
	// Gated is a sweep the gate stopped (Sweeper.Gate, limitHeld): it sends GitHub nothing more,
	// and no sweep sends anything while no Dispatch of this release holds the lease of the sweep an
	// earlier Dispatch ran. It is never Complete.
	Gated bool
}

// costAttrs are the attributes that say what one sweep cost: its listing requests and the
// attempts they read, every request it signed with the App's JWT, and the App's budget as the
// last answer named it, each budget attribute only when that answer named it.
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

type Sweeper struct {
	GitHub GitHub
	// Hook names the webhook GitHub lists to this sweeper (GitHub), and keeps that hook's state
	// apart in the bucket under keys that start with it (key): its cursor, its listing's progress,
	// its back-fill marker, and the records and index entries of its deliveries, which this
	// sweeper alone reads and decides. Empty is the App hook, whose state the bucket's unprefixed
	// keys hold: whichever App's sweep ran with no hook before, so a deployment that changes the
	// App the client signs as gives the new App a hook and leaves the old one's sweep without.
	// Any other name is one ValidHook takes.
	Hook string
	// Gate makes the sweep wait for the hook's gate (gateKey, hold.go): before every request it
	// reads the gate, and sends nothing unless the gate stays open for more than gateSendBound
	// (limitHeld). The listener sets it; false sends whatever the gate holds.
	Gate bool
	// Open opens the sweep's state bucket (OpenState) under the sweep's context, at the start of
	// every sweep (openState): a sweep it fails for returns its error and asks GitHub nothing, so a
	// sweeper made while NATS is down sweeps from the first sweep that finds NATS connected.
	Open   func(ctx context.Context) (bus.KeyValue, error)
	Logger *slog.Logger
	// Requests counts every request the sweep sends GitHub (RequestsMetric); nil counts nothing.
	Requests *metrics.Counter
	// Sweeps counts each sweep of the running loop by its result (SweepsMetric); nil counts
	// nothing.
	Sweeps *metrics.Counter
	// Clock supplies the sweep's times, the pause between its requests (Pace) and the running
	// loop's schedule. Nil uses clock.Real().
	Clock clock.Clock
	// Pace is the pause between redelivery requests, on the sweeper's clock. GitHub asks for a
	// second between POSTs ("Best practices for using the REST API"), under a secondary limit of
	// 900 points a minute per endpoint at 5 points a POST.
	Pace time.Duration
	// ListingPace is the pause before each listing request of a sweep but its first, on the
	// sweeper's clock; zero pauses none. GitHub's secondary limit is 900 points a minute for an
	// endpoint, a point a GET, and the page cap bounds a sweep's requests but not how fast it sends
	// them, so two sweepers that overlap during a rollout could otherwise send 1,200 in a minute.
	ListingPace time.Duration
	// MaxRequests caps redelivery requests per sweep; zero is 300.
	MaxRequests int
	// MaxDecisions caps the deliveries a sweep decides before it stops at the end of a page and
	// leaves the rest of its listing to the next sweep; zero is 10,000 (defaultDecisions).
	MaxDecisions int
	// MaxListingPages caps the pages of GitHub's listing a sweep reads before it leaves the rest
	// to the next sweep; zero is 600 (defaultListingPages). It bounds the first listing after a
	// gap, which is as long as the gap; the cursor bounds every other sweep's far below it.
	MaxListingPages int

	// state is the bucket Open opened, the zero KeyValue until a sweep has opened it (openState).
	// Every read and write of the sweep's state goes to it.
	state bus.KeyValue
	// budgetUnknownSaid is whether the sweeper has said an answer named no App budget
	// (sweepRun.observe), which it says once.
	budgetUnknownSaid atomic.Bool
	// gatedSince is when the first of the running loop's latest sweeps the gate stopped began, on
	// the sweeper's clock: zero once a sweep the gate did not stop ends, and kept over a sweep that
	// failed, which says nothing of the gate (sweepAndReport). Only Run's loop touches it.
	gatedSince time.Time
}

// gateWarnAfter is how long the running loop's sweeps must have found the gate closed, from the
// first of them, before a sweep it stops logs at WARN. A rollout of Dispatch closes the gate for
// about half a minute: the hand-back's drain, at most about 28 seconds after the gate's last write
// (GateState.LastStrikeBy and cmd/dispatch's gateDrainMargin), then up to cmd/dispatch's
// gateTakeRetry before the next process takes the lease and opens the gate. Five minutes, two and a
// half sweep intervals, is no rollout: no Dispatch of this release holds the lease, and the sweep
// asks GitHub for nothing until one takes it.
const gateWarnAfter = 5 * time.Minute

// jittered is the wait Run leaves after each sweep: interval less up to a tenth of it, drawn
// afresh each time, so the wait never passes the interval and two processes started together
// drift apart. It is a variable only so a test can fix the draw.
var jittered = func(interval time.Duration) time.Duration {
	if interval < 10 {
		return interval
	}
	// #nosec G404 — jitter, not a secret.
	return interval - rand.N(interval/10)
}

// Run requests failed webhook redeliveries at startup and then waits jittered(interval) after each
// sweep, until ctx ends. Each sweep logs the counts of failed attempts, deliveries and outcomes. It
// takes no lease: every redelivery is claimed by a compare-and-set on the delivery's record in the
// sweep's bucket, so two processes sweeping at once, as a rollout of the listener's one replica
// makes for a moment, ask GitHub for no delivery twice; what the second costs is its listing.
func (s *Sweeper) Run(ctx context.Context, interval time.Duration) {
	c := s.clock()
	for {
		s.sweepAndReport(ctx)
		timer := c.NewTimer(jittered(interval))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C():
		}
	}
}

// SweepsMetric counts the sweeps of the running loop (Run) by result: complete, a sweep that read
// its whole listing; cut_short, one a cap, a rate limit or a failed page left unfinished, which
// the next sweep takes up; gated, one the gate stopped (Sweeper.Gate), which asks GitHub nothing,
// and no sweep after it anything, until a Dispatch of this release holds the lease of the sweep an
// earlier Dispatch ran; and failed, one that stopped at an error. It is the one series that says
// the sweep is alive: a sweep failing every run, on a NATS refusal or a key GitHub turns down, or
// gated every run, redelivers nothing and loses every delivery it has not asked for within GitHub's
// 72 hours.
const SweepsMetric = "envoy_webhook_redelivery_sweeps_total"

// sweepResults are the values of SweepsMetric's result label, each declared at 0 so a reader sees
// the series from the listener's start rather than from its first sweep of that result.
var sweepResults = []string{"complete", "cut_short", "gated", "failed"}

// NewSweepsCounter registers SweepsMetric on met, for Sweeper.Sweeps.
func NewSweepsCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(SweepsMetric,
		"Sweeps of the webhook redelivery loop, by result (complete, cut_short, gated, failed)")
	for _, result := range sweepResults {
		counter.Declare([2]string{"result", result})
	}
	return counter
}

// sweepAndReport is one sweep of the running loop, its log line and its count (SweepsMetric). A
// sweep the gate stopped says gated=true and gated_since, the start of the first of the loop's
// latest sweeps it stopped, and logs at WARN once that is more than gateWarnAfter before its own.
func (s *Sweeper) sweepAndReport(ctx context.Context) {
	started := s.now()
	report, err := s.Sweep(ctx)
	if err != nil {
		s.Sweeps.Inc([2]string{"result", "failed"})
		s.Logger.Warn("webhook redelivery sweep failed", append(append([]any{"error", err}, s.hookAttrs()...),
			append(report.costAttrs(), report.lateAttrs()...)...)...)
		return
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
	attrs = append(append(attrs, report.lateAttrs()...), "complete", report.Complete)
	if !report.RateLimitedUntil.IsZero() {
		attrs = append(attrs, "rate_limited_until", report.RateLimitedUntil.Format(time.RFC3339))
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

// Sweep lists the hook's newest attempts page by page and decides each page's deliveries before it
// reads the next; then the open deliveries its listing did not name that the index says are due;
// and then the older stretch an earlier sweep left unfinished.
func (s *Sweeper) Sweep(ctx context.Context) (Report, error) {
	if err := s.openState(ctx); err != nil {
		return Report{}, err
	}
	run := s.newRun(ctx)
	now := run.now
	// floor is where the sweep's index read starts (openDue), and the furthest back its listing's
	// time bound goes: its cursor less cursorOverlap, clamped to the oldest the bucket holds.
	// GitHub lists nothing older than retention, and a wider index window would cost more filters
	// than maxPendingFilters.
	floor := now.Add(-retention)
	cursor, cursorRevision, err := s.readCursor()
	if err != nil {
		return Report{}, err
	}
	run.judged = cursor.Judged
	// olderBuild is a cursor a build without the index wrote, which is what a rollback leaves:
	// the records that build created have no index entry, so the back-fill runs whatever its
	// marker says (backfillIndex). A bucket with no cursor at all is a first sweep and not a
	// rollback.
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
	// The listing of OK attempts an earlier sweep left unfinished is read with the rest of the
	// sweep's own state, before any write: a write lost with its connection fails every read after
	// it, and a sweep that awaits no answer reads nothing more of the bucket.
	heldAnswers, err := s.readAnswersProgress()
	if err != nil {
		return Report{}, err
	}
	// The listing ends listingLookback below the newest attempt the sweep before judged, and at no
	// attempt GitHub lists above it, whatever its time (segment.ends). That leaves no answer to a
	// request unread: GitHub's redelivery is a new attempt, above every attempt the sweep that
	// asked for it had listed, so the sweep after that one lists it, and an OK attempt closes the
	// record there and then (openRedelivered), however far off its index entry is. Its time bound
	// never goes below the floor, the cursor less cursorOverlap: an earlier sweep listed every
	// attempt older than that, and on a quiet webhook the newest attempt judged can be hours old. A
	// cursor that names no judged attempt sends the listing back to the floor by time alone. Once a
	// sweep has read the newest attempts and not finished, the next one reads them back to where
	// that one started, and at no attempt GitHub lists above the newest one that sweep judged
	// (listingProgress.Judged): that sweep's own, and not the cursor's, so a run of cut-short
	// sweeps does not read back each time to an older cursor's.
	//
	// A head that ends at the judged attempt measures how late GitHub logged the failed attempts
	// it lists at or below it (lateness), when the cursor says every record decided since holds
	// Seen (Measured). While the look-back is widened (WidenedUntil), that head lists back to the
	// floor instead, and a late attempt past where listingLookback would have ended it is one the
	// look-back missed. A head after an unfinished listing measures nothing: the attempts that
	// listing did not reach are below the newest one it judged, and no sweep decided them, though
	// GitHub logged them on time.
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
	run.resume(held)
	if cursorRevision != 0 && !held.held() && floor.Before(now.Add(-Lookback)) {
		s.Logger.Warn("webhook redelivery sweep resuming after a gap", append(s.hookAttrs(), "cursor", cursor.At.Format(time.RFC3339), "since", floor.Format(time.RFC3339))...)
	}
	run.report.Since = head.bound
	for _, owed := range run.owed {
		if owed.Bound.Before(run.report.Since) {
			run.report.Since = owed.Bound
		}
	}
	startHold, holdRevision, err := s.readHold()
	if err != nil {
		return Report{}, err
	}
	if len(startHold.Owed) > 0 {
		// A hold that owes requests is settled, never cleared: the sweep that clears it would
		// forget a limit whose strike the bucket refused (hold.Owed).
		s.settleVoid(ctx, now)
		holdRevision = 0
	}
	// The back-fill runs ahead of the listing, so a sweep that dies part way through its listing
	// still leaves the records it indexed, and the listing decides each such record with its entry
	// in place.
	filled, err := s.backfillIndex(now, olderBuild)
	if err != nil {
		return Report{}, err
	}
	if !filled {
		run.report.Complete = false
	}
	// The deliveries the listing may not name are read before it, so the read that finds them
	// comes before the head's writes; decide reads each of their records again when it acts on it
	// after the head. Deciding reads (decide, openRedelivered), in the head, for each due delivery
	// and in the backlog: a write lost with its connection leaves the sweep incomplete when it is
	// the sweep's last decision, and otherwise the next read through the dropped connection fails
	// the sweep. A write lost before its request loses no request: a later sweep asks for the
	// delivery once, after a landed claim ends (claimDeadline). One lost after its request leaves
	// the claim standing, and the delivery may be asked for a second time once it ends
	// (outcomeNotRecorded). The sweep reads the records the index says are due in its window, and
	// acts on them after the head, which decides the newest deliveries first, less those it
	// decided.
	//
	// While stretches earlier sweeps left unfinished wait, the head and the OK attempts take at
	// most half the page cap (atBacklogShare), and those stretches the rest, so a burst of failures
	// in the head cannot take every page of every sweep; a head the share cuts short moves the
	// progress's start all the same and keeps its unread pages as a stretch of their own (advance),
	// which the sweep reads once the older ones end (readOwed).
	unlisted, indexEntries, err := s.openDue(floor, now)
	run.report.IndexEntries = indexEntries
	if err != nil {
		run.keepProgress()
		return run.report, err
	}
	if limited, err := run.read(head); limited || err != nil {
		run.stopShort(cursor, cursorRevision)
		return run.report, err
	}
	// The answers to the requests earlier sweeps made: a failed one is in the head, which has
	// decided its delivery, and an OK one only in GitHub's listing of OK attempts, which the sweep
	// reads since the last read began, less listingLookback, and back to the request itself, less
	// listingLookback, for a request whose next one is due, over as many sweeps as that takes
	// (readAnswers). With no request awaiting a read, the sweep lists no OK attempt and deletes the
	// progress, the last read's start among it.
	awaiting := run.awaited(unlisted)
	if len(awaiting) > 0 || heldAnswers.held() {
		if limited, err := run.readAnswers(awaiting, heldAnswers); limited || err != nil {
			run.stopShort(cursor, cursorRevision)
			return run.report, err
		}
	}
	for _, open := range unlisted {
		if run.decided[open.guid] {
			continue
		}
		if run.halted() || run.atDecisionCap() {
			run.report.Complete = false
			break
		}
		if _, limited, err := run.act(open.guid, []githubapp.Delivery{open.record.Delivery}, run.delivered[open.guid], nil); limited || err != nil {
			run.stopShort(cursor, cursorRevision)
			return run.report, err
		}
		// A delivery held for its answer (Decision.held) keeps its index entry where it is. The
		// cursor a complete sweep writes sets the next index read's floor at now less
		// cursorOverlap, down to its minute (openDue), and an entry below that no sweep reads
		// again. So a sweep that holds a delivery whose entry lies there is not complete.
		if !run.decided[open.guid] && open.at.Before(minute(now.Add(-cursorOverlap))) {
			run.report.Complete = false
		}
	}
	if limited, err := run.readOwed(); limited || err != nil {
		run.stopShort(cursor, cursorRevision)
		return run.report, err
	}
	if holdRevision != 0 {
		s.clearHold(ctx, startHold)
	}
	if run.report.Complete {
		widened := run.widenedUntil(cursor.WidenedUntil)
		s.writeCursor(now, run.judged, widened, cursorRevision)
		if widened.After(cursor.WidenedUntil) {
			// The write is dropped when another sweep wrote a cursor meanwhile; the widening is not.
			s.widenCursor(widened)
		}
		run.dropProgress()
	} else {
		run.stopShort(cursor, cursorRevision)
	}
	return run.report, nil
}

// stoppedAtLimit reports whether err stopped the sweep at a rate limit: the hold kept the request
// back (limitHeld), GitHub answered a redelivery request over a limit, which decide has struck
// already (struckLimit), or GitHub answered a listing over a limit, which strikes the hold
// (rateLimited).
func (s *Sweeper) stoppedAtLimit(ctx context.Context, report *Report, err error) bool {
	var held *heldLimit
	var struck *struckLimit
	limited, isLimit := githubapp.AsRateLimit(err)
	switch {
	case errors.As(err, &held):
		report.Complete, report.RateLimitedUntil, report.Gated = false, held.until, held.gateClosed
	case errors.As(err, &struck):
		s.reportStruck(report, struck.limited, struck.hold)
	case isLimit:
		s.rateLimited(ctx, report, limited)
	default:
		return false
	}
	return true
}

// decide settles one delivery from its failed attempts (newest first), whether GitHub recorded an
// OK attempt for it, and its record, in this order: closed by an earlier sweep, held by another
// sweeper's claim, delivered, expired 72 hours after its first failed attempt, held for the answer
// to its last request, waiting for its next request, or asked for. requested reports that a
// redelivery request was made, accepted or not. The record keeps the newest failed attempt a sweep
// decided the delivery from (record.Seen), and the decision says whether that attempt is newer
// (Decision.unseen); late, when that attempt lies past the look-back's end on a widened sweep,
// gives the context a request for it is sent on.
//
// A record awaiting the answer to its last request (record.awaitingSince) is not asked for again
// until a sweep has read that answer: a failed attempt newer than the one the request named, which
// is the answer itself; or GitHub's OK attempts (answers) with none of the delivery's among them,
// since an OK one closes the record before this (delivered), read by a sweep that began its read
// listingLookback or more after the request's claim (answerWindow.covers). The first such read,
// of the OK attempts since the last read, settles nothing while the next request is not due: it
// marks the record unanswered (record.Unanswered), whose index entry then moves to its next
// request's time (attention), and the record waits, read for no more, however many sweeps run.
// Once the next request is due the record is read back to the request itself, less
// listingLookback (answerWindow.reachedBack), and asked for only if that read-back finds no answer:
// GitHub can list an answer late, below newer attempts, where the first read never reached it.
// Until a read has done what the record is owed the decision is held (Decision.held): the sweep
// reads over as many sweeps as that takes, keeping its progress (readAnswers).
//
// A request is made under a claim: one compare-and-set write that marks the record in flight and
// changes nothing else, then the request, then one write over the claim's revision that records
// GitHub's answer and ends the claim. A record in flight is another sweeper's while the claim is
// younger than claimDeadline, and void after it, when the delivery is decided from the record as
// it was before the claim.
func (s *Sweeper) decide(ctx context.Context, guid string, attempts []githubapp.Delivery, delivered bool, now time.Time, late func(context.Context) context.Context, answers answerWindow) (Decision, bool, error) {
	newest := attempts[0]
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
			// A claim an older build wrote leaves the record naming no index entry, so the entry
			// its claim's end is owed is written here and no record is, which is the rule the
			// back-fill meeting the same claim follows (indexClaimEnd). The claim is live by the
			// clock read just above, so the entry is owed whatever another clock would say.
			if err := s.indexClaimEnd(guid, current, now); err != nil {
				return decision, false, err
			}
			return decision, false, nil
		}
		// The claimant died between its claim and its outcome write. The claim wrote nothing but
		// itself and Delivery, so this is the record the claimant decided to ask from, and the
		// delivery is decided, and asked for, again, once the sweep has read for the answer to the
		// request the claimant may have sent (awaitingSince).
		current.Awaiting = later(current.Awaiting, current.ClaimedAt)
		current.LastAttemptAt = later(current.LastAttemptAt, current.ClaimedAt)
		current.InFlight, current.ClaimedAt = false, time.Time{}
	}
	since := current.awaitingSince(now)
	// Whatever this decision writes keeps the attempt it was decided from; a delivery that waits
	// writes it alone, below, which is the one write a measure of GitHub's lateness costs.
	decision.unseen = !current.decidedFrom(newest.ID)
	seenStored := !decision.unseen
	if decision.unseen {
		current.Seen = newest.ID
		if late != nil {
			ctx = late(ctx)
		}
	}
	requests := current.Attempts + current.Refusals
	first := firstDeliveredAt(current, attempts)
	if delivered {
		// GitHub's own test, whatever the failures and whatever a request's answer said: an
		// accepted request whose 202 was lost left a refusal here.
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
	if !now.Before(first.Add(retention)) {
		decision.Outcome = Expired
		next := current
		next.FirstDeliveredAt = first
		if err := s.expire(guid, next, time.Time{}, revision, now, decision, "GitHub keeps a delivery 72 hours"); err != nil {
			return decision, false, err
		}
		return decision, false, nil
	}
	// A record marked unanswered whose next request is still ahead waits for that request's time,
	// read for no more (awaited), unless GitHub listed a failed answer since.
	answeredFailed := decision.unseen && newest.ID > current.Delivery.ID
	// unsent is the record a request this decision makes puts back when the request is not sent
	// (undoClaim): a closed gate or a hold another sweep struck stops it, or GitHub refuses it with
	// a rate limit. A read-back that found no answer clears what the record awaits before the
	// claim, and a request that never left must not settle that: unsent still awaits the answer to
	// the request before, from that request, with the read that marked it unanswered, so the sweep
	// after reads back to that request again and closes the record on an OK answer GitHub listed
	// meanwhile instead of asking again.
	readBackFoundNone, markedAt := false, current.Unanswered
	if !since.IsZero() && (answeredFailed || !now.Before(current.NextAttemptAt) || !current.unanswered()) {
		switch {
		case answeredFailed:
			// GitHub logged a failed attempt after the one the last request named: the answer.
			current.Awaiting, current.Unanswered = time.Time{}, time.Time{}
		case !answers.covers(current.LastAttemptAt), !now.Before(current.NextAttemptAt) && !answers.reachedBack(since, current.NextAttemptAt):
			decision.held = true
			return decision, false, nil
		case now.Before(current.NextAttemptAt):
			// The sweep read every OK attempt GitHub had logged since the request, and none of them
			// was the delivery's; the answer can still come before the next request is due, listed
			// below attempts this read saw, so the record awaits it from the request itself, and
			// its index entry moves to its next request's time, when a sweep reads back to the
			// request once more.
			current.Awaiting, current.Unanswered = since, answers.at
		default:
			// No OK attempt of the delivery in a read back to the request, begun once its next
			// request was due: this sweep asks, as a listing of every status would have.
			readBackFoundNone = true
			current.Awaiting, current.Unanswered = time.Time{}, time.Time{}
		}
		current.Seen = max(current.Seen, current.Delivery.ID)
		seenStored = false
	}
	if revision != 0 && current.Pending == "" {
		// A record an older build wrote names no index entry, so nothing but a listing would
		// bring its delivery back once its failed attempts leave the window. Writing it here
		// indexes every record of that kind this sweep decides: those whose failed attempts the
		// listing still returns, and those whose entry it adopts (openDue).
		// The back-fill indexes the rest (backfillIndex). The write moves the record's revision,
		// and the claim below is made against that one.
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
		if !seenStored && revision != 0 {
			if _, _, err := s.writeRecord(guid, &current, revision, now); err != nil {
				return decision, false, err
			}
		}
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
	// The request is owed in the hold before it is sent, so a limit whose strike the bucket refuses
	// still holds a hand-back's earlier sweep (hold.Owed); a request that cannot be owed is not sent.
	if err := s.owe(ctx, guid, claim.ClaimedAt); err != nil {
		s.undoClaim(guid, unsent, claim, claimRevision, decision)
		return decision, false, fmt.Errorf("owe the redelivery request in the hold: %w", bucketErr(err))
	}
	// Another process may have recorded a limit since this sweep read them; nothing is sent under it.
	// It is the last thing before the request, which a hand-back's drain counts on (LastStrikeBy).
	if err := s.limitHeld(ctx); err != nil {
		s.paid(ctx, guid)
		s.undoClaim(guid, unsent, claim, claimRevision, decision)
		decision.Outcome = RateLimited
		return decision, false, err
	}
	err = s.GitHub.Redeliver(ctx, newest.ID)
	var limited *githubapp.RateLimitError
	if errors.As(err, &limited) {
		// GitHub refused to take the request at all. The strike, which pays the request, is
		// written before the claim's undo, which can be slow: a hand-back waits only for a strike
		// to land within strikeWriteBound of the answer (GateState.LastStrikeBy).
		struck := s.strike(ctx, limited, guid)
		s.undoClaim(guid, unsent, claim, claimRevision, decision)
		decision.Outcome = RateLimited
		return decision, true, &struckLimit{limited: limited, hold: struck}
	}
	s.paid(ctx, guid)
	answered := current
	answered.LastAttemptAt = claim.ClaimedAt
	// A request GitHub accepted, or one whose answer was lost or was a server error, awaits its
	// answer: GitHub may have redelivered under it, and an OK answer is only in GitHub's listing of
	// OK attempts. The record is due at once (attention), so the next sweep reads for that answer. A
	// request GitHub refused with a client error (4xx) sent nothing, and awaits nothing.
	var refused *githubapp.StatusError
	if err == nil || !errors.As(err, &refused) || refused.Status >= http.StatusInternalServerError {
		answered.Awaiting = claim.ClaimedAt
	}
	// The next request is due nine tenths of the backoff after this request, not the whole of it,
	// and not after the sweep began: a sweep paces its requests, up to five minutes for its cap, and
	// a due time taken from its start would already be past for its last requests, which a sweep
	// overlapping it would ask for again at once. The backoffs are whole numbers of Interval - the
	// first is one, so that a failed redelivery is asked for again at the next sweep - and the
	// running sweep waits more than nine tenths of an interval and at most one between two sweeps
	// (Run, jittered), so k sweeps take more than nine tenths of k intervals and the k-th sweep
	// after one that asked at its start always finds a backoff of k intervals passed. Due at the
	// whole backoff, it would wait for the sweep after that one whenever the k waits came to less
	// than the backoff, which they nearly always do: the first retry about four minutes on rather
	// than two.
	next := backoff(requests + 1)
	answered.NextAttemptAt = claim.ClaimedAt.Add(next - next/10)
	answered.FirstDeliveredAt = first
	answered.Delivery = newest
	// The claim's write moved the delivery's index entry to the claim's own key, so that entry,
	// and not the one the record named before the claim, is the one this write replaces.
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

// expire closes a delivery the sweep stops asking for, for reason, and logs it: only the write that
// closes the record logs, so a delivery is logged expired once. A closed record is asked for no
// more, so the write takes its index entry away with it (writeRecord).
//
// claimedAt is when the claim this write ends was made, and zero when there is no claim because no
// request was made. A write that does not land after a request has gone to GitHub leaves the claim
// standing, and the delivery is asked for a second time once it expires, which is the warning
// outcomeNotRecorded carries.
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

// firstDeliveredAt is the oldest failed attempt the sweep has seen for a delivery: the record's
// and the attempts listed now, whichever is older. A record written before it kept one takes the
// attempt its last request named.
func firstDeliveredAt(current record, attempts []githubapp.Delivery) time.Time {
	first := current.FirstDeliveredAt
	if first.IsZero() {
		first = current.Delivery.DeliveredAt
	}
	for _, attempt := range attempts {
		if first.IsZero() || attempt.DeliveredAt.Before(first) {
			first = attempt.DeliveredAt
		}
	}
	return first
}

// recordOutcome writes GitHub's answer to a request over the claim, ending it. A write that fails
// leaves the claim standing until it expires, when a sweep decides the delivery again from GitHub's
// log: an OK attempt closes it, and anything else asks GitHub again. The entry this one replaces is
// the claim's, since the claim's own write deleted the entry before it (answered.Pending).
func (s *Sweeper) recordOutcome(guid string, answered record, claimedAt time.Time, claimRevision uint64, now time.Time, decision Decision) error {
	_, written, err := s.writeRecord(guid, &answered, claimRevision, now)
	if err != nil || !written {
		s.outcomeNotRecorded(claimedAt, decision)
	}
	return err
}

// outcomeNotRecorded says that a write after a request to GitHub did not land, whether the bucket
// refused it or another sweeper got there first: the claim made at claimedAt stands until it
// expires, and the delivery is asked for a second time then. That second request is what this line
// exists to warn about, so every path that fails a write after a request logs it.
func (s *Sweeper) outcomeNotRecorded(claimedAt time.Time, decision Decision) {
	s.Logger.Error("webhook redelivery outcome not recorded; the delivery is decided again once its claim expires",
		append(s.attrs(decision), "outcome", string(decision.Outcome), "claim_expires_at", claimEndsAt(claimedAt).Format(time.RFC3339))...)
}

// undoClaim puts back the record this sweep read before it claimed the delivery, when the request
// was never taken: nothing counts against the delivery. Where the claim was the delivery's first
// write, that record is the zero record (readState), whose zero delivery leaves it not open. It
// keeps the attempt the sweep decided the delivery from (seen), and what the record awaited before
// the sweep's read-back found no answer, since a request that never left settles nothing about the
// one before it (decide).
//
// It is the one record write that leaves the index alone. The claim's write moved the delivery's
// entry to the claim's own key and deleted the entry before it, so the record put back here keeps
// the claim's key and this deletes nothing: a restored open record is due now, and the claim's
// entry, a claimDeadline after the claim, is what the sweep after this one finds it by; the record
// a first claim puts back is not open, so a sweep reads its entry as a stray (openDue). Deleting
// the entry here would leave an open record nothing looks at again until its failed attempt is
// listed, which for an attempt already older than the window never happens.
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

// keyRefusal answers the refusal the bucket would give a write of guid's index entry, and nil when
// the bucket can key every record and entry of the delivery. The GUID is GitHub's text, and one the
// bucket refuses -- outside nats' key alphabet, holding a space or an empty token, or so long its
// entry's key passes the write's bound -- fails that delivery's read or write on every sweep for as
// long as the listing returns it: a refused read fails the whole sweep, and a refused write leaves
// every sweep incomplete with its cursor held (errNotWritten). No sweep can ever act on such a
// delivery, since every key it has holds the GUID, so Sweep leaves it out and stays complete for
// it.
//
// The entry's key is the one question to ask. It is the longest key a delivery has, and its length
// does not depend on the minute it is due at, since pendingLayout writes every field at a fixed
// width; the record's key, guid.<GUID>, is shorter, and its read (Get) is held to a looser bound
// than a write; and both keys put the GUID after a prefix of well-formed tokens, so they hold the
// same characters and the same empty tokens and end in the same byte. A GUID whose entry can be
// written therefore has a record the bucket can read, create and update, and an entry it can
// delete (Delete's bound is looser still). The refusal quotes the key, so it is shown through
// bucketErr.
func (s *Sweeper) keyRefusal(guid string, now time.Time) error {
	return bucketErr(s.state.RefusesWrite(pendingKey(s.pendingPrefix(), now, guid)))
}

// hookAttrs is the hook a named hook's lines carry, and nothing for the App hook, whose lines keep
// the attributes their readers know.
func (s *Sweeper) hookAttrs() []any {
	if s.Hook == "" {
		return nil
	}
	return []any{"hook", s.Hook}
}

// attrs are the attributes every line about one delivery carries, after the hook's. The GUID is
// the sender's id GitHub gave the delivery (X-GitHub-Delivery), the one intake keys its receipts
// on, so with the hook and delivered_at it is what the line of a delivery given up names. The
// GUID, the event and the action are GitHub's text, so each is shown as githubapp.ShownBody shows
// it.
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

// requestBackoff is the schedule of pauses between redelivery requests for one delivery, read by
// the requests made (Ceiling): firstBackoff doubling to maxBackoff.
var requestBackoff = retry.Backoff{Base: firstBackoff, Cap: maxBackoff}

// backoff is the pause before the next request after tries requests: 2, 4, 8, 16, 32, then 60
// minutes (requestBackoff), a whole number of Interval each. The request after it is due nine
// tenths of the pause after the sweep that made this one (decide), so the sweep that many
// intervals on makes it.
func backoff(tries int) time.Duration {
	return requestBackoff.Ceiling(tries)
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
