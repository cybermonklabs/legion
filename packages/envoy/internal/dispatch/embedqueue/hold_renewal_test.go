package embedqueue

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A queue write that waits for its issue's owner lock, held as a block-index pass holds it for
// longer than the queue hold's margin, leaves the hold renewing (writeHeld): the write checks the
// holder with no lock before its work and takes its share lock of the hold's row only after the
// work, just before it commits, so the renewal's update of that row does not queue behind the
// write's wait. The hold's renewals carry its deadline past the one it had when the write queued,
// the write commits once the owner lock is let go, and the hold is never lost.
//
//nolint:paralleltest // its verdict rests on 300 ms renewals keeping a 2 s hold deadline moving, a wall-clock bound parallel tests' load could push past.
func TestAWriteBehindALongOwnerLockKeepsTheQueuesHold(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	activateTestQueue(t, database)
	seedIssue(t, database, "HELD", "HELD-1", "A title behind a long owner lock")
	enqueueLegacyFixtures(t, database)
	rows, err := scanPending(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}}, nil)
	if err != nil || len(rows) != 1 || rows[0].id != "HELD-1" {
		t.Fatalf("scanPending = %+v, %v, want HELD-1's queued row", rows, err)
	}

	holder := uuid.New()
	const renew = 300 * time.Millisecond
	hold, err := duty.TryHold(ctx, storetest.RawLeases(t, database.Pool), HoldName, holder, duty.HoldOptions{
		TTL: 3 * time.Second, Renew: renew, Margin: time.Second,
	})
	if err != nil || hold == nil {
		t.Fatalf("take the queue's hold: %v", err)
	}
	t.Cleanup(func() { releaseTestQueue(t, hold) })

	writing := storetest.SingleConnection(t, database)
	connection, err := writing.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the write's one connection: %v", err)
	}
	pid := connection.Conn().PgConn().PID()
	connection.Release()
	deps := Deps{Store: writing, Embedder: &fakeEmbedder{}, Holder: holder}

	owner, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner lock's transaction: %v", err)
	}
	t.Cleanup(func() { _ = owner.Rollback(context.Background()) })
	if err := store.LockOwners(ctx, owner, store.IssueOwner("HELD-1")); err != nil {
		t.Fatalf("hold HELD-1's owner lock: %v", err)
	}

	type written struct {
		succeeded int
		err       error
	}
	committed := make(chan written, 1)
	go func() {
		succeeded, _, err := commitEmbeddings(ctx, deps, rows, [][]float32{oneVector()})
		committed <- written{succeeded, err}
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, owner, pid, committed); early {
		t.Fatalf("the write answered %+v before it queued behind the owner lock", answer)
	}
	past := hold.Deadline().Add(renew)
	testwait.Until(t, "the hold's renewals to carry its deadline past the one it had when the write queued", func() (time.Time, bool) {
		select {
		case <-hold.Lost():
			t.Fatal("the queue's hold was lost while its write waited for the owner lock")
		default:
		}
		deadline := hold.Deadline()
		return deadline, time.Now().After(past) && deadline.After(past)
	})

	if err := owner.Commit(ctx); err != nil {
		t.Fatalf("let the owner lock go: %v", err)
	}
	if got := testwait.Receive(t, "the write to commit once the owner lock was let go", committed); got.err != nil || got.succeeded != 1 {
		t.Fatalf("commitEmbeddings = %d, %v, want the one row committed", got.succeeded, got.err)
	}
	select {
	case <-hold.Lost():
		t.Fatal("the queue's hold was lost by the time its write committed")
	default:
	}
	var stored bool
	if err := database.Pool.QueryRow(ctx, `select embedding is not null from embeddings where kind = 'issue' and id = 'HELD-1'`).Scan(&stored); err != nil || !stored {
		t.Fatalf("HELD-1's vector stored = %v, %v, want stored", stored, err)
	}
}
