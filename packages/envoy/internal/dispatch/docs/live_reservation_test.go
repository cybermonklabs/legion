package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
)

// reservationTestApplication is the application_name of the connections these tests hold locks
// and sample on, so a sample of the writer's backends counts none of them.
const reservationTestApplication = "dispatch-reservation-test"

// reservedRoomHolderSpan is how long each queued holder of a document room keeps it once granted:
// three of them make a wait of between two and three spans, past the 5 s a transaction is held to.
const reservedRoomHolderSpan = 3 * time.Second

// connectApartFrom opens a connection of its own to database, named reservationTestApplication,
// closed when t ends.
func connectApartFrom(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	config := database.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = reservationTestApplication
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	testcleanup.Add(t, func() { conn.Close(context.Background()) })
	return conn
}

// waitsOnALock reports whether backend pid of database waits on a lock.
func waitsOnALock(t *testing.T, conn *pgx.Conn, pid uint32) bool {
	t.Helper()
	var waits bool
	if err := conn.QueryRow(context.Background(), `
		select exists (select from pg_stat_activity
			where datname = current_database() and pid = $1 and `+lockwaittest.Waiting+`)`, pid).Scan(&waits); err != nil {
		t.Fatalf("read whether backend %d waits: %v", pid, err)
	}
	return waits
}

// queueRoomHolders takes room's lock in three transactions of their own, each kept for
// reservedRoomHolderSpan once granted, the second and third queued behind the first.
// Sampling starts before the first holder takes the lock. The last holder also waits for release
// so the witness can hold back the actual edit's writes before the queue lets them through.
func queueRoomHolders(t *testing.T, database *store.Store, room string) (*storetest.WriteWitness, func()) {
	t.Helper()
	ctx := context.Background()
	key := store.RoomKey(room)
	watch := connectApartFrom(t, database)
	var group sync.WaitGroup
	var holders [3]*pgx.Conn
	var pids []uint32
	for index := range holders {
		holders[index] = connectApartFrom(t, database)
		pids = append(pids, holders[index].PgConn().PID())
	}
	witness := storetest.StartWriteWitness(t, database, pids...)
	letLastGo := make(chan struct{})
	release := sync.OnceFunc(func() { close(letLastGo) })
	testcleanup.Add(t, func() { release(); group.Wait() })
	for index, conn := range holders {
		granted := make(chan error, 1)
		group.Go(func() {
			tx, err := conn.Begin(ctx)
			if err != nil {
				granted <- err
				return
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, key.Xact, key.Args...); err != nil {
				granted <- err
				return
			}
			granted <- nil
			select {
			case <-time.After(reservedRoomHolderSpan):
			case <-t.Context().Done():
				return
			}
			// This runs on a goroutine of the group, where a failure of the test must not be
			// raised: a wait that gives up is reported and the holder rolls back.
			if index == len(holders)-1 {
				if _, err := testwait.ReceiveInHelper("queueRoomHolders", "the queue's write witness to be ready", letLastGo); err != nil {
					t.Errorf("room holder %d: %v", index+1, err)
					return
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Errorf("commit room holder %d: %v", index+1, err)
			}
		})
		if index == 0 {
			if err := testwait.Receive(t, "the first room holder's lock", granted); err != nil {
				t.Fatalf("take the first room holder's lock: %v", err)
			}
			continue
		}
		pid := conn.PgConn().PID()
		testwait.Until(t, fmt.Sprintf("room holder %d to queue", index+1), func() (bool, bool) {
			waits := waitsOnALock(t, watch, pid)
			return waits, waits
		})
	}
	return witness, release
}

// writeBehindRoomQueue witnesses the same call from before any queued holder acquires the room
// through the call's commit. pid belongs to the call's single-connection store, not a holder or a
// background writer. Holding writes back makes even the edit's shortest transaction observable.
func writeBehindRoomQueue[T any](t *testing.T, database *store.Store, room string, pid uint32, call func() T) (T, storetest.LockTransactions) {
	t.Helper()
	witness, release := queueRoomHolders(t, database, room)
	answered := make(chan T, 1)
	go func() { answered <- call() }()
	testwait.Until(t, "the live edit's own waiting request to be sampled", func() (bool, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("the live edit answered %+v before its waiting request was sampled", answer)
		default:
		}
		seen := witness.SawWaiting(pid)
		return seen, seen
	})
	return storetest.WitnessRelease(t, witness, storetest.HeldKey(store.RoomKey(room)), pid, release, answered)
}

// sampleRoomTries samples, every 50 ms until stop runs, how long each transaction of database's
// backends but the test's own has been open while it runs a session-level room lock's try, and
// answers the longest and whether it saw one; a read that fails fails the test at stop. The
// sampler ends once, at stop or at the test's end, whichever comes first, so a test that fails
// before it stops leaves none running.
func sampleRoomTries(t *testing.T, database *store.Store) (stop func() (time.Duration, bool)) {
	t.Helper()
	conn := connectApartFrom(t, database)
	quit := make(chan struct{})
	type sampled struct {
		longest time.Duration
		saw     bool
		err     error
	}
	ended := make(chan sampled, 1)
	go func() {
		var samples sampled
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			var age *time.Duration
			err := conn.QueryRow(context.Background(), `
				select max(clock_timestamp() - xact_start) from pg_stat_activity
				where datname = current_database() and application_name <> $1
				  and query like '%pg_advisory_lock(hashtext%'`, reservationTestApplication).Scan(&age)
			switch {
			case err != nil && samples.err == nil:
				samples.err = fmt.Errorf("sample the room tries: %w", err)
			case err == nil && age != nil:
				samples.saw = true
				samples.longest = max(samples.longest, *age)
			}
			select {
			case <-quit:
				ended <- samples
				return
			case <-ticker.C:
			}
		}
	}()
	var once sync.Once
	var seen sampled
	finish := func() {
		once.Do(func() {
			close(quit)
			seen = testwait.Receive(t, "the sampler to stop", ended)
		})
	}
	testcleanup.Add(t, finish)
	return func() (time.Duration, bool) {
		t.Helper()
		finish()
		if seen.err != nil {
			t.Fatal(seen.err)
		}
		return seen.longest, seen.saw
	}
}

// joinedTransactionAge is how long tx has been open, read off its backend's xact_start. It fails
// no test, so the call a goroutine of the test runs may read it.
func joinedTransactionAge(ctx context.Context, tx pgx.Tx) (time.Duration, error) {
	var age time.Duration
	if err := tx.QueryRow(ctx, `select clock_timestamp() - xact_start from pg_stat_activity where pid = pg_backend_pid()`).Scan(&age); err != nil {
		return 0, fmt.Errorf("read the transaction's age: %w", err)
	}
	return age, nil
}

// reservedEdit is a live edit of artifactID, the document of issue DOC-1, the way the API's live
// writes make it: the owner, the flush, the writer slot and the room held before the transaction
// begins (LiveWriteReservation), then the edit and its commit. It answers the transaction's age
// just before its commit. It calls no method of a test, so a goroutine of the test may run it.
func reservedEdit(ctx context.Context, service *Service, artifactID string, ops []model.EditOp) (time.Duration, error) {
	reservation := service.ReserveLiveWrite(artifactID)
	defer reservation.Release()
	steps, err := reservation.Steps(ctx)
	if err != nil {
		return 0, err
	}
	tx, err := service.store.Pool.BeginHolding(ctx, pgx.TxOptions{}, append([]store.HoldStep{store.HoldOwners(store.IssueOwner("DOC-1"))}, steps...)...)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(reservation.Context(ctx), tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, ops, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
		return 0, err
	}
	age, err := joinedTransactionAge(ctx, tx)
	if err != nil {
		return 0, err
	}
	return age, ledger.Commit(ctx)
}

// A live edit whose owner, flush, writer slot and room are held before its transaction begins
// (LiveWriteReservation) waits behind three queued holders of the document's room with no
// transaction of its own open past one try: it commits, its tries were each open under
// SessionLockTry and a margin, its transaction under 1 s, and the flush it made before it held the
// room ran, with no line saying it was skipped.
func TestALiveEditBehindQueuedRoomHoldersWaitsOutsideItsTransaction(t *testing.T) {
	// Not parallel: it holds the edit's transactions to wall-clock bounds (2.25 s a try, 1 s the
	// transaction) over a wait of about 9 s.
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n")
	logs, logger := testLogger(slog.LevelInfo)
	runner := storetest.SingleConnection(t, database)
	service := newTestServiceOnTo(t, runner, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	ctx := poolguard.WithTransactionTracking(context.Background())

	pid := backendOf(t, runner)
	stop := sampleRoomTries(t, database)
	started := time.Now()
	type result struct {
		age time.Duration
		err error
	}
	edited, identity := writeBehindRoomQueue(t, database, artifactID, pid, func() result {
		age, err := reservedEdit(ctx, service, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Beta"}})
		return result{age, err}
	})
	waited := time.Since(started)
	age, err := edited.age, edited.err
	longest, saw := stop()
	if err != nil {
		t.Fatalf("the reserved edit: %v", err)
	}
	identity.RequireSeparate(t)
	t.Logf("waited %v; longest room try open %v; transaction open %v before its commit", waited, longest, age)
	if waited < 2*reservedRoomHolderSpan {
		t.Errorf("the edit waited %v, want at least %v behind the queue", waited, 2*reservedRoomHolderSpan)
	}
	if !saw {
		t.Errorf("the sampler saw no room try")
	}
	if bound := storetest.HeldWaitTransactionBound; longest >= bound {
		t.Errorf("a room try's transaction was open %v, want under %v", longest, bound)
	}
	if age >= time.Second {
		t.Errorf("the edit's transaction was open %v before its commit, want under 1s", age)
	}
	if skipped := linesHolding(logs.String(), "the flush is skipped"); skipped != "" {
		t.Errorf("the edit's flush was skipped:\n%s", skipped)
	}
	if got := liveMarkdownOf(t, service, artifactID); !strings.Contains(got, "Beta paragraph.") {
		t.Errorf("the document reads %q after the edit, want the edit in it", got)
	}
}

// The negative control of TestALiveEditBehindQueuedRoomHoldersWaitsOutsideItsTransaction: the same
// queue, with the room's lock taken inside the transaction (lockDocumentRoom, the lock a live
// write takes there), keeps that transaction open past the 5 s a transaction is held to.
func TestALiveEditBehindQueuedRoomHoldersInsideItsTransactionKeepsItOpen(t *testing.T) {
	// Not parallel: it reads how long a transaction stayed open over a wait of about 9 s.
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n")
	runner := storetest.SingleConnection(t, database)
	service := newTestServiceOn(t, runner)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	ctx := poolguard.WithTransactionTracking(context.Background())
	type result struct {
		age time.Duration
		err error
	}
	edited, identity := writeBehindRoomQueue(t, database, artifactID, backendOf(t, runner), func() result {
		tx, err := runner.Pool.Begin(ctx)
		if err != nil {
			return result{err: err}
		}
		defer tx.Rollback(ctx)
		if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
			return result{err: err}
		}
		age, err := joinedTransactionAge(ctx, tx)
		if err != nil {
			return result{err: err}
		}
		joined, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Beta"}},
			model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
			return result{err: err}
		}
		return result{age: age, err: ledger.Commit(ctx)}
	})
	if edited.err != nil {
		t.Fatalf("the live edit that waited inside its transaction: %v", edited.err)
	}
	if age := edited.age; age <= 5*time.Second {
		t.Errorf("the transaction that waited for the room inside was open %v once it held it, want over 5s", age)
	}
	t.Logf("%s", identity)
	if err := identity.Shared(); err != nil {
		t.Errorf("the in-transaction control did not wait and write in one virtualtransaction: %v", err)
	}
	if err := identity.Separate(); err == nil {
		t.Error("the identity check accepted the live edit's in-transaction room wait")
	}
	if got := liveMarkdownOf(t, service, artifactID); !strings.Contains(got, "Beta paragraph.") {
		t.Errorf("the document reads %q after the control's commit, want the edit in it", got)
	}
}

// A second live write of a document whose writer slot a first one holds, past its commit, waits
// for that slot outside any transaction (LiveWriteReservation): while it waits the database holds
// no open transaction at all, and once the first write lets the slot go the second commits.
func TestASecondLiveWriteWaitsForTheSlotOutsideAnyTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n\nGamma paragraph.\n")
	service := newTestServiceOn(t, database)
	service.hooks = newTestHooks()
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nGamma paragraph.\n")
	if err := service.ArmLiveWritePause(artifactID, PauseAfterCommit); err != nil {
		t.Fatalf("arm the first write's pause: %v", err)
	}
	first := make(chan error, 1)
	go func() {
		_, err := reservedEdit(poolguard.WithTransactionTracking(context.Background()), service, artifactID,
			[]model.EditOp{{Op: "replace", Find: "Alpha", With: "Beta"}})
		first <- err
	}()
	if err := service.AwaitLiveWriteParked(testwait.Context(t), artifactID, PauseAfterCommit); err != nil {
		t.Fatalf("await the first write's park: %v", err)
	}

	acquired := database.Pool.Stat().AcquiredConns()
	second := make(chan error, 1)
	go func() {
		_, err := reservedEdit(poolguard.WithTransactionTracking(context.Background()), service, artifactID,
			[]model.EditOp{{Op: "replace", Find: "Gamma", With: "Delta"}})
		second <- err
	}()
	// The second write holds its connection and the owner, and has had its flush answered, while
	// it waits for the slot the parked first write still holds: the database then holds no open
	// transaction, read twice, 200 ms apart, the wait unanswered between.
	testwait.Until(t, "the second write to take its connection and wait with no transaction open", func() (string, bool) {
		held, open := database.Pool.Stat().AcquiredConns(), openTransactions(t, database)
		return fmt.Sprintf("%d connections acquired (want %d), %d transactions open", held, acquired+1, open), held == acquired+1 && open == 0
	})
	testwait.Quiet(t, "the second write's answer while the first holds the slot", second, 200*time.Millisecond,
		"the second write's wait for the slot is read twice, this far apart, to show it holds no transaction across it; an answer is the one sign it stopped waiting, and nothing reports a wait that goes on")
	if open := openTransactions(t, database); open != 0 {
		t.Errorf("%d transactions are open while the second write waits for the writer slot, want none", open)
	}

	if _, err := service.ReleaseLiveWritePause(artifactID, PauseAfterCommit); err != nil {
		t.Fatalf("release the first write: %v", err)
	}
	if err := testwait.Receive(t, "the first write", first); err != nil {
		t.Errorf("the first write: %v", err)
	}
	if err := testwait.Receive(t, "the second write", second); err != nil {
		t.Errorf("the second write: %v", err)
	}
	if got := liveMarkdownOf(t, service, artifactID); !strings.Contains(got, "Beta paragraph.") || !strings.Contains(got, "Delta paragraph.") {
		t.Errorf("the document reads %q, want both writes in it", got)
	}
}

// A reservation released with no transaction's write having taken its slot over gives the slot
// back, once; one whose slot a write took over leaves it to that write's ledger, and its release
// after the ledger's end changes nothing.
func TestAReservationEndsItsSlotOnceWhicheverWayItsTransactionEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	ctx := poolguard.WithTransactionTracking(context.Background())
	holder := func(t *testing.T) *liveWrite {
		t.Helper()
		state := service.lockExistingState(artifactID)
		if state == nil {
			return nil
		}
		writer := state.liveWriter
		service.unlockState(artifactID, state)
		return writer
	}

	t.Run("released before any write took it", func(t *testing.T) {
		reservation := service.ReserveLiveWrite(artifactID)
		defer reservation.Release()
		tx, err := database.Pool.BeginHolding(ctx, pgx.TxOptions{}, append([]store.HoldStep{store.HoldOwners(store.IssueOwner("DOC-1"))}, stepsOf(t)(reservation.Steps(ctx))...)...)
		if err != nil {
			t.Fatalf("begin holding: %v", err)
		}
		defer tx.Rollback(ctx)
		if holder(t) == nil {
			t.Fatalf("the reservation holds no writer slot")
		}
		_ = tx.Rollback(ctx)
		reservation.Release()
		reservation.Release()
		if holder(t) != nil {
			t.Errorf("the writer slot is still held after the release")
		}
	})

	t.Run("taken over by the transaction's write and rolled back", func(t *testing.T) {
		reservation := service.ReserveLiveWrite(artifactID)
		defer reservation.Release()
		tx, err := database.Pool.BeginHolding(ctx, pgx.TxOptions{}, append([]store.HoldStep{store.HoldOwners(store.IssueOwner("DOC-1"))}, stepsOf(t)(reservation.Steps(ctx))...)...)
		if err != nil {
			t.Fatalf("begin holding: %v", err)
		}
		defer tx.Rollback(ctx)
		reserved := holder(t)
		joined, ledger := service.Join(reservation.Context(ctx), tx)
		defer ledger.Discard()
		if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Beta"}}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
			t.Fatalf("edit: %v", err)
		}
		if ledger.liveWriteFor(artifactID) != reserved {
			t.Errorf("the transaction's write took another slot than the reservation's")
		}
		_ = tx.Rollback(ctx)
		ledger.Discard()
		if holder(t) != nil {
			t.Errorf("the writer slot is still held after the transaction's ledger ended")
		}
		reservation.Release()
		if holder(t) != nil {
			t.Errorf("the writer slot is held after the reservation's release")
		}
	})
}

// reservedTransaction begins a transaction holding the owner of artifactID, the document of issue
// DOC-1, and a reservation of its flush, writer slot and room (LiveWriteReservation), as the API's
// live writes begin theirs, and joins the service to it. It answers the joined context, which
// carries the reservation, and the ledger; the transaction rolls back, the ledger is discarded and
// the reservation released when t ends.
func reservedTransaction(t *testing.T, ctx context.Context, service *Service, artifactID string) (context.Context, *Ledger) {
	t.Helper()
	reservation := service.ReserveLiveWrite(artifactID)
	testcleanup.Add(t, reservation.Release)
	tx, err := service.store.Pool.BeginHolding(ctx, pgx.TxOptions{}, append([]store.HoldStep{store.HoldOwners(store.IssueOwner("DOC-1"))}, stepsOf(t)(reservation.Steps(ctx))...)...)
	if err != nil {
		t.Fatalf("begin holding the document's owner and its reservation: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	joined, ledger := service.Join(reservation.Context(ctx), tx)
	testcleanup.Add(t, ledger.Discard)
	return joined, ledger
}

// An edit with no operation, which is how a caller reads a document's token, made in a transaction
// whose reservation holds the document's writer slot reads the document without waiting on that
// slot, which is the transaction's own (joinRead): it answers the token, and its commit goes
// through, well within the deadline that stands for the client's patience.
func TestAReservedEditWithNoOperationWaitsOnNoSlotOfItsOwn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	ctx, cancel := context.WithTimeout(poolguard.WithTransactionTracking(context.Background()), 10*time.Second)
	defer cancel()
	joined, ledger := reservedTransaction(t, ctx, service, artifactID)
	outcome, err := service.ApplyOps(joined, artifactID, []model.EditOp{}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
	if err != nil {
		t.Fatalf("the edit with no operation under its own reservation: %v", err)
	}
	if outcome.Token == "" {
		t.Errorf("the edit with no operation answered no token")
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// A comment anchored to a mark the document already holds, in a transaction whose reservation
// holds the document's writer slot, verifies the mark - a read of the room, before any fork - and
// then joins the document's write, pins its version and commits, without waiting on the slot that
// is its own (joinRead), as the API's anchored comment create does (api/anchors.go, VerifyMark
// before JoinWrite).
func TestAReservedMarkAnchorVerifiesItsMarkWaitingOnNoSlotOfItsOwn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before the anchor")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before the anchor")
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := commentAnchor(service, artifactID, "c1", "before", alice); err != nil {
		t.Fatalf("place the mark the comment anchors to: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	ctx, cancel := context.WithTimeout(poolguard.WithTransactionTracking(context.Background()), 10*time.Second)
	defer cancel()
	joined, ledger := reservedTransaction(t, ctx, service, artifactID)
	joined = WithCommentMarks(joined)
	if _, err := service.VerifyMark(joined, artifactID, MarkComment, "c1"); err != nil {
		t.Fatalf("verify the mark under its own reservation: %v", err)
	}
	if err := service.JoinWrite(joined, artifactID); err != nil {
		t.Fatalf("join the document's write: %v", err)
	}
	if _, err := service.SnapshotVersion(joined, artifactID, alice); err != nil {
		t.Fatalf("pin the anchor's version: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// A request whose reservation took a warm room's writer slot and that is refused before its first
// document write - its transaction rolled back, its reservation released - leaves the room as it
// stood: the same generation, the same settlement armed, and the warmed mark in place. A slot moves
// those only once the transaction's first write opens it (openWriter).
func TestARefusedReservationLeavesAWarmRoomAsItWas(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	editLiveTree(t, service, artifactID, replaceRun("Alpha", "Beta"))
	type roomMarks struct {
		generation uint64
		settle     any
		armed      bool
		warmed     *warmedRoom
	}
	read := func(t *testing.T) roomMarks {
		t.Helper()
		state := service.lockExistingState(artifactID)
		if state == nil {
			t.Fatalf("the document's room is not resident")
		}
		defer service.unlockState(artifactID, state)
		return roomMarks{generation: state.roomGeneration, settle: state.settle, armed: service.isSettleTimerArmed(state.settle), warmed: state.warmed}
	}
	warmed := &warmedRoom{load: &residentLoad{}}
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatalf("the document's room is not resident")
	}
	state.warmed = warmed
	service.unlockState(artifactID, state)
	testcleanup.Add(t, func() {
		if state := service.lockExistingState(artifactID); state != nil {
			state.warmed = nil
			service.unlockState(artifactID, state)
		}
	})
	before := read(t)
	if !before.armed {
		t.Fatalf("the browser's edit left no settlement armed")
	}

	ctx := poolguard.WithTransactionTracking(context.Background())
	reservation := service.ReserveLiveWrite(artifactID)
	tx, err := database.Pool.BeginHolding(ctx, pgx.TxOptions{}, append([]store.HoldStep{store.HoldOwners(store.IssueOwner("DOC-1"))}, stepsOf(t)(reservation.Steps(ctx))...)...)
	if err != nil {
		t.Fatalf("begin holding: %v", err)
	}
	_ = tx.Rollback(ctx)
	reservation.Release()

	after := read(t)
	if after.generation != before.generation {
		t.Errorf("the refused request moved the room's generation from %d to %d", before.generation, after.generation)
	}
	if after.settle != before.settle || !after.armed {
		t.Errorf("the refused request took over the room's armed settlement (armed after: %t)", after.armed)
	}
	if after.warmed != warmed {
		t.Errorf("the refused request cleared the room's warmed mark")
	}
}

// The reservations of several documents one transaction writes (LiveWriteReservations) refuse
// their hold where one document's room gives its slot to no one outside a transaction - reloading,
// or failed - with the refusal the transaction's write of that document meets, and begin nothing.
// An ended hold (store.ErrHoldEnds) would begin holding the documents before it alone, and a room
// that reloads or recovers before the transaction's write reaches it would let the transaction on
// to the documents after it, to wait for their rooms inside. With the first of two documents'
// rooms reloading, and then failed, the hold is refused, nothing begins and neither document's
// writer slot is held; once the room is back the same hold takes both slots.
func TestSeveralDocumentsReservationsRefuseTheHoldOnARoomThatGivesNoSlot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	first := createDocument(t, database, "Alpha paragraph.\n")
	second := createDocument(t, database, "Beta paragraph.\n")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, first, "Alpha paragraph.\n")
	seedServiceText(t, service, second, "Beta paragraph.\n")
	ctx := poolguard.WithTransactionTracking(context.Background())
	held := func(artifactID string) bool {
		state := service.lockExistingState(artifactID)
		if state == nil {
			return false
		}
		defer service.unlockState(artifactID, state)
		return state.liveWriter != nil
	}
	begin := func() (pgx.Tx, *LiveWriteReservations, error) {
		reserved := service.ReserveLiveWrites([]string{first, second})
		tx, err := database.Pool.BeginHolding(ctx, pgx.TxOptions{}, append([]store.HoldStep{store.HoldOwners(store.IssueOwner("DOC-1"))}, stepsOf(t)(reserved.Steps(ctx))...)...)
		return tx, reserved, err
	}
	for _, unavailable := range []struct {
		name       string
		set, clear func(*roomState)
		refusal    error
	}{
		{"reloading", func(state *roomState) { state.reloading = true }, func(state *roomState) { state.reloading = false }, errRoomReloading},
		{"failed", func(state *roomState) { state.failed = errors.New("the room failed") }, func(state *roomState) { state.failed = nil }, ErrServiceUnavailable},
	} {
		t.Run(unavailable.name, func(t *testing.T) {
			state := service.lockState(first)
			unavailable.set(state)
			service.unlockState(first, state)
			tx, reserved, err := begin()
			state = service.lockState(first)
			unavailable.clear(state)
			service.unlockState(first, state)
			reserved.Release()
			if tx != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("the hold of both documents began with the first's room %s", unavailable.name)
			}
			if !errors.Is(err, unavailable.refusal) {
				t.Fatalf("the hold answered %v, want the refusal %v", err, unavailable.refusal)
			}
			if held(first) || held(second) {
				t.Fatalf("a writer slot is held after the refused hold (first %t, second %t)", held(first), held(second))
			}
		})
	}
	tx, reserved, err := begin()
	defer reserved.Release()
	if err != nil {
		t.Fatalf("hold both documents once the room is back: %v", err)
	}
	defer tx.Rollback(ctx)
	if !held(first) || !held(second) {
		t.Fatalf("the hold holds the first slot %t and the second %t, want both", held(first), held(second))
	}
}

// Two holds of several documents each (LiveWriteReservations), as the closes of two issues on two
// processes take them, whose documents overlap in two that they name in opposite orders, both
// begin, with no try's transaction open past a try and a margin. The test holds the two shared
// rooms, lets the second hold's try queue, the first's queue behind the holder of the first shared
// room, lets the other shared room go, waits for the second's try to queue behind that holder too,
// and then lets it go. Tried in each caller's order, the second hold would take the second shared
// room and wait for the first, which the first hold takes next and then waits for the second: a
// deadlock, which Postgres ends by failing one of them. Tried in the rooms' sorted order
// (store.HoldRooms), both wait for the first shared room and take it one after the other.
func TestTwoHoldsOfOverlappingDocumentsInOppositeOrdersBothBegin(t *testing.T) {
	// Not parallel: it holds the holds' tries to a wall-clock bound (2.25 s each).
	database := storetest.Open(t)
	documents := []string{
		createIssueDocument(t, database, 1, "Alpha paragraph.\n"),
		createIssueDocument(t, database, 1, "Bravo paragraph.\n"),
		createIssueDocument(t, database, 1, "Charlie paragraph.\n"),
		createIssueDocument(t, database, 2, "Delta paragraph.\n"),
	}
	slices.Sort(documents)
	ctx := context.Background()
	var deadlockTimeout string
	if err := database.Pool.QueryRow(ctx, `show deadlock_timeout`).Scan(&deadlockTimeout); err != nil {
		t.Fatalf("read deadlock_timeout: %v", err)
	}
	t.Logf("documents in room order %v; deadlock_timeout %s", documents, deadlockTimeout)
	holders := map[string]pgx.Tx{}
	for _, room := range documents[1:3] {
		tx, err := connectApartFrom(t, database).Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder of room %s: %v", room, err)
		}
		defer tx.Rollback(ctx)
		key := store.RoomKey(room)
		if _, err := tx.Exec(ctx, key.Xact, key.Args...); err != nil {
			t.Fatalf("hold room %s: %v", room, err)
		}
		holders[room] = tx
	}
	holderPID := func(room string) uint32 { return holders[room].Conn().PgConn().PID() }
	stop := sampleRoomTries(t, database)
	hold := func(issue, name string, rooms []string) <-chan error {
		service := newTestServiceOn(t, database)
		service.settle = time.Hour
		answered := make(chan error, 1)
		go func() {
			ctx := store.WithHoldApplicationName(poolguard.WithTransactionTracking(context.Background()), name)
			reserved := service.ReserveLiveWrites(rooms)
			defer reserved.Release()
			steps, err := reserved.Steps(ctx)
			if err != nil {
				answered <- err
				return
			}
			tx, err := database.Pool.BeginHolding(ctx, pgx.TxOptions{}, append([]store.HoldStep{store.HoldOwners(store.IssueOwner(issue))}, steps...)...)
			if err == nil {
				err = tx.Rollback(ctx)
			}
			answered <- err
		}()
		return answered
	}
	watch := connectApartFrom(t, database)
	queued := func(name string, behind uint32, answered <-chan error) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("%s's try to queue behind backend %d", name, behind), func() (bool, bool) {
			select {
			case err := <-answered:
				t.Fatalf("%s answered %v while a room it holds was held", name, err)
			default:
			}
			var waits bool
			if err := watch.QueryRow(ctx, `
				select exists (select from pg_stat_activity
					where datname = current_database() and application_name = $1
					  and ($2::int = 0 or $2::int = any(pg_blocking_pids(pid))) and `+lockwaittest.Waiting+`)`,
				name, behind).Scan(&waits); err != nil {
				t.Fatalf("read whether %s waits: %v", name, err)
			}
			return waits, waits
		})
	}
	const firstName, secondName = "dispatch-overlap-first", "dispatch-overlap-second"
	second := hold("DOC-2", secondName, []string{documents[2], documents[1], documents[3]})
	queued(secondName, 0, second)
	first := hold("DOC-1", firstName, documents[:3])
	queued(firstName, holderPID(documents[1]), first)
	if err := holders[documents[2]].Rollback(ctx); err != nil {
		t.Fatalf("let room %s go: %v", documents[2], err)
	}
	queued(secondName, holderPID(documents[1]), second)
	if err := holders[documents[1]].Rollback(ctx); err != nil {
		t.Fatalf("let room %s go: %v", documents[1], err)
	}
	firstErr, secondErr := testwait.Receive(t, "the first hold", first), testwait.Receive(t, "the second hold", second)
	if firstErr != nil || secondErr != nil {
		t.Fatalf("the holds of overlapping documents answered %v (first) and %v (second), want both to begin", firstErr, secondErr)
	}
	longest, saw := stop()
	t.Logf("longest room try open %v", longest)
	if !saw {
		t.Fatal("the sampler saw no room try")
	}
	if longest >= storetest.HeldWaitTransactionBound {
		t.Errorf("a room try's transaction was open %v, want under %v", longest, storetest.HeldWaitTransactionBound)
	}
}

// beginHoldOf reserves documents through service as a close of issue holds them, issue's owner
// first (LiveWriteReservations), and answers begin, which takes the hold, begins, rolls back at once
// and answers how long the hold took to begin and its error. begin may run on a goroutine of the
// test's own.
func beginHoldOf(t *testing.T, service *Service, database *store.Store, issue string, documents []string) (begin func() (time.Duration, error)) {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(context.Background())
	reserved := service.ReserveLiveWrites(documents)
	testcleanup.Add(t, reserved.Release)
	steps := append([]store.HoldStep{store.HoldOwners(store.IssueOwner(issue))}, stepsOf(t)(reserved.Steps(ctx))...)
	return func() (time.Duration, error) {
		started := time.Now()
		tx, err := database.Pool.BeginHolding(ctx, pgx.TxOptions{}, steps...)
		waited := time.Since(started)
		if err == nil {
			err = tx.Rollback(ctx)
		}
		reserved.Release()
		return waited, err
	}
}

// roomsNamed is how many rooms flushes name between them.
func roomsNamed(flushes []roomQuery) int {
	named := 0
	for _, flush := range flushes {
		named += len(flush.Rooms)
		if flush.Room != "" {
			named++
		}
	}
	return named
}

// A hold of several documents, as a close takes it, flushes the other processes' rooms of all of
// them with one query and waits for it once (roomQueries.flushRooms): beside a member that never
// answers - a process stalled, or one that has just died - a hold of 50 documents waits one
// roomQueryWait, where one query for each document, each waited for in turn, waits 25 s.
func TestAHoldOfFiftyDocumentsWaitsOnceForAMemberThatNeverAnswersItsFlush(t *testing.T) {
	// Not parallel: it holds the hold to a bound of ten roomQueryWait, 500 ms each.
	database := storetest.Open(t)
	documents := make([]string, 50)
	for index := range documents {
		documents[index] = createIssueDocument(t, database, 1, fmt.Sprintf("Paragraph %d.\n", index))
	}
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	service.roomQueries.wait = roomQueryWait
	runRoomSync(t, newRoomSync(service))
	heard := witnessRoomSync(t, database, ListenerApplicationPrefix+uuid.NewString(), nil)

	waited, err := beginHoldOf(t, service, database, "DOC-1", documents)()
	t.Logf("the hold of %d documents began after %v beside a member that never answers", len(documents), waited)
	if err != nil {
		t.Fatalf("hold the documents: %v", err)
	}
	flushes := flushQueriesOf(t, heardBefore(t, database, heard, documentQueryChannel), service.ProcessID())
	if len(flushes) != 1 || !slices.Equal(flushes[0].Rooms, documents) {
		t.Fatalf("the hold sent %d flush queries naming %d rooms between them; want one naming its %d documents, waited for once", len(flushes), roomsNamed(flushes), len(documents))
	}
	if bound := 10 * roomQueryWait; waited < roomQueryWait || waited >= bound {
		t.Fatalf("the hold began after %v; want one wait of %v for the member that never answers: at least that, and less than %v", waited, roomQueryWait, bound)
	}
}

// A hold of several documents begins only once every other process has stored what its rooms of
// them had applied: task B holds rooms of three of the four documents, each with an edit whose
// append waits at task B's gate, and answers the hold's one flush once, when all three are stored.
// A holds query the test sends after the flush reaches task B's query lane after it, so task B's
// answer to it says task B has handled the flush: it has asked each of the three rooms' appends,
// and the hold has not begun while the gate holds them. Once the gate opens the hold begins, every
// edit stored.
func TestAHoldOfSeveralDocumentsBeginsOnceTheOtherProcessHasStoredEachOfThem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents := make([]string, 4)
	for index := range documents {
		documents[index] = createIssueDocument(t, database, 1, fmt.Sprintf("Paragraph %d.\n", index))
	}
	taskA := newTestServiceOn(t, database)
	taskA.settle = time.Hour
	taskB, gateB := newGatedServiceInstance(t, storetest.SecondProcess(t, database))
	taskA.roomQueries.wait, taskB.roomQueries.wait = roomWait(t), roomWait(t)
	runRoomSync(t, newRoomSync(taskA))
	runRoomSync(t, newRoomSync(taskB))
	heard := witnessRoomSync(t, database, "dispatch-test-flush-witness", nil)
	ctx := context.Background()
	held := documents[:3]
	for index, document := range held {
		seedServiceText(t, taskB, document, fmt.Sprintf("Paragraph %d.\n", index))
		if err := taskB.warmLiveDocument(ctx, document); err != nil {
			t.Fatalf("load task B's room of %s: %v", document, err)
		}
	}
	gateB.hold()
	for index, document := range held {
		editAsPeer(t, taskB, document, appendBlocks(t, fmt.Sprintf("Bob's paragraph %d.\n", index)))
		if stored := storedMarkdown(t, database, document); strings.Contains(stored, "Bob's paragraph") {
			t.Fatalf("the store holds bob's edit of %s while task B's appends wait at its gate, so nothing here is tested", document)
		}
	}
	begin := beginHoldOf(t, taskA, database, "DOC-1", documents)
	began := make(chan error, 1)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, err := begin()
		began <- err
	}()
	testcleanup.Add(t, func() {
		gateB.release()
		testwait.Receive(t, "the hold of the documents to end", ended)
	})

	var flush roomQuery
	for flush.ID == "" {
		notification := testwait.Receive(t, "the hold's flush query", heard)
		if flushes := flushQueriesOf(t, []*pgconn.Notification{notification}, taskA.ProcessID()); len(flushes) > 0 {
			flush = flushes[0]
		}
	}
	if !slices.Equal(flush.Rooms, documents) {
		t.Fatalf("the hold's flush names %v and %q, want its documents %v", flush.Rooms, flush.Room, documents)
	}
	after := roomQuery{ID: "after-" + uuid.NewString(), Sender: "dispatch-test", Room: uuid.NewString(), Kind: roomQueryHolds}
	payload, err := json.Marshal(after)
	if err != nil {
		t.Fatalf("encode the holds query: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify($1, $2)`, documentQueryChannel, string(payload)); err != nil {
		t.Fatalf("send the holds query: %v", err)
	}
	for answered := false; !answered; {
		notification := testwait.Receive(t, "task B's answer to the holds query sent after the flush", heard)
		var answer roomAnswerPart
		answered = notification.Channel == documentAnswerChannel && json.Unmarshal([]byte(notification.Payload), &answer) == nil &&
			answer.ID == after.ID && answer.Process == taskB.ProcessID()
	}
	for _, document := range held {
		state := taskB.lockExistingState(document)
		asked := state != nil && state.appendWaiters > 0
		if state != nil {
			taskB.unlockState(document, state)
		}
		if !asked {
			t.Fatalf("task B handled the hold's flush without asking the appends of its room of %s, which the flush names", document)
		}
	}
	select {
	case err := <-began:
		t.Fatalf("the hold began (%v) while task B's appends of the documents it holds waited at its gate", err)
	default:
	}

	gateB.release()
	if err := testwait.Receive(t, "the hold to begin once task B's gate opened", began); err != nil {
		t.Fatalf("hold the documents: %v", err)
	}
	for index, document := range held {
		if stored := storedMarkdown(t, database, document); !strings.Contains(stored, fmt.Sprintf("Bob's paragraph %d.", index)) {
			t.Fatalf("the store reads %q of %s once the hold began, without bob's edit task B's room applied before the flush", stored, document)
		}
	}
	testwait.Until(t, "task B's flush to end", func() (string, bool) {
		for _, document := range held {
			state := taskB.lockExistingState(document)
			if state == nil {
				continue
			}
			waiters := state.appendWaiters
			taskB.unlockState(document, state)
			if waiters > 0 {
				return fmt.Sprintf("the appends of task B's room of %s asked %d times", document, waiters), false
			}
		}
		return "", true
	})
	answers := 0
	for _, notification := range heardBefore(t, database, heard, documentAnswerChannel) {
		var answer roomAnswerPart
		if notification.Channel == documentAnswerChannel && json.Unmarshal([]byte(notification.Payload), &answer) == nil &&
			answer.ID == flush.ID && answer.Process == taskB.ProcessID() {
			answers++
		}
	}
	if answers != 1 {
		t.Fatalf("task B answered the hold's flush in %d notifications, want one for the %d documents it holds", answers, len(held))
	}
}

// A process of a build before the flush of several rooms registers in server_processes and writes
// no row in server_process_batched_flush, and its room sync answers a flush of one room and drops
// one naming several, unanswered, as those builds' query handler does. While such a process is
// live (processes.EarlierBatchedFlush), a hold of several documents flushes each document with a
// query of its own, one after another: that process, and this build's task B beside it, answer
// each, and the hold waits on no silence of theirs.
func TestAHoldOfSeveralDocumentsBesideAProcessOfAnEarlierBuildFlushesEachWithAQueryOfItsOwn(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	database := storetest.Open(t)
	documents := make([]string, 3)
	for index := range documents {
		documents[index] = createIssueDocument(t, database, 1, fmt.Sprintf("Paragraph %d.\n", index))
	}
	taskA := newTestServiceOnTo(t, database, logger)
	taskA.settle = time.Hour
	taskB, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	taskA.roomQueries.wait, taskB.roomQueries.wait = roomWait(t), roomWait(t)
	runRoomSync(t, newRoomSync(taskA))
	runRoomSync(t, newRoomSync(taskB))
	ctx := context.Background()
	var registered string
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, schema_version,
			schema_creatable, embedder_identity, file_store, owner_lock_protocol, legion_state_intake)
		values (gen_random_uuid(), '', '', $1, $2, $3, '', false, $4, $5)
		returning instance::text`,
		[]string{"earlier-build"}, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol,
		processes.LegionStateIntake).Scan(&registered); err != nil {
		t.Fatalf("register a server process of the earlier build: %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1::uuid`, registered); err != nil {
			t.Errorf("deregister the server process of the earlier build: %v", err)
		}
	})
	if earlierLive, err := processes.EarlierBatchedFlush(ctx, database.Pool); err != nil || !earlierLive {
		t.Fatalf("the fleet's reading of a live process that answers no flush of several rooms = %t, %v; want true", earlierLive, err)
	}
	earlier := uuid.NewString()
	heard := witnessRoomSync(t, database, ListenerApplicationPrefix+earlier, func(ctx context.Context, conn *pgx.Conn, notification *pgconn.Notification) error {
		var query roomQuery
		if notification.Channel != documentQueryChannel || json.Unmarshal([]byte(notification.Payload), &query) != nil || query.ID == "" || query.Room == "" {
			return nil
		}
		answer, err := json.Marshal(roomAnswerPart{ID: query.ID, Process: earlier, Last: true})
		if err != nil {
			return err
		}
		_, err = conn.Exec(ctx, `select pg_notify($1, $2)`, documentAnswerChannel, string(answer))
		return err
	})
	mark := logs.Len()

	if _, err := beginHoldOf(t, taskA, database, "DOC-1", documents)(); err != nil {
		t.Fatalf("hold the documents: %v", err)
	}
	flushes := flushQueriesOf(t, heardBefore(t, database, heard, documentQueryChannel), taskA.ProcessID())
	if !slices.EqualFunc(flushes, documents, func(flush roomQuery, document string) bool { return flush.Room == document && len(flush.Rooms) == 0 }) {
		t.Fatalf("the hold sent %d flush queries naming %d rooms between them, %+v; want one for each of its %d documents, in their order", len(flushes), roomsNamed(flushes), flushes, len(documents))
	}
	if unanswered := linesHolding(logs.String()[mark:], "did not answer a document room query"); unanswered != "" {
		t.Fatalf("a member left the hold's flush unanswered:\n%s", unanswered)
	}
}

// stepsOf answers a reservation's hold steps (LiveWriteReservation.Steps) and fails t where the read
// of their form hold failed.
func stepsOf(t testing.TB) func([]store.HoldStep, error) []store.HoldStep {
	return func(steps []store.HoldStep, err error) []store.HoldStep {
		t.Helper()
		if err != nil {
			t.Fatalf("read the reservation's hold steps: %v", err)
		}
		return steps
	}
}
