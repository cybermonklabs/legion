package pmdoc

import (
	"errors"
	"math"
	"slices"
)

type Layout struct {
	ends        []uint32
	flags       []blockFlags
	labels      []blockLabels
	sources     []blockLabels
	marked      []int32
	charges     []blockCharge
	footnotes   layoutFootnotes
	folded      bool
	spanCells   int
	incremental bool
	partial     *partialRecords
	records     *layoutRecords
	wholeCause  string
	census      *[]blockCarryUnit

	readerRefused []int
	readerErrors  []error
}

type blockCharge struct {
	block, cells int32
}

type blockFlags uint8

const (
	blockHoldsFootnoteDefinition blockFlags = 1 << iota
	blockChargesSpanCells
	blockEmptyParagraph
	blockBulletList
	blockOrderedList
	blockOtherListMarker
	blockVerbatimText
	blockUnheldSpread
)

const blockMarkerClass = blockEmptyParagraph | blockBulletList | blockOrderedList

func RenderWithLayout(doc *Node) (string, []BlockOffset, *Layout, error) {
	return renderWithLayout(doc, true)
}

func (d ValidDocument) RenderWithLayout() (string, []BlockOffset, *Layout, error) {
	return renderWithLayout(d.doc, false)
}

func renderWithLayout(doc *Node, validate bool) (string, []BlockOffset, *Layout, error) {
	schema := ServedSchema()
	r, err := renderDocument(doc, maxSpanCells, validate, true)
	if err != nil {
		return "", nil, nil, err
	}
	r.layout.records.schema = schema
	r.layout.records.rootEmpty = len(writtenAttrs(doc)) == 0
	return r.b.String(), r.blockOffsets, r.layout, nil
}

func newLayout(blocks int) *Layout {
	return &Layout{ends: make([]uint32, 0, blocks), flags: make([]blockFlags, 0, blocks), incremental: true, records: &layoutRecords{schema: ServedSchema(), rootEmpty: true}}
}

func onlyAnEmptyParagraphLayout() *Layout {
	return &Layout{
		ends: []uint32{0}, flags: []blockFlags{blockEmptyParagraph},
		wholeCause: causeFewerThanTwoBlocks,
		records:    &layoutRecords{schema: ServedSchema(), rootEmpty: true, readAlone: true},
		census:     &[]blockCarryUnit{},
	}
}

func (l *Layout) record(r *renderer, written *Node, otherMarker bool, spans int) {
	end := r.b.Len()
	if uint64(end) > math.MaxUint32 || !r.carriesNothingPastABlock() {
		l.incremental = false
	}
	l.appendRendered(renderedFlags(written, otherMarker), end, spans-r.spanBudget)
}

func renderedFlags(written *Node, other bool) blockFlags {
	flags := markerClass(written)
	if other {
		flags |= blockOtherListMarker
	}
	if holdsFootnoteDefinition(written) {
		flags |= blockHoldsFootnoteDefinition
	}
	if holdsUnheldSpread(written) {
		flags |= blockUnheldSpread
	}
	return flags
}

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

func (l *Layout) appendRendered(flags blockFlags, end, charged int) {
	if charged > 0 {
		flags |= blockChargesSpanCells
		l.charges = append(l.charges, blockCharge{block: int32(len(l.ends)), cells: int32(charged)})
	}
	l.ends = append(l.ends, uint32(end))
	l.flags = append(l.flags, flags)
}

func (l *Layout) finish(written *Node, spanCells int, r *renderer, blankEmptyCode bool) {
	l.records.rootEmpty = len(writtenAttrs(written)) == 0
	l.records.bareEmptyCode = r.bareEmptyCode
	l.records.readAlone = len(written.Children) > 0 && !opensFrontMatterItLeavesOpen(written.Children[0], r.b.Bytes())
	l.spanCells = spanCells - r.spanBudget
	l.incremental = l.incremental && len(written.Children) >= 2 && written.Children[0].Type != "hr" &&
		!blankEmptyCode && spanCells == maxSpanCells && !r.spansCutShort
	switch {
	case blankEmptyCode:
		l.wholeCause = causeBlankEmptyCode
	case r.spansCutShort:
		l.wholeCause = causeSpansPastTheBudget
	case len(written.Children) < 2:
		l.wholeCause = causeFewerThanTwoBlocks
	case written.Children[0].Type == "hr":
		l.wholeCause = causeRuleFirst
	}
	l.recordStructure(written, r.b.Bytes(), r.footnoteLabels)
	l.compactStructure()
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

func creditedBlock(typeName string) bool {
	return typeName == "decision" || typeName == readingType || TypeWaitsOnPerson(typeName)
}

func holdsBlocks(child *Node) bool {
	return child.Type != "text"
}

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

// WithTransactionReaderRefusals returns the layout carrying the live blocks
// whose text ReadInTransaction refuses: ascending top-level indexes and, in
// parallel, the strict refusal recorded when each was read or flagged. Both
// slices become the layout's and must not change afterwards; the receiver is
// never modified.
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

// TransactionReaderRefused reports whether the layout holds a block whose live
// text ReadInTransaction refuses.
func (l *Layout) TransactionReaderRefused() bool {
	return l != nil && len(l.readerRefused) > 0
}

// TransactionReaderError is the first recorded strict-reader refusal in
// document order, read from the layout alone.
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

type BlockEdit uint8

const (
	BlockKept BlockEdit = iota + 1
	BlockChanged
	BlockInserted
	BlockDeleted
)

type BlockRun struct {
	Edit   BlockEdit
	Blocks int
}

func AppendBlockRun(runs []BlockRun, edit BlockEdit, blocks int) []BlockRun {
	if last := len(runs) - 1; last >= 0 && runs[last].Edit == edit {
		runs[last].Blocks += blocks
		return runs
	}
	return append(runs, BlockRun{Edit: edit, Blocks: blocks})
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
