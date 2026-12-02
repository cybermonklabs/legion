package outbox

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAPendingAttemptAnOldBuildLeftIsFinishedOnce: the relay finishes, once each, the attempts a
// build before delivery intents left pending (dispatch://INFRA-7343, R3, "the new relay finishes
// once each attempt an old build left"; plan v9, W1 and W6's adoption). A comment's mention of
// s-old and a message to s-old are seeded as that build writes them: the post, its event, which
// that build's outbox published, and attempt 1, pending, its claim lapsed and opened more than
// model.DeliveryClaimLapse ago (the sweep owes it), with no delivery intent. The relay's intent
// pass adopts each: an intent of attempt 1 carrying the attempt's own idempotency key, the
// mention's and the message's in its mode. It sends each once under that key and settles it sent;
// a later pass, which a later event of the issue wakes, sends nothing more and adopts nothing
// again.
func TestAPendingAttemptAnOldBuildLeftIsFinishedOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-old"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener, true)
	alice := model.Actor{Kind: "user", ID: "alice"}

	commentBody := "A mention an old build left pending."
	comment := seedComment(t, rig.database, relayIssue, alice, commentBody, nil)
	commentEvent := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: comment, IssueKey: new(relayIssue), Author: alice, Body: commentBody,
			Mentions: []model.Mention{{Target: "session:" + session, Delivery: "steer", SessionID: new(session)}},
		}},
	})
	seedDelivery(t, rig.database, comment, "session:"+session, session, "resumed")

	messageBody := "A message an old build left pending."
	target := "session:" + session
	author, err := json.Marshal(alice)
	if err != nil {
		t.Fatalf("encode the message's author: %v", err)
	}
	message := uuid.NewString()
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into messages (id, issue_key, author, body, target) values ($1, $2, $3, $4, $5)
	`, message, relayIssue, author, messageBody, target); err != nil {
		t.Fatalf("seed the message: %v", err)
	}
	// Attempt 1 as the old build's create committed it, unclaimed (api/messages.go), and its sender
	// then claimed it and died before its settle, more than a lapse ago.
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by, created_at, claimed_at)
		values ($1, 1, 'steer', $2, 'pending', $3, now() - $4::interval, now() - $4::interval)
	`, message, session, author, model.DeliveryClaimLapse+model.DeliveryClaimLapse/2); err != nil {
		t.Fatalf("seed the message's pending attempt: %v", err)
	}
	messageEvent := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "message.created", Actor: alice,
		Payload: model.MessageEventPayload{Message: model.Message{
			ID: message, IssueKey: new(relayIssue), Author: alice, Body: messageBody, Target: &target,
		}},
	})
	if _, err := rig.database.Pool.Exec(ctx, `update events set published_at = now() where id = any($1)`,
		[]int64{commentEvent.ID, messageEvent.ID}); err != nil {
		t.Fatalf("publish the two events as the old build's outbox did: %v", err)
	}

	_, atRest := rig.runRelay(t, clocktest.New(time.Time{}))
	keys := map[string]string{
		comment: model.CommentMentionIdempotencyKey(comment, "session:"+session, "steer"),
		message: message + ":steer",
	}
	adopted := map[string]model.DeliveryIntent{}
	for post, key := range keys {
		intents := testwait.Until(t, "the relay to adopt the attempt of "+post, func() ([]model.DeliveryIntent, bool) {
			intents := intentsOfPost(t, rig.database, post)
			return intents, len(intents) > 0
		})
		if len(intents) != 1 || intents[0].Attempt != 1 || intents[0].DedupeID != key || intents[0].Target != "session:"+session {
			t.Fatalf("the relay adopted %+v for %s, want one intent of attempt 1 to session:%s carrying the attempt's own key %q",
				intents, post, session, key)
		}
		adopted[post] = awaitIntentSettled(t, rig.database, intents[0].ID)
	}
	for post, key := range keys {
		if sends := listener.sendsUnder(key); len(sends) != 1 || sends[0].answered != sendStored {
			t.Fatalf("the stand-in took %v under %s's key %q, want one send, stored", sends, post, key)
		}
		if intent := adopted[post]; intent.State != model.IntentSent {
			t.Fatalf("the adopted intent of %s settled as %+v, want sent", post, intent)
		}
	}
	if attempt := commentAttempt(t, rig.database, comment, "session:"+session, 1); attempt.state != model.DeliveryStateSent {
		t.Fatalf("the mention's attempt 1 reads %s (error %v), want sent", attempt.state, attempt.failure)
	}
	if attempt := messageAttempt(t, rig.database, message, 1); attempt.state != model.DeliveryStateSent {
		t.Fatalf("the message's attempt 1 reads %s (error %v), want sent", attempt.state, attempt.failure)
	}

	// A later event of the issue wakes the holder for another scan and another intent pass.
	later := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "message.created", Actor: alice,
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new(relayIssue), Body: "A later word on the issue."},
	})
	waitFor(t, "the later event published", func() bool { return publishedAt(t, rig.database, later.ID) != nil })
	atRest("the holder resting after the pass the later event woke")
	for post, key := range keys {
		if sends := listener.sendsUnder(key); len(sends) != 1 {
			t.Fatalf("the stand-in took %v under %s's key after a later pass, want the one send", sends, post)
		}
		if intents := intentsOfPost(t, rig.database, post); len(intents) != 1 {
			t.Fatalf("%s holds the intents %+v after a later pass, want the one it adopted", post, intents)
		}
	}
}
