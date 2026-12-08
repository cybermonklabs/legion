package api

import (
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

// The corpus every caller of the search is read over. CALL holds two issues that the full search
// and the keyword leg alone rank in opposite orders. The strong issue's title holds the query's
// word twice, so the keyword leg ranks it first, and its text embeds as nothing like the query.
// The near issue's title holds the word once, and its text embeds as a near-copy of the query
// (cosine 0.9): the meaning leg adds that to its keyword rank, which lifts it above the strong
// issue. A comment on the strong issue holds the word once, a hit of another kind below both.
// CALO holds an issue whose title holds the word, which a caller that dropped the project would
// list beside them.
const (
	callersProject      = "CALL"
	callersOtherProject = "CALO"
	callersQuery        = "theodolite"
	callersStrongTitle  = "Theodolite case and spare theodolite"
	callersNearTitle    = "Theodolite field notes"
	callersOtherTitle   = "Theodolite survey"
	callersSpec         = "Nothing of note."
	callersComment      = "The theodolite needs a new level vial."
)

// searchCallersCorpus is the corpus above on a server of its own: the handler the routes are read
// through, the server that handler serves, which the answerer's search runs on, the keys of CALL's
// two issues and the key of CALO's.
type searchCallersCorpus struct {
	handler             http.Handler
	served              *server
	strong, near, other string
}

// newSearchCallersCorpus writes the corpus on a server whose model service is embedder, embeds
// every text it stored (processAllPending) and takes every item into the search table the keyword
// leg reads (drainSearchItems), as the write-time queue and the search table's worker have by the
// time a person searches.
func newSearchCallersCorpus(t *testing.T, embedder embed.Embedder) searchCallersCorpus {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	strong := createInteractionIssue(t, handler, callersProject, callersStrongTitle, callersSpec).Key
	near := createSearchIssue(t, handler, callersProject, callersNearTitle, callersSpec)
	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+strong+"/comments",
		map[string]any{"body": callersComment}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	other := createInteractionIssue(t, handler, callersOtherProject, callersOtherTitle, callersSpec).Key
	processAllPending(t, database, embedder)
	drainSearchItems(t, database)
	return searchCallersCorpus{handler: handler, served: served, strong: strong, near: near, other: other}
}

// searchCallersEmbedder answers the near issue's text as a near-copy of the query (cosine 0.9) and
// every other text as unrelated to it (fakeEmbedder's defaultVector, below searchMeaningFloor).
func searchCallersEmbedder() *fakeEmbedder {
	return &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(callersNearTitle, callersSpec): angledVector(0.9, 2),
		callersQuery: queryVector(),
	}}
}

// searchCallersQuery is the request each route is sent: the query, CALL, and the page the
// answerer's search reads (goingSearch: searchDefaultLimit results from offset 0), so that a route
// and the answerer search the same scope. keywordsOnly makes it the bar's keystroke request.
func searchCallersQuery(keywordsOnly bool) url.Values {
	query := url.Values{
		"q": {callersQuery}, "project": {callersProject},
		"limit": {strconv.Itoa(searchDefaultLimit)}, "offset": {"0"},
	}
	if keywordsOnly {
		query.Set("keywords_only", "true")
	}
	return query
}

// searchCallerRoute is one route of the search: the path a request names, the Pattern its route
// file declares (an /api/v2 row declares its path under the version) and the method of server its
// Handler names.
type searchCallerRoute struct {
	path, pattern, handler string
}

// searchCallerRoutes is every route of the search. Each runs searchAnswer, which runs runSearch.
var searchCallerRoutes = []searchCallerRoute{
	{path: "/api/v1/search", pattern: "/api/v1/search", handler: "search"},
	{path: "/api/v1/search/results", pattern: "/api/v1/search/results", handler: "search"},
	{path: "/api/v2/search-results", pattern: "/search-results", handler: "searchResultsV2"},
}

// results is what the route answers query as alice, the page in the order it lists it, read from
// the shape its version answers in: /api/v1's results, /api/v2's items. Any status but 200 fails
// the test.
func (route searchCallerRoute) results(t *testing.T, handler http.Handler, query url.Values) []model.SearchResult {
	t.Helper()
	if !strings.HasPrefix(route.path, "/api/v2/") {
		return searchResponseOn(t, handler, route.path, query.Encode()).Results
	}
	response := dispatchRequest(t, handler, http.MethodGet, route.path+"?"+query.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s?%s: status=%d body=%s", route.path, query.Encode(), response.Code, response.Body.String())
	}
	return decodeBody[searchResultsV2](t, response).Items
}

// searchCaller is one caller of the search pipeline: a route, or the answerer's own search.
type searchCaller struct {
	name string
	// pattern is the Pattern of the route that serves the caller, and "" for the answerer's
	// search, which no route serves.
	pattern string
	// handler is the method of server that runs the search for the caller, and calls is the step
	// of the pipeline it calls: searchAnswer, which runs runSearch, or runSearch itself.
	handler, calls string
	// rows is the caller's answer to the query over the corpus, each result as its kind and id, in
	// the order the caller lists them (searchRowsOf).
	rows func(t *testing.T, corpus searchCallersCorpus) []string
}

// searchCallers is every caller of the search pipeline: each route of searchCallerRoutes, sent
// searchCallersQuery, and the answerer's search (goingSearch), which reads CALL as alice.
func searchCallers() []searchCaller {
	callers := make([]searchCaller, 0, len(searchCallerRoutes)+1)
	for _, route := range searchCallerRoutes {
		callers = append(callers, searchCaller{
			name: "GET " + route.path, pattern: route.pattern, handler: route.handler, calls: "searchAnswer",
			rows: func(t *testing.T, corpus searchCallersCorpus) []string {
				results := route.results(t, corpus.handler, searchCallersQuery(false))
				return searchRowsOf(model.SearchResponse{Results: results})
			},
		})
	}
	return append(callers, searchCaller{
		name: "the answerer's search", handler: "goingSearch", calls: "runSearch",
		rows: func(t *testing.T, corpus searchCallersCorpus) []string {
			// alice as the routes read the header they are sent as (optionalActor): the person,
			// proven by her sign-in. No item of the corpus is reserved for its author, so the
			// identity decides nothing here, and it is the routes' all the same.
			alice := model.Actor{Kind: "user", ID: "alice", Proven: true}
			// The origin of an answer run that the request asking for it names (searchorigin.ForAnswerRun).
			asking := httptest.NewRequest(http.MethodPost, "/api/v1/going/requests", nil)
			hits, err := corpus.served.goingSearch(searchorigin.ForAnswerRun(asking), callersProject, alice, everyProject)(t.Context(), callersQuery)
			if err != nil {
				t.Fatalf("the answerer's search: %v", err)
			}
			rows := make([]string, 0, len(hits))
			for _, hit := range hits {
				rows = append(rows, hit.Kind+" "+hit.ID)
			}
			return rows
		},
	})
}

// TestEverySearchCallerRanksAlike holds every caller of the search to one pipeline:
// each route of the search and the answerer's own search answer the same query over the
// same project, page and identity with the same results in the same order, the full search's,
// meaning leg included.
//
// The control is the keyword leg alone (keywords_only=true), which ranks CALL's two issues the
// other way round, so a caller that skipped the meaning leg answers another list; and the same
// search with no project, which lists CALO's issue, so a caller that dropped the project does too.
//
// Before any of that it reads the package's source (requireEverySearchCallerListed): a new caller
// of runSearch or searchAnswer, or a new route on the search's handlers, fails here until the
// table holds it, so no caller of the pipeline goes unchecked.
func TestEverySearchCallerRanksAlike(t *testing.T) {
	t.Parallel()
	callers := searchCallers()
	requireEverySearchCallerListed(t, callers)

	corpus := newSearchCallersCorpus(t, searchCallersEmbedder())
	keywords := searchResponseOn(t, corpus.handler, "/api/v1/search", searchCallersQuery(true).Encode())
	if got := searchIssueKeys(keywords); !slices.Equal(got, []string{corpus.strong, corpus.near}) {
		t.Fatalf("the keyword leg alone lists the issues %v, want the strong issue %s before the near issue %s (results %v)",
			got, corpus.strong, corpus.near, searchRowsOf(keywords))
	}
	full := searchResponseOn(t, corpus.handler, "/api/v1/search", searchCallersQuery(false).Encode())
	if full.Degraded != "" {
		t.Fatalf("the full search is degraded (%q), want the meaning leg answering", full.Degraded)
	}
	if got := searchIssueKeys(full); !slices.Equal(got, []string{corpus.near, corpus.strong}) {
		t.Fatalf("the full search lists the issues %v, want the near issue %s before the strong issue %s (results %v)",
			got, corpus.near, corpus.strong, searchRowsOf(full))
	}
	unscoped := searchCallersQuery(false)
	unscoped.Del("project")
	if searchResultOf(searchResponseOn(t, corpus.handler, "/api/v1/search", unscoped.Encode()), "issue", corpus.other) == nil {
		t.Fatalf("the full search with no project does not list %s's issue %s, so the project decides nothing",
			callersOtherProject, corpus.other)
	}

	want := searchRowsOf(full)
	for _, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			if got := caller.rows(t, corpus); !slices.Equal(got, want) {
				t.Errorf("answered\n\t%s\nwant the full search's\n\t%s\n(the keyword leg alone answers\n\t%s)",
					strings.Join(got, "\n\t"), strings.Join(want, "\n\t"), strings.Join(searchRowsOf(keywords), "\n\t"))
			}
		})
	}
}

// requireEverySearchCallerListed holds callers to the package's source (searchPipelineUses). Each
// function that names runSearch or searchAnswer must be a caller's handler naming the step that
// caller calls, or searchAnswer itself, whose call of runSearch is the step every route runs
// through and no caller of its own; each route whose Handler names search or searchResultsV2 must
// be a caller's route. It fails naming each use the source holds and callers lack, and each one
// callers name that the source no longer holds.
func requireEverySearchCallerListed(t *testing.T, callers []searchCaller) {
	t.Helper()
	var wantCalls, wantRoutes []string
	for _, caller := range callers {
		wantCalls = append(wantCalls, "(*server)."+caller.handler+" -> "+caller.calls)
		if caller.calls == "searchAnswer" {
			wantCalls = append(wantCalls, "(*server).searchAnswer -> runSearch")
		}
		if caller.pattern != "" {
			wantRoutes = append(wantRoutes, caller.pattern+" -> "+caller.handler)
		}
	}
	slices.Sort(wantCalls)
	wantCalls = slices.Compact(wantCalls)
	calls, routes := searchPipelineUses(t)
	for _, call := range surplusOver(calls, wantCalls) {
		t.Errorf("%s: a caller of the search pipeline that no row of searchCallers names; add its row, "+
			"so its answer is held to the full search's", call)
	}
	for _, call := range surplusOver(wantCalls, calls) {
		t.Errorf("%s: a call searchCallers names that the package's source no longer holds", call)
	}
	for _, route := range surplusOver(routes, wantRoutes) {
		t.Errorf("%s: a route of the search that no row of searchCallers names; add its row", route)
	}
	for _, route := range surplusOver(wantRoutes, routes) {
		t.Errorf("%s: a route searchCallers names that the package's source does not declare", route)
	}
}

// searchPipelineUses reads the package's own source - its non-test files, as go build selects
// them from the directory go test runs the test in - and answers two sorted lists.
//
// calls is each function that names runSearch or searchAnswer, called or taken as a method value
// to call later, as "<function> -> <callee>", once each. A method is written with its receiver
// ("(*server).goingSearch"), and a use outside any function by its file and line. A function
// literal is read as part of the function that holds it, as goingSearch's closure is. A
// definition names neither as a selector, so none is counted.
//
// routes is each composite literal whose Handler names search or searchResultsV2
// (searchRouteDeclaredBy), once per declaration, so a second route on one of them is a second entry.
func searchPipelineUses(t *testing.T) (calls, routes []string) {
	t.Helper()
	directory, err := os.Getwd()
	if err != nil {
		t.Fatalf("the test's working directory: %v", err)
	}
	pkg, err := build.ImportDir(directory, 0)
	if err != nil {
		t.Fatalf("read the package in %s: %v", directory, err)
	}
	positions := token.NewFileSet()
	found := map[string]bool{}
	for _, name := range pkg.GoFiles {
		file, err := parser.ParseFile(positions, filepath.Join(directory, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, declared := range file.Decls {
			function := fmt.Sprintf("%s:%d (package level)", name, positions.Position(declared.Pos()).Line)
			if fn, ok := declared.(*ast.FuncDecl); ok {
				function = fn.Name.Name
				if fn.Recv != nil && len(fn.Recv.List) == 1 {
					function = "(" + types.ExprString(fn.Recv.List[0].Type) + ")." + function
				}
			}
			ast.Inspect(declared, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.SelectorExpr:
					if node.Sel.Name == "runSearch" || node.Sel.Name == "searchAnswer" {
						found[function+" -> "+node.Sel.Name] = true
					}
				case *ast.CompositeLit:
					if route, ok := searchRouteDeclaredBy(node, positions); ok {
						routes = append(routes, route)
					}
				}
				return true
			})
		}
	}
	slices.Sort(routes)
	return slices.Sorted(maps.Keys(found)), routes
}

// searchRouteDeclaredBy reads a composite literal as a route of the search: one whose Handler
// names the method search or searchResultsV2 (`(*server).search`, `s.searchResultsV2`), as
// "<Pattern> -> <method>". A Pattern that is no string literal reads as the literal's position,
// so a failure names where the route is declared.
func searchRouteDeclaredBy(literal *ast.CompositeLit, positions *token.FileSet) (string, bool) {
	var handler, pattern string
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := pair.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch key.Name {
		case "Handler":
			if selector, ok := pair.Value.(*ast.SelectorExpr); ok &&
				(selector.Sel.Name == "search" || selector.Sel.Name == "searchResultsV2") {
				handler = selector.Sel.Name
			}
		case "Pattern":
			if value, ok := pair.Value.(*ast.BasicLit); ok && value.Kind == token.STRING {
				pattern, _ = strconv.Unquote(value.Value)
			}
		}
	}
	if handler == "" {
		return "", false
	}
	if pattern == "" {
		pattern = "a Pattern that is no string literal at " + positions.Position(literal.Pos()).String()
	}
	return pattern + " -> " + handler, true
}

// surplusOver is each entry of found that want does not hold, as often as found holds it past
// want: a route declared twice where want lists it once is one surplus entry.
func surplusOver(found, want []string) []string {
	left := map[string]int{}
	for _, entry := range want {
		left[entry]++
	}
	var surplus []string
	for _, entry := range found {
		if left[entry] > 0 {
			left[entry]--
			continue
		}
		surplus = append(surplus, entry)
	}
	return surplus
}

// queryCallCounter is fakeEmbedder, also counting, for each text, the query-side calls that
// carried it. Search embeds its query's words as embed.InputQuery (embedQuery), and the write-time
// queue embeds stored text as embed.InputDocument, which never adds to the count. The related-item
// check an issue's create runs embeds as a query too, but the new issue's title and spec, and on a
// goroutine the create may leave behind at its bound (relatedMeaningStage), so a count of every
// query call could take one of those in after the create answered; the count of the query's own
// text is the searches' alone.
type queryCallCounter struct {
	*fakeEmbedder
	mu      sync.Mutex
	queries map[string]int
}

func (c *queryCallCounter) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	if inputType == embed.InputQuery {
		c.mu.Lock()
		for _, text := range texts {
			c.queries[text]++
		}
		c.mu.Unlock()
	}
	return c.fakeEmbedder.Embed(ctx, texts, inputType)
}

// queryCalls is how many query-side calls have carried text so far.
func (c *queryCallCounter) queryCalls(text string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.queries[text]
}

// TestAKeystrokeSearchCallsNoEmbedder holds every route of the search to the keystroke request's
// promise: with an embedder configured, as production's is, keywords_only=true
// answers the keyword hits and asks the model service for no query embedding. The full search of
// the same query on the same route asks for exactly one, which is the control: the route does
// embed a query when it is asked to, so the keystroke request's saving is its own.
func TestAKeystrokeSearchCallsNoEmbedder(t *testing.T) {
	t.Parallel()
	embedder := &queryCallCounter{fakeEmbedder: searchCallersEmbedder(), queries: map[string]int{}}
	corpus := newSearchCallersCorpus(t, embedder)
	for _, route := range searchCallerRoutes {
		t.Run("GET "+route.path, func(t *testing.T) {
			before := embedder.queryCalls(callersQuery)
			if found := route.results(t, corpus.handler, searchCallersQuery(true)); len(found) == 0 {
				t.Errorf("the keystroke request answered no result, want the keyword hits on %s", callersProject)
			}
			if made := embedder.queryCalls(callersQuery) - before; made != 0 {
				t.Errorf("the keystroke request asked for %d query embeddings, want none", made)
			}
			before = embedder.queryCalls(callersQuery)
			route.results(t, corpus.handler, searchCallersQuery(false))
			if made := embedder.queryCalls(callersQuery) - before; made != 1 {
				t.Errorf("the full search asked for %d query embeddings, want exactly one", made)
			}
		})
	}
}

// TestAKeystrokeSearchPlacesTheNamedIssueAndTheOwnIssue holds the keystroke tier of every route of
// the search to issue placement: the answer
// orders the keyword list and then places it (searchPlacement), with no embedding and no list
// fused beside it. Over the callers' corpus, CALL gains an issue the query names by key, which
// holds no other word of the query and so ranks last on the keyword list, below at least three
// items; and an issue whose spec holds the query's word beside that key once, at weight C, and
// whose plan holds both four times, at D, so the keyword list puts that plan above that issue. A
// comment holds both once. The keystroke answer must list the named issue in the first 3 and the
// other issue directly above its plan, with the plan's rank, and every other row in the keyword
// list's order: in that tier each row's rank is its own place on that list,
// searchRankFusionKeywordWeight / (searchRankFusionK + place), so the rows the placement did not
// move stand in falling rank, and the named issue's rank says how many items the list put above
// it.
func TestAKeystrokeSearchPlacesTheNamedIssueAndTheOwnIssue(t *testing.T) {
	t.Parallel()
	corpus := newSearchCallersCorpus(t, searchCallersEmbedder())
	named := createSearchIssue(t, corpus.handler, callersProject, "Tripod legs", callersSpec)
	cited := "The " + callersQuery + " stand for " + named + "."
	stand := createSearchIssue(t, corpus.handler, callersProject, "Survey stand", cited)
	plan := uploadSearchDocument(t, corpus.handler, stand, "plan.md", "# Plan\n\n"+strings.Repeat(cited+" ", 4)+"\n").ID
	if comment := dispatchRequest(t, corpus.handler, http.MethodPost, "/api/v1/issues/"+corpus.strong+"/comments",
		map[string]any{"body": "The " + callersQuery + " for " + named + " is level."}, "alice"); comment.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	// No test server runs the search table's worker, so the writes above are taken into it here.
	drainSearchItems(t, corpus.served.deps.Store)
	query := url.Values{"q": {named + " " + callersQuery}, "project": {callersProject}, "keywords_only": {"true"}}
	for _, route := range searchCallerRoutes {
		t.Run("GET "+route.path, func(t *testing.T) {
			results := route.results(t, corpus.handler, query)
			rows := searchRowsOf(model.SearchResponse{Results: results})
			lead := slices.Index(rows, "issue "+named)
			if lead < 0 || lead >= 3 {
				t.Fatalf("results = %v, want the issue %s, which the query names, in the first 3", rows, named)
			}
			if place := math.Round(searchRankFusionKeywordWeight/results[lead].Rank) - searchRankFusionK; place < 4 {
				t.Fatalf("the named issue scored %v, its place %v on the keyword list, want a place below three items at least (results %v)",
					results[lead].Rank, place, rows)
			}
			lifted := slices.Index(rows, "issue "+stand)
			if lifted < 0 || lifted+1 == len(rows) || rows[lifted+1] != "document "+plan || results[lifted].Rank != results[lifted+1].Rank {
				t.Fatalf("results = %v, want the issue %s directly above its plan %s, with the plan's rank", rows, stand, plan)
			}
			for previous, index := -1, 0; index < len(results); index++ {
				if index == lead || index == lifted {
					continue
				}
				if previous >= 0 && results[index].Rank >= results[previous].Rank {
					t.Fatalf("the %s scored %v below the %s's %v, want every row the placement did not move in the keyword list's order (results %v)",
						rows[index], results[index].Rank, rows[previous], results[previous].Rank, rows)
				}
				previous = index
			}
		})
	}
}
