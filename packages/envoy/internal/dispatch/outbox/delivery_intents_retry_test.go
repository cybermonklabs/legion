package outbox

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The reason of an attempt that a later one delivered in the place of, over what the post is
// (retriedPost.what): one that nobody tried was not sent, and the send of any other can have landed.
const (
	untriedSupersededFormat = "not sent: a later attempt of this %s superseded it"
	triedSupersededFormat   = "superseded by a later attempt of this %s; it may already have been delivered"
)

// TestARelayGivesUpAnIntentAfterADay: a mention whose sends fail in the transport is tried again on
// the outbox's back-off for a day, holding its key meanwhile, and is then given up: first tried
// inside its first day, its bound is a day after its commit (model.DeliveryIntent.RetryDeadline).
// The stand-in answers every send to s-day 503, as a listener that is not up does. s-day holds
// issue T-1, so a person's later message on it goes to s-day's subject as the claimant's copy, on
// the mention's key. The outbox runs resting on a timer clock nothing moves but the test. The
// mention's first try fails and is backed off with its error recorded; the later message reaches
// the issue's topic family and not s-day, behind the mention; the mention's next try, once its
// back-off runs out, fails and is backed off again. Then the clock moves: the intent's creation
// and its first try are put a day back, which is how the database's clock moved a day ahead reads
// them. The expiry pass records the intent and its attempt failed with the last error, without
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

	if _, err := rig.database.Pool.Exec(ctx, `update events set next_attempt_at = now() where id = $1 and published_at is null`, later.ID); err != nil {
		t.Fatalf("make the later message due: %v", err)
	}
	awaitFiring(t, timers, "the later message on "+session+"'s subject once the mention gave its key up", func() bool {
		return indexOf(listener.lanes.of(session), envelopeKey(later.ID)) >= 0
	})

	ended := commentAttempt(t, rig.database, comment, "session:"+session, 1)
	listener.answer(session, answersStored)
	if attempt := createdAttempt(t, "the Retry of the mention that ended", dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		map[string]any{"delivery": "steer", "target": "session:" + session})); attempt != 2 {
		t.Fatalf("the Retry of the mention that ended opened attempt %d, want 2", attempt)
	}
	if retried := awaitIntentSettled(t, rig.database, intentsOfPost(t, rig.database, comment)[1].ID); retried.State != model.IntentSent {
		t.Errorf("the Retry of the mention that ended settled as %+v, want sent", retried)
	}
	if first := commentAttempt(t, rig.database, comment, "session:"+session, 1); first.state != ended.state || *first.failure != *ended.failure {
		t.Errorf("once the Retry was sent, attempt 1 reads %s with error %q, want %s with its own error %q", first.state, *first.failure, ended.state, *ended.failure)
	}
}

// retriedPost is a post to s-retry whose attempt 1 waits, by what wrote it: an issue comment's
// mention, a direct post, or a message of the build before release 1. what is the word for it in the
// reason of an attempt that a later one overtook.
type retriedPost struct {
	name  string
	what  string
	write func(t *testing.T, rig *relayRig) string
}

const retriedSession = "s-retry"

var retriedPosts = []retriedPost{
	{"an issue comment's mention", "mention", func(t *testing.T, rig *relayRig) string {
		return rig.mention(t, "s-retry, a mention retried beside its first attempt.", nil, "session:"+retriedSession)
	}},
	{"a direct post", "post", func(t *testing.T, rig *relayRig) string {
		return rig.directMessage(t, retriedSession, "s-retry, a direct post retried beside its first attempt.")
	}},
	{"an old message", "post", func(t *testing.T, rig *relayRig) string {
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

// requireNeverSent fails t unless attempt 1 of post and its intent first are settled for reason, as
// an attempt a later one delivered in its place, with no send the listener took.
func (rig *relayRig) requireNeverSent(t *testing.T, post string, first model.DeliveryIntent, reason string) {
	t.Helper()
	target := "session:" + retriedSession
	attempt := commentAttempt(t, rig.database, post, target, 1)
	if attempt.state != model.DeliveryStateFailed || attempt.failure == nil || *attempt.failure != reason || attempt.claimedAt != nil {
		t.Errorf("attempt 1 reads %s with error %v and claim %v, want failed with %q and no claim",
			attempt.state, attempt.failure, attempt.claimedAt, reason)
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
		{"a mention whose event an older build's outbox published", "mention", func(t *testing.T, rig *relayRig) string {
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
			rig.requireNeverSent(t, post, first, fmt.Sprintf(triedSupersededFormat, row.what))
		})
	}
}

// An attempt that nobody tried before a later one delivered the post says that it was not sent. The
// Retry is written before the outbox runs, so the relay never sends the attempt that it overtook.
func TestAnAttemptOvertakenBeforeItsFirstTrySaysItWasNotSent(t *testing.T) {
	t.Parallel()
	for _, row := range retriedPosts {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, map[string]string{retriedSession: answersStored}, nil)
			rig := newRelayRig(t, listener)
			post := row.write(t, rig)
			first := requireCommittedIntents(t, rig.database, post, 1)[0]
			second := rig.retry(t, post, "steer")

			rig.runRelay(t, nil)

			if settled := awaitIntentSettled(t, rig.database, second.ID); settled.State != model.IntentSent {
				t.Fatalf("the Retry's intent settled as %+v, want sent", settled)
			}
			awaitIntentSettled(t, rig.database, first.ID)
			rig.requireNeverSent(t, post, first, fmt.Sprintf(untriedSupersededFormat, row.what))
		})
	}
}

// If this test fails because it is brittle, delete it.
//
// TestADeliveredRetryLeavesTheLaterPostsFree: once a Retry delivered a post, in the same mode or in
// another, the attempt it overtook holds back no later post to that session, though it stays pending
// for the rest of its back-off, here an hour. The next post, and then a Retry of it, which the intent
// pass sends, go out with no timer moved. The mention's rows hold the next post for the batch of the
// later event, whose issue has the earlier event unpublished; the others for the intent pass, which
// orders posts that no batch does. A lane that waits for the overtaken attempt sends the next post an
// hour later.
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

				nextPost := row.write(t, rig)
				next := intentsOfPost(t, rig.database, nextPost)
				if len(next) != 1 {
					t.Fatalf("the next post committed %d delivery intents (%+v), want 1", len(next), next)
				}
				if settled := awaitIntentSettled(t, rig.database, next[0].ID); settled.State != model.IntentSent {
					t.Errorf("the next post's intent settled as %+v, want sent", settled)
				}
				if settled := awaitIntentSettled(t, rig.database, rig.retry(t, nextPost, mode).ID); settled.State != model.IntentSent {
					t.Errorf("the next post's Retry settled as %+v, want sent", settled)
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
				rig.requireNeverSent(t, post, first, fmt.Sprintf(triedSupersededFormat, row.what))
			})
		}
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
// a host drops the second copy it reads under one key.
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
			rig.runRelay(t, timers)
			awaitFailedTry(t, rig.database, earlier.ID, 1)
			if settled := awaitIntentSettled(t, rig.database, second.ID); settled.State != model.IntentSent {
				t.Fatalf("the Retry's intent settled as %+v, want sent", settled)
			}
			if copies := countOfCopies(listener.lanes.of(claimant), envelopeKey(created)); copies != 0 {
				t.Fatalf("the claimant has %d copies of the comment already, want its earlier delivery to hold them back", copies)
			}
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
	timers := clocktest.New(time.Time{})
	_, atRest := rig.runRelay(t, timers)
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
	if copies := countOfCopies(listener.lanes.of(former), envelopeKey(created)); copies != 1 {
		t.Errorf("%s's subject holds %d copies of the comment's event (%+v), want 1", former, copies, listener.lanes.of(former))
	}

	listener.answer(former, answersStored)
	ageIntent(t, rig.database, second.ID, model.IntentMaxRetryAge)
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
	rig.runRelay(t, timers)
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
