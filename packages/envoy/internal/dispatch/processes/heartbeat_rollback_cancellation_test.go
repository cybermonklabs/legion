package processes

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // the beat's statements before its rollback must finish inside heartbeatTimeout, 2 s on the wall clock, for the stop at the rollback to end the beat's context before that bound does, and the parallel tests' load could make them miss it on a correct product. Its two rows run one after the other for the same reason.
func TestDeregisterJoinsAHeartbeatCancelledBeforeRollback(t *testing.T) {
	storetest.LinkRows(t, func(t *testing.T, frozen bool) {
		database := storetest.Open(t)
		gate := storetest.NewStatementGate()
		through, link := storetest.LinkedStore(t, database, gate)
		start := time.Date(2026, time.December, 9, 9, 0, 0, 0, time.UTC)
		fake := clocktest.New(start)
		registration := mustRegisterHolding(t, through, "c1", "K1 K0", fake)
		var peer string
		underRegistryLock(t, database, func(tx pgx.Tx) {
			lapse(t, tx, registration.ID)
			peer = livePeer(t, tx, "K9")
		})
		var atRollback registryRollback
		reached := make(chan struct{})
		gate.Arm(storetest.IsRollback, func(_ context.Context, conn *pgx.Conn) {
			if frozen {
				link.Freeze()
			}
			registration.stop()
			atRollback = readRegistryRollback(database, conn)
			close(reached)
		})
		var done chan struct{}
		t.Cleanup(func() {
			link.Restore()
			if done != nil {
				testwait.Receive(t, "Deregister's goroutine to return once the link was restored", done)
			}
		})

		tick := start.Add(HeartbeatInterval)
		fake.AwaitArmedAt(t, "the heartbeat's first tick", tick)
		fake.Set(tick)
		testwait.Receive(t, "the heartbeat of the lapsed row to reach its rollback", reached)
		atRollback.require(t, "the heartbeat's")
		deregistering := context.Background()
		if frozen {
			ended, end := context.WithCancel(context.Background())
			end()
			deregistering = ended
		}
		deregistered := make(chan error, 1)
		done = make(chan struct{})
		go func() {
			defer close(done)
			deregistered <- registration.Deregister(deregistering)
		}()
		deregisterErr := testwait.Receive(t, "Deregister to join the heartbeat stopped at its rollback, and return", deregistered)
		storetest.RequireUnsentRollback(t, database, gate, atRollback.conn, "the heartbeat's rollback")
		refusal := testwait.Receive(t, "the heartbeat's refusal", registration.Lost())
		if !errors.Is(refusal, ErrKeySetMismatch) || !strings.Contains(refusal.Error(), peer) {
			t.Fatalf("the heartbeat reported %v; want ErrKeySetMismatch naming the peer %s", refusal, peer)
		}
		if frozen {
			if !errors.Is(deregisterErr, context.Canceled) {
				t.Fatalf("Deregister on a context that had ended returned %v; want its statement's failure with that context's error", deregisterErr)
			}
			return
		}
		if deregisterErr != nil {
			t.Fatalf("deregister: %v", deregisterErr)
		}
		if rowExists(t, database, registration.ID) {
			t.Error("the deregistered process's row is still in the registry")
		}
		if messageIDFeatureRow(t, database.Pool, registration.ID) {
			t.Error("the deregistered process's message ID feature row is still there")
		}
	})
}
