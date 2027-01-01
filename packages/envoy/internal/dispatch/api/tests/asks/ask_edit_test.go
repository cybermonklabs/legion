//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestEditOpenAskByAuthorPersistsUpdatedAskAndEditEvent(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edit ask", "A spec")
	ask := apitest.CreateEditableAsk(t, handler, issue.Key)

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, map[string]any{
		"question": "Which transport should we implement?",
		"options":  []map[string]string{{"label": "REST"}, {"label": "gRPC"}},
		"multiple": true,
		"urgency":  "high",
		"actor":    apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit ask: status=%d body=%s", edited.Code, edited.Body.String())
	}
	updated := apitest.DecodeBody[struct {
		ID       string `json:"id"`
		Question string `json:"question"`
		Options  []struct {
			Label string `json:"label"`
		} `json:"options"`
		Multiple      bool    `json:"multiple"`
		Urgency       string  `json:"urgency"`
		OpenedEventID int64   `json:"opened_event_id"`
		EditedAt      *string `json:"edited_at"`
	}](t, edited)
	if updated.ID != ask.ID || updated.Question != "Which transport should we implement?" || len(updated.Options) != 2 || updated.Options[0].Label != "REST" || updated.Options[1].Label != "gRPC" || !updated.Multiple || updated.Urgency != "high" || updated.OpenedEventID != ask.OpenedEventID || updated.EditedAt == nil {
		t.Fatalf("edited ask = %#v", updated)
	}

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+ask.ID, nil, "alice")
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"question":"Which transport should we implement?"`) || !strings.Contains(read.Body.String(), `"edited_at":"`) {
		t.Fatalf("read updated ask: status=%d body=%s", read.Code, read.Body.String())
	}
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/asks?state=open", nil, "alice")
	if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), `"question":"Which transport should we implement?"`) {
		t.Fatalf("list updated ask: status=%d body=%s", listed.Code, listed.Body.String())
	}
	inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?waiting_on=anyone&issue="+issue.Key, nil, "alice")
	if inbox.Code != http.StatusOK || !strings.Contains(inbox.Body.String(), `"question":"Which transport should we implement?"`) || !strings.Contains(inbox.Body.String(), `"edited_at":"`) {
		t.Fatalf("inbox updated ask: status=%d body=%s", inbox.Code, inbox.Body.String())
	}

	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("list events: status=%d body=%s", events.Code, events.Body.String())
	}
	rows := apitest.DecodeBody[[]struct {
		ID      int64  `json:"id"`
		Type    string `json:"type"`
		Payload struct {
			ID            string `json:"id"`
			Question      string `json:"question"`
			OpenedEventID int64  `json:"opened_event_id"`
			Previous      struct {
				Question string `json:"question"`
				Urgency  string `json:"urgency"`
			} `json:"previous"`
			EditedBy struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"edited_by"`
		} `json:"payload"`
	}](t, events)
	var editedEventID int64
	for _, row := range rows {
		if row.Type != "ask.edited" || row.Payload.ID != ask.ID {
			continue
		}
		editedEventID = row.ID
		if row.Payload.Question != "Which transport should we implement?" || row.Payload.OpenedEventID != ask.OpenedEventID || row.Payload.Previous.Question != "Which implementation?" || row.Payload.Previous.Urgency != "low" || row.Payload.EditedBy.Kind != "session" || row.Payload.EditedBy.ID != apitest.SessionActor()["id"] {
			t.Fatalf("ask.edited payload = %#v", row.Payload)
		}
	}
	if editedEventID == 0 {
		t.Fatalf("event log = %#v, want ask.edited", rows)
	}
	var persisted struct {
		Question string `json:"question"`
		Previous struct {
			Question string `json:"question"`
		} `json:"previous"`
	}
	var unpublished bool
	var rawPayload []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select payload, published_at is null from event_delivery where id = $1
	`, editedEventID).Scan(&rawPayload, &unpublished); err != nil {
		t.Fatalf("read persisted ask.edited event: %v", err)
	}
	if err := json.Unmarshal(rawPayload, &persisted); err != nil {
		t.Fatalf("decode persisted ask.edited payload: %v", err)
	}
	if persisted.Question != "Which transport should we implement?" || persisted.Previous.Question != "Which implementation?" || !unpublished {
		t.Fatalf("persisted ask.edited payload=%#v unpublished=%t", persisted, unpublished)
	}

	again := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, map[string]any{
		"question": "Which transport, REST or gRPC?", "actor": apitest.SessionActor(),
	})
	if again.Code != http.StatusOK {
		t.Fatalf("second edit: status=%d body=%s", again.Code, again.Body.String())
	}
	versions := apitest.DecodeBody[struct {
		Thread struct {
			Edits []struct {
				Previous struct {
					Question string `json:"question"`
					Options  []struct {
						Label string `json:"label"`
					} `json:"options"`
				} `json:"previous"`
				EditedBy struct {
					Kind string `json:"kind"`
				} `json:"edited_by"`
				At string `json:"at"`
			} `json:"edits"`
		} `json:"thread"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+ask.ID+"?include=thread", nil, "alice")).Thread
	if len(versions.Edits) != 2 || versions.Edits[0].Previous.Question != "Which implementation?" || len(versions.Edits[0].Previous.Options) != 2 || versions.Edits[1].Previous.Question != "Which transport should we implement?" || versions.Edits[1].Previous.Options[0].Label != "REST" || versions.Edits[0].EditedBy.Kind != "session" || versions.Edits[0].At == "" {
		t.Fatalf("ask edits = %#v, want both previous versions oldest first", versions.Edits)
	}
}

func TestOnlyTheNewestEditOfAnAskHasToBeReadable(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Damaged edit", "A spec")
	ask := apitest.CreateEditableAsk(t, handler, issue.Key)
	for _, words := range []string{"Which transport?", "Which transport first?"} {
		if edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, map[string]any{"question": words, "actor": apitest.SessionActor()}); edited.Code != http.StatusOK {
			t.Fatalf("edit the ask: status=%d body=%s", edited.Code, edited.Body.String())
		}
	}
	var event int64
	if err := database.Pool.QueryRow(t.Context(), `
		update events set payload = payload || '{"rewrite": "no record"}'
		where id = (select min(id) from events where type = 'ask.edited' and payload->>'id' = $1) returning id`, ask.ID).Scan(&event); err != nil {
		t.Fatalf("damage the older edit: %v", err)
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+ask.ID+"?include=thread", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the ask: status=%d body=%s", read.Code, read.Body.String())
	}
	if edits := apitest.DecodeBody[struct {
		Thread struct {
			Edits []json.RawMessage `json:"edits"`
		} `json:"thread"`
	}](t, read).Thread.Edits; len(edits) != 2 {
		t.Errorf("the ask shows %d edits, want 2", len(edits))
	}
	if lines := logged.String(); !strings.Contains(lines, "ask="+ask.ID) || !strings.Contains(lines, fmt.Sprintf("event_id=%d", event)) {
		t.Errorf("the log names neither the ask %s nor the event %d:\n%s", ask.ID, event, lines)
	}

	if _, err := database.Pool.Exec(t.Context(), `
		update events set payload = payload || '{"rewrite": "no record"}' where type = 'ask.edited' and payload->>'id' = $1`, ask.ID); err != nil {
		t.Fatalf("damage the newest edit: %v", err)
	}
	if failed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+ask.ID+"?include=thread", nil, "alice"); failed.Code != http.StatusInternalServerError {
		t.Errorf("read the ask whose newest edit is damaged: status=%d, want 500", failed.Code)
	}
	if lines := logged.String(); !strings.Contains(lines, "site=routes.(*Routes).GetV2:") {
		t.Errorf("the log does not name the route that failed:\n%s", lines)
	}
}

func TestEditAskRejectsAnsweredAsk(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answered ask", "A spec")
	ask := apitest.CreateEditableAsk(t, handler, issue.Key)
	answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{"state": "answered", "expected_edited_at": nil, "selected": []string{"HTTP"}}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer ask: status=%d body=%s", answered.Code, answered.Body.String())
	}

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, map[string]any{
		"question": "Should not update", "actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusConflict || !strings.Contains(edited.Body.String(), `"code":"ASK_NOT_OPEN"`) {
		t.Fatalf("edit answered ask: status=%d body=%s", edited.Code, edited.Body.String())
	}
}

func TestEditAskRejectsOtherAgentSession(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Agent ownership", "A spec")
	ask := apitest.CreateEditableAsk(t, handler, issue.Key)

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, map[string]any{
		"question": "Should not update",
		"actor":    map[string]any{"kind": "session", "id": "session-other"},
	})
	if edited.Code != http.StatusForbidden || !strings.Contains(edited.Body.String(), `"code":"NOT_AUTHOR"`) {
		t.Fatalf("edit by another session: status=%d body=%s", edited.Code, edited.Body.String())
	}
}

// TestAnAskEditByAnotherWriterIsNotAuthorBeforeAnythingElse: a session's reword of a block ask that
// another session wrote is 403 NOT_AUTHOR, decided before the reword writes the ask's `:::ask`
// block. The ask keeps its question, its document gains no version and its issue gains no event.
func TestAnAskEditByAnotherWriterIsNotAuthorBeforeAnythingElse(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond})
	issue, askID := apitest.SeedBlockAsk(t, handler, "Another writer's block ask", "decision", apitest.TransportAsk, "Which transport?")
	if author := testserver.ReadBlockAsk(t, handler, askID).Author; author.ID != apitest.SessionActor()["id"] {
		t.Fatalf("the block ask %s is credited to %#v, want the session that wrote it", askID, author)
	}
	apitest.AwaitNoSettlementOwed(t, database)
	versions := apitest.UploadedVersionCount(t, database, issue.PrimaryArtifactID)
	events := apitest.EventCount(t, database, issue.Key)

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"question": "Which transport does another session want?",
		"actor":    map[string]any{"kind": "session", "id": "session-other"},
	})
	if code, _ := testserver.RefusalOf(t, edited); edited.Code != http.StatusForbidden || code != "NOT_AUTHOR" {
		t.Fatalf("another session's reword of the block ask %s: status=%d body=%s, want 403 NOT_AUTHOR", askID, edited.Code, edited.Body.String())
	}
	apitest.AwaitNoSettlementOwed(t, database)
	if question := testserver.ReadBlockAsk(t, handler, askID).Question; question != "Which transport?" {
		t.Errorf("the refused reword left the question %q, want %q", question, "Which transport?")
	}
	if got := apitest.UploadedVersionCount(t, database, issue.PrimaryArtifactID); got != versions {
		t.Errorf("the refused reword left %s's spec with %d versions, want the %d it held", issue.Key, got, versions)
	}
	if got := apitest.EventCount(t, database, issue.Key); got != events {
		t.Errorf("the refused reword left %s with %d events, want the %d it held", issue.Key, got, events)
	}
}

func TestEditAskAllowsHumanEditor(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Human ask edit", "A spec")
	ask := apitest.CreateEditableAsk(t, handler, issue.Key)

	edited := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, map[string]any{
		"question": "A human correction",
	}, "alice")
	if edited.Code != http.StatusOK || !strings.Contains(edited.Body.String(), `"question":"A human correction"`) {
		t.Fatalf("human edit: status=%d body=%s", edited.Code, edited.Body.String())
	}
}

func TestEditAskRejectsEmptyPatch(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Empty ask edit", "A spec")
	ask := apitest.CreateEditableAsk(t, handler, issue.Key)

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, map[string]any{"actor": apitest.SessionActor()})
	if edited.Code != http.StatusBadRequest || !strings.Contains(edited.Body.String(), `"code":"INVALID_ASK"`) {
		t.Fatalf("empty edit: status=%d body=%s", edited.Code, edited.Body.String())
	}
}

func TestEditAskValidatesChangedFields(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Validate ask edit", "A spec")
	ask := apitest.CreateEditableAsk(t, handler, issue.Key)

	for _, input := range []map[string]any{
		{"urgency": "immediate", "actor": apitest.SessionActor()},
		{"options": []map[string]string{{"label": ""}}, "actor": apitest.SessionActor()},
	} {
		response := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, input)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_ASK"`) {
			t.Fatalf("invalid edit input %#v: status=%d body=%s", input, response.Code, response.Body.String())
		}
	}
}
func TestEditAskRejectsMalformedID(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/not-a-uuid", map[string]string{
		"question": "A corrected question",
	}, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"ASK_ID_INPUT"`) {
		t.Fatalf("malformed ask id: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestAnswerAskRejectsAQuestionEditedAfterTheHumanReadIt(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Revision check", "A spec")
	ask := apitest.CreateEditableAsk(t, handler, issue.Key)

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, map[string]any{
		"question": "Choose the verified release plan", "actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit ask: status=%d body=%s", edited.Code, edited.Body.String())
	}
	current := apitest.DecodeBody[apitest.EditableAsk](t, edited)
	if current.EditedAt == nil {
		t.Fatalf("edited ask missing edited_at: %s", edited.Body.String())
	}

	staleAnswer := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state":              "answered",
		"selected":           []string{"HTTP"},
		"expected_edited_at": ask.EditedAt,
	}, "alice")
	if staleAnswer.Code != http.StatusConflict || !strings.Contains(staleAnswer.Body.String(), `"code":"ASK_EDITED"`) {
		t.Fatalf("stale answer: status=%d body=%s", staleAnswer.Code, staleAnswer.Body.String())
	}

	freshAnswer := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state":              "answered",
		"selected":           []string{"HTTP"},
		"expected_edited_at": current.EditedAt,
	}, "alice")
	if freshAnswer.Code != http.StatusOK {
		t.Fatalf("answer current question: status=%d body=%s", freshAnswer.Code, freshAnswer.Body.String())
	}
}
