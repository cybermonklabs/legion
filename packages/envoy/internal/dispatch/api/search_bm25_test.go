package api

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// A bare number names the issue of that number in the project searched, and that issue is a hit
// whether or not its own text holds the number as a word: its vector holds the key whole
// ('rcond-1'), not the number. The answer's total counts it, as every hit the page holds is counted
// (searchBM25Totals), for a keyword search and a meaning search alike. A total that counted the
// vector's matches alone answered total 0 beside the one hit.
func TestSearchCountsAnIssueTheQueryNamesByKeyAlone(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "RCOND", "Condition survey", "Readings of the old pump house.")
	number := strings.TrimPrefix(issue.Key, "RCOND-")
	for _, mode := range []string{"true", "false"} {
		body := searchResponse(t, handler, url.Values{"q": {number}, "project": {"RCOND"}, "keywords_only": {mode}}.Encode())
		found := slices.ContainsFunc(body.Results, func(result model.SearchResult) bool { return result.ID == issue.Key })
		if !found || body.Total < len(body.Results) || body.Total < 1 {
			t.Fatalf("keywords_only=%s: q=%s answered %d results (the issue %s among them: %t), total %d, reachable %d; want the issue, and a total that counts every result",
				mode, number, len(body.Results), issue.Key, found, body.Total, body.Reachable)
		}
	}
}

// A dash inside a quoted phrase is the phrase's own, as websearch_to_tsquery reads it: `"red -ferry"`
// is the phrase red ferry, which the comment holds. The conditions take their -words from the text
// outside every phrase (searchMustText); a build that read the dash as an excluded word answered
// no result for the comment that holds the phrase.
func TestSearchReadsADashInsideAPhraseAsThePhrasesOwn(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "RPHR", "Independent parent", "")
	id := searchComment(t, handler, issue.Key, "alice", "red ferry sentinel")
	const query = `"red -ferry"`
	var phraseMatches bool
	if err := database.Pool.QueryRow(t.Context(), "select search @@ websearch_to_tsquery('english', $2) from comments where id = $1::uuid", id, query).Scan(&phraseMatches); err != nil {
		t.Fatalf("read whether Postgres's own reading of %s matches the comment: %v", query, err)
	}
	if !phraseMatches {
		t.Fatalf("websearch_to_tsquery(%s) does not match the comment, so the case decides nothing", query)
	}
	body := searchResponse(t, handler, url.Values{"q": {query}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode())
	if len(body.Results) != 1 || body.Results[0].ID != id || body.Total != 1 {
		t.Fatalf("q=%s answered %d results, total %d; want the comment %s, which holds the phrase", query, len(body.Results), body.Total, id)
	}
}

// `"red ferry"` and `"red -ferry"` are one query to websearch_to_tsquery, the phrase red ferry, so
// search answers them alike, hit for hit and score for score. The issue's spec holds the phrase and
// its title holds red alone, so a reading that took the dash inside the quotes as an exclusion
// ranked by red alone, and the title list, which holds a title that holds every word ranked by,
// gave the issue a place the first query does not (readSearchQuery).
func TestSearchAnswersAPhraseWithADashInsideItAsThePhrase(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "RDASH", "red pump", "the red ferry leaves at dawn")
	answers := map[string]model.SearchResponse{}
	for _, q := range []string{`"red ferry"`, `"red -ferry"`} {
		answers[q] = searchResponse(t, handler, url.Values{"q": {q}, "kind": {"issue"}, "keywords_only": {"true"}}.Encode())
	}
	plain, dashed := answers[`"red ferry"`], answers[`"red -ferry"`]
	if len(plain.Results) != 1 || plain.Results[0].ID != issue.Key {
		t.Fatalf(`q="red ferry" answered %+v; want the issue %s, whose spec holds the phrase, so the comparison decides something`, plain.Results, issue.Key)
	}
	if len(dashed.Results) != len(plain.Results) || dashed.Total != plain.Total {
		t.Fatalf(`q="red -ferry" answered %d results, total %d; want what q="red ferry" answered, %d results, total %d`,
			len(dashed.Results), dashed.Total, len(plain.Results), plain.Total)
	}
	for i := range plain.Results {
		if dashed.Results[i].ID != plain.Results[i].ID || dashed.Results[i].Rank != plain.Results[i].Rank {
			t.Fatalf(`result %d: q="red -ferry" answered %s at %v; want %s at %v, as q="red ferry" answered`,
				i, dashed.Results[i].ID, dashed.Results[i].Rank, plain.Results[i].ID, plain.Results[i].Rank)
		}
	}
}

// A meaning hit meets the conditions the query writes, as a keyword hit does: the issue the meaning
// list finds for each query holds the phrase's words apart, or holds the word the query excludes,
// so no search answers it, by keywords or by meaning (searchBM25MeaningPage). The control finds the
// issue by a word it holds, so the empty answers come from the conditions.
func TestAMeaningSearchHoldsItsHitsToTheQuerysConditions(t *testing.T) {
	t.Parallel()
	const title = "Red fast ferry sentinel"
	queries := []string{`"red ferry"`, `sentinel -red`, `-red`}
	vectors := map[string][]float32{issueEmbeddingText(title, "ordinary notes"): angledVector(0.9, 2)}
	for _, q := range queries {
		vectors[q] = queryVector()
	}
	embedder := &fakeEmbedder{vectors: vectors}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "RMEAN", title, "ordinary notes")
	processAllPending(t, database, embedder)
	control := searchResponse(t, handler, url.Values{"q": {"sentinel"}, "keywords_only": {"true"}, "kind": {"issue"}}.Encode())
	if len(control.Results) != 1 || control.Results[0].ID != issue.Key {
		t.Fatalf("q=sentinel answered %+v; want the issue %s, so the cases below decide something", control.Results, issue.Key)
	}
	for _, q := range queries {
		for _, mode := range []string{"true", "false"} {
			body := searchResponse(t, handler, url.Values{"q": {q}, "keywords_only": {mode}, "kind": {"issue"}}.Encode())
			if len(body.Results) != 0 || body.Total != 0 {
				t.Errorf("q=%s keywords_only=%s answered %+v, total %d; want none: the issue fails the query's condition", q, mode, body.Results, body.Total)
			}
		}
	}
}

// The bm25 read and the statement that ranks the page from its answer read one snapshot
// (beginSearchScan's REPEATABLE READ): an issue whose status a write changes between them is
// answered as the read saw it, with the status it had, and counted. The control runs the same two
// statements in a READ COMMITTED transaction, where the page sees the write the read did not: the
// issue comes back done from a search for triage issues, the answer the snapshot rules out.
func TestASearchOfThePresentReadsOneSnapshot(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	ctx := t.Context()
	server := &server{deps: deps}
	parameters := searchParameters{text: "sentineltoken", status: "triage", limit: searchDefaultLimit}
	answer := func(t *testing.T, tx pgx.Tx, key string) model.SearchResponse {
		t.Helper()
		read, err := readBM25(ctx, tx, parameters, time.Minute)
		if err != nil {
			t.Fatalf("read the bm25 candidates: %v", err)
		}
		if !slices.Contains(read.ids, key) {
			t.Fatalf("the read answered %v; want the issue %s", read.ids, key)
		}
		if _, err := database.Pool.Exec(ctx, "update issues set status = 'done' where key = $1", key); err != nil {
			t.Fatalf("change the issue's status on another connection: %v", err)
		}
		rows, err := tx.Query(ctx, parameters.kinds.statements().keyword, searchBM25StatementArguments(searchQueryArguments(parameters), parameters, read)...)
		if err != nil {
			t.Fatalf("run the page statement: %v", err)
		}
		defer rows.Close()
		body, err := scanSearchRows(rows, parameters.text, parameters.limit, parameters.offset, false)
		if err != nil {
			t.Fatalf("read the page: %v", err)
		}
		return body
	}

	snapshot := createInteractionIssue(t, handler, "RSNAP", "sentineltoken survey", "")
	drainSearchItems(t, ctx, database)
	tx, err := server.beginKeywordScan(ctx, time.Minute)
	if err != nil {
		t.Fatalf("begin the search's transaction: %v", err)
	}
	body := answer(t, tx, snapshot.Key)
	_ = tx.Rollback(context.Background())
	if len(body.Results) != 1 || body.Results[0].ID != snapshot.Key || body.Results[0].Owner.Status != "triage" || body.Total != 1 {
		t.Fatalf("the search's transaction answered %+v, total %d; want the issue %s as triage, as the read saw it, and counted", body.Results, body.Total, snapshot.Key)
	}

	committed := createInteractionIssue(t, handler, "RSNAPC", "sentineltoken census", "")
	drainSearchItems(t, ctx, database)
	control, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the control's transaction: %v", err)
	}
	body = answer(t, control, committed.Key)
	_ = control.Rollback(context.Background())
	if !slices.ContainsFunc(body.Results, func(result model.SearchResult) bool {
		return result.ID == committed.Key && result.Owner.Status == "done"
	}) {
		t.Fatalf("control: a READ COMMITTED transaction answered %+v; want the issue %s as done, the write the page sees and the read did not", body.Results, committed.Key)
	}
}

// drainSearchItems drains search_items_queue into search_items, a batch at a time until a batch
// comes back short, as a test server's search does before it reads (drainSearchItemsBeforeSearch):
// a statement a test runs on its own then reads every item written before it.
func drainSearchItems(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	for {
		taken, err := database.DrainSearchItemsQueue(ctx)
		if err != nil {
			t.Fatalf("drain the search items queue: %v", err)
		}
		if taken < store.SearchItemsQueueBatch {
			return
		}
	}
}

// presentSearchArguments is the whole argument list a statement of the present for parameters
// binds: arguments, the statement's own (searchQueryArguments, or searchMeaningQueryArguments for
// a meaning statement), then the words, the conditions and the bm25 read's answer
// (searchBM25StatementArguments). The read runs once search_items_queue is drained
// (drainSearchItems), as bm25ReadAnswered runs it.
func presentSearchArguments(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, arguments []any) []any {
	t.Helper()
	drainSearchItems(t, ctx, database)
	return bm25ReadAnswered(t, ctx, database, parameters, arguments)
}

// bm25ReadAnswered is arguments with the words, the conditions and the answer of the bm25 read
// of parameters after them (searchBM25StatementArguments). The read runs as readBM25 runs it, in a
// transaction of its own here, rolled back after it, over search_items as it stands: it drains
// nothing, so a measurement database is read and not written.
func bm25ReadAnswered(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, arguments []any) []any {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25(ctx, tx, parameters, SearchStatementBound)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", parameters.text, err)
	}
	return searchBM25StatementArguments(arguments, parameters, read)
}

// presentKeywordArguments is presentSearchArguments for the keyword statement of the present.
func presentKeywordArguments(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters) []any {
	t.Helper()
	return presentSearchArguments(t, ctx, database, parameters, searchQueryArguments(parameters))
}

// presentMeaningArguments is presentSearchArguments for a meaning statement of the present, the
// query embedded to vector by the embedder identity names.
func presentMeaningArguments(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, vector []float32, identity string) []any {
	t.Helper()
	return presentSearchArguments(t, ctx, database, parameters,
		searchMeaningQueryArguments(parameters, vector, identity))
}

// mainAt4975Arguments is what main's statements at 497581c7 (search_oracle_test.go) bind for the
// search this build binds arguments for (searchQueryArguments, or searchMeaningQueryArguments for
// a meaning statement): main's q opened with the broadened run's two values, its words and the
// words it excludes, before the four this build's opener binds, and both are empty for the query
// as typed, which is every search's first run. So main's list is this build's with two empty
// texts after the statement's own eight, or its eleven for a meaning statement.
func mainAt4975Arguments(arguments []any, meaning bool) []any {
	opener := 8
	if meaning {
		opener = 11
	}
	return slices.Concat(arguments[:opener], []any{"", ""}, arguments[opener:])
}

// requirePresentAnswer holds got, a statement of the present's answer for parameters, to want,
// main's answer at 497581c7 for the same search, as far as a search of the present still answers
// what main's did (dispatch://INFRA-8556): it ranks by BM25 and reciprocal rank fusion where main
// weighed ts_rank_cd and the cosine onto one scale, so the order and the score of its rows are its
// own and are not compared, and it counts at most searchTotalCap matches. What is held:
//
//   - every hit got answers is of a kind the search asks for, and matches the query: the item's
//     search vector holds a lexeme of one of its words, or, for a query of conditions alone,
//     meets the conditions, and meets every condition the query writes (searchMustText);
//   - the total is main's, where main's is within the cap, and the cap where main's is past it: the
//     same filters and kinds narrow the matches both count;
//   - where both answers end on this page, the page holds main's hits, as a set.
func requirePresentAnswer(t *testing.T, ctx context.Context, database *store.Store, parameters searchParameters, got, want statementAnswer) {
	t.Helper()
	for _, item := range got.items {
		kind, _, _ := strings.Cut(item, "/")
		at := slices.Index(searchIndexedKinds[:], kind)
		if at < 0 || parameters.kinds&(1<<at) != 0 {
			t.Errorf("the page holds %s, of a kind the search leaves out (kinds %d)", item, parameters.kinds)
		}
	}
	reading := parameters.queryReading()
	var unmatched []string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(array_agg(x.item order by x.item), '{}')
		  from unnest($1::text[]) as x(item)
		 where not exists (
		       select from search_items s
		        where s.kind || '/' || s.id = x.item
		          and ($2 <> '' and s.search @@ websearch_to_tsquery('english', regexp_replace($2, '\s+', ' or ', 'g'))
		               or $2 = '' and $3 <> '')
		          and ($3 = '' or s.search @@ websearch_to_tsquery('english', $3)))`,
		got.items, strings.Join(reading.words, " "), searchMustText(parameters.text)).Scan(&unmatched); err != nil {
		t.Fatalf("read which hits of the page match the query: %v", err)
	}
	if len(unmatched) > 0 {
		t.Errorf("the page holds %v, which match no word of %q nor its conditions", unmatched, parameters.text)
	}
	switch {
	case want.total <= searchTotalCap && got.total != want.total:
		t.Errorf("total = %d, want main's %d: the same filters and kinds narrow the matches both count", got.total, want.total)
	case want.total > searchTotalCap && (got.total < searchTotalCap || got.total > want.total):
		t.Errorf("total = %d, want the cap of %d matches and at most main's %d", got.total, searchTotalCap, want.total)
	}
	end := int64(parameters.offset + parameters.limit)
	if got.reachable <= end && want.reachable <= end {
		gotItems, wantItems := slices.Sorted(slices.Values(got.items)), slices.Sorted(slices.Values(want.items))
		if !slices.Equal(gotItems, wantItems) {
			t.Errorf("the page holds %v, want main's hits %v: both answers end on it", gotItems, wantItems)
		}
	}
}

// bm25ReadOf is the bm25 read a search of parameters runs before its statement, as readBM25
// chooses it among the set's four forms.
func bm25ReadOf(parameters searchParameters) string {
	statements := parameters.kinds.statements()
	switch several, until := parameters.projectScope() == searchSeveralProjects, parameters.until != nil; {
	case several && until:
		return statements.bm25ReadSeveralUntil
	case several:
		return statements.bm25ReadSeveral
	case until:
		return statements.bm25ReadUntil
	}
	return statements.bm25Read
}

// bm25ReadPlan is the plan Postgres builds for the bm25 read of parameters (bm25ReadOf), sent as
// readBM25 sends it: under searchBM25ReadPlanSettings, which it rolls back after the read
// (searchBM25ReadPlanReset), and over pgx's simple protocol with its values written into its text
// (searchBM25ReadArguments), so the plan is the one a search's read takes. It is read under
// settings as well, set before the read's own, in a transaction of its own, after
// search_items_queue is drained (drainSearchItems).
func bm25ReadPlan(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, settings ...string) json.RawMessage {
	t.Helper()
	drainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's plan transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range append(slices.Clone(settings), searchBM25ReadPlanSettings) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+bm25ReadOf(parameters), searchBM25ReadArguments(parameters)...).Scan(&raw); err != nil {
		t.Fatalf("explain the bm25 read for %q: %v", parameters.text, err)
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanReset); err != nil {
		t.Fatalf("%s: %v", searchBM25ReadPlanReset, err)
	}
	return explaintest.OnePlan(t, raw)
}

// searchItemsPlanNode is what the bm25 plan assertions read of one plan node: the relation it
// reads, the index it reads it through and under which condition, and the ordering an ordered
// index scan carries.
type searchItemsPlanNode struct {
	NodeType  string                `json:"Node Type"`
	Relation  string                `json:"Relation Name"`
	Index     string                `json:"Index Name"`
	IndexCond string                `json:"Index Cond"`
	OrderBy   string                `json:"Order By"`
	Plans     []searchItemsPlanNode `json:"Plans"`
}

// searchItemsReads is every node of plan that reads search_items, each with the index it reads
// it through: a scan of the table names its own index, and a bitmap heap scan the indexes its
// bitmap index scans read (empty for a scan that reads the table through none).
func searchItemsReads(t testing.TB, plan json.RawMessage) []searchItemsPlanNode {
	t.Helper()
	var root searchItemsPlanNode
	if err := json.Unmarshal(plan, &root); err != nil {
		t.Fatalf("decode the plan tree: %v", err)
	}
	var reads []searchItemsPlanNode
	var walk func(node searchItemsPlanNode)
	walk = func(node searchItemsPlanNode) {
		if node.Relation == "search_items" {
			read := node
			if node.NodeType == "Bitmap Heap Scan" {
				var indexes []string
				var bitmaps func(searchItemsPlanNode)
				bitmaps = func(below searchItemsPlanNode) {
					if below.NodeType == "Bitmap Index Scan" {
						indexes = append(indexes, below.Index)
					}
					for _, child := range below.Plans {
						bitmaps(child)
					}
				}
				bitmaps(node)
				read.Index = strings.Join(indexes, ", ")
				// A bitmap that holds only rows search_items_search answered is a read through it,
				// whatever other index it is ANDed with (the kinds' search_items_pkey). The heap
				// scan's bitmap is its one child of a bitmap node; the others are the subplans of
				// its filter.
				for _, child := range node.Plans {
					switch child.NodeType {
					case "Bitmap Index Scan", "BitmapAnd", "BitmapOr":
						if throughSearchItemsSearch(child) {
							read.Index = searchItemsSearchIndex
						}
					}
				}
			}
			reads = append(reads, read)
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(root)
	return reads
}

// throughSearchItemsSearch says whether a bitmap holds only rows searchItemsSearchIndex answered:
// a Bitmap Index Scan of it does, a BitmapAnd does where any of its inputs does, and a BitmapOr
// where every one of its inputs does.
func throughSearchItemsSearch(bitmap searchItemsPlanNode) bool {
	switch bitmap.NodeType {
	case "Bitmap Index Scan":
		return bitmap.Index == searchItemsSearchIndex
	case "BitmapAnd":
		return slices.ContainsFunc(bitmap.Plans, throughSearchItemsSearch)
	case "BitmapOr":
		return len(bitmap.Plans) > 0 && !slices.ContainsFunc(bitmap.Plans, func(input searchItemsPlanNode) bool {
			return !throughSearchItemsSearch(input)
		})
	}
	return false
}

// requireBM25ReadThroughItsIndexes holds the plan of a bm25 read of a query with words
// (bm25ReadPlan) to the reads of search_items that rank by BM25, one for each list the read takes
// (searchBM25ReadSQL): an index scan of searchBM25Index for the body list and, where the search
// asks for a kind with a name (named), one of searchBM25NameIndex for the title list, each carrying
// the ordering it answers its matches in, which is the ranked top-k scan the read is a statement of
// its own for, and no other read of the table: the newest items a query of conditions alone reads
// are no read of a query with words.
func requireBM25ReadThroughItsIndexes(t testing.TB, name string, plan json.RawMessage, named bool) {
	t.Helper()
	want := []string{searchBM25Index}
	if named {
		want = append(want, searchBM25NameIndex)
	}
	reads := searchItemsReads(t, plan)
	var got []string
	for _, read := range reads {
		got = append(got, read.Index)
		if read.NodeType != "Index Scan" || !strings.Contains(read.OrderBy, "<@>") {
			t.Errorf("%s's bm25 read reads search_items by a %s of %q ordered by %q, want an Index Scan ordered by its BM25 score:\n%s",
				name, read.NodeType, read.Index, read.OrderBy, explaintest.Outline(t, plan))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%s's bm25 read reads search_items through %q, want %q, one ordered scan for each list:\n%s",
			name, got, want, explaintest.Outline(t, plan))
	}
}

// requireSearchItemsReadThroughTheCount holds the plan of a statement of the present to reading
// search_items through search_items_search, which is the capped count's index
// (searchBM25Totals), and through search_items_pkey by a hit's kind and id alone besides: the
// statement takes its keyword candidates from the bm25 read's answer, so no other read of the table
// belongs in it. The keyed read is the count's test of each fused hit the words do not match (an
// issue named by key alone, a meaning hit), and in a meaning statement the test of a meaning
// candidate against the query's conditions (searchBM25MeaningPage), one row each. It answers how
// many reads of the table the plan holds.
func requireSearchItemsReadThroughTheCount(t testing.TB, name string, plan json.RawMessage) int {
	t.Helper()
	reads := searchItemsReads(t, plan)
	for _, read := range reads {
		keyed := read.Index == "search_items_pkey" &&
			(read.NodeType == "Index Scan" || read.NodeType == "Index Only Scan") &&
			strings.Contains(read.IndexCond, "kind =") && strings.Contains(read.IndexCond, "id =")
		if read.Index != searchItemsSearchIndex && !keyed {
			t.Errorf("%s reads search_items by a %s of %q under %q, want it read through %s, the count's index, "+
				"or through search_items_pkey by a hit's kind and id:\n%s",
				name, read.NodeType, read.Index, read.IndexCond, searchItemsSearchIndex, explaintest.Outline(t, plan))
		}
	}
	return len(reads)
}

// searchItemsSearchIndex is the GIN index over search_items.search that the capped count reads
// (migration 20261208053704_search_items_search).
const searchItemsSearchIndex = "search_items_search"

// requirePresentSearchReads holds a search of the present for parameters to its reads of
// search_items: its bm25 read, explained under settings, to an ordered scan of each bm25 index it
// ranks by (requireBM25ReadThroughItsIndexes), and plan, its statement's, to reading the table
// through the count and keyed lookups alone (requireSearchItemsReadThroughTheCount). name says
// which search the plans are of, in a failure.
func requirePresentSearchReads(t testing.TB, ctx context.Context, database *store.Store, name string, parameters searchParameters,
	plan json.RawMessage, settings ...string) {
	t.Helper()
	requireBM25ReadThroughItsIndexes(t, name, bm25ReadPlan(t, ctx, database, parameters, settings...),
		searchBM25NamedKinds(parameters.kinds.candidateKinds()) > 0) // searchNoKind reads every kind's candidates
	if requireSearchItemsReadThroughTheCount(t, name, plan) == 0 {
		t.Errorf("%s reads search_items nowhere, so its count reads no match:\n%s", name, explaintest.Outline(t, plan))
	}
}
