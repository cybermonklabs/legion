package outbox

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// mentionSupersededText is the cause an attempt is settled with when a later attempt of the same
// mention delivered the comment in its place (api's mentionSupersededError).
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
// intent's creation and its first try are put a day back, which is how the database's clock moved
// a day ahead reads them, so the intent was first tried within its day and keeps the day's bound
// (model.DeliveryIntent.Bound). The expiry pass records the intent and its attempt failed with the
// last error, without another send, and the key is released: the later message reaches s-day.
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

	if _, err := rig.database.Pool.Exec(ctx, `
		update delivery_intents set created_at = created_at - interval '1 day', first_tried_at = first_tried_at - interval '1 day'
		where id = $1
	`, intent.ID); err != nil {
		t.Fatalf("move the intent's creation and its first try a day back: %v", err)
	}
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

// retriedPost is a post to s-retry whose attempt 1 waits, by what wrote it: an issue comment's
// mention, a direct post, or a message of the build before release 1.
type retriedPost struct {
	name  string
	write func(t *testing.T, rig *relayRig) string
}

const retriedSession = "s-retry"

var retriedPosts = []retriedPost{
	{"an issue comment's mention", func(t *testing.T, rig *relayRig) string {
		return rig.mention(t, "s-retry, a mention retried beside its first attempt.", nil, "session:"+retriedSession)
	}},
	{"a direct post", func(t *testing.T, rig *relayRig) string {
		return rig.directMessage(t, retriedSession, "s-retry, a direct post retried beside its first attempt.")
	}},
	{"an old message", func(t *testing.T, rig *relayRig) string {
		return rig.baseDirectMessage(t, retriedSession, "s-retry, an old message retried beside its first attempt.")
	}},
}

// retry is alice's Retry of post in mode, and answers the intent of the attempt it opened, which it
// holds to the number and the key of attempt 2.
func (rig *relayRig) retry(t *testing.T, post, mode string) model.DeliveryIntent {
	t.Helper()
	target := "session:" + retriedSession
	retried := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
		map[string]any{"delivery": mode, "target": target})
	if attempt := createdAttempt(t, "the Retry", retried); attempt != 2 {
		t.Fatalf("the Retry opened attempt %d, want 2 beside attempt 1, which waits", attempt)
	}
	for _, intent := range intentsOfPost(t, rig.database, post) {
		if intent.PostKind == model.IntentPostComment && intent.Attempt == 2 {
			if key := post + ":" + target + ":steer:2"; intent.DedupeID != key || intent.Delivery != mode {
				t.Fatalf("the Retry's intent goes in %s under %q, want %s under %q", intent.Delivery, intent.DedupeID, mode, key)
			}
			return intent
		}
	}
	t.Fatalf("the Retry committed no intent of attempt 2: %+v", intentsOfPost(t, rig.database, post))
	return model.DeliveryIntent{}
}

// requireNeverSent fails t unless attempt 1 of post and its intent first are settled as an attempt a
// later one delivered in its place, with no send the listener took.
func (rig *relayRig) requireNeverSent(t *testing.T, post string, first model.DeliveryIntent) {
	t.Helper()
	target := "session:" + retriedSession
	attempt := commentAttempt(t, rig.database, post, target, 1)
	if attempt.state != model.DeliveryStateFailed || attempt.failure == nil || *attempt.failure != mentionSupersededText || attempt.claimedAt != nil {
		t.Errorf("attempt 1 reads %s with error %v and claim %v, want failed with %q and no claim",
			attempt.state, attempt.failure, attempt.claimedAt, mentionSupersededText)
	}
	if receipts := commentReceipts(t, rig.database, post, target, 1); receipts != 1 {
		t.Errorf("the log holds %d receipts of attempt 1, want the one its settle appends", receipts)
	}
	if settled := awaitIntentSettled(t, rig.database, first.ID); settled.State != model.IntentRefused {
		t.Errorf("attempt 1's intent settled as %+v, want refused: a later attempt delivered the post", settled)
	}
	if taken := sendsAnsweredOtherThan(rig.listener.sendsUnder(first.DedupeID), sendOutage); len(taken) != 0 {
		t.Errorf("the stand-in took %v under attempt 1's key, want nothing", taken)
	}
}

// TestARetryIsSentAtOnceBesideAPendingAttempt: a person's Retry is sent at once under a key of its
// own, beside an earlier attempt that waits out a back-off, and the earlier attempt is not sent once
// the Retry was. The stand-in answers s-retry's sends 503, so attempt 1's intent fails its first try
// and is backed off; the outbox runs resting on a timer clock nothing moves, so only a wake sends
// anything. The stand-in then takes sends, and the person retries in the same mode: attempt 2's
// intent is sent by the intent pass the Retry's insert woke, with no timer moved.
func TestARetryIsSentAtOnceBesideAPendingAttempt(t *testing.T) {
	t.Parallel()
	for _, row := range append([]retriedPost{
		{"a mention whose event an older build's outbox published", func(t *testing.T, rig *relayRig) string {
			comment := retriedPosts[0].write(t, rig)
			awaitFailedTry(t, rig.database, requireCommittedIntents(t, rig.database, comment, 1)[0].ID, 1)
			if _, err := rig.database.Pool.Exec(context.Background(), `
				update events set published_at = now(), next_attempt_at = null where id = $1
			`, eventOfPost(t, rig.database, "comment.created", comment)); err != nil {
				t.Fatalf("publish the comment's event as an older build's outbox records it: %v", err)
			}
			return comment
		}},
	}, retriedPosts...) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, map[string]string{retriedSession: answersOutage}, nil)
			rig := newRelayRig(t, listener)
			timers := clocktest.New(time.Time{})
			_, atRest := rig.runRelay(t, timers)
			post := row.write(t, rig)
			first := requireCommittedIntents(t, rig.database, post, 1)[0]
			awaitFailedTry(t, rig.database, first.ID, 1)
			atRest("the holder resting with attempt 1 backed off")

			listener.answer(retriedSession, answersStored)
			second := rig.retry(t, post, "steer")
			if settled := awaitIntentSettled(t, rig.database, second.ID); settled.State != model.IntentSent {
				t.Fatalf("the Retry's intent settled as %+v, want sent", settled)
			}
			if taken := listener.sendsUnder(second.DedupeID); len(taken) != 1 || taken[0].attempt != 2 || taken[0].answered != sendStored {
				t.Fatalf("the stand-in took %v under the Retry's key, want attempt 2 stored once", taken)
			}

			dueIntent(t, rig.database, first.ID)
			awaitFiring(t, timers, "attempt 1 settled once the Retry was sent", func() bool {
				return commentAttempt(t, rig.database, post, "session:"+retriedSession, 1).state != model.DeliveryStatePending
			})
			rig.requireNeverSent(t, post, first)
		})
	}
}

// If this test fails because it is brittle, delete it.
//
// TestADeliveredRetryLeavesTheLaterPostsFree: once a Retry delivered a post, in the same mode or in
// another, the attempt it overtook holds back no later post to that session, though it stays pending
// for the rest of its back-off, here an hour. The next post is sent with no timer moved. The
// mention's rows hold it for the batch of the later event, whose issue has the earlier event
// unpublished; the others for the intent pass, which orders posts that no batch does. A lane that
// waits for the overtaken attempt sends the next post an hour later.
func TestADeliveredRetryLeavesTheLaterPostsFree(t *testing.T) {
	t.Parallel()
	for _, row := range retriedPosts {
		for _, mode := range []string{"steer", "btw"} {
			t.Run(row.name+", retried in "+mode, func(t *testing.T) {
				t.Parallel()
				listener := newStandInListener(t, map[string]string{retriedSession: answersOutage}, nil)
				rig := newRelayRig(t, listener)
				_, atRest := rig.runRelay(t, clocktest.New(time.Time{}))
				post := row.write(t, rig)
				first := requireCommittedIntents(t, rig.database, post, 1)[0]
				awaitFailedTry(t, rig.database, first.ID, 1)
				atRest("the holder resting with attempt 1 backed off")
				if _, err := rig.database.Pool.Exec(context.Background(), `
					with held as (
						update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1 returning event_id
					)
					update events set next_attempt_at = now() + interval '1 hour'
					where id = (select event_id from held) and published_at is null
				`, first.ID); err != nil {
					t.Fatalf("back attempt 1 and its event off for an hour: %v", err)
				}
				listener.answer(retriedSession, answersStored)
				if settled := awaitIntentSettled(t, rig.database, rig.retry(t, post, mode).ID); settled.State != model.IntentSent {
					t.Fatalf("the Retry's intent settled as %+v, want sent", settled)
				}

				next := intentsOfPost(t, rig.database, row.write(t, rig))
				if len(next) != 1 {
					t.Fatalf("the next post committed %d delivery intents (%+v), want 1", len(next), next)
				}
				if settled := awaitIntentSettled(t, rig.database, next[0].ID); settled.State != model.IntentSent {
					t.Errorf("the next post's intent settled as %+v, want sent", settled)
				}
				if waiting := intentByID(t, rig.database, first.ID); waiting.State != model.IntentPending {
					t.Errorf("attempt 1's intent reads %+v, want it pending: the row held no back-off", waiting)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
//
// TestAnAttemptWaitsBehindALaterOneThatWaitsToo: while a Retry waits out a back-off, the attempt it
// overtook stays pending and is not sent, though its own back-off ran out first; once the Retry is
// sent, it is settled with no send. A pass that read the earlier attempt hands the session both. The
// rows hold it for a Retry in the same mode and in another, and for an old message, whose attempt 1
// is a message's intent and its Retry a comment's.
func TestAnAttemptWaitsBehindALaterOneThatWaitsToo(t *testing.T) {
	t.Parallel()
	for _, row := range retriedPosts {
		for _, mode := range []string{"steer", "btw"} {
			t.Run(row.name+", retried in "+mode, func(t *testing.T) {
				t.Parallel()
				listener := newStandInListener(t, map[string]string{retriedSession: answersOutage}, nil)
				rig := newRelayRig(t, listener)
				timers := clocktest.New(time.Time{})
				outbox, atRest := rig.runRelay(t, timers)
				post := row.write(t, rig)
				first := requireCommittedIntents(t, rig.database, post, 1)[0]
				awaitFailedTry(t, rig.database, first.ID, 1)
				second := rig.retry(t, post, mode)
				awaitFailedTry(t, rig.database, second.ID, 1)
				atRest("the holder resting with both attempts backed off")

				if _, err := rig.database.Pool.Exec(context.Background(), `
					update events set published_at = coalesce(published_at, now()), next_attempt_at = null where payload ->> 'id' = $1
				`, post); err != nil {
					t.Fatalf("publish the post's event: %v", err)
				}
				dueIntent(t, rig.database, first.ID)
				if due, read := dueIntentOf(t, outbox, first.ID); read {
					t.Errorf("the pass reads attempt 1's intent %+v while attempt 2 waits, want it held", due)
				}
				if attempt := commentAttempt(t, rig.database, post, "session:"+retriedSession, 1); attempt.state != model.DeliveryStatePending {
					t.Errorf("attempt 1 reads %s with error %v while attempt 2 waits, want it left pending", attempt.state, attempt.failure)
				}

				listener.answer(retriedSession, answersStored)
				dueIntent(t, rig.database, second.ID)
				awaitFiring(t, timers, "attempt 1 settled once the Retry was sent", func() bool {
					return commentAttempt(t, rig.database, post, "session:"+retriedSession, 1).state != model.DeliveryStatePending
				})
				if settled := intentByID(t, rig.database, second.ID); settled.State != model.IntentSent {
					t.Errorf("the Retry's intent settled as %+v, want sent", settled)
				}
				rig.requireNeverSent(t, post, first)
			})
		}
	}
}
