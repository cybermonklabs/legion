//go:build testhooks

package plain_test

import (
	"context"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var nestedAdviceReads = []string{"declined_asks", "legion_managed_status"}

func TestALateCancelOnANestedAdviceReadsEndCostsThatReadAlone(t *testing.T) {
	t.Parallel()
	for _, read := range nestedAdviceReads {
		t.Run(read, func(t *testing.T) {
			t.Parallel()
			logs, logger := apitest.ServerLog()
			late := &lateCancel{t: t}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Clock: clocktest.Held(), Settle: apitest.PastTheRun, Logger: logger, Tracer: late,
			})
			late.database = database
			issueKey, declined, blocker := testserver.IssueWithADeclinedAsk(t, handler, "LATE", "session-late")

			(*api.ServerAdviceQueryHookForTest(served)) = func(_ context.Context, tx pgx.Tx, query string) error {
				if query == read {
					late.next.Store(store.ConnForTest(tx))
				}
				return nil
			}
			const asked = "Which store should the exporter write to?"
			written := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
				"question": asked, "actor": apitest.AdviceSessionActor("session-late"),
			})
			if !late.planted.Load() {
				t.Fatalf("no cancel was left pending at the end of the %s read: status=%d body=%s", read, written.Code, written.Body.String())
			}
			if written.Code != http.StatusCreated {
				t.Fatalf("the ask whose %s read met the cancel at its end: status=%d body=%s", read, written.Code, written.Body.String())
			}
			var stored int
			if err := database.Pool.QueryRow(testwait.Context(t), `select count(*) from asks where issue_key = $1 and question = $2`, issueKey, asked).Scan(&stored); err != nil {
				t.Fatalf("count the asks stored with the written question: %v", err)
			}
			if stored != 1 {
				t.Fatalf("asks stored with the written question = %d, want 1", stored)
			}
			omitted := logs.Lines(`msg="dispatch: write advice omitted"`)
			advice := testserver.AdviceFromResponse(t, written.Code, written.Body.String())
			if advice.IssueStatus != "triage" || advice.SessionWritesSinceHuman != 2 || len(advice.YourOpenAsks) != 1 || advice.YourOpenAsks[0].ID != blocker {
				t.Fatalf("advice = %#v, want the issue in triage, two writes since the decline and the open ask %q; the server logged:\n%s",
					advice, blocker, omitted)
			}
			if read == "declined_asks" {
				if items, carried := testserver.DeclinedAsksOf(t, "the ask whose declined-asks read met the cancel", written.Body.String()); carried {
					t.Fatalf("a read that met the cancel still emitted declined_asks %#v: %s", items, written.Body.String())
				}
				if advice.LegionManagedStatus == nil || *advice.LegionManagedStatus {
					t.Fatalf("legion_managed_status = %#v, want the walk after the cancelled read answered false", advice.LegionManagedStatus)
				}
				return
			}
			testserver.RequireNamesTheDeclinedAsk(t, "the ask whose walk met the cancel", written.Body.String(), declined)
			if _, answered := apitest.RawAdviceFields(t, "the ask whose walk met the cancel", written.Body.String())["legion_managed_status"]; answered {
				t.Fatalf("a walk that met the cancel must omit legion_managed_status rather than answer it: %s", written.Body.String())
			}
		})
	}
}

type lateCancel struct {
	t        *testing.T
	database *store.Store
	next     atomic.Pointer[pgx.Conn]
	planted  atomic.Bool
}

const lateCancelFetch = "declare late_cancel cursor for select lpad('', size, 'x') from (select 33554432 as size offset 0) fence; " +
	"fetch 1 from late_cancel"

func (*lateCancel) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (l *lateCancel) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if data.Err != nil || !l.next.CompareAndSwap(conn, nil) {
		return
	}
	t := l.t
	backend := conn.PgConn()
	setting, err := backend.Exec(ctx, `select setting from pg_settings where name = 'statement_timeout'`).ReadAll()
	if err != nil {
		t.Errorf("read the statement_timeout the read ran under: %v", err)
		return
	}
	bound, err := strconv.Atoi(string(setting[0].Rows[0][0]))
	if err != nil || bound == 0 {
		t.Errorf("the read ran under statement_timeout %q ms, want a bound: %v", setting[0].Rows[0][0], err)
		return
	}
	fetch := backend.Exec(ctx, lateCancelFetch)
	testwait.Until(t, "the planted fetch's backend to wait to write its row", func() (string, bool) {
		var event string
		if err := l.database.Pool.QueryRow(testwait.Context(t), `select coalesce(wait_event, '') from pg_stat_activity
			where pid = $1 and datname = current_database()`, backend.PID()).Scan(&event); err != nil {
			t.Fatalf("read the planted fetch's wait event: %v", err)
		}
		return event, event == "ClientWrite"
	})
	apitest.WaitPastOnTheDatabasesClock(t, l.database, time.Duration(bound)*time.Millisecond)
	if err := fetch.Close(); err != nil {
		t.Errorf("the planted fetch failed, so no cancel is pending: %v", err)
		return
	}
	l.planted.Store(true)
}

func TestANestedAdviceReadWhoseEndFailsGivesTheWriteItsTransactionBack(t *testing.T) {
	t.Parallel()
	for _, read := range nestedAdviceReads {
		t.Run(read, func(t *testing.T) {
			t.Parallel()
			logs, logger := apitest.ServerLog()
			sent := new(storetest.SentStatements)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store: storetest.SentStore(t, storetest.Open(t), sent), Clock: clocktest.Held(), Settle: apitest.PastTheRun, Logger: logger,
			})
			issueKey, _, _ := testserver.IssueWithADeclinedAsk(t, handler, "LOST", "session-lost")

			ctx := testwait.Context(t)
			write, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the write's transaction: %v", err)
			}
			defer func() { _ = write.Rollback(context.Background()) }()
			const ownBound = "1min"
			if _, err := write.Exec(ctx, "set local statement_timeout = '"+ownBound+"'"); err != nil {
				t.Fatalf("set the write's own statement_timeout: %v", err)
			}
			end := new(nestedEnd)
			tx := &failingNestedEnd{Tx: write, end: end}
			(*api.ServerAdviceQueryHookForTest(served)) = func(_ context.Context, _ pgx.Tx, query string) error {
				if query == read {
					end.armed = true
				}
				return nil
			}
			before := len(sent.Savepoints())
			advice := api.ServerWriteAdviceForTest(served, ctx, tx, "POST /api/v1/issues/{key}/asks", issueKey, model.Actor{Kind: "session", ID: "session-lost"},
				documentkit.AdviceAsksForTest{}, model.IssueStatusTriage, "ask.opened", true)
			if !end.failed {
				t.Fatalf("the %s read never sent its end", read)
			}
			omitted := logs.Lines(`msg="dispatch: write advice omitted"`)
			var bound string
			if err := write.QueryRow(ctx, "show statement_timeout").Scan(&bound); err != nil {
				t.Fatalf("read the write's statement_timeout after the advice: %v; the server logged:\n%s", err, omitted)
			}
			if bound != ownBound {
				t.Fatalf("the write runs under statement_timeout %s after the advice, want its own %s; the server logged:\n%s", bound, ownBound, omitted)
			}
			if advice != nil {
				t.Fatalf("advice = %#v, want none: a read nested in it lost its savepoint", advice)
			}
			opened := sent.Savepoints()[before:]
			if len(opened) < 2 {
				t.Fatalf("the advice opened the savepoints %q, want its own and then the read's", opened)
			}
			_, err = store.ConnForTest(write).Exec(ctx, "release savepoint "+opened[0])
			if !store.ReadSQLState(err).Is(pgerrcode.InvalidSavepointSpecification) {
				t.Fatalf("release savepoint %s after the advice: %v, want %s: the advice left its savepoint open", opened[0], err, pgerrcode.InvalidSavepointSpecification)
			}
		})
	}
}

const failingEnd = "select 1/0"

type nestedEnd struct{ armed, failed bool }

type failingNestedEnd struct {
	pgx.Tx
	end *nestedEnd
}

func (f *failingNestedEnd) Begin(ctx context.Context) (pgx.Tx, error) {
	savepoint, err := f.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &failingNestedEnd{Tx: savepoint, end: f.end}, nil
}

func (f *failingNestedEnd) RollbackAndRelease(ctx context.Context) error {
	if f.end.armed {
		f.end.armed, f.end.failed = false, true
		_, err := f.Tx.Exec(ctx, failingEnd)
		return err
	}
	return store.RollbackAndRelease(ctx, f.Tx)
}
