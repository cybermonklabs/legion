//go:build testhooks

package search_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func rawAnswer(t *testing.T, ask map[string]json.RawMessage) model.AskAnswer {
	t.Helper()
	raw, ok := ask["answer"]
	if !ok {
		t.Fatalf("ask %v carries no answer", ask)
	}
	var answer model.AskAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("decode answer %s: %v", raw, err)
	}
	return answer
}

func rawResolution(t *testing.T, ask map[string]json.RawMessage) model.AskResolution {
	t.Helper()
	raw, ok := ask["resolution"]
	if !ok {
		t.Fatalf("ask %v carries no resolution", ask)
	}
	var resolution model.AskResolution
	if err := json.Unmarshal(raw, &resolution); err != nil {
		t.Fatalf("decode resolution %s: %v", raw, err)
	}
	return resolution
}

// If this test fails because it is brittle, delete it.
func TestSearchAskHitsCarryTheirAnswerState(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Orrery restoration", "Gear notes.")

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The orrery needs oiling.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := apitest.DecodeBody[model.Comment](t, comment).ID

	changed := apitest.CreateSearchAsk(t, handler, issue.Key, "Which orrery gear metal?", "Brass", "Copper")
	first := apitest.AnswerSearchAsk(t, handler, changed, map[string]any{
		"selected": []string{"Brass"}, "text": "Brass resists wear.",
	})
	apitest.AnswerSearchAsk(t, handler, changed, map[string]any{
		"text": "Neither metal: use steel.", "expected_answer_at": core.TimestampValueForTest(first.At),
	})
	history := apitest.DecodeBody[apitest.AnswerHistoryRead](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+changed, nil, "alice"))
	if len(history.Answers) != 2 {
		t.Fatalf("changed ask history = %#v, want two answers", history.Answers)
	}
	latest := history.Answers[len(history.Answers)-1]

	optionOnly := apitest.CreateSearchAsk(t, handler, issue.Key, "Gild the orrery moons?", "Gold", "Leave bare")
	apitest.AnswerSearchAsk(t, handler, optionOnly, map[string]any{"selected": []string{"Gold"}})

	resolved := apitest.CreateSearchAsk(t, handler, issue.Key, "Repaint the orrery base?", "Yes", "No")
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+resolved+"/resolve", map[string]any{
		"kind": "resolved", "reason": "The base stays original.",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("resolve ask: status=%d body=%s", response.Code, response.Body.String())
	}

	legacy := apitest.CreateSearchAsk(t, handler, issue.Key, "Plate the orrery arms?", "Silver", "Nickel")
	legacyAnswer := apitest.AnswerSearchAsk(t, handler, legacy, map[string]any{
		"selected": []string{"Silver"}, "text": "Silver, thinly.",
	})
	retraction := model.AskResolution{
		Kind: "retracted", Reason: "removed from the document in version 3",
		Actor: model.Actor{Kind: "system", ID: "document-settlement"}, At: time.Now().UTC(),
	}
	retracted := asks.Recorded(asks.StateResolved, nil, &retraction)
	retracted.Who, retracted.At, retracted.Event = retraction.Actor, retraction.At, graphstore.NoEvent
	apitest.SettleAskAsTheCatchUp(t, database, legacy, retracted)

	open := apitest.CreateSearchAsk(t, handler, issue.Key, "Wind the orrery weekly?", "Yes", "No")

	results := apitest.RawSearchResults(t, apitest.SearchRequest(t, handler, "q=orrery&limit=50"))

	t.Run("changed answer", func(t *testing.T) {
		hit := apitest.RawSearchHit(t, results, "ask", changed)
		ask := apitest.RawHitAsk(t, hit)
		if state := apitest.RawString(t, ask["state"]); state != "answered" {
			t.Fatalf("state = %q, want answered", state)
		}
		answer := rawAnswer(t, ask)
		if answer.User != "alice" || !answer.At.Equal(latest.At) || answer.Text == nil || *answer.Text != "Neither metal: use steel." {
			t.Fatalf("answer = %#v, want alice's latest answer %#v", answer, latest)
		}
		if !strings.Contains(string(ask["answer"]), `"selected":[]`) {
			t.Fatalf("answer = %s, want an empty selected list, never null", ask["answer"])
		}
		if snippet := apitest.RawString(t, hit["snippet"]); strings.Contains(snippet, "label") {
			t.Fatalf("snippet = %q, want the options' labels without their JSON keys", snippet)
		}
	})

	t.Run("option answer", func(t *testing.T) {
		ask := apitest.RawHitAsk(t, apitest.RawSearchHit(t, results, "ask", optionOnly))
		if state := apitest.RawString(t, ask["state"]); state != "answered" {
			t.Fatalf("state = %q, want answered", state)
		}
		answer := rawAnswer(t, ask)
		if !slices.Equal(answer.Selected, []string{"Gold"}) || answer.Text != nil {
			t.Fatalf("answer = %#v, want Gold selected and no text", answer)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(ask["answer"], &fields); err != nil {
			t.Fatalf("decode answer fields: %v", err)
		}
		if text, ok := fields["text"]; !ok || string(text) != "null" {
			t.Fatalf("answer = %s, want text null", ask["answer"])
		}
	})

	t.Run("resolved", func(t *testing.T) {
		ask := apitest.RawHitAsk(t, apitest.RawSearchHit(t, results, "ask", resolved))
		if state := apitest.RawString(t, ask["state"]); state != "resolved" {
			t.Fatalf("state = %q, want resolved", state)
		}
		resolution := rawResolution(t, ask)
		if resolution.Kind != "resolved" || resolution.Reason != "The base stays original." ||
			resolution.Actor.Kind != "user" || resolution.Actor.ID != "alice" || resolution.At.IsZero() {
			t.Fatalf("resolution = %#v, want alice's resolved reason", resolution)
		}
		if _, ok := ask["answer"]; ok {
			t.Fatalf("ask = %v, want no answer for an ask nobody answered", ask)
		}
	})

	t.Run("legacy retraction", func(t *testing.T) {
		ask := apitest.RawHitAsk(t, apitest.RawSearchHit(t, results, "ask", legacy))
		if state := apitest.RawString(t, ask["state"]); state != "resolved" {
			t.Fatalf("state = %q, want resolved", state)
		}
		resolution := rawResolution(t, ask)
		if resolution.Kind != "retracted" || resolution.Reason != "removed from the document in version 3" ||
			resolution.Actor.Kind != "system" || resolution.Actor.ID != "document-settlement" {
			t.Fatalf("resolution = %#v, want the settlement retraction", resolution)
		}
		answer := rawAnswer(t, ask)
		if answer.User != legacyAnswer.User || !answer.At.Equal(legacyAnswer.At) || !slices.Equal(answer.Selected, legacyAnswer.Selected) ||
			answer.Text == nil || legacyAnswer.Text == nil || *answer.Text != *legacyAnswer.Text {
			t.Fatalf("answer = %#v, want the answer alice gave %#v", answer, legacyAnswer)
		}
	})

	t.Run("open", func(t *testing.T) {
		ask := apitest.RawHitAsk(t, apitest.RawSearchHit(t, results, "ask", open))
		if state := apitest.RawString(t, ask["state"]); state != "open" {
			t.Fatalf("state = %q, want open", state)
		}
		if _, ok := ask["answer"]; ok {
			t.Fatalf("ask = %v, want no answer", ask)
		}
		if _, ok := ask["resolution"]; ok {
			t.Fatalf("ask = %v, want no resolution", ask)
		}
	})

	t.Run("other kinds", func(t *testing.T) {
		for _, hit := range []map[string]json.RawMessage{
			apitest.RawSearchHit(t, results, "issue", issue.Key),
			apitest.RawSearchHit(t, results, "comment", commentID),
		} {
			if raw, ok := hit["ask"]; ok {
				t.Fatalf("hit %v carries ask %s, want no ask key", hit, raw)
			}
		}
	})
}
