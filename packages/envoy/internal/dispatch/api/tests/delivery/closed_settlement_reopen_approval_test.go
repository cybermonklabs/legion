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

	apitest.ChangeIssue(t, f.Handler, f.Issue, map[string]any{
		"status": "done",
	}, "alice")
	if err := f.Documents.SettleIssueDocuments(ctx, f.Issue); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	testserver.AwaitSettled(t, f.Database, f.Spec, f.Copy)

	settled := apitest.ReadIssueDetail(t, f.Handler, f.Issue)
	apitest.ChangeIssue(t, f.Handler, f.Issue, map[string]any{
		"status": "todo", "expected_sequence": settled.LastSeq,
	}, "alice")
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

func TestARoutesVersionOfTheRequestedTextHandsTheRequestToItsAgent(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		write func(t *testing.T, c reopenCarryCase)
	}{
		{
			name: "a person's named version",
			write: func(t *testing.T, c reopenCarryCase) {
				if named := apitest.DispatchRequest(t, c.handler, http.MethodPost, "/api/v1/artifacts/"+c.spec+"/versions", map[string]any{"summary": "checkpoint while reviewing"}, "alice"); named.Code != http.StatusCreated {
					t.Fatalf("name a version: status=%d body=%s", named.Code, named.Body.String())
				}
			},
		},
		{
			name: "an upload of the unchanged text",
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
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			handler, database, documents := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A version of the requested text: "+test.name, "Context\n")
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
			if read.Approval.WaitingOn != "agent" || moved.Approval.RequestedVersion != named || edits[len(edits)-1].Quiet {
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
	apitest.ChangeIssue(t, handler, issue.Key, map[string]string{"status": "todo"}, "alice")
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
	apitest.ChangeIssue(t, handler, issue.Key, map[string]string{"status": "todo"}, "alice")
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

func TestACloseAndAReopenLeaveTheApprovalAndTheRequestOfASpecWhereTheyStand(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name  string
		store func(t *testing.T, c reopenCarryCase)
	}{
		{name: "a version of this build", store: func(*testing.T, reopenCarryCase) {}},
		{name: "a version that an earlier release saved with the state", store: func(t *testing.T, c reopenCarryCase) {
			apitest.SetLiveBlockAttributes(t, c.documents, c.spec, "reopen-decision", map[string]any{"state": "open"})
			apitest.StoreAsTheLatestVersion(t, c.database, c.spec, apitest.LiveTree(t, c.documents, c.spec))
			if _, text := testserver.DocumentTexts(t, c.handler, c.spec); !strings.Contains(text, `#reopen-decision urgency="med" multiple="false" state="open"}`) {
				t.Fatalf("the latest version reads:\n%s\nwant the decision's state in it, as an earlier release wrote it", text)
			}
		}},
		{name: "a version that another renderer version spelled", store: func(t *testing.T, c reopenCarryCase) {
			another := pmdoc.RendererVersion - 1
			apitest.RespellVersion(t, c.database, c.spec, apitest.LatestVersion(t, c.database, c.spec).Number, &another)
		}},
	} {
		for _, stands := range []struct {
			state, waitingOn string
			give             func(t *testing.T, c reopenCarryCase)
		}{
			{state: "approved", give: func(t *testing.T, c reopenCarryCase) {
				apitest.ReviewDocument(t, c.handler, c.spec, "alice", "approved", "")
			}},
			{state: "awaiting", waitingOn: "human", give: func(t *testing.T, c reopenCarryCase) { apitest.RequestApproval(t, c.handler, c.spec) }},
		} {
			t.Run(form.name+"/"+stands.state, func(t *testing.T) {
				t.Parallel()
				handler, database, documents := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
				issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A close and a reopen over "+form.name, respellDecisionSpec)
				c := reopenCarryCase{handler: handler, database: database, documents: documents, issue: issue.Key, spec: issue.PrimaryArtifactID}
				c.Settle(t, "the spec")
				apitest.AwaitIndexedAskBlock(t, handler, c.spec, "reopen-decision", "Ship it?")
				form.store(t, c)
				stands.give(t, c)
				number := apitest.LatestVersion(t, database, c.spec).Number
				seq := apitest.LatestIssueSeq(t, database, c.issue)
				require := func(what string) {
					t.Helper()
					read := apitest.ReadApproval(t, handler, c.spec)
					latest := apitest.LatestVersion(t, database, c.spec).Number
					if latest != number || read.Approval == nil || read.Approval.State != stands.state || read.Approval.WaitingOn != stands.waitingOn ||
						stands.state == "approved" && (read.Approval.Version == nil || *read.Approval.Version != number) {
						t.Fatalf("%s: the spec is at version %d and its approval reads %s, want it %s at version %d", what, latest, apitest.DescribeApproval(read), stands.state, number)
					}
				}
				require("before the close")

				apitest.CloseArtifactIssue(t, handler, c.issue)
				c.Settle(t, "the closed issue's spec")
				apitest.ChangeIssue(t, handler, c.issue, map[string]string{"status": "todo"}, "alice")
				c.Settle(t, "the reopened issue's spec")

				require("after the reopen")
				for _, event := range apitest.IssueEventsAfter(t, database, c.issue, seq) {
					if event.Kind == "ask.edited" && (!event.Quiet || event.Notify) {
						t.Errorf("the close and the reopen edited a question with %+v, want each such event quiet and notifying nobody", event)
					}
				}
			})
		}
	}
}

const closeReopenSpec = "Context\n\n" +
	":::ask{#answered-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n\n" +
	":::ask{#withdrawn-decision urgency=\"med\" multiple=\"false\"}\nShip the rest?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func TestACloseAndAReopenWriteNoVersionAndTheReopenCarriesOverOneOfAnEarlierRelease(t *testing.T) {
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
	requireVersion := func(what string, number int, state string) {
		t.Helper()
		latest := apitest.LatestVersion(t, database, spec).Number
		if live, _ := testserver.DocumentTexts(t, handler, spec); latest != number || strings.Contains(live, "state=") {
			t.Fatalf("%s: the spec is at version %d and its live text reads:\n%s\nwant version %d and no state in the text", what, latest, live, number)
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
	requireVersion("after the close", approved, "resolved")
	if read := apitest.ReadApproval(t, handler, spec); read.Approval == nil || read.Approval.State != "approved" {
		t.Fatalf("approval after the close = %s, want approved: a close changes no word of the spec", apitest.DescribeApproval(read))
	}
	_, stored := testserver.DocumentTexts(t, handler, spec)
	stated := strings.Replace(stored, `#withdrawn-decision urgency="med" multiple="false"`, `#withdrawn-decision urgency="med" multiple="false" state="resolved"`, 1)
	if stated == stored {
		t.Fatalf("version %d reads:\n%s\nwant the withdrawn decision in it, without a state", approved, stored)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version, `+docs.RenderStampColumns+`)
		select artifact_id, number + 1, $2, authors, doc_update_version, `+docs.RenderStampColumns+`
		from artifact_versions where artifact_id = $1 and number = $3`, spec, stated, approved); err != nil {
		t.Fatalf("store the version that an earlier release's close wrote: %v", err)
	}
	closed := apitest.LatestVersion(t, database, spec).Number
	if read := apitest.ReadApproval(t, handler, spec); closed != approved+1 || read.Approval == nil || read.Approval.State != "stale" {
		t.Fatalf("approval over version %d, which an earlier release's close wrote = %s, want stale at version %d", closed, apitest.DescribeApproval(read), approved+1)
	}

	apitest.ChangeIssue(t, handler, issue.Key, map[string]string{"status": "todo"}, "alice")
	settle("the reopened issue's spec")
	requireVersion("after the reopen", closed, "open")
	read := apitest.ReadApproval(t, handler, spec)
	carried := read.Approval
	if carried == nil || carried.State != "approved" || carried.LatestVersion != closed || carried.Version == nil || *carried.Version != closed ||
		carried.By == nil || carried.By.ID != "alice" || carried.Reason == nil ||
		!strings.HasPrefix(*carried.Reason, fmt.Sprintf("Carried forward from the approval of version %d:", approved)) {
		t.Fatalf("approval after the reopen's settlement = %s, want approved by alice at version %d, carried from her approval of version %d",
			apitest.DescribeApproval(read), closed, approved)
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
