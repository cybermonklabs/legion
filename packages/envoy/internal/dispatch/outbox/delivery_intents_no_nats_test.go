package outbox

import (
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestARelayWithNoNATSDeliversIntents(t *testing.T) {
	t.Parallel()
	const session, role, holder = "s-quiet", "r-quiet", "s-quiet-holder"
	listener := newStandInListener(t, map[string]string{session: answersStored, holder: answersStored}, map[string]string{role: holder})
	rig := newRelayRig(t, listener)
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: session})
	earlier := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new(relayIssue), Body: "An earlier word no outbox publishes."},
	})
	comment := rig.mention(t, "s-quiet and r-quiet, with NATS off.", nil, "session:"+session, "role:"+role)
	intents := requireCommittedIntents(t, rig.database, comment, 2)

	deps := rig.deps(t)
	deps.Publisher = nil
	outbox := New(deps)
	t.Cleanup(runOn(t, outbox))
	for _, intent := range intents {
		if settled := awaitIntentSettled(t, rig.database, intent.ID); settled.State != model.IntentSent {
			t.Fatalf("the intent %s to %s settled as %+v, want sent", intent.ID, intent.Target, settled)
		}
	}
	if holding := holdingProcess(t, rig.database); holding != outbox.instance {
		t.Fatalf("the publisher hold names %s, want the relay-only loop's own instance %s: it relays under the hold", holding, outbox.instance)
	}
	sessionKey := model.CommentMentionIdempotencyKey(comment, "session:"+session, "steer")
	if sends := listener.sendsUnder(sessionKey); len(sends) != 1 || sends[0].session != session || sends[0].answered != sendStored {
		t.Fatalf("the stand-in took %v under the session mention's key, want one send to %s, stored", sends, session)
	}
	roleKey := model.CommentMentionIdempotencyKey(comment, "role:"+role, "steer")
	if sends := listener.sendsUnder(roleKey); len(sends) != 1 || sends[0].session != holder || sends[0].role != role || sends[0].answered != sendStored {
		t.Fatalf("the stand-in took %v under the role mention's key, want one send to %s marked with %s, stored", sends, holder, role)
	}
	created := eventOfPost(t, rig.database, "comment.created", comment)
	for _, event := range []int64{earlier.ID, created} {
		if publishedAt(t, rig.database, event) != nil {
			t.Fatalf("event %d was published by an outbox with no publisher, want it left unpublished", event)
		}
	}
}
