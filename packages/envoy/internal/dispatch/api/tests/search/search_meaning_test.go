//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestSearchFindsAMeaningOnlyMatch is LEGION-549's acceptance criterion: a query sharing no word
// with the right issue, that means the same thing, finds it - here via a fake embedder's
// deterministic cosine match, since keyword search (websearch_to_tsquery) cannot match a query
// term absent from the corpus at all.
func TestSearchFindsAMeaningOnlyMatch(t *testing.T) {
	t.Parallel()
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(title, spec): apitest.AngledVector(0.9, 2),
		"wibbleflorp":                           apitest.QueryVector(),
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "MEAN", title, spec)
	apitest.ProcessAllPending(t, database, embedder)

	requireNoKeywordHit(t, handler, "q=wibbleflorp")

	response := apitest.SearchResponse(t, handler, "q=wibbleflorp")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", response.Degraded)
	}
	if len(response.Results) != 1 || response.Results[0].ID != issue.Key {
		t.Fatalf("Results = %+v, want exactly one result: the issue %q", response.Results, issue.Key)
	}
}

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
// all; at or above it, it does.
func TestSearchMeaningFloorExcludesWeakMatches(t *testing.T) {
	t.Parallel()
	const belowFloor = 0.1
	const atFloor = 0.25
	const weakTitle, lineTitle, spec = "Unrelated quarterly budget notes", "Right at the line", "Body text."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(weakTitle, spec): apitest.AngledVector(belowFloor, 2),
		apitest.IssueEmbeddingText(lineTitle, spec): apitest.AngledVector(atFloor, 3),
		"wibbleflorp": apitest.QueryVector(),
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	weak := apitest.CreateInteractionIssue(t, handler, "WEAK", weakTitle, spec)
	line := apitest.CreateInteractionIssue(t, handler, "LINE", lineTitle, spec)
	apitest.ProcessAllPending(t, database, embedder)

	response := apitest.SearchResponse(t, handler, "q=wibbleflorp")
	ids := make(map[string]bool, len(response.Results))
	for _, result := range response.Results {
		ids[result.ID] = true
	}
	if ids[weak.Key] {
		t.Errorf("a %.2f-similarity match appeared in results; want it excluded below searchMeaningFloor (0.25)", belowFloor)
	}
	if !ids[line.Key] {
		t.Errorf("a %.2f-similarity match (at the floor) did not appear; want >= searchMeaningFloor included", atFloor)
	}
}

// TestSearchAnswersKeywordOnlyWhenTheEmbedderFails is the acceptance criterion "with the embedder
// down, search answers with keyword results and says it did": a request whose query embedding
// fails still returns the ordinary keyword hit, with Degraded naming why. The issue create's
// related-item check tries the embedder too, so only calls made after it answered are the
// search's.
func TestSearchAnswersKeywordOnlyWhenTheEmbedderFails(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Err: errors.New("bedrock: simulated outage")}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "DEGR", "Astrolabe calibration guide", "Keyword body text.")
	embedder.CallsMu.Lock()
	before := embedder.Calls
	embedder.CallsMu.Unlock()

	response := apitest.SearchResponse(t, handler, "q=astrolabe")
	if response.Degraded != contracts.SearchDegradedEmbedderUnavailable {
		t.Fatalf("Degraded = %q, want %q", response.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	if len(response.Results) != 1 || response.Results[0].ID != issue.Key {
		t.Fatalf("Results = %+v, want the one keyword match for %q", response.Results, issue.Key)
	}
	embedder.CallsMu.Lock()
	defer embedder.CallsMu.Unlock()
	if embedder.Calls == before {
		t.Error("the search never called the embedder; the fallback path should still try the query's embedding")
	}
}

// TestSearchAnswersKeywordOnlyWithNoEmbedderConfigured covers the other half of "a Dispatch
// without model-service credentials": Deps.Embedder is nil, exactly the production boot state
// when the default Bedrock client's AWS config load fails (cmd/dispatch's newEmbedder), and
// search still answers, keyword-only, saying so.
func TestSearchAnswersKeywordOnlyWithNoEmbedderConfigured(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "NOEM", "Astrolabe calibration guide", "Keyword body text.")

	response := apitest.SearchResponse(t, handler, "q=astrolabe")
	if response.Degraded != contracts.SearchDegradedEmbedderUnavailable {
		t.Fatalf("Degraded = %q, want %q", response.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	if len(response.Results) != 1 || response.Results[0].ID != issue.Key {
		t.Fatalf("Results = %+v, want the one keyword match for %q", response.Results, issue.Key)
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
// search.go's "fused" CTE sums (grouped by (kind, id), the invariant Round 3's review of PR #1764
// flagged a second per-kind list must preserve): reciprocal rank fusion of the lists that hold a
// hit (searchBM25Fused), each contributing 1/(searchFusionK + place). An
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
	first, second := 1.0/(core.SearchFusionKForTest+1), 1.0/(core.SearchFusionKForTest+2)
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

// TestSearchAndWritesRideOutAnAzureOutage drives the real embed.AzureClient against a stand-in
// Azure endpoint. While it answers 500, search answers its keyword hits and says it is
// degraded, a message is still written, and the queue keeps the message's row pending rather
// than dead-lettering it (the canary call fails too, so the failure is never the row's own).
// Once the endpoint answers 200 and the queue runs again, the message is embedded under the
// Azure identity, the coverage report says so, and search ranks it by meaning, not degraded.
// The post is a message because the present's meaning search reads message windows and finds no
// comment by meaning alone (searchMeaningUnindexedKinds).
func TestSearchAndWritesRideOutAnAzureOutage(t *testing.T) {
	t.Parallel()
	const messageBody = "Recalibrate the theodolite before the survey."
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
			case strings.Contains(text, messageBody):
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
	message := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": messageBody}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create message while Azure answers 500: status=%d body=%s", message.Code, message.Body.String())
	}
	messageID := apitest.DecodeBody[model.Message](t, message).ID

	ctx := context.Background()
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, client)
	var embeddedDuringOutage, dead bool
	messageWindow := "select %s from embeddings where kind = 'message_block' and split_part(id, '#', 1) = 'message/' || $1"
	if err := database.Pool.QueryRow(ctx, fmt.Sprintf(messageWindow, "embedding is not null, dead"), messageID).Scan(&embeddedDuringOutage, &dead); err != nil {
		t.Fatalf("read the window of the message's blocks: %v", err)
	}
	if embeddedDuringOutage || dead {
		t.Fatalf("message row embedded=%v dead=%v while Azure answers 500, want pending: not embedded, not dead", embeddedDuringOutage, dead)
	}

	if _, err := database.Pool.Exec(ctx, "update embeddings set next_attempt_at = now() where embedded_hash is distinct from content_hash"); err != nil {
		t.Fatalf("end the retry backoff: %v", err)
	}
	healthy.Store(true)
	apitest.ProcessAllPending(t, database, client)

	var identity string
	var current bool
	if err := database.Pool.QueryRow(ctx, fmt.Sprintf(messageWindow, "coalesce(model, ''), embedding is not null and embedded_hash = content_hash"), messageID).Scan(&identity, &current); err != nil {
		t.Fatalf("read the window of the message's blocks: %v", err)
	}
	if !current || identity != client.Identity() {
		t.Fatalf("the message's window current=%v model=%q once Azure answers 200, want current under %q", current, identity, client.Identity())
	}
	report := searchCoverageResponse(t, handler)
	requireCoverageIdentity(t, report, client.Identity(), "azure", "embed-v-4-0")
	if report.Kinds.MessageBlock.Current != 1 || report.Kinds.MessageBlock.Lacking != 0 {
		t.Errorf("message_block coverage = %+v, want the message's one window current", report.Kinds.MessageBlock)
	}

	recovered := apitest.SearchResponse(t, handler, "q=wibbleflorp")
	if recovered.Degraded != "" {
		t.Fatalf("Degraded = %q once Azure answers 200, want empty", recovered.Degraded)
	}
	if len(recovered.Results) != 1 || recovered.Results[0].Kind != "message" || recovered.Results[0].ID != messageID {
		t.Fatalf("Results = %+v once Azure answers 200, want the message %q as a meaning hit", recovered.Results, messageID)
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

// TestMeaningSearchFindsAMessageByItsBestBlock: a message of three paragraphs is embedded as one
// window over all three, and a hit on that window names the block whose own text ranks highest
// for the query, not the message's first block. A message keeps no block texts of its own, so
// each covered block is ranked on the excerpt its row holds (searchPageAndTailReading), which
// for paragraphs this short is the whole paragraph.
func TestMeaningSearchFindsAMessageByItsBestBlock(t *testing.T) {
	t.Parallel()
	const query = "theodolite recalibration"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{query: apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "BEST", "Survey gear", "Body text.")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Alpha notes on the mounting bracket.\n\nBeta notes on the tripod legs.\n\nThe theodolite needs recalibration before the survey.",
	}, "alice")
	windows := apitest.WindowTexts(t, database, "message_block", "message/"+message.ID)
	if len(windows) != 1 || windows["b1"] == "" {
		t.Fatalf("the message's windows = %v, want one window named for its first block", windows)
	}
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+message.ID, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, database, embedder)

	response := apitest.SearchResponse(t, handler, "q="+url.QueryEscape(query))
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	hit := searchHit(t, response, "message", message.ID)
	if hit.BlockID == nil || *hit.BlockID != "b3" {
		t.Fatalf("block_id = %v, want b3, the block holding the query's words", hit.BlockID)
	}
}

// TestALongBlocksTailIsFoundByMeaning is what windows are for: one message block of the most
// text a block may hold (contracts.DispatchBlockUnits), many times what one window holds, whose
// only distinctive passage is at its end. The block is embedded as the pieces that cover it
// (itemblocks.Windows), and the piece holding its tail is the only one this query matches. The
// query shares no term with the message, so no keyword leg can find it, and the hit names the
// long block. The block is a message's because the present finds no document or comment by
// meaning alone (searchMeaningUnindexedKinds).
func TestALongBlocksTailIsFoundByMeaning(t *testing.T) {
	t.Parallel()
	const tail = "Vernier scales are read against the limb."
	const line = "Routine survey notes repeated at length. "
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"wibbleflorp": apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "TAIL", "Long block", "Body text.")
	body := strings.Repeat(line, (contracts.DispatchBlockUnits-len(tail))/len(line)) + tail
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": body}, "alice")

	block := embedLongBlocksTail(t, database, embedder, "message_block", "message/"+message.ID, tail)
	apitest.ProcessAllPending(t, database, embedder)

	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	response := apitest.SearchResponse(t, handler, "q=wibbleflorp")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	hit := searchHit(t, response, "message", message.ID)
	if hit.BlockID == nil || *hit.BlockID != block {
		t.Fatalf("block_id = %v, want the long block %q", hit.BlockID, block)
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

// TestMeaningSearchFindsOtherItemsPastOneLongMessagesWindows is why a window arm takes
// searchWindowCandidates candidates rather than the contracts.SearchKindDepth items it keeps.
// One message of more than that many windows, every one of them matching the query more
// closely than anything else, fills the message arm on its own; the arm's `distinct on (id)`
// then yields that one message, and every other message the query matches by meaning is lost.
// An ask, whose arm is its own, stands beside them as the rest of the page.
//
// The message arm reads an exact order here with no index dropped: its walk of the message
// windows' own index (searchMeaningCandidates) finds fewer rows than its limit in a corpus this
// small, so the arm takes the exact sort of the same rows instead, and only the candidate depth
// decides which items survive.
func TestMeaningSearchFindsOtherItemsPastOneLongMessagesWindows(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"wibbleflorp": apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "CROWD", "Crowded windows", "Body text.")
	const windowChars = 1200
	paragraphs := make([]string, contracts.SearchKindDepth+1)
	for index := range paragraphs {
		line := fmt.Sprintf("Passage %04d of the long message. ", index)
		paragraphs[index] = strings.Repeat(line, 1+windowChars/len(line))[:windowChars]
	}
	long := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": strings.Join(paragraphs, "\n\n")}, "alice")
	short := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "A short note on the same subject."}, "alice")
	ask := apitest.CreateIssueAsk(t, handler, issue.Key, "One question on the same subject?")

	windows := apitest.WindowTexts(t, database, "message_block", "message/"+long.ID)
	if len(windows) <= contracts.SearchKindDepth {
		t.Fatalf("the long message holds %d windows, want more than the %d items an arm keeps", len(windows), contracts.SearchKindDepth)
	}
	for index, id := range slices.Sorted(maps.Keys(windows)) {
		embedder.Vectors[windows[id]] = apitest.AngledVector(0.9-float64(index)*0.0001, 10+index)
	}
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+short.ID, apitest.AngledVector(0.5, 3))
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.5, 4))
	apitest.ProcessAllPending(t, database, embedder)

	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	response := apitest.SearchResponse(t, handler, "q=wibbleflorp")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	searchHit(t, response, "message", long.ID)
	searchHit(t, response, "message", short.ID)
	searchHit(t, response, "ask", ask)
}

// TestProjectScopedSearchFindsItsMessagesPastMoreNearerWindowsThanTheArmTakes holds a window
// arm's project predicate inside its candidate limit. The arm takes searchWindowCandidates
// windows through its index. A project filter above that limit would let the windows of every
// project fill the candidate set, and would then keep whichever of them belong to the project
// that asked, so a small project's windows lose to a larger project's nearer ones. The message
// arm reads the project on the window row itself (meaningProjectScope.candidateProject) inside
// its candidate select, so the limit is spent on that project alone.
func TestProjectScopedSearchFindsItsMessagesPastMoreNearerWindowsThanTheArmTakes(t *testing.T) {
	t.Parallel()
	requireMessagesPastAnotherProjectsCrowd(t, "")
}

// TestAFilteredProjectScopedSearchFindsItsMessagesPastThatCrowd is the test above over the joined
// statement, which a filtered search runs (meaningStatementFor). The joined message arm reads the
// project off the message's issue (i.project_key) inside its candidate select, as the scoped arm
// reads the row's own column there. alice wrote every message of the fixture, so the author filter
// keeps the crowd and the project alone cuts it.
func TestAFilteredProjectScopedSearchFindsItsMessagesPastThatCrowd(t *testing.T) {
	t.Parallel()
	requireMessagesPastAnotherProjectsCrowd(t, "&author=alice")
}

func requireMessagesPastAnotherProjectsCrowd(t *testing.T, filter string) {
	t.Helper()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"wibbleflorp": apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	loud := apitest.CreateInteractionIssue(t, handler, "LOUD", "Another project's issue", "Body text.")
	mine := apitest.CreateInteractionIssue(t, handler, "MINE", "This project's issue", "Body text.")

	own := make([]string, 0, 3)
	for index := range cap(own) {
		message := apitest.CreateIssueMessage(t, handler, mine.Key,
			map[string]any{"body": fmt.Sprintf("Message %d this project wants back.", index)}, "alice")
		own = append(own, message.ID)
		apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+message.ID, apitest.AngledVector(0.5, 2+index))
	}
	crowd := apitest.CreateIssueMessage(t, handler, loud.Key, map[string]any{"body": "A message of another project."}, "alice")
	crowdOneItemsWindows(t, database, embedder, "message", refs.ItemMessage.WindowOwnerKey(crowd.ID), "LOUD",
		core.SearchWindowCandidatesForTest+1, apitest.AngledVector(0.9, 1))
	apitest.ProcessAllPending(t, database, embedder)

	requireNoKeywordHit(t, handler, "q=wibbleflorp&project=MINE"+filter)
	response := apitest.SearchResponse(t, handler, "q=wibbleflorp&project=MINE"+filter)
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	for _, id := range own {
		searchHit(t, response, "message", id)
	}

	unscoped := apitest.SearchResponse(t, handler, "q=wibbleflorp"+filter)
	searchHit(t, unscoped, "message", crowd.ID)
	for _, result := range unscoped.Results {
		if result.Kind == "message" && slices.Contains(own, result.ID) {
			t.Fatalf("the unscoped search returned %s, so the crowd of %d windows does not fill the arm's %d candidates and this test proves nothing",
				result.ID, core.SearchWindowCandidatesForTest+1, core.SearchWindowCandidatesForTest)
		}
	}
}

// TestAFilteredMeaningSearchFindsTheMessageItsFiltersKeep holds q's own three filters
// (searchRowFilters) inside a window arm's candidate limit. The route says ?status=, ?author= and
// ?updated_since= narrow every leg of the search (the route files of GET /api/v1/search), and the
// message arm applies all three inside its ordered, limited candidate select
// (buildSearchMeaningBody), in every project scope. A filter applied above that limit would let
// one crowd of windows the filter cuts fill the candidate set, and the message the filter keeps
// would be answered by nothing at all. A filtered search runs the joined statement whatever
// project it names (meaningStatementFor), so there is a case here for each filter, unscoped and
// scoped.
//
// The fixture is the crowd test's above with one filter's other side on every row of the crowd:
// searchWindowCandidates+1 windows, one more than the arm takes and every one of them nearer to
// the query than the message under test, of one real message - of bob rather than alice, on an
// issue in todo rather than in triage, written before the watermark rather than after it. Real,
// because each filter reads the message's own row and its issue, and a window of no message is
// dropped by the arm's own join instead, which would hold nothing about the filters. The crowd is
// of the same project as the message, so a project predicate cannot be what cuts it in the scoped
// case either. The control is the same search with no filter, unscoped and scoped: there the crowd
// is the arm's whole candidate set, so the message under test is not found, and what finds it in
// each case is the filter.
//
// The issue and the ask arms read the same filters from columns of their own, so an issue and an
// ask stand on each side of every filter too. Those arms hold no crowd: the unfiltered search finds
// both sides, and each filter leaves its own.
func TestAFilteredMeaningSearchFindsTheMessageItsFiltersKeep(t *testing.T) {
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
	crowd := apitest.CreateIssueMessage(t, handler, loud,
		map[string]any{"body": "A message every filter cuts."}, "bob")
	cutAsk := apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "create bob's ask", apitest.DispatchRequest(t, handler, http.MethodPost,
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
	kept := apitest.CreateIssueMessage(t, handler, mine,
		map[string]any{"body": "A message this search wants back."}, "alice")
	keptAsk := apitest.CreateSearchAsk(t, handler, mine, "Does every filter keep this ask?")
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+kept.ID, apitest.AngledVector(0.5, 2))
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+cutAsk, apitest.AngledVector(0.6, 5))
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+keptAsk, apitest.AngledVector(0.5, 6))
	crowdOneItemsWindows(t, database, embedder, "message", refs.ItemMessage.WindowOwnerKey(crowd.ID), project,
		core.SearchWindowCandidatesForTest+1, apitest.AngledVector(0.9, 1))
	apitest.ProcessAllPending(t, database, embedder)

	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	scopes := []struct{ name, project string }{{"unscoped", ""}, {"scoped", project}}
	for _, scope := range scopes {
		query := url.Values{"q": {"wibbleflorp"}}
		if scope.project != "" {
			query.Set("project", scope.project)
		}
		unfiltered := apitest.SearchResponse(t, handler, query.Encode())
		searchHit(t, unfiltered, "message", crowd.ID)
		if hit := apitest.SearchResultOf(unfiltered, "message", kept.ID); hit != nil {
			t.Fatalf("the unfiltered %s search found the message %s, so the crowd of %d windows does not fill the arm's %d candidates and the filters' cases prove nothing",
				scope.name, kept.ID, core.SearchWindowCandidatesForTest+1, core.SearchWindowCandidatesForTest)
		}
		searchHit(t, unfiltered, "issue", loud)
		searchHit(t, unfiltered, "issue", mine)
		searchHit(t, unfiltered, "ask", cutAsk)
		searchHit(t, unfiltered, "ask", keptAsk)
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
				searchHit(t, response, "message", kept.ID)
				searchHit(t, response, "issue", mine)
				searchHit(t, response, "ask", keptAsk)
				for kind, id := range map[string]string{"message": crowd.ID, "issue": loud, "ask": cutAsk} {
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
	write := func(project, when string) map[string]string {
		t.Helper()
		title := "Astrolabe " + when + " of " + project
		embedder.Vectors[apitest.IssueEmbeddingText(title, spec)] = apitest.AngledVector(0.9, 2)
		issue := apitest.CreateSearchIssue(t, handler, project, title, spec)
		items := map[string]string{
			"issue":    issue,
			"document": testserver.CreateProjectDocument(t, handler, project, "Chart "+when, "# Chart\n\nThe astrolabe "+when+" the date.\n").ID,
			"comment":  apitest.SearchComment(t, handler, issue, "alice", "The astrolabe comment "+when+" the date."),
			"ask":      apitest.CreateSearchAsk(t, handler, issue, "Which astrolabe "+when+" the date?"),
			"message":  searchIssueMessage(t, handler, issue, "alice", "The astrolabe message "+when+" the date."),
		}
		apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+items["ask"], apitest.AngledVector(0.8, 3))
		apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+items["message"], apitest.AngledVector(0.7, 4))
		return items
	}
	before, after := map[string]map[string]string{}, map[string]map[string]string{}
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

	items := func(written map[string]map[string]string, projects, kinds []string) []string {
		var items []string
		for _, project := range projects {
			for _, kind := range kinds {
				items = append(items, kind+" "+written[project][kind])
			}
		}
		return items
	}
	for _, search := range []struct {
		name  string
		query url.Values
		kinds []string
	}{
		{"keywords", url.Values{"q": {"astrolabe"}, "keywords_only": {"true"}}, []string{"issue", "document", "comment", "ask", "message"}},
		{"meaning", url.Values{"q": {"wibbleflorp"}}, []string{"issue", "ask", "message"}},
	} {
		for _, projects := range [][]string{{near}, {near, far}} {
			t.Run(search.name+" of "+strings.Join(projects, " and "), func(t *testing.T) {
				answer := func(more url.Values) api.SearchResultsV2ForTest {
					t.Helper()
					query := url.Values{"project": projects, "limit": {"50"}}
					maps.Copy(query, search.query)
					maps.Copy(query, more)
					target := "/api/v2/search-results?" + query.Encode()
					return apitest.DecodeBody[api.SearchResultsV2ForTest](t, apitest.WantStatus(t, "GET "+target,
						apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK))
				}
				require := func(what string, got api.SearchResultsV2ForTest, want []string) {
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
				ended := items(before, projects, search.kinds)
				require("with no end date", answer(nil), append(items(after, projects, search.kinds), ended...))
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
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message to find."}, "alice")
	ask := apitest.CreateSearchAsk(t, handler, issue.Key, "A question to find?")
	document := testserver.UploadSearchDocument(t, handler, issue.Key, "notes.md", "A document to find.\n")
	testserver.WindowOwedOwners(t, deps)
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment.ID, apitest.AngledVector(0.9, 3))
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+message.ID, apitest.AngledVector(0.9, 4))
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
		{"message", message.ID},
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
	if len(owned) != 3 {
		t.Fatalf("the unscoped search found %d rows of %s, want the fixture's three the present reads by meaning; this test compares the two pages, so an unscoped page missing one proves nothing: %+v",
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
