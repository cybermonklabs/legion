package docs

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A room's lock belongs to its writer's transaction, so a request whose client leaves frees it with
// that transaction, whether it still waits for the lock or holds it. A writer of the rooms pool rolls
// back on a bound of its own (roomTx.end) and keeps its connection; an append closes its own, as every
// statement of the room-appends pool does once its context ends (closeWhenContextEnds).
//
// Control: roomTx.end that rolls nothing back, and the pool closes the writer's connection for its open
// transaction, so the rooms pool dials another.
func TestAnAbortNearARoomsLockLeavesNoTransactionHoldingIt(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name  string
		kept  bool
		stats func(pool *store.Pool) *pgxpool.Stat
		write func(ctx context.Context, persistence *PgVersioned, room string, update []byte) error
	}{
		{"a room writer", true, func(pool *store.Pool) *pgxpool.Stat {
			rooms, _ := pool.RoomPoolStats()
			return rooms
		}, func(ctx context.Context, persistence *PgVersioned, room string, _ []byte) error {
			return persistence.withRoomTx(ctx, room, true, persistence.pool(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select count(*) from doc_updates`)
				return err
			})
		}},
		{"an append", false, func(pool *store.Pool) *pgxpool.Stat {
			_, appends := pool.RoomPoolStats()
			return appends
		}, func(ctx context.Context, persistence *PgVersioned, room string, update []byte) error {
			_, err := persistence.AppendUpdate(ctx, room, update)
			return err
		}},
	} {
		for _, at := range []struct {
			name string
			hold func(ctx context.Context, tx pgx.Tx, room string) error
		}{
			{"waits for the room's lock", lockDocumentRoom},
			{"holds the room's lock", func(ctx context.Context, tx pgx.Tx, _ string) error {
				_, err := tx.Exec(ctx, `lock table doc_updates in access exclusive mode`)
				return err
			}},
		} {
			t.Run(writer.name+" whose client leaves while it "+at.name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				database := storetest.Open(t)
				room := createDocument(t, database, "one")
				persistence, history := NewPgVersioned(database), newProofHistory(t, 407)
				if err := writer.write(ctx, persistence, room, history.write("one\n")); err != nil {
					t.Fatalf("write once: %v", err)
				}
				dialed := writer.stats(database.Pool).NewConnsCount()

				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the transaction in the writer's way: %v", err)
				}
				testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
				var held int32
				if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&held); err != nil {
					t.Fatalf("read the holder's backend: %v", err)
				}
				if err := at.hold(ctx, holder, room); err != nil {
					t.Fatalf("stand in the writer's way: %v", err)
				}
				next := history.write("one\n\ntwo\n")
				request := aborttest.Serve(t, func(ctx context.Context) error { return writer.write(ctx, persistence, room, next) })
				if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
					t.Fatalf("%d backends wait behind the transaction in the writer's way, want the writer's", waiting)
				}
				request.End()
				if err := request.Answer(t, "the aborted write"); err == nil {
					t.Fatal("the aborted write answered no error")
				}
				testwait.Until(t, "no session but the holder's to be in a transaction or to hold an advisory lock", func() (int, bool) {
					var left int
					if err := database.Pool.QueryRow(ctx, `
						select count(*) from pg_stat_activity a
						where a.datname = current_database() and a.pid not in ($1, pg_backend_pid()) and (a.xact_start is not null
							or exists (select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'advisory' and l.granted))
					`, held).Scan(&left); err != nil {
						t.Fatalf("read the sessions the aborted write left: %v", err)
					}
					return left, left == 0
				})
				if err := holder.Rollback(ctx); err != nil {
					t.Fatalf("clear the writer's way: %v", err)
				}
				if err := writer.write(ctx, persistence, room, next); err != nil {
					t.Fatalf("write after the aborted write: %v", err)
				}
				more := writer.stats(database.Pool).NewConnsCount() - dialed
				if writer.kept && more != 0 || !writer.kept && more != 1 {
					t.Errorf("the pool dialed %d connections after the aborted write, want its connection kept: %t", more, writer.kept)
				}
			})
		}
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
