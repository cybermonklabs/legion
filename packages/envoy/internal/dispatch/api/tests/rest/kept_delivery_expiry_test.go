//go:build testhooks

package rest_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func keptReceipts(kind, state, failure string) string {
	if kind == listenerwire.DispatchPostComment {
		return state + "/" + failure + "//"
	}
	return state + "/" + failure
}

// The notice that a copy ended can be read before the relay records the attempt that the copy carries: queued, where
// Envoy kept it, or sent, where Envoy had handed the post to the role's holder and took it back when that one gave
// the role up. The attempt is still pending then, so the notice settles nothing, and no other notice comes. The
// relay's settle reads the end that the outbox recorded, and ends the attempt as the notice would have.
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
	outcomes := []struct {
		name                              string
		queued                            bool
		intent, state, ended, unconfirmed string
	}{
		{"kept", true, model.IntentQueued, model.DeliveryStateQueued, model.KeptDeliveryExpiredError(false), model.KeptDeliveryExpiredError(true)},
		{"sent to the holder", false, model.IntentSent, model.DeliveryStateSent, rolesend.UnreadCause, rolesend.UnreadCause},
	}
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, outcome := range outcomes {
			for _, tc := range []struct {
				name                       string
				recordRole, recordEnvelope string
				forward                    bool
				failure                    string
			}{
				{"the outbox has read no notice", "", "", false, ""},
				{"the outbox read the notice that the copy ended", role, envelope, false, outcome.ended},
				{"the outbox read the notice that the copy's forward may have reached the holder", role, envelope, true, outcome.unconfirmed},
				{"the notice is another role's", another, envelope, true, ""},
				{"the notice is another copy's", role, "another-envelope", true, ""},
			} {
				t.Run(kind+", "+outcome.name+", "+tc.name, func(t *testing.T) {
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
					settledAs, err := attempt.Settle(*conversations.NewSendOutcomeForTest(conversations.SendOutcomeFieldsForTest{EnvelopeID: &reported, Queued: outcome.queued}))
					if err != nil {
						t.Fatalf("settle the attempt: %v", err)
					}
					state, failure, kept, receipts := attempt.Read()
					if want := tc.failure; want != "" {
						if settledAs != model.IntentFailed || state != model.DeliveryStateFailed || failure == nil || *failure != want ||
							kept != nil || receipts != keptReceipts(kind, model.DeliveryStateFailed, want) {
							t.Fatalf("the attempt settled %q, is %q with error %v and envelope %v, receipts %q; want it failed with %q, no envelope and a receipt that says so",
								settledAs, state, failure, kept, receipts, want)
						}
						return
					}
					if settledAs != outcome.intent || state != outcome.state || failure != nil ||
						kept == nil || *kept != envelope || receipts != keptReceipts(kind, outcome.state, "") {
						t.Fatalf("the attempt settled %q, is %q with error %v and envelope %v, receipts %q; want it %s under %q",
							settledAs, state, failure, kept, receipts, outcome.state, envelope)
					}
				})
			}
		}
	}
}
