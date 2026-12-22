package main

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The forcing of control 1756, which only a test overlay adds: setTakeoverFaults
// (role_takeover_faults_test.go) passes each row's seam set through forced1756.
//
// It acts in one row alone, forced1756Test: "withdrawn at 56 minutes" of
// TestAPublishForwardStoredPastItsFenceIsAnsweredByWhatItsWithdrawalFinds. There it uses two seams
// the listener already has, and changes no listener code:
//
//   - skipClaimHandover, which runTakenRoleDrain reads first, before it takes the role's guard:
//     the handover that B's claim starts waits there until the late forward's withdrawal begins,
//     or for forced1756Hold, whichever comes first. Then it goes on as it would, and skips nothing.
//   - beforeWithdraw, which withdrawLateForward calls before it reads the role's claim and
//     publishes the withdrawal mark: the withdrawal first lets the held handover go, then waits
//     until no handover of the role is under way (roleKeepGuards.idle, which rig.idle polls), and
//     then calls the row's own beforeWithdraw.
//
// So a handover that is still held when the forward is stored makes its pass after that store and
// before the mark: the pass copies the forward to the kept lane first, the mark meets that copy as
// a duplicate, and the send is answered 200. A row that waits for the handover to end before it
// releases the forward (rig.idle) waits out forced1756Hold: the pass then runs before the forward
// is stored, finds nothing to copy, and the mark is stored first.
//
// It prints "FORCED 1756" once, when the hold catches the claim's handover.
const (
	forced1756Test = "TestAPublishForwardStoredPastItsFenceIsAnsweredByWhatItsWithdrawalFinds/withdrawn_at_56_minutes"
	forced1756Role = "publate"
	// forced1756Hold is the longest the claim's handover is held. A row that releases the forward
	// at once reaches its withdrawal in well under a second; rig.idle gives the handover a minute
	// (listenerWaitBound).
	forced1756Hold = 20 * time.Second
	// forced1756Wait bounds each wait of the forcing for a handover to end.
	forced1756Wait = time.Minute
)

func forced1756(t testing.TB, cfg listenerDeliveryHandlerConfig, faults takeoverFaultSet) takeoverFaultSet {
	t.Helper()
	if t.Name() != forced1756Test {
		return faults
	}
	// A's claim (rig.claim through away) started a handover of the role. It is waited out before
	// the seams stand, so the hold catches the handover of B's claim and no other.
	if !forced1756Idle(cfg) {
		t.Fatalf("forced 1756: a handover of role %s was still under way %s after the row set its seams", forced1756Role, forced1756Wait)
	}
	var engaged atomic.Bool
	var begin sync.Once
	withdrawal := make(chan struct{})
	skip := faults.skipClaimHandover
	faults.skipClaimHandover = func(role string) bool {
		if role == forced1756Role && engaged.CompareAndSwap(false, true) {
			fmt.Println("FORCED 1756")
			select {
			case <-withdrawal:
			case <-time.After(forced1756Hold):
			}
		}
		return skip != nil && skip(role)
	}
	before := faults.beforeWithdraw
	faults.beforeWithdraw = func(role string, seq uint64) {
		if role == forced1756Role {
			begin.Do(func() { close(withdrawal) })
			if !forced1756Idle(cfg) {
				fmt.Printf("forced 1756: a handover of role %s was still under way %s after the withdrawal began\n", role, forced1756Wait)
			}
		}
		if before != nil {
			before(role, seq)
		}
	}
	return faults
}

// forced1756Idle polls, for at most forced1756Wait, until no handover of forced1756Role is under
// way on cfg's listener, and reports whether none is.
func forced1756Idle(cfg listenerDeliveryHandlerConfig) bool {
	deadline := time.Now().Add(forced1756Wait)
	for !cfg.roleKeepDrains.idle(forced1756Role) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}
