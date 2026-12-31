package docs

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A room's lock belongs to its writer's transaction, so a request whose client leaves frees it with
// that transaction, whether it still waits for the lock or holds it. A room writer, which writes on
// the shared pool, rolls back on a bound of its own (roomTx.end) and keeps its connection; an append
// closes its own, as every statement of the room-appends pool does once its context ends
// (closeWhenContextEnds).
//
// Control: roomTx.end that rolls nothing back, and the shared pool closes the writer's connection for
// its open transaction and dials another.
func TestAnAbortNearARoomsLockLeavesNoTransactionHoldingIt(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name  string
		kept  bool
		stats func(pool *store.Pool) *pgxpool.Stat
		write func(ctx context.Context, persistence *PgVersioned, room string, update []byte) error
	}{
		{"a room writer", true, (*store.Pool).Stat, func(ctx context.Context, persistence *PgVersioned, room string, _ []byte) error {
			return persistence.withRoomTx(ctx, room, true, persistence.pool(), 0, func(ctx context.Context, tx pgx.Tx) error {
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
				served := storetest.SingleConnection(t, database)
				persistence, history := NewPgVersioned(served), newProofHistory(t, 407)
				if err := writer.write(ctx, persistence, room, history.write("one\n")); err != nil {
					t.Fatalf("write once: %v", err)
				}
				dialed := writer.stats(served.Pool).NewConnsCount()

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
				more := writer.stats(served.Pool).NewConnsCount() - dialed
				if writer.kept && more != 0 || !writer.kept && more != 1 {
					t.Errorf("the pool dialed %d connections after the aborted write, want its connection kept: %t", more, writer.kept)
				}
			})
		}
	}
}

// TestAnAbortOnceARoomWriterHasItsLockRollsBackOnTheKeptConnection: a room writer's begin and its
// room's lock end with their results while the server's cancel is on its way, so the kept connection
// is back with its writer in an open transaction that holds the lock. The writer's rollback on a
// bound of its own (roomTx.end) ends both.
//
// Control: roomTx.end that rolls nothing back, and the shared pool closes the writer's connection for
// its open transaction and dials another.
//
//nolint:paralleltest // the cancel must reach the database inside store.AbortedStatementBound, which the parallel tests' load could pass.
func TestAnAbortOnceARoomWriterHasItsLockRollsBackOnTheKeptConnection(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	room := createDocument(t, database, "one")
	proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, store.AbortedStatementBound)
	served := storetest.Reopened(t, database, proxy.Carries(1))
	persistence := NewPgVersioned(served)
	write := func(ctx context.Context) error {
		return persistence.withRoomTx(ctx, room, true, persistence.pool(), 0, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select count(*) from doc_updates`)
			return err
		})
	}
	if err := write(ctx); err != nil {
		t.Fatalf("write once: %v", err)
	}
	dialed := served.Pool.Stat().NewConnsCount()

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the room's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := lockDocumentRoom(ctx, holder, room); err != nil {
		t.Fatalf("hold the room's lock: %v", err)
	}
	request := aborttest.Serve(t, write)
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait for the room's lock, want the writer's", waiting)
	}
	request.End()
	held := testwait.Receive(t, "the writer's cancel at the proxy", proxy.Held)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the room's lock go: %v", err)
	}
	testwait.Until(t, "the writer's backend to go idle in its transaction", func() (string, bool) {
		var state string
		if err := database.Pool.QueryRow(ctx, `select coalesce(state, '') from pg_stat_activity where pid = $1`, held.PID).Scan(&state); err != nil {
			t.Fatalf("read the writer's backend %d: %v", held.PID, err)
		}
		return state, state == "idle in transaction"
	})
	if !slices.Contains(aborttest.AdvisoryLockHolders(t, database.Pool), held.PID) {
		t.Fatalf("the writer's backend %d is idle in its transaction without the room's lock", held.PID)
	}
	proxy.Forward(t, held)
	if err := request.Answer(t, "the writer whose client left"); !errors.Is(err, context.Canceled) {
		t.Errorf("the writer whose client left answered %v, want its statement under the lock refused on the ended context", err)
	}
	if slices.Contains(aborttest.AdvisoryLockHolders(t, database.Pool), held.PID) {
		t.Errorf("backend %d holds the room's lock after its writer returned, want it rolled back", held.PID)
	}
	if err := write(ctx); err != nil {
		t.Fatalf("write after the aborted write: %v", err)
	}
	if more := served.Pool.Stat().NewConnsCount() - dialed; more != 0 {
		t.Errorf("the shared pool dialed %d connections after the aborted write, want its connection kept", more)
	}
}

//nolint:paralleltest // the cancel must reach the database inside store.AbortedStatementBound, which the parallel tests' load could pass.
func TestALoadWhoseLastReadEndsAsItsClientLeavesKeepsItsConnection(t *testing.T) {
	const updatesIndex = `
		select indexrelid::regclass::text from pg_index
		where indrelid = (select reltoastrelid from pg_class where oid = 'doc_updates'::regclass)`
	for _, row := range []struct {
		name            string
		empty           bool
		foldBufferLimit int64
	}{
		{name: "a document with no stored update", empty: true},
		{name: "updates the load holds in memory"},
		{name: "updates the load streams", foldBufferLimit: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			room := createDocument(t, database, "one")
			proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, store.AbortedStatementBound)
			served := storetest.Reopened(t, database, proxy.Carries(1))
			persistence := NewPgVersioned(served)
			persistence.foldBufferLimit = row.foldBufferLimit
			lock := `lock table doc_updates in access exclusive mode`
			if !row.empty {
				var words strings.Builder
				for range 800 {
					words.WriteString(rand.Text() + " ")
				}
				appendUpdates(t, persistence, room, newProofHistory(t, 407).write(words.String()+"end\n"))
				var index string
				if err := database.Pool.QueryRow(ctx, updatesIndex).Scan(&index); err != nil {
					t.Fatalf("name the index of doc_updates' TOAST table: %v", err)
				}
				lock = "reindex index " + index
			}
			load := func(ctx context.Context) error {
				_, err := persistence.Load(ctx, room)
				return err
			}
			if err := load(ctx); err != nil {
				t.Fatalf("load once: %v", err)
			}
			rooms, err := served.Pool.Rooms()
			if err != nil {
				t.Fatalf("open the rooms pool: %v", err)
			}
			dialed := rooms.Stat().NewConnsCount()

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction in the last read's way: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(ctx, lock); err != nil {
				t.Fatalf("stand in the last read's way with %q: %v", lock, err)
			}
			request := aborttest.Serve(t, load)
			if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
				t.Fatalf("%d backends wait behind %q, want the load's", waiting, lock)
			}
			request.End()
			held := testwait.Receive(t, "the cancel of the last read at the proxy", proxy.Held)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("clear the last read's way: %v", err)
			}
			testwait.Until(t, "the load's backend to go idle in its transaction", func() (string, bool) {
				var state string
				if err := database.Pool.QueryRow(ctx, `select coalesce(state, '') from pg_stat_activity where pid = $1`, held.PID).Scan(&state); err != nil {
					t.Fatalf("read the load's backend %d: %v", held.PID, err)
				}
				return state, state == "idle in transaction"
			})
			proxy.Forward(t, held)
			if err := request.Answer(t, "the load whose client left"); !errors.Is(err, context.Canceled) {
				t.Errorf("the load whose client left answered %v, want its context's %v", err, context.Canceled)
			}
			var next uint32
			if err := rooms.QueryRow(ctx, `select pg_backend_pid()`).Scan(&next); err != nil {
				t.Fatalf("run the rooms pool's next statement: %v", err)
			}
			if next != held.PID {
				t.Errorf("the rooms pool's next statement ran on backend %d, want %d, the one the load kept", next, held.PID)
			}
			if err := load(ctx); err != nil {
				t.Errorf("load after the ended load: %v", err)
			}
			if more := rooms.Stat().NewConnsCount() - dialed; more != 0 {
				t.Errorf("the rooms pool dialed %d connections after the ended load, want its connection kept", more)
			}
		})
	}
}

func TestAnAbortedRoomsReadKeepsItsPooledConnection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		pool func(*store.Pool) (*pgxpool.Pool, error)
		read func(ctx context.Context, persistence *PgVersioned, artifactIDs []string) error
	}{
		{"a document's load", (*store.Pool).Rooms, func(ctx context.Context, persistence *PgVersioned, artifactIDs []string) error {
			_, err := persistence.Load(ctx, artifactIDs[0])
			return err
		}},
		{"the stamps of several documents", (*store.Pool).DocumentChecks, func(ctx context.Context, persistence *PgVersioned, artifactIDs []string) error {
			_, err := persistence.DocumentStamps(ctx, artifactIDs)
			return err
		}},
		{"the rows that an open document lacks", (*store.Pool).DocumentChecks, func(ctx context.Context, persistence *PgVersioned, artifactIDs []string) error {
			checks, err := persistence.store.Pool.DocumentChecks()
			if err != nil {
				return err
			}
			_, _, err = readBehind(ctx, checks, artifactIDs[0], 0)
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
			pool, err := row.pool(database.Pool)
			if err != nil {
				t.Fatalf("open the read's pool: %v", err)
			}
			before := pool.Stat().NewConnsCount()
			if before == 0 {
				t.Fatal("the read opened no connection of the pool, so the count below shows nothing")
			}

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
			if after := pool.Stat().NewConnsCount(); after != before {
				t.Errorf("the read's pool dialed %d connections after the aborted read, want none", after-before)
			}
		})
	}
}

func TestAClientsCloseDuringARoomsLoadFailsNoRoom(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	inWrite := func(ctx context.Context, service *Service, load func(joined context.Context) error) error {
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		joined, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		return load(joined)
	}
	edit := func(ctx context.Context, service *Service, artifactID string) error {
		return inWrite(ctx, service, func(joined context.Context) error {
			_, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Bravo"}}, alice, nil)
			return err
		})
	}
	for _, row := range []struct {
		name      string
		preloaded bool
		load      func(ctx context.Context, service *Service, artifactID string) error
	}{
		{"an edit's checks", false, edit},
		{"an edit's load before its lock", false, func(ctx context.Context, service *Service, artifactID string) error {
			_, release, err := service.LoadBeforeLock(ctx, artifactID, false)
			if err == nil {
				release()
			}
			return err
		}},
		{"the fork of an edit loaded before its lock", true, edit},
		{"the checks of a table row's deletion loaded before its lock", true, func(ctx context.Context, service *Service, artifactID string) error {
			return inWrite(ctx, service, func(joined context.Context) error {
				_, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "delete_row", Block: "table", Index: json.RawMessage("1")}}, alice, &model.EditPrecondition{Document: "token"})
				return err
			})
		}},
		{"a write's fork", false, func(ctx context.Context, service *Service, artifactID string) error {
			return inWrite(ctx, service, func(joined context.Context) error {
				_, err := service.coldDocument(joined, &liveWrite{artifactID: artifactID, clientID: crdt.NewClientID()})
				return err
			})
		}},
		{"a write's repeat of an operation from the stored history", false, func(ctx context.Context, service *Service, artifactID string) error {
			return inWrite(ctx, service, func(joined context.Context) error {
				_, err := service.rebuildFork(joined, &liveWrite{artifactID: artifactID, clientID: crdt.NewClientID(), cold: true}, nil)
				return err
			})
		}},
		{"a write's repeat of an operation after its room went", false, func(ctx context.Context, service *Service, artifactID string) error {
			return inWrite(ctx, service, func(joined context.Context) error {
				_, err := service.forkFromTransaction(joined, &liveWrite{artifactID: artifactID, clientID: crdt.NewClientID()})
				return err
			})
		}},
		{"a socket's admission", false, func(ctx context.Context, service *Service, artifactID string) error {
			withdraw, _, err := service.admitDocument(ctx, artifactID)
			if err == nil {
				withdraw()
			}
			return err
		}},
		{"a read of the stored document", false, func(ctx context.Context, service *Service, artifactID string) error {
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
			var preloaded any
			release := func() {}
			if row.preloaded {
				loaded, held, err := service.LoadBeforeLock(testwait.Context(t), artifactID, false)
				if err != nil {
					t.Fatalf("load the document before the edit's lock: %v", err)
				}
				preloaded, release = loaded.Value(preloadedEditKey{}), held
			}

			holder, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds doc_guarded_ranges: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(ctx, `lock table doc_guarded_ranges in access exclusive mode`); err != nil {
				t.Fatalf("hold doc_guarded_ranges: %v", err)
			}
			request := aborttest.Serve(t, func(ctx context.Context) error {
				return row.load(context.WithValue(ctx, preloadedEditKey{}, preloaded), service, artifactID)
			})
			if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
				t.Fatalf("%d backends wait behind the transaction that holds doc_guarded_ranges, want the load's", waiting)
			}
			request.End()
			answered := request.Answer(t, "the load its client closed")
			release()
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
			if lines := logs.Lines("dispatch: the load before a document edit's lock failed"); lines != "" {
				t.Errorf("a load its client closed logged a failed load:\n%s", lines)
			}
			if lines := logs.Lines("dispatch: a document room's load failed"); !strings.Contains(lines, "error=canceled") || strings.Contains(lines, "error=postgres") {
				t.Errorf("the load its client closed did not log canceled:\n%s", lines)
			}
			_, next, err := service.LoadBeforeLock(testwait.Context(t), artifactID, false)
			if err != nil {
				t.Fatalf("the next edit's turn after the closed load: %v", err)
			}
			next()
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Charlie"}}, alice, nil); err != nil {
				t.Fatalf("the write after the closed load: %v", err)
			}
			requireText(t, service, artifactID, "Charlie paragraph.\n")
		})
	}

	t.Run("a joined write setting its load wait", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		logs, logger := testLogger(slog.LevelInfo)
		service, artifactID := newTestServiceTo(t, logger)
		service.settle = stagedAhead
		seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
		closeDocumentRoom(t, service, artifactID)
		if _, err := service.store.Pool.Exec(ctx, `
			create schema load_wait;
			create function load_wait.current_setting(text) returns text language plpgsql as $$
			begin
				perform 1 from public.doc_guarded_ranges limit 0;
				return pg_catalog.current_setting($1);
			end $$`); err != nil {
			t.Fatalf("hold the load-wait setting on doc_guarded_ranges: %v", err)
		}
		holder, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(ctx)
		if _, err := holder.Exec(ctx, `lock table doc_guarded_ranges in access exclusive mode`); err != nil {
			t.Fatal(err)
		}
		client, endClient := context.WithCancel(ctx)
		defer endClient()
		answered, served := make(chan error, 1), make(chan struct{})
		handler := accesslog.HandlerOn("/load", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			run := func() error {
				tx, err := service.store.Pool.Begin(r.Context())
				if err != nil {
					return err
				}
				defer tx.Rollback(context.Background())
				if _, err := tx.Exec(r.Context(), `set local search_path = load_wait, pg_catalog, public`); err != nil {
					return err
				}
				joined, ledger := service.Join(r.Context(), tx)
				defer ledger.Discard()
				_, err = service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Bravo"}}, alice, nil)
				return err
			}
			err := run()
			if !accesslog.ClosedByClient(w, err) {
				t.Errorf("the canceled joined load was not read as the client's close: %v", err)
			}
			w.WriteHeader(http.StatusInternalServerError)
			answered <- err
		}), nil, logger, nil)
		go func() {
			defer close(served)
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(client, http.MethodPost, "/load", nil))
		}()
		if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
			t.Fatalf("%d statements wait on the load-wait setting, want one", waiting)
		}
		var statement string
		if err := holder.QueryRow(ctx, `
			select query from pg_stat_activity
			where pg_backend_pid() = any(pg_blocking_pids(pid)) and datname = current_database()`).Scan(&statement); err != nil {
			t.Fatalf("read the blocked load-wait statement: %v", err)
		}
		if !strings.Contains(statement, "set_config('idle_in_transaction_session_timeout'") {
			t.Fatalf("the blocked statement is %q, want the first AllowIdleDuring statement", statement)
		}
		endClient()
		err = testwait.Receive(t, "the canceled joined load", answered)
		testwait.Receive(t, "the joined load's access line", served)
		if !errors.Is(err, context.Canceled) || !errors.Is(err, errWaitingTransaction) {
			t.Errorf("the canceled load-wait statement answered %v, want cancellation and the waiting transaction's error", err)
		}
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "57014" {
			t.Errorf("the canceled load-wait statement answered %v, want its PostgreSQL 57014", err)
		}
		if failure := service.roomFailure(artifactID); failure != nil {
			t.Errorf("the canceled waiting transaction failed its document room: %v", failure)
		}
		if failures := logs.Lines("dispatch: a document room failed"); failures != "" {
			t.Errorf("the canceled waiting transaction logged a room failure:\n%s", failures)
		}
		line := logs.Lines(accesslog.Message)
		if !strings.Contains(line, fmt.Sprintf("status=%d", accesslog.StatusClientClosed)) {
			t.Errorf("the canceled joined load's access line is %q, want 499", line)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Charlie"}}, alice, nil); err != nil {
			t.Fatalf("the write after the canceled waiting transaction: %v", err)
		}
		requireText(t, service, artifactID, "Charlie paragraph.\n")
	})
}

func TestAClientsCloseDuringAReadBehindTheHeadKeepsTheDocumentOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "behind")
	history := newProofHistory(t, 861)
	appendUpdates(t, NewPgVersioned(database), artifactID, history.write("One.\n"))
	reader := newBehindReader(t, database)
	reader.open(t, artifactID)
	appendUpdates(t, NewPgVersioned(database), artifactID, history.write("One.\n\nTwo.\n"))
	live := reader.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("the document is not open, so nothing here is tested")
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds doc_guarded_ranges: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `lock table doc_guarded_ranges in access exclusive mode`); err != nil {
		t.Fatalf("hold doc_guarded_ranges: %v", err)
	}
	request := aborttest.Serve(t, func(ctx context.Context) error {
		_, err := reader.treeBehindHead(ctx, artifactID, live)
		return err
	})
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait behind the transaction that holds doc_guarded_ranges, want the read's", waiting)
	}
	request.End()
	if answered := request.Answer(t, "the read its client closed"); !errors.Is(answered, context.Canceled) || errors.Is(answered, ErrServiceUnavailable) {
		t.Errorf("the read its client closed answered %v, want context.Canceled and no fault of the document service", answered)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let doc_guarded_ranges go: %v", err)
	}
	if err := reader.roomFailure(artifactID); err != nil {
		t.Errorf("the room holds the failure %v after its read's client closed, want none", err)
	}
	if reader.srv.GetDoc(artifactID) != live {
		t.Error("the document closed after its read's client closed, want it open")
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
