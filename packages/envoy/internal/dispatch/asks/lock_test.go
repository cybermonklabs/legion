package asks

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func beginLocked(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func holdOwner(t *testing.T, tx pgx.Tx, owner store.Owner) store.OwnerLock {
	t.Helper()
	lock, err := store.HoldOwner(context.Background(), tx, owner)
	if err != nil {
		t.Fatalf("hold %s: %v", owner.LockKey(), err)
	}
	return lock
}

func TestALockCoversItsOwnerInItsTransactionAlone(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	tx, other := beginLocked(t, database), beginLocked(t, database)
	owner := store.IssueOwner("FLOCK-1")

	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("open a savepoint: %v", err)
	}
	inSavepoint := holdOwner(t, savepoint, owner)
	if err := inSavepoint.Covers(savepoint, owner); err != nil {
		t.Fatalf("a lock taken in a savepoint, there: %v", err)
	}
	if err := inSavepoint.Covers(tx, owner); !errors.Is(err, store.ErrOwnerNotLocked) {
		t.Fatalf("a lock taken in a savepoint covers the outer transaction: %v", err)
	}
	if err := savepoint.Rollback(ctx); err != nil {
		t.Fatalf("roll the savepoint back: %v", err)
	}
	if free, err := store.TryLockOwners(ctx, other, owner); err != nil || len(free) != 1 {
		t.Fatalf("the rolled back savepoint still holds the lock (%v, %v): the case shows nothing", free, err)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}

	lock := holdOwner(t, tx, owner)
	if err := lock.Covers(tx, owner); err != nil {
		t.Fatalf("a lock in its own transaction: %v", err)
	}
	another := beginLocked(t, database)
	for name, refused := range map[string]error{
		"the empty value":     store.OwnerLock{}.Covers(tx, owner),
		"another transaction": lock.Covers(another, owner),
		"another owner":       lock.Covers(tx, store.IssueOwner("FLOCK-2")),
		"no transaction":      store.OwnerLock{}.Covers(nil, store.Owner{}),
	} {
		if !errors.Is(refused, store.ErrOwnerNotLocked) {
			t.Errorf("%s: %v, want ErrOwnerNotLocked", name, refused)
		}
	}
}
