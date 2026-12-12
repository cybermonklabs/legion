package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The session-level statements the search items batches and a rename line wait on before their
// transactions begin, and the locks another session's transaction holds them with, the statements
// an earlier build takes them with inside its transaction. The tests write them out rather than
// reading the keys, so each runs as it stands against a build that waits inside BEGIN, which their
// samples then refuse.
const (
	heldSearchItemsStatement = `select pg_advisory_lock(hashtext('dispatch-search-items'), 0)`
	heldRenameStatement      = `select pg_advisory_lock($1, 0)`
	heldRenameNamespace      = int32(0x524E414D)
)

var (
	heldSearchItems = storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`)
			return err
		},
		Statement: heldSearchItemsStatement,
	}
	heldRename = storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, 0)`, heldRenameNamespace)
			return err
		},
		Statement: heldRenameStatement,
	}
)

// heldWaitStore is a migrated store with project SRCH and its issue SRCH-1, whose insert queues the
// issue for the search items worker.
func heldWaitStore(t *testing.T) *store.Store {
	t.Helper()
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, default_repo) values ('SRCH', 'Search', 'alice', 'sjawhar/legion')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('SRCH-1', 'SRCH', 1, 'A searched issue', '{"kind":"user","id":"alice"}', '00000001')`,
		`insert into repo_projects (repo, project, created_by, renamed_to)
			values ('SJawhar/Legion', 'SRCH', '{"kind":"user","id":"alice"}', 'CybermonkLabs/Legion')`,
	} {
		if _, err := db.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	return db
}

// restartFill empties search_items and its queue and sets the fill's record back to a pass no batch
// has moved, the database the fill exists for.
func restartFill(t *testing.T, db *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`delete from search_items`,
		`delete from search_items_queue`,
		`update search_items_fill set kind = '', id = '', done = false, completed_at = null`,
	} {
		if _, err := db.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("restart the fill (%q): %v", statement, err)
		}
	}
}

// heldCount answers query's one count.
func heldCount(t *testing.T, db *store.Store, query string) int {
	t.Helper()
	var count int
	if err := db.Pool.QueryRow(context.Background(), query).Scan(&count); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return count
}

// requireDrained fails the test unless the worker's batch took and wrote the queued issue.
func requireDrained(t *testing.T, db *store.Store, taken int, err error) {
	t.Helper()
	if err != nil || taken < 1 {
		t.Fatalf("the worker's batch took %d queue rows (%v), want the issue's", taken, err)
	}
	if queued := heldCount(t, db, `select count(*) from search_items_queue`); queued != 0 {
		t.Errorf("the queue holds %d rows after the batch, want none", queued)
	}
	if items := heldCount(t, db, `select count(*) from search_items where kind = 'issue' and id = 'SRCH-1'`); items != 1 {
		t.Errorf("search_items holds %d rows of SRCH-1 after the batch, want 1", items)
	}
}

// requireFilled fails the test unless the fill ended and wrote the issue's row.
func requireFilled(t *testing.T, db *store.Store, written int64, err error) {
	t.Helper()
	if err != nil || written < 1 {
		t.Fatalf("the fill wrote %d rows (%v), want the issue's", written, err)
	}
	if done := heldCount(t, db, `select count(*) from search_items_fill where done`); done != 1 {
		t.Errorf("the fill's record reads done in %d rows, want its one", done)
	}
	if items := heldCount(t, db, `select count(*) from search_items where kind = 'issue' and id = 'SRCH-1'`); items != 1 {
		t.Errorf("search_items holds %d rows of SRCH-1 after the fill, want 1", items)
	}
}

// requireRenamed fails the test unless the project's default repository reads the new name.
func requireRenamed(t *testing.T, db *store.Store) {
	t.Helper()
	var repo string
	if err := db.Pool.QueryRow(context.Background(), `select default_repo from projects where key = 'SRCH'`).Scan(&repo); err != nil || repo != "cybermonklabs/legion" {
		t.Fatalf("the project's default repository after the pass = %q (%v), want cybermonklabs/legion", repo, err)
	}
}

// drained is what a worker's batch answered.
type drained struct {
	taken int
	err   error
}

// filled is what a fill answered.
type filled struct {
	written int64
	err     error
}

// TestTheSearchItemsWorkerWaitsForItsLockOutsideItsTransaction runs a batch of the search items
// worker while another session holds the search items lock for storetest.HeldWaitSpan, as a fill
// batch or another process's worker holds it. The batch has no deadline, so it waits the whole
// hold: every sample of its backend shows no transaction older than
// storetest.HeldWaitTransactionBound and a wait on the session-level lock alone. Once the holder
// ends the batch takes the queued issue and writes its row.
func TestTheSearchItemsWorkerWaitsForItsLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock
	// bound the parallel tests' load could make a correct batch miss.
	db := heldWaitStore(t)
	got, samples := storetest.HoldPastTries(t, db, 0, heldSearchItems, func() drained {
		taken, err := db.DrainSearchItemsQueue(context.Background())
		return drained{taken, err}
	})
	samples.RequireOutside(t, heldSearchItemsStatement)
	requireDrained(t, db, got.taken, got.err)
}

// TestAWorkerBatchThatWaitedForItsLockWritesInAnotherTransaction runs a batch of the search items
// worker while another session holds the search items lock, and releases it the moment a sample of
// pg_locks sees the batch wait (storetest.ContendedWrite): the same batch writes the issue's row,
// and its wait and its take of search_items_queue ran in different virtualtransactions.
func TestAWorkerBatchThatWaitedForItsLockWritesInAnotherTransaction(t *testing.T) {
	// Not parallel: it reads pg_locks every 20 ms through a wait and a write it holds back, timing
	// the parallel tests' load could stretch past a sample.
	db := heldWaitStore(t)
	got, witnessed := storetest.ContendedWrite(t, db, heldSearchItems.Writing("search_items_queue"), func() drained {
		taken, err := db.DrainSearchItemsQueue(context.Background())
		return drained{taken, err}
	})
	witnessed.RequireSeparate(t)
	requireDrained(t, db, got.taken, got.err)
}

// TestTheSearchItemsFillWaitsForItsLockOutsideItsTransaction runs the search items fill while
// another session holds the search items lock for storetest.HeldWaitSpan: its first batch waits
// the whole hold with no transaction older than storetest.HeldWaitTransactionBound and on the
// session-level lock alone, and once the holder ends the fill writes the issue's row and ends.
func TestTheSearchItemsFillWaitsForItsLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock
	// bound the parallel tests' load could make a correct batch miss.
	db := heldWaitStore(t)
	restartFill(t, db)
	got, samples := storetest.HoldPastTries(t, db, 0, heldSearchItems, func() filled {
		written, err := db.FillSearchItems(context.Background())
		return filled{written, err}
	})
	samples.RequireOutside(t, heldSearchItemsStatement)
	requireFilled(t, db, got.written, got.err)
}

// TestAFillBatchThatWaitedForItsLockWritesInAnotherTransaction runs the search items fill while
// another session holds the search items lock, and releases it the moment a sample of pg_locks sees
// its first batch wait (storetest.ContendedWrite): the fill ends, and that batch's wait and its
// move of the fill's cursor ran in different virtualtransactions.
func TestAFillBatchThatWaitedForItsLockWritesInAnotherTransaction(t *testing.T) {
	// Not parallel: it reads pg_locks every 20 ms through a wait and a write it holds back, timing
	// the parallel tests' load could stretch past a sample.
	db := heldWaitStore(t)
	restartFill(t, db)
	got, witnessed := storetest.ContendedWrite(t, db, heldSearchItems.Writing("search_items_fill"), func() filled {
		written, err := db.FillSearchItems(context.Background())
		return filled{written, err}
	})
	witnessed.RequireSeparate(t)
	requireFilled(t, db, got.written, got.err)
}

// renamed runs the rename pass over db's pairs as each boot does, until one leaves nothing on an
// old name, and answers how many passes it took and the last failure to read the pairs.
func renamed(db *store.Store) (int, error) {
	pairs, err := store.ReadRepoRenames(context.Background(), db.Pool)
	if err != nil {
		return 0, err
	}
	for passes := 1; ; passes++ {
		if store.RewriteRenamedRepositories(context.Background(), db.Pool, pairs).Err() == nil {
			return passes, nil
		}
	}
}

// renamedPasses is what renamed answered.
type renamedPasses struct {
	passes int
	err    error
}

// TestTheRenamePassWaitsForItsLockOutsideItsTransactions runs the boot's rename pass, again after
// each pass that left a line unwritten as the next boot does, while another session holds the
// pass's lock for storetest.HeldWaitSpan, as another booting process's line holds it. The first
// line waits its five seconds in session-level tries and fails with a lock timeout, as its
// lock_timeout failed it, and the lines after it wait in turn: every sample of the first line's
// backend shows no transaction older than storetest.HeldWaitTransactionBound and a wait on the
// session-level lock alone. Once the holder ends the passes write the new name.
func TestTheRenamePassWaitsForItsLockOutsideItsTransactions(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock
	// bound the parallel tests' load could make a correct line miss.
	db := heldWaitStore(t)
	got, samples := storetest.HoldPastTries(t, db, 0, heldRename, func() renamedPasses {
		passes, err := renamed(db)
		return renamedPasses{passes, err}
	})
	samples.RequireOutside(t, heldRenameStatement)
	if got.err != nil || got.passes < 2 {
		t.Fatalf("the passes after the hold = %+v, want one whose first line failed behind the holder and one that wrote it", got)
	}
	requireRenamed(t, db)
}

// TestARenameLineThatWaitedForItsLockWritesInAnotherTransaction runs the rename pass once while
// another session holds the pass's lock, and releases it the moment a sample of pg_locks sees the
// first line wait (storetest.ContendedWrite): the pass writes every line, and the first line's
// wait and its update of issues ran in different virtualtransactions.
func TestARenameLineThatWaitedForItsLockWritesInAnotherTransaction(t *testing.T) {
	// Not parallel: the line's five-second lock budget bounds its wait and its held-back write, and
	// it reads pg_locks every 20 ms, timing the parallel tests' load could stretch past a sample.
	db := heldWaitStore(t)
	pairs, err := store.ReadRepoRenames(context.Background(), db.Pool)
	if err != nil {
		t.Fatalf("read the pairs: %v", err)
	}
	pass, witnessed := storetest.ContendedWrite(t, db, heldRename.Writing("issues"), func() store.RepoRenamePass {
		return store.RewriteRenamedRepositories(context.Background(), db.Pool, pairs)
	})
	witnessed.RequireSeparate(t)
	if err := pass.Err(); err != nil {
		t.Fatalf("the contended pass = %+v: %v", pass, err)
	}
	requireRenamed(t, db)
}

// TestAWaitCancelledBeforeItsTransactionLeavesNoLockOrConnection cancels each of the search items
// worker's batch, the fill and the rename pass while it waits behind another session's lock before
// its transaction begins: each answers the cancellation, the store's pool holds no acquired
// connection, no session but the holder's holds or waits for an advisory lock, and once the holder
// ends the same call on the same store writes.
func TestAWaitCancelledBeforeItsTransactionLeavesNoLockOrConnection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		lock  storetest.HeldWaitLock
		ready func(t *testing.T, db *store.Store)
		run   func(ctx context.Context, db *store.Store) error
		wrote func(t *testing.T, db *store.Store)
	}{
		{
			name: "worker",
			lock: heldSearchItems,
			run: func(ctx context.Context, db *store.Store) error {
				_, err := db.DrainSearchItemsQueue(ctx)
				return err
			},
			wrote: func(t *testing.T, db *store.Store) {
				taken, err := db.DrainSearchItemsQueue(context.Background())
				requireDrained(t, db, taken, err)
			},
		},
		{
			name:  "fill",
			lock:  heldSearchItems,
			ready: restartFill,
			run: func(ctx context.Context, db *store.Store) error {
				_, err := db.FillSearchItems(ctx)
				return err
			},
			wrote: func(t *testing.T, db *store.Store) {
				written, err := db.FillSearchItems(context.Background())
				requireFilled(t, db, written, err)
			},
		},
		{
			name: "rename",
			lock: heldRename,
			run: func(ctx context.Context, db *store.Store) error {
				pairs, err := store.ReadRepoRenames(context.Background(), db.Pool)
				if err != nil {
					return err
				}
				pass := store.RewriteRenamedRepositories(ctx, db.Pool, pairs)
				if pass.Failures == 0 {
					return nil
				}
				return errors.Join(ctx.Err(), pass.Err())
			},
			wrote: func(t *testing.T, db *store.Store) {
				if _, err := renamed(db); err != nil {
					t.Fatalf("the pass after the holder ended: %v", err)
				}
				requireRenamed(t, db)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			db := heldWaitStore(t)
			if row.ready != nil {
				row.ready(t, db)
			}
			holder, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if err := row.lock.Take(ctx, holder); err != nil {
				t.Fatalf("take the held lock: %v", err)
			}
			var holderPID uint32
			if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatal(err)
			}
			waiting, cancel := context.WithCancel(ctx)
			defer cancel()
			ended := make(chan error, 1)
			go func() { ended <- row.run(waiting, db) }()
			storetest.WaitForLockWaiters(t, holder, 1)
			cancel()
			err = testwait.Receive(t, "the cancelled call to answer", ended)
			if !errors.Is(err, context.Canceled) && !pgconn.Timeout(err) {
				t.Fatalf("the cancelled call answered %v, want its cancellation", err)
			}
			// A try its context cut off has had its connection closed by pgx, and the pool destroys
			// a closed connection it is handed back on a goroutine of its own.
			testwait.Until(t, "the store's pool to hold the holder's connection alone after the cancel (the count last read)", func() (int32, bool) {
				acquired := db.Pool.Stat().AcquiredConns()
				return acquired, acquired == 1
			})
			testwait.Until(t, "no session but the holder to hold or wait for an advisory lock (the sessions last read)", func() (int, bool) {
				var others int
				if err := db.Pool.QueryRow(ctx, `
					select count(*) from pg_locks
					where locktype = 'advisory' and pid <> $1
					  and database = (select oid from pg_database where datname = current_database())
				`, holderPID).Scan(&others); err != nil {
					t.Fatal(err)
				}
				return others, others == 0
			})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("end the holder: %v", err)
			}
			row.wrote(t, db)
		})
	}
}
