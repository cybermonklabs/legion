package outbox

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
		update events set next_attempt_at = now() + interval '1 hour' where id = $1
	`, first); err != nil {
		t.Fatalf("hold the first message's event %d unpublished: %v", first, err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update events set published_at = now() where id = $1
	`, second); err != nil {
		t.Fatalf("record the second message's event %d published: %v", second, err)
	}

	timers := clocktest.New(time.Time{})
	var arms atomic.Int64
	outbox := New(rig.deps(t))
	outbox.clock = timers
	outbox.afterIntentPassArmed = func(time.Duration) { arms.Add(1) }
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
		update events set next_attempt_at = now() where id = $1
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
