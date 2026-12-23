package pmdoc

import (
	"errors"
	"math"
	"slices"
)

// Layout is what one whole render (RenderWithLayout) records of the top level of the markdown it
// writes, valid only with that markdown. The render writes the document's top-level blocks
// B0 … Bn-1 as `B0 "\n\n" B1 … "\n\n" Bn-1 "\n"` (renderer.blocks); the layout holds, for each
// block, where its bytes end, what of it the rest of the document depends on (blockFlags), the
// schema version it needs, the cells its tables' spans charged and the footnote labels it
// defines; whether the render is one that Splice can continue at all; and, once a read has
// measured them (MeasureBlocks), what each block's bytes and its own rendering measure
// (blockRecords). It holds no tree. A Layout is never modified once made, but for its records,
// measured once and shared by every copy: Splice answers a new one and leaves the one it was
// called on valid with the markdown it came with.
//
// Each per-block value a caller of this package keeps is one more slice below, or in
// blockRecords, dense where every block holds a value and sparse, under the block's index, where
// few do: the cells its tables' spans charged, the elements it holds that this build cannot
// create, its stored-ask attribute inputs, its check marks, its question blocks and its reader
// state. A value is written where the layout writes the block (Layout.appendRendered, which the
// whole render and a splice's rendered block share, Layout.recordStructure and
// Layout.measureRecords), and a splice takes it into the new layout: for a kept block where
// splicer.keepRun and splicer.carry take the values below, and for a rendered one where
// splicer.render and splicer.measure record them.
type Layout struct {
	// ends is each top-level block's end offset in the markdown, the separator after it excluded.
	ends []uint32
	// flags is each top-level block's blockFlags.
	flags []blockFlags
	// records is what a read measured of each top-level block's bytes (blockRecords), none until
	// one does (MeasureBlocks), or what a splice of a measured layout carried and measured: shared
	// by every copy of the layout. A render's and a splice's own layouts always hold one.
	records *layoutRecords
	// partial is, where records are not measured, the totals of every block's record that an edit
	// took from the stored version (WithDocumentTotals) and the records of the blocks that edit
	// measured itself (MeasureBlock), or what a splice of such a layout answers: nil otherwise.
	// Unlike records, it belongs to one edit's own copy of a layout and is never shared with the
	// room's.
	partial *partialRecords
	// stampedStored belongs to one edit: old byte-span readings with the IDs its stamp assigned,
	// while shared records and aggregate measurements still describe the original rendering.
	stampedStored map[int]blockStored
	// census is, where records are not measured, the carry unit of each top-level block the carry
	// reads something of, which the render recorded off its own writing (renderer.blocks) and a
	// splice keeps (carry_census.go), and nil where no render recorded one.
	census *[]blockCarryUnit
	// emptyRootAttrs records the root projection no per-block comparison can see.
	emptyRootAttrs bool
	// labels is, for each top-level block that defines footnote labels, the labels it defines,
	// in document order: the document's own labels, as the nodes of its definitions name them,
	// which the renderer escapes every block's text against (Layout.FootnoteLabels), kept in
	// place of a read of every block that holds a definition. A document whose blocks define
	// none holds none.
	labels []blockLabels
	// sources is, for each top-level block whose own parse at its place defines footnote labels,
	// those labels as their source bytes spell them (sourceLabelsAt), in document order: what
	// the whole parse matches a call against, a `[^n]: note` the renderer wrote from a reference
	// and text among them, which no definition node holds. Every block's parse reads its calls
	// against them (footnoteKeys), and G4 holds each block to its own. A document whose blocks'
	// parses define none holds none.
	sources []blockLabels
	// folded says two of those labels spell one key two ways (foldedLabels), where a block read
	// alone can resolve a call otherwise than the whole parse: a footnote-label case, which no
	// splice takes (finish).
	folded bool
	// labelsFold says two of the labels the document defines as its nodes name them (labels,
	// FootnoteLabels) are spellings the parser reads as one (foldedLabels): the verdict the
	// stored guard reads (storedGuard), worked out once where the labels are recorded, by the
	// render's measure and by a splice that writes label records of its own, and kept with the
	// records by a splice that keeps them whole, so an edit pays nothing for it in proportion to
	// the labels the document defines.
	labelsFold bool
	// marked is the index of each top-level block the writer rule marks (VerbatimTextCause) but a
	// front-matter node, in document order: a splice decides the block's narrowed flag again where
	// the block after it changed, reading the block as written through the splice's reader
	// (splicer.decide). No layout keeps the block's node, so a room keeps no tree of it.
	marked []int32
	// footnotes is what the readers of l's blocks take the document's footnote labels as: the
	// set a render of one of them escapes against, a function of labels, and the keys a parse of
	// one of them reads its calls against, a function of sources, both made once for the
	// document (layoutFootnotes), by the render or the splice that recorded the layout, so an
	// edit of a document defining thousands of labels builds neither again.
	footnotes layoutFootnotes
	// charges is, for each top-level block whose tables' spans charged the budget, the cells it
	// charged, in document order: a splice gives a block it renders again the budget its old
	// charge held, and the document's spanCells is the sum of them. A document with no spanned
	// table holds none.
	charges []blockCharge
	// uncreatable, carried, questions, askAttributes and checkMarks are in records
	// (blockRecords), measured with the blocks' bytes.
	// spanCells is how many empty cells the tables' spans added in all (tableGrid).
	spanCells int
	// incremental reports whether Splice may continue this render: see finish.
	incremental bool
	// carriesState says a block of the whole render left the renderer holding state into the block
	// after it (renderer.carriesNothingPastABlock), so that block's bytes depend on the one before
	// it: no splice continues such a render, and a load ahead of a version that recorded one
	// declines (VersionBlocks).
	carriesState bool
	// readerRefused holds the top-level indexes whose live text the transaction reader refuses.
	// It is sparse: documents written by this editor hold none.
	readerRefused []int
	// readerErrors parallels readerRefused, retaining the strict reader's refusal
	// captured when that live block was last read or flagged.
	readerErrors []error
	// measuredBlocks reports whether each block's bytes read as the whole document's parse reads
	// them there, so that records measured of them stand for that parse: a render of a document
	// holding a block flagged blockVerbatimText, or whose first block opens front matter its own
	// bytes leave open, reads none so (readRenderingBlock).
	measuredBlocks bool
	// bareEmptyCode says the render wrote empty code blocks with their fences alone
	// (emptyCodeWrittenBare), as a block written alone at its place writes them too
	// (readsItsBytes). A splice keeps it.
	bareEmptyCode bool
	// carryWholeCause names why no carry is composed from this layout's records (Layout.CarryStream):
	// the render wrote an empty code block with a line between its fences, or its spans ran past
	// the budget. A layout it is set on is not incremental, so no splice answers one.
	carryWholeCause string
}

// blockCharge is the empty cells one top-level block's tables' spans added to their rows
// (tableGrid), kept under the block's index for the blocks that added any.
type blockCharge struct {
	block, cells int32
}

// blockFlags is what a layout records of one top-level block.
type blockFlags uint16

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
	// blockVerbatimText: the block holds text the renderer writes as it stands (VerbatimTextCause)
	// that, read at its place together with the block after it, is refused, does not read back as
	// the block as written or changes how that block reads (the narrowed rule, pairDeclines), so
	// no block of the document it stands in reads as its own bytes alone.
	blockVerbatimText
	// blockBrowserDrops is a top-level container hidden by an unclosed front-matter opener.
	blockBrowserDrops
	// blockUnheldSpread: the block as written holds a list or list item that holds no spread,
	// which its bytes read back holding (holdsUnheldSpread), so a record measured from its bytes
	// alone does not count it as spreading where the record of the block as written does
	// (keptTotalsFromBytes).
	blockUnheldSpread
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
	r, err := renderDocument(doc, maxSpanCells, validate, true)
	if err != nil {
		return "", nil, nil, err
	}
	r.layout.emptyRootAttrs = len(writtenAttrs(doc)) == 0
	return r.b.String(), exactOffsets(r.blockOffsets), r.layout, nil
}

// exactOffsets is offsets in a slice of exactly their length. A room keeps a whole render's
// offsets beside its rendering for as long as it holds it, and the render grows them by append
// (renderer.block), whose spare capacity would stay with them: one copy of the offsets per whole
// render frees it. A splice keeps its own bounded spare room (Layout.splice) and is not copied.
func exactOffsets(offsets []BlockOffset) []BlockOffset {
	if cap(offsets) == len(offsets) {
		return offsets
	}
	exact := make([]BlockOffset, len(offsets))
	copy(exact, offsets)
	return exact
}

// newLayout is a layout about to record blocks top-level blocks, incremental until a check fails.
func newLayout(blocks int) *Layout {
	return &Layout{ends: make([]uint32, 0, blocks), flags: make([]blockFlags, 0, blocks), incremental: true}
}

func onlyAnEmptyParagraphLayout() *Layout {
	return &Layout{
		ends: []uint32{0}, flags: []blockFlags{blockEmptyParagraph}, measuredBlocks: true, emptyRootAttrs: true,
		records: heldRecords(&blockRecords{blocks: []blockRecord{emptyBlockRecord()}, since: []int32{int32(DocumentSince(&Node{Type: "paragraph"}))}}),
	}
}

func (l *Layout) record(r *renderer, written *Node, otherMarker bool, spans int) {
	end := r.b.Len()
	if !r.carriesNothingPastABlock() {
		l.carriesState = true
	}
	if uint64(end) > math.MaxUint32 || l.carriesState {
		l.incremental = false
	}
	l.appendRendered(renderedFlags(written, otherMarker), end, spans-r.spanBudget)
}

// renderedFlags is what a top-level block, written as written, flags of its own shape wherever a
// render writes it (Layout.record, splicer.render): its marker class, whether a front-matter
// opener the browser leaves unclosed hides it (blockBrowserDrops), and whether it was written with
// its kind's other list marker (other).
func renderedFlags(written *Node, other bool) blockFlags {
	flags := markerClass(written)
	if carryBrowserDrops(written) {
		flags |= blockBrowserDrops
	}
	if other {
		flags |= blockOtherListMarker
	}
	if holdsUnheldSpread(written) {
		flags |= blockUnheldSpread
	}
	return flags
}

// holdsUnheldSpread reports whether node, written as written, holds a list or list item that
// holds no spread, in the nodes a block's stored spreads read (storedSpreads).
func holdsUnheldSpread(node *Node) bool {
	if derivedAttribute(node.Type) == "spread" {
		if _, held := listSpread(node).Get(); !held {
			return true
		}
	}
	if isTextblock(node.Type) {
		return false
	}
	for _, child := range writtenChildren(node) {
		if holdsUnheldSpread(child) {
			return true
		}
	}
	return false
}

// appendRendered records one top-level block a renderer has just written, the whole render's
// (Layout.record) or a splice's (splicer.render), as the next block of l: its end, its flags and
// the cells its tables' spans charged, where they charged any, with blockChargesSpanCells. Its
// records, the schema version it needs among them, are measured by the first read that needs them
// for a whole render (MeasureBlocks), and by splicer.measure for a block a splice of a measured
// layout renders, right after it.
func (l *Layout) appendRendered(flags blockFlags, end, charged int) {
	if charged > 0 {
		flags |= blockChargesSpanCells
		l.charges = append(l.charges, blockCharge{block: int32(len(l.ends)), cells: int32(charged)})
	}
	l.ends = append(l.ends, uint32(end))
	l.flags = append(l.flags, flags)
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
//   - the whole budget for spans, and no table cut short for want of it (spansCutShort): what a
//     table writes depends on the budget only where the budget runs out while the table asks for
//     more, so while none was cut short, every block writes what it writes with any budget that
//     lasts;
//   - every record kept it incremental;
//   - the first block opens no front matter its own bytes leave open (opensFrontMatterItLeavesOpen):
//     which blocks lie inside that front matter can change through any later block's line, so no
//     block of it reads as its own bytes alone, and the layout takes its labels and flags from the
//     whole parse (Layout.recordStructure);
//   - no two labels the blocks' parses define fold to one key (folded): the first definition by
//     key that a call resolves to can change through a change that keeps the label set.
//
// Every commit to a document that is not incremental renders whole, the room's and an agent's,
// so its layout always is a fresh render's.
func (l *Layout) finish(written *Node, spanCells int, r *renderer, blankEmptyCode bool) {
	l.spanCells = spanCells - r.spanBudget
	l.bareEmptyCode = r.bareEmptyCode
	if blankEmptyCode {
		l.carryWholeCause = causeBlankEmptyCode
	}
	if r.spansCutShort {
		l.carryWholeCause = causeSpansPastTheBudget
	}
	l.incremental = l.incremental && len(written.Children) >= 2 && written.Children[0].Type != "hr" &&
		!blankEmptyCode && spanCells == maxSpanCells && !r.spansCutShort
	for index, block := range written.Children {
		if holdsFootnoteDefinition(block) {
			l.flags[index] |= blockHoldsFootnoteDefinition
		}
	}
	wholeFront := len(written.Children) > 0 && opensFrontMatterItLeavesOpen(written.Children[0], r.b.Bytes())
	l.recordStructure(written, r.b.Bytes(), r.footnoteLabels, wholeFront)
	l.incremental = l.incremental && !wholeFront && !l.folded
	l.labels = exactLabelRecords(l.labels)
}

// exactLabelRecords gives rebuilt label records an exact backing slice. A splice can start with
// the old record count and finish with fewer or more; unlike slices.Clip, copying the records
// when needed releases the old backing array rather than hiding its capacity from size accounting.
// An ordinary edit that keeps every definition borrows the already exact slice and copies nothing.
func exactLabelRecords(labels []blockLabels) []blockLabels {
	if len(labels) == 0 {
		return nil
	}
	if len(labels) == cap(labels) {
		return labels
	}
	exact := make([]blockLabels, len(labels))
	copy(exact, labels)
	return exact
}

// Since is the schema version the document l was recorded with needs, DocumentSince of its whole
// tree: the largest since of its top-level blocks, which MeasureBlocks measured of each of them,
// beside the root node's own, which no block holds. doc is that document's tree, read for its root
// node alone where l's records are measured, and whole (DocumentSince) where they are not. The
// blocks are measured as the render wrote them (asWritten), which keeps every element the manifest
// declares but the marks the renderer drops; those are declared since 1, as the root node is, so
// they raise the answer nowhere (TestTheBlocksSinceEqualsDocumentSince holds the two together).
func (l *Layout) Since(doc *Node) int {
	records := l.measuredRecords()
	if records == nil {
		if doc == nil {
			return 0
		}
		return DocumentSince(doc)
	}
	since := 0
	if doc != nil {
		since = DocumentSince(&Node{Type: doc.Type, Attrs: doc.Attrs, Marks: doc.Marks})
	}
	for _, block := range records.since {
		since = max(since, int(block))
	}
	return since
}

// WithTransactionReaderRefusals attaches the live reader's flags to an immutable layout.
// Both slices are owned by the caller and are not modified after this call.
func (l *Layout) WithTransactionReaderRefusals(refused []int, failures []error) *Layout {
	if l == nil || slices.Equal(l.readerRefused, refused) && slices.EqualFunc(l.readerErrors, failures, func(a, b error) bool {
		return errors.Is(a, b) && errors.Is(b, a)
	}) {
		return l
	}
	next := *l
	next.readerRefused = refused
	next.readerErrors = failures
	return &next
}

// TransactionReaderRefused says this layout holds a block the transaction reader refuses.
func (l *Layout) TransactionReaderRefused() bool {
	return l != nil && len(l.readerRefused) > 0
}

// TransactionReaderError is the first strict-reader refusal in document order.
// The errors belong to the same immutable block content as the recorded flags;
// choosing one reads no live block.
func (l *Layout) TransactionReaderError() error {
	if l != nil {
		for _, err := range l.readerErrors {
			if err != nil {
				return err
			}
		}
	}
	return nil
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

// creditedBlock names blocks whose introducing author settlement retains.
func creditedBlock(typeName string) bool {
	return typeName == "decision" || typeName == readingType || TypeWaitsOnPerson(typeName)
}

// holdsBlocks reports whether a node's child can hold a block under it, and so whether a walk over
// the blocks of a document descends into it: text holds none. WalkAskBlocks, WalkCreditedBlocks,
// HoldsAskBlock and holdsFootnoteDefinition walk by this one rule.
func holdsBlocks(child *Node) bool {
	return child.Type != "text"
}

// WalkCreditedBlocks visits every credited block in document order, wherever it stands,
// node itself included. The id is the block's BlockIDAttr, "" when absent. It does not
// descend into text, which holds no block (holdsBlocks).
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
