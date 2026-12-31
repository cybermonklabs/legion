package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReceiptFetchWait is the receipt intake's pull expiry.
const ReceiptFetchWait = time.Second

// ReceiptCoverageChannel wakes readers after the intake records a fetch outcome.
const ReceiptCoverageChannel = "dispatch_ci_receipt_coverage"

// ReceiptCoverageWake broadcasts committed fetch outcomes to readers in one Dispatch process.
type ReceiptCoverageWake struct {
	mu              sync.Mutex
	changed         chan struct{}
	outcome         receiptFetchOutcome
	needsCheckpoint bool
}

type receiptFetchOutcome struct {
	Epoch           int64     `json:"stream_epoch"`
	ConsumerCreated int64     `json:"consumer_created"`
	Seq             int64     `json:"covered_through_seq"`
	CoveredAt       time.Time `json:"covered_at"`
	FetchedAt       time.Time `json:"last_receipt_fetch_at"`
}

// Observe records the outcome returned by the receipt intake's committed update.
func (w *ReceiptCoverageWake) Observe(payload string) {
	var outcome receiptFetchOutcome
	if err := json.Unmarshal([]byte(payload), &outcome); err != nil || outcome.FetchedAt.IsZero() {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.outcome = outcome
	w.needsCheckpoint = false
	w.signal()
}

// Notify wakes readers after LISTEN is restored so they can recover a missed outcome.
func (w *ReceiptCoverageWake) Notify() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.needsCheckpoint = true
	w.signal()
}

func (w *ReceiptCoverageWake) signal() {
	if w.changed != nil {
		close(w.changed)
		w.changed = nil
	}
}

func (w *ReceiptCoverageWake) next() (receiptFetchOutcome, <-chan struct{}, bool) {
	if w == nil {
		return receiptFetchOutcome{}, nil, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.changed == nil {
		w.changed = make(chan struct{})
	}
	return w.outcome, w.changed, w.needsCheckpoint
}

const (
	receiptCoveragePoll = 250 * time.Millisecond
	receiptCoverageWait = 2*ReceiptFetchWait + time.Second
)

const (
	// ReceiptReadStartSQL reads the database clock before waiting for a qualifying fetch.
	ReceiptReadStartSQL = `select clock_timestamp()`
	// ReceiptFetchOutcomeSQL reads the global checkpoint and can restrict waiting to event serving.
	ReceiptFetchOutcomeSQL = `select stream_epoch, consumer_created, covered_through_seq, covered_at, last_receipt_fetch_at
			from ci_event_positions where durable = $1 and worker = 0 and stream_epoch > 0 and consumer_created > 0
				and (not $2 or (select ` + ServingSelect + `))`
)

type receiptEventServingKey struct{}
type receiptReadStartKey struct{}

// WithReceiptReadStart shares the database clock read by the caller's existing statement.
func WithReceiptReadStart(ctx context.Context, started time.Time) context.Context {
	return context.WithValue(ctx, receiptReadStartKey{}, started)
}

// AtStagedReceiptBoundary waits for the receipt checkpoint when event serving is active.
func (r StoreReader) AtStagedReceiptBoundary(ctx context.Context) (StoreReader, bool, error) {
	return r.AtReceiptBoundary(context.WithValue(ctx, receiptEventServingKey{}, true))
}

// NewServingReader requires a fresh, committed receipt watermark for a whole CI record.
func NewServingReader(q store.Queryer, wake *ReceiptCoverageWake) StoreReader {
	return StoreReader{Queryer: q, receiptBoundary: func(ctx context.Context) (receiptCheckpoint, error) {
		return awaitReceiptCoverage(ctx, q, wake)
	}}
}

// NeedsReceiptCoverage reports whether the reader needs an intake watermark before it can answer whole.
func (r StoreReader) NeedsReceiptCoverage() bool { return r.receiptBoundary != nil }

func awaitReceiptCoverage(ctx context.Context, q store.Queryer, wake *ReceiptCoverageWake) (receiptCheckpoint, error) {
	bounded, cancel := context.WithTimeout(ctx, receiptCoverageWait)
	defer cancel()
	started, _ := ctx.Value(receiptReadStartKey{}).(time.Time)
	useNotice := !started.IsZero() && wake != nil
	if !useNotice {
		if err := q.QueryRow(bounded, ReceiptReadStartSQL).Scan(&started); err != nil {
			if bounded.Err() != nil {
				return receiptCheckpoint{}, ctx.Err()
			}
			return receiptCheckpoint{}, err
		}
	}
	staged, _ := ctx.Value(receiptEventServingKey{}).(bool)
	var poll <-chan time.Time
	if wake == nil {
		tick := time.NewTicker(receiptCoveragePoll)
		defer tick.Stop()
		poll = tick.C
	}
	var checkedReconnect <-chan struct{}
	for bounded.Err() == nil {
		outcome, changed, needsCheckpoint := wake.next()
		if !useNotice || (needsCheckpoint && changed != checkedReconnect) {
			checkedReconnect = changed
			var err error
			outcome, err = readReceiptFetchOutcome(bounded, q, staged)
			if bounded.Err() != nil {
				return receiptCheckpoint{}, ctx.Err()
			}
			if errors.Is(err, pgx.ErrNoRows) {
				return receiptCheckpoint{}, nil
			}
			if err != nil {
				return receiptCheckpoint{}, err
			}
		}
		if !outcome.FetchedAt.Before(started) {
			if !outcome.CoveredAt.Before(started) {
				return receiptCheckpoint{epoch: outcome.Epoch, consumerCreated: outcome.ConsumerCreated,
					seq: outcome.Seq, coveredAt: outcome.CoveredAt}, nil
			}
			return receiptCheckpoint{}, nil
		}
		select {
		case <-bounded.Done():
			return receiptCheckpoint{}, ctx.Err()
		case <-changed:
		case <-poll:
		}
	}
	return receiptCheckpoint{}, ctx.Err()
}

func readReceiptFetchOutcome(ctx context.Context, q store.Queryer, staged bool) (receiptFetchOutcome, error) {
	var outcome receiptFetchOutcome
	var coveredAt, fetchedAt *time.Time
	err := q.QueryRow(ctx, ReceiptFetchOutcomeSQL, cievidence.ReceiptsDurable, staged).
		Scan(&outcome.Epoch, &outcome.ConsumerCreated, &outcome.Seq, &coveredAt, &fetchedAt)
	if coveredAt != nil {
		outcome.CoveredAt = *coveredAt
	}
	if fetchedAt != nil {
		outcome.FetchedAt = *fetchedAt
	}
	return outcome, err
}
