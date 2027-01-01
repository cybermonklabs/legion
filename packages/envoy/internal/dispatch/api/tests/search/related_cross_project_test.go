//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type failingCrossProjectRead struct {
	mu  sync.Mutex
	err error
}

func (f *failingCrossProjectRead) Read(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *failingCrossProjectRead) Fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

var checkStart = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

func relatedItemIDs(items []displaymodel.WriteSuggestion) []string {
	ids := make([]string, len(items))
	for index, item := range items {
		ids[index] = item.Kind + ":" + item.ID
	}
	return ids
}

func askStateAndAnswer(t *testing.T, database *store.Store, askID string) (kind, state, text string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select kind, state, coalesce(answer->>'text', '') from asks where id = $1`, askID,
	).Scan(&kind, &state, &text); err != nil {
		t.Fatalf("read the ask %s: %v", askID, err)
	}
	return kind, state, text
}

func embeddedAskWindows(t *testing.T, database *store.Store, askID string) int {
	t.Helper()
	var windows int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from embeddings
		 where kind = 'ask_part' and split_part(id, '#', 1) = $1 and embedding is not null`,
		"ask/"+askID).Scan(&windows); err != nil {
		t.Fatalf("count the windows of the ask %s: %v", askID, err)
	}
	return windows
}

func askWindowsHold(t *testing.T, database *store.Store, askID, phrase string) bool {
	t.Helper()
	for _, text := range apitest.WindowTexts(t, database, "ask_part", "ask/"+askID) {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

// A question write offers the answered question of another project, and a write that is not a
// question offers none. The five forms the check runs in are all here: an ask create, a new
// ask block and the POST form of the related route are questions to a person; an issue
// create and the GET form are not.
//
// Each form's answer also says it searched by meaning and keywords and lists the asking
// project's target issue, which shares no word with the question and can only be found by
// meaning: that is what says the check embedded the text this case mapped, so a form offering no
// cross-project item is one the rule left out rather than one whose vector missed.
//
// What each form offers is the verdict here, not how long its check waits on its meaning half:
// the server takes the test's give-up (meaningVerdictBound) for the check's bounds. On the held
// clock a deadline that wall time passed before the check armed it fires at once.
// If this test fails because it is brittle, delete it.
func TestCrossProjectRelatedOffersAnAnsweredQuestionToQuestionWritesOnly(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Embedder: embedder, Clock: clocktest.Held(),
		RelatedBound: apitest.MeaningVerdictBound(t),
	})
	target, own, host, hostArtifact := testserver.CrossProjectAsker(t, handler, database, embedder, "XASK")
	apitest.CreateSuggestionProject(t, handler, "XOTH")
	owner := apitest.CreateSearchIssue(t, handler, "XOTH", "Backlog runbook", "What to do when the backlog grows.")
	offered := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	apitest.ProcessAllPending(t, database, embedder)

	params := url.Values{"title": {apitest.CrossProjectQuestion}}
	got := apitest.CrossRouteSuggestions(t, "GET related", apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/projects/XASK/related?"+params.Encode(), nil, "alice"))
	if got.Search != searchkit.RelatedMeaningAndKeywordsForTest || !slices.Contains(apitest.RelatedOwnerKeys(got.Related), target) {
		t.Fatalf("the GET form = %+v, want it searched by meaning and keywords and listed %s", got, target)
	}
	if len(got.OtherProjects) != 0 {
		t.Fatalf("the GET form offered %+v, want no answered question of another project", got.OtherProjects)
	}

	posted := apitest.CrossRouteSuggestions(t, "POST related", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/projects/XASK/related", map[string]any{"title": apitest.CrossProjectQuestion}, "alice"))
	if posted.Search != searchkit.RelatedMeaningAndKeywordsForTest || posted.Outcome != searchkit.RelatedFoundForTest {
		t.Fatalf("the POST form = %+v, want found by meaning and keywords", posted)
	}
	if !slices.Equal(relatedItemIDs(posted.Related), relatedItemIDs(got.Related)) || len(posted.Related) == 0 {
		t.Fatalf("the POST form's items = %v, want the GET form's %v unchanged and ahead of the other project's",
			relatedItemIDs(posted.Related), relatedItemIDs(got.Related))
	}
	if ids := apitest.CrossProjectItemIDs(posted.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("the POST form offered %v, want the one answered question %s of XOTH", ids, offered)
	}
	item := posted.OtherProjects[0]
	if item.Kind != "ask" || item.Owner.Project != "XOTH" || item.Owner.Key != owner {
		t.Fatalf("the offered item = %+v, want the ask of %s, carrying its project XOTH", item, owner)
	}
	if item.Ask == nil || item.Ask.State != "answered" || item.Snippet != "" {
		t.Fatalf("the offered item = %+v, want the answered state without a snippet", item)
	}
	for _, related := range posted.Related {
		if related.ID == offered || related.Owner.Project == "XOTH" {
			t.Fatalf("related = %+v, want the other project's answered question in other_projects alone", posted.Related)
		}
	}
	for _, item := range posted.OtherProjects {
		if item.Owner.Project == "XASK" {
			t.Fatalf("offered %+v, want nothing of the asking project: the leg reads the other projects", item)
		}
	}
	if !slices.Contains(apitest.RelatedOwnerKeys(posted.Related), own) {
		t.Fatalf("related = %v, want the asking project's own answered question (%s) among the same-project items",
			apitest.RelatedOwnerKeys(posted.Related), own)
	}

	none := apitest.CrossRouteSuggestions(t, "POST related excluding the target", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/projects/XASK/related", map[string]any{
			"title": apitest.CrossProjectQuestion, "exclude_issues": []string{target, own},
		}, "alice"))
	if none.Outcome != searchkit.RelatedNoneForTest || len(none.Related) != 0 {
		t.Fatalf("the check with %s left out = %+v, want the outcome none its own project decides", target, none)
	}
	if ids := apitest.CrossProjectItemIDs(none.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("the check with %s left out offered %v, want %s still", target, ids, offered)
	}

	created := apitest.CrossAdvice(t, "the ask create", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+host+"/asks", map[string]any{"question": apitest.CrossProjectQuestion}, "alice"))
	if created.Search != searchkit.RelatedMeaningAndKeywordsForTest || !slices.Contains(apitest.RelatedOwnerKeys(created.Related), target) {
		t.Fatalf("the ask create = %+v, want it searched by meaning and keywords and listed %s", created, target)
	}
	if ids := apitest.CrossProjectItemIDs(created.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("the ask create offered %v, want %s", ids, offered)
	}

	filed := apitest.CrossAdvice(t, "the issue create", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "XASK", "title": apitest.CrossProjectQuestion, "spec": apitest.CrossProjectIssueSpec, "force": true,
	}, "alice"))
	if filed.Search != searchkit.RelatedMeaningAndKeywordsForTest || !slices.Contains(apitest.RelatedOwnerKeys(filed.Related), target) {
		t.Fatalf("the issue create = %+v, want it searched by meaning and keywords and listed %s", filed, target)
	}
	if len(filed.OtherProjects) != 0 {
		t.Fatalf("the issue create offered %+v, want no answered question of another project", filed.OtherProjects)
	}

	checks, present := apitest.DecisionBlockChecksOf(t, apitest.EditDocument(t, handler, hostArtifact,
		apitest.InsertAtEnd(":::ask{#evict}\n"+apitest.CrossProjectQuestion+"\n:::")))
	if !present || len(checks) != 1 || checks[0].Suggestions == nil {
		t.Fatalf("decision_block_checks = %+v (present %t), want one with its suggestions", checks, present)
	}
	block := checks[0].Suggestions
	if ids := apitest.CrossProjectItemIDs(block.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("the ask block offered %v, want %s", ids, offered)
	}
	t.Logf("measured: the ask create, the ask block and the POST form each offered the ask %s of XOTH at cosine 0.90; "+
		"the issue create and the GET form offered none, both having searched by meaning and keywords and listed %s",
		offered, target)
}

// Only an answered question whose answer carries text is offered. Six asks of the other project
// stand nearer the question than the one that qualifies and none of them is offered: one nobody
// answered, one answered with a chosen option and no text, one answered with a blank text, one
// resolved after it was answered with text, one request to approve a document, and one
// answered question below the meaning floor.
//
// Each of the six carries a vector of its own, which the case counts first: what leaves them out
// is the statement's rule, not a missing row.
func TestCrossProjectRelatedSkipsAsksThatDoNotQualify(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, Clock: clocktest.Held()})
	target, _, _, _ := testserver.CrossProjectAsker(t, handler, database, embedder, "XQUAL")
	apitest.CreateSuggestionProject(t, handler, "XANS")
	spec := "# Spec\n\nHow the backlog is drained.\n"
	owner := testserver.CreateAdviceIssue(t, handler, "XANS", "Backlog drain notes", &spec)

	unanswered := apitest.CreateSearchAsk(t, handler, owner.Key, "Which queue do we drain first at peak?", "Yes", "No")
	apitest.EmbedWindowsAs(t, database, embedder.FakeEmbedder, "ask_part", "ask/"+unanswered, apitest.AngledVector(0.95, 2))

	optionOnly := apitest.CreateSearchAsk(t, handler, owner.Key, "Do we drain the queue nightly?", "Yes", "No")
	apitest.AnswerSearchAsk(t, handler, optionOnly, map[string]any{"selected": []string{"Yes"}})
	apitest.EmbedWindowsAs(t, database, embedder.FakeEmbedder, "ask_part", "ask/"+optionOnly, apitest.AngledVector(0.94, 3))

	blankText := apitest.CreateSearchAsk(t, handler, owner.Key, "Do we drain the queue each morning?", "Yes", "No")
	apitest.AnswerSearchAsk(t, handler, blankText, map[string]any{"selected": []string{"Yes"}, "text": "   "})
	apitest.EmbedWindowsAs(t, database, embedder.FakeEmbedder, "ask_part", "ask/"+blankText, apitest.AngledVector(0.93, 4))

	resolved := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner.Key,
		"Which buffer do we flush when the backlog grows?",
		"Flush the write buffer; the read buffer refills itself.", 0.92, 5)
	retraction := model.AskResolution{
		Kind: "resolved", Reason: "the document moved on", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now().UTC(),
	}
	retracted := asks.Recorded(asks.StateResolved, nil, &retraction)
	retracted.Who, retracted.At, retracted.Event = retraction.Actor, retraction.At, graphstore.NoEvent
	apitest.SettleAskAsTheCatchUp(t, database, resolved, retracted)
	if tag, err := database.Pool.Exec(context.Background(),
		`update ask_block_state set owed_at = null, windows_owed_at = null where ask_id = $1`,
		resolved); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("clear the index marks of the settled ask %s: %v (%d rows)", resolved, err, tag.RowsAffected())
	}

	requested := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	approval := apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+approval+"/answer", map[string]any{
		"selected": []string{"Request changes"}, "text": "Say which cache the drain empties first.",
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer the approval request: status=%d body=%s", answered.Code, answered.Body.String())
	}
	apitest.EmbedWindowsAs(t, database, embedder.FakeEmbedder, "ask_part", "ask/"+approval, apitest.AngledVector(0.91, 6))

	belowFloor := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner.Key,
		"Which log do we trim when the disk fills?",
		"Trim the debug log first; the audit log is kept whole.", 0.1, 7)
	keeper := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner.Key,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.5, 8)
	apitest.ProcessAllPending(t, database, embedder)

	for _, ask := range []struct {
		what string
		id   string
	}{
		{"the unanswered question", unanswered}, {"the question answered with an option alone", optionOnly},
		{"the question answered with a blank text", blankText}, {"the resolved question", resolved},
		{"the request to approve a document", approval}, {"the question below the meaning floor", belowFloor},
		{"the question that qualifies", keeper},
	} {
		if windows := embeddedAskWindows(t, database, ask.id); windows == 0 {
			t.Fatalf("%s (%s) carries no embedded window; the case would prove nothing about the rule", ask.what, ask.id)
		}
	}
	if kind, state, _ := askStateAndAnswer(t, database, resolved); kind != "question" || state != "resolved" {
		t.Fatalf("the resolved ask = (%s, %s), want a resolved question", kind, state)
	}
	if !askWindowsHold(t, database, resolved, "the read buffer refills itself") {
		t.Fatalf("the resolved ask %s holds no window carrying its answer; "+
			"its state is then not what leaves it out of the offer", resolved)
	}
	if kind, state, text := askStateAndAnswer(t, database, approval); kind != "approval" || state != "answered" || text == "" {
		t.Fatalf("the approval ask = (%s, %s, answer text %q), want an answered approval carrying text", kind, state, text)
	}
	if _, _, text := askStateAndAnswer(t, database, blankText); strings.TrimSpace(text) != "" {
		t.Fatalf("the blank-text answer holds %q, want only whitespace", text)
	}

	suggestions := testserver.CrossProjectCheckHeld(t, deps, "XQUAL")
	if suggestions.Search != searchkit.RelatedMeaningAndKeywordsForTest || !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), target) {
		t.Fatalf("suggestions = %+v, want searched by meaning and keywords, listing %s", suggestions, target)
	}
	if ids := apitest.CrossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{keeper}) {
		t.Fatalf("offered %v, want the one answered question with text, %s, alone", ids, keeper)
	}
	t.Logf("measured: of seven asks of XANS, each carrying an embedded window, only %s (cosine 0.50) was offered; "+
		"the unanswered (0.95), option-only (0.94), blank-text (0.93), resolved (0.92) and approval (0.91) asks all "+
		"stood nearer and were left out, and the answered question at cosine 0.10 is under the %.2f floor",
		keeper, searchkit.SearchMeaningFloorForTest)
}

// An ask whose question and whose answer both match is offered once. Its parts are longer than
// one window holds (itemblocks.WindowTextChars is 1200), so it has more than one row of
// embeddings of kind ask_part and the leg must fold them to the ask; the case counts those rows
// first and fails below two, since a short ask makes one window and would pass without
// exercising the fold.
func TestCrossProjectRelatedOffersAnAskMatchedThroughTwoPartsOnce(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, Clock: clocktest.Held()})
	target, _, _, _ := testserver.CrossProjectAsker(t, handler, database, embedder, "XTWO")
	apitest.CreateSuggestionProject(t, handler, "XLONG")
	owner := apitest.CreateSearchIssue(t, handler, "XLONG", "Cache sizing review", "How each cache is sized.")
	question := "Which cache do we drop first when the backlog grows? " +
		strings.Repeat("The page cache holds the rendered pages a reader asks for most often. ", 20)
	answer := "Drop the page cache first. " +
		strings.Repeat("The index cache is dearer to rebuild, since every shard is read again. ", 20)
	if len(question) < itemblocks.WindowTextChars || len(answer) < itemblocks.WindowTextChars {
		t.Fatalf("the seeded question (%d chars) and answer (%d chars) must each be longer than a window of %d",
			len(question), len(answer), itemblocks.WindowTextChars)
	}
	offered := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner, question, answer, 0.9, 2)
	apitest.ProcessAllPending(t, database, embedder)

	windows := embeddedAskWindows(t, database, offered)
	if windows < 2 {
		t.Fatalf("the ask %s holds %d embedded ask_part window(s), want at least two: "+
			"one window would let the case pass without exercising the fold", offered, windows)
	}
	suggestions := testserver.CrossProjectCheckHeld(t, deps, "XTWO")
	if suggestions.Search != searchkit.RelatedMeaningAndKeywordsForTest || !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), target) {
		t.Fatalf("suggestions = %+v, want searched by meaning and keywords, listing %s", suggestions, target)
	}
	if ids := apitest.CrossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("offered %v, want the ask %s once", ids, offered)
	}
	t.Logf("measured: the ask %s holds %d windows of kind ask_part, each at cosine 0.90, and is offered once", offered, windows)
}

// Two qualifying answered questions of one issue are both offered: the leg offers asks, and
// nothing folds them to their owner the way the same-project items are folded.
func TestCrossProjectRelatedOffersTwoQualifyingAsksOfOneIssue(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, Clock: clocktest.Held()})
	target, _, _, _ := testserver.CrossProjectAsker(t, handler, database, embedder, "XPAIR")
	apitest.CreateSuggestionProject(t, handler, "XONE")
	owner := apitest.CreateSearchIssue(t, handler, "XONE", "Backlog drain review", "One issue, two settled questions.")
	first := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	second := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"Which buffer do we flush when the backlog grows?",
		"Flush the write buffer; the read buffer refills itself.", 0.8, 3)
	apitest.ProcessAllPending(t, database, embedder)

	suggestions := testserver.CrossProjectCheckHeld(t, deps, "XPAIR")
	if suggestions.Search != searchkit.RelatedMeaningAndKeywordsForTest || !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), target) {
		t.Fatalf("suggestions = %+v, want searched by meaning and keywords, listing %s", suggestions, target)
	}
	if ids := apitest.CrossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{first, second}) {
		t.Fatalf("offered %v, want both asks of %s: %s (0.90) then %s (0.80)", ids, owner, first, second)
	}
	for _, item := range suggestions.OtherProjects {
		if item.Owner.Key != owner || item.Owner.Project != "XONE" {
			t.Fatalf("the offered item %+v, want it owned by %s of XONE", item, owner)
		}
	}
	t.Logf("measured: both answered questions of %s were offered, at cosine 0.90 and 0.80", owner)
}

// At most two are offered, and they are the two nearest in meaning: four answered questions of
// the other project qualify, at cosine 0.90, 0.80, 0.70 and 0.60.
// If this test fails because it is brittle, delete it.
func TestCrossProjectRelatedOffersAtMostTwoAndTheNearest(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, Clock: clocktest.Held()})
	target, _, _, _ := testserver.CrossProjectAsker(t, handler, database, embedder, "XBEST")
	apitest.CreateSuggestionProject(t, handler, "XFOUR")
	owner := apitest.CreateSearchIssue(t, handler, "XFOUR", "Backlog questions", "Four settled questions.")
	questions := []struct {
		question, answer string
		similarity       float64
		axis             int
	}{
		{"When the backlog grows, which store do we empty first?", "Empty the page store first.", 0.9, 2},
		{"Which buffer do we flush when the backlog grows?", "Flush the write buffer first.", 0.8, 3},
		{"Which log do we trim when the backlog grows?", "Trim the debug log first.", 0.7, 4},
		{"Which shard do we move when the backlog grows?", "Move the coldest shard first.", 0.6, 5},
	}
	seeded := make([]string, 0, len(questions))
	for _, seed := range questions {
		seeded = append(seeded, testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
			seed.question, seed.answer, seed.similarity, seed.axis))
	}
	apitest.ProcessAllPending(t, database, embedder)

	suggestions := testserver.CrossProjectCheckHeld(t, deps, "XBEST")
	if suggestions.Search != searchkit.RelatedMeaningAndKeywordsForTest || !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), target) {
		t.Fatalf("suggestions = %+v, want searched by meaning and keywords, listing %s", suggestions, target)
	}
	if ids := apitest.CrossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, seeded[:searchkit.SuggestionOtherProjectCountForTest]) {
		t.Fatalf("offered %v, want the %d nearest of the four: %v", ids, searchkit.SuggestionOtherProjectCountForTest, seeded[:searchkit.SuggestionOtherProjectCountForTest])
	}
	t.Logf("measured: of four qualifying asks at cosine 0.90, 0.80, 0.70 and 0.60, the %d offered were the 0.90 and the 0.80",
		searchkit.SuggestionOtherProjectCountForTest)
}

// The leg reads the embedding the stage already made: one check whose cross-project item is
// offered costs exactly one query embedding, which is queryEmbeddingCalls calls of the embedder
// (queryEmbedders), so a leg that embedded again would double them. The check runs on the
// server's held clock (crossProjectCheckHeld), and so do the seed writes' checks
// (clocktest.Held), so each returns only once its meaning stage has embedded, and none embeds
// inside the count.
func TestCrossProjectRelatedMakesNoSecondEmbeddingCall(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, Clock: clocktest.Held()})
	testserver.CrossProjectAsker(t, handler, database, embedder, "XONCE")
	apitest.CreateSuggestionProject(t, handler, "XCALL")
	owner := apitest.CreateSearchIssue(t, handler, "XCALL", "Backlog runbook", "What to do when the backlog grows.")
	offered := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	apitest.ProcessAllPending(t, database, embedder)

	before := embedderCalls(embedder.FakeEmbedder)
	suggestions := testserver.CrossProjectCheckHeld(t, deps, "XONCE")
	calls := embedderCalls(embedder.FakeEmbedder) - before
	if ids := apitest.CrossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("offered %v, want %s: a check that offered nothing would say nothing about the call count", ids, offered)
	}
	if calls != queryEmbeddingCalls {
		t.Fatalf("the check called the embedder %d times, want one query embedding's %d: the leg reuses the stage's embedding", calls, queryEmbeddingCalls)
	}
	t.Logf("measured: one check that offered the ask %s cost %d calls of the embedder, one query embedding", offered, calls)
}

// With the embedder answering nothing inside the allowance, the check has no vector: it answers
// its keyword search's result, says the meaning search did not answer in time, and offers no
// answered question of another project.
//
// Production's meaning allowance is what ends the silent check's meaning search, on a fake clock
// the case moves: the embedder holds the check's call until its context ends, and the case moves
// the clock from the check's start to the meaning deadline the check armed, in one step, only once
// the keyword stage has answered. Before that deadline fires, a check that waits for it reads its
// clock twice, at its start and at the keyword stage's answer, which comes a database round trip
// after the term pick; the check's wait for its meaning deadline follows that pick. Its own
// allowance lies past that deadline on the same clock, which the case never moves to.
func TestCrossProjectRelatedWithoutAnEmbeddingOffersNothing(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "XQUIET")
	keyword := apitest.CreateSearchIssue(t, handler, "XQUIET", "Cache drop order for the backlog", "")
	apitest.CreateSuggestionProject(t, handler, "XSILENT")
	owner := apitest.CreateSearchIssue(t, handler, "XSILENT", "Backlog runbook", "What to do when the backlog grows.")
	offered := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	apitest.ProcessAllPending(t, database, embedder)
	if ids := apitest.CrossProjectItemIDs(testserver.CrossProjectCheckHeld(t, deps, "XQUIET").OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("offered %v while the embedder answered, want %s", ids, offered)
	}

	clock := clocktest.New(checkStart)
	var reads atomic.Int64
	silent := testserver.DirectServer(deps)
	api.ServerDepsForTest(silent).Clock = clocktest.WithNow(clock, func() time.Time {
		at := clock.Now()
		reads.Add(1)
		return at
	})
	called, release := embedder.Hold()
	testcleanup.Add(t, release)
	type checked struct {
		suggestions *displaymodel.Suggestions
		record      searchkit.RelatedRecordForTest
	}
	answered := make(chan checked, 1)
	go func() {
		suggestions, record := api.ServerRunRelatedCheckForTest(silent, core.WithHeldViewerForTest(context.Background(), apitest.EveryProjectViewer), testserver.CrossProjectInput("XQUIET"), checkStart)
		answered <- checked{suggestions: suggestions, record: record}
	}()
	testwait.Receive(t, "the check's call of the embedder", called)
	meaningDeadline := checkStart.Add(searchkit.RelatedMeaningAllowanceForTest)
	clock.AwaitArmedAt(t, "the check's meaning deadline", meaningDeadline)
	testwait.Until(t, "the keyword stage's answer, the check's second read of its clock", func() (int64, bool) {
		read := reads.Load()
		return read, read >= 2
	})
	clock.Set(meaningDeadline)
	check := testwait.Receive(t, "the check's answer once its clock reached the meaning deadline", answered)
	suggestions := check.suggestions
	if suggestions.Search != searchkit.RelatedKeywordsOnlyForTest ||
		suggestions.SearchNote != "meaning search did not answer within 3s" {
		t.Fatalf("suggestions = %+v, want the keyword result and the note that meaning search did not answer", suggestions)
	}
	if !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), keyword) {
		t.Fatalf("related = %+v, want the keyword match %s to stand", suggestions.Related, keyword)
	}
	if len(suggestions.OtherProjects) != 0 {
		t.Fatalf("offered %+v, want none: with no vector there is nothing to search another project by", suggestions.OtherProjects)
	}
}

// The cross-project query alone overrunning costs the check nothing but its own items: the
// answer holds the fused same-project items, says it searched by meaning and keywords, carries
// no cross-project item, and the check is recorded as made.
//
// The grace, and nothing later, ends the check's wait for the leg. The server runs production's
// meaning allowance and grace on a fake clock that stands still through the seeding, so the write's
// check starts at checkStart and arms its meaning deadline relatedMeaningAllowance after it. The
// write's search budget, which ends that wait too and in production ends before the grace, lies
// past the clock's one move (testServerOptions.writeSearchBudget). The case holds the write's
// leg until it releases it, whatever the leg's context does, so only the grace can end the check's
// wait for it: the check arms that grace crossProjectGrace after its start once the meaning stage
// has answered, and the case moves the clock from that start to the grace in one step, short of
// the meaning deadline. The write then answers, the check has ended the leg's context with the
// meaning deadline still ahead.
func TestCrossProjectRelatedQueryOverrunningKeepsTheOneProjectAnswer(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	clock := clocktest.New(checkStart)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, Clock: clock})
	held := newHeldCrossProjectRead(t)
	(*api.ServerBeforeCrossProjectReadForTest(served)) = held.Read
	target, _, host, _ := testserver.CrossProjectAsker(t, handler, database, embedder, "XSLOW")
	apitest.CreateSuggestionProject(t, handler, "XLATE")
	owner := apitest.CreateSearchIssue(t, handler, "XLATE", "Backlog runbook", "What to do when the backlog grows.")
	testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	apitest.ProcessAllPending(t, database, embedder)

	body, err := json.Marshal(map[string]any{"question": apitest.CrossProjectQuestion})
	if err != nil {
		t.Fatalf("encode the ask: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+host+"/asks", strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	request = request.WithContext(context.WithValue(request.Context(), heldReadKey{}, true))
	responded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		responded <- recorder
	}()
	leg := held.Next(t)
	grace, meaningDeadline := checkStart.Add(searchkit.CrossProjectGraceForTest), checkStart.Add(searchkit.RelatedMeaningAllowanceForTest)
	clock.AwaitArmedAt(t, "the check's grace for its cross-project leg", grace)
	clock.Set(grace)
	response := testwait.Receive(t, "the ask create's answer once its clock reached the grace", responded)
	created := apitest.CrossAdvice(t, "the ask create", response)
	if created.Outcome != searchkit.RelatedFoundForTest || created.Search != searchkit.RelatedMeaningAndKeywordsForTest || created.SearchNote != "" {
		t.Fatalf("suggestions = %+v, want found by meaning and keywords, with no note", created)
	}
	if !slices.Contains(apitest.RelatedOwnerKeys(created.Related), target) {
		t.Fatalf("related = %+v, want the fused same-project items, %s among them", created.Related, target)
	}
	if len(created.OtherProjects) != 0 || created.Missing != "" {
		t.Fatalf("suggestions = %+v, want no cross-project item and nothing missing", created)
	}
	rows := readRelatedCheckRows(t, database, "source_ask_id = $1", apitest.DecodeBody[model.Ask](t, response).ID)
	if len(rows) != 1 || rows[0].Outcome == searchkit.RelatedNotMadeForTest || rows[0].Reason != nil ||
		rows[0].Search == nil || *rows[0].Search != searchkit.RelatedMeaningAndKeywordsForTest {
		t.Fatalf("related_checks = %+v, want one row made, searched by meaning and keywords, with no reason", rows)
	}
	testwait.Receive(t, "the end of the leg's context", leg.ctx.Done())
	if err := leg.ctx.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("once the write answered, its leg's context read %v, want %v: the check did not end the leg when its grace ran out, with the meaning deadline %v still ahead",
			err, context.Canceled, meaningDeadline)
	}
	held.Release()
}

// A cross-project query that fails leaves the same answer, and records no reason: the leg is
// offered beside the check's own result and never decides it. The answer is the verdict, not how
// long the check waits on its meaning half: the server takes the test's give-up
// (meaningVerdictBound) for the check's bounds, so a busy machine does not answer the ask create
// by keywords alone.
func TestCrossProjectRelatedQueryFailingKeepsTheOneProjectAnswer(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Embedder: embedder, Clock: clocktest.Held(),
		RelatedBound: apitest.MeaningVerdictBound(t),
	})
	failing := &failingCrossProjectRead{}
	(*api.ServerBeforeCrossProjectReadForTest(served)) = failing.Read
	target, _, host, _ := testserver.CrossProjectAsker(t, handler, database, embedder, "XFAIL")
	apitest.CreateSuggestionProject(t, handler, "XBROKE")
	owner := apitest.CreateSearchIssue(t, handler, "XBROKE", "Backlog runbook", "What to do when the backlog grows.")
	testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	apitest.ProcessAllPending(t, database, embedder)

	failing.Fail(errors.New("the other projects' read failed"))
	response := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+host+"/asks", map[string]any{"question": apitest.CrossProjectQuestion}, "alice")
	created := apitest.CrossAdvice(t, "the ask create", response)
	if created.Outcome != searchkit.RelatedFoundForTest || created.Search != searchkit.RelatedMeaningAndKeywordsForTest || created.SearchNote != "" {
		t.Fatalf("suggestions = %+v, want found by meaning and keywords, with no note", created)
	}
	if !slices.Contains(apitest.RelatedOwnerKeys(created.Related), target) || len(created.OtherProjects) != 0 {
		t.Fatalf("suggestions = %+v, want the same-project items with %s among them and no cross-project item", created, target)
	}
	rows := readRelatedCheckRows(t, database, "source_ask_id = $1", apitest.DecodeBody[model.Ask](t, response).ID)
	if len(rows) != 1 || rows[0].Outcome == searchkit.RelatedNotMadeForTest || rows[0].Reason != nil {
		t.Fatalf("related_checks = %+v, want one row made, with no reason recorded", rows)
	}
}

type heldReadKey struct{}

type heldRead struct {
	ctx context.Context
}

type heldCrossProjectRead struct {
	reads    chan heldRead
	released chan struct{}
	free     sync.Once
}

func newHeldCrossProjectRead(t *testing.T) *heldCrossProjectRead {
	held := &heldCrossProjectRead{reads: make(chan heldRead, 1), released: make(chan struct{})}
	testcleanup.Add(t, held.Release)
	return held
}

func (h *heldCrossProjectRead) Read(ctx context.Context) error {
	if ctx.Value(heldReadKey{}) == nil {
		return nil
	}
	select {
	case h.reads <- heldRead{ctx: ctx}:
	default:
	}
	<-h.released
	return errors.New("the held cross-project read was released")
}

func (h *heldCrossProjectRead) Release() { h.free.Do(func() { close(h.released) }) }

func (h *heldCrossProjectRead) Next(t *testing.T) heldRead {
	t.Helper()
	return testwait.Receive(t, "the check's cross-project leg to come to its read", h.reads)
}

// The boundary: the same-project query answers inside the meaning allowance with less than the
// grace left. The check runs production's meaning allowance and grace on a fake clock the case
// moves, from checkStart. The embedder holds the check's call until the clock stands half a grace
// short of the meaning deadline, so the grace the check arms for its leg once the meaning stage has
// answered would end past that deadline, and the leg never answers on its own: only the meaning
// deadline can end the check's wait for the leg. The check had not answered while the clock stood
// short of the meaning deadline, its answer once the clock reached it is still meaning and keywords
// with the same-project items whole, and the leg's context was ended by that deadline: the grace
// was cut at it, not sooner and not later.
func TestCrossProjectRelatedAnswersWithLessThanTheGraceLeft(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	held := newHeldCrossProjectRead(t)
	clock := clocktest.New(checkStart)
	srv := testserver.DirectServer(deps)
	api.ServerDepsForTest(srv).Clock = clock
	(*api.ServerBeforeCrossProjectReadForTest(srv)) = held.Read
	target, _, _, _ := testserver.CrossProjectAsker(t, handler, database, embedder, "XEDGE")
	apitest.CreateSuggestionProject(t, handler, "XNEAR")
	owner := apitest.CreateSearchIssue(t, handler, "XNEAR", "Backlog runbook", "What to do when the backlog grows.")
	testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	apitest.ProcessAllPending(t, database, embedder)

	called, release := embedder.Hold()
	testcleanup.Add(t, release)
	marked := context.WithValue(context.Background(), heldReadKey{}, true)
	answered := testserver.CrossProjectCheckOnTheSide(marked, srv, "XEDGE")
	testwait.Receive(t, "the check's call of the embedder", called)
	meaningDeadline := checkStart.Add(searchkit.RelatedMeaningAllowanceForTest)
	clock.Advance(searchkit.RelatedMeaningAllowanceForTest - searchkit.CrossProjectGraceForTest/2)
	release()
	leg := held.Next(t)
	graceEnd := clock.Now().Add(searchkit.CrossProjectGraceForTest)
	clock.AwaitArmedAt(t, "the check's grace for its cross-project leg", graceEnd)
	select {
	case early := <-answered:
		t.Fatalf("the check answered %+v with its clock short of its meaning deadline, the leg held", early)
	default:
	}
	if err := leg.ctx.Err(); err != nil {
		t.Fatalf("the leg's context ended (%v) with the check's clock short of its meaning deadline", err)
	}
	clock.Set(meaningDeadline)
	suggestions := testwait.Receive(t, "the check's answer once its clock reached the meaning deadline", answered)
	if suggestions.Search != searchkit.RelatedMeaningAndKeywordsForTest || suggestions.SearchNote != "" {
		t.Fatalf("suggestions = %+v, want meaning and keywords: the stage answered inside its allowance", suggestions)
	}
	if !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), target) || len(suggestions.OtherProjects) != 0 {
		t.Fatalf("suggestions = %+v, want the same-project items whole, %s among them, and no cross-project item", suggestions, target)
	}
	testwait.Receive(t, "the end of the leg's context", leg.ctx.Done())
	if err := leg.ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("once the check answered, its leg's context read %v, want %v: the grace ended before the meaning deadline did",
			err, context.DeadlineExceeded)
	}
	held.Release()
}

// The statement filters the asks it must not offer rather than paging past them: two asks that
// do not qualify, one unanswered and one answered with no text, both stand nearer the question
// than the one that does, and the qualifying ask is still offered.
func TestCrossProjectRelatedFiltersNonQualifyingAsksRatherThanPagingPastThem(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, Clock: clocktest.Held()})
	target, _, _, _ := testserver.CrossProjectAsker(t, handler, database, embedder, "XDEPTH")
	apitest.CreateSuggestionProject(t, handler, "XABOVE")
	owner := apitest.CreateSearchIssue(t, handler, "XABOVE", "Backlog runbook", "What to do when the backlog grows.")
	nearer := apitest.CreateSearchAsk(t, handler, owner, "Which queue do we drain first at peak?", "Yes", "No")
	apitest.EmbedWindowsAs(t, database, embedder.FakeEmbedder, "ask_part", "ask/"+nearer, apitest.AngledVector(0.95, 2))
	textFree := apitest.CreateSearchAsk(t, handler, owner, "Do we drain the queue nightly?", "Yes", "No")
	apitest.AnswerSearchAsk(t, handler, textFree, map[string]any{"selected": []string{"Yes"}})
	apitest.EmbedWindowsAs(t, database, embedder.FakeEmbedder, "ask_part", "ask/"+textFree, apitest.AngledVector(0.94, 3))
	offered := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.4, 4)
	apitest.ProcessAllPending(t, database, embedder)

	suggestions := testserver.CrossProjectCheckHeld(t, deps, "XDEPTH")
	if suggestions.Search != searchkit.RelatedMeaningAndKeywordsForTest || !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), target) {
		t.Fatalf("suggestions = %+v, want searched by meaning and keywords, listing %s", suggestions, target)
	}
	if ids := apitest.CrossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("offered %v, want %s, which stands behind two asks the leg must not offer", ids, offered)
	}
	t.Logf("measured: the unanswered ask (cosine 0.95) and the ask answered with no text (0.94) both stand above %s (0.40), "+
		"which the leg still offers; the statement asks for %d rows (contracts.SearchKindDepth) and filters those two "+
		"inside its candidate window rather than paging past them",
		offered, contracts.SearchKindDepth)
}

// TestALongQueueNamesNoHiddenItem: with the search items worker stopped and 1,000 rows and more
// waiting for it, a question's check names no item its reader may not read, though search_items and
// the vectors still hold each as the worker last wrote it. Three items match closer than any the
// reader may read: an answered question of a project bob never reads, one of a project he then
// loses, and a comment that is then deleted. The near-copy gate refuses his copy of an issue that
// still waits in the queue, and names that issue alone. The server is marked as running a worker,
// so no read drains the queue.
func TestALongQueueNamesNoHiddenItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const waiting = 1000
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	options := testserver.NearCopyVerdictOptions(t)
	options.Embedder, options.RelatedBound, options.SearchItemsWorkerRuns = embedder, apitest.MeaningVerdictBound(t), true
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, options)
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	question := func(project, text string, similarity float64, axis int) string {
		t.Helper()
		apitest.CreateSuggestionProject(t, handler, project)
		return testserver.SeedAnsweredQuestion(t, handler, database, embedder, apitest.CreateSearchIssue(t, handler, project, "Backlog runbook", "What to do when the backlog grows."),
			text, "The page store.", similarity, axis)
	}
	hide := func(project string) {
		t.Helper()
		apitest.AccessWrite(t, database, "give "+project+" to alice and make it private", func(tx pgx.Tx) error {
			by := model.Actor{Kind: "user", ID: "alice"}
			if _, _, err := access.SetOwner(ctx, tx, deps.Events, project, "alice", by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(ctx, tx, deps.Events, project, model.ProjectPrivate, by)
			return err
		})
	}
	never := question("XNEVER", "Which cache do we drop when the backlog grows?", 0.98, 2)
	lost := question("XLOST", "Which store do we empty first when the backlog grows?", 0.97, 3)
	hide("XNEVER")
	apitest.CreateSuggestionProject(t, handler, "XLONG")
	readable := apitest.CreateSearchIssue(t, handler, "XLONG", "Backlog planning", "Notes.")
	embedder.Vectors[apitest.IssueEmbeddingText("Backlog planning", "Notes.")] = apitest.AngledVector(0.8, 4)
	host := apitest.CreateSearchIssue(t, handler, "XLONG", "Harbour lantern rota", "")
	comment := apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "comment on "+host, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+host+"/comments",
		map[string]any{"body": "Drop the page cache first when the backlog grows."}, "alice"), http.StatusCreated)).ID
	apitest.EmbedWindowsAs(t, database, embedder.FakeEmbedder, "comment_block", "comment/"+comment, apitest.AngledVector(0.96, 5))
	apitest.ProcessAllPending(t, database, embedder)
	apitest.DrainSearchItems(t, ctx, database)
	named := func() []string {
		t.Helper()
		offered := apitest.CrossRouteSuggestions(t, "bob's question", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/XLONG/related",
			map[string]any{"title": apitest.CrossProjectQuestion}, "bob"))
		return apitest.CrossProjectItemIDs(slices.Concat(offered.Related, offered.OtherProjects))
	}
	if got := named(); !slices.Contains(got, readable) || !slices.Contains(got, comment) || !slices.Contains(got, lost) || slices.Contains(got, never) {
		t.Fatalf("control: with every item taken bob's question names %v, want %s, %s and %s and not %s", got, readable, comment, lost, never)
	}

	original := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, apitest.DuplicateCopyBody("XLONG")))
	apitest.SeedExec(t, database, "rows that wait for the worker",
		`insert into search_items_queue (kind, item_id) select 'comment', gen_random_uuid()::text from generate_series(1, $1)`, waiting)
	apitest.WantStatus(t, "delete the comment", apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, "alice"), http.StatusOK)
	hide("XLOST")
	if got := named(); !slices.Contains(got, readable) || slices.Contains(got, comment) || slices.Contains(got, lost) || slices.Contains(got, never) {
		t.Errorf("with the queue long bob's question names %v, want %s and none of the deleted %s, %s of the lost XLOST and %s of XNEVER",
			got, readable, comment, lost, never)
	}
	refusal := apitest.RequireDuplicateRefusal(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", apitest.DuplicateCopyBody("XLONG"), "bob"))
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Key != original.Key {
		t.Errorf("with the queue long the gate names %+v, want %s alone, which still waits in the queue", refusal.Candidates, original.Key)
	}
	var rows int
	var deletionWaits, commentHeld bool
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from search_items_queue),
		       exists (select from search_items_queue where kind = 'comment' and item_id = $1),
		       exists (select from search_items where kind = 'comment' and id = $1 and length(search) > 0)`, comment).Scan(&rows, &deletionWaits, &commentHeld); err != nil ||
		rows < waiting || !deletionWaits || !commentHeld {
		t.Errorf("control: after the reads %d rows wait, the deletion among them %t, and search_items holds the comment's words %t (%v), want %d or more and both",
			rows, deletionWaits, commentHeld, err, waiting)
	}
}
