package outbox

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestASessionsIntentsRelaySideBySideAndReachItInOrder: the intents bound for one session relay
// side by side, up to four at once, and their listener sends still go one after another, in the
// order of their writes (dispatch://INFRA-7343, spec v8 R5's burst; the owner's order, R2). Six
// posts to s-side are written before the outbox runs, so one read holds them all, and the
// stand-in holds the listener's send of the first. While it is held, intents 2, 3 and 4 are
// claimed for their sends (the claim stamps first_tried_at), intents 5 and 6 are not, and the
// listener has taken no send but the first. The hold is released inside the listener's call
// window (dispatchenvoy.CallWindow), past which the relay gives the send up and backs its intent
// off; a relay that waits for the whole relay before it reaches that window first. Once the hold
// is released every intent settles sent, and s-side's subject holds the six sends in the order
// of their writes, each once. A direct message has no owner, so its intent is relayed by the
// intent pass, on the session's lane (relayIntentLane); a comment's mention is relayed by its
// event's batch, on the session's chain (sendChains). Both relay the session's intents this way.
func TestASessionsIntentsRelaySideBySideAndReachItInOrder(t *testing.T) {
	t.Parallel()
	const session = "s-side"
	for _, row := range []struct {
		name string
		// post writes the number'th post to s-side through rig's API server and answers its id.
		post func(t *testing.T, rig *relayRig, number int) string
	}{
		{
			name: "direct messages, which the intent pass relays on the session's lane",
			post: func(t *testing.T, rig *relayRig, number int) string {
				return createdID(t, fmt.Sprintf("the message %d to %s", number, session),
					dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/agents/"+session+"/messages",
						map[string]any{"body": fmt.Sprintf("s-side, direct message %d.", number), "delivery": "steer"}))
			},
		},
		{
			name: "comments mentioning the session, which their batch relays on the session's chain",
			post: func(t *testing.T, rig *relayRig, number int) string {
				return rig.mention(t, fmt.Sprintf("s-side, comment %d.", number), nil, "session:"+session)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener, true)
			intents := make([]model.DeliveryIntent, 6)
			for index := range intents {
				intents[index] = requireCommittedIntents(t, rig.database, row.post(t, rig, index+1), 1)[0]
			}
			release := listener.hold(t, intents[0].DedupeID)
			rig.runRelay(t, nil)

			waitFor(t, "the first intent's send held at the listener", func() bool {
				sends := listener.sendsUnder(intents[0].DedupeID)
				return len(sends) == 1 && sends[0].answered == sendHeld
			})
			waitFor(t, "intents 2, 3 and 4 claimed for their sends while the first send is held, or the first send given up", func() bool {
				if intentByID(t, rig.database, intents[0].ID).AttemptCount > 0 {
					return true
				}
				for _, intent := range intents[1:4] {
					if intentByID(t, rig.database, intent.ID).FirstTriedAt == nil {
						return false
					}
				}
				return true
			})
			if first := intentByID(t, rig.database, intents[0].ID); first.AttemptCount > 0 {
				t.Fatalf("the first send was held past the listener's call window (%s) and its intent backed off (%+v) before intents 2, 3 and 4 "+
					"were claimed: they waited for its whole relay rather than relaying beside it", dispatchenvoy.CallWindow, first)
			}
			for index, intent := range intents[4:] {
				if tried := intentByID(t, rig.database, intent.ID); tried.FirstTriedAt != nil {
					t.Fatalf("intent %d (%+v) was claimed while four intents of %s were relaying, want at most four at once",
						index+5, tried, session)
				}
			}
			if sends := listener.allSends(); len(sends) != 1 || sends[0].key != intents[0].DedupeID {
				t.Fatalf("while the first send is held the listener took %v, want that send alone: "+
					"the sends to one session go one after another, in the order of the writes", sends)
			}

			release()
			for index, intent := range intents {
				if settled := awaitIntentSettled(t, rig.database, intent.ID); settled.State != model.IntentSent {
					t.Fatalf("intent %d settled as %+v, want sent", index+1, settled)
				}
			}
			want := make([]string, len(intents))
			for index, intent := range intents {
				want[index] = sendOf(intent.DedupeID)
			}
			if got := sendsOnLane(listener.lanes.of(session)); !slices.Equal(got, want) {
				t.Fatalf("%s's subject holds the sends %v, want %v: the six, in the order of their writes, each once", session, got, want)
			}
		})
	}
}

// TestASendThatWillBeRetriedStopsTheSendsBehindIt: a send the relay will try again stops the sends
// of the intents behind it on the same key, even those already relaying beside it: they make no
// send, count no failure and stay pending, so a later send never reaches the session before an
// earlier one (dispatch://INFRA-7343, R2). Three comments mention s-stop, whose sends the stand-in
// answers 503 (a transport failure the relay retries), and the outbox runs resting on a timer
// clock nothing moves but the test. The first mention's send is taken and its intent backed off;
// the listener takes no send under the second or the third mention's key, and both intents are
// pending with no try counted. Once the stand-in takes sends and the intents are due, s-stop's
// subject holds the three in order, each once.
func TestASendThatWillBeRetriedStopsTheSendsBehindIt(t *testing.T) {
	t.Parallel()
	const session = "s-stop"
	listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
	rig := newRelayRig(t, listener, true)
	intents := make([]model.DeliveryIntent, 3)
	for index := range intents {
		comment := rig.mention(t, fmt.Sprintf("s-stop, mention %d.", index+1), nil, "session:"+session)
		intents[index] = requireCommittedIntents(t, rig.database, comment, 1)[0]
	}
	timers := clocktest.New(time.Time{})
	_, atRest := rig.runRelay(t, timers)

	awaitFailedTry(t, rig.database, intents[0].ID, 1)
	atRest("the holder resting with the first mention backed off")
	if sends := listener.sendsUnder(intents[0].DedupeID); len(sends) != 1 || sends[0].answered != sendOutage {
		t.Fatalf("the listener took %v under the first mention's key, want its one send, answered with the outage", sends)
	}
	for index, intent := range intents[1:] {
		if sends := listener.sendsUnder(intent.DedupeID); len(sends) > 0 {
			t.Fatalf("the listener took %v under mention %d's key while the first mention's send was to be retried, want none: "+
				"a later send would reach %s before the earlier one", sends, index+2, session)
		}
		if held := intentByID(t, rig.database, intent.ID); held.State != model.IntentPending || held.AttemptCount != 0 ||
			held.LastError != nil || held.NextAttemptAt != nil {
			t.Fatalf("mention %d's intent reads %+v behind the first mention's retried send, want it pending with no try counted",
				index+2, held)
		}
	}

	listener.answer(session, answersStored)
	for _, intent := range intents {
		dueIntent(t, rig.database, intent.ID)
	}
	awaitFiring(t, timers, "the three mentions settled once the listener takes sends", func() bool {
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
			t.Fatalf("mention %d's intent settled as %+v, want sent", index+1, settled)
		}
		want[index] = sendOf(intent.DedupeID)
	}
	if got := sendsOnLane(listener.lanes.of(session)); !slices.Equal(got, want) {
		t.Fatalf("%s's subject holds the sends %v, want %v: the three, in order, each once", session, got, want)
	}
}

// sendsOnLane is what lane holds of the listener's sends (sendOf), in the order they were stored,
// leaving out every event copy the outbox published there.
func sendsOnLane(lane []subjectCopy) []string {
	var sends []string
	for _, stored := range lane {
		if strings.HasPrefix(stored.what, sendOf("")) {
			sends = append(sends, stored.what)
		}
	}
	return sends
}
