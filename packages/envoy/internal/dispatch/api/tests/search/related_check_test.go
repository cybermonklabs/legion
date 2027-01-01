//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveSearch "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func issueSuggestions(t *testing.T, what string, response *httptest.ResponseRecorder) apitest.TestSuggestions {
	t.Helper()
	var envelope struct {
		Advice *apitest.TestAdvisedSuggestions `json:"advice"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
	if envelope.Advice == nil || envelope.Advice.Suggestions == nil {
		t.Fatalf("%s: advice.suggestions missing: %s", what, response.Body.String())
	}
	return *envelope.Advice.Suggestions
}

type relatedCheckRow struct {
	Project      string
	SourceKind   string
	SourceIssue  *string
	SourceAsk    *string
	ActorKind    string
	ActorID      string
	Outcome      string
	Search       *string
	Reason       *string
	Terms        []string
	KeywordMS    *int
	MeaningMS    *int
	TotalMS      int
	RelatedCount int
}

func readRelatedCheckRows(t *testing.T, database *store.Store, where string, args ...any) []relatedCheckRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select project_key, source_kind, source_issue_key, source_ask_id::text, actor_kind, actor_id, outcome, search,
		       reason, terms, keyword_ms, meaning_ms, total_ms, related_count
		  from related_checks where `+where+` order by created_at`, args...)
	if err != nil {
		t.Fatalf("read related_checks: %v", err)
	}
	defer rows.Close()
	var found []relatedCheckRow
	for rows.Next() {
		var row relatedCheckRow
		if err := rows.Scan(&row.Project, &row.SourceKind, &row.SourceIssue, &row.SourceAsk, &row.ActorKind, &row.ActorID,
			&row.Outcome, &row.Search, &row.Reason, &row.Terms, &row.KeywordMS, &row.MeaningMS, &row.TotalMS, &row.RelatedCount); err != nil {
			t.Fatalf("scan related_checks: %v", err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read related_checks: %v", err)
	}
	return found
}

func seedRelatedVectors(t *testing.T, database *store.Store, embedder embed.Embedder, keys []string, vectors [][]float32) {
	t.Helper()
	literals := make([]string, len(vectors))
	for i, vector := range vectors {
		literals[i] = embed.Literal(vector)
	}
	tag, err := database.Pool.Exec(t.Context(), `
		update embeddings e
		   set embedding = v.embedding::vector, model = $3, embedded_hash = e.content_hash, embedded_at = now()
		  from unnest($1::text[], $2::text[]) as v(key, embedding)
		 where e.kind = 'issue' and e.id = v.key
	`, keys, literals, embedder.Identity())
	if err != nil || tag.RowsAffected() != int64(len(keys)) {
		t.Fatalf("seed %d issue vectors: updated %d, error %v", len(keys), tag.RowsAffected(), err)
	}
}

// TestAnAskInAListedProjectWhoseCountIsCutStillNamesItsRelatedItems: the live count of a listed
// project ends at its own limit, well before the check's allowance, and the check goes on with words
// that no count weighed.
func TestAnAskInAListedProjectWhoseCountIsCutStillNamesItsRelatedItems(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Clock: clocktest.Held(), Store: apitest.ReopenForCutCounts(t, storetest.Open(t)),
	})
	apitest.CreateSuggestionProject(t, handler, "CUTASK")
	related := apitest.CreateSearchIssue(t, handler, "CUTASK", "Zymurgy ledger totals", "")
	owner := apitest.CreateSearchIssue(t, handler, "CUTASK", "Harbour rota", "")
	apitest.DrainSearchItems(t, t.Context(), database)
	if err := database.RecountSearchWordCounts(t.Context(), "CUTASK"); err != nil {
		t.Fatalf("list CUTASK for a recount: %v", err)
	}
	apitest.CutListedCounts(t, database, "")
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+owner+"/asks", map[string]any{
		"question": "Which zymurgy ledger is right?",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", response.Code, response.Body.String())
	}
	suggestions := apitest.DecodeBody[apitest.TestAskWithSuggestions](t, response).Advice.Suggestions
	if suggestions.Outcome != searchkit.RelatedFoundForTest || apitest.RelatedIndex(suggestions.Related, related) != 0 {
		t.Fatalf("suggestions = %+v, want %s found", suggestions, related)
	}
}

// One word every item of the project shares and words only one item holds: the check searches
// for the rare words, so it lists that one item and none of the thirty that share only the common
// word. The old query ORed every word of the text and listed common-word matches beside it.
func TestRelatedCheckListsTheRareWordMatchNotTheCommonWordMatches(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "RARE")
	titles := make([]string, 30)
	for index := range titles {
		titles[index] = fmt.Sprintf("Dashboard tile quo%c%cvex", 'a'+index/26, 'a'+index%26)
	}
	keys := apitest.SeedRelatedTitles(t, database, "RARE", append(titles, "Dashboard ledger for zymurgy batches"))
	common, target := keys[:len(titles)], keys[len(titles)]

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "RARE", "title": "Zymurgy ledger totals are wrong on the dashboard", "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	suggestions := issueSuggestions(t, "the new issue", response)
	if len(suggestions.Related) != 1 || apitest.RelatedIndex(suggestions.Related, target) != 0 {
		t.Fatalf("related = %+v, want %s alone, none of the issues sharing only \"dashboard\" (%v)", suggestions.Related, target, common[:3])
	}
	if suggestions.Outcome != "found" || suggestions.Search != "keywords_only" || suggestions.SearchNote != "meaning search is off on this server" {
		t.Fatalf("suggestions = %+v, want found, keywords only, because meaning search is off", suggestions)
	}
	if !strings.Contains(suggestions.SearchQuery, "Zymurgy") || !strings.Contains(suggestions.SearchQuery, "ledger") ||
		strings.Contains(strings.ToLower(suggestions.SearchQuery), "dashboard") {
		t.Fatalf("search_query = %q, want the rare words as the title spells them and not the common one", suggestions.SearchQuery)
	}
}

// An item holding three of the text's rare words once each is listed above one repeating a
// fourth, as rare, eight times, by both of the check's queries: an item ranks by the summed idf
// of the chosen words it holds, where ts_rank_cd's cover density counted every repetition and
// listed the repeater first. The meaning stage answers here with no item near the text's
// meaning, so its order is its keyword arms'.
func TestRelatedCheckRanksMoreChosenWordsAboveOneRepeated(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "COORD")
	titles := []string{strings.Repeat("Marmot ", 8), "Zymurgy ledger quokka"}
	for index := range 5 {
		titles = append(titles, fmt.Sprintf("Unrelated filler issue %d", index))
	}
	keys := apitest.SeedRelatedTitles(t, database, "COORD", titles)
	repeater, holder := keys[0], keys[1]
	for _, stage := range []struct {
		name     string
		embedder embed.Embedder
		search   string
	}{
		{"keywords only", nil, "keywords_only"},
		{"meaning and keywords", &apitest.FakeEmbedder{}, "meaning_and_keywords"},
	} {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			deps := deps
			deps.Embedder = stage.embedder
			suggestions := awaitRelatedCheck(t, testserver.DirectServer(deps),
				*searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "COORD", Text: "Zymurgy ledger quokka marmot", Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
			if suggestions.Search != stage.search {
				t.Fatalf("suggestions = %+v, want searched by %s", suggestions, stage.search)
			}
			if got := apitest.RelatedOwnerKeys(suggestions.Related); !slices.Equal(got, []string{holder, repeater}) {
				t.Fatalf("related = %v, want %s (three chosen words once each) above %s (one chosen word eight times)", got, holder, repeater)
			}
		})
	}
}

func TestRelatedCheckOrdersItemsOfEqualCoordinationByDateThenID(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "TIED")
	keys := apitest.SeedRelatedTitles(t, database, "TIED", []string{
		strings.Repeat("Zymurgy ledger ", 4), "Zymurgy notes for the autumn ledger", "Zymurgy notes for the winter ledger",
	})
	older, first, second := keys[0], keys[1], keys[2]
	apitest.SeedExec(t, database, "date TIED's issues", `
		update issues set updated_at = timestamptz '2026-12-01 12:00:00Z' - case when key = $1 then interval '1 day' else interval '0' end
		 where project_key = 'TIED'`, older)
	for _, stage := range []struct {
		name     string
		embedder embed.Embedder
		search   string
	}{
		{"keywords only", nil, "keywords_only"},
		{"meaning and keywords", &apitest.FakeEmbedder{}, "meaning_and_keywords"},
	} {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			deps := deps
			deps.Embedder = stage.embedder
			suggestions := awaitRelatedCheck(t, testserver.DirectServer(deps),
				*searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "TIED", Text: "Zymurgy ledger", Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
			if suggestions.Search != stage.search {
				t.Fatalf("suggestions = %+v, want searched by %s", suggestions, stage.search)
			}
			if got, want := apitest.RelatedOwnerKeys(suggestions.Related), []string{first, second, older}; !slices.Equal(got, want) {
				t.Fatalf("related = %v, want %v: each holds both words, %s and %s changed at one time, and %s a day before them", got, want, first, second, older)
			}
		})
	}
}

func meaningServer(t *testing.T, embedder *apitest.FakeEmbedder) (http.Handler, *store.Store, *api.ServerForTest) {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	return handler, database, testserver.DirectServer(deps)
}

func onHeldClock(srv *api.ServerForTest) *api.ServerForTest {
	api.ServerDepsForTest(srv).Clock = clocktest.Held()
	return srv
}

type heldQueryEmbedder struct {
	*apitest.FakeEmbedder
	called chan context.Context
}

func (e *heldQueryEmbedder) Embed(ctx context.Context, _ []string, _ embed.InputType) ([][]float32, error) {
	select {
	case e.called <- ctx:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// An item whose meaning matches and which holds none of the text's words is found by the meaning
// search, and the result says it searched by meaning and keywords.
func TestRelatedCheckMeaningListsASameMeaningItemWithNoSharedWord(t *testing.T) {
	t.Parallel()
	const title, spec = "Nightly backups overrun their window", "The backup job runs past six in the morning."
	const text = "Archive snapshots finish late"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(title, spec): apitest.AngledVector(0.9, 2),
		text:                                    apitest.QueryVector(),
	}}
	handler, database, srv := meaningServer(t, embedder)
	apitest.CreateSuggestionProject(t, handler, "MEAN")
	key := apitest.CreateSearchIssue(t, handler, "MEAN", title, spec)
	apitest.ProcessAllPending(t, database, embedder)

	suggestions := awaitRelatedCheck(t, onHeldClock(srv), *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "MEAN", Text: text, Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	if suggestions.Outcome != "found" || suggestions.Search != "meaning_and_keywords" || suggestions.SearchNote != "" {
		t.Fatalf("suggestions = %+v, want found by meaning and keywords", suggestions)
	}
	if !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), key) {
		t.Fatalf("related = %+v, want %s, which means the same and shares no word", suggestions.Related, key)
	}
}

// The same item behind a full page of keyword matches. The check pages suggestionSearchDepth
// rows, and ten items each holding one chosen word of the text fill it; the eleventh item holds
// no word of the text at all and only means the same. It is listed because the check scores its
// two legs by the rank each gave a row (relatedFusedSQL), under which the meaning leg's first
// row stands level with the keyword leg's first row. Scored by search's weighted sum
// (searchFusedSQL) the check cannot list it: that sum weighs the keyword leg's coordination
// (relatedKeywordCoordination), a sum of BM25 idf worth about two for one matched lexeme, against
// a cosine worth at most searchMeaningWeight, so each of the ten outscores the meaning-only item
// several times over and takes a place in the page ahead of it.
//
// The keyword-only run first is what says the page really is crowded: every item it lists is one
// of the ten, so the meaning-only item is reached by the meaning leg and by nothing else.
func TestRelatedCheckMeaningListsASameMeaningItemBehindAFullKeywordPage(t *testing.T) {
	t.Parallel()
	const title, spec = "Nightly backups overrun their window", "The backup job runs past six in the morning."
	words := make([]string, searchkit.SuggestionSearchDepthForTest)
	for index := range words {
		words[index] = fmt.Sprintf("zymur%cvex", 'a'+index)
	}
	text := "Archive snapshots finish late " + strings.Join(words, " ")
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(title, spec): apitest.AngledVector(0.9, 2),
		text:                                    apitest.QueryVector(),
	}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, Clock: clocktest.Held()})
	srv := testserver.DirectServer(deps)
	apitest.CreateSuggestionProject(t, handler, "CROWD")
	titles := make([]string, len(words))
	vectors := make([][]float32, len(words))
	for index, word := range words {
		titles[index] = fmt.Sprintf("Filler %d holding %s", index, word)
		vectors[index] = apitest.DefaultVector()
	}
	crowd := apitest.SeedRelatedTitles(t, database, "CROWD", titles)
	seedRelatedVectors(t, database, embedder, crowd, vectors)
	key := apitest.CreateSearchIssue(t, handler, "CROWD", title, spec)
	apitest.ProcessAllPending(t, database, embedder)

	crowded := awaitRelatedCheck(t, srv, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "CROWD", Text: text, KeywordsOnly: true, Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	if crowded.Outcome != "found" || crowded.Search != "keywords_only" || len(crowded.Related) != searchkit.SuggestionRelatedCountForTest {
		t.Fatalf("the keyword-only check = %+v, want %d items found by keywords only", crowded, searchkit.SuggestionRelatedCountForTest)
	}
	for _, owner := range apitest.RelatedOwnerKeys(crowded.Related) {
		if !slices.Contains(crowd, owner) {
			t.Fatalf("the keyword-only check listed %s, want only the %d issues each holding a chosen word (%v): "+
				"its page is not crowded, so the meaning run below would decide nothing", owner, len(crowd), crowd)
		}
	}

	suggestions := awaitRelatedCheck(t, srv, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "CROWD", Text: text, Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	if suggestions.Outcome != "found" || suggestions.Search != "meaning_and_keywords" || suggestions.SearchNote != "" {
		t.Fatalf("suggestions = %+v, want found by meaning and keywords", suggestions)
	}
	if !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), key) {
		t.Fatalf("related = %v, want %s, which means the same and shares no word, among them though %d items each share one",
			apitest.RelatedOwnerKeys(suggestions.Related), key, len(crowd))
	}
}

// The meaning stage runs the exclusion too, in the statement it reads the index with: ten
// excluded issues nearer the text than the keeper fill the window the page takes
// (suggestionSearchDepth rows), and the check still finds the keeper and still says it searched
// by meaning and keywords. Left out after the page instead, the ten take every place in it and
// the keeper, eleventh by vector, is never seen (INFRA-1160).
func TestRelatedCheckMeaningLeavesExcludedIssuesOutOfItsWindow(t *testing.T) {
	t.Parallel()
	const text = "Archive snapshots finish late"
	const keeperTitle = "Our own nightly backup cousin"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{text: apitest.QueryVector()}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	deps.Embedder = embedder
	srv := testserver.DirectServer(deps)
	apitest.CreateSuggestionProject(t, handler, "MWIN")
	titles, vectors := relatedVectorCrowd(searchkit.SuggestionSearchDepthForTest)
	keys := apitest.SeedRelatedTitles(t, database, "MWIN", append(titles, keeperTitle))
	seedRelatedVectors(t, database, embedder, keys, append(vectors, relatedArcVector(0.8)))
	excluded, keeper := keys[:len(titles)], keys[len(titles)]
	crowded := awaitRelatedCheck(t, srv, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "MWIN", Text: text, Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	if crowded.Outcome != searchkit.RelatedFoundForTest || crowded.Search != searchkit.RelatedMeaningAndKeywordsForTest ||
		crowded.SearchNote != "" || len(crowded.Related) != searchkit.SuggestionRelatedCountForTest {
		t.Fatalf("the check with nothing excluded = %+v, want %d nearer issues found by meaning and keywords: an empty keyword fallback would prove nothing about the meaning window", crowded, searchkit.SuggestionRelatedCountForTest)
	}
	if owners := apitest.RelatedOwnerKeys(crowded.Related); slices.Contains(owners, keeper) {
		t.Fatalf("related owners with nothing excluded = %v, want %s behind the %d nearer issues", owners, keeper, len(excluded))
	}
	suggestions := awaitRelatedCheck(t, srv, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "MWIN", Text: text, ExcludeIssues: excluded, Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	if suggestions.Outcome != "found" || suggestions.Search != "meaning_and_keywords" {
		t.Fatalf("suggestions = %+v, want found by meaning and keywords", suggestions)
	}
	if got := apitest.RelatedOwnerKeys(suggestions.Related); !slices.Equal(got, []string{keeper}) {
		t.Fatalf("related owners = %v, want %s alone, the one issue the check does not leave out", got, keeper)
	}
}

// A failing embedder leaves the check its keyword search, and the result says so and why.
func TestRelatedCheckMeaningEmbedderFailingSearchesByKeywordsOnly(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Err: errors.New("model service throttled")}
	handler, _, srv := meaningServer(t, embedder)
	apitest.CreateSuggestionProject(t, handler, "MFAIL")
	key := apitest.CreateSearchIssue(t, handler, "MFAIL", "Nightly backups overrun their window", "")

	suggestions := awaitRelatedCheck(t, onHeldClock(srv), *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "MFAIL", Text: "Nightly snapshots finish late", Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	if suggestions.Outcome != "found" || suggestions.Search != "keywords_only" ||
		suggestions.SearchNote != "the text could not be embedded for meaning search" {
		t.Fatalf("suggestions = %+v, want found by keywords only, the embedding having failed", suggestions)
	}
	if !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), key) {
		t.Fatalf("related = %+v, want %s from the keyword search", suggestions.Related, key)
	}
}

// A held embedder ends at the meaning deadline, not at the check's later allowance.
// The embedding's own deadline falls after the meaning deadline, so the fake clock arms no timer
// for it and the embedder exposes its context.
func TestRelatedCheckMeaningEmbedderPastThreeSecondsSearchesByKeywordsOnly(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "MSLOW")
	key := apitest.CreateSearchIssue(t, handler, "MSLOW", "Nightly backups overrun their window", "")
	srv := testserver.DirectServer(deps)
	embedder := &heldQueryEmbedder{FakeEmbedder: &apitest.FakeEmbedder{}, called: make(chan context.Context, queryEmbeddingCalls)}
	api.ServerDepsForTest(srv).Embedder = embedder
	clk := clocktest.New(apitest.FakeClockEpoch)
	api.ServerDepsForTest(srv).Clock = clk
	request, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := apitest.FakeClockEpoch.Add(-time.Second)
	answered := make(chan *displaymodel.Suggestions, 1)
	go func() {
		answer, _ := api.ServerRunRelatedCheckForTest(srv, core.WithHeldViewerForTest(request, apitest.EveryProjectViewer), *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "MSLOW", Text: "Nightly snapshots finish late", Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}), started)
		answered <- answer
	}()
	embedding := testwait.Receive(t, "the meaning stage to call the embedder", embedder.called)
	meaningEnd := started.Add(searchkit.RelatedMeaningAllowanceForTest)
	embedEnd := apitest.FakeClockEpoch.Add(searchkit.SearchEmbedTimeoutForTest)
	defer clk.Set(embedEnd)
	if !embedEnd.After(meaningEnd) {
		t.Fatalf("the embedding's own deadline %v is not after the meaning deadline %v", embedEnd, meaningEnd)
	}
	clk.AwaitArmed(t, "the check and meaning deadlines", 2)
	clk.Set(meaningEnd.Add(-time.Nanosecond))
	if err := embedding.Err(); err != nil {
		t.Fatalf("embedding ended before the meaning deadline: %v", err)
	}
	select {
	case early := <-answered:
		t.Fatalf("check answered before the meaning deadline: %+v", early)
	default:
	}
	armed, moved := clk.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
		return meaningEnd, slices.ContainsFunc(armed, meaningEnd.Equal)
	})
	if !moved {
		t.Fatalf("armed deadlines before the meaning deadline = %v, want the meaning deadline %v armed", armed, meaningEnd)
	}
	testwait.Receive(t, "the meaning deadline to end the embedding before its own timer fires", embedding.Done())
	if err := embedding.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("embedding context ended with %v, want deadline exceeded at the meaning deadline", err)
	}
	suggestions := testwait.Receive(t, "the keyword fallback once the meaning deadline passed", answered)
	if suggestions.Outcome != "found" || suggestions.Search != "keywords_only" ||
		suggestions.SearchNote != "meaning search did not answer within 3s" {
		t.Fatalf("suggestions = %+v, want found by keywords only, meaning search having run out of time", suggestions)
	}
	if !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), key) {
		t.Fatalf("related = %+v, want %s from the keyword search", suggestions.Related, key)
	}
}

func moveToRelatedAllowance(t *testing.T, clk *clocktest.Fake, allowance time.Duration) time.Time {
	t.Helper()
	end := apitest.FakeClockEpoch.Add(allowance)
	clk.AwaitArmedAt(t, "the related check's allowance", end)
	clk.Set(end)
	return end
}

func checkOnTheSide(srv *api.ServerForTest, ctx context.Context, input searchkit.RelatedInputForTest) <-chan *displaymodel.Suggestions {
	answered := make(chan *displaymodel.Suggestions, 1)
	go func() {
		if viewer, err := input.Viewer(ctx); err == nil {
			ctx = core.WithHeldViewerForTest(ctx, viewer)
		}
		answered <- api.ServerRelatedCheckForTest(srv, ctx, input)
	}()
	return answered
}

func awaitRelatedCheck(t *testing.T, srv *api.ServerForTest, input searchkit.RelatedInputForTest) *displaymodel.Suggestions {
	t.Helper()
	return testwait.Receive(t, "the related check to answer", checkOnTheSide(srv, t.Context(), input))
}

func relatedArcVector(angle float64) []float32 { return apitest.AngledVector(math.Cos(angle), 1) }

func relatedVectorCrowd(count int) ([]string, [][]float32) {
	titles := make([]string, count)
	vectors := make([][]float32, count)
	for i := range titles {
		titles[i] = fmt.Sprintf("Crowded neighbour %d", i)
		vectors[i] = relatedArcVector(0.005 * float64(i+1))
	}
	return titles, vectors
}

// pgvector's HNSW index hands back hnsw.ef_search nearest vectors (40 by default) before the
// project filter runs. Sixty vectors of another project nearer than the project's own item fill
// those 40, so without the check's wider ef_search the item is never seen. The vectors lie on one
// arc from the query, so the index's graph links each to its neighbours along it and a wide
// enough walk reaches them all; vectors that are all equally far from each other leave some
// unreachable in a graph this small. The check's server here runs with sequential scans and sorts
// made costly, as a corpus large enough for the planner to choose the index does on its own:
// a handful of test rows is otherwise read whole and sorted exactly. The pool copies the shared
// pool's configuration, so it runs without JIT, which the disabled plans' inflated costs would
// otherwise spend seconds compiling (store's sessionSettings).
func TestRelatedCheckMeaningFindsAProjectsItemBeyondOtherProjectsNearerVectors(t *testing.T) {
	t.Parallel()
	const text = "Find what this is about"
	const nearer = 60
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{text: apitest.QueryVector()}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "CROWD")
	apitest.CreateSuggestionProject(t, handler, "MINE")
	titles, vectors := relatedVectorCrowd(nearer)
	crowd := apitest.SeedRelatedTitles(t, database, "CROWD", titles)
	seedRelatedVectors(t, database, embedder, crowd, vectors)
	mine := apitest.SeedRelatedTitles(t, database, "MINE", []string{"Our own distant cousin"})
	seedRelatedVectors(t, database, embedder, mine, [][]float32{relatedArcVector(0.8)})
	own := mine[0]

	indexStore := storetest.Reopened(t, deps.Store, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["enable_seqscan"] = "off"
		config.ConnConfig.RuntimeParams["enable_sort"] = "off"
	})
	indexDeps := deps
	indexDeps.Store = indexStore
	indexDeps.Embedder = embedder

	suggestions := awaitRelatedCheck(t, testserver.DirectServer(indexDeps), *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "MINE", Text: text, Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	if suggestions.Search != "meaning_and_keywords" {
		t.Fatalf("suggestions = %+v, want the meaning search to have answered", suggestions)
	}
	if !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), own) {
		t.Fatalf("related = %+v, want %s, the project's own nearest item behind %d nearer vectors of another project", suggestions.Related, own, nearer)
	}
}

// A keyword stage held past the allowance answers that the check was not made, for time, and the
// check is recorded so.
func TestRelatedCheckBoundsPastTheAllowanceIsNotMadeAndRecorded(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "STUCK")
	apitest.CreateSearchIssue(t, handler, "STUCK", "Quarterly zymurgy ledger drifts", "")
	source := apitest.CreateSearchIssue(t, handler, "STUCK", "Zymurgy ledger totals drift", "")
	apitest.DrainSearchItems(t, context.Background(), database)
	srv := testserver.DirectServer(deps)
	(*api.ServerSuggestionTimeoutForTest(srv)) = 500 * time.Millisecond
	clk := clocktest.New(apitest.FakeClockEpoch)
	api.ServerDepsForTest(srv).Clock = clk

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table search_items in access exclusive mode"); err != nil {
		t.Fatalf("lock search_items: %v", err)
	}
	answered := checkOnTheSide(srv, t.Context(), *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{
		Project: "STUCK", Text: "Zymurgy ledger totals drift", Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer),
		Source: *searchkit.NewSuggestionSourceForTest(core.SuggestionSourceFieldsForTest{Kind: "issue", IssueKey: source, Actor: model.Actor{Kind: "user", ID: "alice"}}),
		Record: true,
	}))
	apitest.WaitForDatabaseLocks(t, lockTx, 1)
	moveToRelatedAllowance(t, clk, (*api.ServerSuggestionTimeoutForTest(srv)))
	suggestions := testwait.Receive(t, "the check's answer once its allowance ran out", answered)
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	if suggestions.Outcome != "not_made" || suggestions.Missing != "the search behind it did not answer within 500ms" ||
		suggestions.Search != "" || len(suggestions.Related) != 0 {
		t.Fatalf("suggestions = %+v, want not made, the search not having answered within the allowance", suggestions)
	}
	rows := readRelatedCheckRows(t, database, "source_issue_key = $1 and reason = 'timeout'", source)
	if len(rows) != 1 {
		t.Fatalf("related_checks timeout rows for %s = %+v, want one", source, rows)
	}
	row := rows[0]
	if row.Outcome != "not_made" || row.Search != nil || row.KeywordMS != nil || row.TotalMS < 500 || row.RelatedCount != 0 ||
		row.Project != "STUCK" || row.SourceKind != "issue" || row.ActorID != "alice" {
		t.Fatalf("related_checks row = %+v (search %q, keyword_ms set %t), want a not-made issue check that took the 500ms allowance", row, core.DerefForTest(row.Search), row.KeywordMS != nil)
	}
}

// A check whose request goes away while its keyword stage is held, long before its allowance
// ends, is not made because the request ended, and is recorded as cancelled: it did not run out of
// time, so the records route must not count it as skipped for time.
func TestRelatedCheckBoundsARequestThatEndsFirstIsRecordedCancelled(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "GONE")
	apitest.CreateSearchIssue(t, handler, "GONE", "Quarterly zymurgy ledger drifts", "")
	source := apitest.CreateSearchIssue(t, handler, "GONE", "Zymurgy ledger totals drift", "")
	apitest.DrainSearchItems(t, context.Background(), database)
	srv := testserver.DirectServer(deps)

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table search_items in access exclusive mode"); err != nil {
		t.Fatalf("lock search_items: %v", err)
	}
	request, endRequest := context.WithCancel(context.Background())
	defer endRequest()
	answered := checkOnTheSide(srv, request, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{
		Project: "GONE", Text: "Zymurgy ledger totals drift", Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer),
		Source: *searchkit.NewSuggestionSourceForTest(core.SuggestionSourceFieldsForTest{Kind: "issue", IssueKey: source, Actor: model.Actor{Kind: "user", ID: "alice"}}),
		Record: true,
	}))
	apitest.WaitForDatabaseLocks(t, lockTx, 1)
	endRequest()
	suggestions := testwait.Receive(t, "the check's answer once its request ended", answered)
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	if suggestions.Outcome != "not_made" || suggestions.Missing != "the request that ran it ended before the check finished" {
		t.Errorf("suggestions = %+v, want not made, the request having ended first", suggestions)
	}
	rows := readRelatedCheckRows(t, database, "source_issue_key = $1 and outcome = 'not_made'", source)
	if len(rows) != 1 || core.DerefForTest(rows[0].Reason) != "cancelled" {
		reasons := make([]string, len(rows))
		for index, row := range rows {
			reasons[index] = core.DerefForTest(row.Reason)
		}
		t.Fatalf("not-made related_checks rows for %s have reasons %q, want one cancelled", source, reasons)
	}
}

// An edit resolves its caller once for all blocks. If that read reaches the edit's shared
// allowance, each block records timeout, not search_failed or cancelled.
func TestDecisionBlockViewerTimeoutIsSharedAndRecorded(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "VTO")
	spec := "# Spec\n\nPlanning notes.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "VTO", "Quarterly planning", &spec)
	clk := clocktest.New(apitest.FakeClockEpoch)
	deps.Clock = clk
	srv := testserver.DirectServer(deps)
	(*api.ServerSuggestionTimeoutForTest(srv)) = 500 * time.Millisecond
	blocks := []docs.AddedAskBlock{
		{ID: "one", Question: "Who owns the ledger?"},
		{ID: "two", Question: "When does the ledger close?"},
	}
	artifact := model.Artifact{ID: issue.PrimaryArtifactID, IssueKey: &issue.Key, Project: "VTO"}
	entered := make(chan struct{})
	answered := make(chan []displaymodel.DecisionBlockCheck, 1)
	go func() {
		answered <- api.ServerDecisionBlockChecksForTest(srv, t.Context(), artifact, blocks, model.Actor{Kind: "user", ID: "alice"}, clk.Now(),
			func(ctx context.Context) (model.Viewer, error) {
				close(entered)
				<-ctx.Done()
				return model.Viewer{}, ctx.Err()
			})
	}()
	testwait.Receive(t, "the caller access read to start", entered)
	clk.AwaitArmedAt(t, "the edit's shared allowance", apitest.FakeClockEpoch.Add((*api.ServerSuggestionTimeoutForTest(srv))))
	clk.Set(apitest.FakeClockEpoch.Add((*api.ServerSuggestionTimeoutForTest(srv))))
	checks := testwait.Receive(t, "the checks after the caller access read timed out", answered)
	if len(checks) != len(blocks) {
		t.Fatalf("checks = %+v, want one per block", checks)
	}
	for _, check := range checks {
		if check.Suggestions == nil || check.Suggestions.Outcome != "not_made" ||
			check.Suggestions.Missing != "the read of the caller's access did not answer within 500ms" {
			t.Fatalf("block %s suggestions = %+v, want caller access timeout", check.BlockID, check.Suggestions)
		}
	}
	rows := map[string]apitest.DecisionBlockRow{}
	for _, row := range apitest.ReadDecisionBlockRows(t, database) {
		rows[row.BlockID] = row
	}
	for _, block := range blocks {
		row, ok := rows[block.ID]
		if !ok || row.Outcome != "not_made" || core.DerefForTest(row.Reason) != "timeout" || row.ActorID != "alice" {
			t.Fatalf("block %s row = %+v, want timeout recorded for alice", block.ID, row)
		}
	}
}

// An edit's ask blocks are all checked under one allowance of the edit's own, and that
// context ends with the check's own cause (RelatedBounds): a keyword stage held past it answers
// every block that its check was not made for time, and records each as timeout. Were the cause
// left off, each block's check would read its context's end as the request that ran it going away
// and record cancelled, which the records route does not count as skipped for time.
func TestRelatedCheckBoundsDecisionBlocksPastTheAllowanceAreRecordedTimeout(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "DBTO")
	apitest.CreateSearchIssue(t, handler, "DBTO", "Quarterly zymurgy ledger drifts", "")
	spec := "# Spec\n\nPlanning notes.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "DBTO", "Quarterly planning", &spec)
	apitest.DrainSearchItems(t, context.Background(), database)
	srv := testserver.DirectServer(deps)
	(*api.ServerSuggestionTimeoutForTest(srv)) = 500 * time.Millisecond
	clk := clocktest.New(apitest.FakeClockEpoch)
	api.ServerDepsForTest(srv).Clock = clk

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table search_items in access exclusive mode"); err != nil {
		t.Fatalf("lock search_items: %v", err)
	}
	blocks := []docs.AddedAskBlock{
		{ID: "rounding", Question: "Should zymurgy ledger totals round down?"},
		{ID: "window", Question: "Which zymurgy ledger drift closes the quarter?"},
	}
	artifact := model.Artifact{ID: issue.PrimaryArtifactID, IssueKey: &issue.Key, Project: "DBTO"}
	answered := make(chan []displaymodel.DecisionBlockCheck, 1)
	go func() {
		answered <- api.ServerDecisionBlockChecksForTest(srv, core.WithRequestViewerForTest(t.Context(), model.BrowserActor("alice")), artifact, blocks,
			model.Actor{Kind: "user", ID: "alice"}, clk.Now(), func(ctx context.Context) (model.Viewer, error) {
				return api.ServerViewerOfForTest(srv, ctx, model.BrowserActor("alice"))
			})
	}()
	apitest.WaitForDatabaseLocks(t, lockTx, 1)
	moveToRelatedAllowance(t, clk, (*api.ServerSuggestionTimeoutForTest(srv)))
	checks := testwait.Receive(t, "the blocks' checks once the edit's allowance ran out", answered)
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	if len(checks) != len(blocks) {
		t.Fatalf("ask block checks = %+v, want one per block", checks)
	}
	for index, check := range checks {
		suggestions := check.Suggestions
		if check.BlockID != blocks[index].ID {
			t.Fatalf("check %d is of block %q, want %q", index, check.BlockID, blocks[index].ID)
		}
		if suggestions == nil || suggestions.Outcome != "not_made" ||
			suggestions.Missing != "the search behind it did not answer within 500ms" ||
			suggestions.Search != "" || len(suggestions.Related) != 0 {
			t.Fatalf("block %s suggestions = %+v, want not made, the search not having answered within the allowance",
				check.BlockID, suggestions)
		}
	}
	rows := map[string]apitest.DecisionBlockRow{}
	for _, row := range apitest.ReadDecisionBlockRows(t, database) {
		rows[row.BlockID] = row
	}
	if len(rows) != len(blocks) {
		t.Fatalf("ask block related_checks rows = %+v, want one per block", rows)
	}
	for _, block := range blocks {
		row := rows[block.ID]
		if row.IssueKey == nil || *row.IssueKey != issue.Key || row.ArtifactID != nil ||
			row.Outcome != "not_made" || core.DerefForTest(row.Reason) != "timeout" || row.ActorID != "alice" {
			t.Fatalf("block %s row = %+v (reason %q), want it recorded not made for time on %s",
				block.ID, row, core.DerefForTest(row.Reason), issue.Key)
		}
	}
}

// A migration's lock on asks holds the check past its allowance and then holds its record too,
// since related_checks' insert locks every table its foreign keys name even where the key is null.
// When the record's second runs out, pgx cancels its statement, so the row is lost unless it is
// tried again: it is written once the lock is released.
func TestRelatedCheckRecordBlockedPastItsSecondIsWrittenOnceTheLockIsReleased(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "MIGR")
	keys := apitest.SeedRelatedTitles(t, database, "MIGR", []string{"Quarterly zymurgy ledger drifts", "Zymurgy ledger totals drift"})
	source := keys[1]
	srv := testserver.DirectServer(deps)
	(*api.ServerSuggestionTimeoutForTest(srv)) = 500 * time.Millisecond
	clk := clocktest.New(apitest.FakeClockEpoch)
	api.ServerDepsForTest(srv).Clock = clk

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table asks in access exclusive mode"); err != nil {
		t.Fatalf("lock asks: %v", err)
	}
	suggestions := expireRelatedRecord(t, srv, clk, lockTx, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{
		Project: "MIGR", Text: "Zymurgy ledger totals drift", Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer),
		Source: *searchkit.NewSuggestionSourceForTest(core.SuggestionSourceFieldsForTest{Kind: "issue", IssueKey: source, Actor: model.Actor{Kind: "user", ID: "alice"}}),
		Record: true,
	}))
	if suggestions.Outcome != "not_made" || suggestions.Missing != "the search behind it did not answer within 500ms" {
		t.Fatalf("suggestions = %+v, want not made, the search not having answered within the allowance", suggestions)
	}
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}

	rows := testwait.Until(t, "the check's related_checks row written after the lock's release", func() ([]relatedCheckRow, bool) {
		rows := readRelatedCheckRows(t, database, "source_issue_key = $1 and outcome = 'not_made'", source)
		return rows, len(rows) > 0
	})
	if len(rows) != 1 {
		t.Fatalf("not-made related_checks rows for %s = %+v, want one", source, rows)
	}
	if row := rows[0]; core.DerefForTest(row.Reason) != "timeout" || row.SourceKind != "issue" || row.ActorID != "alice" {
		t.Fatalf("related_checks row = %+v (reason %q), want the timeout check of the issue", row, core.DerefForTest(row.Reason))
	}
}

func expireRelatedRecord(t *testing.T, srv *api.ServerForTest, clk *clocktest.Fake, lockTx pgx.Tx, input searchkit.RelatedInputForTest) *displaymodel.Suggestions {
	t.Helper()
	database := api.ServerDepsForTest(srv).Store
	answered := checkOnTheSide(srv, t.Context(), input)
	apitest.WaitForDatabaseLocks(t, lockTx, 1)
	checkEnd := moveToRelatedAllowance(t, clk, (*api.ServerSuggestionTimeoutForTest(srv)))
	recordEnd := checkEnd.Add(searchkit.RelatedRecordTimeoutForTest)
	clk.AwaitArmedAt(t, "the first record attempt's deadline", recordEnd)

	ctx := testwait.Context(t)
	type inserts struct {
		first, retry int
		observedAt   time.Time
	}
	waiting := func(mark *time.Time) inserts {
		var got inserts
		if err := database.Pool.QueryRow(ctx, `
			select count(*) filter (where $1::timestamptz is null or a.query_start <= $1),
			       count(*) filter (where a.query_start > $1), clock_timestamp()
			  from pg_locks l join pg_stat_activity a using (pid)
			 where l.database = (select oid from pg_database where datname = current_database())
			   and l.relation = 'asks'::regclass and not l.granted
			   and a.query like '%insert into related_checks%'
		`, mark).Scan(&got.first, &got.retry, &got.observedAt); err != nil {
			t.Fatalf("read related check inserts waiting on asks: %v", err)
		}
		return got
	}
	first := testwait.Until(t, "the first related_checks insert to wait on asks", func() (inserts, bool) {
		got := waiting(nil)
		return got, got.first == 1
	})
	clk.Set(recordEnd)
	result := testwait.Receive(t, "the check to answer once its first record attempt ends", answered)
	testwait.Until(t, "the first insert to be cancelled and only its retry to wait on asks", func() (inserts, bool) {
		got := waiting(&first.observedAt)
		return got, got.first == 0 && got.retry == 1
	})
	return result
}

// Shutdown waits for background work while requests may still be running, so a check's record can
// start its retry after the wait has begun - here while a keyed handler, still in flight, holds the
// wait open. The retry is counted with that work: the wait neither returns while the retry still
// holds its row nor panics, and the row is written once the lock holding it up is released.
func TestRelatedCheckRecordRetryStartedWhileShutdownWaitsIsWaitedFor(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(apitest.FakeClockEpoch)
	handler, database, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clk})
	apitest.CreateSuggestionProject(t, handler, "SHUT")
	keys := apitest.SeedRelatedTitles(t, database, "SHUT", []string{"Quarterly zymurgy ledger drifts", "Zymurgy ledger totals drift"})
	source := keys[1]
	(*api.ServerSuggestionTimeoutForTest(srv)) = 500 * time.Millisecond

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table asks in access exclusive mode"); err != nil {
		t.Fatalf("lock asks: %v", err)
	}

	if !api.ServerDetachedForTest(srv).Begin(1) {
		t.Fatal("the server's background work refused the keyed handler; nothing stops it")
	}
	handlerDone := sync.OnceFunc(api.ServerDetachedForTest(srv).Done)
	testcleanup.Add(t, handlerDone)
	waited := make(chan any, 1)
	go func() {
		defer func() { waited <- recover() }()
		api.ServerWaitBackgroundForTest(srv)
	}()

	expireRelatedRecord(t, srv, clk, lockTx, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{
		Project: "SHUT", Text: "Zymurgy ledger totals drift", Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer),
		Source: *searchkit.NewSuggestionSourceForTest(core.SuggestionSourceFieldsForTest{Kind: "issue", IssueKey: source, Actor: model.Actor{Kind: "user", ID: "alice"}}),
		Record: true,
	}))
	if got := api.ServerRelatedRecordRetryingForTest(srv).Load(); got != 1 {
		t.Fatalf("records being retried after the check answered = %d, want 1 (its first attempt held up by the lock)", got)
	}
	handlerDone()
	if !testserver.DetachedWorkRuns(srv) {
		t.Fatal("the shutdown wait counts no background work once the keyed handler ended; want the record's retry, still held by the lock")
	}
	select {
	case recovered := <-waited:
		t.Fatalf("the shutdown wait returned (panic %v) while the record's retry still held its row", recovered)
	default:
	}

	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	if recovered := testwait.Receive(t, "the shutdown wait's return once the lock was released", waited); recovered != nil {
		t.Fatalf("the shutdown wait panicked: %v", recovered)
	}
	rows := readRelatedCheckRows(t, database, "source_issue_key = $1 and outcome = 'not_made'", source)
	if len(rows) != 1 || core.DerefForTest(rows[0].Reason) != "timeout" {
		t.Fatalf("not-made related_checks rows for %s once the wait returned = %+v, want the one timeout row", source, rows)
	}
}

// A text with no word to search for, blank or stopwords alone, answers that no check was made
// and why, never nothing.
func TestRelatedCheckBoundsBlankTextIsNotMade(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "BLANK")
	apitest.CreateSearchIssue(t, handler, "BLANK", "Is it to be or not to be", "")
	srv := testserver.DirectServer(deps)
	for _, text := range []string{"   \n\t", "Is it to be or not to be?"} {
		suggestions := awaitRelatedCheck(t, srv, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "BLANK", Text: text, Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
		if suggestions.Outcome != "not_made" || suggestions.Missing != "the text holds no word to search for" ||
			suggestions.Related == nil || len(suggestions.Related) != 0 || suggestions.SearchQuery != "" {
			t.Fatalf("check of %q = %+v, want not made for a blank text", text, suggestions)
		}
	}
}

// A forced create is told the near copies it forced past even when the check behind it cannot
// run, and the issue is created.
//
// The check is stopped by its own allowance, which the near-copy gate does not share: the gate
// runs before the write under a bound of its own, the check after it. A lock would stop both,
// since the gate prices the text's words through the check's own picker, and that case is the
// third state of R3's record (TestCreateIssueForcedWithNoAnswerRecordsAnEmptyList). The gate
// runs on a held clock and its statement timeout comes from the shared wait, so the title matches
// are the gate's verdict and do not depend on the machine answering within duplicateGateTimeout.
func TestCreateIssueForceNamesTitleMatchesWhenTheSearchFails(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Clock: clocktest.Held(), DuplicateBound: apitest.NearCopyVerdictBound(t),
	})
	apitest.CreateSuggestionProject(t, handler, "FORCE")
	const title = "Archive search drops rows past offset fifty"
	existing := apitest.CreateSuggestionIssue(t, handler, map[string]any{"project": "FORCE", "title": title})

	(*api.ServerSuggestionTimeoutForTest(served)) = apitest.SpentRelatedAllowance
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "FORCE", "title": title, "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("forced create: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DecodeBody[apitest.TestIssueWithSuggestions](t, response)
	suggestions := issueSuggestions(t, "the forced create", response)
	if suggestions.Outcome != "not_made" || suggestions.Missing == "" {
		t.Fatalf("suggestions = %+v, want the check not made with its allowance already spent", suggestions)
	}
	if len(suggestions.TitleMatches) == 0 || suggestions.TitleMatches[0].Key != existing {
		t.Fatalf("title_matches = %+v, want %s, whose title the create forced past", suggestions.TitleMatches, existing)
	}
	if read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+created.Key, nil, "alice"); read.Code != http.StatusOK {
		t.Fatalf("read the forced issue %s: status=%d body=%s", created.Key, read.Code, read.Body.String())
	}
}

// An issue create whose write-advice read fails still answers its check, on advice of its own.
func TestCreateIssueKeepsTheCheckWhenWriteAdviceFails(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewFailingAdviceHandler(t, "session_writes_since_human", 0)
	apitest.CreateAdviceProject(t, handler, "ADVISSUE")
	spec := ""
	existing := testserver.CreateAdviceIssue(t, handler, "ADVISSUE", "CSV export hangs for billing accounts", &spec)

	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "ADVISSUE", "title": "Billing account CSV export never finishes", "force": true,
		"actor": apitest.AdviceSessionActor("session-issue-advice-fails"),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create with failed write advice: status=%d body=%s", response.Code, response.Body.String())
	}
	suggestions := issueSuggestions(t, "the create with failed write advice", response)
	if suggestions.Outcome != "found" || apitest.RelatedIndex(suggestions.Related, existing.Key) < 0 {
		t.Fatalf("suggestions = %+v, want %s found despite the failed write-advice read", suggestions, existing.Key)
	}
}

type askStateFixture struct {
	handler  http.Handler
	database *store.Store
	srv      *api.ServerForTest
	asks     map[string]string
}

func newAskStateFixture(t *testing.T, project string) askStateFixture {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, project)
	fixture := askStateFixture{handler: handler, database: database, srv: testserver.DirectServer(deps), asks: map[string]string{}}
	asks := []struct{ name, title, question string }{
		{"twice", "Storage planning", "Which zeppelin hangar should store the blimps?"},
		{"no-option", "Paint planning", "Which lacquer coats the dirigible gondolas?"},
		{"closed", "Crew planning", "Who pilots the airship on weekends?"},
		{"open", "Route planning", "Should the balloon cross the fjord at dawn?"},
	}
	titles, questions := make([]string, len(asks)), make([]string, len(asks))
	for i, ask := range asks {
		titles[i], questions[i] = ask.title, ask.question
	}
	ids := apitest.OpenRelatedFixtureAsks(t, handler, apitest.SeedRelatedTitles(t, database, project, titles), questions)
	for i, ask := range asks {
		fixture.asks[ask.name] = ids[i]
	}
	return fixture
}

func (fixture askStateFixture) Answer(t *testing.T, name, login string, body map[string]any) model.Ask {
	t.Helper()
	response := apitest.DispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/asks/"+fixture.asks[name]+"/answer", body, login)
	if response.Code != http.StatusOK {
		t.Fatalf("answer the %s ask: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Ask](t, response)
}

func checkThroughJSON(t *testing.T, srv *api.ServerForTest, input searchkit.RelatedInputForTest) apitest.TestSuggestions {
	t.Helper()
	encoded, err := json.Marshal(awaitRelatedCheck(t, srv, input))
	if err != nil {
		t.Fatalf("encode the check's result: %v", err)
	}
	var decoded apitest.TestSuggestions
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode the check's result: %v", err)
	}
	return decoded
}

func TestRelatedCheckShowsAnsweredStateAfterAnAnswerIsReplaced(t *testing.T) {
	t.Parallel()
	fixture := newAskStateFixture(t, "LATEST")
	first := fixture.Answer(t, "twice", "alice", map[string]any{"selected": []string{"Brass"}, "text": "Keep the brass one."})
	fixture.Answer(t, "twice", "alice", map[string]any{
		"selected": []string{"Steel"}, "text": "Steel after all.", "expected_answer_at": apiform.Timestamp(first.Answer.At),
	})

	target := apitest.CreateSearchIssue(t, fixture.handler, "LATEST", "Hangar assignments", "")
	response := apitest.DispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues/"+target+"/asks", map[string]any{
		"question": "Which zeppelin hangar stores the blimps now?",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("open the new ask: status=%d body=%s", response.Code, response.Body.String())
	}
	suggestions := issueSuggestions(t, "the new ask", response)
	item := apitest.RelatedAsk(t, suggestions, fixture.asks["twice"])
	if item.Ask == nil || item.Ask.State != "answered" {
		t.Fatalf("ask state = %+v, want answered", item.Ask)
	}
	if body := response.Body.String(); strings.Contains(body, "Steel after all.") || strings.Contains(body, "Keep the brass one.") {
		t.Fatal("ask creation copied an earlier answer into the related items")
	}
}

func TestRelatedCheckShowsAnAskClosedWithNoAnswer(t *testing.T) {
	t.Parallel()
	fixture := newAskStateFixture(t, "CLOSED")
	if response := apitest.DispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/asks/"+fixture.asks["closed"]+"/resolve", map[string]any{
		"kind": "resolved", "reason": "The roster settles it.",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("resolve: status=%d body=%s", response.Code, response.Body.String())
	}

	suggestions := checkThroughJSON(t, fixture.srv, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "CLOSED", Text: "Who pilots the airship?", Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	item := apitest.RelatedAsk(t, suggestions, fixture.asks["closed"])
	if item.Ask == nil || item.Ask.State != "resolved" {
		t.Fatalf("ask state = %+v, want resolved", item.Ask)
	}
}

// An open ask says it is open.
func TestRelatedCheckShowsAnOpenAsk(t *testing.T) {
	t.Parallel()
	fixture := newAskStateFixture(t, "OPENASK")
	suggestions := checkThroughJSON(t, fixture.srv, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "OPENASK", Text: "Should the balloon cross the fjord?", Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	item := apitest.RelatedAsk(t, suggestions, fixture.asks["open"])
	if item.Ask == nil || item.Ask.State != "open" {
		t.Fatalf("ask state = %+v, want open", item.Ask)
	}
}

func TestRelatedCheckDoesNotNeedAnswerHistoryForAskState(t *testing.T) {
	t.Parallel()
	fixture := newAskStateFixture(t, "PARTIAL")
	fixture.Answer(t, "twice", "alice", map[string]any{"selected": []string{"Brass"}})
	fixture.Answer(t, "closed", "alice", map[string]any{"selected": []string{"Steel"}, "text": "Steel pilots."})
	retraction := model.AskResolution{
		Kind:   "retracted",
		Reason: "removed from the document in version 2",
		Actor:  model.Actor{Kind: "system", ID: "document-settlement"},
		At:     time.Now().UTC(),
	}
	retracted := asks.Recorded(asks.StateResolved, nil, &retraction)
	retracted.Who, retracted.At, retracted.Event = retraction.Actor, retraction.At, graphstore.NoEvent
	apitest.SettleAskAsTheCatchUp(t, fixture.database, fixture.asks["closed"], retracted)
	results := []displaymodel.SearchResult{
		{Kind: "ask", ID: fixture.asks["twice"]}, {Kind: "ask", ID: fixture.asks["closed"]},
	}
	lockTx, err := fixture.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(t.Context(), "lock table events in access exclusive mode"); err != nil {
		t.Fatalf("lock events: %v", err)
	}
	states, err := searchkit.RelatedAskStatesForTest(testwait.Context(t), fixture.database.Pool, results)
	if err != nil {
		t.Fatalf("read the asks' states: %v", err)
	}
	if states[fixture.asks["twice"]] != "answered" || states[fixture.asks["closed"]] != "resolved" {
		t.Fatalf("related states = %v, want answered and resolved without reading the locked events table", states)
	}
}

// An issue matched through its title and through its spec fills one place, so the other places go
// to other owners.
func TestRelatedCheckListsOneItemPerOwner(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "OWNER")
	key := apitest.CreateSearchIssue(t, handler, "OWNER", "Zymurgy ledger drifts", "The zymurgy ledger drifts every quarter.")

	suggestions := awaitRelatedCheck(t, testserver.DirectServer(deps), *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "OWNER", Text: "zymurgy ledger drift", Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	if keys := apitest.RelatedOwnerKeys(suggestions.Related); !slices.Equal(keys, []string{key}) {
		t.Fatalf("related = %+v, want %s once, though its title and its spec both match", suggestions.Related, key)
	}
}

// Every issue and ask check is recorded with how it went: a found, a none and a not-made one.
// If this test fails because it is brittle, delete it.
func TestRelatedCheckRecordsEachCheck(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "REC")
	existing := apitest.CreateSearchIssue(t, handler, "REC", "Zymurgy ledger drifts", "")

	createRecorded := func(title string) (string, apitest.TestSuggestions) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "REC", "title": title, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[apitest.TestIssueWithSuggestions](t, response).Key, issueSuggestions(t, title, response)
	}
	foundKey, found := createRecorded("Zymurgy ledger totals are wrong")
	noneKey, none := createRecorded("Quokka kiosk flickers")
	if found.Outcome != "found" || none.Outcome != "none" {
		t.Fatalf("outcomes = %q and %q, want found and none", found.Outcome, none.Outcome)
	}

	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+existing+"/asks", map[string]any{"question": "Is it to be or not to be?"}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("open the stopword ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	askID := apitest.DecodeBody[apitest.TestAskWithSuggestions](t, asked).ID
	if notMade := issueSuggestions(t, "the stopword ask", asked); notMade.Outcome != "not_made" {
		t.Fatalf("stopword ask suggestions = %+v, want not made", notMade)
	}

	foundRows := readRelatedCheckRows(t, database, "source_issue_key = $1 and source_kind = 'issue'", foundKey)
	if len(foundRows) != 1 {
		t.Fatalf("related_checks rows for %s = %+v, want one", foundKey, foundRows)
	}
	row := foundRows[0]
	if row.Project != "REC" || row.ActorKind != "user" || row.ActorID != "alice" || row.Outcome != "found" ||
		core.DerefForTest(row.Search) != "keywords_only" || core.DerefForTest(row.Reason) != "no_embedder" || !slices.Contains(row.Terms, "zymurgi") ||
		row.KeywordMS == nil || row.MeaningMS != nil || row.TotalMS < *row.KeywordMS || row.RelatedCount != len(found.Related) {
		t.Fatalf("found row = %+v (search %q, reason %q), want a found keywords-only check of zymurgi", row, core.DerefForTest(row.Search), core.DerefForTest(row.Reason))
	}

	noneRows := readRelatedCheckRows(t, database, "source_issue_key = $1 and source_kind = 'issue'", noneKey)
	if len(noneRows) != 1 {
		t.Fatalf("related_checks rows for %s = %+v, want one", noneKey, noneRows)
	}
	row = noneRows[0]
	if row.Outcome != "none" || core.DerefForTest(row.Search) != "keywords_only" || core.DerefForTest(row.Reason) != "no_embedder" ||
		len(row.Terms) != 0 || row.KeywordMS == nil || row.RelatedCount != 0 {
		t.Fatalf("none row = %+v (search %v, reason %v), want a keywords-only check that found nothing", row, core.DerefForTest(row.Search), core.DerefForTest(row.Reason))
	}

	askRows := readRelatedCheckRows(t, database, "source_ask_id = $1", askID)
	if len(askRows) != 1 {
		t.Fatalf("related_checks rows for the ask %s = %+v, want one", askID, askRows)
	}
	row = askRows[0]
	if row.SourceKind != "ask" || core.DerefForTest(row.SourceIssue) != existing || row.Outcome != "not_made" || row.Search != nil ||
		core.DerefForTest(row.Reason) != "blank_text" || len(row.Terms) != 0 || row.KeywordMS != nil || row.RelatedCount != 0 {
		t.Fatalf("ask row = %+v (search %v, reason %v), want a not-made blank-text ask check on %s", row, core.DerefForTest(row.Search), core.DerefForTest(row.Reason), existing)
	}
}

// A create naming a GitHub issue Dispatch already holds creates nothing, so it makes no check, and
// says so; the check is recorded as not made.
func TestCreateExistingExternalIssueAnswersNoCheckWasMade(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "EXT")
	first := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"external": "owner/repo#12", "project": "EXT"}, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("first create: status=%d body=%s", first.Code, first.Body.String())
	}
	key := apitest.DecodeBody[model.Issue](t, first).Key
	again := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"external": "owner/repo#12", "project": "EXT"}, "alice")
	if again.Code != http.StatusOK {
		t.Fatalf("second create: status=%d body=%s", again.Code, again.Body.String())
	}
	suggestions := issueSuggestions(t, "the existing external issue", again)
	if suggestions.Outcome != "not_made" || suggestions.Missing != "Dispatch already holds this issue; nothing was created" ||
		len(suggestions.Related) != 0 {
		t.Fatalf("suggestions = %+v, want not made because Dispatch already holds the issue", suggestions)
	}
	if rows := readRelatedCheckRows(t, database, "source_issue_key = $1 and reason = 'already_exists'", key); len(rows) != 1 || rows[0].Outcome != "not_made" {
		t.Fatalf("already_exists rows for %s = %+v, want one not-made check", key, rows)
	}
}

// The item the check lists for an issue is the ISSUE, never the issue's own document. Every
// assertion the related tests above make reads Owner.Key, which an issue and its spec share, so
// none of them can tell the two apart; the dialog a person reads can, because it follows the
// item's own Href. Listing the document sends a reader to the spec tab with a query string
// where they asked for the issue, and it is the defect this whole tree exists to fix (R4)
// reappearing on the check's own page.
//
// Keyword-only, because the ordering between an issue and its document is the keyword legs'
// and needs no model: the embedder is configured only because the check's server takes one.
func TestRelatedCheckListsTheIssueItselfAndNotItsOwnDocument(t *testing.T) {
	t.Parallel()
	const title = "Astrolabe drift spoils the mooring calibration"
	const spec = "The astrolabe drifts during the quadrant sweep and the mooring calibration is spoiled."
	const text = "Astrolabe drift during mooring"
	handler, _, srv := meaningServer(t, &apitest.FakeEmbedder{Vectors: map[string][]float32{}})
	apitest.CreateSuggestionProject(t, handler, "OWNROW")
	key := apitest.CreateSearchIssue(t, handler, "OWNROW", title, spec)

	suggestions := awaitRelatedCheck(t, onHeldClock(srv),
		*searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "OWNROW", Text: text, KeywordsOnly: true, Viewer: apiMoveSearch.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	if suggestions.Outcome != "found" {
		t.Fatalf("suggestions = %+v, want the issue found by its own words", suggestions)
	}
	index := slices.Index(apitest.RelatedOwnerKeys(suggestions.Related), key)
	if index < 0 {
		t.Fatalf("related = %+v, want an item standing for %s", suggestions.Related, key)
	}
	item := suggestions.Related[index]
	if item.Kind != "issue" || item.Href != "/issues/"+key {
		t.Fatalf("the item for %s = kind %q href %q, want kind \"issue\" href %q: the check listed the issue's "+
			"own document, so a reader following it lands on the spec tab rather than on the issue",
			key, item.Kind, item.Href, "/issues/"+key)
	}
}

// The rule over constructed arrival orders of one owner's rows: the item kept is the owner's
// best-ranked row that is not a document, and the first document only where the owner has
// no other row on the page. The table holds every order of an issue, a document and an ask, two
// documents with and without a row behind them, and a comment on either side of a document. The
// guard reads only whether each row is a document, so a message row is handled as the ask and
// comment rows here are; no case puts two rows of one kind other than document on one owner.
//
// It drives fillRelatedItems with constructed rows rather than seeding a fixture per case: the
// loop is the unit under test, and given the rows directly the arrival order is literal and
// exact instead of coaxed out of the fusion by the words a fixture's items hold. The integration
// tests above (TestRelatedCheckListsTheIssueItselfAndNotItsOwnDocument, the two open-ask tests and
// TestRelatedCheckKeepsTheBetterRankedOfAnIssuesTwoDocuments) stay as they are and prove the other
// half, that a real corpus really does hand the loop these orders; neither replaces the other.
// The rows carry no ask state, which these cases do not read.
func TestRelatedCheckKeepsOneRowPerOwnerInEveryArrivalOrder(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		arrived []string
		want    int
		why     string
	}{
		{"document, ask, issue", []string{"document", "ask", "issue"}, 1,
			"the ask is the owner's best-ranked row that is not a document, and the issue row behind it carries no ask state"},
		{"document, issue, ask", []string{"document", "issue", "ask"}, 1,
			"the issue row is the owner's best-ranked row that is not a document, so the ask behind it does not displace it"},
		{"ask, document, issue", []string{"ask", "document", "issue"}, 0,
			"the ask leads its owner's rows, and nothing behind a row that is not a document replaces it"},
		{"ask, issue, document", []string{"ask", "issue", "document"}, 0,
			"the ask leads, and a document row never takes a held row's place"},
		{"issue, ask, document", []string{"issue", "ask", "document"}, 0,
			"the issue row leads and is not a document, so the ask behind it does not displace it"},
		{"issue, document, ask", []string{"issue", "document", "ask"}, 0,
			"the issue row leads, and neither the document nor the ask behind it replaces a row already kept"},
		{"two documents alone", []string{"document", "document"}, 0,
			"both rows are documents, ranked against each other by the fusion, so the first is the better match"},
		{"two documents then an ask", []string{"document", "document", "ask"}, 2,
			"the second document leaves the first in place, and the ask - the owner's only row that is not a document - takes it"},
		{"a document alone", []string{"document"}, 0,
			"the document is the owner's only row on the page, which is when the check does list a document"},
		{"comment, document", []string{"comment", "document"}, 0,
			"the comment leads and is not a document, so the document behind it does not displace it"},
		{"document, comment", []string{"document", "comment"}, 1,
			"the comment is the owner's only row that is not a document, and it carries what the document row does not"},
	} {
		t.Run(test.name, func(t *testing.T) {
			results := make([]displaymodel.SearchResult, len(test.arrived))
			for index, kind := range test.arrived {
				results[index] = displaymodel.SearchResult{
					Kind:  kind,
					Owner: model.SearchOwner{Kind: "issue", Key: "SWEEP-1", Title: "Sweep", Status: "open", Project: "SWEEP"},
					ID:    fmt.Sprintf("00000000-0000-0000-0000-%012d", index+1),
					Href:  fmt.Sprintf("/issues/SWEEP-1#%d", index+1),
				}
			}
			var suggestions displaymodel.Suggestions
			searchkit.FillRelatedItemsForTest(*searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "SWEEP"}), results, &suggestions)
			if len(suggestions.Related) != 1 || suggestions.Related[0].ID != results[test.want].ID {
				t.Fatalf("rows %v kept %+v, want the %s row at %d (%s) alone: %s",
					test.arrived, suggestions.Related, test.arrived[test.want], test.want, results[test.want].ID, test.why)
			}
		})
	}
}
