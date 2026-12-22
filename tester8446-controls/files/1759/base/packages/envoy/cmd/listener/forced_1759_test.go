package main

// The forcing of INFRA-8446's R1 control for found-rows-md 1759 (#7602), a file the control's
// overlay adds; no tree holds it. It is the same file at the base and at the head.
//
// TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote saves the drain cursor once the
// claim's handover has confirmed the first copy (dispatch_kept_role_test.go, the Eventually over
// ReadKeptRoleCursor), but that handover's walk has a step left: it reads the role's claim again
// and reads the lane on past that copy (walkKeptRole). The forcing holds that step, the first step
// of the role's walk past a confirmed copy, until a copy past the held one is on the lane - the
// copy the outbox keeps for the issue's next event, behind the claim keptUnderAClaim makes under
// that keep - or for forced1759Hold. A walk let go because the copy is there forwards it and moves
// the cursor on. The base saves the cursor while the walk is held, so the cursor it reads after the
// handover is not the one it saved, and it fails at the drain cursor check. The head waits for the
// listener's handover to end (awaitKeptHandoversIdle) before it saves the cursor, so the walk is let
// go at forced1759Hold with nothing past the first copy, drains the lane and ends, and the cursor
// the head saves is the last one any walk writes.
//
// A second hold orders the test's read of the cursor after the walk's write: takenForwards hands
// the test no forward (forced1759.beforeTaken, the one line the overlay changes in
// dispatch_kept_role_test.go, on that line alone so no line of the file moves) from the moment the
// role's first walk for a holder starts until the hold ends, and, where the walk was let go because
// a copy past the held one was on the lane, until that walk has confirmed a copy past it. Without
// it the outbox's own forward of the second copy could reach the test, and the test read the
// cursor, before the walk let go had written it.
//
// The guard line "FORCED 1759" is printed once, as the hold begins.

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// forced1759Role is the role TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote keeps
// copies for; no other test's walk is held.
const forced1759Role = "kept-past-the-drains-cursor"

// forced1759Hold is the longest the walk is held, and the longest beforeTaken waits for each of its
// two ends. It is well inside the walk's own window (roleKeepDrainWindow, 60 s) and inside the
// minute the head's wait for the handover gives up after (testwait.Eventually).
const forced1759Hold = 15 * time.Second

var forced1759 = &forcedHeldWalk{
	role:     forced1759Role,
	hold:     forced1759Hold,
	released: make(chan struct{}),
	done:     make(chan struct{}),
}

func init() { forcedKeptWalkStep = forced1759.step }

type forcedHeldWalk struct {
	role string
	hold time.Duration
	// armed: a walk of role for a holder has begun, so a forward the test is handed from now on
	// waits for the hold (beforeTaken).
	armed atomic.Bool
	// engaged: the hold has begun, at heldAt, the copy the walk had just confirmed.
	engaged atomic.Bool
	heldAt  atomic.Uint64
	// past: the walk was let go because a copy past heldAt was on the lane; set before released
	// is closed.
	past     atomic.Bool
	released chan struct{}
	// done is closed at the first step of a walk of role past a copy beyond heldAt, after a hold
	// let go because of such a copy: the walk has written the cursor past the one the test saved.
	done     chan struct{}
	doneOnce sync.Once
}

// step is forcedKeptWalkStep.
func (f *forcedHeldWalk) step(ctx context.Context, client *bus.Client, role, _ string, kept uint64) {
	if role != f.role {
		return
	}
	f.armed.Store(true)
	if kept == 0 {
		return
	}
	if !f.engaged.CompareAndSwap(false, true) {
		if f.past.Load() && kept > f.heldAt.Load() {
			f.doneOnce.Do(func() {
				fmt.Printf("forced 1759: the walk let go confirmed copy %d past the held copy %d; the forwards held for the test go on\n", kept, f.heldAt.Load())
				close(f.done)
			})
		}
		return
	}
	f.heldAt.Store(kept)
	defer close(f.released)
	fmt.Println("FORCED 1759")
	deadline := time.Now().Add(f.hold)
	for time.Now().Before(deadline) {
		last, err := client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
		if err == nil && last.Sequence > kept {
			f.past.Store(true)
			fmt.Printf("forced 1759: the walk held past copy %d goes on: copy %d is on the lane\n", kept, last.Sequence)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	fmt.Printf("forced 1759: the walk held past copy %d goes on after %s with no copy past it on the lane\n", kept, f.hold)
}

// beforeTaken holds a forward takenForwards is about to hand the test, as the file's doc says.
func (f *forcedHeldWalk) beforeTaken() {
	if !f.armed.Load() {
		return
	}
	bound := time.NewTimer(2 * f.hold)
	defer bound.Stop()
	select {
	case <-f.released:
	case <-bound.C:
		fmt.Printf("forced 1759: no hold ended within %s; the forward goes to the test\n", 2*f.hold)
		return
	}
	if !f.past.Load() {
		return
	}
	select {
	case <-f.done:
	case <-bound.C:
		fmt.Printf("forced 1759: the walk let go confirmed no copy past the held one within %s; the forward goes to the test\n", 2*f.hold)
	}
}
