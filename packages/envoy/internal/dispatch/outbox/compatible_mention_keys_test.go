package outbox

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAPendingAttemptLeavesTheKeysOfSettledMentions(t *testing.T) {
	t.Parallel()
	mentionKey := func(session, post, target string) string {
		return contracts.AgentSendDedupeKey(session, model.CommentMentionIdempotencyKey(post, target, "steer"))
	}
	t.Run("several mentions of one comment", func(t *testing.T) {
		t.Parallel()
		const heldRole, holder = "held-role", "s-holder"
		ctx := context.Background()
		rig := newRelayRig(t, newStandInListener(t, nil, map[string]string{heldRole: holder}))
		post := seedComment(t, rig.database, relayIssue, model.Actor{Kind: "user", ID: "alice"}, "A comment with settled mentions.", nil)
		attempts := []struct{ target, session, state string }{
			{"role:a-pending", "s-sent", "resumed"},
			{"role:b-pending", "s-failed", "resumed"},
			{"role:c-pending", "s-only-pending", "resumed"},
			{"role:" + heldRole, "", "resumed"},
			{"role:z-sent", "s-sent", "sent"},
			{"role:y-failed", "s-sent", "failed"},
			{"role:z-failed", "s-failed", "failed"},
		}
		targets := make([]string, len(attempts))
		for index, attempt := range attempts {
			seedDelivery(t, rig.database, post, attempt.target, attempt.session, attempt.state)
			targets[index] = attempt.target
		}
		deliveries, err := mentionDeliveriesOf(ctx, rig.database.Pool, post)
		if err != nil {
			t.Fatal(err)
		}
		resolveUnpinnedRoleMentions(ctx, rig.deps(t), deliveries)
		settled := map[string]string{
			"s-sent":   mentionKey("s-sent", post, "role:z-sent"),
			"s-failed": mentionKey("s-failed", post, "role:z-failed"),
		}
		if !maps.Equal(deliveries.settledKeys, settled) {
			t.Errorf("the settled mentions' keys = %v, want %v", deliveries.settledKeys, settled)
		}
		if !maps.Equal(deliveries.deliveredMentions, map[string]struct{}{"s-sent": {}}) {
			t.Errorf("the sessions a mention delivered to = %v, want s-sent alone", deliveries.deliveredMentions)
		}
		failed := map[string]string{"s-sent": mentionKey("s-sent", post, "role:y-failed"), "s-failed": settled["s-failed"]}
		if !maps.Equal(deliveries.fallbackKeys, failed) {
			t.Errorf("the failed mentions' keys = %v, want %v", deliveries.fallbackKeys, failed)
		}
		if got, want := deliveries.unpinned.keyFor(holder), mentionKey(holder, post, "role:"+heldRole); got != want {
			t.Errorf("the pending mention that names no session gives its holder the key %q, want %q", got, want)
		}
		skip, kept, err := decideKeptIntentCopy(ctx, rig.deps(t), post, "another-role", targets)
		if err != nil || skip || !maps.Equal(kept, settled) {
			t.Errorf("the copy kept for another role: skip=%t keys=%v error=%v, want it kept with %v", skip, kept, err, settled)
		}
	})
	t.Run("a failed attempt and its pending Retry", func(t *testing.T) {
		t.Parallel()
		rig := newRelayRig(t, newStandInListener(t, nil, nil))
		db := rig.database
		thread := seedLaterCarriedRows(t, db, "A carried thread.", laterCarried)
		post := seedLaterRetriedByBoth(t, db, rig, thread, laterTaken, "s-taken, a reply that both builds retried.", laterBothDue)
		requirePendingBesideFailed(t, db, post, laterTaken, mentionKey(laterTaken, post, "session:"+laterTaken))
	})
	for _, intended := range []bool{true, false} {
		t.Run(fmt.Sprintf("a carried message's attempt that this build owns, with its intent %t", intended), func(t *testing.T) {
			t.Parallel()
			rig := newRelayRig(t, newStandInListener(t, nil, nil))
			db := rig.database
			post := seedLaterCarriedMessageOwed(t, db)
			if intended {
				seedOwnMessageIntent(t, db, post, laterMoved)
			}
			seedDelivery(t, db, post, "session:"+laterMoved, laterMoved, "failed")
			requirePendingBesideFailed(t, db, post, laterMoved, mentionKey(laterMoved, post, "session:"+laterMoved))
		})
	}
}

func requirePendingBesideFailed(t *testing.T, database *store.Store, post, session, key string) {
	t.Helper()
	deliveries, err := mentionDeliveriesOf(context.Background(), database.Pool, post)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{session: key}
	if !maps.Equal(deliveries.settledKeys, want) || !maps.Equal(deliveries.fallbackKeys, want) {
		t.Errorf("the settled keys are %v and the failed ones %v, want the failed attempt's on both, %v",
			deliveries.settledKeys, deliveries.fallbackKeys, want)
	}
	if len(deliveries.deliveredMentions) != 0 {
		t.Errorf("a mention counts as delivered to %v, want nobody: one attempt failed and one is pending", deliveries.deliveredMentions)
	}
	if state := deliveries.sessions.state(session); state != mentionResending {
		t.Errorf("the mention's state is %v, want its pending attempt's, %v", state, mentionResending)
	}
}

func seedOwnMessageIntent(t *testing.T, database *store.Store, post, session string) {
	t.Helper()
	laterExec(t, database, "this build's message intent of the carried message's attempt", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'message', message_id, $2, attempt, 'issue:' || $3, session_id, 'direct', delivery, $4, claimed_at, created_at
		from message_deliveries where message_id = $1
	`, post, "session:"+session, relayIssue, model.MessageIdempotencyKey(post, "steer"))
}
