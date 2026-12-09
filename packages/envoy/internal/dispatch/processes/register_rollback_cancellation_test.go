package processes

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestRegistersWaitEndsWithItsContextAtARefusedAdmissionsRollback ends Register's context at the
// entry of the rollback of an admission a live peer refused (tryRegister), before pgx sends it
// (storetest.StatementGate), with the admission's transaction open and holding the registry's
// lock. Register opens the registry's pool from the configuration of the pool it is handed, so the
// row hands it a store whose connections the link carries (storetest.LinkedStore), and runs with
// the link frozen at the rollback, as a database that stops answering while a deploy stops the
// process, and with it carrying bytes. Register's wait runs on a fake clock the test never moves
// (Instance.Clock), so only its context's end can end it, and cmd/dispatch reads a Register that
// answers that context's cancellation as a clean stop. A rollback on a context the stop cannot end
// waits at the freeze until the test ends, so the frozen row fails at the shared wait for Register,
// and the carrying row fails on how the rollback ended: the database answers it, where the
// cancellation must end it unsent. Its row is its own rather than storetest.CancelAtRollback's: a
// refused admission has written nothing, so what it holds at its rollback is the registry's lock,
// not a transaction id, and what Register answers is its context's end, not the refusal.
func TestRegistersWaitEndsWithItsContextAtARefusedAdmissionsRollback(t *testing.T) {
	t.Parallel()
	storetest.LinkRows(t, "", func(t *testing.T, frozen bool) {
		database := storetest.Open(t)
		mustRegister(t, database, "c1", "K9")
		gate := storetest.NewStatementGate()
		through, link := storetest.LinkedStore(t, database, gate)
		instance := instanceHolding(t, "c2", "K0", clocktest.New(time.Date(2026, time.December, 9, 9, 0, 0, 0, time.UTC)))
		caller, cancel := context.WithCancel(context.Background())
		defer cancel()
		// Written on Register's goroutine at the rollback, before Register answers, and read once
		// it has.
		var held *pgx.Conn
		var opened storetest.Backend
		var locked bool
		var lockErr error
		gate.Arm(storetest.IsRollback, func(_ context.Context, conn *pgx.Conn) {
			held, opened = conn, storetest.ReadBackend(database, conn.PgConn().PID())
			locked, lockErr = holdsRegistryLock(database, conn.PgConn().PID())
			if frozen {
				link.Freeze()
			}
			cancel()
		})
		answered, done := make(chan registered, 1), make(chan struct{})
		go func() {
			defer close(done)
			registration, err := Register(caller, through.Pool, instance)
			answered <- registered{registration, err}
		}()
		// Before the pools close (cleanups run last registered first): the restore lets a
		// rollback still waiting at the freeze reach the database, so a Register that never
		// answered returns.
		t.Cleanup(func() {
			link.Restore()
			testwait.Receive(t, "Register's goroutine to return once the link was restored", done)
		})

		got := testwait.Receive(t, "Register to answer once its context ended at its refused admission's rollback", answered)
		if got.err == nil {
			// An admission beside the refusing peer, which the row fails below; its registration
			// ends with the row.
			t.Cleanup(func() { _ = got.registration.Deregister(context.Background()) })
		}
		if held == nil {
			t.Fatalf("Register answered %v with no rollback started", got.err)
		}
		if opened.Err != nil || lockErr != nil || !opened.There || opened.State != "idle in transaction" || !locked {
			t.Fatalf("at its rollback the admission's backend read %+v, the registry's lock held %t (%v); want it idle in transaction, holding the registry's lock", opened, locked, lockErr)
		}
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("Register answered %v; want its context's cancellation, which cmd/dispatch reads as a clean stop", got.err)
		}
		storetest.RequireUnsentRollback(t, database, gate, held, "the refused admission's rollback")
	})
}
