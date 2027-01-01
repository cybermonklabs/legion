//go:build testhooks

package asks_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

var approvalReviewer = model.Actor{Kind: "user", ID: "alice", Proven: true}

type approvalTransactionFixture struct {
	handler http.Handler
	db      *store.Store
	uses    *asking.Asks
	issue   string
	spec    string
	sibling string
	askID   string
}

func newApprovalTransactionFixture(t *testing.T, name string) approvalTransactionFixture {
	t.Helper()
	options := testserver.TestServerOptions{}
	if name == "unsettled sibling" {
		options.DocumentClock = clocktest.Held()
		options.BrowserPeers = true
	}
	handler, db, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, "REV", t.Name(), "A spec.\n")
	return openApprovalTransaction(t, handler, db, conversationkit.Of(served.Server).AskUses(), issue.Key, issue.PrimaryArtifactID)
}

func openApprovalTransaction(t *testing.T, handler http.Handler, db *store.Store, uses *asking.Asks, issue, spec string) approvalTransactionFixture {
	t.Helper()
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", "# Verification\n\nOne.\n")
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor(), "include_verification": true})
	apitest.RequireTaken(t, "open approval request", response, http.StatusCreated)
	opened := apitest.DecodeBody[apitest.ApprovalRequestAsk](t, response).Ask
	if opened == nil || len(opened.Approval.Documents) != 2 {
		t.Fatalf("open approval = %+v, want a request for two documents", opened)
	}
	return approvalTransactionFixture{handler: handler, db: db, uses: uses, issue: issue, spec: spec, sibling: verification.Artifact.ID, askID: opened.ID}
}

func TestGuardedApprovalRequestTransaction(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"success", "waiting on nobody", "waiting on agent", "changed sibling", "unsettled sibling", "missing sibling"} {
		t.Run(name, func(t *testing.T) {
			f := newApprovalTransactionFixture(t, name)
			versions := map[string]int{f.spec: 1, f.sibling: 1}
			answer := asking.Answer{Selected: []string{docs.ApprovalOptionApprove}}
			var want string
			switch name {
			case "waiting on nobody":
				if _, err := f.db.Pool.Exec(t.Context(), `update asks set asked_of = '' where id = $1`, f.askID); err != nil {
					t.Fatal(err)
				}
				f.requireWaiting(t, "human", "")
				want = "ASK_WAITING_PERSON_CHANGED"
			case "waiting on agent", "changed sibling":
				apitest.ReviseDocument(t, f.handler, f.sibling, "One.", "Two.", 2)
				if name == "waiting on agent" {
					f.requireWaiting(t, "agent", "alice")
					versions[f.sibling] = 2
					answer.EditedAt = testserver.ReadBlockAsk(t, f.handler, f.askID).EditedAt
					want = "ASK_WAITING_PERSON_CHANGED"
				} else {
					want = "REVIEW_VERSION_MOVED"
				}
			case "unsettled sibling":
				f.plantUnsettledSibling(t)
				want = "REVIEW_VERSION_MOVED"
			case "missing sibling":
				delete(versions, f.sibling)
				want = "REVIEW_VERSION_MOVED"
			}
			snapshot := asking.ApprovalReviewSnapshot{AskID: f.askID, ArtifactID: f.spec, Versions: versions, ExpectedWaitingOnPerson: new("alice")}
			if name == "changed sibling" {
				snapshot.ExpectedWaitingOnPerson = nil
			}
			before := f.state(t)
			written, err := f.uses.RecordApprovalReview(t.Context(), snapshot, answer, approvalReviewer)
			if want != "" {
				requireApprovalRefusal(t, err, want)
				f.requireUnchanged(t, before)
				return
			}
			f.requireWritten(t, written, err, "Approve", "approved", 1)
			beforeReplay := f.state(t)
			_, err = f.uses.RecordApprovalReview(t.Context(), snapshot, answer, approvalReviewer)
			requireApprovalRefusal(t, err, "REVIEW_VERSION_MOVED")
			f.requireUnchanged(t, beforeReplay)
		})
	}
	t.Run("stale edited at", func(t *testing.T) {
		f := newApprovalTransactionFixture(t, "")
		f.requireWaiting(t, "human", "alice")
		original := testserver.ReadBlockAsk(t, f.handler, f.askID)
		reply := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
			map[string]any{"body": "Clarify the summary before I approve.", "ask_id": f.askID}, "alice")
		apitest.RequireTaken(t, "reply to the approval request", reply, http.StatusCreated)
		f.requireWaiting(t, "agent", "alice")

		const summary = "The documents cover the staged rollout."
		response := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.spec+"/approval-requests",
			map[string]any{"actor": apitest.SessionActor(), "include_verification": true, "summary": summary})
		apitest.RequireTaken(t, "renew the approval with an edited summary", response, http.StatusCreated)
		current := testserver.ReadBlockAsk(t, f.handler, f.askID)
		if original.Approval == nil || current.Approval == nil || current.EditedAt == nil || reflect.DeepEqual(current.EditedAt, original.EditedAt) ||
			!strings.Contains(current.Question, summary) || !reflect.DeepEqual(current.Approval.Documents, original.Approval.Documents) {
			t.Fatalf("renewed request = %+v, want a new summary and edit timestamp for the same documents", current)
		}
		f.requireWaiting(t, "human", "alice")

		snapshot := asking.ApprovalReviewSnapshot{
			AskID: f.askID, ArtifactID: f.spec, Versions: map[string]int{f.spec: 1, f.sibling: 1},
			ExpectedWaitingOnPerson: new("alice"),
		}
		answer := asking.Answer{Selected: []string{docs.ApprovalOptionApprove}, EditedAt: original.EditedAt}
		before := f.state(t)
		_, err := f.uses.RecordApprovalReview(t.Context(), snapshot, answer, approvalReviewer)
		requireApprovalRefusal(t, err, "ASK_EDITED")
		f.requireUnchanged(t, before)

		answer.EditedAt = current.EditedAt
		written, err := f.uses.RecordApprovalReview(t.Context(), snapshot, answer, approvalReviewer)
		f.requireWritten(t, written, err, "Approve", "approved", 1)
	})
}

func TestApprovalCorrectionTransaction(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"success", "superseded sibling review", "changed sibling", "unsettled sibling", "moved answer"} {
		t.Run(name, func(t *testing.T) {
			f := newApprovalTransactionFixture(t, name)
			apitest.ReviewDocument(t, f.handler, f.spec, "alice", "changes_requested", "Clarify the condition.")
			answered := testserver.ReadBlockAsk(t, f.handler, f.askID)
			if answered.Answer == nil || !reflect.DeepEqual(answered.Answer.Selected, []string{"Request changes"}) {
				t.Fatalf("original answer = %+v, want a request for changes", answered.Answer)
			}
			correction := f.correctionReceipts(t)
			answer := asking.Answer{Selected: []string{docs.ApprovalOptionApprove}, EditedAt: answered.EditedAt, Replaces: &answered.Answer.At}
			var want string
			switch name {
			case "superseded sibling review":
				apitest.ReviewDocument(t, f.handler, f.sibling, "alice", "approved", "Another review of the same version.")
				want = "REVIEW_VERSION_MOVED"
			case "changed sibling":
				apitest.ReviseDocument(t, f.handler, f.sibling, "One.", "Two.", 2)
				want = "REVIEW_VERSION_MOVED"
			case "unsettled sibling":
				f.plantUnsettledSibling(t)
				want = "REVIEW_VERSION_MOVED"
			case "moved answer":
				answer.Replaces = new(answered.Answer.At.Add(-time.Second))
				want = "ASK_ANSWER_CHANGED"
			}
			before := f.state(t)
			written, err := f.uses.CorrectApproval(t.Context(), f.askID, answer, approvalReviewer, correction)
			if want != "" {
				requireApprovalRefusal(t, err, want)
				f.requireUnchanged(t, before)
				return
			}
			f.requireWritten(t, written, err, "Approve", "approved", 2)
			if !written.Ask.Answer.At.After(answered.Answer.At) {
				t.Fatalf("replacement answer at %v, want a fresh answer after %v", written.Ask.Answer.At, answered.Answer.At)
			}
		})
	}
}

func TestApprovalCorrectionRerunsSpecForm(t *testing.T) {
	t.Parallel()
	handler, db, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	tree := testserver.SeedSpecFormTree(t, handler, db, deps)
	fault := testserver.FormFaults[0]
	issue := apitest.CreateFormIssue(t, handler, tree.Root, "The correction must check the form", fault.Document(fault.Broken))
	deps.SpecForm = *testserver.SpecFormOn(t, tree.Root, deps.Origins, deps.Docs)
	uses := conversationkit.Of(testserver.DirectServer(deps).Server).AskUses()
	f := openApprovalTransaction(t, handler, db, uses, issue.Key, issue.PrimaryArtifactID)
	apitest.ReviewDocument(t, handler, f.spec, "alice", "changes_requested", "Use one or two sentences.")
	answered := testserver.ReadBlockAsk(t, handler, f.askID)
	if answered.Answer == nil {
		t.Fatal("the changes request did not answer the ask")
	}
	answer := asking.Answer{Selected: []string{docs.ApprovalOptionApprove}, EditedAt: answered.EditedAt, Replaces: &answered.Answer.At}
	before := f.state(t)
	ctx := core.WithHeldViewer(t.Context(), model.Viewer{Person: approvalReviewer.ID, Restricted: true, Sees: []string{"ACME"}})
	_, err := uses.CorrectApproval(ctx, f.askID, answer, approvalReviewer, f.correctionReceipts(t))
	if err == nil || !strings.Contains(err.Error(), fault.Detail) {
		t.Fatalf("approval correction = %v, want the form refusal %q", err, fault.Detail)
	}
	f.requireUnchanged(t, before)
}

func (f approvalTransactionFixture) correctionReceipts(t *testing.T) asking.ApprovalCorrection {
	t.Helper()
	correction := asking.ApprovalCorrection{Documents: map[string]asking.ApprovalCorrectionDocument{}}
	for _, artifactID := range []string{f.spec, f.sibling} {
		reviews := apitest.ListReviews(t, f.handler, artifactID)
		if len(reviews) != 1 || reviews[0].AskID == nil || *reviews[0].AskID != f.askID {
			t.Fatalf("initial reviews of %s = %+v, want one linked review", artifactID, reviews)
		}
		correction.Documents[artifactID] = asking.ApprovalCorrectionDocument{Version: 1, ExpectedReviewID: reviews[0].ID}
	}
	return correction
}

func (f approvalTransactionFixture) plantUnsettledSibling(t *testing.T) {
	t.Helper()
	peer := apitest.ConnectBrowserPeer(t, testserver.DocumentServiceIn(t, f.uses.Docs), f.sibling)
	stored := apitest.StoredUpdateCount(t, f.db, f.sibling)
	peer.AppendParagraph(t, "An edit after the reviewed version.")
	peer.Barrier(t)
	apitest.AwaitStoredUpdates(t, f.db, f.sibling, stored+1)
	if approval := apitest.ReadApproval(t, f.handler, f.sibling).Approval; approval == nil || approval.LatestVersion != 1 {
		t.Fatalf("sibling approval = %+v, want the original settled version", approval)
	}
}

func (f approvalTransactionFixture) requireWaiting(t *testing.T, turn, person string) {
	t.Helper()
	facts, err := asks.FactsUnchecked(t.Context(), f.db.Pool, f.askID)
	if err != nil || facts.Turn != turn {
		t.Fatalf("stored turn = %q, %v, want %q", facts.Turn, err, turn)
	}
	request, err := asks.OpenRequestUnchecked(t.Context(), f.db.Pool, f.spec)
	if err != nil || request == nil || request.ID != f.askID {
		t.Fatalf("read open approval %s: %+v, %v", f.askID, request, err)
	}
	have, err := asks.WaitsOn(t.Context(), f.db.Pool, *request)
	if err != nil || have != person {
		t.Fatalf("stored person = %q, %v, want %q", have, err, person)
	}
}

func requireApprovalRefusal(t *testing.T, err error, want string) {
	t.Helper()
	var refusal *apicode.Refused
	if !errors.As(err, &refusal) || refusal.Code.Name() != want {
		t.Fatalf("refusal = %v, want %s", err, want)
	}
}

type approvalTransactionState struct {
	askState string
	answer   *model.AskAnswer
	reviews  [2][]string
	events   []string
}

func (f approvalTransactionFixture) state(t *testing.T) approvalTransactionState {
	t.Helper()
	ask := testserver.ReadBlockAsk(t, f.handler, f.askID)
	state := approvalTransactionState{askState: ask.State, answer: ask.Answer}
	for i, id := range []string{f.spec, f.sibling} {
		for _, review := range apitest.ListReviews(t, f.handler, id) {
			state.reviews[i] = append(state.reviews[i], review.ID)
		}
	}
	for _, event := range apitest.IssueEvents(t, f.handler, f.issue) {
		switch event.Type {
		case "ask.answered", "artifact.approved", "artifact.changes_requested":
			state.events = append(state.events, string(event.Payload))
		}
	}
	return state
}

func (f approvalTransactionFixture) requireUnchanged(t *testing.T, before approvalTransactionState) {
	t.Helper()
	after := f.state(t)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("refusal changed answer, reviews or events: before %+v, after %+v", before, after)
	}
}

func (f approvalTransactionFixture) requireWritten(t *testing.T, written asking.Written, err error, selected, state string, count int) {
	t.Helper()
	if err != nil || written.Ask.ID != f.askID || written.Ask.State != "answered" || len(written.Events) != 3 {
		t.Fatalf("transaction = %+v, %v; want the answered ask and three committed events", written, err)
	}
	stored := testserver.ReadBlockAsk(t, f.handler, f.askID)
	if stored.Answer == nil || !reflect.DeepEqual(stored.Answer.Selected, []string{selected}) {
		t.Fatalf("stored answer = %+v, want %q", stored.Answer, selected)
	}
	for _, id := range []string{f.spec, f.sibling} {
		reviews := apitest.ListReviews(t, f.handler, id)
		if len(reviews) != count || reviews[0].AskID == nil || *reviews[0].AskID != f.askID ||
			reviews[0].State != state || reviews[0].Version != 1 || reviews[0].Actor.ID != "alice" {
			t.Fatalf("reviews of %s = %+v, want %d reviews and current %s on version 1 by alice", id, reviews, count, state)
		}
	}
}
