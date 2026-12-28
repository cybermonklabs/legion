package outbox

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestACopyAnUnnamedRoleMentionMayBePinnedToCarriesThatMentionsKey(t *testing.T) {
	t.Parallel()
	const routed = "routed-to-a-session-the-unanswered-mention-may-name"
	const mentioned = "mentioned-and-held-by-nobody-the-outbox-can-name"
	const holder = "ses_holds_the_routed_role"
	ctx := poolguard.WithTransactionTracking(context.Background())
	target := "role:" + mentioned
	route := "role:" + routed

	rig := newRoleRig(t)
	rig.claim(t, routed, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+routed)
	rig.silent(t, contracts.RoleTopicPrefix+mentioned)
	recv := rig.receiver(t, holder)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", &route)
	body := "@" + target + " are you there?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body,
				Mentions: []model.Mention{{Target: target, Delivery: "steer"}}},
		},
	})
	seedDelivery(t, rig.database, commentID, target, "", "pending")

	holding(t, rig.deps()).scan(ctx, unfenced{})

	want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	forwards := recv.receivedNow(t, rig.client)
	if len(forwards) != 1 || forwards[0].DedupeKey != want {
		t.Fatalf("%s was sent %+v in the pass that read the comment, want one copy under %q, the key the mention of %s carries wherever its sender pins it: a copy under the event's own key %s waits for the attempt or shows that host the comment twice",
			holder, forwards, want, target, fmt.Sprintf("dispatch-%d", comment.ID))
	}
	if publishedAt(t, rig.database, comment.ID) == nil {
		attempts, failure, reached := eventState(t, rig.database, comment.ID)
		t.Fatalf("the comment was not published in the pass that read it: attempt_count %d, publish_error %s, reached %v. Nothing of it waits: the one session its forward reaches takes the copy under the mention's own key",
			attempts, publishFailure(failure), reached)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set state = 'sent', session_id = coalesce(session_id, $2) where comment_id = $1 and target = $3
	`, commentID, holder, target); err != nil {
		t.Fatalf("settle the mention of %s: %v", target, err)
	}
	dueNow(t, rig.database, comment.ID)

	holding(t, rig.deps()).scan(ctx, unfenced{})
	if copies := recv.receivedNow(t, rig.client); len(copies) != 1 {
		t.Fatalf("%s was sent %+v once its mention was pinned and sent, want the one copy it already has: the copy carries that mention's own key, so the session is shown the comment once",
			holder, copies)
	}
}

func TestTwoUnpinnedRoleMentionsHoldTheirCopiesAsBefore(t *testing.T) {
	t.Parallel()
	const routed = "routed-to-a-session-either-mention-may-name"
	const first = "mentioned-first-and-held-by-nobody-the-outbox-can-name"
	const second = "mentioned-second-and-held-by-nobody-the-outbox-can-name"
	const holder = "ses_holds_the_routed_role_and_claims_the_issue"
	ctx := poolguard.WithTransactionTracking(context.Background())
	firstTarget, secondTarget := "role:"+first, "role:"+second
	route := "role:" + routed

	rig := newRoleRig(t)
	rig.claim(t, routed, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+routed)
	recv := rig.receiver(t, holder)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", &route)
	claimIssue(t, rig.database, "T-1", model.Actor{Kind: "session", ID: holder})
	body := "@" + firstTarget + " @" + secondTarget + " are you there?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body, Mentions: []model.Mention{
				{Target: firstTarget, Delivery: "steer"}, {Target: secondTarget, Delivery: "steer"}}},
		},
	})
	seedDelivery(t, rig.database, commentID, firstTarget, "", "pending")
	seedDelivery(t, rig.database, commentID, secondTarget, "", "pending")

	before := databaseNow(t, rig.database)
	holding(t, rig.deps()).scan(ctx, unfenced{})
	after := databaseNow(t, rig.database)

	if forwards := recv.receivedNow(t, rig.client); len(forwards) != 0 {
		t.Fatalf("%s was sent %+v while two mentions of the comment were live and pinned to no session, want nothing: one key serves one mention, so neither copy can carry the key the mention that reaches this host will repeat",
			holder, forwards)
	}
	_, _, reached := eventState(t, rig.database, comment.ID)
	if slices.Contains(reached, contracts.LegacyAgentSubject(holder)) || slices.Contains(reached, contracts.RoleTopicPrefix+routed) {
		t.Fatalf("the comment reached %v, want neither the route %s nor %s among them: both copies wait for the comment's two unpinned mentions",
			reached, route, contracts.LegacyAgentSubject(holder))
	}
	if at := publishedAt(t, rig.database, comment.ID); at != nil {
		t.Fatalf("published_at = %v while two unpinned mentions of the comment are live", at)
	}
	attempts, due := nextAttempt(t, rig.database, comment.ID)
	if attempts != 0 {
		t.Fatalf("attempt_count = %d while the copies wait on two unpinned mentions, want 0: a wait is no failure", attempts)
	}
	if !waitsFromScan(due, before, after) {
		t.Fatalf("next_attempt_at = %v, want mentionPendingDelay = %v from the scan, the wait a blocked event takes", due, mentionPendingDelay)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set state = 'failed', error = $2 where comment_id = $1
	`, commentID, contracts.NoLiveSession); err != nil {
		t.Fatalf("fail the comment's mentions: %v", err)
	}
	dueNow(t, rig.database, comment.ID)

	holding(t, rig.deps()).scan(ctx, unfenced{})

	if publishedAt(t, rig.database, comment.ID) == nil {
		attempts, failure, reached := eventState(t, rig.database, comment.ID)
		t.Fatalf("the comment was not published once both mentions settled: attempt_count %d, publish_error %s, reached %v",
			attempts, publishFailure(failure), reached)
	}
	waitFor(t, "the copies both mentions' failure owes", func() bool { return len(recv.received()) > 0 })
}

func TestAForwardWaitsForALiveUnnamedMentionBesideALapsedOne(t *testing.T) {
	t.Parallel()
	const routed = "routed-to-a-session-either-mention-may-name"
	const lapsed = "mentioned-first-whose-attempt-is-past-its-lease"
	const live = "mentioned-second-whose-attempt-is-live"
	const holder = "ses_holds_the_routed_role"
	ctx := poolguard.WithTransactionTracking(context.Background())
	lapsedTarget, liveTarget := "role:"+lapsed, "role:"+live
	route := "role:" + routed

	rig := newRoleRig(t)
	rig.database, _ = frozenDatabaseClock(t, rig.database)
	rig.claim(t, routed, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+routed)
	recv := rig.receiver(t, holder)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", &route)
	body := "@" + lapsedTarget + " @" + liveTarget + " are you there?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body, Mentions: []model.Mention{
				{Target: lapsedTarget, Delivery: "steer"}, {Target: liveTarget, Delivery: "steer"}}},
		},
	})
	seedDelivery(t, rig.database, commentID, lapsedTarget, "", "resumed")
	seedDelivery(t, rig.database, commentID, liveTarget, "", "pending")

	holding(t, rig.deps()).scan(ctx, unfenced{})

	if forwards := recv.receivedNow(t, rig.client); len(forwards) != 0 {
		t.Fatalf("%s was sent %+v while a live unpinned mention of the comment named no session and no key stood for it, want nothing: the sender can pin that mention to this very holder, and this copy would carry a key its host never claimed",
			holder, forwards)
	}
	if at := publishedAt(t, rig.database, comment.ID); at != nil {
		t.Fatalf("published_at = %v while a live unpinned mention of the comment is still being sent", at)
	}
	attempts, _ := nextAttempt(t, rig.database, comment.ID)
	if attempts != 0 {
		t.Fatalf("attempt_count = %d while the forward waits on an unpinned mention, want 0: a wait is no failure", attempts)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set state = 'failed', error = $2 where comment_id = $1
	`, commentID, contracts.NoLiveSession); err != nil {
		t.Fatalf("fail the comment's mentions: %v", err)
	}
	dueNow(t, rig.database, comment.ID)

	holding(t, rig.deps()).scan(ctx, unfenced{})

	if publishedAt(t, rig.database, comment.ID) == nil {
		attempts, failure, reached := eventState(t, rig.database, comment.ID)
		t.Fatalf("the comment was not published once both mentions settled: attempt_count %d, publish_error %s, reached %v",
			attempts, publishFailure(failure), reached)
	}
	waitFor(t, "the copy both mentions' failure owes", func() bool { return len(recv.received()) > 0 })
}
