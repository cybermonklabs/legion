//go:build testhooks

package issues_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	chosenBrass   = "The **brass** sextant"
	chosenCopper  = "The `copper` astrolabe"
	chosenBronze  = "The *bronze* quadrant"
	renamedBronze = "The ~~bronze~~ iron quadrant"
)

func chosenLabelAsk(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CHSN", "Navigation instruments", "# Spec\n\nThe plan.\n")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which navigation instrument takes the altitude?",
		"multiple": true,
		"options": []map[string]string{
			{"label": chosenBrass}, {"label": chosenCopper}, {"label": chosenBronze},
		},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
	}
	askID := apitest.DecodeBody[model.Ask](t, created).ID
	first := apitest.AnswerSearchAsk(t, handler, askID, map[string]any{"selected": []string{chosenBronze}})
	apitest.AnswerSearchAsk(t, handler, askID, map[string]any{
		"selected":           []string{chosenBrass, chosenCopper},
		"text":               "Both, **checked** against each other.",
		"expected_answer_at": apiform.Timestamp(first.At),
	})
	if _, err := database.Pool.Exec(context.Background(),
		`update asks set options = jsonb_set(options, '{2,label}', to_jsonb($2::text)) where id = $1`,
		askID, renamedBronze,
	); err != nil {
		t.Fatalf("rename the bronze option: %v", err)
	}
	return handler, issue.Key, askID
}

func TestEveryReadOfAnAnswerCarriesTheTreeOfEachLabelItChose(t *testing.T) {
	t.Parallel()
	handler, issueKey, askID := chosenLabelAsk(t)
	node, _ := testserver.ReadOpenAPITree(t)
	document, _ := node.(map[string]any)

	for _, test := range []struct{ name, pattern, target, answer string }{
		{"the caller's answer history, the current answer", "/api/v1/me/answers", "/api/v1/me/answers",
			"rows.0.answer"},
		{"the caller's answer history, an answer that chose a renamed option", "/api/v1/me/answers",
			"/api/v1/me/answers", "rows.1.answer"},
		{"one ask's earlier answer", "/api/v1/asks/{id}", "/api/v1/asks/" + askID, "answers.0"},
		{"one ask's current answer in its thread", "/api/v1/asks/{id}", "/api/v1/asks/" + askID, "answers.1"},
		{"one ask's own answer", "/api/v1/asks/{id}", "/api/v1/asks/" + askID, "ask.answer"},
		{"the issue's ask list", "/api/v1/issues/{key}/asks", "/api/v1/issues/" + issueKey + "/asks",
			"0.answer"},
	} {
		t.Run(test.name, func(t *testing.T) {
			requireChosenLabelTrees(t, handler, test.target, test.answer)
			apitest.RequireTreeInAnswerSchema(t, document, test.pattern, test.answer+".selected_trees.0")
		})
	}

	t.Run("a search hit's ask", func(t *testing.T) {
		target := "/api/v1/search?q=" + "altitude&limit=50"
		hits := apitest.RawSearchResults(t, apitest.TreesRequest(t, handler, target, false))
		at := -1
		for index, hit := range hits {
			if apitest.RawString(t, hit["kind"]) == "ask" && apitest.RawString(t, hit["id"]) == askID {
				at = index
			}
		}
		if at < 0 {
			t.Fatalf("GET %s answered no hit of ask %s: %v", target, askID, hits)
		}
		requireChosenLabelTrees(t, handler, target, "results."+strconv.Itoa(at)+".ask.answer")
		apitest.RequireTreeInAnswerSchema(t, document, "/api/v1/search", "results.0.ask.answer.selected_trees.0")
	})
}

func requireChosenLabelTrees(t *testing.T, handler http.Handler, target, answerPath string) {
	t.Helper()
	raw, held := apitest.ValueAt(t, apitest.TreesRequest(t, handler, target, false), answerPath+".selected")
	if !held {
		t.Fatalf("GET %s carries no %s.selected", target, answerPath)
	}
	var labels []string
	if err := json.Unmarshal(raw, &labels); err != nil || len(labels) == 0 {
		t.Fatalf("GET %s: %s.selected is %s, want the labels the answer chose", target, answerPath, raw)
	}
	for index := range labels {
		at := strconv.Itoa(index)
		apitest.RequireDisplayTree(t, handler, target, answerPath+".selected."+at, answerPath+".selected_trees."+at)
	}
	trees, _ := apitest.ValueAt(t, apitest.TreesRequest(t, handler, target, true), answerPath+".selected_trees")
	var list []json.RawMessage
	if err := json.Unmarshal(trees, &list); err != nil || len(list) != len(labels) {
		t.Errorf("GET %s: %s.selected_trees is %s, want one tree for each of %q", target, answerPath, trees, labels)
	}
}

func TestAReplacedAnswersEventCarriesTheTreeOfEachLabelItChose(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CHEV", "Navigation instruments", "# Spec\n\nThe plan.\n")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which navigation instrument takes the altitude?",
		"multiple": true,
		"options":  []map[string]string{{"label": chosenBrass}, {"label": chosenCopper}, {"label": chosenBronze}},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
	}
	askID := apitest.DecodeBody[model.Ask](t, created).ID
	first := apitest.AnswerSearchAsk(t, handler, askID, map[string]any{"selected": []string{chosenBronze, chosenCopper}})
	apitest.AnswerSearchAsk(t, handler, askID, map[string]any{
		"selected": []string{chosenBrass}, "expected_answer_at": apiform.Timestamp(first.At),
	})
	if _, err := database.Pool.Exec(context.Background(),
		`update asks set options = jsonb_set(options, '{2,label}', to_jsonb($2::text)) where id = $1`,
		askID, renamedBronze,
	); err != nil {
		t.Fatalf("rename the bronze option: %v", err)
	}
	want := map[string]json.RawMessage{
		"payload.answer.selected.0":          pmdoc.DisplayJSONWithout(chosenBrass, pmdoc.DisplayLatest, nil),
		"payload.previous_answer.selected.0": pmdoc.DisplayJSONWithout(chosenBronze, pmdoc.DisplayLatest, nil),
		"payload.previous_answer.selected.1": pmdoc.DisplayJSONWithout(chosenCopper, pmdoc.DisplayLatest, nil),
	}

	target := "/api/v1/issues/" + issue.Key + "/events"
	if bare := apitest.TreesRequest(t, handler, target, false); strings.Contains(bare.Body.String(), `"trees"`) {
		t.Errorf("GET %s without the header carries trees: %s", target, bare.Body.String())
	}
	var events []model.Event
	if err := json.Unmarshal(apitest.TreesRequest(t, handler, target, true).Body.Bytes(), &events); err != nil {
		t.Fatalf("decode the event log: %v", err)
	}
	replaced := 0
	for _, event := range events {
		var payload struct {
			PreviousAnswer *model.AskAnswer `json:"previous_answer"`
		}
		if event.Type != "ask.answered" || json.Unmarshal(core.EventPayloadJSONForTest(event), &payload) != nil ||
			payload.PreviousAnswer == nil {
			continue
		}
		replaced++
		requireChosenLabelEventTrees(t, "the event log", event.Trees, want)
		live := event
		live.Trees = nil
		requireChosenLabelEventTrees(t, "a live frame", core.EventDisplayTreesForTest(live), want)
	}
	if replaced != 1 {
		t.Fatalf("the event log carried %d ask.answered events that replaced an answer, want 1", replaced)
	}
}

func requireChosenLabelEventTrees(t *testing.T, what string, trees, want map[string]json.RawMessage) {
	t.Helper()
	for path, tree := range want {
		if !bytes.Equal(trees[path], tree) {
			t.Errorf("%s: trees[%s] = %s, want %s", what, path, trees[path], tree)
		}
	}
	for path := range trees {
		if _, wanted := want[path]; !wanted && strings.Contains(path, ".selected.") {
			t.Errorf("%s: trees[%s] is the tree of a label no draw reads from the payload", what, path)
		}
	}
}

const withdrawnAnswerText = "Use both to **verify** the reading."

func answeredAskWithChosenLabels(t *testing.T, project string) (http.Handler, string, string, model.AskAnswer) {
	t.Helper()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, project, "Navigation instruments", "# Spec\n\nThe plan.\n")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"actor":    apitest.SessionActor(),
		"question": "Which navigation instruments take the altitude?",
		"asked_of": "alice",
		"under":    "dispatch://" + issue.Key,
		"multiple": true,
		"options":  []map[string]string{{"label": chosenBrass}, {"label": chosenCopper}, {"label": chosenBronze}},
	})
	apitest.RequireTaken(t, "create the placed ask", created, http.StatusCreated)
	askID := apitest.DecodeBody[model.Ask](t, created).ID
	answer := apitest.AnswerSearchAsk(t, handler, askID, map[string]any{
		"selected": []string{chosenBrass, chosenCopper},
		"text":     withdrawnAnswerText,
	})
	return handler, issue.Key, askID, answer
}

func withdrawChosenLabelAnswer(t *testing.T, handler http.Handler, askID string, answer model.AskAnswer) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
		"state":              "open",
		"expected_answer_at": apiform.Timestamp(answer.At),
	}, "alice")
	apitest.RequireTaken(t, "take back the answer", response, http.StatusOK)
}

func chosenLabelWithdrawalEvent(t *testing.T, handler http.Handler, target, askID string, trees bool) model.Event {
	t.Helper()
	events := apitest.DecodeBody[[]model.Event](t, apitest.TreesRequest(t, handler, target, trees))
	var withdrawals []model.Event
	for _, event := range events {
		if event.Type != "ask.opened" {
			continue
		}
		var payload model.AskOpenedEventPayload
		if err := json.Unmarshal(core.EventPayloadJSONForTest(event), &payload); err != nil {
			t.Fatalf("decode ask.opened event %d: %v", event.ID, err)
		}
		if payload.ID == askID && payload.WithdrawnAnswer != nil {
			withdrawals = append(withdrawals, event)
		}
	}
	if len(withdrawals) != 1 {
		t.Fatalf("GET %s carries %d ask.opened events with withdrawn_answer for ask %s, want 1", target, len(withdrawals), askID)
	}
	return withdrawals[0]
}

func TestAWithdrawnAnswersEventCarriesItsDisplayTrees(t *testing.T) {
	t.Parallel()
	handler, issueKey, askID, answer := answeredAskWithChosenLabels(t, "CHWD")
	withdrawChosenLabelAnswer(t, handler, askID, answer)

	target := "/api/v1/issues/" + issueKey + "/events"
	if bare := apitest.TreesRequest(t, handler, target, false); strings.Contains(bare.Body.String(), `"trees"`) {
		t.Errorf("GET %s without the header carries trees: %s", target, bare.Body.String())
	}
	event := chosenLabelWithdrawalEvent(t, handler, target, askID, true)
	requireChosenLabelEventTrees(t, "the withdrawal event", event.Trees, map[string]json.RawMessage{
		"payload.withdrawn_answer.text":       pmdoc.DisplayJSONWithout(withdrawnAnswerText, pmdoc.DisplayLatest, nil),
		"payload.withdrawn_answer.selected.0": pmdoc.DisplayJSONWithout(chosenBrass, pmdoc.DisplayLatest, nil),
		"payload.withdrawn_answer.selected.1": pmdoc.DisplayJSONWithout(chosenCopper, pmdoc.DisplayLatest, nil),
	})
}

func TestConversationCarriesTheAnswerThatWasWithdrawn(t *testing.T) {
	t.Parallel()
	handler, issueKey, askID, answer := answeredAskWithChosenLabels(t, "CHCV")
	target := "/api/v2/issues/" + issueKey + "/tree?view=conversation"
	type askNode struct {
		ID              string          `json:"id"`
		Kind            string          `json:"kind"`
		Answer          json.RawMessage `json:"answer"`
		WithdrawnAnswer json.RawMessage `json:"withdrawn_answer"`
	}
	readAsk := func() (askNode, string) {
		t.Helper()
		page := apitest.DecodeBody[struct {
			Nodes []askNode `json:"nodes"`
		}](t, apitest.TreesRequest(t, handler, target, true))
		for index, node := range page.Nodes {
			if node.Kind == "ask" && node.ID == askID {
				return node, "nodes." + strconv.Itoa(index)
			}
		}
		t.Fatalf("GET %s carries no node for ask %s", target, askID)
		return askNode{}, ""
	}

	before, _ := readAsk()
	if before.Answer == nil || bytes.Equal(before.Answer, []byte("null")) || before.WithdrawnAnswer != nil {
		t.Fatalf("before take-back, ask %s has answer %s and withdrawn_answer %s, want only answer", askID, before.Answer, before.WithdrawnAnswer)
	}
	withdrawChosenLabelAnswer(t, handler, askID, answer)
	after, path := readAsk()
	if after.Answer != nil {
		t.Errorf("after take-back, ask %s still carries answer %s", askID, after.Answer)
	}
	if after.WithdrawnAnswer == nil || bytes.Equal(after.WithdrawnAnswer, []byte("null")) {
		t.Fatalf("after take-back, ask %s carries no withdrawn_answer", askID)
	}
	var withdrawn struct {
		By          model.Actor `json:"by"`
		At          time.Time   `json:"at"`
		Selected    []string    `json:"selected"`
		Text        *string     `json:"text"`
		WithdrawnAt time.Time   `json:"withdrawn_at"`
	}
	if err := json.Unmarshal(after.WithdrawnAnswer, &withdrawn); err != nil {
		t.Fatalf("decode withdrawn_answer for ask %s: %v", askID, err)
	}
	if withdrawn.By.Kind != "user" || withdrawn.By.ID != "alice" || !withdrawn.At.Equal(answer.At) {
		t.Errorf("withdrawn_answer.by = %+v and at = %v, want user alice at %v", withdrawn.By, withdrawn.At, answer.At)
	}
	if want := []string{chosenBrass, chosenCopper}; !slices.Equal(withdrawn.Selected, want) {
		t.Errorf("withdrawn_answer.selected = %q, want %q", withdrawn.Selected, want)
	}
	if withdrawn.Text == nil || *withdrawn.Text != withdrawnAnswerText {
		t.Errorf("withdrawn_answer = %s, want text %q", after.WithdrawnAnswer, withdrawnAnswerText)
	}
	event := chosenLabelWithdrawalEvent(t, handler, "/api/v1/issues/"+issueKey+"/events", askID, false)
	if !withdrawn.WithdrawnAt.Equal(event.CreatedAt) {
		t.Errorf("withdrawn_answer.withdrawn_at = %v, want the withdrawal event's created_at %v", withdrawn.WithdrawnAt, event.CreatedAt)
	}
	path += ".withdrawn_answer"
	apitest.RequireDisplayTree(t, handler, target, path+".text", path+".text_tree")
	requireChosenLabelTrees(t, handler, target, path)
}
