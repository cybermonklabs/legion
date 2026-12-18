//go:build testhooks

package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/poolguard"
)

// A transaction is inside its xid window (InXidWindow) from the moment a test's statement tracer
// opens it (OpenXidWindow) until the transaction ends, on its context and every context derived
// from it, and nothing else opens one: a read, an empty batch and a sent batch leave it closed,
// so production, which installs no such tracer, never marks a transaction. The next transaction
// on the same context starts outside its window again.
func TestAnXidWindowIsOpenFromItsHookToTheEndOfItsTransaction(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := poolguard.WithTransactionTracking(context.Background())
	if poolguard.OpenXidWindow(ctx) || poolguard.InXidWindow(ctx) {
		t.Fatal("a context that holds no connection had an xid window opened")
	}
	type derived struct{}
	for round := range 2 {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("round %d: begin: %v", round, err)
		}
		var one int
		if err := tx.QueryRow(ctx, "select 1").Scan(&one); err != nil {
			t.Fatalf("round %d: read: %v", round, err)
		}
		var empty WriteBatch
		if err := empty.Send(ctx, tx); err != nil {
			t.Fatalf("round %d: send an empty batch: %v", round, err)
		}
		if err := RunWrite(ctx, tx, func(b *WriteBatch) error {
			b.Queue("a write", "select 1")
			return nil
		}); err != nil {
			t.Fatalf("round %d: send a batch: %v", round, err)
		}
		if poolguard.InXidWindow(ctx) {
			t.Fatalf("round %d: a transaction whose window no tracer opened is inside one", round)
		}
		if !poolguard.OpenXidWindow(ctx) {
			t.Fatalf("round %d: the hook found no transaction to mark", round)
		}
		if !poolguard.InXidWindow(ctx) || !poolguard.InXidWindow(context.WithValue(ctx, derived{}, round)) {
			t.Fatalf("round %d: the transaction or a context derived from it is outside the window the hook opened", round)
		}
		end := tx.Commit
		if round == 1 {
			end = tx.Rollback
		}
		if err := end(ctx); err != nil {
			t.Fatalf("round %d: end the transaction: %v", round, err)
		}
		if poolguard.InXidWindow(ctx) {
			t.Fatalf("round %d: a context whose transaction ended is still inside its xid window", round)
		}
	}
}
