// Package embedqueue durably retries the model service's embedding calls for Dispatch's meaning
// search, at the place the deployment configures. The write-time triggers enqueue pending text
// and its hash in the same transaction as the write and announce it on dispatch_embeddings.
// The scan loop follows the event outbox's claim-then-retry shape: a write never fails because
// the embedder did, since the model service is never called inside that transaction. Text with
// nothing to embed is settled without a vector or a model call.
//
// cmd/dispatch runs one queue and coverage pass per configured vector set (Deps.Set), after the
// process registers. The embeddings store uses embedder_active coordination: only processes
// configured for its active identity embed, drop vectors or reserve tokens there. Each set in
// embedding_set_rows fixes its identity, and every process configured with that set fills it.
// A queue's row claims keep different processes off each other's work without a lease.
//
// The coverage pass supplies issue rows no trigger saw. A set of embedding_set_rows has no
// identity-replacement step: recheckSetCoverage adds and repairs its issue rows at that set's
// text version, settles empty dead rows, and records issues_filled_at once none need repair.
// It records no issue inputs and reads no closing coverage report. Window rows belong to the
// block index, not this pass. The current queue's maintainSets builds missing indexes, marks
// unmarked sets' owners and drops unnamed sets at each recheck. reserveTokens documents the
// shared per-identity token buckets, including two sets on the same Azure deployment.
//
// RunCounts keeps both stores' coverage counts and runs vectorsets.Move after each fold in a
// process configured with a current and a next embedder. Its fold, fill and recount take turns
// under vectorsets.CountsLock rather than a process lease; counts.go defines their periods.
package embedqueue

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// WakeChannel is the Postgres notification channel embeddings_enqueue announces on each time it
// writes a row (migration 0151): the channel whose pglisten.Hub wake the server passes as
// Deps.Wake.
const WakeChannel = "dispatch_embeddings"

const (
	// retryInterval is the scan loop's pace, the period of the ticker it replaced: scans a wake
	// asks for start at least this far apart (duty.WokenLoop.MinGap), and a scan's own next due
	// time is never sooner than this after it ends, so no path scans more often than that ticker
	// did. A throttled batch waits this long plus its backoff before the next.
	retryInterval = 5 * time.Second
	// claimWindow is how long scanPending's claim keeps a row off every other scanner's list.
	// It is a plain UPDATE ... RETURNING, not a transaction held open across the embed call: this
	// package follows the event outbox's own rule (internal/dispatch/outbox: "an open cursor
	// holds its pooled connection until it closes, so publishing ... inside the loop would hold
	// one of the pool's four connections across all of it") - a lock held across a network call
	// is exactly what that rule exists to avoid. Advancing next_attempt_at instead costs one
	// short statement and lets the pollers of two envoy-dispatch processes (a rolling deploy runs
	// both) claim disjoint batches without either blocking on the other's embed call. Bisecting a
	// batch every one of whose rows fails can itself take minutes, so claimWindow alone is not
	// always enough; claimRenewal is what keeps that case's claim from lapsing mid-bisection; a
	// crashed claimer's rows become eligible again once it passes unrenewed, not stuck forever.
	claimWindow = 2 * time.Minute
	// batchPause separates one embed call from the next when neither is throttled: pending rows
	// arrive in bursts (a bulk import, a coverage pass adding everything no trigger saw), and
	// nothing upstream paces how fast this package reads them back out and calls the embedder -
	// without this, draining a large burst would fire batch after batch back to back, which is
	// how a well-behaved client still trips a provider's rate limit.
	batchPause = 200 * time.Millisecond
)

// Deps are the durable state and embedding dependencies for the queue.
type Deps struct {
	Store    *store.Store
	Embedder embed.Embedder
	// Set is the vector set the queue fills (vectorsets.Register): the embeddings store's, the zero
	// value, or a set of the new store. embedder_active and the identity steps it decides
	// (embedderActive, runIdentitySteps) are the embeddings store's alone, since a set of the new
	// store fixes its identity, so a queue of such a set never writes embedder_active, empties no
	// vector and admits no dead row again. Every statement of the queue and of the coverage pass
	// reads and writes the set's rows: embeddings, in main's words, for the embeddings store's set,
	// and embedding_set_rows under the set's id, a literal, for a set of the new store (each
	// statement's function of the set, such as scanPendingStatement). A row of a set of the new
	// store records no identity, so where main's statement records the embedder's identity (model,
	// dead_model) the set's compares it with the set's own (setIdentityIs), and a queue whose
	// embedder is of another identity changes no row of the set.
	Set vectorsets.Set
	// Sets is every vector set this process registered (vectorsets.Register), Set among them. The
	// coverage loop of the queue of the process's current set keeps every set at each recheck
	// (maintainSets): it builds the indexes a set lacks, marks the owners of a set not yet marked,
	// and drops each set no process names, this process's own sets being named by it. Nil keeps
	// nothing, as for a test of one set's queue alone.
	Sets *vectorsets.Sets
	// Wake is signalled when a write may have left a row pending: in the server, the shared
	// pglisten.Hub's wake on dispatch_embeddings, which embeddings_enqueue notifies each time it
	// writes a row (0151) and which the hub also signals after every successful LISTEN, so a row
	// written while the listener had no connection is scanned once it has one again. Run's scan
	// loop does not wait for it to start: it scans at start whatever the listener's state. Nil
	// leaves the loop with its start, its own due times and the coverage pass's rows.
	Wake <-chan struct{}
	// Clock is the time the queue's own timers, waits and stamps run on: the scan loop's one
	// timer and its gap (duty.WokenLoop.Clock), the floor a scan pass holds its due time to
	// (scanPass), the pauses between batches and after a throttle (scan), the pace's limiter and its
	// wait (Paced) and a reservation's wait on the shared token budget (waitOutDebt), each Embed
	// call's bound (embed.Bounded), a claim's age (claimRenewal), the moment a failed row's retry
	// is counted from (retryRows), and the coverage loop's wait for its next identity recheck
	// (runCoverage).
	// clock.Real() when nil; a test sets a clocktest.Fake, whose timers fire only where the test
	// moves it. No deployment sets it. The times the database stamps itself - a claim's
	// next_attempt_at, pending_since, embedded_at - are its own clock's, which no fake reaches,
	// and it judges every next_attempt_at, retryRows' too, against its own now(). The bound on a
	// coverage transaction's rollback (coverageRollbackTimeout) stays on the wall clock.
	Clock clock.Clock
	// proven records that an Embed call this process's queue made has succeeded (embedDocuments
	// records it), which is what lets Cover act on rows another identity left with no canary of
	// its own, and what wakes Run's coverage loop to run the identity steps a pass skipped. Run
	// gives its two loops one between them, since each holds a copy of Deps; it is nil for a
	// caller that builds Deps itself (a test calling ProcessBatch or Cover directly), which then
	// records nothing, so each such Cover proves the embedder with its own canary.
	proven *proof
	// enqueued is signalled, without blocking, each time Cover changes rows: it writes embeddings
	// itself rather than through embeddings_enqueue, so no notification announces what it makes
	// pending, and Run's scan loop wakes on this instead. Run makes it (a buffer of one) unless a
	// test of this package has, to signal the scan loop itself and read whether a signal is still
	// waiting there. Nil for a caller that builds Deps itself.
	enqueued chan struct{}
	// idle and coverageParked are the two ends of Run's work, for a test that must know the
	// process has finished all of it: idle is called whenever the scan loop waits with nothing
	// owed and nothing due (duty.WokenLoop.Idle), and coverageParked each time the coverage loop
	// settles into its wait after a pass that succeeded (reportParked). The coverage loop is not
	// a thing that ends - it rechecks the identity for as long as the process runs - so what a
	// test can wait for is the loop parked, not the loop returned. Nil in production and for a
	// caller that builds Deps itself; a test of this package sets them.
	idle           func()
	coverageParked func(awaitingAnswer bool)
	// scanWaiting, when set, is told each time Run's scan loop is about to wait
	// (duty.WokenLoop.Waiting): at is the moment the loop's one timer is armed for, with ok true,
	// or the zero time with ok false when the loop rests with nothing owed and nothing due. A test
	// of this package reads through it where the scan loop's timer stands. Nil in production and
	// for a caller that builds Deps itself.
	scanWaiting func(at time.Time, ok bool)
	// pace is the pace every Embed call this queue makes waits on (embedDocuments), which Paced
	// sets and cmd/dispatch asks for: the wait renews the claim on the rows the call carries, and a
	// canary that meets an outage backs the pace off (confirmSoloFailure). It is a field of its own
	// rather than found by Embedder's type, so no wrapper of the embedder turns either off. Nil for
	// an embedder no pace holds back (a test's fake, or a caller that builds Deps itself).
	pace *embed.RateLimitedEmbedder
}

// clock is the time Deps' timers, waits and stamps run on: Clock, or clock.Real() when it is nil.
func (d Deps) clock() clock.Clock {
	if d.Clock == nil {
		return clock.Real()
	}
	return d.Clock
}

// Paced returns d with its embedder paced: d keeps an embed.RateLimitedEmbedder around Embedder,
// each of whose calls the queue bounds at callBound (embed.Bounded), as its pace (Deps.pace),
// which every Embed call the queue makes goes through (embedDocuments). The bound, the pace's
// limiter and the pace's wait run on d's clock (Deps.Clock) as Paced finds it, so a test sets
// Clock before it calls Paced. Embedder stays as given: the queue reads only its Identity and
// Limits, which the pace answers the same. A wrapper of the embedder (metrics, tracing) goes in
// Embedder before Paced, so it sits inside the pace and sees every call. A nil Embedder stays nil,
// so Run still starts nothing for it.
func (d Deps) Paced() Deps {
	if d.Embedder != nil {
		d.pace = embed.NewRateLimitedEmbedder(embed.Bounded(d.Embedder, callBound, d.clock()), d.clock())
	}
	return d
}

// proof is a record, set once, that an Embed call this process's queue made has succeeded.
type proof struct {
	once sync.Once
	done chan struct{}
}

func newProof() *proof {
	return &proof{done: make(chan struct{})}
}

func (p *proof) record() {
	if p != nil {
		p.once.Do(func() { close(p.done) })
	}
}

// answered is closed once the embedder has answered; a nil proof's channel is nil, never ready.
func (p *proof) answered() <-chan struct{} {
	if p == nil {
		return nil
	}
	return p.done
}

// embedDocuments embeds texts as documents with the configured embedder and, when the call
// succeeds, records that the embedder works (Deps.proven). Every Embed call this package makes
// goes through it, the canaries' included, and each ends at callBound (embed.Bounded). With a pace
// (Deps.pace, which cmd/dispatch sets through Paced) the call waits on it first, at its slowest
// retry.MaxDelay (5 minutes), longer than claimWindow, so that wait renews renewal's claim as a
// reservation's wait does (waitOutDebt): unrenewed, the claim would lapse mid-wait, and another
// process's scan would claim the rows and embed them again. The wait is the pace's in full, so the
// pace holds. Right before the call goes out - before the pace when it has no wait, and at the
// end of the wait when it has one - the claim is renewed if it is due, or if the call, run to
// callBound, could otherwise end with it too old (renew, needing callBound plus callSlack). A nil
// renewal (a call that holds no claim) waits without renewing. The pace's limiter, its wait and
// the call's bound run on the queue's clock (Deps.Clock).
func (d Deps) embedDocuments(ctx context.Context, texts []string, renewal *claimRenewal) ([][]float32, error) {
	var vectors [][]float32
	var err error
	renewal.renew(ctx, callBound+callSlack)
	if d.pace != nil {
		vectors, err = d.pace.EmbedAfter(ctx, texts, embed.InputDocument, func(ctx context.Context, wait time.Duration) error {
			waitOutDebt(ctx, d.clock(), wait, renewal)
			renewal.renew(ctx, callBound+callSlack)
			return ctx.Err()
		})
	} else {
		vectors, err = embed.Bounded(d.Embedder, callBound, d.clock()).Embed(ctx, texts, embed.InputDocument)
	}
	if err == nil {
		d.proven.record()
	}
	return vectors, err
}

// embedderProven reports whether an Embed call this process's queue made has succeeded.
func (d Deps) embedderProven() bool {
	select {
	case <-d.proven.answered():
		return true
	default:
		return false
	}
}

// signalEnqueued wakes Run's scan loop, for rows Cover just made pending or a signal on deps.Wake
// (relayWakes), without blocking: one signal waiting in the buffer already earns the scan.
func (d Deps) signalEnqueued() {
	if d.enqueued == nil {
		return
	}
	select {
	case d.enqueued <- struct{}{}:
	default:
	}
}

// Run drains pending embeddings at startup and then whenever something may have left a row
// pending - deps.Wake, a row Cover wrote, or the due time of a row already pending (a failed row's
// retry, another process's claim lapsing) - and beside that loop runs the coverage pass (Cover)
// once at startup, so content no trigger saw is embedded with no person-run step (runCoverage
// says when it runs the identity steps again). With nothing pending and nothing changing, the
// scan loop holds no timer and makes no statement. The pass runs on its own goroutine: one over a
// large database takes a while, and the scan loop keeps draining what the pass has already added
// meanwhile. Each loop gets a connection mark of its own (store.ForConcurrentRead): the pool
// refuses a caller a second connection while its mark says it holds one, so loops sharing one
// mark would refuse each other whenever the other had a cursor open. It returns once ctx is
// cancelled and both loops have stopped. Both loops share one record of whether the embedder has
// answered yet (Deps.proven): a batch the scan loop embeds proves it for the pass. Run does
// nothing when deps.Embedder is nil: Dispatch with no place configured, or one that could not be
// built at boot, never starts either loop, and the next boot with an embedder covers everything
// left behind.
//
// The scan loop takes no lease: scanPending's claim (for update skip locked, then next_attempt_at
// pushed out by claimWindow) already keeps two processes' scans off each other's rows. Its one
// timer and its gaps run on the queue's clock (Deps.Clock).
func Run(ctx context.Context, deps Deps) {
	if deps.Embedder == nil {
		return
	}
	deps.proven = newProof()
	wake := deps.enqueued
	if wake == nil {
		wake = make(chan struct{}, 1)
		deps.enqueued = wake
	}
	coverageCtx, err := store.ForConcurrentRead(ctx)
	if err != nil {
		slog.Error("dispatch embedqueue: not started: the caller holds a pooled connection", "error", err)
		return
	}
	scanCtx, err := store.ForConcurrentRead(ctx)
	if err != nil {
		slog.Error("dispatch embedqueue: not started: the caller holds a pooled connection", "error", err)
		return
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { runCoverage(coverageCtx, deps) })
	if deps.Wake != nil {
		wg.Go(func() { relayWakes(ctx, deps) })
	}
	duty.RunWoken(scanCtx, duty.WokenLoop{
		Wake:    wake,
		MinGap:  retryInterval,
		Clock:   deps.clock(),
		Waiting: deps.scanWaiting,
		Pass:    func(ctx context.Context) time.Time { return scanPass(ctx, deps) },
		Idle:    deps.idle,
	})
}

// relayWakes copies each signal on deps.Wake into deps.enqueued (Deps.signalEnqueued), the one
// channel the scan loop waits on, so a notification and a row Cover wrote wake it alike; a signal
// already waiting there absorbs the next.
func relayWakes(ctx context.Context, deps Deps) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-deps.Wake:
			deps.signalEnqueued()
		}
	}
}

// nextPendingDue reads when the earliest pending row falls due, through embeddings_pending's
// leading next_attempt_at (0072): a failed row's retry, or another process's claim that lapses
// unrenewed. Null when nothing is pending.
const nextPendingDue = `
	select min(next_attempt_at) from embeddings
	where embedded_hash is distinct from content_hash and not dead`

// nextPendingDueStatement is nextPendingDue over set's rows: main's statement for the embeddings
// store's set, and for a set of the new store the same read of its rows of embedding_set_rows,
// through embedding_set_rows_pending's leading set_id and next_attempt_at.
func nextPendingDueStatement(set vectorsets.Set) string {
	if set.Store == vectorsets.EmbeddingsStore {
		return nextPendingDue
	}
	return `
	select min(next_attempt_at) from embedding_set_rows
	where set_id = ` + setID(set) + ` and embedded_hash is distinct from content_hash and not dead`
}

// setID is set's id as every statement over embedding_set_rows names it: a literal, as the
// planner proves a partial index's predicate from literals alone (vectorsets.IndexStatements).
func setID(set vectorsets.Set) string {
	return strconv.FormatInt(set.ID, 10)
}

// setIdentityIs renders the test that the parameter param, the embedder's identity, is set's own
// identity, written as a literal. main's statements over embeddings bind that identity to record
// it (model, dead_model); a row of embedding_set_rows records none, since its set fixes it, so the
// set's statement binds the same parameter and compares it instead: the parameter stays typed, the
// two stores' statements take the same arguments, and an embedder of another identity changes no
// row of the set.
func setIdentityIs(set vectorsets.Set, param string) string {
	return param + "::text = " + store.QuoteLiteral(set.Identity)
}

// scanPass is the scan loop's pass: it drains what is eligible now (scan), then returns when the
// earliest row still pending falls due, and the zero time when none is, so an idle queue holds no
// timer. The due time is never sooner than retryInterval from now on the queue's clock
// (Deps.Clock): a row that stays eligible (a blocked batch's, or one another process's scan held
// under skip locked) would otherwise be scanned again at once, and a retry due sooner than that
// waited for the old ticker's next tick too. A failed read retries after retryInterval, as the
// ticker would have.
func scanPass(ctx context.Context, deps Deps) time.Time {
	scan(ctx, deps)
	floor := deps.clock().Now().Add(retryInterval)
	var due *time.Time
	if err := deps.Store.Pool.QueryRow(ctx, nextPendingDueStatement(deps.Set)).Scan(&due); err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch embedqueue: read when the next pending embedding is due", "error", err)
		}
		return floor
	}
	if due == nil {
		return time.Time{}
	}
	if due.Before(floor) {
		return floor
	}
	return *due
}

// scan drains what is immediately eligible right now: batch after batch while each comes back
// full, so a burst (a bulk import, a coverage pass) is drained at batchPause's pace rather than a
// batch per scan. While the model service is throttling it backs off the whole batch cadence (not
// just the rows it just saw) by retryInterval plus batchBackoff's wait before each next batch,
// inside the scan, so wakes arriving meanwhile cannot hurry the next call to a provider that has
// already said to slow down. Each pause runs on the queue's clock (Deps.Clock) and ends early once
// ctx ends: a cancelled Run should stop promptly, not finish out its pacing delay.
func scan(ctx context.Context, deps Deps) {
	throttledBackoff := batchBackoff(rand.Int64N)
	consecutiveThrottles := 0
	for {
		succeeded, failed, blocked, throttled, err := ProcessBatch(ctx, deps)
		if err != nil {
			slog.Error("dispatch embedqueue: scan", "error", err)
			return
		}
		if throttled {
			consecutiveThrottles++
			if deps.clock().Sleep(ctx, retryInterval+throttledBackoff.Wait(consecutiveThrottles)) != nil {
				return
			}
			continue
		}
		consecutiveThrottles = 0
		if succeeded+failed < deps.Embedder.Limits().MaxBatchTexts || blocked {
			return
		}
		if deps.clock().Sleep(ctx, batchPause) != nil {
			return
		}
	}
}

// batchBackoff is the schedule of the whole-batch-cadence pause after consecutive throttled
// batches, read by attempt: the nth throttle in a row waits Wait(n). Its ceilings are retry.Delay's,
// retry.BaseDelay doubling to retry.MaxDelay, the schedule individual rows retry on, so a
// throttle episode backs the batch cadence off as fast and as far as a failing row's retries; to
// each it adds a draw of up to half of it again (both ends included), so many callers backing off
// from the same throttle event do not all retry in lockstep, at the cost of at most half a wait
// more. draw is that draw's source, rand.Int64N in production (scan); a test hands in a stub.
func batchBackoff(draw func(n int64) int64) retry.Backoff {
	return retry.Backoff{Base: retry.BaseDelay, Cap: retry.MaxDelay, Jitter: retry.AddUpToCeilingOver(2, draw)}
}

type pendingRow struct {
	kind, id, text, contentHash string
	attempts, confirmedFailures int
}

// ProcessBatch embeds up to one embedder batch of pending rows and reports how many of them it
// actually committed (succeeded) versus sent back for retry (failed) - not the same as how many
// it read, which outbox-style callers used to conflate with "done" - whether the batch is
// blocked (a row whose retry could not be scheduled stays eligible immediately, so a caller that
// looped on a blocked batch would otherwise select the same stuck row forever), and whether the
// whole batch failed because the model service is throttling (embed.IsThrottled) rather than
// because of anything about the rows themselves - its caller (scan) uses that to back off its own
// cadence rather than hammering a provider that has already said to slow down. A row whose text
// has nothing to embed, which scanPending settles with no vector and no model call, counts as
// committed: it is done, so a full batch of them keeps scan draining. Every poller drives the
// queue through this one function; scanPending's claim is what lets the pollers of two
// envoy-dispatch processes run safely at once, each claiming a different set of pending rows
// rather than racing to embed the same ones twice. A process whose embedder's identity is not
// the active one (embedderActive) claims, settles, embeds and reserves nothing, and reports
// nothing done: the rows are the active identity's process's to embed, and a vector this one made
// would be another identity's, which that process's coverage pass drops.
//
// A throttled whole-batch failure never counts toward any row's dead-letter threshold, however
// many times it recurs: it is infrastructure (the provider is rate-limiting this account), never
// evidence about a specific row's content - every row in the batch is retried as a whole, not
// dead-lettered. A non-throttled whole-batch failure of two or more rows is different: something
// about this batch's own content *might* have broken the request (a text the API refuses
// outright, say), and handleGroupFailure isolates which row(s) via bisectSplit, splitting the
// batch and re-embedding each half, recursively. A failure isolated down to a single row is
// decided by confirmSoloFailure: a fixed, known-good embedCanary probe sent after that row's own
// failed call, through the same token budget and pace. Canary success proves the service,
// credentials and model were all working when the canary was answered, so the row's own failure is
// confirmed permanent (dead-lettered once confirmed often enough with no success between; a canary
// that goes out after the service recovered from the outage the row met confirms that good row
// once, as confirmSoloFailure says); canary failure - including a throttle - means the condition is
// systemic, not this row's fault, and the row goes back to retry instead. This confirmation is
// local to the one row and its own canary call: it never depends on any other row in the batch,
// so a batch that was already exactly one row with no siblings at all is confirmed and
// dead-lettered exactly the same way as one isolated down to size one by bisection. A context
// cancellation - this call's own ctx ending mid-request, including embed.RateLimitedEmbedder's
// own pacing wait ending early - is never evidence about any row either, whatever error text
// came back: handleGroupFailure checks for it before confirmSoloFailure or bisectSplit ever run,
// and retries the whole group instead. An outage that is no throttle (embed.IsOutage: Azure's
// 408, or a 5xx but its 503, Bedrock's outage codes, or a call that ran out of time while this
// call's ctx was live) is a non-throttled failure like any other here: it may be one text the
// service fails on every time, which the canary confirms, or the service failing, whose canary
// fails too, so nothing is counted against any row while it lasts (at its end, see
// confirmSoloFailure).
func ProcessBatch(ctx context.Context, deps Deps) (succeeded, failed int, blocked, throttled bool, err error) {
	if active, _, err := deps.embedderActive(ctx); err != nil || !active {
		return 0, 0, false, false, err
	}
	// claimed is read on the queue's clock (Deps.Clock), on which the renewal reads the claim's
	// age, before the scan's statement claims the rows (newClaimRenewal).
	claimed := deps.clock().Now()
	rows, settled, err := scanPending(ctx, deps)
	if err != nil {
		return 0, 0, false, false, err
	}
	if len(rows) == 0 {
		return settled, 0, false, false, nil
	}
	if ctx.Err() != nil {
		blocked = retryRows(ctx, deps, rows, false)
		return settled, len(rows), blocked, false, nil
	}
	// renewal is created before this call's very first reservation, not only once bisection is
	// known to be needed: a single reservation for a full batch of maximum-length documents can
	// itself wait close to claimWindow (chunkForBudget's and reserveTokens' own doc comments), so
	// a renewer must be in scope for every embed attempt this call makes.
	renewal := newClaimRenewal(deps, rows, claimed)
	result := embedRows(ctx, deps, rows, renewal)
	if result.err != nil {
		return 0, 0, false, false, result.err
	}
	if len(result.permanent) > 0 {
		blocked = retryRows(ctx, deps, result.permanent, true)
	}
	if len(result.retry) > 0 {
		unwritten := retryRows(ctx, deps, result.retry, false)
		if !unwritten {
			for _, group := range result.throttledGroups {
				warnThrottledGroup(group)
			}
		}
		blocked = unwritten || blocked
	}
	return settled + result.succeeded, len(rows) - result.succeeded, blocked, result.throttled, nil
}

// bisectResult is embedRows' own report (and handleGroupFailure's, and bisectSplit's): every row
// given to one of them ends up in exactly one of succeeded (committed), permanent (a solo row's
// own non-throttled failure confirmed by a successful embedCanary probe sent after it
// (confirmSoloFailure): proof the service was working when the canary was answered, so the failure
// is taken as this row's own content), or retry (not confirmed - a throttle, a cancellation, a
// multi-row group not yet split down to one, or a solo failure whose own canary probe also failed,
// which is never evidence about this row and means the whole subtree backs off instead).
// throttledGroups are the groups of retry the model service throttled, each with its error, whose
// WARN ProcessBatch writes once their retry is written (warnThrottledGroup). err is a genuine
// infrastructure failure (commitEmbeddings' own), never a reason to call any row permanent.
type bisectResult struct {
	succeeded       int
	permanent       []pendingRow
	retry           []pendingRow
	throttled       bool
	throttledGroups []throttledGroup
	err             error
}

// throttledGroup is a group of rows whose one Embed call the model service throttled, with the
// throttle's error (handleGroupFailure).
type throttledGroup struct {
	rows []pendingRow
	err  error
}

// embedRows embeds and commits rows group by group (chunkForBudget splits rows so no single
// reservation ever exceeds the embedder's BackgroundTokensPerMinute and no Embed call carries
// more than its MaxBatchBytes, so a call of dense text finishes inside callBound instead of
// running out of time and being bisected), committing each group's vectors to the database as soon
// as that group's own Embed call succeeds: a later group's failure never re-embeds an earlier
// group's already-committed rows, and a group that itself fails non-throttled is handed to
// handleGroupFailure, which isolates it without ever re-embedding that exact group again. The
// returned bisectResult accumulates every group's own outcome across the whole call. A genuine
// infrastructure error (commitEmbeddings' own) stops the loop immediately and propagates as-is,
// abandoning whatever groups were not yet attempted - ProcessBatch and bisectSplit both treat it as
// a hard failure, never a reason to retry row by row.
func embedRows(ctx context.Context, deps Deps, rows []pendingRow, renewal *claimRenewal) bisectResult {
	var result bisectResult
	limits := deps.Embedder.Limits()
	for _, group := range chunkForBudget(rows, limits) {
		if ctx.Err() != nil {
			result.retry = append(result.retry, group.rows...)
			continue
		}
		texts := make([]string, len(group.rows))
		for i, row := range group.rows {
			texts[i] = row.text
		}
		reserveTokens(ctx, deps, deps.Embedder.Identity(), group.tokens, limits.BackgroundTokensPerMinute, renewal)
		vectors, err := deps.embedDocuments(ctx, texts, renewal)
		if err != nil {
			groupResult := handleGroupFailure(ctx, deps, group.rows, err, renewal)
			if groupResult.err != nil {
				return groupResult
			}
			result.succeeded += groupResult.succeeded
			result.permanent = append(result.permanent, groupResult.permanent...)
			result.retry = append(result.retry, groupResult.retry...)
			result.throttled = result.throttled || groupResult.throttled
			result.throttledGroups = append(result.throttledGroups, groupResult.throttledGroups...)
			continue
		}
		committed, permanent, cErr := commitEmbeddings(ctx, deps, group.rows, vectors)
		if cErr != nil {
			return bisectResult{err: cErr}
		}
		result.succeeded += committed
		result.permanent = append(result.permanent, permanent...)
		renewal.resolve(excludingRows(group.rows, permanent))
	}
	return result
}

// handleGroupFailure decides what a group whose own embed call already failed with err needs,
// without ever re-embedding that exact group: a throttled failure, or a context cancelled while
// the call was in flight (embed.RateLimitedEmbedder's own pacing wait, between this package's
// calls, returns ctx.Err() exactly this way), retries the whole group - neither is
// evidence about any row's content, and isolating "which row triggered it" would be meaningless
// (and would cost far more calls against a provider that has already said to slow down). A single
// row goes to confirmSoloFailure. More than one row splits via bisectSplit, which re-embeds only
// the two halves, never the group that already failed. A throttled group is reported in
// throttledGroups too, so ProcessBatch can name it in a WARN once its retry is written.
func handleGroupFailure(ctx context.Context, deps Deps, group []pendingRow, err error, renewal *claimRenewal) bisectResult {
	if embed.IsThrottled(err) {
		return bisectResult{retry: group, throttled: true, throttledGroups: []throttledGroup{{rows: group, err: err}}}
	}
	if ctx.Err() != nil {
		return bisectResult{retry: group}
	}
	if len(group) == 1 {
		return confirmSoloFailure(ctx, deps, group, err, renewal)
	}
	return bisectSplit(ctx, deps, group, renewal)
}

// warnThrottledGroup writes the WARN for a group the model service throttled, which ProcessBatch
// calls once the group's retry is written, so a retry write that failed names no retry: how many
// rows the group holds, its first row, the attempt that row's retry reaches and how long after the
// write it falls due (nextAttempt, as retryRows wrote them), never a text. A group is handled once
// per ProcessBatch, and each one advances its rows' attempt counts, so the line comes once per
// group and attempt count.
func warnThrottledGroup(group throttledGroup) {
	first := group.rows[0]
	attempt, delay := nextAttempt(first)
	slog.Warn("dispatch embedqueue: the model service throttled a group; it is retried whole, counted against no row",
		"rows", len(group.rows), "kind", first.kind, "id", first.id, "attempt", attempt, "retryIn", delay, "error", group.err)
}

// bisectSplit isolates which row(s) in rows actually broke a non-throttled embed failure
// (handleGroupFailure calls it once a group fails and holds more than one row): split rows in
// half and embed each half independently via embedRows, recursively - a half that embeds cleanly
// commits; a half that still fails non-throttled and holds more than one row is split again by
// embedRows calling handleGroupFailure calling this function again; a half that fails down to one
// row is decided by confirmSoloFailure's own canary probe, run fresh for that one row - never by
// reasoning about any other row's own result.
func bisectSplit(ctx context.Context, deps Deps, rows []pendingRow, renewal *claimRenewal) bisectResult {
	mid := len(rows) / 2
	left := embedRows(ctx, deps, rows[:mid], renewal)
	if left.err != nil {
		return left
	}
	right := embedRows(ctx, deps, rows[mid:], renewal)
	if right.err != nil {
		return right
	}
	return mergeBisectResults(left, right)
}

// mergeBisectResults combines left's and right's reports into one. mergeRows copies each side
// into a freshly allocated slice rather than appending onto one of them in place: rows[:mid] and
// rows[mid:] share rows' own backing array, so a bisectResult built straight from one of those
// slices (handleGroupFailure's throttled/cancelled returns, and confirmSoloFailure's own) still
// aliases it, and appending onto one with spare capacity - exactly what rows[:mid] has when mid
// < len(rows) - would silently overwrite whatever row happens to sit at the index append writes
// to next, which is never guaranteed to be one of the rows actually being merged. A side with
// nothing to contribute is returned as-is instead, which copies nothing and is still safe: only
// appending onto a slice risks writing past what it reports, and an empty side is never appended
// to.
func mergeRows(a, b []pendingRow) []pendingRow {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	merged := make([]pendingRow, 0, len(a)+len(b))
	merged = append(merged, a...)
	merged = append(merged, b...)
	return merged
}

func mergeBisectResults(left, right bisectResult) bisectResult {
	return bisectResult{
		succeeded:       left.succeeded + right.succeeded,
		permanent:       mergeRows(left.permanent, right.permanent),
		retry:           mergeRows(left.retry, right.retry),
		throttled:       left.throttled || right.throttled,
		throttledGroups: slices.Concat(left.throttledGroups, right.throttledGroups),
	}
}

// budgetedGroup is one chunkForBudget group paired with the token total already computed to
// decide its boundary, so embedRows' own reservation reuses it instead of calling
// embed.EstimateTokens a second time over the same rows.
type budgetedGroup struct {
	rows   []pendingRow
	tokens int
}

// chunkForBudget splits rows, in original order, into groups each of which is one Embed call,
// closing a group before the row that would take it past either of the embedder's limits: its
// estimated tokens (embed.EstimateTokens) past BackgroundTokensPerMinute, so reserveTokens never
// has to reserve more than one minute's worth of budget for a single group, or its bytes
// (embed.BoundedBytes) past MaxBatchBytes when that is set, so every background call finishes
// inside callBound (azureMaxBatchBytes' and bedrockMaxBatchBytes' comments). Each row is in
// exactly one group. A row that alone meets or passes either limit - a MaxInputRunes-length
// document under a small quota, say - still gets a group of its own rather than being split
// further: both counts already truncate at MaxInputRunes, so even that worst case is a known,
// bounded size (at most 128,000 bytes, under either place's 320,000), and one row is the smallest
// unit this package ever embeds. Each group's tokens field is the sum of its own rows' estimates,
// computed here once and carried forward rather than re-estimated from the group's joined texts
// later.
func chunkForBudget(rows []pendingRow, limits embed.Limits) []budgetedGroup {
	if len(rows) == 0 {
		return nil
	}
	groups := make([]budgetedGroup, 0, 1)
	start, tokens, size := 0, 0, 0
	for i, row := range rows {
		rowTokens := embed.EstimateTokens([]string{row.text})
		rowBytes := embed.BoundedBytes(row.text)
		overTokens := tokens+rowTokens > limits.BackgroundTokensPerMinute
		overBytes := limits.MaxBatchBytes > 0 && size+rowBytes > limits.MaxBatchBytes
		if i > start && (overTokens || overBytes) {
			groups = append(groups, budgetedGroup{rows: rows[start:i], tokens: tokens})
			start, tokens, size = i, 0, 0
		}
		tokens += rowTokens
		size += rowBytes
	}
	return append(groups, budgetedGroup{rows: rows[start:], tokens: tokens})
}

// nothingToEmbed renders, over the text expression expr, the one SQL test for a text with nothing
// to embed: no character but white space, the empty string included. Such a text matches nothing
// by meaning, so it needs no vector, and a model service may refuse it outright (Azure AI
// Foundry's deployment answers HTTP 500 to an empty input, which bisection would confirm as the
// row's own failure and dead-letter). The queue settles its row with no model call
// (scanPending, settleDeadNothingToEmbed), and the coverage pass (issueItems) and the report
// (somethingToEmbed, its negation) leave the item out.
func nothingToEmbed(expr string) string {
	return "(" + expr + " !~ " + somethingToEmbedPattern + ")"
}

// somethingToEmbed renders nothingToEmbed's negation over expr: a text holding a character other
// than white space, an item the coverage report counts. It is written as `~` rather than as `not`
// nothingToEmbed, and with no parentheses (`~` binds tighter than and, or and not), because the
// report repeats it inside the predicates of the two indexes it reads the window kinds from
// (windowEmbedded, windowUnembedded) in the very words their migrations wrote, and in its test of
// an issue's text.
func somethingToEmbed(expr string) string {
	return expr + " ~ " + somethingToEmbedPattern
}

// somethingToEmbedPattern is the one pattern nothingToEmbed and somethingToEmbed test a text
// against: a character that is not white space.
const somethingToEmbedPattern = `'[^[:space:]]'`

// settledNothingToEmbed is the SET clause that settles a row whose text has nothing to embed, as
// commitEmbeddings would commit it but with no vector: embedded at its current text
// (embedded_hash = content_hash, so no scan selects it again) by the configured identity (the
// parameter identity names), with a committed row's retry state, and alive. A later text with
// something to embed changes content_hash, and the row is pending again like any other.
func settledNothingToEmbed(identity string) string {
	return `embedding = null, embedded_hash = e.content_hash, model = ` + identity + `::text, embedded_at = now(),
		attempt_count = 0, confirmed_failures = 0, dead = false, dead_model = null, next_attempt_at = now()`
}

// settledSetRowNothingToEmbed is settledNothingToEmbed for a row of embedding_set_rows, which
// records no identity: its set fixes it.
const settledSetRowNothingToEmbed = `embedding = null, embedded_hash = e.content_hash, embedded_at = now(),
		attempt_count = 0, confirmed_failures = 0, dead = false, next_attempt_at = now()`

// scanPendingStatement is scanPending's statement over set's rows, which takes the batch's size as
// $1, claimWindow as $2 and the embedder's identity as $3: main's for the embeddings store's set,
// whose settle records the identity, and for a set of the new store the same claim and settle of
// its rows of embedding_set_rows, read through embedding_set_rows_pending, whose settle records
// none and which claims nothing for an embedder of another identity (setIdentityIs).
func scanPendingStatement(set vectorsets.Set) string {
	if set.Store != vectorsets.EmbeddingsStore {
		id := setID(set)
		return `
		with head as (
			select kind, id, ` + nothingToEmbed("text_snapshot") + ` as nothing from embedding_set_rows
			where set_id = ` + id + `
			  and embedded_hash is distinct from content_hash
			  and next_attempt_at <= now()
			  and not dead
			  and ` + setIdentityIs(set, "$3") + `
			order by next_attempt_at, kind, id
			limit $1
			for update skip locked
		),
		settled as (
			update embedding_set_rows e set ` + settledSetRowNothingToEmbed + `
			from head where head.nothing and e.set_id = ` + id + ` and e.kind = head.kind and e.id = head.id
			returning e.kind, e.id
		),
		claimed as (
			update embedding_set_rows e set next_attempt_at = now() + $2
			from head where not head.nothing and e.set_id = ` + id + ` and e.kind = head.kind and e.id = head.id
			returning e.kind, e.id, e.text_snapshot, e.content_hash, e.attempt_count, e.confirmed_failures
		)
		select false, kind, id, text_snapshot, content_hash, attempt_count, confirmed_failures from claimed
		union all
		select true, kind, id, '', '', 0, 0 from settled`
	}
	return `
		with head as (
			select kind, id, ` + nothingToEmbed("text_snapshot") + ` as nothing from embeddings
			where embedded_hash is distinct from content_hash
			  and next_attempt_at <= now()
			  and not dead
			order by next_attempt_at, kind, id
			limit $1
			for update skip locked
		),
		settled as (
			update embeddings e set ` + settledNothingToEmbed("$3") + `
			from head where head.nothing and e.kind = head.kind and e.id = head.id
			returning e.kind, e.id
		),
		claimed as (
			update embeddings e set next_attempt_at = now() + $2
			from head where not head.nothing and e.kind = head.kind and e.id = head.id
			returning e.kind, e.id, e.text_snapshot, e.content_hash, e.attempt_count, e.confirmed_failures
		)
		select false, kind, id, text_snapshot, content_hash, attempt_count, confirmed_failures from claimed
		union all
		select true, kind, id, '', '', 0, 0 from settled
	`
}

// scanPending claims at most one embedder batch (Limits().MaxBatchTexts) of pending rows,
// oldest-eligible first, atomically advancing their next_attempt_at by claimWindow so a
// concurrent scanner (another envoy-dispatch process's poller) does not also claim them - without
// holding a lock across the embed call that follows; see claimWindow's own comment for why not.
// In the same statement it settles each of those rows whose text has nothing to embed
// (nothingToEmbed, settledNothingToEmbed) instead of claiming it, and reports how many it settled:
// no such row ever reaches the embedder, and the batch it returns holds only the rest. head locks
// every row it picks, and FOR UPDATE re-reads a row a write changed since the statement began, so
// whether a row has nothing to embed and the content_hash settling records are read from the
// same text: a write landing after head picked the row waits for this statement, and its own
// trigger makes the row pending again with the new text. It claims and settles the rows of
// deps.Set (scanPendingStatement).
func scanPending(ctx context.Context, deps Deps) (pending []pendingRow, settled int, err error) {
	rows, err := deps.Store.Pool.Query(ctx, scanPendingStatement(deps.Set), deps.Embedder.Limits().MaxBatchTexts, claimWindow, deps.Embedder.Identity())
	if err != nil {
		return nil, 0, fmt.Errorf("scan pending embeddings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row pendingRow
		var wasSettled bool
		if err := rows.Scan(&wasSettled, &row.kind, &row.id, &row.text, &row.contentHash, &row.attempts, &row.confirmedFailures); err != nil {
			return nil, 0, fmt.Errorf("scan pending embeddings: %w", err)
		}
		if wasSettled {
			settled++
			continue
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("scan pending embeddings: %w", err)
	}
	return pending, settled, nil
}

// commitEmbeddings bulk-writes every row whose vector is finite in one statement (unnest instead
// of one UPDATE per row), then reports which of them the database actually recorded: a row whose
// content_hash no longer matches (a write changed its text between the scan and this call) is
// silently skipped, not retried - the write's own trigger already reset its retry state with the
// new text, and nothing this call could do would be better than what it already did. A row whose
// vector came back non-finite (NaN or +/-Inf, which a model should never answer but pgvector's own
// input parser would otherwise accept or reject with a much less specific error) is reported as
// permanent: it is the one failure this package can attribute to the row's own content. It writes
// the rows of deps.Set (commitStatement).
func commitEmbeddings(ctx context.Context, deps Deps, rows []pendingRow, vectors [][]float32) (succeeded int, permanent []pendingRow, err error) {
	kinds := make([]string, 0, len(rows))
	ids := make([]string, 0, len(rows))
	hashes := make([]string, 0, len(rows))
	literals := make([]string, 0, len(rows))
	for i, row := range rows {
		finite := true
		for _, f := range vectors[i] {
			if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
				finite = false
				break
			}
		}
		if !finite {
			permanent = append(permanent, row)
			continue
		}
		kinds = append(kinds, row.kind)
		ids = append(ids, row.id)
		hashes = append(hashes, row.contentHash)
		literals = append(literals, embed.Literal(vectors[i]))
	}
	if len(kinds) == 0 {
		return 0, permanent, nil
	}
	queryRows, err := deps.Store.Pool.Query(ctx, commitStatement(deps.Set), kinds, ids, hashes, literals, deps.Embedder.Identity())
	if err != nil {
		return 0, permanent, fmt.Errorf("commit embeddings: %w", err)
	}
	defer queryRows.Close()
	for queryRows.Next() {
		var discard string
		if err := queryRows.Scan(&discard); err != nil {
			return 0, permanent, fmt.Errorf("commit embeddings: %w", err)
		}
		succeeded++
	}
	if err := queryRows.Err(); err != nil {
		return 0, permanent, fmt.Errorf("commit embeddings: %w", err)
	}
	if raced := len(kinds) - succeeded; raced > 0 {
		slog.Info("dispatch embedqueue: skipped committing a stale embedding (a write changed the row's text first)", "count", raced)
	}
	return succeeded, permanent, nil
}

// commitStatement is commitEmbeddings' statement over set's rows, which takes the rows' kinds, ids,
// hashes and vectors as $1 to $4 and the embedder's identity as $5: main's for the embeddings
// store's set, whose vector(1536) column the vector is cast to and whose row records the identity,
// and for a set of the new store the same commit of its rows of embedding_set_rows, each vector
// cast to the set's size, vector(N), which refuses a vector of another size, and none committed for
// an embedder of another identity (setIdentityIs).
func commitStatement(set vectorsets.Set) string {
	if set.Store != vectorsets.EmbeddingsStore {
		return `
		update embedding_set_rows e
		set embedding = v.embedding::vector(` + strconv.Itoa(set.Dimension) + `), embedded_hash = e.content_hash,
		    embedded_at = now(), attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
		from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as v(kind, id, content_hash, embedding)
		where e.set_id = ` + setID(set) + ` and e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
		  and ` + setIdentityIs(set, "$5") + `
		returning e.kind`
	}
	return `
		update embeddings e
		set embedding = v.embedding::vector, embedded_hash = e.content_hash, model = $5,
		    embedded_at = now(), attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
		from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as v(kind, id, content_hash, embedding)
		where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
		returning e.kind
	`
}

// retryRows schedules every row in rows for another attempt in one bulk statement (unnest), or -
// only when permanent is true - marks a row dead once its own confirmed failures reach
// retry.DeadLetterAttempts. permanent distinguishes a row's own content failing (confirmed: a
// commitEmbeddings non-finite-vector row, or a bisection row confirmSoloFailure confirmed with a
// successful canary probe) from everything else a batch failure can mean - a whole-batch
// infrastructure failure, a throttle, a cancellation, or a solo row whose own canary probe also
// failed - none of which is ever evidence about a specific row's content.
// attempt_count advances on every call regardless, exactly as it always has (it paces
// next_attempt_at's own backoff and is the general "how many times has this been tried" count);
// confirmed_failures - a separate column, never conflated with attempt_count - advances only
// when permanent is true, so however many outage-era or throttled cycles a row passes through,
// none of them can push it toward dead on their own; only a cycle that genuinely confirms this
// row's own content is at fault ever can. A row that dies records the embedder's Identity as
// dead_model: the failure was confirmed against that model and place, so the coverage pass
// (Cover) leaves it dead while that identity is configured and re-admits it once when another is
// and has answered. A row of a set of the new store records no identity when it dies: its set
// fixes it, and no identity but the set's embeds it. It writes the rows of deps.Set
// (retryStatement).
// A dead row is still visible (`select * from embeddings where dead`) and still recoverable: a
// future write to the same content (embeddings_enqueue clears both counters, dead and dead_model
// the moment content_hash changes) or a manual `update embeddings set dead = false,
// confirmed_failures = 0` re-admits it to the next scan. Each row's retry falls due its delay
// (nextAttempt) after the moment the queue's clock (Deps.Clock) reads as the row is stamped. It
// reports whether the batch is blocked, as the outbox's scanBatch reports its own.
func retryRows(ctx context.Context, deps Deps, rows []pendingRow, permanent bool) bool {
	c := deps.clock()
	kinds := make([]string, len(rows))
	ids := make([]string, len(rows))
	hashes := make([]string, len(rows))
	attempts := make([]int32, len(rows))
	confirmedFailures := make([]int32, len(rows))
	nextAttempts := make([]time.Time, len(rows))
	deads := make([]bool, len(rows))
	for i, row := range rows {
		n, delay := nextAttempt(row)
		confirmed := row.confirmedFailures
		if permanent {
			confirmed++
		}
		dead := permanent && confirmed >= retry.DeadLetterAttempts
		if dead {
			slog.Error("dispatch embedqueue: row reached the dead-letter threshold, no further automatic retry", "kind", row.kind, "id", row.id, "confirmedFailures", confirmed)
		}
		kinds[i], ids[i], hashes[i] = row.kind, row.id, row.contentHash
		attempts[i] = int32(n)
		confirmedFailures[i] = int32(confirmed)
		nextAttempts[i] = c.Now().Add(delay)
		deads[i] = dead
	}
	_, err := deps.Store.Pool.Exec(ctx, retryStatement(deps.Set), kinds, ids, hashes, attempts, confirmedFailures, nextAttempts, deads, deps.Embedder.Identity())
	if err != nil {
		slog.Error("dispatch embedqueue: schedule retry", "rows", len(rows), "error", err)
		return true
	}
	return false
}

// retryStatement is retryRows' statement over set's rows, which takes the rows' kinds, ids, hashes,
// attempts, confirmed failures, due times and dead flags as $1 to $7 and the embedder's identity as
// $8: main's for the embeddings store's set, whose dead row records the identity, and for a set of
// the new store the same retry of its rows of embedding_set_rows, whose dead row records none, and
// none written for an embedder of another identity (setIdentityIs).
func retryStatement(set vectorsets.Set) string {
	if set.Store != vectorsets.EmbeddingsStore {
		return `
		update embedding_set_rows e
		set attempt_count = v.attempts, confirmed_failures = v.confirmed_failures,
		    next_attempt_at = v.next_attempt_at, dead = v.dead
		from unnest($1::text[], $2::text[], $3::text[], $4::int[], $5::int[], $6::timestamptz[], $7::bool[])
		  as v(kind, id, content_hash, attempts, confirmed_failures, next_attempt_at, dead)
		where e.set_id = ` + setID(set) + ` and e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
		  and ` + setIdentityIs(set, "$8")
	}
	return `
		update embeddings e
		set attempt_count = v.attempts, confirmed_failures = v.confirmed_failures,
		    next_attempt_at = v.next_attempt_at, dead = v.dead,
		    dead_model = case when v.dead then $8::text end
		from unnest($1::text[], $2::text[], $3::text[], $4::int[], $5::int[], $6::timestamptz[], $7::bool[])
		  as v(kind, id, content_hash, attempts, confirmed_failures, next_attempt_at, dead)
		where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
	`
}

// nextAttempt is the attempt count a retry of row records and how long after the retry is written
// it falls due (retry.Delay): retryRows schedules each row's retry by it, and warnThrottledGroup
// names it.
func nextAttempt(row pendingRow) (attempt int, delay time.Duration) {
	attempt = row.attempts + 1
	return attempt, retry.Delay(attempt)
}
