package embedqueue

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func TestCoverageFetchesNoWindowRowByRowWhileTheStatisticsLagTheVisibilityMap(t *testing.T) {
	t.Parallel()
	database := openSmallCoverageCorpus(t)
	ctx := context.Background()
	recordOnce(t, database)
	mustMaintain(t, database.Pool, `vacuum (analyze) embeddings`)
	var vacuumed float64
	if err := database.Pool.QueryRow(ctx, coverageVisibleShare).Scan(&vacuumed); err != nil {
		t.Fatalf("read the share of embeddings the statistics record as all-visible: %v", err)
	}
	if vacuumed < 0.99 {
		t.Fatalf("the statistics record %.3f of embeddings as all-visible after its vacuum; the test needs every page", vacuumed)
	}

	mustExec(t, database.Pool, updateOneRowOfPages("where ((ctid::text::point)[0])::int % 2 = 0"))
	mustMaintain(t, database.Pool, `analyze embeddings`)
	var recorded float64
	if err := database.Pool.QueryRow(ctx, coverageVisibleShare).Scan(&recorded); err != nil {
		t.Fatalf("read the share of embeddings the statistics record as all-visible: %v", err)
	}
	if recorded < laggingVisibleShare {
		t.Fatalf("the statistics record %.3f of embeddings as all-visible after half its pages were written; the test needs at least %g (laggingVisibleShare)",
			recorded, laggingVisibleShare)
	}
	mustExec(t, database.Pool, updateOneRowOfPages("where ((ctid::text::point)[0])::int % 2 = 1"))

	var windows int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where `+windowItems).Scan(&windows); err != nil {
		t.Fatalf("count the window rows: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the recount's window statement's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := planCoverage(ctx, tx); err != nil {
		t.Fatalf("plan the recount's window statement as the recount does: %v", err)
	}
	group := recountWindowGroup(t)
	var raw []byte
	if err := tx.QueryRow(ctx, `explain (analyze, format json) `+group.statement, group.kinds).Scan(&raw); err != nil {
		t.Fatalf("explain the recount's window statement: %v", err)
	}
	explained := explaintest.OnePlan(t, raw)
	var fetched float64
	var rowByRow []string
	for _, node := range explaintest.Nodes(t, explained) {
		if node.Relation != "embeddings" || (node.Index != windowEmbeddedIndex && node.Index != windowUnembeddedIndex) {
			continue
		}
		switch node.Type {
		case "Index Only Scan":
			fetched += node.HeapFetches
		case "Index Scan":
			fetched += node.Rows * node.Loops
			rowByRow = append(rowByRow, node.Index)
		}
	}
	if fetched*2 > float64(windows) {
		t.Errorf("with no page of embeddings all-visible and the statistics recording %.3f, the recount's window statement made %.0f heap fetches, one row version at a time, to count %d window rows (plain index scans: %v):\n%s",
			recorded, fetched, windows, rowByRow, explained)
	}
}
