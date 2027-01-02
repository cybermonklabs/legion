//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSearchShowsAnAskOpenAfterItsAnswerIsWithdrawn(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Orrery restoration", "Gear notes.")
	id := apitest.CreateSearchAsk(t, handler, issue.Key, "Which orrery gear metal?", "Brass", "Copper")
	answer := apitest.AnswerSearchAsk(t, handler, id, map[string]any{
		"selected": []string{"Brass"}, "text": "Electroforming resists wear.",
	})
	read := func() map[string]json.RawMessage {
		t.Helper()
		results := apitest.RawSearchResults(t, apitest.SearchRequest(t, handler, "q=orrery&limit=50"))
		return apitest.RawHitAsk(t, apitest.RawSearchHit(t, results, "ask", id))
	}
	if before := read(); apitest.RawString(t, before["state"]) != "answered" || !rawAnswer(t, before).At.Equal(answer.At) {
		t.Fatalf("search hit before withdrawal = %v, want the current answer", before)
	}
	answerWords := func() []map[string]json.RawMessage {
		t.Helper()
		return apitest.RawSearchResults(t, apitest.SearchRequest(t, handler, "q=electroforming&limit=50"))
	}
	apitest.RawSearchHit(t, answerWords(), "ask", id)
	apitest.RequireTaken(t, "withdraw the answer", apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+id+"/state", map[string]any{
		"state": "open", "expected_answer_at": apiform.Timestamp(answer.At),
	}, "alice"), http.StatusOK)
	if after := read(); apitest.RawString(t, after["state"]) != "open" || after["answer"] != nil {
		t.Fatalf("search hit after withdrawal = %v, want open with no answer", after)
	}
	for _, hit := range answerWords() {
		if apitest.RawString(t, hit["kind"]) == "ask" && apitest.RawString(t, hit["id"]) == id {
			t.Errorf("search for the withdrawn answer's own words returned the ask: %s", hit["ask"])
		}
	}
}

func TestSearchOmitsAWithdrawnAnswerWhenTheAskCloses(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Orrery bearing", "Gear notes.")
	id := apitest.CreateSearchAsk(t, handler, issue.Key, "Which orrery bearing?", "Brass", "Copper")
	first := apitest.AnswerSearchAsk(t, handler, id, map[string]any{"selected": []string{"Brass"}})
	target := "/api/v2/asks/" + id + "/state"
	write := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPut, target, body, "alice")
		apitest.RequireTaken(t, body["state"].(string), response, http.StatusOK)
		return response
	}
	replaced := apitest.DecodeBody[displaymodel.AskWriteV2](t, write(map[string]any{
		"state": "answered", "selected": []string{"Copper"}, "expected_edited_at": nil,
		"expected_answer_at": apiform.Timestamp(first.At),
	}))
	if replaced.Answer == nil {
		t.Fatal("replacement wrote no answer")
	}
	write(map[string]any{"state": "open", "expected_answer_at": apiform.Timestamp(replaced.Answer.At)})
	write(map[string]any{"state": "resolved", "reason": "The bearing was replaced."})
	results := apitest.RawSearchResults(t, apitest.SearchRequest(t, handler, "q=orrery&limit=50"))
	hit := apitest.RawHitAsk(t, apitest.RawSearchHit(t, results, "ask", id))
	if apitest.RawString(t, hit["state"]) != "resolved" || hit["answer"] != nil {
		t.Errorf("a resolved ask whose latest answer was withdrawn has state %s and answer %s, want resolved with no answer",
			hit["state"], hit["answer"])
	}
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

func retractSearchAsk(t *testing.T, database *store.Store, id string) {
	t.Helper()
	retraction := model.AskResolution{
		Kind: "retracted", Reason: "removed from the document in version 3",
		Actor: model.Actor{Kind: "system", ID: "document-settlement"}, At: time.Now().UTC(),
	}
	retracted := asks.Change{State: asks.StateResolved, Resolution: &retraction}
	retracted.Who, retracted.At, retracted.Event = retraction.Actor, retraction.At, graphstore.NoEvent
	apitest.SettleAskAsRecorded(t, database, id, retracted)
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
		"text": "Neither metal: use steel.", "expected_answer_at": apiform.Timestamp(first.At),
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
	retractSearchAsk(t, database, legacy)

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

// A read of a search gives its connection back when its rows end, before its caller closes them,
// and the reads after a page with a resolved ask, its answers among them, take one connection of
// the pool. The pool here has one, so a read that asked for a second would wait until the test's
// 10 s end it, as enough such pages at once would wait for each other's.
func TestAPageWithAResolvedAskReadsOnOneConnection(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ONEASK", "Orrery restoration", "Gear notes.")
	id := apitest.CreateSearchAsk(t, w.handler, w.issue, "Which orrery metal?", "Brass")
	apitest.AnswerSearchAsk(t, w.handler, id, map[string]any{"text": "Keep the brass."})
	cut := w.Cut(t)
	retractSearchAsk(t, w.database, id)
	api.ServerDepsForTest(w.served).Store = storetest.SingleConnection(t, w.database)
	for _, row := range []struct {
		name, state string
		ctx         context.Context
	}{
		{"at the present", "resolved", t.Context()},
		{"at a past time, before the ask was resolved", "answered", asof.WithCut(t.Context(), cut)},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(row.ctx, 10*time.Second)
			defer cancel()
			parameters := searchkit.SearchParameters{
				Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, Trees: true, Display: true,
				Deadline: time.Now().Add(time.Minute), Clock: clock.Real(),
			}
			reads := searchkit.Of(w.served.Server).SearchReads(parameters)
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
			results := []displaymodel.SearchResult{{Kind: "ask", ID: id}}
			if err := searchkit.ServerReadAfterPageForTest(w.served.Server, core.WithHeldViewerForTest(ctx, apitest.EveryProjectViewer), reads, parameters, results); err != nil {
				t.Fatalf("the page's reads did not end on the pool's one connection: %v", err)
			}
			if ask := results[0].Ask; ask == nil || ask.State != row.state || ask.Answer == nil ||
				ask.Answer.Text == nil || *ask.Answer.Text != "Keep the brass." {
				t.Fatalf("the ask's hit holds %+v, want it %s with its answer", ask, row.state)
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
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	lost := apitest.CreateInteractionIssue(t, handler, "VAULT", "Orrery restoration", "Gear notes.")
	kept := apitest.CreateInteractionIssue(t, handler, "OPEN", "Orrery upkeep", "Gear notes.")
	lostAsk := apitest.CreateSearchAsk(t, handler, lost.Key, "Which orrery metal?", "Brass", "Steel")
	keptAsk := apitest.CreateSearchAsk(t, handler, kept.Key, "Which orrery oil?", "Light", "Heavy")
	lostComment := apitest.SearchComment(t, handler, lost.Key, "alice", "The orrery needs a new gear.")
	(*api.ServerBeforeSearchAskStatesForTest(served)) = func(context.Context) error {
		testserver.MakeMessageProjectPrivate(t, deps)
		apitest.AnswerSearchAsk(t, handler, lostAsk, map[string]any{"text": "Keep the brass."})
		apitest.AnswerSearchAsk(t, handler, keptAsk, map[string]any{"text": "Use the light oil."})
		apitest.DeleteThreadComment(t, handler, lostComment, "alice")
		return nil
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/search/results?"+apitest.Keywords("orrery").Encode(), nil, "bob")
	(*api.ServerBeforeSearchAskStatesForTest(served)) = nil
	if response.Code != http.StatusOK {
		t.Fatalf("bob's search: status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "Keep the brass.") {
		t.Errorf("bob's page holds the answer that alice gave after he lost VAULT: %s", response.Body.String())
	}
	page := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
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

// At a past time an ask of a project that the reader loses while the search runs stays on the page
// without its link and its text, since the reads that say whether each stood so then are the reads
// after the page, which no longer find it. The ask of the project he still reads keeps both, and so do
// both asks of the same search with nothing lost, the control.
func TestAPastTimeSearchLeavesOutTheTextOfAnAskWhoseProjectIsLostMeanwhile(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "VAULT", "Orrery restoration", "Gear notes.")
	testserver.SeedMember(t, w.database, (*api.ServerDepsForTest(w.served)), "bob", "full", "")
	kept := apitest.CreateInteractionIssue(t, w.handler, "OPEN", "Orrery upkeep", "Gear notes.")
	lostAsk := apitest.CreateSearchAsk(t, w.handler, w.issue, "Which orrery metal?", "Brass", "Steel")
	keptAsk := apitest.CreateSearchAsk(t, w.handler, kept.Key, "Which orrery oil?", "Light", "Heavy")
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	w.Fill(t, cut)
	query := apitest.Keywords("orrery")
	whole := w.searchAtAs(t, query, cut, "bob")
	if lost, stays := whole.askLacks(t, lostAsk), whole.askLacks(t, keptAsk); len(lost) != 0 || len(stays) != 0 {
		t.Fatalf("control: with nothing lost the page leaves out %v and %v of the two asks, want nothing", lost, stays)
	}
	(*api.ServerBeforeSearchAskStatesForTest(w.served)) = func(context.Context) error {
		testserver.MakeMessageProjectPrivate(t, (*api.ServerDepsForTest(w.served)))
		return nil
	}
	answer := w.searchAtAs(t, query, cut, "bob")
	(*api.ServerBeforeSearchAskStatesForTest(w.served)) = nil
	if lost := answer.askLacks(t, lostAsk); !slices.Equal(lost, []string{"href", "snippet"}) {
		t.Errorf("the page leaves out %v of the ask whose project bob lost, want its link and its text", lost)
	}
	if stays := answer.askLacks(t, keptAsk); len(stays) != 0 {
		t.Errorf("the page leaves out %v of the ask whose project bob still reads, want nothing", stays)
	}
}

func (a searchAnswer) askLacks(t *testing.T, id string) []string {
	t.Helper()
	at := slices.IndexFunc(a.Results, func(result displaymodel.SearchResult) bool { return result.Kind == "ask" && result.ID == id })
	if at < 0 {
		t.Fatalf("the page %+v holds no ask %s", a.Results, id)
	}
	results, _ := a.raw["results"].([]any)
	hit, _ := results[at].(map[string]any)
	var lacks []string
	for _, member := range []string{"href", "snippet"} {
		if _, given := hit[member]; !given {
			lacks = append(lacks, member)
		}
	}
	return lacks
}

// The reads after a page see one snapshot with the read of the reader's access that begins them. So a
// reader who loses a project right after that read gets nothing of what is written there next. Bob's
// search has found an ask of VAULT and read that he may read VAULT when alice makes it private and then
// answers the ask, or, for a search at a past time, writes a new version of the document that holds the
// ask's block, which makes the ask's link then unknown. The same search by alice shows each write, the
// control.
func TestTheReadsAfterAPageSeeTheSnapshotOfTheirAccess(t *testing.T) {
	t.Parallel()
	world := func(t *testing.T) (*searchAtCutWorld, *apitest.AfterTheViewerRead) {
		t.Helper()
		hook := &apitest.AfterTheViewerRead{}
		w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: hook}, "VAULT", "Orrery restoration", "Gear notes.")
		testserver.SeedMember(t, w.database, (*api.ServerDepsForTest(w.served)), "bob", "full", "")
		return w, hook
	}
	during := func(t *testing.T, w *searchAtCutWorld, hook *apitest.AfterTheViewerRead, write func(), search func() searchAnswer) searchAnswer {
		t.Helper()
		hook.Act = func() {
			testserver.MakeMessageProjectPrivate(t, (*api.ServerDepsForTest(w.served)))
			write()
		}
		(*api.ServerBeforeSearchAskStatesForTest(w.served)) = func(context.Context) error {
			hook.Armed.Store(true)
			return nil
		}
		answer := search()
		(*api.ServerBeforeSearchAskStatesForTest(w.served)) = nil
		if !hook.Ran.Load() {
			t.Fatal("the reads after the page read no access, so nothing was written between that read and theirs")
		}
		return answer
	}
	t.Run("at the present", func(t *testing.T) {
		t.Parallel()
		w, hook := world(t)
		id := apitest.CreateSearchAsk(t, w.handler, w.issue, "Which orrery metal?", "Brass", "Steel")
		state := func(login string) string {
			t.Helper()
			response := apitest.DispatchRequest(t, w.handler, http.MethodGet, "/api/v1/search/results?"+apitest.Keywords("metal").Encode(), nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s's search: status=%d body=%s", login, response.Code, response.Body.String())
			}
			hit := (searchAnswer{SearchResponse: apitest.DecodeBody[displaymodel.SearchResponse](t, response)}).hit("ask", id)
			if hit == nil || hit.Ask == nil {
				t.Fatalf("%s's page gives the ask %+v, want its state", login, hit)
			}
			return hit.Ask.State
		}
		var seen string
		during(t, w, hook, func() { apitest.AnswerSearchAsk(t, w.handler, id, map[string]any{"text": "Use brass."}) }, func() searchAnswer {
			seen = state("bob")
			return searchAnswer{}
		})
		if after := state("alice"); seen != "open" || after != "answered" {
			t.Fatalf("the ask answered after bob's page read his access is %q on it, and %q on alice's after it; want open, and answered as the control", seen, after)
		}
	})
	t.Run("at a past time", func(t *testing.T) {
		t.Parallel()
		w, hook := world(t)
		edit := func(markdown string) {
			t.Helper()
			if edited := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v2/artifacts/"+w.spec+"/edits", map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
			}, "alice"); edited.Code != http.StatusOK {
				t.Fatalf("edit the document: status=%d body=%s", edited.Code, edited.Body.String())
			}
			testserver.SettlePendingDocuments(t, w.database, w.served)
		}
		edit(":::ask{#kept urgency=\"med\" multiple=\"false\"}\nWhich orrery metal?\n:::\n")
		id := apitest.BlockAskID(t, w.handler, w.issue, "kept")
		cut := w.Cut(t)
		apitest.AwaitDatabasePast(t, w.database, cut.Time())
		w.Fill(t, cut)
		answer := during(t, w, hook, func() { edit("A later paragraph.\n") }, func() searchAnswer { return w.searchAtAs(t, apitest.Keywords("metal"), cut, "bob") })
		w.Fill(t, cut)
		seen, after := answer.askLacks(t, id), w.searchAtAs(t, apitest.Keywords("metal"), cut, "alice").askLacks(t, id)
		if len(seen) != 0 || !slices.Contains(after, "href") {
			t.Fatalf("after its document changed, once bob's page had read his access, the ask lacks %v on his page and %v on alice's after it; want nothing, and its link as the control", seen, after)
		}
	})
}

// A search at a past time reads its page in the snapshot that its reader's access was read in, and so
// does its second connection. So a reader who loses a project right after that read is told nothing of
// what is written there next. Bob's search at a time when VAULT held two comments, and an ask that only
// its meaning finds, has read that he may read VAULT when alice makes it private, deletes one comment
// and rewords the ask: his page holds each one, the answer to a reader of VAULT as it stood. Alice's
// search at the same time, after it, holds the comment that is left, the control: the page read a moment
// later is another page, since no vector of the ask's text then is kept. On two connections the first one
// waits until the second has compared every vector and planned the page, so a snapshot of the second
// connection's own misses the ask.
func TestAPastTimeSearchReadsItsPageInTheSnapshotOfItsAccess(t *testing.T) {
	t.Parallel()
	for name, search := range map[string]struct {
		query  url.Values
		beside bool
	}{
		"by words alone":               {apitest.Keywords("bezel"), false},
		"by meaning on one connection": {meaning("bezel"), false},
		"by meaning on two":            {meaning("bezel"), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pastTimeSearchHoldsItsSnapshot(t, search.query, search.beside)
		})
	}
}

func pastTimeSearchHoldsItsSnapshot(t *testing.T, query url.Values, beside bool) {
	t.Helper()
	hook := &apitest.AfterTheViewerRead{}
	statements := &textsPlannedAhead{StatementCounter: &apitest.StatementCounter{}}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: multitracer.New(hook, statements), CutStatementBound: apitest.PastTheRun},
		"VAULT", "Orrery restoration", "Gear notes.")
	w.embedder.Vectors["bezel"] = apitest.QueryVector()
	testserver.SeedMember(t, w.database, (*api.ServerDepsForTest(w.served)), "bob", "full", "")
	kept := apitest.SearchComment(t, w.handler, w.issue, "alice", "The bezel is brass.")
	deleted := apitest.SearchComment(t, w.handler, w.issue, "alice", "The bezel is steel.")
	near := apitest.CreateSearchAsk(t, w.handler, w.issue, "Is the rim gilt?")
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+near, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	w.Fill(t, cut)
	planned := make(chan struct{})
	if beside {
		*api.ServerSearchBesideWaitForTest(w.served) = apitest.PastTheRun
		planning := sync.OnceFunc(func() { close(planned) })
		defer statements.hook(besideHooks{
			onFirst: func(_ *pgx.Conn, sql string) {
				if sql == wordsMemory {
					testwait.Receive(t, "the second connection to plan the page", planned)
				}
			},
			onSecond: func(_ *pgx.Conn, sql string) {
				if strings.HasPrefix(sql, store.PlansAhead) && strings.Contains(sql, heldRanking) {
					planning()
				}
			},
		})()
	}
	found := func(answer searchAnswer) (ids []string) {
		for _, result := range answer.Results {
			ids = append(ids, result.ID)
		}
		slices.Sort(ids)
		return ids
	}
	stood := []string{kept, deleted}
	if !query.Has("keywords_only") {
		stood = append(stood, near)
	}
	slices.Sort(stood)

	written := false
	hook.Act = func() {
		hook.Act = func() {
			testserver.MakeMessageProjectPrivate(t, (*api.ServerDepsForTest(w.served)))
			apitest.DeleteThreadComment(t, w.handler, deleted, "alice")
			apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/asks/"+near, map[string]any{"question": "Is the rim silvered?"}, "alice")
			written = true
		}
		hook.Armed.Store(true)
	}
	const theSearchAndTheWrites = 4
	holdConnections(t, w.database.Pool, theSearchAndTheWrites)()
	hook.Armed.Store(true)
	answer := w.searchAtAs(t, query, cut, "bob")
	if !written {
		t.Fatal("the search read its reader's access once, so nothing was written between its own read of it and its page")
	}
	select {
	case <-planned:
	default:
		if beside {
			t.Error("the second connection did not plan bob's page, so nothing shows which snapshot it reads in")
		}
	}
	if ids := found(answer); !slices.Equal(ids, stood) || answer.Total != len(stood) {
		t.Errorf("bob's page holds %v and counts %d, want %v, as VAULT stood when his access was read", ids, answer.Total, stood)
	}
	after := w.searchAtAs(t, query, cut, "alice")
	if ids := found(after); !slices.Equal(ids, []string{kept}) || after.Total != 1 {
		t.Errorf("control: alice's page after those writes holds %v and counts %d, want %s alone and 1", ids, after.Total, kept)
	}
	testserver.AwaitBackgroundWrites(t, w.served)
	took := testserver.SearchRecordsWhere(t, w.database, "steps @> $1::jsonb", `[{"name":"second_connection","outcome":"ok"}]`)
	if got := len(took) > 0; got != beside {
		t.Errorf("%d searches got a second connection, want one at least: %t", len(took), beside)
	}
}
