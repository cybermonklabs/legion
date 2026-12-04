//go:build testhooks

package testgate

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The reset hook closes the gate and resets only once no pass is inside it, so Close waits for
// every open entry and names it meanwhile (WaitingOn), and a pass that comes while the gate is
// closed waits at it until Open. A pass inside the gate that enters it again, under a second
// lease or through another gated function, goes in at once, or Close and the pass would wait on
// each other until Close's bound. At that bound Close names what kept the gate from closing and
// leaves the gate open, so a reset that fails leaves no pass held. Every in-process server of a
// test binary shares this one gate, and each server's reset closes it, so the gate opens only
// once each Close has had its Open.
func TestTheGateWaitsForOpenEntriesAndNamesThemAtItsBound(t *testing.T) {
	// Not parallel: it closes the process's one gate, at which every gated pass of the binary waits.
	ctx := testwait.Context(t)

	t.Run("Close waits for an open entry and WaitingOn names it meanwhile", func(t *testing.T) {
		defer requireOpenAndEmpty(t)
		_, leave := Enter(ctx, "running pass")
		closed := closeInBackground(ctx)
		waitingOn(t, "running pass")
		select {
		case err := <-closed:
			t.Fatalf("Close returned %v while an entry was open", err)
		default:
		}
		leave()
		if err := testwait.Receive(t, "Close to return once the entry left", closed); err != nil {
			t.Fatalf("Close once the entry left: %v", err)
		}
		if got := WaitingOn(); got != nil {
			t.Errorf("WaitingOn once Close returned = %q, want nothing", got)
		}
		Open()
	})

	t.Run("an Enter after Close waits until Open", func(t *testing.T) {
		defer requireOpenAndEmpty(t)
		if err := Close(ctx); err != nil {
			t.Fatalf("Close with no entry open: %v", err)
		}
		entered := enterInBackground(ctx, "late pass")
		held(t, "late pass")
		select {
		case <-entered:
			t.Fatal("an Enter after Close went in before Open")
		default:
		}
		Open()
		leave := testwait.Receive(t, "the Enter held at the gate to go in after Open", entered)
		leave()
	})

	t.Run("a nested Enter passes while the gate is closing and once it is closed", func(t *testing.T) {
		defer requireOpenAndEmpty(t)
		inside, leave := Enter(ctx, "outer pass")
		closed := closeInBackground(ctx)
		waitingOn(t, "outer pass")
		var leaveNested func()
		testwait.Returns(t, "a nested Enter while the gate is closing", func() {
			_, leaveNested = Enter(inside, "nested pass")
		})
		if got, want := WaitingOn(), []string{"nested pass", "outer pass"}; !slices.Equal(got, want) {
			t.Errorf("WaitingOn with a nested entry open = %q, want %q: Close waits for the nested entry too", got, want)
		}
		leaveNested()
		leave()
		if err := testwait.Receive(t, "Close to return once both entries left", closed); err != nil {
			t.Fatalf("Close once both entries left: %v", err)
		}
		testwait.Returns(t, "a nested Enter while the gate is closed", func() {
			_, leaveNested = Enter(inside, "nested pass")
		})
		leaveNested()
		Open()
	})

	t.Run("at its bound Close names the open entries and the held ones and leaves the gate open", func(t *testing.T) {
		defer requireOpenAndEmpty(t)
		_, leaveFirst := Enter(ctx, "first held pass")
		_, leaveSecond := Enter(ctx, "second held pass")
		bound, reachBound := context.WithCancel(ctx)
		defer reachBound()
		closed := closeInBackground(bound)
		waitingOn(t, "first held pass", "second held pass")
		entered := enterInBackground(ctx, "pass held at the gate")
		held(t, "pass held at the gate")
		reachBound()
		err := testwait.Receive(t, "Close to return at its bound", closed)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Close at its bound = %v, want an error wrapping %v", err, context.Canceled)
		}
		for _, label := range []string{`"first held pass", "second held pass"`, `held at the gate: "pass held at the gate"`} {
			if !strings.Contains(err.Error(), label) {
				t.Errorf("Close at its bound = %q, want it to name %s", err, label)
			}
		}
		leave := testwait.Receive(t, "the Enter held at the gate to go in once Close undid its close", entered)
		leave()
		testwait.Returns(t, "an Enter after Close's bound", func() {
			_, leave = Enter(ctx, "pass after the bound")
		})
		leave()
		leaveFirst()
		leaveSecond()
	})

	t.Run("with two closers the gate opens only at the second Open", func(t *testing.T) {
		defer requireOpenAndEmpty(t)
		for closer := 1; closer <= 2; closer++ {
			if err := Close(ctx); err != nil {
				t.Fatalf("Close %d with no entry open: %v", closer, err)
			}
		}
		entered := enterInBackground(ctx, "pass between the opens")
		held(t, "pass between the opens")
		Open()
		if closers := closersStanding(); closers != 1 {
			t.Fatalf("closers standing after the first of two Opens = %d, want 1: the gate opened under the other closer", closers)
		}
		select {
		case <-entered:
			t.Fatal("an Enter went in after the first of two Opens")
		default:
		}
		Open()
		leave := testwait.Receive(t, "the Enter held at the gate to go in after the second Open", entered)
		leave()
	})
}

// closeInBackground runs Close(ctx) on a goroutine of its own and answers what it returns.
func closeInBackground(ctx context.Context) <-chan error {
	closed := make(chan error, 1)
	go func() { closed <- Close(ctx) }()
	return closed
}

// enterInBackground runs Enter(ctx, label) on a goroutine of its own and answers its leave once it
// has gone in.
func enterInBackground(ctx context.Context, label string) <-chan func() {
	entered := make(chan func(), 1)
	go func() {
		_, leave := Enter(ctx, label)
		entered <- leave
	}()
	return entered
}

// waitingOn waits until a running Close waits for exactly the entries labelled want.
func waitingOn(t *testing.T, want ...string) {
	t.Helper()
	testwait.Until(t, "Close to wait for "+strings.Join(want, ", "), func() ([]string, bool) {
		got := WaitingOn()
		return got, slices.Equal(got, want)
	})
}

// held waits until the closed gate holds exactly the Enter calls labelled want.
func held(t *testing.T, want ...string) {
	t.Helper()
	testwait.Until(t, "the gate to hold "+strings.Join(want, ", "), func() ([]string, bool) {
		got := Waiters()
		return got, slices.Equal(got, want)
	})
}

// closersStanding is how many Close calls stand: the gate is closed while it is above 0.
func closersStanding() int {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	return gate.closers
}

// requireOpenAndEmpty fails t unless a row left the gate as it found it: open, with no entry open
// and none held, so the next row starts from there.
func requireOpenAndEmpty(t *testing.T) {
	t.Helper()
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.closers != 0 || gate.closing != 0 || len(gate.open) != 0 || len(gate.waiting) != 0 {
		t.Errorf("the row left the gate with %d closers, %d closes waiting, entries %v open and %v held; want it open and empty",
			gate.closers, gate.closing, gate.open, gate.waiting)
	}
}
