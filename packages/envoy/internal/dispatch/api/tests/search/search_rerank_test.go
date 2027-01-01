//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rerank"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type rerankForTest func(context.Context, string, []rerank.Input) ([]int, error)

func (f rerankForTest) Identity() string { return "test" }
func (f rerankForTest) Rerank(ctx context.Context, query string, inputs []rerank.Input) ([]int, error) {
	return f(ctx, query, inputs)
}

type signInForTest string

func (s signInForTest) Token(context.Context) (string, error) { return string(s), nil }

func TestSearchReranksBeforePaginationAndKeepsOrderOnFailure(t *testing.T) {
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	first := apitest.CreateInteractionIssue(t, handler, "RERANK", "Cormorant roster", "Cormorant roster: featured birds on the north shore.")
	second := apitest.CreateInteractionIssue(t, handler, "RERANK2", "Cormorant inventory", "Cormorant inventory: count the boats on the south shore.")
	const target = "/api/v1/search/results?q=cormorant&kind=issue"
	read := func(t *testing.T, suffix string) ([]string, string, testserver.StoredSearchRecord) {
		t.Helper()
		response := apitest.ServeSearch(handler, apitest.SearchAs(target+suffix, "alice", "rerank-route-test"))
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
		id := apitest.SearchIDOf(t, target+suffix, response)
		api.ServerDetachedForTest(served).Wait()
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
			api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: 50 * time.Millisecond, Client: rerankForTest(func(ctx context.Context, query string, inputs []rerank.Input) ([]int, error) {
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

func TestAVectorArmsSearchIsRerankedOnlyWithAReranker(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name        string
		armsSetting bool
		headers     map[string]string
		everySearch bool
	}{
		{"the arms setting and every search reranked", true, nil, true},
		{"both headers in one request", false, map[string]string{searchkit.MeaningVectorArmsHeader: "on", searchkit.RerankerHeader: "on"}, false},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			const nearTitle, farTitle = "Sextant calibration log", "Chronometer winding log"
			embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
				apitest.IssueEmbeddingText(nearTitle, ""): apitest.AngledVector(0.95, 2),
				apitest.IssueEmbeddingText(farTitle, ""):  apitest.AngledVector(0.9, 3),
				"barometer":                               apitest.QueryVector(),
			}}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, MeaningVectorArms: form.armsSetting})
			if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "VRRK", "name": "Vector rerank"}, "alice"); response.Code != http.StatusCreated {
				t.Fatalf("create project VRRK: status=%d body=%s", response.Code, response.Body.String())
			}
			near := apitest.CreateSearchIssue(t, handler, "VRRK", nearTitle, "")
			far := apitest.CreateSearchIssue(t, handler, "VRRK", farTitle, "")
			apitest.ProcessAllPending(t, database, embedder)
			apitest.SeedExec(t, database, "the meaning vector fill done", `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
			core.FillRecordReadRereadAtForTest(&served.MeaningVectorsFill).Store(0)
			read := func(t *testing.T, suffix string) ([]string, string, testserver.StoredSearchRecord) {
				t.Helper()
				target := "/api/v1/search/results?q=barometer&kind=issue" + suffix
				request := apitest.SearchAs(target, "alice", "rerank-vector-arms-test")
				for name, value := range form.headers {
					request.Header.Set(name, value)
				}
				response := apitest.ServeSearch(handler, request)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s answered %d: %s", target, response.Code, response.Body.String())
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
				id := apitest.SearchIDOf(t, target, response)
				api.ServerDetachedForTest(served).Wait()
				return ids, body.RerankFallback, oneSearchRecord(t, database, "id = $1::uuid", id)
			}
			rerankOutcomes := func(record testserver.StoredSearchRecord) []string {
				var outcomes []string
				for _, step := range record.Steps {
					if step.Name == "rerank" {
						outcomes = append(outcomes, step.Outcome)
					}
				}
				return outcomes
			}
			fused := []string{near, far}
			for _, tc := range []struct {
				suffix string
				want   []string
			}{{"", fused}, {"&limit=1", fused[:1]}} {
				got, fallback, record := read(t, tc.suffix)
				if !slices.Equal(got, tc.want) || fallback != "" || len(rerankOutcomes(record)) != 0 {
					t.Errorf("with no reranker, %q answered %v with fallback %q and the rerank steps %v, want %v, no fallback and no rerank step", tc.suffix, got, fallback, rerankOutcomes(record), tc.want)
				}
				if !strings.HasSuffix(record.Shape, searchkit.SearchShapeVectorsForTest) {
					t.Fatalf("with no reranker, %q ran as %q, want a search over the meaning vector arms (%s)", tc.suffix, record.Shape, searchkit.SearchShapeVectorsForTest)
				}
			}
			calls := 0
			api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: form.everySearch, Timeout: 10 * time.Second, Client: rerankForTest(func(_ context.Context, query string, inputs []rerank.Input) ([]int, error) {
				calls++
				if query != "barometer" || len(inputs) != len(fused) || inputs[0].OwnerKey != near || inputs[1].OwnerKey != far {
					t.Errorf("the reranker received %q with %+v, want barometer with %v in their fused order", query, inputs, fused)
				}
				return []int{1, 0}, nil
			})}
			for _, tc := range []struct {
				suffix string
				want   []string
			}{{"", []string{far, near}}, {"&limit=1", []string{far}}} {
				calls = 0
				got, fallback, record := read(t, tc.suffix)
				if !slices.Equal(got, tc.want) || fallback != "" || calls != 1 || !slices.Equal(rerankOutcomes(record), []string{"reranked"}) {
					t.Errorf("with a reranker, %q answered %v with fallback %q after %d reranker calls and the rerank steps %v, want %v, no fallback, one call and one reranked step",
						tc.suffix, got, fallback, calls, rerankOutcomes(record), tc.want)
				}
				if !strings.HasSuffix(record.Shape, searchkit.SearchShapeVectorsForTest) {
					t.Errorf("with a reranker, %q ran as %q, want a search over the meaning vector arms (%s)", tc.suffix, record.Shape, searchkit.SearchShapeVectorsForTest)
				}
			}
		})
	}
}

func TestTheRerankerHeaderReranksItsOwnSearchAlone(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	first := apitest.CreateInteractionIssue(t, handler, "ASKS", "Puffin roster", "Puffin roster: the burrows on the slope.")
	second := apitest.CreateInteractionIssue(t, handler, "ASKS2", "Puffin census", "Puffin census: count the burrows.")
	const target = "/api/v1/search/results?q=puffin&kind=issue"
	read := func(t *testing.T, asks string) ([]string, testserver.StoredSearchRecord) {
		t.Helper()
		request := apitest.SearchAs(target, "alice", "rerank-header-test")
		if asks != "" {
			request.Header.Set(searchkit.RerankerHeader, asks)
		}
		response := apitest.ServeSearch(handler, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s %q: the search answered %d %s", searchkit.RerankerHeader, asks, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		api.ServerDetachedForTest(served).Wait()
		if answer.RerankFallback != "" {
			t.Errorf("%s %q: the answer reports the rerank fallback %q", searchkit.RerankerHeader, asks, answer.RerankFallback)
		}
		ids := make([]string, 0, len(answer.Results))
		for _, result := range answer.Results {
			ids = append(ids, result.ID)
		}
		return ids, oneSearchRecord(t, database, "id = $1::uuid", answer.SearchID)
	}
	rerankSteps := func(record testserver.StoredSearchRecord) int {
		steps := 0
		for _, name := range searchStepNames(record.Steps) {
			if name == "rerank" {
				steps++
			}
		}
		return steps
	}
	fused, unset := read(t, "on")
	if len(fused) != 2 || !slices.Contains(fused, first.Key) || !slices.Contains(fused, second.Key) || rerankSteps(unset) != 0 {
		t.Fatalf("with no reranker, the search that asks for one answered %v with %d rerank steps, want both issues and none", fused, rerankSteps(unset))
	}
	calls := 0
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{Timeout: 10 * time.Second, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		calls++
		return reverseRerank(ctx, q, inputs)
	})}
	reversed := []string{fused[1], fused[0]}
	for _, tc := range []struct {
		asks  string
		want  []string
		calls int
	}{
		{"", fused, 0}, {"On", fused, 0}, {"1", fused, 0}, {"true", fused, 0}, {"yes", fused, 0}, {"on", reversed, 1},
	} {
		calls = 0
		got, record := read(t, tc.asks)
		if !slices.Equal(got, tc.want) || calls != tc.calls || rerankSteps(record) != tc.calls {
			t.Errorf("%s %q answered %v after %d reranker calls with %d rerank steps, want %v, %d calls and as many steps",
				searchkit.RerankerHeader, tc.asks, got, calls, rerankSteps(record), tc.want, tc.calls)
		}
	}
}

func TestSearchRerankInputFollowsAnItemTheIndexHasNotCaughtUpWith(t *testing.T) {
	const word = "quillmarrow"
	const removed = "PRIVY-1"
	const spec = "The survey counts every lantern of the shore."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{word: apitest.QueryVector()}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Embedder: embedder, SearchItemsWorkerRuns: true,
	})
	ctx := t.Context()
	issue := apitest.CreateInteractionIssue(t, handler, "STALE", "A "+word+" survey", spec)
	comment := apitest.SearchComment(t, handler, issue.Key, "alice", "A comment of the "+word+" naming "+removed+".")
	message := searchIssueMessage(t, handler, issue.Key, "alice", "A message of the "+word+" naming "+removed+".")
	apitest.DrainSearchItems(t, ctx, database)

	var sent []rerank.Input
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{
		EverySearch: true,
		Timeout:     time.Second,
		Client: rerankForTest(func(_ context.Context, _ string, inputs []rerank.Input) ([]int, error) {
			sent = slices.Clone(inputs)
			order := make([]int, len(inputs))
			for i := range order {
				order[i] = i
			}
			return order, nil
		}),
	}
	providerTexts := func(t *testing.T) map[string]string {
		t.Helper()
		sent = nil
		page := apitest.SearchResponse(t, handler, url.Values{"q": {word}}.Encode())
		if page.RerankFallback != "" || len(page.Results) < 3 {
			t.Fatalf("want the issue, its comment and its message reranked: %+v", page)
		}
		texts := map[string]string{}
		for _, input := range sent {
			texts[input.Kind] = input.Text
		}
		for _, kind := range []string{"issue", "comment", "message"} {
			if _, found := texts[kind]; !found {
				t.Fatalf("the provider got no %s among %+v", kind, sent)
			}
		}
		return texts
	}
	requireQueued := func(t *testing.T, kind, id string, want bool) {
		t.Helper()
		var queued int
		if err := database.Pool.QueryRow(ctx,
			`select count(*) from search_items_queue where kind = $1 and item_id = $2`, kind, id).Scan(&queued); err != nil {
			t.Fatalf("count the queue rows of the %s %s: %v", kind, id, err)
		}
		if (queued > 0) != want {
			t.Fatalf("the %s %s has %d queue rows; want %v, so this probe decides something", kind, id, queued, want)
		}
	}

	t.Run("an indexed row the worker built from the current text carries the issue's own text", func(t *testing.T) {
		requireQueued(t, "issue", issue.Key, false)
		if texts := providerTexts(t); !strings.Contains(texts["issue"], "lantern") {
			t.Errorf("the provider's issue text is %q; want the title and the specification", texts["issue"])
		}
	})

	t.Run("a title change that leaves the issue's time no later than the indexed row's stamp", func(t *testing.T) {
		if _, err := database.Pool.Exec(ctx, `update issues set title = $2,
			 updated_at = (select si.written_at from search_items si where si.kind = 'issue' and si.id = $1)
			 where key = $1`, issue.Key, "A "+word+" survey of "+removed); err != nil {
			t.Fatalf("rewrite the issue's title: %v", err)
		}
		var ahead bool
		if err := database.Pool.QueryRow(ctx, `select i.updated_at > si.written_at from issues i
			 join search_items si on si.kind = 'issue' and si.id = i.key where i.key = $1`, issue.Key).Scan(&ahead); err != nil {
			t.Fatalf("compare the issue's time with the indexed row's stamp: %v", err)
		}
		if ahead {
			t.Fatal("the issue's time is later than the indexed row's stamp; this case needs a write that leaves it no later, as greatest(updated_at, clock_timestamp()) can")
		}
		requireQueued(t, "issue", issue.Key, true)
		texts := providerTexts(t)
		if want := "A " + word + " survey of " + removed; !strings.Contains(texts["issue"], want) || !strings.Contains(texts["issue"], "lantern") {
			t.Errorf("the provider's issue text is %q; want the current title %q and the specification", texts["issue"], want)
		}
	})

	t.Run("a write of each kind the index has not caught up with", func(t *testing.T) {
		apitest.RequireEdit(t, "drop the key from the comment",
			apitest.EditCommentAs(t, handler, comment, "A comment of the "+word+" naming nothing.", nil, nil))
		apitest.EditIssueMessage(t, handler, message, "A message of the "+word+" naming nothing.", "alice")
		if _, err := database.Pool.Exec(ctx,
			`update issues set title = $2, updated_at = clock_timestamp() where key = $1`,
			issue.Key, "A "+word+" survey, renamed"); err != nil {
			t.Fatalf("rename the issue: %v", err)
		}
		for kind, id := range map[string]string{"comment": comment, "message": message, "issue": issue.Key} {
			requireQueued(t, kind, id, true)
		}
		var indexed int
		if err := database.Pool.QueryRow(ctx,
			`select count(*) from search_items where text like '%' || $1 || '%'`, removed).Scan(&indexed); err != nil {
			t.Fatalf("count the indexed rows that still hold %s: %v", removed, err)
		}
		if indexed != 2 {
			t.Fatalf("search_items holds %d rows naming %s; want the comment's and the message's, the rows the worker has not rewritten", indexed, removed)
		}
		texts := providerTexts(t)
		for kind, text := range texts {
			if strings.Contains(text, removed) {
				t.Errorf("the provider's %s text holds %s, which the answer no longer shows: %q", kind, removed, text)
			}
		}
		if want := "A " + word + " survey, renamed"; !strings.Contains(texts["issue"], want) || !strings.Contains(texts["issue"], "lantern") {
			t.Errorf("the provider's issue text is %q; want the current title %q and the specification, though its indexed row is older than the issue", texts["issue"], want)
		}
		for _, kind := range []string{"comment", "message"} {
			if !strings.Contains(texts[kind], "naming nothing") {
				t.Errorf("the provider's %s text is %q; want the written text the answer is cut from", kind, texts[kind])
			}
		}
	})

	t.Run("a rebuilt row carries the issue's text again", func(t *testing.T) {
		apitest.DrainSearchItems(t, ctx, database)
		requireQueued(t, "issue", issue.Key, false)
		texts := providerTexts(t)
		if !strings.Contains(texts["issue"], "lantern") || !strings.Contains(texts["issue"], "renamed") {
			t.Errorf("the provider's issue text is %q; want the new title and the specification", texts["issue"])
		}
		if strings.Contains(texts["issue"], removed) {
			t.Errorf("the provider's issue text still holds %s: %q", removed, texts["issue"])
		}
	})
}

func TestSearchRerankKeepsNamedKeyConditions(t *testing.T) {
	t.Parallel()
	const query = "RCOND-1 -slate"
	const excludedTitle, excludedSpec = "Slate roster", "Check the slate each morning."
	const literalTitle, literalSpec = "Harbour inventory", "The inventory refers to RCOND-1."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		query: apitest.QueryVector(),
		apitest.IssueEmbeddingText(excludedTitle, excludedSpec): apitest.AngledVector(0.9, 2),
		apitest.IssueEmbeddingText(literalTitle, literalSpec):   apitest.AngledVector(0.85, 3),
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	apitest.CreateInteractionIssue(t, handler, "RCOND", excludedTitle, excludedSpec)
	literal := apitest.CreateInteractionIssue(t, handler, "RLIT", literalTitle, literalSpec).Key
	apitest.ProcessAllPending(t, database, embedder)
	lookup := url.Values{"q": {query}, "kind": {"issue"}}.Encode()
	var sent []rerank.Input
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{
		EverySearch: true,
		Timeout:     time.Second,
		Client: rerankForTest(func(_ context.Context, _ string, inputs []rerank.Input) ([]int, error) {
			sent = slices.Clone(inputs)
			return []int{0}, nil
		}),
	}
	got := apitest.SearchResponse(t, handler, lookup)
	if got.Degraded != "" || got.Query.Broadened || got.RerankFallback != "" ||
		len(got.Results) != 1 || got.Results[0].ID != literal {
		t.Fatalf("want only the issue that meets the exclusion, got %+v", got)
	}
	if len(sent) != 1 || sent[0].OwnerKey != literal {
		t.Fatalf("provider received %+v; want only %s after applying the exclusion", sent, literal)
	}
}

func TestSearchRerankKeepsNamedKeysAndOwnersAhead(t *testing.T) {
	t.Parallel()
	page := searchkit.NewSearchPageForTest(searchkit.SearchPageFieldsForTest{SearchResponse: displaymodel.SearchResponse{Limit: 6}, Leads: 1})
	page.Results = []displaymodel.SearchResult{
		{Kind: "issue", ID: "KEY-1", Href: "/issues/KEY-1"},
		{Kind: "issue", ID: "OWN-1", Href: "/issues/OWN-1", Rank: 0.045},
		{Kind: "document", ID: "doc-1", Owner: model.SearchOwner{Kind: "issue", Key: "OWN-1"}, Snippet: "first document"},
		{Kind: "comment", ID: "comment-1"},
		{Kind: "document", ID: "doc-2", Owner: model.SearchOwner{Kind: "issue", Key: "OWN-1"}, Snippet: "second document", Rank: 0.23},
		{Kind: "message", ID: "tail"},
	}
	*searchkit.SearchPageInputsForTest(page) = []rerank.Input{
		{Kind: "issue", OwnerKey: "KEY-1"},
		{Kind: "issue", OwnerKey: "OWN-1"},
		{Kind: "document", OwnerKey: "OWN-1"},
		{Kind: "comment"},
		{Kind: "document", OwnerKey: "OWN-1"},
	}
	ranker := core.SearchReranking{
		Timeout: time.Second,
		Client: rerankForTest(func(context.Context, string, []rerank.Input) ([]int, error) {
			return []int{4, 3, 2}, nil
		}),
	}
	if err := searchkit.SearchRerankingFinishPageForTest(ranker, t.Context(), *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Limit: 6}), page); err != nil || page.RerankFallback != "" {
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
		ranker := core.SearchReranking{
			Timeout: time.Second,
			Client: rerankForTest(func(context.Context, string, []rerank.Input) ([]int, error) {
				return tc.order, nil
			}),
		}
		page := searchkit.NewSearchPageForTest(searchkit.SearchPageFieldsForTest{SearchResponse: displaymodel.SearchResponse{
			Limit: tc.limit,
			Results: []displaymodel.SearchResult{
				{Kind: "issue", ID: "OWN-1", Snippet: "issue title"},
				{Kind: "document", ID: "doc", Owner: model.SearchOwner{Kind: "issue", Key: "OWN-1"}, Snippet: "document passage"},
			},
		}, Inputs: []rerank.Input{
			{Kind: "issue", OwnerKey: "OWN-1"},
			{Kind: "document", OwnerKey: "OWN-1"},
		}, PassageIDs: []string{"doc", ""}})
		if err := searchkit.SearchRerankingFinishPageForTest(ranker, t.Context(), *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Limit: tc.limit}), page); err != nil {
			t.Fatal(err)
		}
		if len(page.Results) != tc.limit || page.Results[0].ID != "OWN-1" || page.Results[0].Snippet != tc.want {
			t.Errorf("limit %d: got %+v; want issue first with %q", tc.limit, page.Results, tc.want)
		}
	}
}

// The caller's own deadline, ending while the reranker runs, keeps the hits already read in their
// fused order and records the rerank as timed out, as the reranker's own timeout does. A caller
// that went away still ends the search, and the rerank is recorded as canceled. Control: with
// neither, the reranker's reverse order stands.
func TestSearchRerankKeepsTheFusedOrderWhenTheCallersDeadlineEnds(t *testing.T) {
	t.Parallel()
	fused := []string{"ONE-1", "TWO-1", "THREE-1"}
	for _, tc := range []struct {
		name, end         string
		err               error
		want              []string
		fallback, outcome string
	}{
		{"no end", "", nil, []string{"THREE-1", "TWO-1", "ONE-1"}, "", "reranked"},
		{"the caller's deadline", "deadline", nil, fused, core.SearchOutcomeTimedOutForTest, core.SearchOutcomeTimedOutForTest},
		{"the caller gone", "cancel", context.Canceled, nil, "", searchkit.SearchOutcomeCanceledForTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			if tc.end == "deadline" {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, time.Millisecond)
				defer stop()
			}
			ranker := core.SearchReranking{
				Timeout: time.Minute,
				Client: rerankForTest(func(call context.Context, q string, inputs []rerank.Input) ([]int, error) {
					switch tc.end {
					case "deadline":
						<-call.Done()
						return nil, call.Err()
					case "cancel":
						leave()
						return nil, call.Err()
					}
					return reverseRerank(call, q, inputs)
				}),
			}
			page := searchkit.NewSearchPageForTest(searchkit.SearchPageFieldsForTest{SearchResponse: displaymodel.SearchResponse{Limit: len(fused)}})
			inputs := searchkit.SearchPageInputsForTest(page)
			for _, key := range fused {
				page.Results = append(page.Results, displaymodel.SearchResult{Kind: "issue", ID: key})
				*inputs = append(*inputs, rerank.Input{Kind: "issue", OwnerKey: key})
			}
			trace := searchkit.NewSearchTrace()
			err := searchkit.SearchRerankingFinishPageForTest(ranker, searchkit.WithSearchTrace(ctx, trace), *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Limit: len(fused)}), page)
			if !errors.Is(err, tc.err) {
				t.Fatalf("finishRerankPage answered %v, want %v", err, tc.err)
			}
			if steps := searchkit.SearchTraceStepsForTest(trace); len(steps) != 1 || steps[0].Name != searchkit.SearchStepRerankForTest || steps[0].Outcome != tc.outcome {
				t.Fatalf("steps %+v, want one rerank step %q", steps, tc.outcome)
			}
			if err != nil {
				return
			}
			got := make([]string, len(page.Results))
			for i, row := range page.Results {
				got[i] = row.ID
			}
			if !slices.Equal(got, tc.want) || page.RerankFallback != tc.fallback {
				t.Errorf("got %v with rerank_fallback %q, want %v with %q", got, page.RerankFallback, tc.want, tc.fallback)
			}
		})
	}
}

// A failed rerank logs its outcome, the kind of failure and the HTTP status where the service
// answered one, and none of the text of the error, which can hold the service's own words.
func TestAFailedRerankLogsItsReasonAndNoText(t *testing.T) {
	const query, title, text, token, planted = "madeupquery", "madeuptitle", "madeuptext", "madeuptoken", "planted-secret-word"
	echo := fmt.Sprintf(`{"results":[{"index":%q}]}`, strings.Join([]string{query, title, text, token}, " "))
	for _, tc := range []struct {
		name, body, outcome, reason string
		status                      int
		order                       []int
		failure                     error
	}{
		{"a refusal", echo, searchkit.SearchOutcomeFailedForTest, "reason=http http_status=401", http.StatusUnauthorized, nil, nil},
		{"a failure that names a word", planted, searchkit.SearchOutcomeFailedForTest, "reason=http http_status=500", http.StatusInternalServerError, nil, nil},
		{"an answer of another shape", echo, searchkit.SearchOutcomeFailedForTest, "reason=decode", http.StatusOK, nil, nil},
		{"no answer in time", "", core.SearchOutcomeTimedOutForTest, "reason=timed_out", 0, nil, nil},
		{"an order that is not the page's", "", searchkit.SearchOutcomeFailedForTest, "reason=bad_order", 0, []int{0, 0}, nil},
		{"an error that holds the service's words", "", searchkit.SearchOutcomeFailedForTest, "reason=failed", 0, nil,
			fmt.Errorf("rerank: the service answered %s", planted)},
		{"an answer", `{"results":[{"index":1},{"index":0}]}`, "", "", http.StatusOK, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var heard strings.Builder
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(&heard, r.Body)
				heard.WriteString(r.Header.Get("Authorization"))
				if tc.status == 0 {
					<-r.Context().Done()
					return
				}
				if tc.status == http.StatusUnauthorized {
					conn, _, err := http.NewResponseController(w).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
					_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Length: %d\r\n\r\n%s", tc.status, tc.body, len(tc.body), tc.body)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			client, err := rerank.NewAzure(rerank.AzureConfig{Endpoint: service.URL, Deployment: "example-rerank", Tokens: signInForTest(token), HTTPClient: service.Client()})
			if err != nil {
				t.Fatal(err)
			}
			ranker := core.SearchReranking{Client: client, Timeout: time.Minute}
			if tc.outcome == core.SearchOutcomeTimedOutForTest {
				ranker.Timeout = 200 * time.Millisecond
			}
			if tc.order != nil || tc.failure != nil {
				ranker.Client = rerankForTest(func(context.Context, string, []rerank.Input) ([]int, error) { return tc.order, tc.failure })
			}
			page := searchkit.NewSearchPageForTest(searchkit.SearchPageFieldsForTest{SearchResponse: displaymodel.SearchResponse{Limit: 2}})
			inputs := searchkit.SearchPageInputsForTest(page)
			for _, key := range []string{"ONE-1", "TWO-1"} {
				page.Results = append(page.Results, displaymodel.SearchResult{Kind: "issue", ID: key})
				*inputs = append(*inputs, rerank.Input{Kind: "issue", OwnerKey: key, OwnerTitle: title, Text: text})
			}
			logged := apitest.CaptureLog(t)
			if err := searchkit.SearchRerankingFinishPageForTest(ranker, t.Context(), *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: query, Limit: 2}), page); err != nil {
				t.Fatal(err)
			}
			service.Close()
			if page.RerankFallback != tc.outcome {
				t.Fatalf("rerank_fallback %q, want %q", page.RerankFallback, tc.outcome)
			}
			warned := logged.Lines("dispatch search: reranking")
			if tc.outcome == "" {
				if warned != "" {
					t.Errorf("a search that was reranked logged %s", warned)
				}
				return
			}
			if strings.Count(warned, "level=WARN") != 1 || !strings.Contains(warned, "outcome="+tc.outcome+" "+tc.reason) ||
				strings.Contains(warned, "error=") || !strings.Contains(tc.reason, "http_status=") && strings.Contains(warned, "http_status=") {
				t.Errorf("logged %q, want one warning with outcome=%s %s and no error text", warned, tc.outcome, tc.reason)
			}
			called := tc.order == nil && tc.failure == nil
			for _, secret := range []string{query, title, text, token, planted} {
				if called && secret != planted && !strings.Contains(heard.String(), secret) {
					t.Errorf("the service was not sent %s, so its absence from the log shows nothing", secret)
				}
				if strings.Contains(logged.String(), secret) {
					t.Errorf("the log holds %s: %s", secret, logged.String())
				}
			}
		})
	}
}

func TestTheRerankStatementReadsEachHitsTextOnce(t *testing.T) {
	t.Parallel()
	const read, once = "    end as text\n  offset 0) txt on true", "    end || '' as text\n  offset 0) txt on true"
	documents, held := search.ParseSearchKindsForTest([]string{"document"})
	if !held {
		t.Fatal("no kind document")
	}
	for listsName, lists := range map[string]searchkit.SearchKeywordListsForTest{"a list for each kind": kindLists, "the one list": oneList} {
		for _, kinds := range []searchkit.SearchKinds{0, documents} {
			off := searchkit.SearchParametersStatementsForTest(*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Kinds: kinds, Lists: lists}))
			on := searchkit.SearchParametersStatementsForTest(*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Kinds: kinds, Lists: lists, Rerank: true}))
			for name, pair := range map[string][2]string{
				"keyword":                   {searchkit.SearchStatementsKeywordForTest(off), searchkit.SearchStatementsKeywordForTest(on)},
				"keyword, several projects": {searchkit.SearchStatementsKeywordSeveralForTest(off), searchkit.SearchStatementsKeywordSeveralForTest(on)},
				"meaning":                   {searchkit.SearchStatementsMeaningEveryForTest(off), searchkit.SearchStatementsMeaningEveryForTest(on)},
				"meaning, one project":      {searchkit.SearchStatementsMeaningScopedForTest(off), searchkit.SearchStatementsMeaningScopedForTest(on)},
				"meaning, filtered":         {searchkit.SearchStatementsMeaningJoinedForTest(off), searchkit.SearchStatementsMeaningJoinedForTest(on)},
			} {
				where := fmt.Sprintf("%s, kinds %d, on %s", name, kinds, listsName)
				if n := strings.Count(pair[0], read); n != 1 || strings.Contains(pair[0], once) {
					t.Errorf("%s without the reranker holds %d hit texts, and reads one once=%t: want 1 and false", where, n, strings.Contains(pair[0], once))
				}
				if n := strings.Count(pair[1], once); n != 1 || strings.Contains(pair[1], read) {
					t.Errorf("%s with the reranker reads %d hit texts once, and holds one read again=%t: want 1 and false", where, n, strings.Contains(pair[1], read))
				}
			}
		}
	}
}

func TestSearchTextOfIssueKeysAloneHoldsOnlyKeys(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]string{
		"SAIL-1":               {"SAIL"},
		"sail-1":               {"SAIL"},
		"SAIL-1, SAIL-2":       {"SAIL"},
		" (SAIL-1); SAIL-22. ": {"SAIL"},
		"SAIL-1 SAIL-1":        {"SAIL"},
		"SAIL-1 keel-2":        {"SAIL", "KEEL"},
		"GPT-4":                {"GPT"},
		"SHA-256":              {"SHA"},
		"SAIL 1":               nil,
		"sail1":                nil,
		"SAIL-1 status":        nil,
		"status SAIL-1":        nil,
		"SAIL-1,status":        nil,
		"SAIL-1.2":             nil,
		"SAIL-0":               nil,
		"phase 2":              nil,
		"sha256":               nil,
		"utf8":                 nil,
		"port 5432":            nil,
		"error 404":            nil,
		"postgres 18":          nil,
		"RFC 9110":             nil,
		"42":                   nil,
		"?!":                   nil,
		"":                     nil,
	} {
		if got := searchkit.SearchKeyProjectsAloneForTest(text); !slices.Equal(got, want) {
			t.Errorf("%q is issue keys alone of the projects %q, want %q", text, got, want)
		}
	}
}

func TestASearchOfIssueKeysAloneIsNotReranked(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	first := apitest.CreateInteractionIssue(t, handler, "KEYS", "Gannet roster", "Gannet roster: the colony on the cliff.")
	second := apitest.CreateInteractionIssue(t, handler, "KEYS2", "Gannet census", "Gannet census: count the nests.")
	apitest.CreateInteractionIssue(t, handler, "TALLY", "Gannet phase 2 tally", "The sha256 and the SHA-256 of the tally, as GPT-4 read it.")
	calls := 0
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Second, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		calls++
		return reverseRerank(ctx, q, inputs)
	})}
	for _, tc := range []struct {
		query    string
		reranked bool
	}{
		{first.Key, false},
		{first.Key + ", " + second.Key, false},
		{"(" + strings.ToLower(first.Key) + ")  " + second.Key + ";", false},
		{"KEYS-999", false},
		{first.Key + " gannet", true},
		{"KEYS 1", true},
		{"keys1", true},
		{"phase 2", true},
		{"sha256", true},
		{"SHA-256", true},
		{"GPT-4", true},
	} {
		calls = 0
		target := "/api/v1/search/results?" + url.Values{"q": {tc.query}}.Encode()
		response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", "rerank-keys-test"))
		if response.Code != http.StatusOK {
			t.Fatalf("%q: the search answered %d %s", tc.query, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		api.ServerDetachedForTest(served).Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", answer.SearchID)
		stepped := slices.Contains(searchStepNames(record.Steps), "rerank")
		if tc.reranked && len(answer.Results) == 0 || answer.RerankFallback != "" || stepped != tc.reranked || (calls == 1) != tc.reranked || calls > 1 {
			t.Errorf("%q: %d results, fallback %q, a rerank step %t and %d reranker calls; want a rerank %t and no fallback",
				tc.query, len(answer.Results), answer.RerankFallback, stepped, calls, tc.reranked)
		}
	}
}

func TestAKeyOfAProjectHiddenFromItsCallerIsRerankedAsAKeyOfNoProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Shearwater roster", map[string]any{"spec": "The shearwater colony behind the wall."})
	const missing = "NOSUCH-1"
	rig.Issue(t, apitest.BrokerTestProject, "Shearwater notes", map[string]any{"spec": "Shearwater notes that name " + hidden + " and " + missing + "."})
	rig.MakePrivate(t)
	calls := 0
	api.ServerDepsForTest(rig.Served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		calls++
		return reverseRerank(ctx, q, inputs)
	})}
	search := func(t *testing.T, as func(path string) *httptest.ResponseRecorder, query string) (int, bool, int) {
		t.Helper()
		calls = 0
		response := as("/api/v1/search/results?" + url.Values{"q": {query}}.Encode())
		if response.Code != http.StatusOK {
			t.Fatalf("%q: the search answered %d %s", query, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		api.ServerDetachedForTest(rig.Served).Wait()
		record := oneSearchRecord(t, rig.Database, "id = $1::uuid", answer.SearchID)
		return len(answer.Results), slices.Contains(searchStepNames(record.Steps), "rerank"), calls
	}
	owner := func(path string) *httptest.ResponseRecorder { return rig.AsPerson(t, http.MethodGet, path, nil) }
	scoped := func(path string) *httptest.ResponseRecorder {
		return rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
	}
	if _, stepped, calls := search(t, owner, hidden); stepped || calls != 0 {
		t.Fatalf("control: the project's owner searched its key %s with a rerank step %t and %d reranker calls, want neither", hidden, stepped, calls)
	}
	for _, query := range []string{hidden, missing} {
		if results, stepped, calls := search(t, scoped, query); results == 0 || !stepped || calls != 1 {
			t.Errorf("a caller of %s searched %q: %d results, a rerank step %t and %d reranker calls, want hits reranked by one call",
				apitest.BrokerTestProject, query, results, stepped, calls)
		}
	}
}

type rerankedOrderRow struct {
	name     string
	query    url.Values
	reranked bool
}

func requireExactOrdersKept(t *testing.T, handler http.Handler, database *store.Store, served *api.ServerForTest, rows []rerankedOrderRow) {
	t.Helper()
	calls := 0
	reranking := core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		calls++
		return reverseRerank(ctx, q, inputs)
	})}
	read := func(t *testing.T, query url.Values) ([]string, bool) {
		t.Helper()
		response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search/results?"+query.Encode(), "alice", "rerank-exact-rule-test"))
		if response.Code != http.StatusOK {
			t.Fatalf("%v: the search answered %d %s", query, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		api.ServerDetachedForTest(served).Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", answer.SearchID)
		ids := make([]string, 0, len(answer.Results))
		for _, result := range answer.Results {
			ids = append(ids, result.ID)
		}
		return ids, slices.Contains(searchStepNames(record.Steps), "rerank")
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{}
			fused, _ := read(t, row.query)
			if len(fused) == 0 {
				t.Fatalf("%v answered no results, so its order shows nothing", row.query)
			}
			api.ServerDepsForTest(served).SearchReranking = reranking
			calls = 0
			got, stepped := read(t, row.query)
			if (calls == 1) != row.reranked || calls > 1 || stepped != row.reranked || slices.Equal(got, fused) == row.reranked {
				t.Errorf("%v with the reranker asked answered %q after %d reranker calls, with a rerank step %t; without the reranker it answered %q; want a rerank %t",
					row.query, got, calls, stepped, fused, row.reranked)
			}
		})
	}
}

func TestABareRunIDIsNotReranked(t *testing.T) {
	t.Parallel()
	const runID, prose = "4815162342", "run 4815162342 passed"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{runID: apitest.QueryVector(), prose: apitest.QueryVector()}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	host := apitest.CreateInteractionIssue(t, handler, "RUNID", "Harbour logbook", "Daily entries.").Key
	holders := seedSearchMessages(t, database, host, 30)
	if written, err := database.Pool.Exec(t.Context(), `update messages set body = 'Run ' || $2 || ' passed at the quay.' where id::text = any($1::text[])`,
		holders, runID); err != nil || written.RowsAffected() != int64(len(holders)) {
		t.Fatalf("write the run ID into %d messages: %v, %d rows", len(holders), err, written.RowsAffected())
	}
	apitest.ProcessAllPending(t, database, embedder)
	requireExactOrdersKept(t, handler, database, served, []rerankedOrderRow{
		{"a bare run ID", url.Values{"q": {runID}}, false},
		{"its second page", url.Values{"q": {runID}, "offset": {"20"}}, false},
		{"a bare run ID among named kinds", url.Values{"q": {runID}, "kind": {"message"}}, true},
		{"a run ID in prose", url.Values{"q": {prose}}, true},
	})
}

// A bare run ID over the meaning vector arms reads the exact-number page's
// vector form and keeps its exact order; a named kind or prose is the control.
func TestABareRunIDOverTheVectorArmsIsNotReranked(t *testing.T) {
	t.Parallel()
	const runID, prose = "4815162342", "run 4815162342 passed"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{runID: apitest.QueryVector(), prose: apitest.QueryVector()}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder, MeaningVectorArms: true},
	})
	host := apitest.CreateInteractionIssue(t, handler, "RUNVEC", "Harbour logbook", "Daily entries.").Key
	holders := seedSearchMessages(t, database, host, 30)
	if written, err := database.Pool.Exec(t.Context(), `update messages set body = 'Run ' || $2 || ' passed at the quay.' where id::text = any($1::text[])`,
		holders, runID); err != nil || written.RowsAffected() != int64(len(holders)) {
		t.Fatalf("write the run ID into %d messages: %v, %d rows", len(holders), err, written.RowsAffected())
	}
	apitest.ProcessAllPending(t, database, embedder)
	apitest.SeedExec(t, database, "the meaning vector fill done", `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	core.FillRecordReadRereadAtForTest(&served.MeaningVectorsFill).Store(0)
	for _, query := range []url.Values{{"q": {runID}}, {"q": {runID}, "kind": {"message"}}} {
		response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search/results?"+query.Encode(), "alice", "rerank-exact-vectors-test"))
		if response.Code != http.StatusOK {
			t.Fatalf("%v: the search answered %d %s", query, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		api.ServerDetachedForTest(served).Wait()
		if record := oneSearchRecord(t, database, "id = $1::uuid", answer.SearchID); !strings.HasSuffix(record.Shape, searchkit.SearchShapeVectorsForTest) {
			t.Fatalf("%v ran as %q, want a search over the meaning vector arms (%s)", query, record.Shape, searchkit.SearchShapeVectorsForTest)
		}
	}
	requireExactOrdersKept(t, handler, database, served, []rerankedOrderRow{
		{"a bare run ID", url.Values{"q": {runID}}, false},
		{"its second page", url.Values{"q": {runID}, "offset": {"20"}}, false},
		{"a bare run ID among named kinds", url.Values{"q": {runID}, "kind": {"message"}}, true},
		{"a run ID in prose", url.Values{"q": {prose}}, true},
	})
}

func TestAnIssueSearchForOneKeyIsNotReranked(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	named := apitest.CreateInteractionIssue(t, handler, "QUAY", "Harbour crane inspection", "Inspect the crane.").Key
	apitest.CreateInteractionIssue(t, handler, "WHARF", "Repeat the crane work of "+named, "The crane work of "+named+" again.")
	apitest.CreateInteractionIssue(t, handler, "PIER", "Paint the crane after "+named, "Paint the crane once "+named+" ends.")
	requireExactOrdersKept(t, handler, database, served, []rerankedOrderRow{
		{"one key among issues", issuesAlone(named), false},
		{"one key without its hyphen among issues", issuesAlone(strings.Replace(named, "-", " ", 1)), false},
		{"one key as one word among issues", issuesAlone(strings.ToLower(strings.ReplaceAll(named, "-", ""))), false},
		{"the key and a word among issues", issuesAlone(named + " crane"), true},
	})
}
