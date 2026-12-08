package api

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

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
		got.items, strings.Join(reading.words, " "), searchMustText(parameters.text, reading)).Scan(&unmatched); err != nil {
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
// search_items through search_items_search alone, which is the capped count's index
// (searchBM25Totals): the statement takes its keyword candidates from the bm25 read's answer, so
// no other read of the table belongs in it. A meaning statement's count also tests each fused hit
// that matches no word (searchBM25Totals' meaning-only count), one row each, so meaning allows an
// index scan of search_items_pkey keyed by the hit's kind and id besides. It answers how many reads
// of the table the plan holds.
func requireSearchItemsReadThroughTheCount(t testing.TB, name string, plan json.RawMessage, meaning bool) int {
	t.Helper()
	reads := searchItemsReads(t, plan)
	for _, read := range reads {
		keyed := meaning && read.Index == "search_items_pkey" &&
			(read.NodeType == "Index Scan" || read.NodeType == "Index Only Scan") &&
			strings.Contains(read.IndexCond, "kind =") && strings.Contains(read.IndexCond, "id =")
		if read.Index != searchItemsSearchIndex && !keyed {
			t.Errorf("%s reads search_items by a %s of %q under %q, want it read through %s alone, the count's index, "+
				"or for a meaning statement through search_items_pkey by a hit's kind and id:\n%s",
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
// ranks by (requireBM25ReadThroughItsIndexes), and plan, its statement's, a meaning statement's
// where meaning, to reading the table through the count alone
// (requireSearchItemsReadThroughTheCount). name says which search the plans are of, in a failure.
func requirePresentSearchReads(t testing.TB, ctx context.Context, database *store.Store, name string, parameters searchParameters,
	plan json.RawMessage, meaning bool, settings ...string) {
	t.Helper()
	requireBM25ReadThroughItsIndexes(t, name, bm25ReadPlan(t, ctx, database, parameters, settings...),
		searchBM25NamedKinds(parameters.kinds.candidateKinds()) > 0) // searchNoKind reads every kind's candidates
	if requireSearchItemsReadThroughTheCount(t, name, plan, meaning) == 0 {
		t.Errorf("%s reads search_items nowhere, so its count reads no match:\n%s", name, explaintest.Outline(t, plan))
	}
}
