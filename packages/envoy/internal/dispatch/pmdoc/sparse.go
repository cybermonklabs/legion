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
// A stand-in is filled in place (Fill) from the block a read of the live document gives
// (ReadBlockInTransaction), so every tree that shares its pointer holds the block from then on: a
// batch fills a block once, however many of its trees stand it in.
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

// StandIn is a top-level block of a sparse document, standing for the live document's top-level
// block at index, size ProseMirror positions long (the To-From of LiveFinder.BlockBounds' range
// for that block), and holding none of its content: a leaf of exactly that size wherever a
// position, a size or a walk reads it, which Fill gives the block itself.
//
// index and size are the live document's, which no document this package reads takes past what an
// int32 holds; a negative index, a negative size or either past that is no block of any document,
// and answers nil, which every reader of a tree refuses as a nil node.
func StandIn(index, size int) *Node {
	if index < 0 || size < 0 || index >= math.MaxInt32-1 || size >= math.MaxInt32-1 {
		return nil
	}
	return &Node{Type: standInType, live: int32(index) + 1, span: int32(size) + 1}
}

// standInType is the node type of an unfilled stand-in: no type the Proof schema holds, so a
// reader that passes one over rather than refusing it names a type no document carries, and the
// node is never taken for an empty block of a type a document does carry. Nothing reads it: a
// stand-in is told from every other node by its own fields (Unfilled, LiveIndex).
const standInType = "standIn"

// Unfilled reports whether n is a stand-in no Fill has given its block yet, which holds none of
// that block's content.
func (n *Node) Unfilled() bool {
	return n != nil && n.span != 0
}

// LiveIndex is the top-level index of the live document's block n stands for, and whether n
// stands for one: true for a stand-in, filled or not, and false for every other node. A copy of a
// node (cloneNode, shallowCopy, and so every path copy an operation makes) is a block the edit
// changed and stands for none, so a changed block carries no live index and sparseRuns reads it
// as changed or inserted.
func (n *Node) LiveIndex() (index int, ok bool) {
	if n == nil || n.live == 0 {
		return 0, false
	}
	return int(n.live) - 1, true
}

// standInSize is an unfilled stand-in's size in ProseMirror positions.
func (n *Node) standInSize() int {
	return int(n.span) - 1
}

// forgetLiveIndex leaves n standing for no live block, so sparseRuns reads it as a block the edit
// changed and the write carries its content into the fragment. A stamp that writes a block id into
// a filled stand-in calls it (EnsureBlockIDsSparse): the live document's block holds the id it
// held, and a run that kept it would leave the minted id unwritten.
func (n *Node) forgetLiveIndex() {
	n.live = 0
}

// Fill gives an unfilled stand-in the block it stands for, in place: n becomes that block, keeping
// the live index it stands for, so every tree that shares n's pointer holds the block from then
// on. block is the caller's no longer - nothing copies it - and nothing writes to it here.
//
// It refuses a node that is no unfilled stand-in, so a block is filled once and a block the edit
// changed is never overwritten, and it refuses a block whose size (the ProseMirror positions it
// takes) differs from the stand-in's: a read that disagrees with the bounds the stand-in was built
// from would move every position after it, and is a fault to answer rather than a tree to keep.
func (n *Node) Fill(block *Node) error {
	if !n.Unfilled() {
		return fmt.Errorf("%w: only an unfilled stand-in takes a block", ErrStandIn)
	}
	index := int(n.live) - 1
	if block == nil || block.Unfilled() {
		return fmt.Errorf("%w: block %d was filled with no block", ErrStandIn, index)
	}
	if size := nodeSize(block); size != n.standInSize() {
		return fmt.Errorf("%w: block %d reads as %d positions, and stands in for %d", ErrStandIn, index, size, n.standInSize())
	}
	live := n.live
	*n = *block
	n.live, n.span = live, 0
	return nil
}

// holdsStandIn reports whether doc is a top-level block no edit read or holds one. An unfilled
// stand-in stands nowhere but a document's own children (validateNode), so this reads the node
// itself and those children, and nothing under them.
func holdsStandIn(doc *Node) bool {
	if doc == nil {
		return false
	}
	if doc.Unfilled() {
		return true
	}
	for _, child := range doc.Children {
		if child.Unfilled() {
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
		if child.Unfilled() && (pos < r.From && r.From < end || pos < r.To && r.To < end) {
			index, _ := child.LiveIndex()
			return fmt.Errorf("%w: the range %d-%d lies inside block %d, which this edit did not read", ErrStandIn, r.From, r.To, index)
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
		if child.Unfilled() && pos < r.To && end > r.From {
			index, _ := child.LiveIndex()
			return fmt.Errorf("%w: the mark covers block %d, which this edit did not read", ErrStandIn, index)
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
		if block.Unfilled() {
			index, _ := block.LiveIndex()
			return fmt.Errorf("%w: %s writes block %d, which this edit did not read", ErrStandIn, writer, index)
		}
	}
	return nil
}

// sparseRuns is the change from the live document, of liveBlocks top-level blocks, to doc, a
// sparse document of it that an edit's operations have changed: the runs and the blocks that
// NewSubstitutedFinder, UpdateDocumentBlocks, StreamDocumentToken and Layout.AgentSplice take.
//
// The children kept (BlockKept) are the longest run of them whose live indexes increase, and of
// the runs as long, the one keeping the most blocks the edit did not read; so a block moved is a
// deletion of its old place and an insertion of the block, as BlockRun reads a change, every
// block it passes is kept, and a write re-creates the moved block, which the edit read, rather than
// a block a browser may be typing into. A child standing for no live block - every node an
// operation made, since a copy carries no live index - or for a live block the kept run leaves
// out is BlockChanged where it stands in the place of a live block the runs have not taken yet,
// one for one, and BlockInserted beyond that; a live block no kept child stands for is
// BlockDeleted.
//
// It reads each child's live index and nothing under it, so it costs the document's top-level
// blocks and never their content: one pass where the children stand in their live order, which
// allocates nothing beyond the runs, and O(n log n) in the top-level blocks where a move broke
// that order.
func sparseRuns(doc *Node, liveBlocks int) (runs []BlockRun, blocks []*Node) {
	if doc == nil || liveBlocks < 0 {
		return nil, nil
	}
	children := doc.Children
	kept := keptChildren(children, liveBlocks)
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
		live, ok := child.LiveIndex()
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

func keptChildren(children []*Node, liveBlocks int) []bool {
	last := -1
	for _, child := range children {
		live, ok := child.LiveIndex()
		if !ok || live >= liveBlocks {
			continue
		}
		if live <= last {
			return longestIncreasingChildren(children, liveBlocks)
		}
		last = live
	}
	return nil
}

func longestIncreasingChildren(children []*Node, liveBlocks int) []bool {
	unit := len(children) + 1
	weight := func(child *Node) int {
		if child.Unfilled() {
			return unit + 1
		}
		return unit
	}
	weights := make([]int, len(children))
	best := make([]int, liveBlocks+1)
	for index := len(children) - 1; index >= 0; index-- {
		live, ok := children[index].LiveIndex()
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
		live, ok := child.LiveIndex()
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
// typed block. The layout supplies the staged elements of untouched stand-ins without reading
// their blocks. Changed, removed and filled blocks take their elements from live itself.
func (l *Layout) ParseSparseFragment(markdown string, opensDocument bool, parent string, budget *WriteBudget, live *SparseDocument) (*Node, error) {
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
		if !block.Unfilled() {
			continue
		}
		if l == nil {
			return fmt.Errorf("%w: the staged elements of an unread block need its layout", ErrStandIn)
		}
		records := l.measuredRecords()
		if records == nil {
			return fmt.Errorf("%w: the staged elements of an unread block need its layout's measured blocks", ErrStandIn)
		}
		index, _ := block.LiveIndex()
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
// (MeasureBlock), so what is left once the measured blocks' elements are taken away is held by the
// blocks it left unread - exactly where each of those still stands in doc as an unfilled stand-in,
// so no operation deleted one, and every block it read was measured. Otherwise the stand-ins'
// elements are not known, and an unfilled one is refused as heldUncreatable refuses it.
func (l *Layout) heldUncreatableFromTotals(doc *Node, present map[Element]bool) error {
	unread := 0
	for _, block := range doc.Children {
		if block.Unfilled() {
			unread++
		}
	}
	if unread == 0 {
		return nil
	}
	held := l.partial.totals.clone()
	for index, block := range l.partial.blocks {
		held.add(block, l.writtenAt(index), -1)
	}
	if held.Blocks != int64(unread) {
		return fmt.Errorf("%w: the staged elements of an unread block: the totals hold %d blocks the edit did not measure and the document %d unread ones", ErrStandIn, held.Blocks, unread)
	}
	for _, count := range held.UncreatableElements {
		if count.Blocks > 0 {
			present[count.Element] = true
		}
	}
	return nil
}
