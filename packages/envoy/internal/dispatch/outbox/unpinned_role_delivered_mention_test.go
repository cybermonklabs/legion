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

func TestAForwardKeyedByADeliveredMentionSkipsTheWaitForAnUnnamedMention(t *testing.T) {
	t.Parallel()
	const routed = "routed-to-a-session-either-unnamed-mention-may-name"
	const first = "mentioned-first-whose-attempt-is-past-its-lease"
	const second = "mentioned-second-whose-attempt-is-past-its-lease"
	const holder = "ses_holds_the_routed_role_and_its_mention_landed"
	ctx := poolguard.WithTransactionTracking(context.Background())
	firstTarget, secondTarget := "role:"+first, "role:"+second
	holderTarget := "session:" + holder
	route := "role:" + routed
	roleTopic := contracts.RoleTopicPrefix + routed

	rig := newRoleRig(t)
	rig.database, _ = frozenDatabaseClock(t, rig.database)
	rig.silent(t, roleTopic)
	recv := rig.receiver(t, holder)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", &route)
	body := "@" + holder + " @" + firstTarget + " @" + secondTarget + " look"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body, Mentions: append(
				mentionOf(holder),
				model.Mention{Target: firstTarget, Delivery: "steer"},
				model.Mention{Target: secondTarget, Delivery: "steer"})},
		},
	})
	seedMentionDelivery(t, rig.database, commentID, holder, "sent")
	seedDelivery(t, rig.database, commentID, firstTarget, "", "resumed")
	seedDelivery(t, rig.database, commentID, secondTarget, "", "resumed")

	rig.claim(t, routed, holder, session.SessionEntry{SelfSubscribed: true})

	laterBody := "and one more thing"
	laterID := seedComment(t, rig.database, "T-1", alice, laterBody, nil)
	later := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: laterID, IssueKey: new("T-1"), Body: laterBody},
		},
	})

	holding(t, rig.deps()).scan(ctx, unfenced{})

	want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, holderTarget, "steer"))
	if publishedAt(t, rig.database, comment.ID) == nil {
		attempts, due := nextAttempt(t, rig.database, comment.ID)
		t.Fatalf("the comment was not published in the pass that read it: attempt_count %d, next_attempt_at %v. Its forward carries %q, the key of the holder's own mention of this comment, which that host claimed when the send landed - the copy is dropped there, so waiting for an unnamed mention no key stands for prevents no double and holds the holder's later events for nothing",
			attempts, due, want)
	}
	if publishedAt(t, rig.database, later.ID) == nil {
		t.Fatalf("the owner's later event (%d) was not published in that pass, want it published: nothing of the comment waits at this holder, so nothing holds its key against the issue's next event",
			later.ID)
	}
	if rows := heldDestinations(t, rig.database, commentID); len(rows) != 0 {
		t.Fatalf("the comment holds fallback rows %v, want none: the forward goes in the pass that reads the event under the delivered mention's own key, so no row takes it over",
			rows)
	}

	copies := recv.receivedNow(t, rig.client)
	if len(copies) != 2 {
		t.Fatalf("%s was sent %+v, want two copies: the comment's forward under its mention's key and the later event. The direct copy stays with the mention that delivered it.",
			holder, copies)
	}
	if copies[0].SourceEventID != fmt.Sprint(comment.ID) || copies[0].DedupeKey != want {
		t.Fatalf("%s was sent %+v, want the comment (%d) first under %q: the forward carries the key of the holder's own delivered mention, which its host drops",
			holder, copies, comment.ID, want)
	}
	if copies[1].SourceEventID != fmt.Sprint(later.ID) {
		t.Fatalf("%s was sent %+v, want the owner's later event (%d) second: the comment's forward held nothing back",
			holder, copies, later.ID)
	}
}

func TestAForwardKeyedByAFailedMentionStillWaitsForAnUnnamedMention(t *testing.T) {
	t.Parallel()
	const routed = "routed-to-a-session-either-unnamed-mention-may-name"
	const first = "mentioned-first-whose-attempt-is-past-its-lease"
	const second = "mentioned-second-whose-attempt-is-past-its-lease"
	const holder = "ses_holds_the_routed_role_and_its_mention_failed"
	ctx := poolguard.WithTransactionTracking(context.Background())
	firstTarget, secondTarget := "role:"+first, "role:"+second
	holderTarget := "session:" + holder
	route := "role:" + routed
	roleTopic := contracts.RoleTopicPrefix + routed

	rig := newRoleRig(t)
	database, frozen := frozenDatabaseClock(t, rig.database)
	rig.database = database
	rig.silent(t, roleTopic)
	recv := rig.receiver(t, holder)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", &route)
	body := "@" + holder + " @" + firstTarget + " @" + secondTarget + " look"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body, Mentions: append(
				mentionOf(holder),
				model.Mention{Target: firstTarget, Delivery: "steer"},
				model.Mention{Target: secondTarget, Delivery: "steer"})},
		},
	})
	seedMentionDelivery(t, rig.database, commentID, holder, "failed")
	seedDelivery(t, rig.database, commentID, firstTarget, "", "resumed")
	seedDelivery(t, rig.database, commentID, secondTarget, "", "resumed")

	rig.claim(t, routed, holder, session.SessionEntry{SelfSubscribed: true})

	laterBody := "and one more thing"
	laterID := seedComment(t, rig.database, "T-1", alice, laterBody, nil)
	later := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: laterID, IssueKey: new("T-1"), Body: laterBody},
		},
	})

	holding(t, rig.deps()).scan(ctx, unfenced{})

	failedKey := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, holderTarget, "steer"))
	if got := recv.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("%s was sent %v while a resend of two unnamed mentions no key stands for is owed, want nothing: the only key this forward has is %q, the key of this holder's own mention of the comment, whose send failed and may never have landed - that host may never have claimed it, so the copy stands beside the mention a resend pins here rather than being dropped. Only a mention that delivered claims its key at the host (mentionHolds.keyedByADeliveredMention, settledMention.beats)",
			holder, keysOf(got), failedKey)
	}
	if at := publishedAt(t, rig.database, comment.ID); at != nil {
		t.Fatalf("published_at = %v while the forward's only key is a failed mention's, want the comment waiting on its unnamed mentions", at)
	}
	if at := publishedAt(t, rig.database, later.ID); at != nil {
		t.Fatalf("the later event has published_at = %v while the comment's forward holds the holder's key, want it held back: a forward that waits holds the owner's later events behind it",
			at)
	}
	attempts, due := nextAttempt(t, rig.database, comment.ID)
	if attempts != 0 {
		t.Fatalf("attempt_count = %d while the forward waits on the comment's unpinned mentions, want 0: a wait is no failure", attempts)
	}
	if !waitsFromScan(due, frozen, frozen) {
		t.Fatalf("next_attempt_at = %v, want mentionPendingDelay = %v from the scan, the wait a blocked event takes", due, mentionPendingDelay)
	}
	if rows := heldDestinations(t, rig.database, commentID); slices.Contains(rows, roleTopic) {
		t.Fatalf("the comment holds fallback rows %v, want %s among them nowhere: the forward waits in the event's list while the bound holds, a row taking it over only past it (holdsTheForwardAsARow)",
			rows, roleTopic)
	}
}
