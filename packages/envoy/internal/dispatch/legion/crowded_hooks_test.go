//go:build testhooks

package legion

import (
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAReplacedConnectionKeepsTheCountsAndTheCallOfTheSubscriptionItBindsAgain(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	var takeOvers atomic.Int32
	var calls *atomic.Int32
	rig.startWith(func(in *Intake) {
		calls = queuedCalls(in)
		in.takeOverHook = func(body func()) {
			takeOvers.Add(1)
			body()
		}
	})
	named := oweTheReadForRetry(t, rig)

	linux := newFakeDaemon(t, daemonState("LINUX", 30, planning("LINUX")))
	linux.holds(t)
	seedLegionProject(t, rig.database, "LINUX", linux.URL)
	rig.publish("LINUX", change(11, "LINUX-1", moved("phase", "implementing")))
	linux.awaitServed(t, "LINUX's first message to make the starting read", 1)
	for seq := 12; seq < 12+stateMaxWaiting-1; seq++ {
		rig.publish("LINUX", change(seq, "LINUX-1", moved("phase", "implementing")))
	}
	letFirst, letSecond := holdTwoMessages(t, rig)
	awaitWaiting(t, rig, "LINUX", stateMaxWaiting)
	letFirst()
	testwait.Until(t, "INFRA's first message to queue the call for INFRA's owed read", func() (int32, bool) {
		queued := calls.Load()
		return queued, queued >= 1
	})

	replaced := rig.client.Connection()
	replaced.Close()
	testwait.Until(t, "the intake's client to bind its subscription again on a new connection, at the same deliver subject", func() (string, bool) {
		info := rig.consumerInfo()
		bound := rig.client.Connection() != replaced && rig.client.SubOKForTest() && rig.client.SubSubjectForTest() == rig.subject &&
			info.PushBound && info.Config.DeliverSubject == rig.subject
		return fmt.Sprintf("the client's subscription delivers on %q (ok %t), the durable is bound %t to %q, want %q",
			rig.client.SubSubjectForTest(), rig.client.SubOKForTest(), info.PushBound, info.Config.DeliverSubject, rig.subject), bound
	})
	if err := rig.client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the intake's new connection: %v", err)
	}
	if taken := takeOvers.Load(); taken != 1 {
		t.Fatalf("control: the intake was taken over %d times, want its first take-over alone: the connection replaced is no take-over", taken)
	}

	rig.publish("LINUX", change(31, "LINUX-1", moved("phase", "testing")))
	past := rig.lastStreamSeq()
	rig.publish("LINUX", change(32, "LINUX-1", moved("phase", "merging")))
	rig.publish("LINUX", change(33, "LINUX-1", moved("phase", "reviewing")))
	keyedThrough(t, rig, "QUIET")
	if waiting := rig.waitingOn("LINUX"); waiting != stateMaxWaiting {
		t.Fatalf("%d of LINUX's messages wait on its runner once 31 to 33 are keyed, want %d: the subscription bound again on the new connection counted the messages keyed before it in none, so its 17th went on the runner",
			waiting, stateMaxWaiting)
	}
	holds := testwait.Until(t, "LINUX's message past the cap to go back to the stream holding the gap read", func() ([]map[string]any, bool) {
		holds := rig.logRecords(heldLine)
		return holds, len(holds) >= 1
	})
	if len(holds) != 1 || holds[0]["project"] != "LINUX" || holds[0]["streamSeq"] != float64(past) || holds[0]["seq"] != float64(31) ||
		holds[0]["reason"] != ReadReasonGap || holds[0]["handBack"] != float64(1) {
		t.Errorf("the messages sent back = %v, want one: LINUX's 17th message, 31 at stream sequence %d, past the cap, holding the gap read once", holds, past)
	}
	if c := cursorOf(t, rig.database, "LINUX"); !slices.Equal(c.readReasons, []string{ReadReasonGap}) || c.readHolder == nil || *c.readHolder != int64(past) ||
		c.readHolds != 1 {
		t.Errorf("LINUX's cursor while its starting read is held is %s, want it owing the gap read and naming 31 (stream sequence %d) its holder once", c, past)
	}

	letSecond()
	named.awaitServed(t, "the starting point INFRA's first message queued to read the daemon the setting names", 2)
	if queued := calls.Load(); queued != 1 {
		t.Errorf("callRead queued %d calls for INFRA's owed read, want 1: INFRA's second message called for the read the first had queued before the connection was replaced, while that call still waited behind it",
			queued)
	}
	if taken := takeOvers.Load(); taken != 1 {
		t.Errorf("the intake was taken over %d times, want its first take-over alone", taken)
	}
}
