package outbox

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestAHeldCopyWaitsForALiveUnnamedMentionBesideALapsedOne(t *testing.T) {
	t.Parallel()
	const lapsedRole = "mentioned-first-whose-attempt-is-past-its-lease"
	const liveRole = "mentioned-second-whose-attempt-is-live"
	const holder = "ses_claims_the_issue"
	ctx := poolguard.WithTransactionTracking(context.Background())
	lapsed, live := "role:"+lapsedRole, "role:"+liveRole

	rig := newRoleRig(t)
	rig.database, _ = frozenDatabaseClock(t, rig.database)
	rig.silent(t, contracts.RoleTopicPrefix+lapsedRole)
	rig.silent(t, contracts.RoleTopicPrefix+liveRole)
	claimant := rig.receiver(t, holder)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", nil)
	claimIssue(t, rig.database, "T-1", model.Actor{Kind: "session", ID: holder})
	body := "@" + lapsed + " @" + live + " look"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body, Mentions: []model.Mention{
				{Target: lapsed, Delivery: "steer"}, {Target: live, Delivery: "steer"}}},
		},
	})
	seedDelivery(t, rig.database, commentID, lapsed, "", "resumed")
	seedDelivery(t, rig.database, commentID, live, "", "pending")

	holding(t, rig.deps()).scan(ctx, unfenced{})
	if row := readHeldCopy(t, rig.database, commentID, contracts.LegacyAgentSubject(holder)); row.settled || row.published {
		t.Fatalf("the batch left the claimant's held copy settled=%v published=%v, want the unpublished row the lapsed attempt's state owes every key of this comment",
			row.settled, row.published)
	}
	if got := claimant.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("%s was sent %v by the batch, want nothing: its copy is the row's", holder, keysOf(got))
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set state = 'failed', error = $3 where comment_id = $1 and target = $2
	`, commentID, lapsed, contracts.NoLiveSession); err != nil {
		t.Fatalf("fail the resend of the mention of %s: %v", lapsed, err)
	}

	bareOutbox(rig.deps(), holdingProcess(t, rig.database)).publishFallbackCopies(ctx, unfenced{})
	if got := claimant.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("the fallback pass sent %s %v while the live unnamed mention, which its sender can pin to this very claimant, is still being sent: the mention would land beside the copy under %s",
			holder, keysOf(got),
			contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, live, "steer")))
	}
	row := readHeldCopy(t, rig.database, commentID, contracts.LegacyAgentSubject(holder))
	if row.settled || row.published || row.attempts != 0 {
		t.Fatalf("the fallback pass left the claimant's held copy settled=%v published=%v attempts=%d, want it unsettled, unpublished and no attempt counted: a wait is no failure",
			row.settled, row.published, row.attempts)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set state = 'failed', error = $3 where comment_id = $1 and target = $2
	`, commentID, live, contracts.NoLiveSession); err != nil {
		t.Fatalf("fail the mention of %s: %v", live, err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_fallback_copies set next_attempt_at = now() - interval '1 second'
		where comment_id = $1 and settled_at is null
	`, commentID); err != nil {
		t.Fatalf("pass the held copy's wait: %v", err)
	}

	bareOutbox(rig.deps(), holdingProcess(t, rig.database)).publishFallbackCopies(ctx, unfenced{})
	want := []string{fmt.Sprintf("dispatch-%d", comment.ID)}
	if got := keysOf(claimant.receivedNow(t, rig.client)); !slices.Equal(got, want) {
		t.Fatalf("%s was sent %v once both unnamed mentions had failed, want %v: no mention of the comment is coming, so the copy is the outbox's and carries the event's own key",
			holder, got, want)
	}
	if row := readHeldCopy(t, rig.database, commentID, contracts.LegacyAgentSubject(holder)); !row.settled || !row.published {
		t.Fatalf("the held copy is settled=%v published=%v after the copy went out, want it settled and marked published",
			row.settled, row.published)
	}
}
