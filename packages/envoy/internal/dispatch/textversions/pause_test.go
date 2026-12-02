package textversions

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestThePauseFollowsThePoolsWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		batchTime time.Duration // time between the two batches' first samples
		growth    time.Duration // time accumulated in the shared pool during the first batch
		waits     int           // one sleep per second spent paused before taking the second batch
		newWait   time.Duration // time the pool accumulates during the first second of the pause
		cancel    bool
		shares    []float64 // values in the pause and continue logs, in order
	}{
		{name: "running below the bound takes the batch", batchTime: time.Second, growth: 499 * time.Millisecond},
		{name: "running at the bound pauses", batchTime: 10 * time.Second, growth: 500 * time.Millisecond, waits: 1, shares: []float64{0.05, 0}},
		{name: "paused above the bound at the next second stays paused", batchTime: 9 * time.Second, growth: 700 * time.Millisecond, waits: 2, shares: []float64{0.07, 0}},
		{name: "paused below the bound takes the next batch", batchTime: 10 * time.Second, growth: 700 * time.Millisecond, waits: 1, newWait: 499 * time.Millisecond, shares: []float64{0.07, 0.0499}},
		{name: "no acquisition in the window takes the batch", batchTime: 11 * time.Second},
		{name: "canceled while paused returns without taking the batch", batchTime: 10 * time.Second, growth: 700 * time.Millisecond, waits: 1, cancel: true, shares: []float64{0.07}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			textversionstest.SeedIssue(t, database)
			broker := events.NewBroker()
			first := commitComment(t, database, broker, textversionstest.Issue).id
			second := commitComment(t, database, broker, textversionstest.Issue).id
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var logs logtest.Buffer
			fill := testFiller(database, events.NewHorizon(database.Pool), &logs)
			fill.maxEvents = 1
			start := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
			clock := pauseTestClock{Fake: clocktest.New(start)}
			total := fakePoolWait(5 * time.Second) // lifetime wait before the first sample
			pause := pauser{pool: &total, clock: &clock, logger: fill.logger}
			fill.pause = pause.waitUntilFast
			var batches []time.Duration
			fill.pool = batchStarts{txBeginner: database.Pool, begins: func() {
				batches = append(batches, clock.Now().Sub(start))
				if len(batches) == 1 {
					total += fakePoolWait(row.growth)
					clock.Set(start.Add(row.batchTime))
				}
			}}

			waits := 0
			clock.sleep = func(ctx context.Context, delay time.Duration) error {
				waits++
				if delay != time.Second || waits > row.waits {
					t.Fatalf("unexpected pause sleep %d of %v; want %d sleeps of 1 s", waits, delay, row.waits)
				}
				if cursor := readCursorRow(t, database).eventID; len(batches) != 1 || cursor != first {
					t.Fatalf("while paused, %d batches started and the cursor is %d; want one committed batch at %d", len(batches), cursor, first)
				}
				clock.Set(clock.Now().Add(delay))
				if waits == 1 {
					total += fakePoolWait(row.newWait)
				}
				if row.cancel {
					cancel()
					// Cancellation and the timer are both ready; model Sleep choosing the timer.
					return nil
				}
				return ctx.Err()
			}

			wantBatches := []time.Duration{0, row.batchTime + time.Duration(row.waits)*time.Second}
			wantCursor := second
			var wantErr error
			if row.cancel {
				wantBatches = wantBatches[:1]
				wantCursor, wantErr = first, context.Canceled
			}
			if err := fill.toHorizon(ctx); !errors.Is(err, wantErr) {
				t.Fatalf("fill returned %v; want %v", err, wantErr)
			}
			// The fill may open an empty batch after the last event to find it is caught up.
			if len(batches) < len(wantBatches) || !slices.Equal(batches[:len(wantBatches)], wantBatches) || waits != row.waits {
				t.Errorf("batches began at %v with %d sleeps; want first batches at %v with %d sleeps", batches, waits, wantBatches, row.waits)
			}
			if row.cancel && len(batches) != 1 {
				t.Errorf("canceled fill started %d batches; want one", len(batches))
			}
			if cursor := readCursorRow(t, database).eventID; cursor != wantCursor {
				t.Errorf("fill cursor = %d; want %d", cursor, wantCursor)
			}

			var messages []string
			var shares []float64
			for _, record := range logtest.JSONLines(t, logs.String()) {
				message, _ := record["msg"].(string)
				switch message {
				case pausedMessage, continuesMessage:
					share, ok := record["pool_wait_share"].(float64)
					if !ok || record["bound"] != 0.05 {
						t.Errorf("pause log has no numeric pool_wait_share or bound of 0.05: %v", record)
					}
					if message == continuesMessage && record["paused_ms"] != float64(1000*row.waits) {
						t.Errorf("continue log paused_ms = %v; want %d", record["paused_ms"], 1000*row.waits)
					}
					shares = append(shares, share)
					messages = append(messages, message)
				case batchMessage:
					messages = append(messages, message)
				}
			}
			wantMessages := []string{batchMessage, batchMessage}
			if row.cancel {
				wantMessages = []string{batchMessage, pausedMessage}
			} else if row.waits > 0 {
				wantMessages = []string{batchMessage, pausedMessage, continuesMessage, batchMessage}
			}
			if !slices.Equal(messages, wantMessages) || !slices.Equal(shares, row.shares) {
				t.Errorf("logs = %q, shares %v; want %q, shares %v", messages, shares, wantMessages, row.shares)
			}
		})
	}
}

type fakePoolWait time.Duration

func (w *fakePoolWait) SharedAcquireWait() time.Duration { return time.Duration(*w) }

// pauseTestClock advances the fake synchronously so a sleep can check the committed cursor.
type pauseTestClock struct {
	*clocktest.Fake
	sleep func(context.Context, time.Duration) error
}

func (c *pauseTestClock) Sleep(ctx context.Context, d time.Duration) error { return c.sleep(ctx, d) }

// batchStarts calls begins before each batch's transaction.
type batchStarts struct {
	txBeginner
	begins func()
}

func (b batchStarts) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	b.begins()
	return b.txBeginner.BeginTx(ctx, options)
}
