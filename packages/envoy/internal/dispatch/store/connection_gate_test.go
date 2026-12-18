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

// DatabaseHeld is true from the hold to the release, and never on a pool with no gate, which is
// production's: the server's listeners redial at once only while it is true.
func TestDatabaseHeldIsTrueFromTheHoldToTheRelease(t *testing.T) {
	if (&Pool{}).DatabaseHeld() {
		t.Fatal("a pool with no gate reads held")
	}
	pool := &Pool{gate: newConnectionGate()}
	if pool.DatabaseHeld() {
		t.Fatal("a pool whose gate was never held reads held")
	}
	if err := pool.HoldConnectionsForTest(); err != nil {
		t.Fatalf("hold: %v", err)
	}
	if !pool.DatabaseHeld() {
		t.Fatal("a held pool reads not held")
	}
	if err := pool.ReleaseConnectionsForTest(); err != nil {
		t.Fatalf("release: %v", err)
	}
	if pool.DatabaseHeld() {
		t.Fatal("a released pool reads held")
	}
}
