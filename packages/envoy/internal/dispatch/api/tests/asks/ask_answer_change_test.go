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

	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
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
	if deleted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "delete", "block": "decision"}},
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
	if restored := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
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

func TestWithdrawAnswerReopensTheAskAndRecordsOneEvent(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Withdraw an answer", "A spec.")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	answer := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Ship", nil).Answer
	path := "/api/v2/asks/" + ask.ID + "/state"
	body := map[string]any{"state": "open", "expected_answer_at": apiform.Timestamp(answer.At)}
	events := func() []answerEventRead {
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
		apitest.RequireTaken(t, "read issue events", read, http.StatusOK)
		return apitest.DecodeBody[[]answerEventRead](t, read)
	}
	before := len(events())
	for _, name := range []string{"withdraw", "repeat"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPut, path, body, "alice")
		apitest.RequireTaken(t, name, response, http.StatusOK)
		got := apitest.DecodeBody[displaymodel.AskWriteV2](t, response)
		if got.ID != ask.ID || got.State != "open" || got.Answer != nil {
			t.Fatalf("%s: ask %s is %s with answer %+v", name, got.ID, got.State, got.Answer)
		}
	}
	after := events()
	if len(after) != before+1 || after[before].Type != "ask.opened" {
		t.Fatalf("last events = %+v, want exactly one new ask.opened", after)
	}
	var payload model.AskOpenedEventPayload
	if err := json.Unmarshal(after[before].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.OpenedEventID == nil || ask.OpenedEventID == nil || *payload.OpenedEventID != *ask.OpenedEventID {
		t.Errorf("withdrawal opened_event_id = %v, want the ask's original opening %v", payload.OpenedEventID, ask.OpenedEventID)
	}
	if got := payload.WithdrawnAnswer; got == nil || !got.At.Equal(answer.At) || got.User != "alice" || len(got.Selected) != 1 || got.Selected[0] != "Ship" {
		t.Fatalf("withdrawn_answer = %+v, want %+v", got, answer)
	}
	other := apitest.DispatchRequest(t, handler, http.MethodPut, path, body, "bob")
	apitest.RequireRefused(t, other, http.StatusConflict, "ASK_ANSWER_CHANGED")
}

func TestWithdrawAnswerRetrySurvivesIssueCloseAndReopen(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Retry an answer withdrawal", "A spec.")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	answer := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Ship", nil).Answer
	path := "/api/v2/asks/" + ask.ID + "/state"
	body := map[string]any{"state": "open", "expected_answer_at": apiform.Timestamp(answer.At)}
	apitest.RequireTaken(t, "withdraw the answer", apitest.DispatchRequest(t, handler, http.MethodPut, path, body, "alice"), http.StatusOK)
	apitest.CloseIssue(t, handler, issue.Key)
	apitest.ChangeIssue(t, handler, issue.Key, map[string]string{"status": "todo"}, "alice")

	events := func() []answerEventRead {
		t.Helper()
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
		apitest.RequireTaken(t, "read issue events", read, http.StatusOK)
		return apitest.DecodeBody[[]answerEventRead](t, read)
	}
	before := events()
	stale := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{
		"state": "open", "expected_answer_at": answer.At.Add(time.Nanosecond).Format(time.RFC3339Nano),
	}, "alice")
	apitest.RequireRefused(t, stale, http.StatusConflict, "ASK_ANSWER_CHANGED")
	retry := apitest.DispatchRequest(t, handler, http.MethodPut, path, body, "alice")
	apitest.RequireTaken(t, "retry the withdrawal after restoring the ask", retry, http.StatusOK)
	got := apitest.DecodeBody[displaymodel.AskWriteV2](t, retry)
	if got.ID != ask.ID || got.State != "open" || got.Answer != nil {
		t.Errorf("the retry wrote ask %s in state %s with answer %+v, want the open ask without an answer", got.ID, got.State, got.Answer)
	}
	if after := events(); len(after) != len(before) {
		t.Errorf("the retry left %d issue events, want the existing %d", len(after), len(before))
	}
}

func TestWithdrawAnswerRefusesOtherAnswerersAndInvalidState(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Withdrawal refusals", "A spec.")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	original := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Ship", nil).Answer
	oldAt := apiform.Timestamp(original.At)
	current := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Hold", &oldAt).Answer
	currentAt := apiform.Timestamp(current.At)
	open := apitest.CreateChangeableAsk(t, handler, issue.Key)
	resolved := apitest.CreateChangeableAsk(t, handler, issue.Key)
	apitest.RequireTaken(t, "resolve the ask", apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/asks/"+resolved.ID+"/state", map[string]any{
		"state": "resolved", "reason": "No longer needed", "actor": apitest.SessionActor(),
	}), http.StatusOK)
	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	apitest.RequireTaken(t, "request approval", requested, http.StatusCreated)
	approval := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, requested).Ask
	for _, c := range []struct {
		name, ask, login, at, code string
		status                     int
	}{
		{"other answerer", ask.ID, "bob", currentAt, "NOT_ANSWERER", http.StatusForbidden},
		{"missing revision", ask.ID, "alice", "", "ASK_REVISION_REQUIRED", http.StatusBadRequest},
		{"stale revision", ask.ID, "alice", oldAt, "ASK_ANSWER_CHANGED", http.StatusConflict},
		{"already open", open.ID, "alice", currentAt, "ASK_ANSWER_CHANGED", http.StatusConflict},
		{"resolved", resolved.ID, "alice", currentAt, "ASK_RESOLVED", http.StatusConflict},
		{"open approval request", approval.ID, "alice", currentAt, "ASK_ANSWER_CHANGED", http.StatusConflict},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := map[string]any{"state": "open"}
			if c.at != "" {
				body["expected_answer_at"] = c.at
			}
			response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+c.ask+"/state", body, c.login)
			apitest.RequireRefused(t, response, c.status, c.code)
		})
	}
	apitest.CloseIssue(t, handler, issue.Key)
	response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state": "open", "expected_answer_at": currentAt,
	}, "alice")
	apitest.AssertRefusedOnClosedIssue(t, "withdraw the answer", response)
}

func TestWithdrawAnswerMarksHistoryAndLedgersAndReturnsTheAskToInbox(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	askID := f.Ask(t, apitest.AnswersSession, "Which database should we use?")
	first := f.Answer(t, askID, []string{"Postgres"}, "Use this.", nil).Answer
	answer := f.Answer(t, askID, []string{"SQLite"}, "My last answer.", &first.At).Answer
	path := "/api/v2/asks/" + askID + "/state"
	body := map[string]any{"state": "open", "expected_answer_at": apiform.Timestamp(answer.At)}
	apitest.RequireTaken(t, "withdraw the answer", apitest.DispatchRequest(t, f.Handler, http.MethodPut, path, body, "alice"), http.StatusOK)

	for _, path := range []string{"/api/v1/asks/" + askID, "/api/v2/asks/" + askID + "?include=thread", "/api/v2/issues/" + f.Issue + "/ask-threads?include=thread"} {
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, "alice")
		apitest.RequireTaken(t, path, response, http.StatusOK)
		var got []model.AskAnswer
		switch {
		case strings.HasPrefix(path, "/api/v1/"):
			got = apitest.DecodeBody[apitest.AnswerHistoryRead](t, response).Answers
		case strings.Contains(path, "/ask-threads"):
			rows := apitest.DecodeBody[struct {
				Items []displaymodel.AskV2 `json:"items"`
			}](t, response).Items
			if len(rows) == 1 && rows[0].Thread != nil {
				for _, item := range rows[0].Thread.Answers {
					got = append(got, item.AskAnswer)
				}
			}
		default:
			thread := apitest.DecodeBody[displaymodel.AskV2](t, response).Thread
			if thread != nil {
				for _, item := range thread.Answers {
					got = append(got, item.AskAnswer)
				}
			}
		}
		if len(got) != 2 || !got[0].At.Equal(first.At) || got[0].WithdrawnAt != nil ||
			!got[1].At.Equal(answer.At) || got[1].WithdrawnAt == nil {
			t.Errorf("%s: history = %+v, want only the second answer marked withdrawn", path, got)
		}
	}
	for _, path := range []string{"/api/v1/me/answers", "/api/v2/me/answers"} {
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, "alice")
		apitest.RequireTaken(t, path, response, http.StatusOK)
		got := apitest.DecodeBody[struct {
			Rows  []displaymodel.MyAnswerRow `json:"rows"`
			Items []displaymodel.MyAnswerRow `json:"items"`
		}](t, response)
		items := append(got.Rows, got.Items...)
		if len(items) != 2 || items[0].WithdrawnAt == nil || items[0].Current || items[1].WithdrawnAt != nil || items[1].Current {
			t.Errorf("%s: ledger = %+v, want the withdrawn answer ahead of its unmarked predecessor", path, items)
		}
	}
	f.PublishOutbox(t)
	session := f.List(t, apitest.AnswersSession, "")
	if len(session.Items) != 1 || session.Items[0].ID != askID || session.Items[0].WithdrawnAt == nil || session.Items[0].Text != "My last answer." {
		t.Errorf("session answers = %+v, want one withdrawn answer", session.Items)
	}
	for _, ask := range inboxAsks[model.Ask](t, f.Handler, "alice") {
		if ask.ID == askID && ask.State == "open" && ask.Answer == nil {
			return
		}
	}
	t.Errorf("ask %s was absent from the answerer's Inbox after withdrawal", askID)
}

func TestWithdrawAnswerReopensItsDocumentBlock(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Withdraw on a document", "decision", apitest.TransportAsk, "Which transport?")
	before := testserver.ReadBlockAsk(t, handler, askID)
	path := "/api/v2/asks/" + askID + "/state"
	answered := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{
		"state": "answered", "selected": []string{"REST"}, "expected_edited_at": before.EditedAt,
	}, "alice")
	apitest.RequireTaken(t, "answer the document ask", answered, http.StatusOK)
	if text := apitest.AgentText(t, handler, issue.PrimaryArtifactID); !strings.Contains(text, `#decision state="answered"`) || !strings.Contains(text, `selected=["REST"]`) {
		t.Fatalf("the answered document block does not name the selected answer:\n%s", text)
	}
	answer := apitest.DecodeBody[displaymodel.AskWriteV2](t, answered).Answer
	apitest.RequireTaken(t, "withdraw the document answer", apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{
		"state": "open", "expected_answer_at": apiform.Timestamp(answer.At),
	}, "alice"), http.StatusOK)
	if got := testserver.ReadBlockAsk(t, handler, askID); got.State != "open" || got.Answer != nil {
		t.Errorf("block ask = %+v, want open with no answer", got)
	}
	if text := apitest.AgentText(t, handler, issue.PrimaryArtifactID); !strings.Contains(text, `#decision state="open"`) || strings.Contains(text, `selected=`) || strings.Contains(text, `answered_at=`) {
		t.Errorf("the withdrawn document block does not show an open ask with no answer:\n%s", text)
	}
}

func TestWithdrawAnswerRefusesPersonPodAndApproveOnlyTokens(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	version := testserver.ApproveV2
	asks := testserver.OpenApproveOnlyAsks(t, rig, version)
	answered := rig.Serve(version.Answering(t, rig, rig.Person, asks.Question, []string{"Yes"}, ""))
	apitest.RequireTaken(t, "answer with person scope", answered, http.StatusOK)
	answer := apitest.DecodeBody[displaymodel.AskWriteV2](t, answered).Answer
	pod := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	pod.PersonPod = true
	rig.Broker.Says("a-person-pod-token", pod)
	project := apitest.LiveNamedToken(rig.Caller.Jkt)
	project.Projects = []string{version.Project}
	rig.Broker.Says("a-project-scoped-token", project)
	for _, token := range []struct{ value, code string }{
		{rig.ApproveOnly, "APPROVE_ONLY_TOKEN"},
		{"a-person-pod-token", "PERSON_POD_TOKEN"},
		{"a-project-scoped-token", "OAUTH_SCOPE_REQUIRED"},
	} {
		t.Run(token.code, func(t *testing.T) {
			response := rig.Send(t, token.value, http.MethodPut, "/api/v2/asks/"+asks.Question+"/state", map[string]any{
				"state": "open", "expected_answer_at": apiform.Timestamp(answer.At),
			})
			apitest.RequireRefused(t, response, http.StatusForbidden, token.code)
		})
	}
}
