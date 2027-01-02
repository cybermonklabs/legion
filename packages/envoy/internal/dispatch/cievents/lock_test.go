package cievents

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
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
// either batch's first savepoint. Between its two runs each batch has a message whose handler has no
// Plan, so it stands alone between two groups. That handler waits until the other batch has applied
// its own first run, or waits for this one's transaction, so without the lock each transaction
// holds one run and waits for the other's: the control, with the lock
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
			between := Handler{Kind: contracts.GithubStatusKind, Effect: "ci_between", Version: 1, Apply: func(context.Context, pgx.Tx, Message) (Applied, error) {
				arrivals.Add(1)
				return Applied{}, testwait.InHelper("between.Apply", "the other batch to apply its first run, or to wait for this one's transaction", otherIsHere)
			}}
			registry := NewRegistry(handler, between)
			wait := func(seq uint64) Raw {
				return rawOf(t, testStatus{sha: a.sha, context: "ci/x", state: "success", id: 1, created: stamp(1)}.delivery(t, seq))
			}

			errs := make(chan error, 2)
			run := func(batch []Raw) {
				tx, err := pool.Begin(ctx)
				if err != nil {
					errs <- err
					return
				}
				if _, _, err = ApplyBatch(ctx, pool, tx, registry, batch); err == nil {
					err = tx.Commit(ctx)
				}
				_ = tx.Rollback(ctx)
				errs <- err
			}
			go run([]Raw{body(a, 10), wait(11), body(b, 12)})
			go run([]Raw{body(b, 20), wait(21), body(a, 22)})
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
