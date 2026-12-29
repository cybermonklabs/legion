package outbox

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

func TestAForwardTheStreamDoesNotAcknowledgeDoesNotDelayAnotherIssuesEvents(t *testing.T) {
	t.Parallel()
	const (
		stalledRole, stalledHolder = "stalled-reviewer", "ses_never_acknowledged"
		liveRole, liveHolder       = "live-reviewer", "ses_acknowledged"
	)
	ack := clocktest.New(time.Time{})
	rig := newRoleRigWithAckClock(t, ack)
	rig.claim(t, stalledRole, stalledHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.claim(t, liveRole, liveHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.narrowAgentCapture(t, liveHolder)
	stalled := rig.receiver(t, stalledHolder)
	live := rig.receiver(t, liveHolder)

	deps := rig.deps()
	deps.Listen = rig.database.Pool.Listener
	stop := runDeps(t, deps)
	defer stop()

	held := rig.routedEvent(t, "T-1", stalledRole, model.Actor{Kind: "user", ID: "alice"})
	testwait.Receive(t, "the stalled holder's forward", stalled.arrived)

	ack.AwaitArmedAt(t, "the stalled forward waiting for the stream's acknowledgement", ack.Now().Add(roleForwardAckTimeout))
	rig.routedEvent(t, "T-2", liveRole, model.Actor{Kind: "user", ID: "alice"})
	testwait.Receive(t, "T-2's forward while the stalled forward still waits for its acknowledgement", live.arrived)
	if settled, state := settledState(t, rig.database, held.ID); settled {
		t.Fatalf("the stalled holder's event %d had been settled when T-2's forward arrived (%s), so "+
			"T-2 followed that send rather than going out beside it: the acknowledgement wait "+
			"should still have been running", held.ID, state)
	}
}
