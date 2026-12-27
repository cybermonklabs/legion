package refs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A reasoning node placed on a document block is read through the endpoint its placement names
// and the rows that hold that endpoint now, at coalesce(node_address, node_id). Each list cites a
// risk and a lens placed on one endpoint and a finding of that lens placed on the lens:
//
//   - ACME-2: a readable document holds the endpoint, and a document reserved for alice that moved
//     away without being indexed again still holds it too. Bob gets the readable block as the
//     parent of the risk and the lens, and its document's issue key for all three.
//   - ACME-3: as ACME-2, but the reserved document was indexed again after it moved, so only its
//     legacy node id is the endpoint's. Bob gets the same.
//   - ACME-4: a readable document moved away and was indexed again, so only its legacy node id is
//     the endpoint's, and the block that holds the endpoint now is reserved for alice. Bob gets no
//     parent and no issue key; alice, who may read both, gets the block of the document that moved
//     away, as main names it, and the issue key of the document at the endpoint's address.
//   - ACME-6: only a document reserved for alice holds the endpoint, and the readable document at
//     the endpoint's address holds no block there and never removed one. Bob gets no parent and no
//     issue key.
//   - ACME-7: no row holds the endpoint, and the readable document at its address holds no block.
//     Bob gets no parent and that document's issue key.
//
// The finding's parent is its lens for every reader.
func TestAPlacementIsReadThroughTheRowsThatHoldItsEndpointNow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-2", "ACME-21", "ACME-22", "ACME-3", "ACME-31", "ACME-32", "ACME-4", "ACME-41", "ACME-42",
		"ACME-6", "ACME-61", "ACME-62", "ACME-7", "ACME-71"} {
		s.issue(key, nil, s.at(0))
	}

	coHolder, _ := s.indexedDocument("ACME-21", "co-md", s.at(1), "A note reserved for alice.\n")
	s.moveDocument(coHolder, "ACME-22")
	s.reserveDocument(coHolder)
	s.indexedDocument("ACME-21", "co-md", s.at(2), "A readable note.\n")

	collided, _ := s.indexedDocument("ACME-31", "legacy-md", s.at(3), "A note reserved for alice.\n")
	s.moveDocument(collided, "ACME-32")
	s.indexedBlockLinks(collided, 2, s.at(4), "A note reserved for alice, indexed again.\n")
	s.reserveDocument(collided)
	s.indexedDocument("ACME-31", "legacy-md", s.at(5), "A readable note.\n")

	moved, _ := s.indexedDocument("ACME-41", "named-md", s.at(6), "A readable note that moved.\n")
	s.moveDocument(moved, "ACME-42")
	s.indexedBlockLinks(moved, 2, s.at(7), "A readable note that moved, indexed again.\n")
	holding, _ := s.indexedDocument("ACME-41", "named-md", s.at(8), "A note reserved for alice.\n")
	s.reserveBlock(holding, "b1")

	held, _ := s.indexedDocument("ACME-61", "held-md", s.at(9), "A note reserved for alice.\n")
	s.moveDocument(held, "ACME-62")
	s.reserveDocument(held)
	s.document("ACME-61", "held-md", s.at(10))

	s.document("ACME-71", "empty-md", s.at(11))

	type placedNodes struct{ risk, lens, finding string }
	lists := []struct {
		issue, address string
		nodes          placedNodes
		bob, alice     *model.NodeParent
		bobKey         string
		aliceKey       string
	}{
		{issue: "ACME-2", address: "ACME-21/co-md#b1", nodes: placedNodes{risk: "55555555-5555-4555-8555-555555555721", lens: "55555555-5555-4555-8555-555555555722"},
			bob: &model.NodeParent{Kind: BlockNodeKind, ID: "ACME-21/co-md#b1", Ref: "dispatch://ACME-21/artifact/co-md#b-b1"}, bobKey: "ACME-21"},
		{issue: "ACME-3", address: "ACME-31/legacy-md#b1", nodes: placedNodes{risk: "55555555-5555-4555-8555-555555555731", lens: "55555555-5555-4555-8555-555555555732"},
			bob: &model.NodeParent{Kind: BlockNodeKind, ID: "ACME-31/legacy-md#b1", Ref: "dispatch://ACME-31/artifact/legacy-md#b-b1"}, bobKey: "ACME-31"},
		{issue: "ACME-4", address: "ACME-41/named-md#b1", nodes: placedNodes{risk: "55555555-5555-4555-8555-555555555741", lens: "55555555-5555-4555-8555-555555555742"},
			alice: &model.NodeParent{Kind: BlockNodeKind, ID: "ACME-41/named-md#b1", Ref: "dispatch://ACME-42/artifact/named-md#b-b1"}, aliceKey: "ACME-41"},
		{issue: "ACME-6", address: "ACME-61/held-md#b1", nodes: placedNodes{risk: "55555555-5555-4555-8555-555555555761", lens: "55555555-5555-4555-8555-555555555762"}},
		{issue: "ACME-7", address: "ACME-71/empty-md#b1", nodes: placedNodes{risk: "55555555-5555-4555-8555-555555555771", lens: "55555555-5555-4555-8555-555555555772"},
			bobKey: "ACME-71"},
	}
	storedFinding := StoredKindOf(graphstore.KindLensBlock)
	for at := range lists {
		list := &lists[at]
		list.nodes.finding = graphstore.FindingID(list.nodes.lens, "f1")
		minute := 20 + at
		s.placedRisk(list.nodes.risk, list.address, list.issue, minute)
		s.storeNode(graphstore.KindLens, list.nodes.lens, "ACME", s.at(minute))
		s.storeTuple(graphstore.KindLens, list.nodes.lens, graphstore.TuplePartOf, BlockNodeKind, list.address, s.at(minute))
		s.mention(graphstore.KindLens, list.nodes.lens, list.issue, s.at(minute))
		s.storeNode(storedFinding, list.nodes.finding, "ACME", s.at(minute))
		s.storeTuple(storedFinding, list.nodes.finding, graphstore.TuplePartOf, graphstore.KindLens, list.nodes.lens, s.at(minute))
		s.mention(graphstore.KindLensBlock, list.nodes.finding, list.issue, s.at(minute))
	}
	s.commit()

	type readerAnswer struct {
		reader referencedByReader
		parent *model.NodeParent
		key    string
	}
	ctx := context.Background()
	for _, list := range lists {
		readers := []readerAnswer{{referencedByBob, list.bob, list.bobKey}, {referencedByAllBob, list.bob, list.bobKey}}
		if list.alice != nil {
			readers = append(readers, readerAnswer{referencedByAlice, list.alice, list.aliceKey})
		}
		for _, read := range readers {
			for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
				t.Run(list.issue+"/"+read.reader.name+"/"+string(surface), func(t *testing.T) {
					who := read.reader.who
					who.Viewer = &read.reader.viewer
					page, err := ReferencedByRows(ctx, database.Pool, who, referencedByQueryFor(list.issue, surface, read.reader), 0, 20)
					if err != nil {
						t.Fatalf("read the first page of %s: %v", list.issue, err)
					}
					lensParent := &model.NodeParent{Kind: graphstore.KindLens, ID: list.nodes.lens, Ref: StoreRef(graphstore.KindLens, list.nodes.lens)}
					for _, placed := range []struct {
						kind, id string
						parent   *model.NodeParent
					}{
						{graphstore.KindRisk, list.nodes.risk, read.parent},
						{graphstore.KindLens, list.nodes.lens, read.parent},
						{graphstore.KindLensBlock, list.nodes.finding, lensParent},
					} {
						var node *model.GraphNode
						for index := range page.Edges {
							if candidate := &page.Edges[index].Node; candidate.Kind == placed.kind && candidate.ID == placed.id {
								node = candidate
							}
						}
						if node == nil {
							t.Fatalf("the page omits the readable %s %s", placed.kind, placed.id)
						}
						switch got, want := node.Parent, placed.parent; {
						case want == nil && got != nil:
							t.Errorf("the %s has parent %+v, want none", placed.kind, *got)
						case want != nil && (got == nil || got.Kind != want.Kind || got.ID != want.ID || got.Ref != want.Ref):
							t.Errorf("the %s has parent %+v, want %+v", placed.kind, got, *want)
						}
						if node.ParentVersion != nil {
							t.Errorf("the %s has parent version %d, want none", placed.kind, *node.ParentVersion)
						}
						switch got := node.IssueKey; {
						case read.key == "" && got != nil:
							t.Errorf("the %s has issue key %s, want none", placed.kind, *got)
						case read.key != "" && (got == nil || *got != read.key):
							t.Errorf("the %s has issue key %v, want %s", placed.kind, got, read.key)
						}
					}
				})
			}
		}
	}
}
