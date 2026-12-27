package refs

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() {
	readsWithoutAViewer["DocumentBlockTexts"] = nodeDetail + " - a page's excerpt reads the whole text of each document block by " +
		"its document and block id, the identity of the node the page's node read already resolved for its reader"
}

type partsCase struct{ name, issue string }

type partsSeed struct {
	database *store.Store
	items    []referencedByItem
	cases    []partsCase
}

func requirePartsAnswerR3(t *testing.T, seed partsSeed) {
	t.Helper()
	ctx := context.Background()
	for _, read := range seed.cases {
		for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
			t.Run(read.name+"/"+reader.name, func(t *testing.T) {
				query := referencedByQueryFor(read.issue, ReferencedByHeader, reader)
				requireR3(t, ctx, seed.database.Pool, reader, query, 20, 16, referencedByR3(t, seed.database.Pool, reader, query, 16, seed.items...))
			})
		}
	}
}

func (s *referencedBySeed) placedRisk(id, block, issue string, minute int) {
	s.t.Helper()
	s.storeNode(graphstore.KindRisk, id, "ACME", s.at(minute))
	s.storeTuple(graphstore.KindRisk, id, graphstore.TuplePartOf, BlockNodeKind, block, s.at(minute))
	s.mention(graphstore.KindRisk, id, issue, s.at(minute))
}

func (s *referencedBySeed) indexedDocumentWithID(id, issue, slug string, minute int, paragraphs ...string) string {
	s.t.Helper()
	s.documentWithID(id, issue, slug, s.at(minute))
	s.indexedBlockLinks(id, 1, s.at(minute), paragraphs...)
	return id
}

func unreservedBlockNode(address string) referencedByItem {
	return referencedByItem{name: "the node of the removed block " + address + " reserved for alice", hidden: reservedForAlice,
		removal: []referencedByRemoval{{`update graph_nodes set visibility = 'project' where kind = 'block' and id = $1`, []any{address}}}}
}

func TestReferencedByPagesReadEachPartOfARowFromTheItemsTheReaderMayRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-1", "ACME-6", "ACME-61", "ACME-62", "ACME-63", "ACME-64", "ACME-65", "ACME-7", "ACME-71",
		"ACME-73", "ACME-9", "ACME-91", "ACME-92", "ACME-10", "ACME-101", "ACME-11", "ACME-111", "ACME-112", "ACME-12", "ACME-121",
		"ACME-13", "ACME-14"} {
		s.issue(key, nil, s.at(0))
	}
	var items []referencedByItem

	movedAway := s.indexedDocumentWithID("ffffffff-ffff-4fff-bfff-ffffffffff61", "ACME-61", "reused-md", 1, "A note moved away.\n")
	s.moveDocument(movedAway, "ACME-62")
	items = append(items, s.reserveDocument(movedAway))
	s.indexedDocumentWithID("00000000-0000-4000-8000-000000000061", "ACME-61", "reused-md", 2, "A note under the reused address.\n")
	s.indexedDocument("ACME-63", "other-md", s.at(3), "Another note.\n")
	left := s.indexedDocumentWithID("ffffffff-ffff-4fff-bfff-ffffffffff64", "ACME-64", "left-md", 4, "A note that left.\n")
	s.moveDocument(left, "ACME-65")
	reusing := s.indexedDocumentWithID("00000000-0000-4000-8000-000000000064", "ACME-64", "left-md", 5, "A note reserved for alice.\n")
	items = append(items, s.reserveDocument(reusing))
	s.placedRisk("55555555-5555-4555-8555-555555555661", "ACME-61/reused-md#b1", "ACME-6", 10)
	s.placedRisk("55555555-5555-4555-8555-555555555662", "ACME-63/other-md#b1", "ACME-6", 11)
	s.placedRisk("55555555-5555-4555-8555-555555555663", "ACME-64/left-md#b1", "ACME-6", 12)

	movedOn := s.indexedDocumentWithID("ffffffff-ffff-4fff-bfff-ffffffffff71", "ACME-71", "reused-md", 20, "A note that moved on.\n")
	s.moveDocument(movedOn, "ACME-73")
	reserved := s.indexedDocumentWithID("00000000-0000-4000-8000-000000000071", "ACME-71", "reused-md", 21, "A note reserved for alice.\n")
	items = append(items, s.reserveDocument(reserved))
	s.placedRisk("55555555-5555-4555-8555-555555555671", "ACME-71/reused-md#b1", "ACME-7", 22)

	keeps, _ := s.indexedDocument("ACME-91", "pinned-md", s.at(30), "A note the moved document keeps.\n")
	s.moveDocument(keeps, "ACME-92")
	items = append(items, s.reserveDocument(keeps))
	removes, _ := s.indexedDocument("ACME-91", "pinned-md", s.at(31), "A note the document removes.\n")
	s.indexedBlockLinks(removes, 2, s.at(32), "A note the document removes, changed.\n")
	s.indexedBlockLinks(removes, 3, s.at(33))
	s.placedRisk("55555555-5555-4555-8555-555555555691", "ACME-91/pinned-md#b1", "ACME-9", 34)

	reservedRemoved, _ := s.indexedDocument("ACME-101", "kept-md", s.at(40), "A note reserved for alice.\n")
	removedAddress := s.blockNode(reservedRemoved, "b1")
	s.reserveBlock(reservedRemoved, "b1")
	s.indexedBlockLinks(reservedRemoved, 2, s.at(41), "A note reserved for alice, changed.\n")
	s.indexedBlockLinks(reservedRemoved, 3, s.at(42))
	items = append(items, referencedByItem{name: "the reserved removed block placement " + removedAddress, hidden: reservedForAlice,
		removal: []referencedByRemoval{referencedByBlockPlacementRemoval(graphstore.KindRisk, "55555555-5555-4555-8555-555555555610", removedAddress)}})
	s.placedRisk("55555555-5555-4555-8555-555555555610", removedAddress, "ACME-10", 43)

	rehomed, _ := s.indexedDocument("ACME-111", "rehomed-md", s.at(50), "A note that moved.\n")
	s.moveDocument(rehomed, "ACME-112")
	s.indexedBlockLinks(rehomed, 2, s.at(51), "A note that moved, indexed again.\n")
	holding, _ := s.indexedDocument("ACME-111", "rehomed-md", s.at(52), "A note reserved for alice.\n")
	hiddenBlock := s.reserveBlock(holding, "b1")
	hiddenBlock.removal = append(hiddenBlock.removal, referencedByBlockPlacementRemoval(graphstore.KindRisk, "55555555-5555-4555-8555-555555555611", "ACME-111/rehomed-md#b1"))
	items = append(items, hiddenBlock)
	s.placedRisk("55555555-5555-4555-8555-555555555611", "ACME-111/rehomed-md#b1", "ACME-11", 53)

	comment := s.comment("ACME-121", nil, s.at(60))
	position := 0
	commentBlock := s.itemBlock(ItemComment, comment, "b1", &position, s.at(60))
	reserveForAuthor(t, s.tx, "comment", comment)
	items = append(items, referencedByItem{name: "the comment " + comment + " reserved for alice", hidden: reservedForAlice,
		removal: []referencedByRemoval{{`delete from comments where id = $1::uuid`, []any{comment}}}})
	s.placedRisk("55555555-5555-4555-8555-555555555612", commentBlock, "ACME-12", 61)
	const lens = "55555555-5555-4555-8555-555555555613"
	s.storeNode(graphstore.KindLens, lens, "ACME", s.at(62))
	s.storeTuple(graphstore.KindLens, lens, graphstore.TuplePartOf, "comment", comment, s.at(62))
	s.mention(graphstore.KindLens, lens, "ACME-13", s.at(62))
	const reservedRisk, riskLens = "55555555-5555-4555-8555-555555555614", "55555555-5555-4555-8555-555555555615"
	s.storeNode(graphstore.KindRisk, reservedRisk, "ACME", s.at(70))
	reserveForAuthor(t, s.tx, graphstore.KindRisk, reservedRisk)
	s.storeTuple(graphstore.KindRisk, reservedRisk, graphstore.TuplePartOf, graphstore.KindIssue, "ACME-1", s.at(70))
	items = append(items, referencedByHiddenNode("the risk "+reservedRisk+" reserved for alice", reservedForAlice, graphstore.KindRisk, reservedRisk))
	s.storeNode(graphstore.KindLens, riskLens, "ACME", s.at(71))
	s.storeTuple(graphstore.KindLens, riskLens, graphstore.TuplePartOf, graphstore.KindRisk, reservedRisk, s.at(71))
	finding, storedFinding := graphstore.FindingID(riskLens, "f1"), StoredKindOf(graphstore.KindLensBlock)
	s.storeNode(storedFinding, finding, "ACME", s.at(72))
	s.storeTuple(storedFinding, finding, graphstore.TuplePartOf, graphstore.KindLens, riskLens, s.at(72))
	s.mention(graphstore.KindLensBlock, finding, "ACME-14", s.at(72))
	s.commit()

	cases := []partsCase{
		{"three risks on a reused address, a readable block and an address a reserved document reuses", "ACME-6"},
		{"a risk on an address a readable document left and a reserved document reuses", "ACME-7"},
		{"a risk on an address a reserved moved document holds and a readable document removed", "ACME-9"},
		{"a risk on a block reserved for alice that its readable document removed", "ACME-10"},
		{"a risk on an address a moved readable block left and a block reserved for alice holds", "ACME-11"},
		{"a risk on a block of a comment reserved for alice", "ACME-12"},
		{"a lens on a comment reserved for alice", "ACME-13"},
		{"a finding of a lens on a risk reserved for alice", "ACME-14"},
	}
	for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
		t.Run(reader.name+"/ordinary whole read matches pages", func(t *testing.T) {
			for _, read := range cases {
				t.Run(read.name, func(t *testing.T) {
					query := referencedByQueryFor(read.issue, ReferencedByHeader, reader)
					whole := referencedByOracle(t, database.Pool, reader.actor(), query)
					requirePagesJoinTo(t, context.Background(), database.Pool, reader.actor(), query, 20, whole)
				})
			}
		})
	}
	requirePartsLookupShapes(t, database)
	requirePartsAnswerR3(t, partsSeed{database: database, items: items, cases: cases})
}

type partsLookup struct {
	id, block string
	list      string
	held      []string
	open      *partsOpen
}

type partsOpen struct {
	form, ref string
	version   int
}

var (
	partsReservedDocuments = []string{"ACME-62/reused-md", "ACME-64/left-md", "ACME-71/reused-md", "ACME-92/pinned-md"}
	partsReservedBlocks    = []string{"ACME-101/kept-md#b1", "ACME-111/rehomed-md#b1"}
)

func partsAnswerForBob(node model.GraphNode, block string) model.GraphNode {
	if node.Parent != nil {
		named, _, _ := strings.Cut(strings.NewReplacer("dispatch://", "", "/artifact/", "/").Replace(node.Parent.Ref), "#")
		if slices.Contains(partsReservedDocuments, named) || slices.Contains(partsReservedBlocks, node.Parent.ID) {
			node.Parent, node.ParentVersion = nil, nil
		}
	}
	addressed, _, _ := strings.Cut(block, "#")
	if slices.Contains(partsReservedDocuments, addressed) || slices.Contains(partsReservedBlocks, block) {
		node.IssueKey = nil
	}
	return node
}

func requirePartsLookupShapes(t *testing.T, database *store.Store) {
	t.Helper()
	artifact := func(issue, slug string) string { return "dispatch://" + issue + "/artifact/" + slug + "#b-b1" }
	cases := []partsLookup{
		{id: "55555555-5555-4555-8555-555555555661", block: "ACME-61/reused-md#b1", list: "ACME-6",
			held: []string{artifact("ACME-62", "reused-md"), artifact("ACME-61", "reused-md")},
			open: &partsOpen{form: "alone", ref: artifact("ACME-61", "reused-md")}},
		{id: "55555555-5555-4555-8555-555555555662", block: "ACME-63/other-md#b1", list: "ACME-6"},
		{id: "55555555-5555-4555-8555-555555555663", block: "ACME-64/left-md#b1", list: "ACME-6",
			held: []string{artifact("ACME-65", "left-md"), artifact("ACME-64", "left-md")}},
		{id: "55555555-5555-4555-8555-555555555671", block: "ACME-71/reused-md#b1", list: "ACME-7",
			held: []string{artifact("ACME-73", "reused-md"), artifact("ACME-71", "reused-md")}},
		{id: "55555555-5555-4555-8555-555555555691", block: "ACME-91/pinned-md#b1",
			open: &partsOpen{form: "alone and in a batch", ref: artifact("ACME-91", "pinned-md") + "@v2", version: 2}},
		{id: "55555555-5555-4555-8555-555555555610", block: "ACME-101/kept-md#b1"},
		{id: "55555555-5555-4555-8555-555555555611", block: "ACME-111/rehomed-md#b1",
			held: []string{artifact("ACME-112", "rehomed-md"), artifact("ACME-111", "rehomed-md")}},
	}
	registry := main2847aebbRegistry(refstest.Main2847aebbClosure(t))
	rows := make([]edgeRow, len(cases))
	targets := make([]Target, len(cases))
	for at, read := range cases {
		targets[at] = Target{Kind: graphstore.KindRisk, ID: read.id}
		rows[at] = edgeRow{otherKind: graphstore.KindRisk, otherID: read.id}
	}
	for _, reader := range []referencedByReader{referencedByAlice, referencedByBob, referencedByAllAlice, referencedByAllBob} {
		t.Run(reader.name+"/one node and batched nodes", func(t *testing.T) {
			ctx := context.Background()
			batch, err := Nodes(ctx, database.Pool, reader.actor(), targets)
			if err != nil {
				t.Fatalf("read the batched risks: %v", err)
			}
			mainBatch, err := main2847aebbResolve(ctx, database.Pool, reader.actor(), true, rows, registry)
			if err != nil {
				t.Fatalf("read main 2847aebb's batched risks: %v", err)
			}
			for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
				for _, issue := range []string{"ACME-6", "ACME-7", "ACME-9", "ACME-10", "ACME-11"} {
					query := referencedByQueryFor(issue, surface, reader)
					whole := referencedByOracle(t, database.Pool, reader.actor(), query)
					count, err := ReferencedByCount(ctx, database.Pool, reader.actor(), query)
					if err != nil {
						t.Fatalf("count %s: %v", issue, err)
					}
					for _, size := range []int{1, 20} {
						joined, pages := joinPages(t, ctx, database.Pool, reader.actor(), query, size)
						observation, err := json.Marshal(struct {
							Issue   string              `json:"issue"`
							Surface ReferencedBySurface `json:"surface"`
							Size    int                 `json:"size"`
							Whole   []Edge              `json:"whole"`
							Joined  []Edge              `json:"joined"`
							Pages   []ReferencedByPage  `json:"pages"`
							Count   int                 `json:"count"`
						}{issue, surface, size, whole.edges, joined, pages, count})
						if err != nil {
							t.Fatalf("encode the list shapes: %v", err)
						}
						t.Logf("risk list shapes: %s", observation)
					}
				}
			}
			for at, read := range cases {
				t.Run(read.id, func(t *testing.T) {
					node, found, err := Node(ctx, database.Pool, reader.actor(), graphstore.KindRisk, read.id, true)
					if err != nil || !found {
						t.Fatalf("read the single risk: found %t, error %v", found, err)
					}
					other, batched := batch[Target{Kind: graphstore.KindRisk, ID: read.id}]
					if !batched {
						t.Fatalf("the batch omits risk %s", read.id)
					}
					shapes, err := json.Marshal([]model.GraphNode{node, other})
					if err != nil {
						t.Fatalf("encode the single and batched risks: %v", err)
					}
					t.Logf("single and batched risk: %s", shapes)
					mainAlone, err := main2847aebbResolve(ctx, database.Pool, reader.actor(), true, rows[at:at+1], registry)
					if err != nil {
						t.Fatalf("read main 2847aebb's single risk: %v", err)
					}
					for _, form := range []struct {
						name      string
						alone     bool
						got, main model.GraphNode
					}{
						{"alone", true, node, mainAlone[[2]string{graphstore.KindRisk, read.id}].GraphNode},
						{"in a batch", false, other, mainBatch[[2]string{graphstore.KindRisk, read.id}].GraphNode},
					} {
						requirePartsLookup(t, reader, read, form.name, form.alone, form.got, form.main)
					}
				})
			}
			for _, issue := range []string{"ACME-6", "ACME-7"} {
				t.Run("the lists of "+issue, func(t *testing.T) {
					requirePartsLists(t, database, reader, issue, slices.DeleteFunc(slices.Clone(cases), func(read partsLookup) bool { return read.list != issue }))
				})
			}
		})
	}
}

func requirePartsLists(t *testing.T, database *store.Store, reader referencedByReader, issue string, listed []partsLookup) {
	t.Helper()
	ctx := context.Background()
	main, err := main2847aebbClosure(t, ctx, database.Pool, reader.actor(), issue, closureOrigins)
	if err != nil {
		t.Fatalf("read main 2847aebb's backlinks of %s: %v", issue, err)
	}
	backlinks, err := Closure(ctx, database.Pool, reader.actor(), issue, closureOrigins)
	if err != nil {
		t.Fatalf("read the backlinks of %s: %v", issue, err)
	}
	edges, err := Edges(ctx, database.Pool, reader.actor(), Query{Origins: closureOrigins, Direction: "in", Kind: graphstore.KindIssue, ID: issue})
	if err != nil {
		t.Fatalf("read the whole list of %s: %v", issue, err)
	}
	nodesOf := func(links []model.ReferenceLink) map[string]model.GraphNode {
		nodes := map[string]model.GraphNode{}
		for _, link := range links {
			nodes[link.Node.ID] = link.Node
		}
		return nodes
	}
	whole := map[string]model.GraphNode{}
	for _, edge := range edges {
		whole[edge.Node.ID] = edge.Node
	}
	mainNodes, backlinkNodes := nodesOf(main.LinkedFrom), nodesOf(backlinks.LinkedFrom)
	if len(mainNodes) != len(listed) || len(backlinkNodes) != len(listed) || len(whole) != len(listed) {
		t.Fatalf("%s lists %d nodes on main 2847aebb, %d on the backlinks read and %d on the whole read; the seed means %d",
			issue, len(mainNodes), len(backlinkNodes), len(whole), len(listed))
	}
	for _, read := range listed {
		requirePartsLookup(t, reader, read, "in the whole read of "+issue, len(listed) == 1, whole[read.id], mainNodes[read.id])
		requirePartsLookup(t, reader, read, "in the backlinks read of "+issue, len(listed) == 1, backlinkNodes[read.id], mainNodes[read.id])
	}
}

func requirePartsLookup(t *testing.T, reader referencedByReader, read partsLookup, form string, alone bool, got, main model.GraphNode) {
	t.Helper()
	if main.ID != read.id {
		t.Fatalf("main 2847aebb answers no risk %s %s", read.id, form)
	}
	addressReserved := reader.who.ID != privateAuthor.ID && slices.Contains(partsReservedBlocks, read.block)
	if alone && read.held != nil && !addressReserved {
		if main.Parent == nil || !slices.Contains(read.held, main.Parent.Ref) {
			t.Fatalf("main 2847aebb reads the risk %s %s with %s; the seed means one of %v", read.id, form, parentLine(main), read.held)
		}
		t.Logf("main 2847aebb reads the risk %s %s with %s, the order %s", read.id, form, main.Parent.Ref, read.held[0])
		main.Parent = &model.NodeParent{Kind: main.Parent.Kind, ID: main.Parent.ID, Ref: read.held[0]}
	}
	want := main
	if reader.who.ID != privateAuthor.ID {
		want = partsAnswerForBob(main, read.block)
		if read.open != nil && strings.Contains(read.open.form, form) {
			t.Logf("open: %s reads the risk %s %s with %s where main 2847aebb gives %s", reader.name, read.id, form, parentLine(got), parentLine(main))
			want.Parent, want.ParentVersion = &model.NodeParent{Kind: BlockNodeKind, ID: read.block, Ref: read.open.ref}, nil
			if read.open.version != 0 {
				want.ParentVersion = &read.open.version
			}
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s reads the risk %s %s with %s, version %s, key %s, want %s, version %s, key %s\n%#v\n%#v", reader.name, read.id, form,
			parentLine(got), versionLine(got), keyLine(got), parentLine(want), versionLine(want), keyLine(want), got, want)
	}
}

// The block a document's own mention of the issue stores its excerpt from, where the document holds
// no row of that block now, keeps the reservation of its node: the pages and the footnote documents
// read that excerpt only where the whole read does (StoredExcerptsOf) and the document's rule lets
// the reader read the block (writtenBlockReadable), while whether the mention is held behind the
// blocks that link to the issue is the document's rule alone. The lists: a readable document's
// mention whose excerpt calls a footnote and is cut from a block, reserved for alice, that the
// document has since removed, which gives alice the cut and the document's footnote place, on the
// whole read and on the pages, and gives bob neither, beside a readable document's mention whose
// excerpt calls a footnote and is cut from a block open to every reader that the document has since
// removed, which gives each of them both; and a readable document whose block reserved for alice
// links to the issue, its mention's excerpt cut from a block the document has since removed, which
// bob's pages and count hold in place of the reserved block's row. Alice reads every item; bob none
// reserved for her. Each list is read at 20 rows a page; each answers each reader what R3 answers
// (referencedByR3).
func TestReferencedByPagesReadAnExcerptsBlockWithNoRowByItsDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-13", "ACME-14"} {
		s.issue(key, nil, s.at(0))
	}
	var items []referencedByItem
	mentionWithExcerpt := func(document, issue, blockID, excerpt string, minute int) {
		execFixture(t, s.tx, "cite "+issue+" in a document's text, its excerpt cut from block "+blockID, `
			insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, excerpt_block_id, excerpt_text, excerpt_version)
			values ('artifact', $1, 'issue', $2, 'mentions', $3, $4, $5, 1)`, document, issue, s.at(minute), blockID, excerpt)
	}

	footnoted, _ := s.indexedDocument("", "footnoted-md", s.at(1), "An open note.\n", "A reserved note.\n")
	s.reserveBlock(footnoted, "b2")
	s.indexedBlockLinks(footnoted, 2, s.at(2), "An open note.\n")
	mentionWithExcerpt(footnoted, "ACME-13", "b2", "A reserved note[^1].", 3)
	unreserved, _ := s.indexedDocument("", "unreserved-md", s.at(4), "An open note.\n", "An open removed note.\n")
	s.indexedBlockLinks(unreserved, 2, s.at(5), "An open note.\n")
	mentionWithExcerpt(unreserved, "ACME-13", "b2", "An open removed note[^1].", 6)

	held, _ := s.indexedDocument("", "held-md", s.at(10), "A note on dispatch://ACME-14.\n", "An open note.\n", "A third note.\n")
	s.indexedBlockLinks(held, 2, s.at(11), "A note on dispatch://ACME-14.\n", "An open note.\n")
	items = append(items, s.reserveBlock(held, "b1"))
	mentionWithExcerpt(held, "ACME-14", "b3", "A third note.", 12)
	s.commit()

	requireRemovedBlockCuts(t, database, "ACME-13",
		removedBlockCut{document: footnoted, blockID: "b2", text: "A reserved note[^1].", reserved: true},
		removedBlockCut{document: unreserved, blockID: "b2", text: "An open removed note[^1]."})

	requirePartsAnswerR3(t, partsSeed{database: database, items: items, cases: []partsCase{
		{"a footnoted excerpt cut from a removed block reserved for alice", "ACME-13"},
		{"a mention held behind a reserved block, its excerpt cut from a removed block", "ACME-14"},
	}})
}
