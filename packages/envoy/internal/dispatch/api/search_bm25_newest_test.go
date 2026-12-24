package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const searchConditionsReadBound = 2

func TestAQueryOfConditionsAloneReadsEachKindsNewestMatchesAndStops(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	issue := createInteractionIssue(t, handler, "RNEWEST", "Ledger survey", "")
	matching := 10 * contracts.SearchKindDepth
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body, created_at)
		select $1, '{"kind":"user","id":"alice"}',
		       case when n <= 3 then 'The ferry left at ' || n when n <= 5 then 'A late remark ' || n else 'A routine remark ' || n end,
		       case when n <= 3 then now() + interval '2 hours' when n <= 5 then now() + n * interval '1 minute' else now() end
		  from generate_series(1, $2::int + 3) n`, issue.Key, matching); err != nil {
		t.Fatalf("write the comments: %v", err)
	}
	drainSearchItems(t, ctx, database)
	var newestComments []string
	if err := database.Pool.QueryRow(ctx, `
		select array_agg(id order by at, id)
		  from (select id::text, 0 as at from comments where body = 'A late remark 5'
		        union all select id::text, 1 from comments where body = 'A late remark 4'
		        union all (select id::text, 2 from comments where body like 'A routine remark %'
		                    order by id::text limit $1)) newest`, contracts.SearchKindDepth-2).Scan(&newestComments); err != nil {
		t.Fatalf("read the comments the rule names: %v", err)
	}

	comments, _ := parseSearchKinds([]string{"comment"})
	issuesAndComments, _ := parseSearchKinds([]string{"issue", "comment"})
	for _, parameters := range []searchroutes.SearchParameters{
		{Text: "the -ferry", Limit: searchroutes.SearchDefaultLimit},
		{Text: "-ferry", Kinds: comments, Limit: searchroutes.SearchDefaultLimit},
		{Text: "the -ferry", Project: "RNEWEST", Kinds: issuesAndComments, Limit: searchroutes.SearchDefaultLimit},
	} {
		parameters.Viewer = sqltest.EveryProjectViewer
		asked := "every kind"
		if ranked := parameters.Kinds.Ranked(); ranked != nil {
			asked = strings.Join(ranked, " and ")
		}
		name := fmt.Sprintf("q=%q of %s in project %q", parameters.Text, asked, parameters.Project)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin the read's transaction: %v", name, err)
		}
		read, err := readBM25ForTest(ctx, tx, parameters, SearchStatementBound)
		_ = tx.Rollback(context.WithoutCancel(ctx))
		if err != nil {
			t.Fatalf("%s: run the bm25 read: %v", name, err)
		}
		var gotComments []string
		for at, kind := range read.kinds {
			if kind == "comment" {
				gotComments = append(gotComments, read.ids[at])
			}
		}
		if !slices.Equal(gotComments, newestComments) {
			t.Errorf("%s answered the comments %v; want %v, the newest that meet the conditions, then by id", name, gotComments, newestComments)
		}
		text, path := bm25ReadOf(t, database, parameters)
		plan := explainBM25Read(t, ctx, database, "explain (analyze, buffers, format json) ", text, path, parameters)
		requireConditionsReadBounded(t, name, plan, len(read.ids))
		control := numberedNewestPlan(t, ctx, database, parameters, "drop index "+searchroutes.SearchBM25NewestIndex)
		explaintest.RequireControlFails(t, name+" through the numbered-newest read", "the control",
			"a read that stops at each kind's depth from one that reads every item that meets the conditions", control,
			func(tb testing.TB) {
				requireConditionsReadBounded(tb, name+" through the numbered-newest read", control, len(read.ids))
			})
	}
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

func numberedNewestRead(parameters searchroutes.SearchParameters, engine searchroutes.SearchEngine) (string, []any) {
	window := searchroutes.SearchSince
	if parameters.Until != nil {
		window = searchroutes.SearchUntil
	}
	params := searchroutes.SearchBM25ReadParams(window)
	filters := searchroutes.SearchBM25Filters(parameters.ProjectScope(), parameters.Kinds.CandidateKinds(), params)
	arguments := searchBM25ReadArguments(parameters, engine, false)
	return fmt.Sprintf(`select list, kind, id, written_at
  from (select %[1]s as list, s.kind, s.id, s.written_at,
               row_number() over (partition by s.kind order by s.written_at desc, s.id) as at
          from search_items s
         where numnode(plainto_tsquery('english', $1)) = 0 and $3 <> ''%[2]s) newest
 where at <= %[3]d
 order by list, written_at desc, kind, id`, store.QuoteLiteral(searchroutes.SearchListKeyword), filters, contracts.SearchKindDepth),
		arguments
}

func withNumberedNewestRead(t testing.TB, ctx context.Context, database *store.Store, parameters searchroutes.SearchParameters,
	settings []string, use func(tx pgx.Tx, read string, arguments []any)) {
	t.Helper()
	drainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the control's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := readSearchEngine(ctx, tx, parameters.Text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.Text, err)
	}
	for _, setting := range append(slices.Clone(settings), searchroutes.SearchBM25ReadPlanSettings) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	read, arguments := numberedNewestRead(parameters, engine)
	use(tx, read, arguments)
}

func numberedNewestPlan(t testing.TB, ctx context.Context, database *store.Store, parameters searchroutes.SearchParameters, settings ...string) json.RawMessage {
	t.Helper()
	var plan json.RawMessage
	withNumberedNewestRead(t, ctx, database, parameters, settings, func(tx pgx.Tx, read string, arguments []any) {
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+read, arguments...).Scan(&raw); err != nil {
			t.Fatalf("explain the control for %q: %v", parameters.Text, err)
		}
		plan = explaintest.OnePlan(t, raw)
	})
	return plan
}
