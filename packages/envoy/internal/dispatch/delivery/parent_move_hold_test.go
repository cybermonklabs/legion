package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAParentPullRequestsMoveWaitsForItsHeadLockOutsideItsTransaction: another session holds the
// head lock of the parent's key of #90, as a head write of the parent's pull request does, for
// storetest.HeldWaitSpan once the move's backend queues behind it. Every sample of that backend
// shows it waiting on the hold's statement with no transaction older than
// storetest.HeldWaitTransactionBound, and the wait and the move's write of pull_request_heads run in
// different virtualtransactions. Once the lock is let go the row moves to the parent's key.
//
//nolint:paralleltest // it holds HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold of 5.5 s.
func TestAParentPullRequestsMoveWaitsForItsHeadLockOutsideItsTransaction(t *testing.T) {
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	issue := seedHeadIssue(t, ctx, pool, 7)
	storeForkKeyedRow(t, ctx, pool, 90, "https://github.com/upstream/widgets/pull/90", "open", issue, time.Now().Add(-48*time.Hour))
	reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
	key := refs.PullRequestHeadKey(parentRepo, 90)
	held := storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, key.Xact, key.Args...)
			return err
		},
		Statement: key.Session,
	}.Writing("pull_request_heads")
	type outcome struct {
		moved bool
		err   error
	}
	got, samples := storetest.HoldPastTries(t, database, 0, held, func() outcome {
		moved, err := reconcile.moveParentRow(context.Background(), parentRowCandidate{repo: forkRepo, number: 90, urlRepo: parentRepo})
		return outcome{moved, err}
	})
	samples.RequireOutside(t, held.Statement)
	if got.err != nil || !got.moved {
		t.Fatalf("move (%s, 90) once the lock was let go = %v, %v; want it moved", forkRepo, got.moved, got.err)
	}
	if _, stored := readParentRow(t, ctx, pool, parentRepo, 90); !stored {
		t.Fatalf("(%s, 90) is not stored under %s after the move", forkRepo, parentRepo)
	}
}
