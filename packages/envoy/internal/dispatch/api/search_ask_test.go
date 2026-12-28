package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func rawSearchResults(t *testing.T, response *httptest.ResponseRecorder) []map[string]json.RawMessage {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("search: status=%d body=%s", response.Code, response.Body.String())
	}
	var body struct {
		Results []map[string]json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode search response: %v; body=%s", err, response.Body.String())
	}
	return body.Results
}

func rawSearchHit(t *testing.T, results []map[string]json.RawMessage, kind, id string) map[string]json.RawMessage {
	t.Helper()
	for _, result := range results {
		var resultKind, resultID string
		if err := json.Unmarshal(result["kind"], &resultKind); err != nil {
			t.Fatalf("decode result kind: %v", err)
		}
		if err := json.Unmarshal(result["id"], &resultID); err != nil {
			t.Fatalf("decode result id: %v", err)
		}
		if resultKind == kind && resultID == id {
			return result
		}
	}
	t.Fatalf("results = %v, want a %s hit %q", results, kind, id)
	return nil
}

func rawHitAsk(t *testing.T, hit map[string]json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	raw, ok := hit["ask"]
	if !ok {
		t.Fatalf("hit %v carries no ask", hit)
	}
	var ask map[string]json.RawMessage
	if err := json.Unmarshal(raw, &ask); err != nil {
		t.Fatalf("decode hit ask %s: %v", raw, err)
	}
	return ask
}

func rawString(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s as a string: %v", raw, err)
	}
	return value
}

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

func createSearchAsk(t testing.TB, handler http.Handler, issueKey, question string, labels ...string) string {
	t.Helper()
	options := make([]map[string]string, 0, len(labels))
	for _, label := range labels {
		options = append(options, map[string]string{"label": label})
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": question,
		"options":  options,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create ask %q: status=%d body=%s", question, response.Code, response.Body.String())
	}
	return decodeBody[model.Ask](t, response).ID
}

func answerSearchAsk(t testing.TB, handler http.Handler, askID string, body map[string]any) model.AskAnswer {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("answer ask %s: status=%d body=%s", askID, response.Code, response.Body.String())
	}
	answered := decodeBody[model.Ask](t, response)
	if answered.Answer == nil {
		t.Fatalf("answered ask %s carries no answer", askID)
	}
	return *answered.Answer
}

// retractSearchAsk resolves an ask as the removal of its block from its document does, which leaves
// an answered ask its answers.
func retractSearchAsk(t *testing.T, database *store.Store, id string) {
	t.Helper()
	retraction := model.AskResolution{
		Kind: "retracted", Reason: "removed from the document in version 3",
		Actor: model.Actor{Kind: "system", ID: "document-settlement"}, At: time.Now().UTC(),
	}
	retracted := asks.Recorded(asks.StateResolved, nil, &retraction)
	retracted.Who, retracted.At, retracted.Event = retraction.Actor, retraction.At, graphstore.NoEvent
	settleAskAsTheCatchUp(t, database, id, retracted)
}

// If this test fails because it is brittle, delete it.
func TestSearchAskHitsCarryTheirAnswerState(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Orrery restoration", "Gear notes.")

	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The orrery needs oiling.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := decodeBody[model.Comment](t, comment).ID

	changed := createSearchAsk(t, handler, issue.Key, "Which orrery gear metal?", "Brass", "Copper")
	first := answerSearchAsk(t, handler, changed, map[string]any{
		"selected": []string{"Brass"}, "text": "Brass resists wear.",
	})
	answerSearchAsk(t, handler, changed, map[string]any{
		"text": "Neither metal: use steel.", "expected_answer_at": timestampValue(first.At),
	})
	history := decodeBody[answerHistoryRead](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+changed, nil, "alice"))
	if len(history.Answers) != 2 {
		t.Fatalf("changed ask history = %#v, want two answers", history.Answers)
	}
	latest := history.Answers[len(history.Answers)-1]

	optionOnly := createSearchAsk(t, handler, issue.Key, "Gild the orrery moons?", "Gold", "Leave bare")
	answerSearchAsk(t, handler, optionOnly, map[string]any{"selected": []string{"Gold"}})

	resolved := createSearchAsk(t, handler, issue.Key, "Repaint the orrery base?", "Yes", "No")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+resolved+"/resolve", map[string]any{
		"kind": "resolved", "reason": "The base stays original.",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("resolve ask: status=%d body=%s", response.Code, response.Body.String())
	}

	legacy := createSearchAsk(t, handler, issue.Key, "Plate the orrery arms?", "Silver", "Nickel")
	legacyAnswer := answerSearchAsk(t, handler, legacy, map[string]any{
		"selected": []string{"Silver"}, "text": "Silver, thinly.",
	})
	retractSearchAsk(t, database, legacy)

	open := createSearchAsk(t, handler, issue.Key, "Wind the orrery weekly?", "Yes", "No")

	results := rawSearchResults(t, searchRequest(t, handler, "q=orrery&limit=50"))

	t.Run("changed answer", func(t *testing.T) {
		hit := rawSearchHit(t, results, "ask", changed)
		ask := rawHitAsk(t, hit)
		if state := rawString(t, ask["state"]); state != "answered" {
			t.Fatalf("state = %q, want answered", state)
		}
		answer := rawAnswer(t, ask)
		if answer.User != "alice" || !answer.At.Equal(latest.At) || answer.Text == nil || *answer.Text != "Neither metal: use steel." {
			t.Fatalf("answer = %#v, want alice's latest answer %#v", answer, latest)
		}
		if !strings.Contains(string(ask["answer"]), `"selected":[]`) {
			t.Fatalf("answer = %s, want an empty selected list, never null", ask["answer"])
		}
		if snippet := rawString(t, hit["snippet"]); strings.Contains(snippet, "label") {
			t.Fatalf("snippet = %q, want the options' labels without their JSON keys", snippet)
		}
	})

	t.Run("option answer", func(t *testing.T) {
		ask := rawHitAsk(t, rawSearchHit(t, results, "ask", optionOnly))
		if state := rawString(t, ask["state"]); state != "answered" {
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
		ask := rawHitAsk(t, rawSearchHit(t, results, "ask", resolved))
		if state := rawString(t, ask["state"]); state != "resolved" {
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
		ask := rawHitAsk(t, rawSearchHit(t, results, "ask", legacy))
		if state := rawString(t, ask["state"]); state != "resolved" {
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
		ask := rawHitAsk(t, rawSearchHit(t, results, "ask", open))
		if state := rawString(t, ask["state"]); state != "open" {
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
			rawSearchHit(t, results, "issue", issue.Key),
			rawSearchHit(t, results, "comment", commentID),
		} {
			if raw, ok := hit["ask"]; ok {
				t.Fatalf("hit %v carries ask %s, want no ask key", hit, raw)
			}
		}
	})
}

// A read of a search gives its connection back when its rows end, before its caller closes them,
// and the reads after a page with a resolved ask, its answers among them, take one connection of
// the pool. The pool here has one, so a read that asked for a second would wait until the test's
// 10 s end it, as enough such pages at once would wait for each other's.
func TestAPageWithAResolvedAskReadsOnOneConnection(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ONEASK", "Orrery restoration", "Gear notes.")
	id := createSearchAsk(t, w.handler, w.issue, "Which orrery metal?", "Brass")
	answerSearchAsk(t, w.handler, id, map[string]any{"text": "Keep the brass."})
	retractSearchAsk(t, w.database, id)
	cut := w.cut(t)
	single := storetest.SingleConnection(t, w.database)
	for _, row := range []struct {
		name string
		ctx  context.Context
	}{
		{"at the present", t.Context()},
		{"at a past time", asof.WithCut(t.Context(), cut)},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(row.ctx, 10*time.Second)
			defer cancel()
			reads := searchReads{pool: single.Pool, deadline: time.Now().Add(time.Minute), clock: clock.Real()}
			rows, err := reads.Query(ctx, "select 1 where false")
			if err != nil {
				t.Fatalf("send a read of no rows: %v", err)
			}
			defer rows.Close()
			if rows.Next() {
				t.Fatal("the read of no rows answered one")
			}
			var next int
			if err := reads.QueryRow(ctx, "select 2").Scan(&next); err != nil || next != 2 {
				t.Fatalf("the read after one whose rows had ended = %d, %v; want 2 on the connection that one gave back", next, err)
			}
			parameters := searchParameters{who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, trees: true, display: true}
			results := []displaymodel.SearchResult{{Kind: "ask", ID: id}}
			if err := w.served.readAfterPage(withHeldViewer(ctx, everyProjectViewer), reads, parameters, results); err != nil {
				t.Fatalf("the page's reads did not end on the pool's one connection: %v", err)
			}
			if ask := results[0].Ask; ask == nil || ask.State != "resolved" || ask.Answer == nil ||
				ask.Answer.Text == nil || *ask.Answer.Text != "Keep the brass." {
				t.Fatalf("the resolved ask's hit holds %+v, want its answer", ask)
			}
		})
	}
}

// The reads after a page read the reader's access again, in the snapshot that reads the page's
// items. So a reader who loses a project once the page is found gets nothing newer of its items:
// they stay on the page as it found them, while the items of every other project get their state.
// Here bob's search has found an ask of each of two projects and a comment when alice makes one
// project private, answers both asks and deletes the comment.
func TestAReaderWhoLosesAProjectDuringASearchGetsNothingNewerOfItsItems(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	seedMember(t, database, deps, "bob", "full", "")
	lost := createInteractionIssue(t, handler, "VAULT", "Orrery restoration", "Gear notes.")
	kept := createInteractionIssue(t, handler, "OPEN", "Orrery upkeep", "Gear notes.")
	lostAsk := createSearchAsk(t, handler, lost.Key, "Which orrery metal?", "Brass", "Steel")
	keptAsk := createSearchAsk(t, handler, kept.Key, "Which orrery oil?", "Light", "Heavy")
	lostComment := searchComment(t, handler, lost.Key, "alice", "The orrery needs a new gear.")
	served.beforeSearchAskStates = func(context.Context) error {
		makeMessageProjectPrivate(t, deps)
		answerSearchAsk(t, handler, lostAsk, map[string]any{"text": "Keep the brass."})
		answerSearchAsk(t, handler, keptAsk, map[string]any{"text": "Use the light oil."})
		deleteThreadComment(t, handler, lostComment, "alice")
		return nil
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search/results?"+keywords("orrery").Encode(), nil, "bob")
	served.beforeSearchAskStates = nil
	if response.Code != http.StatusOK {
		t.Fatalf("bob's search: status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "Keep the brass.") {
		t.Errorf("bob's page holds the answer that alice gave after he lost VAULT: %s", response.Body.String())
	}
	page := decodeBody[displaymodel.SearchResponse](t, response)
	if hit := searchHit(t, page, "ask", lostAsk); hit.Ask != nil || hit.Author != nil {
		t.Errorf("the ask of the project bob lost holds the state %+v and the author %+v, want neither", hit.Ask, hit.Author)
	}
	if hit := searchHit(t, page, "comment", lostComment); hit.DeletedAt != nil || hit.DeletedBy != nil || hit.Author != nil {
		t.Errorf("the comment of the project bob lost is marked deleted at %v by %+v, with the author %+v, want none of them", hit.DeletedAt, hit.DeletedBy, hit.Author)
	}
	if hit := searchHit(t, page, "ask", keptAsk); hit.Ask == nil || hit.Ask.Answer == nil || hit.Ask.Answer.Text == nil ||
		*hit.Ask.Answer.Text != "Use the light oil." || hit.Author == nil {
		t.Errorf("the ask of the project bob still reads holds the state %+v and the author %+v, want its answer and its author", hit.Ask, hit.Author)
	}
}
