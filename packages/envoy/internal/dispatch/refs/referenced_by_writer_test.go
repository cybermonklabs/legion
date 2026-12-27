package refs

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type writtenLinkCase struct {
	name, issue, row, bobRow string
	pinned, absent           bool
	footnotes                int
}

type writtenLinkSeed struct {
	database *store.Store
	cases    []writtenLinkCase
	items    []referencedByItem
}

func newWrittenLinkSeed(t *testing.T) writtenLinkSeed {
	t.Helper()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-5", "ACME-6", "ACME-7", "ACME-8", "ACME-9", "ACME-10", "ACME-14",
		"ACME-15", "ACME-16", "ACME-17", "ACME-11", "ACME-12", "ACME-13", "ACME-21", "ACME-22", "ACME-31", "ACME-32", "ACME-41", "ACME-42",
		"ACME-43", "ACME-51", "ACME-52", "ACME-53", "ACME-61", "ACME-62", "ACME-71", "ACME-72", "ACME-81", "ACME-82", "ACME-91", "ACME-92",
		"ACME-93", "ACME-101", "ACME-102", "ACME-103", "ACME-141", "ACME-142", "ACME-143", "ACME-151", "ACME-152", "ACME-161", "ACME-162",
		"ACME-171", "ACME-172", "ACME-18", "ACME-181", "ACME-182", "ACME-184", "ACME-19", "ACME-191", "ACME-192", "ACME-193",
		"ACME-20", "ACME-201", "ACME-202", "ACME-23", "ACME-231", "ACME-232", "ACME-24", "ACME-241", "ACME-242", "ACME-25", "ACME-251", "ACME-252",
		"ACME-26", "ACME-261", "ACME-262", "ACME-27", "ACME-271", "ACME-272", "ACME-28", "ACME-281", "ACME-282"} {
		s.issue(key, nil, s.at(0))
	}
	var items []referencedByItem

	held, _ := s.indexedDocument("ACME-11", "moved-md", s.at(1), "A held note[^1].\n", "[^1]: The held note.\n")
	s.moveDocument(held, "ACME-12")
	s.indexedBlockLinks(held, 2, s.at(2), "A held note[^1], indexed again.\n", "[^1]: The held note, indexed again.\n")
	writer, _ := s.indexedDocument("ACME-13", "moved-md", s.at(2), "A written note.\n")
	s.moveDocument(writer, "ACME-11")
	s.indexedBlockLinks(writer, 2, s.at(3), "A written note on dispatch://ACME-1.\n")
	items = append(items, s.reserveDocument(writer))

	away := s.documentWithID("00000000-0000-4000-8000-000000000021", "ACME-21", "reused-md", s.at(4))
	s.indexedBlockLinks(away, 1, s.at(4), "A note moved away.\n")
	s.moveDocument(away, "ACME-22")
	items = append(items, s.reserveDocument(away))
	s.indexedDocument("ACME-21", "reused-md", s.at(6), "A note on dispatch://ACME-2 under the reused address.\n")

	awayIndexed := s.documentWithID("00000000-0000-4000-8000-000000000171", "ACME-171", "reused-md", s.at(4))
	s.indexedBlockLinks(awayIndexed, 1, s.at(4), "A note moved away.\n")
	s.moveDocument(awayIndexed, "ACME-172")
	s.indexedBlockLinks(awayIndexed, 2, s.at(5), "A note moved away, indexed again.\n")
	s.indexedDocument("ACME-171", "reused-md", s.at(6), "A note on dispatch://ACME-17 under the reused address.\n")

	pinned, _ := s.indexedDocument("ACME-31", "pinned-md", s.at(7), "A pinned note.\n")
	s.moveDocument(pinned, "ACME-32")
	s.indexedBlockLinks(pinned, 2, s.at(8), "A pinned note, indexed again.\n")
	retired, _ := s.document("ACME-31", "pinned-md", s.at(8))
	execFixture(t, s.tx, "version the retired document twice", `
		insert into artifact_versions (artifact_id, number, authors) values ($1::uuid, 1, '[]'), ($1::uuid, 2, '[]')`, retired)
	execFixture(t, s.tx, "retire the document", `insert into artifact_retirements (artifact_id) values ($1::uuid)`, retired)
	items = append(items, s.reserveDocument(retired))
	const risk = "55555555-5555-4555-8555-555555555551"
	s.storeNode(graphstore.KindRisk, risk, "ACME", s.at(9))
	s.storeTuple(graphstore.KindRisk, risk, graphstore.TuplePartOf, BlockNodeKind, "ACME-31/pinned-md#b1", s.at(9))
	s.mention(graphstore.KindRisk, risk, "ACME-3", s.at(9))

	kept, _ := s.indexedDocument("ACME-41", "kept-md", s.at(4), "A kept note.\n")
	s.moveDocument(kept, "ACME-42")
	s.indexedBlockLinks(kept, 2, s.at(5), "A kept note, indexed again.\n")
	reservedWriter, _ := s.indexedDocument("ACME-43", "kept-md", s.at(5), "A note reserved for alice.\n")
	s.moveDocument(reservedWriter, "ACME-41")
	s.indexedBlockLinks(reservedWriter, 2, s.at(6), "A note reserved for alice on dispatch://ACME-4.\n")
	items = append(items, s.reserveBlock(reservedWriter, "b1"))

	swappedHeld, _ := s.indexedDocument("ACME-51", "swapped-md", s.at(10), "A held note[^1].\n", "[^1]: The held note.\n")
	s.moveDocument(swappedHeld, "ACME-52")
	s.indexedBlockLinks(swappedHeld, 2, s.at(11), "A held note[^1], indexed again.\n", "[^1]: The held note, indexed again.\n")
	items = append(items, s.reserveDocument(swappedHeld))
	swappedWriter, _ := s.indexedDocument("ACME-53", "swapped-md", s.at(11), "A written note.\n")
	s.moveDocument(swappedWriter, "ACME-51")
	s.indexedBlockLinks(swappedWriter, 2, s.at(12), "A written note on dispatch://ACME-5.\n")

	reservedOld, _ := s.document("ACME-61", "shared-md", s.at(13))
	s.oldBlockLink(reservedOld, "ACME-61/shared-md", "b1", "A note reserved for alice.", "ACME-6", s.at(14))
	s.moveDocument(reservedOld, "ACME-62")
	items = append(items, s.reserveDocument(reservedOld))
	s.indexedDocument("ACME-61", "shared-md", s.at(15), "A shared note on dispatch://ACME-6.\n")

	older := s.documentWithID("ffffffff-ffff-4fff-8fff-ffffffffff71", "ACME-71", "order-md", s.at(17))
	s.oldBlockLink(older, "ACME-71/order-md", "b1", "An older note.", "ACME-7", s.at(21))
	s.moveDocument(older, "ACME-72")
	ordered, _ := s.indexedDocument("ACME-71", "order-md", s.at(22), "A first note.\n", "A second note on dispatch://ACME-7.\n")
	s.indexedBlockLinks(ordered, 2, s.at(23), "A first note on dispatch://ACME-7.\n", "A second note on dispatch://ACME-7.\n")

	keyed, _ := s.indexedDocument("ACME-91", "keyed-md", s.at(30), "A note reserved for alice.\n")
	s.moveDocument(keyed, "ACME-92")
	s.indexedBlockLinks(keyed, 2, s.at(31), "A note reserved for alice, indexed again.\n")
	items = append(items, s.reserveBlock(keyed, "b1"))
	rehomed, _ := s.indexedDocument("ACME-93", "keyed-md", s.at(32), "A readable note.\n")
	s.moveDocument(rehomed, "ACME-91")
	s.indexedBlockLinks(rehomed, 2, s.at(33), "A readable note on dispatch://ACME-9.\n")

	legacy, _ := s.document("ACME-81", "legacy-md", s.at(34))
	s.oldBlockLink(legacy, "ACME-81/legacy-md", "b1", "A legacy note reserved for alice.", "ACME-8", s.at(35))
	s.moveDocument(legacy, "ACME-82")
	s.indexedBlockLinks(legacy, 2, s.at(36), "A legacy note reserved for alice on dispatch://ACME-8, indexed again.\n")
	items = append(items, s.reserveBlock(legacy, "b1"))

	twin, _ := s.document("ACME-151", "twin-md", s.at(40))
	s.oldBlockLink(twin, "ACME-151/twin-md", "b1", "A note reserved for alice.", "ACME-15", s.at(41))
	s.moveDocument(twin, "ACME-152")
	items = append(items, s.reserveDocument(twin))
	s.indexedDocument("ACME-151", "twin-md", s.at(41), "A twin note on dispatch://ACME-15.\n")

	goneTwin, _ := s.document("ACME-191", "gone-md", s.at(44))
	s.oldBlockLink(goneTwin, "ACME-191/gone-md", "b1", "A note reserved for alice.", "ACME-19", s.at(45))
	s.moveDocument(goneTwin, "ACME-192")
	items = append(items, s.reserveDocument(goneTwin))
	movedAway, _ := s.indexedDocument("ACME-191", "gone-md", s.at(45), "A twin note on dispatch://ACME-19.\n")
	s.moveDocument(movedAway, "ACME-193")
	third, _ := s.indexedDocument("ACME-191", "gone-md", s.at(46), "A note that cites nothing.\n")
	s.indexedBlockLinks(third, 2, s.at(47))

	pair, _ := s.document("ACME-161", "pair-md", s.at(42))
	s.oldBlockLink(pair, "ACME-161/pair-md", "b1", "A note reserved for alice.", "ACME-16", s.at(43))
	s.moveDocument(pair, "ACME-162")
	items = append(items, s.reserveDocument(pair))
	readablePair, _ := s.document("ACME-161", "pair-md", s.at(43))
	s.oldBlockLink(readablePair, "ACME-161/pair-md", "b1", "A readable note.", "ACME-16", s.at(43))

	cited, _ := s.document("ACME-101", "cited-md", s.at(50))
	s.oldBlockLink(cited, "ACME-101/cited-md", "b1", "A legacy note[^1].", "ACME-10", s.at(50))
	s.moveDocument(cited, "ACME-102")
	s.sourceMention("ACME-10", "ACME-103", 53)
	reuser, _ := s.indexedDocument("ACME-101", "cited-md", s.at(55), "A reserved note on dispatch://ACME-10.\n")
	items = append(items, s.reserveDocument(reuser))

	retracted, _ := s.document("ACME-141", "cited-md", s.at(60))
	s.oldBlockLink(retracted, "ACME-141/cited-md", "b1", "A legacy note[^1].", "ACME-14", s.at(60))
	s.moveDocument(retracted, "ACME-142")
	s.sourceMention("ACME-14", "ACME-143", 63)
	retracting, _ := s.indexedDocument("ACME-141", "cited-md", s.at(65), "A note on dispatch://ACME-14.\n")
	s.indexedBlockLinks(retracting, 2, s.at(66), "A note.\n")

	stayed, _ := s.indexedDocument("ACME-181", "restated-md", s.at(70), "A note[^1] on dispatch://ACME-18.\n", "[^1]: The note.\n")
	s.moveDocument(stayed, "ACME-182")
	s.sourceMention("ACME-18", "ACME-184", 65)
	restating, _ := s.document("ACME-181", "restated-md", s.at(60))
	s.mention(graphstore.KindArtifact, restating, "ACME-18", s.at(60))
	s.indexedBlockLinks(restating, 1, s.at(75), "An earlier note[^1] on dispatch://ACME-18.\n", "[^1]: The earlier note.\n")
	items = append(items, s.reserveDocument(restating))

	liveReadable, _ := s.indexedDocument("ACME-201", "shared-md", s.at(80), "A note on dispatch://ACME-20.\n")
	s.moveDocument(liveReadable, "ACME-202")
	retractingReadable, _ := s.indexedDocument("ACME-201", "shared-md", s.at(82), "A later note on dispatch://ACME-20.\n")
	s.indexedBlockLinks(retractingReadable, 2, s.at(84), "A later note.\n")

	liveRow, _ := s.indexedDocument("ACME-231", "shared-md", s.at(86), "A note on dispatch://ACME-23.\n")
	s.moveDocument(liveRow, "ACME-232")
	retractingReserved, _ := s.indexedDocument("ACME-231", "shared-md", s.at(88), "A reserved note on dispatch://ACME-23.\n")
	s.indexedBlockLinks(retractingReserved, 2, s.at(90), "A reserved note.\n")
	items = append(items, s.reserveDocument(retractingReserved))

	liveLink, _ := s.indexedDocument("ACME-241", "shared-md", s.at(92), "A note on dispatch://ACME-24.\n")
	s.moveDocument(liveLink, "ACME-242")
	owning, _ := s.document("ACME-241", "shared-md", s.at(94))
	s.causedBlockLinks(owning, 1, s.at(94), "A reserved note on dispatch://ACME-24.\n")
	s.causedBlockLinks(owning, 2, s.at(96), "A reserved note.\n")
	items = append(items, s.reserveDocument(owning))

	liveWriter, _ := s.indexedDocument("ACME-251", "shared-md", s.at(98), "A note on dispatch://ACME-25.\n")
	s.moveDocument(liveWriter, "ACME-252")
	dropping, _ := s.indexedDocument("ACME-251", "shared-md", s.at(100), "A reserved note on dispatch://ACME-25.\n")
	execFixture(t, s.tx, "delete the reserved document's link as a build of the release before deletes a dropped link, appending no retraction", `
		delete from block_refs where artifact_id = $1::uuid`, dropping)
	items = append(items, s.reserveDocument(dropping))

	specLive, _ := s.indexedDocument("ACME-261", "spec-md", s.at(104), "A note on dispatch://ACME-26.\n")
	s.moveDocument(specLive, "ACME-262")
	spec, _ := s.document("ACME-261", "spec-md", s.at(106))
	execFixture(t, s.tx, "make spec-md the spec of ACME-261", `update artifacts set is_primary = true where id = $1::uuid`, spec)
	s.issueCreatedBlockLinks(spec, s.at(106), "A reserved spec note on dispatch://ACME-26.\n")
	execFixture(t, s.tx, "make spec-md no longer the spec of ACME-261", `update artifacts set is_primary = false where id = $1::uuid`, spec)
	s.causedBlockLinks(spec, 2, s.at(108), "A reserved spec note.\n")
	items = append(items, s.reserveDocument(spec))

	gated, _ := s.document("ACME-271", "gated-md", s.at(110))
	s.oldBlockLink(gated, "ACME-271/gated-md", "b1", "A legacy note[^1].", "ACME-27", s.at(110))
	s.moveDocument(gated, "ACME-272")
	s.indexedBlockLinks(gated, 2, s.at(111), "A legacy note[^1] on dispatch://ACME-27, indexed again.\n", "[^1]: The legacy note.\n")
	reusing, _ := s.indexedDocument("ACME-271", "gated-md", s.at(112), "A note that cites nothing.\n")
	items = append(items, s.reserveBlock(reusing, "b1"))

	tiedReadable, _ := s.document("ACME-281", "tied-md", s.at(120))
	execFixture(t, s.tx, "cite ACME-28 from the readable tied-md at minute 120 under sequence 7", `
		insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq) values ('artifact', $1, 'issue', 'ACME-28', 'mentions', $2, 7)`, tiedReadable, s.at(120))
	s.indexedBlockLinks(tiedReadable, 1, s.at(120), "A tied note on dispatch://ACME-28.\n")
	s.moveDocument(tiedReadable, "ACME-282")
	tiedReserved, _ := s.document("ACME-281", "tied-md", s.at(120))
	execFixture(t, s.tx, "cite ACME-28 from the reserved tied-md at minute 120 under sequence 9", `
		insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq) values ('artifact', $1, 'issue', 'ACME-28', 'mentions', $2, 9)`, tiedReserved, s.at(120))
	s.indexedBlockLinks(tiedReserved, 1, s.at(125), "A reserved tied note on dispatch://ACME-28.\n")
	items = append(items, s.reserveDocument(tiedReserved))
	s.commit()

	return writtenLinkSeed{database: database, items: items, cases: []writtenLinkCase{
		{name: "a link a reserved document wrote from the old address of a readable one after two moves", issue: "ACME-1",
			row: "ACME-11/moved-md#b1"},
		{name: "a link a readable document wrote from the address a reserved one, not indexed since it moved, holds as its first", issue: "ACME-2",
			row: "ACME-21/reused-md#b1"},
		{name: "a link a readable document wrote from the address a document indexed since it moved, its id sorting first, holds as its first", issue: "ACME-17",
			row: "ACME-171/reused-md#b1"},
		{name: "a risk pinned through a reused address to a retired document reserved for alice", issue: "ACME-3",
			row: risk, pinned: true},
		{name: "a link a readable document's block reserved for alice at its address now wrote from the old address of a readable one", issue: "ACME-4",
			row: "ACME-41/kept-md#b1"},
		{name: "a link a readable document wrote, after two moves, from the old address of a document since reserved for alice", issue: "ACME-5",
			row: "ACME-51/swapped-md#b1"},
		{name: "an old link a reserved document wrote from the address of a readable document's later link of its node", issue: "ACME-6",
			row: "ACME-61/shared-md#b1"},
		{name: "two documents' links from one address with a link of another block of the document between them", issue: "ACME-7",
			row: "ACME-71/order-md#b1"},
		{name: "a link a readable document wrote from the old address of a block reserved for alice at its address now", issue: "ACME-9",
			row: "ACME-91/keyed-md#b1"},
		{name: "an old link from the first address of its block, reserved for alice at the address the block index moved it to", issue: "ACME-8",
			row: "ACME-81/legacy-md#b1"},
		{name: "a readable old link from an address a reserved document reused for a later link, older than another source's link", issue: "ACME-10",
			row: "ACME-101/cited-md#b1", footnotes: 1},
		{name: "a readable old link from an address whose later link was retracted, older than another source's link", issue: "ACME-14",
			row: "ACME-141/cited-md#b1", footnotes: 1},
		{name: "an old link of a reserved document and a link of a readable document's node that no column tells apart", issue: "ACME-15",
			row: "ACME-151/twin-md#b1"},
		{name: "old links of a reserved and a readable document that no column tells apart", issue: "ACME-16",
			row: "ACME-161/pair-md#b1"},
		{name: "a link of a node whose newest tuple a reserved document wrote, its index recording no event, older than a readable document's, and another source's link between them", issue: "ACME-18",
			row: "ACME-181/restated-md#b1", footnotes: 1},
		{name: "an old link of a reserved document and a link of a moved readable document's node, since gone, that no column tells apart", issue: "ACME-19"},
		{name: "a readable document's retraction of its link at an address a readable document's live link also holds", issue: "ACME-20",
			row: "ACME-201/shared-md#b1", absent: true},
		{name: "the exception: a reserved document's retraction, its index recording no event as an agent session's does, of its link at an address a readable document's live link also holds", issue: "ACME-23",
			row: "ACME-231/shared-md#b1", absent: true},
		{name: "a reserved document's retraction, recorded with the event that names it, of its link at an address a readable document's live link also holds", issue: "ACME-24",
			row: "ACME-241/shared-md#b1", absent: true, bobRow: "ACME-241/shared-md#b1"},
		{name: "the remaining class: a reserved document's link, its index recording no event, whose row a build of the release before deleted without a retraction, at an address a readable document's live link also holds", issue: "ACME-25",
			row: "ACME-251/shared-md#b1", bobRow: "ACME-251/shared-md#b1"},
		{name: "a reserved former spec's retraction of its link at an address a readable document's live link also holds, its first version recorded with the issue.created event that named it the spec", issue: "ACME-26",
			row: "ACME-261/spec-md#b1", absent: true, bobRow: "ACME-261/spec-md#b1"},
		{name: "an old link from the first address of its readable block, moved and indexed again, at an address a block reserved for alice that cites nothing now holds", issue: "ACME-27",
			row: "ACME-271/gated-md#b1", footnotes: 1},
		{name: "two documents' links of one node at one time under different sequences, the reserved one indexed later recording no event", issue: "ACME-28",
			row: "ACME-281/tied-md#b1"},
	}}
}

// The pages, the count and the footnote documents of each list of newWrittenLinkSeed, written
// through the store's own paths (the block index for each document's blocks and the links of their
// nodes, a document's move, and block_refs rows of no node for the links written before blocks had
// nodes), answer each reader what R3 answers (referencedByR3): the whole read's answer with every
// item the reader may not read taken away. Alice reads every item; bob reads none reserved for her.
// The lists: a link a document reserved for alice wrote, after two moves, from the address a
// readable document's block still holds as its first; a link a readable document wrote from the
// address a document reserved for alice, not indexed since it moved and its id sorting first,
// holds as its first; the same with the moved document readable and indexed since it moved, so its
// block's own address is no longer the one the link names; a readable risk pinned, through an
// address a retired document reserved for alice reuses, to that document's last version; a link a
// readable document wrote, after two moves, from its block reserved for alice at the address it
// holds now, the first address of a readable document's block; a link a readable document wrote,
// after two moves, from the address a document since reserved for alice holds as its block's
// first, its footnoted block the only one there; a reserved document's old link and a readable
// document's later link of its block's node from one address; two documents' links from one
// address with a link of another block of the second between them in time; a link a readable
// document wrote, after a move, from the address a block reserved for alice at its own address now
// holds as its first; an old link of a block from its first address, the block reserved for alice
// at the address the block index moved it to; a readable document's old link from an address a
// reserved document reused for a later link, and a readable document's own mention between them in
// time, each footnoted, read for one footnote document; the same with the later link a readable
// document's index retracted; two links from one address at one time that no column tells apart,
// one of a reserved document, the other of a readable document's node or of its old row; a link of
// a node two documents project, one not indexed since it moved away, whose newest tuple, written
// by the first index (recording no event) of the document that took the address, which is reserved
// for alice, carries that document's earlier mention's time, with a document's own mention between
// the two tuples' times, footnoted and read for one footnote document; two documents' links from
// one address, the older live and readable, the newer retracted by its writer: readable, or
// reserved with its index recording no event, as an agent session's does, the retraction decides
// for every reader, whose list holds no row of the address; reserved, with the event that names the
// writer recorded, the retraction is its writer's, and a reader who may not read the writer gets
// the live link's row, alice the whole read's no row; two documents' links from one address,
// the older live and readable, the newer a reserved document's, its index recording no event,
// whose row a build of the release before deleted without appending a retraction: no event and no
// writer row attributes its tuple, so it decides for every reader, whose row of the address stands
// at its time; and the same live link beside a reserved document whose first version, recorded
// with the issue.created event that named it its issue's spec, asserted a link that its second
// version, after it stopped being the spec, retracted: the event's payload names the document, so
// it wrote both, and a reader who may not read it gets the live link's row at its own time, alice
// the whole read's no row; an old link from the first address of a readable block that moved and
// was indexed again, at an address a block reserved for alice that cites nothing holds now, its
// row, count and footnote place kept for every reader, and a reader who may not read the reserved
// block shown the state and visibility of the moved block's own node; and two documents' links of
// one node at one time under different sequences, the reserved one indexed later recording no
// event, a reader who may not read it shown the readable link's own sequence. Each list is read at
// 20 rows a page.
func TestReferencedByPagesAndCountDecideEachBlockLinkByItsWriter(t *testing.T) {
	t.Parallel()
	requireWrittenLinks(t, newWrittenLinkSeed(t))
}

func newWriterBlockSeed(t *testing.T) writtenLinkSeed {
	t.Helper()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-29", "ACME-291", "ACME-292", "ACME-33", "ACME-331", "ACME-332", "ACME-34", "ACME-341", "ACME-342",
		"ACME-35", "ACME-351", "ACME-352", "ACME-353", "ACME-354", "ACME-36", "ACME-361", "ACME-362", "ACME-363", "ACME-364",
		"ACME-37", "ACME-371", "ACME-372", "ACME-373", "ACME-374", "ACME-38", "ACME-381", "ACME-382", "ACME-383", "ACME-384", "ACME-39", "ACME-391"} {
		s.issue(key, nil, s.at(0))
	}
	var items []referencedByItem

	liveLink, _ := s.indexedDocument("ACME-291", "shared-md", s.at(1), "A note on dispatch://ACME-29.\n")
	s.moveDocument(liveLink, "ACME-292")
	s.indexedBlockLinks(liveLink, 2, s.at(2), "A note on dispatch://ACME-29, indexed again.\n")
	owning, _ := s.document("ACME-291", "shared-md", s.at(3))
	s.causedBlockLinks(owning, 1, s.at(3), "A reserved note on dispatch://ACME-29.\n")
	s.causedBlockLinks(owning, 2, s.at(4), "A reserved note.\n")
	items = append(items, s.reserveBlock(owning, "b1"))

	movedWriter := func(issue, block string, retracts bool) {
		live, _ := s.document(issue+"1", "shared-md", s.at(40))
		s.indexedNamedBlockLinks(live, 1, s.at(40), []string{block, "b2"}, "A note[^1] on dispatch://"+issue+".\n", "[^1]: The note.\n")
		s.moveDocument(live, issue+"2")
		s.indexedNamedBlockLinks(live, 2, s.at(41), []string{block, "b2"}, "A note[^1] on dispatch://"+issue+", indexed again.\n", "[^1]: The note, indexed again.\n")
		s.sourceMention(issue, issue+"4", 43)
		moving, _ := s.document(issue+"1", "shared-md", s.at(45))
		s.causedNamedBlockLinks(moving, 1, s.at(45), []string{block}, "A reserved note on dispatch://"+issue+".\n")
		version, kept := 2, "A reserved note on dispatch://"+issue+", indexed again.\n"
		if retracts {
			s.causedNamedBlockLinks(moving, 2, s.at(46), []string{block}, "A reserved note.\n")
			version, kept = 3, "A reserved note, indexed again.\n"
		}
		s.moveDocument(moving, issue+"3")
		s.causedNamedBlockLinks(moving, version, s.at(47), []string{block}, kept)
		items = append(items, s.reserveBlock(moving, block))
	}
	movedWriter("ACME-35", "b1", false)
	movedWriter("ACME-36", "b1", true)
	movedWriter("ACME-37", "a#b", false)
	movedWriter("ACME-38", "a#b", true)

	siblings, _ := s.document("ACME-391", "sibling-md", s.at(50))
	s.causedNamedBlockLinks(siblings, 1, s.at(50), []string{"a", "a#b"}, "A reserved note.\n", "A readable note on dispatch://ACME-39.\n")
	items = append(items, s.reserveBlock(siblings, "a"))

	tie := func(issue string, minute int, readableSeq, reservedSeq any) {
		readable, _ := s.document(issue+"1", "tied-md", s.at(minute))
		execFixture(t, s.tx, fmt.Sprintf("cite %s from the readable tied-md under sequence %v", issue, readableSeq), `
			insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq) values ('artifact', $1, 'issue', $2, 'mentions', $3, $4::bigint)`,
			readable, issue, s.at(minute), readableSeq)
		s.indexedBlockLinks(readable, 1, s.at(minute), "A tied note on dispatch://"+issue+".\n")
		s.moveDocument(readable, issue+"2")
		reserved, _ := s.document(issue+"1", "tied-md", s.at(minute))
		execFixture(t, s.tx, fmt.Sprintf("cite %s from the reserved tied-md under sequence %v", issue, reservedSeq), `
			insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq) values ('artifact', $1, 'issue', $2, 'mentions', $3, $4::bigint)`,
			reserved, issue, s.at(minute), reservedSeq)
		s.indexedBlockLinks(reserved, 1, s.at(minute+5), "A reserved tied note on dispatch://"+issue+".\n")
		items = append(items, s.reserveDocument(reserved))
	}
	tie("ACME-33", 10, nil, 9)
	tie("ACME-34", 20, 7, nil)
	s.commit()

	return writtenLinkSeed{database: database, items: items, cases: []writtenLinkCase{
		{name: "a retraction, recorded with the event that names its document, by a readable document's block reserved for alice, of its link at an address a readable document's live link also holds", issue: "ACME-29",
			row: "ACME-291/shared-md#b1", absent: true, bobRow: "ACME-291/shared-md#b1"},
		{name: "two documents' links of one node at one time, the readable one's sequence null and the reserved one's 9", issue: "ACME-33",
			row: "ACME-331/tied-md#b1"},
		{name: "two documents' links of one node at one time, the readable one's sequence 7 and the reserved one's null", issue: "ACME-34",
			row: "ACME-341/tied-md#b1"},
		{name: "an assertion, recorded with the event that names its document, by a block since moved, indexed again keeping its link and reserved for alice at its new address, at an address a readable document's live link also holds, another source's link between them", issue: "ACME-35",
			row: "ACME-351/shared-md#b1", bobRow: "ACME-351/shared-md#b1", footnotes: 2},
		{name: "a retraction, recorded with the event that names its document, by a block since moved, indexed again and reserved for alice at its new address, of its link at an address a readable document's live link also holds, another source's link between them", issue: "ACME-36",
			row: "ACME-361/shared-md#b1", absent: true, bobRow: "ACME-361/shared-md#b1", footnotes: 2},
		{name: "the same assertion by a block whose id a#b holds the address separator", issue: "ACME-37",
			row: "ACME-371/shared-md#a#b", bobRow: "ACME-371/shared-md#a#b", footnotes: 2},
		{name: "the same retraction by a block whose id a#b holds the address separator", issue: "ACME-38",
			row: "ACME-381/shared-md#a#b", absent: true, bobRow: "ACME-381/shared-md#a#b", footnotes: 2},
		{name: "a link, recorded with the event that names its document, by a readable block a#b beside its document's block a reserved for alice", issue: "ACME-39",
			row: "ACME-391/sibling-md#a#b", bobRow: "ACME-391/sibling-md#a#b"},
	}}
}

// The pages, the count and the footnote documents of each list of newWriterBlockSeed answer each
// reader what R3 answers (referencedByR3), as TestReferencedByPagesAndCountDecideEachBlockLinkByItsWriter's
// lists do. The lists: two documents' links from one address, the older a readable document's,
// live and indexed again since that document moved, the newer asserted and then retracted by a
// readable document whose block there is reserved for alice, each version recorded with the event
// that names the document: a reader who may not read the block gets the live link's row, alice the
// whole read's no row; the same live link beside a readable document's block that wrote, recorded
// with the event that names its document, a link from that address, then moved with its document
// to a third issue, was indexed again and is reserved for alice at its new address, with another
// source's footnoted link between the two links' times: the write an assertion, its link kept, a
// reader who may not read the block gets the live link's row at its own time and place; the write
// a retraction, he keeps the live link's row and its count, alice the whole read's no row; the
// same two lists with the block's id a#b, which holds the address separator; a link, recorded
// with the event that names its document, by a readable block a#b beside its document's block a
// reserved for alice, the row kept for every reader; and two documents' links of one node at one
// time, the reserved one indexed later recording no event, one of their sequences null: the
// readable link's null and the reserved one's 9, and the readable link's 7 and the reserved one's
// null. A reader who may not read the reserved document is shown the readable link's own sequence.
func TestReferencedByPagesAndCountDecideALinkByItsWritersBlockAndSequence(t *testing.T) {
	t.Parallel()
	requireWrittenLinks(t, newWriterBlockSeed(t))
}

func requireWrittenLinks(t *testing.T, seed writtenLinkSeed) {
	t.Helper()
	ctx := context.Background()
	for _, written := range seed.cases {
		whole, err := Edges(ctx, seed.database.Pool, recordedReader(t, seed.database.Pool, privateAuthor), Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: written.issue})
		if err != nil {
			t.Fatalf("read the whole list of %s: %v", written.issue, err)
		}
		if written.row == "55555555-5555-4555-8555-555555555551" {
			registry := main2847aebbRegistry(refstest.Main2847aebbClosure(t))
			key := [2]string{graphstore.KindRisk, written.row}
			lookup := []edgeRow{{otherKind: key[0], otherID: key[1]}}
			tagged := taggedQueryer{seed.database.Pool}
			for _, who := range []model.Actor{privateAuthor, privateReader} {
				reader := recordedReader(t, seed.database.Pool, who)
				headResolved, err := resolveNodesWith(ctx, tagged, reader, true, noScopes, lookup, registry)
				if err != nil {
					t.Fatalf("(a) frozen loaders, head resolution, as %s: %v", reader.ID, err)
				}
				mainResolved, err := main2847aebbResolve(ctx, tagged, reader, true, lookup, registry)
				if err != nil {
					t.Fatalf("(b) frozen loaders, main resolution, as %s: %v", reader.ID, err)
				}
				for _, answer := range []struct {
					label string
					nodes map[[2]string]resolvedNode
				}{{"(a) frozen loaders, head resolution", headResolved}, {"(b) frozen loaders, main resolution", mainResolved}} {
					node, found := answer.nodes[key]
					t.Logf("PROBE %s: %s %s risk %s found %t placement %+v", answer.label, reader.ID, written.issue, written.row, found, main2847aebbPlacementOf(node.GraphNode))
				}
				frozen, err := main2847aebbClosure(t, ctx, seed.database.Pool, reader, written.issue, referencedByOrigins)
				if err != nil {
					t.Fatalf("main2847aebbClosure as %s: %v", reader.ID, err)
				}
				at := slices.IndexFunc(frozen.LinkedFrom, func(link model.ReferenceLink) bool { return link.Node.ID == written.row })
				if at < 0 {
					t.Logf("PROBE main2847aebbClosure as applied: %s %s risk %s found false", reader.ID, written.issue, written.row)
				} else {
					t.Logf("PROBE main2847aebbClosure as applied: %s %s risk %s found true placement %+v", reader.ID, written.issue, written.row, main2847aebbPlacementOf(frozen.LinkedFrom[at].Node))
				}
				ours, err := Edges(ctx, seed.database.Pool, reader, Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: written.issue})
				if err != nil {
					t.Fatalf("head Edges as %s: %v", reader.ID, err)
				}
				if at := slices.IndexFunc(ours, func(edge Edge) bool { return edge.Node.ID == written.row }); at < 0 {
					t.Logf("PROBE head Edges: %s %s risk %s found false", reader.ID, written.issue, written.row)
				} else {
					t.Logf("PROBE head Edges: %s %s risk %s found true placement %+v", reader.ID, written.issue, written.row, main2847aebbPlacementOf(ours[at].Node))
				}
			}
		}
		if at := slices.IndexFunc(whole, func(edge Edge) bool { return edge.Node.ID == written.row }); written.absent && at >= 0 ||
			!written.absent && written.row != "" && (at < 0 || written.pinned && whole[at].Node.ParentVersion == nil) {
			t.Fatalf("alice's whole read of %s answers %s; the seed means a row of %s %t, pinned %t", written.issue, edgeNames(whole), written.row, !written.absent, written.pinned)
		}
		footnotes := written.footnotes
		if footnotes == 0 {
			footnotes = 16
		}
		for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
			t.Run(written.name+"/"+reader.name, func(t *testing.T) {
				query := referencedByQueryFor(written.issue, ReferencedByHeader, reader)
				want := referencedByR3(t, seed.database.Pool, reader, query, footnotes, seed.items...)
				if (reader.who.Kind != privateAuthor.Kind || reader.who.ID != privateAuthor.ID) && written.bobRow != "" && !slices.ContainsFunc(want.list.edges, func(edge Edge) bool { return edge.Node.ID == written.bobRow }) {
					t.Fatalf("R3's list for %s holds %s; the seed means a row of %s", reader.name, edgeNames(want.list.edges), written.bobRow)
				}
				requireR3(t, ctx, seed.database.Pool, reader, query, 20, footnotes, want)
			})
		}
	}
}
