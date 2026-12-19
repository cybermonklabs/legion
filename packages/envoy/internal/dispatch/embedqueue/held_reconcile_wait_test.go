package embedqueue

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldReconcileTable is the table these tests hold in ACCESS EXCLUSIVE mode, as a truncate or a
// schema change holds it: the last of the tables the final reconciliation locks before the counts
// lock (reconcileTables).
const heldReconcileTable = "handoffs"

// reconcileWrites is the table the final reconciliation writes once it holds its locks, the base of
// the counts (recountStatement), whose writes the write witness holds back.
const reconcileWrites = "search_coverage_counts"

// reconcilingDeps is CountsDeps on a pool of one connection of its own over database, whose counts
// are filled with a window row in the first part of the first window kind, and that connection's
// backend. Its pass runs one transaction at a time (partRepaired, passWorkers), and atLastPart runs
// on the pass's goroutine once the last of the window parts (windowParts) and the row parts has
// committed, before the final reconciliation: no transaction of the pass before the reconciliation
// meets what atLastPart takes.
func reconcilingDeps(t *testing.T, database *store.Store, atLastPart func()) (CountsDeps, uint32) {
	t.Helper()
	insertPartRows(t, database.Pool, windowCoverageKinds[0], "00000000#a", "80000000#a")
	fillCounts(t, database)
	loopStore, pid := oneConnectionCounts(t, database)
	parts, repaired := windowParts+256*len(rowPartKinds), 0
	return CountsDeps{Store: loopStore, Logger: slog.New(&logtest.Recorder{}), partRepaired: func(string, int) {
		if repaired++; repaired == parts {
			atLastPart()
		}
	}}, pid
}

// reconcile runs one recount of deps (recountGroups) with ctx, the pass that ends in the final
// reconciliation.
func reconcile(ctx context.Context, deps CountsDeps) error {
	return deps.recountGroups(ctx, clock.Real(), time.Now().Add(time.Minute), false)
}

// tableHolder is a transaction on a connection of database's own that takes heldReconcileTable in
// ACCESS EXCLUSIVE mode when take runs, or the counts lock when takeCounts runs, rolled back when t
// ends, and that connection's backend.
type tableHolder struct {
	tx   pgx.Tx
	pid  uint32
	held chan error
}

func newTableHolder(t *testing.T, database *store.Store) *tableHolder {
	t.Helper()
	conn, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the table holder's connection: %v", err)
	}
	t.Cleanup(conn.Release)
	tx, err := conn.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the table holder: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return &tableHolder{tx: tx, pid: conn.Conn().PgConn().PID(), held: make(chan error, 1)}
}

func (h *tableHolder) take() {
	_, err := h.tx.Exec(context.Background(), `lock table `+heldReconcileTable+` in access exclusive mode`)
	h.held <- err
}

func (h *tableHolder) takeCounts() {
	h.held <- heldCounts.Take(context.Background(), h.tx)
}

// heldTableWaitStatement is the statement the final reconciliation waits for its tables in, outside
// its transaction (waitForCountsTables), with more than store.SessionLockTry of its work's budget
// left. The tests write it out, as heldCountsStatement, so each runs as it stands against a build
// whose reconciliation waits for its tables inside its transaction.
const heldTableWaitStatement = `set local statement_timeout = 2000; set local lock_timeout = '1s'; ` +
	`lock table artifact_versions, embeddings, check_results, handoffs in access share mode`

// holdPastTheReconcile runs one recount and, once its last part has committed, has a holder take
// what (take) for storetest.HeldWaitSpan: one of the tables the final reconciliation locks first
// (heldReconcileTable) in ACCESS EXCLUSIVE mode, as a long truncate or schema change does, or the
// counts lock, which it takes after them. The reconciliation finds it held without waiting, rolls
// back, and waits for it outside any transaction for at most its lock budget, countsLockTimeout,
// which ends with a lock timeout: the recount answers that refusal while the lock is still held,
// as a reconciliation that waited inside its transaction did. Every sample of the recount's backend
// over the whole hold shows no transaction older than storetest.HeldWaitTransactionBound and a wait
// on statement, the outside wait, alone. Once the holder ends, a recount on the same pool ends, and
// the ledgers and the report come out exact.
func holdPastTheReconcile(t *testing.T, take func(*tableHolder), what, statement string) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	holder := newTableHolder(t, database)
	deps, pid := reconcilingDeps(t, database, func() { take(holder) })
	answered := make(chan error, 1)
	go func() { answered <- reconcile(ctx, deps) }()
	if err := testwait.Receive(t, "the holder to take "+what+" after the last part", holder.held); err != nil {
		t.Fatalf("hold %s: %v", what, err)
	}
	stop := storetest.SampleHeldWait(t, database, pid)
	span := time.NewTimer(storetest.HeldWaitSpan)
	defer span.Stop()
	var refused error
	select {
	case refused = <-answered:
	case <-span.C:
		samples := stop()
		t.Fatalf("the recount still waited for %s after %v, past its one-second lock budget (%+v)", what, storetest.HeldWaitSpan, samples)
	}
	<-span.C
	samples := stop()
	if err := holder.tx.Rollback(ctx); err != nil {
		t.Fatalf("release %s: %v", what, err)
	}
	var pgErr *pgconn.PgError
	if !errors.As(refused, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("the recount behind the held %s answered %v, want a lock timeout (SQLSTATE 55P03)", what, refused)
	}
	samples.RequireOutside(t, statement)
	if err := reconcile(ctx, deps); err != nil {
		t.Fatalf("the recount once %s was released: %v", what, err)
	}
	requireWindowLedger(t, database)
	requireMainsAnswer(t, database, "after a reconciliation refused behind a held "+what)
}

// TestTheReconcileWaitsForATableOutsideItsTransactionAndRefusesAtItsLockBudget holds
// heldReconcileTable past the final reconciliation (holdPastTheReconcile), which waits for it in
// heldTableWaitStatement.
func TestTheReconcileWaitsForATableOutsideItsTransactionAndRefusesAtItsLockBudget(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock
	// bound the parallel tests' load could make a correct reconciliation miss.
	holdPastTheReconcile(t, (*tableHolder).take, heldReconcileTable, heldTableWaitStatement)
}

// TestTheReconcileWaitsForTheCountsLockOutsideItsTransactionAndRefusesAtItsLockBudget holds the
// counts lock past the final reconciliation (holdPastTheReconcile), whose tables are free: it tries
// the counts lock after them without waiting and waits for it in heldCountsStatement. The recount's
// groups, which take the counts lock before its parts, have committed by then.
func TestTheReconcileWaitsForTheCountsLockOutsideItsTransactionAndRefusesAtItsLockBudget(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock
	// bound the parallel tests' load could make a correct reconciliation miss.
	holdPastTheReconcile(t, (*tableHolder).takeCounts, "the counts lock", heldCountsStatement)
}

// witnessTheReconcile runs one recount and, once its last part has committed, has a holder take
// what (take), and releases it the moment a sample of pg_locks sees the final reconciliation wait
// for it, well inside its lock budget (storetest.WitnessRelease, with the writes of the base held
// back): the recount ends, and the reconciliation's wait and its write of the base ran in different
// virtualtransactions. A build whose reconciliation waits inside its transaction shows one for
// both.
func witnessTheReconcile(t *testing.T, take func(*tableHolder), what string) {
	t.Helper()
	database := storetest.Open(t)
	holder := newTableHolder(t, database)
	deps, pid := reconcilingDeps(t, database, func() { take(holder) })
	witness := storetest.StartWriteWitness(t, database, holder.pid)
	answered := make(chan error, 1)
	go func() { answered <- reconcile(context.Background(), deps) }()
	if err := testwait.Receive(t, "the holder to take "+what+" after the last part", holder.held); err != nil {
		t.Fatalf("hold %s: %v", what, err)
	}
	testwait.Until(t, "a sample of pg_locks to see the reconciliation wait for "+what, func() (bool, bool) {
		seen := witness.SawWaiting(pid)
		return seen, seen
	})
	got, witnessed := storetest.WitnessRelease(t, witness, storetest.HeldWaitLock{}.Writing(reconcileWrites), pid, func() {
		if err := holder.tx.Rollback(context.Background()); err != nil {
			t.Fatalf("release %s: %v", what, err)
		}
	}, answered)
	witnessed.RequireSeparate(t)
	if got != nil {
		t.Fatalf("the recount whose reconciliation waited for %s: %v", what, got)
	}
	requireWindowLedger(t, database)
	requireMainsAnswer(t, database, "after a reconciliation waited for "+what)
}

// TestAReconcileThatWaitedForTheCountsLockWritesInAnotherTransaction witnesses the final
// reconciliation's wait for the counts lock (witnessTheReconcile).
func TestAReconcileThatWaitedForTheCountsLockWritesInAnotherTransaction(t *testing.T) {
	// Not parallel: the reconciliation's one-second lock budget bounds its wait and its held-back
	// write, a wall-clock bound the parallel tests' load could make a correct reconciliation miss.
	witnessTheReconcile(t, (*tableHolder).takeCounts, "the counts lock")
}

// TestAReconcileThatWaitedForATableWritesInAnotherTransaction witnesses the final reconciliation's
// wait for heldReconcileTable, held in ACCESS EXCLUSIVE mode as a truncate holds it
// (witnessTheReconcile).
func TestAReconcileThatWaitedForATableWritesInAnotherTransaction(t *testing.T) {
	// Not parallel: the reconciliation's one-second lock budget bounds its wait and its held-back
	// write, a wall-clock bound the parallel tests' load could make a correct reconciliation miss.
	witnessTheReconcile(t, (*tableHolder).take, heldReconcileTable)
}

// TestAReconcileCancelledWhileItWaitsLeavesNoLockOrConnection cancels a recount while its final
// reconciliation waits, outside its transaction, behind another session's counts lock and behind
// another session's ACCESS EXCLUSIVE lock on one of its tables: the recount answers the
// cancellation, its pool holds no acquired connection, and no session but the holder's holds or
// waits for a lock of the counts or of the reconciliation's tables. A recount whose one-second lock
// budget passes before the cancel lands ends with a lock timeout instead, which says nothing of a
// cancellation; the next attempt, on a database and a holder of its own, cancels sooner after its
// wait, as the fold's twin does (TestAFoldCancelledWhileItWaitsForTheCountsLockLeavesNoLockOrConnection).
func TestAReconcileCancelledWhileItWaitsLeavesNoLockOrConnection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		take func(*testing.T, *store.Store) (*tableHolder, func())
	}{
		{"the counts lock", func(t *testing.T, database *store.Store) (*tableHolder, func()) {
			holder := newTableHolder(t, database)
			return holder, holder.takeCounts
		}},
		{"a table", func(t *testing.T, database *store.Store) (*tableHolder, func()) {
			holder := newTableHolder(t, database)
			return holder, holder.take
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			// attempt runs one recount on a database of its own, cancels it once its reconciliation
			// waits, and answers the database, the holder and the deps it ran on, and what the
			// recount answered.
			attempt := func() (*store.Store, *tableHolder, CountsDeps, error) {
				database := storetest.Open(t)
				holder, atLastPart := row.take(t, database)
				deps, _ := reconcilingDeps(t, database, atLastPart)
				waiting, cancel := context.WithCancel(ctx)
				defer cancel()
				ended := make(chan error, 1)
				go func() { ended <- reconcile(waiting, deps) }()
				// The holder's connection is the pass's until the hold is taken, and then the test's.
				if err := testwait.Receive(t, "the holder to take its lock", holder.held); err != nil {
					t.Fatalf("hold %s: %v", row.name, err)
				}
				storetest.WaitForLockWaiters(t, holder.tx, 1)
				cancel()
				return database, holder, deps, testwait.Receive(t, "the cancelled recount to answer", ended)
			}
			var database *store.Store
			var holder *tableHolder
			var deps CountsDeps
			var err error
			for try := 1; ; try++ {
				database, holder, deps, err = attempt()
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "55P03" || try == 5 {
					break
				}
				t.Logf("attempt %d ended at its lock budget before the cancel: %v", try, err)
			}
			if !errors.Is(err, context.Canceled) && !pgconn.Timeout(err) {
				t.Fatalf("the cancelled recount answered %v, want its cancellation", err)
			}
			testwait.Until(t, "the recount's pool to hold no acquired connection after the cancel (the count last read)", func() (int32, bool) {
				acquired := deps.Store.Pool.Stat().AcquiredConns()
				return acquired, acquired == 0
			})
			testwait.Until(t, "no session but the holder to hold or wait for an advisory lock, or wait for a relation lock (the sessions last read)", func() (int, bool) {
				var others int
				if err := database.Pool.QueryRow(ctx, `
					select count(*) from pg_locks
					where pid <> $1 and pid <> pg_backend_pid()
					  and database = (select oid from pg_database where datname = current_database())
					  and (locktype = 'advisory' or (locktype = 'relation' and not granted))
				`, holder.pid).Scan(&others); err != nil {
					t.Fatal(err)
				}
				return others, others == 0
			})
		})
	}
}
