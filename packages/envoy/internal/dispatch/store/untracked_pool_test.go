package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/poolguard"
)

// An untracked query needs no tracking wrapper, and an untracked transaction takes no pool hold.
// Every transaction the pool begins is a trackedTx, since only a trackedTx seals a graph
// transaction and the pool cannot know at begin whether the caller will open one
// (EnableGraphTransaction, beginTracked); a context with no connection mark gets a release that
// marks nothing, so it is still unmarked while the transaction is open.
func TestUntrackedOperationsNeedNoTrackingWrapper(t *testing.T) {
	t.Parallel()
	pool := openTestStore(t).Pool
	ctx := context.Background()
	rows, err := pool.Query(ctx, "select 1")
	if err != nil {
		t.Fatal(err)
	}
	if _, wrapped := rows.(*trackedRows); wrapped {
		rows.Close()
		t.Fatal("untracked query allocated a tracked rows wrapper")
	}
	rows.Close()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Errorf("rollback: %v", err)
		}
	})
	if poolguard.Tracked(ctx) || poolguard.HoldsPooledConnection(ctx) {
		t.Fatal("an untracked transaction marked its context as holding a connection")
	}
	tracked := poolguard.WithTransactionTracking(ctx)
	held, err := pool.Begin(tracked)
	if err != nil {
		t.Fatal(err)
	}
	if !poolguard.HoldsPooledConnection(tracked) {
		t.Fatal("control: a tracked transaction did not mark its context as holding a connection")
	}
	if err := held.Rollback(tracked); err != nil {
		t.Fatal(err)
	}
}
