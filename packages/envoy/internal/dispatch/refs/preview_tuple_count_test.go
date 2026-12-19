package refs

import (
	"context"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// previewTupleCount is the statement a seeded preview runs with psql for each issue of its
// stand-in project, `psql -v key=<key> -f` this file from the checkout, to print how many tuples
// graph_edges' tuple arm sorts for the issue.
const previewTupleCount = "testdata/preview-tuple-count.sql"

// The statement of testdata/preview-tuple-count.sql, with the issue's key bound where psql binds
// :'key', answers the number of tuples graph_edges' tuple arm sorts for an issue: on an issue that
// tuples of the arm's kinds point at - block links, one of them asserted and then retracted, a
// lens's and a run's part_of - beside tuples of kinds the arm's filter leaves out - a block's
// part_of, a comment's mention, a session's part_of - and tuples into another issue, it answers
// the number of tuples the test wrote of the arm's kinds into the issue, and the number of rows
// the scan of graph_tuples under the arm's sort reads in the plan of the view's read of the issue,
// run.
func TestThePreviewTupleCountIsTheTuplesTheEdgeReadSorts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	raw, err := os.ReadFile(previewTupleCount)
	if err != nil {
		t.Fatal(err)
	}
	statement := strings.ReplaceAll(string(raw), ":'key'", "$1::text")
	if !strings.Contains(statement, "$1::text") {
		t.Fatalf("%s binds no :'key', the issue's key psql binds:\n%s", previewTupleCount, raw)
	}

	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "CORE")
	kept := 0
	write := func(fromKind, fromID, kind, toID string, asserted, arms bool) {
		execFixture(t, seed.tx, "write "+fromKind+" "+fromID+" -"+kind+"-> "+toID, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, 'issue', $4, now(), '{"kind":"user","id":"alice"}', 0, $5)`, fromKind, fromID, kind, toID, asserted)
		if arms && toID == "CORE-1" {
			kept++
		}
	}
	for _, block := range []string{"CORE/notes#b1", "CORE/notes#b2", "CORE/plan#b1"} {
		write(BlockNodeKind, block, "mentions", "CORE-1", true, true)
	}
	write(BlockNodeKind, "CORE/plan#b1", "mentions", "CORE-1", false, true)
	write(graphstore.KindLens, "11111111-1111-4111-8111-111111111111", graphstore.TuplePartOf, "CORE-1", true, true)
	write(graphstore.KindInteraction, "22222222-2222-4222-8222-222222222222", graphstore.TuplePartOf, "CORE-1", true, true)
	write(BlockNodeKind, "CORE/notes#b3", graphstore.TuplePartOf, "CORE-1", true, false)
	write(graphstore.KindComment, "33333333-3333-4333-8333-333333333333", "mentions", "CORE-1", true, false)
	write(graphstore.KindSession, "session-1", graphstore.TuplePartOf, "CORE-1", true, false)
	write(BlockNodeKind, "CORE/notes#b1", "mentions", "CORE-2", true, true)
	seed.commit()
	if _, err := database.Pool.Exec(ctx, "analyze graph_tuples"); err != nil {
		t.Fatalf("analyze graph_tuples: %v", err)
	}

	var counted int
	if err := database.Pool.QueryRow(ctx, statement, "CORE-1").Scan(&counted); err != nil {
		t.Fatalf("run %s for CORE-1: %v", previewTupleCount, err)
	}
	if counted != kept {
		t.Errorf("%s answers %d tuples for CORE-1; the test wrote %d of the tuple arm's kinds into it", previewTupleCount, counted, kept)
	}
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool,
		`select * from graph_edges where to_kind = 'issue' and to_id = $1`, []string{"set local jit = off"}, "CORE-1")
	sorted, scans := 0.0, 0
	for _, node := range explaintest.Nodes(t, plan) {
		// The tuple arm's scan is the one read of graph_tuples whose filter names in_document,
		// which no other arm's does.
		if node.Relation == "graph_tuples" && strings.Contains(node.Filter+node.IndexCond, "in_document") {
			sorted += node.Rows * node.Loops
			scans++
		}
	}
	if scans == 0 {
		t.Fatalf("the view's read of CORE-1 reads graph_tuples through no scan whose filter names in_document:\n%s", explaintest.Outline(t, plan))
	}
	if int(math.Round(sorted)) != counted {
		t.Errorf("the tuple arm's scan reads %g tuples for CORE-1 and %s answers %d:\n%s", sorted, previewTupleCount, counted, explaintest.Outline(t, plan))
	}
}
