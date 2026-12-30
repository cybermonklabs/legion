package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// rawOf is msg as the stream holds it, as ApplyBatch takes it.
func rawOf(t *testing.T, msg Message) Raw {
	t.Helper()
	data, err := json.Marshal(msg.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	return Raw{Subject: msg.Subject, Data: data, StreamEpoch: msg.StreamEpoch, StreamSeq: msg.StreamSeq, PublishedAt: msg.PublishedAt}
}

// Two batches that apply the same two check runs in opposite orders, in two transactions at once,
// never deadlock: ApplyBatch takes the runs' heads' hold locks in one order, and the check_run
// handler's Lock takes both runs' rows in check_run_id order, before either batch's first savepoint
// (plan W2-E1 Step 3). Each batch's handler waits after its first message until the other batch has
// applied its own first message, or three seconds, so without those locks each transaction holds
// one run and waits for the other's: the control, each message applied without the batch's head
// locks and Lock step, ends one of them with Postgres's deadlock (SQLSTATE 40P01). Mutant: neither
// the head locks nor the Lock (the first case deadlocks; fails).
func TestTwoBatchesSharingRunsInOppositeOrdersNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		lock bool
	}{{"with the batch lock", true}, {"without it, the control", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := testPool(t)
			a, b := newTestRun(9101), newTestRun(9102)
			insertRun(t, pool, a, 1)
			insertRun(t, pool, b, 2)
			body := func(run testRun, seq uint64) Raw {
				return rawOf(t, delivery(t, recorded(t, "completed", run, nil), seq))
			}

			var arrivals atomic.Int32
			both := make(chan struct{})
			handler := CheckRunHandler()
			applyRun := handler.Apply
			handler.Apply = func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
				applied, err := applyRun(ctx, tx, msg)
				if msg.ID == "delivery-10" || msg.ID == "delivery-20" {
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
			go run([]Raw{body(a, 10), body(b, 11)})
			go run([]Raw{body(b, 20), body(a, 21)})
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
				t.Errorf("with the batch lock the two batches deadlocked: %v", deadlocks)
			}
			if !tc.lock && len(deadlocks) != 1 {
				t.Errorf("without the batch lock %d of the two batches deadlocked, want 1: the control shows nothing", len(deadlocks))
			}
		})
	}
}
