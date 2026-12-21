package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// nestedAdviceReads are the reads the advice runs on a savepoint of their own inside its own, by
// the query names their failures are logged under.
var nestedAdviceReads = []string{"declined_asks", "legion_managed_status"}

// A cancel of the advice's bound that Postgres raises late, on the statement after the one the
// bound cut, can land on the end of a read the advice nests on a savepoint of its own. It costs
// that read its own line and nothing else (readOnSavepoint): the write commits, the rest of the
// advice is answered, the read after the declined asks among it, and the one line logged names the
// read and the bound's cancel. The cancel is left pending right after the read's own statement
// (lateCancel), so the statement Postgres cancels is the read's end.
func TestALateCancelOnANestedAdviceReadsEndCostsThatReadAlone(t *testing.T) {
	t.Parallel()
	for _, read := range nestedAdviceReads {
		t.Run(read, func(t *testing.T) {
			t.Parallel()
			logs, logger := serverLog()
			late := &lateCancel{t: t}
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				clock: clocktest.Held(), settle: pastTheRun, logger: logger, tracer: late,
			})
			late.database = database
			issueKey, declined, blocker := issueWithADeclinedAsk(t, handler, "LATE", "session-late")

			served.adviceQueryHook = func(_ context.Context, tx pgx.Tx, query string) error {
				if query == read {
					late.next.Store(store.InnerConnForTest(tx))
				}
				return nil
			}
			const asked = "Which store should the exporter write to?"
			written := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
				"question": asked, "actor": adviceSessionActor("session-late"),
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
			advice := adviceFromResponse(t, written.Code, written.Body.String())
			if advice.IssueStatus != "triage" || advice.SessionWritesSinceHuman != 2 || len(advice.YourOpenAsks) != 1 || advice.YourOpenAsks[0].ID != blocker {
				t.Fatalf("advice = %#v, want the issue in triage, two writes since the decline and the open ask %q; the server logged:\n%s",
					advice, blocker, omitted)
			}
			if strings.Count(omitted, "\n") != 1 || !strings.Contains(omitted, "query="+read+" ") ||
				!strings.Contains(omitted, "canceling statement due to statement timeout") {
				t.Fatalf("the server logged these omitted advice lines, want one naming the %s read and the bound's cancel:\n%s", read, omitted)
			}
			if read == "declined_asks" {
				if items, carried := declinedAsksOf(t, "the ask whose declined-asks read met the cancel", written.Body.String()); carried {
					t.Fatalf("a read that met the cancel still emitted declined_asks %#v: %s", items, written.Body.String())
				}
				if advice.LegionManagedStatus == nil || *advice.LegionManagedStatus {
					t.Fatalf("legion_managed_status = %#v, want the walk after the cancelled read answered false", advice.LegionManagedStatus)
				}
				return
			}
			requireNamesTheDeclinedAsk(t, "the ask whose walk met the cancel", written.Body.String(), declined)
			if _, answered := rawAdviceFields(t, "the ask whose walk met the cancel", written.Body.String())["legion_managed_status"]; answered {
				t.Fatalf("a walk that met the cancel must omit legion_managed_status rather than answer it: %s", written.Body.String())
			}
		})
	}
}

// lateCancel leaves a cancel of a read's statement_timeout pending on the read's connection, as
// Postgres leaves one when the bound fires after a statement's last check for interrupts: it then
// raises the cancel when the connection's next statement arrives, before it runs any of it. It acts
// once, at the end of the next statement of the connection a test stores in next, and planted says
// the cancel is pending.
//
// It times no statement against the bound. On the read's savepoint it fetches one row of a cursor,
// a row more than the socket between the backend and pgx holds (lateCancelFetch), and reads none of
// it until the backend waits to write it and the bound in force there has passed on the database's
// clock. The fetch passes its last check for interrupts before it builds the row (lpad checks none),
// Postgres acts on no cancel while a backend waits to write to its client
// (ProcessClientWriteInterrupt acts on a termination alone), and a fetch of one row ends at that
// row, so the fetch answers and the bound's cancel waits for the next statement. A fetch the bound
// cut before it built its row fails, and leaves planted false.
type lateCancel struct {
	t        *testing.T
	database *store.Store
	next     atomic.Pointer[pgx.Conn]
	planted  atomic.Bool
}

// lateCancelFetch builds its row with lpad, which checks for no interrupt however long it runs. The
// size comes through a subquery the planner may not pull up (offset 0), so the planner cannot
// build the row while it plans the declare, under a timer of the declare's own.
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
	waitPastOnTheDatabasesClock(t, l.database, time.Duration(bound)*time.Millisecond)
	if err := fetch.Close(); err != nil {
		t.Errorf("the planted fetch failed, so no cancel is pending: %v", err)
		return
	}
	l.planted.Store(true)
}

// A read nested in the advice's whose end fails leaves its savepoint in place and aborted, and
// with it a transaction no statement can run on (readOnSavepoint's lostErr). That fails the
// advice's read too, and the advice's own end then rolls back past both savepoints: the write's
// transaction holds no savepoint of the advice's, runs under its own statement_timeout again
// rather than the advice's 500 ms, and takes its next statement. The one line logged names the
// nested read.
//
// The test calls the advice itself, on a store transaction of its own whose driver fails the nested
// end (failingNestedEnd), rather than through a write route. A route's transaction comes from the
// server's pool, where nothing can replace a statement, and what fails an end in production, a
// second cancel on the repeated rollback or a connection lost under it, comes on no test's demand.
// The driver is under the store's type, where the type sends its savepoints' ends.
func TestANestedAdviceReadWhoseEndFailsGivesTheWriteItsTransactionBack(t *testing.T) {
	t.Parallel()
	for _, read := range nestedAdviceReads {
		t.Run(read, func(t *testing.T) {
			t.Parallel()
			logs, logger := serverLog()
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				clock: clocktest.Held(), settle: pastTheRun, logger: logger,
			})
			issueKey, _, _ := issueWithADeclinedAsk(t, handler, "LOST", "session-lost")

			ctx := testwait.Context(t)
			conn, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("take a connection for the write's transaction: %v", err)
			}
			defer conn.Release()
			driver := &failingNestedEnd{conn: conn}
			write, err := store.SnapshotOn(ctx, driver)
			if err != nil {
				t.Fatalf("begin the write's transaction: %v", err)
			}
			defer func() { _ = write.Rollback(context.Background()) }()
			const ownBound = "1min"
			if _, err := write.Exec(ctx, "set local statement_timeout = '"+ownBound+"'"); err != nil {
				t.Fatalf("set the write's own statement_timeout: %v", err)
			}
			served.adviceQueryHook = func(_ context.Context, _ pgx.Tx, query string) error {
				if query == read {
					driver.armed = true
				}
				return nil
			}
			advice := served.writeAdvice(ctx, write, "POST /api/v1/issues/{key}/asks", issueKey, model.Actor{Kind: "session", ID: "session-lost"},
				adviceAsks{}, model.IssueStatusTriage, "ask.opened", true)
			if !driver.failed {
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
			if strings.Count(omitted, "\n") != 1 || !strings.Contains(omitted, "query="+read+" ") || !strings.Contains(omitted, "SQLSTATE 22012") {
				t.Fatalf("the server logged these omitted advice lines, want one naming the %s read and its failed end:\n%s", read, omitted)
			}
			_, err = driver.Tx.Exec(ctx, "release savepoint "+driver.outer)
			if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "3B001" {
				t.Fatalf("release savepoint %s after the advice: %v, want 3B001: the advice left its savepoint open", driver.outer, err)
			}
		})
	}
}

// failingEnd is what failingNestedEnd sends in place of a read's end: a statement that fails, which
// aborts the read's savepoint and leaves it in place, as an end Postgres failed leaves it.
const failingEnd = "select 1/0"

// failingNestedEnd is the driver of a write's transaction, under the store's type, on which one
// read's savepoint end fails: it begins a real transaction on conn and, once armed, sends
// failingEnd in place of the next rollback to a savepoint, and every other statement as it came.
// outer is the first savepoint opened on it, the advice's own.
type failingNestedEnd struct {
	pgx.Tx
	conn   *pgxpool.Conn
	armed  bool
	failed bool
	outer  string
}

func (f *failingNestedEnd) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	inner, err := f.conn.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	f.Tx = inner
	return f, nil
}

func (f *failingNestedEnd) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	if savepoint, opens := strings.CutPrefix(sql, "savepoint "); opens && f.outer == "" {
		f.outer = savepoint
	}
	if f.armed && strings.HasPrefix(sql, "rollback to savepoint ") {
		f.armed, f.failed = false, true
		sql = failingEnd
	}
	return f.Tx.Exec(ctx, sql, arguments...)
}
