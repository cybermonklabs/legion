//go:build testhooks

package delivery_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAReopenMovesNoApprovalRequestOntoTheClosedVersionOfARetiredDocument(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := testserver.NewClosedSettlementHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An approval request on a document retired while closed", "Context\n")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Context\n")
	f := apitest.ClosedEditFixture{Handler: handler, Database: database, Documents: documentService, Spec: notes.ID, Clocks: []*clocktest.Fake{settles}}
	apitest.SettleNow(t, documentService, database, issue.PrimaryArtifactID, settles)
	apitest.SettleNow(t, documentService, database, notes.ID, settles)
	request := apitest.RequestApproval(t, handler, notes.ID)
	named := request.Approval.Version

	f.Peer = apitest.ConnectBrowserPeer(t, documentService, notes.ID)
	apitest.CloseArtifactIssue(t, handler, issue.Key)
	apitest.SettleNow(t, documentService, database, notes.ID, settles)
	closed := apitest.SettleClosedEdit(t, f, apitest.ReplaceFirstParagraph("Context", "Context, edited in the margin"))
	if closed <= named {
		t.Fatalf("the closed issue's settlement left notes.md at version %d, want a version above the %d the request names", closed, named)
	}
	apitest.RetireTestDocument(t, database, notes.ID)

	seq := apitest.LatestIssueSeq(t, database, issue.Key)
	apitest.ReopenAndSettle(t, f, issue.Key)
	if restored := apitest.ReadCarriedAsk(t, handler, request.ID); restored.Approval.Version != named {
		t.Fatalf("after the reopen the restored request names version %d of the retired notes.md, want version %d, the one it named before the close: FollowClosedIssueVersions moved it onto the retired document",
			restored.Approval.Version, named)
	}
	if ask := testserver.ReadBlockAsk(t, handler, request.ID); ask.State != "open" {
		t.Fatalf("after the reopen the approval request reads %s, want open", ask.State)
	}
	for _, event := range apitest.IssueEventsAfter(t, database, issue.Key, seq) {
		if event.Kind == "ask.edited" {
			t.Fatalf("the reopen appended %+v, want no ask.edited: no request moves onto a retired document", event)
		}
	}
}
