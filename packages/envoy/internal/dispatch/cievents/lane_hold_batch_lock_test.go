package cievents

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Two batches that replace statuses made before the activation at heads A and B, each a context
// of its own, in opposite orders, in two transactions at once, never deadlock on the heads' hold
// locks: ApplyBatch takes the batch's head locks in one order, sorted by repository and commit,
// before any row and either batch's first savepoint. Each batch's handler waits after its first
// message until the other batch has applied its own first message, or three seconds, so without
// the sorted locks each transaction holds one head's lock, taken as it holds the head after the
// replaced status, and waits for the other's: the control, each message applied without the
// batch's head locks and Lock step, ends one of them with Postgres's deadlock (SQLSTATE 40P01).
//
// Mutant (fails): a head's lock taken first as a replacement holds the head, in the batch's order
// (the first case deadlocks).
func TestTwoBatchesReplacingStatusesAtTwoHeadsInOppositeOrdersNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		lock bool
	}{{"with the batch's head locks", true}, {"without them, the control", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := testPool(t)
			a, b := headSHA(96), headSHA(97)
			before, after := laneActivatedAt.Add(-time.Hour), time.Now()
			for i, sha := range []string{a, b} {
				statusAt(t, pool, sha, "ci/one", int64(960+i), before, uint64(2+i))
				statusAt(t, pool, sha, "ci/two", int64(970+i), before, uint64(4+i))
			}
			replacing := func(sha, context string, id int64, seq uint64) Raw {
				return rawOf(t, statusAnswer(t, sha, context, []testStatus{{sha: sha, context: context, state: "failure", id: id, created: after}},
					1, time.Now(), seq))
			}

			var arrivals atomic.Int32
			both := make(chan struct{})
			handler := StatusHandler()
			apply := handler.Apply
			handler.Apply = func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
				applied, err := apply(ctx, tx, msg)
				if msg.StreamSeq == 10 || msg.StreamSeq == 20 {
					if arrivals.Add(1) == 2 {
						close(both)
					}
					select {
					case <-both:
					case <-time.After(3 * time.Second):
					}
				}
				return applied, err
			}
			registry := NewRegistry(handler)
			applyBatch := func(tx pgx.Tx, batch []Raw) error {
				if tc.lock {
					_, err := ApplyBatch(ctx, tx, registry, batch)
					return err
				}
				for _, raw := range batch {
					if _, err := applyOne(ctx, tx, registry, decodeRaw(raw), false); err != nil {
						return err
					}
				}
				return nil
			}

			errs := make(chan error, 2)
			run := func(batch []Raw) {
				tx, err := pool.Begin(ctx)
				if err != nil {
					errs <- err
					return
				}
				if err = applyBatch(tx, batch); err == nil {
					err = tx.Commit(ctx)
				}
				_ = tx.Rollback(ctx)
				errs <- err
			}
			go run([]Raw{replacing(a, "ci/one", 980, 10), replacing(b, "ci/one", 981, 11)})
			go run([]Raw{replacing(b, "ci/two", 990, 20), replacing(a, "ci/two", 991, 21)})
			var deadlocks, others []error
			for range 2 {
				select {
				case err := <-errs:
					var pgErr *pgconn.PgError
					switch {
					case err == nil:
					case errors.As(err, &pgErr) && pgErr.Code == "40P01":
						deadlocks = append(deadlocks, err)
					default:
						others = append(others, err)
					}
				case <-time.After(30 * time.Second):
					t.Fatal("the two batches did not end within 30 s")
				}
			}
			if len(others) > 0 {
				t.Fatalf("the batches failed: %v", others)
			}
			if tc.lock && len(deadlocks) > 0 {
				t.Errorf("with the batch's head locks the two batches deadlocked: %v", deadlocks)
			}
			if !tc.lock && len(deadlocks) != 1 {
				t.Errorf("without the batch's head locks %d of the two batches deadlocked, want 1: the control shows nothing", len(deadlocks))
			}
		})
	}
}
