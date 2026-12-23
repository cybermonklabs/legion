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

func TestAPendingAttemptAnOldBuildLeftIsFinishedOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-old"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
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

func TestAnAttemptAnOldBuildLeftIsAdoptedOnceItsClaimLapses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-held"
	const claimLeft = 8 * time.Second
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	alice := model.Actor{Kind: "user", ID: "alice"}
	target := "session:" + session

	commentBody := "A mention an old build left under a live claim."
	comment := seedComment(t, rig.database, relayIssue, alice, commentBody, nil)
	commentEvent := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: comment, IssueKey: new(relayIssue), Author: alice, Body: commentBody,
			Mentions: []model.Mention{{Target: target, Delivery: "steer", SessionID: new(session)}},
		}},
	})
	seedDelivery(t, rig.database, comment, target, session, "resumed")
	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set claimed_at = now() - $3::interval where comment_id = $1 and target = $2
	`, comment, target, model.DeliveryClaimLapse-claimLeft); err != nil {
		t.Fatalf("leave the mention's attempt under its sender's live claim: %v", err)
	}

	messageBody := "A message an old build left under a live claim."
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
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by, created_at, claimed_at)
		values ($1, 1, 'steer', $2, 'pending', $3, now() - $4::interval, now() - $5::interval)
	`, message, session, author, model.DeliveryClaimLapse+model.DeliveryClaimLapse/2,
		model.DeliveryClaimLapse-claimLeft); err != nil {
		t.Fatalf("seed the message's pending attempt under its sender's live claim: %v", err)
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

	timers := clocktest.New(time.Time{})
	_, atRest := rig.runRelay(t, timers)
	atRest("the holder resting with both attempts still claimed")
	leftAlone := func(what, query string, args ...any) {
		t.Helper()
		var taken bool
		if err := rig.database.Pool.QueryRow(ctx, query, args...).Scan(&taken); err != nil {
			t.Fatalf("read whether the pass adopted %s under its sender's claim: %v", what, err)
		}
		if taken {
			t.Fatalf("the pass adopted %s while its sender's claim was live, which no sender of the "+
				"build before this one would have left alone", what)
		}
	}
	leftAlone("the mention's attempt", `
		select exists (
			select 1 from comment_deliveries d
			where d.comment_id = $1 and d.target = $2 and not `+model.DeliveryClaimFreeSQL+`
			  and exists (
			      select 1 from delivery_intents i
			      where i.post_kind = 'comment' and i.post_id = d.comment_id
			        and i.target = d.target and i.attempt = d.attempt
			  )
		)`, comment, target)
	leftAlone("the message's attempt", `
		select exists (
			select 1 from message_deliveries d
			where d.message_id = $1 and not `+model.DeliveryClaimFreeSQL+`
			  and exists (
			      select 1 from delivery_intents i
			      where i.post_kind in ('message', 'broadcast') and i.post_id = d.message_id
			        and i.attempt = d.attempt
			  )
		)`, message)

	waitFor(t, "both senders' claims to lapse on the database's clock", func() bool {
		var held bool
		if err := rig.database.Pool.QueryRow(ctx, `
			select exists (
				select 1 from comment_deliveries d
				where d.comment_id = $1 and d.state = 'pending' and not `+model.DeliveryClaimFreeSQL+`
				union all
				select 1 from message_deliveries d
				where d.message_id = $2 and d.state = 'pending' and not `+model.DeliveryClaimFreeSQL+`
			)
		`, comment, message).Scan(&held); err != nil {
			t.Fatalf("read whether either sender still holds its attempt: %v", err)
		}
		return !held
	})
	keys := map[string]string{
		comment: model.CommentMentionIdempotencyKey(comment, target, "steer"),
		message: message + ":steer",
	}
	awaitFiring(t, timers, "the pass's own timer to adopt and send both attempts once their claims lapsed",
		func() bool {
			for _, key := range keys {
				if len(listener.sendsUnder(key)) == 0 {
					return false
				}
			}
			return true
		})
	for post, key := range keys {
		intents := intentsOfPost(t, rig.database, post)
		if len(intents) != 1 || intents[0].Attempt != 1 || intents[0].Target != target || intents[0].DedupeID != key {
			t.Fatalf("the pass adopted %+v for %s, want its one intent of attempt 1 to %s under the attempt's own key %q",
				intents, post, target, key)
		}
		if intent := awaitIntentSettled(t, rig.database, intents[0].ID); intent.State != model.IntentSent {
			t.Fatalf("the adopted intent of %s settled as %+v, want sent", post, intent)
		}
		if sends := listener.sendsUnder(key); len(sends) != 1 || sends[0].answered != sendStored {
			t.Fatalf("the stand-in took %v under %s's key %q, want the one send, stored", sends, post, key)
		}
	}
	if attempt := commentAttempt(t, rig.database, comment, target, 1); attempt.state != model.DeliveryStateSent {
		t.Fatalf("the mention's attempt 1 reads %s (error %v), want sent", attempt.state, attempt.failure)
	}
	if attempt := messageAttempt(t, rig.database, message, 1); attempt.state != model.DeliveryStateSent {
		t.Fatalf("the message's attempt 1 reads %s (error %v), want sent", attempt.state, attempt.failure)
	}
}

func TestAnExistingIntentWaitsForAnOldSendersClaimToLapse(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"comment", "message"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			const session = "s-old-claim"
			const target = "session:" + session
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			var post, table, postColumn string
			if kind == "comment" {
				post = rig.mention(t, "A mention claimed by the old sweep.", nil, target)
				table, postColumn = "comment_deliveries", "comment_id"
			} else {
				post = rig.directMessage(t, session, "A message claimed by the old sweep.")
				table, postColumn = "message_deliveries", "message_id"
			}
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			if _, err := rig.database.Pool.Exec(ctx, `update events set published_at = now() where id = $1`, *intent.EventID); err != nil {
				t.Fatalf("publish the event: %v", err)
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				update delivery_intents set claimed_at = now() - interval '2 minutes' where id = $1
			`, intent.ID); err != nil {
				t.Fatalf("age the intent's old claim: %v", err)
			}
			if _, err := rig.database.Pool.Exec(ctx,
				`update `+table+` set claimed_at = now() - interval '52 seconds' where `+postColumn+` = $1 and attempt = 1`, post); err != nil {
				t.Fatalf("give the old sender a live claim: %v", err)
			}
			box := holding(t, rig.deps(t))
			if _, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, false); failed || fenced {
				t.Fatalf("the first intent pass failed=%v fenced=%v", failed, fenced)
			}
			if sends := listener.sendsUnder(intent.DedupeID); len(sends) != 0 {
				t.Fatalf("the relay sent while the old claim was live: %v", sends)
			}
			due := box.nextIntentPass(ctx, false, time.Time{})
			if !due.relaying || due.relay <= 0 || due.relay > model.DeliveryClaimLapse {
				t.Fatalf("the next intent pass is %+v, want a timer at the old claim's lapse", due)
			}
			waitFor(t, "the old sender's claim to lapse", func() bool {
				var free bool
				if err := rig.database.Pool.QueryRow(ctx,
					`select `+model.DeliveryClaimFreeSQL+` from `+table+` where `+postColumn+` = $1 and attempt = 1`, post).Scan(&free); err != nil {
					t.Fatalf("read the old sender's claim: %v", err)
				}
				return free
			})
			due = box.nextIntentPass(ctx, false, time.Time{})
			if !due.relaying || due.relay <= 0 {
				t.Fatalf("the next intent pass is %+v after the claim lapsed, want a retry timer", due)
			}
			if _, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, false); failed || fenced {
				t.Fatalf("the intent pass after the lapse failed=%v fenced=%v", failed, fenced)
			}
			if sends := listener.sendsUnder(intent.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
				t.Fatalf("the relay's sends after the claim lapsed = %v, want one stored send", sends)
			}
			if got := intentByID(t, rig.database, intent.ID); got.State != model.IntentSent {
				t.Fatalf("the intent after the claim lapsed = %+v, want sent", got)
			}
		})
	}
}
