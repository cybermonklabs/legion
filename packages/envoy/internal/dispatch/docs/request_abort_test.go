package docs

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An abort near a document room's session lock leaves no connection the pool kept holding that
// lock: a request ended while lockRoom waits for the lock or tries it, once the database has
// granted it and the statement still runs, and a request ended while it holds the lock and runs a
// statement under it. The lock statements are held deterministically: the pool's connections
// call lockshadow's lock functions (aborttest.ShadowLocks), which take the real lock and then
// sleep. Each row ends the request once pg_locks shows the lock granted.
//
// Control: lockRoom's wait or try on conn.Exec or conn.QueryRow with no close on its error, and
// the pool keeps a backend that holds the room's lock.
func TestAnAbortNearARoomsLockLeavesNoKeptConnectionHoldingIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	aborttest.ShadowLocks(t, database.Pool)

	for _, row := range []struct {
		name string
		wait bool
	}{{"lockRoom's wait", true}, {"lockRoom's try", false}} {
		t.Run("an abort of "+row.name+" once the lock is granted", func(t *testing.T) {
			room := createDocument(t, database, "# First")
			shadowed := storetest.Reopened(t, database, aborttest.ShadowedLocks)
			persistence := NewPgVersioned(shadowed)
			before := aborttest.AdvisoryLockHolders(t, database.Pool)
			request := aborttest.Serve(t, func(ctx context.Context) error {
				return persistence.lockRoom(ctx, room, row.wait, persistence.pool(), func(*pgxpool.Conn) error { return nil })
			})
			granted := newRoomLockHolder(t, database, before, "the room's lock to be granted while its statement runs")
			request.End()
			if err := request.Answer(t, "the aborted room lock"); err == nil {
				t.Fatal("the aborted room lock answered no error")
			}
			requireNoKeptRoomLockHolder(t, database, shadowed, granted)
		})
	}

	t.Run("an abort of a statement under the room's lock", func(t *testing.T) {
		room := createDocument(t, database, "# First")
		plain := storetest.Reopened(t, database, func(*pgxpool.Config) {})
		persistence := NewPgVersioned(plain)
		const marker = "abort under the room's lock"
		before := aborttest.AdvisoryLockHolders(t, database.Pool)
		request := aborttest.Serve(t, func(ctx context.Context) error {
			return persistence.lockRoom(ctx, room, true, persistence.pool(), func(conn *pgxpool.Conn) error {
				_, err := conn.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
				return err
			})
		})
		if failed := testwait.Until(t, "the statement under the room's lock to run", func() (error, bool) {
			var running bool
			err := database.Pool.QueryRow(ctx, `
				select exists (
					select 1 from pg_stat_activity
					where datname = current_database() and state = 'active' and strpos(query, $1) > 0
				)`, marker).Scan(&running)
			return err, err != nil || running
		}); failed != nil {
			t.Fatalf("read the statements running: %v", failed)
		}
		granted := newRoomLockHolder(t, database, before, "the room's lock to be held under its statement")
		request.End()
		if err := request.Answer(t, "the aborted statement under the room's lock"); err == nil {
			t.Fatal("the aborted statement under the room's lock answered no error")
		}
		requireNoKeptRoomLockHolder(t, database, plain, granted)
	})
}

// A document load that a request's client ends rolls its transaction back on the store's own
// context and keeps its connection of the rooms pool: loadStored's read, queued behind a lock
// that a transaction of the test's holds on doc_updates, is aborted, and the rooms pool dials no
// connection for the next load.
//
// Control: loadStored's `defer tx.Rollback(ctx)`, which on the ended context closes the
// connection (pgx's dbTx.Rollback), and the rooms pool dials one for the next load.
func TestAnAbortedRoomsReadKeepsItsPooledConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	persistence := NewPgVersioned(database)
	if _, err := persistence.Load(ctx, artifactID); err != nil {
		t.Fatalf("load the document once: %v", err)
	}
	rooms, _ := database.Pool.RoomPoolStats()
	before := rooms.NewConnsCount()

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds doc_updates: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `lock table doc_updates in access exclusive mode`); err != nil {
		t.Fatalf("hold doc_updates: %v", err)
	}
	request := aborttest.Serve(t, func(ctx context.Context) error {
		_, err := persistence.Load(ctx, artifactID)
		return err
	})
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait behind the transaction that holds doc_updates, want the load's", waiting)
	}
	request.End()
	if err := request.Answer(t, "the aborted load"); err == nil {
		t.Fatal("the aborted load answered no error")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let doc_updates go: %v", err)
	}
	if _, err := persistence.Load(ctx, artifactID); err != nil {
		t.Fatalf("load the document after the aborted load: %v", err)
	}
	if after, _ := database.Pool.RoomPoolStats(); after.NewConnsCount() != before {
		t.Errorf("the rooms pool dialed %d connections after the aborted load, want none", after.NewConnsCount()-before)
	}
}

// A client's close while its request loads a document room's stored history fails no room, though
// the server's cancel ends that load with 57014 rather than context.Canceled: neither a write's
// fork of a room no process holds (coldFork) nor a socket's admission to it (loadTree) marks the
// room failed or evicts it, and the next write to the room is served. Nor does such a load, or a
// read of the stored document (storedWithUpdates), answer the close as a fault of the document
// service (ErrServiceUnavailable). Each load is held on the rooms pool behind a lock that a
// transaction of the test's holds on doc_guarded_ranges, which the load's read of the stored log
// names and the write's own reads before the load do not.
//
// Control: coldFork's and loadTree's readings back on errors.Is(err, context.Canceled) alone, and
// the room fails.
func TestAClientsCloseDuringARoomsLoadFailsNoRoom(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, row := range []struct {
		name string
		load func(ctx context.Context, service *Service, artifactID string) error
	}{
		{"a write's fork", func(ctx context.Context, service *Service, artifactID string) error {
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			_, err = service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Bravo"}}, alice, nil)
			return err
		}},
		{"a socket's admission", func(ctx context.Context, service *Service, artifactID string) error {
			withdraw, _, err := service.admitDocument(ctx, artifactID)
			if err == nil {
				withdraw()
			}
			return err
		}},
		{"a read of the stored document", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.storedTree(ctx, artifactID)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			logs, logger := testLogger(slog.LevelWarn)
			service, artifactID := newTestServiceTo(t, logger)
			service.settle = stagedAhead
			var failed atomic.Bool
			service.beforeFailedEviction = func(string) { failed.Store(true) }
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
			closeDocumentRoom(t, service, artifactID)

			holder, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds doc_guarded_ranges: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(ctx, `lock table doc_guarded_ranges in access exclusive mode`); err != nil {
				t.Fatalf("hold doc_guarded_ranges: %v", err)
			}
			request := aborttest.Serve(t, func(ctx context.Context) error { return row.load(ctx, service, artifactID) })
			if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
				t.Fatalf("%d backends wait behind the transaction that holds doc_guarded_ranges, want the load's", waiting)
			}
			request.End()
			answered := request.Answer(t, "the load its client closed")
			if answered == nil {
				t.Fatal("the load its client closed answered no error")
			}
			if errors.Is(answered, ErrServiceUnavailable) {
				t.Errorf("the load its client closed answered %v, a fault of the document service", answered)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let doc_guarded_ranges go: %v", err)
			}

			if failed.Load() {
				t.Error("the room was evicted as failed after its load's client closed")
			}
			if err := service.roomFailure(artifactID); err != nil {
				t.Errorf("the room holds the failure %v after its load's client closed, want none", err)
			}
			if lines := logs.Lines("dispatch: a document room failed"); lines != "" {
				t.Errorf("a load its client closed logged a room failure:\n%s", lines)
			}
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Charlie"}}, alice, nil); err != nil {
				t.Fatalf("the write after the closed load: %v", err)
			}
			requireText(t, service, artifactID, "Charlie paragraph.\n")
		})
	}
}

func newRoomLockHolder(t *testing.T, database *store.Store, before []uint32, what string) uint32 {
	t.Helper()
	return testwait.Until(t, what, func() ([]uint32, bool) {
		fresh := slices.DeleteFunc(aborttest.AdvisoryLockHolders(t, database.Pool), func(holder uint32) bool { return slices.Contains(before, holder) })
		return fresh, len(fresh) == 1
	})[0]
}

func requireNoKeptRoomLockHolder(t *testing.T, database, pool *store.Store, granted uint32) {
	t.Helper()
	kept := aborttest.KeptBackends(pool.Pool)
	for _, holder := range aborttest.AdvisoryLockHolders(t, database.Pool) {
		if slices.Contains(kept, holder) {
			t.Errorf("backend %d holds an advisory lock and the pool kept it (the room's lock was granted to backend %d)", holder, granted)
		}
	}
}
