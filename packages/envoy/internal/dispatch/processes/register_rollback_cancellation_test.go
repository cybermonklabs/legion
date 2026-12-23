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

func TestRegistersWaitEndsWithItsContextAtARefusedAdmissionsRollback(t *testing.T) {
	t.Parallel()
	storetest.LinkRows(t, func(t *testing.T, frozen bool) {
		t.Parallel()
		database := storetest.Open(t)
		mustRegister(t, database, "c1", "K9")
		gate := storetest.NewStatementGate()
		through, link := storetest.LinkedStore(t, database, gate)
		instance := instanceHolding(t, "c2", "K0", clocktest.New(time.Date(2026, time.December, 9, 9, 0, 0, 0, time.UTC)))
		caller, cancel := context.WithCancel(context.Background())
		defer cancel()
		var atRollback registryRollback
		gate.Arm(storetest.IsRollback, func(_ context.Context, conn *pgx.Conn) {
			atRollback = readRegistryRollback(database, conn)
			if frozen {
				link.Freeze()
			}
			cancel()
		})
		answered, done := make(chan registered, 1), make(chan struct{})
		go func() {
			defer close(done)
			registration, err := Register(caller, through.Pool, instance, nil)
			answered <- registered{registration, err}
		}()
		t.Cleanup(func() {
			link.Restore()
			testwait.Receive(t, "Register's goroutine to return once the link was restored", done)
		})

		got := testwait.Receive(t, "Register to answer once its context ended at its refused admission's rollback", answered)
		if got.err == nil {
			t.Cleanup(func() { _ = got.registration.Deregister(context.Background()) })
		}
		if atRollback.conn == nil {
			t.Fatalf("Register answered %v with no rollback started", got.err)
		}
		atRollback.require(t, "the admission's")
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("Register answered %v; want its context's cancellation, which cmd/dispatch reads as a clean stop", got.err)
		}
		storetest.RequireUnsentRollback(t, database, gate, atRollback.conn, "the refused admission's rollback")
	})
}
