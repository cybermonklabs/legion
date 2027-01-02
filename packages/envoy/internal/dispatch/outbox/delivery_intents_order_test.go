package outbox

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAMentionAfterAnEarlierEventOfTheIssueReachesTheSessionAfterIt: a session takes an issue's
// events in the issue's order, a mention among them, whatever the outbox's batches do side by side
// (dispatch://INFRA-7343, R2, "in the order of the event's owner"; F-dispatch-server-386's proof;
// plan v9, W1). s-order holds issue T-1 and wrote a comment on it, so a person's reply to that
// comment goes to s-order's subject as a reply addressed to it, a deliberate copy, which holds a
// deliberate mention behind it as an ordinary copy does not (copyrule.DeliberateHolder). That copy
// is held back: its publish fails once, and its event is backed off for the rest of the test. A
// comment of T-1 mentioning s-order is then written through the API, which commits the mention's
// intent; the outbox, running its concurrentBatches batches side by side as it does in production,
// reads the comment, publishes it to the issue's topic family and rests with the mention unsent,
// since the mention's key is s-order's subject and the earlier event still owes that key. Once the
// earlier copy is let through and its back-off runs out, s-order's subject holds the earlier event
// before the mention.
func TestAMentionAfterAnEarlierEventOfTheIssueReachesTheSessionAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	listener := newStandInListener(t, map[string]string{"s-order": answersStored}, nil)
	rig := newRelayRig(t, listener)
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: "s-order"})
	subject := contracts.LegacyAgentSubject("s-order")
	alice := model.Actor{Kind: "user", ID: "alice"}
	thread := seedComment(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: "s-order"}, "s-order's word on T-1.", nil)
	const reply = "An earlier word for s-order."
	earlier := appendCommentEvent(t, rig.database, rig.broker, "comment.created", alice, model.Comment{
		ID: seedComment(t, rig.database, relayIssue, alice, reply, &thread), Body: reply, ReplyTo: &thread,
	})
	var holding atomic.Bool
	holding.Store(true)
	rig.published.setRefuse(func(item contracts.Envelope) error {
		if holding.Load() && item.Topic == subject && item.EventID == envelopeKey(earlier.ID) {
			return errHeldBack
		}
		return nil
	})

	// The earlier event's first batch, which fails its copy to s-order and backs it off, and then
	// the outbox run resting on a timer clock nothing moves until the test does.
	outbox := New(rig.admittedDeps(t))
	check := recordAttemptMoment(t, rig.database)
	holdRow(t, rig.database, outbox.instance)
	outbox.scan(ctx, unfenced{})
	check(earlier.ID)
	backOffIn(t, rig.database, earlier.ID, 1, stagedAhead)
	timers := clocktest.New(time.Time{})
	stop, atRest := runResting(t, outbox, timers)
	t.Cleanup(stop)

	comment := rig.mention(t, "s-order, after the earlier word.", nil, "session:s-order")
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	created := eventOfPost(t, rig.database, "comment.created", comment)
	waitFor(t, "the comment's event on the issue's topic family", func() bool {
		return rig.published.tookOn(contracts.DispatchIssueSubject("TT", relayIssue, "comment.created"), created)
	})
	atRest("the holder resting after reading the comment against the earlier event's back-off")
	key := model.CommentMentionIdempotencyKey(comment, "session:s-order", "steer", 1)
	if sends := listener.sendsUnder(key); len(sends) > 0 {
		t.Fatalf("the mention was sent (%v) while the earlier event of T-1 still owed s-order's subject: it would reach s-order before that event", sends)
	}
	if held := intentByID(t, rig.database, intent.ID); held.State != model.IntentPending {
		t.Fatalf("the mention's intent reads %+v while the earlier event owed its key, want it pending", held)
	}

	holding.Store(false)
	if _, err := rig.database.Pool.Exec(ctx, `update event_delivery_state set next_attempt_at = now() where id = any($1) and published_at is null`,
		[]int64{earlier.ID, created}); err != nil {
		t.Fatalf("make the earlier event and the comment due: %v", err)
	}
	awaitFiring(t, timers, "the earlier event published and the mention's intent settled", func() bool {
		return publishedAt(t, rig.database, earlier.ID) != nil && intentByID(t, rig.database, intent.ID).State != model.IntentPending
	})
	lane := listener.lanes.of("s-order")
	first, mention := indexOf(lane, envelopeKey(earlier.ID)), indexOf(lane, sendOf(key))
	if first < 0 || mention < 0 || first > mention || countOfCopies(lane, sendOf(key)) != 1 {
		t.Fatalf("s-order's subject holds %+v, want the earlier event %d, then the mention once", lane, earlier.ID)
	}
	if settled := intentByID(t, rig.database, intent.ID); settled.State != model.IntentSent {
		t.Fatalf("the mention's intent settled as %+v, want sent", settled)
	}
}

// TestARoleMentionReachesTheHolderAtDeliveryNotTheHolderAtTheWrite: a role's mention goes to the
// session that holds the role when the relay sends it, not the one that held it when the comment
// was written (dispatch://INFRA-7343, R2, "a role intent reaches the holder at delivery"; plan v9,
// W1, D1). The comment mentioning role:r-moves is written while s-holder-one holds the role, with
// no relay running; the claim then moves to s-holder-two, and the relay runs: s-holder-two's
// subject takes the mention, under the mention's key, s-holder-one's takes nothing, and the
// attempt names s-holder-two.
func TestARoleMentionReachesTheHolderAtDeliveryNotTheHolderAtTheWrite(t *testing.T) {
	t.Parallel()
	const role, first, second = "r-moves", "s-holder-one", "s-holder-two"
	listener := newStandInListener(t, map[string]string{first: answersStored, second: answersStored}, map[string]string{role: first})
	rig := newRelayRig(t, listener)
	comment := rig.mention(t, "Whoever holds r-moves, a word.", nil, "role:"+role)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	if intent.Target != "role:"+role || intent.Addressee != role {
		t.Fatalf("the role mention's intent is %+v, want target role:%s and addressee %s", intent, role, role)
	}

	listener.moveRole(role, second)
	rig.runRelay(t, nil)
	settled := awaitIntentSettled(t, rig.database, intent.ID)
	created := eventOfPost(t, rig.database, "comment.created", comment)
	waitFor(t, fmt.Sprintf("the comment's event %d published", created), func() bool { return publishedAt(t, rig.database, created) != nil })

	key := model.CommentMentionIdempotencyKey(comment, "role:"+role, "steer", 1)
	if lane := listener.lanes.of(second); countOfCopies(lane, sendOf(key)) != 1 ||
		lane[indexOf(lane, sendOf(key))].key != contracts.AgentSendDedupeKey(second, key) {
		t.Fatalf("%s, who holds the role at delivery, holds %+v, want the mention once under %q (the stand-in took %v)",
			second, lane, contracts.AgentSendDedupeKey(second, key), listener.allSends())
	}
	if lane := listener.lanes.of(first); countOfCopies(lane, sendOf(key)) != 0 {
		t.Fatalf("%s, who held the role at the write, holds %+v, want no copy of the mention", first, lane)
	}
	for _, send := range listener.sendsUnder(key) {
		if send.session != second || send.role != role {
			t.Fatalf("the relay sent %v, want each send to %s marked with the role %s", send, second, role)
		}
	}
	attempt := commentAttempt(t, rig.database, comment, "role:"+role, 1)
	if attempt.state != model.DeliveryStateSent || attempt.sessionID == nil || *attempt.sessionID != second {
		t.Fatalf("the mention's attempt reads %s naming %v, want sent naming %s", attempt.state, attempt.sessionID, second)
	}
	if settled.State != model.IntentSent {
		t.Fatalf("the role mention's intent settled as %+v, want sent", settled)
	}
}

func TestPostIntentCopyRefusesAnInvalidStoredClaimant(t *testing.T) {
	t.Parallel()
	const valid, dotted = "s-mentioned", "TT.victim"
	const dottedSubject = "notifications.agent.TT.victim"
	listener := newStandInListener(t, map[string]string{valid: answersStored}, nil)
	rig := newRelayRig(t, listener)
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: dotted})
	comment := rig.mention(t, "s-mentioned, a word.", nil, "session:"+valid)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	eventID := eventOfPost(t, rig.database, "comment.created", comment)

	rig.runRelay(t, nil)
	if settled := awaitIntentSettled(t, rig.database, intent.ID); settled.State != model.IntentSent {
		t.Fatalf("the mention intent settled as %s, want sent", settled.State)
	}
	waitFor(t, "the event to finish publishing", func() bool {
		return publishedAt(t, rig.database, eventID) != nil
	})
	if rig.published.tookOn(dottedSubject, eventID) {
		t.Errorf("the event sent a post-intent copy to %s", dottedSubject)
	}
	var reason *string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select refused_destinations ->> $2 from event_delivery where id = $1
	`, eventID, dottedSubject).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason == nil || *reason != invalidDirectSubject {
		t.Fatalf("the stored claimant's refusal reason is %v, want an invalid direct subject", reason)
	}
}
