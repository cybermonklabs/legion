package textversions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestKeywordTransactionRollbackHonorsCallerCancellation ends the caller's context at the entry of
// the rollback of each keyword transaction a serving process's shutdown, or a restore run, waits
// on, before pgx sends it (statementGate), with the transaction open and holding the fill's cursor
// row: a batch of the fill (filler.batch) and of the spec vector pass (filler.sweep), each on the
// raw lease pool a serving process writes it through and refused with duty.ErrHoldLost, and a
// batch of the restore (filler.restoreTx, through RestoreSpecVectors), on the shared pool, refused
// with *RestoreRefusedError. Each runs with the store's link frozen at the rollback
// (storetest.LinkedStore), as a database that stops answering, and with it carrying bytes. A
// rollback on a context the caller cannot end waits at the freeze until the test ends, so the
// frozen row fails at the shared wait, and the carrying row fails on how the rollback ended: the
// database answers it, where the caller's cancellation must end it unsent.
func TestKeywordTransactionRollbackHonorsCallerCancellation(t *testing.T) {
	t.Parallel()
	holdLost := func(err error) bool { return errors.Is(err, duty.ErrHoldLost) }
	for _, site := range []struct {
		name string
		// start readies database for the transaction, which runs on through, the store whose
		// connections the link carries.
		start func(t *testing.T, database, through *store.Store) keywordTransaction
	}{
		{name: "a batch of the fill", start: func(t *testing.T, database, through *store.Store) keywordTransaction {
			leases := storetest.RawLeases(t, through.Pool)
			fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
			fill.pool, fill.holder = leases, uuid.New()
			call := func(ctx context.Context) error {
				_, err := fill.batch(ctx, 0)
				return err
			}
			return keywordTransaction{call: call, refused: holdLost, pool: leases.Stat, visible: cursorRowsOf(database)}
		}},
		{name: "a batch of the spec vector pass", start: func(t *testing.T, database, through *store.Store) keywordTransaction {
			leases := storetest.RawLeases(t, through.Pool)
			fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
			fill.pool, fill.holder = leases, uuid.New()
			call := func(ctx context.Context) error {
				_, err := fill.sweepFrom(ctx, sweepKey{})
				return err
			}
			return keywordTransaction{call: call, refused: holdLost, pool: leases.Stat, visible: cursorRowsOf(database)}
		}},
		{name: "a batch of the restore", start: func(t *testing.T, database, through *store.Store) keywordTransaction {
			if _, err := database.Pool.Exec(t.Context(), createCursorQuery, nil, RulesVersion); err != nil {
				t.Fatalf("write the fill's cursor row: %v", err)
			}
			seeded := readCursorRow(t, database)
			keys, err := auth.ParseSigningKeys(processestest.MainProcessSigningKey)
			if err != nil {
				t.Fatalf("parse signing key: %v", err)
			}
			head, err := processes.Register(t.Context(), database.Pool, processes.Instance{Commit: "head", SigningKeys: keys.Fingerprints()})
			if err != nil {
				t.Fatalf("register a process of this build: %v", err)
			}
			t.Cleanup(func() { _ = head.Deregister(context.Background()) })
			call := func(ctx context.Context) error {
				_, err := RestoreSpecVectors(ctx, through)
				return err
			}
			refused := func(err error) bool {
				var refusal *RestoreRefusedError
				return errors.As(err, &refusal) && len(refusal.Processes) == 1 && refusal.Processes[0].ID == head.ID
			}
			// The restore locks the cursor row the test wrote, and a reader sees it as written.
			visible := func(t *testing.T) string {
				t.Helper()
				if row := readCursorRow(t, database); !row.equal(seeded) {
					return fmt.Sprintf("a change of the fill's cursor row (%+v, written as %+v)", row, seeded)
				}
				return ""
			}
			return keywordTransaction{call: call, refused: refused, pool: through.Pool.Stat, visible: visible}
		}},
	} {
		for _, frozen := range []bool{true, false} {
			transport := "the database answering"
			if frozen {
				transport = "the link frozen at the rollback"
			}
			t.Run(site.name+", "+transport, func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				gate := newStatementGate()
				through, link := storetest.LinkedStore(t, database, gate)
				transaction := site.start(t, database, through)
				caller, cancel := context.WithCancel(context.Background())
				defer cancel()
				// Written on the call's goroutine at the rollback, before the call answers, and read
				// once it has.
				var held *pgx.Conn
				var opened backendState
				gate.arm(isRollback, func(_ context.Context, conn *pgx.Conn) {
					held, opened = conn, readBackend(database, conn.PgConn().PID())
					if frozen {
						link.Freeze()
					}
					cancel()
				})
				answered, done := make(chan error, 1), make(chan struct{})
				go func() {
					defer close(done)
					answered <- transaction.call(caller)
				}()
				// Before the pools close (cleanups run last registered first): the restore lets a
				// rollback still waiting at the freeze reach the database, so a call that never
				// answered returns.
				t.Cleanup(func() {
					link.Restore()
					testwait.Receive(t, "the transaction's goroutine to return once the link was restored", done)
				})

				err := testwait.Receive(t, "the call to answer once its caller's context ended at its rollback", answered)
				if held == nil {
					t.Fatalf("the call answered %v with no rollback started", err)
				}
				if opened.err != nil || !opened.there || opened.state != "idle in transaction" || !opened.xid {
					t.Fatalf("at its rollback the transaction's backend read %+v; want it idle in transaction, with a transaction id", opened)
				}
				if !transaction.refused(err) {
					t.Fatalf("the call answered %v; want its own refusal, unchanged", err)
				}
				rolledBack := testwait.Receive(t, "the rollback's end", gate.rolledBack)
				if !errors.Is(rolledBack, context.Canceled) || !pgconn.SafeToRetry(rolledBack) {
					t.Fatalf("the rollback ended with %v; want the caller's cancellation, before any of it was sent", rolledBack)
				}
				if !held.IsClosed() {
					t.Fatal("the connection whose rollback met the caller's cancellation is still open")
				}
				testwait.Until(t, "the pool to destroy the connection whose rollback met the cancellation", func() (string, bool) {
					stat := transaction.pool()
					return fmt.Sprintf("%d connections, %d idle, %d acquired", stat.TotalConns(), stat.IdleConns(), stat.AcquiredConns()), stat.TotalConns() == 0
				})
				if !frozen {
					pid := held.PgConn().PID()
					testwait.Until(t, "the backend that held the transaction to end", func() (backendState, bool) {
						backend := readBackend(database, pid)
						return backend, backend.err == nil && !backend.there
					})
				}
				if left := transaction.visible(t); left != "" {
					t.Fatalf("the rolled-back transaction left %s visible", left)
				}
			})
		}
	}
}

// TestCancelledKeywordBatchReleasesItsHold stops the holder of the fill's hold, as a serving
// process stops, while a batch of its fill holds an open transaction that has written the row of
// the event it reads: the batch waits, before pgx sends its move of the cursor
// (advanceCursorQuery), for the holder's context to end (statementGate), and then rolls back on
// that ended context. A batch that rolls back on a context the holder cannot end sends its
// rollback, which the database answers, so the row fails on how the rollback ended. The holder
// still releases its hold, and the standby, whose clock never moves, takes it on the release's
// notification alone, as in TestAStandbyTakesTheReleasedHoldAtOnce. The test forwards that
// notification to the standby only once it has read what the stopped batch left, so the standby
// cannot write the event first.
func TestCancelledKeywordBatchReleasesItsHold(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	gate := newStatementGate()
	first := startFill(t, storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = gate }), nil, true)
	firstHolder := awaitLiveHolder(t, database, "a fill to take the hold")
	standbyStore := storetest.SecondProcess(t, database)
	notified := releasedWake(t, standbyStore)
	// The standby's released wake, to which the test forwards the release's notification.
	released := make(chan struct{}, 1)
	standbyClock := clocktest.New(fakeStart)
	second := startFillWith(t, standbyStore, released, true, func(config *Config) { config.Clock = standbyClock })
	second.AwaitLine(t, standingByMessage)
	// The holder writes an event first, so the batch the stop meets is one of a hold it fills under.
	written := commitComment(t, database, broker, textversionstest.Issue).id
	first.Wake()
	textversionstest.AwaitRows(t, database, []int64{written}, nil)

	// The batch of the next event is the first whose move of the cursor passes written.
	reached := make(chan *pgx.Conn, 1)
	gate.arm(func(data pgx.TraceQueryStartData) bool {
		if data.SQL != advanceCursorQuery || len(data.Args) == 0 {
			return false
		}
		cursor, ok := data.Args[0].(int64)
		return ok && cursor > written
	}, func(ctx context.Context, conn *pgx.Conn) {
		reached <- conn
		<-ctx.Done()
	})
	id := commitComment(t, database, broker, textversionstest.Issue).id
	first.Wake()
	held := testwait.Receive(t, "the holder's batch of the next event to reach its move of the cursor", reached)
	pid := held.PgConn().PID()
	if opened := readBackend(database, pid); opened.err != nil || !opened.there || opened.state != "idle in transaction" || !opened.xid {
		t.Fatalf("at its move of the cursor the batch's backend read %+v; want it idle in transaction, with a transaction id", opened)
	}

	first.Stop(t)
	rolledBack := testwait.Receive(t, "the stopped batch's rollback to end", gate.rolledBack)
	if !errors.Is(rolledBack, context.Canceled) || !pgconn.SafeToRetry(rolledBack) {
		t.Fatalf("the stopped batch's rollback ended with %v; want the holder's cancellation, before any of it was sent", rolledBack)
	}
	if !held.IsClosed() {
		t.Fatal("the connection of the stopped batch is still open")
	}
	testwait.Until(t, "the backend of the stopped batch to end", func() (backendState, bool) {
		backend := readBackend(database, pid)
		return backend, backend.err == nil && !backend.there
	})
	notification := testwait.Receive(t, "the notification of the stopped holder's release", notified)
	// The standby has not been told of the release yet, and its clock stands still, so it holds
	// no hold and has written nothing: what these read is what the stopped batch left.
	if rows := textversionstest.RowsOf(t, database, id); rows != 0 {
		t.Fatalf("event %d has %d rows after its batch was stopped; want none", id, rows)
	}
	if cursor := readCursorRow(t, database).eventID; cursor != written {
		t.Fatalf("the cursor stands at event %d after the stopped batch; want event %d, where the batch found it", cursor, written)
	}
	if !first.Logged(t, releasedHoldMessage) {
		t.Fatalf("the holder stopped without logging its release:\n%s", first.Log())
	}
	if live := liveHolder(t, database); live == firstHolder {
		t.Fatalf("the holder stopped and the hold still names it, %s", firstHolder)
	}
	released <- notification
	standby := awaitLiveHolder(t, database, "the standby to take the released hold on the release's notification")
	// The standby's clock never moves, so its hold is never renewed: its expiry is planted a day
	// ahead, so the hold stays live while the standby writes.
	plantHoldExpiry(t, database, standby, 24*time.Hour)
	// A first pass under the hold that read the horizon below the event waits for a wake of its
	// events, since its clock never moves.
	second.Wake()
	textversionstest.AwaitRows(t, database, []int64{id}, nil)
	if standby == firstHolder {
		t.Fatalf("the hold names the holder that released it, %s; want the standby's", firstHolder)
	}
	if got := readCursorRow(t, database).holder; got != standby {
		t.Fatalf("the cursor row names holder %q; want the standby's, %s, which holds the hold", got, standby)
	}
}

// statementGate is a pgx tracer that stops at one statement of the connections it traces. Once
// armed, it calls at, once, at the start of the first statement match accepts, with that
// statement's context and connection, before pgx sends the statement, and then returns the context
// as it came: at ends the caller's context there, or waits for the caller to end it. It then
// reports on rolledBack how the first ROLLBACK pgx starts on that connection from that statement on
// ended: the statement itself, or the rollback of the transaction it failed.
type statementGate struct {
	mu          sync.Mutex
	match       func(pgx.TraceQueryStartData) bool
	at          func(context.Context, *pgx.Conn)
	held        *pgx.Conn
	rollingBack bool
	rolledBack  chan error
}

func newStatementGate() *statementGate {
	return &statementGate{rolledBack: make(chan error, 1)}
}

// isRollback matches the ROLLBACK pgx sends to end a transaction (pgx.Tx.Rollback).
func isRollback(data pgx.TraceQueryStartData) bool { return data.SQL == "rollback" }

// arm makes the gate stop at the first statement match accepts from now on.
func (g *statementGate) arm(match func(pgx.TraceQueryStartData) bool, at func(context.Context, *pgx.Conn)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.match, g.at = match, at
}

func (g *statementGate) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.mu.Lock()
	var at func(context.Context, *pgx.Conn)
	if g.at != nil && g.match(data) {
		at, g.at, g.held = g.at, nil, conn
	}
	if conn == g.held && isRollback(data) {
		g.rollingBack = true
	}
	g.mu.Unlock()
	if at != nil {
		at(ctx, conn)
	}
	return ctx
}

func (g *statementGate) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	g.mu.Lock()
	ended := conn == g.held && g.rollingBack
	if ended {
		g.held, g.rollingBack = nil, false
	}
	g.mu.Unlock()
	if ended {
		g.rolledBack <- data.Err
	}
}

// backendState is what pg_stat_activity shows of one backend of the test's own database: whether
// it is there, its state, and whether it holds a transaction id; err is a read that failed.
type backendState struct {
	there bool
	state string
	xid   bool
	err   error
}

// readBackend reads backend pid's state on database's own connection, which no link carries. It
// takes no *testing.T, since it also runs on the goroutine of a statement a statementGate holds.
func readBackend(database *store.Store, pid uint32) backendState {
	var backend backendState
	err := database.Pool.QueryRow(context.Background(), `
		select coalesce(state, ''), backend_xid is not null
		  from pg_stat_activity
		 where pid = $1 and datname = current_database()`, int64(pid)).Scan(&backend.state, &backend.xid)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		backend.err = err
	default:
		backend.there = true
	}
	return backend
}

// keywordTransaction is one keyword transaction TestKeywordTransactionRollbackHonorsCallerCancellation
// runs: call runs it on its caller's context, refused is whether an error is the refusal it
// answers, pool is the count of the pool its transaction takes its connection from, and visible
// says what a reader sees of what the transaction changed, "" for nothing.
type keywordTransaction struct {
	call    func(context.Context) error
	refused func(error) bool
	pool    func() *pgxpool.Stat
	visible func(*testing.T) string
}

// cursorRowsOf says how many cursor rows of the fill a reader of database sees, "" for none: the
// row a batch creates where none is (lockCursor).
func cursorRowsOf(database *store.Store) func(*testing.T) string {
	return func(t *testing.T) string {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_text_versions_fill`).Scan(&rows); err != nil {
			t.Fatalf("count the fill's cursor rows: %v", err)
		}
		if rows == 0 {
			return ""
		}
		return fmt.Sprintf("%d cursor rows of the fill", rows)
	}
}
