package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// The total of a search of the present reads the search_items row of no hit that the bm25 read
// holds (searchBM25Totals): each candidate of the read matched the question's words and met its
// conditions in the same transaction, so its row needs no second read. Three issues hold the word
// and none is named by key, so every fused hit of the keyword statement is a row of the read, and
// the total's probe, the one read of search_items a keyword statement of the present plans outside
// its capped count (requireSearchItemsReadThroughTheCount), runs for none of them, by whatever
// path the planner reads the table. A total that probed every fused hit read a row for each, 998
// of them and 4,145 pages on the recipe's fixture cold.
func TestTheTotalReadsNoRowOfAHitTheBM25ReadHolds(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createInteractionIssue(t, handler, "PROBE", "Astrolabe calibration", "The astrolabe measures altitude.\n")
	for _, title := range []string{"Astrolabe repair", "Astrolabe storage"} {
		createSearchIssue(t, handler, "PROBE", title, "The astrolabe measures altitude.\n")
	}
	ctx := context.Background()
	drainSearchItems(t, ctx, database)
	parameters := searchParameters{text: "astrolabe", limit: searchDefaultLimit, viewer: everyProjectViewer}
	arguments := presentKeywordArguments(t, ctx, database, parameters)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatalf("disable sequential scans: %v", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, format json) "+parameters.kinds.statements().keyword, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the keyword statement of the present: %v", err)
	}
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
	inCount := map[int]bool{}
	fused := -1.0
	for at, node := range nodes {
		switch node.SubplanName {
		case "CTE fused":
			fused = node.Rows
		case "CTE counted":
			for _, child := range explaintest.Subtree(nodes, at) {
				inCount[child] = true
			}
		}
	}
	probes := 0
	for at, node := range nodes {
		if node.Relation != "search_items" || inCount[at] {
			continue
		}
		probes++
		if node.Loops > 0 {
			t.Errorf("the total read search_items %g time(s), want never: every fused hit is a row of the bm25 read: %s",
				node.Loops, node.String())
		}
	}
	if fused < 3 || probes == 0 {
		t.Fatalf("the statement fused %g hits and plans %d reads of search_items outside the count, want the three issues that "+
			"hold the word and the total's probe, or this test reads nothing:\n%s", fused, probes, raw)
	}
}
