package outbox

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const heldRoleLaneBound = 2 * model.DeliveryClaimLapse

func TestAHeldRoleLaneStarvesItsHolderNoLongerThanTheUnnamedForwardBound(t *testing.T) {
	t.Parallel()
	const routed = "routed-role-of-the-issue"
	const first = "first-unanswered-role"
	const second = "second-unanswered-role"
	const holder = "ses_holds_the_routed_role"
	ctx := poolguard.WithTransactionTracking(t.Context())
	route := "role:" + routed
	roleTopic := contracts.RoleTopicPrefix + routed

	rig := newRoleRig(t)
	rig.database, _ = frozenDatabaseClock(t, rig.database)
	rig.claim(t, routed, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, roleTopic)
	recv := rig.receiver(t, holder)
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", &route)
	comment := func(body string, mentions ...string) (string, model.Event) {
		t.Helper()
		id := seedComment(t, rig.database, "T-1", alice, body, nil)
		var named []model.Mention
		for _, target := range mentions {
			named = append(named, model.Mention{Target: target, Delivery: "steer"})
		}
		return id, appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: id, IssueKey: new("T-1"), Body: body, Mentions: named}},
		})
	}

	_, earlier := comment("an earlier comment")
	holding(t, rig.deps()).scan(ctx, unfenced{})
	waitFor(t, "the earlier comment at the holder", func() bool { return len(recv.received()) == 1 })
	if publishedAt(t, rig.database, earlier.ID) == nil {
		t.Fatal("the earlier comment is not published")
	}

	commentID, held := comment("@role:"+first+" @role:"+second+" look", "role:"+first, "role:"+second)
	seedDelivery(t, rig.database, commentID, "role:"+first, "", "resumed")
	seedDelivery(t, rig.database, commentID, "role:"+second, "", "resumed")
	_, later := comment("and one more thing")

	agedUnnamedAttempts(t, rig.database, commentID, heldRoleLaneBound/2)
	holding(t, rig.deps()).scan(ctx, unfenced{})
	if got := recv.receivedNow(t, rig.client); len(got) != 1 {
		t.Fatalf("%s was sent %v with the attempts half the bound old, want the earlier comment alone: the forward waits for the unnamed mentions, and the later event waits behind it",
			holder, keysOf(got))
	}
	if publishedAt(t, rig.database, held.ID) != nil || publishedAt(t, rig.database, later.ID) != nil {
		t.Fatal("the comment or the later event is published within the bound, want both waiting")
	}

	agedUnnamedAttempts(t, rig.database, commentID, heldRoleLaneBound+time.Second)
	dueNow(t, rig.database, held.ID)
	dueNow(t, rig.database, later.ID)
	holding(t, rig.deps()).scan(ctx, unfenced{})
	waitFor(t, "the later event at the holder past the bound", func() bool { return len(recv.received()) == 2 })
	if got := recv.received(); got[1].SourceEventID != fmt.Sprint(later.ID) {
		t.Fatalf("%s was sent %+v past the bound, want the earlier comment and then the later event (%d)", holder, got, later.ID)
	}
	if publishedAt(t, rig.database, held.ID) == nil {
		attempts, failure, reached := eventState(t, rig.database, held.ID)
		t.Fatalf("the comment is not published past the bound: attempt_count %d, publish_error %s, reached %v", attempts, publishFailure(failure), reached)
	}
	if rows := heldDestinations(t, rig.database, commentID); !slices.Contains(rows, roleTopic) {
		t.Fatalf("the comment holds fallback rows %v past the bound, want its forward held as a row of %s", rows, roleTopic)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set state = 'failed', error = 'no live session' where comment_id = $1
	`, commentID); err != nil {
		t.Fatalf("fail the comment's mentions: %v", err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_fallback_copies set next_attempt_at = now() - interval '1 second' where comment_id = $1
	`, commentID); err != nil {
		t.Fatalf("make the role row due: %v", err)
	}
	bareOutbox(rig.deps(), holdingProcess(t, rig.database)).publishFallbackCopies(ctx, unfenced{})
	got := recv.receivedNow(t, rig.client)
	var ids []string
	for _, item := range got {
		ids = append(ids, item.SourceEventID)
	}
	t.Logf("%s received events %v (want %d, %d, %d)", holder, ids, earlier.ID, later.ID, held.ID)
	if !slices.Equal(ids, []string{fmt.Sprint(earlier.ID), fmt.Sprint(later.ID), fmt.Sprint(held.ID)}) {
		t.Fatalf("%s received events %v, want the earlier comment, the later event and the comment, each once", holder, ids)
	}
}
