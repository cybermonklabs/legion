//go:build natslive

package fenceproof_test

import "testing"

// Both arms recover after a holder pauses with unacknowledged deliveries and contenders crash
// at every acquisition boundary. Each stale operation reaches its production store writer:
// copy, authority, retirement request, state batch and acknowledgement above the checkpoint. A
// refused authority record or retirement request stops its owner.
func TestAPausedOldHolderIsRefusedEveryWrite(t *testing.T) {
	for _, arm := range []string{"scan", "router"} {
		t.Run(arm, func(t *testing.T) {
			t.Run("retirement request", func(t *testing.T) {
				newWorld(t, arm, false).proveStaleRetirement(false)
			})
			t.Run("authority pass", func(t *testing.T) {
				newWorld(t, arm, false).proveStaleAuthority(false)
			})
			t.Run("copy state and acknowledgements", func(t *testing.T) {
				newWorld(t, arm, false).provePausedHolder(false)
			})
		})
	}
}

// Move the notifications, mailbox and state stream leaders between the same acquisition and
// stale-write boundaries; a refusal must survive the change in the replica judging it.
func TestTheProofHoldsWhileTheStreamLeaderMoves(t *testing.T) {
	for _, arm := range []string{"scan", "router"} {
		t.Run(arm, func(t *testing.T) {
			t.Run("retirement request", func(t *testing.T) {
				newWorld(t, arm, false).proveStaleRetirement(true)
			})
			t.Run("authority pass", func(t *testing.T) {
				newWorld(t, arm, false).proveStaleAuthority(true)
			})
			t.Run("copy state and acknowledgements", func(t *testing.T) {
				newWorld(t, arm, false).provePausedHolder(true)
			})
		})
	}
}

// Stream age removes the copy fence. The first guarded control write it refuses, an authority
// record, stops its owner, which then writes no retirement request. The stream's age then goes
// back to an hour, and a takeover installs a new fence, after which guarded writes store and the
// real arm resumes delivery.
func TestAnExpiredCopyFenceRefusesTheWritesItGuardsUntilANewFence(t *testing.T) {
	for _, arm := range []string{"scan", "router"} {
		t.Run(arm, func(t *testing.T) {
			w := newWorld(t, arm, true)
			w.proveExpiredFence()
		})
	}
}

// Withhold the commit after the first state message was staged, then close the writer's
// connection. The writer, whose read of its owner key fails on the closed connection, answers the
// batch unavailable and keeps its term. Neither that message nor its checkpoint may become visible
// to the next owner.
func TestAnAbandonedStateBatchCommitsNothing(t *testing.T) {
	for _, arm := range []string{"scan", "router"} {
		t.Run(arm, func(t *testing.T) {
			w := newWorld(t, arm, false)
			w.proveAbandonedBatch()
		})
	}
}

// Each real arm stores changed context state together with its checkpoint at the first and
// second one-second boundaries on a controlled clock, never at the preceding copy step.
func TestEachArmWritesItsStateBatchAndCheckpointEverySecond(t *testing.T) {
	for _, arm := range []string{"scan", "router"} {
		t.Run(arm, func(t *testing.T) {
			w := newWorld(t, arm, false)
			w.proveCheckpointInterval()
		})
	}
}
