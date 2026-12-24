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

// A queue write whose issue's owner lock another transaction holds, as a block-index pass holds it
// for longer than the queue hold's margin, leaves that row queued and commits at once instead of
// waiting for the lock while it holds others. The hold's renewals carry its deadline on while the
// owner lock stays held, the first write after the lock is let go stores the row, and the hold is
// never lost.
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

	deps := Deps{Store: database, Embedder: &fakeEmbedder{}, Holder: holder}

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
	write := func() <-chan written {
		committed := make(chan written, 1)
		go func() {
			succeeded, _, err := commitEmbeddings(ctx, deps, rows, [][]float32{oneVector()})
			committed <- written{succeeded, err}
		}()
		return committed
	}
	past := hold.Deadline().Add(renew)
	if got := testwait.Receive(t, "the write to answer while HELD-1's owner lock is held", write()); got.err != nil || got.succeeded != 0 {
		t.Fatalf("commitEmbeddings behind the held owner lock = %d, %v, want HELD-1 left queued", got.succeeded, got.err)
	}
	var queued bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from embedding_queue where kind = 'issue' and id = 'HELD-1')
		and not exists (select from embeddings where kind = 'issue' and id = 'HELD-1' and embedding is not null)`).Scan(&queued); err != nil || !queued {
		t.Fatalf("HELD-1 queued with no vector = %v, %v, want it left for a later write", queued, err)
	}
	testwait.Until(t, "the hold's renewals to carry its deadline on while HELD-1's owner lock is held", func() (time.Time, bool) {
		select {
		case <-hold.Lost():
			t.Fatal("the queue's hold was lost while HELD-1's owner lock was held")
		default:
		}
		deadline := hold.Deadline()
		return deadline, time.Now().After(past) && deadline.After(past)
	})

	if err := owner.Commit(ctx); err != nil {
		t.Fatalf("let the owner lock go: %v", err)
	}
	if got := testwait.Receive(t, "the write after the owner lock was let go", write()); got.err != nil || got.succeeded != 1 {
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

// A queue write that meets an issue whose owner lock another transaction holds leaves that row
// queued and stores the others at once, so a write to another issue of the batch never waits
// behind it. While the lock stays held the queue makes no model call for that row, and the first
// batch after the lock is let go embeds and stores it once.
func TestAQueueWriteLeavesAHeldOwnersRowAndStoresTheRest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	activateTestQueue(t, database)
	seedIssue(t, database, "SKIP", "SKIP-1", "A first title")
	seedIssue(t, database, "SKIP", "SKIP-2", "A second title")
	enqueueLegacyFixtures(t, database)
	model := newPlaceEmbedder(configuredIdentity)
	deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: model})
	rows, err := scanPending(ctx, deps, nil)
	if err != nil || len(rows) != 2 {
		t.Fatalf("scanPending = %+v, %v, want both issues' queued rows", rows, err)
	}
	var held, other string
	if err := database.Pool.QueryRow(ctx, `select (array_agg(k order by hashtext(l) desc))[1], (array_agg(k order by hashtext(l)))[1]
		from unnest($1::text[], $2::text[]) as o(k, l)`, []string{"SKIP-1", "SKIP-2"},
		[]string{store.IssueOwner("SKIP-1").LockKey(), store.IssueOwner("SKIP-2").LockKey()}).Scan(&held, &other); err != nil {
		t.Fatalf("order the two issues' owner keys: %v", err)
	}
	owner, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner lock's transaction: %v", err)
	}
	t.Cleanup(func() { _ = owner.Rollback(context.Background()) })
	if err := store.LockOwners(ctx, owner, store.IssueOwner(held)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", held, err)
	}

	type written struct {
		succeeded int
		err       error
	}
	committed := make(chan written, 1)
	go func() {
		succeeded, _, err := commitEmbeddings(ctx, deps, rows, [][]float32{oneVector(), oneVector()})
		committed <- written{succeeded, err}
	}()
	otherWrite, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write to %s: %v", other, err)
	}
	t.Cleanup(func() { _ = otherWrite.Rollback(context.Background()) })
	if _, err := otherWrite.Exec(ctx, `set local lock_timeout = '5s'`); err != nil {
		t.Fatalf("bound the write to %s: %v", other, err)
	}
	if _, err := otherWrite.Exec(ctx, `select pg_advisory_xact_lock($1, hashtext($2))`, store.OwnerLockNamespace, store.IssueOwner(other).LockKey()); err != nil {
		t.Fatalf("a write to %s waited past its bound for its owner lock while the queue met %s's held one: %v", other, held, err)
	}
	if err := otherWrite.Rollback(ctx); err != nil {
		t.Fatalf("end the write to %s: %v", other, err)
	}
	if got := testwait.Receive(t, "the queue write to answer while "+held+"'s owner lock is held", committed); got.err != nil || got.succeeded != 1 {
		t.Fatalf("commitEmbeddings = %d, %v, want %s stored and %s left queued", got.succeeded, got.err, other, held)
	}
	requireQueuedAndStored := func(queued, stored []string) {
		t.Helper()
		for _, key := range queued {
			var ok bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from embedding_queue where kind = 'issue' and id = $1)
				and not exists (select from embeddings where kind = 'issue' and id = $1 and embedding is not null)`, key).Scan(&ok); err != nil || !ok {
				t.Fatalf("%s queued with no vector = %v, %v, want it left for a later write", key, ok, err)
			}
		}
		for _, key := range stored {
			var ok bool
			if err := database.Pool.QueryRow(ctx, `select not exists (select from embedding_queue where kind = 'issue' and id = $1)
				and exists (select from embeddings where kind = 'issue' and id = $1 and embedding is not null)`, key).Scan(&ok); err != nil || !ok {
				t.Fatalf("%s stored and no longer queued = %v, %v, want stored", key, ok, err)
			}
		}
	}
	requireQueuedAndStored([]string{held}, []string{other})

	for range 3 {
		if _, _, _, _, err := ProcessBatch(ctx, deps); err != nil {
			t.Fatalf("a batch while %s's owner lock is held: %v", held, err)
		}
	}
	if len(model.calls) != 0 {
		t.Fatalf("the queue made model calls %v while %s's owner lock was held, want none", model.calls, held)
	}
	requireQueuedAndStored([]string{held}, []string{other})

	if err := owner.Commit(ctx); err != nil {
		t.Fatalf("let the owner lock go: %v", err)
	}
	if n, _, _, _, err := ProcessBatch(ctx, deps); err != nil || n != 1 || len(model.calls) != 1 {
		t.Fatalf("the batch after the owner lock was let go: %d stored, %d model calls, %v; want %s embedded once and stored", n, len(model.calls), err, held)
	}
	requireQueuedAndStored(nil, []string{held, other})
}
