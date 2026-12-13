package pmdoc

import (
	"math"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Layout is what one whole render (RenderWithLayout) records of the top level of the markdown it
// writes, valid only with that markdown. The render writes the document's top-level blocks
// B0 … Bn-1 as `B0 "\n\n" B1 … "\n\n" Bn-1 "\n"` (renderer.blocks); the layout holds, for each
// block, where its bytes end, what of it the rest of the document depends on (blockFlags) and the
// code line work it spent (codeBlockWork), and whether the render is one that Splice can continue
// at all. It holds 13 bytes for each top-level block and a few words. A Layout is never modified
// once made: Splice answers a new one and leaves the one it was called on valid with the markdown
// it came with.
type Layout struct {
	// ends is each top-level block's end offset in the markdown, the separator after it excluded.
	ends []uint32
	// flags is each top-level block's blockFlags.
	flags []blockFlags
	// code is each top-level block's code line work, and codeReadUnits and codeWritingUnits the
	// whole render's: the sums of the blocks' (finish).
	code                            []codeBlockWork
	codeReadUnits, codeWritingUnits int
	// spanCells is how many empty cells the tables' spans added in all (tableGrid).
	spanCells int
	// incremental reports whether Splice may continue this render: see finish.
	incremental bool
}

// codeBlockWork is the work one top-level block's code spans spent deciding their line endings: the
// units of its reads (codeLineReadBudget) and of its writings again (codeLineWritingBudget). While
// the render reaches no bound, each probe reads the block's containers, the run's prefix and the
// run's own lines, and each writing again writes the run, so a block spends the same work wherever
// it is written with the same footnote labels, other-list-marker flag and spelling of a leading
// U+FEFF of its text (the reference `&#xFEFF;` as the rendering's first character, the character
// itself elsewhere: leadingMarkReference), by a renderer carrying nothing past the blocks before
// it: the conditions under which Splice writes a block's bytes as the whole render does (G4, G5,
// G9, carriesNothingPastABlock).
type codeBlockWork struct {
	readUnits, writingUnits uint32
}

// blockFlags is what a layout records of one top-level block.
type blockFlags uint8

const (
	// blockHoldsFootnoteDefinition: the block holds a footnote definition anywhere in it, whose
	// label every block's rendering reads (footnoteLabelSet).
	blockHoldsFootnoteDefinition blockFlags = 1 << iota
	// blockChargesSpanCells: the block's tables' spans charged the span budget (tableGrid).
	blockChargesSpanCells
	// blockEmptyParagraph: the block is an empty paragraph as written (asWritten), which the
	// render writes as nothing and otherListMarkers skips.
	blockEmptyParagraph
	// blockBulletList and blockOrderedList: the block is a list of that kind, which
	// otherListMarkers compares with the block before it.
	blockBulletList
	blockOrderedList
	blockOtherListMarker
)

// blockMarkerClass is the flags otherListMarkers reads of a block: whether it is an empty
// paragraph, a bullet list, an ordered list, or none of them. otherListMarkers over a container's
// blocks is a function of their classes alone.
const blockMarkerClass = blockEmptyParagraph | blockBulletList | blockOrderedList

func RenderWithLayout(doc *Node) (string, []BlockOffset, *Layout, error) {
	return renderWithLayout(doc, true)
}

// RenderWithLayout is RenderWithLayout of d's tree without validating it again: the renderer's
// own refusals still run, and a panic in it is still an ErrPanic. The zero ValidDocument is
// RenderWithLayout's error for a nil tree.
func (d ValidDocument) RenderWithLayout() (string, []BlockOffset, *Layout, error) {
	return renderWithLayout(d.doc, false)
}

func renderWithLayout(doc *Node, validate bool) (string, []BlockOffset, *Layout, error) {
	r, err := renderDocument(doc, maxSpanCells, validate, true, &codeLineWork{})
	if err != nil {
		return "", nil, nil, err
	}
	return r.b.String(), r.blockOffsets, r.layout, nil
}

// newLayout is a layout about to record blocks top-level blocks, incremental until a check fails.
func newLayout(blocks int) *Layout {
	return &Layout{ends: make([]uint32, 0, blocks), flags: make([]blockFlags, 0, blocks), code: make([]codeBlockWork, 0, blocks), incremental: true}
}

func onlyAnEmptyParagraphLayout() *Layout {
	return &Layout{ends: []uint32{0}, flags: []blockFlags{blockEmptyParagraph}, code: []codeBlockWork{{}}}
}

// record records the top-level block written, which r has just written, with spans the span
// budget and readUnits and writingUnits the code line work r had spent before it.
func (l *Layout) record(r *renderer, written *Node, otherMarker bool, spans, readUnits, writingUnits int) {
	flags := markerClass(written)
	if otherMarker {
		flags |= blockOtherListMarker
	}
	if r.spanBudget != spans {
		flags |= blockChargesSpanCells
	}
	end := r.b.Len()
	if uint64(end) > math.MaxUint32 || !r.carriesNothingPastABlock() {
		l.incremental = false
	}
	l.ends = append(l.ends, uint32(end))
	l.flags = append(l.flags, flags)
	l.code = append(l.code, blockCodeWork(readUnits, writingUnits, r.codeWork))
}

// blockCodeWork is the code line work a block spent, from readUnits and writingUnits, what the
// render had spent before it, to what it has spent after. A render that reaches no bound spends
// less than the budgets, which fit 32 bits.
func blockCodeWork(readUnits, writingUnits int, after *codeLineWork) codeBlockWork {
	return codeBlockWork{readUnits: uint32(after.readUnits - readUnits), writingUnits: uint32(after.writingUnits - writingUnits)}
}

// finish completes the layout of a render of written, a document as written (asWritten), with
// spanCells for its tables' spans, r its last renderer, which first wrote a blank empty code block
// when blankEmptyCode says so. Splice may continue the render (incremental) only where every block
// of a whole render is written by the one rendering Splice reproduces block by block:
//   - at least two top-level blocks: a document holding only an empty paragraph renders as nothing
//     (render), and a single block is not worth splicing;
//   - the first block is not a rule, which renderBlocks rewrites `***` after reading the whole
//     markdown for front matter and the whole document for containers;
//   - no blank empty code block written, whose document render writes again bare where the whole
//     markdown holds a browser-only shape (holdsBrowserOnlyShape);
//   - the whole budget for spans, never spent: a table's cells depend on the budget a render has left
//     only where it reaches 0 (tableGrid takes the budget in min only to leave it 0), so while it
//     never does, every block writes what it writes with any budget that lasts;
//   - no bound of the code line budget reached: every line ending of a code span was then decided
//     by reading it, as with any budget that lasts, and each block's work is its own (codeBlockWork);
//   - every record kept it incremental.
func (l *Layout) finish(written *Node, spanCells int, r *renderer, blankEmptyCode bool) {
	l.spanCells = spanCells - r.spanBudget
	l.codeReadUnits, l.codeWritingUnits = r.codeWork.readUnits, r.codeWork.writingUnits
	l.incremental = l.incremental && len(written.Children) >= 2 && written.Children[0].Type != "hr" &&
		!blankEmptyCode && spanCells == maxSpanCells && r.spanBudget > 0 && !r.codeWork.spent
	for index, block := range written.Children {
		if holdsFootnoteDefinition(block) {
			l.flags[index] |= blockHoldsFootnoteDefinition
		}
	}
}

func markerClass(block *Node) blockFlags {
	switch {
	case block.Type == "paragraph" && len(block.Children) == 0:
		return blockEmptyParagraph
	case block.Type == "bullet_list":
		return blockBulletList
	case block.Type == "ordered_list":
		return blockOrderedList
	}
	return 0
}

// creditedBlock reports whether a node of type typeName is a credited block: a block whose author
// the document service keeps from the write that introduced it until a settlement reads it - an
// ask, whose row a settlement opens, and a decision and a reading, whose node a version's index
// writes with that author. WalkCreditedBlocks visits these.
func creditedBlock(typeName string) bool {
	return typeName == "decision" || typeName == "reading" || TypeWaitsOnPerson(typeName)
}

// holdsBlocks reports whether a node's child can hold a block under it, and so whether a walk over
// the blocks of a document descends into it: text holds none. WalkAskBlocks, WalkCreditedBlocks,
// HoldsAskBlock and holdsFootnoteDefinition walk by this one rule.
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

// holdsFootnoteDefinition reports whether block holds a footnote definition, itself included,
// stopping at the first it finds. It descends as holdsBlocks says. asWritten keeps every node that
// is not inline, so the tree as read and as written answer alike.
func holdsFootnoteDefinition(block *Node) bool {
	if block.Type == "footnote_definition" {
		return true
	}
	for _, child := range block.Children {
		if holdsBlocks(child) && holdsFootnoteDefinition(child) {
			return true
		}
	}
	return false
}

// carriesNothingPastABlock reports whether r, between two top-level blocks, carries nothing into the
// next block's rendering that a fresh renderer would not: no held line start (every inline run ends
// with endLine), no container frame, no pending `***` rule (itemBlocks sets it only for an hr it
// writes next, which clears it), no open code span. Splice renders a block with a fresh renderer, so
// a whole render where this fails anywhere is not incremental. What else a renderer carries is
// exact for another reason (Splice).
func (r *renderer) carriesNothingPastABlock() bool {
	return r.heldLineStart == nil && len(r.scopes) == 0 && !r.asteriskRule && r.inlineCodeFence == "" && !r.inlineCodePadded
}

func (l *Layout) start(index int) int {
	if index == 0 {
		return 0
	}
	return int(l.ends[index-1]) + len("\n\n")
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
// Splice reads; it declines any other (G1).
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

// Splice is the markdown, block offsets and layout of the document after a change to its top-level
// blocks, from markdown and offsets, the rendering l was recorded with, rendering only the changed
// and inserted blocks: exactly what RenderWithLayout writes, answers and records for the new
// document, or ok false, telling the caller to render the document whole. l, markdown and offsets
// stay valid; the answered offsets and layout are valid with the answered markdown, and a kept
// block's offsets share their Attributes with offsets. Runs that keep every block and do nothing
// else answer markdown, offsets and l themselves.
//
// runs is the change, in document order (BlockRun); the caller guarantees that no block they keep
// changed. read answers the new document's top-level block at an index, as ReadBlockForRendering
// reads it: Splice reads each changed and inserted block, each kept block l flags as holding a
// footnote definition, and the new first block where it is an old block other than the first,
// through it, and keeps none of them. offsets is what RenderWithLayout or Splice answered with
// markdown and l. The markdown and the layout answered do not depend on it, so a caller that keeps
// no block offsets passes nil and drops the offsets answered, which then name only the blocks
// Splice rendered.
//
// Each changed or inserted block k is rendered in context: by a renderer whose buffer holds the new
// markdown up to the block, as a whole render's does there, so every read back of the bytes before
// it (endsWith, closesAfterPunctuation, wwwMayFollow, endLine's line and the line before it) reads
// what a whole render reads; with the document's footnote labels, read from the blocks that define
// them; with block k's other-list-marker flag, from the marker classes of the blocks before it, as
// otherListMarkers gives it; with a span budget that lasts; and with the code line budget the kept
// blocks and the blocks rendered before it spent. Each kept block is its old bytes, after the
// separator that ends the block before it. Splice answers ok false unless every guard holds:
//   - G0 l is incremental (finish), markdown is as long as l says, and offsets, in order, each lie
//     inside the old blocks of one run;
//   - G1 every run is of an edit BlockRun names and of at least one block, and the runs take each of
//     l's blocks once;
//   - G2 the new document holds at least two top-level blocks (finish);
//   - G3 the new first block is not a rule (finish), whether it is changed, inserted or an old block
//     the change left first; l's first block was none, since l is incremental;
//   - G4 no changed, inserted or deleted block holds a footnote definition, before or after: the
//     label set every block's escapes read is then the one the kept blocks l flags define;
//   - G5 a changed block's marker class (blockMarkerClass) is what it was, and otherListMarkers over
//     the new document's blocks gives each kept or changed block its recorded other-list-marker
//     flag: so an inserted or deleted block that changes a later block's flag declines;
//   - G6 no changed or deleted block's old rendering charged span cells, no inserted block's
//     rendering charges any, and the budget the old total and the changed blocks' new charges leave
//     stays above 0 after each rendered block: no render of the new document then reaches the
//     budget's end, so every block's bytes are what they are with any budget that lasts (finish),
//     and the new total is the old one and the new charges;
//   - G7 no rendered block writes a blank empty code block, so the whole render of the new document
//     takes no second pass (render);
//   - G8 each rendered block reads, is a block, validates as Validate validates it under the
//     document (depth 1; Validate checks nothing across blocks), and renders without error or
//     panic, leaving the renderer carrying nothing past it (carriesNothingPastABlock);
//   - G9 no kept block whose old bytes start with a U+FEFF of its text moves into the first place
//     or out of it - an old block other than the first that the change leaves first and whose
//     bytes start with the character itself, or the old first block, behind a block now, while
//     markdown starts with the reference `&#xFEFF;` (leadingMarkReference): the renderer writes
//     that character as the reference where it would be the rendering's first character and as
//     itself elsewhere (writeInlineText), so such a block's kept bytes are not what a whole render
//     writes in its new place;
//   - G10 the old render reached no bound of the code line budget (finish), and the rendered blocks
//     reach none either, from a budget that starts at the old totals less the old work of the
//     changed and deleted blocks: under G4, G5, G9 and carriesNothingPastABlock each block spends the
//     work it spends in a whole render (codeBlockWork), so that start plus what the rendered blocks
//     spend is exactly what the whole render of the new document spends, and at each block no less
//     than that render has spent there, which then reaches no bound either and decides every code
//     line ending by reading it, as the splice does. The answered layout records each block's work
//     and the new totals, so a later splice starts from exact totals too.
//
// Why the rest of what a renderer carries across blocks is exact:
//   - The bytes of a block do not depend on the bytes of the blocks before it, and depend on
//     whether any block stands before it only where they start with a U+FEFF of its text (G9):
//     every read back of the markdown written stops at the line feed that ends the separator
//     before the block reading (each inline run's lines start no earlier than its block, and a
//     line's start is found by scanning back to a line feed), so it reads the separator's line
//     feed whatever block stands before it, changed, inserted, or the one a deletion left there.
//   - footnoteLineAt and footnoteLabel: a block compares footnoteLineAt with the start of a line it
//     writes, at or after its own start; a definition before the block began before its separator,
//     so the comparison fails whatever offset it carries, and no rendered block holds a definition
//     (G4). The renderer here starts with none, which fails it too.
//   - labelBrackets is read only under an open link mark (writeInlineRun), and every inline run
//     starts with no mark open and sets it when it opens a link, so a value carried from an earlier
//     block is never read.
//   - asteriskRule, heldLineStart, scopes and the open code span: carriesNothingPastABlock, checked
//     after every block of the whole render (record) and after every block rendered here.
//   - bareEmptyCode and wroteBlankEmptyCode: false in an incremental render (finish) and in each
//     rendered block (G7).
//   - breakLineHTML: set for each rendered block from that block and its written form alone
//     (htmlOnBreakLines), which is the whole render's set within the block, since a hard break's
//     line and the html nodes on it stand in one paragraph.
//   - blockOffsets do not shape the markdown. The renderer records a rendered block's offsets as a
//     whole render records them there, its buffer holding the new markdown up to the block; a kept
//     block's are its old ones, moved by as many bytes as its start moved, since its bytes are its
//     old ones.
//   - codeBreaks starts again at each inline run, which decides its code's line endings from its
//     own bytes, its prefix and its containers alone (codeLinesWritten); tree, codeRuns and
//     codeJoins do not shape the markdown, and Splice answers no tree. The code line budget does
//     shape it once a bound is reached, which G10 rules out.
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
// runs do not take each old block once (G1).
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

func (l *Layout) splice(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error)) (spliced *splicedRendering, err error) {
	defer recoverPanic(&spliced, &err, "splicing a document's blocks")
	if l == nil || !l.incremental || read == nil || len(l.ends) == 0 || len(l.code) != len(l.ends) || len(markdown) != int(l.ends[len(l.ends)-1])+len("\n") {
		return nil, nil
	}
	blocks, ok := newBlocks(runs, len(l.ends))
	if !ok || blocks < 2 || l.movesALeadingMark(markdown, runs) {
		return nil, nil
	}
	labels, ok := l.labelsAfter(runs, read)
	if !ok {
		return nil, nil
	}
	next := newLayout(blocks)
	next.spanCells = l.spanCells
	base := l.codeWorkAfter(runs)
	s := &splicer{
		l:        l,
		markdown: markdown,
		offsets:  offsets,
		read:     read,
		r:        &renderer{footnoteLabels: labels, spanBudget: maxSpanCells - l.spanCells, codeWork: &base},
		next:     next,
	}
	s.r.b.Grow(len(markdown) + len(markdown)/16)
	if len(offsets) > 0 {
		s.r.blockOffsets = make([]BlockOffset, 0, len(offsets)+len(offsets)/16)
	}
	old := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			ok = s.keep(old, old+run.Blocks)
			old += run.Blocks
		case BlockDeleted:
			_, ok = s.takeOffsets(old, old+run.Blocks)
			old += run.Blocks
		case BlockChanged:
			for at := 0; ok && at < run.Blocks; at++ {
				ok = s.render(old)
				old++
			}
		case BlockInserted:
			for at := 0; ok && at < run.Blocks; at++ {
				ok = s.render(-1)
			}
		}
		if !ok {
			return nil, nil
		}
	}
	s.r.b.WriteString("\n")
	next.codeReadUnits, next.codeWritingUnits = base.readUnits, base.writingUnits
	if len(s.offsets) > 0 || uint64(s.r.b.Len()) > math.MaxUint32 {
		return nil, nil
	}
	answered := s.r.blockOffsets
	if len(answered) == 0 {
		// A render that identifies no block answers none (RenderWithLayout).
		answered = nil
	}
	return &splicedRendering{markdown: s.r.b.String(), offsets: answered, layout: s.next}, nil
}

// movesALeadingMark reports whether runs, a change to the document l records, move a kept block
// whose old bytes start with a U+FEFF of its text into the first place or out of it (G9): an old
// block other than the first that the change leaves first and whose bytes in markdown start with
// the character itself, or the old first block, which the change leaves behind a block, where
// markdown starts with leadingMarkReference. Only the first block of a kept run can move so, since
// the first place and the old first block each start a run. It reads markdown and l alone, so a
// change that declines reads and renders no block.
func (l *Layout) movesALeadingMark(markdown string, runs []BlockRun) bool {
	old, index := 0, 0
	for _, run := range runs {
		if run.Edit == BlockKept && (index == 0) != (old == 0) {
			mark := text.ByteOrderMark
			if old == 0 {
				mark = leadingMarkReference
			}
			if strings.HasPrefix(markdown[l.start(old):], mark) {
				return true
			}
		}
		switch run.Edit {
		case BlockKept, BlockChanged:
			old += run.Blocks
			index += run.Blocks
		case BlockDeleted:
			old += run.Blocks
		case BlockInserted:
			index += run.Blocks
		}
	}
	return false
}

// labelsAfter is the label set of the document after runs, read through read from the kept blocks
// l flags as holding a footnote definition, as render reads it from the document as written
// (definedFootnoteLabels over asWritten), at each one's index in the new document. It checks first
// what the old layout alone tells and the first block, so a change that declines reads no more:
// ok false where a changed or deleted block holds a footnote definition or charged span cells (G4,
// G6), or where an old block other than the first comes first and is a rule (G3).
func (l *Layout) labelsAfter(runs []BlockRun, read func(index int) (*Node, error)) (footnoteLabelSet, bool) {
	var defining []*Node
	old, index := 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			if index == 0 && old != 0 {
				first, err := read(0)
				if err != nil || first == nil || first.Type == "hr" {
					return footnoteLabelSet{}, false
				}
			}
			for at := range run.Blocks {
				if l.flags[old+at]&blockHoldsFootnoteDefinition == 0 {
					continue
				}
				block, err := read(index + at)
				if err != nil || block == nil {
					return footnoteLabelSet{}, false
				}
				defining = append(defining, asWritten(block))
			}
			old += run.Blocks
			index += run.Blocks
		case BlockChanged, BlockDeleted:
			for _, flags := range l.flags[old : old+run.Blocks] {
				if flags&(blockHoldsFootnoteDefinition|blockChargesSpanCells) != 0 {
					return footnoteLabelSet{}, false
				}
			}
			old += run.Blocks
			if run.Edit == BlockChanged {
				index += run.Blocks
			}
		case BlockInserted:
			index += run.Blocks
		}
	}
	return definedFootnoteLabels(&Node{Type: "doc", Children: defining}), true
}

// codeWorkAfter is the code line work the splice starts its renderer with: the old render's totals
// less the old work of each changed and deleted block, so that the kept blocks' work stands in it
// from the start and each rendered block adds its own (G10).
func (l *Layout) codeWorkAfter(runs []BlockRun) codeLineWork {
	work := codeLineWork{readUnits: l.codeReadUnits, writingUnits: l.codeWritingUnits}
	old := 0
	for _, run := range runs {
		if run.Edit == BlockInserted {
			continue
		}
		if run.Edit != BlockKept {
			for _, block := range l.code[old : old+run.Blocks] {
				work.readUnits -= int(block.readUnits)
				work.writingUnits -= int(block.writingUnits)
			}
		}
		old += run.Blocks
	}
	return work
}

// splicer is one Splice under way: the old rendering, the old offsets of the old blocks it has not
// taken yet, the renderer writing the new markdown and recording the new offsets, the new layout so
// far, and the list markers of the new blocks so far.
type splicer struct {
	l        *Layout
	markdown string
	offsets  []BlockOffset
	read     func(index int) (*Node, error)
	r        *renderer
	next     *Layout
	markers  listMarkers
}

// separate writes the separator before the next new block, where a block stands before it.
func (s *splicer) separate() {
	if len(s.next.ends) > 0 {
		s.r.b.WriteString("\n\n")
	}
}

// takeOffsets takes the old offsets of old blocks [from, to) from those not taken yet: every one
// that starts no later than the blocks end, each of which must lie inside them (G0).
func (s *splicer) takeOffsets(from, to int) ([]BlockOffset, bool) {
	start, end := s.l.start(from), int(s.l.ends[to-1])
	count := 0
	for count < len(s.offsets) && s.offsets[count].From <= end {
		if offset := s.offsets[count]; offset.From < start || offset.To < offset.From || offset.To > end {
			return nil, false
		}
		count++
	}
	taken := s.offsets[:count]
	s.offsets = s.offsets[count:]
	return taken, true
}

// keep writes old blocks [from, to), unchanged, into the new document: their bytes, their flags,
// their code line work, their ends and their offsets, each moved by as many bytes as their start
// moved. Each keeps its recorded other-list-marker flag (G5).
func (s *splicer) keep(from, to int) bool {
	s.separate()
	start := s.l.start(from)
	shift := s.r.b.Len() - start
	s.r.b.WriteString(s.markdown[start:s.l.ends[to-1]])
	if uint64(s.r.b.Len()) > math.MaxUint32 {
		return false
	}
	for index := from; index < to; index++ {
		flags := s.l.flags[index]
		if s.markers.next(flags&blockMarkerClass) != (flags&blockOtherListMarker != 0) {
			return false
		}
		s.next.ends = append(s.next.ends, uint32(int(s.l.ends[index])+shift))
		s.next.flags = append(s.next.flags, flags)
		s.next.code = append(s.next.code, s.l.code[index])
	}
	taken, ok := s.takeOffsets(from, to)
	if !ok {
		return false
	}
	for _, offset := range taken {
		offset.From += shift
		offset.To += shift
		s.r.blockOffsets = append(s.r.blockOffsets, offset)
	}
	return true
}

// render reads and renders the new document's next block, which changes old block old, or stands
// for no old block where old is -1 (G3, G4, G5, G6, G7, G8, G10). The renderer records the offsets
// of the blocks it identifies as it writes them.
func (s *splicer) render(old int) bool {
	index := len(s.next.ends)
	s.separate()
	node, err := s.read(index)
	if err != nil || node == nil || !isBlockNodeType(node.Type) || validateNode(node, 1) != nil || index == 0 && node.Type == "hr" {
		return false
	}
	if holdsFootnoteDefinition(node) {
		return false
	}
	written, ends := asWrittenWithRunEnds(node)
	class := markerClass(written)
	other := s.markers.next(class)
	if old >= 0 {
		flags := s.l.flags[old]
		if class != flags&blockMarkerClass || other != (flags&blockOtherListMarker != 0) {
			return false
		}
		if _, ok := s.takeOffsets(old, old+1); !ok {
			return false
		}
	}
	r := s.r
	r.otherListMarker = other
	spans, readUnits, writingUnits := r.spanBudget, r.codeWork.readUnits, r.codeWork.writingUnits
	r.breakLineHTML, r.runEnds = htmlOnBreakLines(node, written), ends
	r.block(written, "")
	if r.err != nil || r.wroteBlankEmptyCode || r.spanBudget <= 0 || r.codeWork.spent || !r.carriesNothingPastABlock() || uint64(r.b.Len()) > math.MaxUint32 {
		return false
	}
	flags := class
	if other {
		flags |= blockOtherListMarker
	}
	if r.spanBudget != spans {
		if old < 0 {
			return false
		}
		flags |= blockChargesSpanCells
		s.next.spanCells += spans - r.spanBudget
	}
	s.next.ends = append(s.next.ends, uint32(r.b.Len()))
	s.next.flags = append(s.next.flags, flags)
	s.next.code = append(s.next.code, blockCodeWork(readUnits, writingUnits, r.codeWork))
	return true
}

// listMarkers is otherListMarkers over a container's blocks one block at a time, from each block's
// marker class alone (blockMarkerClass), which is all otherListMarkers reads of a block: the class
// and the flag of the last block that is not an empty paragraph.
type listMarkers struct {
	class blockFlags
	other bool
}

// next is the other-list-marker flag of the next block, of marker class class.
func (m *listMarkers) next(class blockFlags) bool {
	if class == blockEmptyParagraph {
		return false
	}
	other := class&(blockBulletList|blockOrderedList) != 0 && m.class == class && !m.other
	m.class, m.other = class, other
	return other
}
