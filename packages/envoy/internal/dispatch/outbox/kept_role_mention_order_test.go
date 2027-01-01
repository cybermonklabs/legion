package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
)

// TestAMentionKeptForARolesFirstHolderWaitsForAnEarlierEventOwedToTheRole: a mention of a role of
// its own issue that no session holds is published on the role's topic and kept there for the
// role's first live holder (keptForIssueRole, publishForRole in internal/dispatch/api), and the
// listener hands the role's kept lane to that holder in the order the lane holds its copies. So
// the relay keeps the order the outbox keeps for the role's route: the mention's intent waits
// behind an earlier event of the issue that still owes the role's topic - the key the outbox
// records a role route it has not reached under (owedKeys), and the key the intent pass gives an
// intent of a role it can name no holder for (intentKey) - and is relayed once that event is
// published. This is #6218's rule for the base's mention sender, held for the relay.
//
// The comment's own event is published, so its intent is the intent pass's to relay, and the
// earlier event is recorded unpublished, owing the row's key as of the issue's last event (owed_seq
// at last_seq, so the key alone decides), and backed off past the test, so no batch publishes it.
// While it owes the role's topic, the pass relays nothing: the listener takes no publish and the
// intent stays pending. Once the event is published, the next pass relays the mention, which the
// listener keeps on the role's topic. The control is the same event owing another role's topic,
// which holds nothing: the first pass relays the mention.
func TestAMentionKeptForARolesFirstHolderWaitsForAnEarlierEventOwedToTheRole(t *testing.T) {
	t.Parallel()
	role := legionclaim.RoleToken("t", relayIssue, "reviewer")
	roleTopic := contracts.RoleTopicPrefix + role
	for _, row := range []struct {
		name  string
		owed  string
		holds bool
	}{
		{name: "the role's topic", owed: roleTopic, holds: true},
		{name: "control: another role's topic", owed: contracts.RoleTopicPrefix + legionclaim.RoleToken("t", relayIssue, "tester")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			listener := newStandInListener(t, nil, nil)
			rig := newRelayRig(t, listener)
			earlier := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(relayIssue), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new(relayIssue), Body: "An earlier word on T-1."}},
			})
			comment := rig.mention(t, "Whoever takes the review first, a word.", nil, "role:"+role)
			intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
			created := eventOfPost(t, rig.database, "comment.created", comment)
			if _, err := rig.database.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where id = $1`, created); err != nil {
				t.Fatalf("publish the comment's event: %v", err)
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				update event_delivery_state
				set published_at = null, owed_keys = array[$2], owed_seq = (select last_seq from issues where key = $3),
				    attempt_count = 1, next_attempt_at = now() + interval '1 hour'
				where id = $1
			`, earlier.ID, row.owed, relayIssue); err != nil {
				t.Fatalf("record the earlier event owing %s: %v", row.owed, err)
			}

			timers := clocktest.New(time.Time{})
			_, atRest := rig.runRelay(t, timers)
			key := model.CommentMentionIdempotencyKey(comment, "role:"+role, "steer", 1)
			if row.holds {
				atRest("the intent pass resting with the mention's intent behind the earlier event")
				if sends := listener.sendsUnder(key); len(sends) > 0 {
					t.Fatalf("the relay published the mention (%v) while the earlier event of %s owed %s: the role's first holder would take it before that event",
						sends, relayIssue, row.owed)
				}
				if held := intentByID(t, rig.database, intent.ID); held.State != model.IntentPending {
					t.Fatalf("the mention's intent reads %+v while the earlier event owed its key, want it pending", held)
				}
				if _, err := rig.database.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where id = $1`, earlier.ID); err != nil {
					t.Fatalf("publish the earlier event: %v", err)
				}
			}
			awaitFiring(t, timers, "the mention's intent settled", func() bool {
				return intentByID(t, rig.database, intent.ID).State != model.IntentPending
			})

			if sends := listener.sendsUnder(key); len(sends) != 1 || sends[0].role != role || sends[0].session != "" ||
				sends[0].answered != sendKeptPrefix+subjectnamestest.RoleTopic(role) {
				t.Fatalf("the listener took %v under the mention's key, want one publish kept on %s (it took %v in all)", sends, subjectnamestest.RoleTopic(role), listener.allSends())
			}
			attempt := commentAttempt(t, rig.database, comment, "role:"+role, 1)
			if attempt.state != model.DeliveryStateQueued || attempt.sessionID != nil {
				t.Fatalf("the mention's attempt reads %s naming %v, want it queued for the role's next holder, naming no session", attempt.state, attempt.sessionID)
			}
		})
	}
}
