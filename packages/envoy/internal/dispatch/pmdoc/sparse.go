package pmdoc

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// ErrStandIn is the refusal of a step that needs the content of a top-level block an edit never
// read into its sparse document: a by-id lookup that found no holder and passed an unfilled
// stand-in, a range operation whose range lies inside one, and a reader that wants the whole
// document. It is no refusal of the caller's write - the write named nothing wrong - but a fault
// of the edit that built the sparse document, so it is not ErrSchema and no caller answers it as
// invalid input.
var ErrStandIn = errors.New("a block this needs was not read into the sparse document")

type standIn struct {
	live    int32
	size    int32
	moved   bool
	tracked bool
}

func (s *standIn) equal(o CoreAttrs) bool {
	other, ok := o.(*standIn)
	return ok && s.live == other.live && s.size == other.size
}

const standInType = "standIn"

func standInFits(index, size int) bool {
	return index >= 0 && size >= 0 && index < math.MaxInt32 && size < math.MaxInt32
}

func (n *Node) standIn() *standIn {
	if n == nil {
		return nil
	}
	slot, _ := n.Attrs.Core.(*standIn)
	return slot
}

func (n *Node) unfilled() bool {
	return n.standIn() != nil
}

func (n *Node) standInIndex() int {
	if slot := n.standIn(); slot != nil {
		return int(slot.live)
	}
	return -1
}

func (n *Node) standInSize() int {
	return int(n.standIn().size)
}

type sparseSlots struct {
	filled  map[*Node]*standIn
	inexact *inexactNodes
}

func (d *SparseDocument) readFrom(index int) (block *Node, inexact map[*Node]bool, ok bool) {
	block, read := d.Block(index)
	if !read || d.slots == nil || d.slots.inexact == nil {
		return nil, nil, false
	}
	if d.slots.filled != nil {
		if slot := d.slots.filled[block]; slot == nil || !slot.tracked {
			return nil, nil, false
		}
	}
	return block, d.slots.inexact.nodes, true
}

func (d *SparseDocument) slot(child *Node) *standIn {
	if slot := child.standIn(); slot != nil {
		return slot
	}
	if d == nil || d.slots == nil {
		return nil
	}
	return d.slots.filled[child]
}

func (d *SparseDocument) liveIndex(child *Node) (int, bool) {
	if slot := d.slot(child); slot != nil {
		return int(slot.live), true
	}
	return 0, false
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

func wholeDocumentStandIn(doc *Node, reader string) error {
	if !holdsStandIn(doc) {
		return nil
	}
	return fmt.Errorf("%w: %s reads the whole document, and this edit read only the blocks it touched", ErrStandIn, reader)
}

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

func standInAmong(blocks []*Node, writer string) error {
	for _, block := range blocks {
		if block.unfilled() {
			return fmt.Errorf("%w: %s writes block %d, which this edit did not read", ErrStandIn, writer, block.standInIndex())
		}
	}
	return nil
}

func sparseRuns(d *SparseDocument, liveBlocks int) (runs []BlockRun, blocks []*Node) {
	if d.node() == nil || liveBlocks < 0 {
		return nil, nil
	}
	children := d.doc.Children
	kept := keptChildren(d, liveBlocks)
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
