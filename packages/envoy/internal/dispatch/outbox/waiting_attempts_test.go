package outbox

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An attempt that was never put in the queue has no key to send it under, whatever its state says. Neither the batch
// of its event nor the pass sends it or ends it, and the event goes out.
func TestAnAttemptThatIsNotInTheQueueIsNotSent(t *testing.T) {
	t.Parallel()
	const unqueued, queued = "s-not-queued", "s-queued"
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, path := range []string{"event batch", "intent pass"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, map[string]string{unqueued: answersStored, queued: answersStored}, nil)
			rig := newRelayRig(t, listener)
			body := "A mention whose attempt is not in the queue."
			comment := seedComment(t, rig.database, relayIssue, alice, body, nil)
			event := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(relayIssue), Type: "comment.created", Actor: alice,
				Payload: model.CommentEventPayload{Comment: model.Comment{
					ID: comment, IssueKey: new(relayIssue), Author: alice, Body: body,
					Mentions: []model.Mention{{Target: "session:" + unqueued, Delivery: "steer", SessionID: new(unqueued)}},
				}},
			})
			seedDelivery(t, rig.database, comment, "session:"+unqueued, unqueued, "resumed")
			control := requireCommittedIntents(t, rig.database, rig.mention(t, "A mention in the queue.", nil, "session:"+queued), 1)[0]
			box := holding(t, rig.deps(t))
			if path == "event batch" {
				if end := box.scan(t.Context(), unfenced{}); end.failed || end.fenced || end.natsLost {
					t.Fatalf("the event scan ended %+v", end)
				}
				if publishedAt(t, rig.database, event.ID) == nil {
					t.Error("the event of the attempt that is not in the queue did not go out")
				}
			} else {
				seedExec(t, rig.database, "the events as published", `update event_delivery_state set published_at = now() where id = any($1::bigint[])`,
					[]int64{event.ID, *control.EventID})
				if pass := box.relayDueIntents(t.Context(), unfenced{}); pass.failed || pass.fenced {
					t.Fatalf("the intent pass failed=%v fenced=%v", pass.failed, pass.fenced)
				}
			}
			if sends := listener.sendsUnder(control.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
				t.Fatalf("the sends of the attempt in the queue = %v, want one stored send", sends)
			}
			if sends := sendsOnLane(listener.lanes.of(unqueued)); len(sends) != 0 {
				t.Errorf("the attempt that is not in the queue was sent: %v", sends)
			}
			if attempt := commentAttempt(t, rig.database, comment, "session:"+unqueued, 1); attempt.state != model.DeliveryStatePending {
				t.Errorf("the attempt that is not in the queue reads %+v, want it pending", attempt)
			}
		})
	}
}

// Only the holder of the publisher's hold sends, so the claim that a stopped sender left on an attempt tells it
// nothing: the first pass sends the post, once.
func TestTheClaimOfAStoppedSenderHoldsNoPostBack(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"comment", "message"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			const session = "s-old-claim"
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			var post string
			if kind == "comment" {
				post = rig.mention(t, "A mention claimed by a sender that stopped.", nil, "session:"+session)
			} else {
				post = rig.baseDirectMessage(t, session, "A message claimed by a sender that stopped.")
			}
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			seedExec(t, rig.database, "the event as published", `update event_delivery_state set published_at = now() where id = $1`, *intent.EventID)
			execOne(t, rig, "give the stopped sender a claim of this moment", `
				update comment_deliveries set claimed_at = now() where comment_id = $1 and attempt = 1`, post)
			box := holding(t, rig.deps(t))
			for range 2 {
				if pass := box.relayDueIntents(t.Context(), unfenced{}); pass.failed || pass.fenced {
					t.Fatalf("the intent pass failed=%v fenced=%v", pass.failed, pass.fenced)
				}
				if sends := listener.sendsUnder(intent.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
					t.Fatalf("the relay's sends = %v, want one stored send", sends)
				}
			}
			if got := intentByID(t, rig.database, intent.ID); got.State != model.IntentSent {
				t.Fatalf("the intent = %+v, want sent", got)
			}
		})
	}
}

// The batch of an attempt's event and the pass can read one attempt at once. Whichever relays it first, the other
// sends nothing while that send has no recorded outcome yet, and the attempt ends as sent.
func TestAnAttemptThatTheBatchAndThePassReachAtOnceIsSentOnce(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"event batch", "intent pass"} {
		t.Run(first+" first", func(t *testing.T) {
			t.Parallel()
			const session = "s-reached-twice"
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			intent := requireCommittedIntents(t, rig.database,
				rig.mention(t, "A mention that the batch and the pass reach at once.", nil, "session:"+session), 1)[0]
			seedExec(t, rig.database, "the event as published", `update event_delivery_state set published_at = now() where id = $1`, *intent.EventID)
			box := holding(t, rig.deps(t))
			answered, proceed := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(proceed) })
			t.Cleanup(resume)
			var relays atomic.Int32
			setAfterIntentSend(t, &box.deps, func(model.DeliveryIntent) {
				if relays.Add(1) == 1 {
					close(answered)
					<-proceed
				}
			})
			batch := func() <-chan error {
				read := intent
				read.ID = attempts.KeyOf(intent).Wait()
				return relayIntentDestination(t.Context(), box.deps, unfenced{}, box.instance, read, model.NewSendTurn(nil), new(time.Time))
			}
			pass := func() <-chan error {
				done := make(chan error, 1)
				go func() {
					if pass := box.relayDueIntents(t.Context(), unfenced{}); pass.failed || pass.fenced {
						done <- fmt.Errorf("the intent pass failed=%v fenced=%v", pass.failed, pass.fenced)
						return
					}
					done <- nil
				}()
				return done
			}
			requireOneSend := func(when string) {
				t.Helper()
				if sends := listener.sendsUnder(intent.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
					t.Fatalf("%s the listener has taken %v, want one stored send", when, sends)
				}
			}

			var relay <-chan error
			if first == "event batch" {
				relay = batch()
				testwait.Receive(t, "the listener's answer to the batch", answered)
				if err := testwait.Receive(t, "the pass beside the batch", pass()); err != nil {
					t.Fatal(err)
				}
			} else {
				relay = pass()
				testwait.Receive(t, "the listener's answer to the pass", answered)
				if err := testwait.Receive(t, "the batch beside the pass", batch()); !errors.As(err, new(intentRetryError)) {
					t.Errorf("the batch beside the pass answered %v, want it told to try again", err)
				}
			}
			requireOneSend("with the first relay's outcome not recorded,")
			if waiting := intentByID(t, rig.database, intent.ID); waiting.State != model.IntentPending {
				t.Errorf("with the first relay's outcome not recorded, the attempt reads %+v, want it pending", waiting)
			}
			resume()
			if err := testwait.Receive(t, "the first relay", relay); err != nil {
				t.Fatal(err)
			}
			requireOneSend("after both relays,")
			if settled := intentByID(t, rig.database, intent.ID); settled.State != model.IntentSent {
				t.Errorf("after both relays, the attempt reads %+v, want it sent", settled)
			}
		})
	}
}

// Each of a comment's two mentions is an attempt of its own on the comment's one event, so the batch of that event
// sends both.
func TestAnEventWithTwoMentionsSendsBothInItsOwnBatch(t *testing.T) {
	t.Parallel()
	const first, second = "s-first-mention", "s-second-mention"
	listener := newStandInListener(t, map[string]string{first: answersStored, second: answersStored}, nil)
	rig := newRelayRig(t, listener)
	comment := rig.mention(t, "Both of you, please.", nil, "session:"+first, "session:"+second)
	intents := requireCommittedIntents(t, rig.database, comment, 2)
	deps := rig.deps(t)
	if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan the comment's batch: %v", err)
	}
	for _, intent := range intents {
		sends, settled := listener.sendsUnder(intent.DedupeID), intentByID(t, rig.database, intent.ID)
		if len(sends) != 1 || sends[0].answered != sendStored || settled.State != model.IntentSent {
			t.Errorf("the mention of %s was sent %v and reads %+v, want one stored send", intent.Target, sends, settled)
		}
	}
	if publishedAt(t, rig.database, eventOfPost(t, rig.database, "comment.created", comment)) == nil {
		t.Error("the comment's event is not published after its batch")
	}
}

// What waits is counted on the attempts. The triggers keep delivery_intents beside them, and its rows give the same
// numbers.
func TestTheWaitingAttemptsCountAsTheRowsOfTheOldQueue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	written := messagesOn(t, database, "T-1", 2)
	seedExec(t, database, "every event as published", `update event_delivery_state set published_at = now()`)
	for _, row := range []struct {
		event            *int64
		target           string
		attempt, sending string
		hours            int
	}{
		{&written[0].ID, "session:s-1", model.DeliveryStatePending, model.IntentPending, 5},
		{&written[0].ID, "role:reviewer", model.DeliveryStatePending, model.IntentPending, 4},
		{&written[1].ID, "session:s-1", model.DeliveryStateSent, model.IntentPending, 3},
		{&written[1].ID, "session:s-2", model.DeliveryStateSent, model.IntentSent, 90},
		{nil, "session:s-1", model.DeliveryStatePending, model.IntentPending, 2},
		{nil, "session:s-2", model.DeliveryStatePending, model.IntentPending, 1},
		{nil, "session:s-2", model.DeliveryStateFailed, model.IntentFailed, 80},
		{nil, "role:reviewer", model.DeliveryStateQueued, model.IntentKept, 70},
		{nil, "session:s-3", model.DeliveryStatePending, "", 100},
	} {
		post := uuid.NewString()
		seedUnqueuedAttempt(t, database, post, row.target, 1, row.attempt)
		if row.sending == "" {
			continue
		}
		seedExec(t, database, "its place in the queue", `
			insert into delivery_intents (post_kind, post_id, target, attempt, event_id, addressee, reason, delivery, dedupe_id, state, settled_at, created_at)
			values ('comment', $1::uuid, $2, 1, $3, split_part($2, ':', 2), 'mention', 'steer', $1::uuid::text, $4, case when $4 <> 'pending' then now() end,
			        now() - make_interval(hours => $5))
		`, post, row.target, row.event, row.sending, row.hours)
	}

	type waiting struct {
		count int64
		since time.Time
	}
	read := func(what, query string, args ...any) (found waiting) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&found.count, &found.since); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return found
	}
	old := read("the rows that wait", `
		select count(distinct coalesce(event_id::text, id::text)), min(created_at) from delivery_intents where state = 'pending'`)
	if old.count != 4 {
		t.Fatalf("the old queue counts %d waiting, want 4: two events and two posts of none", old.count)
	}
	if now := read("the attempts that wait", `select count, since from (`+owedRowsSQL+`) as owed (kind, count, since) where kind = $1`, sendIntent); now.count != old.count || !now.since.Equal(old.since) {
		t.Errorf("%d attempts wait since %v, want %d since %v as the old queue has it", now.count, now.since, old.count, old.since)
	}
	if now := read("the oldest unsent", `select 0, oldest from (`+readOldestUnsentSQL+`) as unsent (oldest)`); !now.since.Equal(old.since) {
		t.Errorf("the oldest unsent is of %v, want %v as the old queue has it", now.since, old.since)
	}
	oldest := &Owed{EventID: written[0].ID, Owner: "T-1", Since: old.since, Destinations: []OwedDestination{
		{Kind: sendIntent, Key: contracts.RoleTopic("reviewer")}, {Kind: sendIntent, Key: contracts.LegacyAgentSubject("s-1")},
	}}
	requireOldestOwed(t, withHeldRoles(Deps{Store: database}), "with both of the oldest event's attempts waiting", oldest)
}
