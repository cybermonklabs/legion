package pmdoc

import (
	"bytes"
	"math"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type Layout struct {
	ends        []uint32
	flags       []blockFlags
	spanCells   int
	schema      SchemaMark
	incremental bool
	declines    string
}

// SpliceDeclinedBlockID stands in for the guards that this source has not, on text written as it
// stands and on a block that reads back as no block: a splice declines each document that holds a
// top-level block with this id. Only a measurement's fixture writes it.
const SpliceDeclinedBlockID = "5711ce00-0000-4000-8000-000000000001"

func (l *Layout) spliceOutcome(ok bool) string {
	switch {
	case ok:
		return "spliced"
	case l != nil && l.declines != "":
		return "declined: " + l.declines
	}
	return "declined: no cause of the whole document"
}

// SchemaMark says which block schema a rendering was written under. Its zero value marks none.
type SchemaMark struct{ manifest *compiledManifest }

// MarkSchema marks the block schema that this process serves now.
func MarkSchema() SchemaMark { return SchemaMark{manifest: active.Load()} }

// Served reports that the process serves the marked schema now: the same one, or an equal one that
// was installed again. A rendering marked with another one can hold a block that is written
// otherwise now.
func (m SchemaMark) Served() bool {
	served := active.Load()
	return m.manifest == served || m.manifest != nil && bytes.Equal(m.manifest.json, served.json)
}

type blockFlags uint8

const (
	blockHoldsFootnoteDefinition blockFlags = 1 << iota
	blockChargesSpanCells
	blockEmptyParagraph
	blockBulletList
	blockOrderedList
	blockOtherListMarker
)

const blockMarkerClass = blockEmptyParagraph | blockBulletList | blockOrderedList

func RenderWithLayout(doc *Node) (string, []BlockOffset, *Layout, error) {
	return renderWithLayout(doc, true)
}

func (d ValidDocument) RenderWithLayout() (string, []BlockOffset, *Layout, error) {
	return renderWithLayout(d.doc, false)
}

func renderWithLayout(doc *Node, validate bool) (string, []BlockOffset, *Layout, error) {
	schema := MarkSchema()
	r, err := renderDocument(doc, maxSpanCells, validate, true)
	if err != nil {
		return "", nil, nil, err
	}
	r.layout.schema = schema
	return r.b.String(), r.blockOffsets, r.layout, nil
}

func newLayout(blocks int) *Layout {
	return &Layout{ends: make([]uint32, 0, blocks), flags: make([]blockFlags, 0, blocks), incremental: true}
}

func onlyAnEmptyParagraphLayout() *Layout {
	return &Layout{ends: []uint32{0}, flags: []blockFlags{blockEmptyParagraph}}
}

func (l *Layout) record(r *renderer, written *Node, otherMarker bool, spans int) {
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
}

func (l *Layout) finish(written *Node, spanCells int, r *renderer, blankEmptyCode bool) {
	l.spanCells = spanCells - r.spanBudget
	l.incremental = l.incremental && len(written.Children) >= 2 && written.Children[0].Type != "hr" &&
		!blankEmptyCode && spanCells == maxSpanCells && r.spanBudget > 0
	if written.Children[0].Type == "hr" {
		l.declines = "the first block is a rule"
	}
	for index, block := range written.Children {
		if holdsFootnoteDefinition(block) {
			l.flags[index] |= blockHoldsFootnoteDefinition
		}
		if block.ID() == SpliceDeclinedBlockID {
			l.incremental, l.declines = false, "a block that the stand-in names"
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

// Splice is RenderWithLayout of the document that runs make of the rendered one, for the cost of the
// blocks that they change or insert. l, markdown and offsets are what rendering the document before
// the edit gave. read answers a top-level block of the document after the edit by its index there.
//
// was answers a top-level block of the rendered document by its index there. Splice asks it for each
// changed table, and copies the lines of the rows that the edit left alone. A caller that has no
// tree of the rendered document gives nil, and each changed table is then rendered whole.
//
// ok is false where the caller must render the document whole. This is so where a changed block can
// change how another one is written, where read or was fails, and where the process serves another
// block schema than the one that l was made under, even if runs keep every block.
func (l *Layout) Splice(markdown string, offsets []BlockOffset, runs []BlockRun, read, was func(index int) (*Node, error)) (_ string, _ []BlockOffset, _ *Layout, ok bool) {
	done := ClockStep("splice")
	defer func() { done(len(markdown), l.spliceOutcome(ok)) }()
	if l == nil {
		return "", nil, nil, false
	}
	spliced := &splicedRendering{markdown: markdown, offsets: offsets, layout: l}
	if !keepsEvery(runs, len(l.ends)) {
		var err error
		if spliced, err = l.splice(markdown, offsets, runs, read, was); err != nil || spliced == nil {
			return "", nil, nil, false
		}
	}
	if !l.schema.Served() {
		return "", nil, nil, false
	}
	return spliced.markdown, spliced.offsets, spliced.layout, true
}

func keepsEvery(runs []BlockRun, blocks int) bool {
	for _, run := range runs {
		if run.Edit != BlockKept || run.Blocks <= 0 || run.Blocks > blocks {
			return false
		}
		blocks -= run.Blocks
	}
	return blocks == 0
}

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

func (l *Layout) splice(markdown string, offsets []BlockOffset, runs []BlockRun, read, was func(index int) (*Node, error)) (spliced *splicedRendering, err error) {
	defer recoverPanic(&spliced, &err, "splicing a document's blocks")
	if !l.incremental || read == nil || len(l.ends) == 0 || len(markdown) != int(l.ends[len(l.ends)-1])+len("\n") {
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
	next.spanCells, next.schema = l.spanCells, l.schema
	s := &splicer{
		l:        l,
		markdown: markdown,
		offsets:  offsets,
		read:     read,
		was:      was,
		r:        &renderer{footnoteLabels: labels, spanBudget: maxSpanCells - l.spanCells},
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
	if len(s.offsets) > 0 || uint64(s.r.b.Len()) > math.MaxUint32 {
		return nil, nil
	}
	answered := s.r.blockOffsets
	if len(answered) == 0 {
		answered = nil
	}
	return &splicedRendering{markdown: s.r.b.String(), offsets: answered, layout: s.next}, nil
}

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

type splicer struct {
	l        *Layout
	markdown string
	offsets  []BlockOffset
	read     func(index int) (*Node, error)
	was      func(index int) (*Node, error)
	r        *renderer
	next     *Layout
	markers  listMarkers
}

func (s *splicer) separate() {
	if len(s.next.ends) > 0 {
		s.r.b.WriteString("\n\n")
	}
}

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
	written := asWritten(node)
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
	spans := r.spanBudget
	r.breakLineHTML = htmlOnBreakLines(node, written)
	r.rowLines, r.copied = nil, 0
	if old >= 0 && s.was != nil && node.Type == "table" {
		before, err := s.was(old)
		if err != nil || before == nil {
			return false
		}
		r.rowLines = unchangedRowLines(before, node, written, s.markdown[s.l.start(old):s.l.ends[old]])
	}
	start := r.b.Len()
	r.block(written, "")
	countWork(&blockWork, r.b.Len()-start-r.copied)
	if r.err != nil || r.wroteBlankEmptyCode || r.spanBudget <= 0 || !r.carriesNothingPastABlock() || uint64(r.b.Len()) > math.MaxUint32 {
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
	return true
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
