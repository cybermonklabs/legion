package store_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestATimedOutHealthRoundTripLeavesTheNextProbeAFreeSlot(t *testing.T) {
	// Not parallel: each held round trip must fail at its short wall-clock bound, and the
	// following probes must answer within one second while the failed connection stays held.
	const bound = 250 * time.Millisecond
	for _, probe := range []struct {
		name string
		call func(context.Context, *store.Pool) error
	}{
		{"PingHealthWithin", func(ctx context.Context, pool *store.Pool) error {
			return pool.PingHealthWithin(ctx, bound)
		}},
		{"HealthyWithin", func(ctx context.Context, pool *store.Pool) error {
			_, err := pool.HealthyWithin(ctx, bound)
			return err
		}},
		{"HealthyOn", func(ctx context.Context, pool *store.Pool) error {
			ctx, cancel := context.WithTimeout(ctx, bound)
			defer cancel()
			_, err := pool.HealthyOn(ctx, clock.Real())
			return err
		}},
	} {
		t.Run(probe.name, func(t *testing.T) {
			gate := storetest.NewStatementGate()
			database, link := storetest.LinkedStore(t, store.OpenTestStore(t), gate)
			ctx := context.Background()
			want, err := database.Pool.HealthyWithin(ctx, time.Second)
			if err != nil {
				t.Fatalf("warm the health connection: %v", err)
			}
			var held *pgx.Conn
			gate.Arm(func(pgx.TraceQueryStartData) bool { return true }, func(_ context.Context, conn *pgx.Conn) {
				held = conn
				t.Cleanup(link.Hold(t, conn))
			})
			started := time.Now()
			err = probe.call(ctx, database.Pool)
			elapsed := time.Since(started)
			if !errors.Is(err, context.DeadlineExceeded) || elapsed < bound || elapsed >= time.Second {
				t.Fatalf("held health probe answered %v after %s; want deadline exceeded at %s and before 1s", err, elapsed, bound)
			}
			if held == nil {
				t.Fatal("the failed probe did not reach the warm health connection")
			}

			if err := database.Pool.PingHealthWithin(ctx, time.Second); err != nil {
				t.Errorf("next PingHealthWithin while the timed-out connection is held: %v; want success", err)
			}
			if got, err := database.Pool.HealthyWithin(ctx, time.Second); err != nil || got != want {
				t.Errorf("HealthyWithin while the timed-out connection is held = %d, %v; want %d, nil", got, err, want)
			}
			readCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			if got, err := database.Pool.HealthyOn(readCtx, clock.Real()); err != nil || got != want {
				t.Errorf("HealthyOn while the timed-out connection is held = %d, %v; want %d, nil", got, err, want)
			}
		})
	}

	t.Run("a stale idle connection", func(t *testing.T) {
		gate := storetest.NewStatementGate()
		database, _ := storetest.LinkedStore(t, store.OpenTestStore(t), gate)
		var stale *pgx.Conn
		gate.Arm(func(pgx.TraceQueryStartData) bool { return true }, func(_ context.Context, conn *pgx.Conn) { stale = conn })
		if err := database.Pool.PingHealthWithin(context.Background(), time.Second); err != nil {
			t.Fatalf("warm the health connection: %v", err)
		}
		if err := stale.PgConn().Conn().Close(); err != nil {
			t.Fatalf("drop the idle health socket: %v", err)
		}
		if err := database.Pool.PingHealthWithin(context.Background(), time.Second); err != nil {
			t.Fatalf("probe over a stale idle connection: %v; want one retry within the same bound", err)
		}
	})

	t.Run("Close while a failed statement is returning", func(t *testing.T) {
		gate := &healthProbeCompletionGate{
			StatementGate: storetest.NewStatementGate(),
			ended:         make(chan struct{}),
			resume:        make(chan struct{}),
		}
		var healthCloses atomic.Int64
		base := storetest.Reopened(t, store.OpenTestStore(t), func(config *pgxpool.Config) {
			config.BeforeClose = func(conn *pgx.Conn) {
				if conn.Config().RuntimeParams["application_name"] == "dispatch-health" {
					healthCloses.Add(1)
				}
			}
		})
		database, link := storetest.LinkedStore(t, base, gate)
		if err := database.Pool.PingHealthWithin(context.Background(), time.Second); err != nil {
			t.Fatalf("warm the health connection: %v", err)
		}
		failed := make(chan *pgx.Conn, 1)
		var resume sync.Once
		continueProbe := func() { resume.Do(func() { close(gate.resume) }) }
		t.Cleanup(continueProbe)
		gate.Arm(func(pgx.TraceQueryStartData) bool { return true }, func(_ context.Context, conn *pgx.Conn) {
			t.Cleanup(link.Hold(t, conn))
			failed <- conn
		})
		answered := make(chan error, 1)
		go func() { answered <- database.Pool.PingHealthWithin(context.Background(), bound) }()
		held := testwait.Receive(t, "the failed statement's health connection", failed)
		testwait.Receive(t, "the failed statement to pause before returning its health connection", gate.ended)
		closed := make(chan struct{})
		go func() {
			database.Pool.Close()
			close(closed)
		}()
		testwait.Until(t, "Close to refuse new health probes", func() (error, bool) {
			err := database.Pool.PingHealthWithin(context.Background(), bound)
			return err, errors.Is(err, store.ErrPoolClosed)
		})
		continueProbe()
		if err := testwait.Receive(t, "the failed probe to return during Close", answered); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("health probe during Close: %v; want deadline exceeded", err)
		}
		testwait.Receive(t, "Close to return once the failed health connection's cleanup has finished", closed)
		select {
		case <-held.PgConn().CleanupDone():
		default:
			t.Fatal("Close returned before the failed health connection's cleanup finished")
		}
		if got := healthCloses.Load(); got != 1 {
			t.Fatalf("health BeforeClose calls = %d; want exactly one for the failed connection", got)
		}
	})
}

// healthProbeCompletionGate holds a failed statement after pgx has ended its round trip but
// before the pool can return its connection, so Close can race with cleanup registration.
type healthProbeCompletionGate struct {
	*storetest.StatementGate
	ended, resume chan struct{}
	once          sync.Once
}

func (g *healthProbeCompletionGate) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	g.StatementGate.TraceQueryEnd(ctx, conn, data)
	if data.Err != nil {
		g.once.Do(func() {
			close(g.ended)
			<-g.resume
		})
	}
}
