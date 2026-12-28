package outbox

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestAForwardWaitsForTwoUnnamedMentionsPastTheirLease(t *testing.T) {
	t.Parallel()
	const routed = "routed-to-a-session-either-mention-may-name"
	const first = "mentioned-first-whose-attempt-is-past-its-lease"
	const second = "mentioned-second-whose-attempt-is-past-its-lease"
	const holder = "ses_holds_the_routed_role"
	const issueTopic = "notifications.dispatch.issue.T-1.comment.created"
	ctx := poolguard.WithTransactionTracking(context.Background())
	firstTarget, secondTarget := "role:"+first, "role:"+second
	route := "role:" + routed

	rig := newRoleRig(t)
	database, frozen := frozenDatabaseClock(t, rig.database)
	rig.database = database
	rig.claim(t, routed, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+routed)
	recv := rig.receiver(t, holder)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", &route)
	body := "@" + firstTarget + " @" + secondTarget + " look"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body, Mentions: []model.Mention{
				{Target: firstTarget, Delivery: "steer"}, {Target: secondTarget, Delivery: "steer"}}},
		},
	})
	seedDelivery(t, rig.database, commentID, firstTarget, "", "resumed")
	seedDelivery(t, rig.database, commentID, secondTarget, "", "resumed")

	holding(t, rig.deps()).scan(ctx, unfenced{})
	if got := recv.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("the route holder was forwarded %v past the lease while both unnamed mentions are owed a resend, want nothing: one key serves one mention, so neither copy can carry the key the mention a resend pins here would repeat",
			keysOf(got))
	}
	if at := publishedAt(t, rig.database, comment.ID); at != nil {
		t.Fatalf("published_at = %v while a resend of an unpinned mention of the comment is still owed", at)
	}
	attempts, due := nextAttempt(t, rig.database, comment.ID)
	if attempts != 0 {
		t.Fatalf("attempt_count = %d while the forward waits on the comment's unpinned mentions, want 0: a wait is no failure", attempts)
	}
	if !waitsFromScan(due, frozen, frozen) {
		t.Fatalf("next_attempt_at = %v, want mentionPendingDelay = %v from the scan, the wait a blocked event takes", due, mentionPendingDelay)
	}
	_, _, reached := eventState(t, rig.database, comment.ID)
	if !slices.Contains(reached, issueTopic) {
		t.Fatalf("the comment reached %v, want %s among them: the forward's wait is the one copy it holds, and costs the comment's own response nothing",
			reached, issueTopic)
	}
	if slices.Contains(reached, contracts.LegacyAgentSubject(holder)) || slices.Contains(reached, contracts.RoleTopicPrefix+routed) {
		t.Fatalf("the comment reached %v, want neither the route %s nor %s among them: the forward waits for the comment's unpinned mentions",
			reached, route, contracts.LegacyAgentSubject(holder))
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

func TestAForwardCarriesTheKeyOfAnUnnamedMentionPastItsLease(t *testing.T) {
	t.Parallel()
	const routed = "routed-to-a-session-the-unanswered-mention-may-name"
	const mentioned = "mentioned-and-held-by-nobody-the-outbox-can-name"
	const holder = "ses_holds_the_routed_role"
	ctx := poolguard.WithTransactionTracking(context.Background())
	target := "role:" + mentioned
	route := "role:" + routed

	rig := newRoleRig(t)
	rig.database, _ = frozenDatabaseClock(t, rig.database)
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
	seedDelivery(t, rig.database, commentID, target, "", "resumed")

	holding(t, rig.deps()).scan(ctx, unfenced{})

	want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	forwards := recv.receivedNow(t, rig.client)
	if len(forwards) != 1 || forwards[0].DedupeKey != want {
		t.Fatalf("%s was sent %+v in the pass that read the comment, want one copy under %q, the key the mention of %s carries wherever a resend pins it: the one-target forward waits for no owed resend, the key standing for that mention",
			holder, forwards, want, target)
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
		t.Fatalf("%s was sent %+v once the resend was pinned and sent, want the one copy it already has: the copy carries that mention's own key, so the session is shown the comment once",
			holder, copies)
	}
}
