package refs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A readable risk placed on a block of a readable document, where the block is reserved for alice
// and the document's third version removed it, is pinned to that block at the document's second
// version for alice alone. Every other reader's whole read of the issue the risk cites, pages of
// both surfaces and node reads give the risk no parent and no parent version.
func TestAReadableRiskOnAReservedRemovedBlockIsPinnedForItsAuthorAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-10", "ACME-101"} {
		s.issue(key, nil, s.at(0))
	}
	const block, risk = "ACME-101/kept-md#b1", "55555555-5555-4555-8555-555555555610"
	document, _ := s.indexedDocument("ACME-101", "kept-md", s.at(40), "A note reserved for alice.\n")
	if address := s.blockNode(document, "b1"); address != block {
		t.Fatalf("the document's first block is %s; the seed means %s", address, block)
	}
	s.reserveBlock(document, "b1")
	s.indexedBlockLinks(document, 2, s.at(41), "A note reserved for alice, changed.\n")
	s.indexedBlockLinks(document, 3, s.at(42))
	s.placedRisk(risk, block, "ACME-10", 43)
	s.commit()

	ctx := context.Background()
	riskRow := func(t *testing.T, what string, edges []Edge) model.GraphNode {
		t.Helper()
		for _, edge := range edges {
			if edge.Node.Kind == graphstore.KindRisk && edge.Node.ID == risk {
				return edge.Node
			}
		}
		t.Fatalf("%s of ACME-10 holds no row from the risk %s", what, risk)
		return model.GraphNode{}
	}
	pinned := &model.NodeParent{Kind: BlockNodeKind, ID: block, Ref: "dispatch://ACME-101/artifact/kept-md#b-b1@v2"}
	for _, read := range []struct {
		reader  referencedByReader
		parent  *model.NodeParent
		version int
	}{
		{referencedByAlice, pinned, 2},
		{referencedByAllAlice, pinned, 2},
		{referencedByBob, nil, 0},
		{referencedByAllBob, nil, 0},
	} {
		t.Run(read.reader.name, func(t *testing.T) {
			who := read.reader.who
			who.Viewer = &read.reader.viewer
			requirePin := func(what string, node model.GraphNode) {
				t.Helper()
				switch got, want := node.Parent, read.parent; {
				case want == nil && got != nil:
					t.Errorf("%s gives the risk the parent %+v, want none", what, *got)
				case want != nil && got == nil:
					t.Errorf("%s gives the risk no parent, want %+v", what, *want)
				case want != nil && (got.Kind != want.Kind || got.ID != want.ID || got.Ref != want.Ref):
					t.Errorf("%s gives the risk the parent %+v, want %+v", what, *got, *want)
				}
				switch got := node.ParentVersion; {
				case read.version == 0 && got != nil:
					t.Errorf("%s gives the risk the parent version %d, want none", what, *got)
				case read.version != 0 && got == nil:
					t.Errorf("%s gives the risk no parent version, want %d", what, read.version)
				case read.version != 0 && *got != read.version:
					t.Errorf("%s gives the risk the parent version %d, want %d", what, *got, read.version)
				}
			}

			edges, err := Edges(ctx, database.Pool, who, Query{Origins: referencedByOrigins, Direction: "in", Kind: graphstore.KindIssue, ID: "ACME-10"})
			if err != nil {
				t.Fatalf("read the whole list of ACME-10: %v", err)
			}
			requirePin("the whole read", riskRow(t, "the whole read", edges))
			for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
				what := "the first page of the " + string(surface) + " surface"
				page, err := ReferencedByRows(ctx, database.Pool, who, referencedByQueryFor("ACME-10", surface, read.reader), 0, 20)
				if err != nil {
					t.Fatalf("read %s of ACME-10: %v", what, err)
				}
				requirePin(what, riskRow(t, what, page.Edges))
			}
			node, found, err := Node(ctx, database.Pool, who, graphstore.KindRisk, risk, true)
			if err != nil || !found {
				t.Fatalf("read the risk %s: found %t, error %v", risk, found, err)
			}
			requirePin("the node read", node)
			target := Target{Kind: graphstore.KindRisk, ID: risk}
			batch, err := Nodes(ctx, database.Pool, who, []Target{target})
			if err != nil {
				t.Fatalf("read the risk %s in a batch: %v", risk, err)
			}
			batched, held := batch[target]
			if !held {
				t.Fatalf("the batched node read omits the risk %s", risk)
			}
			requirePin("the batched node read", batched)
		})
	}
}
