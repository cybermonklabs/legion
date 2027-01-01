//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const conditionWordsQuery = `'lantern' & 'keeper'`

func conditionWordsDefinition(tb testing.TB, ctx context.Context, database *store.Store) (source string, settings []string) {
	tb.Helper()
	if err := database.Pool.QueryRow(ctx, `select p.prosrc, coalesce(p.proconfig, '{}')
		  from pg_catalog.pg_proc p
		 where p.proname = $1 and p.pronamespace = 'public'::regnamespace`, searchkit.SearchConditionWordsFunctionForTest).Scan(&source, &settings); err != nil {
		tb.Fatalf("read the definition of the words function %s: %v", searchkit.SearchConditionWordsFunctionForTest, err)
	}
	return source, settings
}

var conditionWordsStatement = regexp.MustCompile(`(?s)for kind, item in (select .*? from public\.search_items s .*?) loop`)

func conditionWordsPlan(tb testing.TB, ctx context.Context, database *store.Store, most int, own, generic bool) json.RawMessage {
	tb.Helper()
	source, settings := conditionWordsDefinition(tb, ctx, database)
	found := conditionWordsStatement.FindStringSubmatch(source)
	if found == nil {
		tb.Fatalf("the words function's source holds no loop over search_items:\n%s", source)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		tb.Fatalf("begin the words statement's plan transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, searchkit.SearchBM25ReadPlanSettingsForTest); err != nil {
		tb.Fatalf("%s: %v", searchkit.SearchBM25ReadPlanSettingsForTest, err)
	}
	if own {
		for _, setting := range settings {
			name, value, _ := strings.Cut(setting, "=")
			if _, err := tx.Exec(ctx, `select pg_catalog.set_config($1, $2, true)`, name, value); err != nil {
				tb.Fatalf("set the words function's %s: %v", setting, err)
			}
		}
	}
	explain, words, count := "explain (format json) ", store.QuoteLiteral(conditionWordsQuery)+"::pg_catalog.tsquery", fmt.Sprint(most)
	if generic {
		explain, words, count = "explain (generic_plan, format json) ", "$1::pg_catalog.tsquery", "$2::integer"
	}
	statement := strings.NewReplacer(" @@ condition", " @@ "+words, " limit most", " limit "+count).Replace(found[1])
	if strings.Contains(statement, "condition") || strings.Contains(statement, "most") {
		tb.Fatalf("the words function's statement still names condition or most: %s", statement)
	}
	results, err := store.ConnForTest(tx).PgConn().Exec(ctx, explain+statement).ReadAll()
	if err != nil || len(results) != 1 || len(results[0].Rows) != 1 {
		tb.Fatalf("explain the words function's statement %q: %v", statement, err)
	}
	return explaintest.OnePlan(tb, results[0].Rows[0][0])
}

func requireWordsThroughGIN(tb testing.TB, name string, plan json.RawMessage) {
	tb.Helper()
	var heap int
	var other []string
	for _, node := range explaintest.Nodes(tb, plan) {
		switch {
		case node.Type == "Bitmap Index Scan" && node.Index != apitest.SearchItemsSearchIndex:
			other = append(other, node.String())
		case node.Type == "Bitmap Heap Scan" && node.Relation == "search_items":
			heap++
		case node.Relation == "search_items":
			other = append(other, node.String())
		}
	}
	if heap != 1 || len(other) > 0 {
		tb.Errorf("%s reads search_items by %d bitmap heap scans through %s and by %v, want one such scan and no other read:\n%s",
			name, heap, apitest.SearchItemsSearchIndex, other, explaintest.Outline(tb, plan))
	}
}

func requireConditionFirstByCtid(tb testing.TB, name string, plan json.RawMessage, kinds searchkit.SearchKindsForTest) {
	tb.Helper()
	runs := bm25ConditionRuns(tb, plan)
	for index, kind := range searchkit.SearchIndexedKindsForTest {
		if kinds&(1<<index) != 0 {
			continue
		}
		if run := runs[kind]; !run.cte || run.tidScans != 1 || len(run.other) > 0 {
			tb.Errorf("%s reads %s's condition-first rows (CTE held %v) by %d reads by ctid and by %v, "+
				"want one read by ctid and no other read:\n%s", name, kind, run.cte, run.tidScans, run.other,
				explaintest.Outline(tb, plan))
		}
	}
}

func requireWordsReadByTheFunction(tb testing.TB, name string, plan json.RawMessage) {
	tb.Helper()
	nodes := explaintest.Nodes(tb, plan)
	held := false
	var calls int
	var reads []string
	for at, node := range nodes {
		if node.SubplanName != "CTE "+searchkit.SearchBM25ConditionCandidatesNameForTest {
			continue
		}
		held = true
		for _, below := range explaintest.Subtree(nodes, at) {
			switch read := nodes[below]; {
			case read.Type == "Function Scan" && read.FunctionName == searchkit.SearchConditionWordsFunctionForTest:
				calls++
			case read.Relation == "search_items":
				reads = append(reads, read.String())
			}
		}
	}
	if !held || calls != 1 || len(reads) > 0 {
		tb.Errorf("%s reads the condition's candidates (CTE held %v) by %d scans of %s and by %v, want one such scan "+
			"and no read of search_items:\n%s", name, held, calls, searchkit.SearchConditionWordsFunctionForTest, reads, explaintest.Outline(tb, plan))
	}
}

// If this test fails because it is brittle, delete it.
func TestTheConditionWordsAreReadThroughTheGINIndexHoweverManyRowsHoldThem(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDWORDS", 3)
	ctx := context.Background()
	writeLanternComments(t, ctx, w, 5000)
	comments, _ := search.ParseSearchKindsForTest([]string{"comment"})
	every, ofComments := conditionSearch(conditionPhrase), conditionSearch(conditionPhrase)
	(*searchkit.SearchParametersKindsForTest(&ofComments)) = comments
	for _, parameters := range []searchkit.SearchParametersForTest{every, ofComments} {
		name := fmt.Sprintf("the read of kinds %v", searchkit.SearchKindsRankedForTest((*searchkit.SearchParametersKindsForTest(&parameters))))
		plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (format json) ", testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest), searchkit.SearchBM25NarrowForTest, parameters)
		requireWordsReadByTheFunction(t, name, plan)
		requireConditionFirstByCtid(t, name, plan, searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters))))
	}
	most := (*searchkit.SearchBM25DepthsCandidatesForTest(&searchkit.SearchBM25ProductionDepthsForTest)) + 1
	requireWordsThroughGIN(t, "the words function's statement", conditionWordsPlan(t, ctx, w.database, most, true, false))
	requireWordsThroughGIN(t, "the words function's generic statement", conditionWordsPlan(t, ctx, w.database, most, true, true))
	control := conditionWordsPlan(t, ctx, w.database, most, false, false)
	explaintest.RequireControlFails(t, "the words function's statement under the read's settings alone", "the control",
		"a words scan through the GIN index from one through no index", control,
		func(tb testing.TB) { requireWordsThroughGIN(tb, "the control", control) })
}

func TestTheWordsFunctionsSettingsHoldForItsStatementAlone(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDSET", 3)
	ctx := context.Background()
	apitest.DrainSearchItems(t, ctx, w.database)
	after := func(tb testing.TB, extra string) (workMem, bitmaps, seqscans string) {
		tb.Helper()
		tx, err := w.database.Pool.Begin(ctx)
		if err != nil {
			tb.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		for _, setting := range []string{searchkit.SearchBM25ReadPlanSettingsForTest, extra} {
			if setting == "" {
				continue
			}
			if _, err := tx.Exec(ctx, setting); err != nil {
				tb.Fatalf("%s: %v", setting, err)
			}
		}
		var rows int
		if err := tx.QueryRow(ctx, `select count(*) from public.`+searchkit.SearchConditionWordsFunctionForTest+`($1::pg_catalog.tsquery, 100, `+searchkit.SearchConditionWordsBudgetLiteralForTest+`)`,
			conditionWordsQuery).Scan(&rows); err != nil || rows == 0 {
			tb.Fatalf("read the words of %s: %d rows, %v", conditionWordsQuery, rows, err)
		}
		if err := tx.QueryRow(ctx, `select current_setting('work_mem'), current_setting('enable_bitmapscan'), current_setting('enable_seqscan')`).Scan(&workMem, &bitmaps, &seqscans); err != nil {
			tb.Fatalf("read the settings after the words: %v", err)
		}
		return workMem, bitmaps, seqscans
	}
	var server string
	if err := w.database.Pool.QueryRow(ctx, `select current_setting('work_mem')`).Scan(&server); err != nil {
		t.Fatalf("read the server's work_mem: %v", err)
	}
	check := func(tb testing.TB, name, workMem, bitmaps, seqscans string) {
		tb.Helper()
		if workMem != server || bitmaps != "off" || seqscans != "off" {
			tb.Errorf("%s runs at work_mem %s, enable_bitmapscan %s and enable_seqscan %s after the words, want %s, off and off",
				name, workMem, bitmaps, seqscans, server)
		}
	}
	workMem, bitmaps, seqscans := after(t, "")
	check(t, "the read", workMem, bitmaps, seqscans)
	leakedMem, leakedBitmaps, leakedSeqscans := after(t, "set local work_mem = '16MB'")
	explaintest.RequireControlFails(t, "the read with work_mem set for its transaction", "the control",
		"settings that hold for the words statement alone from ones that hold for the transaction", nil,
		func(tb testing.TB) { check(tb, "the control", leakedMem, leakedBitmaps, leakedSeqscans) })
}

func writeLanternComments(t *testing.T, ctx context.Context, w *searchAtCutWorld, n int) {
	t.Helper()
	if _, err := w.database.Pool.Exec(ctx, `insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', 'the keeper ' || n || ' lit a lantern ' || md5(n::text)
		  from generate_series(1, $2::integer) n`, w.issue, n); err != nil {
		t.Fatalf("write %d comments that hold both words apart: %v", n, err)
	}
	apitest.DrainThenAnalyze(t, ctx, w.database, "analyze search_items")
}

// If this test fails because it is brittle, delete it.
func TestAWordsCountPastItsBudgetReadsTheOrderedScans(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDBUDGET", 3)
	ctx := context.Background()
	const comments = 600
	writeLanternComments(t, ctx, w, comments)
	count := func(budget string) (rows, kinds int) {
		t.Helper()
		if err := w.database.Pool.QueryRow(ctx, `select count(*), count(w.kind) from public.`+searchkit.SearchConditionWordsFunctionForTest+
			`($1::pg_catalog.tsquery, 100001, `+budget+`) w`, conditionWordsQuery).Scan(&rows, &kinds); err != nil {
			t.Fatalf("count the words at a budget of %s: %v", budget, err)
		}
		return rows, kinds
	}
	if rows, kinds := count(`'0 milliseconds'::interval`); rows != 257 || kinds != 256 {
		t.Errorf("the count at a budget of 0 ms answers %d rows, %d with a kind, want 257 and 256", rows, kinds)
	}
	if rows, kinds := count(`'1 hour'::interval`); rows != kinds || rows < comments {
		t.Errorf("the count at a budget of an hour answers %d rows, %d with a kind, want every candidate, each with its kind", rows, kinds)
	}
	parameters := conditionSearch(conditionPhrase)
	kinds := searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters)))
	read := testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest)
	spent := strings.Replace(read, searchkit.SearchConditionWordsBudgetLiteralForTest, `'0 milliseconds'::interval`, 1)
	if spent == read {
		t.Fatalf("the read holds no budget %s to plant", searchkit.SearchConditionWordsBudgetLiteralForTest)
	}
	requireTheOrderedScansAnswer(t, "the read past its budget", ctx, w.database, spent, bm25ReadWithoutConditionFirst(t, kinds, searchkit.SearchBM25ProductionDepthsForTest), parameters)
	control := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchkit.SearchBM25NarrowForTest, parameters)
	explaintest.RequireControlFails(t, "the read at searchConditionWordsBudget", "the control",
		"a read that scanned the kinds' indexes in score order from one that answered their condition-first rows",
		control, func(tb testing.TB) { requireOrderedBody(tb, "the control", control, "comment") })
}
