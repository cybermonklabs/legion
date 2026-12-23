package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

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
				Payload: model.Message{ID: uuid.NewString(), IssueKey: new(relayIssue), Body: "An earlier word on T-1."},
			})
			comment := rig.mention(t, "Whoever takes the review first, a word.", nil, "role:"+role)
			intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
			created := eventOfPost(t, rig.database, "comment.created", comment)
			if _, err := rig.database.Pool.Exec(ctx, `update events set published_at = now() where id = $1`, created); err != nil {
				t.Fatalf("publish the comment's event: %v", err)
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				update events
				set published_at = null, owed_keys = array[$2], owed_seq = (select last_seq from issues where key = $3),
				    attempt_count = 1, next_attempt_at = now() + interval '1 hour'
				where id = $1
			`, earlier.ID, row.owed, relayIssue); err != nil {
				t.Fatalf("record the earlier event owing %s: %v", row.owed, err)
			}

			timers := clocktest.New(time.Time{})
			_, atRest := rig.runRelay(t, timers)
			key := model.CommentMentionIdempotencyKey(comment, "role:"+role, "steer")
			if row.holds {
				atRest("the intent pass resting with the mention's intent behind the earlier event")
				if sends := listener.sendsUnder(key); len(sends) > 0 {
					t.Fatalf("the relay published the mention (%v) while the earlier event of %s owed %s: the role's first holder would take it before that event",
						sends, relayIssue, row.owed)
				}
				if held := intentByID(t, rig.database, intent.ID); held.State != model.IntentPending {
					t.Fatalf("the mention's intent reads %+v while the earlier event owed its key, want it pending", held)
				}
				if _, err := rig.database.Pool.Exec(ctx, `update events set published_at = now() where id = $1`, earlier.ID); err != nil {
					t.Fatalf("publish the earlier event: %v", err)
				}
			}
			awaitFiring(t, timers, "the mention's intent settled", func() bool {
				return intentByID(t, rig.database, intent.ID).State != model.IntentPending
			})

			if sends := listener.sendsUnder(key); len(sends) != 1 || sends[0].role != role || sends[0].session != "" ||
				sends[0].answered != sendKeptPrefix+roleTopic {
				t.Fatalf("the listener took %v under the mention's key, want one publish kept on %s (it took %v in all)", sends, roleTopic, listener.allSends())
			}
			attempt := commentAttempt(t, rig.database, comment, "role:"+role, 1)
			if attempt.state != model.DeliveryStateQueued || attempt.sessionID != nil {
				t.Fatalf("the mention's attempt reads %s naming %v, want it queued for the role's next holder, naming no session", attempt.state, attempt.sessionID)
			}
		})
	}
}
