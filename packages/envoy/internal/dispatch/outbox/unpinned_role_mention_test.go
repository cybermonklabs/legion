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

func TestACommentAnUnansweredRoleMentionNotYetPinnedReachesThatSessionOnce(t *testing.T) {
	t.Parallel()
	const role = "routed-to-the-session-its-mention-will-pin"
	const holder = "ses_claims_the_issue_and_holds_the_role"
	ctx := poolguard.WithTransactionTracking(context.Background())
	target := "role:" + role
	roleTopic := contracts.RoleTopicPrefix + role

	rig := newRoleRig(t)
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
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
			SuppressRoute: true, SuppressedRoute: route,
		},
	})
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at, claimed_at)
		values ($1, $2, 1, 'steer', null, 'pending', now() + $3::interval, now() + $3::interval)
	`, commentID, target, stagedAhead); err != nil {
		t.Fatalf("create the unpinned attempt of %s: %v", target, err)
	}

	holding(t, rig.deps()).scan(ctx, unfenced{})

	_, _, reached := eventState(t, rig.database, comment.ID)
	subject := contracts.LegacyAgentSubject(holder)
	if slices.Contains(reached, subject) {
		t.Fatalf("the comment reached %s while its only mention's attempt was live and not yet pinned to that session; the mention is on its way to the same host, so this copy shows the comment twice (reached %v)",
			subject, reached)
	}
	if got := claimant.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("%s was sent %+v while its own mention of %s was still live and unpinned, want nothing: that mention is on its way to the same host, so this copy shows it the comment twice",
			holder, got, fmt.Sprintf("dispatch-%d", comment.ID))
	}
}
