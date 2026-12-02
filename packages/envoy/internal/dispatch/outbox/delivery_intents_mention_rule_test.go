package outbox

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestASessionWhoseMentionFailsGetsItsOtherCopyAfterTheIntent: a session whose mention's intent
// ends failed still gets the comment, by the copy the comment's event owes it anyway, and a
// session whose mention was sent gets the mention alone (dispatch://INFRA-7343, D4; plan v9, W1
// and W4's mention rule for an event that has intents). s-d4 is owed a copy of the comment two
// ways, a row each: as the follower of the ask the comment answers (it opened the ask, as
// dispatch-claimant-delivery.sh's mention-failed-follower case has it), and as the session that
// holds the issue (its mention-failed-claimant case). The comment mentions s-d4. Where the
// stand-in refuses the mention as the listener refuses a mode the session does not advertise
// (403), the copy reaches s-d4's subject once, after the intent settled failed - the intent's
// state as the copy was published is written beside it (lanePublisher.note) - under the failed
// mention's key, contracts.AgentSendDedupeKey(s-d4, the mention's idempotency key), so a host that
// holds the mention drops it; and no comment_fallback_copies row is written for the comment, whose
// copy waits on the intent's chain instead. Where the stand-in takes the mention, s-d4's subject
// holds the mention once and no copy of the comment's event.
func TestASessionWhoseMentionFailsGetsItsOtherCopyAfterTheIntent(t *testing.T) {
	t.Parallel()
	const session = "s-d4"
	for _, row := range []struct {
		name     string
		claimant bool
		refused  bool
	}{
		{name: "a follower whose mention fails", refused: true},
		{name: "a follower whose mention is sent"},
		{name: "the claimant whose mention fails", claimant: true, refused: true},
		{name: "the claimant whose mention is sent", claimant: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answer := answersStored
			if row.refused {
				answer = answersModeRefused
			}
			listener := newStandInListener(t, map[string]string{session: answer}, nil)
			rig := newRelayRig(t, listener, true)
			input := map[string]any{}
			if row.claimant {
				claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: session})
			} else {
				input["ask_id"] = seedAsk(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: session}, "Which order does the publisher keep?")
			}
			comment := rig.mention(t, "s-d4, keep the current order.", input, "session:"+session)
			intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
			created := eventOfPost(t, rig.database, "comment.created", comment)
			rig.published.setNote(func(to string, item contracts.Envelope) string {
				if to != session || item.EventID != envelopeKey(created) {
					return ""
				}
				intents, err := readDeliveryIntents(context.Background(), rig.database, `post_id = $1`, comment)
				if err != nil {
					return "unread: " + err.Error()
				}
				var states []string
				for _, intent := range intents {
					states = append(states, intent.State)
				}
				return strings.Join(states, ",")
			})

			rig.runRelay(t, nil)
			settled := awaitIntentSettled(t, rig.database, intent.ID)
			waitFor(t, fmt.Sprintf("the comment's event %d published", created), func() bool {
				return publishedAt(t, rig.database, created) != nil
			})

			key := model.CommentMentionIdempotencyKey(comment, "session:"+session, "steer")
			lane := listener.lanes.of(session)
			if !row.refused {
				if settled.State != model.IntentSent {
					t.Fatalf("the mention's intent settled as %+v, want sent", settled)
				}
				if countOfCopies(lane, sendOf(key)) != 1 || countOfCopies(lane, envelopeKey(created)) != 0 {
					t.Fatalf("%s's subject holds %+v, want the mention once and no copy of the comment's event %d beside it", session, lane, created)
				}
				return
			}
			if settled.State != model.IntentFailed {
				t.Fatalf("the mention's intent settled as %+v, want failed on the stand-in's refusal", settled)
			}
			if copies := countOfCopies(lane, envelopeKey(created)); copies != 1 {
				t.Fatalf("%s's subject holds %d copies of the comment's event %d (%+v), want one: the copy it is owed, once its mention failed",
					session, copies, created, lane)
			}
			taken := lane[indexOf(lane, envelopeKey(created))]
			if want := contracts.AgentSendDedupeKey(session, key); taken.key != want {
				t.Fatalf("the copy of the comment reached %s under %q, want the failed mention's key %q", session, taken.key, want)
			}
			if taken.note != model.IntentFailed {
				t.Fatalf("the copy of the comment reached %s while the mention's intent read %q, want it after the intent settled %s",
					session, taken.note, model.IntentFailed)
			}
			var held int
			if err := rig.database.Pool.QueryRow(context.Background(),
				`select count(*) from comment_fallback_copies where comment_id = $1`, comment).Scan(&held); err != nil {
				t.Fatalf("count the comment's fallback copies: %v", err)
			}
			if held != 0 {
				t.Fatalf("the outbox wrote %d comment_fallback_copies rows for a comment whose mention has an intent, want none", held)
			}
		})
	}
}
