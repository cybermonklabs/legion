package outbox

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Review probe for #10316 (never merged). The relay runs only under the publisher hold, and an
// outbox whose NATS client reads disconnected never takes that hold (Outbox.standby), so a direct
// message's intent is not relayed through the listener's HTTP send while Dispatch's own NATS
// connection is down. The connected row is the control: the same rig relays the intent.
func TestTD10316ProbeADisconnectedPublisherRelaysNoIntent(t *testing.T) {
	t.Parallel()
	for _, connected := range []bool{false, true} {
		t.Run(fmt.Sprintf("connected=%t", connected), func(t *testing.T) {
			t.Parallel()
			const session = "s-probe"
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			message := rig.directMessage(t, session, "probe while NATS reads down")
			intents := requireCommittedIntents(t, rig.database, message, 1)
			publisher := &reconnectedQuietly{}
			publisher.connected.Store(connected)
			deps := rig.deps(t)
			deps.Publisher = publisher
			outbox := New(deps)
			t.Cleanup(runOn(t, outbox))
			key := model.MessageIdempotencyKey(message, "steer")
			if connected {
				if settled := awaitIntentSettled(t, rig.database, intents[0].ID); settled.State != model.IntentSent {
					t.Fatalf("control: the intent settled %+v, want sent", settled)
				}
				if sends := listener.sendsUnder(key); len(sends) != 1 {
					t.Fatalf("control: the stand-in took %v under %s, want one send", sends, key)
				}
				return
			}
			time.Sleep(8 * time.Second)
			if now := intentByID(t, rig.database, intents[0].ID); now.State != model.IntentPending {
				t.Fatalf("the intent is %+v after 8 s with Dispatch's NATS down, want still pending", now)
			}
			if sends := listener.sendsUnder(key); len(sends) != 0 {
				t.Fatalf("the stand-in took %v under %s, want none while NATS reads down", sends, key)
			}
			t.Logf("PROBE: after 8 s with the publisher disconnected the intent is pending and the listener took no send")
		})
	}
}
