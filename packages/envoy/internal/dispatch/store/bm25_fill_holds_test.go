package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// bm25Application names the pool of the BM25 counts fill or reopen a test holds a lock against.
const bm25Application = "bm25-counts-fill"

// The locks the BM25 counts fill and its reopen meet, written out as SQL so the tests need none of
// the code they judge: the search items lock, which the worker's and the search items fill's
// batches hold, and the fill's progress row, which an operator's update holds.
var (
	searchItemsHold  = storetest.InvocationKey(`hashtext('dispatch-search-items'), 0`)
	progressRowHold  = storetest.InvocationRows(`select 1 from search_items_bm25_fill for update`)
	bm25FillTables   = []string{"search_items_bm25_fill", "search_items_bm25_counts"}
	bm25ReopenTables = []string{"search_items_bm25_fill"}
)

// bm25FillStore is a migrated store holding one search item whose text is past the BM25 counts'
// 4096 bytes, and the fill's record set back to a pass no batch has moved that rewrites every long
// item's counts (force).
func bm25FillStore(t *testing.T) *store.Store {
	t.Helper()
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	for _, statement := range []string{
		`insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			select 'comment', gen_random_uuid()::text, now(), 'comment', 'c1', t, to_tsvector('english', t)
			  from (select string_agg('measured long comment text ' || n, ' ') as t from generate_series(1, 400) n) words`,
		`update search_items_bm25_fill set kind = '', id = '', done = false, force = true, completed_at = null`,
	} {
		if _, err := db.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	return db
}

// bm25FillDone reads whether the fill's record reads done.
func bm25FillDone(t *testing.T, db *store.Store) bool {
	t.Helper()
	var done bool
	if err := db.Pool.QueryRow(context.Background(), `select done from search_items_bm25_fill`).Scan(&done); err != nil {
		t.Fatal(err)
	}
	return done
}

// requireBM25Filled fails t unless the fill wrote and recorded itself done.
func requireBM25Filled(t *testing.T, db *store.Store, written int64, err error) {
	t.Helper()
	if err != nil || written < 1 || !bm25FillDone(t, db) {
		t.Fatalf("the fill wrote %d rows (%v), done %t; want the long item's counts and done", written, err, bm25FillDone(t, db))
	}
}

// filledBM25 is what a pass of the fill answered.
type filledBM25 struct {
	written int64
	err     error
}

// The BM25 counts fill, beside a batch that holds the search items lock for 6 s, waits for it
// before its batch's transaction begins: every transaction of the fill ends within 5 s, its tries
// included; no transaction that waited is one that wrote; each that wrote began after the holder
// let go; and the fill writes the long item's counts and ends.
func TestTheBM25CountsFillWaitsForTheSearchItemsLockBeforeItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	db := bm25FillStore(t)
	storetest.RecordInvocationWrites(t, db, bm25FillTables...)
	named := storetest.InvocationStore(t, db, bm25Application)
	got, invocation := storetest.WitnessInvocation(t, db, bm25Application, searchItemsHold, func(ctx context.Context) filledBM25 {
		written, err := named.FillBM25CountsWhen(ctx, nil)
		return filledBM25{written, err}
	})
	invocation.RequireMovedWait(t)
	requireBM25Filled(t, db, got.written, got.err)
}

// A batch of the BM25 counts fill, beside an operator's update that holds the fill's progress row
// for 6 s, waits for nothing: the fill answers at once with the row's lock_not_available, writes
// nothing, and every transaction of it ends within 5 s; once the update has gone, the fill writes
// and ends.
func TestTheBM25CountsFillYieldsAtOnceToItsHeldProgressRow(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	db := bm25FillStore(t)
	storetest.RecordInvocationWrites(t, db, bm25FillTables...)
	named := storetest.InvocationStore(t, db, bm25Application)
	got, invocation := storetest.WitnessInvocation(t, db, bm25Application, progressRowHold, func(ctx context.Context) filledBM25 {
		written, err := named.FillBM25CountsWhen(ctx, nil)
		return filledBM25{written, err}
	})
	var pgErr *pgconn.PgError
	if !errors.As(got.err, &pgErr) || pgErr.Code != "55P03" {
		t.Errorf("the fill beside the held progress row answered %v, want its lock_not_available", got.err)
	}
	invocation.RequireNoWait(t)
	written, err := db.FillBM25CountsWhen(context.Background(), nil)
	requireBM25Filled(t, db, written, err)
}

// doneBM25Store is a bm25FillStore whose fill has finished, and whose one count row carries a stamp
// other than the current fingerprint, which the boot's reopen reopens.
func doneBM25Store(t *testing.T) *store.Store {
	t.Helper()
	db := bm25FillStore(t)
	if written, err := db.FillBM25CountsWhen(context.Background(), nil); err != nil || written < 1 {
		t.Fatalf("fill the counts: %d, %v", written, err)
	}
	if _, err := db.Pool.Exec(context.Background(), `update search_items_bm25_counts set stamp = 'another fingerprint'`); err != nil {
		t.Fatal(err)
	}
	return db
}

// The boot's reopen of a finished BM25 counts fill whose counts carry another fingerprint, beside
// an operator's update that holds the fill's progress row for 6 s, waits for nothing: it answers at
// once with ErrBM25CountsFillYielded, writes nothing, and every transaction of it ends within 5 s;
// once the update has gone, the next reopen, a later boot's, reopens the fill.
func TestTheBM25CountsReopenYieldsAtOnceToItsHeldProgressRow(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	db := doneBM25Store(t)
	storetest.RecordInvocationWrites(t, db, bm25ReopenTables...)
	named := storetest.InvocationStore(t, db, bm25Application)
	err, invocation := storetest.WitnessInvocation(t, db, bm25Application, progressRowHold, func(ctx context.Context) error {
		_, err := named.ReopenStaleBM25CountsFill(ctx)
		return err
	})
	if !errors.Is(err, store.ErrBM25CountsFillYielded) {
		t.Errorf("the reopen beside the held progress row answered %v, want ErrBM25CountsFillYielded", err)
	}
	invocation.RequireNoWait(t)
	requireReopened(t, db)
}

// The BM25 counts fill, cancelled while it waits behind the search items lock a batch holds,
// answers the cancellation, leaves no transaction open and no lock held, and the fill once the
// holder let go writes.
func TestTheBM25CountsFillCancelledInItsWaitLeavesNothing(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	db := bm25FillStore(t)
	named := storetest.InvocationStore(t, db, bm25Application)
	storetest.CancelledInvocation(t, db, bm25Application, searchItemsHold, func(ctx context.Context) error {
		_, err := named.FillBM25CountsWhen(ctx, nil)
		return err
	})
	written, err := db.FillBM25CountsWhen(context.Background(), nil)
	requireBM25Filled(t, db, written, err)
}

// requireReopened fails t unless a reopen now reopens the fill.
func requireReopened(t *testing.T, db *store.Store) {
	t.Helper()
	if reopened, err := db.ReopenStaleBM25CountsFill(context.Background()); err != nil || !reopened || bm25FillDone(t, db) {
		t.Fatalf("the reopen once the holder let go: %t, %v", reopened, err)
	}
}
