//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func requireAskReadsEmptySelected(t *testing.T, handler http.Handler, issueKey, askID string) {
	t.Helper()

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID+"?include=thread", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read ask: status=%d body=%s", read.Code, read.Body.String())
	}
	var askRead struct {
		Answer json.RawMessage `json:"answer"`
		Thread struct {
			Answers []json.RawMessage `json:"answers"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &askRead); err != nil {
		t.Fatalf("decode ask read %s: %v", read.Body.String(), err)
	}
	apitest.RequireEmptySelected(t, "ask read answer", askRead.Answer)
	if len(askRead.Thread.Answers) != 1 {
		t.Fatalf("ask read answers = %s, want one", read.Body.String())
	}
	apitest.RequireEmptySelected(t, "ask read answer history", askRead.Thread.Answers[0])

	list := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issueKey+"/asks?include=thread", nil, "alice")
	if list.Code != http.StatusOK {
		t.Fatalf("list issue asks: status=%d body=%s", list.Code, list.Body.String())
	}
	rows := apitest.DecodeBody[core.PageForTest[struct {
		ID     string          `json:"id"`
		Answer json.RawMessage `json:"answer"`
		Thread struct {
			Answers []json.RawMessage `json:"answers"`
		} `json:"thread"`
	}]](t, list).Items
	if len(rows) != 1 || rows[0].ID != askID || len(rows[0].Thread.Answers) != 1 {
		t.Fatalf("issue ask list = %s, want the one ask with one thread answer", list.Body.String())
	}
	apitest.RequireEmptySelected(t, "issue ask list answer", rows[0].Answer)
	apitest.RequireEmptySelected(t, "issue ask list thread answer", rows[0].Thread.Answers[0])

	mine := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil, "alice")
	if mine.Code != http.StatusOK {
		t.Fatalf("list my answers: status=%d body=%s", mine.Code, mine.Body.String())
	}
	var answers struct {
		Rows []struct {
			Kind   string          `json:"kind"`
			AskID  string          `json:"ask_id"`
			Answer json.RawMessage `json:"answer"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(mine.Body.Bytes(), &answers); err != nil {
		t.Fatalf("decode my answers %s: %v", mine.Body.String(), err)
	}
	if len(answers.Rows) != 1 || answers.Rows[0].Kind != "answer" || answers.Rows[0].AskID != askID {
		t.Fatalf("my answers = %s, want the one answer", mine.Body.String())
	}
	apitest.RequireEmptySelected(t, "my answers row", answers.Rows[0].Answer)
}

func TestAskAnswerWithoutSelectedReadsAsEmptyList(t *testing.T) {
	t.Parallel()
	t.Run("answered with text only", func(t *testing.T) {
		handler := testserver.NewTestHandler(t)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Text-only answer", "A spec")
		askID := apitest.CreateSearchAsk(t, handler, issue.Key, "Which bell metal?", "Bronze", "Brass")
		apitest.AnswerSearchAsk(t, handler, askID, map[string]any{"text": "Neither: cast iron."})

		requireAskReadsEmptySelected(t, handler, issue.Key, askID)
	})

	t.Run("stored null", func(t *testing.T) {
		handler, database := testserver.NewTestHandlerWithStore(t)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Stored null answer", "A spec")
		askID := apitest.CreateSearchAsk(t, handler, issue.Key, "Which clapper wood?", "Oak", "Ash")
		apitest.AnswerSearchAsk(t, handler, askID, map[string]any{"text": "Neither: hornbeam."})

		ctx := context.Background()
		if _, err := database.Pool.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select from_kind, from_id, kind, to_kind, to_id, at, who, source_event, false
			from graph_tuples where from_kind = 'ask' and from_id = $1 and kind = 'selected'
		`, askID); err != nil {
			t.Fatalf("end the fact of what the answer selected: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			update events set payload = jsonb_set(payload, '{answer,selected}', 'null')
			where type = 'ask.answered' and payload->>'id' = $1
		`, askID); err != nil {
			t.Fatalf("store null selected on the ask.answered event: %v", err)
		}
		var heldNull, eventNull bool
		if err := database.Pool.QueryRow(ctx, `
			select
			  (select answer->'selected' = 'null'::jsonb from ask_answers where ask_id = $1::text::uuid),
			  (select bool_and(payload->'answer'->'selected' = 'null'::jsonb) from events
			   where type = 'ask.answered' and payload->>'id' = $1::text)
		`, askID).Scan(&heldNull, &eventNull); err != nil {
			t.Fatalf("check stored null selected: %v", err)
		}
		if !heldNull || !eventNull {
			t.Fatalf("stored selected null: graph=%v event=%v, want both", heldNull, eventNull)
		}

		requireAskReadsEmptySelected(t, handler, issue.Key, askID)
	})
}
