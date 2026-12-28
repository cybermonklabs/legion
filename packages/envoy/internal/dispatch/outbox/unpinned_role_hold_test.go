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

func TestARoleForwardWaitsForAnUnpinnedRoleMentionOfItsHolder(t *testing.T) {
	t.Parallel()
	const routed = "routed-to-the-holder-of-the-mentioned-role"
	const mentioned = "mentioned-with-no-session-pinned-yet"
	const holder = "ses_holds_the_routed_role_and_the_mentioned_one"
	ctx := poolguard.WithTransactionTracking(context.Background())
	target := "role:" + mentioned
	route := "role:" + routed

	rig := newRoleRig(t)
	rig.claim(t, routed, holder, session.SessionEntry{SelfSubscribed: true})
	rig.claim(t, mentioned, holder, session.SessionEntry{SelfSubscribed: true})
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

	before := databaseNow(t, rig.database)
	holding(t, rig.deps()).scan(ctx, unfenced{})
	after := databaseNow(t, rig.database)

	if forwards := recv.receivedNow(t, rig.client); len(forwards) > 0 {
		t.Fatalf("the batch forwarded %s %d copies of the comment, the first under %q, while the mention of %s was live and pinned to no session yet, want none: that mention is on its way to the same host, so this copy shows it the comment twice",
			holder, len(forwards), forwards[0].DedupeKey, target)
	}
	_, _, reached := eventState(t, rig.database, comment.ID)
	if slices.Contains(reached, contracts.RoleTopicPrefix+routed) {
		t.Fatalf("the comment reached %v, want the route %s not among them: its forward waits for the mention of %s, which the role the route names resolves to the same session",
			reached, route, target)
	}
	if at := publishedAt(t, rig.database, comment.ID); at != nil {
		t.Fatalf("published_at = %v while the route's forward waits on the unpinned mention of %s", at, target)
	}
	attempts, due := nextAttempt(t, rig.database, comment.ID)
	if attempts != 0 {
		t.Fatalf("attempt_count = %d while the forward waits on a mention, want 0: a wait is no failure", attempts)
	}
	if !waitsFromScan(due, before, after) {
		t.Fatalf("next_attempt_at = %v, want mentionPendingDelay = %v from the scan, the wait a blocked event takes", due, mentionPendingDelay)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set state = 'sent', session_id = $2 where comment_id = $1 and target = $3
	`, commentID, holder, target); err != nil {
		t.Fatalf("settle the mention of %s: %v", target, err)
	}
	dueNow(t, rig.database, comment.ID)

	holding(t, rig.deps()).scan(ctx, unfenced{})

	if publishedAt(t, rig.database, comment.ID) == nil {
		attempts, failure, reached := eventState(t, rig.database, comment.ID)
		t.Fatalf("the comment was not published once the mention of %s settled: attempt_count %d, publish_error %v, reached %v",
			target, attempts, failure, reached)
	}
	forwards := recv.receivedNow(t, rig.client)
	if len(forwards) != 1 {
		t.Fatalf("%s was sent %+v once its mention settled, want the route's one forward", holder, forwards)
	}
	want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	if forwards[0].DedupeKey != want {
		t.Fatalf("the copy forwarded to %s is keyed %q, want the key of the mention its sender pinned to that session %q, which its host drops",
			holder, forwards[0].DedupeKey, want)
	}
}

func TestAnUnpinnedRoleMentionHoldsBackNoOtherSessionsCopy(t *testing.T) {
	t.Parallel()
	const mentioned = "mentioned-while-another-session-is-owed-its-copy"
	const holder = "ses_claims_the_issue_and_holds_the_mentioned_role"
	const author = "ses_wrote_the_thread_root"
	ctx := poolguard.WithTransactionTracking(context.Background())
	target := "role:" + mentioned

	rig := newRoleRig(t)
	rig.claim(t, mentioned, holder, session.SessionEntry{SelfSubscribed: true})
	claimant := rig.receiver(t, holder)
	wrote := rig.receiver(t, author)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", nil)
	claimIssue(t, rig.database, "T-1", model.Actor{Kind: "session", ID: holder})
	rootID := seedComment(t, rig.database, "T-1", model.Actor{Kind: "session", ID: author}, "Who is on this?", nil)
	body := "@" + target + " are you there?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, &rootID)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body, ReplyTo: &rootID,
				Mentions: []model.Mention{{Target: target, Delivery: "steer"}}},
		},
	})
	seedDelivery(t, rig.database, commentID, target, "", "pending")

	holding(t, rig.deps()).scan(ctx, unfenced{})

	_, _, reached := eventState(t, rig.database, comment.ID)
	authorSubject := contracts.LegacyAgentSubject(author)
	if !slices.Contains(reached, authorSubject) {
		t.Fatalf("the comment reached %v, want %s among them: no mention of this comment names the thread root's author, and the hold an unpinned mention puts on the role's holder delays no other session's copy",
			reached, authorSubject)
	}
	copies := wrote.receivedNow(t, rig.client)
	if len(copies) != 1 || copies[0].DedupeKey != fmt.Sprintf("dispatch-%d", comment.ID) {
		t.Fatalf("%s was sent %+v, want the author copy of event %d alone, under the event's own key",
			author, copies, comment.ID)
	}
	if slices.Contains(reached, contracts.LegacyAgentSubject(holder)) {
		t.Fatalf("the comment reached %v, want %s not among them: that session holds the role the comment mentions, and its mention is on its way to the same host",
			reached, contracts.LegacyAgentSubject(holder))
	}
	if got := claimant.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("%s was sent %+v while its own mention of %s was live and unpinned, want nothing", holder, got, target)
	}
}
