//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestTheBestTextLeadsAmongNamesThatScoreAlike(t *testing.T) {
	t.Parallel()
	theBestTextLeadsAmongNamesThatScoreAlike(t, kindLists)
}

// TestTheBestTextLeadsAmongNamesThatScoreAlikeOnTheOneKeywordList asks the same with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestTheBestTextLeadsAmongNamesThatScoreAlikeOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	theBestTextLeadsAmongNamesThatScoreAlike(t, oneList)
}

func theBestTextLeadsAmongNamesThatScoreAlike(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	handler, _, _ := testserver.NewTestServer(t, serverOnLists(lists))
	best := apitest.CreateInteractionIssue(t, handler, "RTIED", "Orrery 0", "Orrery orrery orrery: the orrery's gears, the orrery's case.")
	for i := 1; i < 20; i++ {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "RTIED", "title": fmt.Sprintf("Orrery %d", i), "force": true,
			"spec": fmt.Sprintf("A note on the gears, %d, of the orrery and of the clock tower beside it.", i),
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %d: status=%d body=%s", i, response.Code, response.Body.String())
		}
	}
	for _, mode := range []string{"true", "false"} {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {"orrery"}, "kind": {"issue"}, "project": {"RTIED"}, "keywords_only": {mode}}.Encode())
		if len(body.Results) == 0 || body.Results[0].ID != best.Key {
			first := ""
			if len(body.Results) > 0 {
				first = body.Results[0].ID
			}
			t.Fatalf("keywords_only=%s: q=orrery leads with %q; want %s, whose text holds the word most among twenty issues whose names score alike", mode, first, best.Key)
		}
	}
}

func TestTheTitleListReadsTheQueryAsANameIsWritten(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	wellKnown := apitest.CreateInteractionIssue(t, handler, "RNAME", "Well-known controller", "")
	nodeJS := apitest.CreateInteractionIssue(t, handler, "RNAMEB", "Node.js runtime notes", "")
	stateOfTheArt := apitest.CreateInteractionIssue(t, handler, "RNAMEC", "State of the Art", "")
	alphaBeta := apitest.CreateInteractionIssue(t, handler, "RNAMED", "Alpha Beta controller", "")
	ctx := t.Context()
	apitest.DrainSearchItems(t, ctx, database)
	for _, c := range []struct{ q, key string }{
		{"well-known controller", wellKnown.Key},
		{wellKnown.Key + " controller", wellKnown.Key},
		{"node.js runtime", nodeJS.Key},
		{`"state of the art" - 3`, stateOfTheArt.Key},
		{"Alpha\u2003Beta controller", alphaBeta.Key},
		{"Alpha\u3000Beta controller", alphaBeta.Key},
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, lists := range []core.SearchKeywordListsForTest{kindLists, oneList} {
			read, err := testserver.ReadBM25ForTest(ctx, tx, *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: c.q, Limit: searchkit.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, Lists: lists}), time.Minute)
			if err != nil {
				t.Fatalf("read %q: %v", c.q, err)
			}
			if titled := bm25List(read, searchkit.SearchListTitleForTest); !slices.Contains(titled, "issue "+c.key) {
				t.Errorf("q=%q: the title list holds %v; want the issue %s, whose name holds every word", c.q, titled, c.key)
			}
		}
		_ = tx.Rollback(ctx)
	}
}

func TestATitleListReadsOnlyTheNamesThatHoldEveryWord(t *testing.T) {
	t.Parallel()
	aTitleListReadsOnlyTheNamesThatHoldEveryWord(t, kindLists)
}

// TestATitleListReadsOnlyTheNamesThatHoldEveryWordOnTheOneKeywordList counts the title list up to the
// depth where the page cuts it: past it stand rows of the one keyword list whose names hold every word
// too.
func TestATitleListReadsOnlyTheNamesThatHoldEveryWordOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	aTitleListReadsOnlyTheNamesThatHoldEveryWord(t, oneList)
}

func aTitleListReadsOnlyTheNamesThatHoldEveryWord(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := t.Context()
	apitest.CreateInteractionIssue(t, handler, "RTITLES", "Ledger survey", "")
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'RTITLES-' || n, 'RTITLES', n, case when n <= 3 then 'Orrery gears ' || n else 'Orrery survey ' || n end,
		       '{"kind":"user","id":"alice"}', 'U' || n
		  from generate_series(2, $1::int + 1) n`, 3*contracts.SearchKindDepth); err != nil {
		t.Fatalf("write the issues: %v", err)
	}
	apitest.DrainSearchItems(t, ctx, database)
	issues, _ := search.ParseSearchKindsForTest([]string{"issue"})
	for _, c := range []struct {
		q      string
		titled int
	}{{"orrery gears", 2}, {"orrery", contracts.SearchKindDepth}} {
		parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: c.q, Kinds: issues, Limit: searchkit.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, Lists: lists})
		text, path := testserver.Bm25ReadOf(t, database, parameters)
		read := bm25ReadAnswerOf(t, ctx, database, text, path, parameters)
		titled := 0
		for _, list := range searchkit.SearchBM25ReadListsForTest(&read) {
			if list == searchkit.SearchListTitleForTest {
				titled++
			}
		}
		if lists == oneList {
			titled = min(titled, contracts.SearchKindDepth)
		}
		if titled != c.titled {
			t.Errorf("q=%q: the title list holds %d issues; want %d, the names that hold every word up to the depth", c.q, titled, c.titled)
		}
		ranked := rankedTitleScansAlone(t, text, parameters, "issue")
		name := fmt.Sprintf("q=%q", c.q)
		requireTitleScansHoldNoNameBack(t, name, testserver.ExplainBM25Read(t, ctx, database, "explain (analyze, buffers, format json) ", text, path, parameters), titled)
		if c.titled < contracts.SearchKindDepth {
			control := testserver.ExplainBM25Read(t, ctx, database, "explain (analyze, buffers, format json) ", ranked, path, parameters)
			explaintest.RequireControlFails(t, name+" through the ordered title scans alone", "the control",
				"a title list that reads only the names holding every word from one that reads every name holding any", control,
				func(tb testing.TB) {
					requireTitleScansHoldNoNameBack(tb, name+" through the ordered title scans alone", control, titled)
				})
		}
	}
}

func requireTitleScansHoldNoNameBack(tb testing.TB, name string, plan json.RawMessage, titled int) {
	tb.Helper()
	var read, heldBack float64
	for _, scan := range explaintest.ScanReads(tb, plan) {
		if scan.Relation != "search_items" || (scan.Node.Type != "Tid Scan" && !strings.HasPrefix(scan.Node.Index, searchkit.SearchBM25NameIndexForTest)) {
			continue
		}
		read += scan.RowsRead
		heldBack += scan.Node.Loops * scan.Node.RowsRemovedByFilter
	}
	tb.Logf("%s: the title scans read %.0f rows of search_items and held back %.0f for a title list of %d", name, read, heldBack, titled)
	switch {
	case read < float64(titled) || titled == 0:
		tb.Errorf("%s: the title scans read %.0f rows of search_items for a title list of %d, so the plan is no read of the list:\n%s",
			name, read, titled, explaintest.Outline(tb, plan))
	case heldBack > 0:
		tb.Errorf("%s: the title scans held back %.0f of the %.0f names they read, each one that lacks a word of the query; want none:\n%s",
			name, heldBack, read, explaintest.Outline(tb, plan))
	}
}

func rankedTitleScansAlone(t testing.TB, read string, parameters searchkit.SearchParametersForTest, kinds ...string) string {
	t.Helper()
	window := searchkit.SearchSinceForTest
	if (*searchkit.SearchParametersUntilForTest(&parameters)) != nil {
		window = searchkit.SearchUntilForTest
	}
	p := searchkit.SearchBM25ReadParamsForTest(window)
	names := map[string]string{"issue": searchkit.SearchBM25NameQueryForTest(p), "document": searchkit.SearchBM25DocumentNameQueryForTest(p)}
	for _, kind := range kinds {
		few, ranked := searchkit.SearchBM25TitleTestsForTest(names[kind])
		if !strings.Contains(read, ranked) || !strings.Contains(read, few) {
			t.Fatalf("the read's text does not hold both tests of its %s title scans:\n%s", kind, read)
		}
		read = strings.ReplaceAll(strings.ReplaceAll(read, ranked, "true"), few, "false")
	}
	return read
}

func bm25ReadAnswerOf(t testing.TB, ctx context.Context, database *store.Store, read string, path searchkit.SearchBM25PathForTest, parameters searchkit.SearchParametersForTest) searchkit.SearchBM25ReadForTest {
	t.Helper()
	apitest.DrainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, (*searchkit.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatalf("read %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	if _, err := tx.Exec(ctx, searchkit.SearchBM25ReadPlanSettingsForTest); err != nil {
		t.Fatalf("%s: %v", searchkit.SearchBM25ReadPlanSettingsForTest, err)
	}
	_, names := searchkit.SearchParametersBm25ReadForTest(parameters, path)
	rows, err := tx.Query(ctx, read, searchkit.SearchBM25ReadArgumentsForTest(parameters, engine, names)...)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	var answer searchkit.SearchBM25ReadForTest
	if *searchkit.SearchParametersListsForTest(&parameters) == oneList {
		answer, _, err = searchkit.ScanKeywordListForTest(rows, engine)
	} else {
		answer, err = searchkit.ScanBM25ReadForTest(rows, engine)
	}
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	return answer
}

func bm25ReadReplacingOwnerFilter(tb testing.TB, read string, replace func(filter string) string) string {
	tb.Helper()
	viewer := searchkit.SearchParamForTest(searchkit.SearchBM25ParamsViewerOfForTest(searchkit.SearchBM25ReadParamsForTest(searchkit.SearchSinceForTest)))
	filter := searchkit.SearchBM25OwnerFilterForTest(searchkit.SearchOneProjectForTest, viewer)
	if strings.HasSuffix(read, core.SearchKeywordListReadOrderForTest) {
		return keywordListReadReplacingOwnerFilters(tb, read, viewer, replace)
	}
	if !strings.Contains(read, filter) {
		tb.Fatal("the BM25 read holds no owner filter to replace")
	}
	replaced := replace(filter)
	if replaced == filter {
		tb.Fatal("the replacement leaves the BM25 read's owner filter as it is")
	}
	return strings.ReplaceAll(read, filter, replaced)
}

func keywordListReadReplacingOwnerFilters(tb testing.TB, read, viewer string, replace func(filter string) string) string {
	tb.Helper()
	filters := []string{searchkit.SearchBM25OwnerFilterForTest(searchkit.SearchOneProjectForTest, viewer),
		searchkit.SearchBM25OwnerFilterOfForTest(searchkit.SearchOneProjectForTest, viewer, "issue", "document")}
	for _, kind := range searchkit.SearchIndexedKindsForTest {
		filters = append(filters, searchkit.SearchBM25OwnerFilterOfForTest(searchkit.SearchOneProjectForTest, viewer, kind))
	}
	replaced := read
	for _, filter := range filters {
		if replace(filter) == filter {
			tb.Fatal("the replacement leaves the keyword list's owner filter as it is")
		}
		replaced = strings.ReplaceAll(replaced, filter, replace(filter))
	}
	if replaced == read {
		tb.Fatal("the keyword list's read holds no owner filter to replace")
	}
	return replaced
}

func bm25ReadWithoutOwnerFilter(tb testing.TB, read string) string {
	tb.Helper()
	viewer := searchkit.SearchParamForTest(searchkit.SearchBM25ParamsViewerOfForTest(searchkit.SearchBM25ReadParamsForTest(searchkit.SearchSinceForTest)))
	open := "($2::text is not null and " + viewer + "::text is not null)"
	read = strings.ReplaceAll(read, searchkit.SearchKeywordListReaderLabelForTest(searchkit.SearchOneProjectForTest, viewer), open)
	read = strings.ReplaceAll(read, searchkit.SearchKeywordListReaderProjectsForTest(searchkit.SearchOneProjectForTest, viewer), "array(select distinct s.project_key from search_items s where s.project_key is not null)")
	return bm25ReadReplacingOwnerFilter(tb, read, func(string) string { return open })
}
