package outbox

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAPendingAttemptAnOldBuildLeftIsFinishedOnce: the relay finishes, once each, the attempts a
// build before delivery intents left pending (dispatch://INFRA-7343, R3, "the new relay finishes
// once each attempt an old build left"; plan v9, W1 and W6's adoption). A comment's mention of
// s-old and a message to s-old are seeded as that build writes them: the post, its event, which
// that build's outbox published, and an attempt, pending, its claim lapsed and opened more than
// model.DeliveryClaimLapse ago (the sweep owes it), with no delivery intent: the message's first,
// and the mention's second, a Retry's after a first that failed. The relay's intent pass adopts
// each: an intent of that attempt carrying the attempt's own idempotency key, the mention's with
// its number and the message's in its mode. It sends each once under that key and settles it sent;
// a later pass, which a later event of the issue wakes, sends nothing more and adopts nothing
// again.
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
	seedDelivery(t, rig.database, comment, "session:"+session, session, "failed")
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
	// Attempt 1 as the old build's create committed it, unclaimed (api/core/messages.go), and its sender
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
	if _, err := rig.database.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where id = any($1)`,
		[]int64{commentEvent.ID, messageEvent.ID}); err != nil {
		t.Fatalf("publish the two events as the old build's outbox did: %v", err)
	}

	_, atRest := rig.runRelay(t, clocktest.New(time.Time{}))
	attempts := map[string]int{comment: 2, message: 1}
	keys := map[string]string{
		comment: model.CommentMentionIdempotencyKey(comment, "session:"+session, "steer", 2),
		message: message + ":steer",
	}
	adopted := map[string]model.DeliveryIntent{}
	for post, key := range keys {
		intents := testwait.Until(t, "the relay to adopt the attempt of "+post, func() ([]model.DeliveryIntent, bool) {
			intents := intentsOfPost(t, rig.database, post)
			return intents, len(intents) > 0
		})
		if len(intents) != 1 || intents[0].Attempt != attempts[post] || intents[0].DedupeID != key || intents[0].Target != "session:"+session {
			t.Fatalf("the relay adopted %+v for %s, want one intent of attempt %d to session:%s carrying the attempt's own key %q",
				intents, post, attempts[post], session, key)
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
	if attempt := commentAttempt(t, rig.database, comment, "session:"+session, 2); attempt.state != model.DeliveryStateSent {
		t.Fatalf("the mention's attempt 2 reads %s (error %v), want sent", attempt.state, attempt.failure)
	}
	if attempt := messageAttempt(t, rig.database, message, 1); attempt.state != model.DeliveryStateSent {
		t.Fatalf("the message's attempt 1 reads %s (error %v), want sent", attempt.state, attempt.failure)
	}

	// A later event of the issue wakes the holder for another scan and another intent pass.
	later := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "message.created", Actor: alice,
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new(relayIssue), Body: "A later word on the issue."}},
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

// TestAnAttemptAnOldBuildLeftIsAdoptedOnceItsClaimLapses is R3 for the attempt whose sender still
// held it when the holder's first intent pass ran. The adoption takes an attempt only once no
// sender does (model.OwedMentionAttemptSQL and owedCarriedAttemptOf, both on
// model.DeliveryClaimFreeSQL), so a sender that wrote its claim and then died leaves an attempt
// the first pass must pass over. Nothing is written to this database after the seed - no post, no
// event, no delivery intent - so none of the pass's other wakes can come: a
// dispatch_delivery_intents notice, a batch that recorded an event carrying intents and a new
// LISTEN connection are all of them (Outbox.signalIntents). The pass must therefore arm its own
// timer for its next adoption, and adopt and send each attempt then, once, under the attempt's
// own key. The timer is on the outbox's clock, which this test moves past every
// deadline the outbox armed (awaitFiring); the lapse itself is on the database's clock, which
// runs on its own.
func TestAnAttemptAnOldBuildLeftIsAdoptedOnceItsClaimLapses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-held"
	// What is left of each sender's claim when the seed is written: long enough that the holder's
	// first pass reads both attempts as another sender's, and all this test waits for them.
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
	// The attempt is past the lease it was left to its own process for, as that build's sweep
	// reads it ("resumed"), and the claim on it is the one its sender wrote just before it died.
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
	if _, err := rig.database.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where id = any($1)`,
		[]int64{commentEvent.ID, messageEvent.ID}); err != nil {
		t.Fatalf("publish the two events as the old build's outbox did: %v", err)
	}

	timers := clocktest.New(time.Time{})
	_, atRest := rig.runRelay(t, timers)
	atRest("the holder resting with both attempts still claimed")
	// No attempt is taken out of a sender's hands: the claim and the intent are read in the one
	// statement, so an attempt whose claim lapsed before this reading answers no rather than a
	// failure this test's own pace caused.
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

	// Nothing more is written: the claims lapse on the database's clock, which no fake moves, and
	// the pass's own timer is what brings it back to them. The lapse is waited out first, so what
	// follows reads the timer and not the lease.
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
		comment: model.CommentMentionIdempotencyKey(comment, target, "steer", 1),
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

// An old sweep can take an attempt that already has a new build's intent: a release-1 mention's,
// or a base message's, which release 1 relays once no base process serves. If the new publisher
// takes over before that claim lapses, its intent pass must wake at the lapse.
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
				post = rig.baseDirectMessage(t, session, "A message claimed by the old sweep.")
				table, postColumn = "message_deliveries", "message_id"
			}
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			if _, err := rig.database.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where id = $1`, *intent.EventID); err != nil {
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
			due := box.nextIntentPass(ctx, false)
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
			due = box.nextIntentPass(ctx, false)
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

// seedMessageAttempt writes a message to session and the pending first attempt that a build before
// the delivery intents leaves: claimed age ago, with no intent. It returns the message's id.
func seedMessageAttempt(t *testing.T, database *store.Store, session string, age time.Duration) string {
	t.Helper()
	author, err := json.Marshal(model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatalf("encode the message's author: %v", err)
	}
	message := uuid.NewString()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into messages (id, issue_key, author, body, target) values ($1, $2, $3, 'A message.', $4)
	`, message, relayIssue, author, "session:"+session); err != nil {
		t.Fatalf("seed a message: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by, created_at, claimed_at)
		values ($1, 1, 'steer', $2, 'pending', $3, now() - $4::interval, now() - $4::interval)
	`, message, session, author, age); err != nil {
		t.Fatalf("seed the message's pending attempt: %v", err)
	}
	return message
}

<<<<<<< HEAD
func TestLegacyMessageAdoptionKeepsTheOriginalDeliveryWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		left time.Duration
	}{
		{name: "expired since selection", left: -time.Minute},
		{name: "still inside the window", left: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRoleRig(t)
			ctx := t.Context()
			seedIssue(t, rig.database, relayIssue, nil)
			message := seedMessageAttempt(t, rig.database, "legacy-recipient", 2*model.DeliveryClaimLapse)
			outbox := holding(t, rig.deps())
			owed, err := outbox.readOwedAttempts(ctx)
			if err != nil || len(owed) != 1 || owed[0].postID != message {
				t.Fatalf("selected legacy attempts = %+v, %v; want the pending message", owed, err)
			}
			intent, err := owed[0].intent()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				update message_deliveries set created_at = now() - $2::interval
				where message_id = $1
			`, message, contracts.DeliveryDuplicateWindow-tc.left); err != nil {
				t.Fatal(err)
			}
			mine, adopted, err := outbox.adoptAttempt(ctx, intent)
			if err != nil || !mine || adopted != (tc.left > 0) {
				t.Fatalf("adopt selected legacy row: mine=%t adopted=%t error=%v, window remaining %s", mine, adopted, err, tc.left)
			}
			if !adopted {
				return
			}
			var originalCreated, now time.Time
			if err := rig.database.Pool.QueryRow(ctx, `
				select created_at, now() from message_deliveries where message_id = $1 and attempt = 1
			`, message).Scan(&originalCreated, &now); err != nil {
				t.Fatalf("read the older writer's attempt time: %v", err)
			}
			load := func() model.DeliveryIntent {
				t.Helper()
				selected, err := outbox.loadDuePassIntents(ctx, false, nil)
				if err != nil || len(selected) != 1 || selected[0].PostID != message {
					t.Fatalf("the pass selected %+v, %v; want the adopted message %s", selected, err, message)
				}
				return selected[0]
			}
			first := load()
			if first.GivesUp() || first.FirstTriedAt != nil || first.ControllerDelivery != contracts.ControllerDeliveryDeliberate {
				t.Fatalf("within the old sender's window, the pass selected %+v; want a deliberate intent still eligible to send", first)
			}
			if got, want := first.RetryDeadline(originalCreated, now), originalCreated.Add(contracts.DeliveryDuplicateWindow); !got.Equal(want) {
				t.Fatalf("the adopted intent's send deadline = %s, want the original duplicate window ending at %s", got, want)
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				with age_intent as (
					update delivery_intents set created_at = created_at - interval '2 minutes'
					where post_id = $1 returning post_id
				)
				update message_deliveries set created_at = created_at - interval '2 minutes'
				where message_id = (select post_id from age_intent)
			`, message); err != nil {
				t.Fatalf("age the adopted attempt past its original dedupe window: %v", err)
			}
			if got := load(); !got.GivesUp() || got.FirstTriedAt != nil {
				t.Fatalf("after the old sender's dedupe window, the pass selected %+v; want expiry despite no first try on the adopted intent", got)
=======
// TestTheAdoptionTakesNoAttemptAnIntentCameToNameAfterItsRead: the adoption reads two owed attempts,
// and before it takes either, an intent of one kind or the other is committed for the first, under
// that attempt's own lapsed claim. The adoption writes no second intent for it and leaves its claim
// as it was. It takes the other attempt, which nothing names.
func TestTheAdoptionTakesNoAttemptAnIntentCameToNameAfterItsRead(t *testing.T) {
	t.Parallel()
	const named, unnamed = "s-named-after-the-read", "s-still-unnamed"
	for _, row := range []struct{ kind, reason string }{
		{model.IntentPostComment, model.IntentReasonMention},
		{model.IntentPostMessage, model.IntentReasonDirect},
	} {
		t.Run("a "+row.kind+" intent", func(t *testing.T) {
			t.Parallel()
			rig := newRelayRig(t, newStandInListener(t, nil, nil))
			post := seedMessageAttempt(t, rig.database, named, 2*model.DeliveryClaimLapse)
			other := seedMessageAttempt(t, rig.database, unnamed, 2*model.DeliveryClaimLapse)
			before := commentAttempt(t, rig.database, post, "session:"+named, 1)
			var committed error
			between := storetest.NewCommitBetweenReads(adoptionRead)
			between.Arm(func() {
				_, committed = rig.database.Pool.Exec(t.Context(), `
					insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at)
					select $2, comment_id, target, attempt, $3, $4, delivery, $5, claimed_at from comment_deliveries where comment_id = $1
				`, post, row.kind, named, row.reason, post+":steer")
			})
			deps := rig.deps(t)
			deps.IntentStore = tracedStore(t, rig.database, between)

			took, lost, err := holding(t, deps).adoptOldBuildAttempts(t.Context(), unfenced{})
			if err != nil || lost {
				t.Fatalf("the adoption failed (%v) or lost the hold (%t)", err, lost)
			}
			if !between.Fired() || committed != nil {
				t.Fatalf("the intent was committed after the adoption's read %t (%v), want it committed there", between.Fired(), committed)
			}
			if adopted := intentsOfPost(t, rig.database, other); took != 1 || len(adopted) != 1 {
				t.Errorf("the adoption took %d attempts, and the unnamed one has the intents %+v; want that one alone taken", took, adopted)
			}
			if intents := intentsOfPost(t, rig.database, post); len(intents) != 1 || intents[0].PostKind != row.kind {
				t.Errorf("the named attempt has the intents %+v, want the %s intent alone", intents, row.kind)
			}
			if after := commentAttempt(t, rig.database, post, "session:"+named, 1); after.claimedAt == nil || !after.claimedAt.Equal(*before.claimedAt) {
				t.Errorf("the named attempt's claim moved from %v to %v, want it as its intent holds it", before.claimedAt, after.claimedAt)
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
			}
		})
	}
}

// TestSteadyWakesDoNotPutOffTheAdoption: every pass arms the timer again, so an adoption that only
// the timer could start would wait for ever behind wakes that come faster. The clock is moved
// without firing a timer, so what adopts here is a woken pass.
func TestSteadyWakesDoNotPutOffTheAdoption(t *testing.T) {
	t.Parallel()
	const session = "s-old-under-load"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	// While an intent waits on its back-off, each pass reports the wait it read, which is how this
	// test reads that a pass has ended (afterIntentPassArmed).
	const later = "s-later"
	waiting := seedMessageAttempt(t, rig.database, later, 0)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into delivery_intents (
			post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, next_attempt_at
		)
		values ('message', $1, $2, 1, $3, 'direct', 'steer', $4, now() + interval '1 hour')
	`, waiting, "session:"+later, later, waiting+":steer"); err != nil {
		t.Fatalf("seed the intent that is due in an hour: %v", err)
	}

	timers := clocktest.New(time.Time{})
	outbox := New(rig.deps(t))
	outbox.clock = timers
	ended := make(chan struct{}, 1)
	setAfterIntentPassArmed(t, outbox, func(time.Duration) {
		select {
		case ended <- struct{}{}:
		default:
		}
	})
	awaitPass := func(what string) {
		t.Helper()
		waitFor(t, what, func() bool {
			select {
			case <-ended:
				return true
			default:
				return false
			}
		})
	}
	atRest := restReading(t, outbox)
	t.Cleanup(runOn(t, outbox))
	atRest("the holder resting after the pass of its first hold")
	awaitPass("the hold's first pass, which adopts, to end")

	old := seedMessageAttempt(t, rig.database, session, model.DeliveryClaimLapse+model.DeliveryClaimLapse/2)
	const wakes = 6
	for range wakes {
		select {
		case <-ended:
		default:
		}
		outbox.signalIntents()
		awaitPass("a woken pass to end")
		timers.StepWall(adoptEvery / 4)
	}
	waitFor(t, "the attempt an old build left to be adopted under steady wakes", func() bool {
		return len(intentsOfPost(t, rig.database, old)) == 1
	})
	awaitIntentSettled(t, rig.database, intentsOfPost(t, rig.database, old)[0].ID)
	if sends := listener.sendsUnder(old + ":steer"); len(sends) != 1 {
		t.Fatalf("the stand-in took %v for the adopted attempt, want one send", sends)
	}
}

type slowAdoptionRead struct {
	storetest.StatementArgsRecorder
	timers  *clocktest.Fake
	took    time.Duration
	failing atomic.Bool
}

func (s *slowAdoptionRead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = s.StatementArgsRecorder.TraceQueryStart(ctx, conn, data)
	if !strings.Contains(data.SQL, adoptionRead) {
		return ctx
	}
	s.timers.StepWall(s.took)
	if s.failing.Load() {
		ended, end := context.WithCancel(ctx)
		end()
		return ended
	}
	return ctx
}

// TestAFailedAdoptionRunsAgainSoonAndHoldsUpNoSend: a pass whose adoption fails relays nothing. So
// while the adoption keeps failing, passes between its tries still send what is due, also when each
// failure takes longer than adoptRetry, as one that ends at a statement timeout does. Once it can
// work again, the old attempt waits for adoptRetry and not for adoptEvery.
func TestAFailedAdoptionRunsAgainSoonAndHoldsUpNoSend(t *testing.T) {
	t.Parallel()
	const oldSession, newSession = "s-old-after-failure", "s-new-beside-failure"
	listener := newStandInListener(t, map[string]string{oldSession: answersStored, newSession: answersStored}, nil)
	rig := newRelayRig(t, listener)
	old := seedMessageAttempt(t, rig.database, oldSession, 2*model.DeliveryClaimLapse)
	due := seedMessageAttempt(t, rig.database, newSession, 2*model.DeliveryClaimLapse)

	timers := clocktest.New(time.Time{})
	reads := &slowAdoptionRead{timers: timers, took: 30 * time.Second}
	reads.failing.Store(true)
	deps := rig.deps(t)
	deps.IntentStore = tracedStore(t, rig.database, reads)
	outbox := New(deps)
	outbox.clock = timers
	failed := make(chan struct{})
	var once sync.Once
	setAfterIntentPassArmed(t, outbox, func(time.Duration) { once.Do(func() { close(failed) }) })
	atRest := restReading(t, outbox)
	t.Cleanup(runOn(t, outbox))
	waitFor(t, "the first pass, whose adoption fails, to end", func() bool {
		select {
		case <-failed:
			return true
		default:
			return false
		}
	})

	atRest("the holder resting, whose start wakes the pass no more")

	// The insert's notice wakes one pass, a retry.BaseDelay after the failure.
	timers.StepWall(retry.BaseDelay)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into delivery_intents (
			post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, next_attempt_at
		)
		values ('message', $1, $2, 1, $3, 'direct', 'steer', $4, now())
	`, due, "session:"+newSession, newSession, due+":steer"); err != nil {
		t.Fatalf("seed the intent that is due: %v", err)
	}
	awaitIntentSettled(t, rig.database, intentsOfPost(t, rig.database, due)[0].ID)
	if sends := listener.sendsUnder(due + ":steer"); len(sends) != 1 {
		t.Fatalf("the stand-in took %v for the due intent while the adoption fails, want one send", sends)
	}
	if got := intentsOfPost(t, rig.database, old); len(got) != 0 {
		t.Fatalf("the old attempt has the intents %+v while the adoption cannot read, want none", got)
	}

	reads.failing.Store(false)
	timers.StepWall(adoptRetry - retry.BaseDelay)
	outbox.signalIntents()
	waitFor(t, "the old attempt to be adopted adoptRetry after the failure", func() bool {
		return len(intentsOfPost(t, rig.database, old)) == 1
	})
	awaitIntentSettled(t, rig.database, intentsOfPost(t, rig.database, old)[0].ID)
	if sends := listener.sendsUnder(old + ":steer"); len(sends) != 1 {
		t.Fatalf("the stand-in took %v for the adopted attempt, want one send", sends)
	}
}
