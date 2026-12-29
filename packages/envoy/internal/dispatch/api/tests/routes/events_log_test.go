//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestEventLogPagesEveryEventAcrossOwnersInIDOrder(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Logged issue", "A spec")
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which path?",
		"actor":    apitest.SessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", response.Code, response.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, response)
	document := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	owners := func(rows []apitest.EventLogRow) (sawProject, sawIssue, sawDocument bool) {
		for _, row := range rows {
			switch {
			case row.Type == "project.created" && row.IssueKey == nil && row.ArtifactID == nil && row.Project == "CORE":
				sawProject = true
			case row.IssueKey != nil && *row.IssueKey == issue.Key:
				sawIssue = true
			case row.Type == "artifact.created" && row.IssueKey == nil && row.ArtifactID != nil && *row.ArtifactID == document.ID:
				sawDocument = true
			}
		}
		return sawProject, sawIssue, sawDocument
	}
	rows, logged := apitest.ReadEventLogBehindHorizon(t, handler, database, "the event log, with the project's, the issue's and the document's events", func(rows []apitest.EventLogRow) bool {
		sawProject, sawIssue, sawDocument := owners(rows)
		return sawProject && sawIssue && sawDocument
	})
	for index, row := range rows {
		if index > 0 && row.ID <= rows[index-1].ID {
			t.Fatalf("event %d has id %d after id %d; want ascending ids", index, row.ID, rows[index-1].ID)
		}
		var fields struct {
			QuestionDocument    json.RawMessage `json:"question_document"`
			AskQuestionDocument json.RawMessage `json:"ask_question_document"`
		}
		if err := json.Unmarshal(logged[row.ID], &fields); err != nil {
			t.Fatalf("decode logged event %d: %v", row.ID, err)
		}
		if len(fields.QuestionDocument) != 0 || len(fields.AskQuestionDocument) != 0 {
			t.Fatalf("global event %d carries reader-specific fields: %s", row.ID, logged[row.ID])
		}
	}

	askDocument, err := json.Marshal(issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("encode the spec's id: %v", err)
	}
	sawAsk := false
	for _, owner := range []string{"/api/v1/issues/" + issue.Key + "/events", "/api/v1/artifacts/" + document.ID + "/events"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, owner, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", owner, response.Code, response.Body.String())
		}
		listed := apitest.DecodeBody[[]json.RawMessage](t, response)
		if len(listed) == 0 {
			t.Fatalf("GET %s listed no events", owner)
		}
		for _, event := range listed {
			var row struct {
				apitest.EventLogRow
				Payload struct {
					ID json.RawMessage `json:"id"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(event, &row); err != nil {
				t.Fatalf("decode %s event %s: %v", owner, event, err)
			}
			got, ok := logged[row.ID]
			if !ok {
				t.Fatalf("event %d is %s on %s and not in the event log", row.ID, event, owner)
			}
			readerOnly := ""
			if row.Type == "ask.opened" && string(row.Payload.ID) == `"`+ask.ID+`"` {
				readerOnly, sawAsk = `,"question_document":`+string(askDocument), true
			}
			if want := strings.TrimSuffix(string(got), "}") + readerOnly + "}"; string(event) != want {
				t.Fatalf("event %d is %s on %s, want %s: the event log's %s with the members its reader alone is answered", row.ID, event, owner, want, got)
			}
		}
	}
	if !sawAsk {
		t.Fatalf("GET /api/v1/issues/%s/events listed no ask.opened event of ask %s", issue.Key, ask.ID)
	}
}

func TestEventLogPagesByAfterWithoutGapOrRepeat(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Paged issue", "A spec")
	for index := range 3 {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": fmt.Sprintf("comment %d", index),
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create comment: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	testserver.CreateProjectDocument(t, handler, "CORE", "Paged notes", "# Paged notes\n")

	whole, _ := apitest.ReadEventLogBehindHorizon(t, handler, database, "the event log, at least 5 events to page", func(rows []apitest.EventLogRow) bool {
		return len(rows) >= 5
	})
	var paged []apitest.EventLogRow
	after := int64(0)
	for {
		page, _ := apitest.ReadEventLogPage(t, handler, fmt.Sprintf("?after=%d&limit=2", after))
		paged = append(paged, page...)
		if len(page) < 2 {
			break
		}
		after = page[len(page)-1].ID
	}
	if len(paged) != len(whole) {
		t.Fatalf("paged %d events, one page holds %d", len(paged), len(whole))
	}
	for index := range whole {
		if paged[index].ID != whole[index].ID {
			t.Fatalf("paged event %d has id %d; one page has %d there", index, paged[index].ID, whole[index].ID)
		}
	}

	from := whole[1].ID
	rest, _ := apitest.ReadEventLogPage(t, handler, fmt.Sprintf("?after=%d", from))
	if len(rest) != len(whole)-2 || rest[0].ID != whole[2].ID {
		t.Fatalf("after=%d answered %+v; want the events after it, starting at id %d", from, rest, whole[2].ID)
	}
}

func TestEventLogRefusesAnInvalidQuery(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	for _, query := range []string{"?after=-1", "?after=x", "?limit=0", "?limit=1001", "?limit=x"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log"+query, nil, "alice")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("GET /api/v1/events/log%s: status=%d body=%s; want 400", query, response.Code, response.Body.String())
		}
		if code := apitest.DecodeBody[map[string]any](t, response)["code"]; code != "INVALID_QUERY" {
			t.Fatalf("GET /api/v1/events/log%s: code=%v; want INVALID_QUERY", query, code)
		}
	}
}

func TestEventLogRefusesAnUnauthenticatedCallerAsTheLiveSocketDoes(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	socket := apitest.DispatchRequest(t, handler, http.MethodGet, "/ws/live", nil, "")
	log := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil, "")
	if socket.Code != http.StatusUnauthorized || log.Code != socket.Code || log.Body.String() != socket.Body.String() {
		t.Fatalf("anonymous event log: %d %s; the live socket answers %d %s", log.Code, log.Body.String(), socket.Code, socket.Body.String())
	}
	if response := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil); response.Code != http.StatusOK {
		t.Fatalf("bearer event log: status=%d body=%s", response.Code, response.Body.String())
	}
}
