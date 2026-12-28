package docs

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAbortNearARoomsLockLeavesNoKeptConnectionHoldingIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)

	for _, row := range []struct {
		name string
		wait bool
	}{{"lockRoom's wait", true}, {"lockRoom's try", false}} {
		t.Run("an abort of "+row.name+" once the lock is granted", func(t *testing.T) {
			room := createDocument(t, database, "# First")
			proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.CloseCancelAtOnce, nil, store.AbortedStatementBound)
			proxied := storetest.Reopened(t, database, proxy.Carries(1))
			persistence := NewPgVersioned(proxied)
			conn, err := persistence.pool().Acquire(ctx)
			if err != nil {
				t.Fatalf("warm the room's connection: %v", err)
			}
			conn.Release()
			gate := proxy.HoldLockResult()
			before := aborttest.AdvisoryLockHolders(t, database.Pool)
			request := aborttest.Serve(t, func(ctx context.Context) error {
				return persistence.lockRoom(ctx, room, row.wait, persistence.pool(), func(*pgxpool.Conn) error { return nil })
			})
			granted := testwait.Receive(t, "the room's granted lock result", gate.Granted)
			if holder := newRoomLockHolder(t, database, before, "the room's real session lock to be granted"); holder != granted {
				t.Fatalf("the granted result is for backend %d, want lock holder %d", granted, holder)
			}
			request.End()
			held := testwait.Receive(t, "the room lock's held cancel", proxy.Held)
			if held.PID != granted {
				t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, granted)
			}
			proxy.Forward(t, held)
			gate.Cut()
			if err := request.Answer(t, "the aborted room lock"); err == nil {
				t.Fatal("the aborted room lock answered no error")
			}
			aborttest.RequireBackendGone(t, database.Pool, granted)
			requireNoKeptRoomLockHolder(t, database, proxied, granted)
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

	for _, wait := range []bool{true, false} {
		name := "try"
		if wait {
			name = "wait"
		}
		t.Run("a "+name+" lock granted during a held cancel closes without an unlock error", func(t *testing.T) {
			proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.CloseCancelAtOnce, nil, store.AbortedStatementBound)
			proxied := storetest.Reopened(t, database, proxy.Carries(1))
			logs, logger := testLogger(slog.LevelWarn)
			persistence := NewPgVersioned(proxied)
			persistence.logger = logger
			conn, err := persistence.pool().Acquire(ctx)
			if err != nil {
				t.Fatalf("warm the room's connection: %v", err)
			}
			conn.Release()
			gate := proxy.HoldLockResult()
			room := createDocument(t, database, "# First")
			before := aborttest.AdvisoryLockHolders(t, database.Pool)
			var entered atomic.Bool
			request := aborttest.Serve(t, func(ctx context.Context) error {
				return persistence.lockRoom(ctx, room, wait, persistence.pool(), func(*pgxpool.Conn) error {
					entered.Store(true)
					return nil
				})
			})
			granted := testwait.Receive(t, "the room's granted lock result", gate.Granted)
			if holder := newRoomLockHolder(t, database, before, "the room's real session lock to be granted"); holder != granted {
				t.Fatalf("the granted result is for backend %d, want lock holder %d", granted, holder)
			}
			request.End()
			held := testwait.Receive(t, "the room lock's held cancel", proxy.Held)
			if held.PID != granted {
				t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, granted)
			}
			made := proxied.Pool.Stat().NewConnsCount()
			gate.Release()
			if err := request.Answer(t, "the granted room lock's release"); err != nil {
				t.Fatalf("the room's lock statement answered %v, want it to finish before its cancel", err)
			}
			if idle := proxied.Pool.Stat().IdleConns(); idle != 0 {
				t.Fatalf("release left abort-marked backend %d idle in the pool (idle=%d)", granted, idle)
			}
			proxy.Forward(t, held)
			if !entered.Load() {
				t.Error("the room's granted lock never entered its protected operation")
			}
			aborttest.RequireBackendGone(t, database.Pool, granted)
			if lines := logs.Lines("dispatch: free the document room lock"); lines != "" {
				t.Errorf("the room's release logged an error:\n%s", lines)
			}
			var next uint32
			if err := proxied.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&next); err != nil {
				t.Fatalf("acquire after the room's release: %v", err)
			}
			if next == granted || proxied.Pool.Stat().NewConnsCount() != made+1 {
				t.Errorf("the next backend is %d and the pool dialed %d connections, want a replacement for %d", next, proxied.Pool.Stat().NewConnsCount()-made, granted)
			}
		})
	}
}

func TestAnAbortedRoomsReadKeepsItsPooledConnection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		read func(ctx context.Context, persistence *PgVersioned, artifactIDs []string) error
	}{
		{"a document's load", func(ctx context.Context, persistence *PgVersioned, artifactIDs []string) error {
			_, err := persistence.Load(ctx, artifactIDs[0])
			return err
		}},
		{"the stamps of several documents", func(ctx context.Context, persistence *PgVersioned, artifactIDs []string) error {
			_, err := persistence.DocumentStamps(ctx, artifactIDs)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			artifactIDs := []string{createDocument(t, database, "# First"), createDocument(t, database, "# Second")}
			persistence := NewPgVersioned(database)
			if err := row.read(ctx, persistence, artifactIDs); err != nil {
				t.Fatalf("read once: %v", err)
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
				return row.read(ctx, persistence, artifactIDs)
			})
			if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
				t.Fatalf("%d backends wait behind the transaction that holds doc_updates, want the read's", waiting)
			}
			request.End()
			if err := request.Answer(t, "the aborted read"); err == nil {
				t.Fatal("the aborted read answered no error")
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let doc_updates go: %v", err)
			}
			if err := row.read(ctx, persistence, artifactIDs); err != nil {
				t.Fatalf("read after the aborted read: %v", err)
			}
			if after, _ := database.Pool.RoomPoolStats(); after.NewConnsCount() != before {
				t.Errorf("the rooms pool dialed %d connections after the aborted read, want none", after.NewConnsCount()-before)
			}
		})
	}
}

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
			if !errors.Is(answered, context.Canceled) {
				t.Errorf("the load its client closed answered %v, want context.Canceled in its chain", answered)
			}
			if pgErr, ok := errors.AsType[*pgconn.PgError](answered); !ok || pgErr.Code != "57014" {
				t.Errorf("the load its client closed answered %v, want its PostgreSQL 57014 preserved", answered)
			}
			service.logLoadFailure(artifactID, "reader_return", &answered)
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
			if lines := logs.Lines("dispatch: a document room's load failed"); !strings.Contains(lines, "error=canceled") || strings.Contains(lines, "error=postgres") {
				t.Errorf("the load its client closed did not log canceled:\n%s", lines)
			}
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Charlie"}}, alice, nil); err != nil {
				t.Fatalf("the write after the closed load: %v", err)
			}
			requireText(t, service, artifactID, "Charlie paragraph.\n")
		})
	}
}

func TestAClientsCloseWhileOnLoadDocumentReadsIsLoggedAsCanceled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction holding retired clients: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `lock table doc_retired_clients in access exclusive mode`); err != nil {
		t.Fatalf("hold the load's retired clients read: %v", err)
	}
	request := aborttest.Serve(t, func(ctx context.Context) error {
		return service.onLoadDocument(ctx, artifactID, newDocumentCopy())
	})
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait for retired clients, want the load's", waiting)
	}
	request.End()
	answered := request.Answer(t, "the canceled on-load read")
	if !errors.Is(answered, context.Canceled) {
		t.Errorf("the on-load read answered %v, want context.Canceled in its chain", answered)
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](answered); !ok || pgErr.Code != "57014" {
		t.Errorf("the on-load read answered %v, want its PostgreSQL 57014 preserved", answered)
	}
	if lines := logs.Lines("dispatch: a document room's load failed"); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "stage=on_load_document error=canceled") || strings.Contains(lines, "error=postgres") {
		t.Errorf("the on-load read did not log canceled at its existing boundary:\n%s", lines)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let retired clients go: %v", err)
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
	for _, holder := range aborttest.KeptLockHolders(t, pool.Pool, database.Pool) {
		t.Errorf("backend %d holds an advisory lock and the pool kept it (the room's lock was granted to backend %d)", holder, granted)
	}
}
