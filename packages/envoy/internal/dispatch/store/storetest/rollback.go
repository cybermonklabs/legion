package storetest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

type CancelledTransaction struct {
	Call    func() error
	Refused func(error) bool
	Pool    func() *pgxpool.Stat
	Visible func(*testing.T) string
}

func CancelAtRollback(t *testing.T, frozen bool, start func(t *testing.T, database, through *store.Store, caller context.Context) CancelledTransaction) {
	t.Helper()
	database := Open(t)
	gate := NewStatementGate()
	through, link := LinkedStore(t, database, gate)
	caller, cancel := context.WithCancel(context.Background())
	defer cancel()
	transaction := start(t, database, through, caller)
	var held *pgx.Conn
	var opened Backend
	gate.Arm(IsRollback, func(_ context.Context, conn *pgx.Conn) {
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

func RequireUnsentRollback(t testing.TB, database *store.Store, gate *StatementGate, conn *pgx.Conn, what string) {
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

type Backend struct {
	There bool
	State string
	Xid   bool
	Err   error
}

func (b Backend) IdleInTransaction() bool {
	return b.Err == nil && b.There && b.State == "idle in transaction"
}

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
