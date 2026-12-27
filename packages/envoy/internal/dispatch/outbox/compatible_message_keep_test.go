package outbox

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestCompatibleMessageKeepEndsOnlyThisBuildsAttemptsAtItsRole(t *testing.T) {
	t.Parallel()
	target := "role:" + unheldRole
	rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored}, nil)
	moved := rig.moved(t, toS("Please check the first part of the release notes."), map[string]any{
		"body": "Please check the second part of the release notes.", "target": target, "delivery": "steer",
	})
	reply := rig.mention(t, "Can you read this part too?", map[string]any{"reply_to": moved[0]}, claimantTarget)
	rig.scan(t)
	rig.edit(t, reply, mentionOfTheRole)
	rig.scan(t)
	if got := laterString(t, rig.database, "the reply's one target", `select coalesce(target, 'none') from messages where id = $1`, reply); got != "none" {
		t.Fatalf("the reply with two mentions has the target %s, want none", got)
	}
	laterExec(t, rig.database, "the message's own attempt, kept for the role", `
		update message_deliveries set state = 'queued', envelope_id = 'kept-for-the-role', error = null
		where message_id = $1 and attempt = 1
	`, moved[1])
	created := eventOfPost(t, rig.database, "message.created", moved[1])
	later := rig.release1Retry(t, release1Retry{post: moved[1], target: target, mode: "aside", event: &created})
	laterExec(t, rig.database, "release 1's Retry, kept for the role", `
		update comment_deliveries set state = 'queued', envelope_id = 'kept-by-release-1'
		where comment_id = $1 and target = $2 and attempt = $3
	`, moved[1], target, later)

	for _, row := range []struct {
		name, post     string
		number, legacy int
		ends           bool
	}{
		{"of a message to the role", moved[1], 1, 1, true},
		{"of a reply that names a second target", reply, 1, 2, true},
		{"of an attempt that release 1 sends", moved[1], later, later, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: row.post}
			envelope := laterString(t, rig.database, "the kept copy's envelope", `
				select envelope_id from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 and state = 'queued'
			`, row.post, target, row.number)
			ctx := testwait.Context(t)
			if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
				_, held, err := settleKeptDelivery(ctx, rig.box.deps, tx, post, bus.KeptCopyExpiry{EventID: envelope, Role: unheldRole, Sequence: 1})
				if err == nil && !held {
					t.Error("the notice of the kept copy was passed over")
				}
				return err
			}); err != nil {
				t.Fatalf("settle the notice of the kept copy: %v", err)
			}

			expired := model.KeptDeliveryExpiredError(false)
			want, wantReceipts := compatibleAttempt{state: model.DeliveryStateQueued}, 0
			if row.ends {
				want, wantReceipts = compatibleAttempt{state: model.DeliveryStateFailed, failure: expired}, 1
			}
			if comment, message := rig.sides(t, row.post, target, row.number); comment != want || message != want {
				t.Errorf("the attempt reads %+v on the comment and %+v on the message, want %+v on both", comment, message, want)
			}
			receipts := 0
			for _, receipt := range deliveryReceipts(t, rig.database, post) {
				payload, ok := receipt.Payload.(model.MessageDeliveryEventPayload)
				if ok && payload.Attempt == row.legacy && payload.Target == target && payload.Error == expired {
					receipts++
				}
			}
			if receipts != wantReceipts {
				t.Errorf("the notice wrote %d message.delivery receipts of attempt %d at the role, want %d", receipts, row.legacy, wantReceipts)
			}
		})
	}
}
