package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The count of an issue's Referenced by list on the details surface (ReferencedByCount) reads
// block_refs for graph_edges' tuple arm by each tuple's block, as the view's probe reads it since
// migration 20261218043224. Over the probe fixture (seedBlockRefProbe), whose issue 1,700 blocks
// mention, each block holding six more links among 3,500 other targets, every scan of block_refs
// that the probe makes (projectedAlias) reads block_refs_node_address keyed by the block's node,
// and none reads block_refs_to_source, in the plan Postgres builds for the statement's values and
// in its generic plan (explaintest.PlanCacheModes). A probe that tests all five columns in one
// condition, as that migration's down file states it again, is read as a BitmapAnd of
// block_refs_node_address and of block_refs_to_source keyed by the tuple's target, so each of the
// N tuples into the issue reads all N links into it.
func TestTheReferencedByCountReadsEachBlockLinkByItsBlock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBlockRefProbe(t, ctx, database.Pool)
	reader := referencedByReader{"alice, who reads PROBE", model.Actor{Kind: "user", ID: "alice"},
		model.Viewer{Person: "alice", Open: true, Sees: []string{"PROBE"}}}
	recorder := &statementRecorder{Queryer: database.Pool}
	count, err := ReferencedByCount(ctx, recorder, reader.who, referencedByQueryFor("PROBE-1", ReferencedByDetails, reader))
	if err != nil {
		t.Fatalf("count the list of PROBE-1: %v", err)
	}
	if count != probeIssueCiters {
		t.Fatalf("the count of PROBE-1's list is %d; the fixture's %d blocks mention it once each", count, probeIssueCiters)
	}
	if len(recorder.statements) != 1 {
		t.Fatalf("ReferencedByCount sent %d statements, want its one", len(recorder.statements))
	}
	statement := explaintest.Statement{SQL: recorder.statements[0].sql, Args: recorder.statements[0].args}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
		var probes, astray []string
		ran := false
		read := func(scan, index explaintest.Node) {
			described := fmt.Sprintf("%s for the block_refs scan %s (alias %s), %.0f loops, under `%s`", index, scan.Type, scan.Alias, index.Loops, index.IndexCond)
			probes = append(probes, described)
			ran = ran || index.Loops > 0
			if index.Index != "block_refs_node_address" || !strings.Contains(index.IndexCond, "node_address") {
				astray = append(astray, described)
			}
		}
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation == "block_refs" && projectedAlias.MatchString(node.Alias) && node.Type != "Bitmap Heap Scan" {
				read(node, node)
			}
		}
		for _, scan := range explaintest.BitmapHeapScans(t, plan, "block_refs") {
			if !projectedAlias.MatchString(scan.Scan.Alias) {
				continue
			}
			for _, index := range scan.BitmapIndexScans {
				read(scan.Scan, index)
			}
		}
		t.Logf("under %s, the count's probe of block_refs reads:\n  %s", mode, strings.Join(probes, "\n  "))
		if !ran {
			t.Errorf("under %s, the count's plan runs no scan of block_refs as the tuple arm's probe (alias projected), so the test judges none:\n%s",
				mode, explaintest.Outline(t, plan))
		}
		if len(astray) > 0 {
			t.Errorf("under %s, the count's probe reads block_refs other than through block_refs_node_address keyed by the block's node:\n  %s",
				mode, strings.Join(astray, "\n  "))
		}
	}
}
