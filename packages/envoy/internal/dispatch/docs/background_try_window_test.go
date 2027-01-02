//go:build testhooks

package docs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWriteInTheTryWindowGoesBeforeTheStep(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, writer := batchService(t)
	d := newBatchedDocument(t, database, writer, "gives-way", strings.Repeat("A paragraph.\n\n", 3))
	passing, loads, statements, _ := passingService(t, database)
	d.watch(passing)
	read, writeWaits := make(chan struct{}, 1), make(chan struct{})
	loads.document = d.id
	loads.after = func() {
		select {
		case read <- struct{}{}:
		default:
		}
	}
	// The write can take longer to come than the step gives way for, so the step's second try waits for it.
	tries := 0
	statements.beforeStatement = func(statement string) {
		if !strings.Contains(statement, "public.owner_lock(") {
			return
		}
		if tries++; tries == 2 {
			select {
			case <-writeWaits:
			case <-ctx.Done():
			}
		}
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of the document's owner: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("hold the document's owner: %v", err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := passing.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{})
		ended <- err
	}()
	testwait.Receive(t, "the pass to read the document", read)
	testwait.Eventually(t, "the pass to try for the owner's lock", statements.asked)

	write, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer write.Rollback(ctx)
	var pid uint32
	if err := write.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the process of the write: %v", err)
	}
	locked := make(chan error, 1)
	go func() { locked <- store.LockOwner(ctx, write, store.IssueOwner("CORE-1")) }()
	testwait.Eventually(t, "the write to wait for the owner's lock", func() bool {
		var waits bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = $1 and not granted)`, pid).Scan(&waits); err != nil {
			t.Fatalf("read the locks of the write: %v", err)
		}
		return waits
	})
	close(writeWaits)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("give the owner's lock back: %v", err)
	}
	if err := testwait.Receive(t, "the write to get the owner's lock", locked); err != nil {
		t.Fatalf("lock the owner for the write: %v", err)
	}
	if version := blockIndexAt(t, database, d.id); version != nil {
		t.Errorf("the pass indexed version %d before the write that came while it tried", *version)
	}
	if err := write.Rollback(ctx); err != nil {
		t.Fatalf("end the write: %v", err)
	}
	if err := testwait.Receive(t, "the tick to end", ended); err != nil {
		t.Fatalf("the tick: %v", err)
	}
	d.requireIndexed(t, "after the write")
}

// asked says that the service has asked for an owner's lock, in a transaction that can have ended since.
func (u *ownerLockTracer) asked() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.open)+len(u.done) > 0
}
