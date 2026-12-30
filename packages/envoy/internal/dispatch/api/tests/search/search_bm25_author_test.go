//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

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
	var answered, scanned float64
	for _, node := range explaintest.Nodes(tb, plan) {
		switch {
		case node.SubplanName == "CTE author_"+kind:
			answered += node.Loops
		case node.Type == "Index Scan" && node.Index == core.SearchBM25KindIndexForTest(kind) && strings.Contains(node.OrderBy, "<@>"):
			scanned += node.Loops
		}
	}
	if (answered > 0) != fromAuthor || (scanned > 0) == fromAuthor {
		tb.Errorf("%s: the author's items of %s were read %v times and the ordered scan of %s ran %v times; want the author's items to be read: %t, and the scan to run otherwise:\n%s",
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
func TestAnAuthorsBestMatchesUpToTheCutoffAreReadFromTheAuthorsItems(t *testing.T) {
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
		name   string
		depths core.SearchBM25DepthsForTest
		want   []string
	}{
		{"production's depths", core.SearchBM25ProductionDepthsForTest, ranked},
		{"as many matches as the cutoff", withCutoff(core.SearchBM25ProductionDepthsForTest, 3), ranked},
		{"one match past the cutoff", withCutoff(core.SearchBM25ProductionDepthsForTest, 2), ranked[:2]},
	} {
		read := authorReadAt(parameters, row.depths)
		plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, core.SearchBM25AuthorForTest, parameters)
		requireAuthorBody(t, row.name, plan, "comment", true)
		got := bm25ReadAnswerOf(t, ctx, w.database, read, core.SearchBM25AuthorForTest, parameters)
		if len(row.want) == len(ranked) {
			requireSameCandidates(t, row.name, got, narrow)
		}
		if body := bm25BodyList(got); !slices.Equal(body, row.want) {
			t.Errorf("%s: the body list is %v, want bob's best matches by their text scores %v", row.name, body, row.want)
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
		{"one kind, one match past the cutoff", comments, contracts.SearchKindDepth + 1, true},
		{"one kind, as many matches as the count's cap", comments, core.SearchTotalCapForTest, true},
		{"one kind, a count that ended at its cap", comments, core.SearchTotalCapForTest + 1, false},
		{"every kind, one match past the cutoff", 0, contracts.SearchKindDepth + 1, true},
		{"every kind, as many matches as the count's cap", 0, core.SearchTotalCapForTest, true},
		{"every kind, a count that ended at its cap", 0, core.SearchTotalCapForTest + 1, false},
	} {
		parameters := authorSearch("lantern keeper", "bob")
		(*core.SearchParametersKindsForTest(&parameters)) = row.kinds
		if got := core.SearchParametersReadsAuthorItemsForTest(parameters, &row.matched); got != row.want {
			t.Errorf("%s: %d matches read the author's items: %t, want %t", row.name, row.matched, got, row.want)
		}
	}
	if core.SearchParametersReadsAuthorItemsForTest(authorSearch("lantern keeper", "bob"), nil) {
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
	for _, author := range []string{"alice", "bob", "nobody"} {
		for _, text := range []string{"lantern keeper", "lantern", conditionPhrase, "keeper -lit", "the -ferry", "the"} {
			for _, kinds := range []core.SearchKindsForTest{0, comments} {
				parameters := authorSearch(text, author)
				(*core.SearchParametersKindsForTest(&parameters)) = kinds
				got := bm25ReadAnswerOf(t, ctx, w.database, authorReadAt(parameters, core.SearchBM25ProductionDepthsForTest), core.SearchBM25AuthorForTest, parameters)
				want := bm25ReadAnswerOf(t, ctx, w.database, testserver.Bm25ReadOn(parameters, core.SearchBM25NarrowForTest), core.SearchBM25NarrowForTest, parameters)
				if text == "lantern keeper" && author == "bob" && len(core.SearchBM25ReadIdsForTest(&want)) == 0 {
					t.Fatal("the narrow read finds nothing of bob's, so this test compares nothing")
				}
				requireSameCandidates(t, "the author read of "+text+" by "+author, got, want)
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
	writeAuthorComments(t, f.Database, "VAULT-1", "alice", core.SearchTotalCapForTest, authorCommentStart)
	apitest.DrainSearchItems(t, ctx, f.Database)
	(*core.SearchParametersTextForTest(&parameters)), (*core.SearchParametersAuthorForTest(&parameters)) = "lantern keeper", "alice"
	(*core.SearchParametersKindsForTest(&parameters)), _ = api.ParseSearchKindsForTest([]string{"comment"})
	everything := parameters
	(*core.SearchParametersViewerForTest(&everything)) = apitest.EveryProjectViewer
	if path := testserver.SearchPathOf(t, f.Database, everything); path != core.SearchBM25NarrowForTest {
		t.Fatalf("a reader of every project reads alice's %d matches on path %s, want narrow, or her hidden matches do not cross the count's cap", core.SearchTotalCapForTest+3, path)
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
	if got := bm25ScoredRows(t, ctx, f.Database, read, core.SearchBM25AuthorForTest, parameters); !slices.Equal(got, scanned) {
		t.Errorf("bob's read of alice's items is %v, want the narrow read's rows, order and scores %v", got, scanned)
	}

	without := bm25ReadWithoutOwnerFilter(t, read)
	if seen := bm25BodyList(bm25ReadAnswerOf(t, ctx, f.Database, without, core.SearchBM25AuthorForTest, parameters)); len(seen) != contracts.SearchKindDepth {
		t.Errorf("without its owner filter bob's read answers %d of alice's comments, want %d, or no filter keeps her hidden ones out", len(seen), contracts.SearchKindDepth)
	}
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

// If this test fails because it is brittle, delete it.
func TestNoSearchOfACommonWordScansAllOfAnAuthorsItems(t *testing.T) {
	t.Parallel()
	database := newCountWorld(t)
	ctx := context.Background()
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Author: "bob", Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	engine, err := core.ReadSearchEngineForTest(ctx, database.Pool, (*core.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatal(err)
	}
	settings, _ := core.SearchParametersCountScanForTest(parameters)
	count := core.SearchParametersBm25CountForTest(parameters)
	requireAuthorBitmapUnlikeControl(t, "the count", database, settings, count, settings, strings.ReplaceAll(count, core.SearchNobodysItemForTest, ""),
		core.SearchBM25CountArgumentsForTest(parameters, engine)...)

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
	requireAuthorBitmapUnlikeControl(t, "search_author_words", database, settings, statement, append(slices.Clone(settings), "set local enable_indexscan = on"), statement,
		"bob", "issue", "'orreri'")
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsCountPutsTheReadsSettingsBack(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "AUTHBACK", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	apitest.SearchComment(t, w.handler, w.issue, "bob", conditionMatch(1))
	apitest.DrainSearchItems(t, ctx, w.database)
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, core.SearchBM25ReadPlanSettingsForTest); err != nil {
		t.Fatal(err)
	}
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
	parameters := authorSearch("lantern keeper", "bob")
	engine, err := core.ReadSearchEngineForTest(ctx, tx, (*core.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatal(err)
	}
	matched, err := core.CountAuthorFirstForTest(ctx, tx, parameters, engine, time.Now().Add(core.SearchStatementBound))
	if err != nil || matched == nil || *matched != 1 {
		t.Fatalf("the count of bob's matches is %v, %v; want his one comment", matched, err)
	}
	if left := changed(before, read()); len(left) > 0 {
		t.Errorf("after the count the read runs with other values of %v than before it", left)
	}
	settings, _ := core.SearchParametersCountScanForTest(parameters)
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	for _, name := range []string{"enable_bitmapscan", "enable_seqscan", "enable_sort", "work_mem"} {
		if !slices.Contains(changed(before, read()), name) {
			t.Errorf("the count's settings leave %s as the read has it, so this test cannot see them kept", name)
		}
	}
}

var authorCommentStart = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func writeAuthorComments(t *testing.T, database *store.Store, issue, author string, count int, from time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into comments (issue_key, author, body, created_at)
		select $1, jsonb_build_object('kind', 'user', 'id', $2::text),
		       repeat('lantern ', n % 7 + 1) || repeat('ballast ', 12 - n % 7), $4::timestamptz + n * interval '1 minute'
		  from generate_series(1, $3::int) n`, issue, author, count, from); err != nil {
		t.Fatalf("write %d of %s's comments on %s: %v", count, author, issue, err)
	}
	apitest.DrainSearchItems(t, context.Background(), database)
}

func authorCommentSearch(author string) core.SearchParametersFieldsForTest {
	comments, _ := api.ParseSearchKindsForTest([]string{"comment"})
	return core.SearchParametersFieldsForTest{Text: "lantern", Author: author, Kinds: comments, Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer}
}

func bestAuthorComments(t *testing.T, database *store.Store, author, project string, since time.Time) []string {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `select s.id from search_items s
		where s.kind = 'comment' and s.author->>'id' = $1 and s.search @@ 'lantern'::tsquery and ($2 = '' or s.project_key = $2) and s.written_at >= $3
		order by bm25_text_bm25query_score(s.text, to_bm25query('lantern', `+store.QuoteLiteral(core.SearchBM25KindIndexForTest("comment"))+`)), s.written_at desc, s.id
		limit $4`, author, project, since, contracts.SearchKindDepth)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != contracts.SearchKindDepth {
		t.Fatalf("%s has %d comments on lantern in %s, want more than the cutoff's %d", author, len(ids), project, contracts.SearchKindDepth)
	}
	var best []string
	for _, id := range bm25CommentTextOrder(t, ctx, database, "lantern", ids...) {
		best = append(best, "comment "+id)
	}
	return best
}

func requireCountedRead(t *testing.T, name string, read core.SearchBM25ReadForTest, path core.SearchBM25PathForTest, matched int64) {
	t.Helper()
	counted := *core.SearchBM25ReadMatchedForTest(&read)
	if core.SearchBM25ReadPathForTest(&read) != path.String() || counted == nil || *counted != matched {
		got := int64(-1)
		if counted != nil {
			got = *counted
		}
		t.Errorf("%s reads on path %s and counts %d matches, want path %s and %d", name, core.SearchBM25ReadPathForTest(&read), got, path, matched)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsMatchesOfOneKindPastTheCutoffAreRankedByTheirText(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "AUTHRANK", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	const matches = contracts.SearchKindDepth + 30
	writeAuthorComments(t, w.database, w.issue, "bob", matches, authorCommentStart)
	writeAuthorComments(t, w.database, w.issue, "alice", matches, authorCommentStart)
	parameters := *core.NewSearchParametersForTest(authorCommentSearch("bob"))
	read := presentCountedRead(t, ctx, w.database, parameters)
	requireCountedRead(t, "bob's search", read, core.SearchBM25AuthorForTest, matches)
	if got, want := bm25BodyList(read), bestAuthorComments(t, w.database, "bob", "AUTHRANK", authorCommentStart); !slices.Equal(got, want) {
		t.Errorf("bob's search answers %v, want his best %d comments by their text %v", got, contracts.SearchKindDepth, want)
	}
	plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", testserver.Bm25ReadOn(parameters, core.SearchBM25AuthorForTest), core.SearchBM25AuthorForTest, parameters)
	requireAuthorBody(t, "bob's search", plan, "comment", true)
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsItemsAnswerOneKindUntilTheCountReachesItsCap(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "AUTHCAP", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	parameters := *core.NewSearchParametersForTest(authorCommentSearch("bob"))
	writeAuthorComments(t, w.database, w.issue, "bob", core.SearchTotalCapForTest, authorCommentStart)
	read := presentCountedRead(t, ctx, w.database, parameters)
	requireCountedRead(t, "a search with as many matches as the count's cap", read, core.SearchBM25AuthorForTest, core.SearchTotalCapForTest)
	if got, want := bm25BodyList(read), bestAuthorComments(t, w.database, "bob", "AUTHCAP", authorCommentStart); !slices.Equal(got, want) {
		t.Errorf("a search with as many matches as the count's cap answers %v, want the best %d by their text %v", got, contracts.SearchKindDepth, want)
	}
	writeAuthorComments(t, w.database, w.issue, "bob", 1, authorCommentStart)
	read = presentCountedRead(t, ctx, w.database, parameters)
	requireCountedRead(t, "a search with one match more", read, core.SearchBM25NarrowForTest, core.SearchTotalCapForTest+1)
	if got := bm25BodyList(read); len(got) != contracts.SearchKindDepth {
		t.Errorf("a search with one match more answers %d comments, want %d", len(got), contracts.SearchKindDepth)
	}
}

// If this test fails because it is brittle, delete it.
func TestAmongAnAuthorsEqualScoresTheNewestAreKeptAndThenTheLowerId(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "AUTHTIE", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	const matches = contracts.SearchKindDepth + 3
	id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", matches-n) }
	if _, err := w.database.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body, created_at)
		select ('00000000-0000-4000-8000-' || lpad(($2::int - n)::text, 12, '0'))::uuid, $1, '{"kind":"user","id":"bob"}', 'The lantern is lit.',
		       $3::timestamptz + greatest(n, 4) * interval '1 minute'
		  from generate_series(1, $2::int) n`, w.issue, matches, authorCommentStart); err != nil {
		t.Fatal(err)
	}
	var want []string
	for n := matches; n > matches-contracts.SearchKindDepth; n-- {
		want = append(want, "comment "+id(n))
	}
	read := presentCountedRead(t, ctx, w.database, *core.NewSearchParametersForTest(authorCommentSearch("bob")))
	requireCountedRead(t, "a search whose matches all score alike", read, core.SearchBM25AuthorForTest, matches)
	if got := bm25BodyList(read); !slices.Equal(got, want) {
		t.Errorf("a search whose matches all score alike answers %v, want the newest first, and of the four written at one time the lowest id %v", got, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorWithManyItemsIsRankedOverTheProjectAndTheTimeAskedAlone(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "AUTHWIDE", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	slim := apitest.CreateInteractionIssue(t, w.handler, "AUTHSLIM", "Harbour survey", "Readings of the old pump house.")
	const many, few = core.SearchTotalCapForTest + 200, contracts.SearchKindDepth + 30
	late := authorCommentStart.Add(30 * 24 * time.Hour)
	writeAuthorComments(t, w.database, w.issue, "bob", many, authorCommentStart)
	writeAuthorComments(t, w.database, w.issue, "bob", few, late)
	writeAuthorComments(t, w.database, slim.Key, "bob", few, authorCommentStart)
	writeAuthorComments(t, w.database, slim.Key, "bob", few, late.Add(24*time.Hour))
	whole := authorCommentSearch("bob")
	if path := testserver.SearchPathOf(t, w.database, *core.NewSearchParametersForTest(whole)); path != core.SearchBM25NarrowForTest {
		t.Fatalf("bob's search of everything reads on path %s, want narrow, or he has too few items for this test", path)
	}
	for _, row := range []struct {
		name, project string
		since         *time.Time
		matched       int64
	}{
		{"a narrow project", "AUTHSLIM", nil, 2 * few},
		{"a narrow time", "", &late, 2 * few},
		{"a narrow time in a wide project", "AUTHWIDE", &late, few},
		{"a narrow project and a narrow time", "AUTHSLIM", &late, few},
	} {
		fields := whole
		fields.Project, fields.Since = row.project, row.since
		read := presentCountedRead(t, ctx, w.database, *core.NewSearchParametersForTest(fields))
		requireCountedRead(t, row.name, read, core.SearchBM25AuthorForTest, row.matched)
		from := authorCommentStart
		if row.since != nil {
			from = *row.since
		}
		if got, want := bm25BodyList(read), bestAuthorComments(t, w.database, "bob", row.project, from); !slices.Equal(got, want) {
			t.Errorf("%s answers %v, want its own best %d comments of bob's %v", row.name, got, contracts.SearchKindDepth, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsItemsInAHiddenProjectAreNeitherAnsweredNorCounted(t *testing.T) {
	t.Parallel()
	f, _, _, reader := seedUnreadableConditionMatches(t)
	ctx := context.Background()
	const readable = contracts.SearchKindDepth + 30
	writeAuthorComments(t, f.Database, "OPEN-1", "ada", readable, authorCommentStart)
	fields := authorCommentSearch("ada")
	fields.Who, fields.Viewer = model.Actor{Kind: "user", ID: "bob"}, *core.SearchParametersViewerForTest(&reader)
	parameters := *core.NewSearchParametersForTest(fields)
	before := presentCountedRead(t, ctx, f.Database, parameters)
	requireCountedRead(t, "bob's search before ada writes in VAULT", before, core.SearchBM25AuthorForTest, readable)

	writeAuthorComments(t, f.Database, "VAULT-1", "ada", core.SearchTotalCapForTest, authorCommentStart.Add(24*time.Hour))
	after := presentCountedRead(t, ctx, f.Database, parameters)
	requireCountedRead(t, "bob's search after ada wrote in VAULT, which he may not read", after, core.SearchBM25AuthorForTest, readable)
	open := bm25BodyList(before)
	if got := bm25BodyList(after); !slices.Equal(got, open) {
		t.Errorf("after ada wrote in VAULT bob's search answers %v, want the same %v as before", got, open)
	}

	fields.Viewer = apitest.EveryProjectViewer
	if path := testserver.SearchPathOf(t, f.Database, *core.NewSearchParametersForTest(fields)); path != core.SearchBM25NarrowForTest {
		t.Errorf("a reader of every project reads ada's items on path %s, want narrow, or her comments in VAULT do not reach the count's cap", path)
	}
	without := bm25ReadWithoutOwnerFilter(t, authorReadAt(parameters, core.SearchBM25ProductionDepthsForTest))
	hidden := 0
	for _, comment := range bm25BodyList(bm25ReadAnswerOf(t, ctx, f.Database, without, core.SearchBM25AuthorForTest, parameters)) {
		if !slices.Contains(open, comment) {
			hidden++
		}
	}
	if hidden == 0 {
		t.Error("without its owner filter bob's read answers none of ada's comments in VAULT, so this test cannot see them kept out")
	}
}
