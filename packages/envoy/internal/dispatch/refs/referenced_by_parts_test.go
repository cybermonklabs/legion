package refs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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

// Each part of a row of the pages that is read through another item answers each reader what R3
// answers (referencedByR3): read only from the items the reader may read. Every list is a risk's
// mention of the issue, the risk placed on a block, and alice reads every item, bob none reserved
// for her. The lists: three risks placed on the address a readable document reuses after a
// document reserved for alice moved away, on a readable block, and on the address a document
// reserved for alice reuses after a readable one moved away, so each parent is read from the
// readable rows at its address and the moved readable block, not one the scope's documents own, is
// no parent of bob's; one risk on an address a readable document left and a document reserved for
// alice reuses, its id sorting first, whose parent is the readable block for bob and whose issue
// key, read from the document at that address, none for him; a risk on the address a document
// reserved for alice still holds after it moved away and a readable document since removed from
// its version 3, pinned for bob to that document's version 2; a risk on the address of a block,
// reserved for alice, that a readable document removed, pinned to its version 2 for alice and
// answering bob no parent, version or issue key, the reservation staying on the block's node after
// its row is gone; a risk on the address a readable document's block left when the block index
// moved it and a readable document's block reserved for alice holds now, which answers bob no
// parent and no issue key, since the reserved block holds that address now and the moved block
// only its old node id; a risk on a block of a comment reserved for alice, which answers bob
// neither the block nor the comment's issue key read through it; a lens placed on that comment
// itself, which answers bob no issue key read from the comment; and a finding of a readable lens
// placed on a risk, reserved for alice, that is placed on an issue, which answers bob no issue key
// read through the risk. Each list is read at 20 rows a page.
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

	requirePartsAnswerR3(t, partsSeed{database: database, items: items, cases: []partsCase{
		{"three risks on a reused address, a readable block and an address a reserved document reuses", "ACME-6"},
		{"a risk on an address a readable document left and a reserved document reuses", "ACME-7"},
		{"a risk on an address a reserved moved document holds and a readable document removed", "ACME-9"},
		{"a risk on a block reserved for alice that its readable document removed", "ACME-10"},
		{"a risk on an address a moved readable block left and a block reserved for alice holds", "ACME-11"},
		{"a risk on a block of a comment reserved for alice", "ACME-12"},
		{"a lens on a comment reserved for alice", "ACME-13"},
		{"a finding of a lens on a risk reserved for alice", "ACME-14"},
	}})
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
