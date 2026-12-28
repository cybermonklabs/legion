package outbox

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestAForwardCarriesTheKeyOfALiveUnnamedMentionBesideASettledOne(t *testing.T) {
	t.Parallel()
	const routed = "routed-to-a-session-the-live-mention-may-name"
	const settled = "mentioned-first-whose-attempt-has-settled"
	const live = "mentioned-second-whose-attempt-is-live"
	const holder = "ses_holds_the_routed_role"
	ctx := poolguard.WithTransactionTracking(context.Background())
	settledTarget, liveTarget := "role:"+settled, "role:"+live
	route := "role:" + routed

	rig := newRoleRig(t)
	rig.claim(t, routed, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+routed)
	rig.silent(t, contracts.RoleTopicPrefix+settled)
	rig.silent(t, contracts.RoleTopicPrefix+live)
	recv := rig.receiver(t, holder)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", &route)
	body := "@" + settledTarget + " @" + liveTarget + " are you there?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body, Mentions: []model.Mention{
				{Target: settledTarget, Delivery: "steer"}, {Target: liveTarget, Delivery: "steer"}}},
		},
	})
	seedDelivery(t, rig.database, commentID, settledTarget, "", "failed")
	seedDelivery(t, rig.database, commentID, liveTarget, "", "pending")

	holding(t, rig.deps()).scan(ctx, unfenced{})

	want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, liveTarget, "steer"))
	prefixed := contracts.RoleForwardDedupePrefix + fmt.Sprintf("dispatch-%d", comment.ID)
	forwards := recv.receivedNow(t, rig.client)
	if len(forwards) != 1 || forwards[0].DedupeKey != want {
		t.Fatalf("%s was sent %+v in the pass that read the comment, want one copy under %q, the key the mention of %s carries wherever its sender pins it: the settled mention of %s is no unpinned attempt of this comment, so that one key stands for the one mention still owed. A copy under %q is a key that host never claimed, and the mention a sender pins here would land beside it",
			holder, forwards, want, liveTarget, settledTarget, prefixed)
	}
	if publishedAt(t, rig.database, comment.ID) == nil {
		attempts, failure, reached := eventState(t, rig.database, comment.ID)
		t.Fatalf("the comment was not published in the pass that read it: attempt_count %d, publish_error %s, reached %v. Nothing of it waits: the one session its forward reaches takes the copy under the live mention's own key",
			attempts, publishFailure(failure), reached)
	}
}

func TestAForwardCarriesTheKeyOfALapsedUnnamedMentionBesideASettledOne(t *testing.T) {
	t.Parallel()
	const routed = "routed-to-a-session-the-lapsed-mention-may-name"
	const settled = "mentioned-first-whose-attempt-has-settled"
	const lapsed = "mentioned-second-whose-attempt-is-past-its-lease"
	const holder = "ses_holds_the_routed_role"
	ctx := poolguard.WithTransactionTracking(context.Background())
	settledTarget, lapsedTarget := "role:"+settled, "role:"+lapsed
	route := "role:" + routed

	rig := newRoleRig(t)
	rig.database, _ = frozenDatabaseClock(t, rig.database)
	rig.claim(t, routed, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+routed)
	rig.silent(t, contracts.RoleTopicPrefix+settled)
	rig.silent(t, contracts.RoleTopicPrefix+lapsed)
	recv := rig.receiver(t, holder)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", &route)
	body := "@" + settledTarget + " @" + lapsedTarget + " are you there?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body, Mentions: []model.Mention{
				{Target: settledTarget, Delivery: "steer"}, {Target: lapsedTarget, Delivery: "steer"}}},
		},
	})
	seedDelivery(t, rig.database, commentID, settledTarget, "", "failed")
	seedDelivery(t, rig.database, commentID, lapsedTarget, "", "resumed")

	holding(t, rig.deps()).scan(ctx, unfenced{})

	want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, lapsedTarget, "steer"))
	prefixed := contracts.RoleForwardDedupePrefix + fmt.Sprintf("dispatch-%d", comment.ID)
	forwards := recv.receivedNow(t, rig.client)
	if len(forwards) != 1 || forwards[0].DedupeKey != want {
		t.Fatalf("%s was sent %+v in the pass that read the comment, want one copy under %q, the key the mention of %s carries wherever the resend pins it: the settled mention of %s is no unpinned attempt of this comment, so that one key stands for the resend still owed. A copy under %q is a key that host never claimed, and the resend a sweep pins here would land beside it",
			holder, forwards, want, lapsedTarget, settledTarget, prefixed)
	}
	if publishedAt(t, rig.database, comment.ID) == nil {
		attempts, failure, reached := eventState(t, rig.database, comment.ID)
		t.Fatalf("the comment was not published in the pass that read it: attempt_count %d, publish_error %s, reached %v. Nothing of it waits: the one session its forward reaches takes the copy under the lapsed mention's own key",
			attempts, publishFailure(failure), reached)
	}
}

func TestAForwardGoesUnkeyedOnceTheOneUnnamedMentionHasSettled(t *testing.T) {
	t.Parallel()
	const routed = "routed-to-a-session-no-mention-of-the-comment-reaches"
	const mentioned = "mentioned-and-settled-before-the-outbox-read-it"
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
	seedDelivery(t, rig.database, commentID, target, "", "failed")

	holding(t, rig.deps()).scan(ctx, unfenced{})

	want := contracts.RoleForwardDedupePrefix + fmt.Sprintf("dispatch-%d", comment.ID)
	mentionKey := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	forwards := recv.receivedNow(t, rig.client)
	if len(forwards) != 1 || forwards[0].DedupeKey != want {
		t.Fatalf("%s was sent %+v in the pass that read the comment, want one copy under %q: the comment's one unnamed mention has settled, so nothing is owed for the forward to wait on and no send of this comment will ever carry %q, which a copy keyed by that mention would claim at this host",
			holder, forwards, want, mentionKey)
	}
	if publishedAt(t, rig.database, comment.ID) == nil {
		attempts, failure, reached := eventState(t, rig.database, comment.ID)
		t.Fatalf("the comment was not published in the pass that read it: attempt_count %d, publish_error %s, reached %v. Its one mention has settled, so no copy of it waits",
			attempts, publishFailure(failure), reached)
	}
}
