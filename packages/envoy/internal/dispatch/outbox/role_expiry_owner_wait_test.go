package outbox

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A kept delivery's expiry settles its post's attempts under the post's owner lock, which it waits
// for before its holder transaction begins (keptPostHold, inHolderTransaction). With that lock
// held by another writer of the issue for storetest.RouteHeldWaitSpan, a wait that crosses one full
// try and ends inside the record's own bound (recordTimeout, 5 s), the expiry pass waits on the
// hold's statement with no transaction of its own older than storetest.HeldWaitTransactionBound,
// and once the lock is given back settles the attempt the copy carried, in another
// virtualtransaction than its waits, and appends its receipt.
func TestAKeptDeliverysExpiryWaitsForItsPostsOwnerOutsideItsTransaction(t *testing.T) {
	// Not parallel: checks storetest.HeldWaitTransactionBound over a hold of storetest.RouteHeldWaitSpan.
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			rig := newRoleRig(t)
			role := "kept-delivery-held-" + kind.post
			rig.silent(t, contracts.RoleTopicPrefix+role)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, queued)
			outbox := holding(t, rig.deps())
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			expire(t, rig.client, role, kept)
			failed, samples := storetest.HoldPastTriesFor(t, rig.database, 0, storetest.RouteHeldWaitSpan,
				storetest.HeldOwner(store.IssueOwner("T-1"), store.OwnerHoldStatement),
				func() bool {
					_, failed := outbox.passKeptExpiries(context.Background(), unfenced{})
					return failed
				})
			samples.RequireOutside(t, store.OwnerHoldStatement)
			if failed {
				t.Fatal("the expiry pass reported a failure once the owner lock was given back")
			}
			checkKeptDeliverySettled(t, rig, subscription, post, role, []roleAttempt{expiredAttempt(queued)}, []roleAttempt{queued})
		})
	}
}
