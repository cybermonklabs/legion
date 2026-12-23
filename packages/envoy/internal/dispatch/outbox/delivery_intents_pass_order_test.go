package outbox

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestADirectMessageBehindABackedOffOneWaitsForItsRetry(t *testing.T) {
	t.Parallel()
	const session = "s-behind"
	listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
	rig := newRelayRig(t, listener)
	messages := make([]string, 2)
	intents := make([]model.DeliveryIntent, len(messages))
	for index := range intents {
		messages[index] = rig.directMessage(t, session, fmt.Sprintf("s-behind, direct message %d.", index+1))
		intents[index] = requireCommittedIntents(t, rig.database, messages[index], 1)[0]
	}
	timers := clocktest.New(time.Time{})
	var arms atomic.Int64
	outbox := New(rig.deps(t))
	outbox.clock = timers
	outbox.afterIntentPassArmed = func(time.Duration) { arms.Add(1) }
	t.Cleanup(runOn(t, outbox))

	awaitFailedTry(t, rig.database, intents[0].ID, 1)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1
	`, intents[0].ID); err != nil {
		t.Fatalf("lengthen the back-off of the first message's intent: %v", err)
	}
	second := eventOfPost(t, rig.database, "message.created", messages[1])
	waitFor(t, fmt.Sprintf("the second message's event %d published", second), func() bool {
		return publishedAt(t, rig.database, second) != nil
	})

	waitFor(t, "the pass that backed the first message's intent off to end", func() bool { return arms.Load() > 0 })
	passes := arms.Load()
	outbox.signalIntents()
	waitFor(t, "the pass the wake ran to end", func() bool { return arms.Load() > passes })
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
	rig.requireSentInOrder(t, session, intents)
}
