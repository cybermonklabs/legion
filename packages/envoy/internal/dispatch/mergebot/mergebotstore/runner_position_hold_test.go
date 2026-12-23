package mergebotstore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The key of the durable's position as an apply of the runner events holds it in its transaction,
// and the statement another apply waits on behind it. The text is copied rather than built from this
// build's key, so a key that takes another lock, or waits on another statement, fails here.
const (
	runnerPositionXact = `select pg_advisory_xact_lock(hashtext('merge_bot_runner_event_positions:' || $1))`
	runnerPositionHold = `select pg_advisory_lock(hashtext('merge_bot_runner_event_positions:' || $1))`
)

// TestARunnerEventsApplyWaitsForItsPositionOutsideItsTransaction: another apply of the runner events
// holds the durable's position, its key and its row, for storetest.HeldWaitSpan once the next
// apply's backend queues behind it. Every sample of that backend shows it waiting on the key's hold
// statement with no transaction older than storetest.HeldWaitTransactionBound, and its wait and its
// write of the position run in different virtualtransactions. Once the holder lets go the apply
// moves the position.
//
//nolint:paralleltest // it holds HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold of 5.5 s.
func TestARunnerEventsApplyWaitsForItsPositionOutsideItsTransaction(t *testing.T) {
	database := storetest.Open(t)
	s := mergebotstore.New(database.Pool)
	ctx := context.Background()
	applyNothing := func(context.Context, pgx.Tx) error { return nil }
	if applied, err := s.ApplyRunnerEvent(ctx, "stream-1", 1, "run-1", "event-1", applyNothing); err != nil || !applied {
		t.Fatalf("the first apply = %t, %v; want it applied", applied, err)
	}
	held := storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, runnerPositionXact, bus.DispatchMergeBotRunnerDurable); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `select 1 from merge_bot_runner_event_positions where durable = $1 for update`, bus.DispatchMergeBotRunnerDurable)
			return err
		},
		Statement: runnerPositionHold,
	}.Writing("merge_bot_runner_event_positions")
	type outcome struct {
		applied bool
		err     error
	}
	got, samples := storetest.HoldPastTries(t, database, 0, held, func() outcome {
		applied, err := s.ApplyRunnerEvent(context.Background(), "stream-1", 2, "run-1", "event-2", applyNothing)
		return outcome{applied, err}
	})
	samples.RequireOutside(t, held.Statement)
	if got.err != nil || !got.applied {
		t.Fatalf("the apply once the position was let go = %+v; want it applied", got)
	}
	var position int64
	if err := database.Pool.QueryRow(ctx, `select stream_sequence from merge_bot_runner_event_positions where durable = $1`, bus.DispatchMergeBotRunnerDurable).Scan(&position); err != nil || position != 2 {
		t.Fatalf("the durable's position is %d, %v; want 2", position, err)
	}
}
