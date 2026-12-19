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
	if guarded, ok := rows.(*guardedRows); ok && guarded.release != nil {
		rows.Close()
		t.Fatal("untracked query allocated a tracking release")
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
	if classed, ok := tx.(*classedTx); ok && classed.release != nil {
		t.Fatal("untracked transaction allocated a tracking release")
	}
}
