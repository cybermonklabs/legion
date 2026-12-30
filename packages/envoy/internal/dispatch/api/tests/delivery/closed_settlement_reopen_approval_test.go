//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAReopenedIssuesApprovalRequestStillWaitsOnThePersonOnceItsDocumentsSettle(t *testing.T) {
	t.Parallel()
	f := testserver.NewCloseAsksFixtureSettlingAfter(t, apitest.PastTheRun)
	ctx := context.Background()
	before := testserver.ReadBlockAsk(t, f.Handler, f.ApprovalAsk)
	if before.State != "open" || before.WaitingOn != "human" {
		t.Fatalf("approval request before the close = %s waiting on %q, want open waiting on human", before.State, before.WaitingOn)
	}

	if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue, map[string]any{
		"status": "done",
	}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if err := f.Documents.SettleIssueDocuments(ctx, f.Issue); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	testserver.AwaitSettled(t, f.Database, f.Spec, f.Copy)

	settled := apitest.ReadIssueDetail(t, f.Handler, f.Issue)
	if reopened := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue, map[string]any{
		"status": "todo", "expected_sequence": settled.LastSeq,
	}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if err := f.Documents.SettleIssueDocuments(ctx, f.Issue); err != nil {
		t.Fatalf("settle the reopened issue's documents: %v", err)
	}
	testserver.AwaitSettled(t, f.Database, f.Spec, f.Copy)

	if got := testserver.ReadBlockAsk(t, f.Handler, f.ApprovalAsk); got.State != "open" || got.WaitingOn != "human" {
		t.Fatalf("approval request after the reopen's settlement = %s waiting on %q, want open waiting on human as before the close",
			got.State, got.WaitingOn)
	}
	if approval := apitest.ReadApproval(t, f.Handler, f.Spec).Approval; approval == nil || approval.State != "awaiting" || approval.WaitingOn != "human" {
		t.Fatalf("the spec's approval after the reopen's settlement = %#v, want awaiting the person", approval)
	}
	if inbox := apitest.InboxAskIDs(t, f.Handler); !slices.Contains(inbox, f.ApprovalAsk) {
		t.Fatalf("inbox after the reopen's settlement = %v, want the restored approval request %s", inbox, f.ApprovalAsk)
	}
}

func requireCarriedTo(t *testing.T, handler http.Handler, artifactID string, from, number int, what string) {
	t.Helper()
	read := apitest.ReadApproval(t, handler, artifactID)
	if read.Approval == nil || read.Approval.State != "approved" || read.Approval.LatestVersion != number ||
		read.Approval.Version == nil || *read.Approval.Version != number || read.Approval.By == nil || read.Approval.By.ID != "alice" ||
		read.Approval.CarriesVersion == nil || *read.Approval.CarriesVersion != from {
		t.Fatalf("%s: the spec's approval = %s, want approved by alice at version %d, carrying version %d",
			what, apitest.DescribeApproval(read), number, from)
	}
}

func TestAReopenKeepsTheRequestWithThePersonWhenItsVersionDiffersOnlyInTheAskAttributes(t *testing.T) {
	t.Parallel()
	handler, database, documentService := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reopen over an earlier release's form", reopenDecisionSpec)
	spec := issue.PrimaryArtifactID
	settle := func(what string) {
		t.Helper()
		if err := documentService.SettleIssueDocuments(ctx, issue.Key); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
		testserver.AwaitSettled(t, database, spec)
	}
	settle("the spec")
	apitest.AwaitIndexedAskBlock(t, handler, spec, "reopen-decision", "Ship it?")
	apitest.SetLiveBlockAttributes(t, documentService, spec, "reopen-decision", map[string]any{"state": "open"})
	apitest.StoreAsTheLatestVersion(t, database, spec, apitest.LiveTree(t, documentService, spec))
	request := apitest.RequestApproval(t, handler, spec)
	named := request.Approval.Version
	if _, text := testserver.DocumentTexts(t, handler, spec); !strings.Contains(text, `#reopen-decision urgency="med" multiple="false" state="open"}`) {
		t.Fatalf("the version the request names (%d) reads:\n%s\nwant the open decision's block holding state=\"open\", as an earlier release wrote it", named, text)
	}

	apitest.CloseArtifactIssue(t, handler, issue.Key)
	settle("the closed issue's spec")
	seq := apitest.LatestIssueSeq(t, database, issue.Key)
	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	settle("the reopened issue's spec")
	reopened := apitest.LatestVersion(t, database, spec).Number
	if _, text := testserver.DocumentTexts(t, handler, spec); reopened <= named || !strings.Contains(text, `#reopen-decision urgency="med" multiple="false"}`) {
		t.Fatalf("the reopened issue's spec is at version %d reading:\n%s\nwant a version past %d whose open decision's block holds no state", reopened, text, named)
	}
	moved := apitest.ReadCarriedAsk(t, handler, request.ID)
	if ask := testserver.ReadBlockAsk(t, handler, request.ID); ask.State != "open" || ask.WaitingOn != "human" ||
		moved.Approval.Version != reopened || moved.Approval.RequestedVersion != reopened {
		t.Errorf("the version the reopen's settlement wrote moved the approval request to its agent: the request reads %s waiting on %q at version %d requested at %d, want it waiting on the person at version %d requested at %d",
			ask.State, ask.WaitingOn, moved.Approval.Version, moved.Approval.RequestedVersion, reopened, reopened)
	}
	var edits []apitest.LoggedEvent
	for _, event := range apitest.IssueEventsAfter(t, database, issue.Key, seq) {
		if event.Kind == "ask.edited" && event.Id == request.ID {
			edits = append(edits, event)
		}
	}
	if len(edits) == 0 || slices.ContainsFunc(edits, func(edit apitest.LoggedEvent) bool { return !edit.Quiet || edit.Notify }) {
		t.Errorf("the reopen moved the request with the ask.edited events %+v, want each quiet and notifying nobody", edits)
	}
}

func TestOnlyASettlementsVersionKeepsAnApprovalRequestWithThePerson(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		spec      string
		write     func(t *testing.T, c reopenCarryCase)
		keepsTurn bool
	}{
		{
			name: "a person's named version",
			spec: "Context\n",
			write: func(t *testing.T, c reopenCarryCase) {
				if named := apitest.DispatchRequest(t, c.handler, http.MethodPost, "/api/v1/artifacts/"+c.spec+"/versions", map[string]any{"summary": "checkpoint while reviewing"}, "alice"); named.Code != http.StatusCreated {
					t.Fatalf("name a version: status=%d body=%s", named.Code, named.Body.String())
				}
			},
		},
		{
			name: "an upload of the unchanged text",
			spec: "Context\n",
			write: func(t *testing.T, c reopenCarryCase) {
				_, text := testserver.DocumentTexts(t, c.handler, c.spec)
				if text == "" {
					t.Fatal("the spec's latest version reads no text to upload again")
				}
				if uploaded := apitest.SessionRequest(t, c.handler, http.MethodPost, "/api/v1/issues/"+c.issue+"/artifacts", map[string]any{
					"actor": apitest.SessionActor(), "name": "spec.md", "content": text,
					"precondition": apitest.UploadBase(t, c.handler, c.spec),
				}); uploaded.Code != http.StatusCreated {
					t.Fatalf("upload the spec's text again: status=%d body=%s", uploaded.Code, uploaded.Body.String())
				}
			},
		},
		{
			name:      "a settlement's version after a reopen",
			spec:      reopenDecisionSpec,
			keepsTurn: true,
			write: func(t *testing.T, c reopenCarryCase) {
				apitest.CloseArtifactIssue(t, c.handler, c.issue)
				c.Settle(t, "the closed issue's spec")
				if reopened := apitest.DispatchRequest(t, c.handler, http.MethodPatch, "/api/v1/issues/"+c.issue, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
					t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
				}
				c.Settle(t, "the reopened issue's spec")
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			handler, database, documents := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A version of the requested text: "+test.name, test.spec)
			c := reopenCarryCase{handler: handler, database: database, documents: documents, issue: issue.Key, spec: issue.PrimaryArtifactID}
			c.Settle(t, "the spec")
			request := apitest.RequestApproval(t, handler, c.spec)
			named := request.Approval.Version
			_, namedText := testserver.DocumentTexts(t, handler, c.spec)
			if before := apitest.ReadApproval(t, handler, c.spec); before.Approval == nil || before.Approval.WaitingOn != "human" || namedText == "" {
				t.Fatalf("before the version the spec's approval = %s and version %d reads %q, want the request waiting on the person over a text", apitest.DescribeApproval(before), named, namedText)
			}
			seq := apitest.LatestIssueSeq(t, database, c.issue)

			test.write(t, c)
			_, written := testserver.DocumentTexts(t, handler, c.spec)
			latest := apitest.LatestVersion(t, database, c.spec).Number
			if latest <= named || written != namedText {
				t.Fatalf("the spec's latest version is %d reading:\n%s\nwant a version above %d holding its text:\n%s", latest, written, named, namedText)
			}
			moved := apitest.ReadCarriedAsk(t, handler, request.ID)
			read := apitest.ReadApproval(t, handler, c.spec)
			var edits []apitest.LoggedEvent
			for _, event := range apitest.IssueEventsAfter(t, database, c.issue, seq) {
				if event.Kind == "ask.edited" {
					edits = append(edits, event)
				}
			}
			if len(edits) == 0 || read.Approval == nil || read.Approval.State != "awaiting" || moved.Approval.Version != latest {
				t.Fatalf("after version %d the request names version %d with ask.edited events %+v, and the approval reads %s; want the request moved to version %d and awaiting approval",
					latest, moved.Approval.Version, edits, apitest.DescribeApproval(read), latest)
			}
			if test.keepsTurn {
				if read.Approval.WaitingOn != "human" || moved.Approval.RequestedVersion != latest || !edits[len(edits)-1].Quiet {
					t.Fatalf("after a settlement's version of the named text the request waits on %q requested at version %d, last move %+v; want it waiting on the person, requested at version %d, moved quietly",
						read.Approval.WaitingOn, moved.Approval.RequestedVersion, edits[len(edits)-1], latest)
				}
			} else if read.Approval.WaitingOn != "agent" || moved.Approval.RequestedVersion != named || edits[len(edits)-1].Quiet {
				t.Fatalf("after a route's version of the named text the request waits on %q requested at version %d, last move %+v; want it waiting on its agent, requested at version %d, moved with a move that is not quiet",
					read.Approval.WaitingOn, moved.Approval.RequestedVersion, edits[len(edits)-1], named)
			}
		})
	}
}

func TestAReopenWithNoClosedVersionMovesAndCarriesNothing(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := testserver.NewClosedSettlementHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reopen with no closed version", "Context\n")
	spec := issue.PrimaryArtifactID
	apitest.SettleNow(t, documentService, database, spec, settles)
	request := apitest.RequestApproval(t, handler, spec)
	named := request.Approval.Version
	peer := apitest.ConnectBrowserPeer(t, documentService, spec)
	stored := apitest.StoredUpdateCount(t, database, spec)
	peer.Edit(t, apitest.ReplaceFirstParagraph("Context", "Context, changed while open"))
	peer.Barrier(t)
	apitest.AwaitStoredUpdates(t, database, spec, stored+1)
	testserver.AwaitSettledVersionHolding(t, handler, database, spec, "changed while open", settles)
	moved := apitest.ReadCarriedAsk(t, handler, request.ID)
	if moved.Approval.Version != named+1 || moved.Approval.RequestedVersion != named {
		t.Fatalf("the request after the edit on the open issue names version %d requested %d, want %d requested %d",
			moved.Approval.Version, moved.Approval.RequestedVersion, named+1, named)
	}

	apitest.CloseArtifactIssue(t, handler, issue.Key)
	apitest.SettleNow(t, documentService, database, spec, settles)
	if latest := apitest.ReadApproval(t, handler, spec).Approval.LatestVersion; latest != named+1 {
		t.Fatalf("the spec is at version %d after the close, want %d: the close left nothing to save", latest, named+1)
	}
	seq := apitest.LatestIssueSeq(t, database, issue.Key)
	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	apitest.SettleNow(t, documentService, database, spec, settles)
	if kinds := apitest.EventKinds(apitest.IssueEventsAfter(t, database, issue.Key, seq)); !slices.Equal(kinds, []string{"ask.opened", "issue.updated"}) {
		t.Fatalf("the reopen appended %v, want only the restored request's ask.opened and the issue.updated", kinds)
	}
	if after := apitest.ReadCarriedAsk(t, handler, request.ID); after.Approval.Version != named+1 || after.Approval.RequestedVersion != named {
		t.Fatalf("the restored request names version %d requested %d, want %d requested %d as before the close",
			after.Approval.Version, after.Approval.RequestedVersion, named+1, named)
	}
}

func TestAReopenWritesNoSecondReviewForAnApprovalAlreadyCarriedToTheLatestVersion(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := testserver.NewClosedSettlementHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An approval carried before the close", "Context\n")
	spec := issue.PrimaryArtifactID
	apitest.SettleNow(t, documentService, database, spec, settles)
	approved := apitest.ReviewDocument(t, handler, spec, "alice", "approved", "")
	peer := apitest.ConnectBrowserPeer(t, documentService, spec)
	for _, edit := range []struct{ from, to, settled string }{
		{"Context", "Context, changed while open", "changed while open"},
		{"Context, changed while open", "Context", "Context"},
	} {
		stored := apitest.StoredUpdateCount(t, database, spec)
		peer.Edit(t, apitest.ReplaceFirstParagraph(edit.from, edit.to))
		peer.Barrier(t)
		apitest.AwaitStoredUpdates(t, database, spec, stored+1)
		testserver.AwaitSettledVersionHolding(t, handler, database, spec, edit.settled, settles)
	}
	carried := approved.Version + 2
	if read := apitest.ReadApproval(t, handler, spec); read.Approval == nil || read.Approval.State != "approved" || read.Approval.LatestVersion != carried ||
		read.Approval.Version == nil || *read.Approval.Version != carried {
		t.Fatalf("approval after the undo on the open issue = %s, want approved at version %d by its own write's carry", apitest.DescribeApproval(read), carried)
	}
	reviews := artifactReviewCount(t, database, spec)

	apitest.CloseArtifactIssue(t, handler, issue.Key)
	apitest.SettleNow(t, documentService, database, spec, settles)
	seq := apitest.LatestIssueSeq(t, database, issue.Key)
	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	apitest.SettleNow(t, documentService, database, spec, settles)
	if kinds := apitest.EventKinds(apitest.IssueEventsAfter(t, database, issue.Key, seq)); !slices.Equal(kinds, []string{"issue.updated"}) {
		t.Fatalf("the reopen appended %v, want only its issue.updated", kinds)
	}
	if got := artifactReviewCount(t, database, spec); got != reviews {
		t.Fatalf("the spec has %d reviews after the reopen, want the %d it had", got, reviews)
	}
	if read := apitest.ReadApproval(t, handler, spec); read.Approval == nil || read.Approval.State != "approved" || read.Approval.Version == nil || *read.Approval.Version != carried {
		t.Fatalf("approval after the reopen = %s, want approved at version %d", apitest.DescribeApproval(read), carried)
	}
}

func artifactReviewCount(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_reviews where artifact_id = $1`, document).Scan(&count); err != nil {
		t.Fatalf("count the reviews of %s: %v", document, err)
	}
	return count
}

const reopenDecisionSpec = "Context\n\n" +
	":::ask{#reopen-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func TestAnApprovalGivenBetweenTheReopenAndItsSettlementStaysApproved(t *testing.T) {
	t.Parallel()
	handler, database, documentService := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An approval between the reopen and its settlement", reopenDecisionSpec)
	spec := issue.PrimaryArtifactID
	settle := func(what string) {
		t.Helper()
		if err := documentService.SettleIssueDocuments(ctx, issue.Key); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
		testserver.AwaitSettled(t, database, spec)
	}
	settle("the spec")
	apitest.AwaitIndexedAskBlock(t, handler, spec, "reopen-decision", "Ship it?")
	before := apitest.LatestVersion(t, database, spec).Number

	apitest.CloseArtifactIssue(t, handler, issue.Key)
	settle("the closed issue's spec")
	closed := apitest.LatestVersion(t, database, spec).Number
	if _, written := testserver.DocumentTexts(t, handler, spec); closed != before+1 || !strings.Contains(written, `#reopen-decision urgency="med" multiple="false" state="resolved"}`) {
		t.Fatalf("the closed issue's settlement left the spec at version %d reading:\n%s\nwant version %d showing the withdrawn decision resolved, the one version the close wrote", closed, written, before+1)
	}
	apitest.RequireLiveText(t, handler, spec, `#reopen-decision state="resolved"`)

	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if !apitest.DocumentOwesSettlement(t, database, spec) {
		t.Fatal("the reopen left the spec owing no settlement: this test is for the window before that settlement")
	}
	if review := apitest.ReviewDocument(t, handler, spec, "alice", "approved", ""); review.Version != closed {
		t.Fatalf("alice's approval from the spec's header reviews version %d, want %d, the latest version while the reopen's settlement is owed", review.Version, closed)
	}

	settle("the reopened issue's spec")
	reopened := apitest.LatestVersion(t, database, spec).Number
	if _, written := testserver.DocumentTexts(t, handler, spec); reopened != closed+1 || !strings.Contains(written, `#reopen-decision urgency="med" multiple="false"}`) {
		t.Fatalf("the reopened issue's settlement left the spec at version %d reading:\n%s\nwant version %d showing the restored decision open, with no state on its opener, the one version the reopen wrote", reopened, written, closed+1)
	}
	apitest.RequireLiveText(t, handler, spec, `#reopen-decision state="open"`)
	requireCarriedTo(t, handler, spec, closed, reopened, "after the reopen's settlement")
}

const closeReopenSpec = "Context\n\n" +
	":::ask{#answered-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n\n" +
	":::ask{#withdrawn-decision urgency=\"med\" multiple=\"false\"}\nShip the rest?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func TestOnOneBuildACloseAndAReopenEachWriteOneVersionAndOnlyTheReopensCarries(t *testing.T) {
	t.Parallel()
	handler, database, documentService := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A close and a reopen on one build", closeReopenSpec)
	spec := issue.PrimaryArtifactID
	settle := func(what string) {
		t.Helper()
		if err := documentService.SettleIssueDocuments(ctx, issue.Key); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
		testserver.AwaitSettled(t, database, spec)
	}
	settle("the spec")
	apitest.AwaitIndexedAskBlock(t, handler, spec, "answered-decision", "Ship it?")
	apitest.AwaitIndexedAskBlock(t, handler, spec, "withdrawn-decision", "Ship the rest?")
	apitest.AnswerDecisionBlock(t, handler, apitest.RequireBlockAsk(t, handler, issue.Key, spec, "answered-decision"), "alice", []string{"Yes"}, "Now it is.", nil)
	settle("the answered spec")
	const answeredOpener = `#answered-decision urgency="med" multiple="false" state="answered" answered_by="alice" answered_at="`
	withdrawn := func(state string) string {
		if state == "open" {
			return `#withdrawn-decision urgency="med" multiple="false"}`
		}
		return `#withdrawn-decision urgency="med" multiple="false" state="` + state + `"}`
	}
	requireVersion := func(what string, number int, state string) {
		t.Helper()
		latest := apitest.LatestVersion(t, database, spec).Number
		_, markdown := testserver.DocumentTexts(t, handler, spec)
		if latest != number || !strings.Contains(markdown, answeredOpener) || !strings.Contains(markdown, withdrawn(state)) ||
			strings.Contains(markdown, "selected=") || strings.Contains(markdown, "answer=") {
			t.Fatalf("%s: the spec is at version %d reading:\n%s\nwant version %d with the answered decision's opener holding its state, answerer and time, the other's holding %s, and no answer's words",
				what, latest, markdown, number, state)
		}
		apitest.RequireLiveText(t, handler, spec, `#answered-decision state="answered" answered_by="alice"`, `#withdrawn-decision state="`+state+`"`)
	}
	approved := apitest.LatestVersion(t, database, spec).Number
	requireVersion("before the close", approved, "open")
	if review := apitest.ReviewDocument(t, handler, spec, "alice", "approved", ""); review.Version != approved {
		t.Fatalf("alice's approval reviews version %d, want %d", review.Version, approved)
	}

	apitest.CloseArtifactIssue(t, handler, issue.Key)
	settle("the closed issue's spec")
	requireVersion("after the close", approved+1, "resolved")
	if read := apitest.ReadApproval(t, handler, spec); read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion != approved+1 {
		t.Fatalf("approval after the closed issue's settlement = %s, want stale at version %d: a settlement on the closed issue carries nothing", apitest.DescribeApproval(read), approved+1)
	}

	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	settle("the reopened issue's spec")
	requireVersion("after the reopen", approved+2, "open")
	read := apitest.ReadApproval(t, handler, spec)
	carried := read.Approval
	if carried == nil || carried.State != "approved" || carried.LatestVersion != approved+2 || carried.Version == nil || *carried.Version != approved+2 ||
		carried.By == nil || carried.By.ID != "alice" || carried.Reason == nil ||
		!strings.HasPrefix(*carried.Reason, fmt.Sprintf("Carried forward from the approval of version %d:", approved)) {
		t.Fatalf("approval after the reopen's settlement = %s, want approved by alice at version %d, carried from her approval of version %d",
			apitest.DescribeApproval(read), approved+2, approved)
	}
}

type reopenCarryCase struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	issue     string
	spec      string
}

func (c reopenCarryCase) Settle(t *testing.T, what string) {
	t.Helper()
	if err := c.documents.SettleIssueDocuments(context.Background(), c.issue); err != nil {
		t.Fatalf("settle %s: %v", what, err)
	}
	testserver.AwaitSettled(t, c.database, c.spec)
}

const respellDecisionSpec = "Context\n\n- first\n\n- second\n\n- third\n\n" +
	":::ask{#reopen-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func TestAReopenCarriesAnApprovalOfAClosedVersionAnotherRendererVersionStored(t *testing.T) {
	t.Parallel()
	handler, database, documents := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reopen carry over another renderer version's text", respellDecisionSpec)
	c := reopenCarryCase{handler: handler, database: database, documents: documents, issue: issue.Key, spec: issue.PrimaryArtifactID}
	c.Settle(t, "the spec")
	apitest.AwaitIndexedAskBlock(t, handler, c.spec, "reopen-decision", "Ship it?")

	apitest.CloseArtifactIssue(t, handler, c.issue)
	c.Settle(t, "the closed issue's spec")
	closed := apitest.LatestVersion(t, database, c.spec).Number
	another := pmdoc.RendererVersion - 1
	stored := apitest.RespellVersion(t, database, c.spec, closed, &another)
	if !strings.Contains(stored, `#reopen-decision urgency="med" multiple="false" state="resolved"`) {
		t.Fatalf("the closed issue's settlement left the spec at version %d reading:\n%s\nwant the withdrawn decision resolved", closed, stored)
	}

	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+c.issue, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if !apitest.DocumentOwesSettlement(t, database, c.spec) {
		t.Fatal("the reopen left the spec owing no settlement: this test is for the window before that settlement")
	}
	if review := apitest.ReviewDocument(t, handler, c.spec, "alice", "approved", ""); review.Version != closed {
		t.Fatalf("alice's approval from the spec's header reviews version %d, want %d, the latest version while the reopen's settlement is owed", review.Version, closed)
	}

	c.Settle(t, "the reopened issue's spec")
	reopened := apitest.LatestVersion(t, database, c.spec).Number
	if _, written := testserver.DocumentTexts(t, handler, c.spec); reopened != closed+1 || !strings.Contains(written, `#reopen-decision urgency="med" multiple="false"}`) {
		t.Fatalf("the reopened issue's settlement left the spec at version %d reading:\n%s\nwant version %d showing the restored decision open, with no state on its opener", reopened, written, closed+1)
	}
	read := apitest.ReadApproval(t, handler, c.spec)
	want := apitest.AttributeRemovalSentence(closed)
	if carried := read.Approval; carried == nil || carried.State != "approved" || carried.LatestVersion != reopened || carried.Version == nil || *carried.Version != reopened ||
		carried.By == nil || carried.By.ID != "alice" || carried.Reason == nil || *carried.Reason != want {
		t.Fatalf("the spec's approval after the reopen's settlement = %s, want approved by alice at version %d with the reason %q", apitest.DescribeApproval(read), reopened, want)
	}
}

func TestAReopenKeepsTheRequestWithThePersonOverATextAnotherRendererVersionStored(t *testing.T) {
	t.Parallel()
	handler, database, documents := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A kept turn over another renderer version's text", respellDecisionSpec)
	c := reopenCarryCase{handler: handler, database: database, documents: documents, issue: issue.Key, spec: issue.PrimaryArtifactID}
	c.Settle(t, "the spec")
	apitest.AwaitIndexedAskBlock(t, handler, c.spec, "reopen-decision", "Ship it?")
	request := apitest.RequestApproval(t, handler, c.spec)
	named := request.Approval.Version
	_, namedText := testserver.DocumentTexts(t, handler, c.spec)
	another := pmdoc.RendererVersion - 1
	stored := apitest.RespellVersion(t, database, c.spec, named, &another)
	if before := apitest.ReadApproval(t, handler, c.spec); before.Approval == nil || before.Approval.WaitingOn != "human" {
		t.Fatalf("before the close the spec's approval = %s, want the request waiting on the person", apitest.DescribeApproval(before))
	}
	seq := apitest.LatestIssueSeq(t, database, c.issue)

	apitest.CloseArtifactIssue(t, handler, c.issue)
	c.Settle(t, "the closed issue's spec")
	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+c.issue, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	c.Settle(t, "the reopened issue's spec")

	_, written := testserver.DocumentTexts(t, handler, c.spec)
	latest := apitest.LatestVersion(t, database, c.spec).Number
	if latest <= named || written != namedText || written == stored {
		t.Fatalf("the spec's latest version is %d reading:\n%s\nwant a version above %d holding this build's spelling of its text:\n%s", latest, written, named, namedText)
	}
	moved := apitest.ReadCarriedAsk(t, handler, request.ID)
	read := apitest.ReadApproval(t, handler, c.spec)
	var edits []apitest.LoggedEvent
	for _, event := range apitest.IssueEventsAfter(t, database, c.issue, seq) {
		if event.Kind == "ask.edited" {
			edits = append(edits, event)
		}
	}
	if len(edits) == 0 || read.Approval == nil || read.Approval.State != "awaiting" || moved.Approval.Version != latest {
		t.Fatalf("after version %d the request names version %d with ask.edited events %+v, and the approval reads %s; want the request moved to version %d and awaiting approval",
			latest, moved.Approval.Version, edits, apitest.DescribeApproval(read), latest)
	}
	if read.Approval.WaitingOn != "human" || moved.Approval.RequestedVersion != latest || !edits[len(edits)-1].Quiet {
		t.Fatalf("after a settlement's version of the named text the request waits on %q requested at version %d, last move %+v; want it waiting on the person, requested at version %d, moved quietly",
			read.Approval.WaitingOn, moved.Approval.RequestedVersion, edits[len(edits)-1], latest)
	}
}
