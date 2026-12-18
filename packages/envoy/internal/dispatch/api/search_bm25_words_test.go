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

// conditionWordsQuery is the words of conditionPhrase as the read's candidates test them, its
// phrase's words joined by AND (searchBM25ConditionWordsQuery).
const conditionWordsQuery = `'lantern' & 'keeper'`

// conditionWordsDefinition is the words function's text and settings as pg_proc holds them.
func conditionWordsDefinition(tb testing.TB, ctx context.Context, database *store.Store) (source string, settings []string) {
	tb.Helper()
	if err := database.Pool.QueryRow(ctx, `select p.prosrc, coalesce(p.proconfig, '{}')
		  from pg_catalog.pg_proc p
		 where p.proname = $1 and p.pronamespace = 'public'::regnamespace`, searchConditionWordsFunction).Scan(&source, &settings); err != nil {
		tb.Fatalf("read the definition of the words function %s: %v", searchConditionWordsFunction, err)
	}
	return source, settings
}

// conditionWordsPlan is the plan of the words function's own statement for conditionWordsQuery to
// most rows, as the function runs it: PostgreSQL never inlines a function that sets a setting, so
// it plans the function's statement on its own, under the read's settings (searchBM25ReadPlanSettings)
// and then the function's own (pg_proc.proconfig). With own false it is planned under the read's
// settings alone, as the statement would be planned in the read's text. The statement is the
// function's text from pg_proc with its two arguments written in.
func conditionWordsPlan(tb testing.TB, ctx context.Context, database *store.Store, most int, own bool) json.RawMessage {
	tb.Helper()
	source, settings := conditionWordsDefinition(tb, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		tb.Fatalf("begin the words statement's plan transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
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
	statement := strings.NewReplacer("$1", store.QuoteLiteral(conditionWordsQuery)+"::pg_catalog.tsquery", "$2", fmt.Sprint(most)).Replace(source)
	var raw []byte
	if err := tx.QueryRow(ctx, `explain (format json) `+statement).Scan(&raw); err != nil {
		tb.Fatalf("explain the words function's statement %q: %v", statement, err)
	}
	return explaintest.OnePlan(tb, raw)
}

// requireWordsThroughGIN holds plan, a plan of the words statement, to reading search_items by one
// bitmap heap scan whose bitmap index scans read searchItemsSearchIndex alone, and by no other read.
func requireWordsThroughGIN(tb testing.TB, name string, plan json.RawMessage) {
	tb.Helper()
	var heap int
	var other []string
	for _, node := range explaintest.Nodes(tb, plan) {
		switch {
		case node.Type == "Bitmap Index Scan" && node.Index != searchItemsSearchIndex:
			other = append(other, node.String())
		case node.Type == "Bitmap Heap Scan" && node.Relation == "search_items":
			heap++
		case node.Relation == "search_items":
			other = append(other, node.String())
		}
	}
	if heap != 1 || len(other) > 0 {
		tb.Errorf("%s reads search_items by %d bitmap heap scans through %s and by %v, want one such scan and no other read:\n%s",
			name, heap, searchItemsSearchIndex, other, explaintest.Outline(tb, plan))
	}
}

// requireWordsReadByTheFunction holds plan, a plan of a narrow bm25 read of a query that writes a
// condition, to reading its condition's candidates through the words function alone: the CTE of the
// candidates holds one scan of searchConditionWordsFunction and no read of search_items.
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

// The scan of a condition's words reads the GIN index search_items_search however many rows hold
// them (searchBM25ConditionCandidates), and each kind's condition-first rows read theirs from it by
// ctid, for a search of every kind and for one of comments, whose ordered scans test the kinds it
// asks for (searchBM25KindFilter). Under the read's settings a sequential scan and the bitmap scan
// a GIN index needs each count one disabled plan node, so the planner chose by cost, and a
// sequential scan was the cheaper plan where many rows hold the words; it tests each row's stored
// vector (searchConditionWordsFunction). Here 5,000 comments hold both words of conditionPhrase
// apart, so the read's candidates are most of the table: the read reads them through the words
// function alone, and the function's statement, planned as the function plans it, reads the GIN
// index.
//
// Control: the function's statement planned under the read's settings alone, as it was planned in
// the read's text, reads the table sequentially and fails the check.
func TestTheConditionWordsAreReadThroughTheGINIndexHoweverManyRowsHoldThem(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDWORDS", 3)
	ctx := context.Background()
	if _, err := w.database.Pool.Exec(ctx, `insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', 'the keeper ' || n || ' lit a lantern ' || md5(n::text)
		  from generate_series(1, 5000) n`, w.issue); err != nil {
		t.Fatalf("write 5,000 comments that hold both words apart: %v", err)
	}
	drainThenAnalyze(t, ctx, w.database, "analyze search_items")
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
	requireWordsThroughGIN(t, "the words function's statement", conditionWordsPlan(t, ctx, w.database, most, true))
	control := conditionWordsPlan(t, ctx, w.database, most, false)
	explaintest.RequireControlFails(t, "the words function's statement under the read's settings alone", "the control",
		"a words scan through the GIN index from one through no index", control,
		func(tb testing.TB) { requireWordsThroughGIN(tb, "the control", control) })
}

// The words function's settings hold for its own statement alone: PostgreSQL restores each when the
// function returns, so the read's other nodes and the search's later statements run at the
// server's work_mem, with bitmap and sequential scans off as the read set them. Its work_mem,
// 16 MB, keeps a bitmap of every page of search_items exact on production
// (searchConditionWordsFunction).
//
// Control: the read's transaction with the function's work_mem set for the whole transaction, as a
// `set local` would set it, fails the check.
func TestTheWordsFunctionsSettingsHoldForItsStatementAlone(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDSET", 3)
	ctx := context.Background()
	drainSearchItems(t, ctx, w.database)
	_, settings := conditionWordsDefinition(t, ctx, w.database)
	want := []string{"enable_seqscan=off", "enable_bitmapscan=on", "work_mem=16MB", "search_path=pg_catalog"}
	if strings.Join(settings, ",") != strings.Join(want, ",") {
		t.Errorf("the words function sets %v, want %v", settings, want)
	}
	after := func(tb testing.TB, extra string) (workMem, bitmaps string) {
		tb.Helper()
		tx, err := w.database.Pool.Begin(ctx)
		if err != nil {
			tb.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		for _, setting := range []string{searchBM25ReadPlanSettings, extra} {
			if setting == "" {
				continue
			}
			if _, err := tx.Exec(ctx, setting); err != nil {
				tb.Fatalf("%s: %v", setting, err)
			}
		}
		var rows int
		if err := tx.QueryRow(ctx, `select count(*) from public.`+searchConditionWordsFunction+`($1::pg_catalog.tsquery, 100)`,
			conditionWordsQuery).Scan(&rows); err != nil || rows == 0 {
			tb.Fatalf("read the words of %s: %d rows, %v", conditionWordsQuery, rows, err)
		}
		if err := tx.QueryRow(ctx, `select current_setting('work_mem'), current_setting('enable_bitmapscan')`).Scan(&workMem, &bitmaps); err != nil {
			tb.Fatalf("read the settings after the words: %v", err)
		}
		return workMem, bitmaps
	}
	var server string
	if err := w.database.Pool.QueryRow(ctx, `select current_setting('work_mem')`).Scan(&server); err != nil {
		t.Fatalf("read the server's work_mem: %v", err)
	}
	check := func(tb testing.TB, name, workMem, bitmaps string) {
		tb.Helper()
		if workMem != server || bitmaps != "off" {
			tb.Errorf("%s runs at work_mem %s and enable_bitmapscan %s after the words, want %s and off", name, workMem, bitmaps, server)
		}
	}
	workMem, bitmaps := after(t, "")
	check(t, "the read", workMem, bitmaps)
	leakedMem, leakedBitmaps := after(t, "set local work_mem = '16MB'")
	explaintest.RequireControlFails(t, "the read with work_mem set for its transaction", "the control",
		"settings that hold for the words statement alone from ones that hold for the transaction", nil,
		func(tb testing.TB) { check(tb, "the control", leakedMem, leakedBitmaps) })
}
