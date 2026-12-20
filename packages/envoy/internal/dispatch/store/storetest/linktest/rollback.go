package linktest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/pooltest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// LinkRows runs row twice, each time as a subtest of t: with frozen unset, where row leaves its
// link (LinkedStore) carrying bytes, and then with frozen set, where it freezes the link at the
// rollback it stops at. Each subtest is named for how the link stands. A row that runs beside the
// others calls t.Parallel itself. The carrying row runs first because on a defect a frozen row
// waits until every wait gives up (testwait.GiveUpAt), and a row run after that fails at its first
// wait rather than by its own check.
func LinkRows(t *testing.T, row func(t *testing.T, frozen bool)) {
	t.Helper()
	for _, frozen := range []bool{false, true} {
		name := "the database answering"
		if frozen {
			name = "the link frozen at the rollback"
		}
		t.Run(name, func(t *testing.T) { row(t, frozen) })
	}
}

// CancelledTransaction is one transaction a row of CancelAtRollback runs: Call runs it on the
// caller's context its start was handed, and answers what it answered; Refused is whether an error
// is the refusal the call answers; Pool is the count of the pool its transaction takes its
// connection from; and Visible, where set, says what a reader in another session sees of what the
// transaction changed, "" for nothing. That reader sees a commit alone, never a transaction left
// open: that the transaction has ended is RequireUnsentRollback's read of its backend.
type CancelledTransaction struct {
	Call    func() error
	Refused func(error) bool
	Pool    func() *pgxpool.Stat
	Visible func(*testing.T) string
}

// CancelAtRollback is one row of a test that ends a transaction's caller's context at the entry of
// its rollback, before pgx sends it (StatementGate), with the transaction open and holding a
// transaction id. It opens a database of the row's own (Open) and a store on it whose connections
// a link carries (LinkedStore); start readies database for the transaction, which runs on through,
// that store, and on caller, the context the row ends. Where frozen is set the row freezes the link
// at the rollback, as a database that stops answering, and else leaves it carrying bytes. The call
// must answer its own refusal, unchanged; its rollback must end unsent, closing its connection and
// ending its backend (RequireUnsentRollback); its pool must destroy that connection; and a reader
// must see nothing of what it changed (CancelledTransaction.Visible). A rollback on a context the
// caller cannot end waits at the freeze until the test ends, so the frozen row fails at the shared
// wait, and the carrying row fails on how the rollback ended: the database answers it, where the
// caller's cancellation must end it unsent.
func CancelAtRollback(t *testing.T, frozen bool, start func(t *testing.T, database, through *store.Store, caller context.Context) CancelledTransaction) {
	t.Helper()
	database := storetest.Open(t)
	gate := pooltest.NewStatementGate()
	through, link := LinkedStore(t, database, gate)
	caller, cancel := context.WithCancel(context.Background())
	defer cancel()
	transaction := start(t, database, through, caller)
	// Written on the call's goroutine at the rollback, before the call answers, and read once it
	// has.
	var held *pgx.Conn
	var opened Backend
	gate.Arm(pooltest.IsRollback, func(_ context.Context, conn *pgx.Conn) {
		held, opened = conn, ReadBackend(database, conn.PgConn().PID())
		if frozen {
			link.Freeze()
		}
		cancel()
	})
	answered, done := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(done)
		answered <- transaction.Call()
	}()
	// Before the pools close (cleanups run last registered first): the restore lets a rollback
	// still waiting at the freeze reach the database, so a call that never answered returns.
	testcleanup.Add(t, func() {
		link.Restore()
		testwait.Receive(t, "the transaction's goroutine to return once the link was restored", done)
	})

	err := testwait.Receive(t, "the call to answer once its caller's context ended at its rollback", answered)
	if held == nil {
		t.Fatalf("the call answered %v with no rollback started", err)
	}
	if !opened.IdleInTransaction() || !opened.Xid {
		t.Fatalf("at its rollback the transaction's backend read %+v; want it idle in transaction, with a transaction id", opened)
	}
	if !transaction.Refused(err) {
		t.Fatalf("the call answered %v; want its own refusal, unchanged", err)
	}
	RequireUnsentRollback(t, database, gate, held, "the rollback")
	testwait.Until(t, "the pool to destroy the connection whose rollback met the cancellation", func() (string, bool) {
		stat := transaction.Pool()
		return fmt.Sprintf("%d connections, %d idle, %d acquired", stat.TotalConns(), stat.IdleConns(), stat.AcquiredConns()), stat.TotalConns() == 0
	})
	if transaction.Visible == nil {
		return
	}
	if left := transaction.Visible(t); left != "" {
		t.Fatalf("the rolled-back transaction left %s visible", left)
	}
}

// RequireUnsentRollback waits for the end of the rollback gate stopped at
// (StatementGate.RolledBack), which what names, and fails t unless the rollback ended unsent, as
// one does whose context ended before pgx sent any of it: with context.Canceled, and safe to retry,
// since nothing of it was sent (pgconn.SafeToRetry); with conn, the connection it was to be sent
// on, closed, as pgx closes a connection whose transaction it could not end; and with the backend
// conn held on database's database gone, so its transaction has ended: it waits until a read of
// that backend on database's own connection (ReadBackend) succeeds and finds it no longer there.
// Closing conn closes its socket whether or not a link carrying it is frozen, so the backend ends
// either way.
func RequireUnsentRollback(t testing.TB, database *store.Store, gate *pooltest.StatementGate, conn *pgx.Conn, what string) {
	t.Helper()
	rolledBack := testwait.Receive(t, what+" to end", gate.RolledBack())
	if !errors.Is(rolledBack, context.Canceled) || !pgconn.SafeToRetry(rolledBack) {
		t.Fatalf("%s ended with %v; want its context's cancellation, before any of it was sent", what, rolledBack)
	}
	if !conn.IsClosed() {
		t.Fatalf("the connection of %s, which met its context's cancellation, is still open", what)
	}
	pid := conn.PgConn().PID()
	testwait.Until(t, "the backend that held the transaction to end", func() (Backend, bool) {
		backend := ReadBackend(database, pid)
		return backend, backend.Err == nil && !backend.There
	})
}

// Backend is what pg_stat_activity shows of one backend of a test's own database: whether it is
// there, its state, and whether it holds a transaction id; Err is a read that failed.
type Backend struct {
	There bool
	State string
	Xid   bool
	Err   error
}

// IdleInTransaction is whether the read succeeded and found the backend there, idle in an open
// transaction that no failed statement has aborted.
func (b Backend) IdleInTransaction() bool {
	return b.Err == nil && b.There && b.State == "idle in transaction"
}

// ReadBackend reads backend pid's state on database's own connection, which no link carries. It
// takes no *testing.T, since it also runs on the goroutine of a statement a StatementGate holds.
func ReadBackend(database *store.Store, pid uint32) Backend {
	var backend Backend
	err := database.Pool.QueryRow(context.Background(), `
		select coalesce(state, ''), backend_xid is not null
		  from pg_stat_activity
		 where pid = $1 and datname = current_database()`, int64(pid)).Scan(&backend.State, &backend.Xid)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		backend.Err = err
	default:
		backend.There = true
	}
	return backend
}
