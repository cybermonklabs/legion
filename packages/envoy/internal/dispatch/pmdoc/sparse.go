package pmdoc

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// The sparse document: an agent edit reads only the top-level
// blocks its operations touch, and runs those operations on a document whose other top-level
// blocks are stand-ins - nodes holding none of their block's content that occupy exactly its
// ProseMirror positions. Every position of a sparse document is then a position of the live
// document, so every range LiveFinder and NewSubstitutedFinder answer applies to it unchanged, and
// an operation's path copy (path_copy.go) shares each untouched stand-in by pointer.
//
// A stand-in is filled in place (SparseDocument.Fill) from the block a read of the live document
// gives (ReadBlockInTransaction), so every tree that shares its pointer holds the block from then
// on: a batch fills a block once, however many of its trees stand it in.
//
// A step that would read an unfilled stand-in's content answers ErrStandIn instead, so a caller
// that forgot to fill a block fails loudly rather than answering as if that block were empty.

// ErrStandIn is the refusal of a step that needs the content of a top-level block an edit never
// read into its sparse document: a by-id lookup that found no holder and passed an unfilled
// stand-in, a range operation whose range lies inside one, and a reader that wants the whole
// document. It is no refusal of the caller's write - the write named nothing wrong - but a fault
// of the edit that built the sparse document, so it is not ErrSchema and no caller answers it as
// invalid input.
var ErrStandIn = errors.New("a block this needs was not read into the sparse document")

// standIn is the slot of one live top-level block in a sparse document: the block's top-level
// index in the live document, its size in ProseMirror positions, and whether an operation of the
// batch moved it (ValidSparseDocument.MoveBlock). An unfilled stand-in carries its slot as its
// attributes and holds nothing else, so a size or a walk reads it as a leaf of that size; a filled
// one is its block, and its document keeps the slot by the node (sparseSlots).
type standIn struct {
	live  int32
	size  int32
	moved bool
}

// equal compares two unfilled stand-ins: the same block of the same live document.
func (s *standIn) equal(o CoreAttrs) bool {
	other, ok := o.(*standIn)
	return ok && s.live == other.live && s.size == other.size
}

// standInType is the node type of an unfilled stand-in: no type the Proof schema holds, so a
// reader that passes one over rather than refusing it names a type no document carries, and the
// node is never taken for an empty block of a type a document does carry. Nothing reads it: a
// stand-in is told from every other node by its slot (Node.standIn).
const standInType = "standIn"

// newStandIn is an unfilled stand-in for the live document's top-level block at index, size
// ProseMirror positions long: a leaf of exactly that size wherever a position, a size or a walk
// reads it. index and size are the live document's, which no document this package reads takes
// past what an int32 holds; a negative index, a negative size or either past that is no block of
// any document, and answers nil.
func newStandIn(index, size int) *Node {
	if !standInFits(index, size) {
		return nil
	}
	return &Node{Type: standInType, Attrs: Attrs{Core: &standIn{live: int32(index), size: int32(size)}}}
}

func standInFits(index, size int) bool {
	return index >= 0 && size >= 0 && index < math.MaxInt32 && size < math.MaxInt32
}

// standIn is n's slot where n is a stand-in no fill has given its block yet, which holds none of
// that block's content, and nil for every other node.
func (n *Node) standIn() *standIn {
	if n == nil {
		return nil
	}
	slot, _ := n.Attrs.Core.(*standIn)
	return slot
}

// unfilled reports whether n is a stand-in no fill has given its block yet.
func (n *Node) unfilled() bool {
	return n.standIn() != nil
}

// standInIndex is the live top-level index an unfilled stand-in stands for, and -1 for any other
// node.
func (n *Node) standInIndex() int {
	if slot := n.standIn(); slot != nil {
		return int(slot.live)
	}
	return -1
}

// standInSize is an unfilled stand-in's size in ProseMirror positions.
func (n *Node) standInSize() int {
	return int(n.standIn().size)
}

// sparseSlots is what every document of one batch shares of its stand-ins: the slot of each it
// filled, by the node every tree of the batch shares. A copy of a node (cloneNode, shallowCopy,
// and so every path copy an operation makes) is a block the edit changed and is no key here, so a
// changed block stands for no live block and sparseRuns reads it as changed or inserted.
type sparseSlots struct {
	filled map[*Node]*standIn
}

// slot is the slot of the live block child stands for, filled or not, and nil for a node that
// stands for none.
func (d *SparseDocument) slot(child *Node) *standIn {
	if slot := child.standIn(); slot != nil {
		return slot
	}
	if d == nil || d.slots == nil {
		return nil
	}
	return d.slots.filled[child]
}

// liveIndex is the live top-level index of the block child stands for, and false for a node that
// stands for none.
func (d *SparseDocument) liveIndex(child *Node) (int, bool) {
	if slot := d.slot(child); slot != nil {
		return int(slot.live), true
	}
	return 0, false
}

// forgetLiveIndex leaves block standing for no live block, so sparseRuns reads it as a block the
// edit changed and the write carries its content into the fragment. A stamp that writes a block id
// into a filled stand-in calls it (EnsureBlockIDsSparse): the live document's block holds the id
// it held, and a run that kept it would leave the minted id unwritten.
func (d *SparseDocument) forgetLiveIndex(block *Node) {
	if d != nil && d.slots != nil {
		delete(d.slots.filled, block)
	}
}

// Fill gives the unfilled stand-in at top-level index of d the block it stands for, in place: the
// stand-in becomes that block, keeping the live index it stands for, so every tree of the batch
// that shares it holds the block from then on. block is the caller's no longer - nothing copies it
// - and nothing writes to it here.
//
// It refuses a place holding no unfilled stand-in, so a block is filled once and a block the edit
// changed is never overwritten, and it refuses a block whose size (the ProseMirror positions it
// takes) differs from the stand-in's: a read that disagrees with the bounds the stand-in was built
// from would move every position after it, and is a fault to answer rather than a tree to keep.
func (d *SparseDocument) Fill(index int, block *Node) error {
	if index < 0 || index >= d.Blocks() || d.slots == nil {
		return fmt.Errorf("%w: the document holds no stand-in at %d of %d", ErrStandIn, index, d.Blocks())
	}
	stand := d.doc.Children[index]
	slot := stand.standIn()
	if slot == nil {
		return fmt.Errorf("%w: only an unfilled stand-in takes a block", ErrStandIn)
	}
	if block == nil || block.unfilled() {
		return fmt.Errorf("%w: block %d was filled with no block", ErrStandIn, slot.live)
	}
	if size := nodeSize(block); size != int(slot.size) {
		return fmt.Errorf("%w: block %d reads as %d positions, and stands in for %d", ErrStandIn, slot.live, size, slot.size)
	}
	*stand = *block
	if d.slots.filled == nil {
		d.slots.filled = make(map[*Node]*standIn)
	}
	d.slots.filled[stand] = slot
	return nil
}

// holdsStandIn reports whether doc is a top-level block no edit read or holds one. An unfilled
// stand-in stands nowhere but a document's own children (validateNode), so this reads the node
// itself and those children, and nothing under them.
func holdsStandIn(doc *Node) bool {
	if doc == nil {
		return false
	}
	if doc.unfilled() {
		return true
	}
	for _, child := range doc.Children {
		if child.unfilled() {
			return true
		}
	}
	return false
}

// wholeDocumentStandIn is the refusal reader gives over a sparse document: it reads the whole
// document, and a sparse one holds blocks whose content no edit read, so its answer would be the
// answer for another document. It is nil for every document holding no unfilled stand-in, which is
// every document outside an agent edit.
func wholeDocumentStandIn(doc *Node, reader string) error {
	if !holdsStandIn(doc) {
		return nil
	}
	return fmt.Errorf("%w: %s reads the whole document, and this edit read only the blocks it touched", ErrStandIn, reader)
}

// missingBlock is the refusal of a block id no node of doc carries: ErrTargetNotFound, as every
// lookup by id gives it, or ErrStandIn where doc holds a block no edit read, since the
// id may well be in one of those and answering "not found" would lose the caller's block. An
// operation names its block by an id a locator over the live document (LiveFinder.BlockIndex)
// already found, so the block it names is one the edit read.
func missingBlock(doc *Node, blockID string) error {
	if holdsStandIn(doc) {
		return fmt.Errorf("%w: block %q is in none of the blocks this edit read", ErrStandIn, blockID)
	}
	return fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
}

// standInWithin is the refusal of a range an operation cannot answer over a sparse document: one
// whose start or end lies strictly inside an unfilled stand-in, where the step would have to read
// a block no edit read. A range that lies at a stand-in's edges or covers it whole names blocks
// rather than their content, and every operation answers that as it does over the live document.
//
// A document holding no stand-in, which is every document outside an agent edit, costs one pass
// over its top-level children and measures none of them.
func standInWithin(doc *Node, r Range) error {
	if !holdsStandIn(doc) {
		return nil
	}
	pos := 0
	for _, child := range doc.Children {
		end := pos + nodeSize(child)
		if child.unfilled() && (pos < r.From && r.From < end || pos < r.To && r.To < end) {
			return fmt.Errorf("%w: the range %d-%d lies inside block %d, which this edit did not read", ErrStandIn, r.From, r.To, child.standInIndex())
		}
		pos = end
	}
	return nil
}

// standInMarked is the refusal of a mark over a sparse document whose range covers any part of an
// unfilled stand-in (MarkTreeRange): the mark would fall on text of a block no edit read, and the
// tree the write leaves would hold that block's stand-in unmarked. A range that only touches a
// stand-in's edges covers none of it.
func standInMarked(doc *Node, r Range) error {
	if !holdsStandIn(doc) {
		return nil
	}
	pos := 0
	for _, child := range doc.Children {
		end := pos + nodeSize(child)
		if child.unfilled() && pos < r.To && end > r.From {
			return fmt.Errorf("%w: the mark covers block %d, which this edit did not read", ErrStandIn, child.standInIndex())
		}
		pos = end
	}
	return nil
}

// standInAmong is the refusal of a write of blocks holding an unfilled stand-in: a stand-in holds
// none of its block's content, so writing it would empty that block. A change that moves a block
// of a sparse document moves the stand-in itself (sparseRuns reads a moved block as a deletion and
// an insertion), and only a block the edit read can be written back.
func standInAmong(blocks []*Node, writer string) error {
	for _, block := range blocks {
		if block.unfilled() {
			return fmt.Errorf("%w: %s writes block %d, which this edit did not read", ErrStandIn, writer, block.standInIndex())
		}
	}
	return nil
}

// sparseRuns is the change from the live document, of liveBlocks top-level blocks, to d, a
// sparse document of it that an edit's operations have changed: the runs and the blocks that
// NewSubstitutedFinder, UpdateDocumentBlocks, StreamDocumentToken and Layout.AgentSplice take.
//
// The children kept (BlockKept) are the longest run of them whose live indexes increase, and of
// the runs as long, the one keeping the most blocks no move of the batch named (markMoved),
// whether the edit read them or not; so a block moved is a deletion of its old place and an
// insertion of the block, as BlockRun reads a change, every block it passes is kept, and a write
// re-creates the moved block rather than a block a browser may be typing into. A child standing
// for no live block - every node an operation made, since a copy carries no live index - or for a
// live block the kept run leaves out is BlockChanged where it stands in the place of a live block
// the runs have not taken yet, one for one, and BlockInserted beyond that; a live block no kept
// child stands for is BlockDeleted.
//
// It reads each child's live index and nothing under it, so it costs the document's top-level
// blocks and never their content: one pass where the children stand in their live order, which
// allocates nothing beyond the runs, and O(n log n) in the top-level blocks where a move broke
// that order.
func sparseRuns(d *SparseDocument, liveBlocks int) (runs []BlockRun, blocks []*Node) {
	if d.node() == nil || liveBlocks < 0 {
		return nil, nil
	}
	children := d.doc.Children
	kept := keptChildren(d, liveBlocks)
	// next is the live block no run has taken yet, and the pending children, from first, are the
	// ones standing for no live block, which the gap before the next kept block decides.
	next, first, pending := 0, 0, 0
	gap := func(upTo int) {
		skipped := upTo - next
		changed := min(pending, skipped)
		if changed > 0 {
			runs = AppendBlockRun(runs, BlockChanged, changed)
			blocks = append(blocks, children[first:first+changed]...)
		}
		if inserted := pending - changed; inserted > 0 {
			runs = AppendBlockRun(runs, BlockInserted, inserted)
			blocks = append(blocks, children[first+changed:first+pending]...)
		}
		if deleted := skipped - changed; deleted > 0 {
			runs = AppendBlockRun(runs, BlockDeleted, deleted)
		}
		next, pending = upTo, 0
	}
	for index, child := range children {
		live, ok := d.liveIndex(child)
		if !ok || live < next || live >= liveBlocks || (kept != nil && !kept[index]) {
			if pending == 0 {
				first = index
			}
			pending++
			continue
		}
		gap(live)
		runs = AppendBlockRun(runs, BlockKept, 1)
		next++
	}
	gap(liveBlocks)
	return runs, blocks
}

func keptChildren(d *SparseDocument, liveBlocks int) []bool {
	last := -1
	for _, child := range d.doc.Children {
		live, ok := d.liveIndex(child)
		if !ok || live >= liveBlocks {
			continue
		}
		if live <= last {
			return longestIncreasingChildren(d, liveBlocks)
		}
		last = live
	}
	return nil
}

func longestIncreasingChildren(d *SparseDocument, liveBlocks int) []bool {
	children := d.doc.Children
	unit := len(children) + 1
	weight := func(child *Node) int {
		if slot := d.slot(child); slot != nil && slot.moved {
			return unit
		}
		return unit + 1
	}
	weights := make([]int, len(children))
	best := make([]int, liveBlocks+1)
	for index := len(children) - 1; index >= 0; index-- {
		live, ok := d.liveIndex(children[index])
		if !ok || live >= liveBlocks {
			continue
		}
		above := 0
		for at := liveBlocks - 1 - live; at > 0; at -= at & -at {
			above = max(above, best[at])
		}
		weights[index] = weight(children[index]) + above
		for at := liveBlocks - live; at <= liveBlocks; at += at & -at {
			best[at] = max(best[at], weights[index])
		}
	}
	need := slices.Max(weights)
	kept := make([]bool, len(children))
	after := -1
	for index, child := range children {
		if need == 0 {
			break
		}
		live, ok := d.liveIndex(child)
		if !ok || live >= liveBlocks || live <= after || weights[index] != need {
			continue
		}
		kept[index] = true
		need -= weight(child)
		after = live
	}
	return kept
}

// ParseSparseFragment parses markdown written into a sparse live document, as
// ParseFragmentHolding does for a whole tree, or as ParseFragmentInto does where parent names a
// typed block. The layout supplies the schema and the staged elements of untouched stand-ins
// without reading their blocks. Changed, removed and filled blocks take their elements from live
// itself. A nil layout supplies neither, so it is refused with ErrStandIn.
func (l *Layout) ParseSparseFragment(markdown string, opensDocument bool, parent string, budget *WriteBudget, live *SparseDocument) (*Node, error) {
	if l == nil {
		return nil, fmt.Errorf("%w: a sparse fragment needs its document's layout", ErrStandIn)
	}
	return l.schemaContext().manifest.parseForWriteHolding(markdown, nil, live.node(), opensDocument && parent == "", parent, keepLeadingMark, budget, l)
}

// heldUncreatable adds the staged elements of doc's unfilled stand-ins to present. The layout
// describes their original live indexes, which stand-ins keep when an operation moves them;
// a replacement has no live index and a deletion leaves no stand-in to consult. A layout whose
// records are not measured (MeasureBlocks) answers from the totals an edit's copy holds
// (WithDocumentTotals): the elements every block holds, less those of the blocks the edit
// measured, are the unread blocks', where every block the edit left unread is still among doc's
// stand-ins. Otherwise it cannot say, so an unfilled stand-in is refused.
func (l *Layout) heldUncreatable(doc *Node, present map[Element]bool) error {
	if l.HoldsDocumentTotals() {
		return l.heldUncreatableFromTotals(doc, present)
	}
	for _, block := range doc.Children {
		if !block.unfilled() {
			continue
		}
		if l == nil {
			return fmt.Errorf("%w: the staged elements of an unread block need its layout", ErrStandIn)
		}
		records := l.measuredRecords()
		if records == nil {
			return fmt.Errorf("%w: the staged elements of an unread block need its layout's measured blocks", ErrStandIn)
		}
		index := block.standInIndex()
		at, found := slices.BinarySearchFunc(records.uncreatable, int32(index), func(record blockElements, index int32) int {
			return int(record.block - index)
		})
		if found {
			for _, element := range records.uncreatable[at].elements {
				present[element] = true
			}
		}
	}
	return nil
}

// heldUncreatableFromTotals is heldUncreatable over a layout holding totals. The totals count each
// element over every block of the rendering, and the edit measured each block it read
// (MeasureBlock), so what is left once the measurements of every block not standing unread in doc
// are taken away is held by the blocks still standing there as unfilled stand-ins. The layout can
// hold a measurement of an unread block too - one a splice rendered - and that block's elements
// are still held, so its measurement is not taken away. Where a block no longer standing unread
// has no measurement, the stand-ins' elements are not known, and an unfilled one is refused as
// heldUncreatable refuses it.
func (l *Layout) heldUncreatableFromTotals(doc *Node, present map[Element]bool) error {
	unread := make(map[int]struct{})
	for _, block := range doc.Children {
		if block.unfilled() {
			unread[block.standInIndex()] = struct{}{}
		}
	}
	if len(unread) == 0 {
		return nil
	}
	held := l.partial.totals.clone()
	for index, block := range l.partial.blocks {
		if _, standsUnread := unread[index]; !standsUnread {
			held.add(block, l.writtenAt(index), -1)
		}
	}
	if held.Blocks != int64(len(unread)) {
		return fmt.Errorf("%w: the staged elements of an unread block: the totals hold %d blocks the edit did not measure and the document %d unread ones", ErrStandIn, held.Blocks, len(unread))
	}
	for _, count := range held.UncreatableElements {
		if count.Blocks > 0 {
			present[count.Element] = true
		}
	}
	return nil
}
