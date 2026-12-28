package mergewindow_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/jackc/pgx/v5/pgxpool"
)

type countedWindowLeases struct {
	duty.Leases
	calls atomic.Int32
}

func (l *countedWindowLeases) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	l.calls.Add(1)
	return l.Leases.Acquire(ctx)
}

func TestWindowAndBotShareOneLeaseReservation(t *testing.T) {
	database := storetest.Open(t).Pool
	leases := &countedWindowLeases{Leases: database}
	evaluator := &mergewindow.Evaluator{}
	gate, ok := any(evaluator).(interface {
		WindowPass(context.Context, duty.Leases, func(context.Context)) bool
		LeasedPass(context.Context, duty.Leases, func(context.Context) error) (bool, error)
	})
	if !ok {
		t.Fatal("window and landing passes cannot share the reservation")
	}
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan bool, 1)
	go func() {
		done <- gate.WindowPass(t.Context(), leases, func(context.Context) { close(started); <-release })
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("window lease barrier not reached")
	}
	landingRan, err := gate.LeasedPass(t.Context(), leases, func(context.Context) error { t.Error("landing ran during window pass"); return nil })
	if err != nil || landingRan || leases.calls.Load() != 1 {
		close(release)
		t.Fatalf("concurrent landing pass acquired the shared reservation: ran=%t err=%v acquisitions=%d", landingRan, err, leases.calls.Load())
	}
	close(release)
	select {
	case ran := <-done:
		if !ran {
			t.Fatal("window pass did not run")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("window lease was not released")
	}
	landingRan, err = gate.LeasedPass(t.Context(), leases, func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > time.Minute {
			t.Error("landing pass has no one-minute bound")
		}
		return nil
	})
	if err != nil || !landingRan || leases.calls.Load() != 2 {
		t.Fatalf("landing pass did not acquire after window release: ran=%t err=%v acquisitions=%d", landingRan, err, leases.calls.Load())
	}
}
