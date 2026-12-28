package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func holdOneRow(t *testing.T, ctx context.Context, pool *store.Pool, query string, args ...any) pgx.Tx {
	t.Helper()
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the row's holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	tag, err := holder.Exec(ctx, query+` for update`, args...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold one row by %s: %d rows, %v", query, tag.RowsAffected(), err)
	}
	return holder
}

func requirePruneSkipsAHeldRow(t *testing.T, ctx context.Context, pool *store.Pool, table, held string, prune func(context.Context) error) {
	t.Helper()
	remaining := func() int {
		t.Helper()
		var rows int
		if err := pool.QueryRow(ctx, `select count(*) from `+table).Scan(&rows); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		return rows
	}
	if rows := remaining(); rows != 2 {
		t.Fatalf("%s holds %d rows before the prune, want the held one and the free one", table, rows)
	}
	holder := holdOneRow(t, ctx, pool, `select 1 from `+table+` where `+held)
	done := make(chan error, 1)
	go func() { done <- prune(ctx) }()
	type outcome struct {
		err     error
		waiting bool
	}
	first := testwait.Until(t, "the prune of "+table+" to end, or to wait on the held row", func() (outcome, bool) {
		select {
		case err := <-done:
			return outcome{err: err}, true
		default:
		}
		waiters, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return outcome{waiting: waiters > 0}, waiters > 0
	})
	if first.waiting {
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("release the held row: %v", err)
		}
		if err := testwait.Receive(t, "the prune to end once the row was released", done); err != nil {
			t.Fatalf("prune %s: %v", table, err)
		}
		t.Fatalf("the prune of %s waited on a row another transaction holds, want it left for a later prune", table)
	}
	if first.err != nil {
		t.Fatalf("prune %s beside a held row: %v", table, first.err)
	}
	if rows := remaining(); rows != 1 {
		t.Fatalf("%s holds %d rows after the prune, want the held one alone", table, rows)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the held row: %v", err)
	}
	if err := prune(ctx); err != nil {
		t.Fatalf("prune %s again: %v", table, err)
	}
	if rows := remaining(); rows != 0 {
		t.Fatalf("%s holds %d rows after the later prune, want none", table, rows)
	}
}

func TestAChangeAnotherWriterHoldsIsLeftForALaterPrune(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		prune func(pool *store.Pool, reconcile *Reconcile) func(context.Context) error
	}{
		{"batches of one change", func(pool *store.Pool, _ *Reconcile) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := pruneChangesUntil(ctx, pool, 1, time.Now().Add(time.Hour))
				return err
			}
		}},
		{"a reconcile pass", func(_ *store.Pool, reconcile *Reconcile) func(context.Context) error {
			return func(ctx context.Context) error {
				reconcile.runOnce(ctx)
				return nil
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if _, err := pool.Exec(ctx, `delete from delivery_changes`); err != nil {
				t.Fatalf("clear the change log: %v", err)
			}
			if _, err := pool.Exec(ctx, `insert into delivery_changes (at, kind, ref)
				values (now() - interval '26 hours', 'settings', 'held'), (now() - interval '25 hours', 'settings', 'free')`); err != nil {
				t.Fatalf("seed the change log: %v", err)
			}
			reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor())
			requirePruneSkipsAHeldRow(t, ctx, pool, "delivery_changes", `ref = 'held'`, tc.prune(pool, reconcile))
		})
	}
}
