// Package embedqueue durably retries the model service's embedding calls for Dispatch's meaning
// search, on whichever place (Bedrock or Azure AI Foundry) the deployment configures. A write's
// AFTER INSERT/UPDATE trigger (0073-0077) upserts a pending row into embeddings with the latest
// text and a hash of it in the same transaction as the write, and announces it on
// dispatch_embeddings (0151). A new version of an issue's spec fires 0140's trigger on
// artifact_versions, which updates the issue's pending text through embeddings_enqueue only when
// its row holds no vector and FOR UPDATE SKIP LOCKED takes it (migration 20261211140312), and
// otherwise records the issue in embeddings_issue_owed (20261209213003) and announces it on the
// same channel: a spec write never waits on that embeddings row or inserts its unchanged vector
// into HNSW. This package's scan loop, woken by that announcement, embeds whatever an enqueue left
// pending, and builds and embeds the text of each issue owed one (claimOwed), with the same
// claim-then-retry shape as the event outbox (internal/dispatch/outbox): a write never fails
// because the embedder did, since the model service is never called inside the enqueueing
// transaction. A text with nothing to embed
// (nothingToEmbed) is settled with no vector and no model call instead. The coverage pass
// (coverage.go) adds what no trigger saw - items written before the triggers existed or with them
// off - and, once the configured embedder has answered, drops vectors another model or place
// made, so the server keeps meaning search's coverage itself. Every server process runs both, but
// only a process whose embedder has the one active identity (active.go) embeds or drops anything,
// so two processes configured with different embedders do not undo each other's work.
package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// WakeChannel is the Postgres notification channel embeddings_enqueue announces on each time it
// writes a row (migration 0151), and the issue-spec trigger each time it records an issue owed
// (20261209213003): the channel whose pglisten.Hub wake the server passes as Deps.Wake.
const WakeChannel = "dispatch_embeddings"

const (
	// retryInterval is the scan loop's pace, the period of the ticker it replaced: scans a wake
	// asks for start at least this far apart (duty.WokenLoop.MinGap), and a scan's own next due
	// time is never sooner than this after it ends, so no path scans more often than that ticker
	// did. A throttled batch waits this long plus its backoff before the next.
	retryInterval = 5 * time.Second
	// claimWindow is how long scanPending's claim keeps a row off every other scanner's list.
	// It is a row of embeddings_claims, not a transaction held open across the embed call: this
	// package follows the event outbox's own rule (internal/dispatch/outbox: "an open cursor
	// holds its pooled connection until it closes, so publishing ... inside the loop would hold
	// one of the pool's four connections across all of it") - a lock held across a network call
	// is exactly what that rule exists to avoid. A claim costs one short statement and lets the
	// pollers of two envoy-dispatch processes (a rolling deploy runs both) claim disjoint batches
	// without either blocking on the other's embed call. Bisecting a batch every one of whose rows
	// fails can itself take minutes, so claimWindow alone is not always enough; claimRenewal is
	// what keeps that case's claim from lapsing mid-bisection; a crashed claimer's rows become
	// eligible again once its claim passes unrenewed, not stuck forever.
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
	// Wake is signalled when a write may have left a row pending or an issue owed: in the server,
	// the shared pglisten.Hub's wake on dispatch_embeddings, which embeddings_enqueue notifies each
	// time it writes a row (0151), and the issue-spec trigger each time it records an issue owed
	// (20261209213003), and which the hub also signals after every successful LISTEN, so a row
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
	// claimed_until, pending_since, embedded_at - are its own clock's, which no fake reaches,
	// and it judges every claimed_until and next_attempt_at, retryRows' too, against its own now().
	// The bound on a coverage transaction's rollback (coverageRollbackTimeout) stays on the wall
	// clock.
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
// meanwhile. Each loop gets a connection mark of its own (poolguard.ForConcurrentRead): the pool
// refuses a caller a second connection while its mark says it holds one, so loops sharing one
// mark would refuse each other whenever the other had a cursor open. It returns once ctx is
// cancelled and both loops have stopped. Both loops share one record of whether the embedder has
// answered yet (Deps.proven): a batch the scan loop embeds proves it for the pass. Run does
// nothing when deps.Embedder is nil: Dispatch with no place configured, or one that could not be
// built at boot, never starts either loop, and the next boot with an embedder covers everything
// left behind.
//
// The scan loop takes no lease: scanPending's claim (for update skip locked, then a row of
// embeddings_claims that holds the row claimWindow) already keeps two processes' scans off each
// other's rows. Its one timer and its gaps run on the queue's clock (Deps.Clock).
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
	coverageCtx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		slog.Error("dispatch embedqueue: not started: the caller holds a pooled connection", "error", err)
		return
	}
	scanCtx, err := poolguard.ForConcurrentRead(ctx)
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

// nextPendingDue reads when the earliest pending row falls due, or the earliest owed issue,
// through embeddings_issue_owed_due's leading next_attempt_at (20261209213003): a failed row's
// retry, another process's claim that lapses unrenewed, or an issue owed its text. A pending row
// no claim holds falls due at its next_attempt_at, which the first read takes from
// embeddings_pending (0072) from the pending head on (pendingHeadBound), past the rows a claim
// holds; a row a claim holds falls due at the claim's claimed_until, which the second read takes
// from the claims of rows still pending at their text, each at or past the pending head too. least
// ignores a null, so it is null when nothing is pending or owed.
var nextPendingDue = `
	select least(
		(select e.next_attempt_at from embeddings e
		 where e.embedded_hash is distinct from e.content_hash and not e.dead and ` + pendingHeadBound("e") + `
		   and ` + unclaimed("e") + `
		 order by e.next_attempt_at, e.kind, e.id
		 limit 1),
		(select min(c.claimed_until) from embeddings_claims c
		 join embeddings e on e.kind = c.kind and e.id = c.id and e.content_hash = c.content_hash
		 where c.claimed_until > now() and e.embedded_hash is distinct from e.content_hash and not e.dead
		   and ` + pendingHeadBound("e") + `),
		(select min(next_attempt_at) from embeddings_issue_owed))`

// pendingHeadBound renders, over the alias e of a row of embeddings, the start of a read of
// embeddings_pending: the moment embeddings_pending_head holds (migration 20261217104502), below
// which the index holds the entries of rows no longer pending alone, the rows the queue embedded
// that a vacuum has not yet removed, so that no read walks them (claimBoundStatement moves it).
func pendingHeadBound(e string) string {
	return e + `.next_attempt_at >= (select next_attempt_at from embeddings_pending_head)`
}

// pendingHeadSlack is how far behind the first pending row, the oldest start of a transaction that
// can write embeddings and its own now() the batch read leaves the pending head
// (claimBoundStatement): 1 s, which covers the moment between a transaction's start, the now() its
// writes stamp, and its report of xact_start, as store's textVersionsReachMargin does.
const pendingHeadSlack = time.Second

// unclaimed renders, over the alias e of a row of embeddings, the test that no claim holds the row
// now (embeddings_claims, migration 20261217104500): no claim names it at its content_hash with a
// claimed_until still to come. A claim of an earlier text holds nothing, so a write that changes a
// row's text makes it due at once, and a crashed claimer's row is due once its claim passes.
func unclaimed(e string) string {
	return `not exists (select from embeddings_claims c where c.kind = ` + e + `.kind and c.id = ` + e +
		`.id and c.content_hash = ` + e + `.content_hash and c.claimed_until > now())`
}

// dueRead is the bound of nextPendingDue, its own implicit transaction (runWithin): statementBound
// as its statement_timeout, which ends it on the server before the client's statementDeadline. The
// read walks embeddings_pending from the pending head (pendingHeadBound). From the index's head,
// where a draining queue leaves the entries of the rows it embedded until a vacuum removes them, it
// read 10,579 pages on the recipe's fixture with the shared buffers emptied and the files dropped
// from the page cache (8.2 s at 0.687 ms a page) to answer one row; from the pending head, 18
// (22 ms). A read the bound ends costs the scan loop no row: the pass returns its floor, as for a
// failed read, and the pass then reads again.
var dueRead = boundOf(statementBound, statementDeadline)

// scanPass is the scan loop's pass: it drains what is eligible now (scan), then returns when the
// earliest row still pending or issue still owed falls due (nextPendingDue), and the zero time
// when none is, so an idle queue holds no timer. The due time is never sooner than retryInterval
// from now on the queue's clock
// (Deps.Clock): a row that stays eligible (a blocked batch's, or one another process's scan held
// under skip locked) would otherwise be scanned again at once, and a retry due sooner than that
// waited for the old ticker's next tick too. A failed read retries after retryInterval, as the
// ticker would have, and so does a read that passed its bound (dueRead), which it warns of: the
// floor is no later than the due time a read that answered would give, so no row waits longer.
func scanPass(ctx context.Context, deps Deps) time.Time {
	scan(ctx, deps)
	floor := deps.clock().Now().Add(retryInterval)
	var due *time.Time
	if err := runWithin(ctx, deps.Store.Pool, dueRead, func(results pgx.BatchResults) error {
		return results.QueryRow().Scan(&due)
	}, nextPendingDue); err != nil {
		switch {
		case ctx.Err() != nil:
		case errors.Is(err, errPassedBound), errors.Is(err, context.DeadlineExceeded):
			slog.Warn("dispatch embedqueue: the read of when the next pending embedding is due passed its bound; the scan loop scans again after retryInterval",
				"bound", statementBound, "error", err)
		default:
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

// pendingRow is one row a scan claimed: a pending row of embeddings, or an issue that
// embeddings_issue_owed owes its text (owed), whose text and contentHash the claim built
// (claimOwed). claimer is the token of the claim statement that claimed a pending row, which its
// row of embeddings_claims holds, and which the renewal, the retry and the commit match the claim
// by; an owed issue's claim is its owed row, so it has none. attempts and confirmedFailures are
// the row's retry counts as its claim read them. seen is an owed issue's embeddings row's
// content_hash at the claim, "" where it had no row, which guards the write of that row
// (owedWrite); owedAt is its owed row's owed_at at the claim, which guards the delete of the owed
// row (clearOwedStatement) and the claim's renewal.
type pendingRow struct {
	kind, id, text, contentHash string
	claimer                     string
	attempts, confirmedFailures int
	owed                        bool
	seen                        string
	owedAt                      time.Time
}

// splitOwed splits rows into the pending rows of embeddings and the owed issues
// (pendingRow.owed), each in rows' order. Where rows are all of one source it answers rows itself
// for that source and copies nothing, so a caller only reads what it answers.
func splitOwed(rows []pendingRow) (pending, owed []pendingRow) {
	owedRows := 0
	for _, row := range rows {
		if row.owed {
			owedRows++
		}
	}
	switch owedRows {
	case 0:
		return rows, nil
	case len(rows):
		return nil, rows
	}
	pending = make([]pendingRow, 0, len(rows)-owedRows)
	owed = make([]pendingRow, 0, owedRows)
	for _, row := range rows {
		if row.owed {
			owed = append(owed, row)
		} else {
			pending = append(pending, row)
		}
	}
	return pending, owed
}

// owedKeys is each of rows' issue key and the owed_at its claim read: what a renewal of the claim
// on its owed row (extendOwedClaimStatement) and the delete of that row (clearOwedStatement) are
// matched by.
func owedKeys(rows []pendingRow) (ids []string, owedAt []time.Time) {
	ids, owedAt = make([]string, len(rows)), make([]time.Time, len(rows))
	for i, row := range rows {
		ids[i], owedAt[i] = row.id, row.owedAt
	}
	return ids, owedAt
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
		reserveTokens(ctx, deps, group.tokens, limits.BackgroundTokensPerMinute, renewal)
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
		committed, permanent, cErr := commitEmbeddings(ctx, deps, group.rows, vectors, renewal)
		if cErr != nil {
			return bisectResult{err: cErr}
		}
		result.succeeded += committed
		result.permanent = append(result.permanent, permanent...)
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

// scanPending claims at most one embedder batch (Limits().MaxBatchTexts) of pending rows,
// oldest-eligible first, each with a row of embeddings_claims that holds it claimWindow so a
// concurrent scanner (another envoy-dispatch process's poller) does not also claim it - without
// holding a lock across the embed call that follows; see claimWindow's own comment for why not.
// It settles each of those rows whose text has nothing to embed (nothingToEmbed,
// settledNothingToEmbed) instead of claiming it, and reports how many it settled: no such row ever
// reaches the embedder, and the batch it returns holds only the rest.
//
// The pending rows are claimed by one statement (claimSome), its own implicit transaction under
// the server's whole-transaction bound on a write (transactionWriteBound). It writes no claimed
// row of embeddings: a claim used to move the row's next_attempt_at, a key of embeddings_pending,
// so that update was never HOT, and a pending row that still held the vector of an earlier text
// (embeddings_enqueue leaves it in place) was inserted into its HNSW indexes again, which no timer
// ends. A settle clears its row's vector, which costs no HNSW insert either. The statement goes on
// from the batch's first row (claimEnd.pendingFrom), preserving that ordering and the embedder's
// batch limit. A statement that fails ends the scan with its error: its rows were never claimed,
// and the next scan takes them.
//
// The batch holds pending rows and owed issues (claimOwed) in one order, oldest available first,
// as one queue of both would claim them under FOR UPDATE SKIP LOCKED (claimBoundStatement): it
// first reads which rows of both that are due and that no other transaction holds make up a batch
// in that order (claimBound): where it ends, and how many of its rows each source holds. It then
// claims at most that many pending rows up to that end, and at most that many owed issues up to it
// (claimUpTo), so neither source's newer rows take a batch's place ahead of the other's older
// ones; rows another claim or a write holds, of either source, leave their places to the next
// available rows rather than to none; and rows of one source that come free or due between the two
// reads take no place the batch gave the other. A row that another transaction takes between the
// two reads is skipped by the claim too, and the batch is then that much smaller; a later scan
// takes any row once it is free. An owed issue whose text has nothing to embed it settles at once
// through the owed write with no vector (writeOwed), and counts as settled, as does an owed row
// the claim deletes: one whose issue is gone, or whose text the issue's row already holds.
func scanPending(ctx context.Context, deps Deps) (pending []pendingRow, settled int, err error) {
	end, err := claimBound(ctx, deps, deps.Embedder.Limits().MaxBatchTexts)
	if err != nil {
		return nil, 0, fmt.Errorf("read where the batch of due embeddings ends: %w", err)
	}
	return claimUpTo(ctx, deps, end)
}

// claimUpTo claims the batch claimBound read (end): at most end.pendingRows pending rows up to its
// end in one statement (claimSome), and then at most end.owedRows owed issues up to it
// (claimOwed), settling the owed issues whose text has nothing to embed (writeOwed). The statement
// takes its rows FOR UPDATE SKIP LOCKED under its limit, so a row another claim or a write holds
// takes no place of the batch and the next available rows take its place; the held row keeps its
// place in the order, and the next scan reads it first again.
func claimUpTo(ctx context.Context, deps Deps, end claimEnd) (pending []pendingRow, settled int, err error) {
	if end.pendingRows > 0 {
		pending, settled, err = claimSome(ctx, deps, end.pendingRows, end)
		if err != nil {
			return nil, 0, fmt.Errorf("scan pending embeddings: %w", err)
		}
	}
	if end.owedRows == 0 {
		return pending, settled, nil
	}
	owed, blank, cleared, err := claimOwed(ctx, deps, end.owedRows, end)
	if err != nil {
		return nil, 0, fmt.Errorf("scan owed issue embeddings: %w", err)
	}
	settled += cleared
	if len(blank) > 0 {
		written, err := writeOwed(ctx, deps, blank, make([]pgtype.Text, len(blank)), nil)
		if err != nil {
			return nil, 0, fmt.Errorf("settle owed issue embeddings: %w", err)
		}
		settled += written
	}
	return append(pending, owed...), settled, nil
}

// claimBoundStatement reads the batch of at most $1 rows of the due rows of both sources, the
// pending rows of embeddings that no claim holds (unclaimed) and the owed issues, that no other
// transaction holds, in the order scanPending claims them: by next_attempt_at, an owed issue before
// a pending row at the same moment, then each source in its own key order, the order
// claimStatement and claimOwedStatement read their rows in, through the leading columns of
// embeddings_pending and embeddings_issue_owed_due. Each source's read takes its rows FOR UPDATE
// SKIP LOCKED before its limit, so a row another claim statement or a write holds counts for
// nothing and the next available row of its source takes its place, as the claims skip it; the
// statement is its own implicit transaction, so it holds those locks only while it runs. It answers
// the batch's last row, with how many rows the batch holds and how many of them are owed issues,
// and the key of the oldest due pending row no claim holds, locked or not, where the claim of the
// pending rows starts (claimEnd.pendingFrom), and no row when nothing is due.
//
// Its reads of embeddings_pending start at the pending head (pendingHeadBound), and it moves the
// head forward, so that no row a writer commits later lies below it. Every writer of a pending row
// stamps its next_attempt_at with its own now(), its transaction's start, or later. The move goes
// to the next_attempt_at of the first pending row, claimed, due or not, as the read's snapshot
// finds it, but no later than writers_since, which the batch read before it stored, or its own
// now(), each less pendingHeadSlack ($2). writers_since is the oldest start of a transaction open on
// the database whose login can write embeddings, read from pg_stat_activity after that read's
// snapshot, so before this read's: a writer open then lies past it, and one that had ended had
// committed before this read's snapshot, which sees its row. A writer whose transaction start the
// read cannot see (a login without pg_read_all_stats sees only its own sessions' starts), or a
// prepared transaction, stores no writers_since, and the next read then leaves the head where it
// is. The read writes the head's row only where it locks it at once (FOR UPDATE SKIP LOCKED), so it
// waits for no other process's read.
//
// writers reads pg_stat_activity as store's textVersionsOpenWritersQuery does: the client backends
// of other sessions on the database, and, to a login without pg_read_all_stats, another login's
// backend, which Postgres shows with backend_type, state and xact_start null; one that holds its
// virtual transaction id's lock and is not idle is in a transaction whose start it cannot read. A
// login is a writer when it is a superuser, a member of a role that may insert into or update
// embeddings, or a role this read cannot resolve. It reads pg_prepared_xacts after
// pg_stat_activity, in the aggregate's result, so a transaction that prepares between the two
// reads is in one of them.
var claimBoundStatement = `
	with pending as materialized (
		select e.next_attempt_at, e.kind, e.id from embeddings e
		where e.embedded_hash is distinct from e.content_hash and e.next_attempt_at <= now() and not e.dead
		  and ` + pendingHeadBound("e") + ` and ` + unclaimed("e") + `
		order by e.next_attempt_at, e.kind, e.id
		limit $1
		for update of e skip locked
	),
	owed as materialized (
		select next_attempt_at, issue_key from embeddings_issue_owed
		where next_attempt_at <= now()
		order by next_attempt_at, issue_key
		limit $1
		for update skip locked
	),
	batch as materialized (
		select owed, next_attempt_at, kind, id from (
			select false as owed, next_attempt_at, kind, id from pending
			union all
			select true, next_attempt_at, '` + issueKind + `', issue_key from owed
		) head
		order by next_attempt_at, owed desc, kind, id
		limit $1
	),
	embedding_writers as materialized (
		select r.oid from pg_roles r
		where has_table_privilege(r.oid, 'public.embeddings', 'INSERT') or has_table_privilege(r.oid, 'public.embeddings', 'UPDATE')
	),
	writers as materialized (
		select case when coalesce(bool_or(a.xact_start is null and a.state is distinct from 'idle' and x.pid is not null), false)
		              or exists (select from pg_prepared_xacts p where p.database = current_database())
		            then null
		            else least(min(a.xact_start), now()) end as since
		from pg_stat_activity a
		left join pg_roles u on u.oid = a.usesysid
		left join (select distinct l.pid from pg_locks l where l.locktype = 'virtualxid') x on x.pid = a.pid
		where a.datname = current_database() and a.pid <> pg_backend_pid()
		  and (a.backend_type = 'client backend' or a.backend_type is null and a.usesysid is not null)
		  and (u.oid is null or u.rolsuper or exists (select from embedding_writers w where pg_has_role(a.usesysid, w.oid, 'MEMBER')))
	),
	next_head as materialized (
		select least(
			(select e.next_attempt_at from embeddings e
			 where e.embedded_hash is distinct from e.content_hash and not e.dead and ` + pendingHeadBound("e") + `
			 order by e.next_attempt_at, e.kind, e.id
			 limit 1),
			h.writers_since,
			now()) - $2::interval as next_attempt_at
		from embeddings_pending_head h
		where h.writers_since is not null
	),
	advanced as (
		update embeddings_pending_head h
		set next_attempt_at = greatest(h.next_attempt_at, (select next_attempt_at from next_head)),
		    writers_since = (select since from writers)
		where h.one in (select one from embeddings_pending_head for update skip locked)
	)
	select b.owed, b.next_attempt_at, b.kind, b.id, b.batch_rows, b.owed_rows, f.next_attempt_at, f.kind, f.id
	from (
		select owed, next_attempt_at, kind, id, count(*) over () as batch_rows, count(*) filter (where owed) over () as owed_rows
		from batch
		order by next_attempt_at desc, owed, kind desc, id desc
		limit 1
	) b
	left join (
		select e.next_attempt_at, e.kind, e.id from embeddings e
		where e.embedded_hash is distinct from e.content_hash and e.next_attempt_at <= now() and not e.dead
		  and ` + pendingHeadBound("e") + ` and ` + unclaimed("e") + `
		order by e.next_attempt_at, e.kind, e.id
		limit 1
	) f on true`

// claimEnd is the batch claimBound read: where the claim of each source ends, each the greatest key
// the claim of that source may take, compared as a row with the key it orders by - the pending
// rows' (next_attempt_at, kind, id) for claimStatement, and the owed issues' (next_attempt_at,
// issue_key) for claimOwedStatement - and how many of the batch's rows each source holds, the most
// rows the claim of that source takes. pendingFrom, pendingFromKind and pendingFromID are where the
// claim of the pending rows starts, the least key it may take: the oldest due pending row no claim
// holds, locked or not, so a row another transaction locked at the read and frees before the claim
// keeps its place. Below it embeddings_pending holds the entries of the rows claims hold, and the
// entries the queue's commits left, each pointing to a dead version of its row until a vacuum
// removes it; claimBound's read, which starts at the pending head (pendingHeadBound), is the one that
// walks those past the head in a scan (its second read of them, for the start, finds their pages in
// memory), and the claim statement starts at that row. A row a transaction commits due below it
// after the read is left for a later scan.
type claimEnd struct {
	pendingFrom                    time.Time
	pendingFromKind, pendingFromID string
	pendingAt                      time.Time
	pendingKind, pendingID         string
	owedAt                         time.Time
	owedKey                        string
	pendingRows, owedRows          int
}

// claimFarEnd is a moment past any due row, the end of a claim of a batch that the due rows do not
// fill: every due row comes before it.
var claimFarEnd = time.Date(9999, time.January, 1, 0, 0, 0, 0, time.UTC)

// claimBoundRead is the bound of the batch's read (claimBound), its whole implicit transaction:
// statementBound as its statement_timeout, which ends it on the server before the client's
// statementDeadline. The read walks embeddings_pending from the pending head (pendingHeadBound),
// past the entries of the rows claims hold and those of the rows the queue embedded since the head
// last moved. From the index's head, where those entries stay until a vacuum removes them, it read
// 10,586 pages on the recipe's fixture with the shared buffers emptied and the files dropped from
// the page cache (8.2 to 8.4 s at 0.687 ms a page), and the bound ended it; from the pending head,
// 29 (36 ms). A read the bound ends claims nothing that pass, and the pages it read stay in memory
// for the next pass's read.
var claimBoundRead = boundOf(statementBound, statementDeadline)

// claimBound reads the batch of limit due rows (claimBoundStatement) under claimBoundRead and
// answers how many of its rows each source holds, where the pending rows' claim starts (its first
// pending row) and the end of each source's claim. An owed issue that ends a full batch ends the
// pending rows' claim before its moment, since ("", "") is below every key of the pending rows due
// then, and the owed issues' at it. A pending row that ends it ends the pending rows' claim at it,
// and the owed issues' at its moment, a microsecond past it with "" being below every owed key due
// then, since the database stamps to the microsecond. A batch the due rows do not fill ends at
// claimFarEnd for both; with nothing due, or a read PostgreSQL ended at its bound, which it warns
// of, both claims take no row.
func claimBound(ctx context.Context, deps Deps, limit int) (claimEnd, error) {
	var owed, found bool
	var at time.Time
	var kind, id string
	var rows, owedRows int
	var fromAt *time.Time
	var fromKind, fromID *string
	err := runWithin(ctx, deps.Store.Pool, claimBoundRead, func(results pgx.BatchResults) error {
		err := results.QueryRow().Scan(&owed, &at, &kind, &id, &rows, &owedRows, &fromAt, &fromKind, &fromID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		found = err == nil
		return err
	}, claimBoundStatement, limit, pendingHeadSlack)
	switch {
	case errors.Is(err, errPassedBound):
		slog.Warn(batchReadPassedBound, "bound", statementBound, "error", err)
		return claimEnd{}, nil
	case err != nil:
		return claimEnd{}, err
	case !found:
		return claimEnd{}, nil
	}
	end := claimEnd{pendingRows: rows - owedRows, owedRows: owedRows}
	if fromAt != nil {
		end.pendingFrom, end.pendingFromKind, end.pendingFromID = *fromAt, *fromKind, *fromID
	}
	switch {
	case rows < limit:
		end.pendingAt, end.owedAt = claimFarEnd, claimFarEnd
	case owed:
		end.pendingAt, end.owedAt, end.owedKey = at, at, id
	default:
		end.pendingAt, end.pendingKind, end.pendingID, end.owedAt = at, kind, id, at.Add(time.Microsecond)
	}
	return end, nil
}

// batchReadPassedBound is the warning claimBound writes for a read PostgreSQL ended at its bound.
const batchReadPassedBound = "dispatch embedqueue: the read of the batch to claim passed its bound; this pass claims nothing"

// claimOwedStatement claims at most $1 owed issues (embeddings_issue_owed, migration
// 20261209213003), oldest due first and none past the batch's end ($3, $4: claimEnd's owedAt and
// owedKey), pushing each one's next_attempt_at claimWindow ($2) past now: an owed row holds no
// vector, so it is its own claim. FOR UPDATE SKIP LOCKED leaves a row another process's claim, an
// owed write (owedWrite) or an open version insert holds to a later scan: that insert makes the row
// due again as it commits. For each row it builds the issue's text and its hash as the trigger's
// embeddings_enqueue built them (issueText, contentHash), and reads the content_hash of the
// issue's embeddings row (seen). An owed row whose issue is gone, or whose text is the one the
// issue's row already holds, it deletes, as embeddings_enqueue writes nothing for a text a row
// already holds; its first column says it did. Every other row it claims, answering its text,
// hash, seen, owed_at and whether the text has nothing to embed (nothingToEmbed). It writes no row
// of embeddings, so it makes no HNSW insert and waits on no write of an embeddings row.
//
// The text, seen and owed_at are all read at the statement's snapshot, so each answer is of one
// moment; a row that changed after it is left for a later scan rather than judged by a mix of two
// moments. due's FOR UPDATE reads the newest version of a row, so due answers only the key, and
// owed_at is read at the snapshot; the delete and the claim each match it again on the newest owed
// row, so a version committed after the snapshot, whose text the snapshot does not hold, leaves
// its owed row neither deleted nor claimed. held reads the issue's embeddings row FOR SHARE SKIP
// LOCKED, and unchanged says the version it answers is the one the snapshot holds: an owed write
// that committed after the snapshot wrote a text the snapshot does not see, and deleting the owed
// row against the older text would leave the issue owed nothing with its row holding a superseded
// text. FOR SHARE conflicts with that write's update, which changes no key column, so the lock
// finds the row updated and answers its newest version; FOR KEY SHARE does not conflict with such
// an update, locks the version the snapshot holds and answers it, and would judge the row
// unchanged. held skips a row an open write, a pending claim or a delete holds rather than waiting
// on it, and counts it as changed; a write of the row that comes after the lock waits for this
// statement, which makes no HNSW insert.
var claimOwedStatement = `
	with due as (
		select o.issue_key
		from embeddings_issue_owed o
		where o.next_attempt_at <= now()
		  and (o.next_attempt_at, o.issue_key) <= ($3::timestamptz, $4::text)
		order by o.next_attempt_at, o.issue_key
		limit $1
		for update skip locked
	),
	held as materialized (
		select e.id, e.content_hash
		from embeddings e
		join due d on e.kind = '` + issueKind + `' and e.id = d.issue_key
		for share of e skip locked
	),
	item as (
		select d.issue_key, s.owed_at, i.key is not null as live, t.text, ` + contentHash("t.text") + ` as hash,
		       e.content_hash as seen,
		       (e.id is null or h.id is not null) and e.content_hash is not distinct from h.content_hash as unchanged
		from due d
		join embeddings_issue_owed s on s.issue_key = d.issue_key
		left join issues i on i.key = d.issue_key
		cross join lateral (select ` + issueText + ` as text) t
		left join embeddings e on e.kind = '` + issueKind + `' and e.id = d.issue_key
		left join held h on h.id = d.issue_key
	),
	cleared as (
		delete from embeddings_issue_owed o
		using item n
		where o.issue_key = n.issue_key and o.owed_at = n.owed_at and (not n.live or (n.unchanged and n.hash = n.seen))
		returning o.issue_key
	),
	claimed as (
		update embeddings_issue_owed o set next_attempt_at = now() + $2
		from item n
		where o.issue_key = n.issue_key and o.owed_at = n.owed_at and n.live and n.unchanged and n.hash is distinct from n.seen
		returning n.issue_key, n.text, n.hash, coalesce(n.seen, '') as seen, n.owed_at, ` + nothingToEmbed("n.text") + ` as blank
	)
	select false, issue_key, text, hash, seen, owed_at, blank from claimed
	union all
	select true, issue_key, '', '', '', null::timestamptz, false from cleared
`

// claimOwed runs claimOwedStatement over at most limit owed issues up to the batch's end
// (claimEnd). It answers the issues it claimed whose text has something to embed (owed) and those
// whose text has nothing (blank), each an owed pendingRow, and how many owed rows it deleted
// (cleared).
func claimOwed(ctx context.Context, deps Deps, limit int, end claimEnd) (owed, blank []pendingRow, cleared int, err error) {
	ctx, cancel := context.WithTimeout(ctx, statementBound)
	defer cancel()
	rows, err := deps.Store.Pool.Query(ctx, claimOwedStatement, limit, claimWindow, end.owedAt, end.owedKey)
	if err != nil {
		return nil, nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var wasCleared, isBlank bool
		var owedAt *time.Time
		row := pendingRow{kind: issueKind, owed: true}
		if err := rows.Scan(&wasCleared, &row.id, &row.text, &row.contentHash, &row.seen, &owedAt, &isBlank); err != nil {
			return nil, nil, 0, err
		}
		if wasCleared {
			cleared++
			continue
		}
		row.owedAt = *owedAt
		if isBlank {
			blank = append(blank, row)
		} else {
			owed = append(owed, row)
		}
	}
	return owed, blank, cleared, rows.Err()
}

// claimStatement is scanPending's claim of the pending rows, over at most $1 rows, none before the
// batch's first pending row ($8, $9, $10: claimEnd's pendingFrom, pendingFromKind and
// pendingFromID) or past its end ($5, $6, $7: claimEnd's pendingAt, pendingKind and pendingID),
// each compared as a row with embeddings_pending's leading columns, so both are conditions of that
// index's scan, which starts at the first row rather than at the entries below it, and none a
// claim holds (unclaimed). picked takes them FOR UPDATE SKIP LOCKED under the limit, so a row
// another claim statement, a commit or a write holds takes no place of the batch and the next
// available row takes its place. The lock re-reads a row a write changed since the statement began
// and checks again that the row is pending, due, alive and within the end, so whether a row has
// nothing to embed and the content_hash the claim and the settle record are read from the version
// it locked: a write landing after the lock waits for this statement, and its own trigger makes
// the row pending again with the new text. The statement writes no row it claims: no claim of a
// row holding the vector of an earlier text inserts that vector into an HNSW index again.
//
// A settle clears the row's vector, which runs the clear trigger, and that takes the row's meaning
// vector owner key, so owned keeps a locked row that holds a vector only where the statement holds
// that key too (store.MeaningVectorOwnerTry): the meaning vector fill or an owner repair may hold
// it, and the statement answers such a row as refused, having written nothing to it.
//
// Each other row it claims with a row of embeddings_claims, held claimWindow ($2) by the claimer
// $4: inserted where the row had none, else written over a claim that has lapsed or names an
// earlier text, which retaken takes FOR UPDATE SKIP LOCKED and checks again on the version it
// locked, so a claim another transaction holds, or another scan made since this statement began,
// is left as it is, and its row is not claimed. A claim only a claim statement inserts, and only
// for a row it holds locked, so the insert waits for no other. The claim keeps the retry counts an
// earlier claim of the same text holds; of another text, it takes the row's own.
var claimStatement = `
	with picked as materialized (
		select e.kind, e.id, ` + nothingToEmbed("e.text_snapshot") + ` as nothing, e.embedding is not null as holds_vector,
		       e.text_snapshot, e.content_hash, e.attempt_count, e.confirmed_failures
		from embeddings e
		where e.embedded_hash is distinct from e.content_hash
		  and e.next_attempt_at <= now()
		  and not e.dead
		  and (e.next_attempt_at, e.kind, e.id) >= ($8::timestamptz, $9::text, $10::text)
		  and (e.next_attempt_at, e.kind, e.id) <= ($5::timestamptz, $6::text, $7::text)
		  and ` + unclaimed("e") + `
		order by e.next_attempt_at, e.kind, e.id
		limit $1
		for update of e skip locked
	),
	owned as materialized (
		select kind, id, nothing from picked
		where not (nothing and holds_vector) or kind not in ` + store.MeaningVectorKindList + `
		   or ` + store.MeaningVectorOwnerTry("kind", "id") + `
	),
	settled as (
		update embeddings e set ` + settledNothingToEmbed("$3") + `
		from owned where owned.nothing and e.kind = owned.kind and e.id = owned.id
		returning e.kind, e.id
	),
	moved as (
		update embeddings e set next_attempt_at = now() + $2
		from picked p join owned o on o.kind = p.kind and o.id = p.id
		where not o.nothing and e.kind = p.kind and e.id = p.id
		returning e.kind, e.id
	),
	claiming as materialized (
		select p.kind, p.id, p.text_snapshot, p.content_hash, p.attempt_count, p.confirmed_failures
		from picked p join moved m on m.kind = p.kind and m.id = p.id
	),
	present as materialized (
		select c.kind, c.id from embeddings_claims c join claiming k on c.kind = k.kind and c.id = k.id
	),
	retaken as materialized (
		select c.kind, c.id from embeddings_claims c join claiming k on c.kind = k.kind and c.id = k.id
		for update of c skip locked
	),
	rewritten as (
		update embeddings_claims c
		set content_hash = k.content_hash, claimed_until = now() + $2, claimer = $4::text,
		    attempt_count = case when c.content_hash = k.content_hash then c.attempt_count else k.attempt_count end,
		    confirmed_failures = case when c.content_hash = k.content_hash then c.confirmed_failures else k.confirmed_failures end
		from retaken r join claiming k on k.kind = r.kind and k.id = r.id
		where c.kind = r.kind and c.id = r.id
		  and (c.claimed_until <= now() or c.content_hash is distinct from k.content_hash)
		returning c.kind, c.id, c.attempt_count, c.confirmed_failures
	),
	inserted as (
		insert into embeddings_claims (kind, id, content_hash, claimed_until, claimer, attempt_count, confirmed_failures)
		select kind, id, content_hash, now() + $2, $4::text, attempt_count, confirmed_failures
		from claiming
		where (kind, id) not in (select kind, id from present)
		on conflict (kind, id) do nothing
		returning kind, id, attempt_count, confirmed_failures
	),
	claimed as (
		select k.kind, k.id, k.text_snapshot, k.content_hash, x.attempt_count, x.confirmed_failures
		from (select * from rewritten union all select * from inserted) x
		join claiming k on k.kind = x.kind and k.id = x.id
	)
	select '` + claimClaimed + `', kind, id, text_snapshot, content_hash, attempt_count, confirmed_failures from claimed
	union all
	select '` + claimSettled + `', kind, id, '', '', 0, 0 from settled
	union all
	select '` + claimRefused + `', kind, id, '', '', 0, 0 from picked where (kind, id) not in (select kind, id from owned)
`

// The outcomes claimStatement answers for each row it answers: claimed, settled, or refused, a row
// it locked whose meaning vector owner key the fill or an owner repair holds, with nothing written.
const (
	claimClaimed = "claimed"
	claimSettled = "settled"
	claimRefused = "refused"
)

// claimSome runs scanPending's claim of the pending rows (claimStatement) over at most limit rows
// up to the batch's end (claimEnd), under the server's whole-transaction bound on a write
// (transactionWriteBound: runBounded's, and transactionBound on its transaction), with a claimer of
// its own (newClaimer), and answers the rows it claimed, each carrying that claimer, and how many
// it settled.
func claimSome(ctx context.Context, deps Deps, limit int, end claimEnd) (pending []pendingRow, settled int, err error) {
	claimer := newClaimer()
	err = runWithin(ctx, deps.Store.Pool, transactionWriteBound, func(results pgx.BatchResults) error {
		rows, err := results.Query()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			row := pendingRow{claimer: claimer}
			var outcome string
			if err := rows.Scan(&outcome, &row.kind, &row.id, &row.text, &row.contentHash, &row.attempts, &row.confirmedFailures); err != nil {
				return err
			}
			switch outcome {
			case claimSettled:
				settled++
			case claimRefused:
				slog.Info(store.MeaningVectorOwnerBusy, "site", "claim", "owner", meaningOwner(row.kind, row.id))
			default:
				pending = append(pending, row)
			}
		}
		return rows.Err()
	}, claimStatement, claimArgs(deps, limit, end, claimer)...)
	if err != nil {
		switch {
		case errors.Is(err, errPassedBound):
			// The statement picks its rows itself, so the queue knows none of them to name; it
			// claimed none, and the next scan takes them.
			warnRolledBack(err, "claim", "", "")
		case errors.Is(err, errLockRefused) && ctx.Err() == nil:
			// It claimed none of the rows it picked, which the next scan picks again.
			slog.Info(store.MeaningVectorOwnerBusy, "site", "claim", "owner", "", "error", err)
			return nil, 0, nil
		}
		return nil, 0, err
	}
	return pending, settled, nil
}

// claimArgs are claimStatement's arguments for a statement of claimer over at most limit rows from
// end's first pending row to its end.
func claimArgs(deps Deps, limit int, end claimEnd, claimer string) []any {
	return []any{limit, claimWindow, deps.Embedder.Identity(), claimer,
		end.pendingAt, end.pendingKind, end.pendingID,
		end.pendingFrom, end.pendingFromKind, end.pendingFromID}
}

// statementInserts is the most HNSW inserts one statement the queue writes embeddings with may
// make, but for its first row holding a vector, which a statement takes whatever that row weighs
// (statementEnd, statementBudget): one, so a statement writes one row holding a vector, an issue's
// row with its three inserts as much as a row with one. Every update the queue makes to a row of
// embeddings - a commit, an owed write, a death - is a non-HOT update, each changing a column
// embeddings_pending keys on or tests (next_attempt_at, embedded_hash, dead), so PostgreSQL inserts
// the row's new version into every index whose predicate it meets: a row that holds a vector, a
// commit's new one or the stale one a pending row keeps, is a graph search and insert into each
// HNSW index that holds its kind (hnswInserts). A death clears the row's vector, so its new version
// enters no HNSW index, and a claim, a renewal and a retry write the row's claim alone
// (embeddings_claims): none of them makes an HNSW insert. On an index whose pages are not in
// memory the search reads the graph from storage: in two diagnostic runs on a cold index, one row's
// statement read 1,018 to 2,735 blocks, which at production's aggregate 0.687 ms a block read
// (shared_blk_read_time over shared_blks_read between two snapshots of the commit statement's
// pg_stat_statements row) is 0.7 to 1.9 s, and took 2.5 to 3.0 s on slower storage under I/O load.
// Nothing ends those inserts early (statementBound says why), so one row is the floor of a
// statement, and the server's bound ends the statement's other parts and decides its outcome.
const statementInserts = 1

// ownIndexKinds are the kinds whose vectors an HNSW index of their own holds beside
// embeddings_cosine (migration 0072), which holds every kind's: the issue's, the ask window's and
// the message window's (20261206023335 to 20261206023337).
var ownIndexKinds = []string{issueKind, "ask_part", "message_block"}

// hnswInserts is how many HNSW indexes a new version of a row of kind enters when it holds a
// vector: embeddings_cosine, the kind's own index where it has one (ownIndexKinds), and, for a
// kind meaning_vectors copies (store.MeaningVectorKinds), the graph of its project's partition,
// which holds the copy once the fill is done (migration 20261212052520).
func hnswInserts(kind string) int {
	inserts := 1
	if slices.Contains(ownIndexKinds, kind) {
		inserts++
	}
	if slices.Contains(store.MeaningVectorKinds, kind) {
		inserts++
	}
	return inserts
}

// statementEnd is where the statement that writes rows from start on ends: before the first row
// whose HNSW inserts (hnswInserts), added to those of the rows from start, would pass
// statementInserts, else at the end of rows. Each row is counted as holding a vector: every row a
// commit writes does, and a row a retry writes may still hold the vector of an earlier text. The
// statement holds at least one row, so a loop over rows always moves on, and an issue's row, three
// inserts, is a statement of its own.
func statementEnd(rows []pendingRow, start int) int {
	inserts := 0
	for end := start; end < len(rows); end++ {
		inserts += hnswInserts(rows[end].kind)
		if inserts > statementInserts && end > start {
			return end
		}
	}
	return len(rows)
}

// statementBudget is the most HNSW inserts one statement that writes rows of kind may make:
// statementInserts, or one row's own where that is more (hnswInserts), so a statement always takes
// a row holding a vector, as statementEnd's does.
func statementBudget(kind string) int {
	return max(statementInserts, hnswInserts(kind))
}

// meaningOwner names the meaning vector owner of the source of kind and id, as a refusal's line
// names it (store.MeaningVectorOwnerBusy): its kind, and its id up to the first '#'.
func meaningOwner(kind, id string) string {
	owner, _, _ := strings.Cut(id, "#")
	return kind + "/" + owner
}

// commitEmbeddings writes the vector of every row whose vector is finite, by unnest rather than
// one UPDATE per row, in statements of one row holding a vector each (statementEnd), each its own
// implicit transaction under the server's bound (runBounded), and reports how many rows the
// database recorded: a row whose content_hash no longer matches (a write changed its text between
// the scan and this call) is silently skipped, not retried - the write's own trigger already reset
// its retry state with the new text, and nothing this call could do would be better than what it
// already did. Each row's update stands alone and writes the same columns whichever statement
// carries it, so the rows end as one statement would leave them. A row whose vector came back
// non-finite (NaN or +/-Inf, which a model should never answer but pgvector's own input parser
// would otherwise accept or reject with a much less specific error) is reported as permanent: it is
// the one failure this package can attribute to the row's own content.
//
// Each statement takes its row FOR UPDATE SKIP LOCKED (commitStatement), so it never waits for
// another transaction's lock of the row: a row another claim, a window write or a coverage change
// holds is written nothing, keeps its claim as it stands, and is named in a warning
// (heldRowMessage), and a later claim takes it once the claim lapses, or a later commit writes it.
// A row whose meaning vector owner key the fill or an owner repair holds is left the same way, and
// named in store.MeaningVectorOwnerBusy's line.
//
// Before each statement it renews renewal's claim once that is due (claimRenewal.renew, needing
// statementDeadline), and once a statement commits it resolves that statement's row
// (claimRenewal.resolve), a held row too, so no renewal touches a row a statement wrote, nor waits
// for a held row's holder. The renewals keep the claim of every row through a long commit: the run
// inventory observed a vector commit open for 65.2 s, and a commit after a call that ran to
// callBound starts with as little as callSlack of claimWindow left. Each statement deletes the
// claim of the row it writes, and the commit logs each row it writes whose claim was no longer
// its claimer's (lapsedClaimMessage) and each row another claim had already embedded at its text
// (embeddedAgainMessage). A statement that ends at its own bound - PostgreSQL's at statementBound
// (rolled back) or the client's at statementDeadline (outcome unknown) - leaves its row under its
// claim and the commit goes on with the next row (leftToClaim): a cold index can carry one row past
// the bound while the rows after it fit, and ending the commit there would leave every later row of
// the batch, already embedded, to wait out the claim and be embedded again. The caller writes no
// retry for a left or held row, so a scan takes it again once the claim lapses, and finds a row a
// late commit wrote no longer pending. Any other failure ends the commit with its error: the
// statements before it stay committed and resolved, and the rows from it on keep their claim. The
// count of stale rows it logs leaves out the pending rows a statement left or found held, whose
// text no write changed.
//
// An owed issue (pendingRow.owed) has no row at its text to update: its text, hash and vector are
// written together by writeOwed, after the pending rows, under the owed write's own bound
// (owedWriteBound).
func commitEmbeddings(ctx context.Context, deps Deps, rows []pendingRow, vectors [][]float32, renewal *claimRenewal) (succeeded int, permanent []pendingRow, err error) {
	finite := make([]pendingRow, 0, len(rows))
	kinds := make([]string, 0, len(rows))
	ids := make([]string, 0, len(rows))
	hashes := make([]string, 0, len(rows))
	literals := make([]string, 0, len(rows))
	claimers := make([]string, 0, len(rows))
	var owed []pendingRow
	var owedLiterals []pgtype.Text
	for i, row := range rows {
		if slices.ContainsFunc(vectors[i], func(f float32) bool { return math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) }) {
			permanent = append(permanent, row)
			continue
		}
		literal := embed.Literal(vectors[i])
		if row.owed {
			owed = append(owed, row)
			owedLiterals = append(owedLiterals, pgtype.Text{String: literal, Valid: true})
			continue
		}
		finite = append(finite, row)
		kinds = append(kinds, row.kind)
		ids = append(ids, row.id)
		hashes = append(hashes, row.contentHash)
		literals = append(literals, literal)
		claimers = append(claimers, row.claimer)
	}
	unraced := 0
	for start, end := 0, 0; start < len(finite); start = end {
		end = statementEnd(finite, start)
		renewal.renew(ctx, statementDeadline)
		var written int
		var held []pendingRow
		err := runBounded(ctx, deps.Store.Pool, func(results pgx.BatchResults) error {
			answered, err := results.Query()
			if err != nil {
				return err
			}
			defer answered.Close()
			for answered.Next() {
				var wrote, refused, heldVector, embedded, claimed bool
				var row pendingRow
				if err := answered.Scan(&wrote, &refused, &row.kind, &row.id, &heldVector, &embedded, &claimed); err != nil {
					return err
				}
				switch {
				case wrote:
					written++
					if !claimed {
						slog.Info(lapsedClaimMessage, "kind", row.kind, "id", row.id, "held_vector", heldVector)
					}
					if embedded {
						slog.Info(embeddedAgainMessage, "kind", row.kind, "id", row.id)
					}
				case refused:
					slog.Info(store.MeaningVectorOwnerBusy, "site", "commit", "owner", meaningOwner(row.kind, row.id))
					held = append(held, row)
				default:
					slog.Warn(heldRowMessage, "path", "commit", "kind", row.kind, "id", row.id)
					held = append(held, row)
				}
			}
			return answered.Err()
		}, commitStatement, kinds[start:end], ids[start:end], hashes[start:end], literals[start:end], deps.Embedder.Identity(), claimers[start:end])
		if err != nil {
			warnRolledBackRows(err, "commit", finite[start:end])
			if leftToClaim(ctx, err) {
				unraced += end - start
				continue
			}
			return succeeded, permanent, fmt.Errorf("commit embeddings: %w", err)
		}
		succeeded += written
		unraced += len(held)
		renewal.resolve(finite[start:end])
	}
	written, err := writeOwed(ctx, deps, owed, owedLiterals, renewal)
	succeeded += written
	if err != nil {
		return succeeded, permanent, err
	}
	if raced := len(finite) + len(owed) - succeeded - unraced; raced > 0 {
		slog.Info("dispatch embedqueue: skipped committing a stale embedding (a write changed the row's text first)", "count", raced)
	}
	return succeeded, permanent, nil
}

// commitStatement writes each row of unnest($1 kinds, $2 ids, $3 content_hashes, $4 vectors,
// $6 claimers) whose content_hash still matches with its vector, embedded at its text by the
// configured identity ($5), with a committed row's retry state, and deletes the row's claim
// (embeddings_claims), which it takes FOR UPDATE SKIP LOCKED. locked takes the rows FOR UPDATE
// SKIP LOCKED, so the statement never waits for another transaction's lock of a row, and owned
// keeps those of them whose meaning vector owner key it holds too, tried without waiting
// (store.MeaningVectorOwnerTry), which the vector trigger of the write then takes at once; the
// update writes only the rows owned keeps. It answers each row it wrote (true, false), with
// whether the row held a vector and whether that vector was already this text's as the statement
// locked it, and whether its claimer still held its claim then (a row with no claimer, claimed
// other than by claimSome, counts as held), each row it locked and was refused the key of (false,
// true), and each row that still holds its content_hash in the statement's snapshot but that it
// could not lock (false, false): a row another transaction holds, or, rarely, one a write changed
// or deleted after the snapshot.
var commitStatement = `
	with v as (
		select * from unnest($1::text[], $2::text[], $3::text[], $4::text[], $6::text[]) as v(kind, id, content_hash, embedding, claimer)
	),
	locked as materialized (
		select e.kind, e.id, e.embedding is not null as held_vector,
		       e.embedding is not null and coalesce(e.embedded_hash = e.content_hash, false) as embedded,
		       v.claimer = '' or exists (select from embeddings_claims c where c.kind = v.kind and c.id = v.id
		         and c.content_hash = v.content_hash and c.claimer = v.claimer and c.claimed_until > now()) as claimed
		from v join embeddings e on e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
		for update of e skip locked
	),
	owned as materialized (
		select kind, id from locked
		where kind not in ` + store.MeaningVectorKindList + ` or ` + store.MeaningVectorOwnerTry("kind", "id") + `
	),
	written as (
		update embeddings e
		set embedding = v.embedding::vector, embedded_hash = e.content_hash, model = $5,
		    embedded_at = now(), attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
		from v join owned l on l.kind = v.kind and l.id = v.id
		where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
		returning e.kind, e.id
	),
	released as (
		delete from embeddings_claims c
		where (c.kind, c.id) in (
			select r.kind, r.id from embeddings_claims r join written w on w.kind = r.kind and w.id = r.id
			for update of r skip locked)
	)
	select true, false, w.kind, w.id, l.held_vector, l.embedded, l.claimed from written w join locked l on l.kind = w.kind and l.id = w.id
	union all
	select false, true, kind, id, false, false, true from locked
	where (kind, id) not in (select kind, id from owned)
	union all
	select false, false, v.kind, v.id, false, false, true from v
	where (v.kind, v.id) not in (select kind, id from locked)
	  and exists (select from embeddings e where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash)`

// lapsedClaimMessage is the line commitEmbeddings writes, with the row's kind and id and whether it
// held a vector, for each row it wrote whose claim its claimer no longer held: the claim lapsed
// unrenewed (claimWindow), so from then another process's scan could claim it and embed it again.
// embeddedAgainMessage is the line it writes for each row it wrote whose vector another claim's
// commit had already written at the same text: the second model call of a row two claims
// embedded. A run's log counts both.
const (
	lapsedClaimMessage   = "dispatch embedqueue: a commit wrote a row after its claim lapsed"
	embeddedAgainMessage = "dispatch embedqueue: a commit wrote a row another claim had already embedded at its text"
)

// heldRowMessage is the message of the warning commitEmbeddings writes for each row its statement
// could not lock (commitStatement), with the path, the row's kind and its id, as warnRolledBack
// names a row a statement the server's bound ended carried.
const heldRowMessage = "dispatch embedqueue: a commit found its row held and left it under its claim"

// owedWrite renders the statement that writes the embeddings rows of owed issues from
// unnest($1 ids, $2 texts, $3 hashes, $4 seen, $5 owed_at, columns) as v(id, text, hash, seen,
// owed_at, names): each row's text, its hash and its issue's project_key as embeddings_enqueue
// writes them on a text change, its wait since its owed_at, as embeddings_enqueue would have
// started it when the spec changed, and set. It answers the ids of the rows it wrote.
//
// It writes an issue's row only while the issue's owed row still exists, which live locks FOR KEY
// SHARE for the statement. An owed row another scanner's claim deleted because the issue's row
// already held the issue's current text - a spec version that went back to the text the row holds
// while this claim's text was out to the model service - is gone, and the write is left undone, so
// the text that claim judged superseded never lands over the current one with nothing left owed.
// The lock closes the rest of that window: a claim's FOR UPDATE SKIP LOCKED skips an owed row this
// statement holds, so no claim deletes it between this statement's read and its commit, and a
// claim that locked it first makes this statement wait for its delete and then find the row gone.
// FOR KEY SHARE does not conflict with a version's upsert of the owed row, which changes no key
// column (FOR NO KEY UPDATE), so a version insert never waits on this statement's HNSW inserts;
// the lock follows the row to the version's new tuple, so a claim skips that one too. An owed row
// a version moved since the claim still exists: the write lands the text the claim built, and the
// owed row, whose owed_at the clear (clearOwedStatement) no longer matches, stays due for the newer
// text.
//
// A row that still holds seen, the content_hash its claim read, is updated, and an issue that had
// no row (seen "") gets one; a row another write changed since the claim, or that appeared since
// it, is left as it is, since that write's text is the newer one, and its owed row stays, so a
// later claim builds the issue's text again. The update is one non-HOT update of the row, as any
// write of the queue is. A row is updated or inserted, never both, so the two parts never meet one
// row.
//
// The write runs the vector triggers, which take the issue's meaning vector owner key, and the
// meaning vector fill or an owner repair may hold it, as a repair of a build before
// 20261215120225 may hold the issue's row FOR SHARE. So held takes an existing row FOR UPDATE SKIP
// LOCKED, owned keeps each issue whose row it holds or that had none and whose key it holds too,
// tried without waiting (store.MeaningVectorOwnerTry), and the write writes only those; the
// statement waits for neither. It answers the ids of the rows it wrote, and of the live issues it
// left owed because their row or key was held.
func owedWrite(columns, names, set, insertColumns, insertValues string) string {
	return `
	with v as (
		select * from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::timestamptz[], ` + columns + `)
		  as v(id, text, hash, seen, owed_at, ` + names + `)
	),
	live as materialized (
		select o.issue_key
		from embeddings_issue_owed o
		join v on v.id = o.issue_key
		for key share of o
	),
	held as materialized (
		select e.id
		from embeddings e
		join live l on e.kind = '` + issueKind + `' and e.id = l.issue_key
		for update of e skip locked
	),
	owned as materialized (
		select v.id from v
		where v.id in (select issue_key from live)
		  and (v.seen = '' or v.id in (select id from held))
		  and ` + store.MeaningVectorOwnerTry(`'`+issueKind+`'`, "v.id") + `
	),
	updated as (
		update embeddings e
		set text_snapshot = v.text, content_hash = v.hash, project_key = embeddings_owner_project_key(e.kind, e.id),
		    pending_since = v.owed_at, ` + set + `
		from v
		where e.kind = '` + issueKind + `' and e.id = v.id and e.content_hash = v.seen
		  and v.id in (select id from owned)
		returning e.id
	),
	inserted as (
		insert into embeddings (kind, id, text_snapshot, content_hash, project_key, pending_since, ` + insertColumns + `)
		select '` + issueKind + `', v.id, v.text, v.hash, embeddings_owner_project_key('` + issueKind + `', v.id), v.owed_at, ` + insertValues + `
		from v
		where v.seen = '' and v.id in (select id from owned)
		on conflict (kind, id) do nothing
		returning id
	)
	select array(select id from updated union all select id from inserted),
	       array(select issue_key from live where issue_key not in (select id from owned))`
}

// writeOwedStatement writes each owed issue's row (owedWrite) as commitEmbeddings commits a
// pending row: its vector ($6), embedded at its text by the configured identity ($7), with a
// committed row's retry state and alive, since its text changed. A null vector settles a text
// with nothing to embed as settledNothingToEmbed settles one.
var writeOwedStatement = owedWrite(`$6::text[]`, `embedding`, `
	embedding = v.embedding::vector, embedded_hash = v.hash, model = $7::text, embedded_at = now(),
	attempt_count = 0, confirmed_failures = 0, next_attempt_at = now(), dead = false, dead_model = null`,
	`embedding, embedded_hash, model, embedded_at`, `v.embedding::vector, v.hash, $7::text, now()`)

// retryOwedStatement writes each owed issue's row (owedWrite) as retryRows schedules a pending
// row's retry: its attempts ($6), confirmed failures ($7), due time ($8) and death ($9), dead under
// the configured identity ($10). It keeps whatever vector and embedded_hash the row held, so the
// row waits at the issue's text, and a later scan claims it as a pending row like any other.
var retryOwedStatement = owedWrite(`$6::int[], $7::int[], $8::timestamptz[], $9::bool[]`,
	`attempts, confirmed_failures, next_attempt_at, dead`, `
	attempt_count = v.attempts, confirmed_failures = v.confirmed_failures, next_attempt_at = v.next_attempt_at,
	dead = v.dead, dead_model = case when v.dead then $10::text end`,
	`attempt_count, confirmed_failures, next_attempt_at, dead, dead_model`,
	`v.attempts, v.confirmed_failures, v.next_attempt_at, v.dead, case when v.dead then $10::text end`)

// clearOwedStatement deletes the owed rows of the issues $1 whose owed_at is still the one their
// claim read ($2), once their embeddings rows are written. It skips a row an open version insert
// holds, which moves owed_at as it commits; a row a version moved since the claim it leaves too,
// so the issue stays owed and a later claim builds its text again.
const clearOwedStatement = `
	delete from embeddings_issue_owed o` + owedRowsAsClaimed

// owedRowsAsClaimed is the condition of a write of embeddings_issue_owed o that takes the owed rows
// of the issues $1 whose owed_at is still the one their claim read ($2), skipping a row an open
// version insert holds (clearOwedStatement, extendOwedClaimStatement).
const owedRowsAsClaimed = `
	where o.issue_key in (
		select l.issue_key
		from embeddings_issue_owed l
		join unnest($1::text[], $2::timestamptz[]) as v(id, owed_at) on v.id = l.issue_key and v.owed_at = l.owed_at
		for update of l skip locked)`

// owedColumns is each of rows' id, text, hash, seen and owed_at, the first five columns of
// owedWrite's unnest.
func owedColumns(rows []pendingRow) (ids, texts, hashes, seen []string, owedAt []time.Time) {
	ids, texts, hashes, seen = make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows))
	owedAt = make([]time.Time, len(rows))
	for i, row := range rows {
		ids[i], texts[i], hashes[i], seen[i], owedAt[i] = row.id, row.text, row.contentHash, row.seen, row.owedAt
	}
	return ids, texts, hashes, seen, owedAt
}

// rowsWritten is the rows of batch whose id written names: the rows an owed write wrote.
func rowsWritten(batch []pendingRow, written []string) []pendingRow {
	done := make([]pendingRow, 0, len(written))
	for _, row := range batch {
		if slices.Contains(written, row.id) {
			done = append(done, row)
		}
	}
	return done
}

// logOwedRefusals writes store.MeaningVectorOwnerBusy's line for each issue an owed write of site
// left owed because its row or its meaning vector owner key was held (owedWrite).
func logOwedRefusals(site string, issues []string) {
	for _, issue := range issues {
		slog.Info(store.MeaningVectorOwnerBusy, "site", site, "owner", meaningOwner(issueKind, issue))
	}
}

// writeOwed writes owed issues' rows of embeddings with their texts, hashes and vectors
// (writeOwedStatement), literals[i] being rows[i]'s vector, or a null pgtype.Text for a text with
// nothing to embed, and reports how many it wrote. Each statement carries one row (statementEnd)
// and is its own implicit transaction under the owed write's bound (owedWriteBound): the server's
// whole-transaction bound on a write, with the copy of the issue's vector into its project's
// partition of meaning_vectors left to the owner repair, which writes it once the statement has
// committed, so the statement's HNSW inserts are the row's own two (embeddings_cosine and
// embeddings_cosine_issue). Before each it renews renewal's claim once that is due, and after it
// resolves the rows it wrote, as commitEmbeddings does. A statement after it deletes those rows'
// owed rows (clearOwed), so an edit that lands while the text was embedded leaves the issue owed. A
// statement that ends at its own bound leaves its issue owed and the write goes on with the next
// row, as commitEmbeddings does (leftToClaim); any other failure ends the write with its error, and
// the issues from it on stay owed. Once an owed row's claim lapses a later claim builds its text
// again, or deletes the owed row where a write whose client gave up committed after all, the
// issue's row holding its text. A write whose clear failed leaves its owed rows, which a later claim
// deletes the same way.
func writeOwed(ctx context.Context, deps Deps, rows []pendingRow, literals []pgtype.Text, renewal *claimRenewal) (written int, err error) {
	for start, end := 0, 0; start < len(rows); start = end {
		end = statementEnd(rows, start)
		batch := rows[start:end]
		ids, texts, hashes, seen, owedAt := owedColumns(batch)
		renewal.renew(ctx, statementDeadline)
		var wrote, refused []string
		err := runWithin(ctx, deps.Store.Pool, owedWriteBound, func(results pgx.BatchResults) error {
			return results.QueryRow().Scan(&wrote, &refused)
		}, writeOwedStatement, ids, texts, hashes, seen, owedAt, literals[start:end], deps.Embedder.Identity())
		logOwedRefusals("owed", refused)
		if err != nil {
			warnRolledBackRows(err, "owed", batch)
			if leftToClaim(ctx, err) {
				continue
			}
			return written, fmt.Errorf("write owed issue embeddings: %w", err)
		}
		done := rowsWritten(batch, wrote)
		written += len(done)
		renewal.resolve(done)
		if err := clearOwed(ctx, deps, done); err != nil {
			return written, err
		}
	}
	return written, nil
}

// clearOwed deletes the owed rows of rows whose owed_at is the one their claim read
// (clearOwedStatement), in one statement of its own.
func clearOwed(ctx context.Context, deps Deps, rows []pendingRow) error {
	if len(rows) == 0 {
		return nil
	}
	ids, owedAt := owedKeys(rows)
	work, cancel := context.WithTimeout(ctx, statementBound)
	defer cancel()
	if _, err := deps.Store.Pool.Exec(work, clearOwedStatement, ids, owedAt); err != nil {
		return fmt.Errorf("clear owed issue embeddings: %w", err)
	}
	return nil
}

// retryRows schedules every row in rows for another attempt, or - only when permanent is true -
// marks a row dead once its own confirmed failures reach retry.DeadLetterAttempts. The retry of a
// pending row that does not die is written to its claim alone (retryClaimStatement): the claim
// holds the row until the retry falls due, with the retry's counts, in one statement for every such
// row, which writes no row of embeddings and so makes no HNSW insert. The rows that die are marked
// dead on their rows of embeddings in one statement (deadStatement), its own implicit transaction
// under the server's bound (runBounded). A dying row that is still pending holds no vector but the
// vector of an earlier text (its embedded_hash is distinct from its content_hash), which ranks the
// item by a text it no longer has, so the death clears that vector, and the item leaves search by
// meaning until a later embedding; every HNSW index of embeddings holds only rows with a vector, so
// the row's new version enters none of them. A row another claim embedded at its text after this
// claim read it is no longer pending, and the death writes nothing to it. Each statement that fails
// leaves its rows under their claim, and the batch blocked; no retry of the retry is written.
// permanent distinguishes a row's own content failing (confirmed: a
// commitEmbeddings non-finite-vector row, or a bisection row confirmSoloFailure confirmed with a
// successful canary probe) from everything else a batch failure can mean - a whole-batch
// infrastructure failure, a throttle, a cancellation, or a solo row whose own canary probe also
// failed - none of which is ever evidence about a specific row's content.
// attempt_count advances on every call regardless, exactly as it always has (it paces the
// retry's own backoff and is the general "how many times has this been tried" count);
// confirmed_failures - a separate column, never conflated with attempt_count - advances only
// when permanent is true, so however many outage-era or throttled cycles a row passes through,
// none of them can push it toward dead on their own; only a cycle that genuinely confirms this
// row's own content is at fault ever can. A row that dies records the embedder's Identity as
// dead_model: the failure was confirmed against that model and place, so the coverage pass
// (Cover) leaves it dead while that identity is configured and re-admits it once when another is
// and has answered.
// A dead row is still visible (`select * from embeddings where dead`) and still recoverable: a
// future write to the same content (embeddings_enqueue clears both counters, dead and dead_model
// the moment content_hash changes) or a manual `update embeddings set dead = false,
// confirmed_failures = 0, next_attempt_at = now()` re-admits it to the next scan, its
// next_attempt_at at or past the pending head (pendingHeadBound). Each row's retry falls due its delay
// (nextAttempt) after the moment the queue's clock (Deps.Clock) reads as the row is stamped. A
// retry that does not die writes nothing where its claimer no longer holds the row's claim: the
// claim another scan made since is that scan's. It reports whether the batch is blocked, as the
// outbox's scanBatch reports its own.
//
// An owed issue (pendingRow.owed) has no row at its text to schedule: its retry writes the
// issue's text and hash to its row with the retry's state (retryOwedStatement), and then deletes
// its owed row (clearOwed), so the row waits as a pending row and the retries after this one are
// a pending row's.
func retryRows(ctx context.Context, deps Deps, rows []pendingRow, permanent bool) bool {
	pending, owed := splitOwed(rows)
	blocked := retryPending(ctx, deps, pending, permanent)
	if retryOwed(ctx, deps, owed, permanent) {
		blocked = true
	}
	return blocked
}

// retryStates is what a retry of each of a set of rows records (retryRows): its attempt count, its
// confirmed failures, when it falls due and whether it dies.
type retryStates struct {
	attempts, confirmedFailures []int32
	nextAttempts                []time.Time
	deads                       []bool
}

// newRetryStates is the retry of each of rows, its due time read on the queue's clock (Deps.Clock).
func newRetryStates(deps Deps, rows []pendingRow, permanent bool) retryStates {
	c := deps.clock()
	states := retryStates{
		attempts:          make([]int32, len(rows)),
		confirmedFailures: make([]int32, len(rows)),
		nextAttempts:      make([]time.Time, len(rows)),
		deads:             make([]bool, len(rows)),
	}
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
		states.attempts[i] = int32(n)
		states.confirmedFailures[i] = int32(confirmed)
		states.nextAttempts[i] = c.Now().Add(delay)
		states.deads[i] = dead
	}
	return states
}

// retryPending is retryRows for pending rows of embeddings.
func retryPending(ctx context.Context, deps Deps, rows []pendingRow, permanent bool) bool {
	if len(rows) == 0 {
		return false
	}
	states := newRetryStates(deps, rows, permanent)
	kinds, ids, hashes, claimers := claimColumns(rows)
	if err := runBounded(ctx, deps.Store.Pool, execResult, retryClaimStatement, kinds, ids, hashes, claimers,
		states.attempts, states.confirmedFailures, states.nextAttempts, states.deads); err != nil {
		warnRolledBackRows(err, "retry", rows)
		if !errors.Is(err, errLockRefused) || ctx.Err() != nil {
			slog.Error("dispatch embedqueue: schedule retry", "rows", len(rows), "error", err)
			return true
		}
	}
	var dying []pendingRow
	var dyingAttempts, dyingFailures []int32
	for i, row := range rows {
		if states.deads[i] {
			dying = append(dying, row)
			dyingAttempts = append(dyingAttempts, states.attempts[i])
			dyingFailures = append(dyingFailures, states.confirmedFailures[i])
		}
	}
	if len(dying) == 0 {
		return false
	}
	kinds, ids, hashes, _ = claimColumns(dying)
	var heldKinds, heldIDs []string
	err := runBounded(ctx, deps.Store.Pool, func(results pgx.BatchResults) error {
		return results.QueryRow().Scan(&heldKinds, &heldIDs)
	}, deadStatement, kinds, ids, hashes, dyingAttempts, dyingFailures, deps.Embedder.Identity())
	logHeldRows("retry", heldKinds, heldIDs)
	if err != nil {
		warnRolledBackRows(err, "retry", dying)
		if !errors.Is(err, errLockRefused) || ctx.Err() != nil {
			slog.Error("dispatch embedqueue: mark dead", "rows", len(dying), "error", err)
			return true
		}
	}
	return false
}

// retryClaimStatement writes the retry of each row of unnest($1 kinds, $2 ids, $3 content_hashes,
// $4 claimers, $5 attempts, $6 confirmed failures, $7 due times, $8 deaths) that does not die to
// its claim, where its claimer still holds it at its text: the claim holds the row until the retry
// falls due, with the retry's counts, which the next claim of the same text reads. It takes the
// claims FOR UPDATE SKIP LOCKED, so it waits for no other transaction's.
const retryClaimStatement = `
	with v as (
		select * from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::int[], $6::int[], $7::timestamptz[], $8::bool[])
		  as v(kind, id, content_hash, claimer, attempts, confirmed_failures, next_attempt_at, dead)
		where not dead
	),
	held as materialized (
		select c.kind, c.id from embeddings_claims c
		join v on c.kind = v.kind and c.id = v.id and c.content_hash = v.content_hash and c.claimer = v.claimer
		for update of c skip locked
	)
	update embeddings_claims c
	set claimed_until = v.next_attempt_at, attempt_count = v.attempts, confirmed_failures = v.confirmed_failures
	from v join held h on h.kind = v.kind and h.id = v.id
	where c.kind = v.kind and c.id = v.id`

// deadStatement marks dead each row of unnest($1 kinds, $2 ids, $3 content_hashes, $4 attempts,
// $5 confirmed failures) that is still pending at its content_hash, dead under the configured
// identity ($6), clears the vector of an earlier text the row may still hold (retryRows says why),
// and deletes its claim; it writes no next_attempt_at, which embeddings_pending no longer lists the
// row by. A row embedded at its text since its claim read it, by another claim's commit once this
// claim lapsed, holds the vector of its text and is done: the statement writes nothing to it, so it
// stays alive with its vector, and no update re-inserts that vector into an HNSW index. locked
// takes the rows FOR UPDATE SKIP LOCKED, and the claims too, so it waits for no row another
// transaction holds (an owner repair of a build before 20261215120225 holds an owner's rows FOR
// SHARE); the lock re-reads a row a commit changed since the statement began, and drops it once
// embedded. Clearing a vector runs the clear trigger, which takes the row's meaning vector owner
// key, so owned keeps a row holding a vector of a kind meaning_vectors copies only where the
// statement holds that key too, tried without waiting (store.MeaningVectorOwnerTry). It answers, as
// heldRows does, the rows still pending at their content_hash that another transaction held or
// whose key it was refused, which it wrote nothing to.
var deadStatement = `
	with v as (
		select * from unnest($1::text[], $2::text[], $3::text[], $4::int[], $5::int[])
		  as v(kind, id, content_hash, attempts, confirmed_failures)
	),
	locked as materialized (
		select e.kind, e.id, e.embedding is not null as holds_vector
		from v join embeddings e on e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
		where e.embedded_hash is distinct from e.content_hash
		for update of e skip locked
	),
	owned as materialized (
		select kind, id from locked
		where not holds_vector or kind not in ` + store.MeaningVectorKindList + ` or ` + store.MeaningVectorOwnerTry("kind", "id") + `
	),
	changed as (
		update embeddings e
		set attempt_count = v.attempts, confirmed_failures = v.confirmed_failures, dead = true, dead_model = $6::text,
		    embedding = null, model = null, embedded_hash = null, embedded_at = null
		from v join owned o on o.kind = v.kind and o.id = v.id
		where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
		returning e.kind, e.id
	),
	released as (
		delete from embeddings_claims c
		where (c.kind, c.id) in (
			select r.kind, r.id from embeddings_claims r join changed w on w.kind = r.kind and w.id = r.id
			for update of r skip locked)
	)
	select coalesce(array_agg(v.kind order by v.kind, v.id), '{}'), coalesce(array_agg(v.id order by v.kind, v.id), '{}') from v
	where (v.kind, v.id) not in (select kind, id from owned)
	  and exists (select from embeddings e where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
	    and e.embedded_hash is distinct from e.content_hash)`

// heldRows ends a statement over v (kind, id, content_hash) that writes only the rows locked takes
// FOR UPDATE SKIP LOCKED, so it waits for no row another transaction holds (an owner repair of a
// build before 20261215120225 holds an owner's rows FOR SHARE): it answers, as two arrays, the
// kinds and ids of v's rows that still hold their content_hash and that another transaction held,
// which the statement wrote nothing to and leaves for the next pass.
const heldRows = `select coalesce(array_agg(v.kind order by v.kind, v.id), '{}'), coalesce(array_agg(v.id order by v.kind, v.id), '{}') from v
	where (v.kind, v.id) not in (select kind, id from locked)
	  and exists (select from embeddings e where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash)`

// logHeldRows writes store.MeaningVectorOwnerBusy's line, with site, for each row a statement found
// held and left for the next pass (heldRows).
func logHeldRows(site string, kinds, ids []string) {
	for index, kind := range kinds {
		slog.Info(store.MeaningVectorOwnerBusy, "site", site, "owner", meaningOwner(kind, ids[index]))
	}
}

// retryOwed is retryRows for owed issues: each statement writes one row (retryOwedStatement), its
// text with the retry's state, a row that still holds an earlier vector being inserted into its
// HNSW indexes again as any write of a new text to a row is, and a statement after it deletes the
// owed rows of the rows it wrote (clearOwed). The row then waits as a pending row, at its
// next_attempt_at, which a claim honours (claimStatement).
func retryOwed(ctx context.Context, deps Deps, rows []pendingRow, permanent bool) bool {
	states := newRetryStates(deps, rows, permanent)
	for start, end := 0, 0; start < len(rows); start = end {
		end = statementEnd(rows, start)
		batch := rows[start:end]
		ids, texts, hashes, seen, owedAt := owedColumns(batch)
		var wrote, refused []string
		err := runBounded(ctx, deps.Store.Pool, func(results pgx.BatchResults) error {
			return results.QueryRow().Scan(&wrote, &refused)
		}, retryOwedStatement, ids, texts, hashes, seen, owedAt,
			states.attempts[start:end], states.confirmedFailures[start:end], states.nextAttempts[start:end], states.deads[start:end],
			deps.Embedder.Identity())
		logOwedRefusals("owed-retry", refused)
		if err != nil {
			warnRolledBackRows(err, "retry", batch)
			if errors.Is(err, errLockRefused) && ctx.Err() == nil {
				continue
			}
		} else {
			err = clearOwed(ctx, deps, rowsWritten(batch, wrote))
		}
		if err != nil {
			slog.Error("dispatch embedqueue: schedule retry of owed issues", "rows", len(rows)-start, "error", err)
			return true
		}
	}
	return false
}

// nextAttempt is the attempt count a retry of row records and how long after the retry is written
// it falls due (retry.Delay): retryRows schedules each row's retry by it, and warnThrottledGroup
// names it.
func nextAttempt(row pendingRow) (attempt int, delay time.Duration) {
	attempt = row.attempts + 1
	return attempt, retry.Delay(attempt)
}
