package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

// WakeChannel is the LISTEN channel on which a transaction that queues a text wakes the embedding queue's holder.
const WakeChannel = "dispatch_embeddings"

const (
	retryInterval = 5 * time.Second
	// HoldName names the hold (duty.Hold) under which one process at a time embeds the queued texts.
	HoldName   = "dispatch-embed-queue"
	callBound  = 60 * time.Second
	batchPause = 200 * time.Millisecond
)

// Deps is what a process needs to embed the queued texts. A nil Embedder takes no hold.
type Deps struct {
	Store          *store.Store
	Embedder       embed.Embedder
	Leases         upkeep.Leases
	Holder         uuid.UUID
	Wake           <-chan struct{}
	ReleaseTimeout time.Duration
	Clock          clock.Clock
	proven         *proof
	unrecorded     *unrecordedFailures
	ready          *readiness
	enqueued       chan struct{}
	pace           *embed.RateLimitedEmbedder
	depsHooks
}

func (d Deps) clock() clock.Clock {
	if d.Clock == nil {
		return clock.Real()
	}
	return d.Clock
}

// Paced gives d one rate limit for all of its model calls. Without it each call has only its own time bound.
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

func (d Deps) embedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var vectors [][]float32
	var err error
	if d.pace != nil {
		vectors, err = d.pace.Embed(ctx, texts, embed.InputDocument)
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

func batchBackoff(draw func(n int64) int64) retry.Backoff {
	return retry.Backoff{Base: retry.BaseDelay, Cap: retry.MaxDelay, Jitter: retry.AddUpToCeilingOver(2, draw)}
}

type pendingRow struct {
	kind, id, text, contentHash string
	attempts, confirmedFailures int
	pendingSince                time.Time
	nothing, stored             bool
}

type pendingKey struct{ kind, id, hash string }

func (row pendingRow) key() pendingKey { return pendingKey{row.kind, row.id, row.contentHash} }

var errQueueGateOff = errors.New("the embedding queue gate is off")

var errIdentityInactive = errors.New("this process's embedder identity is no longer the active one")

type readiness struct{ asked atomic.Pointer[time.Time] }

func (r *readiness) keep(asked time.Time) {
	if r != nil {
		r.asked.Store(&asked)
	}
}

func (r *readiness) stands(now time.Time) bool {
	if r == nil {
		return false
	}
	asked := r.asked.Load()
	return asked != nil && now.Sub(*asked) < gateInterval
}

func (d Deps) askReady(ctx context.Context, db upkeep.Leases) error {
	asked := d.clock().Now()
	if err := d.checkActive(ctx, db); err != nil {
		return err
	}
	if err := duty.CheckHolder(ctx, db, HoldName, d.Holder, false); err != nil {
		return err
	}
	d.ready.keep(asked)
	return nil
}

func (d Deps) batchReady(ctx context.Context) (bool, error) {
	if d.ready.stands(d.clock().Now()) {
		return true, nil
	}
	err := d.askReady(ctx, d.Store.Pool)
	if inactive(err) {
		return false, nil
	}
	return err == nil, err
}

type dueBatch struct {
	rows             []pendingRow
	last             scanCursor
	scanned, settled int
}

func nextBatch(ctx context.Context, deps Deps, inFlight map[pendingKey]struct{}, after scanCursor) (dueBatch, error) {
	batch := dueBatch{last: after}
	if ready, err := deps.batchReady(ctx); err != nil || !ready {
		return batch, err
	}
	var err error
	if batch.rows, batch.last, err = scanPending(ctx, deps, inFlight, after); err != nil {
		return batch, err
	}
	batch.scanned = len(batch.rows)
	if batch.rows, err = withoutHeldOwners(ctx, deps, batch.rows); err != nil {
		return batch, err
	}
	batch.rows, batch.settled, err = settleStored(ctx, deps, recordKeptFailures(ctx, deps, batch.rows))
	return batch, err
}

func processRows(ctx context.Context, deps Deps, rows []pendingRow) (succeeded, failed int, blocked, throttled bool, err error) {
	settled := 0
	if slices.ContainsFunc(rows, func(row pendingRow) bool { return row.nothing }) {
		texts := make([]pendingRow, 0, len(rows)-1)
		var blanks []pendingRow
		for _, row := range rows {
			if row.nothing {
				blanks = append(blanks, row)
			} else {
				texts = append(texts, row)
			}
		}
		settled, _, err = storeQueued(ctx, deps, blanks, nil, false)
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
		_, blocked = retryRows(ctx, deps, result.permanent, true)
	}
	if len(result.retry) > 0 {
		retried, unwritten := retryRows(ctx, deps, result.retry, false)
		if !unwritten {
			for _, group := range result.throttledGroups {
				warnThrottledGroup(group, retried)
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

func warnThrottledGroup(group throttledGroup, retried map[pendingKey]int) {
	rows := slices.DeleteFunc(slices.Clone(group.rows), func(row pendingRow) bool { return retried[row.key()] == 0 })
	if len(rows) == 0 {
		return
	}
	first := rows[0]
	slog.Warn("dispatch embedqueue: the model service throttled a group; it is retried whole, counted against no row",
		"rows", len(rows), "kind", first.kind, "id", first.id, "attempt", retried[first.key()], "retryIn", retryDelay(first), "error", group.err)
}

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

type scanCursor struct {
	due      pgtype.Timestamptz
	kind, id string
}

var scanStart = scanCursor{due: pgtype.Timestamptz{InfinityModifier: pgtype.NegativeInfinity, Valid: true}}

func scanPending(ctx context.Context, deps Deps, inFlight map[pendingKey]struct{}, after scanCursor) ([]pendingRow, scanCursor, error) {
	limit := deps.Embedder.Limits().MaxBatchTexts
	rows, err := deps.Store.Pool.Query(ctx, `select q.next_attempt_at, q.kind, q.id, case when s.stored then '' else left(q.text_snapshot, `+strconv.Itoa(embed.MaxInputRunes)+`) end,
		q.content_hash, q.attempt_count, q.confirmed_failures, q.pending_since, `+nothingToEmbed("q.text_snapshot")+`, s.stored
		from embedding_queue q left join embeddings e on e.kind = q.kind and e.id = q.id
			cross join lateral (select coalesce(`+vectorHoldsQueuedText("$2")+`, false) as stored) s
		where not q.dead and q.next_attempt_at <= now() and (q.next_attempt_at, q.kind, q.id) > ($3, $4, $5)
		order by q.next_attempt_at, q.kind, q.id limit $1`, limit+len(inFlight), deps.Embedder.Identity(), after.due, after.kind, after.id)
	if err != nil {
		return nil, after, fmt.Errorf("read due embeddings: %w", err)
	}
	defer rows.Close()
	var pending []pendingRow
	last := after
	for len(pending) < limit && rows.Next() {
		var row pendingRow
		if err := rows.Scan(&last.due, &row.kind, &row.id, &row.text, &row.contentHash, &row.attempts, &row.confirmedFailures, &row.pendingSince, &row.nothing, &row.stored); err != nil {
			return nil, after, err
		}
		last.kind, last.id = row.kind, row.id
		if _, busy := inFlight[row.key()]; !busy {
			pending = append(pending, row)
		}
	}
	return pending, last, rows.Err()
}

func withoutHeldOwners(ctx context.Context, deps Deps, rows []pendingRow) ([]pendingRow, error) {
	kept, err := takeItemOwners(ctx, deps.Store.Pool, rows)
	if err != nil {
		return nil, fmt.Errorf("read which due items' owners another writer holds: %w", err)
	}
	return keepOnly(rows, kept), nil
}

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

const commitChunkRows = 3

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
		n, _, err := storeQueued(ctx, deps, valid[start:end], literals[start:end], false)
		succeeded += n
		if err != nil {
			return succeeded, permanent, err
		}
	}
	return succeeded, permanent, nil
}

func retryDelay(row pendingRow) time.Duration { return retry.Delay(row.attempts + 1) }
