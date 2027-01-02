//go:build testhooks

package asks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

type approvalTakeBack struct {
	handler http.Handler
	issue   string
	doc     string
	askID   string
}

func newApprovalTakeBack(t *testing.T, title string) approvalTakeBack {
	t.Helper()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", title, "A spec.")
	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor()})
	apitest.RequireTaken(t, "request approval", requested, http.StatusCreated)
	ask := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, requested).Ask
	return approvalTakeBack{handler: handler, issue: issue.Key, doc: issue.PrimaryArtifactID, askID: ask.ID}
}

func (a approvalTakeBack) path() string { return "/api/v2/asks/" + a.askID + "/state" }

func (a approvalTakeBack) answer(t *testing.T, selected, text string) model.AskAnswer {
	t.Helper()
	response := apitest.DispatchRequest(t, a.handler, http.MethodPut, a.path(), map[string]any{
		"state": "answered", "selected": []string{selected}, "text": text, "expected_edited_at": nil,
	}, "alice")
	apitest.RequireTaken(t, "answer the approval request with "+selected, response, http.StatusOK)
	answered := apitest.DecodeBody[displaymodel.AskWriteV2](t, response)
	if answered.Answer == nil {
		t.Fatalf("the %s answer wrote no answer: %s", selected, response.Body.String())
	}
	return answered.Answer.AskAnswer
}

func (a approvalTakeBack) takeBack(login string, answer model.AskAnswer) func(t *testing.T) *httptest.ResponseRecorder {
	return func(t *testing.T) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, a.handler, http.MethodPut, a.path(), map[string]any{
			"state": "open", "expected_answer_at": apiform.Timestamp(answer.At),
		}, login)
	}
}

func (a approvalTakeBack) withdrawals(t *testing.T) []model.AskOpenedEventPayload {
	t.Helper()
	var opened []model.AskOpenedEventPayload
	for _, event := range apitest.IssueEvents(t, a.handler, a.issue) {
		if event.Type != "ask.opened" {
			continue
		}
		var payload model.AskOpenedEventPayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ID == a.askID && payload.WithdrawnAnswer != nil {
			opened = append(opened, payload)
		}
	}
	return opened
}

func TestTheApproverTakesBackAnApprovalAndTheRequestOpensAgain(t *testing.T) {
	t.Parallel()
	a := newApprovalTakeBack(t, "Take back an approval")
	approved := a.answer(t, "Approve", "Looks right to me.")

	apitest.RequireRefused(t, a.takeBack("bob", approved)(t), http.StatusForbidden, "NOT_ANSWERER")
	change := apitest.DispatchRequest(t, a.handler, http.MethodPut, a.path(), map[string]any{
		"state": "answered", "selected": []string{"Approve"}, "text": "Approved again.", "expected_edited_at": nil,
		"expected_answer_at": apiform.Timestamp(approved.At),
	}, "alice")
	apitest.RequireRefused(t, change, http.StatusConflict, "ASK_APPROVAL_REVIEW")

	for _, name := range []string{"take back", "repeat"} {
		response := a.takeBack("alice", approved)(t)
		apitest.RequireTaken(t, name+" the approval", response, http.StatusOK)
		got := apitest.DecodeBody[displaymodel.AskWriteV2](t, response)
		if got.ID != a.askID || got.State != "open" || got.Answer != nil {
			t.Fatalf("%s: the approval request %s is %s with answer %+v, want it open with no answer", name, got.ID, got.State, got.Answer)
		}
	}
	withdrawals := a.withdrawals(t)
	if len(withdrawals) != 1 {
		t.Fatalf("the issue holds %d ask.opened events with withdrawn_answer for the approval request, want 1", len(withdrawals))
	}
	if got := withdrawals[0].WithdrawnAnswer; got.User != "alice" || !got.At.Equal(approved.At) ||
		len(got.Selected) != 1 || got.Selected[0] != "Approve" || got.Text == nil || *got.Text != "Looks right to me." {
		t.Errorf("withdrawn_answer = %+v, want alice's Approve with its note at %s", got, approved.At)
	}
	for _, path := range []string{"/api/v1/me/answers", "/api/v2/me/answers"} {
		response := apitest.DispatchRequest(t, a.handler, http.MethodGet, path, nil, "alice")
		apitest.RequireTaken(t, path, response, http.StatusOK)
		got := apitest.DecodeBody[struct {
			Rows  []displaymodel.MyAnswerRow `json:"rows"`
			Items []displaymodel.MyAnswerRow `json:"items"`
		}](t, response)
		items := append(got.Rows, got.Items...)
		if len(items) != 1 || items[0].AskID != a.askID || items[0].WithdrawnAt == nil || items[0].Current {
			t.Errorf("%s: ledger = %+v, want the one approval, withdrawn and not current", path, items)
		}
	}

	changes := a.answer(t, "Request changes", "Name the rollback step.")
	apitest.RequireTaken(t, "take back the change request", a.takeBack("alice", changes)(t), http.StatusOK)
	if got := a.withdrawals(t); len(got) != 2 || got[1].WithdrawnAnswer.Selected[0] != "Request changes" {
		t.Errorf("withdrawals after the change request's take-back = %+v, want a second one naming Request changes", got)
	}
}

func TestATakenBackApprovalNoLongerStandsOnItsDocument(t *testing.T) {
	t.Parallel()
	a := newApprovalTakeBack(t, "A taken-back approval's standing")
	standing := func(when, state string) {
		t.Helper()
		got := apitest.ReadApproval(t, a.handler, a.doc).Approval
		if got == nil || got.State != state {
			t.Fatalf("%s, the document's approval reads %+v, want %s", when, got, state)
		}
		if state == "awaiting" && (got.AskID == nil || *got.AskID != a.askID || got.Version != nil) {
			t.Fatalf("%s, the document's approval reads %+v, want the request %s awaiting with no standing review", when, got, a.askID)
		}
	}
	approved := a.answer(t, "Approve", "Looks right to me.")
	standing("after the approval", "approved")
	apitest.RequireTaken(t, "take back the approval", a.takeBack("alice", approved)(t), http.StatusOK)
	standing("after the approval's take-back", "awaiting")

	changes := a.answer(t, "Request changes", "Name the rollback step.")
	standing("after the change request", "changes_requested")
	apitest.RequireTaken(t, "take back the change request", a.takeBack("alice", changes)(t), http.StatusOK)
	standing("after the change request's take-back", "awaiting")

	a.answer(t, "Approve", "")
	standing("after a second approval", "approved")
}

func TestATakenBackApprovalTakesTheApprovalCarriedFromItWithIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A carried approval's take-back", "# Plan\n\nThe service ships behind a flag.\n")
	blocks := apitest.InsertDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, apitest.WaveAsk, 2,
		map[string]string{"wave": "How many regions take the first wave?"})
	testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
	request := apitest.RequestApproval(t, handler, issue.PrimaryArtifactID)
	a := approvalTakeBack{handler: handler, issue: issue.Key, doc: issue.PrimaryArtifactID, askID: request.ID}
	approved := a.answer(t, "Approve", "Ship it.")
	named := request.Approval.Version

	apitest.AnswerDecisionBlock(t, handler, blocks["wave"], "alice", []string{"Two"}, "Two regions first.", nil)
	carried := testserver.RequireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, named, 1)
	prefix := fmt.Sprintf("Carried forward from the approval of version %d:", named)
	read := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID).Approval
	if read == nil || read.State != "approved" || read.Version == nil || *read.Version != carried ||
		read.Reason == nil || !strings.HasPrefix(*read.Reason, prefix) {
		t.Fatalf("before the take-back, the document's approval reads %+v, want version %d approved with a reason opening %q", read, carried, prefix)
	}

	apitest.RequireTaken(t, "take back the carried approval", a.takeBack("alice", approved)(t), http.StatusOK)
	read = apitest.ReadApproval(t, handler, issue.PrimaryArtifactID).Approval
	if read == nil || read.State != "awaiting" || read.AskID == nil || *read.AskID != a.askID {
		t.Fatalf("after the take-back, the document's approval reads %+v, want the request %s awaiting: the approval carried to version %d came from the answer taken back", read, a.askID, carried)
	}
}
