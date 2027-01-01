package cievents

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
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
// never deadlock: the check_run handler's Lock takes both runs' rows in check_run_id order before
// either batch's first savepoint. Each batch's handler waits after its first message until the
// other batch has applied its own first message, or waits for this one's transaction, so without
// the lock each transaction holds one run and waits for the other's: the control, with the lock
// left out, ends one of them with Postgres's deadlock (SQLSTATE 40P01). Mutant: no Lock (the
// first case deadlocks; fails).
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
			handler := CheckRunHandler()
			if !tc.lock {
				handler.Lock = nil
			}
			otherIsHere := func() bool {
				if arrivals.Load() == 2 {
					return true
				}
				var waits bool
				err := pool.QueryRow(ctx, `select exists (select from pg_stat_activity
					where datname = current_database() and `+lockwaittest.WaitingOn("transactionid")+`)`).Scan(&waits)
				return err == nil && waits
			}
			applyRun := handler.Apply
			handler.Apply = func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
				applied, err := applyRun(ctx, tx, msg)
				if err == nil && (msg.ID == "delivery-10" || msg.ID == "delivery-20") {
					arrivals.Add(1)
					err = testwait.InHelper("handler.Apply", "the other batch to apply its first message, or to wait for this one's transaction", otherIsHere)
				}
				return applied, err
			}
			registry := NewRegistry(handler)

			errs := make(chan error, 2)
			run := func(batch []Raw) {
				tx, err := pool.Begin(ctx)
				if err != nil {
					errs <- err
					return
				}
				if _, err = ApplyBatch(ctx, tx, registry, batch); err == nil {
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
					switch {
					case err == nil:
					case store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected):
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
