package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
)

type rerankForTest func(context.Context, string, []rerank.Input) ([]int, error)

func (f rerankForTest) Identity() string { return "test" }
func (f rerankForTest) Rerank(ctx context.Context, query string, inputs []rerank.Input) ([]int, error) {
	return f(ctx, query, inputs)
}

func TestSearchReranksBeforePaginationAndKeepsOrderOnFailure(t *testing.T) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	first := createInteractionIssue(t, handler, "RERANK", "Cormorant roster", "Cormorant roster: featured birds on the north shore.")
	second := createInteractionIssue(t, handler, "RERANK2", "Cormorant inventory", "Cormorant inventory: count the boats on the south shore.")
	const target = "/api/v1/search/results?q=cormorant&kind=issue"
	read := func(t *testing.T, suffix string) ([]string, string, storedSearchRecord) {
		t.Helper()
		response := serveSearch(handler, searchAs(target+suffix, "alice", "rerank-route-test"))
		if response.Code != 200 {
			t.Fatalf("search returned %d: %s", response.Code, response.Body.String())
		}
		var body struct {
			RerankFallback string                `json:"rerank_fallback"`
			Results        []struct{ ID string } `json:"results"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, result := range body.Results {
			ids = append(ids, result.ID)
		}
		id := searchIDOf(t, target+suffix, response)
		served.detached.Wait()
		return ids, body.RerankFallback, oneSearchRecord(t, database, "id = $1::uuid", id)
	}
	original, _, _ := read(t, "&limit=2")
	if len(original) != 2 || !slices.Contains(original, first.Key) || !slices.Contains(original, second.Key) {
		t.Fatalf("control search must find both fixture issues; got %v", original)
	}
	for _, tc := range []struct {
		name, suffix, fallback string
		client                 rerankForTest
		want                   []string
	}{
		{"success", "&limit=1", "", func(_ context.Context, _ string, _ []rerank.Input) ([]int, error) { return []int{1, 0}, nil }, original[1:]},
		{"offset", "&limit=1&offset=1", "", func(_ context.Context, _ string, _ []rerank.Input) ([]int, error) { return []int{1, 0}, nil }, original[:1]},
		{"error", "&limit=2", "failed", func(_ context.Context, _ string, _ []rerank.Input) ([]int, error) {
			return nil, errors.New("provider unavailable")
		}, original},
		{"timeout", "&limit=2", "timed_out", func(ctx context.Context, _ string, _ []rerank.Input) ([]int, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, original},
		{"malformed", "&limit=2", "failed", func(_ context.Context, _ string, _ []rerank.Input) ([]int, error) { return []int{1, 1}, nil }, original},
		{"keystroke", "&limit=2&keywords_only=true", "", nil, original},
		{"after prefix", "&limit=2&offset=50", "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			served.deps.SearchReranking = SearchReranking{Timeout: 50 * time.Millisecond, Client: rerankForTest(func(ctx context.Context, query string, inputs []rerank.Input) ([]int, error) {
				calls++
				if tc.client == nil {
					t.Error("reranker called for an ineligible search")
					return nil, errors.New("unexpected call")
				}
				if query != "cormorant" || len(inputs) != 2 {
					t.Fatalf("provider input for %q: got %d hits, want 2 for cormorant", query, len(inputs))
				}
				for i, input := range inputs {
					if input.Kind != "issue" || input.OwnerKey != original[i] || input.OwnerTitle == "" || !strings.Contains(input.Text, "shore.") {
						t.Errorf("provider input %d missing indexed issue data: %+v", i, input)
					}
				}
				return tc.client(ctx, query, inputs)
			})}
			got, fallback, record := read(t, tc.suffix)
			if !slices.Equal(got, tc.want) || fallback != tc.fallback {
				t.Errorf("search returned %v with fallback %q, want %v with fallback %q", got, fallback, tc.want, tc.fallback)
			}
			if tc.client != nil && calls != 1 {
				t.Errorf("full search called the reranker %d times, want once", calls)
			}
			wantOutcome := tc.fallback
			if wantOutcome == "" && tc.client != nil {
				wantOutcome = "reranked"
			}
			var outcomes []string
			for _, step := range record.Steps {
				if step.Name == "rerank" {
					outcomes = append(outcomes, step.Outcome)
				}
			}
			if wantOutcome == "" && len(outcomes) != 0 || wantOutcome != "" && !slices.Equal(outcomes, []string{wantOutcome}) {
				t.Errorf("recorded rerank outcomes %v, want %q", outcomes, wantOutcome)
			}
		})
	}
}

func TestSearchRerankKeepsNamedKeyConditions(t *testing.T) {
	t.Parallel()
	const query = "RCOND-1 -slate"
	const excludedTitle, excludedSpec = "Slate roster", "Check the slate each morning."
	const literalTitle, literalSpec = "Harbour inventory", "The inventory refers to RCOND-1."
	const meaningTitle, meaningSpec = "Coastal duties", "The keeper records each visit."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		query: queryVector(),
		issueEmbeddingText(excludedTitle, excludedSpec): angledVector(0.9, 2),
		issueEmbeddingText(literalTitle, literalSpec):   angledVector(0.85, 3),
		issueEmbeddingText(meaningTitle, meaningSpec):   angledVector(0.8, 4),
	}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	excluded := createInteractionIssue(t, handler, "RCOND", excludedTitle, excludedSpec).Key
	literal := createInteractionIssue(t, handler, "RLIT", literalTitle, literalSpec).Key
	meaning := createInteractionIssue(t, handler, "RMEAN", meaningTitle, meaningSpec).Key
	processAllPending(t, database, embedder)
	lookup := url.Values{"q": {query}, "kind": {"issue"}}.Encode()
	control := searchResponse(t, handler, lookup)
	if control.Degraded != "" || control.Query.Broadened || len(control.Results) != 3 ||
		control.Results[0].ID != literal || control.Results[1].ID != excluded || control.Results[2].ID != meaning {
		t.Fatalf("fixture must find the named issue by meaning without giving it the lead: %+v", control)
	}

	served.deps.SearchReranking = SearchReranking{
		Timeout: time.Second,
		Client: rerankForTest(func(context.Context, string, []rerank.Input) ([]int, error) {
			return []int{0, 2, 1}, nil
		}),
	}
	got := searchResponse(t, handler, lookup)
	if got.RerankFallback != "" || len(got.Results) != 3 ||
		got.Results[0].ID != literal || got.Results[1].ID != meaning || got.Results[2].ID != excluded {
		t.Fatalf("a named meaning hit must keep its reranked position when its text fails the exclusion: %+v", got)
	}
}

func TestSearchRerankKeepsNamedKeysAndOwnersAhead(t *testing.T) {
	t.Parallel()
	page := searchPage{SearchResponse: displaymodel.SearchResponse{Limit: 6}}
	page.Results = []displaymodel.SearchResult{
		{Kind: "issue", ID: "KEY-1", Href: "/issues/KEY-1"},
		{Kind: "issue", ID: "OWN-1", Href: "/issues/OWN-1", Rank: 0.045},
		{Kind: "document", ID: "doc-1", Owner: model.SearchOwner{Kind: "issue", Key: "OWN-1"}, Snippet: "first document"},
		{Kind: "comment", ID: "comment-1"},
		{Kind: "document", ID: "doc-2", Owner: model.SearchOwner{Kind: "issue", Key: "OWN-1"}, Snippet: "second document", Rank: 0.23},
		{Kind: "message", ID: "tail"},
	}
	page.inputs = []rerank.Input{
		{Kind: "issue", OwnerKey: "KEY-1"},
		{Kind: "issue", OwnerKey: "OWN-1"},
		{Kind: "document", OwnerKey: "OWN-1"},
		{Kind: "comment"},
		{Kind: "document", OwnerKey: "OWN-1"},
	}
	ranker := SearchReranking{
		Timeout: time.Second,
		Client: rerankForTest(func(context.Context, string, []rerank.Input) ([]int, error) {
			return []int{4, 3, 2}, nil
		}),
	}
	if err := ranker.finishPage(t.Context(), searchParameters{limit: 6, ownKeys: []string{"KEY-1"}}, &page); err != nil || page.RerankFallback != "" {
		t.Fatalf("provider may omit positions; got error %v, fallback %q", err, page.RerankFallback)
	}
	got := make([]string, len(page.Results))
	for i, row := range page.Results {
		got[i] = row.ID
	}
	if want := []string{"KEY-1", "OWN-1", "doc-2", "comment-1", "doc-1", "tail"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	owner := page.Results[1]
	if owner.Snippet != "second document" || owner.Href != "/issues/OWN-1" || owner.Rank != 0.045 {
		t.Errorf("moved issue has wrong passage, link or score: %+v", owner)
	}
}

func TestSearchRerankBorrowsOnlyFromDocumentsOnTheDisplayedPage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		order []int
		limit int
		want  string
	}{
		{[]int{1, 0}, 1, "issue title"},
		{[]int{1, 0}, 2, "document passage"},
		{[]int{0, 1}, 1, "issue title"},
		{[]int{0, 1}, 2, "document passage"},
	} {
		ranker := SearchReranking{
			Timeout: time.Second,
			Client: rerankForTest(func(context.Context, string, []rerank.Input) ([]int, error) {
				return tc.order, nil
			}),
		}
		page := searchPage{SearchResponse: displaymodel.SearchResponse{
			Limit: tc.limit,
			Results: []displaymodel.SearchResult{
				{Kind: "issue", ID: "OWN-1", Snippet: "issue title"},
				{Kind: "document", ID: "doc", Owner: model.SearchOwner{Kind: "issue", Key: "OWN-1"}, Snippet: "document passage"},
			},
		}, inputs: []rerank.Input{
			{Kind: "issue", OwnerKey: "OWN-1"},
			{Kind: "document", OwnerKey: "OWN-1"},
		}, passageIDs: []string{"doc", ""}}
		if err := ranker.finishPage(t.Context(), searchParameters{limit: tc.limit}, &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Results) != tc.limit || page.Results[0].ID != "OWN-1" || page.Results[0].Snippet != tc.want {
			t.Errorf("limit %d: got %+v; want issue first with %q", tc.limit, page.Results, tc.want)
		}
	}
}
