package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// A search of the present leaves out a comment or a message its delete has marked, at the read
// of search_items (searchBM25PostStands), so no keyword search answers or counts the post once
// the delete commits, though the search items worker has not rewritten the post's row from the
// cleared body: the server is one whose process runs that worker (searchItemsWorkerRuns), as
// production's is, so a search drains nothing before it reads, and nothing here runs the worker
// between the deletes and the searches, where search_items_queue still holds each delete's own
// row. Each search, of the posts' word and of conditions alone (whose list is each kind's newest
// items), by keywords alone and by keywords and meaning, finds and counts both posts before the
// deletes, so their absence after is the deletes'. The worker's rewrite of the rows from the
// cleared bodies then leaves the word unmatched, and the empty vector it writes still meets the
// conditions alone, which the read leaves out the posts of as well.
func TestADeletedPostLeavesTheKeywordSearchBeforeTheSearchItemsWorkerRuns(t *testing.T) {
	t.Parallel()
	const word = "zarquondel"
	embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder, searchItemsWorkerRuns: true})
	ctx := t.Context()
	issue := createInteractionIssue(t, handler, "RDELS", "Instrument survey", "")
	posts := map[string]string{
		"comment": searchComment(t, handler, issue.Key, "alice", "A remark about the "+word+", to withdraw."),
		"message": searchIssueMessage(t, handler, issue.Key, "alice", "A message about the "+word+", to withdraw."),
	}
	// What the worker would have written by the time a person deletes a post they wrote.
	drainSearchItems(t, ctx, database)
	queries := []string{
		"q=" + word + "&keywords_only=true", "q=" + word,
		"q=the+-ferryboat&keywords_only=true", "q=the+-ferryboat",
	}
	before := map[string]int{}
	for _, query := range queries {
		page := searchResponse(t, handler, query)
		for kind, id := range posts {
			if searchResultOf(page, kind, id) == nil {
				t.Fatalf("before the deletes %s answered %+v; want the %s %s, so the searches after them decide something",
					query, page.Results, kind, id)
			}
		}
		if page.Total < len(posts) {
			t.Fatalf("before the deletes %s counted %d; want both posts among them", query, page.Total)
		}
		before[query] = page.Total
	}

	deleteThreadComment(t, handler, posts["comment"], "alice")
	deleteIssueMessage(t, handler, posts["message"], "alice")
	for kind, id := range posts {
		var queued int
		if err := database.Pool.QueryRow(ctx, `select count(*) from search_items_queue where kind = $1 and item_id = $2`,
			kind, id).Scan(&queued); err != nil {
			t.Fatalf("count the queue rows of the %s %s: %v", kind, id, err)
		}
		if queued == 0 {
			t.Fatalf("search_items_queue holds no row of the deleted %s %s; want its delete's own, so that no worker ran before the searches", kind, id)
		}
	}
	requireNoDeletedPost(t, handler, "before the search items worker ran", queries, posts, before)

	drainSearchItems(t, ctx, database)
	requireNoDeletedPost(t, handler, "after the search items worker rewrote their rows", queries, posts, before)
}

// searchPostProbeEstimateBound is the share of its rows the count's scan of search_items may be
// estimated to keep with searchBM25PostStands' probes beside the same scan without them, which
// TestTheDeletedPostProbeLeavesTheCountsEstimateAsItIs holds it to.
const searchPostProbeEstimateBound = 0.9

// The probe that leaves deleted posts out of the count (searchBM25PostStands) leaves the
// planner's estimate of the rows the count's scan keeps as it is, within
// searchPostProbeEstimateBound, on a table that is mostly comments. The count stops at
// searchTotalCap matches, so a scan estimated to keep fewer rows is estimated to read further and
// to cost more. The control is the probe asked as `(select post.deleted_at ...) is null`, which
// Postgres takes to hold for 0.5% of rows, and which the check fails. On production's shape
// (701,617 items) that form had the count's scan of `the -spec` estimated to keep 26,101 rows
// where it keeps 115,328, its estimated cost grew from 54k to 690k, past the 323k of the keyword
// statement's generic plan, and the statement pgx prepares ran that generic plan from its sixth
// run on (11 generic plans of 16, pg_prepared_statements). That plan's count reads the GIN index
// for the negation, 204,744 entries, so the keyword statement took 1.9 s at its median and 2.2 s
// at its slowest against 66 ms with this form or with no probe, past the 1 s the fallback after a
// meaning statement's timeout leaves it, and 3.2 s at its median on a machine loaded past 400,
// past the 3 s a hedge leaves it.
func TestTheDeletedPostProbeLeavesTheCountsEstimateAsItIs(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	issue := createInteractionIssue(t, handler, "RPROBE", "Ledger survey", "")
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', 'A routine remark ' || n from generate_series(1, 400) n`, issue.Key); err != nil {
		t.Fatalf("write the comments: %v", err)
	}
	drainSearchItems(t, ctx, database)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze search_items`); err != nil {
		t.Fatalf("analyze search_items: %v", err)
	}
	parameters := searchParameters{text: "the -ferry", limit: searchDefaultLimit, viewer: everyProjectViewer}
	statement := parameters.kinds.statements().keyword
	probe := searchBM25PostStands(parameters.kinds)
	if !strings.Contains(statement, probe) {
		t.Fatalf("the keyword statement holds no probe %s", probe)
	}
	asNull := strings.ReplaceAll(strings.ReplaceAll(probe, "(select post.id from", "(select post.deleted_at from"),
		" and post.deleted_at is null) is not null)", ") is null)")
	if asNull == probe {
		t.Fatalf("the probe %s is not the form the control rewrites", probe)
	}
	without := countScanEstimate(t, ctx, database, parameters, strings.ReplaceAll(statement, probe, ""))
	with := countScanEstimate(t, ctx, database, parameters, statement)
	requireProbeKeepsEstimate(t, "the probe", with, without)
	control := countScanEstimate(t, ctx, database, parameters, strings.ReplaceAll(statement, probe, asNull))
	explaintest.RequireControlFails(t, "the probe asked as `is null`", "the control",
		"a probe that leaves the count's estimate as it is from one that cuts it", nil,
		func(tb testing.TB) { requireProbeKeepsEstimate(tb, "the probe asked as `is null`", control, without) })
}

// requireProbeKeepsEstimate fails tb where with, the rows the count's scan is estimated to keep
// with a probe, is less than searchPostProbeEstimateBound of without, the scan's estimate with
// none.
func requireProbeKeepsEstimate(tb testing.TB, name string, with, without float64) {
	tb.Helper()
	tb.Logf("%s: the count's scan of search_items is estimated to keep %.0f rows, %.0f without a probe", name, with, without)
	if with < searchPostProbeEstimateBound*without {
		tb.Errorf("%s: the count's scan is estimated to keep %.0f rows; want at least %.0f%% of the %.0f it keeps without a probe",
			name, with, 100*searchPostProbeEstimateBound, without)
	}
}

// countScanEstimate is the planner's estimate of the rows the scan of search_items under the
// counted CTE keeps (planNode's Rows), in the plan of statement, a keyword statement of the
// present, planned with the values of parameters' search (pgx.QueryExecModeDescribeExec, an
// unnamed statement Postgres plans with its values), from the bm25 read of parameters.
func countScanEstimate(t *testing.T, ctx context.Context, database *store.Store, parameters searchParameters, statement string) float64 {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(ctx, tx, parameters, SearchStatementBound)
	if err != nil {
		t.Fatalf("run the bm25 read of %q: %v", parameters.text, err)
	}
	arguments := append([]any{pgx.QueryExecModeDescribeExec}, searchBM25StatementArguments(searchQueryArguments(parameters), read)...)
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the keyword statement of %q: %v", parameters.text, err)
	}
	var root planNode
	if err := json.Unmarshal(explaintest.OnePlan(t, raw), &root); err != nil {
		t.Fatalf("read the keyword statement's plan: %v", err)
	}
	var scan *planNode
	if counted := root.find(func(node planNode) bool { return node.SubplanName == "CTE counted" }); counted != nil {
		scan = counted.find(func(node planNode) bool { return node.Relation == "search_items" })
	}
	if scan == nil {
		t.Fatalf("the keyword statement's plan of %q holds no scan of search_items under the counted CTE:\n%s",
			parameters.text, explaintest.Outline(t, explaintest.OnePlan(t, raw)))
	}
	return scan.Rows
}

// requireNoDeletedPost fails t where a search of queries answers one of posts, kind to id, all of
// them deleted, or counts other than the total it counted before the deletes less the posts.
func requireNoDeletedPost(t *testing.T, handler http.Handler, when string, queries []string, posts map[string]string, before map[string]int) {
	t.Helper()
	for _, query := range queries {
		page := searchResponse(t, handler, query)
		for kind, id := range posts {
			if hit := searchResultOf(page, kind, id); hit != nil {
				t.Errorf("%s, %s answered the deleted %s %s (deleted_at %v); want no hit of it", when, query, kind, id, hit.DeletedAt)
			}
		}
		if want := before[query] - len(posts); page.Total != want {
			t.Errorf("%s, %s counted %d; want %d, the %d it counted before the deletes less the deleted posts",
				when, query, page.Total, want, before[query])
		}
	}
}
