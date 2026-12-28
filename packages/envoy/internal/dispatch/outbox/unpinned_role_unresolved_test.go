package outbox

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func seedCreatedAttempt(t *testing.T, database *store.Store, commentID, target, mode string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, $2, $3, null)
	`, commentID, target, mode); err != nil {
		t.Fatalf("record the mention of %s: %v", target, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, resolve_error, state, created_at, claimed_at)
		values ($1, $2, 1, $3, null, null, 'pending', now() + $4::interval, now() + $4::interval)
	`, commentID, target, mode, stagedAhead); err != nil {
		t.Fatalf("open the unanswered attempt of %s: %v", target, err)
	}
}

func TestACommentAnUnansweredRoleMentionWhoseHolderTheOutboxCannotNameReachesThatSessionOnce(t *testing.T) {
	t.Parallel()
	const role = "claimed-after-the-comment-was-published"
	const holder = "ses_claims_the_issue_and_takes_the_role"
	ctx := poolguard.WithTransactionTracking(context.Background())
	target := "role:" + role
	roleTopic := contracts.RoleTopicPrefix + role

	rig := newRoleRig(t)
	rig.silent(t, roleTopic)
	claimant := rig.receiver(t, holder)

	alice := model.Actor{Kind: "user", ID: "alice"}
	route := target
	seedIssue(t, rig.database, "T-1", &route)
	claimIssue(t, rig.database, "T-1", model.Actor{Kind: "session", ID: holder})
	body := "@" + target + " are you there?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body,
				Mentions: []model.Mention{{Target: target, Delivery: "steer"}}},
			SuppressRoute: true, SuppressedRoute: route, MentionsDecideRoutes: true,
		},
	})
	seedCreatedAttempt(t, rig.database, commentID, target, "steer")

	holding(t, rig.deps()).scan(ctx, unfenced{})

	_, _, reached := eventState(t, rig.database, comment.ID)
	subject := contracts.LegacyAgentSubject(holder)
	if slices.Contains(reached, subject) {
		t.Fatalf("the comment reached %s while its only mention's attempt was live, named no session, and the outbox could name no holder for %s; the sender names one a round trip later and pins it on that row, so this copy shows the comment twice (reached %v)",
			subject, target, reached)
	}
	if at := publishedAt(t, rig.database, comment.ID); at != nil {
		t.Fatalf("published_at = %v while a live attempt of %s names no session and no holder of that role can be named", at, target)
	}
	attempts, _ := nextAttempt(t, rig.database, comment.ID)
	if attempts != 0 {
		t.Fatalf("attempt_count = %d while the copies wait on an unpinned mention, want 0: a wait is no failure", attempts)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set state = 'sent', session_id = coalesce(session_id, $2)
		where comment_id = $1 and target = $3
	`, commentID, holder, target); err != nil {
		t.Fatalf("settle the mention of %s: %v", target, err)
	}
	dueNow(t, rig.database, comment.ID)
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})

	holding(t, rig.deps()).scan(ctx, unfenced{})

	if publishedAt(t, rig.database, comment.ID) == nil {
		attempts, failure, reached := eventState(t, rig.database, comment.ID)
		t.Fatalf("the comment was not published once the mention of %s settled: attempt_count %d, publish_error %v, reached %v",
			target, attempts, failure, reached)
	}
	if got := claimant.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("%s was sent %+v, want nothing: its own mention of %s delivered the comment, and a copy under %s would show it that comment twice",
			holder, got, target, fmt.Sprintf("dispatch-%d", comment.ID))
	}
}
