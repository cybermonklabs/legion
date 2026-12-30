package api

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func authorSearch(text, author string) searchParameters {
	parameters := conditionSearch(text)
	parameters.author = author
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

func authorReadAt(parameters searchParameters, depths searchBM25Depths) string {
	read, _ := searchBM25ReadSQL(searchOneProject, searchSince, parameters.kinds.candidateKinds(), 0, searchBM25Author, depths)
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
		case node.Type == "Index Scan" && node.Index == searchBM25KindIndex(kind) && strings.Contains(node.OrderBy, "<@>"):
			scanned += node.Loops
		}
	}
	if (answered > 0) != fromAuthor || (scanned > 0) == fromAuthor {
		tb.Errorf("%s: the author's rows of %s answered %v times and the ordered scan of %s ran %v times; want the author's rows to answer: %t, and the scan otherwise:\n%s",
			name, kind, answered, searchBM25KindIndex(kind), scanned, fromAuthor, explaintest.Outline(tb, plan))
	}
}

func requireSameCandidates(t *testing.T, name string, got, want searchBM25Read) {
	t.Helper()
	if !slices.Equal(got.lists, want.lists) || !slices.Equal(got.kinds, want.kinds) || !slices.Equal(got.ids, want.ids) {
		t.Errorf("%s answers %v %v %v, want the narrow read's %v %v %v", name, got.lists, got.kinds, got.ids, want.lists, want.kinds, want.ids)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsMatchesAreReadFromTheAuthorsItemsUpToTheCutoff(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "AUTHFEW", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	medium := searchComment(t, w.handler, w.issue, "bob", conditionMatch(3))
	weak := searchComment(t, w.handler, w.issue, "bob", conditionMatch(1))
	strong := searchComment(t, w.handler, w.issue, "bob", conditionMatch(5))
	searchComment(t, w.handler, w.issue, "bob", "The pump house is dry.")
	writeConditionDecoys(t, w, 20)
	drainSearchItems(t, ctx, w.database)
	parameters := authorSearch("lantern keeper", "bob")
	if path := searchPathOf(t, w.database, parameters); path != searchBM25Author {
		t.Fatalf("a search by an author reads on path %s, want author", path)
	}
	var ranked []string
	for _, id := range bm25CommentTextOrder(t, ctx, w.database, "lantern keeper", strong, medium, weak) {
		ranked = append(ranked, "comment "+id)
	}
	narrow := bm25ReadAnswerOf(t, ctx, w.database, bm25ReadOn(parameters, searchBM25Narrow), searchBM25Narrow, parameters)
	for _, row := range []struct {
		name       string
		depths     searchBM25Depths
		fromAuthor bool
	}{
		{"production's depths", searchBM25ProductionDepths, true},
		{"as many matches as the cutoff", searchBM25ProductionDepths.withCutoff(3), true},
		{"one match past the cutoff", searchBM25ProductionDepths.withCutoff(2), false},
	} {
		read := authorReadAt(parameters, row.depths)
		plan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchBM25Author, parameters)
		requireAuthorBody(t, row.name, plan, "comment", row.fromAuthor)
		got := bm25ReadAnswerOf(t, ctx, w.database, read, searchBM25Author, parameters)
		requireSameCandidates(t, row.name, got, narrow)
		if body := bm25BodyList(got); !slices.Equal(body, ranked) {
			t.Errorf("%s: the body list is %v, want bob's three matches by their text scores %v", row.name, body, ranked)
		}
	}
	plan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", bm25ReadOn(parameters, searchBM25Narrow), searchBM25Narrow, parameters)
	explaintest.RequireControlFails(t, "the narrow read of the same search", "the control",
		"a read that answered from the author's items from one that scanned the kind's index in score order",
		plan, func(tb testing.TB) { requireAuthorBody(tb, "the control", plan, "comment", true) })
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsItemsAreReadOnlyWhereTheCountSaysTheyCanAnswer(t *testing.T) {
	t.Parallel()
	comments, _ := parseSearchKinds([]string{"comment"})
	for _, row := range []struct {
		name    string
		kinds   searchKinds
		matched int64
		want    bool
	}{
		{"one kind, as many matches as the cutoff", comments, searchBM25ConditionCutoff, true},
		{"one kind, one match past the cutoff", comments, searchBM25ConditionCutoff + 1, false},
		{"every kind, one match past the cutoff", 0, searchBM25ConditionCutoff + 1, true},
		{"every kind, as many matches as the count's cap", 0, searchTotalCap, true},
		{"every kind, a count that ended at its cap", 0, searchTotalCap + 1, false},
	} {
		parameters := authorSearch("lantern keeper", "bob")
		parameters.kinds, parameters.matched = row.kinds, &row.matched
		if got := parameters.readsAuthorItems(); got != row.want {
			t.Errorf("%s: %d matches read the author's items: %t, want %t", row.name, row.matched, got, row.want)
		}
	}
	if uncounted := authorSearch("lantern keeper", "bob"); uncounted.readsAuthorItems() {
		t.Error("a search whose matches were not counted reads the author's items")
	}
}

// If this test fails because it is brittle, delete it.
func TestTheAuthorReadAnswersTheNarrowReadsCandidates(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "AUTHSAME", "Lantern keeper roster", "The lantern keeper's log.")
	ctx := context.Background()
	for times := range 4 {
		searchComment(t, w.handler, w.issue, "bob", conditionMatch(times+1))
		searchIssueMessage(t, w.handler, w.issue, "bob", conditionMatch(times+1))
		w.message(t, conditionMatch(times+1))
	}
	writeConditionDecoys(t, w, 10)
	comments, _ := parseSearchKinds([]string{"comment"})
	for _, author := range []string{"", "alice", "bob", "nobody"} {
		for _, text := range []string{"lantern keeper", "lantern", conditionPhrase, "keeper -lit", "the -ferry", "the"} {
			for _, kinds := range []searchKinds{0, comments} {
				for _, cutoff := range []int{searchBM25ConditionCutoff, 2} {
					parameters := authorSearch(text, author)
					parameters.kinds = kinds
					got := bm25ReadAnswerOf(t, ctx, w.database, authorReadAt(parameters, searchBM25ProductionDepths.withCutoff(cutoff)), searchBM25Author, parameters)
					want := bm25ReadAnswerOf(t, ctx, w.database, bm25ReadOn(parameters, searchBM25Narrow), searchBM25Narrow, parameters)
					if text == "lantern keeper" && author == "bob" && len(want.ids) == 0 {
						t.Fatal("the narrow read finds nothing of bob's, so this test compares nothing")
					}
					requireSameCandidates(t, "the author read of "+text+" by "+author, got, want)
				}
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsUnreadableMatchIsNeitherAnsweredNorCounted(t *testing.T) {
	t.Parallel()
	f, open, vault, parameters := seedUnreadableConditionMatches(t)
	ctx := context.Background()
	parameters.text, parameters.author = "lantern keeper", "alice"
	read := authorReadAt(parameters, searchBM25ProductionDepths.withCutoff(2))
	plan := explainBM25Read(t, ctx, f.database, "explain (analyze, format json) ", read, searchBM25Author, parameters)
	requireAuthorBody(t, "bob's read at a cutoff of 2", plan, "comment", true)
	requireOpenNotVault(t, "bob's read", bm25BodyList(bm25ReadAnswerOf(t, ctx, f.database, read, searchBM25Author, parameters)), open, vault)
	counted := presentCountedRead(t, ctx, f.database, parameters)
	if counted.path != searchBM25Author.String() || counted.matched == nil || *counted.matched != 2 {
		t.Errorf("bob's search by alice reads on path %s and counts %v, want path author and the two comments he may read", counted.path, counted.matched)
	}

	without := bm25ReadWithoutOwnerFilter(t, read)
	controlPlan := explainBM25Read(t, ctx, f.database, "explain (analyze, format json) ", without, searchBM25Author, parameters)
	explaintest.RequireControlFails(t, "bob's read at a cutoff of 2 without its owner filter", "the control",
		"a read whose cutoff counts only the rows its reader may read from one that counts every match of the author",
		controlPlan, func(tb testing.TB) { requireAuthorBody(tb, "the control", controlPlan, "comment", true) })
}

func bm25ScoredRows(t *testing.T, ctx context.Context, database *store.Store, read string, path searchBM25Path, parameters searchParameters) []string {
	t.Helper()
	const columns = "select list, kind, id, written_at\n"
	if strings.Count(read, columns) != 1 {
		t.Fatalf("the bm25 read selects %q %d times, want once, so its scores cannot be read", columns, strings.Count(read, columns))
	}
	drainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.text, err)
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	_, names := parameters.bm25Read(path)
	scored := strings.Replace(read, columns, "select concat_ws(' ', list, kind, id, first, second)\n", 1)
	rows, err := tx.Query(ctx, scored, searchBM25ReadArguments(parameters, engine, names)...)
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
	for at := range searchBM25ConditionCutoff {
		searchComment(t, f.handler, "VAULT-1", "alice", conditionMatch(at%5+1))
	}
	drainSearchItems(t, ctx, f.database)
	parameters.text, parameters.author = "lantern keeper", "alice"
	parameters.kinds, _ = parseSearchKinds([]string{"comment"})
	everything := parameters
	everything.viewer = everyProjectViewer
	if path := searchPathOf(t, f.database, everything); path != searchBM25Narrow {
		t.Fatalf("a reader of every project reads alice's %d matches on path %s, want narrow, or her hidden matches cross no cutoff", searchBM25ConditionCutoff+3, path)
	}
	counted := presentCountedRead(t, ctx, f.database, parameters)
	if counted.path != searchBM25Author.String() || counted.matched == nil || *counted.matched != 2 {
		t.Errorf("bob's search by alice reads on path %s and counts %v, want path author and the two comments he may read", counted.path, counted.matched)
	}
	read := authorReadAt(parameters, searchBM25ProductionDepths)
	plan := explainBM25Read(t, ctx, f.database, "explain (analyze, format json) ", read, searchBM25Author, parameters)
	requireAuthorBody(t, "bob's read past alice's hidden matches", plan, "comment", true)
	requireOpenNotVault(t, "bob's read", bm25BodyList(counted), open, vault)

	scanned := bm25ScoredRows(t, ctx, f.database, bm25ReadOn(parameters, searchBM25Narrow), searchBM25Narrow, parameters)
	for _, row := range []struct {
		name   string
		cutoff int
	}{{"answered from alice's rows", searchBM25ConditionCutoff}, {"answered by the ordered scan", 1}} {
		got := bm25ScoredRows(t, ctx, f.database, authorReadAt(parameters, searchBM25ProductionDepths.withCutoff(row.cutoff)), searchBM25Author, parameters)
		if !slices.Equal(got, scanned) {
			t.Errorf("bob's read %s is %v, want the narrow read's rows, order and scores %v", row.name, got, scanned)
		}
	}

	without := bm25ReadWithoutOwnerFilter(t, read)
	controlPlan := explainBM25Read(t, ctx, f.database, "explain (analyze, format json) ", without, searchBM25Author, parameters)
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
	drainThenAnalyze(t, ctx, database, "vacuum analyze search_items")
	parameters := searchParameters{text: "orrery", author: "bob", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	if counted := presentCountedRead(t, ctx, database, parameters); counted.matched == nil || *counted.matched != theirs {
		t.Fatalf("the count of bob's matches is %v, want %d", counted.matched, theirs)
	}
	engine, err := readSearchEngine(ctx, database.Pool, parameters.text)
	if err != nil {
		t.Fatal(err)
	}
	explain := func() json.RawMessage {
		settings, _ := parameters.countScan()
		return explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, parameters.bm25Count(), settings, searchBM25CountArguments(parameters, engine)...)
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
		searchComment(t, w.handler, w.issue, "bob", conditionMatch(times+1))
	}
	writeConditionDecoys(t, w, 5)
	query := url.Values{"q": {"lantern keeper"}, "author": {"bob"}, "keywords_only": {"true"}}.Encode()
	with := searchResponseOn(t, w.handler, "/api/v1/search", query)
	if with.Total != 3 || len(with.Results) != 3 {
		t.Fatalf("bob's search answers %d of %d, want his three comments", len(with.Results), with.Total)
	}
	dropSearchIndex(t, w.database, store.SearchAuthorIndex)
	w.served.searchReadSettled.Store(nil)
	without := searchResponseOn(t, w.handler, "/api/v1/search", query)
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
	parameters.missingIndexes = authorIndexMissing(t)
	if path := searchPathOf(t, w.database, parameters); path != searchBM25Narrow {
		t.Errorf("without %s the search reads on path %s, want narrow", store.SearchAuthorIndex, path)
	}
	if settings, reset := parameters.countScan(); len(settings) != 0 || reset != "" {
		t.Errorf("without %s the count runs under %v, want no setting", store.SearchAuthorIndex, settings)
	}
}
