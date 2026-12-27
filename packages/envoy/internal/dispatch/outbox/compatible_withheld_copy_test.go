package outbox

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACopyNamesASendThatAListenerWithheld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		reported bool
	}{
		{"a listener reported that it withheld the send", true},
		{"the send failed with the same words, and no listener reported it", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored, copiedMention: answersStored}, nil)
			comment := rig.mention(t, "s-copied, please read this.", nil, copiedTarget)
			created := eventOfPost(t, rig.database, "comment.created", comment)
			rig.scanWithEachCopyRefused(t)
			if sent := commentAttempt(t, rig.database, comment, copiedTarget, 1); sent.state != "sent" {
				t.Fatalf("the mention's attempt reads %+v before the report, want sent", sent)
			}
			if row.reported {
				laterExec(t, rig.database, "the listener's report of the send's frame", `
					insert into delivery_frame_reports (post_id, event_id, withheld_reason)
					select comment_id, envelope_id, 'project_not_held' from comment_deliveries where comment_id = $1
				`, comment)
			}
			laterExec(t, rig.database, "the attempt, not delivered", `
				update comment_deliveries set state = 'failed', error = 'project_not_held', envelope_id = null where comment_id = $1
			`, comment)
			rig.dueEvent(t, created)
			rig.box.scan(testwait.Context(t), unfenced{})

			var want []contracts.DispatchCommentSend
			if row.reported {
				want = append(want, rig.firstSend(t, comment, copiedTarget, created))
			}
			if sends, listed := copySends(t, rig.copyTo(t, compatibleClaimant, created)); !listed || !slices.Equal(sends, want) {
				t.Errorf("the claimant's copy names %+v (listed %t), want %+v", sends, listed, want)
			}
		})
	}
}
