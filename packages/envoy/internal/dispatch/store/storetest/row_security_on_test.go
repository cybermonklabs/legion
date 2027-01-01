package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// TestAnAccessWriteWaitsForTheTransactionsFromBeforeTheSwitchAlone: the older transaction ends once the write has been
// refused twice, and the newer one stays open to the end of the test.
func TestAnAccessWriteWaitsForTheTransactionsFromBeforeTheSwitchAlone(t *testing.T) {
	t.Parallel()
	database := Open(t)
	ctx := context.Background()
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		return tx
	}

	older := begin()
	TurnRowSecurityOn(t, database)
	newer := begin()
	refusals := 0
	WriteAccess(t, database, "hide a row", func(tx pgx.Tx) error {
		err := store.RequireRowSecurity(ctx, tx)
		if errors.Is(err, store.ErrRowSecurityNotReady) {
			if refusals++; refusals == 2 {
				if err := older.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
		}
		return err
	})
	if refusals < 2 {
		t.Errorf("the write was refused %d times beside the older transaction, want at least 2", refusals)
	}
	if _, err := newer.Exec(ctx, `select`); err != nil {
		t.Errorf("the newer transaction did not stay open: %v", err)
	}
}
