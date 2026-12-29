package storetest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RecordMachineLoginRevocation(t testing.TB, database *store.Store, email string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the record of %s's machine-login revocation: %v", email, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.RecordMachineLoginRevocation(ctx, tx, email); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the record of %s's machine-login revocation: %v", email, err)
	}
}
