package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func openServerStore(t *testing.T, database *store.Store, identity uuid.UUID, options ...store.OpenOption) *store.Store {
	t.Helper()
	opened, err := store.Open(t.Context(), database.Pool.Config().ConnString(), append(options, store.WithIdentity(identity))...)
	if err != nil {
		t.Fatalf("open the store of process %s: %v", identity, err)
	}
	t.Cleanup(opened.Pool.Close)
	return opened
}

const (
	lockTheIssue       = `select from issues where key = 'T-1' for update`
	idleInATransaction = `xact_start is not null and wait_event_type = 'Client'`
)

func openTransaction(t *testing.T, database *store.Store, statements ...string) (tx pgx.Tx, pid uint32) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := storetest.LetSitIdle(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	for _, statement := range statements {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("run %q in the transaction: %v", statement, err)
		}
	}
	pid = store.BackendPID(tx)
	awaitActivity(t, database, pid, idleInATransaction)
	return tx, pid
}

func awaitActivity(t *testing.T, database *store.Store, pid uint32, shown string) {
	t.Helper()
	waitFor(t, fmt.Sprintf("session %d with %s", pid, shown), func() bool {
		var is bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity where pid = $1 and `+shown+`)`, int64(pid)).Scan(&is); err != nil {
			t.Fatalf("read the activity of session %d: %v", pid, err)
		}
		return is
	})
}

func startStatement(t *testing.T, database *store.Store, statement string) (pid uint32, answered <-chan error) {
	t.Helper()
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("open a session for %q: %v", statement, err)
	}
	pid = conn.Conn().PgConn().PID()
	answers := make(chan error, 1)
	go func() {
		defer conn.Release()
		_, err := conn.Exec(t.Context(), statement)
		answers <- err
	}()
	return pid, answers
}

func sessionStands(t *testing.T, database *store.Store, pid uint32) bool {
	t.Helper()
	var stands bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity where pid = $1)`, int64(pid)).Scan(&stands); err != nil {
		t.Fatalf("read whether session %d stands: %v", pid, err)
	}
	return stands
}

func TestATakeOverEndsTheSessionsOfTheHolderWhoseLapsedRowItReplaces(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ends bool
		end  func(*duty.Hold, context.Context) error
	}{
		{name: "the hold lapsed", ends: true, end: (*duty.Hold).Lapse},
		{name: "the hold was released", end: (*duty.Hold).Release},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			earlier, later := uuid.New(), uuid.New()
			alike := earlier
			alike[len(alike)-1] ^= 1
			earlierStore := openServerStore(t, database, earlier)

			_, openPID := openTransaction(t, earlierStore, lockTheIssue)
			kept, err := earlierStore.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatalf("open a session of the earlier holder: %v", err)
			}
			defer kept.Release()
			others := map[string]uint32{}
			_, others["a third process"] = openTransaction(t, openServerStore(t, database, uuid.New()))
			_, others["a process whose identity differs in its last character"] = openTransaction(t, openServerStore(t, database, alike))
			_, others["a session with no identity"] = openTransaction(t, database)
			if err := row.end(takeHold(t, New(Deps{Store: earlierStore, Instance: earlier})), t.Context()); err != nil {
				t.Fatalf("end the earlier hold: %v", err)
			}
			_, others["the earlier holder, opened once its hold had ended"] = openTransaction(t, openServerStore(t, database, earlier))
			begun, err := kept.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin a transaction of the earlier holder once its hold had ended: %v", err)
			}
			defer func() { _ = begun.Rollback(context.Background()) }()
			if err := storetest.LetSitIdle(t.Context(), begun); err != nil {
				t.Fatal(err)
			}
			begunLater := kept.Conn().PgConn().PID()
			awaitActivity(t, database, begunLater, idleInATransaction)
			others["the earlier holder, whose transaction began once its hold had ended"] = begunLater

			box := New(Deps{Store: openServerStore(t, database, later), Instance: later})
			box.endReplacedSessions(t.Context(), takeHold(t, box))

			if stands := sessionStands(t, database, openPID); stands == row.ends {
				t.Errorf("once the take-over ended the replaced sessions, the earlier holder's session stands: %t, want %t", stands, !row.ends)
			}
			for whose, pid := range others {
				if !sessionStands(t, database, pid) {
					t.Errorf("the take-over ended the session of %s", whose)
				}
			}
			if row.ends {
				if _, err := database.Pool.Exec(t.Context(), lockTheIssue+` nowait`); err != nil {
					t.Errorf("lock the issue once the take-over ended the replaced sessions: %v", err)
				}
			}
		})
	}
}

func openLapsedHolder(t *testing.T, database *store.Store) (holder *Outbox, session uint32) {
	t.Helper()
	identity := uuid.New()
	opened := openServerStore(t, database, identity)
	_, session = openTransaction(t, opened)
	return lapseHolder(t, opened, identity), session
}

func lapseHolder(t *testing.T, opened *store.Store, identity uuid.UUID) *Outbox {
	t.Helper()
	holder := New(Deps{Store: opened, Instance: identity})
	if err := takeHold(t, holder).Lapse(t.Context()); err != nil {
		t.Fatalf("lapse the hold of %s: %v", identity, err)
	}
	return holder
}

func takeHoldForAnHour(t *testing.T, database *store.Store, box *Outbox) *duty.Hold {
	t.Helper()
	hold := takeHold(t, box)
	tag, err := database.Pool.Exec(t.Context(), `
		update duty_holds set expires_at = now() + interval '1 hour' where name = $1 and token_write = $2
	`, publisherHold, hold.TakeID())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("keep the row of the take of %s live: %d rows, %v", box.instance, tag.RowsAffected(), err)
	}
	return hold
}

func openTakeOver(t *testing.T, database *store.Store, timers clock.Clock) (*Outbox, *duty.Hold) {
	t.Helper()
	later := uuid.New()
	box := New(Deps{Store: openServerStore(t, database, later), Instance: later})
	box.clock, box.holdClock = clocktest.TimeoutsAtGiveUp(t, timers), clocktest.New(time.Now())
	return box, takeHoldForAnHour(t, database, box)
}

func takeOver(t *testing.T, database *store.Store) {
	t.Helper()
	box, hold := openTakeOver(t, database, clock.Real())
	box.endReplacedSessions(t.Context(), hold)
	if box.unended.Holder != uuid.Nil {
		t.Errorf("the take-over left the sessions of %s to a second try", box.unended.Holder)
	}
}

func TestATakeOverLeavesAStatementAtWorkToEnd(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	blocking, blockingPID := openTransaction(t, database, lockTheIssue)
	identity := uuid.New()
	replaced := openServerStore(t, database, identity)
	_, frozen := openTransaction(t, replaced)
	sleeping, slept := startStatement(t, replaced, `select pg_sleep(600)`)
	awaitActivity(t, database, sleeping, `wait_event = 'PgSleep'`)
	waiting, locked := startStatement(t, replaced, lockTheIssue)
	if err, early := storetest.WaitForQueuedBehindBackend(t, database, blockingPID, waiting, locked); early {
		t.Fatalf("setup: the statement that has to wait for the issue answered %v", err)
	}
	lapseHolder(t, replaced, identity)

	takeOver(t, database)

	if sessionStands(t, database, frozen) {
		t.Error("the take-over left the session that waited for its client inside a transaction")
	}
	for whose, pid := range map[string]uint32{"running a statement": sleeping, "waiting for another process's lock": waiting} {
		if !sessionStands(t, database, pid) {
			t.Errorf("the take-over ended the session %s", whose)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `select pg_cancel_backend($1)`, int64(sleeping)); err != nil {
		t.Fatalf("cancel the statement at work: %v", err)
	}
	var ended *pgconn.PgError
	if err := testwait.Receive(t, "the statement at work to answer its cancel", slept); !errors.As(err, &ended) || ended.Code != pgerrcode.QueryCanceled {
		t.Errorf("after the take-over, the statement at work ended with %v, want the test's cancel", err)
	}
	if err := blocking.Rollback(t.Context()); err != nil {
		t.Fatalf("free the issue: %v", err)
	}
	if err := testwait.Receive(t, "the statement that waited for the issue to answer", locked); err != nil {
		t.Errorf("after the take-over, the statement that waited for another process's lock ended with %v, want the lock", err)
	}
}

func TestATakeOverEndsATransactionThatWaitedForAnotherOfTheReplacedHolder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	identity := uuid.New()
	replaced := openServerStore(t, database, identity)
	_, first := openTransaction(t, replaced, lockTheIssue)
	queued, second := openTransaction(t, replaced)
	locked := make(chan error, 1)
	go func() {
		_, err := queued.Exec(t.Context(), lockTheIssue)
		locked <- err
	}()
	if err, early := storetest.WaitForQueuedBehindBackend(t, database, first, second, locked); early {
		t.Fatalf("setup: the second lock of the issue answered %v beside the first", err)
	}
	lapseHolder(t, replaced, identity)

	timers := clocktest.New(time.Time{})
	box, hold := openTakeOver(t, database, timers)
	box.clock = timers
	limit := timers.Now().Add(2 * time.Second)
	done := make(chan struct{})
	go func() {
		box.endReplacedSessions(t.Context(), hold)
		close(done)
	}()
	timers.AwaitArmedAt(t, "the limit shared by the ending rounds", limit)
	if err := testwait.Receive(t, "the second lock of the issue to answer", locked); err != nil {
		t.Fatalf("the second transaction did not get the freed lock: %v", err)
	}
	awaitActivity(t, database, second, idleInATransaction)
	for _, pid := range []uint32{first, second} {
		waitFor(t, fmt.Sprintf("the ended session %d to leave", pid), func() bool {
			select {
			case <-done:
				t.Fatalf("the take-over returned while session %d, which waits for its client inside a transaction, still stood", pid)
			default:
			}
			return !sessionStands(t, database, pid)
		})
		checkAt := timers.Now().Add(endedSessionsCheck)
		timers.AwaitArmedAt(t, "the check that the ended session has left", checkAt)
		timers.Set(checkAt)
		lookAt := timers.Now().Add(nextEndingPause)
		timers.AwaitArmedAt(t, "the pause before looking for another session", lookAt)
		timers.Set(lookAt)
	}
	testwait.Receive(t, "the take-over to end the queued transactions", done)
	if box.unended.Holder != uuid.Nil {
		t.Errorf("the take-over left the sessions of %s to a second try", box.unended.Holder)
	}
	if !timers.Now().Before(limit) {
		t.Errorf("the rounds ended at %s, want before the shared limit %s", timers.Now(), limit)
	}
	for which, pid := range map[string]uint32{"had the lock": first, "waited for it": second} {
		if sessionStands(t, database, pid) {
			t.Errorf("the take-over left the session of the transaction that %s", which)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), lockTheIssue+` nowait`); err != nil {
		t.Errorf("lock the issue after the take-over: %v", err)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestATakeOverLooksAgainForHalfASecondWhileATransactionIsAtWork(t *testing.T) {
	for _, row := range []struct {
		name      string
		comesBack bool
		logged    string
	}{
		{name: "it comes back to wait for its client", comesBack: true, logged: "sessions=2 at_work=0"},
		{name: "it stays at work", logged: "sessions=1 at_work=1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logged lockedBuffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			blocking, blockingPID := openTransaction(t, database, lockTheIssue)
			identity := uuid.New()
			replaced := openServerStore(t, database, identity)
			_, frozen := openTransaction(t, replaced)
			queued, working := openTransaction(t, replaced)
			locked := make(chan error, 1)
			go func() {
				_, err := queued.Exec(t.Context(), lockTheIssue)
				locked <- err
			}()
			if err, early := storetest.WaitForQueuedBehindBackend(t, database, blockingPID, working, locked); early {
				t.Fatalf("setup: the statement that has to wait for the issue answered %v", err)
			}
			freeTheIssue := func() {
				t.Helper()
				if err := blocking.Rollback(t.Context()); err != nil {
					t.Fatalf("free the issue: %v", err)
				}
				if err := testwait.Receive(t, "the statement that waited for the issue to answer", locked); err != nil {
					t.Fatalf("the statement at work ended with %v, want the lock", err)
				}
			}
			lapseHolder(t, replaced, identity)

			timers := clocktest.New(time.Time{})
			box, hold := openTakeOver(t, database, timers)
			box.clock = timers
			done := make(chan struct{}, 1)
			go func() {
				box.endReplacedSessions(t.Context(), hold)
				done <- struct{}{}
			}()
			awaitPause := func(d time.Duration) (end time.Time) {
				t.Helper()
				end = timers.Now().Add(d)
				testwait.UntilBeforeAnswer(t, fmt.Sprintf("the take-over to pause for %s", d), "the take-over", done, func() ([]time.Time, bool) {
					armed := timers.Armed()
					return armed, slices.ContainsFunc(armed, end.Equal)
				})
				return end
			}
			awaitEnded := func(pid uint32) {
				t.Helper()
				waitFor(t, fmt.Sprintf("the ended session %d to leave", pid), func() bool { return !sessionStands(t, database, pid) })
				timers.Set(awaitPause(endedSessionsCheck))
			}

			awaitEnded(frozen)
			lastEnding := timers.Now()
			timers.Set(awaitPause(nextEndingPause))
			nextLook := awaitPause(nextEndingPause)
			if row.comesBack {
				freeTheIssue()
				awaitActivity(t, database, working, idleInATransaction)
				timers.Set(nextLook)
				awaitEnded(working)
				nextLook = awaitPause(nextEndingPause)
			} else {
				for nextLook.Before(lastEnding.Add(500 * time.Millisecond)) {
					timers.Set(nextLook)
					nextLook = awaitPause(nextEndingPause)
				}
			}
			timers.Set(nextLook)
			testwait.Receive(t, "the take-over to stop looking", done)

			if box.unended.Holder != uuid.Nil {
				t.Errorf("the take-over left the sessions of %s to a second try", box.unended.Holder)
			}
			if stands := sessionStands(t, database, working); stands == row.comesBack {
				t.Errorf("the session that was at work at the second look stands: %t, want %t", stands, !row.comesBack)
			}
			if !strings.Contains(logged.String(), row.logged) {
				t.Errorf("the take-over did not log %q:\n%s", row.logged, logged.String())
			}
			if !row.comesBack {
				freeTheIssue()
			}
		})
	}
}

func TestATakeOverLeavesAnIndexBuildToEndValid(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	index := store.SearchIndexes()[0].Name
	if _, err := database.Pool.Exec(t.Context(), `drop index `+index); err != nil {
		t.Fatalf("drop %s: %v", index, err)
	}
	writing, _ := openTransaction(t, database, `lock table search_items in row exclusive mode`)
	identity := uuid.New()
	replaced := openServerStore(t, database, identity)
	type answer struct {
		built []store.SearchIndexBuildResult
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		built, err := replaced.BuildSearchIndexes(t.Context())
		answered <- answer{built, err}
	}()
	building := testwait.Until(t, "the build of "+index+" to wait for the table's writer", func() (uint32, bool) {
		var pid uint32
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce(min(p.pid), 0) from pg_stat_progress_create_index p join pg_class c on c.oid = p.index_relid
			where p.datname = current_database() and c.relname = $1 and p.phase = 'waiting for writers before build'
		`, index).Scan(&pid); err != nil {
			t.Fatalf("read the progress of the build: %v", err)
		}
		return pid, pid != 0
	})
	_, frozen := openTransaction(t, replaced)
	lapseHolder(t, replaced, identity)

	takeOver(t, database)

	if sessionStands(t, database, frozen) {
		t.Error("the take-over left the session that waited for its client inside a transaction")
	}
	if !sessionStands(t, database, building) {
		t.Error("the take-over ended the index build's session")
	}
	if err := writing.Rollback(t.Context()); err != nil {
		t.Fatalf("end the table's writer: %v", err)
	}
	build := testwait.Receive(t, "the build to end", answered)
	if build.err != nil || !slices.Equal(build.built, []store.SearchIndexBuildResult{{Name: index, Outcome: store.SearchIndexBuilt}}) {
		t.Errorf("after the take-over, the build answered %+v, %v; want %s built", build.built, build.err, index)
	}
	if ready, err := database.SearchIndexesReady(t.Context()); err != nil || !ready {
		t.Errorf("after the build, SearchIndexesReady answered %t, %v; want the index valid", ready, err)
	}
}

func TestOnlyATakeOverThatStillHasTheHoldEndsTheReplacedSessions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		takenBack, late, ends bool
	}{
		{name: "it has the hold", ends: true},
		{name: "the replaced process took the hold back, and the deadline is still ahead", takenBack: true},
		{name: "the deadline has passed, and the row still names the take", late: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			replaced, session := openLapsedHolder(t, database)
			later, holdClock := uuid.New(), clocktest.New(time.Now())
			box := New(Deps{Store: openServerStore(t, database, later), Instance: later})
			box.holdClock = holdClock
			hold := takeHoldForAnHour(t, database, box)
			if row.takenBack {
				lapseHold(t, database, later)
				takeHold(t, replaced)
			}
			if row.late {
				holdClock.Set(hold.Deadline())
			}
			if late := box.pastDeadline(hold); late != row.late {
				t.Fatalf("setup: the take-over's own clock says that its hold has passed: %t, want %t", late, row.late)
			}

			box.endReplacedSessions(t.Context(), hold)

			if stands := sessionStands(t, database, session); stands == row.ends {
				t.Errorf("the replaced process's session stands: %t, want %t", stands, !row.ends)
			}
		})
	}
}

func TestATurnThatEndedBeforeTheReplacedSessionsLeavesThemToTheNextTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		late, taken, ends bool
	}{
		{name: "the ending failed, and then the read of the prior sends", ends: true},
		{name: "the deadline had passed before the ending", late: true, ends: true},
		{name: "another process had the hold since", taken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			_, session := openLapsedHolder(t, database)
			var failing atomic.Bool
			failing.Store(!row.late)
			later, holdClock := uuid.New(), clocktest.New(time.Now())
			opened := openServerStore(t, database, later, refusing(func(_ context.Context, sql string) error {
				if failing.Load() && (sql == endSessionsStatement || strings.Contains(sql, "max(id)")) {
					return errors.New("the test fails this statement")
				}
				return nil
			}))
			box := New(Deps{Store: opened, Instance: later, Publisher: &recordingPublisher{}, Broker: events.NewBroker()})
			box.holdClock = holdClock
			first, want := takeHold(t, box), priorSendsUnread
			if row.late {
				holdClock.Set(first.Deadline())
				want = holdLost
			}
			if end := box.publish(t.Context(), first); end != want {
				t.Fatalf("setup: the first turn ended %q, want %q", end, want)
			}
			if !sessionStands(t, database, session) {
				t.Fatal("setup: the first turn ended the replaced process's session")
			}
			failing.Store(false)
			if row.taken {
				third := uuid.New()
				other := takeHold(t, New(Deps{Store: openServerStore(t, database, third), Instance: third}))
				if hold, _ := box.tryHold(t.Context()); hold != nil {
					t.Fatal("setup: the outbox took a hold that another process has")
				}
				if err := other.Release(t.Context()); err != nil {
					t.Fatalf("release the other process's hold: %v", err)
				}
			}
			again := takeHoldForAnHour(t, database, box)
			if replaced := again.Replaced(); replaced.Holder != uuid.Nil {
				t.Fatalf("setup: the second take replaced %s, want no holder", replaced.Holder)
			}

			box.endReplacedSessions(t.Context(), again)

			if stands := sessionStands(t, database, session); stands == row.ends {
				t.Errorf("after the second take, the replaced process's session stands: %t, want %t", stands, !row.ends)
			}
		})
	}
}

func TestATurnThatLostNATSLeavesNoReplacedSessionsToTheNextTurn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	replaced, session := openLapsedHolder(t, database)
	var tries atomic.Int32
	tryingAgain := make(chan struct{})
	later := uuid.New()
	opened := openServerStore(t, database, later, refusing(func(ctx context.Context, sql string) error {
		if sql != endSessionsStatement {
			return nil
		}
		switch tries.Add(1) {
		case 1:
			return errors.New("the test fails the first try")
		case 2:
			close(tryingAgain)
			<-ctx.Done()
			return ctx.Err()
		default:
			return nil
		}
	}))
	box := New(Deps{Store: opened, Instance: later, Publisher: &reconnectedQuietly{}, Broker: events.NewBroker()})
	timers := clocktest.New(time.Time{})
	box.clock = clocktest.TimeoutsAtGiveUp(t, timers)
	box.holdClock = clocktest.New(time.Now())
	hold := takeHold(t, box)
	graceEnd := timers.Now().Add(natsLossGrace)
	ended := make(chan holdEnd, 1)
	go func() { ended <- box.publish(t.Context(), hold) }()
	testwait.Receive(t, "the second try to end the replaced sessions", tryingAgain)
	timers.AwaitArmedAt(t, "the end of the NATS loss grace", graceEnd)
	timers.Set(graceEnd)
	if end := testwait.Receive(t, "the turn to end at the end of the grace", ended); end != natsLost {
		t.Fatalf("setup: the turn ended %q, want %q", end, natsLost)
	}

	box.clock = clock.Real()
	requireNextTurnLeavesTheRecoveredProcess(t, database, box, replaced, session)
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestATurnWhoseTwoTriesFailedLeavesNoReplacedSessionsToTheNextTurn(t *testing.T) {
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	database := storetest.Open(t)
	replaced, session := openLapsedHolder(t, database)
	var failing atomic.Bool
	failing.Store(true)
	later := uuid.New()
	opened := openServerStore(t, database, later, refusing(func(_ context.Context, sql string) error {
		if failing.Load() && sql == endSessionsStatement {
			return errors.New("the test fails this statement")
		}
		return nil
	}))
	box := New(Deps{
		Store: opened, Instance: later, Publisher: &recordingPublisher{}, Broker: events.NewBroker(), Listen: opened.Pool.Listener,
	})
	stop := runOn(t, box)
	defer stop()
	waitFor(t, "the second try to fail", func() bool {
		return strings.Contains(logged.String(), "the second try did not end the replaced holder's database sessions")
	})
	stop()
	failing.Store(false)

	requireNextTurnLeavesTheRecoveredProcess(t, database, box, replaced, session)
}

func requireNextTurnLeavesTheRecoveredProcess(t *testing.T, database *store.Store, box, recovered *Outbox, session uint32) {
	t.Helper()
	if err := takeHold(t, recovered).Release(t.Context()); err != nil {
		t.Fatalf("release the recovered process's hold: %v", err)
	}
	next := takeHoldForAnHour(t, database, box)
	if replaced := next.Replaced(); replaced.Holder != uuid.Nil {
		t.Fatalf("setup: the next take replaced %s, want no holder", replaced.Holder)
	}

	box.endReplacedSessions(t.Context(), next)

	if !sessionStands(t, database, session) {
		t.Error("the next turn ended a session of the recovered process")
	}
}

type refusingConn struct {
	store.Conn
	refuse func(ctx context.Context, sql string) error
}

func (r refusingConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := r.refuse(ctx, sql); err != nil {
		return refusal{err}
	}
	return r.Conn.QueryRow(ctx, sql, args...)
}

type refusal struct{ err error }

func (r refusal) Scan(...any) error { return r.err }

func refusing(refuse func(ctx context.Context, sql string) error) store.OpenOption {
	return store.WithDecorator(func(conn store.Conn) store.Conn { return refusingConn{Conn: conn, refuse: refuse} })
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestATakeOverThatCannotEndTheReplacedSessionsKeepsTheHoldAndPublishes(t *testing.T) {
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "After the take-over."}},
	})
	earlier, later := uuid.New(), uuid.New()
	_, frozen := openTransaction(t, openServerStore(t, database, earlier))
	holdRow(t, database, earlier)
	lapseHold(t, database, earlier)

	var tries atomic.Int32
	opened := openServerStore(t, database, later, refusing(func(_ context.Context, sql string) error {
		if sql != endSessionsStatement {
			return nil
		}
		tries.Add(1)
		return errors.New("permission denied to terminate process")
	}))
	stop := runOn(t, New(Deps{
		Store: opened, Instance: later, Publisher: &recordingPublisher{}, Broker: broker, Listen: opened.Pool.Listener,
	}))
	defer stop()
	waitFor(t, "the event published and the ending tried a second time", func() bool {
		return publishedAt(t, database, event.ID) != nil && tries.Load() == 2
	})
	if holder := holdingProcess(t, database); holder != later {
		t.Errorf("the hold names %s after the endings failed, want the process that took it, %s", holder, later)
	}
	if !sessionStands(t, database, frozen) {
		t.Error("the session of the replaced holder ended, though both endings failed")
	}
	stop()
	if tried := tries.Load(); tried != 2 {
		t.Errorf("the take-over tried to end the sessions %d times, want twice", tried)
	}
	warned := 0
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "permission denied to terminate process") {
			warned++
		}
	}
	if warned != 1 {
		t.Errorf("the failed endings were logged at WARN %d times, want once with their cause:\n%s", warned, logged.String())
	}
}

func TestAnEndingThatDoesNotAnswerHoldsTheFirstBatchForTwoSeconds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "0d8a3f1e-6f0b-4b52-9c1e-2f7f6d1c5a94", IssueKey: new("T-1"), Body: "After the limit."}},
	})
	openLapsedHolder(t, database)
	tries := make(chan context.Context, 2)
	later := uuid.New()
	opened := openServerStore(t, database, later, refusing(func(ctx context.Context, sql string) error {
		if sql != endSessionsStatement {
			return nil
		}
		tries <- ctx
		<-ctx.Done()
		return ctx.Err()
	}))
	box := New(Deps{
		Store: opened, Instance: later, Publisher: &recordingPublisher{}, Broker: broker, Listen: opened.Pool.Listener,
	})
	timers := clocktest.New(time.Time{})
	box.clock = timers
	limit := timers.Now().Add(2 * time.Second)
	stop := runOn(t, box)
	defer stop()
	first := testwait.Receive(t, "the statement that ends the replaced sessions", tries)
	timers.AwaitArmedAt(t, "the limit of the ending", limit)

	timers.Set(limit.Add(-time.Nanosecond))
	if err := first.Err(); err != nil {
		t.Errorf("the ending gave up before its 2 seconds: %v", err)
	}
	if publishedAt(t, database, event.ID) != nil {
		t.Error("the first batch did not wait for the ending")
	}

	timers.Set(limit)
	waitFor(t, "the first batch once the ending reached its limit", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	second := testwait.Receive(t, "the second try", tries)
	if err := second.Err(); err != nil {
		t.Errorf("the second try had ended when the first batch was published: %v", err)
	}
}
