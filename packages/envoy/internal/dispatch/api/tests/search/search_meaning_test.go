//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/search"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestSearchAskStateRidesAMeaningMatch proves an ask hit the meaning query serves
// (searchQueryMeaning, the response not degraded) carries where the ask stands, as a keyword hit
// does, and names the part of the ask it matched. The query shares no word with the ask; the
// window of the ask's parts - its question as the context, then the question, the two options
// and the answer - cosine-matches it, and no part of it shares a term with the query, so the
// block the hit names is the first the window covers, the question.
func TestSearchAskStateRidesAMeaningMatch(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"wibbleflorp": apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "MEAN", "Bearing upkeep", "Routine upkeep notes.")
	askID := apitest.CreateSearchAsk(t, handler, issue.Key, "Which lubricant for the bearings?", "Clock oil", "Grease")
	given := apitest.AnswerSearchAsk(t, handler, askID, map[string]any{"text": "Clock oil, sparingly."})
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+askID, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, database, embedder)

	response := apitest.SearchRequest(t, handler, "q=wibbleflorp")
	if degraded := apitest.DecodeBody[displaymodel.SearchResponse](t, response).Degraded; degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", degraded)
	}
	hit := apitest.RawSearchHit(t, apitest.RawSearchResults(t, response), "ask", askID)
	ask := apitest.RawHitAsk(t, hit)
	if state := apitest.RawString(t, ask["state"]); state != "answered" {
		t.Fatalf("state = %q, want answered", state)
	}
	answer := rawAnswer(t, ask)
	if answer.User != "alice" || !answer.At.Equal(given.At) || answer.Text == nil || *answer.Text != "Clock oil, sparingly." {
		t.Fatalf("answer = %#v, want alice's answer %#v", answer, given)
	}
	if block := apitest.RawString(t, hit["block_id"]); block != apitest.AskPartID(t, database, askID, 0) {
		t.Fatalf("block_id = %q, want the ask's question part %q", block, apitest.AskPartID(t, database, askID, 0))
	}
}

// TestSearchMeaningFloorExcludesWeakMatches is the regression the floor exists for: a result
// Cohere ranks closest to the query, in a kind otherwise empty of better candidates, is not the
// same thing as a relevant result. Below searchMeaningFloor the content never reaches legs at
// all; above it, it does, on a server whose vector arms are off and on one whose arms are on. Neither
// match sits on the floor: the arms over meaning_vectors measure distance between halfvec(1536)
// copies, whose rounding moves a cosine of exactly 0.25 to 0.249996, so a match on the floor itself
// is not one a search can promise.
func TestSearchMeaningFloorExcludesWeakMatches(t *testing.T) {
	t.Parallel()
	const belowFloor = 0.24
	const aboveFloor = 0.26
	const weakTitle, lineTitle, spec = "Unrelated quarterly budget notes", "Just above the line", "Body text."
	for _, row := range []struct {
		name string
		arms core.MeaningVectorArms
	}{{"the arms off", core.MeaningVectorArmsOff}, {"the arms on", core.MeaningVectorArmsOn}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
				apitest.IssueEmbeddingText(weakTitle, spec): apitest.AngledVector(belowFloor, 2),
				apitest.IssueEmbeddingText(lineTitle, spec): apitest.AngledVector(aboveFloor, 3),
				"wibbleflorp": apitest.QueryVector(),
			}}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, MeaningVectorArms: row.arms})
			weak := apitest.CreateInteractionIssue(t, handler, "WEAK", weakTitle, spec)
			line := apitest.CreateInteractionIssue(t, handler, "LINE", lineTitle, spec)
			apitest.ProcessAllPending(t, database, embedder)

			response := apitest.SearchResponse(t, handler, "q=wibbleflorp")
			on := row.arms != core.MeaningVectorArmsOff
			if shape := searchShapeOf(t, served, database, response.SearchID); strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) != on {
				t.Errorf("the search ran as %q; want an arm over meaning_vectors run: %t", shape, on)
			}
			ids := make(map[string]bool, len(response.Results))
			for _, result := range response.Results {
				ids[result.ID] = true
			}
			if ids[weak.Key] {
				t.Errorf("a %.2f-similarity match appeared in results; want it excluded below searchMeaningFloor (0.25)", belowFloor)
			}
			if !ids[line.Key] {
				t.Errorf("a %.2f-similarity match (above the floor) did not appear; want it included above searchMeaningFloor", aboveFloor)
			}
		})
	}
}

// TestSearchSkipsTheEmbedderForAStopWordOnlyQuery proves runSearch's numnode check runs before
// the one model-service call it ever makes: a query whose websearch_to_tsquery is empty (pure
// stopwords) answers with no results without ever paying for a query embedding, configured
// embedder and all. The issue create's related-item check embeds its own text, so only calls
// made after it answered are the search's.
func TestSearchSkipsTheEmbedderForAStopWordOnlyQuery(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	apitest.CreateInteractionIssue(t, handler, "SKIP", "Astrolabe calibration guide", "Keyword body text.")
	embedder.CallsMu.Lock()
	before := embedder.Calls
	embedder.CallsMu.Unlock()

	response := apitest.SearchResponse(t, handler, "q=the")
	if len(response.Results) != 0 {
		t.Fatalf("Results = %+v, want none for a stopword-only query", response.Results)
	}
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty - a stopword-only query never reaches the embedder at all", response.Degraded)
	}
	embedder.CallsMu.Lock()
	defer embedder.CallsMu.Unlock()
	if searchCalls := embedder.Calls - before; searchCalls != 0 {
		t.Errorf("embedder calls by the search = %d, want 0 - the numnode check must short-circuit before embedQuery", searchCalls)
	}
}

// TestSearchFusesAnItemFoundByBothListsAboveOneFoundOnlyByMeaning exercises the score
// that the "fused" CTE (searchBM25Fused) sums for each (kind, id): reciprocal rank fusion of the
// lists that hold a hit, each contributing 1/(searchFusionK + place). An
// issue the query both keyword-matches and whose embedding cosine-matches at 0.9 is first on every
// list: the body list (its title and spec hold both words), the title list (its name holds every
// word) and the meaning list, so it scores 3/61. An issue the query shares no word with (so it never
// enters a keyword list at all) and whose embedding cosine-matches at a weaker 0.4 (above
// searchMeaningFloor, so it still reaches legs) is second on the meaning list alone and scores 1/62.
// Summing the lists, rather than taking the better one, is what puts an item both halves found
// above the same item one half found - asserted here against each of its own terms.
// If this test fails because it is brittle, delete it.
func TestSearchFusesAnItemFoundByBothListsAboveOneFoundOnlyByMeaning(t *testing.T) {
	t.Parallel()
	const bothTitle, bothSpec = "Harbor lantern inspection report", "Body text one."
	const meaningOnlyTitle, meaningOnlySpec = "Unrelated maintenance budget request", "Body text two."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(bothTitle, bothSpec):               apitest.AngledVector(0.9, 2),
		apitest.IssueEmbeddingText(meaningOnlyTitle, meaningOnlySpec): apitest.AngledVector(0.4, 3),
		"lantern inspection": apitest.QueryVector(),
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	both := apitest.CreateInteractionIssue(t, handler, "FUSE", bothTitle, bothSpec)
	meaningOnly := apitest.CreateInteractionIssue(t, handler, "FUSM", meaningOnlyTitle, meaningOnlySpec)
	apitest.ProcessAllPending(t, database, embedder)

	response := apitest.SearchResponse(t, handler, "q="+url.QueryEscape("lantern inspection"))
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	var scoreBoth, scoreMeaningOnly float64
	var sawBoth, sawMeaningOnly bool
	for _, result := range response.Results {
		switch result.ID {
		case both.Key:
			scoreBoth, sawBoth = result.Rank, true
		case meaningOnly.Key:
			scoreMeaningOnly, sawMeaningOnly = result.Rank, true
		}
	}
	if !sawBoth || !sawMeaningOnly {
		t.Fatalf("expected both issues in the results; got %+v", response.Results)
	}
	first, second := 1.0/(searchkit.SearchFusionKForTest+1), 1.0/(searchkit.SearchFusionKForTest+2)
	keywordAlone := first + first
	meaningAlone := first
	wantBoth := keywordAlone + meaningAlone
	wantMeaningOnly := second
	if math.Abs(scoreBoth-wantBoth) > 1e-6 {
		t.Errorf("score for the both-lists issue = %v, want %v (first on the body, the title and the meaning list, 3/61)", scoreBoth, wantBoth)
	}
	if math.Abs(scoreMeaningOnly-wantMeaningOnly) > 1e-6 {
		t.Errorf("score for the meaning-only issue = %v, want %v (second on the meaning list alone, 1/62)", scoreMeaningOnly, wantMeaningOnly)
	}
	if scoreBoth <= keywordAlone || scoreBoth <= meaningAlone {
		t.Errorf("fused score for the both-lists issue = %v, want it above either leg alone (%v keyword, %v meaning)",
			scoreBoth, keywordAlone, meaningAlone)
	}
	if scoreBoth <= scoreMeaningOnly {
		t.Errorf("fused score for the both-lists issue = %v, want it greater than the meaning-only issue's %v", scoreBoth, scoreMeaningOnly)
	}
}

// TestSearchNeverRanksAVectorOfAnotherIdentity is INFRA-393's "search never compares a query with
// a vector of another identity": an issue whose vector another model or place made scores closer
// to the query than the issue embedded by the query's own embedder, and still never appears as a
// meaning hit, while the right-identity issue does. Recording the same vector under the query
// embedder's identity then ranks it first, so its absence was the identity alone.
func TestSearchNeverRanksAVectorOfAnotherIdentity(t *testing.T) {
	t.Parallel()
	const rightTitle, foreignTitle, spec = "Celestial navigation device maintenance", "Sextant mirror alignment checklist", "Routine upkeep notes."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(rightTitle, spec):   apitest.AngledVector(0.5, 2),
		apitest.IssueEmbeddingText(foreignTitle, spec): apitest.AngledVector(0.95, 3),
		"wibbleflorp": apitest.QueryVector(),
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	right := apitest.CreateInteractionIssue(t, handler, "RGHT", rightTitle, spec)
	foreign := apitest.CreateInteractionIssue(t, handler, "FRGN", foreignTitle, spec)
	apitest.ProcessAllPending(t, database, embedder)

	const otherIdentity = "azure:other.example/embed-v-4-0"
	setModel := func(identity string) {
		t.Helper()
		tag, err := database.Pool.Exec(context.Background(), "update embeddings set model = $1 where kind = 'issue' and id = $2", identity, foreign.Key)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("record issue %s's vector under %q: %v (rows %d)", foreign.Key, identity, err, tag.RowsAffected())
		}
	}
	setModel(otherIdentity)

	response := apitest.SearchResponse(t, handler, "q=wibbleflorp")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	if len(response.Results) != 1 || response.Results[0].ID != right.Key {
		t.Fatalf("Results = %+v, want exactly the right-identity issue %q, never %q's %q vector", response.Results, right.Key, foreign.Key, otherIdentity)
	}

	setModel(embedder.Identity())
	response = apitest.SearchResponse(t, handler, "q=wibbleflorp")
	if len(response.Results) != 2 || response.Results[0].ID != foreign.Key || response.Results[1].ID != right.Key {
		t.Fatalf("Results = %+v, want %q (0.95) then %q (0.5) once both vectors carry the query's identity", response.Results, foreign.Key, right.Key)
	}
}

// TestSearchOnAProcessWhoseEmbedderIsNotActiveAnswersItsTextMatches: a process whose embedder's
// identity is not the active one (embedqueue's active identity) embeds the query with its own
// identity, and every stored vector is the active identity's, so it answers its text matches only,
// with no error and not degraded, as a deployment that changed its embedder does until it has
// embedded again. A meaning-only match by another identity's vector, however close, is not a hit.
func TestSearchOnAProcessWhoseEmbedderIsNotActiveAnswersItsTextMatches(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		"Astrolabe calibration guide": apitest.AngledVector(0.3, 2),
		"Celestial instrument upkeep": apitest.AngledVector(0.95, 3),
		"astrolabe":                   apitest.QueryVector(),
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	keyword := apitest.CreateInteractionIssue(t, handler, "INAC", "Astrolabe calibration guide", "Routine upkeep notes.")
	apitest.CreateInteractionIssue(t, handler, "INAM", "Celestial instrument upkeep", "Routine upkeep notes.")
	apitest.ProcessAllPending(t, database, embedder)
	if _, err := database.Pool.Exec(context.Background(), `update embeddings set model = 'azure:active.example/embed-v-4-0' where embedding is not null`); err != nil {
		t.Fatalf("record every vector under the active identity: %v", err)
	}

	response := apitest.SearchResponse(t, handler, "q=astrolabe")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the query embedded", response.Degraded)
	}
	if len(response.Results) != 1 || response.Results[0].ID != keyword.Key {
		t.Fatalf("Results = %+v, want only the text match %q", response.Results, keyword.Key)
	}
}

type recordingEmbedder struct {
	*apitest.FakeEmbedder
	mu    sync.Mutex
	texts []string
}

func (r *recordingEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	r.mu.Lock()
	r.texts = append(r.texts, texts...)
	r.mu.Unlock()
	return r.FakeEmbedder.Embed(ctx, texts, inputType)
}

func maxBlock(word string) string {
	body := strings.Repeat(word+" ", contracts.DispatchBlockUnits/(len(word)+1))
	return body + strings.Repeat("x", contracts.DispatchBlockUnits-len(body))
}

// TestACommentAndMessageOfOneLongestBlockReachTheEmbedderWhole: a comment and a message of one
// block at DISPATCH_BLOCK_UNITS, written through the API, reach the embedder whole once the
// queue drains. A block longer than one window's budget is embedded as the pieces that cover it
// (itemblocks.Windows), so "whole" is now across those pieces rather than in one text: every
// stretch of the block stands in a piece the embedder was given, and no tail of a block the
// server accepted goes unsearched. Before windows the block reached the embedder as one text,
// which held because the block bound and the embedder's input bound (embed.MaxInputRunes)
// agree; a block past either bound had no vector for its tail at all, which is what windows fix.
func TestACommentAndMessageOfOneLongestBlockReachTheEmbedderWhole(t *testing.T) {
	t.Parallel()
	embedder := &recordingEmbedder{FakeEmbedder: &apitest.FakeEmbedder{}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "LONG", "Longest bodies", "Body text.")
	commentBody, messageBody := maxBlock("astrolabe"), maxBlock("sextant")
	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": commentBody}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	message := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": messageBody}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", message.Code, message.Body.String())
	}
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, embedder)

	embedder.mu.Lock()
	embedded := make([]string, len(embedder.texts))
	copy(embedded, embedder.texts)
	embedder.mu.Unlock()
	bodies := map[string]string{
		"comment/" + apitest.DecodeBody[model.Comment](t, comment).ID: commentBody,
		"message/" + apitest.DecodeBody[model.Message](t, message).ID: messageBody,
	}
	for owner, body := range bodies {
		if len(body) != contracts.DispatchBlockUnits {
			t.Fatalf("%s body is %d characters, want %d", owner, len(body), contracts.DispatchBlockUnits)
		}
		requireEveryStretchEmbedded(t, owner, body, embedded)
	}
	var notCurrent int
	if err := database.Pool.QueryRow(context.Background(),
		"select count(*) from embeddings where kind in ('comment_block', 'message_block') and (embedding is null or embedded_hash is distinct from content_hash)").Scan(&notCurrent); err != nil {
		t.Fatalf("count unembedded rows: %v", err)
	}
	if notCurrent != 0 {
		t.Errorf("%d comment or message windows are not embedded at their text after the queue drained", notCurrent)
	}
}

func requireEveryStretchEmbedded(t *testing.T, owner, body string, embedded []string) {
	t.Helper()
	const stretch = 1200
	runes := []rune(body)
	for start := 0; start < len(runes); start += stretch {
		want := string(runes[start:min(start+stretch, len(runes))])
		if !slices.ContainsFunc(embedded, func(text string) bool { return strings.Contains(text, want) }) {
			t.Errorf("the %d characters of %s from %d reached no window the embedder was given", len(want), owner, start)
			return
		}
	}
}

func TestSearchAndWritesRideOutAnAzureOutage(t *testing.T) {
	t.Parallel()
	const question = "Recalibrate the theodolite before the survey?"
	var healthy atomic.Bool
	azure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"code":"InternalServerError"}}`))
			return
		}
		var request struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		data := make([]item, len(request.Input))
		for i, text := range request.Input {
			vector := apitest.DefaultVector()
			switch {
			case strings.Contains(text, question):
				vector = apitest.AngledVector(0.9, 2)
			case text == "wibbleflorp":
				vector = apitest.QueryVector()
			}
			data[i] = item{Index: i, Embedding: vector}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	testcleanup.Add(t, azure.Close)
	client, err := embed.NewAzure(embed.AzureConfig{
		Endpoint: azure.URL + "/models", Deployment: "embed-v-4-0", TokensPerMinute: 300_000,
		APIKey: "test-key", HTTPClient: azure.Client(),
	})
	if err != nil {
		t.Fatalf("build the Azure client: %v", err)
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: client}})
	issue := apitest.CreateInteractionIssue(t, handler, "AZUR", "Astrolabe calibration guide", "Keyword body text.")

	degraded := apitest.SearchResponse(t, handler, "q=astrolabe")
	if degraded.Degraded != contracts.SearchDegradedEmbedderUnavailable {
		t.Fatalf("Degraded = %q while Azure answers 500, want %q", degraded.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	if len(degraded.Results) != 1 || degraded.Results[0].ID != issue.Key {
		t.Fatalf("Results = %+v while Azure answers 500, want the one keyword match %q", degraded.Results, issue.Key)
	}
	askID := apitest.CreateSearchAsk(t, handler, issue.Key, question)

	ctx := context.Background()
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, client)
	var stored, waiting, dead int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from embeddings where kind = 'ask_part' and split_part(id, '#', 1) = 'ask/' || $1),
		count(*) filter (where not dead), count(*) filter (where dead)
		from embedding_queue where kind = 'ask_part' and split_part(id, '#', 1) = 'ask/' || $1`, askID).Scan(&stored, &waiting, &dead); err != nil {
		t.Fatalf("read the windows of the ask's parts: %v", err)
	}
	if stored != 0 || waiting != 1 || dead != 0 {
		t.Fatalf("the ask has %d windows in embeddings, %d that wait and %d dead while Azure answers 500, want one that waits", stored, waiting, dead)
	}

	if _, err := database.Pool.Exec(ctx, "update embedding_queue set next_attempt_at = now() where not dead"); err != nil {
		t.Fatalf("end the retry backoff: %v", err)
	}
	healthy.Store(true)
	apitest.ProcessAllPending(t, database, client)

	var identity string
	var current bool
	if err := database.Pool.QueryRow(ctx, `select coalesce(model, ''), embedding is not null and embedded_hash = content_hash
		from embeddings where kind = 'ask_part' and split_part(id, '#', 1) = 'ask/' || $1`, askID).Scan(&identity, &current); err != nil {
		t.Fatalf("read the window of the ask's parts: %v", err)
	}
	if !current || identity != client.Identity() {
		t.Fatalf("the ask's window current=%v model=%q once Azure answers 200, want current under %q", current, identity, client.Identity())
	}
	report := apitest.SearchCoverageResponse(t, handler)
	requireCoverageIdentity(t, report, client.Identity(), "azure", "embed-v-4-0")
	if report.Kinds.AskPart.Current != 1 || report.Kinds.AskPart.Lacking != 0 {
		t.Errorf("ask_part coverage = %+v, want the ask's one window current", report.Kinds.AskPart)
	}

	recovered := apitest.SearchResponse(t, handler, "q=wibbleflorp")
	if recovered.Degraded != "" {
		t.Fatalf("Degraded = %q once Azure answers 200, want empty", recovered.Degraded)
	}
	if len(recovered.Results) != 1 || recovered.Results[0].Kind != "ask" || recovered.Results[0].ID != askID {
		t.Fatalf("Results = %+v once Azure answers 200, want the ask %q as a meaning hit", recovered.Results, askID)
	}
}

func searchHit(t *testing.T, response displaymodel.SearchResponse, kind, id string) displaymodel.SearchResult {
	t.Helper()
	for _, result := range response.Results {
		if result.Kind == kind && result.ID == id {
			return result
		}
	}
	t.Fatalf("results = %+v, want a %s hit %q", response.Results, kind, id)
	return displaymodel.SearchResult{}
}

func requireNoKeywordHit(t *testing.T, handler http.Handler, query string) {
	t.Helper()
	if keywordOnly := apitest.SearchResponse(t, handler, query+"&keywords_only=true"); len(keywordOnly.Results) != 0 {
		t.Fatalf("the keyword leg alone found %d results for %s, want none: %+v",
			len(keywordOnly.Results), query, keywordOnly.Results)
	}
}

func TestACommentFoundByItsWordsNamesItsBestBlock(t *testing.T) {
	t.Parallel()
	const query = "theodolite recalibration"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{query: apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "BEST", "Survey gear", "Body text.")
	message := searchIssueMessage(t, handler, issue.Key, "alice",
		"Alpha notes on the mounting bracket.\n\nBeta notes on the tripod legs.\n\nThe theodolite needs recalibration before the survey.")
	windows := apitest.WindowTexts(t, database, "comment_block", "comment/"+message)
	if len(windows) != 1 || windows["b1"] == "" {
		t.Fatalf("the message's windows = %v, want one window named for its first block", windows)
	}
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+message, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, database, embedder)

	response := apitest.SearchResponse(t, handler, "q="+url.QueryEscape(query))
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	hit := searchHit(t, response, "comment", message)
	if hit.BlockID == nil || *hit.BlockID != "b3" {
		t.Fatalf("block_id = %v, want b3, the block holding the query's words", hit.BlockID)
	}
}

func TestALongBlocksTailRanksItsCommentByMeaning(t *testing.T) {
	t.Parallel()
	const tail = "Vernier scales are read against the limb."
	const line = "Routine survey notes repeated at length. "
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"notes": apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	issue := apitest.CreateInteractionIssue(t, handler, "TAIL", "Long block", "Body text.")
	body := strings.Repeat(line, (contracts.DispatchBlockUnits-len(tail))/len(line)) + tail
	message := searchIssueMessage(t, handler, issue.Key, "alice", body)

	block := embedLongBlocksTail(t, database, embedder, "comment_block", "comment/"+message, tail)
	apitest.ProcessAllPending(t, database, embedder)

	keywords := searchHit(t, apitest.SearchResponse(t, handler, "q=notes&keywords_only=true"), "comment", message)
	response := apitest.SearchResponse(t, handler, "q=notes")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	hit := searchHit(t, response, "comment", message)
	if hit.BlockID == nil || *hit.BlockID != block {
		t.Fatalf("block_id = %v, want the long block %q", hit.BlockID, block)
	}
	if hit.Rank <= keywords.Rank {
		t.Fatalf("the comment ranks %v by its words and windows and %v by its words alone, want the window that holds its tail to add to its rank", hit.Rank, keywords.Rank)
	}
}

func embedLongBlocksTail(t *testing.T, database *store.Store, embedder *apitest.FakeEmbedder, kind, ownerKey, tail string) string {
	t.Helper()
	windows := apitest.WindowTexts(t, database, kind, ownerKey)
	piece := ""
	for suffix, held := range windows {
		if strings.Contains(held, tail) {
			piece = suffix
			embedder.Vectors[held] = apitest.AngledVector(0.9, 2)
		}
	}
	if piece == "" || strings.HasSuffix(piece, "/p1") || !strings.Contains(piece, "/p") {
		t.Fatalf("the window holding the tail is %q of %d windows, want a piece of the long block past its first", piece, len(windows))
	}
	return strings.Split(piece, "/p")[0]
}

// TestAnOptionIsTheHitThroughTheWindowHoldingItsQuestion: an ask's parts stand in one window,
// named for the question that gives them their context, and a search for the one line of an
// option finds the ask through that window and names the option's own part - not the question,
// which the window is named for and whose text is its context.
func TestAnOptionIsTheHitThroughTheWindowHoldingItsQuestion(t *testing.T) {
	t.Parallel()
	const query = "graphite powder"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{query: apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "OPTS", "Lubricant choice", "Body text.")
	askID := apitest.CreateSearchAsk(t, handler, issue.Key, "Which lubricant for the bearings?", "Clock oil", "Graphite powder")
	question, option := apitest.AskPartID(t, database, askID, 0), apitest.AskPartID(t, database, askID, 2)
	windows := apitest.WindowTexts(t, database, "ask_part", "ask/"+askID)
	if len(windows) != 1 || windows[question] == "" {
		t.Fatalf("the ask's windows = %v, want one window named for its question part %q", windows, question)
	}
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+askID, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, database, embedder)

	response := apitest.SearchResponse(t, handler, "q="+url.QueryEscape(query))
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	hit := searchHit(t, response, "ask", askID)
	if hit.BlockID == nil || *hit.BlockID != option {
		t.Fatalf("block_id = %v, want the option's part %q rather than the question's %q", hit.BlockID, option, question)
	}
}

func TestMeaningSearchFindsOtherItemsPastOneAsksManyWindows(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"wibbleflorp": apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "CROWD", "Crowded windows", "Body text.")
	long := apitest.CreateSearchAsk(t, handler, issue.Key, "One question of many windows?")
	short := apitest.CreateSearchAsk(t, handler, issue.Key, "A short question on the same subject?")
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+short, apitest.AngledVector(0.5, 3))
	apitest.ProcessAllPending(t, database, embedder)
	crowdOneItemsWindows(t, database, embedder, "ask", refs.ItemAsk.WindowOwnerKey(long), "CROWD",
		contracts.SearchKindDepth+1, apitest.AngledVector(0.9, 10), apitest.AskPartID(t, database, long, 0))

	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	response := apitest.SearchResponse(t, handler, "q=wibbleflorp")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	searchHit(t, response, "ask", long)
	searchHit(t, response, "ask", short)
}

func TestProjectScopedSearchFindsItsAsksPastMoreNearerWindowsThanTheArmTakes(t *testing.T) {
	t.Parallel()
	requireAsksPastAnotherProjectsCrowd(t, "")
}

func TestAFilteredProjectScopedSearchFindsItsAsksPastThatCrowd(t *testing.T) {
	t.Parallel()
	requireAsksPastAnotherProjectsCrowd(t, "&author=alice")
}

func requireAsksPastAnotherProjectsCrowd(t *testing.T, filter string) {
	t.Helper()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"wibbleflorp": apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	loud := apitest.CreateInteractionIssue(t, handler, "LOUD", "Another project's issue", "Body text.")
	mine := apitest.CreateInteractionIssue(t, handler, "MINE", "This project's issue", "Body text.")

	own := make([]string, 0, 3)
	for index := range cap(own) {
		ask := apitest.CreateSearchAsk(t, handler, mine.Key, fmt.Sprintf("Question %d this project wants back?", index))
		own = append(own, ask)
		apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.5, 2+index))
	}
	crowd := apitest.CreateSearchAsk(t, handler, loud.Key, "A question of another project?")
	crowdOneItemsWindows(t, database, embedder, "ask", refs.ItemAsk.WindowOwnerKey(crowd), "LOUD",
		searchkit.SearchWindowCandidatesForTest+1, apitest.AngledVector(0.9, 1))
	apitest.ProcessAllPending(t, database, embedder)

	requireNoKeywordHit(t, handler, "q=wibbleflorp&project=MINE"+filter)
	response := apitest.SearchResponse(t, handler, "q=wibbleflorp&project=MINE"+filter)
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	for _, id := range own {
		searchHit(t, response, "ask", id)
	}

	unscoped := apitest.SearchResponse(t, handler, "q=wibbleflorp"+filter)
	searchHit(t, unscoped, "ask", crowd)
	for _, result := range unscoped.Results {
		if result.Kind == "ask" && slices.Contains(own, result.ID) {
			t.Fatalf("the unscoped search returned %s, so the crowd of %d windows does not fill the arm's %d candidates and this test proves nothing",
				result.ID, searchkit.SearchWindowCandidatesForTest+1, searchkit.SearchWindowCandidatesForTest)
		}
	}
}

// TestAFilteredMeaningSearchFindsTheAskItsFiltersKeep holds q's own three filters
// (searchRowFilters) inside a window arm's candidate limit. The route says ?status=, ?author= and
// ?updated_since= narrow every leg of the search (the route files of GET /api/v1/search), and the
// ask arm applies all three inside its ordered, limited candidate select (searchQueryMeaningBody),
// in every project scope. A filter applied above that limit would let one crowd of windows the
// filter cuts fill the candidate set, and the ask the filter keeps would be answered by nothing at
// all. A filtered search runs the joined statement whatever project it names (meaningStatementFor),
// so there is a case here for each filter, unscoped and scoped.
//
// The fixture is the crowd test's above with one filter's other side on every row of the crowd:
// searchWindowCandidates+1 windows, one more than the arm takes and every one of them nearer to
// the query than the ask under test, of one real ask - of bob rather than alice, on an issue in
// todo rather than in triage, written before the watermark rather than after it. Real, because
// each filter reads the ask's own row and its issue, and a window of no ask is dropped by the
// arm's own join instead, which would hold nothing about the filters. The crowd is of the same
// project as the ask, so a project predicate cannot be what cuts it in the scoped case either. The
// control is the same search with no filter, unscoped and scoped: there the crowd is the arm's
// whole candidate set, so the ask under test is not found, and what finds it in each case is the
// filter.
//
// The issue arm reads the same filters from columns of its own, so an issue stands on each side of
// every filter too. That arm holds no crowd: the unfiltered search finds both issues, and each
// filter leaves its own.
func TestAFilteredMeaningSearchFindsTheAskItsFiltersKeep(t *testing.T) {
	t.Parallel()
	const project, cutTitle, keptTitle, spec = "FLTR", "The issue every filter cuts", "The issue every filter keeps", "Body text."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		"wibbleflorp": apitest.QueryVector(),
		apitest.IssueEmbeddingText(cutTitle, spec):  apitest.AngledVector(0.6, 3),
		apitest.IssueEmbeddingText(keptTitle, spec): apitest.AngledVector(0.5, 4),
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	apitest.CreateSuggestionProject(t, handler, project)
	loud := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create bob's issue", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues", map[string]any{"project": project, "title": cutTitle, "spec": spec}, "bob"), http.StatusCreated)).Key
	crowd := apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "create bob's ask", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+loud+"/asks", map[string]any{"question": "Does every filter cut this ask?"}, "bob"), http.StatusCreated)).ID
	if patch := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+loud,
		map[string]any{"status": "todo"}, "alice"); patch.Code != http.StatusOK {
		t.Fatalf("move the crowd's issue to todo: status=%d body=%s", patch.Code, patch.Body.String())
	}

	var cut time.Time
	if err := database.Pool.QueryRow(context.Background(), "select now()").Scan(&cut); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}

	mine := apitest.CreateSearchIssue(t, handler, project, keptTitle, spec)
	kept := apitest.CreateSearchAsk(t, handler, mine, "A question this search wants back?")
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+kept, apitest.AngledVector(0.5, 2))
	crowdOneItemsWindows(t, database, embedder, "ask", refs.ItemAsk.WindowOwnerKey(crowd), project,
		searchkit.SearchWindowCandidatesForTest+1, apitest.AngledVector(0.9, 1))
	apitest.ProcessAllPending(t, database, embedder)

	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	scopes := []struct{ name, project string }{{"unscoped", ""}, {"scoped", project}}
	for _, scope := range scopes {
		query := url.Values{"q": {"wibbleflorp"}}
		if scope.project != "" {
			query.Set("project", scope.project)
		}
		unfiltered := apitest.SearchResponse(t, handler, query.Encode())
		searchHit(t, unfiltered, "ask", crowd)
		if hit := apitest.SearchResultOf(unfiltered, "ask", kept); hit != nil {
			t.Fatalf("the unfiltered %s search found the ask %s, so the crowd of %d windows does not fill the arm's %d candidates and the filters' cases prove nothing",
				scope.name, kept, searchkit.SearchWindowCandidatesForTest+1, searchkit.SearchWindowCandidatesForTest)
		}
		searchHit(t, unfiltered, "issue", loud)
		searchHit(t, unfiltered, "issue", mine)
	}
	for _, filter := range []struct{ name, value string }{
		{"author", "alice"},
		{"status", model.IssueStatusTriage},
		{"updated_since", cut.Format(time.RFC3339Nano)},
	} {
		for _, scope := range scopes {
			t.Run(filter.name+" "+scope.name, func(t *testing.T) {
				query := url.Values{"q": {"wibbleflorp"}, filter.name: {filter.value}}
				if scope.project != "" {
					query.Set("project", scope.project)
				}
				response := apitest.SearchResponse(t, handler, query.Encode())
				if response.Degraded != "" {
					t.Fatalf("Degraded = %q, want empty", response.Degraded)
				}
				searchHit(t, response, "ask", kept)
				searchHit(t, response, "issue", mine)
				for kind, id := range map[string]string{"ask": crowd, "issue": loud} {
					if apitest.SearchResultOf(response, kind, id) != nil {
						t.Errorf("the search found the %s %s, which the filter cuts", kind, id)
					}
				}
			})
		}
	}
}

// TestAnEndDateLeavesOutWhatWasWrittenFromItOn reads /api/v2/search-results, the one search route
// that takes an end date, by keywords and by meaning, of one project and of two: each reads and
// counts through a statement of its own (searchStatements).
func TestAnEndDateLeavesOutWhatWasWrittenFromItOn(t *testing.T) {
	t.Parallel()
	const near, far, spec = "ENDA", "ENDB", ""
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"wibbleflorp": apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	write := func(project, when string) map[string][]string {
		t.Helper()
		title := "Astrolabe " + when + " of " + project
		embedder.Vectors[apitest.IssueEmbeddingText(title, spec)] = apitest.AngledVector(0.9, 2)
		issue := apitest.CreateSearchIssue(t, handler, project, title, spec)
		ask := apitest.CreateSearchAsk(t, handler, issue, "Which astrolabe "+when+" the date?")
		apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.8, 3))
		return map[string][]string{
			"issue":    {issue},
			"document": {testserver.CreateProjectDocument(t, handler, project, "Chart "+when, "# Chart\n\nThe astrolabe "+when+" the date.\n").ID},
			"comment": {apitest.SearchComment(t, handler, issue, "alice", "The astrolabe comment "+when+" the date."),
				searchIssueMessage(t, handler, issue, "alice", "The astrolabe message "+when+" the date.")},
			"ask": {ask},
		}
	}
	before, after := map[string]map[string][]string{}, map[string]map[string][]string{}
	for _, project := range []string{near, far} {
		apitest.CreateSuggestionProject(t, handler, project)
		before[project] = write(project, "before")
	}
	var end time.Time
	if err := database.Pool.QueryRow(t.Context(), "select now()").Scan(&end); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	for _, project := range []string{near, far} {
		after[project] = write(project, "after")
	}
	apitest.ProcessAllPending(t, database, embedder)

	items := func(written map[string]map[string][]string, projects, kinds []string) []string {
		var items []string
		for _, project := range projects {
			for _, kind := range kinds {
				for _, id := range written[project][kind] {
					items = append(items, kind+" "+id)
				}
			}
		}
		return items
	}
	for _, asked := range []struct {
		name  string
		query url.Values
		kinds []string
	}{
		{"keywords", url.Values{"q": {"astrolabe"}, "keywords_only": {"true"}}, []string{"issue", "document", "comment", "ask"}},
		{"meaning", url.Values{"q": {"wibbleflorp"}}, []string{"issue", "ask"}},
	} {
		for _, projects := range [][]string{{near}, {near, far}} {
			t.Run(asked.name+" of "+strings.Join(projects, " and "), func(t *testing.T) {
				answer := func(more url.Values) search.SearchResultsV2ForTest {
					t.Helper()
					query := url.Values{"project": projects, "limit": {"50"}}
					maps.Copy(query, asked.query)
					maps.Copy(query, more)
					target := "/api/v2/search-results?" + query.Encode()
					return apitest.DecodeBody[search.SearchResultsV2ForTest](t, apitest.WantStatus(t, "GET "+target,
						apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK))
				}
				require := func(what string, got search.SearchResultsV2ForTest, want []string) {
					t.Helper()
					found := make([]string, len(got.Items))
					for index, item := range got.Items {
						found[index] = item.Kind + " " + item.ID
					}
					slices.Sort(found)
					slices.Sort(want)
					if !slices.Equal(found, want) || got.Total != len(want) {
						t.Errorf("%s: found %v and counted %d, want %v", what, found, got.Total, want)
					}
				}
				ended := items(before, projects, asked.kinds)
				require("with no end date", answer(nil), append(items(after, projects, asked.kinds), ended...))
				require("up to the date", answer(url.Values{"to": {end.Format(time.RFC3339Nano)}}), ended)
			})
		}
	}
}

func crowdOneItemsWindows(
	t *testing.T, database *store.Store, embedder embed.Embedder, kind, owner, project string, rows int, vector []float32, blocks ...string,
) {
	t.Helper()
	if len(blocks) == 0 {
		blocks = []string{"b1"}
	}
	if err := storetest.WithoutStatementTimeout(context.Background(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select $6, $5 || '#c' || n, 'another window of one item',
		       md5(n::text), md5(n::text), $1, $2::vector, now(),
		       array[($7::text[])[1 + n % cardinality($7::text[])]], $3
		from generate_series(1, $4) n
	`, embedder.Identity(), embed.Literal(vector), project, rows, owner, searchMeaningArmKinds[kind], blocks)
		return err
	}); err != nil {
		t.Fatalf("write %d windows of %s %s: %v", rows, kind, owner, err)
	}
}

func TestAFilteredProjectScopedSearchAnswersForUnlabelledVectors(t *testing.T) {
	t.Parallel()
	const project, title, spec = "UNFL", "An unlabelled subject", "Body text."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		"wibbleflorp":                           apitest.QueryVector(),
		apitest.IssueEmbeddingText(title, spec): apitest.AngledVector(0.9, 2),
	}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, project, title, spec)
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "A remark to find."}, "alice")
	ask := apitest.CreateSearchAsk(t, handler, issue.Key, "A question to find?")
	document := testserver.UploadSearchDocument(t, handler, issue.Key, "notes.md", "A document to find.\n")
	testserver.WindowOwedOwners(t, deps)
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment.ID, apitest.AngledVector(0.9, 3))
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.9, 5))
	apitest.EmbedWindowsAs(t, database, embedder, "document_block", document.ID, apitest.AngledVector(0.9, 6))
	apitest.ProcessAllPending(t, database, embedder)

	if _, err := database.Pool.Exec(context.Background(), "update embeddings set project_key = null"); err != nil {
		t.Fatalf("unlabel the stored rows: %v", err)
	}
	if labelled := apitest.CountRows(t, database, "select count(*) from embeddings where project_key is not null"); labelled != 0 {
		t.Fatalf("%d embeddings rows are still labelled, want none", labelled)
	}

	requireNoKeywordHit(t, handler, "q=wibbleflorp&author=alice&project="+project)
	scoped := apitest.SearchResponse(t, handler, "q=wibbleflorp&author=alice&project="+project)
	if scoped.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", scoped.Degraded)
	}
	for _, want := range []struct{ kind, id string }{
		{"issue", issue.Key},
		{"ask", ask},
	} {
		searchHit(t, scoped, want.kind, want.id)
	}
	for _, unread := range []struct{ kind, id string }{
		{"comment", comment.ID},
		{"document", document.ID},
	} {
		if hit := apitest.SearchResultOf(scoped, unread.kind, unread.id); hit != nil {
			t.Fatalf("the scoped search found the %s %s, want none: the present's meaning statement reads no %s window", unread.kind, unread.id, unread.kind)
		}
	}

	unscoped := apitest.SearchResponse(t, handler, "q=wibbleflorp&author=alice")
	if unscoped.Degraded != "" {
		t.Fatalf("unscoped Degraded = %q, want empty", unscoped.Degraded)
	}
	owned := make([]displaymodel.SearchResult, 0, len(unscoped.Results))
	for _, result := range unscoped.Results {
		if resultProject(result) == project {
			owned = append(owned, result)
		}
	}
	if len(owned) != 2 {
		t.Fatalf("the unscoped search found %d rows of %s, want the fixture's two the present reads by meaning; this test compares the two pages, so an unscoped page missing one proves nothing: %+v",
			len(owned), project, unscoped.Results)
	}
	if got, want := searchResultKeys(scoped.Results), searchResultKeys(owned); !slices.Equal(got, want) {
		t.Errorf("the scoped search returned %v, want %v: what the unscoped search found of %s, which no project_key predicate filtered",
			got, want, project)
	}
}

func resultProject(result displaymodel.SearchResult) string {
	if result.Owner.Kind == "issue" {
		project, _, _ := strings.Cut(result.Owner.Key, "-")
		return project
	}
	return result.Owner.Project
}

func searchResultKeys(results []displaymodel.SearchResult) []string {
	keys := make([]string, 0, len(results))
	for _, result := range results {
		keys = append(keys, result.Kind+"/"+result.ID)
	}
	slices.Sort(keys)
	return keys
}
