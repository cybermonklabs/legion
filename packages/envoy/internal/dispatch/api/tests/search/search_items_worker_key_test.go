//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A worker batch that holds the worker's lease still waits for the search items lock before it reads,
// so it writes nothing beside a batch of the BM25 counts fill. The test's transaction takes the
// search items lock as such a batch takes it (store's fillBM25CountsBatch) and a comment changes.
// One process's worker, started then, tries for the lease and queues behind the test's transaction,
// and the comment's row stays as it was while the test holds the lock. Once the test commits, the
// batch writes the changed row.
//
// Negative control: a worker batch that takes the lease and not the search items lock writes the row
// while the test holds the lock.
func TestASearchWorkerBatchWaitsForTheSearchItemsLockAFillBatchHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	key := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "store the comment", []searchItemsStatement{insertSearchComment(key.id, "A comment before the fill batch.")})
	apitest.DrainSearchItems(t, ctx, database)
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
	worker.start(t, runUnwokenSearchItemsWorker)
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
		t.Fatal("the worker's batch queued on the search items lock without trying for the worker's lease first")
	}

	if err := fill.Commit(ctx); err != nil {
		t.Fatalf("let the search items lock go: %v", err)
	}
	if state, ok := awaitSearchItem(t, database, key); !ok || !strings.Contains(state.text, "changed") {
		t.Errorf("the comment's row after the fill batch committed is %+v (held %v); want its changed text", state, ok)
	}
}

// The drain a search makes where no worker runs tries for no worker's lease: it must see the queue
// empty whoever else drains it. While the test's transaction holds that lease, as another process's
// worker batch does, a worker batch is refused and takes none of the queued comment's rows, and the
// drain (store.DrainSearchItemsQueue) takes the row and writes it.
//
// Negative control: a drain that tried for the lease too is refused, takes no queue row and leaves
// the comment without its row.
func TestTheDrainBeforeASearchTakesNoWorkerKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	apitest.DrainSearchItems(t, ctx, database)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the worker's lease: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if took, err := duty.TryTransactionLease(ctx, holder, "search-items-worker"); err != nil || !took {
		t.Fatalf("take the worker's lease: took %v, %v", took, err)
	}
	key := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "store a comment while the worker's lease is held", []searchItemsStatement{insertSearchComment(key.id, "A comment the drain writes.")})
	if taken, _, held, err := database.TryDrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || held || taken != 0 {
		t.Fatalf("a worker batch took %d queue rows, held=%v, %v, while the test held the worker's lease; want it refused, "+
			"or the test holds some other lease", taken, held, err)
	}

	taken, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
	if err != nil || taken == 0 {
		t.Fatalf("the drain took %d queue rows, %v, while another transaction held the worker's lease; want the comment's", taken, err)
	}
	want := expectedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]
	if got, held := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]; !held || got != want {
		t.Errorf("the drain left the comment's row %+v (held %v); want %+v", got, held, want)
	}
}

func holdTheSearchItemsLock(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the search items lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`); err != nil {
		t.Fatalf("take the search items lock as a fill batch does: %v", err)
	}
	return holder
}

// The drain a search makes where no worker runs (store.DrainSearchItemsQueue) waits for the search
// items lock whoever holds it, and writes what the live tables hold once it has the lock: it must
// see the queue empty, whoever else drains it. The test's
// transaction holds the lock with a comment's change queued. The drain, on a connection of its
// own, queues behind that transaction rather than answer. The comment changes again while it
// waits; once the test commits, the drain takes the queue and writes the comment's newest text.
//
// Negative control: a drain that skips, rather than waits, while another writer holds the lock
// answers at once, having taken no queue row.
func TestTheQueueDrainWaitsForTheSearchItemsLockAndWritesTheNewerRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	key := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "store the comment", []searchItemsStatement{insertSearchComment(key.id, "The comment as first written.")})
	apitest.DrainSearchItems(t, ctx, database)
	searchItemsCommit(t, database, "change the comment before the lock is held", []searchItemsStatement{
		searchItemsSQL(`update comments set body = $2, edited_at = now() where id = $1`, key.id, "The comment changed once."),
	})
	holder := holdTheSearchItemsLock(t, database)

	drain, drainPID := testserver.OneConnectionStore(t, core.Deps{Store: database})
	type drained struct {
		taken int
		err   error
	}
	answered := make(chan drained, 1)
	go func() {
		taken, err := drain.DrainSearchItemsQueue(ctx, versions.HeadForm)
		answered <- drained{taken, err}
	}()
	if got, early := storetest.WaitForQueuedBehind(t, holder, drainPID, answered); early {
		t.Fatalf("the drain answered (took %d queue rows, %v) while a writer held the search items lock; want it to wait", got.taken, got.err)
	}
	searchItemsCommit(t, database, "change the comment while the drain waits", []searchItemsStatement{
		searchItemsSQL(`update comments set body = $2, edited_at = now() where id = $1`, key.id, "The comment changed twice, the newer read."),
	})
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the search items lock go: %v", err)
	}
	got := testwait.Receive(t, "the drain to answer once the search items lock goes", answered)
	if got.err != nil || got.taken == 0 {
		t.Fatalf("the drain took %d queue rows, %v, once the lock went; want the comment's", got.taken, got.err)
	}
	want := expectedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]
	stored, held := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]
	if !held || stored != want || !strings.Contains(stored.text, "newer read") {
		t.Errorf("the drain left the comment's row %+v (held %v); want the newest text, %+v", stored, held, want)
	}
}

// A search where no worker runs drains the queue before it reads (drainSearchItemsBeforeSearch),
// and that drain waits for the search items lock whoever holds it, so the search reads every write
// committed before its drain took the lock, as the live tables hold it then. The test's
// transaction holds the lock. A keyword search for a word no item holds yet, sent through a handler
// of one connection, queues behind that transaction rather than answer. While it waits, an edit
// gives a comment that word; once the test commits, the search answers 200 and finds the comment
// by it.
//
// Negative control: a drain that skips, rather than waits, while another writer holds the lock lets
// the search answer at once, without the comment.
func TestASearchWaitsForTheSearchItemsLockAndFindsTheNewerRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newSearchIndexWorld(t, "SRLKW")
	if api.ServerDepsForTest(w.served).SearchItemsWorkerRuns {
		t.Fatal("the test server runs a search items worker, so its search drains nothing")
	}
	comment := w.searchAtCutWorld.Comment(t, "The comment the search waits to read.")
	holder := holdTheSearchItemsLock(t, w.database)

	handler, pid := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(w.served)))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.SearchRequestOn(t, handler, "/api/v1/search", w.query("platypus", "true")) }()
	if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("the search answered %d %s while a writer held the search items lock; want its drain to wait", response.Code, response.Body)
	}
	w.Edit(t, "/api/v1/comments/"+comment, "The platypus is the newer read the search finds.")
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the search items lock go: %v", err)
	}
	response := testwait.Receive(t, "the search to answer once the search items lock goes", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("the search answered %d %s once the lock went; want 200", response.Code, response.Body)
	}
	if answer := apitest.DecodeBody[searchIndexAnswer](t, response); !answer.has("comment", comment) {
		t.Fatalf("the search lacks comment %s by the word its edit gave it while the search waited: %+v", comment, answer)
	}
}
