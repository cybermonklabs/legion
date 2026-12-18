package api

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A worker batch that holds the worker key still waits for the search items lock before it reads,
// so a fill batch's write and the worker's are still one after the other, and the newer read is
// the one written. The test's transaction takes the search items lock as a fill batch takes it
// (store's fillSearchItemsBatch) and a comment changes. One process's worker, started then, tries
// for the worker key and queues behind the test's transaction, and the comment's row stays as it
// was while the test holds the lock. Once the test commits, the batch writes the changed row.
//
// Negative control: a worker batch that takes the worker key and not the search items lock writes
// the row while the test holds the lock.
func TestASearchWorkerBatchWaitsForTheSearchItemsLockAFillBatchHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	key := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "store the comment", []searchItemsStatement{insertSearchComment(key.id, "A comment before the fill batch.")})
	drainSearchItems(t, ctx, database)
	before := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]

	fill, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that stands in for a fill batch: %v", err)
	}
	testcleanup.Add(t, func() { _ = fill.Rollback(context.Background()) })
	var fillPID int32
	if err := fill.QueryRow(ctx, `select pg_backend_pid()`).Scan(&fillPID); err != nil {
		t.Fatalf("read the fill batch's backend: %v", err)
	}
	if _, err := fill.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`); err != nil {
		t.Fatalf("take the search items lock as a fill batch does: %v", err)
	}
	searchItemsCommit(t, database, "change the comment while a fill batch holds the search items lock", []searchItemsStatement{
		searchItemsSQL(`update comments set body = $2, edited_at = now() where id = $1`, key.id, "A comment the fill batch did not read, changed."),
	})

	worker := newSearchWorkerProcess(t, database, "search-worker-first")
	worker.start(t, RunSearchItemsWorker)
	type reading struct {
		queued  int32
		written bool
	}
	seen := testwait.Until(t, "the worker's batch to queue behind the fill batch, or to write the comment's row", func() (reading, bool) {
		pid := blockedSearchWorkerBackend(t, database, worker.application, fillPID)
		written := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key] != before
		return reading{queued: pid, written: written}, pid != 0 || written
	})
	if seen.written {
		t.Fatal("the worker wrote the comment's row while a fill batch held the search items lock")
	}
	if tries := worker.statements.tries.Load(); tries == 0 {
		t.Fatal("the worker's batch queued on the search items lock without trying for the worker key first")
	}

	if err := fill.Commit(ctx); err != nil {
		t.Fatalf("let the search items lock go: %v", err)
	}
	if state, ok := awaitSearchItem(t, database, key); !ok || !strings.Contains(state.text, "changed") {
		t.Errorf("the comment's row after the fill batch committed is %+v (held %v); want its changed text", state, ok)
	}
}

// The drain a search makes where no worker runs, and a seeded database's, takes no worker key: it
// must see the queue empty whoever else drains it. While the test's transaction holds the worker
// key, as another process's worker batch does, a worker batch is refused and takes none of the
// queued comment's rows, and the drain (store.DrainSearchItemsQueue) takes the row and writes it.
//
// Negative control: a drain that tried for the worker key too is refused, takes no queue row and
// leaves the comment without its row.
func TestTheDrainBeforeASearchTakesNoWorkerKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	drainSearchItems(t, ctx, database)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the worker key: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if took, err := duty.TryTransactionLease(ctx, holder, "search-items-worker"); err != nil || !took {
		t.Fatalf("take the worker key: took %v, %v", took, err)
	}
	key := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "store a comment while the worker key is held", []searchItemsStatement{insertSearchComment(key.id, "A comment the drain writes.")})
	if taken, err := database.TryDrainSearchItemsQueue(ctx); err != nil || taken != 0 {
		t.Fatalf("a worker batch took %d queue rows, %v, while the test held the worker key; want it refused, "+
			"or the test holds some other key", taken, err)
	}

	taken, err := database.DrainSearchItemsQueue(ctx)
	if err != nil || taken == 0 {
		t.Fatalf("the drain took %d queue rows, %v, while another transaction held the worker key; want the comment's", taken, err)
	}
	want := expectedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]
	if got, held := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]; !held || got != want {
		t.Errorf("the drain left the comment's row %+v (held %v); want %+v", got, held, want)
	}
}
