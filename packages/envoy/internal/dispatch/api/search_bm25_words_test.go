package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const conditionWordsQuery = `'lantern' & 'keeper'`

func conditionWordsDefinition(tb testing.TB, ctx context.Context, database *store.Store) (source string, settings []string) {
	tb.Helper()
	if err := database.Pool.QueryRow(ctx, `select p.prosrc, coalesce(p.proconfig, '{}')
		  from pg_catalog.pg_proc p
		 where p.proname = $1 and p.pronamespace = 'public'::regnamespace`, searchConditionWordsFunction).Scan(&source, &settings); err != nil {
		tb.Fatalf("read the definition of the words function %s: %v", searchConditionWordsFunction, err)
	}
	return source, settings
}

func conditionWordsPlan(tb testing.TB, ctx context.Context, database *store.Store, most int, own, generic bool) json.RawMessage {
	tb.Helper()
	_, settings := conditionWordsDefinition(tb, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		tb.Fatalf("begin the words statement's plan transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	setSearchReader(tb, ctx, tx, everyProjectViewer)
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		tb.Fatalf("%s: %v", searchBM25ReadPlanSettings, err)
	}
	if own {
		for _, setting := range settings {
			name, value, _ := strings.Cut(setting, "=")
			if _, err := tx.Exec(ctx, `select pg_catalog.set_config($1, $2, true)`, name, value); err != nil {
				tb.Fatalf("set the words function's %s: %v", setting, err)
			}
		}
	}
	var statement string
	if err := tx.QueryRow(ctx, `select public.dispatch_search_items_statement('condition_words', '', false, false)`).Scan(&statement); err != nil {
		tb.Fatal(err)
	}
	if generic {
		if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_generic_plan`); err != nil {
			tb.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `prepare condition_scan(text, tsquery, text[], text[], text, text, timestamptz, timestamptz, tid[], text[], jsonb, int) as `+statement); err != nil {
		tb.Fatal(err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `explain (format json) execute condition_scan('', `+store.QuoteLiteral(conditionWordsQuery)+`::tsquery, '{}', '{}', '', '', null, null, null, null, null, `+fmt.Sprint(most)+`)`).Scan(&raw); err != nil {
		tb.Fatalf("explain the words function's statement: %v", err)
	}
	// A prepared statement outlives its transaction, and the pool hands this connection to the next plan.
	if _, err := tx.Exec(ctx, `deallocate condition_scan`); err != nil {
		tb.Fatalf("deallocate the words function's statement: %v", err)
	}
	return explaintest.OnePlan(tb, raw)
}

func requireWordsThroughGIN(tb testing.TB, name string, plan json.RawMessage) {
	tb.Helper()
	var heap int
	var other []string
	nodes := explaintest.Nodes(tb, plan)
	for at, node := range nodes {
		if node.Relation != "search_items" {
			continue
		}
		if node.Type != "Bitmap Heap Scan" {
			other = append(other, node.String())
			continue
		}
		heap++
		for _, below := range explaintest.Subtree(nodes, at) {
			if read := nodes[below]; read.Type == "Bitmap Index Scan" && read.Subplan == node.Subplan && read.Index != searchItemsSearchIndex {
				other = append(other, read.String())
			}
		}
	}
	if heap != 1 || len(other) > 0 {
		tb.Errorf("%s reads search_items by %d bitmap heap scans through %s and by %v, want one such scan and no other read:\n%s",
			name, heap, searchItemsSearchIndex, other, explaintest.Outline(tb, plan))
	}
}

func requireConditionFirstByCtid(tb testing.TB, name string, plan json.RawMessage, kinds searchKinds) {
	tb.Helper()
	runs := bm25ConditionRuns(tb, plan)
	for index, kind := range searchIndexedKinds {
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
		if node.SubplanName != "CTE "+searchBM25ConditionCandidatesName {
			continue
		}
		held = true
		for _, below := range explaintest.Subtree(nodes, at) {
			switch read := nodes[below]; {
			case read.Type == "Function Scan" && read.FunctionName == searchConditionWordsFunction:
				calls++
			case read.Relation == "search_items":
				reads = append(reads, read.String())
			}
		}
	}
	if !held || calls != 1 || len(reads) > 0 {
		tb.Errorf("%s reads the condition's candidates (CTE held %v) by %d scans of %s and by %v, want one such scan "+
			"and no read of search_items:\n%s", name, held, calls, searchConditionWordsFunction, reads, explaintest.Outline(tb, plan))
	}
}

// If this test fails because it is brittle, delete it.
func TestTheConditionWordsAreReadThroughTheGINIndexHoweverManyRowsHoldThem(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDWORDS", 3)
	ctx := context.Background()
	writeLanternComments(t, ctx, w, 5000)
	comments, _ := parseSearchKinds([]string{"comment"})
	every, ofComments := conditionSearch(conditionPhrase), conditionSearch(conditionPhrase)
	ofComments.kinds = comments
	for _, parameters := range []searchParameters{every, ofComments} {
		name := fmt.Sprintf("the read of kinds %v", parameters.kinds.ranked())
		plan := explainBM25Read(t, ctx, w.database, "explain (format json) ", bm25ReadOn(parameters, searchBM25Narrow), searchBM25Narrow, parameters)
		requireWordsReadByTheFunction(t, name, plan)
		requireConditionFirstByCtid(t, name, plan, parameters.kinds.candidateKinds())
	}
	most := searchBM25ProductionDepths.candidates + 1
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
	drainSearchItems(t, ctx, w.database)
	after := func(tb testing.TB, extra string) (workMem, bitmaps, seqscans string) {
		tb.Helper()
		tx, err := w.database.Pool.Begin(ctx)
		if err != nil {
			tb.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		setSearchReader(tb, ctx, tx, everyProjectViewer)
		for _, setting := range []string{searchBM25ReadPlanSettings, extra} {
			if setting == "" {
				continue
			}
			if _, err := tx.Exec(ctx, setting); err != nil {
				tb.Fatalf("%s: %v", setting, err)
			}
		}
		var rows int
		if err := tx.QueryRow(ctx, `select count(*) from public.`+searchConditionWordsFunction+`($1::pg_catalog.tsquery, 100, `+searchConditionWordsBudgetLiteral+`, null::jsonb)`,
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
	drainThenAnalyze(t, ctx, w.database, "analyze search_items")
}

// If this test fails because it is brittle, delete it.
func TestAWordsCountPastItsBudgetReadsTheOrderedScans(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDBUDGET", 3)
	ctx := context.Background()
	writeLanternComments(t, ctx, w, 5000)
	count := func(budget string) (rows, kinds int) {
		t.Helper()
		tx, err := w.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		setSearchReader(t, ctx, tx, everyProjectViewer)
		if err := tx.QueryRow(ctx, `select count(*), count(w.kind) from public.`+searchConditionWordsFunction+
			`($1::pg_catalog.tsquery, 100001, `+budget+`, null::jsonb) w`, conditionWordsQuery).Scan(&rows, &kinds); err != nil {
			t.Fatalf("count the words at a budget of %s: %v", budget, err)
		}
		return rows, kinds
	}
	if rows, kinds := count(`'0 milliseconds'::interval`); rows != 257 || kinds != 256 {
		t.Errorf("the count at a budget of 0 ms answers %d rows, %d with a kind, want 257 and 256", rows, kinds)
	}
	if rows, kinds := count(`'1 hour'::interval`); rows != kinds || rows < 5000 {
		t.Errorf("the count at a budget of an hour answers %d rows, %d with a kind, want every candidate, each with its kind", rows, kinds)
	}
	parameters := conditionSearch(conditionPhrase)
	kinds := parameters.kinds.candidateKinds()
	read := bm25ReadOn(parameters, searchBM25Narrow)
	spent := strings.Replace(read, searchConditionWordsBudgetLiteral, `'0 milliseconds'::interval`, 1)
	if spent == read {
		t.Fatalf("the read holds no budget %s to plant", searchConditionWordsBudgetLiteral)
	}
	requireTheOrderedScansAnswer(t, "the read past its budget", ctx, w.database, spent, bm25ReadWithoutConditionFirst(t, kinds, searchBM25ProductionDepths), parameters)
	control := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchBM25Narrow, parameters)
	explaintest.RequireControlFails(t, "the read at searchConditionWordsBudget", "the control",
		"a read that scanned the kinds' indexes in score order from one that answered their condition-first rows",
		control, func(tb testing.TB) { requireOrderedBody(tb, "the control", control, "comment") })
}
