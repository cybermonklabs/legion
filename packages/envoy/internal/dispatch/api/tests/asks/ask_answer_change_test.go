//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

type answerEventRead struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

func TestAnswerAskChangesTheCurrentAnswerAndRecordsHistory(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Change an answer", "A spec")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	first := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Ship", nil)
	if first.Answer == nil {
		t.Fatal("first answer is missing")
	}
	firstAt := apiform.Timestamp(first.Answer.At)

	changed := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Hold", &firstAt)
	if changed.State != "answered" || changed.Answer == nil || len(changed.Answer.Selected) != 1 || changed.Answer.Selected[0] != "Hold" || !changed.Answer.At.After(first.Answer.At) {
		t.Fatalf("changed answer = %#v, want current Hold answer after the first", changed)
	}

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+ask.ID+"?include=thread", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read changed ask: status=%d body=%s", read.Code, read.Body.String())
	}
	history := apitest.DecodeBody[displaymodel.AskV2](t, read).Thread
	if len(history.Answers) != 2 || history.Answers[0].At != first.Answer.At || history.Answers[0].Selected[0] != "Ship" || history.Answers[1].At != changed.Answer.At || history.Answers[1].Selected[0] != "Hold" {
		t.Fatalf("answer history = %#v, want first Ship then changed Hold", history.Answers)
	}

	eventsResponse := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if eventsResponse.Code != http.StatusOK {
		t.Fatalf("read issue events: status=%d body=%s", eventsResponse.Code, eventsResponse.Body.String())
	}
	events := apitest.DecodeBody[[]answerEventRead](t, eventsResponse)
	answerEvents := make([]answerEventRead, 0, 2)
	for _, event := range events {
		if event.Type == "ask.answered" {
			answerEvents = append(answerEvents, event)
		}
	}
	if len(answerEvents) != 2 {
		t.Fatalf("ask.answered events = %#v, want first and changed answer", answerEvents)
	}
	var secondPayload struct {
		Answer         model.AskAnswer  `json:"answer"`
		PreviousAnswer *model.AskAnswer `json:"previous_answer"`
	}
	if err := json.Unmarshal(answerEvents[1].Payload, &secondPayload); err != nil {
		t.Fatalf("decode changed answer payload: %v", err)
	}
	if secondPayload.PreviousAnswer == nil || secondPayload.PreviousAnswer.At != first.Answer.At || secondPayload.PreviousAnswer.Selected[0] != "Ship" || secondPayload.Answer.Selected[0] != "Hold" {
		t.Fatalf("changed answer payload = %#v", secondPayload)
	}
}

func TestAnswerAskChangeUsesTheCurrentAnswerAsCompareAndSet(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Compare answer", "A spec")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	first := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Ship", nil)
	if first.Answer == nil {
		t.Fatal("first answer is missing")
	}
	stale := apiform.Timestamp(first.Answer.At)
	current := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Hold", &stale)
	if current.Answer == nil {
		t.Fatal("current answer is missing")
	}
	currentAt := apiform.Timestamp(current.Answer.At)

	if staleChange := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "selected": []string{"Ship"}, "expected_answer_at": stale,
	}, "alice"); staleChange.Code != http.StatusConflict || !strings.Contains(staleChange.Body.String(), `"code":"ASK_ANSWER_CHANGED"`) {
		t.Fatalf("stale answer change: status=%d body=%s", staleChange.Code, staleChange.Body.String())
	}
	if otherAnswerer := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "selected": []string{"Ship"}, "expected_answer_at": currentAt,
	}, "bob"); otherAnswerer.Code != http.StatusForbidden || !strings.Contains(otherAnswerer.Body.String(), `"code":"NOT_ANSWERER"`) {
		t.Fatalf("other answerer change: status=%d body=%s", otherAnswerer.Code, otherAnswerer.Body.String())
	}
	if absent := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "selected": []string{"Ship"},
	}, "alice"); absent.Code != http.StatusConflict || !strings.Contains(absent.Body.String(), `"code":"ASK_ANSWERED"`) {
		t.Fatalf("answer without replacement timestamp: status=%d body=%s", absent.Code, absent.Body.String())
	}
}

func TestAnswerAskChangeRefusesClosedAndApprovalAsks(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answer change refusals", "A spec")
	open := apitest.CreateChangeableAsk(t, handler, issue.Key)
	if response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+open.ID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "selected": []string{"Ship"}, "expected_answer_at": time.Now().UTC().Format(time.RFC3339Nano),
	}, "alice"); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"ASK_ANSWER_CHANGED"`) {
		t.Fatalf("replace open ask: status=%d body=%s", response.Code, response.Body.String())
	}
	resolved := apitest.CreateChangeableAsk(t, handler, issue.Key)
	if response := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/asks/"+resolved.ID+"/state", map[string]any{
		"state": "resolved", "reason": "No longer needed", "actor": apitest.SessionActor(),
	}); response.Code != http.StatusOK {
		t.Fatalf("resolve ask: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+resolved.ID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "selected": []string{"Ship"}, "expected_answer_at": time.Now().UTC().Format(time.RFC3339Nano),
	}, "alice"); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"ASK_RESOLVED"`) {
		t.Fatalf("replace resolved ask: status=%d body=%s", response.Code, response.Body.String())
	}

	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	approval := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, requested).Ask
	answered := apitest.AnswerAskForChange(t, handler, approval.ID, "alice", "Approve", nil)
	if answered.Answer == nil {
		t.Fatal("approval answer is missing")
	}
	approvalAt := apiform.Timestamp(answered.Answer.At)
	if response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+approval.ID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "selected": []string{"Approve"}, "text": "Approved again.", "expected_answer_at": approvalAt,
	}, "alice"); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"ASK_APPROVAL_REVIEW"`) {
		t.Fatalf("replace approval: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestAnswerAskHistoryIgnoresARestorationAndKeepsTheLaterChange(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Restored history", "decision", apitest.TransportAsk, "Which transport?")
	before := testserver.ReadBlockAsk(t, handler, askID)
	answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
		"state":              "answered",
		"selected":           []string{"REST"},
		"expected_edited_at": before.EditedAt,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer block ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if deleted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":          []map[string]string{{"op": "delete", "block": "decision"}},
		"precondition": map[string]string{"document": apitest.ReadDocumentPrecondition(t, handler, issue.PrimaryArtifactID).Token},
	}, "bob"); deleted.Code != http.StatusOK {
		t.Fatalf("delete answered block: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "history-after-delete")
	if _, err := database.Pool.Exec(context.Background(), `
		select by_hand.settle($1, 'resolved', null, jsonb_build_object(
		      'kind', 'retracted',
		      'reason', 'removed from the document in version 3',
		      'actor', jsonb_build_object('kind', 'system', 'id', 'document-settlement'),
		      'at', now()
		    ))
	`, askID); err != nil {
		t.Fatalf("seed legacy settlement retraction: %v", err)
	}
	if restored := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": apitest.TransportAsk}},
	}, "bob"); restored.Code != http.StatusOK {
		t.Fatalf("restore answered block: status=%d body=%s", restored.Code, restored.Body.String())
	}
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "history-after-restore")

	read := apitest.DecodeBody[displaymodel.AskV2](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID+"?include=thread", nil, "alice"))
	if answers := read.Thread.Answers; len(answers) != 1 || answers[0].User != "alice" || answers[0].Selected[0] != "REST" {
		t.Fatalf("restored answer history = %#v, want Alice's one answer", answers)
	}
	currentAt := apiform.Timestamp(read.Thread.Answers[0].At)
	changed := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
		"state":              "answered",
		"selected":           []string{"gRPC"},
		"expected_edited_at": read.EditedAt,
		"expected_answer_at": currentAt,
	}, "alice")
	if changed.Code != http.StatusOK {
		t.Fatalf("change restored answer: status=%d body=%s", changed.Code, changed.Body.String())
	}
	history := apitest.DecodeBody[displaymodel.AskV2](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID+"?include=thread", nil, "alice")).Thread
	if len(history.Answers) != 2 || history.Answers[0].Selected[0] != "REST" || history.Answers[1].Selected[0] != "gRPC" {
		t.Fatalf("changed restored history = %#v, want REST then gRPC", history.Answers)
	}
}

func TestAnswerAskChangeStillRequiresTheReviewedQuestionRevision(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Question revision", "A spec")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, map[string]any{
		"question": "Should we ship today?", "actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit ask: status=%d body=%s", edited.Code, edited.Body.String())
	}
	current := apitest.DecodeBody[model.Ask](t, edited)
	answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state": "answered", "selected": []string{"Ship"}, "expected_edited_at": current.EditedAt,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer edited ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	first := apitest.DecodeBody[model.Ask](t, answered)
	if first.Answer == nil {
		t.Fatal("answer is missing")
	}
	if stale := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state":              "answered",
		"selected":           []string{"Hold"},
		"expected_edited_at": nil,
		"expected_answer_at": apiform.Timestamp(first.Answer.At),
	}, "alice"); stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), `"code":"ASK_EDITED"`) {
		t.Fatalf("change with stale question revision: status=%d body=%s", stale.Code, stale.Body.String())
	}
}

func TestAnAnswersTimeIsItsEventsCreatedAtAndTheTimeItsRowStores(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "The time of an answer", "A spec")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	first := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Ship", nil)
	if first.Answer == nil {
		t.Fatal("first answer is missing")
	}
	firstAt := apiform.Timestamp(first.Answer.At)
	changed := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Hold", &firstAt)
	if changed.Answer == nil {
		t.Fatal("changed answer is missing")
	}

	rows, err := database.Pool.Query(t.Context(), `
		select created_at from events where type = 'ask.answered' and payload->>'id' = $1 order by id
	`, ask.ID)
	if err != nil {
		t.Fatalf("read the ask.answered events: %v", err)
	}
	created, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		t.Fatalf("read the ask.answered events' created_at: %v", err)
	}
	answers := []*model.AskAnswer{first.Answer, changed.Answer}
	if len(created) != len(answers) {
		t.Fatalf("ask.answered events = %d, want %d", len(created), len(answers))
	}
	for index, answer := range answers {
		if !answer.At.Equal(created[index]) {
			t.Errorf("answer %d answered at %s, and its ask.answered event's created_at is %s", index+1,
				answer.At.Format(time.RFC3339Nano), created[index].Format(time.RFC3339Nano))
		}
	}
	var stored time.Time
	if err := database.Pool.QueryRow(t.Context(), `select (answer->>'at')::timestamptz from asks where id = $1`, ask.ID).
		Scan(&stored); err != nil {
		t.Fatalf("read the stored answer's time: %v", err)
	}
	if !changed.Answer.At.Equal(stored) {
		t.Errorf("the change answered at %s, and the ask's row stores its answer at %s",
			changed.Answer.At.Format(time.RFC3339Nano), stored.Format(time.RFC3339Nano))
	}
}
