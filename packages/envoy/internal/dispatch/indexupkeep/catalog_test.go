package indexupkeep

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestAGraphDroppedBetweenTheCatalogScanAndItsSizeReadReadsSizeZero: the catalog read finds a named
// table's graphs and reads each one's size in the same statement. A graph that a concurrent swap
// drops between the two, as a running rebuild's own swap does beside a pass, has no size by then;
// the read takes its size as 0 and goes on. The test reads through a repeatable-read transaction
// whose snapshot it took before it dropped one graph: the statement's scan of the catalog still
// finds that graph, and pg_relation_size, which looks the relation up in the catalog as it now
// stands, finds it gone. The control, before the drop, reads both graphs' sizes above 0.
func TestAGraphDroppedBetweenTheCatalogScanAndItsSizeReadReadsSizeZero(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.dropped")})
	h.graphTable("dropped", false, "a", "all")
	scan, err := h.connect().BeginTx(h.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = scan.Rollback(context.Background()) }()
	sizes := func(when string) map[string]int64 {
		t.Helper()
		catalog, err := h.upkeep.readCatalog(h.ctx, scan, nil)
		if err != nil {
			t.Fatalf("%s the catalog read answered %v, want the named table's graphs", when, err)
		}
		table, ok := catalog["public.dropped"]
		if !ok {
			t.Fatalf("%s the catalog read holds no public.dropped: %v", when, catalog)
		}
		read := map[string]int64{}
		for _, graph := range table.graphs {
			read[graph.name] = graph.size
		}
		return read
	}
	if before := sizes("before the drop"); len(before) != 2 || before["dropped_a"] <= 0 || before["dropped_all"] <= 0 {
		t.Fatalf("control: before the drop the catalog read the graph sizes %v, want both above 0", before)
	}
	h.exec(`drop index dropped_a`)
	if after := sizes("after the drop"); len(after) != 2 || after["dropped_a"] != 0 || after["dropped_all"] <= 0 {
		t.Errorf("after the drop the catalog read under the earlier snapshot the graph sizes %v, want dropped_a at 0 and dropped_all above 0", after)
	}
}
