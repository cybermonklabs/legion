package outbox

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func openTransaction(t *testing.T, database *store.Store) (tx pgx.Tx, pid uint32) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx, tx.Conn().PgConn().PID()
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

			open, openPID := openTransaction(t, earlierStore)
			if _, err := open.Exec(t.Context(), `select from issues where key = 'T-1' for update`); err != nil {
				t.Fatalf("lock the issue in the earlier holder's transaction: %v", err)
			}
			others := map[string]uint32{}
			_, others["a third process"] = openTransaction(t, openServerStore(t, database, uuid.New()))
			_, others["a process whose identity differs in its last character"] = openTransaction(t, openServerStore(t, database, alike))
			_, others["a session with no identity"] = openTransaction(t, database)
			if err := row.end(takeHold(t, New(Deps{Store: earlierStore, Instance: earlier})), t.Context()); err != nil {
				t.Fatalf("end the earlier hold: %v", err)
			}
			_, others["the earlier holder, opened once its hold had ended"] = openTransaction(t, openServerStore(t, database, earlier))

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
				if _, err := database.Pool.Exec(t.Context(), `select from issues where key = 'T-1' for update nowait`); err != nil {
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
	holder = New(Deps{Store: opened, Instance: identity})
	if err := takeHold(t, holder).Lapse(t.Context()); err != nil {
		t.Fatalf("lapse the hold of %s: %v", identity, err)
	}
	return holder, session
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
		Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "After the take-over."},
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
