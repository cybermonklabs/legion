package pmdoc

import (
	"crypto/sha256"
	"errors"
	"math"
	"slices"
	"strings"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Layout is what one whole render (RenderWithLayout) records of the top level of the markdown it
// writes, valid only with that markdown. The render writes the document's top-level blocks
// B0 … Bn-1 as `B0 "\n\n" B1 … "\n\n" Bn-1 "\n"` (renderer.blocks); the layout holds, for each
// block, where its bytes end, what of it the rest of the document depends on (blockFlags), what
// its bytes and its own rendering measure (blockRecord), the schema version it needs, the cells
// its tables' spans charged and the footnote labels it defines; and whether the render is one
// that Splice can continue at all. It holds those few bytes for each top-level block and a few
// words. A Layout is never modified once made: Splice answers a new one and leaves the one it
// was called on valid with the markdown it came with.
//
// Each per-block value a caller of this package keeps is one more slice below, dense where every
// block holds a value and sparse, under the block's index, where few do: the cells its tables'
// spans charged, the elements it holds that this build cannot create, its stored-ask attribute
// inputs, its canonical ask wording and digests, its check marks, its question blocks and its
// reader state. A value is written where the layout writes the block (Layout.record and Layout.measure), and a splice
// takes it into the new layout: for a kept block where splicer.keepRun takes the values below,
// and for a rendered one where splicer.render records them.
type Layout struct {
	// ends is each top-level block's end offset in the markdown, the separator after it excluded.
	ends []uint32
	// flags is each top-level block's blockFlags.
	flags []blockFlags
	// blocks is what the render measured of each top-level block (blockRecord), as many as ends,
	// or none where the render measured no block (measuredBlocks).
	blocks []blockRecord
	// stored retains exceptional stored readings and the spread slots needed by alignment.
	stored []blockStored
	// emptyRootAttrs records the root projection no per-block comparison can see.
	emptyRootAttrs bool
	// since is the schema version each top-level block needs (DocumentSince of the block as
	// written), as many as ends: the document's own is the largest of them and the root node's
	// (Layout.Since).
	since []int32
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
	// marked is, for each top-level block the writer rule marks (VerbatimTextCause) but a
	// front-matter node, the block as written, in document order: the node a splice decides
	// the block's narrowed flag again from, where the block after it changed (blockMarked).
	marked []blockMarked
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
	// uncreatable is, for each top-level block holding an element this build reads but cannot
	// create (refuseUncreatable), those elements. Almost every document holds none.
	uncreatable []blockElements
	// carried is, for each top-level block the readers of the document's text carry something
	// into - a fenced code block opened before it, the document's open front matter - what they
	// carry there (blockCarry), in document order: the state a block-local mention scan and a
	// block-local question-block read start from. Almost every document holds none.
	carried []blockCarried
	// questions is every question block the document's top-level blocks declare, in document
	// order, each under the index of the block that declares it: the document's own
	// (Layout.QuestionBlocks), kept in place of a read of the whole markdown. A document that
	// declares none holds none.
	questions []blockQuestion
	// askAttributes records, for each top-level block, the attributes its ask blocks carry
	// that their type declares (Layout.AskAttributeBlocks), in document order. This metadata
	// stays available to callers. Approval carry compares recorded variants through
	// Layout.CarryStream rather than re-rendering these blocks. A document with no ask holds none.
	askAttributes []askBlockAttributes
	// checkMarks records marked check block ids by top-level block (Layout.MarkedCheckIDs),
	// in document order. This metadata stays available to callers. Approval carry uses
	// Layout.CarryStream's recorded variants with gained marks removed, without re-rendering.
	// Almost every document holds none.
	checkMarks []checkBlockMarks
	// carryUnits retain static variants and compact agreement facts only for sensitive blocks.
	carryUnits         []blockCarryUnit
	carryWholeCause    string
	carryBareEmptyCode bool
	// spanCells is how many empty cells the tables' spans added in all (tableGrid).
	spanCells int
	// incremental reports whether Splice may continue this render: see finish.
	incremental bool
	// readerRefused holds the top-level indexes whose live text the transaction reader refuses.
	// It is sparse: documents written by this editor hold none.
	readerRefused []int
	// readerErrors parallels readerRefused, retaining the strict reader's refusal
	// captured when that live block was last read or flagged.
	readerErrors []error
	// measuredBlocks reports whether blocks holds a measure of each block's bytes that the
	// whole document's parse makes of them: a render of a document holding a block flagged
	// blockVerbatimText, or whose first block opens front matter its own bytes leave open,
	// measures none, since no block of it reads as its own bytes alone (readRenderingBlock).
	measuredBlocks bool
}

// blockCharge is the empty cells one top-level block's tables' spans added to their rows
// (tableGrid), kept under the block's index for the blocks that added any.
type blockCharge struct {
	block, cells int32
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
	// blockVerbatimText: the block holds text the renderer writes as it stands (VerbatimTextCause)
	// that, read at its place together with the block after it, is refused, does not read back as
	// the block as written or changes how that block reads (the narrowed rule, pairDeclines), so
	// no block of the document it stands in reads as its own bytes alone.
	blockVerbatimText
	// blockBrowserDrops is a top-level container hidden by an unclosed front-matter opener.
	blockBrowserDrops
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
	return r.b.String(), r.blockOffsets, r.layout, nil
}

// newLayout is a layout about to record blocks top-level blocks, incremental until a check fails.
func newLayout(blocks int) *Layout {
	return &Layout{ends: make([]uint32, 0, blocks), flags: make([]blockFlags, 0, blocks), blocks: make([]blockRecord, 0, blocks), since: make([]int32, 0, blocks), incremental: true}
}

func onlyAnEmptyParagraphLayout() *Layout {
	return &Layout{
		ends: []uint32{0}, flags: []blockFlags{blockEmptyParagraph}, blocks: []blockRecord{emptyBlockRecord()},
		since: []int32{int32(DocumentSince(&Node{Type: "paragraph"}))}, measuredBlocks: true, emptyRootAttrs: true,
	}
}

func (l *Layout) record(r *renderer, written, source *Node, otherMarker bool, spans int) {
	flags := markerClass(written)
	if carryBrowserDrops(written) {
		flags |= blockBrowserDrops
	}
	if otherMarker {
		flags |= blockOtherListMarker
	}
	if charge := spans - r.spanBudget; charge > 0 {
		flags |= blockChargesSpanCells
		l.charges = append(l.charges, blockCharge{block: int32(len(l.ends)), cells: int32(charge)})
	}
	end := r.b.Len()
	if uint64(end) > math.MaxUint32 || !r.carriesNothingPastABlock() {
		l.incremental = false
	}
	l.ends = append(l.ends, uint32(end))
	l.flags = append(l.flags, flags)
	l.blocks = append(l.blocks, blockRecord{})
	l.since = append(l.since, int32(DocumentSince(written)))
	l.recordCarryUnit(len(l.ends)-1, written, source, r, r.b.Bytes()[l.start(len(l.ends)-1):end])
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
//     whole parse (Layout.measure);
//   - no two labels the blocks' parses define fold to one key (folded): the first definition by
//     key that a call resolves to can change through a change that keeps the label set.
//
// Every commit to a document that is not incremental renders whole, the room's and an agent's,
// so its layout always is a fresh render's.
func (l *Layout) finish(written *Node, spanCells int, r *renderer, blankEmptyCode bool) {
	l.spanCells = spanCells - r.spanBudget
	l.carryBareEmptyCode = r.bareEmptyCode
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
	l.measure(written, r.b.Bytes(), r.footnoteLabels, wholeFront)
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
// tree: the largest since of its top-level blocks, which the render recorded as it wrote each of
// them, beside the root node's own, which no block holds. doc is that document's tree, read for
// its root node alone. The blocks are measured as the render wrote them (asWritten), which keeps
// every element the manifest declares but the marks the renderer drops; those are declared since
// 1, as the root node is, so they raise the answer nowhere (TestTheBlocksSinceEqualsDocumentSince
// holds the two together).
func (l *Layout) Since(doc *Node) int {
	since := 0
	if doc != nil {
		since = DocumentSince(&Node{Type: doc.Type, Attrs: doc.Attrs, Marks: doc.Marks})
	}
	for _, block := range l.since {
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

// WalkAskWordings visits the immutable wording records in document order. A nil wording records
// an ask the wording reader cannot parse, rather than a missing record. Kept blocks share these
// facts through their carry units; only rendered blocks extract their wording again.
func (l *Layout) WalkAskWordings(visit func(id string, wording *AskWording)) {
	if l == nil {
		return
	}
	for _, block := range l.carryUnits {
		for _, fact := range block.unit.Nodes {
			if fact.Ask != nil {
				visit(fact.ID, fact.Wording)
			}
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

// creditedBlock names blocks whose introducing author settlement retains.
func creditedBlock(typeName string) bool {
	return typeName == "decision" || typeName == "reading" || TypeWaitsOnPerson(typeName)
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

// The cause of each decline: the case an agent edit renders its document whole for. Every decline
// of AgentSplice answers one, which the agent edit's write path logs.
const (
	// causeRefusedContent: the document holds content the transaction reader refuses
	// (TransactionReaderRefused), which an agent edit's splice declines.
	causeRefusedContent = "refused content"
	// causeNotSpliceable: the rendering, the offsets or the change is not one a splice
	// continues (G0, G1).
	causeNotSpliceable = "the rendering is not one a splice continues"
	// causeFewerThanTwoBlocks: the new document holds fewer than two top-level blocks (G2).
	causeFewerThanTwoBlocks = "fewer than two blocks"
	// causeRuleFirst: the new document's first block is a rule (G3).
	causeRuleFirst = "a rule first or becoming first"
	// causeLabelChanged: the change adds or removes a footnote label (G4).
	causeLabelChanged = "a footnote label added or removed"
	// causeSpansPastTheBudget: a deleted block charged span cells, or the budget cut a table a
	// rendered block writes short (G6).
	causeSpansPastTheBudget = "table spans past their budget"
	// causeBlankEmptyCode: a rendered block writes a blank empty code block (G7).
	causeBlankEmptyCode = "a blank empty code block"
	// causeBlockRefused: a block does not read, validate or render (G8).
	causeBlockRefused = "a block does not read, validate or render"
	// causeFirstBlockChanged: the change moves which block is the document's first and that
	// block holds front matter, which an agent edit's splice declines (G9).
	causeFirstBlockChanged = "the document's first block changed"
	// causeLeadingMarkMoved: a kept block's content U+FEFF changes spelling at the start (G10).
	causeLeadingMarkMoved = "a byte order mark moved to or from the first place"
)

// Splice is the markdown, block offsets and layout of the document after a change to its top-level
// blocks, from markdown and offsets, the rendering l was recorded with, rendering only the blocks
// the change touched: exactly what RenderWithLayout writes, answers and records for the new
// document, or ok false, telling the caller to render the document whole. l, markdown and offsets
// stay valid; the answered offsets and layout are valid with the answered markdown, and a kept
// block's offsets share their Attributes with offsets. Runs that keep every block and do nothing
// else answer markdown, offsets and l themselves.
//
// runs is the change, in document order (BlockRun); the caller guarantees that no block they keep
// changed. read answers the new document's top-level block at an index, as ReadBlockForRendering
// reads it: Splice reads each changed and inserted block, each kept block whose other-list-marker
// flag the change flips (G5) and the block whose place as the document's first the change changed
// (G9), through it, and keeps none of them. It reads no kept block for the footnote labels it
// defines: the layout keeps them. offsets is what RenderWithLayout or Splice answered with
// markdown and l. The markdown and the layout answered do not depend on it, so a caller that keeps
// no block offsets passes nil and drops the offsets answered, which then name only the blocks
// Splice rendered.
//
// Each rendered block k is rendered in context: by a renderer whose buffer holds the new markdown
// up to the block, as a whole render's does there, so every read back of the bytes before it
// (endsWith, closesAfterPunctuation, wwwMayFollow, endLine's line and the line before it) reads
// what a whole render reads; with the document's footnote labels, the layout's for the blocks the
// change leaves alone and read for the ones it touched; with block k's other-list-marker flag,
// from the marker classes of the blocks before it, as otherListMarkers gives it; and with the
// span budget the whole one less every other block's charge leaves. Each kept block is its old
// bytes, after the separator that ends the block before it. Splice answers ok false unless every
// guard holds, each with the cause AgentSplice names it with:
//   - G0 l is incremental (finish), markdown is as long as l says, and offsets, in order, each lie
//     inside the old blocks of one run;
//   - G1 every run is of an edit BlockRun names and of at least one block, and the runs take each of
//     l's blocks once;
//   - G2 the new document holds at least two top-level blocks (finish);
//   - G3 the new first block is not a rule (finish), whether it is changed, inserted or an old block
//     the change left first; l's first block was none, since l is incremental;
//   - G4 the document defines the same footnote labels before and after, so the label set every
//     block's escapes read is the one it was: a kept block's labels are the ones the layout keeps
//     and a changed or inserted block's are read as it now stands, and a label added or removed
//     declines; and each block's own parse at its place defines the labels it defined, as their
//     source bytes spell them (Layout.sources), which every block's parse reads its calls
//     against: a deleted block defined none, an inserted one defines none and a changed, rendered
//     or moved one defines the ones its old block defined, and a parse-defined label added or
//     removed declines with the same cause;
//   - G5 declines nothing: a block whose marker class (blockMarkerClass) the change changed is
//     rendered as the change's own blocks are, and so is every later block whose other-list-marker
//     flag that then flips, which AgentSplice answers apart;
//   - G6 no deleted block's rendering charged span cells, whose charge the new document no longer
//     holds, and no table a rendered block writes is cut short for want of budget (spansCutShort):
//     a rendered block has the whole budget less every other block's charge, which is what a whole
//     render of the new document has there or less, so a block that writes its spans whole here
//     writes them whole there, and the new total is the other blocks' charges and the new ones;
//   - G7 no rendered block writes a blank empty code block, so the whole render of the new document
//     takes no second pass (render);
//   - G8 each rendered block reads, is a block, validates as Validate validates it under the
//     document (depth 1; Validate checks nothing across blocks), and renders without error or
//     panic, leaving the renderer carrying nothing past it (carriesNothingPastABlock);
//   - G9 a block the change makes the document's first, or leaves no longer first, carries the
//     flags it carries there: front matter opens on a document's first line and nowhere else, so
//     the same node elsewhere writes markdown that reads as a rule and the lines after it, and
//     the splice reads that one block again for the flag (movedFlags). It is the one block whose
//     flags its place decides; AgentSplice declines where the move sets that flag, as it declines
//     every document holding such text. A new first block that opens front matter its own bytes
//     leave open declines, rendered or kept, since such a document is not incremental (finish);
//   - G10 no kept block whose old bytes start with a U+FEFF of its text moves into the first place
//     or out of it - an old block other than the first that the change leaves first and whose
//     bytes start with the character itself, or the old first block, behind a block now, while
//     markdown starts with the reference `&#xFEFF;` (leadingMarkReference): the renderer writes
//     that character as the reference where it would be the rendering's first character and as
//     itself elsewhere (writeInlineText), so such a block's kept bytes are not what a whole render
//     writes in its new place.
//
// The narrowed flag of verbatim text (blockVerbatimText) is decided again for each block the
// writer rule marks that the splice renders, for each kept one whose place as the first the
// change changed, and for each kept one whose following block the change changed (splicer.follow),
// from its rendering read together with its new follower (declinesAt); every other kept block
// keeps its flag, since its bytes, its follower's bytes and the labels both are read with are
// what they were. Splice records the flag and declines nothing for it.
//
// Why the rest of what a renderer carries across blocks is exact:
//   - The bytes of a block do not depend on the bytes of the blocks before it, and depend on
//     whether any block stands before it only where they start with a U+FEFF of its text (G10):
//     every read back of the markdown written stops at the line feed that ends the separator
//     before the block reading (each inline run's lines start no earlier than its block, and a
//     line's start is found by scanning back to a line feed), so it reads the separator's line
//     feed whatever block stands before it, changed, inserted, or the one a deletion left there.
//   - footnoteLineAt and footnoteLabel: a block compares footnoteLineAt with the start of a line it
//     writes, at or after its own start, and a definition in a block before it began before its
//     separator, so the comparison fails whatever offset it carries. A rendered block that holds a
//     definition sets them for its own lines, where a whole render sets them too.
//   - labelBrackets is read only under an open link mark (writeInlineRun), and every inline run
//     starts with no mark open and sets it when it opens a link, so a value carried from an earlier
//     block is never read.
//   - asteriskRule, heldLineStart, scopes and the open code span: carriesNothingPastABlock, checked
//     after every block of the whole render (record) and after every block rendered here.
//   - bareEmptyCode and wroteBlankEmptyCode: false in an incremental render (finish) and in each
//     rendered block (G7).
//   - breakLineHTML and runEnds are computed for each rendered block, so their inline-node keys
//     refer to that block's written tree rather than the previous block's.
//   - blockOffsets do not shape the markdown. The renderer records a rendered block's offsets as a
//     whole render records them there, its buffer holding the new markdown up to the block; a kept
//     block's are its old ones, moved by as many bytes as its start moved, since its bytes are its
//     old ones.
func (l *Layout) Splice(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool) {
	spliced, splicedOffsets, layout, ok, _, _ := l.spliceRendering(markdown, offsets, runs, read, false)
	return spliced, splicedOffsets, layout, ok
}

// AgentSplice is Splice for an agent edit's write path. Beside Splice's rendering it answers
// the cause of a decline and the
// index in the new document of each block it rendered beyond the change's changed and inserted
// ones, ascending: the later blocks whose other-list-marker flag a marker class the change
// changed flips (G5).
//
// It takes two declines more than Splice: a document whose layout before or after the change
// flags a block (blockVerbatimText: text the renderer writes as it stands that does not read back
// at its place, the narrowed rule of VerbatimTextCause) renders whole, with the cause "verbatim
// text", and one whose blocks' parses define two labels that fold to one key (folded) renders
// whole with the cause of a footnote label added or removed. A room's commit calls Splice, which
// records the flag and splices beside a flagged block as it always has.
func (l *Layout) AgentSplice(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int) {
	return l.spliceRendering(markdown, offsets, runs, read, true)
}

// SpliceSum is the SHA-256 of the markdown AgentSplice answers for the same change, which is
// sha256.Sum256 of that markdown, with ok and the cause AgentSplice's: a decline sums nothing.
//
// It builds the new document once, in the renderer's own buffer, where each block it renders
// reads back the bytes before it as a whole render's does, and sums those bytes in place: no
// string of the new document is made, and nothing of it is copied for the sum, so a caller that
// wants only the sum holds no second document. A change that keeps every block sums the
// rendering l was recorded with, through one buffer of its own.
func (l *Layout) SpliceSum(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error)) ([32]byte, bool, string) {
	spliced, kept, cause := l.spliceDecision(markdown, offsets, runs, read, true, true)
	switch {
	case cause != "":
		return [32]byte{}, false, cause
	case kept:
		return markdownSum(markdown), true, ""
	}
	return spliced.sum, true, ""
}

// spliceRendering is Splice, and AgentSplice where agent says so.
func (l *Layout) spliceRendering(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error), agent bool) (string, []BlockOffset, *Layout, bool, string, []int) {
	spliced, kept, cause := l.spliceDecision(markdown, offsets, runs, read, agent, false)
	switch {
	case cause != "":
		return "", nil, nil, false, cause, nil
	case kept:
		return markdown, offsets, l, true, "", nil
	}
	return spliced.markdown, spliced.offsets, spliced.layout, true, "", spliced.rendered
}

// spliceDecision is what Splice, AgentSplice and SpliceSum share: the declines a change takes
// before a byte of it is written, the change that keeps every block, which is the rendering l
// was recorded with itself (kept, with no splice made), and the splice otherwise, summed in
// place of written out where summed says so. cause is the decline, "" where there is none.
func (l *Layout) spliceDecision(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error), agent, summed bool) (*splicedRendering, bool, string) {
	if agent {
		if l.TransactionReaderRefused() {
			return nil, false, causeRefusedContent
		}
		if cause := l.verbatimCause(); cause != "" {
			return nil, false, cause
		}
		if l != nil && l.folded {
			return nil, false, causeLabelChanged
		}
	}
	if l != nil && keepsEvery(runs, len(l.ends)) {
		return nil, true, ""
	}
	spliced, err := l.splice(markdown, offsets, runs, read, agent, summed)
	switch {
	case err != nil || spliced == nil:
		// A panic the recovery caught: a bug here, not a shape of the change (recoverPanic).
		return nil, false, causeBlockRefused
	case spliced.cause != "":
		return nil, false, spliced.cause
	}
	return spliced, false, ""
}

// markdownSum is sha256.Sum256 of markdown, read into the sum through one buffer on the stack:
// a document of any size costs those bytes and no copy of itself.
func markdownSum(markdown string) [32]byte {
	sum := sha256.New()
	var buffer [4096]byte
	for at := 0; at < len(markdown); at += len(buffer) {
		sum.Write(buffer[:copy(buffer[:], markdown[at:])])
	}
	return [32]byte(sum.Sum(nil))
}

// verbatimCause is "verbatim text" where a block of l is flagged by the narrowed rule
// (blockVerbatimText), and "" where none is.
func (l *Layout) verbatimCause() string {
	if l == nil || !l.holdsFlaggedBlock() {
		return ""
	}
	return verbatimTextCause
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
	// rendered is the index in the new document of each block the splice rendered beyond the
	// change's changed and inserted ones, ascending (G5).
	rendered []int
	// sum is sha256.Sum256 of the new document's bytes, taken where the caller asked for the
	// sum in place of the markdown (SpliceSum), which leaves markdown "".
	sum [32]byte
	// cause is why the splice declined, "" where it did not.
	cause string
}

func (l *Layout) splice(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error), agent, summed bool) (spliced *splicedRendering, err error) {
	defer recoverPanic(&spliced, &err, "splicing a document's blocks")
	if l == nil || !l.incremental || read == nil || len(l.ends) == 0 || len(markdown) != int(l.ends[len(l.ends)-1])+len("\n") {
		return &splicedRendering{cause: causeNotSpliceable}, nil
	}
	blocks, ok := newBlocks(runs, len(l.ends))
	if !ok {
		return &splicedRendering{cause: causeNotSpliceable}, nil
	}
	if blocks < 2 {
		return &splicedRendering{cause: causeFewerThanTwoBlocks}, nil
	}
	if l.movesALeadingMark(markdown, runs) {
		return &splicedRendering{cause: causeLeadingMarkMoved}, nil
	}
	change, cause := l.readChange(markdown, runs, read)
	if cause != "" {
		return &splicedRendering{cause: cause}, nil
	}
	// The new document defines the labels the old one defines, in the same order, where the
	// change leaves every definition alone (spliceChange.labelsKept), so the set every block it
	// renders escapes against is the one the layout holds, built once for the document. A
	// change that touches a definition reads the new labels' own. The keys every block it
	// measures reads its calls against are the layout's in either case: each block's parse
	// defines the labels it defined (G4), so the labels they are made from are the ones they were.
	footnotes := l.footnotes
	switch {
	case !change.labelsKept:
		footnotes = footnotesOf(change.labels, l.footnoteKeys())
	case !footnotes.made:
		footnotes = footnotesOf(l.FootnoteLabels(), l.footnoteKeys())
	}
	next := newLayout(blocks)
	next.spanCells = l.spanCells
	next.footnotes = footnotes
	next.emptyRootAttrs = l.emptyRootAttrs
	// Where the change leaves every definition alone and moves no block's index, the new
	// document defines the labels the old one defines, each under the block that defines it
	// there: the new layout takes the old one's records as they stand and the splice appends
	// none of them, since a Layout is never modified once made. Where it must build them, it
	// builds them at the length it will need, so a document of thousands of definitions is not
	// grown through repeated appends.
	keepIndexes := blocksKeepTheirIndexes(runs)
	keptLabels := change.labelsKept && keepIndexes
	switch {
	case keptLabels:
		next.labels, next.labelsFold = l.labels, l.labelsFold
	case len(l.labels) > 0:
		next.labels = make([]blockLabels, 0, len(l.labels))
	}
	// Where the change moves no block's index, every block of the new document stands under the
	// index it had, and each one the splice renders is held to defining, by its own parse, the
	// labels it defined (render, G4), so the new layout takes the old one's source records as they
	// stand, as it takes its label records, and the splice appends none of them.
	if keepIndexes {
		next.sources = l.sources
	}
	keptStored := keepIndexes && len(l.stored) > 0 && !runsTouchSorted(runs, l.stored, func(r blockStored) int32 { return r.block })
	switch {
	case keptStored:
		next.stored = l.stored
	case len(l.stored) > 0:
		next.stored = make([]blockStored, 0, len(l.stored))
	}
	keptCarryUnits := keepIndexes && len(l.carryUnits) > 0 && !runsTouchSorted(runs, l.carryUnits, func(r blockCarryUnit) int32 { return r.block })
	switch {
	case keptCarryUnits:
		next.carryUnits = l.carryUnits
	case len(l.carryUnits) > 0:
		next.carryUnits = make([]blockCarryUnit, 0, len(l.carryUnits))
	}
	s := &splicer{
		l:              l,
		markdown:       markdown,
		offsets:        offsets,
		read:           read,
		r:              &renderer{footnoteLabels: footnotes.set, spanBudget: maxSpanCells - l.spanCells},
		next:           next,
		touched:        change.touched,
		moved:          change.moved,
		agent:          agent,
		footnotes:      footnotes,
		keptLabels:     keptLabels,
		keptSources:    keepIndexes,
		keptStored:     keptStored,
		keptCarryUnits: keptCarryUnits,
		pending:        -1,
	}
	slack := min(len(markdown)/16, max(2048, len(change.touched)*2048))
	s.r.b.Grow(len(markdown) + slack)
	if len(offsets) > 0 {
		offsetSlack := min(len(offsets)/16, max(16, len(change.touched)*16))
		s.r.blockOffsets = make([]BlockOffset, 0, len(offsets)+offsetSlack)
	}
	old := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			ok = s.keep(old, old+run.Blocks)
			old += run.Blocks
		case BlockDeleted:
			if _, ok = s.takeOffsets(old, old+run.Blocks); !ok {
				s.cause = causeNotSpliceable
			}
			old += run.Blocks
		case BlockChanged:
			for at := 0; ok && at < run.Blocks; at++ {
				ok = s.render(s.takeTouched(), old)
				old++
			}
		case BlockInserted:
			for at := 0; ok && at < run.Blocks; at++ {
				ok = s.render(s.takeTouched(), -1)
			}
		}
		if !ok {
			return &splicedRendering{cause: s.cause}, nil
		}
	}
	// The kept block the writer rule marks that the change left last, or before blocks it
	// deleted, has another follower than it had, or none; each block the splice must decide the
	// narrowed flag of is decided now that every byte of the new document is written.
	if s.pending >= 0 && s.pendingOld+1 < len(l.ends) {
		s.decide = append(s.decide, blockMarked{block: int32(s.pending), node: s.pendingNode})
	}
	written := s.r.b.Bytes()
	for _, marked := range s.decide {
		if next.declinesAt(marked.node, written, int(marked.block), footnotes.keys) {
			next.flags[marked.block] |= blockVerbatimText
		} else {
			next.flags[marked.block] &^= blockVerbatimText
		}
	}
	// Label records the splice wrote itself carry a verdict of their own (Layout.labelsFold).
	if !keptLabels {
		next.labelsFold = foldedLabels(next.FootnoteLabels())
	}
	// The new document's measure is its own (Layout.measure), and an agent edit's splice
	// declines a document whose blocks read otherwise than their own bytes (AgentSplice).
	next.measuredBlocks = !next.holdsFlaggedBlock()
	if agent && !next.measuredBlocks {
		return &splicedRendering{cause: verbatimTextCause}, nil
	}
	s.r.b.WriteString("\n")
	if len(s.offsets) > 0 || uint64(s.r.b.Len()) > math.MaxUint32 {
		return &splicedRendering{cause: causeNotSpliceable}, nil
	}
	answered := s.r.blockOffsets
	if len(answered) == 0 {
		// A render that identifies no block answers none (RenderWithLayout).
		answered = nil
	}
	next.labels = exactLabelRecords(next.labels)
	if len(next.stored) == 0 {
		next.stored = nil
	}
	if len(next.carryUnits) == 0 {
		next.carryUnits = nil
	}
	if summed {
		// The sum reads the buffer the splice wrote, so the new document is never copied into
		// a string of its own.
		return &splicedRendering{sum: sha256.Sum256(s.r.b.Bytes()), offsets: answered, layout: s.next, rendered: s.rendered}, nil
	}
	// The markdown is the buffer the splice wrote, taken as a string without a copy, as
	// strings.Builder.String takes its own: the renderer writes through a bytes.Buffer, which it
	// truncates and reads back, so the new document is one copy of its bytes rather than two.
	//
	// That holds only while nothing writes the buffer once the string is taken, and nothing does:
	// the renderer is this splice's own (made above, in the splicer, and pooled nowhere), this is
	// the splice's last use of it, and no value the splice answers holds the renderer, the splicer
	// or a slice of the buffer - every record the splice made of its bytes (measure, carry,
	// recordCarryUnit, declinesAt) compared them or copied them out. A change that keeps the
	// renderer past this line, writes its buffer after it or pools it must take the copy back.
	written = s.r.b.Bytes()
	return &splicedRendering{markdown: unsafe.String(unsafe.SliceData(written), len(written)), offsets: answered, layout: s.next, rendered: s.rendered}, nil
}

// movesALeadingMark reports whether runs, a change to the document l records, move a kept block
// whose old bytes start with a U+FEFF of its text into the first place or out of it (G10): an old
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

// spliceChange is what one pass over the runs reads of a change before a byte of the new document
// is written (readChange): whether the change leaves the document's footnote labels as they
// stand and, where it does not, the labels it leaves, the blocks the splice renders and the kept
// blocks whose place as the document's first the change changed.
type spliceChange struct {
	// labelsKept says the change renders no block that defines a footnote label and leaves no
	// block that defined one, so the new document defines the labels the old one defines, in
	// document order: the kept blocks are every block that defines one and they keep their
	// order. The splice then takes the set and the keys the layout holds (Layout.footnotes) and
	// labels is empty, so a change beside thousands of definitions lists none of them.
	labelsKept bool
	labels     []string
	touched    []touchedBlock
	moved      []movedFirstBlock
}

// movedFirstBlock is a kept block the change made the document's first or left no longer first:
// its index in the new document and the flags it carries there, which are the ones the layout
// recorded for it but for a front-matter node's verbatim-text flag, read anew
// (VerbatimTextCause); the narrowed flag of any other block the writer rule marks is decided
// again where the splice carries it (splicer.carry).
type movedFirstBlock struct {
	index   int
	flags   blockFlags
	written *Node
}

// readChange is what the splice must know of runs before it writes: whether the change leaves
// the document's footnote labels as they stand and, where it does not, the labels the document
// defines after it, in document order, the blocks it changed and inserted, read once each and
// kept for the render, the kept blocks whose place as the first the change changed, and the
// cause of a decline the change takes before a byte of it is written. The labels are the ones
// render reads from the document as written (definedFootnoteLabels over asWritten): a kept
// block's are the ones the layout keeps, so no unchanged block is read for them;
// a changed or inserted block's are read as it now stands. A label added or removed
// declines (G4), a deleted block whose parse defined a label among them, as do a deleted block
// that charged span cells (G6), an old block other than the first that the change makes first
// and that is a rule (G3), and a block that does not read (G8). markdown is l's rendering.
func (l *Layout) readChange(markdown string, runs []BlockRun, read func(index int) (*Node, error)) (spliceChange, string) {
	change := spliceChange{labelsKept: true}
	old, index := 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			// Only a run's first block can stand first in one document and not in the other:
			// every later block of the run stands past index 0 in both.
			if run.Blocks > 0 && (old == 0) != (index == 0) {
				moved, cause := l.movedFlags(markdown, read, old, index)
				if cause != "" {
					return spliceChange{}, cause
				}
				change.moved = append(change.moved, moved)
			}
			old, index = old+run.Blocks, index+run.Blocks
		case BlockChanged, BlockInserted:
			for range run.Blocks {
				node, err := read(index)
				if err != nil || node == nil {
					return spliceChange{}, causeBlockRefused
				}
				written, ends := asWrittenWithRunEnds(node)
				labels := FootnoteDefinitionLabels(written)
				change.touched = append(change.touched, touchedBlock{node: node, written: written, labels: labels, ends: ends})
				change.labelsKept = change.labelsKept && len(labels) == 0
				index++
			}
			if run.Edit == BlockChanged {
				change.labelsKept = change.labelsKept && !l.definesLabels(old, old+run.Blocks)
				old += run.Blocks
			}
		case BlockDeleted:
			for _, flags := range l.flags[old : old+run.Blocks] {
				if flags&blockChargesSpanCells != 0 {
					return spliceChange{}, causeSpansPastTheBudget
				}
			}
			if l.definesSources(old, old+run.Blocks) {
				return spliceChange{}, causeLabelChanged
			}
			change.labelsKept = change.labelsKept && !l.definesLabels(old, old+run.Blocks)
			old += run.Blocks
		}
	}
	if change.labelsKept {
		return change, ""
	}
	change.labels = l.spliceLabels(runs, change.touched)
	if !sameLabels(l.FootnoteLabels(), change.labels) {
		return spliceChange{}, causeLabelChanged
	}
	return change, ""
}

// definesLabels reports whether any of old blocks [from, to) holds a footnote definition, whose
// labels the layout keeps for it (blockHoldsFootnoteDefinition, Layout.measure): the blocks the
// change leaves behind, whose labels the new document keeps only where the change keeps them.
func (l *Layout) definesLabels(from, to int) bool {
	for _, flags := range l.flags[from:to] {
		if flags&blockHoldsFootnoteDefinition != 0 {
			return true
		}
	}
	return false
}

// spliceLabels is the footnote labels the document defines after the change runs makes, in
// document order: a kept block's as the layout keeps them, and a changed or inserted block's as
// readChange read them off that block (touched, in document order). Only a change that renders
// or leaves behind a definition is read for them (spliceChange.labelsKept).
func (l *Layout) spliceLabels(runs []BlockRun, touched []touchedBlock) []string {
	var labels []string
	old, at, took := 0, 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			for block := range run.Blocks {
				var kept []string
				if kept, at = l.labelsFrom(at, old+block); len(kept) > 0 {
					labels = append(labels, kept...)
				}
			}
			old += run.Blocks
		case BlockChanged, BlockInserted:
			for range run.Blocks {
				labels = append(labels, touched[took].labels...)
				took++
			}
			if run.Edit == BlockChanged {
				old += run.Blocks
			}
		case BlockDeleted:
			old += run.Blocks
		}
	}
	return labels
}

// blocksKeepTheirIndexes reports whether runs leaves every block of the document where it
// stands: it inserts none and deletes none, so the new document's nth top-level block stands
// for the old document's nth, changed or kept. The per-block values the layout keeps under a
// block's index are then the ones it keeps now, under the indexes they hold now.
func blocksKeepTheirIndexes(runs []BlockRun) bool {
	for _, run := range runs {
		if run.Edit != BlockKept && run.Edit != BlockChanged {
			return false
		}
	}
	return true
}

// labelsFrom is the footnote labels old block index defines, as the render that wrote it recorded
// them, and the place in l.labels to read the next block's from: the labels are kept in block
// order and readChange reads them in that order, so each is found in one step.
func (l *Layout) labelsFrom(at, index int) ([]string, int) {
	for at < len(l.labels) && l.labels[at].block < int32(index) {
		at++
	}
	if at < len(l.labels) && l.labels[at].block == int32(index) {
		return l.labels[at].labels, at
	}
	return nil, at
}

// movedFlags is the flags old block old carries at index, which the change made the document's
// first or left no longer first: the ones the layout recorded for it, with a front-matter node's
// verbatim-text flag read again, since a front-matter node writes front matter the parser reads
// back as such only as the document's first block (VerbatimTextCause) and writes markdown that
// reads as a rule and the lines after it anywhere else. Every other block holds the flags it
// held, and the one block that moved is the one read. A rule the change makes the document's
// first declines (G3), and so does a front-matter node it makes first that its own bytes do not
// close (G9: such a document is not incremental, finish); an agent edit's splice declines the
// block whose flag the move sets, as it declines every block holding verbatim text (G9,
// splicer.keepRun). The block's own parse at its new place, from its bytes in markdown, l's
// rendering, must define the labels it defined at its old one (G4): front matter first hides the
// definitions its lines make anywhere else.
func (l *Layout) movedFlags(markdown string, read func(index int) (*Node, error), old, index int) (movedFirstBlock, string) {
	block, err := read(index)
	if err != nil || block == nil {
		return movedFirstBlock{}, causeBlockRefused
	}
	if index == 0 && block.Type == "hr" {
		return movedFirstBlock{}, causeRuleFirst
	}
	written := asWritten(block)
	if index == 0 && written.Type == "frontmatter" && !closedFrontMatter(written) {
		return movedFirstBlock{}, verbatimTextCause
	}
	if !slices.Equal(sourceLabelsAt(markdown[l.start(old):l.ends[old]], index == 0), l.sourcesOf(old)) {
		return movedFirstBlock{}, causeLabelChanged
	}
	flags := l.flags[old]
	if written.Type == "frontmatter" {
		flags &^= blockVerbatimText
		if VerbatimTextCause(written, index == 0) != "" {
			flags |= blockVerbatimText
		}
	}
	return movedFirstBlock{index: index, flags: flags, written: written}, ""
}

// sameLabels reports whether a document defines the same footnote labels before and after a
// change, in any order: the escapes every block writes read the labels as a set
// (footnoteLabelSet), so a change that leaves the set alone writes what a whole render writes. A
// label two blocks define stands in the list twice, and a change that drops one of the two
// declines, since the comparison keeps them apart.
func sameLabels(before, after []string) bool {
	switch {
	case len(before) != len(after):
		return false
	case len(before) == 0 || slices.Equal(before, after):
		return true
	}
	ours, theirs := slices.Clone(before), slices.Clone(after)
	slices.Sort(ours)
	slices.Sort(theirs)
	return slices.Equal(ours, theirs)
}

// footnoteLabelsOf is the label set a render of a document defining labels writes with, from the
// labels alone: what definedFootnoteLabels reads from that document's definitions.
func footnoteLabelsOf(labels []string) footnoteLabelSet {
	set := newFootnoteLabelSet()
	for _, label := range labels {
		set.add(label)
	}
	return set
}

// layoutFootnotes is a document's footnote labels as the readers of its blocks take them: the
// set a render of one of them escapes against (footnoteLabelSet) and the keys a parse of one of
// them reads its calls against (FootnoteLabelKeys), each built once for the document, where the
// render or the splice that recorded the layout had the labels in hand. made says they were
// built: a layout no render handed them to builds them on demand and keeps neither, since a
// Layout is never modified once made.
type layoutFootnotes struct {
	set  footnoteLabelSet
	keys FootnoteLabelKeys
	made bool
}

// footnotesOf is the set of a document defining labels, in document order, which its blocks'
// renders escape against, and keys, the keys of the labels its blocks' parses define.
func footnotesOf(labels []string, keys FootnoteLabelKeys) layoutFootnotes {
	return layoutFootnotes{set: footnoteLabelsOf(labels), keys: keys, made: true}
}

// footnoteKeys is the keys of the footnote labels l's document's blocks define as their own
// parses spell them (keyFootnoteSources of SourceLabels), which a parse of one of its blocks reads
// that block's calls against: made once for the document, so a write that reads several of its
// blocks keys the labels no second time.
func (l *Layout) footnoteKeys() FootnoteLabelKeys {
	if l != nil && l.footnotes.made {
		return l.footnotes.keys
	}
	return keyFootnoteSources(l.SourceLabels())
}

// splicer is one Splice under way: the old rendering, the old offsets of the old blocks it has not
// taken yet, the renderer writing the new markdown and recording the new offsets, the new layout so
// far, the list markers of the new blocks so far, and what one pass over the runs read of the
// change (readChange).
type splicer struct {
	l        *Layout
	markdown string
	offsets  []BlockOffset
	read     func(index int) (*Node, error)
	r        *renderer
	next     *Layout
	markers  listMarkers
	// touched is the blocks the change changed or inserted, in document order, and at is how
	// many of them the splice has taken.
	touched []touchedBlock
	at      int
	// moved is the kept blocks whose place as the document's first the change changed, with the
	// flags they carry there (movedFirstBlock): the old first block and the new one, so two at
	// the most.
	moved []movedFirstBlock
	// rendered is the index in the new document of each block the splice rendered beyond those
	// (G5), ascending.
	rendered []int
	// agent says this splice is an agent edit's, which declines a document holding a block the
	// narrowed rule flags (AgentSplice).
	agent bool
	// cause is why the splice declined, "" while it has not.
	cause string
	// footnotes is the new document's footnote labels as its readers take them, the set every
	// block it renders escapes against and the keys every block it measures reads its calls
	// against: the ones the old layout holds where the change leaves every definition alone
	// (spliceChange.labelsKept), which is the same document's, and the new labels' own
	// otherwise. The new layout takes them, so no later reader of it keys them again.
	footnotes layoutFootnotes
	// keptLabels says the new layout took the old one's label records whole, since the change
	// leaves every definition alone and moves no block's index (blocksKeepTheirIndexes): the
	// splice writes none of them, and atLabels is unread.
	keptLabels bool
	// keptSources says the new layout took the old one's source records whole, since the change
	// moves no block's index (blocksKeepTheirIndexes): the splice writes none of them.
	keptSources bool
	// keptStored and keptCarryUnits say the new layout shares the old layout's immutable stored
	// and carry-unit slices while no rendered block adds to them and no block index moved. A
	// rendered block that adds an entry or a list-marker rerender copies the prefix before
	// writing (unshareStored, unshareCarryUnits).
	keptStored     bool
	keptCarryUnits bool
	// atLabels is how far the splice has read the old layout's labels while it carries its kept
	// blocks (splicer.carry), which it carries in document order.
	atLabels         int
	atStored         int
	atCarry          int
	atCharges        int
	atMoved          int
	atElements       int
	atQuestions      int
	atCarried        int
	atAskAttributes  int
	atCheckMarks     int
	atRerenderLabels int
	atSources        int
	atMarked         int
	// decide is each block of the new document the writer rule marks whose narrowed flag the
	// splice decides once every byte of it is written (declinesAt), with its node as written: each
	// such block it renders, each kept one whose place as the first it changed, and each kept one
	// whose follower it changed. pending is the new index of the last kept block the writer rule
	// marks whose follower the splice has not written yet, -1 where there is none, with its old
	// index and its node (splicer.follow).
	decide      []blockMarked
	pending     int
	pendingOld  int
	pendingNode *Node
	// scan is what the readers of the document's text carry into the next block the splice
	// writes (blockCarry): the fence open where it begins and whether the document's front
	// matter is still open there. The splice keeps what the layout recorded for the blocks it
	// keeps while it stands where that render stood, and reads a block again where a block it
	// rendered left another state behind (carryScan).
	scan blockCarry
}

// follow takes the next block of the new document, old block old kept where old is not -1 and a
// rendered block otherwise, empty where its rendering is no byte, as the follower of the pending
// kept block the writer rule marks: the block right after it in the old document keeps it
// pending past an empty one and settles it past any other, since its follower is the one it had,
// and any other block makes its narrowed flag one the splice decides again.
func (s *splicer) follow(old int, empty bool) {
	if s.pending < 0 {
		return
	}
	if old >= 0 && old == s.pendingOld+1 {
		if empty {
			s.pendingOld = old
			return
		}
		s.pending = -1
		return
	}
	s.decide = append(s.decide, blockMarked{block: int32(s.pending), node: s.pendingNode})
	s.pending = -1
}

// sourcesFrom is the labels old block old defines as its parse spells them (Layout.sources), read
// through a cursor, since the splice asks for them in document order.
func (s *splicer) sourcesFrom(old int) []string {
	for s.atSources < len(s.l.sources) && s.l.sources[s.atSources].block < int32(old) {
		s.atSources++
	}
	if s.atSources < len(s.l.sources) && s.l.sources[s.atSources].block == int32(old) {
		return s.l.sources[s.atSources].labels
	}
	return nil
}

// takeBlock is the records of old block old, read through the cursor at: it passes the records
// of every block before old, answers old's own and leaves at past them. records are in block
// order, the order a splice carries its kept blocks in.
func takeBlock[T any](records []T, at *int, block func(T) int32, old int) []T {
	for *at < len(records) && block(records[*at]) < int32(old) {
		*at++
	}
	from := *at
	for *at < len(records) && block(records[*at]) == int32(old) {
		*at++
	}
	return records[from:*at]
}

// touchedBlock keeps each written tree paired with its run ends, whose keys identify rewritten
// text nodes, so rendering needs no second projection of the block.
type touchedBlock struct {
	node, written *Node
	labels        []string
	ends          runEnds
}

// decline records why the splice declined and answers false, the answer every step of it gives
// for a decline.
func (s *splicer) decline(cause string) bool {
	s.cause = cause
	return false
}

// takeTouched is the next block the change changed or inserted, in document order.
func (s *splicer) takeTouched() touchedBlock {
	block := s.touched[s.at]
	s.at++
	return block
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

// keep writes old blocks [from, to) into the new document: the stretches the change leaves as they
// are as their old bytes, and every block whose other-list-marker flag the change flips rendered
// again, with the marker its place now gives it (G5).
func (s *splicer) keep(from, to int) bool {
	for from < to {
		markers, end := s.markers, from
		for end < to {
			flags, ahead := s.l.flags[end], markers
			if ahead.next(flags&blockMarkerClass) != (flags&blockOtherListMarker != 0) {
				break
			}
			markers, end = ahead, end+1
		}
		if end > from {
			if !s.keepRun(from, end) {
				return false
			}
			s.markers = markers
		}
		if end < to {
			if !s.rerender(end) {
				return false
			}
			end++
		}
		from = end
	}
	return true
}

// keepRun writes old blocks [from, to), unchanged, into the new document: their bytes, their flags,
// their ends, the per-block values the layout keeps of them and their offsets, each moved by as
// many bytes as their start moved. Each keeps its recorded other-list-marker flag, which keep made
// sure the change leaves as it was (G5).
func (s *splicer) keepRun(from, to int) bool {
	s.separate()
	start := s.l.start(from)
	shift := s.r.b.Len() - start
	s.r.b.WriteString(s.markdown[start:s.l.ends[to-1]])
	if uint64(s.r.b.Len()) > math.MaxUint32 {
		return s.decline(causeNotSpliceable)
	}
	for index := from; index < to; index++ {
		at := len(s.next.ends)
		flags := s.keptFlags(index, at)
		if s.agent && flags&blockVerbatimText != 0 {
			// The change made this block no longer the document's first, where its front
			// matter writes markdown that reads otherwise (G9).
			return s.decline(causeFirstBlockChanged)
		}
		s.next.ends = append(s.next.ends, uint32(int(s.l.ends[index])+shift))
		s.next.flags = append(s.next.flags, flags)
		s.next.since = append(s.next.since, s.l.since[index])
		if charge := s.charge(index); charge > 0 {
			s.next.charges = append(s.next.charges, blockCharge{block: int32(at), cells: int32(charge)})
		}
		s.carry(index, s.markdown[s.l.start(index):s.l.ends[index]])
	}
	taken, ok := s.takeOffsets(from, to)
	if !ok {
		return s.decline(causeNotSpliceable)
	}
	for _, offset := range taken {
		offset.From += shift
		offset.To += shift
		s.r.blockOffsets = append(s.r.blockOffsets, offset)
	}
	return true
}

// keptFlags is the flags old block old carries at index, its place in the new document: the ones
// the layout recorded for it, or the ones read anew where the change made it the document's first
// or left it no longer first (movedFirstBlock).
func (s *splicer) keptFlags(old, index int) blockFlags {
	for s.atMoved < len(s.moved) && s.moved[s.atMoved].index < index {
		s.atMoved++
	}
	if s.atMoved < len(s.moved) && s.moved[s.atMoved].index == index {
		return s.moved[s.atMoved].flags
	}
	return s.l.flags[old]
}

// charge reads span charges in old-block order, skipping deleted and replaced entries.
func (s *splicer) charge(index int) int {
	for s.atCharges < len(s.l.charges) && s.l.charges[s.atCharges].block < int32(index) {
		s.atCharges++
	}
	if s.atCharges < len(s.l.charges) && s.l.charges[s.atCharges].block == int32(index) {
		return int(s.l.charges[s.atCharges].cells)
	}
	return 0
}

// rerender reads old block old, which the change left as it was, and renders it again: the change
// flipped its other-list-marker flag, so its list writes the other marker (G5). The answer reports
// it among the blocks rendered beyond the change's own.
func (s *splicer) rerender(old int) bool {
	s.unshareStored(old)
	s.unshareCarryUnits(old)
	index := len(s.next.ends)
	node, err := s.read(index)
	if err != nil || node == nil {
		return s.decline(causeBlockRefused)
	}
<<<<<<< ours
	written := asWritten(node)
=======
	labels, at := s.l.labelsFrom(s.atRerenderLabels, old)
	s.atRerenderLabels = at
	s.rendered = append(s.rendered, index)
	written, ends := asWrittenWithRunEnds(node)
	return s.render(touchedBlock{node: node, written: written, labels: labels, ends: ends}, old)
}

// runsTouchSorted reports whether any BlockChanged run overlaps a record's block index in sorted
// records. Called only when blocksKeepTheirIndexes holds, so every run is BlockKept or BlockChanged.
func runsTouchSorted[T any](runs []BlockRun, records []T, block func(T) int32) bool {
	old := 0
	for _, run := range runs {
		if run.Edit == BlockChanged {
			at, _ := slices.BinarySearchFunc(records, int32(old), func(record T, target int32) int {
				return int(block(record) - target)
			})
			if at < len(records) && int(block(records[at])) < old+run.Blocks {
				return true
			}
		}
		if run.Edit != BlockInserted {
			old += run.Blocks
		}
	}
	return false
}

func (s *splicer) unshareStored(before int) {
	if !s.keptStored {
		return
	}
	s.keptStored = false
	at, _ := slices.BinarySearchFunc(s.l.stored, int32(before), func(record blockStored, target int32) int {
		return int(record.block - target)
	})
	dst := make([]blockStored, at, len(s.l.stored)+1)
	copy(dst, s.l.stored[:at])
	s.next.stored = dst
	s.atStored = at
}

func (s *splicer) unshareCarryUnits(before int) {
	if !s.keptCarryUnits {
		return
	}
	s.keptCarryUnits = false
	at, _ := slices.BinarySearchFunc(s.l.carryUnits, int32(before), func(record blockCarryUnit, target int32) int {
		return int(record.block - target)
	})
	dst := make([]blockCarryUnit, at, len(s.l.carryUnits)+1)
	copy(dst, s.l.carryUnits[:at])
	s.next.carryUnits = dst
	s.atCarry = at
}

// render writes block, the new document's next block, which stands for old block old, or for no
// old block where old is -1 (G3, G4, G6, G7, G8, G9). The renderer records the offsets of the
// blocks it identifies as it writes them. A block the writer rule marks takes its narrowed flag
// once the block after it is written too (splicer.decide), a front-matter node by its place.
func (s *splicer) render(block touchedBlock, old int) bool {
	index := len(s.next.ends)
	s.follow(-1, false)
	s.separate()
	node, written := block.node, block.written
	r := s.r
	r.beginCarryBlock()
	if !isBlockNodeType(node.Type) || validateNode(node, 1) != nil {
		return s.decline(causeBlockRefused)
	}
	if index == 0 && node.Type == "hr" {
		return s.decline(causeRuleFirst)
	}
	if index == 0 && written.Type == "frontmatter" && !closedFrontMatter(written) {
		// A first block that opens front matter its own bytes leave open makes a document no
		// splice continues (finish).
		return s.decline(verbatimTextCause)
	}
>>>>>>> theirs
	class := markerClass(written)
	other := s.markers.next(class)
	if old >= 0 {
		if _, ok := s.takeOffsets(old, old+1); !ok {
			return s.decline(causeNotSpliceable)
		}
	}
	r.carryStart = r.b.Len()
	r.otherListMarker = other
	// The budget the block's own spans held in the old rendering is the budget's again, so that
	// it writes here what a whole render of the new document writes there (G6).
	charge := 0
	if old >= 0 {
		charge = s.charge(old)
		r.spanBudget += charge
	}
	spans := r.spanBudget
<<<<<<< ours
	r.breakLineHTML = htmlOnBreakLines(node, written)
=======
	start := r.b.Len()
	r.breakLineHTML, r.runEnds = htmlOnBreakLines(node, written), block.ends
>>>>>>> theirs
	r.block(written, "")
	switch {
	case r.err != nil || !r.carriesNothingPastABlock() || uint64(r.b.Len()) > math.MaxUint32:
		return s.decline(causeBlockRefused)
	case r.wroteBlankEmptyCode:
		return s.decline(causeBlankEmptyCode)
	case r.spansCutShort:
		return s.decline(causeSpansPastTheBudget)
	}
	flags := class
	if carryBrowserDrops(written) {
		flags |= blockBrowserDrops
	}
	if other {
		flags |= blockOtherListMarker
	}
	marked := VerbatimTextCause(written, index == 0) != ""
	if marked && written.Type == "frontmatter" {
		// A front-matter node after another block writes `---`, which reads there as a rule.
		if s.agent {
			return s.decline(verbatimTextCause)
		}
		flags |= blockVerbatimText
	}
	if holdsFootnoteDefinition(written) {
		flags |= blockHoldsFootnoteDefinition
	}
	if len(block.labels) > 0 && !s.keptLabels {
		s.next.labels = append(s.next.labels, blockLabels{block: int32(index), labels: block.labels})
	}
	s.next.spanCells -= charge
	if cells := spans - r.spanBudget; cells > 0 {
		flags |= blockChargesSpanCells
		s.next.charges = append(s.next.charges, blockCharge{block: int32(index), cells: int32(cells)})
		s.next.spanCells += cells
	}
	s.next.ends = append(s.next.ends, uint32(r.b.Len()))
	s.next.flags = append(s.next.flags, flags)
	s.next.since = append(s.next.since, int32(DocumentSince(written)))
	if s.keptCarryUnits {
		var probe Layout
		probe.recordCarryUnit(index, written, node, r, r.b.Bytes()[start:])
		if len(probe.carryUnits) > 0 {
			s.unshareCarryUnits(index)
			s.next.carryUnits = append(s.next.carryUnits, probe.carryUnits...)
		}
	} else {
		s.next.recordCarryUnit(index, written, node, r, r.b.Bytes()[start:])
	}
	own := s.measure(written, start)
	// The block's own parse defines the labels the block it stands for defined, and none where it
	// stands for none (G4).
	sources := sourceLabelsAt(own, index == 0)
	if !slices.Equal(sources, s.l.sourcesOf(old)) {
		return s.decline(causeLabelChanged)
	}
	if len(sources) > 0 && !s.keptSources {
		s.next.sources = append(s.next.sources, blockLabels{block: int32(index), labels: sources})
	}
	if marked && written.Type != "frontmatter" {
		entry := blockMarked{block: int32(index), node: written}
		s.next.marked = append(s.next.marked, entry)
		s.decide = append(s.decide, entry)
	}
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
