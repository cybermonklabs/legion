package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestConnectionGateHoldsDialsUntilItsRelease(t *testing.T) {
	gate := newConnectionGate()
	if err := gate.wait(t.Context()); err != nil {
		t.Fatalf("an open gate: %v", err)
	}
	gate.hold()
	waited := make(chan error, 1)
	go func() { waited <- gate.wait(context.Background()) }()
	select {
	case err := <-waited:
		t.Fatalf("a dial went through a held gate: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	gate.release()
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("the released dial: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a dial still waited after the release")
	}
}

func TestConnectionGateEndsAWaitAtItsDialsContext(t *testing.T) {
	gate := newConnectionGate()
	gate.hold()
	defer gate.release()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := gate.wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a held dial at its deadline: %v, want context.DeadlineExceeded", err)
	}
}

func TestAPoolWithNoGateRefusesTheHold(t *testing.T) {
	pool := &Pool{}
	if err := pool.HoldConnectionsForTest(); !errors.Is(err, ErrNoConnectionGate) {
		t.Fatalf("hold: %v, want ErrNoConnectionGate", err)
	}
	if err := pool.ReleaseConnectionsForTest(); !errors.Is(err, ErrNoConnectionGate) {
		t.Fatalf("release: %v, want ErrNoConnectionGate", err)
	}
}
