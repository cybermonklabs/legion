//go:build testhooks

package delivery_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestARelaySettleAnInstallOvertakesTellsOfItsUndeliveredSendOnceWithoutSendingAgain(t *testing.T) {
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, moves := range []int{1, 2} {
			name := kind + ", one install"
			if moves == 2 {
				name = kind + ", two installs"
			}
			t.Run(name, func(t *testing.T) {
				pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				receiptsBefore := relayReceiptCount(t, rig, kind)
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"})
				schema := pmdoc.ServedSchema()
				installs := []pmdoc.BlockSchema{pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2)}
				checks := apitest.InstallAtDirectCommit(t, installs[:moves]...)
				relayed := testserver.RelayOnce(t, rig.server, rig.database, post.ID)
				docs.OnTransactionSchemaCheckForTest(nil)
				if *checks != 2 || pmdoc.ServedSchema() == schema {
					t.Fatalf("the settle reached %d commit checks, schema moved=%t; want both attempts checked after an install",
						*checks, pmdoc.ServedSchema() != schema)
				}
				requests := rig.sender.requests()
				if len(requests) != 1 || requests[0].PublicationID == "" || requests[0].PublicationID != requests[0].Envelope.DedupeKey {
					t.Fatalf("the role service took %+v, want the one send under its listener dedupe key", requests)
				}
				comments := apitest.UndeliveredComments(t, rig.database)
				receipts := relayReceiptCount(t, rig, kind) - receiptsBefore
				attempt := attemptOfPost(t, rig.database, post, 1)
				intent := testserver.IntentOfPost(t, rig.database, post.ID)
				if moves == 2 {
					if !errors.Is(relayed, docs.ErrSchemaChangedDuringWrite) {
						t.Fatalf("relay error=%v, want the retryable schema refusal", relayed)
					}
					if len(comments) != 0 || receipts != 0 || attempt.state != model.DeliveryStatePending || intent.State != model.IntentPending {
						t.Fatalf("two installs stored comments %q, %d receipts, attempt %+v and intent %+v; want none and both still pending",
							comments, receipts, attempt, intent)
					}
					return
				}
				if relayed != nil {
					t.Fatalf("relay the intent of %s: %v", post.ID, relayed)
				}
				if len(comments) != 1 || !strings.HasPrefix(comments[0], rig.issue+": Dispatch did not deliver ") {
					t.Fatalf("the undelivered comments are %q, want the one the repeated settle wrote", comments)
				}
				if receipts != 1 || attempt.state != model.DeliveryStateFailed || intent.State == model.IntentPending {
					t.Fatalf("the repeated settle stored %d receipts, attempt %+v and intent %+v; want one receipt and both ended",
						receipts, attempt, intent)
				}
			})
		}
	}
}

func relayReceiptCount(t *testing.T, rig *roleSendRig, kind string) int {
	t.Helper()
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select count(*) from events where issue_key = $1 and type = $2`, rig.issue, kind+".delivery").Scan(&count); err != nil {
		t.Fatalf("count the %s receipts of %s: %v", kind, rig.issue, err)
	}
	return count
}
