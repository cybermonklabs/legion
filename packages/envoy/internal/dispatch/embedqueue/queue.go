// Package embedqueue durably retries the model service's embedding calls for Dispatch's meaning
// search, on whichever place (Bedrock or Azure AI Foundry) the deployment configures. A write's
// AFTER INSERT/UPDATE trigger (0073-0077, and 0140's on a new version of an issue's spec) upserts a
// pending row into embeddings with the latest text and a hash of it in the same transaction as the
// write, and announces it on dispatch_embeddings (0151); this package's scan loop, woken by that
// announcement, embeds whatever that enqueue left pending, with the same claim-then-retry shape as
// the event outbox
// (internal/dispatch/outbox): a write never fails because the embedder did, since the model
// service is never called inside the enqueueing transaction. A text with nothing to embed
// (nothingToEmbed) is settled with no vector and no model call instead. The coverage pass
// (coverage.go) adds what no trigger saw - items written before the triggers existed or with them
// off - and, once the configured embedder has answered, drops vectors another model or place
// made, so the server keeps meaning search's coverage itself. Every server process runs both, but
// only a process whose embedder has the one active identity (active.go) embeds or drops anything,
// so two processes configured with different embedders do not undo each other's work.
package embedqueue

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// WakeChannel is the Postgres notification channel embeddings_enqueue announces on each time it
// writes a row (migration 0151): the channel whose pglisten.Hub wake the server passes as
// Deps.Wake.
const WakeChannel = "dispatch_embeddings"

const (
	retryInterval = 5 * time.Second
	claimWindow   = 2 * time.Minute
	batchPause    = 200 * time.Millisecond
)

// Deps are the durable state and embedding dependencies for the queue.
type Deps struct {
	Store          *store.Store
	Embedder       embed.Embedder
	Wake           <-chan struct{}
	Clock          clock.Clock
	proven         *proof
	enqueued       chan struct{}
	idle           func()
	coverageParked func(awaitingAnswer bool)
	scanWaiting    func(at time.Time, ok bool)
	pace           *embed.RateLimitedEmbedder
}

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

func (p *proof) answered() <-chan struct{} {
	if p == nil {
		return nil
	}
	return p.done
}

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

func (d Deps) embedderProven() bool {
	select {
	case <-d.proven.answered():
		return true
	default:
		return false
	}
}

func (d Deps) signalEnqueued() {
	if d.enqueued == nil {
		return
	}
	select {
	case d.enqueued <- struct{}{}:
	default:
	}
}

// Run drains pending embeddings at startup, when a write enqueues work, and when a pending row's
// retry or unrenewed claim (claimWindow) falls due. The server listens on WakeChannel:
// embeddings_enqueue and embeddings_enqueue_window (both defined by migration 20261109120000)
// notify only for a new row or a changed text hash. The coverage pass (Cover) wakes the queue
// in-process when it writes pending rows. Scans start at least retryInterval apart. After a scan,
// scanPass schedules the earliest pending row, no sooner than retryInterval from then. A
// throttled batch waits retryInterval plus batchBackoff. An idle scan arms no timer and sends
// no statement.
// Cover also runs at startup, so content no trigger saw is embedded. The pass runs separately:
// it can take a while on a large database, and the scan keeps draining what it has already added
// meanwhile. Each loop gets a connection mark of its own (poolguard.ForConcurrentRead): the pool
// refuses a caller a second connection while its mark says it holds one, so loops sharing one
// mark would refuse each other whenever the other had a cursor open. It returns once ctx is
// cancelled and both loops have stopped. Both loops share one record of whether the embedder has
// answered yet (Deps.proven): a batch the scan loop embeds proves it for the pass. Run does
// nothing when deps.Embedder is nil: Dispatch with no place configured, or one that could not be
// built at boot, never starts either loop, and the next boot with an embedder covers everything
// left behind.
//
// Only the active embedder identity can claim or embed (embedderActive). The scan takes no pass
// lease: scanPending claims rows with FOR UPDATE SKIP LOCKED and sets next_attempt_at to keep
// concurrent scans off them. Its timer and gaps run on Deps.Clock.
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

const nextPendingDue = `
	select min(next_attempt_at) from embeddings
	where embedded_hash is distinct from content_hash and not dead`

func scanPass(ctx context.Context, deps Deps) time.Time {
	scan(ctx, deps)
	floor := deps.clock().Now().Add(retryInterval)
	var due *time.Time
	if err := deps.Store.Pool.QueryRow(ctx, nextPendingDue).Scan(&due); err != nil {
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

type bisectResult struct {
	succeeded       int
	permanent       []pendingRow
	retry           []pendingRow
	throttled       bool
	throttledGroups []throttledGroup
	err             error
}

type throttledGroup struct {
	rows []pendingRow
	err  error
}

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

func warnThrottledGroup(group throttledGroup) {
	first := group.rows[0]
	attempt, delay := nextAttempt(first)
	slog.Warn("dispatch embedqueue: the model service throttled a group; it is retried whole, counted against no row",
		"rows", len(group.rows), "kind", first.kind, "id", first.id, "attempt", attempt, "retryIn", delay, "error", group.err)
}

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

type budgetedGroup struct {
	rows   []pendingRow
	tokens int
}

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

func nothingToEmbed(expr string) string {
	return "(" + expr + " !~ " + somethingToEmbedPattern + ")"
}

func somethingToEmbed(expr string) string {
	return expr + " ~ " + somethingToEmbedPattern
}

const somethingToEmbedPattern = `'[^[:space:]]'`

func settledNothingToEmbed(identity string) string {
	return `embedding = null, embedded_hash = e.content_hash, model = ` + identity + `::text, embedded_at = now(),
		attempt_count = 0, confirmed_failures = 0, dead = false, dead_model = null, next_attempt_at = now()`
}

func scanPending(ctx context.Context, deps Deps) (pending []pendingRow, settled int, err error) {
	scan := func(rows pgx.Rows) error {
		for rows.Next() {
			var row pendingRow
			var wasSettled bool
			if err := rows.Scan(&wasSettled, &row.kind, &row.id, &row.text, &row.contentHash, &row.attempts, &row.confirmedFailures); err != nil {
				return err
			}
			if wasSettled {
				settled++
				continue
			}
			pending = append(pending, row)
		}
		return rows.Err()
	}
	if err := boundOnPool(ctx, deps, scanStatementTimeout, scan, `
		with head as (
			select kind, id, `+nothingToEmbed("text_snapshot")+` as nothing from embeddings
			where embedded_hash is distinct from content_hash
			  and next_attempt_at <= now()
			  and not dead
			order by next_attempt_at, kind, id
			limit $1
			for update skip locked
		),
		settled as (
			update embeddings e set `+settledNothingToEmbed("$3")+`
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
	`, deps.Embedder.Limits().MaxBatchTexts, claimWindow, deps.Embedder.Identity()); err != nil {
		return nil, 0, fmt.Errorf("scan pending embeddings: %w", err)
	}
	return pending, settled, nil
}

const (
	scanStatementTimeout   = 140 * time.Second
	commitStatementTimeout = 110 * time.Second
)

func boundOnPool(ctx context.Context, deps Deps, bound time.Duration, read func(pgx.Rows) error, sql string, args ...any) error {
	batch := &store.Batch{}
	batch.Queue(store.StatementTimeoutConfig(bound))
	batch.Queue(sql, args...).Query(read)
	return batch.Send(ctx, deps.Store.Pool).Close()
}

const commitChunkRows = 3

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
	for start := 0; start < len(kinds); start += commitChunkRows {
		end := min(start+commitChunkRows, len(kinds))
		n, err := commitEmbeddingChunk(ctx, deps, kinds[start:end], ids[start:end], hashes[start:end], literals[start:end])
		succeeded += n
		if err != nil {
			return succeeded, permanent, err
		}
	}
	if raced := len(kinds) - succeeded; raced > 0 {
		slog.Info("dispatch embedqueue: skipped committing a stale embedding (a write changed the row's text first)", "count", raced)
	}
	return succeeded, permanent, nil
}

func commitEmbeddingChunk(ctx context.Context, deps Deps, kinds, ids, hashes, literals []string) (int, error) {
	recorded := 0
	read := func(rows pgx.Rows) error {
		for rows.Next() {
			var discard string
			if err := rows.Scan(&discard); err != nil {
				return err
			}
			recorded++
		}
		return rows.Err()
	}
	if err := boundOnPool(ctx, deps, commitStatementTimeout, read, `
		update embeddings e
		set embedding = v.embedding::vector, embedded_hash = e.content_hash, model = $5,
		    embedded_at = now(), attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
		from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as v(kind, id, content_hash, embedding)
		where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
		returning e.kind
	`, kinds, ids, hashes, literals, deps.Embedder.Identity()); err != nil {
		return 0, fmt.Errorf("commit embeddings: %w", err)
	}
	return recorded, nil
}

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
	_, err := deps.Store.Pool.Exec(ctx, `
		update embeddings e
		set attempt_count = v.attempts, confirmed_failures = v.confirmed_failures,
		    next_attempt_at = v.next_attempt_at, dead = v.dead,
		    dead_model = case when v.dead then $8::text end
		from unnest($1::text[], $2::text[], $3::text[], $4::int[], $5::int[], $6::timestamptz[], $7::bool[])
		  as v(kind, id, content_hash, attempts, confirmed_failures, next_attempt_at, dead)
		where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
	`, kinds, ids, hashes, attempts, confirmedFailures, nextAttempts, deads, deps.Embedder.Identity())
	if err != nil {
		slog.Error("dispatch embedqueue: schedule retry", "rows", len(rows), "error", err)
		return true
	}
	return false
}

func nextAttempt(row pendingRow) (attempt int, delay time.Duration) {
	attempt = row.attempts + 1
	return attempt, retry.Delay(attempt)
}
