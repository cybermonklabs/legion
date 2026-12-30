package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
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
	cut := w.cut(t)
	retractSearchAsk(t, w.database, id)
	w.served.deps.Store = storetest.SingleConnection(t, w.database)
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
			parameters := searchParameters{who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, trees: true, display: true,
				deadline: time.Now().Add(time.Minute), clock: clock.Real()}
			reads := w.served.searchReads(parameters)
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
			if err := w.served.readAfterPage(withHeldViewer(ctx, everyProjectViewer), reads, parameters, results); err != nil {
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
// items. So a reader who loses a project once the page is found gets nothing newer of its items.
// A search of a route starts again then, and its page holds none of them. A search that no request
// starts again, as an answer run's, keeps them as it found them. In both, the items of every other
// project get their state. Here bob's search has found an ask of each of two projects and a comment
// when alice makes one project private, answers both asks and deletes the comment.
func TestAReaderWhoLosesAProjectDuringASearchGetsNothingNewerOfItsItems(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		again bool
	}{{"of a route", true}, {"that no request starts again", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			readerLosesAProjectDuringASearch(t, row.again)
		})
	}
}

func searchOnce(t *testing.T, handler http.Handler, target, login string) searchAnswer {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, target, nil, login)
	ctx := context.WithValue(request.Context(), expectsLateSnapshots{}, new(atomic.Int64))
	ctx = context.WithValue(ctx, readAttemptKey{}, &readAttempt{began: true})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request.WithContext(ctx))
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s that no request starts again: status=%d body=%s", target, response.Code, response.Body.String())
	}
	answer := searchAnswer{SearchResponse: decodeBody[displaymodel.SearchResponse](t, response)}
	if err := json.Unmarshal(response.Body.Bytes(), &answer.raw); err != nil {
		t.Fatalf("GET %s: decode the answer: %v", target, err)
	}
	return answer
}

func readerLosesAProjectDuringASearch(t *testing.T, again bool) {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	seedMember(t, database, deps, "bob", "full", "")
	lost := createInteractionIssue(t, handler, "VAULT", "Orrery restoration", "Gear notes.")
	kept := createInteractionIssue(t, handler, "OPEN", "Orrery upkeep", "Gear notes.")
	lostAsk := createSearchAsk(t, handler, lost.Key, "Which orrery metal?", "Brass", "Steel")
	keptAsk := createSearchAsk(t, handler, kept.Key, "Which orrery oil?", "Light", "Heavy")
	lostComment := searchComment(t, handler, lost.Key, "alice", "The orrery needs a new gear.")
	pages := 0
	served.beforeSearchAskStates = func(context.Context) error {
		if pages++; pages > 1 {
			return nil
		}
		makeMessageProjectPrivate(t, deps)
		answerSearchAsk(t, handler, lostAsk, map[string]any{"text": "Keep the brass."})
		answerSearchAsk(t, handler, keptAsk, map[string]any{"text": "Use the light oil."})
		deleteThreadComment(t, handler, lostComment, "alice")
		return nil
	}
	var page displaymodel.SearchResponse
	if again {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search/results?"+keywords("orrery").Encode(), nil, "bob")
		if response.Code != http.StatusOK {
			t.Fatalf("bob's search: status=%d body=%s", response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "Keep the brass.") {
			t.Errorf("bob's page holds the answer that alice gave after he lost VAULT: %s", response.Body.String())
		}
		page = decodeBody[displaymodel.SearchResponse](t, response)
		if pages != 2 {
			t.Errorf("bob's search found %d pages, want 2: it starts again once his grants changed", pages)
		}
		for _, item := range []struct{ kind, id string }{{"issue", lost.Key}, {"ask", lostAsk}, {"comment", lostComment}} {
			if hit := searchResultOf(page, item.kind, item.id); hit != nil {
				t.Errorf("bob's page holds the %s %s of the project he lost: %+v", item.kind, item.id, hit)
			}
		}
	} else {
		page = searchOnce(t, handler, "/api/v1/search/results?"+keywords("orrery").Encode(), "bob").SearchResponse
		if hit := searchHit(t, page, "ask", lostAsk); hit.Ask != nil || hit.Author != nil {
			t.Errorf("the ask of the project bob lost holds the state %+v and the author %+v, want neither", hit.Ask, hit.Author)
		}
		if hit := searchHit(t, page, "comment", lostComment); hit.DeletedAt != nil || hit.DeletedBy != nil || hit.Author != nil {
			t.Errorf("the comment of the project bob lost is marked deleted at %v by %+v, with the author %+v, want none of them", hit.DeletedAt, hit.DeletedBy, hit.Author)
		}
	}
	if hit := searchHit(t, page, "ask", keptAsk); hit.Ask == nil || hit.Ask.Answer == nil || hit.Ask.Answer.Text == nil ||
		*hit.Ask.Answer.Text != "Use the light oil." || hit.Author == nil {
		t.Errorf("the ask of the project bob still reads holds the state %+v and the author %+v, want its answer and its author", hit.Ask, hit.Author)
	}
}

// At a past time an ask of a project that the reader loses while the search runs is not on the page of
// a route, which starts again. On the page of a search that no request starts again it stays without its
// link and its text, since the reads that say whether each stood so then are the reads after the page,
// which no longer find it. The ask of the project he still reads keeps both, and so do both asks of the
// same search with nothing lost, the control.
func TestAPastTimeSearchLeavesOutTheTextOfAnAskWhoseProjectIsLostMeanwhile(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "VAULT", "Orrery restoration", "Gear notes.")
	seedMember(t, w.database, w.served.deps, "bob", "full", "")
	kept := createInteractionIssue(t, w.handler, "OPEN", "Orrery upkeep", "Gear notes.")
	lostAsk := createSearchAsk(t, w.handler, w.issue, "Which orrery metal?", "Brass", "Steel")
	keptAsk := createSearchAsk(t, w.handler, kept.Key, "Which orrery oil?", "Light", "Heavy")
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	w.fill(t, cut)
	query := keywords("orrery")
	whole := w.searchAtAs(t, query, cut, "bob")
	if lost, stays := whole.askLacks(t, lostAsk), whole.askLacks(t, keptAsk); len(lost) != 0 || len(stays) != 0 {
		t.Fatalf("control: with nothing lost the page leaves out %v and %v of the two asks, want nothing", lost, stays)
	}
	pages := 0
	w.served.beforeSearchAskStates = func(context.Context) error {
		if pages++; pages == 1 {
			makeMessageProjectPrivate(t, w.served.deps)
		}
		return nil
	}
	once := searchOnce(t, w.handler, withAsOf(t, "/api/v1/search/results?"+query.Encode(), cut), "bob")
	if lost := once.askLacks(t, lostAsk); !slices.Equal(lost, []string{"href", "snippet"}) {
		t.Errorf("the page leaves out %v of the ask whose project bob lost, want its link and its text", lost)
	}
	if stays := once.askLacks(t, keptAsk); len(stays) != 0 {
		t.Errorf("the page leaves out %v of the ask whose project bob still reads, want nothing", stays)
	}

	accessWrite(t, w.deps.System, "make VAULT public again", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, w.deps.Events, "VAULT", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	pages = 0
	answer := w.searchAtAs(t, query, cut, "bob")
	if hit := answer.hit("ask", lostAsk); pages != 2 || hit != nil {
		t.Errorf("the route found %d pages and answers the ask whose project bob lost as %+v, want a second page without it", pages, hit)
	}
	if stays := answer.askLacks(t, keptAsk); len(stays) != 0 {
		t.Errorf("the route's page leaves out %v of the ask whose project bob still reads, want nothing", stays)
	}
}

// askLacks names what the page's hit of the ask id holds no value for, of its link and its text.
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
	world := func(t *testing.T) (*searchAtCutWorld, *afterTheViewerRead) {
		t.Helper()
		hook := &afterTheViewerRead{}
		w := newSearchAtCutWorldWith(t, testServerOptions{tracer: hook}, "VAULT", "Orrery restoration", "Gear notes.")
		seedMember(t, w.database, w.served.deps, "bob", "full", "")
		return w, hook
	}
	during := func(t *testing.T, w *searchAtCutWorld, hook *afterTheViewerRead, write func(), search func() searchAnswer) searchAnswer {
		t.Helper()
		hook.act = func() {
			makeMessageProjectPrivate(t, w.served.deps)
			write()
		}
		w.served.beforeSearchAskStates = func(context.Context) error {
			hook.armed.Store(true)
			return nil
		}
		answer := search()
		w.served.beforeSearchAskStates = nil
		if !hook.ran.Load() {
			t.Fatal("the reads after the page read no access, so nothing was written between that read and theirs")
		}
		return answer
	}
	t.Run("at the present", func(t *testing.T) {
		t.Parallel()
		w, hook := world(t)
		id := createSearchAsk(t, w.handler, w.issue, "Which orrery metal?", "Brass", "Steel")
		state := func(login string) string {
			t.Helper()
			response := dispatchRequest(t, w.handler, http.MethodGet, "/api/v1/search/results?"+keywords("metal").Encode(), nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s's search: status=%d body=%s", login, response.Code, response.Body.String())
			}
			hit := (searchAnswer{SearchResponse: decodeBody[displaymodel.SearchResponse](t, response)}).hit("ask", id)
			if hit == nil || hit.Ask == nil {
				t.Fatalf("%s's page gives the ask %+v, want its state", login, hit)
			}
			return hit.Ask.State
		}
		var seen string
		during(t, w, hook, func() { answerSearchAsk(t, w.handler, id, map[string]any{"text": "Use brass."}) }, func() searchAnswer {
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
			if edited := dispatchRequest(t, w.handler, http.MethodPost, "/api/v1/artifacts/"+w.spec+"/edits", map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
			}, "alice"); edited.Code != http.StatusOK {
				t.Fatalf("edit the document: status=%d body=%s", edited.Code, edited.Body.String())
			}
			settlePendingDocuments(t, w.database, w.served)
		}
		edit(":::ask{#kept urgency=\"med\" multiple=\"false\"}\nWhich orrery metal?\n:::\n")
		id := blockAskID(t, w.handler, w.issue, "kept")
		cut := w.cut(t)
		awaitDatabasePast(t, w.database, cut.Time())
		w.fill(t, cut)
		answer := during(t, w, hook, func() { edit("A later paragraph.\n") }, func() searchAnswer { return w.searchAtAs(t, keywords("metal"), cut, "bob") })
		w.fill(t, cut)
		seen, after := answer.askLacks(t, id), w.searchAtAs(t, keywords("metal"), cut, "alice").askLacks(t, id)
		if len(seen) != 0 || !slices.Contains(after, "href") {
			t.Fatalf("after its document changed, once bob's page had read his access, the ask lacks %v on his page and %v on alice's after it; want nothing, and its link as the control", seen, after)
		}
	})
}

// A keyword search at a past time reads its page in the snapshot that its reader's access was read
// in. So a reader who loses a project right after that read is told nothing of what is written there
// next. Bob's search at a time when VAULT held two comments has read that he may read VAULT when
// alice makes it private and then deletes one of them. The page of a search that no request starts
// again holds both and counts two, the answer to a reader of VAULT as it stood. A route starts the
// search again, and its page holds neither. Alice's search at the same time, after it, holds the one
// that is left, the control: the page read a moment later is another page.
func TestAPastTimeKeywordSearchReadsItsPageInTheSnapshotOfItsAccess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		again bool
	}{{"of a route", true}, {"that no request starts again", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pastTimeSearchReadsTheSnapshotOfItsAccess(t, row.again)
		})
	}
}

func pastTimeSearchReadsTheSnapshotOfItsAccess(t *testing.T, again bool) {
	t.Helper()
	hook := &afterTheViewerRead{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: hook}, "VAULT", "Orrery restoration", "Gear notes.")
	seedMember(t, w.database, w.served.deps, "bob", "full", "")
	kept := searchComment(t, w.handler, w.issue, "alice", "The bezel is brass.")
	deleted := searchComment(t, w.handler, w.issue, "alice", "The bezel is steel.")
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	w.fill(t, cut)
	comments := func(answer searchAnswer) (ids []string) {
		for _, result := range answer.Results {
			ids = append(ids, result.ID)
		}
		slices.Sort(ids)
		return ids
	}
	both := []string{kept, deleted}
	slices.Sort(both)

	written, before := false, hook.snapshots.Load()
	hook.act = func() {
		if hook.snapshots.Load() == before {
			hook.armed.Store(true)
			return
		}
		makeMessageProjectPrivate(t, w.served.deps)
		deleteThreadComment(t, w.handler, deleted, "alice")
		written = true
	}
	hook.armed.Store(true)
	var answer searchAnswer
	want := both
	if again {
		answer, want = w.searchAtAs(t, keywords("bezel"), cut, "bob"), nil
	} else {
		answer = searchOnce(t, w.handler, withAsOf(t, "/api/v1/search/results?"+keywords("bezel").Encode(), cut), "bob")
	}
	if !written {
		t.Fatal("the search read its reader's access in no snapshot, so nothing was written between its own read of it and its page")
	}
	if found := comments(answer); !slices.Equal(found, want) || answer.Total != len(want) {
		t.Errorf("bob's page holds %v and counts %d, want the comments %v and %d", found, answer.Total, want, len(want))
	}
	after := w.searchAtAs(t, keywords("bezel"), cut, "alice")
	if found := comments(after); !slices.Equal(found, []string{kept}) || after.Total != 1 {
		t.Errorf("control: alice's page after the delete holds %v and counts %d, want %s alone and 1", found, after.Total, kept)
	}
}
