package outbox

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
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
		give func(*testing.T, *store.Store, *Outbox)
	}{
		{name: "the hold lapsed", ends: true, give: func(t *testing.T, database *store.Store, earlier *Outbox) {
			t.Helper()
			takeHold(t, earlier)
			lapseHold(t, database, earlier.instance)
		}},
		{name: "the hold was released", give: func(t *testing.T, _ *store.Store, earlier *Outbox) {
			t.Helper()
			if err := takeHold(t, earlier).Release(t.Context()); err != nil {
				t.Fatalf("release the hold: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			earlier, later := uuid.New(), uuid.New()
			alike := earlier
			alike[len(alike)-1] ^= 1
			earlierStore := openServerStore(t, database, earlier)
			row.give(t, database, New(Deps{Store: earlierStore, Instance: earlier}))

			open, openPID := openTransaction(t, earlierStore)
			if _, err := open.Exec(t.Context(), `select from issues where key = 'T-1' for update`); err != nil {
				t.Fatalf("lock the issue in the earlier holder's transaction: %v", err)
			}
			others := map[string]uint32{}
			_, others["a third process"] = openTransaction(t, openServerStore(t, database, uuid.New()))
			_, others["a process whose identity differs in its last character"] = openTransaction(t, openServerStore(t, database, alike))
			_, others["a session with no identity"] = openTransaction(t, database)

			box := New(Deps{Store: openServerStore(t, database, later), Instance: later})
			box.endReplacedSessions(t.Context(), takeHold(t, box))()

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

type refusedEndings struct {
	store.Conn
	tries *atomic.Int32
}

func (r refusedEndings) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if sql != endSessionsStatement {
		return r.Conn.QueryRow(ctx, sql, args...)
	}
	r.tries.Add(1)
	return refusedEnding{}
}

type refusedEnding struct{}

func (refusedEnding) Scan(...any) error { return errors.New("permission denied to terminate process") }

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
	opened := openServerStore(t, database, later, store.WithDecorator(func(conn store.Conn) store.Conn {
		return refusedEndings{Conn: conn, tries: &tries}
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
