package outbox

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// mentionSupersededText is the cause the base settles an attempt with when a later attempt of the
// same mention delivered the comment in its place (api's mentionSupersededError, written by
// supersedeCommentDelivery), which the relay writes for an older mention intent a Retry's intent
// delivered (plan v9, the outcome table).
const mentionSupersededText = "not sent: a later attempt of this mention superseded it"

// TestARelayGivesUpAnIntentAfterADay: a mention whose sends fail in the transport is tried again on
// the outbox's back-off for a day, holding its key meanwhile, and is then given up
// (dispatch://INFRA-7343, R2's Design, "the relay tries one intent at most 24 h"; plan v9, W1 and the
// outcome table's transport row). The stand-in answers every send to s-day 503, as a listener that
// is not up does. s-day holds issue T-1, so a person's later message on it goes to s-day's subject
// as the claimant's copy, on the mention's key. The outbox runs resting on a timer clock nothing
// moves but the test. The mention's first try fails and is backed off with its error recorded; the
// later message reaches the issue's topic family and not s-day, behind the mention; the mention's
// next try, once its back-off runs out, fails and is backed off again. Then the clock moves: the
// intent's creation is put a day back, which is how the database's clock moved a day ahead reads
// it. The expiry pass records the intent and its attempt failed with the last error, without
// another send, and the key is released: the later message reaches s-day.
func TestARelayGivesUpAnIntentAfterADay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-day"
	listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
	rig := newRelayRig(t, listener)
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: session})
	timers := clocktest.New(time.Time{})
	_, atRest := rig.runRelay(t, timers)

	comment := rig.mention(t, "s-day, while the listener is down.", nil, "session:"+session)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	awaitFailedTry(t, rig.database, intent.ID, 1)

	later := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new(relayIssue), Body: "A later word for s-day."},
	})
	waitFor(t, "the later message on the issue's topic family", func() bool {
		return rig.published.tookOn(contracts.LegacyDispatchIssueSubject(relayIssue, "message.created"), later.ID)
	})
	atRest("the holder resting after reading the later message behind the mention")
	if lane := listener.lanes.of(session); indexOf(lane, envelopeKey(later.ID)) >= 0 {
		t.Fatalf("%s's subject holds %+v, want no copy of the later message %d while the mention ahead of it is retried", session, lane, later.ID)
	}

	dueIntent(t, rig.database, intent.ID)
	awaitFiring(t, timers, "the mention's second try", func() bool {
		return intentByID(t, rig.database, intent.ID).AttemptCount >= 2
	})
	atRest("the holder resting after the mention's second try")
	if retried := intentByID(t, rig.database, intent.ID); retried.State != model.IntentPending || retried.NextAttemptAt == nil {
		t.Fatalf("after a second transport failure inside the day the intent reads %+v, want it pending and backed off", retried)
	}
	if lane := listener.lanes.of(session); indexOf(lane, envelopeKey(later.ID)) >= 0 {
		t.Fatalf("%s's subject holds %+v, want no copy of the later message %d while the mention ahead of it is retried", session, lane, later.ID)
	}

	ageIntent(t, rig.database, intent.ID)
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

	if _, err := rig.database.Pool.Exec(ctx, `update events set next_attempt_at = now() where id = $1 and published_at is null`, later.ID); err != nil {
		t.Fatalf("make the later message due: %v", err)
	}
	awaitFiring(t, timers, "the later message on "+session+"'s subject once the mention gave its key up", func() bool {
		return indexOf(listener.lanes.of(session), envelopeKey(later.ID)) >= 0
	})
}

// TestARetryIsSentAtOnceBesideAPendingAttempt: a person's Retry is sent at once, beside an earlier
// attempt of the same delivery that is waiting out a back-off (dispatch://INFRA-7343, plan v9, W1,
// D2's newest rule and W4's intent pass). The stand-in answers s-retry's sends 503, so attempt 1's
// intent fails its first try and is backed off; the outbox runs resting on a timer clock nothing
// moves, so only a wake sends anything. The stand-in then takes sends, and the person retries in
// the same mode: attempt 2's intent, of the same dedupe id, is sent by the intent pass the Retry's
// insert woke (its dispatch_delivery_intents notice), with no timer moved. For a mention, whose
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
					update events set published_at = now(), next_attempt_at = null where id = $1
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
			if len(intents) != 2 || intents[1].Attempt != 2 || intents[1].DedupeID != first.DedupeID {
				t.Fatalf("after the Retry the comment holds the intents %+v, want attempt 2's beside attempt 1's, of the dedupe id %q",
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
				t.Fatalf("attempt 1 reads %s with error %v and claim %v, want failed with %q and no claim, as supersedeCommentDelivery settles it",
					attempt.state, attempt.failure, attempt.claimedAt, mentionSupersededText)
			}
			if receipts := commentReceipts(t, rig.database, comment, target, 1); receipts != 1 {
				t.Fatalf("the log holds %d receipts of attempt 1, want the one its settle appends", receipts)
			}
			if settled := awaitIntentSettled(t, rig.database, first.ID); settled.State != model.IntentRefused {
				t.Fatalf("attempt 1's intent settled as %+v, want refused: a later attempt delivered the mention", settled)
			}
			taken := sendsAnsweredOtherThan(listener.sendsUnder(first.DedupeID), sendOutage)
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
			response := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+firstPost+"/deliveries",
				map[string]any{"target": target, "delivery": first.Delivery})
			if attempt := createdAttempt(t, "the earlier mention's Retry", response); attempt != first.Attempt {
				t.Fatalf("Retry opened attempt %d, want the original attempt %d", attempt, first.Attempt)
			}
			retried := requireCommittedIntents(t, rig.database, firstPost, 1)[0]
			if retried.ID != first.ID || retried.DedupeID != first.DedupeID || retried.ClaimedAt == nil {
				t.Fatalf("the Retry left %+v, want the same pending intent and dedupe key", retried)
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
