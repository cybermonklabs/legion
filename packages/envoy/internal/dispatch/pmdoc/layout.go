package pmdoc

import (
	"math"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/text/plain"
)

// Layout is what a whole write (RenderWithLayout) records of the top level of the Markdown the
// editor's serializer wrote, valid only with that Markdown: where each top-level block's own
// output stands, as the serializer placed it, what of each block a splice must know, and whether
// Splice can continue the write at all. It holds 5 bytes for each top-level block and a few words.
// A Layout is never modified once made: Splice answers a new one and leaves the one it was called
// on valid with the Markdown it came with.
type Layout struct {
	// ends is where each top-level block's own output ends in the Markdown; the separator before
	// each block is in its flags (start).
	ends []uint32
	// flags is each top-level block's blockFlags.
	flags []blockFlags
	// spanCells is how many empty cells the tables' spans added in all (tableGrid).
	spanCells int32
	// size is the length of the Markdown.
	size uint32
	// incremental reports whether Splice may continue this write: at least two top-level blocks,
	// each placed by the serializer, a span budget the write never used up, and no U+0085, beside
	// which the serializer judges a block's writing by a read of the whole document's.
	incremental bool
}

// blockFlags is what a layout records of one top-level block: the two flags below, and in its
// other bits the length of the separator the serializer wrote before the block.
type blockFlags uint8

const (
	// blockChargesSpanCells: the block's tables' spans charged the span budget (tableGrid).
	blockChargesSpanCells blockFlags = 1 << iota
	// blockList: the block is a list, whose marker the serializer picks after the list before it.
	blockList
	// separatorShift is where a block's separator length starts in its flags.
	separatorShift
)

// maxSeparator is the longest separator a block's flags hold, and separatorFlags their bits.
const (
	maxSeparator   = 1<<(8-separatorShift) - 1
	separatorFlags = blockFlags(maxSeparator << separatorShift)
)

// place records block index's own output at [start, end), with flags, after the end of the block
// before it (or the Markdown's start) and the separator up to start. ok false where the separator
// is longer than the flags hold, or where the block starts before the one before it ends.
func (l *Layout) place(index, start, end int, flags blockFlags) bool {
	previous := 0
	if index > 0 {
		previous = int(l.ends[index-1])
	}
	separator := start - previous
	if separator < 0 || separator > maxSeparator || end < start || uint64(end) > math.MaxUint32 {
		return false
	}
	l.ends[index] = uint32(end)
	l.flags[index] = flags&^separatorFlags | blockFlags(separator)<<separatorShift
	return true
}

// start is where block index's own output starts: the end of the block before it, or the
// Markdown's start, and the separator its flags hold.
func (l *Layout) start(index int) int {
	previous := 0
	if index > 0 {
		previous = int(l.ends[index-1])
	}
	return previous + int(l.flags[index]>>separatorShift)
}

func RenderWithLayout(doc *Node) (string, []BlockOffset, *Layout, error) {
	return renderWithLayout(doc, true)
}

// RenderWithLayout is RenderWithLayout of d's tree without validating it again: the serializer's
// own refusals still run, and a panic is still an ErrPanic. The zero ValidDocument is
// RenderWithLayout's error for a nil tree.
func (d ValidDocument) RenderWithLayout() (string, []BlockOffset, *Layout, error) {
	return renderWithLayout(d.doc, false)
}

func renderWithLayout(doc *Node, validate bool) (string, []BlockOffset, *Layout, error) {
	r, err := renderViaEngine(doc, maxSpanCells, engineWriting{validate: validate, layout: true})
	if err != nil {
		return "", nil, nil, err
	}
	return r.Markdown, r.offsets, r.layout, nil
}

// engineLayout is the layout of written, the serializer's writing of doc, whose top-level blocks'
// tables charged charges cells each out of the spent the whole write charged. placed reports
// whether the serializer placed every top-level block, in order, inside the Markdown.
func engineLayout(doc *Node, written mdengine.WriteResult, charges []int, spent int) (l *Layout, placed bool) {
	blocks := len(doc.Children)
	l = &Layout{
		ends: make([]uint32, blocks), flags: make([]blockFlags, blocks),
		spanCells: int32(spent), size: uint32(len(written.Markdown)),
	}
	count := 0
	for _, span := range written.Blocks {
		if len(span.Path) != 1 {
			continue
		}
		if span.Path[0] != count || span.To > len(written.Markdown) {
			return l, false
		}
		var flags blockFlags
		if isList(doc.Children[count]) {
			flags |= blockList
		}
		if charges[count] != 0 {
			flags |= blockChargesSpanCells
		}
		if !l.place(count, span.From, span.To, flags) {
			return l, false
		}
		count++
	}
	placed = count == blocks
	l.incremental = placed && blocks >= 2 && spent < maxSpanCells && uint64(len(written.Markdown)) <= math.MaxUint32 &&
		!strings.ContainsRune(written.Markdown, '\u0085')
	return l, placed
}

// creditedBlock reports whether a node of type typeName is a credited block: a block whose author
// the document service keeps from the write that introduced it until a settlement reads it - an
// ask, whose row a settlement opens, and a decision and a reading, whose node a version's index
// writes with that author. WalkCreditedBlocks visits these.
func creditedBlock(typeName string) bool {
	return typeName == "decision" || typeName == "reading" || TypeWaitsOnPerson(typeName)
}

// holdsBlocks reports whether a node's child can hold a block under it, and so whether a walk over
// the blocks of a document descends into it: text holds none. WalkAskBlocks, WalkCreditedBlocks
// and HoldsAskBlock walk by this one rule.
func holdsBlocks(child *Node) bool {
	return child.Type != "text"
}

// WalkCreditedBlocks calls visit with the id of each credited block node holds (creditedBlock), in
// document order, wherever it stands, node itself included, as WalkAskBlocks walks: the id is the
// block's BlockIDAttr attribute, "" for a block carrying none.
func WalkCreditedBlocks(node *Node, visit func(id string)) {
	if node == nil {
		return
	}
	if creditedBlock(node.Type) {
		visit(node.ID())
	}
	for _, child := range node.Children {
		if holdsBlocks(child) {
			WalkCreditedBlocks(child, visit)
		}
	}
}

// WalkAskBlocks calls visit with the id of each ask block node holds, in document order, wherever
// it stands: in a blockquote, a list item or another typed block, node itself included. The id is
// the block's BlockIDAttr attribute, "" for a block carrying none. It does not descend into text,
// which holds no block (holdsBlocks).
func WalkAskBlocks(node *Node, visit func(id string)) {
	if node == nil {
		return
	}
	if TypeWaitsOnPerson(node.Type) {
		visit(node.ID())
	}
	for _, child := range node.Children {
		if holdsBlocks(child) {
			WalkAskBlocks(child, visit)
		}
	}
}

// HoldsAskBlock reports whether node is an ask block or holds one wherever it stands, stopping at
// the first it finds. It walks as WalkAskBlocks walks (holdsBlocks), so it answers true for a node
// that walk visits at least once. A caller that only asks whether a block holds an ask block
// reads it rather than walking the whole subtree and setting a flag, since it runs on every body
// write (itemblocks.Check).
func HoldsAskBlock(node *Node) bool {
	if node == nil {
		return false
	}
	if TypeWaitsOnPerson(node.Type) {
		return true
	}
	for _, child := range node.Children {
		if holdsBlocks(child) && HoldsAskBlock(child) {
			return true
		}
	}
	return false
}

// BlockEdit is what a change to a document did to a run of its top-level blocks (BlockRun). The
// zero BlockEdit is none of them, so a zero BlockRun is no change Splice reads.
type BlockEdit uint8

const (
	// BlockKept: old blocks the new document holds unchanged, in their old order.
	BlockKept BlockEdit = iota + 1
	// BlockChanged: old blocks the new document holds changed: as many new blocks as old ones, each
	// new block standing in the place of the old block it changes.
	BlockChanged
	// BlockInserted: new blocks that stand for no old block.
	BlockInserted
	// BlockDeleted: old blocks the new document no longer holds.
	BlockDeleted
)

// BlockRun is Blocks top-level blocks in a row, at least one, that a change to a document left as
// Edit says. Splice reads a change as its runs in document order: each run takes its blocks from
// the old document (BlockDeleted), from the new one (BlockInserted), or as many from each
// (BlockKept, BlockChanged), and the runs take every old block once, so the blocks they take from
// the new document are all of its blocks, in order. A block moved is a deletion and an insertion.
// Runs of the edits above, each of at least one block, that take each old block once are a change
// Splice reads; it declines any other.
type BlockRun struct {
	Edit   BlockEdit
	Blocks int
}

// AppendBlockRun is runs with blocks more blocks of edit after them: the last run grown where it
// is of edit, a new run after it otherwise. A caller that walks a document block by block hands
// Splice one run for each stretch of blocks the change left alike.
func AppendBlockRun(runs []BlockRun, edit BlockEdit, blocks int) []BlockRun {
	if last := len(runs) - 1; last >= 0 && runs[last].Edit == edit {
		runs[last].Blocks += blocks
		return runs
	}
	return append(runs, BlockRun{Edit: edit, Blocks: blocks})
}

// Splice is the Markdown, block offsets and layout of the document after a change to its top-level
// blocks, from markdown and offsets, the writing l was recorded with, writing only windows around
// the changed, inserted and deleted blocks: exactly what RenderWithLayout writes, answers and
// records for the new document, or ok false, telling the caller to write the document whole. l,
// markdown and offsets stay valid; the answered offsets and layout are valid with the answered
// Markdown, and a kept block's offsets share their Attributes with offsets. Runs that keep every
// block and do nothing else answer markdown, offsets and l themselves.
//
// runs is the change, in document order (BlockRun); the caller guarantees that no block they keep
// changed. read answers the new document's top-level block at an index, as ReadBlockForRendering
// reads it: Splice reads each changed and inserted block and the kept blocks of each window
// through it, and keeps none of them. offsets is what RenderWithLayout or Splice answered with
// markdown and l; a caller that keeps no block offsets passes nil and drops the offsets answered.
//
// The serializer writes a block from the block alone, except in three ways: the blank lines and
// markers between two blocks are its join of the pair; a list takes the other marker of its kind
// after a list the marker of which it would repeat (mdast-util-to-markdown's bulletLastUsed),
// which carries into the next block's containers too and past a block written as nothing, and
// which every other block resets; and a U+FEFF of a block's text that would be the writing's first
// character is written as `&#xFEFF;`, since the parser drops a U+FEFF a whole text starts with. So
// each change is written in a window of the new document: the block before it, and back past every
// list or block written as nothing before that to another block or the document's start; the
// changed blocks; and the block after it, and past each block written as nothing the block after
// that. Each kept block the window holds must write its old bytes, which also holds every marker
// after the window to its old one, and declines a kept block whose text starts with U+FEFF moved
// into the first place or out of it, or standing first in a window past the document's start; then
// the window's text from its first block to its last, and the old text around it, are what a whole
// write writes. Splice answers ok false unless every guard holds:
//   - l is incremental, markdown is as long as l says, and offsets, in order, each lie inside one
//     old top-level block;
//   - every run is of an edit BlockRun names and of at least one block, and the runs take each of
//     l's blocks once, leaving a document of at least two blocks;
//   - no changed or deleted block's old writing charged span cells, and the old total with what
//     the changed and inserted blocks charge stays below the budget: no write of the new document
//     then spends it all, so every table writes the cells it writes with any budget that lasts;
//   - each block a window holds reads, is a block, validates as Validate validates it under the
//     document (depth 1), and the window writes without error or panic, placing each block, with
//     each separator short enough for a layout to hold;
//   - neither writing holds U+0085: beside it the serializer reads its whole writing back and picks
//     each paragraph's writing by what the whole document reads as, which a window does not see.
func (l *Layout) Splice(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool) {
	if l != nil && keepsEvery(runs, len(l.ends)) {
		return markdown, offsets, l, true
	}
	spliced, err := l.splice(markdown, offsets, runs, read)
	if err != nil || spliced == nil {
		return "", nil, nil, false
	}
	return spliced.markdown, spliced.offsets, spliced.layout, true
}

// keepsEvery reports whether runs keep each of blocks old blocks and do nothing else.
func keepsEvery(runs []BlockRun, blocks int) bool {
	for _, run := range runs {
		if run.Edit != BlockKept || run.Blocks <= 0 || run.Blocks > blocks {
			return false
		}
		blocks -= run.Blocks
	}
	return blocks == 0
}

// newBlocks is how many top-level blocks the new document holds after runs, a change to a document
// of old blocks: ok false where a run is of no edit BlockRun names or of no block, or where the
// runs do not take each old block once.
func newBlocks(runs []BlockRun, old int) (blocks int, ok bool) {
	for _, run := range runs {
		if run.Blocks <= 0 || run.Blocks > math.MaxInt32-blocks {
			return 0, false
		}
		switch run.Edit {
		case BlockKept, BlockChanged, BlockDeleted:
			if run.Blocks > old {
				return 0, false
			}
			old -= run.Blocks
			if run.Edit != BlockDeleted {
				blocks += run.Blocks
			}
		case BlockInserted:
			blocks += run.Blocks
		default:
			return 0, false
		}
	}
	return blocks, old == 0
}

type splicedRendering struct {
	markdown string
	offsets  []BlockOffset
	layout   *Layout
}

// spliceWindow is the new top-level blocks [from, to) one serializer call writes.
type spliceWindow struct{ from, to int }

// splicer is one Splice under way: the old writing, the old block each new block keeps (-1 for a
// block written anew), the new blocks read so far, and the new writing, offsets and layout so far.
type splicer struct {
	l        *Layout
	markdown string
	oldAt    []int
	trees    []*Node
	read     func(index int) (*Node, error)
	owned    [][]BlockOffset
	out      strings.Builder
	offsets  []BlockOffset
	next     *Layout
	// added is how many span cells the changed and inserted blocks charge.
	added int
	// oldCursor is where the old writing not yet copied begins, and newCursor the first new block
	// not yet laid out.
	oldCursor, newCursor int
}

func (l *Layout) splice(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error)) (spliced *splicedRendering, err error) {
	defer recoverPanic(&spliced, &err, "splicing a document's blocks")
	if l == nil || !l.incremental || read == nil || int(l.size) != len(markdown) {
		return nil, nil
	}
	blocks, ok := newBlocks(runs, len(l.ends))
	if !ok || blocks < 2 {
		return nil, nil
	}
	s := &splicer{l: l, markdown: markdown, oldAt: make([]int, 0, blocks), trees: make([]*Node, blocks), read: read}
	var windows []spliceWindow
	old := 0
	for _, run := range runs {
		if run.Edit == BlockChanged || run.Edit == BlockDeleted {
			for _, flags := range l.flags[old : old+run.Blocks] {
				if flags&blockChargesSpanCells != 0 {
					return nil, nil
				}
			}
		}
		from := len(s.oldAt)
		for index := range run.Blocks {
			switch run.Edit {
			case BlockKept:
				s.oldAt = append(s.oldAt, old+index)
			case BlockChanged, BlockInserted:
				s.oldAt = append(s.oldAt, -1)
			}
		}
		if run.Edit != BlockKept {
			windows = append(windows, spliceWindow{from, len(s.oldAt)})
		}
		if run.Edit != BlockInserted {
			old += run.Blocks
		}
	}
	if s.owned, ok = l.ownedOffsets(offsets); !ok {
		return nil, nil
	}
	if windows, ok = s.widen(windows); !ok {
		return nil, nil
	}
	s.next = &Layout{ends: make([]uint32, blocks), flags: make([]blockFlags, blocks), incremental: true}
	s.out.Grow(len(markdown) + len(markdown)/16)
	for _, w := range windows {
		if !s.write(w) {
			return nil, nil
		}
	}
	if !s.keep(blocks) {
		return nil, nil
	}
	s.out.WriteString(markdown[s.oldCursor:])
	spent := int(l.spanCells) + s.added
	if uint64(s.out.Len()) > math.MaxUint32 || spent >= maxSpanCells {
		return nil, nil
	}
	s.next.spanCells, s.next.size = int32(spent), uint32(s.out.Len())
	return &splicedRendering{markdown: s.out.String(), offsets: s.offsets, layout: s.next}, nil
}

// ownedOffsets is offsets by the old top-level block each lies inside, in order; ok false where one
// lies inside none. A block the serializer wrote nothing for is placed at its next sibling's start,
// so an offset at that point is the empty block's only where it is empty too.
func (l *Layout) ownedOffsets(offsets []BlockOffset) (owned [][]BlockOffset, ok bool) {
	owned = make([][]BlockOffset, len(l.ends))
	block := 0
	for _, offset := range offsets {
		for block < len(l.ends) && !(offset.From >= l.start(block) && offset.To <= int(l.ends[block])) && offset.From >= int(l.ends[block]) {
			block++
		}
		if block == len(l.ends) || offset.From < l.start(block) || offset.To < offset.From || offset.To > int(l.ends[block]) {
			return nil, false
		}
		owned[block] = append(owned[block], offset)
	}
	return owned, true
}

// widen gives each window its context - the block before it, back past each list or block written
// as nothing to another block or the start, and the block after it, past each block written as
// nothing to the block after that - and merges the windows that then overlap or touch. A window
// past the document's start never opens with a kept block whose writing starts with U+FEFF: the
// serializer would write that character as `&#xFEFF;` at the window's first byte, so the window
// takes the block before it too.
func (s *splicer) widen(windows []spliceWindow) ([]spliceWindow, bool) {
	merged := windows[:0]
	for _, w := range windows {
		if w.from > 0 {
			w.from--
		}
		for w.from > 0 {
			carries, ok := s.carriesMarker(w.from - 1)
			if !ok {
				return nil, false
			}
			if !carries && !s.opensWithAMark(w.from) {
				break
			}
			w.from--
		}
		if w.to < len(s.oldAt) {
			w.to++
		}
		for w.to < len(s.oldAt) {
			empty, ok := s.writesNothing(w.to - 1)
			if !ok {
				return nil, false
			}
			if !empty {
				break
			}
			w.to++
		}
		if last := len(merged) - 1; last >= 0 && w.from <= merged[last].to {
			merged[last].to = max(merged[last].to, w.to)
			continue
		}
		merged = append(merged, w)
	}
	return merged, true
}

// opensWithAMark reports whether the new block at index is a kept block whose old writing starts
// with U+FEFF.
func (s *splicer) opensWithAMark(index int) bool {
	old := s.oldAt[index]
	return old >= 0 && strings.HasPrefix(s.markdown[s.l.start(old):s.l.ends[old]], plain.ByteOrderMark)
}

// carriesMarker reports whether the new block at index hands a list marker on to the block after
// it: a list, or a block written as nothing.
func (s *splicer) carriesMarker(index int) (carries, ok bool) {
	if old := s.oldAt[index]; old >= 0 && s.l.flags[old]&blockList != 0 {
		return true, true
	}
	if empty, ok := s.writesNothing(index); !ok || empty {
		return empty, ok
	}
	if s.oldAt[index] >= 0 {
		return false, true
	}
	node, ok := s.block(index)
	return ok && isList(node), ok
}

// writesNothing reports whether the new block at index is written as nothing: an old block whose
// output was empty, or an empty paragraph.
func (s *splicer) writesNothing(index int) (empty, ok bool) {
	if old := s.oldAt[index]; old >= 0 {
		return s.l.start(old) == int(s.l.ends[old]), true
	}
	node, ok := s.block(index)
	return ok && node.Type == "paragraph" && len(node.Children) == 0, ok
}

// block reads the new document's block at index once; ok false where it reads as no block that
// validates under the document.
func (s *splicer) block(index int) (*Node, bool) {
	if s.trees[index] == nil {
		node, err := s.read(index)
		if err != nil || node == nil || !isBlockNodeType(node.Type) || validateNode(node, 1) != nil {
			return nil, false
		}
		s.trees[index] = node
	}
	return s.trees[index], true
}

// keep lays out the kept blocks up to block until, each its old bytes moved by as far as the old
// text not yet copied moves: by the length written so far less where that text begins.
func (s *splicer) keep(until int) bool {
	shift := s.out.Len() - s.oldCursor
	for ; s.newCursor < until; s.newCursor++ {
		old := s.oldAt[s.newCursor]
		if old < 0 {
			return false
		}
		if !s.next.place(s.newCursor, s.l.start(old)+shift, int(s.l.ends[old])+shift, s.l.flags[old]) {
			return false
		}
		for _, offset := range s.owned[old] {
			offset.From += shift
			offset.To += shift
			s.offsets = append(s.offsets, offset)
		}
	}
	return true
}

// write writes window w, after the kept blocks and the old text before it: the old text up to the
// window's first block, or none where the window opens the document, then the window's own writing
// from that block to the end of its last, or to the writing's end where it ends the document.
func (s *splicer) write(w spliceWindow) bool {
	l, markdown := s.l, s.markdown
	oldFrom, oldTo := 0, len(markdown)
	if w.from > 0 {
		if s.oldAt[w.from] < 0 {
			return false
		}
		oldFrom = l.start(s.oldAt[w.from])
	}
	if w.to < len(s.oldAt) {
		if s.oldAt[w.to-1] < 0 {
			return false
		}
		oldTo = int(l.ends[s.oldAt[w.to-1]])
	}
	if oldFrom < s.oldCursor || oldTo < oldFrom || !s.keep(w.from) {
		return false
	}
	children := make([]*Node, w.to-w.from)
	for index := range children {
		node, ok := s.block(w.from + index)
		if !ok {
			return false
		}
		children[index] = node
	}
	// The window writes with the whole budget: no block in it can charge more than the new
	// document's total, which splice keeps below the budget.
	r, err := renderViaEngine(&Node{Type: "doc", Children: children}, maxSpanCells, engineWriting{layout: true, window: true})
	if err != nil || !r.placed || strings.ContainsRune(r.Markdown, '\u0085') {
		return false
	}
	from, to := 0, len(r.Markdown)
	if w.from > 0 {
		from = r.layout.start(0)
	}
	if w.to < len(s.oldAt) {
		to = int(r.layout.ends[len(children)-1])
	}
	s.out.WriteString(markdown[s.oldCursor:oldFrom])
	shift := s.out.Len() - from
	for at := range children {
		index, start, end := w.from+at, r.layout.start(at), int(r.layout.ends[at])
		if old := s.oldAt[index]; old >= 0 && r.Markdown[start:end] != markdown[l.start(old):l.ends[old]] {
			return false
		} else if old < 0 {
			s.added += r.charges[at]
		}
		if !s.next.place(index, start+shift, end+shift, r.layout.flags[at]) {
			return false
		}
	}
	block := 0
	for _, offset := range r.offsets {
		for block < len(children) && !(offset.From >= r.layout.start(block) && offset.To <= int(r.layout.ends[block])) {
			block++
		}
		if block == len(children) {
			return false
		}
		// A kept context block contributes only the offsets the caller kept. In particular,
		// passing no offsets must not mint offsets for the unchanged blocks in the window.
		if old := s.oldAt[w.from+block]; old >= 0 && len(s.owned[old]) == 0 {
			continue
		}
		offset.From += shift
		offset.To += shift
		s.offsets = append(s.offsets, offset)
	}
	s.out.WriteString(r.Markdown[from:to])
	s.oldCursor, s.newCursor = oldTo, w.to
	return true
}
