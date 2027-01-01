//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAReopenedApprovalRequestNamesTheVersionAClosedSettlementWrote(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		stored []string
	}{
		{name: "a version that holds the last change"},
		{name: "a change after the version left the text as it was, and the reopen owes the document a settlement", stored: []string{
			`update artifact_versions set doc_update_version = doc_update_version - 1
			 where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)`,
			`insert into doc_ask_block_authors (artifact_id, block_id, actor) values ($1, 'q1', '{"kind":"user","id":"alice"}')`,
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			handler, database, documentService, settles := testserver.NewClosedSettlementHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approval and a margin edit", "Context\n")
			f := apitest.ClosedEditFixture{Handler: handler, Database: database, Documents: documentService, Spec: issue.PrimaryArtifactID, Clocks: []*clocktest.Fake{settles}}
			apitest.SettleNow(t, documentService, database, f.Spec, settles)
			request := apitest.RequestApproval(t, handler, f.Spec)
			named := request.Approval.Version
			if before := testserver.ReadBlockAsk(t, handler, request.ID); before.State != "open" || before.WaitingOn != "human" {
				t.Fatalf("approval request before the close = %s waiting on %q, want open waiting on human", before.State, before.WaitingOn)
			}

			f.Peer = apitest.ConnectBrowserPeer(t, documentService, f.Spec)
			apitest.CloseArtifactIssue(t, handler, issue.Key)
			apitest.SettleNow(t, documentService, database, f.Spec, settles)
			closed := apitest.SettleClosedEdit(t, f, apitest.ReplaceFirstParagraph("Context", "Context, edited in the margin"))
			if _, written := testserver.DocumentTexts(t, handler, f.Spec); closed <= named || !strings.Contains(written, "edited in the margin") {
				t.Fatalf("the closed issue's settlement left the spec at version %d reading:\n%s\nwant a version above the %d the request names, holding the edit",
					closed, written, named)
			}
			if still := apitest.ReadCarriedAsk(t, handler, request.ID); still.Approval.Version != named {
				t.Fatalf("the closed issue's settlement moved the withdrawn request to version %d, want it left at %d", still.Approval.Version, named)
			}

			for _, statement := range c.stored {
				if stored, err := database.Pool.Exec(context.Background(), statement, f.Spec); err != nil || stored.RowsAffected() != 1 {
					t.Fatalf("%s: %v (%v), want one row", statement, stored, err)
				}
			}
			seq := apitest.LatestIssueSeq(t, database, issue.Key)
			apitest.ReopenIssue(t, f, issue.Key)
			if reopened := apitest.ReadCarriedAsk(t, handler, request.ID); reopened.Approval.Version != closed {
				t.Errorf("the request names version %d once the issue is open again and before a settlement, want version %d, the newest", reopened.Approval.Version, closed)
			}
			apitest.SettleReopened(t, f)
			restored := apitest.AwaitSettledOn(t, fmt.Sprintf("the restored request to name version %d, the one the closed issue's settlement wrote (the request)", closed), func() (apitest.CarriedAsk, bool) {
				read := apitest.ReadCarriedAsk(t, handler, request.ID)
				return read, read.Approval.Version == closed
			}, settles)
			if ask := testserver.ReadBlockAsk(t, handler, request.ID); ask.State != "open" || ask.WaitingOn != "agent" || restored.Approval.RequestedVersion != named {
				t.Fatalf("restored request = %s waiting on %q requested at version %d, want open waiting on its agent, requested at %d, since version %d changed the text",
					ask.State, ask.WaitingOn, restored.Approval.RequestedVersion, named, closed)
			}
			var edits []apitest.LoggedEvent
			for _, event := range apitest.IssueEventsAfter(t, database, issue.Key, seq) {
				if event.Kind == "ask.edited" {
					edits = append(edits, event)
				}
			}
			alice := model.Actor{Kind: "user", ID: "alice"}
			if len(edits) != 1 || edits[0].Quiet || !edits[0].Notify || !edits[0].Actor.SameAs(alice) {
				t.Fatalf("the reopen's ask.edited events = %+v, want one move in the name of %+v that wakes the request's agent", edits, alice)
			}
			if actor := apitest.ScanEventActor(t, database, `select actor from events where id = $1`, apitest.VersionEvent(t, database, f.Spec, closed)); !actor.SameAs(alice) {
				t.Fatalf("the closed issue's settlement wrote version %d in the name of %+v, want %+v, whose edit it holds", closed, actor, alice)
			}

			review := apitest.ReviewDocument(t, handler, f.Spec, "alice", "approved", "")
			if read := apitest.ReadApproval(t, handler, f.Spec); read.Approval == nil || read.Approval.State != "approved" || read.Approval.LatestVersion != closed || review.Version != closed {
				t.Fatalf("alice approved from the restored request: review of version %d, approval %s, want approved at version %d", review.Version, apitest.DescribeApproval(read), closed)
			}
		})
	}
}

func TestAReopenCarriesAnApprovalToTheApprovedTextAClosedSettlementWroteBack(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := testserver.NewClosedSettlementHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An approved text written back while closed", "Context\n")
	f := apitest.ClosedEditFixture{Handler: handler, Database: database, Documents: documentService, Spec: issue.PrimaryArtifactID, Clocks: []*clocktest.Fake{settles}}
	apitest.SettleNow(t, documentService, database, f.Spec, settles)
	approved := apitest.ReviewDocument(t, handler, f.Spec, "alice", "approved", "")
	_, approvedText := testserver.DocumentTexts(t, handler, f.Spec)

	f.Peer = apitest.ConnectBrowserPeer(t, documentService, f.Spec)
	stored := apitest.StoredUpdateCount(t, database, f.Spec)
	f.Peer.Edit(t, apitest.ReplaceFirstParagraph("Context", "Context, changed while open"))
	f.Peer.Barrier(t)
	apitest.AwaitStoredUpdates(t, database, f.Spec, stored+1)
	testserver.AwaitSettledVersionHolding(t, handler, database, f.Spec, "changed while open", settles)
	if read := apitest.ReadApproval(t, handler, f.Spec); read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion != approved.Version+1 {
		t.Fatalf("approval after the edit on the open issue = %s, want stale at version %d", apitest.DescribeApproval(read), approved.Version+1)
	}

	apitest.CloseArtifactIssue(t, handler, issue.Key)
	apitest.SettleNow(t, documentService, database, f.Spec, settles)
	closed := apitest.SettleClosedEdit(t, f, apitest.ReplaceFirstParagraph("Context, changed while open", "Context"))
	if _, written := testserver.DocumentTexts(t, handler, f.Spec); closed != approved.Version+2 || written != approvedText {
		t.Fatalf("the closed issue's settlement left version %d reading:\n%s\nwant version %d holding the approved version %d's text:\n%s",
			closed, written, approved.Version+2, approved.Version, approvedText)
	}
	if read := apitest.ReadApproval(t, handler, f.Spec); read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion != closed {
		t.Fatalf("approval after the closed issue's settlement = %s, want stale at version %d: such a settlement carries nothing", apitest.DescribeApproval(read), closed)
	}

	apitest.ReopenAndSettle(t, f, issue.Key)
	read := apitest.ReadApproval(t, handler, f.Spec)
	carried := read.Approval
	if carried == nil || carried.State != "approved" || carried.LatestVersion != closed || carried.Version == nil || *carried.Version != closed ||
		carried.By == nil || carried.By.ID != "alice" || carried.Reason == nil ||
		!strings.HasPrefix(*carried.Reason, fmt.Sprintf("Carried forward from the approval of version %d:", approved.Version)) ||
		carried.CarriesVersion == nil || *carried.CarriesVersion != approved.Version {
		t.Fatalf("approval after the reopen = %s, want approved at version %d by alice, carried from her approval of version %d",
			apitest.DescribeApproval(read), closed, approved.Version)
	}
}

func TestAReopenKeepsTheRequestWithThePersonWhenAClosedSettlementWroteBackItsText(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := testserver.NewClosedSettlementHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A requested text written back while closed", "Context\n")
	f := apitest.ClosedEditFixture{Handler: handler, Database: database, Documents: documentService, Spec: issue.PrimaryArtifactID, Clocks: []*clocktest.Fake{settles}}
	apitest.SettleNow(t, documentService, database, f.Spec, settles)
	request := apitest.RequestApproval(t, handler, f.Spec)
	named := request.Approval.Version
	_, namedText := testserver.DocumentTexts(t, handler, f.Spec)

	f.Peer = apitest.ConnectBrowserPeer(t, documentService, f.Spec)
	apitest.CloseArtifactIssue(t, handler, issue.Key)
	apitest.SettleNow(t, documentService, database, f.Spec, settles)
	if edited := apitest.SettleClosedEdit(t, f, apitest.ReplaceFirstParagraph("Context", "Context, edited in the margin")); edited != named+1 {
		t.Fatalf("the closed issue's settlement of the edit left the spec at version %d, want %d", edited, named+1)
	}
	closed := apitest.SettleClosedEdit(t, f, apitest.ReplaceFirstParagraph("Context, edited in the margin", "Context"))
	if _, written := testserver.DocumentTexts(t, handler, f.Spec); closed != named+2 || written != namedText {
		t.Fatalf("the closed issue's settlement of the undo left version %d reading:\n%s\nwant version %d holding the requested version %d's text:\n%s",
			closed, written, named+2, named, namedText)
	}

	seq := apitest.LatestIssueSeq(t, database, issue.Key)
	apitest.ReopenAndSettle(t, f, issue.Key)
	restored := apitest.ReadCarriedAsk(t, handler, request.ID)
	if ask := testserver.ReadBlockAsk(t, handler, request.ID); ask.State != "open" || ask.WaitingOn != "human" ||
		restored.Approval.Version != closed || restored.Approval.RequestedVersion != closed {
		t.Fatalf("restored request = %s waiting on %q at version %d requested %d, want open waiting on the person at version %d requested %d",
			ask.State, ask.WaitingOn, restored.Approval.Version, restored.Approval.RequestedVersion, closed, closed)
	}
	if read := apitest.ReadApproval(t, handler, f.Spec); read.Approval == nil || read.Approval.State != "awaiting" || read.Approval.WaitingOn != "human" {
		t.Fatalf("the spec's approval after the reopen = %s, want awaiting the person", apitest.DescribeApproval(read))
	}
	var edits []apitest.LoggedEvent
	for _, event := range apitest.IssueEventsAfter(t, database, issue.Key, seq) {
		if event.Kind == "ask.edited" {
			edits = append(edits, event)
		}
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if len(edits) != 1 || !edits[0].Quiet || edits[0].Notify || !edits[0].Actor.SameAs(alice) {
		t.Fatalf("the reopen's ask.edited events = %+v, want one quiet move in the name of %+v that notifies nobody", edits, alice)
	}
}
