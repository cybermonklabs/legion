package refs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A reasoning node placed on a block the reader may not read decides nothing about the parent of
// another node of its kind that the reader reads. ACME-1 is cited by two risks and ACME-2 by two
// lenses. In each list, one node is placed on the block a readable document holds under the
// address it had before it moved to another issue. The other is placed on a block, reserved for
// alice, of a document that stays. Alice reads both blocks, so her whole read places each lens
// on two blocks and gives the lens on the moved block no parent. Bob may not read the reserved
// block. His whole read and his pages of both surfaces give each node on the moved block that
// block, as they give it with no other node of its kind placed, and each node on the reserved
// block no parent.
func TestAPlacementOnABlockTheReaderMayNotReadDecidesNoOtherPlacementsParent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-1", "ACME-2", "ACME-11", "ACME-12", "ACME-13"} {
		s.issue(key, nil, s.at(0))
	}
	const movedBlock, staysBlock = "ACME-11/moved-md#b1", "ACME-13/stays-md#b1"
	const riskOnMoved, riskOnStays = "55555555-5555-4555-8555-555555555561", "55555555-5555-4555-8555-555555555562"
	const lensOnMoved, lensOnStays = "55555555-5555-4555-8555-555555555571", "55555555-5555-4555-8555-555555555572"
	moved, _ := s.indexedDocument("ACME-11", "moved-md", s.at(1), "A moved note.\n")
	s.moveDocument(moved, "ACME-12")
	stays, _ := s.indexedDocument("ACME-13", "stays-md", s.at(2), "A note that stays.\n")
	for document, block := range map[string]string{moved: movedBlock, stays: staysBlock} {
		if address := s.blockNode(document, "b1"); address != block {
			t.Fatalf("the first block of %s is %s; the seed means %s", document, address, block)
		}
	}
	s.reserveBlock(stays, "b1")
	s.placedRisk(riskOnMoved, movedBlock, "ACME-1", 10)
	s.placedRisk(riskOnStays, staysBlock, "ACME-1", 11)
	for _, placed := range []struct {
		lens, block string
		minute      int
	}{{lensOnMoved, movedBlock, 12}, {lensOnStays, staysBlock, 13}} {
		s.storeNode(graphstore.KindLens, placed.lens, "ACME", s.at(placed.minute))
		s.storeTuple(graphstore.KindLens, placed.lens, graphstore.TuplePartOf, BlockNodeKind, placed.block, s.at(placed.minute))
		s.mention(graphstore.KindLens, placed.lens, "ACME-2", s.at(placed.minute))
	}
	s.commit()

	ctx := context.Background()
	nodeOf := func(t *testing.T, what string, edges []Edge, kind, id string) model.GraphNode {
		t.Helper()
		for _, edge := range edges {
			if edge.Node.Kind == kind && edge.Node.ID == id {
				return edge.Node
			}
		}
		t.Fatalf("%s holds no row from the %s %s", what, kind, id)
		return model.GraphNode{}
	}
	wholeRead := func(t *testing.T, who model.Actor, issue string) []Edge {
		t.Helper()
		edges, err := Edges(ctx, database.Pool, who, Query{Origins: referencedByOrigins, Direction: "in", Kind: graphstore.KindIssue, ID: issue})
		if err != nil {
			t.Fatalf("read the whole list of %s: %v", issue, err)
		}
		return edges
	}

	alice := referencedByAlice.who
	alice.Viewer = &referencedByAlice.viewer
	aliceRead := wholeRead(t, alice, "ACME-2")
	if parent := nodeOf(t, "alice's whole read of ACME-2", aliceRead, graphstore.KindLens, lensOnMoved).Parent; parent != nil {
		t.Fatalf("alice's whole read gives the lens on the moved block the parent %+v; the seed means none, its kind placed on two blocks she reads", *parent)
	}
	if nodeOf(t, "alice's whole read of ACME-2", aliceRead, graphstore.KindLens, lensOnStays).Parent == nil {
		t.Fatal("alice's whole read gives the lens on the reserved block no parent; the seed means that block")
	}

	movedParent := model.NodeParent{Kind: BlockNodeKind, ID: movedBlock, Ref: "dispatch://ACME-12/artifact/moved-md#b-b1"}
	for _, reader := range []referencedByReader{referencedByBob, referencedByAllBob} {
		t.Run(reader.name, func(t *testing.T) {
			who := reader.who
			who.Viewer = &reader.viewer
			for _, list := range []struct{ issue, kind, onMoved, onStays string }{
				{"ACME-1", graphstore.KindRisk, riskOnMoved, riskOnStays},
				{"ACME-2", graphstore.KindLens, lensOnMoved, lensOnStays},
			} {
				requireParents := func(what string, edges []Edge) {
					t.Helper()
					placed := nodeOf(t, what, edges, list.kind, list.onMoved)
					if got := placed.Parent; got == nil || got.Kind != movedParent.Kind || got.ID != movedParent.ID || got.Ref != movedParent.Ref {
						t.Errorf("%s gives the %s on the moved block the parent %+v, want %+v", what, list.kind, got, movedParent)
					}
					if placed.ParentVersion != nil {
						t.Errorf("%s gives the %s on the moved block the parent version %d, want none", what, list.kind, *placed.ParentVersion)
					}
					hidden := nodeOf(t, what, edges, list.kind, list.onStays)
					if hidden.Parent != nil {
						t.Errorf("%s gives the %s on the reserved block the parent %+v, want none", what, list.kind, *hidden.Parent)
					}
					if hidden.ParentVersion != nil {
						t.Errorf("%s gives the %s on the reserved block the parent version %d, want none", what, list.kind, *hidden.ParentVersion)
					}
				}
				requireParents("the whole read of "+list.issue, wholeRead(t, who, list.issue))
				for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
					what := "the first page of the " + string(surface) + " surface of " + list.issue
					page, err := ReferencedByRows(ctx, database.Pool, who, referencedByQueryFor(list.issue, surface, reader), 0, 20)
					if err != nil {
						t.Fatalf("read %s: %v", what, err)
					}
					requireParents(what, page.Edges)
				}
			}
		})
	}
}
