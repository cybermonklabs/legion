package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// searchConditionsReadBound is how many times as many rows as a bm25 read of a query of conditions
// alone answers that read may read of search_items, and how many times as often it may test the
// reader's visibility (refs.VisibleEnd's read of graph_nodes), which
// TestAQueryOfConditionsAloneReadsEachKindsNewestMatchesAndStops holds it to.
const searchConditionsReadBound = 2

// searchItemsKindWrittenAtIndex is the btree index of each kind's items newest first that the body
// list of a query of conditions alone reads (dispatch_bm25_sql, store's searchIndexes).
const searchItemsKindWrittenAtIndex = "search_items_kind_written_at"

// A query of conditions alone, whose words hold no lexeme BM25 could rank by (`the -ferry` is
// !'ferri'), takes as its body list each asked kind's newest contracts.SearchKindDepth items that
// meet its conditions, newest first and then by id, and reads search_items
// only as far as it takes to find them: at most searchConditionsReadBound times the rows it
// answers, and it tests the reader's visibility as often at most, though ten times the depth of
// comments meet the conditions. The control is the numbered-newest read (numberedNewestRead), the
// body list the read took for such a query before search_items_kind_written_at existed, which
// numbered every item of every asked kind that met the conditions and kept each kind's first ones,
// run without that index: it reads every comment, and the check fails it. On production's shape
// that read kept 399,689 of 701,617 rows and tested the visibility of each, 5.4 to 6.1 s warm,
// where this one tests 500 in 12 to 14 ms. (With the index, the numbered-newest read of one kind
// stops at its depth too, as Postgres drops a window's partition by a kind the scan holds constant
// and ends the scan at the window's run condition; of two kinds or more it still numbers every
// item.) Its answer is the read's answer here, row for row, for each search below, and both are the
// order the rule names: the three newest comments hold the excluded word and are left out, the two
// newest of the rest come first, and the others, of one written time and more of them than the
// depth, are told apart by their ids.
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
	for _, parameters := range []searchParameters{
		{text: "the -ferry", limit: searchDefaultLimit},
		{text: "-ferry", kinds: comments, limit: searchDefaultLimit},
		{text: "the -ferry", project: "RNEWEST", kinds: issuesAndComments, limit: searchDefaultLimit},
	} {
		parameters.viewer = everyProjectViewer
		asked := "every kind"
		if ranked := parameters.kinds.ranked(); ranked != nil {
			asked = strings.Join(ranked, " and ")
		}
		name := fmt.Sprintf("q=%q of %s in project %q", parameters.text, asked, parameters.project)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin the read's transaction: %v", name, err)
		}
		read, err := readBM25(ctx, tx, parameters, SearchStatementBound)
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
		old := numberedNewestAnswer(t, ctx, database, parameters)
		if !slices.Equal(read.lists, old.lists) || !slices.Equal(read.kinds, old.kinds) || !slices.Equal(read.ids, old.ids) ||
			!slices.EqualFunc(read.written, old.written, time.Time.Equal) {
			t.Errorf("%s answered %v %v %v; want the numbered-newest read's answer %v %v %v", name, read.lists, read.kinds, read.ids, old.lists, old.kinds, old.ids)
		}

		plan := explainBM25Read(t, ctx, database, "explain (analyze, buffers, format json) ", bm25ReadOf(parameters), parameters)
		requireConditionsReadBounded(t, name, plan, len(read.ids))
		control := numberedNewestPlan(t, ctx, database, parameters, "drop index "+searchItemsKindWrittenAtIndex)
		explaintest.RequireControlFails(t, name+" through the numbered-newest read", "the control",
			"a read that stops at each kind's depth from one that reads every item that meets the conditions", control,
			func(tb testing.TB) {
				requireConditionsReadBounded(tb, name+" through the numbered-newest read", control, len(read.ids))
			})
	}
}

// requireConditionsReadBounded fails tb where plan, an analyzed bm25 read of a query of conditions
// alone that answered answered rows, read more than searchConditionsReadBound times as many rows of
// search_items, or tested the reader's visibility (refs.VisibleEnd's read of graph_nodes) more than
// that many times; and where it answered nothing, or read or tested fewer than it answered, since a
// plan that read nothing would be within any bound and say nothing of the read. It logs the rows,
// the tests and the shared buffers the read hit and read.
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

// numberedNewestRead is the control of
// TestAQueryOfConditionsAloneReadsEachKindsNewestMatchesAndStops, and the arguments it binds: the
// body list the bm25 read took for a query of conditions alone until its kinds read
// search_items_kind_written_at, which numbered every item of every
// asked kind that met the conditions and every narrowing of the search, by kind and newest first,
// and kept each kind's first contracts.SearchKindDepth. For such a query that read answered this
// list and nothing else, its scans of the bm25 indexes being gated on a word of the query, so this
// list in the read's order is that read's answer. The viewer follows the name query in
// searchBM25ReadArguments, so the control binds both and uses the non-null name argument to
// retain the same positional numbering under pgx's simple protocol.
func numberedNewestRead(parameters searchParameters, engine searchEngine) (string, []any) {
	window := searchSince
	if parameters.until != nil {
		window = searchUntil
	}
	params := searchBM25ReadParams(window)
	filters := searchBM25Filters(parameters.projectScope(), parameters.kinds.candidateKinds(), params)
	arguments := append(searchBM25ReadArguments(parameters, engine), string(access.VisibilityArgument(parameters.viewer)))
	return fmt.Sprintf(`select list, kind, id, written_at
  from (select %[1]s as list, s.kind, s.id, s.written_at,
               row_number() over (partition by s.kind order by s.written_at desc, s.id) as at
          from search_items s
         where numnode(plainto_tsquery('english', $1)) = 0 and $3 <> '' and %[4]s::text is not null%[2]s) newest
 where at <= %[3]d
 order by list, written_at desc, kind, id`, store.QuoteLiteral(searchListKeyword), filters, contracts.SearchKindDepth, searchBM25NameQuery(params)),
		arguments
}

// withNumberedNewestRead runs use on the control's text and arguments for parameters
// (numberedNewestRead) as readBM25 runs its read: in a transaction of its own, rolled back after
// it, under settings and then searchBM25ReadPlanSettings, once search_items_queue is drained
// (drainSearchItems).
func withNumberedNewestRead(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters,
	settings []string, use func(tx pgx.Tx, read string, arguments []any)) {
	t.Helper()
	drainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the control's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.text, err)
	}
	for _, setting := range append(slices.Clone(settings), searchBM25ReadPlanSettings) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	read, arguments := numberedNewestRead(parameters, engine)
	use(tx, read, arguments)
}

// numberedNewestAnswer is the control's answer for parameters, each row's list, kind, id and written
// time in the read's order (withNumberedNewestRead).
func numberedNewestAnswer(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters) searchBM25Read {
	t.Helper()
	var answer searchBM25Read
	withNumberedNewestRead(t, ctx, database, parameters, nil, func(tx pgx.Tx, read string, arguments []any) {
		rows, err := tx.Query(ctx, read, arguments...)
		if err != nil {
			t.Fatalf("run the control for %q: %v", parameters.text, err)
		}
		defer rows.Close()
		for rows.Next() {
			var list, kind, id string
			var written time.Time
			if err := rows.Scan(&list, &kind, &id, &written); err != nil {
				t.Fatalf("read the control's row: %v", err)
			}
			answer.lists, answer.kinds, answer.ids = append(answer.lists, list), append(answer.kinds, kind), append(answer.ids, id)
			answer.written = append(answer.written, written)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("run the control for %q: %v", parameters.text, err)
		}
	})
	return answer
}

// numberedNewestPlan is the control's plan for parameters under settings, run and measured
// (`explain (analyze, buffers, format json)`, withNumberedNewestRead).
func numberedNewestPlan(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, settings ...string) json.RawMessage {
	t.Helper()
	var plan json.RawMessage
	withNumberedNewestRead(t, ctx, database, parameters, settings, func(tx pgx.Tx, read string, arguments []any) {
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+read, arguments...).Scan(&raw); err != nil {
			t.Fatalf("explain the control for %q: %v", parameters.text, err)
		}
		plan = explaintest.OnePlan(t, raw)
	})
	return plan
}

// These filters belong only to the numbered-newest control. Production reads use the typed
// owner renderer, whose exact statement is what bm25BodyPlan explains.
func searchBM25Filters(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	written := `case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end`
	filter := `
     and ` + searchBM25OwnerFilter(projects, searchParam(p.viewer)) + searchBM25KindFilter(kinds) + `
     and ($` + strconv.Itoa(p.status) + ` = '' or exists (select from issues i where i.key = s.issue_key and i.status = $` + strconv.Itoa(p.status) + `))
     and ($` + strconv.Itoa(p.author) + ` = '' or s.author->>'id' = $` + strconv.Itoa(p.author) + `)
     and ($` + strconv.Itoa(p.since) + `::timestamptz is null or ` + written + ` >= $` + strconv.Itoa(p.since) + `)`
	if p.until != 0 {
		filter += `
     and ($` + strconv.Itoa(p.until) + `::timestamptz is null or ` + written + ` < $` + strconv.Itoa(p.until) + `)`
	}
	return filter + `
     and ($` + strconv.Itoa(p.must) + ` = '' or s.search @@ $` + strconv.Itoa(p.must) + `::tsquery)
     and ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, searchParam(p.seen))
}

// searchBM25OwnerFilter tests the live item and its owner, including the session of a
// projectless ask or comment. Missing and deleted items cannot consume a rank or count.
// Each correlated probe ends in OFFSET 0 to hold it to the item-key lookup instead
// of letting the planner turn it into a whole-table hashed scan.
func searchBM25OwnerFilter(projects searchProjectScope, viewer string) string {
	project := func(expr string) string {
		return projects.of(expr) + " and " + searchPlanNeutral(access.ProjectClause(expr, viewer))
	}
	owned := func(expr, session string) string {
		return projects.of(expr) + " and " + searchPlanNeutral(access.OwnedRowClause(expr, session, viewer))
	}
	return `(case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ` + project("i.project_key") + ` offset 0)
	  when 'document' then exists (select from artifacts a
	    join projects p on p.key = a.project_key
	    join document_search d on d.artifact_id = a.id
	    join artifact_versions v on v.artifact_id = a.id and v.number = d.number
	    where a.id = ` + store.CastableUUID("s.id") + ` and a.kind = 'doc' and ` + project("a.project_key") + ` offset 0)
	  when 'comment' then exists (select from comments c
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.id = ` + store.CastableUUID("s.id") + ` and c.deleted_at is null and ` + owned("coalesce(i.project_key, a.project_key)", "a.session_id") + ` offset 0)
	  when 'ask' then exists (select from asks k
	    left join issues i on i.key = k.issue_key
	    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
	    where k.id = ` + store.CastableUUID("s.id") + ` and ` + owned("coalesce(i.project_key, a.project_key)", "a.session_id") + ` offset 0)
	  when 'message' then exists (select from messages m join issues i on i.key = m.issue_key
	    where m.id = ` + store.CastableUUID("s.id") + ` and m.deleted_at is null and ` + project("i.project_key") + ` offset 0)
	  else false end)`
}

// searchBM25KindFilter keeps the rows of the kinds a search asks for, and nothing where it asks
// for every kind. kinds is the set the search leaves out (parseSearchKinds).
func searchBM25KindFilter(kinds searchKinds) string {
	if kinds == 0 {
		return ""
	}
	var asked []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) == 0 {
			asked = append(asked, store.QuoteLiteral(kind))
		}
	}
	if len(asked) == 0 {
		return "\n     and false"
	}
	return "\n     and s.kind in (" + strings.Join(asked, ", ") + ")"
}
