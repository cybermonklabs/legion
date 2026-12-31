//go:build testhooks

package rest_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func keptReceipts(kind, state, failure string) string {
	if kind == listenerwire.DispatchPostComment {
		return state + "/" + failure + "//"
	}
	return state + "/" + failure
}

// The outbox settles the attempts of a kept delivery's copy that are queued when the listener's
// notice that the copy ended is read, and the notice can be read before the relay records the
// attempt queued: the send's report waits on a transaction of its own, so the attempt is still
// pending and the notice settles nothing. The outbox records the end of the copy under the post's
// owner lock, and the relay's settle, which takes the same lock, reads it before it writes queued
// (settleRelayIntent, keptDeliveryExpired) and settles the attempt and its intent failed instead,
// with the error that says whether the copy's forward may have reached the role's holder, its
// envelope cleared and its receipt saying the same, so the attempt ends settled in either order,
// for a comment and for a message alike, as the base's sender settled it. A notice that names
// another role's copy, or another copy, is no record of this attempt's, and the attempt is queued
// as ever. With the check taken away, every row ends queued, and the two rows that expect the
// attempt failed - the notice that the copy ended, and the notice that its forward may have
// reached the holder - fail.
func TestAKeptDeliverysAttemptSettledAfterTheNoticeOfItsCopyWasReadEndsFailed(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A delivery kept for a role", "before")
	s := testserver.DirectServer(deps)
	const (
		role     = "legion-kept-planner"
		another  = "legion-kept-other"
		envelope = "kept-copy-envelope"
	)
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, tc := range []struct {
			name                       string
			recordRole, recordEnvelope string
			forward                    bool
			failed                     bool
		}{
			{"the outbox has read no notice", "", "", false, false},
			{"the outbox read the notice that the copy ended", role, envelope, false, true},
			{"the outbox read the notice that the copy's forward may have reached the holder", role, envelope, true, true},
			{"the notice is another role's", another, envelope, true, false},
			{"the notice is another copy's", role, "another-envelope", true, false},
		} {
			t.Run(kind+", "+tc.name, func(t *testing.T) {
				ctx := context.Background()
				attempt := testserver.SeedKeptAttempt(t, s, database, issue.Key, kind, "role:"+role)
				if tc.recordRole != "" {
					tx, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatalf("begin the outbox's record: %v", err)
					}
					defer tx.Rollback(ctx)
					end := store.KeptDeliveryExpiry{EnvelopeID: tc.recordEnvelope, Role: tc.recordRole, PostKind: kind, PostID: attempt.Post.ID}
					if err := store.RecordKeptDeliveryExpiry(ctx, tx, end, tc.forward); err != nil {
						t.Fatalf("record the end of the copy: %v", err)
					}
					if err := tx.Commit(ctx); err != nil {
						t.Fatalf("commit the outbox's record: %v", err)
					}
				}
				reported := envelope
				settledAs, err := attempt.Settle(*conversations.NewSendOutcomeForTest(conversations.SendOutcomeFieldsForTest{EnvelopeID: &reported, Queued: true}))
				if err != nil {
					t.Fatalf("settle the attempt: %v", err)
				}
				state, failure, kept, receipts := attempt.Read()
				if tc.failed {
					want := model.KeptDeliveryExpiredError(tc.forward)
					if settledAs != model.IntentFailed || state != model.DeliveryStateFailed || failure == nil || *failure != want ||
						kept != nil || receipts != keptReceipts(kind, model.DeliveryStateFailed, want) {
						t.Fatalf("the attempt settled %q, is %q with error %v and envelope %v, receipts %q; want it failed with %q, no envelope and a receipt that says so",
							settledAs, state, failure, kept, receipts, want)
					}
					return
				}
				if settledAs != model.IntentQueued || state != model.DeliveryStateQueued || failure != nil ||
					kept == nil || *kept != envelope || receipts != keptReceipts(kind, model.DeliveryStateQueued, "") {
					t.Fatalf("the attempt settled %q, is %q with error %v and envelope %v, receipts %q; want it queued under %q",
						settledAs, state, failure, kept, receipts, envelope)
				}
			})
		}
	}
}
