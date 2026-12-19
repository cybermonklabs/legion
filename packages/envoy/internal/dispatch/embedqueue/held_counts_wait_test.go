package embedqueue

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// The session-level statements a counts transaction waits on before it begins: the counts lock
// and a part's lock (countsKey, partKey). These tests spell them, and the lock each holder takes,
// as text of their own rather than reading the keys, so each runs as it stands against a build
// whose counts transactions wait inside BEGIN, which their samples then refuse.
const (
	heldCountsStatement = `select pg_advisory_lock(hashtext('search-coverage-counts'))`
	heldCountsLock      = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`
	heldPartStatement   = `select pg_advisory_lock(hashtext($1::text), $2::int)`
)

// oneConnectionCounts is database on a pool of one connection of its own, and that connection's
// backend: every transaction a counts loop on it runs, runs on that backend, which a held wait's
// sampler watches (storetest.HoldPastTries).
func oneConnectionCounts(t *testing.T, database *store.Store) (*store.Store, uint32) {
	t.Helper()
	config := database.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the counts loop's pool: %v", err)
	}
	t.Cleanup(pool.Close)
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the counts loop's connection: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()
	return &store.Store{Pool: store.NewPool(pool)}, pid
}

// heldLoopAnswer is what driving a counts loop past a held lock answered: how many waits the loop
// was let on from, and the error that ended the drive.
type heldLoopAnswer struct {
	steps int
	err   error
}

// driveUntil lets loop on from the wait it is parked at, at, and from each later one, until done
// answers true at one of them. It runs on a goroutine of its own beside a held wait's sampler
// (storetest.HoldPastTries), so it fails no test: it answers what ended it.
func (l *countsLoop) driveUntil(at time.Time, done func() (bool, error)) heldLoopAnswer {
	for steps := 1; ; steps++ {
		l.letOn(at)
		select {
		case event := <-l.events:
			at = event.at
		case <-l.done:
			return heldLoopAnswer{steps, errors.New("the counts loop returned")}
		}
		finished, err := done()
		if err != nil || finished {
			return heldLoopAnswer{steps, err}
		}
	}
}

// letOn lets the loop on from the wait it is parked at, for the moment until, off the test's
// goroutine, where release, which reads the loop's timer armed through the test's t (armed),
// cannot run. It moves the fake to until first, when until lies ahead, so the wait the loop arms
// once let on (CountsDeps.wait's Sleep) is of zero and returns at once. A loop that has returned
// takes no resume, and letOn then returns without one.
func (l *countsLoop) letOn(until time.Time) {
	if until.After(l.fake.Now()) {
		l.fake.Set(until)
	}
	select {
	case l.resume <- struct{}{}:
	case <-l.done:
	}
}

// requireLockTimeouts fails the test unless each line of records at ERROR whose message is message
// logs an error with a lock_timeout's SQLSTATE, 55P03, and at least one such line was logged: each
// wait ended at its lock budget, countsLockTimeout, and not at its work's budget.
func requireLockTimeouts(t *testing.T, records *logtest.Recorder, message string) {
	t.Helper()
	failed := passRecords(records, slog.LevelError, message)
	if len(failed) == 0 {
		t.Fatalf("the loop logged no %q while the lock was held, want each wait to end at its lock budget", message)
	}
	for _, record := range failed {
		logged, _ := attrsOf(record)["error"].Any().(error)
		var pgErr *pgconn.PgError
		if !errors.As(logged, &pgErr) || pgErr.Code != "55P03" {
			t.Errorf("%q logs %v, want a lock timeout (SQLSTATE 55P03)", message, logged)
		}
	}
}

// heldCounts is the counts lock as another session's transaction holds it, the statement an
// earlier build's counts transaction takes it with; heldPart is a part's lock so held.
var heldCounts = storetest.HeldWaitLock{
	Take: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, heldCountsLock)
		return err
	},
	Statement: heldCountsStatement,
}

func heldPart(ledger, kind string, part int) storetest.HeldWaitLock {
	return storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1::text), $2::int)`, ledger+":"+kind, part)
			return err
		},
		Statement: heldPartStatement,
	}
}

// foldingLoop starts the counts loop (RunCounts) on a fake clock and a pool of one connection of
// its own over database, whose counts are filled, lets its first run, a recount, end, and answers
// it parked at its first fold's wait, with its log and its backend. A component written then
// leaves one delta row for that fold to fold (unfolded).
func foldingLoop(t *testing.T, database *store.Store, project string, snapshot int) (*countsLoop, countsEvent, *logtest.Recorder, uint32) {
	t.Helper()
	seedComponentsArchitecture(t, database.Pool, project, snapshot)
	fillCounts(t, database)
	loopStore, pid := oneConnectionCounts(t, database)
	records := &logtest.Recorder{}
	loop := newCountsLoop(clocktest.New(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)))
	loop.start(t, CountsDeps{Store: loopStore, Logger: slog.New(records)})
	first := loop.next(t)
	loop.release(t, first.at)
	parked := loop.next(t)
	if failed := passRecords(records, slog.LevelError, recountFailedLine); len(failed) != 0 {
		t.Fatalf("the loop's first run, a recount, failed: %v", records.Records())
	}
	insertComponent(t, database.Pool, project, "held", snapshot)
	return loop, parked, records, pid
}

// unfolded reports, off the test's goroutine, whether database holds no delta row.
func unfolded(database *store.Store) func() (bool, error) {
	return func() (bool, error) {
		var deltas int
		err := database.Pool.QueryRow(context.Background(), `select count(*) from search_coverage_deltas`).Scan(&deltas)
		return deltas == 0, err
	}
}

// recountingLoop starts the counts loop on a fake clock and a pool of one connection of its own
// over database, whose counts are filled with a window row in the first part of the first window
// kind, and answers it parked at its first run, a recount, with its log and its backend. Its pass
// runs one transaction at a time (partRepaired, passWorkers), so no other transaction of it is cut
// off on the loop's one connection when a held part fails, and a failed recount runs again at once
// (backoffRandom 0).
func recountingLoop(t *testing.T, database *store.Store) (*countsLoop, countsEvent, *logtest.Recorder, uint32) {
	t.Helper()
	insertPartRows(t, database.Pool, windowCoverageKinds[0], "00000000#a", "80000000#a")
	fillCounts(t, database)
	loopStore, pid := oneConnectionCounts(t, database)
	records := &logtest.Recorder{}
	loop := newCountsLoop(clocktest.New(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)))
	loop.start(t, CountsDeps{Store: loopStore, Logger: slog.New(records), backoffRandom: fractions(0), partRepaired: func(string, int) {}})
	return loop, loop.next(t), records, pid
}

// recounted reports whether records holds the line of a recount that ended.
func recounted(records *logtest.Recorder) func() (bool, error) {
	return func() (bool, error) { return len(passRecords(records, slog.LevelInfo, recountedLine)) > 0, nil }
}

// TestTheFoldsWaitForTheCountsLockOutsideTheirTransactions drives the counts loop (RunCounts) on a
// fake clock and a pool of one connection while another session holds the counts lock for
// storetest.HeldWaitSpan. Each fold waits for it at most its lock budget, countsLockTimeout, ends
// with a lock timeout, and the loop folds again at its next period, as it does at any failed fold;
// every sample of the loop's backend shows no transaction older than
// storetest.HeldWaitTransactionBound and a wait on the session-level counts lock alone, never one
// inside BEGIN. Once the holder ends, a fold folds the delta row written before the hold and the
// counts answer what main's statement answers.
func TestTheFoldsWaitForTheCountsLockOutsideTheirTransactions(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock
	// bound the parallel tests' load could make a correct fold miss.
	database := storetest.Open(t)
	loop, parked, records, pid := foldingLoop(t, database, "HELD", 906)
	got, samples := storetest.HoldPastTries(t, database, pid, heldCounts, func() heldLoopAnswer {
		return loop.driveUntil(parked.at, unfolded(database))
	})
	samples.RequireOutside(t, heldCountsStatement)
	if got.err != nil || got.steps < 2 {
		t.Fatalf("the loop after the hold = %+v, want a fold that failed behind the holder and one that folded", got)
	}
	requireLockTimeouts(t, records, foldFailedLine)
	requireMainsAnswer(t, database, "after the folds waited behind the held counts lock")
}

// TestAFoldThatWaitedForTheCountsLockFoldsInAnotherTransaction drives the counts loop's next fold
// while another session holds the counts lock, and releases it the moment a sample of pg_locks sees
// the fold wait, well inside the fold's lock budget (storetest.ContendedWrite): the same fold folds
// the delta row, and its wait and its delete of search_coverage_deltas ran in different
// virtualtransactions. A build whose fold waits inside its transaction shows one virtualtransaction
// for both.
func TestAFoldThatWaitedForTheCountsLockFoldsInAnotherTransaction(t *testing.T) {
	// Not parallel: the fold's one-second lock budget bounds its wait and its held-back write, a
	// wall-clock bound the parallel tests' load could make a correct fold miss.
	database := storetest.Open(t)
	loop, parked, _, _ := foldingLoop(t, database, "SEEN", 908)
	got, witnessed := storetest.ContendedWrite(t, database, heldCounts.Writing("search_coverage_deltas"), func() heldLoopAnswer {
		return loop.driveUntil(parked.at, unfolded(database))
	})
	witnessed.RequireSeparate(t)
	if got.err != nil || got.steps != 1 {
		t.Fatalf("the loop after the contended fold = %+v, want the fold that waited to have folded", got)
	}
	requireMainsAnswer(t, database, "after a fold that waited for the counts lock")
}

// TestThePartRepairsWaitForTheirPartsLockOutsideTheirTransactions drives the counts loop's recount
// on a fake clock and a pool of one connection while another session holds the lock of the first
// window part the recount repairs for storetest.HeldWaitSpan. Each try of that part waits at most
// countsLockTimeout and fails with a lock timeout, the part is tried once more, the recount fails,
// and the loop recounts again after its backoff, as it does at any failed recount; every sample of
// the loop's backend shows no transaction older than storetest.HeldWaitTransactionBound and a wait
// on the session-level part lock alone. Once the holder ends a recount ends, and every ledger and
// the report come out exact.
func TestThePartRepairsWaitForTheirPartsLockOutsideTheirTransactions(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock
	// bound the parallel tests' load could make a correct repair miss.
	database := storetest.Open(t)
	loop, parked, records, pid := recountingLoop(t, database)
	got, samples := storetest.HoldPastTries(t, database, pid, heldPart(windowPartsLedger, windowCoverageKinds[0], 0), func() heldLoopAnswer {
		return loop.driveUntil(parked.at, recounted(records))
	})
	samples.RequireOutside(t, heldPartStatement)
	if got.err != nil || got.steps < 2 {
		t.Fatalf("the loop after the hold = %+v, want a recount that failed behind the holder and one that ended", got)
	}
	requireLockTimeouts(t, records, recountFailedLine)
	requireWindowLedger(t, database)
	requireMainsAnswer(t, database, "after a part's repairs waited behind its held lock")
}

// TestAPartRepairThatWaitedForItsLockRepairsInAnotherTransaction drives the counts loop's recount
// while another session holds the lock of the first window part it repairs, and releases it the
// moment a sample of pg_locks sees the repair wait (storetest.ContendedWrite): the same recount
// ends, and the part's wait and its write of search_coverage_window_parts ran in different
// virtualtransactions. A build whose repair waits inside its transaction shows one for both.
func TestAPartRepairThatWaitedForItsLockRepairsInAnotherTransaction(t *testing.T) {
	// Not parallel: the repair's one-second lock budget bounds its wait and its held-back write, a
	// wall-clock bound the parallel tests' load could make a correct repair miss.
	database := storetest.Open(t)
	loop, parked, records, _ := recountingLoop(t, database)
	got, witnessed := storetest.ContendedWrite(t, database, heldPart(windowPartsLedger, windowCoverageKinds[0], 0).Writing("search_coverage_window_parts"), func() heldLoopAnswer {
		return loop.driveUntil(parked.at, recounted(records))
	})
	witnessed.RequireSeparate(t)
	if got.err != nil || got.steps != 1 {
		t.Fatalf("the loop after the contended repair = %+v, want the recount whose part waited to have ended", got)
	}
	requireWindowLedger(t, database)
	requireMainsAnswer(t, database, "after a part's repair waited for its lock")
}

// TestAFoldCancelledWhileItWaitsForTheCountsLockLeavesNoLockOrConnection cancels a fold while it
// waits behind another session's counts lock, before its transaction begins: the fold answers the
// cancellation, its pool holds no acquired connection, no session but the holder's holds or waits
// for an advisory lock, and once the holder ends a fold on the same pool folds.
func TestAFoldCancelledWhileItWaitsForTheCountsLockLeavesNoLockOrConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedComponentsArchitecture(t, database.Pool, "GONE", 907)
	fillCounts(t, database)
	insertComponent(t, database.Pool, "GONE", "gone", 907)
	loopStore, pid := oneConnectionCounts(t, database)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	mustExec(t, holder, heldCountsLock)
	var holderPID uint32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	// A fold whose lock budget passes before the cancel ends with a lock timeout instead, which
	// says nothing of a cancellation; the next attempt cancels sooner after its queue.
	for attempt := 1; ; attempt++ {
		waiting, cancel := context.WithCancel(poolguard.ForConcurrentWorker(ctx))
		ended := make(chan error, 1)
		go func() { ended <- (CountsDeps{Store: loopStore}).fold(waiting) }()
		if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, ended); early {
			cancel()
			t.Fatalf("the fold answered %v before it queued behind the held counts lock", answer)
		}
		cancel()
		err := testwait.Receive(t, "the cancelled fold to answer", ended)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" && attempt < 5 {
			t.Logf("attempt %d ended at its lock budget before the cancel: %v", attempt, err)
			pid = loopPID(t, loopStore)
			continue
		}
		if !errors.Is(err, context.Canceled) && !pgconn.Timeout(err) {
			t.Fatalf("the cancelled fold answered %v, want its cancellation", err)
		}
		break
	}
	// A try its context cut off has had its connection closed by pgx, and the pool destroys a
	// closed connection it is handed back on a goroutine of its own.
	testwait.Until(t, "the fold's pool to hold no acquired connection after the cancel (the count last read)", func() (int32, bool) {
		acquired := loopStore.Pool.Stat().AcquiredConns()
		return acquired, acquired == 0
	})
	testwait.Until(t, "no session but the holder to hold or wait for an advisory lock (the sessions last read)", func() (int, bool) {
		var others int
		if err := database.Pool.QueryRow(ctx, `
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
	if err := (CountsDeps{Store: loopStore}).fold(poolguard.ForConcurrentWorker(ctx)); err != nil {
		t.Fatalf("a fold on the same pool once the holder ended: %v", err)
	}
	requireMainsAnswer(t, database, "after a cancelled fold and the next")
}

// loopPID is the backend of loopStore's one connection now (oneConnectionCounts).
func loopPID(t *testing.T, loopStore *store.Store) uint32 {
	t.Helper()
	conn, err := loopStore.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the fold's connection: %v", err)
	}
	defer conn.Release()
	return conn.Conn().PgConn().PID()
}
