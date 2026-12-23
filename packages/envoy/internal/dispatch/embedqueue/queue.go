// Package embedqueue processes the text waiting in embedding_queue for Dispatch's meaning search.
// One holder drains it while the fleet gate is on, without a database transaction open during
// model calls. A result is written only while that holder and the item's text are still current.
package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

// WakeChannel carries commit notifications for text that may need embedding.
const WakeChannel = "dispatch_embeddings"

const (
	// retryInterval is the scan loop's pace, the period of the ticker it replaced: scans a wake
	// asks for start at least this far apart (duty.WokenLoop.MinGap), and a scan's own next due
	// time is never sooner than this after it ends, so no path scans more often than that ticker
	// did. A throttled batch waits this long plus its backoff before the next.
	retryInterval = 5 * time.Second
	// HoldName is the duty that serializes the fleet's embedding queue.
	HoldName = "dispatch-embed-queue"
	// callBound matches Azure's request timeout and bounds Bedrock's calls too.
	callBound = 60 * time.Second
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
	// Leases takes and renews Run's hold and reads the fleet gate while the holder idles.
	Leases *pgxpool.Pool
	// Holder identifies the hold already taken by a caller of ProcessBatch or Cover.
	// Run takes its own hold.
	Holder uuid.UUID
	// Wake carries dispatch_embeddings notifications, including the listener's wake after
	// reconnecting. The boot scan and due timers do not wait for a listener to connect.
	Wake <-chan struct{}
	// ReleaseTimeout bounds Run's release of its hold as it stops: zero, as every deployment
	// leaves it, is two seconds (maxReleaseTimeout), and a larger value is cut to that, so it can
	// only shorten the release (releaseBound). cmd/dispatch sets it in a test process
	// (DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT), since a test whose database stops answering at
	// shutdown waits the release out before the process exits.
	ReleaseTimeout time.Duration
	// Clock is the time the queue's own timers, waits and stamps run on: the scan loop's one
	// timer and its gap (duty.WokenLoop.Clock), the floor a scan pass holds its due time to
	// (scanPass), the pauses between batches and after a throttle (scan), the pace's limiter and
	// its wait (Paced), a reservation's wait on the shared token budget, each Embed call's bound
	// (embed.Bounded), retry stamps, and coverage rechecks. It defaults to clock.Real().
	// The database stamps its own times, including the hold's expiry.
	Clock clock.Clock
	// proven records that an Embed call this process's queue made has succeeded (embedDocuments
	// records it), which is what lets Cover act on rows another identity left with no canary of
	// its own, and what wakes Run's coverage loop to run the identity steps a pass skipped. Run
	// gives its two loops one between them, since each holds a copy of Deps; it is nil for a
	// caller that builds Deps itself (a test calling ProcessBatch or Cover directly), which then
	// records nothing, so each such Cover proves the embedder with its own canary.
	proven *proof
	// enqueued merges listener wakes with coverage repairs made in this process.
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
	// pace is the shared model-call rate limiter Paced installs. Canaries use it too.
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

// embedDocuments bounds each model call and records the first successful answer.
func (d Deps) embedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var vectors [][]float32
	var err error
	if d.pace != nil {
		vectors, err = d.pace.EmbedAfter(ctx, texts, embed.InputDocument, d.clock().Sleep)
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
// (relayed while Run holds the queue), without blocking: one signal waiting in the buffer already
// earns the scan.
func (d Deps) signalEnqueued() {
	if d.enqueued == nil {
		return
	}
	select {
	case d.enqueued <- struct{}{}:
	default:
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
	nothing, stored             bool
}

type pendingKey struct{ kind, id, hash string }

func (row pendingRow) key() pendingKey { return pendingKey{row.kind, row.id, row.contentHash} }

var errQueueGateOff = errors.New("the embedding queue gate is off")

// errIdentityInactive ends a hold whose process's embedder identity is no longer the active one:
// batchReady refuses every batch of such a process, so keeping the hold would embed nothing.
var errIdentityInactive = errors.New("this process's embedder identity is no longer the active one")

func (d Deps) batchReady(ctx context.Context) (bool, error) {
	gate, err := upkeep.ReadGate(ctx, d.Store.Pool)
	if err != nil || !gate.On {
		return false, err
	}
	if err := duty.CheckHolder(ctx, d.Store.Pool, HoldName, d.Holder, false); err != nil {
		return false, err
	}
	active, _, err := d.embedderActive(ctx)
	return active, err
}

// ProcessBatch processes one due batch under the caller's hold. Blank texts are settled
// without calling the model, and so is a text its vector row already holds (settleStored). The
// counts describe what this batch stored or settled versus failed.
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
	if ready, err := deps.batchReady(ctx); err != nil || !ready {
		return 0, 0, false, false, err
	}
	rows, err := scanPending(ctx, deps, nil)
	if err != nil {
		return 0, 0, false, false, err
	}
	rows, settled, err := settleStored(ctx, deps, rows)
	if err != nil {
		return 0, 0, false, false, err
	}
	succeeded, failed, blocked, throttled, err = processRows(ctx, deps, rows)
	return settled + succeeded, failed, blocked, throttled, err
}

func processRows(ctx context.Context, deps Deps, rows []pendingRow) (succeeded, failed int, blocked, throttled bool, err error) {
	settled := 0
	if slices.ContainsFunc(rows, func(row pendingRow) bool { return row.nothing }) {
		// Keep the coordinator's selection intact until it releases the in-flight keys.
		texts := make([]pendingRow, 0, len(rows)-1)
		var blanks []pendingRow
		for _, row := range rows {
			if row.nothing {
				blanks = append(blanks, row)
			} else {
				texts = append(texts, row)
			}
		}
		settled, err = storeQueued(ctx, deps, blanks, nil, false)
		if err != nil {
			return 0, 0, false, false, err
		}
		rows = texts
	}
	result := embedRows(ctx, deps, rows)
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
func embedRows(ctx context.Context, deps Deps, rows []pendingRow) bisectResult {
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
		reserveTokens(ctx, deps, group.tokens, limits.BackgroundTokensPerMinute)
		vectors, err := deps.embedDocuments(ctx, texts)
		if err != nil {
			groupResult := handleGroupFailure(ctx, deps, group.rows, err)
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
func handleGroupFailure(ctx context.Context, deps Deps, group []pendingRow, err error) bisectResult {
	if embed.IsThrottled(err) {
		return bisectResult{retry: group, throttled: true, throttledGroups: []throttledGroup{{rows: group, err: err}}}
	}
	if ctx.Err() != nil {
		return bisectResult{retry: group}
	}
	if len(group) == 1 {
		return confirmSoloFailure(ctx, deps, group, err)
	}
	return bisectSplit(ctx, deps, group)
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
func bisectSplit(ctx context.Context, deps Deps, rows []pendingRow) bisectResult {
	mid := len(rows) / 2
	left := embedRows(ctx, deps, rows[:mid])
	if left.err != nil {
		return left
	}
	right := embedRows(ctx, deps, rows[mid:])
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
// row's own failure and dead-letter). The queue settles it without a model call, and the
// coverage report does not count it.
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

// scanPending reads through embedding_queue_due without changing any row. At most len(inFlight)
// rows at the head can already be reserved, so read only that many extra. A row whose vector row
// already holds a vector of its queued text for this embedder (vectorHoldsQueuedText) is read as
// stored, without its text, for settleStored.
func scanPending(ctx context.Context, deps Deps, inFlight map[pendingKey]struct{}) ([]pendingRow, error) {
	limit := deps.Embedder.Limits().MaxBatchTexts
	rows, err := deps.Store.Pool.Query(ctx, `select q.kind, q.id, case when s.stored then '' else q.text_snapshot end,
		q.content_hash, q.attempt_count, q.confirmed_failures, `+nothingToEmbed("q.text_snapshot")+`, s.stored
		from embedding_queue q left join embeddings e on e.kind = q.kind and e.id = q.id
			cross join lateral (select coalesce(`+vectorHoldsQueuedText("$2")+`, false) as stored) s
		where not q.dead and q.next_attempt_at <= now()
		order by q.next_attempt_at, q.kind, q.id limit $1`, limit+len(inFlight), deps.Embedder.Identity())
	if err != nil {
		return nil, fmt.Errorf("read due embeddings: %w", err)
	}
	defer rows.Close()
	var pending []pendingRow
	for len(pending) < limit && rows.Next() {
		var row pendingRow
		if err := rows.Scan(&row.kind, &row.id, &row.text, &row.contentHash, &row.attempts, &row.confirmedFailures, &row.nothing, &row.stored); err != nil {
			return nil, err
		}
		if _, busy := inFlight[row.key()]; !busy {
			pending = append(pending, row)
		}
	}
	return pending, rows.Err()
}

// reserveTokens draws from the shared embeddings_rate_limit token bucket (migration 0078).
// The quota belongs to the deployment, including during a roll. If a reservation leaves debt,
// wait for the bucket to refill that amount before calling.
func reserveTokens(ctx context.Context, deps Deps, tokens, ceilingPerMinute int) {
	var available float64
	if err := deps.Store.Pool.QueryRow(ctx, `
		update embeddings_rate_limit
		set tokens_available = least($2::double precision, tokens_available + extract(epoch from now() - last_refill_at) * ($2::double precision / 60.0)) - $1::double precision,
		    last_refill_at = now()
		returning tokens_available
	`, float64(tokens), float64(ceilingPerMinute)).Scan(&available); err != nil {
		slog.Error("dispatch embedqueue: background token-budget reservation failed", "error", err)
		return
	}
	if available < 0 {
		wait := time.Duration(-available / (float64(ceilingPerMinute) / 60.0) * float64(time.Second))
		_ = deps.clock().Sleep(ctx, wait)
	}
}

func reserveBackgroundTokens(ctx context.Context, deps Deps, texts []string) {
	reserveTokens(ctx, deps, embed.EstimateTokens(texts), deps.Embedder.Limits().BackgroundTokensPerMinute)
}

// commitChunkRows is the most rows one store transaction writes (storeQueued). Each stored row of
// a searchable kind is copied into its project's meaning-vector partition by the row's trigger
// (store migration 20261212052520), and once that partition's HNSW graph is built each copy is
// also a graph insert inside the store's transaction, which holds its rows' owner, slot and vector
// row locks to its commit: about 59 ms a vector on the 149,057-row INFRA graph of the
// production-count prototype, and about 276 ms (median) on a 149,057-row graph of random vectors
// on a loaded test server, where a full batch of 96 in one statement took 26.5 s and a statement
// of three rows 0.85 s (p90 0.91 s). The store README's meaning-vector section has the
// measurement.
const commitChunkRows = 3

// commitEmbeddings stores each row whose vector is finite, commitChunkRows rows per store, and
// answers how many the database recorded. Each chunk is a store of its own (storeQueued): its own
// transaction, fenced by the hold and the gate, which takes only that chunk's locks and releases
// them at its commit, so a write of an item waits on at most one chunk's graph inserts. A failed
// chunk leaves the earlier chunks stored and its own rows and the later chunks' queued, for the
// next scan. A row whose vector came back non-finite (NaN or +/-Inf) is answered as permanent,
// unstored.
func commitEmbeddings(ctx context.Context, deps Deps, rows []pendingRow, vectors [][]float32) (succeeded int, permanent []pendingRow, err error) {
	var valid []pendingRow
	literals := make([]string, 0, len(rows))
	for i, row := range rows {
		vector := vectors[i]
		if slices.ContainsFunc(vector, func(f float32) bool {
			return math.IsNaN(float64(f)) || math.IsInf(float64(f), 0)
		}) {
			if len(permanent) == 0 {
				valid = make([]pendingRow, 0, len(rows)-1)
				valid = append(valid, rows[:i]...)
			}
			permanent = append(permanent, row)
			continue
		}
		if len(permanent) != 0 {
			valid = append(valid, row)
		}
		literals = append(literals, embed.Literal(vector))
	}
	if len(permanent) == 0 {
		valid = rows
	}
	for start := 0; start < len(valid); start += commitChunkRows {
		end := min(start+commitChunkRows, len(valid))
		n, err := storeQueued(ctx, deps, valid[start:end], literals[start:end], false)
		succeeded += n
		if err != nil {
			return succeeded, permanent, err
		}
	}
	return succeeded, permanent, nil
}

// nextAttempt is the attempt count a retry of row records and how long after the retry is written
// it falls due (retry.Delay): retryRows schedules each row's retry by it, and warnThrottledGroup
// names it.
func nextAttempt(row pendingRow) (attempt int, delay time.Duration) {
	attempt = row.attempts + 1
	return attempt, retry.Delay(attempt)
}
