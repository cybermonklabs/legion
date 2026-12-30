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

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
	"github.com/sjawhar/envoy/internal/explaintest"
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
			request.Header.Set(core.RerankerHeader, asks)
		}
		response := apitest.ServeSearch(handler, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s %q: the search answered %d %s", core.RerankerHeader, asks, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		api.ServerDetachedForTest(served).Wait()
		if answer.RerankFallback != "" {
			t.Errorf("%s %q: the answer reports the rerank fallback %q", core.RerankerHeader, asks, answer.RerankFallback)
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
				core.RerankerHeader, tc.asks, got, calls, rerankSteps(record), tc.want, tc.calls)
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
			t.Errorf("the provider's issue text is %q; want the indexed text, which holds the issue's specification", texts["issue"])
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
		if want := "A " + word + " survey of " + removed; texts["issue"] != want {
			t.Errorf("the provider's issue text is %q; want the issue's own title %q, the text the answer is cut from", texts["issue"], want)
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
		if want := "A " + word + " survey, renamed"; texts["issue"] != want {
			t.Errorf("the provider's issue text is %q; want the issue's own title %q, since its indexed row is older than the issue", texts["issue"], want)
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
			t.Errorf("the provider's issue text is %q; want the rebuilt indexed text, which holds the new title and the specification", texts["issue"])
		}
		if strings.Contains(texts["issue"], removed) {
			t.Errorf("the provider's issue text still holds %s: %q", removed, texts["issue"])
		}
	})
}

// The reranker's freshness check must cost one probe for each issue it sends, whatever the queue
// holds: a backfill leaves hundreds of thousands of rows in search_items_queue.
// If this test fails because it is brittle, delete it.
func TestTheRerankFreshnessCheckAsksTheQueueAboutThePageAlone(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := t.Context()
	const word = "lanternquay"
	apitest.CreateInteractionIssue(t, handler, "QCOST", fmt.Sprintf("A %s survey 0", word), "Count the boats.")
	for i := 1; i < core.SearchRerankDepth; i++ {
		apitest.CreateSearchIssue(t, handler, "QCOST", fmt.Sprintf("A %s survey %d", word, i), "Count the boats.")
	}
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: word, Limit: core.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer, Rerank: true})
	arguments := testserver.PresentKeywordArguments(t, ctx, database, parameters)
	plain := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: word, Limit: core.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
	plainArguments := testserver.PresentKeywordArguments(t, ctx, database, plain)
	if _, err := database.Pool.Exec(ctx, `insert into search_items_queue (kind, item_id)
		 select 'issue', 'NOISE-' || g from generate_series(1, 180000) g`); err != nil {
		t.Fatalf("fill the queue with unrelated rows: %v", err)
	}
	queued := func(t *testing.T, when string) int {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(ctx, `select count(*) from search_items_queue`).Scan(&rows); err != nil {
			t.Fatalf("count the queue %s: %v", when, err)
		}
		if rows < 180000 {
			t.Fatalf("the queue holds %d rows %s; this test needs the unrelated ones present, or it measures an empty queue", rows, when)
		}
		return rows
	}

	backlog := queued(t, "before the plans")
	plan := apitest.PlanWithoutSeqScans(t, database, core.SearchParametersKeywordStatementForTest(parameters), arguments...)
	if explaintest.SeqScansRelation(t, plan, "search_items_queue") {
		t.Fatalf("the rerank statement scans search_items_queue; want one probe for each issue it sends:\n%s", plan)
	}
	if scans := explaintest.ScansWithoutIndexCondOf(t, plan, "search_items_queue"); len(scans) != 0 {
		t.Fatalf("the rerank statement reads search_items_queue without an index condition at %v:\n%s", scans, plan)
	}
	for _, mode := range explaintest.PlanCacheModes {
		t.Logf("RERANK_QUEUE_COST hits=%d queue=%d mode=%s\n%s", core.SearchRerankDepth, backlog, mode,
			explaintest.ExplainBuffered(t, ctx, database.Pool,
				explaintest.Statement{SQL: core.SearchParametersKeywordStatementForTest(parameters), Args: arguments}, mode, "text"))
		t.Logf("RERANK_QUEUE_COST_BASELINE hits=%d queue=%d mode=%s\n%s", core.SearchRerankDepth, backlog, mode,
			explaintest.ExplainBuffered(t, ctx, database.Pool,
				explaintest.Statement{SQL: core.SearchParametersKeywordStatementForTest(plain), Args: plainArguments}, mode, "text"))
	}
	queued(t, "after the plans")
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
	page := core.NewSearchPageForTest(core.SearchPageFieldsForTest{SearchResponse: displaymodel.SearchResponse{Limit: 6}, Leads: 1})
	page.Results = []displaymodel.SearchResult{
		{Kind: "issue", ID: "KEY-1", Href: "/issues/KEY-1"},
		{Kind: "issue", ID: "OWN-1", Href: "/issues/OWN-1", Rank: 0.045},
		{Kind: "document", ID: "doc-1", Owner: model.SearchOwner{Kind: "issue", Key: "OWN-1"}, Snippet: "first document"},
		{Kind: "comment", ID: "comment-1"},
		{Kind: "document", ID: "doc-2", Owner: model.SearchOwner{Kind: "issue", Key: "OWN-1"}, Snippet: "second document", Rank: 0.23},
		{Kind: "message", ID: "tail"},
	}
	*core.SearchPageInputsForTest(page) = []rerank.Input{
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
	if err := core.SearchRerankingFinishPageForTest(ranker, t.Context(), *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Limit: 6}), page); err != nil || page.RerankFallback != "" {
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
		page := core.NewSearchPageForTest(core.SearchPageFieldsForTest{SearchResponse: displaymodel.SearchResponse{
			Limit: tc.limit,
			Results: []displaymodel.SearchResult{
				{Kind: "issue", ID: "OWN-1", Snippet: "issue title"},
				{Kind: "document", ID: "doc", Owner: model.SearchOwner{Kind: "issue", Key: "OWN-1"}, Snippet: "document passage"},
			},
		}, Inputs: []rerank.Input{
			{Kind: "issue", OwnerKey: "OWN-1"},
			{Kind: "document", OwnerKey: "OWN-1"},
		}, PassageIDs: []string{"doc", ""}})
		if err := core.SearchRerankingFinishPageForTest(ranker, t.Context(), *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Limit: tc.limit}), page); err != nil {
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
		{"the caller gone", "cancel", context.Canceled, nil, "", core.SearchOutcomeCanceledForTest},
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
			page := core.NewSearchPageForTest(core.SearchPageFieldsForTest{SearchResponse: displaymodel.SearchResponse{Limit: len(fused)}})
			inputs := core.SearchPageInputsForTest(page)
			for _, key := range fused {
				page.Results = append(page.Results, displaymodel.SearchResult{Kind: "issue", ID: key})
				*inputs = append(*inputs, rerank.Input{Kind: "issue", OwnerKey: key})
			}
			trace := core.NewSearchTrace()
			err := core.SearchRerankingFinishPageForTest(ranker, core.WithSearchTraceForTest(ctx, trace), *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Limit: len(fused)}), page)
			if !errors.Is(err, tc.err) {
				t.Fatalf("finishPage answered %v, want %v", err, tc.err)
			}
			if steps := core.SearchTraceStepsForTest(trace); len(steps) != 1 || steps[0].Name != core.SearchStepRerankForTest || steps[0].Outcome != tc.outcome {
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

func TestAFailedRerankLogsItsReasonAndNoText(t *testing.T) {
	const query, title, text, token = "madeupquery", "madeuptitle", "madeuptext", "madeuptoken"
	echo := fmt.Sprintf(`{"results":[{"index":%q}]}`, strings.Join([]string{query, title, text, token}, " "))
	for _, tc := range []struct {
		name, body, outcome, reason string
		status                      int
		order                       []int
	}{
		{"a refusal", echo, core.SearchOutcomeFailedForTest, `azure rerank: HTTP 401"`, http.StatusUnauthorized, nil},
		{"an answer of another shape", echo, core.SearchOutcomeFailedForTest, "azure decode response", http.StatusOK, nil},
		{"no answer in time", "", core.SearchOutcomeTimedOutForTest, "context deadline exceeded", 0, nil},
		{"an order that is not the page's", "", core.SearchOutcomeFailedForTest, "not an order of the page", 0, []int{0, 0}},
		{"an answer", `{"results":[{"index":1},{"index":0}]}`, "", "", http.StatusOK, nil},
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
			if tc.order != nil {
				ranker.Client = rerankForTest(func(context.Context, string, []rerank.Input) ([]int, error) { return tc.order, nil })
			}
			page := core.NewSearchPageForTest(core.SearchPageFieldsForTest{SearchResponse: displaymodel.SearchResponse{Limit: 2}})
			inputs := core.SearchPageInputsForTest(page)
			for _, key := range []string{"ONE-1", "TWO-1"} {
				page.Results = append(page.Results, displaymodel.SearchResult{Kind: "issue", ID: key})
				*inputs = append(*inputs, rerank.Input{Kind: "issue", OwnerKey: key, OwnerTitle: title, Text: text})
			}
			logged := apitest.CaptureLog(t)
			if err := core.SearchRerankingFinishPageForTest(ranker, t.Context(), *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: query, Limit: 2}), page); err != nil {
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
			if strings.Count(warned, "level=WARN") != 1 || !strings.Contains(warned, "outcome="+tc.outcome) || !strings.Contains(warned, tc.reason) {
				t.Errorf("logged %q, want one warning with outcome=%s and %q", warned, tc.outcome, tc.reason)
			}
			for _, secret := range []string{query, title, text, token} {
				if tc.order == nil && !strings.Contains(heard.String(), secret) {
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
	documents, held := api.ParseSearchKindsForTest([]string{"document"})
	if !held {
		t.Fatal("no kind document")
	}
	for _, kinds := range []core.SearchKinds{0, documents} {
		off := core.SearchParametersStatementsForTest(*core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Kinds: kinds}))
		on := core.SearchParametersStatementsForTest(*core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Kinds: kinds, Rerank: true}))
		for name, pair := range map[string][2]string{
			"keyword":                   {core.SearchStatementsKeywordForTest(off), core.SearchStatementsKeywordForTest(on)},
			"keyword, several projects": {core.SearchStatementsKeywordSeveralForTest(off), core.SearchStatementsKeywordSeveralForTest(on)},
			"meaning":                   {core.SearchStatementsMeaningEveryForTest(off), core.SearchStatementsMeaningEveryForTest(on)},
			"meaning, one project":      {core.SearchStatementsMeaningScopedForTest(off), core.SearchStatementsMeaningScopedForTest(on)},
			"meaning, filtered":         {core.SearchStatementsMeaningJoinedForTest(off), core.SearchStatementsMeaningJoinedForTest(on)},
		} {
			where := fmt.Sprintf("%s, kinds %d", name, kinds)
			if n := strings.Count(pair[0], read); n != 1 || strings.Contains(pair[0], once) {
				t.Errorf("%s without the reranker holds %d hit texts, and reads one once=%t: want 1 and false", where, n, strings.Contains(pair[0], once))
			}
			if n := strings.Count(pair[1], once); n != 1 || strings.Contains(pair[1], read) {
				t.Errorf("%s with the reranker reads %d hit texts once, and holds one read again=%t: want 1 and false", where, n, strings.Contains(pair[1], read))
			}
		}
	}
}
