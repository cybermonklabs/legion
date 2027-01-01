package outbox

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// TestALaterDirectMessageWaitsForAnEarlierOneWhoseEventIsNotPublishedYet: the intent pass keeps a
// lane's order when the events of two direct messages to one session are recorded published out of
// their order (dispatch://INFRA-7343, R2: the owner's order; a direct message's intents are ordered
// under agent:<addressee>). A direct message's event has no owner, so it forms no chain and is
// recorded at its batch's end, and up to four batches run side by side, so a later message's event
// can be recorded published while an earlier message's event is not yet. The tester's bursts of 40
// creates to one running session on the real stack (scripts/e2e/dispatch-delivery-intents.sh's
// listener, build Job r2-order-1204145612 at 1d74e39a) found the listener's stream holding a later
// message's copy before an earlier one's in four of five bursts, while 20 messages sent one after
// another were stored in order. The intent pass takes an intent once its event is published
// (intentPassEligibleSQL), and holds it back only behind an earlier intent that waits out a back-off
// (earlierBackedOffIntentSQL), so the later message's intent is relayed ahead of the earlier one.
//
// Two direct messages to s-unpublished, and one to s-tick, are written before the outbox runs. The
// second message's event is recorded published and the first message's event is held unpublished
// (backed off an hour), as a batch that started later but ended sooner leaves them. s-tick's sends
// are answered with an outage, so every pass ends by arming its back-off timer, which is how the
// test reads that a pass has ended. After a full pass, the listener has taken no send under the
// second message's key; once the first message's event is published, s-unpublished's subject holds
// the two sends in the order of their writes, each once.
func TestALaterDirectMessageWaitsForAnEarlierOneWhoseEventIsNotPublishedYet(t *testing.T) {
	t.Parallel()
	const session, ticker = "s-unpublished", "s-tick"
	listener := newStandInListener(t, map[string]string{session: answersStored, ticker: answersOutage}, nil)
	rig := newRelayRig(t, listener)
	tick := rig.directMessage(t, ticker, "s-tick, a message whose sends back off.")
	messages := make([]string, 2)
	intents := make([]model.DeliveryIntent, len(messages))
	for index := range intents {
		messages[index] = rig.directMessage(t, session, fmt.Sprintf("s-unpublished, direct message %d.", index+1))
		intents[index] = requireCommittedIntents(t, rig.database, messages[index], 1)[0]
	}
	tickIntent := requireCommittedIntents(t, rig.database, tick, 1)[0]
	first := eventOfPost(t, rig.database, "message.created", messages[0])
	second := eventOfPost(t, rig.database, "message.created", messages[1])
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1
	`, first); err != nil {
		t.Fatalf("hold the first message's event %d unpublished: %v", first, err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update event_delivery_state set published_at = now() where id = $1
	`, second); err != nil {
		t.Fatalf("record the second message's event %d published: %v", second, err)
	}

	timers := clocktest.New(time.Time{})
	var arms atomic.Int64
	outbox := New(rig.deps(t))
	outbox.clock = timers
	setAfterIntentPassArmed(t, outbox, func(time.Duration) { arms.Add(1) })
	t.Cleanup(runOn(t, outbox))

	awaitFailedTry(t, rig.database, tickIntent.ID, 1)
	waitFor(t, "the pass that backed s-tick's intent off to end", func() bool { return arms.Load() > 0 })
	passes := arms.Load()
	outbox.signalIntents()
	waitFor(t, "the pass the wake ran to end", func() bool { return arms.Load() > passes })
	if publishedAt(t, rig.database, first) != nil {
		t.Fatalf("the first message's event %d was published while the test held it back", first)
	}
	if sends := listener.sendsUnder(intents[1].DedupeID); len(sends) > 0 {
		t.Fatalf("the listener took %v under the second message's key while the first message's event %d was not yet published, "+
			"want none: the later message reaches %s before the earlier one", sends, first, session)
	}

	if _, err := rig.database.Pool.Exec(t.Context(), `
		update event_delivery_state set next_attempt_at = now() where id = $1
	`, first); err != nil {
		t.Fatalf("make the first message's event %d due: %v", first, err)
	}
	outbox.signal()
	awaitFiring(t, timers, "the two messages settled once the first message's event is published", func() bool {
		for _, intent := range intents {
			if intentByID(t, rig.database, intent.ID).State == model.IntentPending {
				return false
			}
		}
		return true
	})
	rig.requireSentInOrder(t, session, intents)
}
