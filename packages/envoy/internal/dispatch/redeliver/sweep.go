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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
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
	// latenessCheckEvery is how often a running sweep lists its newest attempts back to its cursor
	// less cursorOverlap, the floor every listing's time bound keeps, to find each failed attempt
	// GitHub logged more than listingLookback below the newest one the sweep before judged and no
	// sweep decided its delivery from: it decides that delivery as any other, logs the attempt with
	// how far below the judged one it lies, and counts any request for it under LateCaller. So
	// listingLookback is a bound production measures, not one it assumes. The check costs one
	// sweep a day about cursorOverlap less listingLookback of listing more.
	latenessCheckEvery = 24 * time.Hour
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

	// redeliveryScope is the App hook's sweep's own scope in the shared GitHub rate limits: its
	// doubling backoff after a rate-limited answer (backoffScope). A sweep checks it together with
	// its App's own scope (appScope), which holds GitHub's wait as given; the doubling stays under
	// this scope, so a secondary limit met on redelivery requests never holds the App's token mints
	// and installation lookups past the wait GitHub gave.
	redeliveryScope = "redelivery"
)

// LateCaller is the caller kind (githubrate.WithCaller) the redelivery request for a failed attempt
// the look-back missed counts under, so envoy_dispatch_github_requests_total{caller=
// "webhook_redelivery_late"} counts those attempts and the App's calls still add up. Every other
// call of the sweep counts under its pass's kind, webhook_redelivery (sweepAndReport).
const LateCaller = "webhook_redelivery_late"

type GitHub interface {
	// DeliveryPage reads one page of the hook's attempts, newest first: the first page when link
	// is empty, else the page link names (githubapp.Client.DeliveryPage).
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

// Report is one sweep's listing and decisions: the deliveries the listing named, newest first,
// then the open deliveries it did not name that the index says are due: still owed a request, or
// claimed by a sweeper that never recorded GitHub's answer.
type Report struct {
	// Since is where the oldest stretch the sweep listed ends.
	Since time.Time
	// Listed counts the failed attempts the listing returned.
	Listed int
	// ListingRequests counts the listing requests the sweep sent GitHub, one for each page of up
	// to 100 attempts, which is what the listing cost the App's rate limit. A request a recorded
	// limit held back was never sent, and is not counted.
	ListingRequests int
	// DeliveriesInWindow counts the attempts of every status the listing returned above the end of
	// the stretch it was reading (segment.ends): the newest attempt the sweep before judged less
	// listingLookback, the cursor less cursorOverlap when the cursor names no judged attempt, the
	// 72 hours GitHub keeps with no cursor, Options.Since for a sweep given a window of its own, and
	// the end an earlier sweep set for a stretch this one took up.
	DeliveriesInWindow int
	// Resumed is a running sweep that took up a listing an earlier sweep left unfinished.
	Resumed bool
	// AppCalls counts the requests the sweep's client sent GitHub, every one signed with the
	// App's JWT: its listing requests, its redelivery requests and any the client sent again.
	AppCalls int
	// AppRate is the App's budget as the last of those answers named it, Resource, Limit and
	// Remaining among them; every Has field is false when no answer named a remaining count.
	AppRate githubapp.RateHeaders
	// BudgetStop is a sweep that stopped at the floor of the App's budget (appBudgetReserve).
	BudgetStop bool
	// IndexEntries counts the entries the running sweep's index watch delivered, which is the work
	// that window cost it; a sweep given a window of its own (Options.Since) reads no index and
	// counts none.
	IndexEntries int
	// LatenessCheck says the sweep listed its newest attempts back to its cursor less cursorOverlap
	// for the day's lateness check (latenessCheckEvery), or took up the rest of such a listing; Late
	// counts the failed attempts it found there that no sweep had decided their delivery from, each
	// logged, and any request for it made under LateCaller.
	LatenessCheck bool
	Late          int
	Decisions     []Decision
	// Complete is false when the sweep stopped before deciding every delivery: at its request
	// cap, at its decision cap, at the floor of the App's budget or at a rate limit; or when it
	// left a delivery to the next sweep.
	Complete bool
	// RateLimitedUntil is set when GitHub rate-limited the App: the sweep stopped, and no sweep
	// sends GitHub anything before it.
	RateLimitedUntil time.Time
}

// costAttrs are the attributes that say what one sweep cost: its listing requests and the
// attempts they read, every request it signed with the App's JWT, and the App's budget as the
// last answer named it, each budget attribute only when that answer named it.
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

type Options struct {
	// Since lists the attempts delivered at or after it. Zero is the running sweep's window: its
	// newest attempts back to the newest one its cursor says was judged less listingLookback (or
	// its cursor less cursorOverlap, when the cursor names none, and once a day for the lateness
	// check, latenessCheckEvery), or the last 72 hours with no
	// cursor, then the rest of any listing an earlier sweep left unfinished; a complete sweep
	// advances the cursor. A sweep with Since set lists back to it, then takes up where an earlier
	// sweep with Since set stopped at its cap (sinceProgressKey), and leaves the cursor and the
	// running sweep's progress alone.
	Since time.Time
	// DryRun decides every delivery and requests nothing, writes nothing and logs no alarm line.
	DryRun bool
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
	// Open opens the sweep's state bucket (OpenState) under the sweep's context. A sweep calls it
	// until it has once succeeded, and every later sweep uses that bucket: a sweep it fails for
	// returns its error and asks GitHub nothing, so a sweeper made while NATS is down opens its
	// bucket on the first sweep that finds NATS connected.
	Open func(ctx context.Context) (bus.KeyValue, error)
	// Limits is the GitHub rate limits every process shares (github_rate_limits): a sweep reads
	// its own backoff (backoffScope) and its App's limit before every request, and strikes its
	// backoff at a rate-limited answer. Nil shares none: the sweep stops at GitHub's answer and
	// nothing holds the next sweep (tests that are not about limits).
	Limits *ratelimit.Store
	// AppScope is the scope in Limits the App's own limit is held and recorded under, the scope of
	// the GitHub client's App (githubapp.WithAppIDScope); empty is githubapp.AppScope, the
	// process's primary App.
	AppScope string
	Logger   *slog.Logger
	// Clock supplies the sweep's times, the pause between its requests (Pace) and the running
	// loop's schedule. Nil uses clock.Real().
	Clock clock.Clock
	// Pace is the pause between redelivery requests, on the sweeper's clock. GitHub asks for a
	// second between POSTs ("Best practices for using the REST API"), under a secondary limit of
	// 900 points a minute per endpoint at 5 points a POST.
	Pace time.Duration
	// MaxRequests caps redelivery requests per sweep; zero is 300.
	MaxRequests int
	// MaxDecisions caps the deliveries a running sweep decides before it stops at the end of a
	// page and leaves the rest of its listing to the next sweep; zero is 10,000 (defaultDecisions).
	MaxDecisions int
	GitHubReads  githubreads.Recorder

	// state is the bucket Open opened, the zero KeyValue until a sweep has opened it (openState).
	// Every read and write of the sweep's state goes to it.
	state bus.KeyValue
	// budgetUnknownSaid is whether the sweeper has said an answer named no App budget
	// (sweepRun.observe), which it says once.
	budgetUnknownSaid atomic.Bool
}

// webhookRedeliveryLease names the lease one sweep of Run's loop runs under. It is not what makes
// the sweep safe to run twice: every redelivery is already claimed by a compare-and-set on the
// delivery's record in the sweep's NATS KV bucket, so two processes sweeping at once ask GitHub
// for no delivery twice. It is the GitHub rate limit: each sweep lists every attempt since its
// cursor, page by page, against the App's limit, and N processes sweeping is N times those list
// calls for one result.
const webhookRedeliveryLease = "webhook-redelivery"

// jittered is the wait Run leaves after each sweep (duty.JitteredWithin). It is a variable only so
// a test can fix the draw.
var jittered = duty.JitteredWithin

// Run requests failed webhook redeliveries at startup and then waits duty.JitteredWithin
// after each sweep. Each sweep logs the counts of failed attempts, deliveries and outcomes.
//
// Each sweep runs under webhookRedeliveryLease for one period of duty.LeasePeriod(interval), 0.9
// of the interval, so one sweep's listings are what the installation's rate limit pays for that
// period however many processes sweep - a process that starts in the middle of another's period,
// which is what a rolling update makes, finds that period swept and skips. The period follows
// interval, the loop's own tick, and not the package's Interval. Each sweep's due time, the moment
// it hands duty.Exclusive and the one its period is judged by, is the moment Run started for the
// first and the moment its timer fired for every later one - never the moment the lease was taken,
// which a slow lease would carry into the next period and so cost the sweep after it that period.
// A timer armed once the sweep before has returned waits longer than one period, so it always
// reaches the next period, and neither a slow lease nor the jitter ever makes a process skip its
// own next sweep. leases is required, as it is of every leased loop (cmd/dispatch exits at boot if
// the lease pool cannot be opened).
func (s *Sweeper) Run(ctx context.Context, interval time.Duration, leases duty.Leases) {
	s.run(ctx, interval, leases, duty.Exclusive)
}

// run is Run with a supplied lease gate (duty.ExclusiveFunc), so RunUnderLease can test the
// schedule in a synctest bubble without Postgres. The sweeper's clock also lets a test drive
// Run against a real lease. It supplies the first due time and the timers, and each timer
// supplies the due time for the next sweep.
func (s *Sweeper) run(ctx context.Context, interval time.Duration, leases duty.Leases, exclusive duty.ExclusiveFunc) {
	c := s.clock()
	due := c.Now()
	for {
		exclusive(ctx, nil, leases, webhookRedeliveryLease, due, duty.LeasePeriod(interval), s.sweepAndReport)
		timer := c.NewTimer(jittered(interval))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case due = <-timer.C():
		}
	}
}

// sweepAndReport is one sweep of the running loop and its log line. It is the pass duty.Exclusive
// runs, so it is where the sweep's attempt at reading GitHub opens and is recorded (githubreads):
// the GitHub client notes on it each request and each failure no caller takes as data, and the
// sweep notes the failures only it can tell, a listing or a redelivery request GitHub refused
// (Sweep, decide) and a rate limit that stopped the sweep (below). ctx is the context the lease
// handed the pass, so a sweep this process's shutdown cut short records nothing. Begin also names
// the read as the caller kind of the sweep's calls, webhook_redelivery. The App's JWT signs every
// one of them, so each counts under the App (githubrate.WithApp), in the process's App-JWT counts
// and its GitHub series, and none in an installation's window of the rate reading's own counts.
func (s *Sweeper) sweepAndReport(ctx context.Context) {
	caller := ctx
	ctx, attempt := githubreads.Begin(ctx, githubreads.WebhookRedelivery)
	defer githubreads.Finish(caller, attempt, s.GitHubReads, s.Logger)
	report, err := s.Sweep(ctx, Options{})
	if err != nil {
		s.Logger.Warn("webhook redelivery sweep failed", append(append([]any{"error", err}, s.hookAttrs()...),
			append(report.costAttrs(), "lateness_check", report.LatenessCheck, "late", report.Late)...)...)
		return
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
	attrs = append(attrs, "lateness_check", report.LatenessCheck, "late", report.Late, "complete", report.Complete)
	if !report.RateLimitedUntil.IsZero() {
		attrs = append(attrs, "rate_limited_until", report.RateLimitedUntil.Format(time.RFC3339))
		// The sweep stopped short of the deliveries it was to read and ask for. GitHub's own
		// rate-limited answer is noted already by the client; a limit recorded before the
		// request, the sweep's own backoff among them, is noted here alone.
		githubreads.NoteFailure(ctx, fmt.Errorf("a GitHub rate limit stopped the webhook redelivery sweep; no sweep asks GitHub anything before %s", report.RateLimitedUntil.Format(time.RFC3339)))
	}
	s.Logger.Info("webhook redelivery sweep", append(s.hookAttrs(), attrs...)...)
}

// Sweep lists the hook's newest attempts page by page and decides each page's deliveries before it
// reads the next; then the open deliveries its listing did not name: those the index says are due
// for a running sweep, every open one of the hook for a sweep given a window of its own; and then,
// for a running sweep, the older stretch an earlier sweep left unfinished.
func (s *Sweeper) Sweep(ctx context.Context, opts Options) (Report, error) {
	if err := s.openState(ctx); err != nil {
		return Report{}, err
	}
	run := s.newRun(ctx, opts)
	now := run.now
	// floor is where the running sweep's index read starts (openDue), and the furthest back its
	// listing's time bound goes: its cursor less cursorOverlap, clamped to the oldest the bucket
	// holds. GitHub lists nothing older than retention, and a wider index window would cost more
	// filters than maxPendingFilters.
	floor := now.Add(-retention)
	var cursorRevision uint64
	// olderBuild is a cursor a build without the index wrote, which is what a rollback leaves:
	// the records that build created have no index entry, so the back-fill runs whatever its
	// marker says (backfillIndex). A bucket with no cursor at all is a first sweep and not a
	// rollback.
	olderBuild := false
	head := segment{bound: opts.Since, head: true}
	if run.continuous {
		cursor, revision, err := s.readCursor()
		if err != nil {
			return Report{}, err
		}
		cursorRevision = revision
		run.judged = cursor.Judged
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
		// The listing ends listingLookback below the newest attempt the sweep before judged, and
		// at no attempt GitHub lists above it, whatever its time (segment.ends). That leaves no
		// answer to a request unread: GitHub's redelivery is a new attempt, above every attempt
		// the sweep that asked for it had listed, so the sweep after that one lists it, and an OK
		// attempt closes the record there and then (openRedelivered), however far off its index
		// entry is. Its time bound never goes below the floor, the cursor less cursorOverlap: an
		// earlier sweep listed every attempt older than that, and on a quiet webhook the newest
		// attempt judged can be hours old. A cursor that names no judged attempt sends the listing
		// back to the floor by time alone. Once a sweep has read the newest attempts and not
		// finished, the next one reads them back to where that one started, and at no attempt
		// GitHub lists above the newest one that sweep judged (listingProgress.Judged): that
		// sweep's own, and not the cursor's, so a run of cut-short sweeps does not read back each
		// time to an older cursor's.
		//
		// Once a day the listing of the newest attempts below a judged attempt goes back to the
		// floor instead (latenessCheckEvery), and a failed attempt past where listingLookback would
		// have ended it that no sweep decided its delivery from is one the look-back missed
		// (segment.check). A cursor that names no check starts the day at this sweep, so the first
		// check comes a day after it.
		run.checked = cursor.Checked
		if run.checked.IsZero() {
			run.checked = now
		}
		head.bound = floor
		switch {
		case held.held():
			head.bound = later(held.At.Add(-cursorOverlap), now.Add(-retention))
			head.judged = held.Judged
		case cursor.Judged != nil:
			head.bound = later(cursor.Judged.DeliveredAt.Add(-listingLookback), floor)
			head.judged = cursor.Judged.ID
			if !now.Before(run.checked.Add(latenessCheckEvery)) {
				head.check = &lateCheck{end: segment{bound: head.bound, judged: head.judged}, judged: cursor.Judged.DeliveredAt}
				head.bound = floor
				run.checked = now
				run.report.LatenessCheck = true
			}
		}
		run.resume(held, head)
		if revision != 0 && !held.held() && floor.Before(now.Add(-Lookback)) {
			s.Logger.Warn("webhook redelivery sweep resuming after a gap", append(s.hookAttrs(), "cursor", cursor.At.Format(time.RFC3339), "since", floor.Format(time.RFC3339))...)
		}
	} else {
		// A sweep given a window reads that window first, then takes up where an earlier sweep
		// given a window stopped at its cap, down to that one's bound, which its own window may
		// have moved past.
		held, err := s.readProgress(sinceProgressKey)
		if err != nil {
			return Report{}, err
		}
		run.resume(held, head)
	}
	run.report.Since = head.bound
	if run.backlog != nil && run.backlog.bound.Before(head.bound) {
		run.report.Since = run.backlog.bound
	}
	read, recorded, err := s.readBackoff(ctx)
	if err != nil {
		return Report{}, err
	}
	// The back-fill runs ahead of the listing, so a sweep that dies part way through its listing
	// still leaves the records it indexed, and the listing decides each such record with its entry
	// in place.
	if run.continuous {
		filled, err := s.backfillIndex(now, opts.DryRun, olderBuild)
		if err != nil {
			return Report{}, err
		}
		if !filled {
			run.report.Complete = false
		}
	}
	// The deliveries the listing may not name are read before it, so the read that finds them
	// comes before the head's writes; decide reads each of their records again when it acts on it
	// after the head. Deciding reads (decide, openRedelivered), in the head, for each due delivery
	// and in the backlog: a write lost with its connection leaves the sweep incomplete when it is
	// the sweep's last decision, and otherwise the next read through the dropped connection fails
	// the sweep. A write lost before its request loses no request: a later sweep asks for the
	// delivery once, after a landed claim ends (claimDeadline). One lost after its request leaves
	// the claim standing, and the delivery may be asked for a second time once it ends
	// (outcomeNotRecorded). The running sweep reads the records the index says are due in its
	// window; a sweep given a window of its own reads every record of its hook, since an operator
	// asking what the sweep would do with a delivery must be answered for one not due for an hour
	// too. They are acted on after the head, which decides the newest deliveries first, less those
	// it decided.
	var unlisted []openRecord
	if run.continuous {
		unlisted, run.report.IndexEntries, err = s.openDue(floor, now, opts.DryRun)
	} else {
		unlisted, err = s.scanOpenRecords()
	}
	if err != nil {
		run.keepProgress()
		return run.report, err
	}
	if limited, err := run.read(head); limited || err != nil {
		run.keepProgress()
		return run.report, err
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
			run.keepProgress()
			return run.report, err
		}
	}
	if run.backlog != nil {
		if limited, err := run.read(*run.backlog); limited || err != nil {
			run.keepProgress()
			return run.report, err
		}
	}
	if recorded && !opts.DryRun {
		s.clearBackoff(ctx, read)
	}
	switch {
	case run.continuous && run.report.Complete && !opts.DryRun:
		s.writeCursor(now, run.judged, run.checked, cursorRevision)
		run.dropProgress()
	case !run.continuous && run.headAdvanced && len(run.progress.Owed) == 0:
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
		// The App's client found a limit recorded after this sweep's own read; GitHub was not asked.
		report.Complete, report.RateLimitedUntil = false, s.now().Add(limited.Wait)
	case isLimit:
		s.rateLimited(ctx, report, limited, dryRun)
	default:
		return false
	}
	return true
}

// rateLimited ends a sweep at a rate-limited answer. It strikes the sweep's backoff: the wait is
// GitHub's, and at least a minute doubled for each limit since a sweep last finished clear of one
// (up to 64 minutes), as GitHub asks of a request that keeps failing on a secondary limit. A dry
// run records nothing, and reports the limit it would have recorded.
func (s *Sweeper) rateLimited(ctx context.Context, report *Report, limited *githubapp.RateLimitError, dryRun bool) {
	next := ratelimit.Limit{Until: s.now().Add(max(limited.Wait, time.Minute)), Strikes: 1}
	if s.Limits != nil {
		strike := s.Limits.Strike
		if dryRun {
			strike = s.Limits.PreviewStrike
		}
		struck, err := strike(ctx, s.backoffScope(), limited.Wait)
		if err != nil {
			s.Logger.Error("webhook redelivery rate limit not recorded; the next sweep may ask GitHub before it passes", "until", next.Until.Format(time.RFC3339), "error", err)
		} else {
			next = struck
		}
	}
	report.Complete, report.RateLimitedUntil = false, next.Until
	s.Logger.Warn("webhook redelivery rate-limited by GitHub", append(s.hookAttrs(), "status", limited.Status, "until", next.Until.Format(time.RFC3339), "strikes", next.Strikes, "error", limited.Error())...)
}

// decide settles one delivery from its failed attempts (newest first), whether GitHub recorded an
// OK attempt for it, and its record, in this order: closed by an earlier sweep, held by another
// sweeper's claim, delivered, expired 72 hours after its first failed attempt, waiting for its
// next request, or asked for. requested reports that a redelivery request was made, accepted or
// not.
//
// A request is made under a claim: one compare-and-set write that marks the record in flight and
// changes nothing else, then the request, then one write over the claim's revision that records
// GitHub's answer and ends the claim. A record in flight is another sweeper's while the claim is
// younger than claimDeadline, and void after it, when the delivery is decided from the record as
// it was before the claim.
func (s *Sweeper) decide(ctx context.Context, guid string, attempts []githubapp.Delivery, delivered bool, now time.Time, dryRun bool) (Decision, bool, error) {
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
	// stored is the record as the bucket holds it, which a delivery that waits writes again with
	// only its newest decided attempt moved (record.Seen).
	stored := current
	if current.InFlight {
		if s.now().Before(current.claimEndsAt()) {
			decision.Outcome = ClaimedElsewhere
			if !dryRun {
				// A claim an older build wrote leaves the record naming no index entry, so the
				// entry its claim's end is owed is written here and no record is, which is the
				// rule the back-fill meeting the same claim follows (indexClaimEnd). The claim
				// is live by the clock read just above, so the entry is owed whatever another
				// clock would say.
				if err := s.indexClaimEnd(guid, current, now); err != nil {
					return decision, false, err
				}
			}
			return decision, false, nil
		}
		// The claimant died between its claim and its outcome write. The claim wrote nothing but
		// itself and Delivery, so this is the record the claimant decided to ask from, and the
		// delivery is decided, and asked for, again.
		current.InFlight, current.ClaimedAt = false, time.Time{}
	}
	// The record keeps the newest failed attempt a sweep decided the delivery from (record.Seen),
	// written with whatever this decision writes.
	seenMoved := attempts[0].ID > current.Seen
	if seenMoved {
		current.Seen = attempts[0].ID
	}
	requests := current.Attempts + current.Refusals
	first := firstDeliveredAt(current, attempts)
	if delivered {
		// GitHub's own test, whatever the failures and whatever a request's answer said: an
		// accepted request whose 202 was lost left a refusal here.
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
	if !now.Before(first.Add(retention)) {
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
			revision = indexed
			seenMoved = false
		}
	}
	if now.Before(current.NextAttemptAt) {
		decision.Outcome = Waiting
		if seenMoved && revision != 0 && !dryRun {
			stored.Seen = current.Seen
			if _, _, err := s.writeRecord(guid, &stored, revision, now); err != nil {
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
	// Another process may have recorded a limit since this sweep read them; nothing is sent under it.
	if err := s.limitHeld(ctx); err != nil {
		s.undoClaim(guid, current, claim, claimRevision, decision)
		decision.Outcome = RateLimited
		return decision, false, err
	}
	err = s.GitHub.Redeliver(ctx, newest.ID)
	var limited *githubapp.RateLimitError
	if errors.As(err, &limited) {
		// GitHub refused to take the request at all.
		s.undoClaim(guid, current, claim, claimRevision, decision)
		decision.Outcome = RateLimited
		return decision, true, err
	}
	answered := current
	answered.LastAttemptAt = claim.ClaimedAt
	// The next request is due nine tenths of the backoff after this request (duty.LeasePeriod), not
	// the whole of it, and not after the sweep began: a sweep paces its requests, up to five minutes
	// for its cap, and a due time taken from its start would already be past for its last requests,
	// which a sweep overlapping it would ask for again at once. The backoffs are whole numbers of
	// Interval - the first is one, so that a failed redelivery is asked for again at the next sweep
	// - and the running sweep waits more than nine tenths of an interval and at most one between
	// two sweeps (Run, duty.JitteredWithin), so k sweeps take more than nine tenths of k intervals
	// and the k-th sweep after one that asked at its start always finds a backoff of k intervals
	// passed. Due at the whole backoff, it would wait for the sweep after that one whenever the k
	// waits came to less than the backoff, which they nearly always do: the first retry about four
	// minutes on rather than two.
	answered.NextAttemptAt = claim.ClaimedAt.Add(duty.LeasePeriod(backoff(requests + 1)))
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
		// GitHub refused part of what the sweep was to do, which the running sweep's attempt
		// records (githubreads). A 404 above is GitHub saying it has no such delivery, which the
		// sweep takes as data and expires.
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
// write, that record is the zero record (readState), whose zero delivery leaves it not open.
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

type heldLimit struct{ until time.Time }

func (e *heldLimit) Error() string {
	return "GitHub rate-limited the App until " + e.until.Format(time.RFC3339)
}

// backoffScope is this sweeper's own backoff in the shared limits: redeliveryScope for the App
// hook, and that and the hook for any other, so one App's limit neither holds another App's sweep
// nor is cleared by its clean sweep.
func (s *Sweeper) backoffScope() string {
	if s.Hook == "" {
		return redeliveryScope
	}
	return redeliveryScope + "." + s.Hook
}

// appScope is the scope its App's own limit is held and recorded under (Sweeper.AppScope).
func (s *Sweeper) appScope() string {
	if s.AppScope == "" {
		return githubapp.AppScope
	}
	return s.AppScope
}

// limitHeld reads the shared limits right before a request to GitHub, since another sweep or
// process may have recorded one after this sweep started. It is a *heldLimit while the sweep's
// backoff, its App's limit or the primary App's limit is in force by the database's clock. The
// last holds a sweep under an App's own scope too: redeliver-webhooks run in Dispatch's own pod
// signs as the server's App, which GitHub limits as one App whatever scope the server recorded it
// under, and the cost when the App is another is only that job's delay. A request already sent
// when another process records a limit is not recalled.
func (s *Sweeper) limitHeld(ctx context.Context) error {
	if s.Limits == nil {
		return nil
	}
	limit, found, err := s.Limits.InForce(ctx, s.backoffScope(), s.appScope(), githubapp.AppScope)
	if err != nil {
		return err
	}
	if found {
		return &heldLimit{until: limit.Until}
	}
	return nil
}

func (s *Sweeper) readBackoff(ctx context.Context) (backoff ratelimit.Limit, recorded bool, err error) {
	if s.Limits == nil {
		return ratelimit.Limit{}, false, nil
	}
	return s.Limits.Get(ctx, s.backoffScope())
}

// clearBackoff forgets the backoff a sweep read once the sweep has finished clear of it, so the
// next limit starts again at one minute; a strike another sweep recorded meanwhile stands.
func (s *Sweeper) clearBackoff(ctx context.Context, backoff ratelimit.Limit) {
	if err := s.Limits.Clear(ctx, backoff); err != nil {
		s.Logger.Warn("webhook redelivery rate limit not cleared", "error", err)
	}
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
