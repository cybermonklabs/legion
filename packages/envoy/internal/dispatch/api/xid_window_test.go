//go:build !race

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

// to running none inside the window (refuseAdvisoryReadsInXidWindow): those reads are queries,

type xidStep struct {
	name    string
	measure func(t *testing.T, f *xidFixture)
}

func runXidSteps(t *testing.T, f *xidFixture, settled bool, steps []xidStep) {
	t.Helper()
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			awaitQuietDatabase(t, f.database, settled)
			step.measure(t, f)
		})
	}
}

func (f *xidFixture) revise() (from, to string) {
	from = fmt.Sprintf("Revision token r%d", f.revision)
	f.revision++
	to = fmt.Sprintf("Revision token r%d", f.revision)
	f.spec = strings.Replace(f.spec, from, to, 1)
	return from, to
}

func (f *xidFixture) measure(t *testing.T, want int, shape xidwindowtest.XidShape, request func(http.Handler) *httptest.ResponseRecorder) *xidwindowtest.XidReport {
	t.Helper()
	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.handler.ServeHTTP(w, r.WithContext(xidwindowtest.MarkXid(r.Context())))
	})
	var response *httptest.ResponseRecorder
	report := f.tracer.Measure(t, f.database.Pool, func() { response = request(marked) })
	if response.Code != want {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the measured request answered %d, want %d: %s", response.Code, want, response.Body.String())
	}
	xidwindowtest.AssertXidWindows(t, report, shape)
	return report
}

func (f *xidFixture) measureAdvised(t *testing.T, want int, shape xidwindowtest.XidShape, request func(http.Handler) *httptest.ResponseRecorder) {
	t.Helper()
	refuseAdvisoryReadsInXidWindow(t, f.measure(t, want, shape, request))
}

func (f *xidFixture) measureBatched(t *testing.T, want int, request func(http.Handler) *httptest.ResponseRecorder) {
	t.Helper()
	f.measure(t, want, xidwindowtest.XidBatchedWindow, request)
}

const advisoryStatement = "set local statement_timeout = '500ms'"

// refuseAdvisoryReadsInXidWindow fails t when a write ran an advisory read while it held its xid.
func refuseAdvisoryReadsInXidWindow(t *testing.T, report *xidwindowtest.XidReport) {
	t.Helper()
	for _, window := range report.Windows {
		for index, statement := range window.Statements {
			if strings.TrimSpace(statement.SQL) == advisoryStatement {
				t.Errorf("XID WINDOW VIOLATION (INFRA-636 M3/M1) %s\n  an advisory read (write advice or the claim's Legion-managed walk) ran inside the xid window, from statement %d at %s after the window opened\n%s",
					window.Summary(), index, xidwindowtest.XidMillis(statement.Start.Sub(window.Start)), window.Detail())
				break
			}
		}
	}
}

func (f *xidFixture) resolveComment(t *testing.T, commentID string) {
	t.Helper()
	if resolved := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+commentID+"/resolve", nil, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve comment: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
}

func (f *xidFixture) accepted(suggestion xidSuggestion) {
	f.spec = strings.Replace(f.spec, suggestion.quote, suggestion.replaceWith, 1)
}

func (f *xidFixture) uploadVerification(t *testing.T) {
	t.Helper()
	if f.verification {
		return
	}
	verification, _ := xidSpec(4)
	uploaded := uploadDocument(t, f.handler, "/api/v1/issues/"+f.issueKey, "verification.md", verification+"\n"+twoChecks)
	waitForArtifactVersion(t, f.handler, uploaded.Artifact.ID, 1)
	f.verification = true
}

// TestXidWindowsOnTheLargeSpec measures, as steps on one fixture, every route whose request needs
// nothing a step before it could have changed: the anchored writes and the writes beside the spec
// first, then the versions of the spec, then the approval request and its hand-back, and the
// claim last.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process (XidTracer.Measure fails in a parallel test).
func TestXidWindowsOnTheLargeSpec(t *testing.T) {
	runXidSteps(t, newXidFixture(t, testServerOptions{}, ""), false, []xidStep{
		{"comment create anchored", xidWindowCommentCreateAnchored},
		{"comment create reply on anchored thread", xidWindowCommentCreateReplyOnAnchoredThread},
		{"ask create anchored", xidWindowAskCreateAnchored},
		{"asked of", xidWindowAskedOf},
		{"comment edit", xidWindowCommentEdit},
		{"comment delete", xidWindowCommentDelete},
		{"comment resolve", xidWindowCommentResolve},
		{"comment reopen", xidWindowCommentReopen},
		{"suggestion reject", xidWindowSuggestionReject},
		{"issue patch", xidWindowIssuePatch},
		{"message create", xidWindowMessageCreate},
		{"message edit", xidWindowMessageEdit},
		{"message delete", xidWindowMessageDelete},
		{"user issue state", xidWindowUserIssueState},
		{"user thread read", xidWindowUserThreadRead},
		{"result recorded", xidWindowResultRecorded},
		{"result retracted", xidWindowResultRetracted},
		{"plan review", xidWindowPlanReview},
		{"issue create with spec", xidWindowIssueCreateWithSpec},
		{"existing external issue", xidWindowExistingExternalIssue},
		{"upload replace", xidWindowUploadReplace},
		{"spec edit", xidWindowSpecEdit},
		{"named version", xidWindowNamedVersion},
		{"suggestion accept", xidWindowSuggestionAccept},
		{"approval request opened", xidWindowApprovalRequestOpened},
		{"approval request handed back", xidWindowApprovalRequestHandedBack},
		{"claim", xidWindowClaim},
	})
}

func xidWindowCommentCreateAnchored(t *testing.T, f *xidFixture) {
	quote := f.takeSpare(t)
	f.measureAdvised(t, http.StatusCreated, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/comments", map[string]any{
			"body": "Does this still hold once the outbox is sharded?", "anchor": map[string]any{"artifact": "spec", "quote": quote},
			"actor": sessionActor(),
		})
	})
}

func xidWindowCommentCreateReplyOnAnchoredThread(t *testing.T, f *xidFixture) {
	f.measureAdvised(t, http.StatusCreated, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/comments", map[string]any{
			"body": "It does: the listener keeps its interests in the bucket.", "reply_to": f.comments[0], "actor": sessionActor(),
		})
	})
}

func xidWindowAskCreateAnchored(t *testing.T, f *xidFixture) {
	quote := f.takeSpare(t)
	f.measureAdvised(t, http.StatusCreated, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/asks", map[string]any{
			"question": "Which team signs off on this requirement?",
			"options":  []map[string]string{{"label": "Platform"}, {"label": "Product"}},
			"anchor":   map[string]any{"artifact": "spec", "quote": quote}, "actor": sessionActor(),
		})
	})
}

func newBlockAskFixture(t *testing.T) (*xidFixture, string) {
	t.Helper()
	spec, _ := xidSpec(1)
	f := newXidFixture(t, testServerOptions{settle: 20 * time.Millisecond}, spec+"\n"+transportAsk)
	awaitIndexedAskBlock(t, f.handler, f.specID, "decision", "Which transport?")
	askID := blockAskID(t, f.handler, f.issueKey, "decision")
	awaitSettledDocuments(t, f.database)
	return f, askID
}

//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowAskAnswerBlock(t *testing.T) {
	f, askID := newBlockAskFixture(t)
	f.measure(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
			"text": "REST first.",
		}, "alice")
	})
}

//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowAskResolveBlock(t *testing.T) {
	f, askID := newBlockAskFixture(t)
	f.measure(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", map[string]any{
			"kind": "resolved", "reason": "Settled in the thread",
		}, "alice")
	})
}

// TestXidWindowAskBlockEditThenIssueClose measures, on one block ask fixture, the edit of the
// block ask's text, which leaves the ask open, and then the close that withdraws it with the
// issue's anchored asks: the edit's version settles before the close is measured, as the block
// ask's own opening did before the edit.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowAskBlockEditThenIssueClose(t *testing.T) {
	f, askID := newBlockAskFixture(t)
	runXidSteps(t, f, true, []xidStep{
		{"ask edit block text", func(t *testing.T, f *xidFixture) { xidWindowAskEditBlockText(t, f, askID) }},
		{"issue close with open asks", xidWindowIssueCloseWithOpenAsks},
	})
}

func xidWindowAskEditBlockText(t *testing.T, f *xidFixture, askID string) {
	f.measure(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{
			"question": "Which transport ships first?",
		}, "alice")
	})
}

func xidWindowAskedOf(t *testing.T, f *xidFixture) {
	created := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/asks", map[string]any{
		"question": "Who signs off on the migration section?",
		"options":  []map[string]string{{"label": "Platform"}, {"label": "Product"}},
		"anchor":   map[string]any{"artifact": "spec", "quote": f.takeSpare(t)}, "actor": sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("open the ask to hand on: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := decodeBody[model.Ask](t, created)
	f.measure(t, http.StatusOK, xidwindowtest.XidWindowOf(4,
		"the ask row's update, the batch appending ask.asked_of, one read of the updated ask "+
			"(loadAsk), and COMMIT"), func(h http.Handler) *httptest.ResponseRecorder {
		return handAskTo(t, h, ask.ID, "bob", "alice")
	})
}

func xidWindowCommentReopen(t *testing.T, f *xidFixture) {
	f.resolveComment(t, f.comments[2])
	f.measure(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPost, "/api/v1/comments/"+f.comments[2]+"/reopen", nil, "alice")
	})
}

func xidWindowCommentEdit(t *testing.T, f *xidFixture) {
	comment := createThreadComment(t, f.handler, f.issueKey, map[string]any{
		"body": "First wording.", "anchor": map[string]any{"artifact": "spec", "quote": f.takeSpare(t)},
	}, "alice")
	f.measure(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{"body": "Second wording."}, "alice")
	})
}

func xidWindowCommentDelete(t *testing.T, f *xidFixture) {
	comment := createThreadComment(t, f.handler, f.issueKey, map[string]any{
		"body": "A wording to withdraw.", "anchor": map[string]any{"artifact": "spec", "quote": f.takeSpare(t)},
	}, "alice")
	f.measure(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodDelete, "/api/v1/comments/"+comment.ID, nil, "alice")
	})
}

func xidWindowCommentResolve(t *testing.T, f *xidFixture) {
	f.measure(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPost, "/api/v1/comments/"+f.comments[1]+"/resolve", nil, "alice")
	})
}

func xidWindowSuggestionAccept(t *testing.T, f *xidFixture) {
	suggestion := f.suggest(t)
	f.measure(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPost, "/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{}, "alice")
	})
	f.accepted(suggestion)
}

func xidWindowSuggestionReject(t *testing.T, f *xidFixture) {
	suggestion := f.suggest(t)
	f.measure(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPost, "/api/v1/comments/"+suggestion.ID+"/reject", map[string]any{}, "alice")
	})
}

func xidWindowSpecEdit(t *testing.T, f *xidFixture) {
	from, to := f.revise()
	f.measureAdvised(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/artifacts/"+f.specID+"/edits", map[string]any{
			"ops":   []map[string]string{{"op": "replace", "find": from, "with": to}},
			"actor": sessionActor(),
		})
	})
}

func xidWindowUploadReplace(t *testing.T, f *xidFixture) {
	f.revise()
	base := uploadBase(t, f.handler, f.specID)
	f.measureAdvised(t, http.StatusCreated, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/artifacts", map[string]any{
			"name": "spec.md", "content": f.spec, "summary": "Bump the revision", "actor": sessionActor(),
			"precondition": base,
		})
	})
}

// An upload of the text a person approved carries his approval to the version it writes
// (docs.CarryUploadedApproval). Everything that carry is decided on - the document's newest
// review, the approved version's text, its decision blocks' rows and the open approval request -
// is read in the route's read phase, and what it writes - the request's answer, when one is open,
// and the review - is queued with the route's own writes, so the window is that one batch and the
// commit ending it.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowUploadRestoringTheApprovedText(t *testing.T) {
	f := newXidFixture(t, testServerOptions{}, "")
	approval := reviewDocument(t, f.handler, f.specID, "alice", "approved", "")
	approved := versionMarkdown(t, f.handler, f.specID, approval.Version)
	f.revise()
	if uploaded := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/artifacts", map[string]any{
		"name": "spec.md", "content": f.spec, "summary": "Bump the revision", "actor": sessionActor(),
		"precondition": uploadBase(t, f.handler, f.specID),
	}); uploaded.Code != http.StatusCreated {
		t.Fatalf("stale the approval before the restore: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	waitForArtifactVersion(t, f.handler, f.specID, approval.Version+1)
	base := uploadBase(t, f.handler, f.specID)
	f.measureBatched(t, http.StatusCreated, func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/artifacts", map[string]any{
			"name": "spec.md", "content": approved, "actor": sessionActor(), "precondition": base,
		})
	})
	waitForArtifactVersion(t, f.handler, f.specID, approval.Version+2)
	requireReviewCarriedWith(t, f.handler, f.specID, approval.Version+2, approval.Version, restoreSentence(approval.Version), nil)
}

func xidWindowNamedVersion(t *testing.T, f *xidFixture) {
	from, to := f.revise()
	if edited := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.specID+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": from, "with": to}},
		"actor": sessionActor(),
	}); edited.Code != http.StatusOK {
		t.Fatalf("edit the spec before naming a version: status=%d body=%s", edited.Code, edited.Body.String())
	}
	f.measure(t, http.StatusCreated, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/artifacts/"+f.specID+"/versions", map[string]any{
			"summary": "Revision one", "actor": sessionActor(),
		})
	})
}

// A rebuild repairs a history ygo cannot load: this server's document store hands the spec's next
// load a history that does not decode (invalidLoadOnceStore), and the rebuild writes the supplied
// markdown as the document's next version.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowDocumentRebuild(t *testing.T) {
	var broken *invalidLoadOnceStore
	f := newXidFixture(t, testServerOptions{
		persistence: func(database *store.Store) docs.VersionedStore {
			broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
			return broken
		},
	}, "")
	if err := f.deps.Docs.(*docs.Service).Evict(context.Background(), f.specID); err != nil {
		t.Fatalf("evict the spec: %v", err)
	}
	broken.failNextLoad(f.specID)
	f.revise()
	f.measure(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPost, "/api/v1/artifacts/"+f.specID+"/rebuild", map[string]any{"markdown": f.spec}, "alice")
	})
}

func xidWindowApprovalRequestOpened(t *testing.T, f *xidFixture) {
	f.measureBatched(t, http.StatusCreated, func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/artifacts/"+f.specID+"/approval-requests", map[string]any{
			"summary": "The migration section is rewritten; the rest of the spec stands.", "actor": sessionActor(),
		})
	})
}

func xidWindowApprovalRequestHandedBack(t *testing.T, f *xidFixture) {
	f.revise()
	if uploaded := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/artifacts", map[string]any{
		"name": "spec.md", "content": f.spec, "summary": "Bump the revision", "actor": sessionActor(),
		"precondition": uploadBase(t, f.handler, f.specID),
	}); uploaded.Code != http.StatusCreated {
		t.Fatalf("version the spec under the open request: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	f.measureBatched(t, http.StatusCreated, func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/artifacts/"+f.specID+"/approval-requests", map[string]any{
			"summary": "Only the revision token moved; the rest stands as you read it.", "actor": sessionActor(),
		})
	})
}

func (f *xidFixture) approvalRequestOverTwoDocuments(t *testing.T) (string, string) {
	t.Helper()
	verification, _ := xidSpec(2)
	uploaded := uploadDocument(t, f.handler, "/api/v1/issues/"+f.issueKey, "verification.md", verification)
	waitForArtifactVersion(t, f.handler, uploaded.Artifact.ID, 1)
	requested := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.specID+"/approval-requests", map[string]any{
		"summary":              "The migration section is rewritten, and the verification follows it.",
		"include_verification": true, "actor": sessionActor(),
	})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval of the spec and its Verification document: status=%d body=%s", requested.Code, requested.Body.String())
	}
	request := decodeBody[approvalRequestAsk](t, requested)
	if request.Ask == nil || len(request.Ask.Approval.Documents) != 2 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): approval ask = %#v, want one ask naming two documents", request.Ask)
	}
	return request.Ask.ID, uploaded.Artifact.ID
}

// A request may name several documents, and the person's one answer reviews each of them at the
// version the request named for it: the answer closes the ask (closeAsk) and then queues one
// review per named document (queueApprovalReviews), reading the row of every document but the one
// the request was made on (artifactMetadata) between the queue calls. Those reads are still the
// route's read phase: a queued write runs no statement of its own, since the ledger sends the
// whole batch at Commit, so everything the answer is decided on - the ask under its owner's
// advisory lock, which assigns no xid (store.LockOwner), the named document and each further
// document's row - is read before the transaction's first write. Behind them the window holds one
// batch: the ask's answer and its answered row, its parts' index, ask.answered, and one review row
// with its artifact.approved per named document.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowApprovalAnswerOverTwoDocuments(t *testing.T) {
	f := newXidFixture(t, testServerOptions{}, "")
	askID, verificationID := f.approvalRequestOverTwoDocuments(t)
	f.measureBatched(t, http.StatusOK, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
			"selected": []string{"Approve"},
		}, "alice")
	})
	for _, artifactID := range []string{f.specID, verificationID} {
		reviews := listReviews(t, f.handler, artifactID)
		if len(reviews) != 1 || reviews[0].State != "approved" || reviews[0].Kind != "person" ||
			reviews[0].AskID == nil || *reviews[0].AskID != askID {
			t.Fatalf("XID RIG PROBLEM (not a finding about the code): reviews of %s = %#v, want the one approval the measured answer wrote", artifactID, reviews)
		}
	}
}

func xidWindowPlanReview(t *testing.T, f *xidFixture) {
	markdown, _ := xidSpec(3)
	plan := uploadDocument(t, f.handler, "/api/v1/issues/"+f.issueKey, "plan.md", markdown)
	waitForArtifactVersion(t, f.handler, plan.Artifact.ID, 1)
	f.measureBatched(t, http.StatusCreated, func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews", map[string]any{
			"version": 1, "actor": sessionActor(),
		})
	})
}

func xidWindowIssueCreateWithSpec(t *testing.T, f *xidFixture) {
	spec, _ := xidSpec(2)
	f.measureAdvised(t, http.StatusCreated, xidwindowtest.XidWindowOf(10,
		"the create's inline steering writes - the project's next number, the rank lock, the rank read, the issue row, its blocked_by links and its artifact row - "+
			"the two reads that load the issue it answers with, the queued batch and its COMMIT"), func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": xidProject, "title": "Second large spec for the reviewers", "spec": spec, "force": true,
			"actor": sessionActor(),
		})
	})
}

func xidWindowExistingExternalIssue(t *testing.T, f *xidFixture) {
	body := map[string]any{"project": xidProject, "external": "owner/repo#41", "title": "Tracked upstream", "actor": sessionActor()}
	if created := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues", body); created.Code != http.StatusCreated {
		t.Fatalf("create the external issue: status=%d body=%s", created.Code, created.Body.String())
	}
	f.measureAdvised(t, http.StatusOK, xidwindowtest.XidWindowOf(2,
		"the related-item check's record in its own transaction (insertRelatedChecks): the batch inserting "+
			"the related_checks row, and the COMMIT ending it"), func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/issues", body)
	})
}

func xidWindowIssuePatch(t *testing.T, f *xidFixture) {
	f.measureAdvised(t, http.StatusOK, xidwindowtest.XidWindowOf(5,
		"the issue row's own update, the two reads that load the issue it answers with, the queued batch and its COMMIT"), func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPatch, "/api/v1/issues/"+f.issueKey, map[string]any{
			"title": "Large spec under review, second pass", "actor": sessionActor(),
		})
	})
}

func xidWindowMessageCreate(t *testing.T, f *xidFixture) {
	f.measureAdvised(t, http.StatusCreated, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/messages", map[string]any{
			"body":  "Status: the spec at dispatch://" + f.issueKey + " has twenty open anchors; replies welcome.",
			"actor": sessionActor(),
		})
	})
}

func xidWindowMessageEdit(t *testing.T, f *xidFixture) {
	message := createIssueMessage(t, f.handler, f.issueKey, map[string]any{"body": "Status: the first wording."}, "alice")
	f.measure(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPatch, "/api/v1/messages/"+message.ID, map[string]any{"body": "Status: the second wording."}, "alice")
	})
}

func xidWindowMessageDelete(t *testing.T, f *xidFixture) {
	message := createIssueMessage(t, f.handler, f.issueKey, map[string]any{"body": "Status: a wording to withdraw."}, "alice")
	f.measure(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodDelete, "/api/v1/messages/"+message.ID, nil, "alice")
	})
}

func xidWindowClaim(t *testing.T, f *xidFixture) {
	f.measureAdvised(t, http.StatusOK, xidwindowtest.XidBatchedWindow, func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/claim", map[string]any{}, "alice")
	})
}

func xidWindowIssueCloseWithOpenAsks(t *testing.T, f *xidFixture) {
	f.measure(t, http.StatusOK, xidwindowtest.XidWindowOf(5,
		"the issue row's own update, the two reads that load the issue it answers with, the batch withdrawing its asks and its COMMIT"), func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPatch, "/api/v1/issues/"+f.issueKey, map[string]any{"status": "done"}, "alice")
	})
}

// TestXidWindowsUnderTheParentStatusRule checks that the parent's chain and the issues below a
// close are read before the writer takes a transaction ID. The create files its issue under
// a separate parent, so the fixture's issue has no child when it closes. The
// fixture settles each document twenty milliseconds after a write, and each step waits for every
// document to settle first, so the close settles nothing before its transaction.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowsUnderTheParentStatusRule(t *testing.T) {
	f := newXidFixture(t, testServerOptions{settle: 20 * time.Millisecond, parentStatusRuleProjects: []string{xidProject}}, "")
	runXidSteps(t, f, true, []xidStep{
		{"issue create under a parent", xidWindowIssueCreateUnderAParent},
		{"issue close with open asks", xidWindowIssueCloseUnderTheRule},
	})
}

func xidWindowIssueCreateUnderAParent(t *testing.T, f *xidFixture) {
	parent := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": xidProject, "title": "Parent of the measured create", "force": true, "actor": sessionActor(),
	})
	if parent.Code != http.StatusCreated {
		t.Fatalf("create the parent: status=%d body=%s", parent.Code, parent.Body.String())
	}
	parentKey := decodeBody[model.Issue](t, parent).Key
	awaitQuietDatabase(t, f.database, true)
	spec, _ := xidSpec(3)
	f.measureAdvised(t, http.StatusCreated, xidwindowtest.XidWindowOf(12,
		"the create's inline steering writes - the project's next number, the rank lock, the rank read, the parent's row read for share, the issue row, its blocked_by links and its artifact row - "+
			"the two reads that load the issue it answers with, the walk of its ancestors for its event, the queued batch and its COMMIT"), func(h http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, h, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": xidProject, "title": "Large spec filed under a parent", "spec": spec, "parent": parentKey, "force": true,
			"actor": sessionActor(),
		})
	})
}

func xidWindowIssueCloseUnderTheRule(t *testing.T, f *xidFixture) {
	f.measure(t, http.StatusOK, xidwindowtest.XidWindowOf(6,
		"the issue row's own update, the read of its open children, the two reads that load the issue it answers with, the batch withdrawing its asks and its COMMIT"), func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPatch, "/api/v1/issues/"+f.issueKey, map[string]any{"status": "done"}, "alice")
	})
}

func xidWindowResultRecorded(t *testing.T, f *xidFixture) {
	f.uploadVerification(t)
	holdRole(t, f.handler, f.issueKey, "implementer", "ses-implementer")
	f.measure(t, http.StatusCreated, xidwindowtest.XidWindowOf(3,
		"the batch appending result.recorded, the result row's insert and the COMMIT ending them"), func(h http.Handler) *httptest.ResponseRecorder {
		return recordResult(t, h, f.issueKey, resultBody("k1", "pass", headCommit, map[string]any{
			"observed": "41 passed", "negative_control": "Cut the route and the row fails.",
		}))
	})
}

// caller (refuseRetractionBy); and whether a retraction of this result stands already
func xidWindowResultRetracted(t *testing.T, f *xidFixture) {
	f.uploadVerification(t)
	recorded := recordResult(t, f.handler, f.issueKey, resultBody("k1", "pass", headCommit, map[string]any{
		"observed": "41 passed", "negative_control": "Cut the route and the row fails.",
	}))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record the result this test retracts: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	result := decodeBody[recordedResult](t, recorded).Result
	f.measure(t, http.StatusCreated, xidwindowtest.XidWindowOf(3,
		"the batch appending result.retracted, the retraction row's insert and the COMMIT ending them"), func(h http.Handler) *httptest.ResponseRecorder {
		return retractAsPerson(t, h, result.ID, "The run was taken against the wrong commit.")
	})
}

func xidWindowUserIssueState(t *testing.T, f *xidFixture) {
	seeded := dispatchRequest(t, f.handler, http.MethodPut, "/api/v1/me/issues/"+f.issueKey+"/state",
		map[string]any{"pinned": false}, "alice")
	if seeded.Code != http.StatusOK {
		t.Fatalf("seed the viewer's state row: status=%d body=%s", seeded.Code, seeded.Body.String())
	}
	f.measure(t, http.StatusOK, xidwindowtest.XidWindowOf(3,
		"the state row's upsert, the batch appending user_state.updated and the COMMIT ending them"), func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPut, "/api/v1/me/issues/"+f.issueKey+"/state", map[string]any{
			"pinned": true, "last_read_seq": 3, "dismissed": []string{"ask-1"},
		}, "alice")
	})
}

func xidWindowUserThreadRead(t *testing.T, f *xidFixture) {
	root := createThreadComment(t, f.handler, f.issueKey, map[string]any{
		"body": "Does the migration section still hold?",
	}, "alice")
	reply := sessionComment(t, f.handler, "/api/v1/issues/"+f.issueKey+"/comments", map[string]any{
		"body": "It does, and the next release carries it.", "reply_to": root.ID,
	})
	f.measure(t, http.StatusNoContent, xidwindowtest.XidWindowOf(3,
		"the thread row's update, the batch appending user_thread_state.updated and the COMMIT ending them"),
		func(h http.Handler) *httptest.ResponseRecorder {
			return markThreadRead(t, h, "alice", root.ID, reply.CreatedAt)
		})
}

const xidDeliverySessions = `[{"session_id":"s1","title":"planner","dir":"/w/legion","machine_id":"m1","roles":[],"capabilities":["aside","btw","steer"],"last_seen":42}]`

func newXidDeliveryFixture(t *testing.T) *xidFixture {
	t.Helper()
	listener, _ := newBroadcastListener(t, xidDeliverySessions)
	return newXidFixture(t, testServerOptions{envoyURL: listener.URL}, "")
}

// TestXidWindowDeliveries measures, as steps on one delivery fixture, each delivery route on a
// delivery of its own: a mention's reply, a targeted message's reply, a direct message's accept
// and a targeted message's retry.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowDeliveries(t *testing.T) {
	runXidSteps(t, newXidDeliveryFixture(t), false, []xidStep{
		{"comment delivery reply", xidWindowCommentDeliveryReply},
		{"message delivery reply", xidWindowMessageDeliveryReply},
		{"delivery accepted", xidWindowDeliveryAccepted},
		{"pending delivery recorded", xidWindowPendingDeliveryRecorded},
	})
}

func xidSessionReply(t *testing.T, h http.Handler, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": "s1"}
	return bearerRequest(t, h, http.MethodPost, path, body)
}

func xidCitingBody(text, issueKey string) string {
	return text + " " + issueKey + " says so, and #migration-scope is the block to read."
}

func xidWindowCommentDeliveryReply(t *testing.T, f *xidFixture) {
	comment := decodeMentionedComment(t, postMentionedComment(t, f.handler, f.issueKey, map[string]any{
		"body":     "Does this still hold once the outbox is sharded?\n\nThe migration section is the one to read.",
		"ask_id":   f.asks[0],
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, f.database, comment.ID)
	f.measure(t, http.StatusCreated, xidwindowtest.XidWindowOf(9,
		"the attempt row's lock, the reply's insert, its author's follow of the ask it joins, the one "+
			"batch writing its block index and its references, the attempt's update, the thread's "+
			"logins, the batch appending comment.answered, the stamp of its references and the COMMIT "+
			"ending them"), func(h http.Handler) *httptest.ResponseRecorder {
		return xidSessionReply(t, h, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
			"attempt": 1, "body": xidCitingBody("It holds: the listener keeps its interests in the bucket.", f.issueKey),
			"reply_to_block": "b2",
		})
	})
}

func xidWindowMessageDeliveryReply(t *testing.T, f *xidFixture) {
	message := createIssueMessage(t, f.handler, f.issueKey, map[string]any{
		"body":   "Can this ship?\n\nThe migration section is the one to read.",
		"target": "session:s1", "delivery": "steer",
	}, "alice")
	f.measure(t, http.StatusCreated, xidwindowtest.XidWindowOf(10,
		"the parent message's lock, the attempt row's lock, the reply's insert, the one batch writing "+
			"its block index and its references, its thread, the thread's logins, the batch appending "+
			"message.answered, the stamp of its references, the attempt's update and the COMMIT ending "+
			"them"), func(h http.Handler) *httptest.ResponseRecorder {
		return xidSessionReply(t, h, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
			"attempt": 1, "body": xidCitingBody("It can: the outbox keys each copy.", f.issueKey),
			"in_reply_to_block": "b2",
		})
	})
}

func xidWindowDeliveryAccepted(t *testing.T, f *xidFixture) {
	created := postAgentMessage(t, f.handler, "s1", map[string]any{
		"body": "Read the migration section of the spec and tell me what it costs.", "delivery": "aside",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message to s1: status=%d body=%s", created.Code, created.Body.String())
	}
	root := decodeBody[model.Message](t, created)
	f.measure(t, http.StatusOK, xidwindowtest.XidWindowOf(5,
		"the message row's lock, the read its checks are judged by, the attempt's update, the batch "+
			"appending message.accepted and the COMMIT ending them"), func(h http.Handler) *httptest.ResponseRecorder {
		return xidSessionReply(t, h, "/api/v1/messages/"+root.ID+"/deliveries/1/accept", map[string]any{})
	})
}

func xidWindowPendingDeliveryRecorded(t *testing.T, f *xidFixture) {
	parent := createIssueMessage(t, f.handler, f.issueKey, map[string]any{
		"body": "Status: the migration section is rewritten.\n\nThe outbox section stands as you read it.",
	}, "alice")
	message := createIssueMessage(t, f.handler, f.issueKey, map[string]any{
		"body": "Can this ship?", "target": "session:s1", "delivery": "steer",
		"in_reply_to": parent.ID, "in_reply_to_block": "b2",
	}, "alice")
	f.measure(t, http.StatusCreated, xidwindowtest.XidWindowOf(6,
		"the message row's lock, the read of the pending attempt it would resume, the new attempt's insert, "+
			"the block the message answers, its thread and the COMMIT ending them"), func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
			map[string]any{"delivery": "aside"}, "alice")
	})
}
