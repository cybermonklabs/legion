package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestLedgerRollbackHonorsCallerCancellation ends a route's context at the entry of the rollback
// of a ledger's write phase that a callback refused, before pgx sends it (storetest.RollbackGate),
// with the route's transaction open and holding the probe row its first step wrote. The row runs
// with the store's link frozen at the rollback (storetest.LinkedStore), as a database that stops
// answering while a shutdown waits for the route, and with it carrying bytes. A rollback on a
// context the caller cannot end waits at the freeze until the test ends, so the frozen row fails at
// the shared wait, and the carrying row fails on how the rollback ended: the database answers it,
// where the caller's cancellation must end it unsent.
func TestLedgerRollbackHonorsCallerCancellation(t *testing.T) {
	t.Parallel()
	for _, frozen := range []bool{true, false} {
		transport := "the database answering"
		if frozen {
			transport = "the link frozen at the rollback"
		}
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			service := newTestServiceOn(t, database)
			queueProbe(t, service)
			gate := storetest.NewRollbackGate()
			through, link := storetest.LinkedStore(t, database, gate)
			caller, cancel := context.WithCancel(context.Background())
			defer cancel()
			// The context a route's transaction is opened on, which the route table marks for the
			// pool's nested-acquire check.
			ctx := store.WithTransactionTracking(caller)
			tx, err := through.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			// The commit's goroutine ends the transaction; where the row fails before it starts,
			// this does.
			var done chan struct{}
			testcleanup.Add(t, func() {
				if done == nil {
					_ = tx.Rollback(context.Background())
				}
			})
			_, ledger := service.Join(ctx, tx)
			refused := &ErrInvalidOp{Field: "probe", Reason: "the callback's refusal"}
			var ran []int
			for _, step := range []WriteStep{probeStep(1, &ran), refusingStep(refused), probeStep(2, &ran)} {
				if err := ledger.Queue(step); err != nil {
					t.Fatalf("queue: %v", err)
				}
			}
			// Written on the commit's goroutine at the rollback, before Commit returns, and read
			// once it has.
			var held *pgx.Conn
			var opened backendState
			gate.Arm(func(conn *pgx.Conn) {
				held, opened = conn, readBackend(database, conn.PgConn().PID())
				if frozen {
					link.Freeze()
				}
				cancel()
			})
			committed := make(chan error, 1)
			done = make(chan struct{})
			go func() {
				defer close(done)
				// As a route ends its transaction and its ledger once it has committed through it.
				defer func() { _ = tx.Rollback(ctx) }()
				defer ledger.Discard()
				committed <- ledger.Commit(ctx)
			}()
			// Before the pools close (cleanups run last registered first): the restore lets a
			// rollback still waiting at the freeze reach the database, so a Commit that never
			// returned returns.
			testcleanup.Add(t, func() {
				link.Restore()
				testwait.Receive(t, "the commit's goroutine to return once the link was restored", done)
			})

			err = testwait.Receive(t, "the ledger's commit to return once its caller's context ended at its rollback", committed)
			if held == nil {
				t.Fatalf("the commit returned %v with no rollback started", err)
			}
			if opened.err != nil || !opened.there || opened.state != "idle in transaction" || !opened.xid {
				t.Fatalf("at its rollback the transaction's backend read %+v; want it idle in transaction, with a transaction id", opened)
			}
			if err != error(refused) {
				t.Fatalf("commit returned %v, want the callback's typed error unchanged", err)
			}
			if !slices.Equal(ran, []int{1}) {
				t.Fatalf("callbacks that ran: %v, want only the one before the refusal", ran)
			}
			rolledBack := testwait.Receive(t, "the ledger's rollback to end", gate.RolledBack())
			if !errors.Is(rolledBack, context.Canceled) || !pgconn.SafeToRetry(rolledBack) {
				t.Fatalf("the ledger's rollback ended with %v; want the caller's cancellation, before any of it was sent", rolledBack)
			}
			if !held.IsClosed() {
				t.Fatal("the connection whose rollback met the caller's cancellation is still open")
			}
			testwait.Until(t, "the pool to destroy the connection whose rollback met the cancellation", func() (string, bool) {
				stat := through.Pool.Stat()
				return fmt.Sprintf("%d connections, %d idle, %d acquired", stat.TotalConns(), stat.IdleConns(), stat.AcquiredConns()), stat.TotalConns() == 0
			})
			if !frozen {
				pid := held.PgConn().PID()
				testwait.Until(t, "the backend that held the transaction to end", func() (backendState, bool) {
					backend := readBackend(database, pid)
					return backend, backend.err == nil && !backend.there
				})
			}
			if got := probedSteps(t, service); len(got) != 0 {
				t.Fatalf("a rolled-back write phase left rows %v", got)
			}
		})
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
// takes no *testing.T, since it also runs on the goroutine of a rollback a storetest.RollbackGate
// holds.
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
