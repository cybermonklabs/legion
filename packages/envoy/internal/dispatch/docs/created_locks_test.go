package docs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// What a transaction creates is unlocked in that transaction alone. Another transaction holds the
// owner lock of the new issue and the room lock of its spec: the create's transaction commits past
// both, and a later transaction on the same context queues behind each.
func TestWhatATransactionCreatesIsUnlockedInItAlone(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	database := service.store
	const issue, spec = "LEDGER-9", "0f0f7a0e-52a4-4c0a-9a35-2d6d3a6c8f11"
	begin := func() (tx pgx.Tx, backend uint32) {
		tx, err := database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
		if err := tx.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&backend); err != nil {
			t.Fatalf("read the transaction's backend: %v", err)
		}
		return tx, backend
	}
	lockOwner := func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			store.QueueLockOwner(b, store.IssueOwner(issue))
			return nil
		})
	}
	lockRoom := func(ctx context.Context, tx pgx.Tx) error { return lockDocumentRoom(ctx, tx, spec) }

	holder, _ := begin()
	if err := lockOwner(context.Background(), holder); err != nil {
		t.Fatal(err)
	}
	if err := lockRoom(context.Background(), holder); err != nil {
		t.Fatal(err)
	}

	creating, creatingBackend := begin()
	ctx, ledger := service.Join(testwait.Context(t), creating)
	testcleanup.Add(t, ledger.Discard)
	ledger.RegisterPendingIssue(issue, spec)
	created := make(chan error, 1)
	go func() {
		if err := lockRoom(ctx, creating); err != nil {
			created <- err
			return
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			store.QueueLockOwner(b, store.IssueOwner(issue))
			return nil
		}); err != nil {
			created <- err
			return
		}
		created <- ledger.Commit(ctx)
	}()
	err, answered := storetest.WaitForQueuedBehind(t, holder, creatingBackend, created)
	if !answered {
		_ = holder.Rollback(context.Background())
		t.Fatal("the transaction that creates the issue waits for a lock on what it creates")
	}
	if err != nil {
		t.Fatalf("commit the create's transaction: %v", err)
	}

	for _, lock := range []struct {
		what string
		take func(context.Context, pgx.Tx) error
	}{{"the owner lock of the issue", lockOwner}, {"the room lock of its spec", lockRoom}} {
		later, laterBackend := begin()
		taken := make(chan error, 1)
		go func() { taken <- lock.take(ctx, later) }()
		if err, answered := storetest.WaitForQueuedBehind(t, holder, laterBackend, taken); answered {
			t.Errorf("a later transaction on the create's context did not wait for %s (%v)", lock.what, err)
			continue
		}
		cancelled, _ := begin()
		if _, err := cancelled.Exec(context.Background(), `select pg_cancel_backend($1)`, laterBackend); err != nil {
			t.Fatal(err)
		}
		<-taken
	}
}
