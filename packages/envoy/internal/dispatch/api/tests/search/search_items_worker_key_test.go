//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
