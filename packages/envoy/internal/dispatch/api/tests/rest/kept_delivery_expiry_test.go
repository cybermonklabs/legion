//go:build testhooks

package rest_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func keptReceipts(state, failure string) string {
	return state + "/" + failure + "//"
}

// The notice that a copy ended can be read before the relay records the attempt that the copy carries: queued, where
// Envoy kept it, or sent, where Envoy had handed the post to the role's holder and took it back when that one gave
// the role up. The attempt is still pending then, so the notice settles nothing, and no other notice comes. The
// relay's settle reads the end that the outbox recorded, and ends the attempt as the notice would have. The kind that
// the end was recorded under decides nothing: an end can name the post as a message where its attempt is a comment's.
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
	otherKind := map[string]string{
		listenerwire.DispatchPostComment: listenerwire.DispatchPostMessage,
		listenerwire.DispatchPostMessage: listenerwire.DispatchPostComment,
	}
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
				recordKind                 string
				forward                    bool
				failure                    string
			}{
				{"the outbox has read no notice", "", "", "", false, ""},
				{"the outbox read the notice that the copy ended", role, envelope, kind, false, outcome.ended},
				{"the outbox read the notice that the copy's forward may have reached the holder", role, envelope, kind, true, outcome.unconfirmed},
				{"the outbox recorded the end under the post's other kind", role, envelope, otherKind[kind], true, outcome.unconfirmed},
				{"the notice is another role's", another, envelope, kind, true, ""},
				{"the notice is another copy's", role, "another-envelope", kind, true, ""},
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
						end := store.KeptDeliveryExpiry{EnvelopeID: tc.recordEnvelope, Role: tc.recordRole, PostKind: tc.recordKind, PostID: attempt.Post.ID}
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
							kept != nil || receipts != keptReceipts(model.DeliveryStateFailed, want) {
							t.Fatalf("the attempt settled %q, is %q with error %v and envelope %v, receipts %q; want it failed with %q, no envelope and a receipt that says so",
								settledAs, state, failure, kept, receipts, want)
						}
						return
					}
					if settledAs != outcome.intent || state != outcome.state || failure != nil ||
						kept == nil || *kept != envelope || receipts != keptReceipts(outcome.state, "") {
						t.Fatalf("the attempt settled %q, is %q with error %v and envelope %v, receipts %q; want it %s under %q",
							settledAs, state, failure, kept, receipts, outcome.state, envelope)
					}
				})
			}
		}
	}
}

func TestASettleWaitsForTheRecordOfTheEndOfItsKeptCopy(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A delivery kept for a role", "before")
	const role, envelope = "legion-kept-planner", "kept-copy-envelope"
	attempt := testserver.SeedKeptAttempt(t, testserver.DirectServer(deps), database, issue.Key, listenerwire.DispatchPostComment, "role:"+role)
	ctx := testwait.Context(t)
	outbox, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the outbox's record: %v", err)
	}
	testcleanup.Add(t, func() { _ = outbox.Rollback(context.Background()) })
	end := store.KeptDeliveryExpiry{EnvelopeID: envelope, Role: role, PostKind: attempt.Post.Kind, PostID: attempt.Post.ID}
	if err := store.RecordKeptDeliveryExpiry(ctx, outbox, end, false); err != nil {
		t.Fatalf("record the end of the copy: %v", err)
	}
	type answer struct {
		state string
		err   error
	}
	settled := make(chan answer, 1)
	go func() {
		reported := envelope
		state, err := attempt.Settle(*conversations.NewSendOutcomeForTest(conversations.SendOutcomeFieldsForTest{EnvelopeID: &reported, Queued: true}))
		settled <- answer{state, err}
	}()
	testwait.UntilBeforeAnswer(t, "the settle to queue behind the record of the end", "the settle", settled, func() (int, bool) {
		waiting, err := storetest.LockWaiters(ctx, outbox)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
	if err := outbox.Commit(ctx); err != nil {
		t.Fatalf("commit the outbox's record: %v", err)
	}
	if got := testwait.Receive(t, "the settle", settled); got.err != nil || got.state != model.IntentFailed {
		t.Fatalf("the settle answered %+v, want the intent failed", got)
	}
	if state, failure, kept, _ := attempt.Read(); state != model.DeliveryStateFailed || failure == nil ||
		*failure != model.KeptDeliveryExpiredError(false) || kept != nil {
		t.Errorf("the attempt is %q with error %v and envelope %v, want it failed as its copy ended, with no envelope", state, failure, kept)
	}
}
