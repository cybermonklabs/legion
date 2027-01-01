//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
			_, err := loadEdit(ctx, service, artifactID)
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
				_, err := service.coldDocument(joined, &liveWrite{artifactID: artifactID, clientID: crdt.NewClientID()}, nil)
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
			if row.preloaded {
				loaded, err := loadEdit(testwait.Context(t), service, artifactID)
				if err != nil {
					t.Fatalf("load the document before the edit's lock: %v", err)
				}
				preloaded = loaded.Value(preloadedEditKey{})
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
			if answered == nil {
				t.Fatal("the load its client closed answered no error")
			}
			if !errors.Is(answered, context.Canceled) {
				t.Errorf("the load its client closed answered %v, want context.Canceled in its chain", answered)
			}
			if !store.ReadSQLState(answered).Is(pgerrcode.QueryCanceled) {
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
			if _, err := loadEdit(testwait.Context(t), service, artifactID); err != nil {
				t.Fatalf("the next edit's load after the closed load: %v", err)
			}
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
		if !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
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

func TestAStatementTimeoutDuringALoadIsNoClientsClose(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		load      func(ctx context.Context, service *Service, artifactID string) error
		failsRoom bool
	}{
		{"the room's load", func(ctx context.Context, service *Service, artifactID string) error {
			_, _, err := service.loadTree(ctx, artifactID)
			return err
		}, true},
		{"a read of the stored document", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.storedTree(ctx, artifactID)
			return err
		}, false},
		{"a write's fork of the stored document", func(ctx context.Context, service *Service, artifactID string) error {
			_, _, err := service.storedFork(ctx, &liveWrite{artifactID: artifactID, clientID: crdt.NewClientID()})
			return err
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			logs, logger := testLogger(slog.LevelWarn)
			service, artifactID := newTestServiceTo(t, logger)
			service.settle = stagedAhead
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
			// A cancel from another session answers the 57014 that statement_timeout answers, at a moment the test chooses.
			var ended bool
			if err := holder.QueryRow(ctx, `
				select pg_cancel_backend(pid) from pg_stat_activity
				where pg_backend_pid() = any(pg_blocking_pids(pid)) and datname = current_database()`).Scan(&ended); err != nil || !ended {
				t.Fatalf("end the load's statement: %t, %v", ended, err)
			}
			answered := request.Answer(t, "the load whose statement timed out")
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let doc_guarded_ranges go: %v", err)
			}

			if !store.ReadSQLState(answered).Is(pgerrcode.QueryCanceled) {
				t.Fatalf("the load whose statement timed out answered %v, want its PostgreSQL 57014 preserved", answered)
			}
			if !errors.Is(answered, ErrServiceUnavailable) || errors.Is(answered, context.Canceled) {
				t.Errorf("the load whose statement timed out answered %v, want ErrServiceUnavailable and no client's close", answered)
			}
			awaitRecovered(t, service, artifactID)
			if lines := logs.Lines("dispatch: a document room failed"); (lines != "") != row.failsRoom {
				t.Errorf("the load whose statement timed out logged the room failures %q, want one: %t", lines, row.failsRoom)
			}
			requireText(t, service, artifactID, "Alpha paragraph.\n")
		})
	}
}
