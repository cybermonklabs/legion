package outbox

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestReleaseOneSettlesAKeptCopysEndTheBaseRecorded: a kept copy's end that a base process's
// expiry pass recorded and did not settle - a kept_delivery_expiries record of post kind comment
// whose attempt is still queued under the copy's envelope - is settled by release 1's next
// expiry pass: the attempt fails with model.KeptDeliveryExpiredError and its envelope cleared, and
// its comment.delivery receipt is appended on the post's owner and published. A record that
// carries forward_unconfirmed keeps it on the attempt's error and its receipt, so a card still
// warns that a Retry in another mode delivers the post again. A carried post no session owns has
// no owner to lock or to append a receipt on: its attempt is settled with the same error and no
// receipt. The record stays for the prune. With no such pass the attempt stays queued for good;
// with the record's forward_unconfirmed dropped, the first row's receipt lacks the warning.
func TestReleaseOneSettlesAKeptCopysEndTheBaseRecorded(t *testing.T) {
	for _, tc := range []struct {
		name    string
		forward bool
		failure string
	}{
		{"the base's record carries forward_unconfirmed", true, contracts.KeptForwardUnconfirmedCause},
		{"the base's record carries no forward_unconfirmed", false, model.KeptDeliveryExpiredError(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRoleRig(t)
			const role = "kept-end-the-base-recorded"
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: sqlNull, envelope: "the-base-kept-copy",
				state: model.DeliveryStateQueued, failure: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, queued)
			if _, err := rig.database.Pool.Exec(context.Background(), `
				insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed)
				values ($1, $2, 'comment', $3, $4)`, queued.envelope, role, post.ID, tc.forward); err != nil {
				t.Fatalf("record the copy's end as the base's pass does: %v", err)
			}
			outbox := holding(t, rig.deps())
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()

			passExpiries(t, outbox)

			checkKeptDeliverySettledWith(t, rig, subscription, post, role, []roleAttempt{expiredAttemptWith(queued, tc.failure)}, []roleAttempt{queued}, tc.failure)
			want := []keptDeliveryExpiryRow{{envelope: queued.envelope, role: role, kind: listenerwire.DispatchPostComment, post: post.ID, forward: tc.forward}}
			if got := keptDeliveryExpiryRows(t, rig.database); !slices.Equal(got, want) {
				t.Fatalf("the records of kept deliveries' ends are %+v, want %+v, kept for the prune", got, want)
			}
		})
	}
	t.Run("a carried post no session owns", func(t *testing.T) {
		rig := newRoleRig(t)
		const role = "kept-end-the-base-recorded-unowned"
		unowned := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage}
		if err := rig.database.Pool.QueryRow(context.Background(), `
			insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'For the role, on no issue.', $1)
			returning id::text`, "role:"+role).Scan(&unowned.ID); err != nil {
			t.Fatalf("create the message to role %s on no issue: %v", role, err)
		}
		queued := roleAttempt{
			attempt: 1, delivery: "aside", session: "", envelope: "the-base-kept-copy",
			state: model.DeliveryStateQueued, failure: sqlNull,
		}
		seedRoleAttempts(t, rig.database, unowned, role, queued)
		if _, err := rig.database.Pool.Exec(context.Background(), `
			insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed)
			values ($1, $2, 'comment', $3, true)`, queued.envelope, role, unowned.ID); err != nil {
			t.Fatalf("record the copy's end as the base's pass does: %v", err)
		}
		outbox := holding(t, rig.deps())

		passExpiries(t, outbox)

		if got, want := roleAttempts(t, rig.database, unowned), []roleAttempt{expiredAttemptWith(queued, contracts.KeptForwardUnconfirmedCause)}; !slices.Equal(got, want) {
			t.Fatalf("the carried post's attempts are %+v, want %+v", got, want)
		}
		if receipts := deliveryReceipts(t, rig.database, unowned); len(receipts) != 0 {
			t.Fatalf("the carried post no session owns has receipts %+v, want none", receipts)
		}
	})
}
