package processes

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestDeregisterJoinsAHeartbeatCancelledBeforeRollback ends a heartbeat's lifetime at the entry of
// the rollback of its refused transaction, which holds the registry's lock (Registration.renew),
// before pgx sends it (storetest.StatementGate), by the stop Deregister makes first
// (Registration.stop); Deregister then joins the heartbeat. The row runs with the registration's
// link frozen at the rollback (storetest.LinkedStore), as a database that stops answering while a
// shutdown deregisters, and with it carrying bytes. The heartbeat ticks on a fake clock the test
// moves once (Instance.Clock). A rollback on a context the stop cannot end waits at the freeze
// until the test ends, past the beat's own bound (heartbeatTimeout), so the frozen row fails at the
// shared wait for Deregister, and the carrying row fails on how the rollback ended: the database
// answers it, where the heartbeat's cancellation must end it unsent.
func TestDeregisterJoinsAHeartbeatCancelledBeforeRollback(t *testing.T) {
	t.Parallel()
	for _, frozen := range []bool{true, false} {
		transport := "the database answering"
		if frozen {
			transport = "the link frozen at the rollback"
		}
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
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
			// Written on the heartbeat's goroutine at the rollback, before it stops, and read once
			// reached is closed.
			var held *pgx.Conn
			var opened registryBackend
			reached := make(chan struct{})
			gate.Arm(storetest.IsRollback, func(_ context.Context, conn *pgx.Conn) {
				if frozen {
					link.Freeze()
				}
				// Deregister's first step, before the read below: it ends the heartbeat's context,
				// which the beat's own bound (heartbeatTimeout), on the wall clock, would otherwise
				// end first, with context.DeadlineExceeded, while that read runs. Deregister then
				// waits for the heartbeat to stop.
				registration.stop()
				held, opened = conn, readRegistryBackend(database, conn.PgConn().PID())
				close(reached)
			})
			var done chan struct{}
			// Before the pools close (cleanups run last registered first): the restore lets a
			// rollback still waiting at the freeze reach the database, so a heartbeat that never
			// stopped stops, and a Deregister waiting on it returns.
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
			if opened.err != nil || !opened.there || opened.state != "idle in transaction" || !opened.locked {
				t.Fatalf("at its rollback the heartbeat's backend read %+v; want it idle in transaction, holding the registry's lock", opened)
			}
			// With the link frozen, Deregister's own statement takes a context that has already
			// ended, so what can hold Deregister is its join of the heartbeat alone.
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
			rolledBack := testwait.Receive(t, "the heartbeat's rollback to end", gate.RolledBack())
			if !errors.Is(rolledBack, context.Canceled) || !pgconn.SafeToRetry(rolledBack) {
				t.Fatalf("the heartbeat's rollback ended with %v; want its cancellation, before any of it was sent", rolledBack)
			}
			if !held.IsClosed() {
				t.Fatal("the connection whose rollback met the heartbeat's cancellation is still open")
			}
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
			pid := held.PgConn().PID()
			testwait.Until(t, "the backend that held the heartbeat's transaction and the registry's lock to end", func() (registryBackend, bool) {
				backend := readRegistryBackend(database, pid)
				return backend, backend.err == nil && !backend.there
			})
		})
	}
}

// registryBackend is what pg_stat_activity and pg_locks show of one backend of the test's own
// database: whether it is there, its state, and whether it holds the registry's lock
// (registryLock); err is a read that failed.
type registryBackend struct {
	there  bool
	state  string
	locked bool
	err    error
}

// readRegistryBackend reads backend pid on database's own connection, which no link carries. It
// takes no *testing.T, since it also runs on the goroutine of a rollback a storetest.StatementGate
// holds. A lock on one bigint key shows its high half as classid and its low half as objid, with
// objsubid 1.
func readRegistryBackend(database *store.Store, pid uint32) registryBackend {
	var backend registryBackend
	err := database.Pool.QueryRow(context.Background(), `
		select coalesce(a.state, ''), exists (
			select from pg_locks l
			 where l.pid = a.pid and l.locktype = 'advisory' and l.granted and l.objsubid = 1
			   and l.database = (select oid from pg_database where datname = current_database())
			   and ((l.classid::bigint << 32) | l.objid::bigint) = $2)
		  from pg_stat_activity a
		 where a.pid = $1 and a.datname = current_database()`, int64(pid), registryLock).Scan(&backend.state, &backend.locked)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		backend.err = err
	default:
		backend.there = true
	}
	return backend
}
