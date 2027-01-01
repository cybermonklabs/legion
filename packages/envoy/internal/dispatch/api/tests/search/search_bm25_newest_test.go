//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const searchConditionsReadBound = 2

func TestAQueryOfConditionsAloneReadsEachKindsNewestMatchesAndStops(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := t.Context()
	issue := apitest.CreateInteractionIssue(t, handler, "RNEWEST", "Ledger survey", "")
	matching := 10 * contracts.SearchKindDepth
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body, created_at)
		select $1, '{"kind":"user","id":"alice"}',
		       case when n <= 3 then 'The ferry left at ' || n when n <= 5 then 'A late remark ' || n else 'A routine remark ' || n end,
		       case when n <= 3 then now() + interval '2 hours' when n <= 5 then now() + n * interval '1 minute' else now() end
		  from generate_series(1, $2::int + 3) n`, issue.Key, matching); err != nil {
		t.Fatalf("write the comments: %v", err)
	}
	apitest.DrainSearchItems(t, ctx, database)
	var newestComments []string
	if err := database.Pool.QueryRow(ctx, `
		select array_agg(id order by at, id)
		  from (select id::text, 0 as at from comments where body = 'A late remark 5'
		        union all select id::text, 1 from comments where body = 'A late remark 4'
		        union all (select id::text, 2 from comments where body like 'A routine remark %'
		                    order by id::text limit $1)) newest`, contracts.SearchKindDepth-2).Scan(&newestComments); err != nil {
		t.Fatalf("read the comments the rule names: %v", err)
	}

	comments, _ := search.ParseSearchKindsForTest([]string{"comment"})
	issuesAndComments, _ := search.ParseSearchKindsForTest([]string{"issue", "comment"})
	for _, parameters := range []searchkit.SearchParametersForTest{
		*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "the -ferry", Limit: searchkit.SearchDefaultLimitForTest}),
		*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "-ferry", Kinds: comments, Limit: searchkit.SearchDefaultLimitForTest}),
		*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "the -ferry", Project: "RNEWEST", Kinds: issuesAndComments, Limit: searchkit.SearchDefaultLimitForTest}),
	} {
		(*searchkit.SearchParametersViewerForTest(&parameters)) = apitest.EveryProjectViewer
		asked := "every kind"
		if ranked := searchkit.SearchKindsRankedForTest((*searchkit.SearchParametersKindsForTest(&parameters))); ranked != nil {
			asked = strings.Join(ranked, " and ")
		}
		name := fmt.Sprintf("q=%q of %s in project %q", (*searchkit.SearchParametersTextForTest(&parameters)), asked, (*searchkit.SearchParametersProjectForTest(&parameters)))
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin the read's transaction: %v", name, err)
		}
		read, err := testserver.ReadBM25ForTest(ctx, tx, parameters, searchkit.SearchStatementBound)
		_ = tx.Rollback(context.WithoutCancel(ctx))
		if err != nil {
			t.Fatalf("%s: run the bm25 read: %v", name, err)
		}
		var gotComments []string
		for at, kind := range searchkit.SearchBM25ReadKindsForTest(&read) {
			if kind == "comment" {
				gotComments = append(gotComments, searchkit.SearchBM25ReadIdsForTest(&read)[at])
			}
		}
		if !slices.Equal(gotComments, newestComments) {
			t.Errorf("%s answered the comments %v; want %v, the newest that meet the conditions, then by id", name, gotComments, newestComments)
		}
		text, path := testserver.Bm25ReadOf(t, database, parameters)
		plan := testserver.ExplainBM25Read(t, ctx, database, "explain (analyze, buffers, format json) ", text, path, parameters)
		requireConditionsReadBounded(t, name, plan, len(searchkit.SearchBM25ReadIdsForTest(&read)))
		control := numberedNewestPlan(t, ctx, database, parameters, "drop index "+searchkit.SearchBM25NewestIndexForTest)
		explaintest.RequireControlFails(t, name+" through the numbered-newest read", "the control",
			"a read that stops at each kind's depth from one that reads every item that meets the conditions", control,
			func(tb testing.TB) {
				requireConditionsReadBounded(tb, name+" through the numbered-newest read", control, len(searchkit.SearchBM25ReadIdsForTest(&read)))
			})
	}
}

func TestTheNewestItemsOfAnAuthorPassNoNewerItemOfTheOthers(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := t.Context()
	issue := apitest.CreateInteractionIssue(t, handler, "RAUTHOR", "Ledger survey", "")
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body, created_at)
		select $1, jsonb_build_object('kind', 'user', 'id', case when n <= $2::int * 2 then 'bob' else 'alice' end), 'A routine remark ' || n,
		       now() - interval '1 day' + n * interval '1 second'
		  from generate_series(1, $2::int * 10) n`, issue.Key, contracts.SearchKindDepth); err != nil {
		t.Fatalf("write the comments: %v", err)
	}
	apitest.DrainThenAnalyze(t, ctx, database, "vacuum analyze search_items")
	var want []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(id::text order by created_at desc) from (select id, created_at from comments
		where author->>'id' = 'bob' order by created_at desc limit $1) newest`, contracts.SearchKindDepth).Scan(&want); err != nil || len(want) != contracts.SearchKindDepth {
		t.Fatalf("bob's newest comments are %d, %v; want %d", len(want), err, contracts.SearchKindDepth)
	}
	comments, _ := search.ParseSearchKindsForTest([]string{"comment"})
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "-ferry", Author: "bob", Kinds: comments,
		Limit: searchkit.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	read, err := testserver.ReadBM25ForTest(ctx, tx, parameters, searchkit.SearchStatementBound)
	_ = tx.Rollback(context.WithoutCancel(ctx))
	if err != nil {
		t.Fatalf("run the read: %v", err)
	}
	if got := searchkit.SearchBM25ReadIdsForTest(&read); !slices.Equal(got, want) {
		t.Errorf("bob's newest comments are %v, want %v", got, want)
	}
	text, path := testserver.Bm25ReadOf(t, database, parameters)
	explain := func() json.RawMessage {
		return testserver.ExplainBM25Read(t, ctx, database, "explain (analyze, buffers, format json) ", text, path, parameters)
	}
	requireConditionsReadBounded(t, "bob's read", explain(), len(want))
	dropSearchIndex(t, database, store.SearchAuthorIndex)
	apitest.SeedExec(t, database, "the author's index as it was", "create index "+store.SearchAuthorIndex+" on search_items ((author ->> 'id'))")
	control := explain()
	explaintest.RequireControlFails(t, "bob's read on the index without the time", "the control", "a read of bob's items from one that passes the newer items of alice", control,
		func(tb testing.TB) { requireConditionsReadBounded(tb, "the control", control, len(want)) })
}

func TestASearchSinceADateReadsNoItemFromBeforeIt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := t.Context()
	issue := apitest.CreateInteractionIssue(t, handler, "RSINCE", "Ledger survey", "")
	const late = 3
	start := time.Now().Truncate(time.Second).Add(time.Hour)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body, created_at)
		select $1, '{"kind":"user","id":"alice"}', 'A routine remark ' || n,
		       $4::timestamptz - case when n <= $2::int then interval '0' else interval '12 hours' end + n * interval '1 second'
		  from generate_series(1, $2::int + $3::int) n`, issue.Key, late, 10*contracts.SearchKindDepth, start); err != nil {
		t.Fatalf("write the comments: %v", err)
	}
	apitest.DrainThenAnalyze(t, ctx, database, "vacuum analyze search_items")
	var want []string
	if err := database.Pool.QueryRow(ctx, "select array_agg(id::text order by created_at desc) from comments where created_at >= $1", start).Scan(&want); err != nil || len(want) != late {
		t.Fatalf("the comments since the start are %d, %v; want %d", len(want), err, late)
	}
	comments, _ := search.ParseSearchKindsForTest([]string{"comment"})
	const ofTheColumn = "\n     and ($6::timestamptz is null or s.written_at >= $6)"
	for _, author := range []string{"", "alice"} {
		name := fmt.Sprintf("-ferry of the author %q since the start", author)
		parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "-ferry", Author: author, Since: &start, Kinds: comments,
			Limit: searchkit.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		read, err := testserver.ReadBM25ForTest(ctx, tx, parameters, searchkit.SearchStatementBound)
		_ = tx.Rollback(context.WithoutCancel(ctx))
		if err != nil {
			t.Fatalf("%s: run the read: %v", name, err)
		}
		if got := searchkit.SearchBM25ReadIdsForTest(&read); !slices.Equal(got, want) {
			t.Errorf("%s answered %v, want %v", name, got, want)
		}
		text, path := testserver.Bm25ReadOf(t, database, parameters)
		if !strings.Contains(text, ofTheColumn) {
			t.Fatalf("%s tests the start date nowhere as %q:\n%s", name, ofTheColumn, text)
		}
		explain := func(read string) json.RawMessage {
			return testserver.ExplainBM25Read(t, ctx, database, "explain (analyze, buffers, format json) ", read, path, parameters)
		}
		requireConditionsReadBounded(t, name, explain(text), late)
		control := explain(strings.ReplaceAll(text, ofTheColumn, ""))
		explaintest.RequireControlFails(t, name, "the control", "a read of the items since the start from one that passes every older item", control,
			func(tb testing.TB) { requireConditionsReadBounded(tb, name+" control", control, late) })
		if author != "" {
			requireCountSinceStart(t, ctx, database, name+", its count", parameters, late)
		}
	}
}

func requireCountSinceStart(t *testing.T, ctx context.Context, database *store.Store, name string, parameters searchkit.SearchParametersForTest, since int) {
	t.Helper()
	const ofTheColumn = "\n     and ($6::timestamptz is null or s.kind = 'issue' or s.written_at >= $6)"
	count := searchkit.SearchParametersBm25CountForTest(parameters)
	if !strings.Contains(count, ofTheColumn) {
		t.Fatalf("%s tests the start date nowhere as %q:\n%s", name, ofTheColumn, count)
	}
	engine, err := searchkit.ReadSearchEngineForTest(ctx, database.Pool, (*searchkit.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatal(err)
	}
	settings, _ := searchkit.SearchParametersCountScanForTest(parameters)
	arguments := searchkit.SearchBM25CountArgumentsForTest(parameters, engine)
	requireCountReads(t, name, explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, count, settings, arguments...), float64(since))
	control := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, strings.ReplaceAll(count, ofTheColumn, ""), settings, arguments...)
	explaintest.RequireControlFails(t, name, "the control", "a count of the items since the start from one that reads every item of the author", control,
		func(tb testing.TB) { requireCountReads(tb, name+" control", control, float64(since)) })
}

func requireConditionsReadBounded(tb testing.TB, name string, plan json.RawMessage, answered int) {
	tb.Helper()
	var items, tests float64
	for _, read := range explaintest.ScanReads(tb, plan) {
		switch read.Relation {
		case "search_items":
			items += read.RowsRead
		case "graph_nodes":
			tests += read.Node.Loops
		}
	}
	root := explaintest.Nodes(tb, plan)[0]
	tb.Logf("%s answered %d rows, read %.0f rows of search_items, tested visibility %.0f times, %.0f shared buffers",
		name, answered, items, tests, root.SharedHitBlocks+root.SharedReadBlocks)
	bound := float64(searchConditionsReadBound * answered)
	switch {
	case answered == 0 || items < float64(answered) || tests < float64(answered):
		tb.Errorf("%s answered %d rows, read %.0f rows of search_items and tested visibility %.0f times, so the plan is no read of its answer:\n%s",
			name, answered, items, tests, explaintest.Outline(tb, plan))
	case items > bound || tests > bound:
		tb.Errorf("%s read %.0f rows of search_items and tested the reader's visibility %.0f times for the %d rows it answered; want at most %.0f of each:\n%s",
			name, items, tests, answered, bound, explaintest.Outline(tb, plan))
	}
}

func numberedNewestRead(parameters searchkit.SearchParametersForTest, engine searchkit.SearchEngineForTest) (string, []any) {
	window := searchkit.SearchSinceForTest
	if (*searchkit.SearchParametersUntilForTest(&parameters)) != nil {
		window = searchkit.SearchUntilForTest
	}
	params := searchkit.SearchBM25ReadParamsForTest(window)
	filters := searchkit.SearchBM25FiltersForTest(searchkit.SearchParametersProjectScopeForTest(parameters), searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters))), params)
	arguments := searchkit.SearchBM25ReadArgumentsForTest(parameters, engine, false)
	return fmt.Sprintf(`select list, kind, id, written_at
  from (select %[1]s as list, s.kind, s.id, s.written_at,
               row_number() over (partition by s.kind order by s.written_at desc, s.id) as at
          from search_items s
         where numnode(plainto_tsquery('english', $1)) = 0 and $3 <> ''%[2]s) newest
 where at <= %[3]d
 order by list, written_at desc, kind, id`, store.QuoteLiteral(searchkit.SearchListKeywordForTest), filters, contracts.SearchKindDepth),
		arguments
}

func withNumberedNewestRead(t testing.TB, ctx context.Context, database *store.Store, parameters searchkit.SearchParametersForTest,
	settings []string, use func(tx pgx.Tx, read string, arguments []any)) {
	t.Helper()
	apitest.DrainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the control's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, (*searchkit.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatalf("read %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	for _, setting := range append(slices.Clone(settings), searchkit.SearchBM25ReadPlanSettingsForTest) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	read, arguments := numberedNewestRead(parameters, engine)
	use(tx, read, arguments)
}

func numberedNewestPlan(t testing.TB, ctx context.Context, database *store.Store, parameters searchkit.SearchParametersForTest, settings ...string) json.RawMessage {
	t.Helper()
	var plan json.RawMessage
	withNumberedNewestRead(t, ctx, database, parameters, settings, func(tx pgx.Tx, read string, arguments []any) {
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+read, arguments...).Scan(&raw); err != nil {
			t.Fatalf("explain the control for %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
		}
		plan = explaintest.OnePlan(t, raw)
	})
	return plan
}
