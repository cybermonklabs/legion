//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func authorSearch(text, author string) core.SearchParametersForTest {
	parameters := conditionSearch(text)
	(*core.SearchParametersAuthorForTest(&parameters)) = author
	return parameters
}

func authorOnItsPath(parameters core.SearchParametersForTest, path core.SearchBM25PathForTest, author string) core.SearchParametersForTest {
	if path == core.SearchBM25AuthorForTest {
		(*core.SearchParametersAuthorForTest(&parameters)) = author
	}
	return parameters
}

func authorIndexMissing(t testing.TB) store.SearchIndexSet {
	t.Helper()
	at := slices.IndexFunc(store.SearchIndexes(), func(index store.SearchIndex) bool { return index.Name == store.SearchAuthorIndex })
	if at < 0 {
		t.Fatalf("store.SearchIndexes holds no %s", store.SearchAuthorIndex)
	}
	return store.SearchIndexSet(1) << at
}

func authorReadAt(parameters core.SearchParametersForTest, depths core.SearchBM25DepthsForTest) string {
	read, _ := core.SearchBM25ReadSQLForTest(core.SearchOneProjectForTest, core.SearchSinceForTest, core.SearchKindsCandidateKindsForTest((*core.SearchParametersKindsForTest(&parameters))), 0, core.SearchBM25AuthorForTest, depths)
	return read
}

func requireAuthorBody(tb testing.TB, name string, plan json.RawMessage, kind string, fromAuthor bool) {
	tb.Helper()
	nodes := explaintest.Nodes(tb, plan)
	var answered, scanned float64
	for at, node := range nodes {
		switch {
		case node.Type == "CTE Scan" && node.CTE == "author_"+kind:
			counts := false
			for up := at; up >= 0; up = nodes[up].Parent {
				counts = counts || strings.HasPrefix(nodes[up].SubplanName, "InitPlan")
			}
			if !counts {
				answered += node.Loops
			}
		case node.Type == "Index Scan" && node.Index == core.SearchBM25KindIndexForTest(kind) && strings.Contains(node.OrderBy, "<@>"):
			scanned += node.Loops
		}
	}
	if (answered > 0) != fromAuthor || (scanned > 0) == fromAuthor {
		tb.Errorf("%s: the author's rows of %s answered %v times and the ordered scan of %s ran %v times; want the author's rows to answer: %t, and the scan otherwise:\n%s",
			name, kind, answered, core.SearchBM25KindIndexForTest(kind), scanned, fromAuthor, explaintest.Outline(tb, plan))
	}
}

func requireSameCandidates(t *testing.T, name string, got, want core.SearchBM25ReadForTest) {
	t.Helper()
	if !slices.Equal(core.SearchBM25ReadListsForTest(&got), core.SearchBM25ReadListsForTest(&want)) || !slices.Equal(core.SearchBM25ReadKindsForTest(&got), core.SearchBM25ReadKindsForTest(&want)) || !slices.Equal(core.SearchBM25ReadIdsForTest(&got), core.SearchBM25ReadIdsForTest(&want)) {
		t.Errorf("%s answers %v %v %v, want the narrow read's %v %v %v", name, core.SearchBM25ReadListsForTest(&got), core.SearchBM25ReadKindsForTest(&got), core.SearchBM25ReadIdsForTest(&got), core.SearchBM25ReadListsForTest(&want), core.SearchBM25ReadKindsForTest(&want), core.SearchBM25ReadIdsForTest(&want))
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsMatchesAreReadFromTheAuthorsItemsUpToTheCutoff(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "AUTHFEW", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	medium := apitest.SearchComment(t, w.handler, w.issue, "bob", conditionMatch(3))
	weak := apitest.SearchComment(t, w.handler, w.issue, "bob", conditionMatch(1))
	strong := apitest.SearchComment(t, w.handler, w.issue, "bob", conditionMatch(5))
	apitest.SearchComment(t, w.handler, w.issue, "bob", "The pump house is dry.")
	writeConditionDecoys(t, w, 20)
	apitest.DrainSearchItems(t, ctx, w.database)
	parameters := authorSearch("lantern keeper", "bob")
	if path := testserver.SearchPathOf(t, w.database, parameters); path != core.SearchBM25AuthorForTest {
		t.Fatalf("a search by an author reads on path %s, want author", path)
	}
	var ranked []string
	for _, id := range bm25CommentTextOrder(t, ctx, w.database, "lantern keeper", strong, medium, weak) {
		ranked = append(ranked, "comment "+id)
	}
	narrow := bm25ReadAnswerOf(t, ctx, w.database, testserver.Bm25ReadOn(parameters, core.SearchBM25NarrowForTest), core.SearchBM25NarrowForTest, parameters)
	for _, row := range []struct {
		name       string
		depths     core.SearchBM25DepthsForTest
		fromAuthor bool
	}{
		{"production's depths", core.SearchBM25ProductionDepthsForTest, true},
		{"as many matches as the cutoff", withCutoff(core.SearchBM25ProductionDepthsForTest, 3), true},
		{"one match past the cutoff", withCutoff(core.SearchBM25ProductionDepthsForTest, 2), false},
	} {
		read := authorReadAt(parameters, row.depths)
		plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, core.SearchBM25AuthorForTest, parameters)
		requireAuthorBody(t, row.name, plan, "comment", row.fromAuthor)
		got := bm25ReadAnswerOf(t, ctx, w.database, read, core.SearchBM25AuthorForTest, parameters)
		requireSameCandidates(t, row.name, got, narrow)
		if body := bm25BodyList(got); !slices.Equal(body, ranked) {
			t.Errorf("%s: the body list is %v, want bob's three matches by their text scores %v", row.name, body, ranked)
		}
	}
	plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", testserver.Bm25ReadOn(parameters, core.SearchBM25NarrowForTest), core.SearchBM25NarrowForTest, parameters)
	explaintest.RequireControlFails(t, "the narrow read of the same search", "the control",
		"a read that answered from the author's items from one that scanned the kind's index in score order",
		plan, func(tb testing.TB) { requireAuthorBody(tb, "the control", plan, "comment", true) })
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsItemsAreReadOnlyWhereTheCountSaysTheyCanAnswer(t *testing.T) {
	t.Parallel()
	comments, _ := api.ParseSearchKindsForTest([]string{"comment"})
	for _, row := range []struct {
		name    string
		kinds   core.SearchKindsForTest
		matched int64
		want    bool
	}{
		{"one kind, as many matches as the cutoff", comments, contracts.SearchKindDepth, true},
		{"one kind, one match past the cutoff", comments, contracts.SearchKindDepth + 1, false},
		{"every kind, one match past the cutoff", 0, contracts.SearchKindDepth + 1, true},
		{"every kind, as many matches as the count's cap", 0, core.SearchTotalCapForTest, true},
		{"every kind, a count that ended at its cap", 0, core.SearchTotalCapForTest + 1, false},
	} {
		parameters := authorSearch("lantern keeper", "bob")
		(*core.SearchParametersKindsForTest(&parameters)), (*core.SearchParametersMatchedForTest(&parameters)) = row.kinds, &row.matched
		if got := core.SearchParametersReadsAuthorItemsForTest(parameters); got != row.want {
			t.Errorf("%s: %d matches read the author's items: %t, want %t", row.name, row.matched, got, row.want)
		}
	}
	if uncounted := authorSearch("lantern keeper", "bob"); core.SearchParametersReadsAuthorItemsForTest(uncounted) {
		t.Error("a search whose matches were not counted reads the author's items")
	}
}

// If this test fails because it is brittle, delete it.
func TestTheAuthorReadAnswersTheNarrowReadsCandidates(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "AUTHSAME", "Lantern keeper roster", "The lantern keeper's log.")
	ctx := context.Background()
	for times := range 4 {
		apitest.SearchComment(t, w.handler, w.issue, "bob", conditionMatch(times+1))
		searchIssueMessage(t, w.handler, w.issue, "bob", conditionMatch(times+1))
		w.Message(t, conditionMatch(times+1))
	}
	writeConditionDecoys(t, w, 10)
	comments, _ := api.ParseSearchKindsForTest([]string{"comment"})
	for _, author := range []string{"", "alice", "bob", "nobody"} {
		for _, text := range []string{"lantern keeper", "lantern", conditionPhrase, "keeper -lit", "the -ferry", "the"} {
			for _, kinds := range []core.SearchKindsForTest{0, comments} {
				for _, cutoff := range []int{contracts.SearchKindDepth, 2} {
					parameters := authorSearch(text, author)
					(*core.SearchParametersKindsForTest(&parameters)) = kinds
					got := bm25ReadAnswerOf(t, ctx, w.database, authorReadAt(parameters, withCutoff(core.SearchBM25ProductionDepthsForTest, cutoff)), core.SearchBM25AuthorForTest, parameters)
					want := bm25ReadAnswerOf(t, ctx, w.database, testserver.Bm25ReadOn(parameters, core.SearchBM25NarrowForTest), core.SearchBM25NarrowForTest, parameters)
					if text == "lantern keeper" && author == "bob" && len(core.SearchBM25ReadIdsForTest(&want)) == 0 {
						t.Fatal("the narrow read finds nothing of bob's, so this test compares nothing")
					}
					requireSameCandidates(t, "the author read of "+text+" by "+author, got, want)
				}
			}
		}
	}
}

func bm25ScoredRows(t *testing.T, ctx context.Context, database *store.Store, read string, path core.SearchBM25PathForTest, parameters core.SearchParametersForTest) []string {
	t.Helper()
	const columns = "select list, kind, id, written_at\n"
	if strings.Count(read, columns) != 1 {
		t.Fatalf("the bm25 read selects %q %d times, want once, so its scores cannot be read", columns, strings.Count(read, columns))
	}
	apitest.DrainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := core.ReadSearchEngineForTest(ctx, tx, (*core.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatalf("read %q: %v", (*core.SearchParametersTextForTest(&parameters)), err)
	}
	if _, err := tx.Exec(ctx, core.SearchBM25ReadPlanSettingsForTest); err != nil {
		t.Fatal(err)
	}
	_, names := core.SearchParametersBm25ReadForTest(parameters, path)
	scored := strings.Replace(read, columns, "select concat_ws(' ', list, kind, id, first, second)\n", 1)
	rows, err := tx.Query(ctx, scored, core.SearchBM25ReadArgumentsForTest(parameters, engine, names)...)
	if err != nil {
		t.Fatal(err)
	}
	answered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return answered
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsHiddenMatchesMoveNoReadAndNoScore(t *testing.T) {
	t.Parallel()
	f, open, vault, parameters := seedUnreadableConditionMatches(t)
	ctx := context.Background()
	for at := range contracts.SearchKindDepth {
		apitest.SearchComment(t, f.Handler, "VAULT-1", "alice", conditionMatch(at%5+1))
	}
	apitest.DrainSearchItems(t, ctx, f.Database)
	(*core.SearchParametersTextForTest(&parameters)), (*core.SearchParametersAuthorForTest(&parameters)) = "lantern keeper", "alice"
	(*core.SearchParametersKindsForTest(&parameters)), _ = api.ParseSearchKindsForTest([]string{"comment"})
	everything := parameters
	(*core.SearchParametersViewerForTest(&everything)) = apitest.EveryProjectViewer
	if path := testserver.SearchPathOf(t, f.Database, everything); path != core.SearchBM25NarrowForTest {
		t.Fatalf("a reader of every project reads alice's %d matches on path %s, want narrow, or her hidden matches cross no cutoff", contracts.SearchKindDepth+3, path)
	}
	counted := presentCountedRead(t, ctx, f.Database, parameters)
	if core.SearchBM25ReadPathForTest(&counted) != core.SearchBM25AuthorForTest.String() || (*core.SearchBM25ReadMatchedForTest(&counted)) == nil || *(*core.SearchBM25ReadMatchedForTest(&counted)) != 2 {
		t.Errorf("bob's search by alice reads on path %s and counts %v, want path author and the two comments he may read", core.SearchBM25ReadPathForTest(&counted), (*core.SearchBM25ReadMatchedForTest(&counted)))
	}
	read := authorReadAt(parameters, core.SearchBM25ProductionDepthsForTest)
	plan := testserver.ExplainBM25Read(t, ctx, f.Database, "explain (analyze, format json) ", read, core.SearchBM25AuthorForTest, parameters)
	requireAuthorBody(t, "bob's read past alice's hidden matches", plan, "comment", true)
	requireOpenNotVault(t, "bob's read", bm25BodyList(counted), open, vault)

	scanned := bm25ScoredRows(t, ctx, f.Database, testserver.Bm25ReadOn(parameters, core.SearchBM25NarrowForTest), core.SearchBM25NarrowForTest, parameters)
	for _, row := range []struct {
		name   string
		cutoff int
	}{{"answered from alice's rows", contracts.SearchKindDepth}, {"answered by the ordered scan", 1}} {
		got := bm25ScoredRows(t, ctx, f.Database, authorReadAt(parameters, withCutoff(core.SearchBM25ProductionDepthsForTest, row.cutoff)), core.SearchBM25AuthorForTest, parameters)
		if !slices.Equal(got, scanned) {
			t.Errorf("bob's read %s is %v, want the narrow read's rows, order and scores %v", row.name, got, scanned)
		}
	}

	without := bm25ReadWithoutOwnerFilter(t, read)
	controlPlan := testserver.ExplainBM25Read(t, ctx, f.Database, "explain (analyze, format json) ", without, core.SearchBM25AuthorForTest, parameters)
	explaintest.RequireControlFails(t, "bob's read past alice's hidden matches without its owner filter", "the control",
		"a read that hidden matches leave on the author's rows from one that they move to the ordered scan",
		controlPlan, func(tb testing.TB) { requireAuthorBody(tb, "the control", controlPlan, "comment", true) })
}

func requireCountReads(tb testing.TB, name string, plan json.RawMessage, most float64) {
	tb.Helper()
	var rows float64
	for _, node := range explaintest.Nodes(tb, plan) {
		if node.Relation == "search_items" {
			rows += (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
		}
	}
	if rows == 0 || rows > most {
		tb.Errorf("%s reads %v rows of search_items, want at most the author's %v:\n%s", name, rows, most, explaintest.Outline(tb, plan))
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsCountReadsTheAuthorsItemsAndNotEveryHit(t *testing.T) {
	t.Parallel()
	database := newCountWorld(t)
	ctx := context.Background()
	const theirs = 3
	if _, err := database.Pool.Exec(ctx, `update search_items set author = jsonb_build_object('kind', 'user', 'id', 'bob')
		where kind = 'issue' and id = any(array['OTHER-1001', 'OTHER-1002', 'OTHER-1003'])`); err != nil {
		t.Fatal(err)
	}
	apitest.DrainThenAnalyze(t, ctx, database, "vacuum analyze search_items")
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Author: "bob", Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	if counted := presentCountedRead(t, ctx, database, parameters); (*core.SearchBM25ReadMatchedForTest(&counted)) == nil || *(*core.SearchBM25ReadMatchedForTest(&counted)) != theirs {
		t.Fatalf("the count of bob's matches is %v, want %d", (*core.SearchBM25ReadMatchedForTest(&counted)), theirs)
	}
	engine, err := core.ReadSearchEngineForTest(ctx, database.Pool, (*core.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatal(err)
	}
	explain := func() json.RawMessage {
		settings, _ := core.SearchParametersCountScanForTest(parameters)
		return explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, core.SearchParametersBm25CountForTest(parameters), settings, core.SearchBM25CountArgumentsForTest(parameters, engine)...)
	}
	requireCountReads(t, "the count of bob's matches", explain(), theirs)

	dropSearchIndex(t, database, store.SearchAuthorIndex)
	control := explain()
	explaintest.RequireControlFails(t, "the count without "+store.SearchAuthorIndex, "the control",
		"a count that read bob's items from one that read every hit of the word",
		control, func(tb testing.TB) { requireCountReads(tb, "the control", control, theirs) })
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorSearchIsAsBeforeWhileTheAuthorIndexIsMissing(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "AUTHGONE", "Harbour survey", "Readings of the old pump house.")
	for times := range 3 {
		apitest.SearchComment(t, w.handler, w.issue, "bob", conditionMatch(times+1))
	}
	writeConditionDecoys(t, w, 5)
	query := url.Values{"q": {"lantern keeper"}, "author": {"bob"}, "keywords_only": {"true"}}.Encode()
	with := apitest.SearchResponseOn(t, w.handler, "/api/v1/search", query)
	if with.Total != 3 || len(with.Results) != 3 {
		t.Fatalf("bob's search answers %d of %d, want his three comments", len(with.Results), with.Total)
	}
	dropSearchIndex(t, w.database, store.SearchAuthorIndex)
	w.served.SearchReadSettled.Store(nil)
	without := apitest.SearchResponseOn(t, w.handler, "/api/v1/search", query)
	if without.Degraded != "" || without.Total != with.Total || len(without.Results) != len(with.Results) {
		t.Fatalf("without %s the search answers %d of %d, degraded %q; want %d of %d and no mark",
			store.SearchAuthorIndex, len(without.Results), without.Total, without.Degraded, len(with.Results), with.Total)
	}
	for at := range with.Results {
		if with.Results[at].ID != without.Results[at].ID || with.Results[at].Rank != without.Results[at].Rank {
			t.Errorf("result %d is %s, ranked %v, with the index and %s, ranked %v, without it", at,
				with.Results[at].ID, with.Results[at].Rank, without.Results[at].ID, without.Results[at].Rank)
		}
	}
	parameters := authorSearch("lantern keeper", "bob")
	(*core.SearchParametersMissingIndexesForTest(&parameters)) = authorIndexMissing(t)
	if path := testserver.SearchPathOf(t, w.database, parameters); path != core.SearchBM25NarrowForTest {
		t.Errorf("without %s the search reads on path %s, want narrow", store.SearchAuthorIndex, path)
	}
	if settings, reset := core.SearchParametersCountScanForTest(parameters); len(settings) != 0 || reset != "" {
		t.Errorf("without %s the count runs under %v, want no setting", store.SearchAuthorIndex, settings)
	}
}
