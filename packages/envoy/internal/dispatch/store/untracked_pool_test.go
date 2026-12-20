package store

import (
	"context"
	"testing"
)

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
	if _, wrapped := tx.(*trackedTx); wrapped {
		t.Fatal("untracked transaction allocated a tracked transaction wrapper")
	}
}
