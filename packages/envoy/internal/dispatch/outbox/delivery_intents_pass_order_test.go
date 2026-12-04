package outbox

import (
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestADirectMessageBehindABackedOffOneWaitsForItsRetry: the intent pass keeps a lane's order
// across passes: an intent waits while an earlier intent of its lane - its owner, its target -
// waits out a back-off, so a later message never reaches the session before an earlier one
// (dispatch://INFRA-7343, R2: the owner's order). Two direct messages to s-behind are written
// before the outbox runs, and the stand-in answers s-behind's sends with an outage (a transport
// failure the relay retries); the outbox runs resting on a timer clock nothing moves but the
// test. A direct message's event has no owner, so no batch chain carries its intent: the intent
// pass relays both, on s-behind's lane. The first message's send is taken and its intent backed
// off. The pass is then woken, as a batch's record or a new intent's notice wakes it, with the
// first intent still backed off and the second due: the listener takes no send under the second
// message's key, and its intent stays pending with no try counted. Once the stand-in takes sends
// and the first intent is due, s-behind's subject holds the two sends in the order of their
// writes, each once, and both intents read sent.
func TestADirectMessageBehindABackedOffOneWaitsForItsRetry(t *testing.T) {
	t.Parallel()
	const session = "s-behind"
	listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
	rig := newRelayRig(t, listener, true)
	messages := make([]string, 2)
	intents := make([]model.DeliveryIntent, len(messages))
	for index := range intents {
		messages[index] = createdID(t, fmt.Sprintf("the message %d to %s", index+1, session),
			dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/agents/"+session+"/messages",
				map[string]any{"body": fmt.Sprintf("s-behind, direct message %d.", index+1), "delivery": "steer"}))
		intents[index] = requireCommittedIntents(t, rig.database, messages[index], 1)[0]
	}
	timers := clocktest.New(time.Time{})
	// Each pass that ends with an intent backed off arms its timer to that back-off
	// (nextIntentPass), which is how the test reads that a pass has ended. The outbox is built
	// here rather than through the rig, so the seam is set before Run starts.
	var armsMu sync.Mutex
	arms := 0
	armed := func() int {
		armsMu.Lock()
		defer armsMu.Unlock()
		return arms
	}
	outbox := New(rig.deps(t))
	outbox.clock = timers
	outbox.afterIntentPassArmed = func(time.Duration) {
		armsMu.Lock()
		defer armsMu.Unlock()
		arms++
	}
	t.Cleanup(runOn(t, outbox))

	awaitFailedTry(t, rig.database, intents[0].ID, 1)
	// The first back-off is retry.BaseDelay on the database's clock, which no clock of the test
	// moves: it is lengthened, so the first intent is still backed off when the pass below reads.
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1
	`, intents[0].ID); err != nil {
		t.Fatalf("lengthen the back-off of the first message's intent: %v", err)
	}
	// The second message's event is published, so its intent is the intent pass's to relay
	// (intentPassEligibleSQL) when the pass below reads.
	second := eventOfPost(t, rig.database, "message.created", messages[1])
	waitFor(t, fmt.Sprintf("the second message's event %d published", second), func() bool {
		return publishedAt(t, rig.database, second) != nil
	})

	// The pass that relayed the first intent has ended, and with it every relay it started. One
	// pass more is woken then, and read as ended once it armed its timer: the passes of one outbox
	// run one at a time, so it began after the first intent was backed off.
	waitFor(t, "the pass that backed the first message's intent off to end", func() bool { return armed() > 0 })
	passes := armed()
	outbox.signalIntents()
	waitFor(t, "the pass the wake ran to end", func() bool { return armed() > passes })
	if first := intentByID(t, rig.database, intents[0].ID); first.State != model.IntentPending || first.NextAttemptAt == nil {
		t.Fatalf("the first message's intent reads %+v after the pass, want it still pending and backed off", first)
	}
	if sends := listener.sendsUnder(intents[1].DedupeID); len(sends) > 0 {
		t.Fatalf("the listener took %v under the second message's key while the first message's intent waited out its back-off, "+
			"want none: the later message would reach %s before the earlier one", sends, session)
	}
	if held := intentByID(t, rig.database, intents[1].ID); held.State != model.IntentPending || held.AttemptCount != 0 ||
		held.LastError != nil || held.NextAttemptAt != nil {
		t.Fatalf("the second message's intent reads %+v behind the first one's back-off, want it pending with no try counted", held)
	}

	listener.answer(session, answersStored)
	dueIntent(t, rig.database, intents[0].ID)
	awaitFiring(t, timers, "the two messages settled once the listener takes sends", func() bool {
		for _, intent := range intents {
			if intentByID(t, rig.database, intent.ID).State == model.IntentPending {
				return false
			}
		}
		return true
	})
	want := make([]string, len(intents))
	for index, intent := range intents {
		if settled := intentByID(t, rig.database, intent.ID); settled.State != model.IntentSent {
			t.Fatalf("message %d's intent settled as %+v, want sent", index+1, settled)
		}
		want[index] = sendOf(intent.DedupeID)
	}
	if got := sendsOnLane(listener.lanes.of(session)); !slices.Equal(got, want) {
		t.Fatalf("%s's subject holds the sends %v, want %v: the two, in the order of their writes, each once", session, got, want)
	}
}
