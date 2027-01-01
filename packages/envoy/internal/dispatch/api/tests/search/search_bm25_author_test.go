//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func authorSearch(text, author string) searchkit.SearchParametersForTest {
	parameters := conditionSearch(text)
	(*searchkit.SearchParametersAuthorForTest(&parameters)) = author
	return parameters
}

func authorOnItsPath(parameters searchkit.SearchParametersForTest, path searchkit.SearchBM25PathForTest, author string) searchkit.SearchParametersForTest {
	if path == searchkit.SearchBM25AuthorForTest {
		(*searchkit.SearchParametersAuthorForTest(&parameters)) = author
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

func authorReadAt(parameters searchkit.SearchParametersForTest, depths searchkit.SearchBM25DepthsForTest) string {
	read, _ := searchkit.SearchBM25ReadSQLForTest(searchkit.SearchOneProjectForTest, searchkit.SearchSinceForTest, searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters))), 0, searchkit.SearchBM25AuthorForTest, depths)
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
		case node.Type == "Index Scan" && node.Index == searchkit.SearchBM25KindIndexForTest(kind) && strings.Contains(node.OrderBy, "<@>"):
			scanned += node.Loops
		}
	}
	if (answered > 0) != fromAuthor || (scanned > 0) == fromAuthor {
		tb.Errorf("%s: the author's rows of %s answered %v times and the ordered scan of %s ran %v times; want the author's rows to answer: %t, and the scan otherwise:\n%s",
			name, kind, answered, searchkit.SearchBM25KindIndexForTest(kind), scanned, fromAuthor, explaintest.Outline(tb, plan))
	}
}

func requireSameCandidates(t *testing.T, name string, got, want searchkit.SearchBM25ReadForTest) {
	t.Helper()
	if !slices.Equal(searchkit.SearchBM25ReadListsForTest(&got), searchkit.SearchBM25ReadListsForTest(&want)) || !slices.Equal(searchkit.SearchBM25ReadKindsForTest(&got), searchkit.SearchBM25ReadKindsForTest(&want)) || !slices.Equal(searchkit.SearchBM25ReadIdsForTest(&got), searchkit.SearchBM25ReadIdsForTest(&want)) {
		t.Errorf("%s answers %v %v %v, want the narrow read's %v %v %v", name, searchkit.SearchBM25ReadListsForTest(&got), searchkit.SearchBM25ReadKindsForTest(&got), searchkit.SearchBM25ReadIdsForTest(&got), searchkit.SearchBM25ReadListsForTest(&want), searchkit.SearchBM25ReadKindsForTest(&want), searchkit.SearchBM25ReadIdsForTest(&want))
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
	if path := testserver.SearchPathOf(t, w.database, parameters); path != searchkit.SearchBM25AuthorForTest {
		t.Fatalf("a search by an author reads on path %s, want author", path)
	}
	var ranked []string
	for _, id := range bm25CommentTextOrder(t, ctx, w.database, "lantern keeper", strong, medium, weak) {
		ranked = append(ranked, "comment "+id)
	}
	narrow := bm25ReadAnswerOf(t, ctx, w.database, testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest), searchkit.SearchBM25NarrowForTest, parameters)
	for _, row := range []struct {
		name       string
		depths     searchkit.SearchBM25DepthsForTest
		fromAuthor bool
	}{
		{"production's depths", searchkit.SearchBM25ProductionDepthsForTest, true},
		{"as many matches as the cutoff", withCutoff(searchkit.SearchBM25ProductionDepthsForTest, 3), true},
		{"one match past the cutoff", withCutoff(searchkit.SearchBM25ProductionDepthsForTest, 2), false},
	} {
		read := authorReadAt(parameters, row.depths)
		plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchkit.SearchBM25AuthorForTest, parameters)
		requireAuthorBody(t, row.name, plan, "comment", row.fromAuthor)
		got := bm25ReadAnswerOf(t, ctx, w.database, read, searchkit.SearchBM25AuthorForTest, parameters)
		requireSameCandidates(t, row.name, got, narrow)
		if body := bm25BodyList(got); !slices.Equal(body, ranked) {
			t.Errorf("%s: the body list is %v, want bob's three matches by their text scores %v", row.name, body, ranked)
		}
	}
	plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest), searchkit.SearchBM25NarrowForTest, parameters)
	explaintest.RequireControlFails(t, "the narrow read of the same search", "the control",
		"a read that answered from the author's items from one that scanned the kind's index in score order",
		plan, func(tb testing.TB) { requireAuthorBody(tb, "the control", plan, "comment", true) })
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsItemsAreReadOnlyWhereTheCountSaysTheyCanAnswer(t *testing.T) {
	t.Parallel()
	comments, _ := search.ParseSearchKindsForTest([]string{"comment"})
	for _, row := range []struct {
		name    string
		kinds   searchkit.SearchKindsForTest
		matched int64
		want    bool
	}{
		{"one kind, as many matches as the cutoff", comments, contracts.SearchKindDepth, true},
		{"one kind, one match past the cutoff", comments, contracts.SearchKindDepth + 1, false},
		{"every kind, one match past the cutoff", 0, contracts.SearchKindDepth + 1, true},
		{"every kind, as many matches as the count's cap", 0, searchkit.SearchTotalCapForTest, true},
		{"every kind, a count that ended at its cap", 0, searchkit.SearchTotalCapForTest + 1, false},
	} {
		parameters := authorSearch("lantern keeper", "bob")
		(*searchkit.SearchParametersKindsForTest(&parameters)) = row.kinds
		if got := searchkit.SearchParametersReadsAuthorItemsForTest(parameters, &row.matched); got != row.want {
			t.Errorf("%s: %d matches read the author's items: %t, want %t", row.name, row.matched, got, row.want)
		}
	}
	if searchkit.SearchParametersReadsAuthorItemsForTest(authorSearch("lantern keeper", "bob"), nil) {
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
	comments, _ := search.ParseSearchKindsForTest([]string{"comment"})
	for _, author := range []string{"", "alice", "bob", "nobody"} {
		for _, text := range []string{"lantern keeper", "lantern", conditionPhrase, "keeper -lit", "the -ferry", "the"} {
			for _, kinds := range []searchkit.SearchKindsForTest{0, comments} {
				for _, cutoff := range []int{contracts.SearchKindDepth, 2} {
					parameters := authorSearch(text, author)
					(*searchkit.SearchParametersKindsForTest(&parameters)) = kinds
					got := bm25ReadAnswerOf(t, ctx, w.database, authorReadAt(parameters, withCutoff(searchkit.SearchBM25ProductionDepthsForTest, cutoff)), searchkit.SearchBM25AuthorForTest, parameters)
					want := bm25ReadAnswerOf(t, ctx, w.database, testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest), searchkit.SearchBM25NarrowForTest, parameters)
					if text == "lantern keeper" && author == "bob" && len(searchkit.SearchBM25ReadIdsForTest(&want)) == 0 {
						t.Fatal("the narrow read finds nothing of bob's, so this test compares nothing")
					}
					requireSameCandidates(t, "the author read of "+text+" by "+author, got, want)
				}
			}
		}
	}
}

func bm25ScoredRows(t *testing.T, ctx context.Context, database *store.Store, read string, path searchkit.SearchBM25PathForTest, parameters searchkit.SearchParametersForTest) []string {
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
	engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, (*searchkit.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatalf("read %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	if _, err := tx.Exec(ctx, searchkit.SearchBM25ReadPlanSettingsForTest); err != nil {
		t.Fatal(err)
	}
	_, names := searchkit.SearchParametersBm25ReadForTest(parameters, path)
	scored := strings.Replace(read, columns, "select concat_ws(' ', list, kind, id, first, second)\n", 1)
	rows, err := tx.Query(ctx, scored, searchkit.SearchBM25ReadArgumentsForTest(parameters, engine, names)...)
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
	(*searchkit.SearchParametersTextForTest(&parameters)), (*searchkit.SearchParametersAuthorForTest(&parameters)) = "lantern keeper", "alice"
	(*searchkit.SearchParametersKindsForTest(&parameters)), _ = search.ParseSearchKindsForTest([]string{"comment"})
	everything := parameters
	(*searchkit.SearchParametersViewerForTest(&everything)) = apitest.EveryProjectViewer
	if path := testserver.SearchPathOf(t, f.Database, everything); path != searchkit.SearchBM25NarrowForTest {
		t.Fatalf("a reader of every project reads alice's %d matches on path %s, want narrow, or her hidden matches cross no cutoff", contracts.SearchKindDepth+3, path)
	}
	counted := presentCountedRead(t, ctx, f.Database, parameters)
	if searchkit.SearchBM25ReadPathForTest(&counted) != searchkit.SearchBM25AuthorForTest.String() || (*searchkit.SearchBM25ReadMatchedForTest(&counted)) == nil || *(*searchkit.SearchBM25ReadMatchedForTest(&counted)) != 2 {
		t.Errorf("bob's search by alice reads on path %s and counts %v, want path author and the two comments he may read", searchkit.SearchBM25ReadPathForTest(&counted), (*searchkit.SearchBM25ReadMatchedForTest(&counted)))
	}
	read := authorReadAt(parameters, searchkit.SearchBM25ProductionDepthsForTest)
	plan := testserver.ExplainBM25Read(t, ctx, f.Database, "explain (analyze, format json) ", read, searchkit.SearchBM25AuthorForTest, parameters)
	requireAuthorBody(t, "bob's read past alice's hidden matches", plan, "comment", true)
	requireOpenNotVault(t, "bob's read", bm25BodyList(counted), open, vault)

	scanned := bm25ScoredRows(t, ctx, f.Database, testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest), searchkit.SearchBM25NarrowForTest, parameters)
	for _, row := range []struct {
		name   string
		cutoff int
	}{{"answered from alice's rows", contracts.SearchKindDepth}, {"answered by the ordered scan", 1}} {
		got := bm25ScoredRows(t, ctx, f.Database, authorReadAt(parameters, withCutoff(searchkit.SearchBM25ProductionDepthsForTest, row.cutoff)), searchkit.SearchBM25AuthorForTest, parameters)
		if !slices.Equal(got, scanned) {
			t.Errorf("bob's read %s is %v, want the narrow read's rows, order and scores %v", row.name, got, scanned)
		}
	}

	without := bm25ReadWithoutOwnerFilter(t, read)
	controlPlan := testserver.ExplainBM25Read(t, ctx, f.Database, "explain (analyze, format json) ", without, searchkit.SearchBM25AuthorForTest, parameters)
	explaintest.RequireControlFails(t, "bob's read past alice's hidden matches without its owner filter", "the control",
		"a read that hidden matches leave on the author's rows from one that they move to the ordered scan",
		controlPlan, func(tb testing.TB) { requireAuthorBody(tb, "the control", controlPlan, "comment", true) })
}

func indexesOfAuthors(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select c.relname from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = 'search_items'::regclass and pg_get_indexdef(i.indexrelid) like '%author%' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(names, store.SearchAuthorIndex) {
		t.Fatalf("the indexes of search_items that hold the author are %v, want %s among them", names, store.SearchAuthorIndex)
	}
	return names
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
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Author: "bob", Limit: searchkit.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	if counted := presentCountedRead(t, ctx, database, parameters); (*searchkit.SearchBM25ReadMatchedForTest(&counted)) == nil || *(*searchkit.SearchBM25ReadMatchedForTest(&counted)) != theirs {
		t.Fatalf("the count of bob's matches is %v, want %d", (*searchkit.SearchBM25ReadMatchedForTest(&counted)), theirs)
	}
	engine, err := searchkit.ReadSearchEngineForTest(ctx, database.Pool, (*searchkit.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatal(err)
	}
	explain := func() json.RawMessage {
		settings, _ := searchkit.SearchParametersCountScanForTest(parameters)
		return explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, searchkit.SearchParametersBm25CountForTest(parameters), settings, searchkit.SearchBM25CountArgumentsForTest(parameters, engine)...)
	}
	requireCountReads(t, "the count of bob's matches", explain(), theirs)

	for _, index := range indexesOfAuthors(t, database) {
		dropSearchIndex(t, database, index)
	}
	control := explain()
	explaintest.RequireControlFails(t, "the count without an index that holds the author", "the control",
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
	(*searchkit.SearchParametersMissingIndexesForTest(&parameters)) = authorIndexMissing(t)
	if path := testserver.SearchPathOf(t, w.database, parameters); path != searchkit.SearchBM25NarrowForTest {
		t.Errorf("without %s the search reads on path %s, want narrow", store.SearchAuthorIndex, path)
	}
	if settings, reset := searchkit.SearchParametersCountScanForTest(parameters); len(settings) != 0 || len(reset) != 0 {
		t.Errorf("without %s the count runs under %v, want no setting", store.SearchAuthorIndex, settings)
	}
}

func authorHoldsMostItems(author string) string {
	return `select pg_restore_attribute_stats('schemaname', 'public', 'relname', ` + store.QuoteLiteral(store.SearchAuthorIndex) + `, 'attname', 'expr', 'inherited', false,
		'version', current_setting('server_version_num')::integer, 'null_frac', 0::real, 'avg_width', 8, 'n_distinct', 2::real,
		'most_common_vals', ` + store.QuoteLiteral("{"+author+"}") + `, 'most_common_freqs', '{0.9}'::real[], 'correlation', 1::real)`
}

func requireAuthorBitmap(tb testing.TB, name string, plan json.RawMessage) {
	tb.Helper()
	var bitmaps, scans int
	for _, node := range explaintest.Nodes(tb, plan) {
		if node.Index != store.SearchAuthorIndex {
			continue
		}
		if node.Type == "Bitmap Index Scan" {
			bitmaps++
		} else {
			scans++
		}
	}
	if bitmaps == 0 || scans > 0 {
		tb.Errorf("%s reads %s by %d bitmaps and %d plain scans, want a bitmap and no plain scan:\n%s", name, store.SearchAuthorIndex, bitmaps, scans, explaintest.Outline(tb, plan))
	}
}

func requireAuthorBitmapUnlikeControl(t *testing.T, name string, database *store.Store, settings []string, statement string, controlSettings []string, control string, arguments ...any) {
	t.Helper()
	ctx := context.Background()
	explain := func(settings []string, statement string) json.RawMessage {
		return explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement, append([]string{authorHoldsMostItems("bob")}, settings...), arguments...)
	}
	requireAuthorBitmap(t, name, explain(settings, statement))
	plan := explain(controlSettings, control)
	explaintest.RequireControlFails(t, name+" without what keeps it to bitmaps", "the control",
		"a plan that meets the author's index with the words' from one that reads all of the author's items",
		plan, func(tb testing.TB) { requireAuthorBitmap(tb, "the control", plan) })
}

func TestAnAuthorsCountInEveryFormAsksForTheAuthorAlone(t *testing.T) {
	t.Parallel()
	const asked = "s.author->>'id' = $"
	cut := time.Now()
	for set := range searchkit.SearchKindsForTest(len((*searchkit.SearchStatementsByKindsForTest))) {
		for _, projects := range [][]string{nil, {"HARBOUR", "PILOT"}} {
			for _, until := range []*time.Time{nil, &cut} {
				parameters := authorSearch("lantern keeper", "bob")
				(*searchkit.SearchParametersKindsForTest(&parameters)) = set
				(*searchkit.SearchParametersProjectsForTest(&parameters)) = projects
				(*searchkit.SearchParametersUntilForTest(&parameters)) = until
				count := searchkit.SearchParametersBm25CountForTest(parameters)
				filters, alone := strings.Count(count, asked), strings.Count(count, searchkit.SearchNobodysItemForTest)
				if filters == 0 || alone != filters {
					t.Errorf("set %d of kinds, projects %v, until a time %t: %d of the count's %d author filters ask for the author alone, want all of at least one; the others also pass a search with no author, so no index by author serves them",
						set, projects, until != nil, alone, filters)
				}
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestNoSearchOfACommonWordScansAllOfAnAuthorsItems(t *testing.T) {
	t.Parallel()
	database := newCountWorld(t)
	ctx := context.Background()
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Author: "bob", Limit: searchkit.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	engine, err := searchkit.ReadSearchEngineForTest(ctx, database.Pool, (*searchkit.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatal(err)
	}
	settings, _ := searchkit.SearchParametersCountScanForTest(parameters)
	count := searchkit.SearchParametersBm25CountForTest(parameters)
	requireAuthorBitmapUnlikeControl(t, "the count", database, settings, count, settings, strings.ReplaceAll(count, searchkit.SearchNobodysItemForTest, ""),
		searchkit.SearchBM25CountArgumentsForTest(parameters, engine)...)

	var source string
	var configured []string
	if err := database.Pool.QueryRow(ctx, `select prosrc, proconfig from pg_proc where oid = 'public.search_author_words(text, text, tsquery)'::regprocedure`).Scan(&source, &configured); err != nil {
		t.Fatal(err)
	}
	returned := regexp.MustCompile(`(?s)return query (.*?);`).FindStringSubmatch(source)
	if returned == nil {
		t.Fatalf("search_author_words returns no query:\n%s", source)
	}
	statement := returned[1]
	for at, parameter := range []string{"searched_author", "searched_kind", "words"} {
		name := regexp.MustCompile(`\b` + parameter + `\b`)
		if !name.MatchString(statement) {
			t.Fatalf("search_author_words does not read its parameter %s:\n%s", parameter, statement)
		}
		statement = name.ReplaceAllLiteralString(statement, []string{"$1::text", "$2::text", "$3::text::tsquery"}[at])
	}
	settings = nil
	for _, setting := range configured {
		name, value, _ := strings.Cut(setting, "=")
		settings = append(settings, "set local "+name+" = "+store.QuoteLiteral(value))
	}
	settings = append(settings, "set local random_page_cost = 1")
	requireAuthorBitmapUnlikeControl(t, "search_author_words", database, settings, statement, append(slices.Clone(settings), "set local enable_indexscan = on"), statement,
		"bob", "issue", "'orreri'")
}

// The count by an author runs under settings of its own and ends with those that the search's
// transaction began with, for the ranked read and for the built-in one, which begins with others.
//
// If this test fails because it is brittle, delete it.
func TestAnAuthorsCountPutsTheReadsSettingsBack(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "AUTHBACK", "Harbour survey", "Readings of the old pump house.")
	apitest.SearchComment(t, w.handler, w.issue, "bob", conditionMatch(1))
	apitest.DrainSearchItems(t, context.Background(), w.database)
	for _, tt := range []struct {
		name    string
		builtin bool
		moves   []string
	}{
		{"ranked", false, []string{"enable_bitmapscan", "enable_seqscan", "enable_sort", "work_mem"}},
		{"built-in", true, []string{"work_mem"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			parameters := authorSearch("lantern keeper", "bob")
			(*searchkit.SearchParametersBuiltinForTest(&parameters)) = tt.builtin
			ctx := t.Context()
			tx, err := api.ServerBeginKeywordReadForTest(w.served, ctx, parameters, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			read := func() map[string]string {
				t.Helper()
				var settings map[string]string
				if err := tx.QueryRow(ctx, `select jsonb_object_agg(name, setting) from pg_settings where name <> 'statement_timeout'`).Scan(&settings); err != nil {
					t.Fatal(err)
				}
				return settings
			}
			changed := func(before, after map[string]string) []string {
				var names []string
				for name, value := range before {
					if after[name] != value {
						names = append(names, name)
					}
				}
				slices.Sort(names)
				return names
			}
			before := read()
			engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, (*searchkit.SearchParametersTextForTest(&parameters)))
			if err != nil {
				t.Fatal(err)
			}
			matched, err := searchkit.CountAuthorFirstForTest(ctx, tx, parameters, engine, time.Now().Add(time.Minute))
			if err != nil || matched == nil || *matched != 1 {
				t.Fatalf("the count of bob's matches is %v, %v; want his one comment", matched, err)
			}
			if left := changed(before, read()); len(left) > 0 {
				t.Errorf("after the count the read runs with other values of %v than before it", left)
			}
			settings, _ := searchkit.SearchParametersCountScanForTest(parameters)
			for _, setting := range settings {
				if _, err := tx.Exec(ctx, setting); err != nil {
					t.Fatalf("%s: %v", setting, err)
				}
			}
			for _, name := range tt.moves {
				if !slices.Contains(changed(before, read()), name) {
					t.Errorf("the count's settings leave %s as the read has it, so this test cannot see them kept", name)
				}
			}
			if mode := read()["plan_cache_mode"]; mode != "force_custom_plan" {
				t.Errorf("the count runs with plan_cache_mode %s, want force_custom_plan: a generic plan does not know the author", mode)
			}
		})
	}
}
