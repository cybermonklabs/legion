package outbox

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const mentionSupersededText = "superseded by a later attempt of this mention; it may already have been delivered"

// TestARelayGivesUpAnIntentAfterADay: a mention whose sends fail in the transport is tried again on
// the outbox's back-off until the end of its first day, holding its key meanwhile. The stand-in
// answers the mention with HTTP 503. A later direct message to the same session on the issue waits
// for the mention's retry. After expiry it sends, and a Retry of the expired mention sends under a
// new attempt without changing the first attempt's failure.
func TestARelayGivesUpAnIntentAfterADay(t *testing.T) {
	t.Parallel()
	const session = "s-day"
	listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
	rig := newRelayRig(t, listener)
	timers := clocktest.New(time.Time{})
	_, atRest := rig.runRelay(t, timers)

	comment := rig.mention(t, "s-day, while the listener is down.", nil, "session:"+session)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	awaitFailedTry(t, rig.database, intent.ID, 1)

	later := writeDebtTestMessage(t, rig, "session:"+session, "A later word for s-day.")
	waitFor(t, "the later message on the issue's topic family", func() bool {
		return rig.published.tookOn(contracts.DispatchIssueSubject("TT", relayIssue, "message.created"), *later.EventID)
	})
	atRest("the holder resting after reading the later message behind the mention")
	if sends := listener.sendsUnder(later.DedupeID); len(sends) != 0 {
		t.Fatalf("the listener took %v for the later message while the mention ahead of it waits", sends)
	}

	dueIntent(t, rig.database, intent.ID)
	awaitFiring(t, timers, "the mention's second try", func() bool {
		return intentByID(t, rig.database, intent.ID).AttemptCount >= 2
	})
	atRest("the holder resting after the mention's second try")
	if retried := intentByID(t, rig.database, intent.ID); retried.State != model.IntentPending || retried.NextAttemptAt == nil {
		t.Fatalf("after a second transport failure inside the day the intent reads %+v, want it pending and backed off", retried)
	}
	if sends := listener.sendsUnder(later.DedupeID); len(sends) != 0 {
		t.Fatalf("the listener took %v for the later message after the earlier mention's retry", sends)
	}

	ageIntent(t, rig.database, intent.ID, model.IntentMaxRetryAge)
	dueIntent(t, rig.database, intent.ID)
	awaitFiring(t, timers, "the mention's expiry pass", func() bool {
		return intentByID(t, rig.database, intent.ID).State != model.IntentPending
	})
	given := intentByID(t, rig.database, intent.ID)
	if given.State != model.IntentFailed || given.LastError == nil || !strings.Contains(*given.LastError, "service starting") {
		t.Fatalf("the expired intent reads %+v (last error %v), want failed with the listener's last answer", given, given.LastError)
	}
	if attempt := commentAttempt(t, rig.database, comment, "session:"+session, 1); attempt.state != model.DeliveryStateFailed ||
		attempt.failure == nil || !strings.Contains(*attempt.failure, "service starting") {
		t.Fatalf("the mention's attempt reads %s with error %v, want failed with the listener's words", attempt.state, attempt.failure)
	}

	listener.answer(session, answersStored)
	dueIntent(t, rig.database, later.ID)
	awaitFiring(t, timers, "the later direct message to "+session+" after the mention's expiry", func() bool {
		return intentByID(t, rig.database, later.ID).State == model.IntentSent
	})
	if sends := listener.sendsUnder(later.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
		t.Fatalf("the released direct message took sends %v, want one stored send", sends)
	}

	ended := commentAttempt(t, rig.database, comment, "session:"+session, 1)
	if attempt := createdAttempt(t, "the Retry of the mention that ended", dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		map[string]any{"delivery": "steer", "target": "session:" + session})); attempt != 2 {
		t.Fatalf("the Retry of the mention that ended opened attempt %d, want 2", attempt)
	}
	if retried := awaitIntentSettled(t, rig.database, intentsOfPost(t, rig.database, comment)[1].ID); retried.State != model.IntentSent {
		t.Errorf("the Retry of the mention that ended settled as %+v, want sent", retried)
	}
	if first := commentAttempt(t, rig.database, comment, "session:"+session, 1); first.state != ended.state || columnText(first.failure) != columnText(ended.failure) {
		t.Errorf("once the Retry was sent, attempt 1 reads %s with error %q, want %s with its own error %q", first.state, columnText(first.failure), ended.state, columnText(ended.failure))
	}
}

// TestARetryIsSentAtOnceBesideAPendingAttempt: a person's Retry is sent at once, beside an earlier
// attempt of the same delivery that is waiting out a back-off (dispatch://INFRA-7343, plan v9, W1,
// D2's newest rule and W4's intent pass). The stand-in answers s-retry's sends 503, so attempt 1's
// intent fails its first try and is backed off; the outbox runs resting on a timer clock nothing
// moves, so only a wake sends anything. The stand-in then takes sends, and the person retries in
// the same mode: attempt 2's intent is sent by the intent pass the Retry's insert woke (its
// dispatch_delivery_intents notice), with no timer moved. For a mention, whose
// comment's event the outbox has not published or an older build's outbox has published, attempt 1
// then settles as the base's supersedeCommentDelivery settles it, failed with the superseded text
// and its claim given back, sending nothing, and its intent is refused. For a message, attempt 1
// is sent after attempt 2 under the same key and reads duplicate.
func TestARetryIsSentAtOnceBesideAPendingAttempt(t *testing.T) {
	t.Parallel()
	const session = "s-retry"
	for _, row := range []struct {
		name      string
		published bool
	}{
		{name: "a mention whose event the outbox has not published"},
		{name: "a mention whose event an older build's outbox published", published: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
			rig := newRelayRig(t, listener)
			timers := clocktest.New(time.Time{})
			_, atRest := rig.runRelay(t, timers)
			target := "session:" + session
			comment := rig.mention(t, "s-retry, a mention retried beside its first attempt.", nil, target)
			first := requireCommittedIntents(t, rig.database, comment, 1)[0]
			awaitFailedTry(t, rig.database, first.ID, 1)
			atRest("the holder resting with attempt 1 backed off")
			if row.published {
				created := eventOfPost(t, rig.database, "comment.created", comment)
				if _, err := rig.database.Pool.Exec(ctx, `
					update event_delivery_state set published_at = now(), next_attempt_at = null where id = $1
				`, created); err != nil {
					t.Fatalf("publish the comment's event as an older build's outbox records it: %v", err)
				}
			}

			listener.answer(session, answersStored)
			retried := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
				map[string]any{"delivery": "steer", "target": target})
			if attempt := createdAttempt(t, "the mention's Retry", retried); attempt != 2 {
				t.Fatalf("the Retry opened attempt %d, want 2 beside attempt 1, which is pending", attempt)
			}
			intents := intentsOfPost(t, rig.database, comment)
			if len(intents) != 2 || intents[1].Attempt != 2 || intents[1].DedupeID != first.DedupeID+":2" {
				t.Fatalf("after the Retry the comment holds the intents %+v, want attempt 2's beside attempt 1's, its dedupe id %q and the attempt's number",
					intents, first.DedupeID)
			}
			second := awaitIntentSettled(t, rig.database, intents[1].ID)
			if second.State != model.IntentSent {
				t.Fatalf("the Retry's intent settled as %+v, want sent", second)
			}

			dueIntent(t, rig.database, first.ID)
			awaitFiring(t, timers, "attempt 1 settled once the Retry was sent", func() bool {
				return commentAttempt(t, rig.database, comment, target, 1).state != model.DeliveryStatePending
			})
			attempt := commentAttempt(t, rig.database, comment, target, 1)
			if attempt.state != model.DeliveryStateFailed || attempt.failure == nil || *attempt.failure != mentionSupersededText || attempt.claimedAt != nil {
				t.Fatalf("attempt 1 reads %s with error %v and claim %v, want failed with %q and no claim",
					attempt.state, attempt.failure, attempt.claimedAt, mentionSupersededText)
			}
			if receipts := commentReceipts(t, rig.database, comment, target, 1); receipts != 1 {
				t.Fatalf("the log holds %d receipts of attempt 1, want the one its settle appends", receipts)
			}
			if settled := awaitIntentSettled(t, rig.database, first.ID); settled.State != model.IntentRefused {
				t.Fatalf("attempt 1's intent settled as %+v, want refused: a later attempt delivered the mention", settled)
			}
			taken := sendsAnsweredOtherThan(
				slices.Concat(listener.sendsUnder(first.DedupeID), listener.sendsUnder(second.DedupeID)), sendOutage)
			if len(taken) != 1 || taken[0].attempt != 2 || taken[0].answered != sendStored {
				t.Fatalf("once the stand-in took sends it took %v, want attempt 2's alone, stored", taken)
			}
		})
	}

	t.Run("a message retried in the same mode", func(t *testing.T) {
		t.Parallel()
		listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
		rig := newRelayRig(t, listener)
		timers := clocktest.New(time.Time{})
		_, atRest := rig.runRelay(t, timers)
		message := rig.directMessage(t, session, "s-retry, a message retried beside its first attempt.")
		first := requireCommittedIntents(t, rig.database, message, 1)[0]
		if key := message + ":steer"; first.DedupeID != key {
			t.Fatalf("the message's intent carries the dedupe id %q, want the attempt's own key %q (plan v9, D2)", first.DedupeID, key)
		}
		awaitFailedTry(t, rig.database, first.ID, 1)
		atRest("the holder resting with attempt 1 backed off")

		listener.answer(session, answersStored)
		retried := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/messages/"+message+"/deliveries", map[string]any{"delivery": "steer"})
		if attempt := createdAttempt(t, "the message's Retry", retried); attempt != 2 {
			t.Fatalf("the Retry opened attempt %d, want 2 beside attempt 1, which is pending", attempt)
		}
		intents := intentsOfPost(t, rig.database, message)
		if len(intents) != 2 || intents[1].Attempt != 2 || intents[1].DedupeID != first.DedupeID {
			t.Fatalf("after the Retry the message holds the intents %+v, want attempt 2's beside attempt 1's, of the dedupe id %q",
				intents, first.DedupeID)
		}
		if second := awaitIntentSettled(t, rig.database, intents[1].ID); second.State != model.IntentSent {
			t.Fatalf("the Retry's intent settled as %+v, want sent", second)
		}

		dueIntent(t, rig.database, first.ID)
		awaitFiring(t, timers, "attempt 1 sent after the Retry", func() bool {
			return messageAttempt(t, rig.database, message, 1).state != model.DeliveryStatePending
		})
		if attempt := messageAttempt(t, rig.database, message, 1); attempt.state != model.DeliveryStateSent || !attempt.duplicate {
			t.Fatalf("attempt 1 reads %s (duplicate %t, error %v), want sent and duplicate: the Retry landed under the same key",
				attempt.state, attempt.duplicate, attempt.failure)
		}
		taken := sendsAnsweredOtherThan(listener.sendsUnder(first.DedupeID), sendOutage)
		if len(taken) != 2 || taken[0].attempt != 2 || taken[0].answered != sendStored || taken[1].attempt != 1 || taken[1].answered != sendDuplicate {
			t.Fatalf("once the stand-in took sends it took %v, want attempt 2's stored and then attempt 1's answered duplicate", taken)
		}
		if lane := listener.lanes.of(session); countOfCopies(lane, sendOf(first.DedupeID)) != 1 {
			t.Fatalf("%s's subject holds %+v, want the message once", session, lane)
		}
		if settled := intentByID(t, rig.database, first.ID); settled.State != model.IntentSent {
			t.Fatalf("attempt 1's intent settled as %+v, want sent by its answer", settled)
		}
	})
}

func takeLapsedMentionAsPerson(t *testing.T, rig *relayRig, intent model.DeliveryIntent) {
	t.Helper()
	written, err := rig.database.Pool.Exec(t.Context(), `
		with claimed as (
			update comment_deliveries set claimed_at = now(), requested_by = '{"kind":"user","id":"alice"}'
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and claimed_at < now() - $5::interval
			returning claimed_at
		)
		update delivery_intents set claimed_at = claimed.claimed_at, next_attempt_at = null
		from claimed
		where id = $4 and state = 'pending'
	`, intent.PostID, intent.Target, intent.Attempt, intent.ID, model.DeliveryClaimLapse)
	if err != nil || written.RowsAffected() != 1 {
		t.Fatalf("take the lapsed mention claim: %v, wrote %d intent rows", err, written.RowsAffected())
	}
}

func TestDeliberateIntentWaitsForAnEarlierMentionRetriedBeforeClaim(t *testing.T) {
	t.Parallel()
	const session = "s-mention-promoted-before-claim"
	const target = "session:" + session
	for _, tc := range []struct {
		name    string
		batch   bool
		message bool
	}{
		{name: "pass_mention_then_mention"},
		{name: "batch_mention_then_message", batch: true, message: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := rig.database.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			firstPost := rig.mention(t, "The earlier mention.", nil, target)
			var nextPost string
			if tc.message {
				nextPost = createdID(t, "later deliberate message", dispatchAs(t, rig.handler, http.MethodPost,
					"/api/v1/issues/"+relayIssue+"/messages", map[string]any{"target": target, "delivery": "steer", "body": "Later."}))
			} else {
				nextPost = rig.mention(t, "The later deliberate mention.", nil, target)
			}
			first := requireCommittedIntents(t, rig.database, firstPost, 1)[0]
			next := requireCommittedIntents(t, rig.database, nextPost, 1)[0]
			if first.EventID == nil || next.EventID == nil || first.EventOwner == "" || first.EventOwner != next.EventOwner ||
				first.Target != target || next.Target != target || first.EventSeq >= next.EventSeq || next.ClaimedAt == nil {
				t.Fatalf("want ordered intents of one owner and target with a claim on the later intent, got %+v and %+v", first, next)
			}
			exec(`update delivery_intents set claimed_at = now() - $2::interval where id = $1`, first.ID, 2*model.DeliveryClaimLapse)
			exec(`update comment_deliveries set requested_by = '{"kind":"system","id":"dispatch"}',
				claimed_at = (select claimed_at from delivery_intents where id = $2)
				where comment_id = $1 and target = $3 and attempt = $4`, firstPost, first.ID, target, first.Attempt)
			if !tc.batch {
				exec(`update events set published_at = now() where id in ($1, $2)`, *first.EventID, *next.EventID)
			}

			firstEntered, nextEntered := make(chan struct{}, 1), make(chan struct{}, 1)
			resumeFirst, resumeNext := make(chan struct{}), make(chan struct{})
			var firstPaused, nextPaused, nextReturned atomic.Bool
			deps := rig.deps(t)
			deps.Intents = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
				var entered chan<- struct{}
				var resume <-chan struct{}
				switch {
				case intent.ID == first.ID && firstPaused.CompareAndSwap(false, true):
					entered, resume = firstEntered, resumeFirst
				case intent.ID == next.ID && nextPaused.CompareAndSwap(false, true):
					entered, resume = nextEntered, resumeNext
					defer nextReturned.Store(true)
				}
				if entered != nil {
					entered <- struct{}{}
					select {
					case <-resume:
					case <-ctx.Done():
						return model.IntentOutcome{}, ctx.Err()
					}
				}
				return rig.relay(ctx, intent, turn, fence)
			}
			box := holding(t, deps)
			run := func() error {
				if tc.batch {
					end, err := scanBatch(ctx, box.deps, unfenced{}, box.instance)
					if err == nil && (end.fenced || end.natsLost) {
						err = fmt.Errorf("event batch ended %+v", end)
					}
					return err
				}
				_, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, false)
				if failed || fenced {
					return fmt.Errorf("intent pass failed=%t fenced=%t", failed, fenced)
				}
				return nil
			}
			finished := make(chan error, 1)
			go func() { finished <- run() }()
			testwait.Receive(t, "earlier routine admission before claim", firstEntered)
			testwait.Receive(t, "later deliberate admission before claim", nextEntered)
			takeLapsedMentionAsPerson(t, rig, first)
			retried := requireCommittedIntents(t, rig.database, firstPost, 1)[0]
			if retried.ID != first.ID || retried.DedupeID != first.DedupeID || retried.ClaimedAt == nil ||
				retried.ControllerDelivery != contracts.ControllerDeliveryDeliberate {
				t.Fatalf("the older writer left %+v, want the same pending intent and key in the deliberate lane", retried)
			}
			close(resumeNext)
			waitFor(t, "the later relay to return or renew its claim while the earlier relay is paused", func() bool {
				read := intentByID(t, rig.database, next.ID)
				return nextReturned.Load() || (read.ClaimedAt != nil && !read.ClaimedAt.Equal(*next.ClaimedAt))
			})
			got := intentByID(t, rig.database, next.ID)
			if got.State != model.IntentPending || got.FirstTriedAt != nil || got.AttemptCount != 0 ||
				got.ClaimedAt == nil || !got.ClaimedAt.Equal(*next.ClaimedAt) ||
				len(listener.sendsUnder(next.DedupeID)) != 0 {
				t.Fatalf("the later intent crossed the earlier committed Retry: state=%+v sends=%v", got, listener.sendsUnder(next.DedupeID))
			}
			close(resumeFirst)
			if err := testwait.Receive(t, "first stale pass to return", finished); err != nil {
				t.Fatal(err)
			}
			if tc.batch {
				dueNow(t, rig.database, *first.EventID)
				dueNow(t, rig.database, *next.EventID)
			}
			if err := run(); err != nil {
				t.Fatal(err)
			}
			rig.requireSentInOrder(t, session, []model.DeliveryIntent{first, next})
		})
	}
}

// TestADeliveredRetryLeavesTheLaterPostsFree: once a Retry of a mention is delivered, in the same
// mode or in another, the attempt it overtook holds back no later mention of that session, though
// it stays pending for the rest of its back-off, here an hour. The later mention, which its event's
// batch sends, and then a Retry of it, which the intent pass sends, go out with no timer moved.
func TestADeliveredRetryLeavesTheLaterPostsFree(t *testing.T) {
	t.Parallel()
	const session, target = "s-retried", "session:s-retried"
	for _, mode := range []string{"steer", "btw"} {
		t.Run("retried in "+mode, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
			rig := newRelayRig(t, listener)
			_, atRest := rig.runRelay(t, clocktest.New(time.Time{}))
			comment := rig.mention(t, "s-retried, a mention whose Retry is delivered first.", nil, target)
			first := requireCommittedIntents(t, rig.database, comment, 1)[0]
			awaitFailedTry(t, rig.database, first.ID, 1)
			atRest("the holder resting with attempt 1 backed off")
			if _, err := rig.database.Pool.Exec(t.Context(), `
				with held as (
					update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1 returning event_id
				)
				update event_delivery_state set next_attempt_at = now() + interval '1 hour'
				where id = (select event_id from held) and published_at is null
			`, first.ID); err != nil {
				t.Fatalf("back attempt 1 and its event off for an hour: %v", err)
			}
			listener.answer(session, answersStored)
			retried := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
				map[string]any{"delivery": mode, "target": target})
			if attempt := createdAttempt(t, "the mention's Retry", retried); attempt != 2 {
				t.Fatalf("the Retry opened attempt %d, want 2 beside attempt 1", attempt)
			}
			if settled := awaitIntentSettled(t, rig.database, intentsOfPost(t, rig.database, comment)[1].ID); settled.State != model.IntentSent {
				t.Fatalf("the Retry's intent settled as %+v, want sent", settled)
			}

			laterComment := rig.mention(t, "s-retried, a later mention.", nil, target)
			later := intentsOfPost(t, rig.database, laterComment)
			if len(later) != 1 {
				t.Fatalf("the later mention committed the intents %+v, want 1", later)
			}
			if settled := awaitIntentSettled(t, rig.database, later[0].ID); settled.State != model.IntentSent {
				t.Errorf("the later mention's intent settled as %+v, want sent", settled)
			}
			createdAttempt(t, "the later mention's Retry", dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+laterComment+"/deliveries",
				map[string]any{"delivery": mode, "target": target}))
			if settled := awaitIntentSettled(t, rig.database, intentsOfPost(t, rig.database, laterComment)[1].ID); settled.State != model.IntentSent {
				t.Errorf("the later mention's Retry settled as %+v, want sent", settled)
			}
			if waiting := intentByID(t, rig.database, first.ID); waiting.State != model.IntentPending {
				t.Errorf("attempt 1's intent reads %+v, want it pending still, in its back-off", waiting)
			}
		})
	}
}

// TestADeliveredRetryFreesTheFormerHoldersCopy: a role moves to another session after the first
// attempt of its mention failed for the moment, and a Retry reaches the new holder. The former
// holder is owed the comment as the issue's claimant, and no attempt will bring it: its copy goes
// out with the event's next try, under the first attempt's key, which its host holds if that
// attempt landed. The event is then published, and the first attempt settles with no send.
func TestADeliveredRetryFreesTheFormerHoldersCopy(t *testing.T) {
	t.Parallel()
	const role, former, holder = "r-moved", "s-former-holder", "s-new-holder"
	const target = "role:" + role
	listener := newStandInListener(t, map[string]string{former: answersOutage, holder: answersStored}, map[string]string{role: former})
	rig := newRelayRig(t, listener)
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: former})
	timers := clocktest.New(time.Time{})
	_, atRest := rig.runRelay(t, timers)
	comment := rig.mention(t, "Whoever holds r-moved, a word.", nil, target)
	first := requireCommittedIntents(t, rig.database, comment, 1)[0]
	created := eventOfPost(t, rig.database, "comment.created", comment)
	awaitFailedTry(t, rig.database, first.ID, 1)
	atRest("the former holder resting with attempt 1 backed off")
	if session := commentAttemptSession(t, rig.database, comment, target, 1); session == nil || *session != former {
		t.Fatalf("attempt 1 names the session %v, want %s, which held the role", session, former)
	}

	tries := len(listener.sendsUnder(first.DedupeID))
	listener.moveRole(role, holder)
	retried := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		map[string]any{"delivery": "steer", "target": target})
	if attempt := createdAttempt(t, "the mention's Retry", retried); attempt != 2 {
		t.Fatalf("the Retry opened attempt %d, want 2 beside attempt 1", attempt)
	}
	if settled := awaitIntentSettled(t, rig.database, intentsOfPost(t, rig.database, comment)[1].ID); settled.State != model.IntentSent {
		t.Fatalf("the Retry's intent settled as %+v, want sent", settled)
	}
	listener.answer(former, answersStored)
	awaitFiring(t, timers, "the comment's event published", func() bool {
		return publishedAt(t, rig.database, created) != nil
	})

	lane := listener.lanes.of(former)
	if copies := countOfCopies(lane, envelopeKey(created)); copies != 1 {
		t.Fatalf("%s's subject holds %d copies of the comment's event (%+v), want 1", former, copies, lane)
	}
	if key, want := lane[indexOf(lane, envelopeKey(created))].key, contracts.AgentSendDedupeKey(former, first.DedupeID); key != want {
		t.Errorf("%s's copy goes under %q, want attempt 1's key %q", former, key, want)
	}
	awaitFiring(t, timers, "attempt 1's intent settled", func() bool {
		return intentByID(t, rig.database, first.ID).State != model.IntentPending
	})
	if sends := listener.sendsUnder(first.DedupeID); len(sends) != tries {
		t.Errorf("attempt 1 was sent %d times (%+v), want the %d from before the Retry, which delivered the mention", len(sends), sends, tries)
	}
}

// TestARetryKeepsTheCopyOfTheEditThatAddedTheMention: an edit adds a mention of a role, so attempt
// 1 is on the edit's event, and a Retry's attempt is on the comment's own. Both events then carry
// the mention, and their texts differ. The issue's claimant, which does not get the mention, is
// owed a copy of each: attempt 1's key is the edit's alone, whatever became of that attempt, since
// a host drops the second copy it reads under one key. The claimant takes neither an earlier
// mention of it nor its copy of an earlier ordinary comment until the Retry is sent, and those
// hold its copies back: the mention its deliberate copies, the ordinary comment its routine ones.
func TestARetryKeepsTheCopyOfTheEditThatAddedTheMention(t *testing.T) {
	t.Parallel()
	const role, claimant, holder, named = "r-added", "s-claimant", "s-holder", "s-named"
	const target = "role:" + role
	for _, row := range []struct{ name, attempt, intent string }{
		{name: "attempt 1 was never tried"},
		{name: "attempt 1 names the claimant", attempt: `session_id = '` + claimant + `'`},
		{name: "attempt 1 failed with no session", attempt: `state = 'failed'`, intent: `state = 'failed', settled_at = now()`},
		{name: "attempt 1 failed at the claimant", attempt: `state = 'failed', session_id = '` + claimant + `'`, intent: `state = 'failed', settled_at = now()`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, map[string]string{claimant: answersOutage, holder: answersStored, named: answersStored},
				map[string]string{role: holder})
			rig := newRelayRig(t, listener)
			claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: claimant})
			earlier := requireCommittedIntents(t, rig.database, rig.mention(t, "First this.", nil, "session:"+claimant), 1)[0]
			ordinary := eventOfPost(t, rig.database, "comment.created", rig.mention(t, "An ordinary word on the issue.", nil))
			comment := rig.mention(t, "Please look.", nil, "session:"+named)
			created := eventOfPost(t, rig.database, "comment.created", comment)
			if edited := dispatchAs(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment,
				map[string]any{"body": "Please look, [reviewer](dispatch://role/" + role + ")."}); edited.Code != http.StatusOK {
				t.Fatalf("edit the comment: status=%d body=%s", edited.Code, edited.Body.String())
			}
			first := requireCommittedIntents(t, rig.database, comment, 2)[1]
			if first.Target != target || *first.EventID == created {
				t.Fatalf("the edit committed the intent %+v, want one of %s on an event of its own", first, target)
			}
			retried := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
				map[string]any{"delivery": "steer", "target": target})
			if attempt := createdAttempt(t, "the mention's Retry", retried); attempt != 2 {
				t.Fatalf("the Retry opened attempt %d, want 2 beside attempt 1", attempt)
			}
			second := intentsOfPost(t, rig.database, comment)[2]
			if *second.EventID != created {
				t.Fatalf("the Retry's intent is on event %d, want the comment's own, %d", *second.EventID, created)
			}
			if row.attempt != "" {
				execOne(t, rig, "leave attempt 1 so", `update comment_deliveries set `+row.attempt+` where comment_id = $1 and target = $2 and attempt = 1`, comment, target)
			}
			if row.intent != "" {
				execOne(t, rig, "leave its intent so", `update delivery_intents set `+row.intent+` where id = $1`, first.ID)
			}

			timers := clocktest.New(time.Time{})
			rig.published.setRefuse(func(item contracts.Envelope) error {
				if item.Topic == contracts.LegacyAgentSubject(claimant) && item.EventID == envelopeKey(ordinary) {
					return errHeldBack
				}
				return nil
			})
			rig.runRelayOn(t, rig.admittedDeps(t), timers)
			awaitFailedTry(t, rig.database, earlier.ID, 1)
			waitFor(t, "the ordinary comment's copy to the claimant failed and backed off", func() bool {
				attempts, due := nextAttempt(t, rig.database, ordinary)
				return attempts >= 1 && due != nil
			})
			if settled := awaitIntentSettled(t, rig.database, second.ID); settled.State != model.IntentSent {
				t.Fatalf("the Retry's intent settled as %+v, want sent", settled)
			}
			if copies := countOfCopies(listener.lanes.of(claimant), envelopeKey(created)); copies != 0 {
				t.Fatalf("the claimant has %d copies of the comment already, want its earlier deliveries to hold them back", copies)
			}
			rig.published.setRefuse(nil)
			dueNow(t, rig.database, ordinary)
			listener.answer(claimant, answersStored)
			awaitFiring(t, timers, "both events published", func() bool {
				return publishedAt(t, rig.database, created) != nil && publishedAt(t, rig.database, *first.EventID) != nil
			})

			lane := listener.lanes.of(claimant)
			if comments, edits := countOfCopies(lane, envelopeKey(created)), countOfCopies(lane, envelopeKey(*first.EventID)); comments != 1 || edits != 1 {
				t.Fatalf("the claimant's subject holds %d copies of the comment and %d of its edit, want 1 of each (%+v)", comments, edits, lane)
			}
			if key, want := lane[indexOf(lane, envelopeKey(*first.EventID))].key, contracts.AgentSendDedupeKey(claimant, first.DedupeID); key != want {
				t.Errorf("the edit's copy goes under %q, want attempt 1's key %q", key, want)
			}
		})
	}
}

// TestAFormerHoldersCopyDoesNotWaitForARetryThatCannotGetThrough: attempt 1 names the role's former
// holder and failed for the moment, and the Retry's attempt cannot reach the new one. The relay
// sends attempt 1 no more while the Retry is pending, so the former holder's copy goes out rather
// than wait for it, under its event's own key. Once the Retry has failed for good, the relay sends
// attempt 1 again, and the listener keeps the mention for the role's new holder.
func TestAFormerHoldersCopyDoesNotWaitForARetryThatCannotGetThrough(t *testing.T) {
	t.Parallel()
	const role, former, holder = "r-moved", "s-former-holder", "s-new-holder"
	const target = "role:" + role
	listener := newStandInListener(t, map[string]string{former: answersOutage, holder: answersOutage}, map[string]string{role: former})
	rig := newRelayRig(t, listener)
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: former})
	broker := startMentionCopyBroker(t)
	authority := roleRig{client: broker, conn: broker.Connection(), database: rig.database}
	authority.serveDeliveryAuthority(t, nil)
	type automaticCopies interface {
		PublishAutomaticEnvelope(context.Context, string, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error)
	}
	deps := rig.deps(t)
	deps.Publisher = struct {
		*lanePublisher
		automaticCopies
	}{rig.published, broker}
	deps.ControllerDeliveryGate = true
	timers := clocktest.New(time.Time{})
	_, atRest := rig.runRelayOn(t, deps, timers)
	comment := rig.mention(t, "Whoever holds r-moved, a word.", nil, target)
	first := requireCommittedIntents(t, rig.database, comment, 1)[0]
	created := eventOfPost(t, rig.database, "comment.created", comment)
	awaitFailedTry(t, rig.database, first.ID, 1)
	atRest("the former holder resting with attempt 1 backed off")
	listener.moveRole(role, holder)
	retried := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		map[string]any{"delivery": "steer", "target": target})
	if attempt := createdAttempt(t, "the mention's Retry", retried); attempt != 2 {
		t.Fatalf("the Retry opened attempt %d, want 2 beside attempt 1", attempt)
	}
	second := intentsOfPost(t, rig.database, comment)[1]
	awaitFailedTry(t, rig.database, second.ID, 1)
	if session := commentAttemptSession(t, rig.database, comment, target, 2); session == nil || *session != holder {
		t.Fatalf("attempt 2 names the session %v, want %s, which holds the role", session, holder)
	}

	awaitFiring(t, timers, "the comment's event published", func() bool {
		return publishedAt(t, rig.database, created) != nil
	})

	for _, intent := range []string{first.ID, second.ID} {
		if waiting := intentByID(t, rig.database, intent); waiting.State != model.IntentPending {
			t.Errorf("the intent %+v settled, want both attempts pending while neither session can be reached", waiting)
		}
	}
	subject := contracts.LegacyAgentSubject(former)
	copy, err := broker.LastStoredMessage(t.Context(), subject)
	if err != nil {
		t.Fatalf("read the former holder's admitted comment copy: %v", err)
	}
	if item, count := envelopeOf(t, copy), storedCopies(t, broker, subject); count != 1 ||
		item.EventID != envelopeKey(created) || item.DispatchDeliveryClass() != contracts.ControllerDeliveryRoutine {
		t.Errorf("%s's subject holds %d copies, newest %+v, want just the routine comment %d", former, count, item, created)
	}

	listener.answer(former, answersStored)
	ageIntent(t, rig.database, second.ID, model.IntentSendWindow)
	dueIntent(t, rig.database, second.ID)
	awaitFiring(t, timers, "the Retry given up", func() bool {
		return intentByID(t, rig.database, second.ID).State == model.IntentFailed
	})
	dueIntent(t, rig.database, first.ID)
	awaitFiring(t, timers, "attempt 1 settled once the Retry was given up", func() bool {
		return intentByID(t, rig.database, first.ID).State != model.IntentPending
	})
	if settled := intentByID(t, rig.database, first.ID); settled.State != model.IntentKept {
		t.Errorf("attempt 1's intent reads %+v, want it kept for %s", settled, holder)
	}
	if lane := listener.lanes.of(holder); countOfCopies(lane, sendOf(first.DedupeID)) != 1 {
		t.Errorf("%s's subject holds %+v, want attempt 1's mention once", holder, lane)
	}
	if lane := listener.lanes.of(former); countOfCopies(lane, sendOf(first.DedupeID)) != 0 {
		t.Errorf("%s's subject holds %+v, want the comment's copy alone", former, lane)
	}
}

// TestACommentsCopyDoesNotWaitForTheMentionItsEditAdded: an edit adds a mention of a role, a Retry
// of it failed at the holder of that time, and the issue's claimant holds the role now. The relay
// sends attempt 1 only with the edit's event, which comes after the comment's on the claimant's
// chain, so the comment's copy goes out first and the mention follows it.
func TestACommentsCopyDoesNotWaitForTheMentionItsEditAdded(t *testing.T) {
	t.Parallel()
	const role, claimant, former, named = "r-added", "s-claimant", "s-former-holder", "s-named"
	const target = "role:" + role
	listener := newStandInListener(t, map[string]string{claimant: answersStored, former: answersStored, named: answersStored},
		map[string]string{role: claimant})
	rig := newRelayRig(t, listener)
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: claimant})
	comment := rig.mention(t, "Please look.", nil, "session:"+named)
	created := eventOfPost(t, rig.database, "comment.created", comment)
	if edited := dispatchAs(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment,
		map[string]any{"body": "Please look, [reviewer](dispatch://role/" + role + ")."}); edited.Code != http.StatusOK {
		t.Fatalf("edit the comment: status=%d body=%s", edited.Code, edited.Body.String())
	}
	first := requireCommittedIntents(t, rig.database, comment, 2)[1]
	retried := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		map[string]any{"delivery": "steer", "target": target})
	if attempt := createdAttempt(t, "the mention's Retry", retried); attempt != 2 {
		t.Fatalf("the Retry opened attempt %d, want 2 beside attempt 1", attempt)
	}
	second := intentsOfPost(t, rig.database, comment)[2]
	if *first.EventID == created || *second.EventID != created {
		t.Fatalf("attempt 1 is on event %d and the Retry on %d, want the edit's and the comment's, %d", *first.EventID, *second.EventID, created)
	}
	execOne(t, rig, "leave the Retry failed at the former holder",
		`update comment_deliveries set state = 'failed', session_id = $3 where comment_id = $1 and target = $2 and attempt = 2`, comment, target, former)
	execOne(t, rig, "leave its intent so", `update delivery_intents set state = 'failed', settled_at = now() where id = $1`, second.ID)

	timers := clocktest.New(time.Time{})
	rig.runRelayOn(t, rig.admittedDeps(t), timers)
	awaitFiring(t, timers, "both events published", func() bool {
		return publishedAt(t, rig.database, created) != nil && publishedAt(t, rig.database, *first.EventID) != nil
	})

	if settled := awaitIntentSettled(t, rig.database, first.ID); settled.State != model.IntentSent {
		t.Errorf("the mention's intent settled as %+v, want sent", settled)
	}
	lane := listener.lanes.of(claimant)
	if comments, mentions := countOfCopies(lane, envelopeKey(created)), countOfCopies(lane, sendOf(first.DedupeID)); comments != 1 || mentions != 1 {
		t.Fatalf("the claimant's subject holds %d copies of the comment and %d of its mention, want 1 of each (%+v)", comments, mentions, lane)
	}
	if indexOf(lane, envelopeKey(created)) > indexOf(lane, sendOf(first.DedupeID)) {
		t.Errorf("the mention came before the comment's copy (%+v)", lane)
	}
}
