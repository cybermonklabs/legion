package pmdoc

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"unsafe"
)

type Layout struct {
	manifest *compiledManifest
	ends     []uint32
	flags    []blockFlags
	records  *layoutRecords
	partial  *partialRecords
	tasks    *storedTaskInventory
	// stampedStored belongs to one edit: old byte-span readings with the IDs its stamp assigned,
	// while shared records and aggregate measurements still describe the original rendering.
	stampedStored  map[int]blockStored
	census         *[]blockCarryUnit
	emptyRootAttrs bool
	labels         []blockLabels
	sources        []blockLabels
	folded         bool
	labelsFold     bool
	marked         []int32
	footnotes      layoutFootnotes
	charges        []blockCharge
	spanCells      int
	incremental    bool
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
	// wholeCause names why no splice continues this layout's render where it is not incremental:
	// a blank empty code block, spans past their budget, fewer than two blocks, a rule first, first
	// front matter its own bytes leave open or labels that fold to one, and causeNotSpliceable for
	// anything else. A splice that declines the layout for not being incremental answers it.
	wholeCause string
}

// blockCharge is the empty cells one top-level block's tables' spans added to their rows
// (tableGrid), kept under the block's index for the blocks that added any.
type blockCharge struct {
	block, cells int32
}

type blockFlags uint16

const (
	blockHoldsFootnoteDefinition blockFlags = 1 << iota
	blockChargesSpanCells
	blockEmptyParagraph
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

const blockMarkerClass = blockEmptyParagraph | blockBulletList | blockOrderedList

func RenderWithLayout(doc *Node) (string, []BlockOffset, *Layout, error) {
	return active.Load().renderWithLayout(doc, true)
}

func (d ValidDocument) RenderWithLayout() (string, []BlockOffset, *Layout, error) {
	return d.SchemaContext().manifest.renderWithLayout(d.doc, false)
}

// RenderWithLayout renders and records task facts under this captured context.
func (c SchemaContext) RenderWithLayout(doc *Node) (string, []BlockOffset, *Layout, error) {
	if c.manifest == nil {
		return "", nil, nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	return c.manifest.renderWithLayout(doc, true)
}

func (m *compiledManifest) renderWithLayout(doc *Node, validate bool) (string, []BlockOffset, *Layout, error) {
	r, err := m.renderDocument(doc, maxSpanCells, validate, true)
	if err != nil {
		return "", nil, nil, err
	}
	r.layout.emptyRootAttrs = len(m.writtenAttrs(doc)) == 0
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

func newLayout(m *compiledManifest, blocks int) *Layout {
	return &Layout{manifest: m, ends: make([]uint32, 0, blocks), flags: make([]blockFlags, 0, blocks), incremental: true}
}

func (manifest *compiledManifest) onlyAnEmptyParagraphLayout() *Layout {
	return &Layout{
		manifest: manifest,
		ends:     []uint32{0}, flags: []blockFlags{blockEmptyParagraph}, measuredBlocks: true, emptyRootAttrs: true,
		records: heldRecords(&blockRecords{blocks: []blockRecord{manifest.emptyBlockRecord()}, since: []int32{int32(manifest.documentSince(&Node{Type: "paragraph"}))}}),
		tasks:   &storedTaskInventory{exact: true, schema: manifest.taskContext, manifest: manifest},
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
	l.appendRendered(r.manifest.renderedFlags(written, otherMarker), end, spans-r.spanBudget)
}

// renderedFlags is what a top-level block, written as written, flags of its own shape wherever a
// render writes it (Layout.record, splicer.render): its marker class, whether a front-matter
// opener the browser leaves unclosed hides it (blockBrowserDrops), and whether it was written with
// its kind's other list marker (other).
func (m *compiledManifest) renderedFlags(written *Node, other bool) blockFlags {
	flags := markerClass(written)
	if m.carryBrowserDrops(written) {
		flags |= blockBrowserDrops
	}
	if other {
		flags |= blockOtherListMarker
	}
	if m.holdsUnheldSpread(written) {
		flags |= blockUnheldSpread
	}
	return flags
}

// holdsUnheldSpread reports whether node, written as written, holds a list or list item that
// holds no spread, in the nodes a block's stored spreads read (storedSpreads).
func (m *compiledManifest) holdsUnheldSpread(node *Node) bool {
	if derivedAttribute(node.Type) == "spread" {
		if _, held := listSpread(node).Get(); !held {
			return true
		}
	}
	if isTextblock(node.Type) {
		return false
	}
	for _, child := range m.writtenChildren(node) {
		if m.holdsUnheldSpread(child) {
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
	l.recordStructure(r.manifest, written, r.b.Bytes(), r.footnoteLabels, wholeFront)
	l.incremental = l.incremental && !wholeFront && !l.folded
	switch {
	case l.incremental:
	case l.carryWholeCause != "":
		l.wholeCause = l.carryWholeCause
	case len(written.Children) < 2:
		l.wholeCause = causeFewerThanTwoBlocks
	case written.Children[0].Type == "hr":
		l.wholeCause = causeRuleFirst
	case wholeFront:
		l.wholeCause = verbatimTextCause
	case l.folded:
		l.wholeCause = causeLabelChanged
	default:
		l.wholeCause = causeNotSpliceable
	}
	l.labels, l.sources = exactLabelRecords(l.labels), exactLabelRecords(l.sources)
	writtenBytes := r.b.Bytes()
	SchemaContext{manifest: r.manifest}.recordTaskIDs(l, unsafe.String(unsafe.SliceData(writtenBytes), len(writtenBytes)))
}

// exactLabelRecords gives label records an exact backing slice. A whole render grows its source
// records by append, and a splice can start with the old record count and finish with fewer or
// more; unlike slices.Clip, copying the records when needed releases the old backing array rather
// than hiding its capacity from size accounting.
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
// tree: the largest since of its top-level blocks beside the root node's own, which no block
// holds. The blocks' are the ones MeasureBlocks measured of each of them where l's records are
// measured, and the counts the totals of an edit's copy hold where they are not
// (DocumentTotals.Since), so doc, that document, is read for its root node alone. A layout holding
// neither reads them off doc, which must then hold every block: it answers ErrStandIn for a
// document holding a block no edit read rather than the since of the blocks it read. The blocks are
// measured as the render wrote them (asWritten), which keeps every element the manifest declares
// but the marks the renderer drops; those are declared since 1, as the root node is, so they raise
// the answer nowhere (TestTheBlocksSinceEqualsDocumentSince holds the two together).
func (l *Layout) Since(doc *SparseDocument) (int, error) {
	manifest := l.schemaContext().manifest
	since := 0
	switch records := l.measuredRecords(); {
	case records != nil:
		for _, block := range records.since {
			since = max(since, int(block))
		}
	case l.HoldsDocumentTotals():
		if counts := l.partial.totals.Since; len(counts) > 0 {
			since = int(counts[len(counts)-1].Since)
		}
	default:
		whole, err := doc.Whole()
		if err != nil {
			return 0, err
		}
		return manifest.documentSince(whole), nil
	}
	if root := doc.node(); root != nil {
		since = max(since, manifest.documentSince(&Node{Type: root.Type, Attrs: root.Attrs, Marks: root.Marks}))
	}
	return since, nil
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

func (m *compiledManifest) creditedBlock(typeName string) bool {
	return typeName == "decision" || typeName == readingType || m.waitingTypes[typeName]
}

func holdsBlocks(child *Node) bool {
	return child.Type != "text"
}

// WalkCreditedBlocks is SchemaContext.WalkCreditedBlocks under the installed schema.
func WalkCreditedBlocks(node *Node, visit func(id string)) {
	CurrentSchemaContext().WalkCreditedBlocks(node, visit)
}

// WalkAskBlocks is SchemaContext.WalkAskBlocks under the installed schema.
func WalkAskBlocks(node *Node, visit func(id string)) {
	CurrentSchemaContext().WalkAskBlocks(node, visit)
}

// WalkCreditedBlocks visits the id of node and of each block under it that is an ask, a
// decision or a reading, with ask types as this captured context declares them.
func (c SchemaContext) WalkCreditedBlocks(node *Node, visit func(id string)) {
	walkBlocks(node, func(block *Node) bool { return c.manifest.creditedBlock(block.Type) }, visit)
}

// WalkAskBlocks visits the id of node and of each block under it whose type waits on a person
// under this captured context.
func (c SchemaContext) WalkAskBlocks(node *Node, visit func(id string)) {
	walkBlocks(node, func(block *Node) bool { return c.manifest.waitingTypes[block.Type] }, visit)
}

func walkBlocks(node *Node, wanted func(*Node) bool, visit func(id string)) {
	if node == nil {
		return
	}
	if wanted(node) {
		visit(node.ID())
	}
	for _, child := range node.Children {
		if holdsBlocks(child) {
			walkBlocks(child, wanted, visit)
		}
	}
}

func HoldsAskBlock(node *Node) bool {
	return CurrentSchemaContext().HoldsAskBlock(node)
}

// HoldsAskBlock reports whether node is, or holds, a block of a type that waits on a person under
// this captured context.
func (c SchemaContext) HoldsAskBlock(node *Node) bool {
	if node == nil {
		return false
	}
	if c.manifest.waitingTypes[node.Type] {
		return true
	}
	for _, child := range node.Children {
		if holdsBlocks(child) && c.HoldsAskBlock(child) {
			return true
		}
	}
	return false
}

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

func (r *renderer) carriesNothingPastABlock() bool {
	return r.heldLineStart == nil && len(r.scopes) == 0 && !r.asteriskRule && r.inlineCodeFence == "" && !r.inlineCodePadded
}

func (l *Layout) start(index int) int {
	if index == 0 {
		return 0
	}
	return int(l.ends[index-1]) + len("\n\n")
}

type listMarkers struct {
	class blockFlags
	other bool
}

func (m *listMarkers) next(class blockFlags) bool {
	if class == blockEmptyParagraph {
		return false
	}
	other := class&(blockBulletList|blockOrderedList) != 0 && m.class == class && !m.other
	m.class, m.other = class, other
	return other
}
