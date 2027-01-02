package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARelayWithNoNATSDeliversIntents: where NATS is off, the outbox's relay-only loop - the same
// publisher hold, the intent pass alone, no event published - relays every due intent whatever its
// event's state (dispatch://INFRA-7343, plan v9, W1 and W4's "No NATS"). The outbox is built with
// no publisher (Deps.Publisher nil). s-quiet holds issue T-1, and a person's earlier message on
// it, which no outbox there ever publishes, owes s-quiet's subject the claimant's copy: under the
// copy rule of a deployment that publishes it would hold s-quiet's mention back for ever. A
// comment mentions s-quiet and the role r-quiet, held by s-quiet-holder: the relay sends the
// session's intent to s-quiet and the role's to s-quiet-holder, marked with the role, while the
// outbox holds the publisher hold, and settles both sent; the comment's event and the earlier
// message stay unpublished.
func TestARelayWithNoNATSDeliversIntents(t *testing.T) {
	t.Parallel()
	const session, role, holder = "s-quiet", "r-quiet", "s-quiet-holder"
	listener := newStandInListener(t, map[string]string{session: answersStored, holder: answersStored}, map[string]string{role: holder})
	rig := newRelayRig(t, listener)
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: session})
	earlier := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new(relayIssue), Body: "An earlier word no outbox publishes."}},
	})
	comment := rig.mention(t, "s-quiet and r-quiet, with NATS off.", nil, "session:"+session, "role:"+role)
	intents := requireCommittedIntents(t, rig.database, comment, 2)

	// The relay-only loop: the outbox cmd/dispatch runs where NATS is off. It is started only once
	// the API server has a relay, since a loop with no publisher is the relay's (W4).
	deps := rig.deps(t)
	deps.Publisher = nil
	priorSendsRead := &failingRead{fragment: "max(id)", failed: make(chan struct{})}
	deps.Store = tracedStore(t, deps.Store, priorSendsRead)
	outbox := New(deps)
	t.Cleanup(runOn(t, outbox))
	for _, intent := range intents {
		if settled := awaitIntentSettled(t, rig.database, intent.ID); settled.State != model.IntentSent {
			t.Fatalf("the intent %s to %s settled as %+v, want sent", intent.ID, intent.Target, settled)
		}
	}
	select {
	case <-priorSendsRead.failed:
		t.Fatal("an outbox with no publisher read what an earlier holder may have sent, so a failure of that read holds its intents back")
	default:
	}
	if holding := holdingProcess(t, rig.database); holding != outbox.instance {
		t.Fatalf("the publisher hold names %s, want the relay-only loop's own instance %s: it relays under the hold", holding, outbox.instance)
	}
	sessionKey := model.CommentMentionIdempotencyKey(comment, "session:"+session, "steer", 1)
	if sends := listener.sendsUnder(sessionKey); len(sends) != 1 || sends[0].session != session || sends[0].answered != sendStored {
		t.Fatalf("the stand-in took %v under the session mention's key, want one send to %s, stored", sends, session)
	}
	roleKey := model.CommentMentionIdempotencyKey(comment, "role:"+role, "steer", 1)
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

// Where NATS is off, no batch wakes the intent pass, and the first attempt of a post announces itself to nobody. The
// outbox here never gets a LISTEN connection, and its clock stands still, so only the event of a mention that is written
// while the outbox rests can have it sent.
func TestARelayWithNoNATSSendsANewMentionOnItsEventAlone(t *testing.T) {
	t.Parallel()
	const session, later = "s-quiet", "s-later"
	rig := newRelayRig(t, newStandInListener(t, map[string]string{session: answersStored}, nil))
	waits := rig.mention(t, "s-later, in an hour.", nil, "session:"+later)
	seedExec(t, rig.database, "a mention whose next try is in an hour", `
		update comment_deliveries set send_next_try_at = now() + interval '1 hour' where comment_id = $1`, waits)
	deps := rig.deps(t)
	deps.Publisher = nil
	deps.Events = hubtest.Wakes(t, rig.database, events.EventsChannel)[0]
	deps.Listen = func(ctx context.Context) (*pgx.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	outbox := New(deps)
	outbox.clock = clocktest.New(time.Time{})
	rests := make(chan struct{}, 1)
	setAfterIntentPassArmed(t, outbox, func(time.Duration) {
		select {
		case rests <- struct{}{}:
		default:
		}
	})
	t.Cleanup(runOn(t, outbox))
	testwait.Receive(t, "the end of the outbox's first intent pass", rests)

	comment := rig.mention(t, "s-quiet, with NATS off.", nil, "session:"+session)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	if settled := awaitIntentSettled(t, rig.database, intent.ID); settled.State != model.IntentSent {
		t.Fatalf("the intent of the mention settled as %+v, want sent", settled)
	}
}
