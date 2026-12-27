package pmdoc

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
)

// What a layout measures of each top-level block beside its end and its flags (blockRecords):
// the weight, the node count and the table padding its bytes make, which
// the document's own measure is the sum of (Layout.Measure), the cells the parser pads reading
// the block's own rendering, which a read-back's budget is seeded with (blockPaddingCounts),
// the task items it holds and the elements it holds that this build reads but cannot create. An
// edit then weighs, reads back and parses the blocks it touched and takes every other block's
// share from here, so its work is in proportion to its change.
//
// No render and no splice of a layout that holds none of them measures them: a room loads and
// takes keystrokes without them, and the first read that needs them
// measures them once (Layout.MeasureBlocks), which every copy of the layout then shares. A splice
// of a layout holding them carries them into the layout it answers and measures the blocks it
// rendered; a splice of one holding none answers one holding none. The footnote labels the
// blocks define and the narrowed flags, which decide whether a splice is exact, are recorded by
// the render itself (Layout.recordStructure).

// blockRecords is what a layout measured of the bytes of its top-level blocks (MeasureBlocks), or
// what a splice carried and measured of them. It is never modified once a layout holds it.
type blockRecords struct {
	// blocks is what was measured of each top-level block (blockRecord), as many as the layout's
	// ends.
	blocks []blockRecord
	// since is the schema version each top-level block needs (DocumentSince of the block as
	// written), as many as ends: the document's own is the largest of them and the root node's
	// (Layout.Since).
	since []int32
	// stored retains exceptional stored readings and the spread slots needed by alignment.
	stored []blockStored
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
	// that their type declares (Layout.AskAttributeBlocks), in document order. A document with no
	// ask holds none.
	askAttributes []askBlockAttributes
	// checkMarks records marked check block ids by top-level block (Layout.MarkedCheckIDs),
	// in document order. Almost every document holds none.
	checkMarks []checkBlockMarks
	// carryUnits is the carry unit of each top-level block the approval carry reads something of
	// (carryUnit), in document order, which Layout.CarryStream composes from. Most blocks of a
	// document hold none.
	carryUnits []blockCarryUnit
}

// layoutRecords is where a layout keeps its blockRecords once they are measured: none until then.
// Every copy of the layout (WithTransactionReaderRefusals) holds the same one, so the records are
// measured once for the blocks they describe, whichever copy a read takes them through.
type layoutRecords struct {
	mu       sync.Mutex
	measured atomic.Pointer[blockRecords]
	witness  atomic.Pointer[layoutSchemaWitness]
}

// noBlockRecords is what a read of a layout whose records are not measured takes them as: no
// record of any block, which every reader answers as it answers for a layout that records none
// (its whole computation, or that it cannot say).
var noBlockRecords = &blockRecords{}

// heldRecords is a layoutRecords that holds records already, the one a splice of a measured
// layout answers with what it carried and measured.
func heldRecords(records *blockRecords) *layoutRecords {
	held := &layoutRecords{}
	held.measured.Store(records)
	return held
}

// measuredRecords is l's records, or nil where they are not measured.
func (l *Layout) measuredRecords() *blockRecords {
	if l == nil || l.records == nil {
		return nil
	}
	return l.records.measured.Load()
}

// recorded is l's records, or noBlockRecords where they are not measured.
func (l *Layout) recorded() *blockRecords {
	if records := l.measuredRecords(); records != nil {
		return records
	}
	return noBlockRecords
}

// BlocksMeasured reports whether l holds the records of its blocks' bytes (MeasureBlocks), which
// the reads that take a block's share from the layout answer from.
func (l *Layout) BlocksMeasured() bool {
	return l.measuredRecords() != nil
}

// MeasureBlocks measures what the bytes of each top-level block of markdown, the rendering l was
// recorded with, measure (blockRecords), once for l and every copy of it: until then every read
// that takes a block's share from the layout - Measure, TasksRecorded, the
// read-backs, the stored verdict, the mention and question scans, the approval readers and the
// staged elements of a sparse document's stand-ins - answers as it answers for a layout that
// records no block. A layout already measured reads nothing.
//
// read answers top-level block index of the document l was recorded with, as the tree given to
// the render held it (ReadBlockForRendering): no layout holds a tree, so a caller that reads the
// records passes the reader, over the tree it holds or over the blocks it reads. Since every copy
// of the layout and every splice of it then reads these records, each block the reader answers is
// held to the layout's own bytes for it (readsItsBytes): a reader answering another document's
// block, or the block as another version holds it, answers ErrSchema. A block no edit read (a
// stand-in: Unfilled) answers ErrStandIn, the reader's own error is answered as it is, and so is
// ErrSchema for a nil block or a markdown that is not l's rendering; each records nothing, so a
// later call measures again.
func (l *Layout) MeasureBlocks(markdown string, read func(index int) (*Node, error)) (err error) {
	defer recoverPanic(new(struct{}), &err, "measuring a layout's blocks")
	if l == nil || l.records == nil || len(l.ends) == 0 {
		return fmt.Errorf("%w: the layout records no block to measure", ErrSchema)
	}
	if l.measuredRecords() != nil {
		return nil
	}
	if len(markdown) != int(l.ends[len(l.ends)-1])+len("\n") {
		return fmt.Errorf("%w: a markdown of %d bytes is not the rendering of a layout ending at byte %d", ErrSchema, len(markdown), l.ends[len(l.ends)-1])
	}
	l.records.mu.Lock()
	defer l.records.mu.Unlock()
	if l.records.measured.Load() != nil {
		return nil
	}
	written := make([]*Node, len(l.ends))
	var units []blockCarryUnit
	charges := 0
	for index := range written {
		block, err := read(index)
		if err != nil {
			return err
		}
		if block == nil {
			return fmt.Errorf("%w: the reader answers no block %d of %d", ErrSchema, index, len(l.ends))
		}
		if block.Unfilled() {
			return fmt.Errorf("%w: the reader answers block %d, which this edit did not read", ErrStandIn, index)
		}
		written[index] = asWritten(block)
		charge := 0
		for charges < len(l.charges) && l.charges[charges].block <= int32(index) {
			if l.charges[charges].block == int32(index) {
				charge = int(l.charges[charges].cells)
			}
			charges++
		}
		unit, ok := l.readsItsBytes(index, written[index], block, markdown[l.start(index):l.ends[index]], charge)
		if !ok {
			return fmt.Errorf("%w: the reader's block %d writes other bytes than the layout's rendering holds for it", ErrSchema, index)
		}
		if unit != nil {
			units = append(units, blockCarryUnit{block: int32(index), unit: unit})
		}
	}
	records := l.measureRecords(written, markdown)
	records.carryUnits = units
	if witness := l.records.witness.Load(); witness != nil {
		records = witness.apply(records)
	}
	l.records.measured.Store(records)
	l.records.witness.Store(nil)
	return nil
}

// readsItsBytes reports whether written, top-level block index of the document l records as
// written, source being the block as the tree given to the render held it, writes own, the bytes
// l's rendering holds for that block, when it is written alone at its place: in the context the
// whole render wrote it in - the document's footnote labels, the other list marker its flags
// record, the span budget it held (charge being the cells its own tables' spans charged), the
// empty code blocks' spelling the render chose and the spelling of a rule opening the document -
// after the separator that gives its inline writers a document's context, as a splice writes a
// block it renders. Where it does, it answers the block's carry unit too (carryUnitOf), read off
// that one writing: the escapes it wrote against the document's footnote labels and the markers
// of a top-level list's items.
func (l *Layout) readsItsBytes(index int, written, source *Node, own string, charge int) (*carryUnit, bool) {
	r, ok := l.writesItsBytes(index, written, source, own, charge, true)
	if !ok {
		return nil, false
	}
	return carryUnitOf(index, written, source, r, own), true
}

// writesItsBytes is readsItsBytes's check of the bytes alone, answering the renderer that wrote
// the block, with its carry recording on where carry is (beginCarryBlock): a totals measure,
// whose layout already holds the block's carry unit, writes the block with it off and reads no
// unit.
//
// The whole render writes a rule opening the document `***` where `---` would be misread, a
// choice it makes from the whole document after writing every block (renderBlocks), and no
// other first block is written `***` alone: a first rule the layout holds as `***` is written so
// here.
func (l *Layout) writesItsBytes(index int, written, source *Node, own string, charge int, carry bool) (*renderer, bool) {
	r := &renderer{
		manifest:        l.schemaContext().manifest,
		footnoteLabels:  l.footnotes.set,
		breakLineHTML:   htmlOnBreakLines(source, written),
		otherListMarker: l.flags[index]&blockOtherListMarker != 0,
		bareEmptyCode:   l.bareEmptyCode,
		spanBudget:      maxSpanCells - l.spanCells + charge,
		asteriskRule:    index == 0 && written.Type == "hr" && own == "***",
	}
	if index > 0 {
		r.b.WriteString("\n\n")
	}
	start := r.b.Len()
	if carry {
		r.beginCarryBlock()
	}
	r.block(written, "")
	return r, r.err == nil && string(r.b.Bytes()[start:]) == own
}

// blockRecord is what a render measured of one top-level block. Its counts are int32: a block's
// weight and node count are bounded by what one document may hold (MaxDocumentElements and the
// parser's guard, which stops the parse), and its padding by a read-back's budget
// (maxSpanCells).
type blockRecord struct {
	// weight is the elements the block's bytes make (nodeWeight), nodes the nodes goldmark made
	// while it read them, which the parse's guard counts, and padding the cells it padded their
	// tables' short rows with: each what the whole document's parse counts there.
	weight, nodes, padding int32
	// spanless and written are the cells the parser pads reading the block's own rendering,
	// written with no cell for its tables' spans and with them (blockPaddingCounts), and -1
	// where the block does not render alone.
	spanless, written int32
	// tasks and checked are the task items the block holds and the checked ones (CountTasks).
	tasks, checked int32
	flags          blockRecordFlags
	// hw and c retain the canonical written shape and the number of nodes its exact bytes
	// read as. Identity names unpaired blocks without reading sparse stand-ins.
	hw      storedFingerprint
	c       int32
	id, typ string
}

// blockRecordFlags is what the measurement parse of one block's bytes says of them.
type blockRecordFlags uint8

const (
	// blockReadsBack: the block's bytes parse back, as the parse ReadBack makes of the whole
	// document's rendering reads them (readRenderingBlock).
	blockReadsBack blockRecordFlags = 1 << iota
	// blockPaddingRefused: that parse refused them for the cells padding their tables' short
	// rows would add, and for no other shape.
	blockPaddingRefused
	// blockCounted: that parse built the whole tree, so weight is what the block's bytes weigh
	// (MeasureDocument's Counted, for one block).
	blockCounted
	blockReadsOneNode
	blockReadsAsWritten
)

// emptyBlockRecord is the record of the one empty paragraph a document with no content holds,
// which the render writes as nothing: it weighs nothing, reads back and is counted.
func emptyBlockRecord() blockRecord {
	return blockRecord{flags: blockReadsBack | blockCounted | blockReadsOneNode | blockReadsAsWritten,
		c: 1, typ: "paragraph", hw: fingerprint(&Node{Type: "paragraph"}, true)}
}

// blockLabels is the footnote labels one top-level block defines, kept under the block's index:
// as its nodes name them (FootnoteDefinitionLabels, Layout.labels), or as its own parse at its
// place spells them (sourceLabelsAt, Layout.sources).
type blockLabels struct {
	block  int32
	labels []string
}

// blockMarked is one top-level block the writer rule marks (VerbatimTextCause) whose narrowed
// flag a splice decides again (splicer.decide), under its index in the new document, with its node
// as written where the splice rendered it, and nil where it kept it: the splice reads a kept block
// when it decides, since no layout keeps a block's node (Layout.marked). A front-matter node is
// flagged by its place alone and is never among them.
type blockMarked struct {
	block int32
	node  *Node
}

// blockElements is the elements one top-level block holds that this build reads but cannot create
// (refuseUncreatable), kept under the block's index.
type blockElements struct {
	block    int32
	elements []Element
}

// recordStructure records what a render records of written, the document as the render wrote it,
// beside each block's end and flags, from markdown, the bytes it wrote: the labels each
// definition block defines, which it keeps beside the set the render escaped against (escaped,
// the renderer's own definedFootnoteLabels); the labels each block's own parse at its place
// defines, as their source bytes spell them (sourceLabelsAt), which the keys every block's parse
// reads its calls against are made from (layoutFootnotes), so no reader of the document keys them
// again, and whether two of them fold to one key (folded); and the narrowed flag of each block the
// writer rule marks (declinesAt), with its index (Layout.marked). Those decide whether a
// splice is exact, so the render records them; the records of the blocks' bytes wait for the first
// read that needs them (MeasureBlocks).
//
// The labels are collected before any block is read for its flag, since a block's calls read
// every block's definitions; whether a line is a definition depends on no other definition, so
// each block holding `[^` is read for them alone.
//
// wholeFront says written's first block opens front matter its own bytes leave open
// (opensFrontMatterItLeavesOpen): no block of it reads as its own bytes alone, so its labels and
// its flags are the whole parse's (flagFromTheWholeParse) and its blocks are measured whole by
// every caller (measuredBlocks), as a document holding a flagged block is.
func (l *Layout) recordStructure(written *Node, markdown []byte, escaped footnoteLabelSet, wholeFront bool) {
	l.emptyRootAttrs = len(writtenAttrs(written)) == 0
	// A block holds a label record only where finish flagged it as holding a definition, so the
	// records are sized once, to that count, rather than grown by doubling.
	defining := 0
	for _, flags := range l.flags {
		if flags&blockHoldsFootnoteDefinition != 0 {
			defining++
		}
	}
	if defining > 0 {
		l.labels = make([]blockLabels, 0, defining)
	}
	for index, block := range written.Children {
		if l.flags[index]&blockHoldsFootnoteDefinition == 0 {
			continue
		}
		if labels := FootnoteDefinitionLabels(block); len(labels) > 0 {
			l.labels = append(l.labels, blockLabels{block: int32(index), labels: labels})
		}
	}
	l.labelsFold = foldedLabels(l.FootnoteLabels())
	var sources []string
	if wholeFront {
		sources = l.flagFromTheWholeParse(written, string(markdown))
	} else {
		for index := range written.Children {
			own := markdown[l.start(index):l.ends[index]]
			if !bytes.Contains(own, []byte("[^")) {
				continue
			}
			if labels := sourceLabelsAt(string(own), index == 0); len(labels) > 0 {
				l.sources = append(l.sources, blockLabels{block: int32(index), labels: labels})
				sources = appendUnheldLabels(sources, labels)
			}
		}
	}
	l.folded = foldedLabels(sources)
	l.footnotes = layoutFootnotes{set: escaped, keys: keyFootnoteSources(sources), made: true}
	keys := l.footnotes.keys
	for index, block := range written.Children {
		if wholeFront || VerbatimTextCause(block, index == 0) == "" {
			continue
		}
		if block.Type != "frontmatter" {
			l.marked = append(l.marked, int32(index))
		}
		if l.declinesAt(block, markdown, index, keys) {
			l.flags[index] |= blockVerbatimText
		}
	}
	l.measuredBlocks = !wholeFront && !l.holdsFlaggedBlock()
	l.records = &layoutRecords{}
}

// measureRecords is the records of the bytes of each top-level block of markdown, the rendering
// l was recorded with, written[index] being that block as the render wrote it (asWritten): the
// counts of each block's bytes and the cells the parser pads reading its own rendering, read
// with the stand-ins of the labels it calls (footnoteKeys), its uncreatable elements, its
// approval readings, the question blocks it declares and the state the readers of the
// document's text carry into it (recordCarry), which the blocks before it decide. The blocks'
// carry units are read off the writing that checks each block's bytes (readsItsBytes).
func (l *Layout) measureRecords(written []*Node, markdown string) *blockRecords {
	records := &blockRecords{blocks: make([]blockRecord, 0, len(written)), since: make([]int32, 0, len(written))}
	keys := l.footnoteKeys()
	carry := blockCarry{}
	for index, block := range written {
		var stored blockStored
		stored, carry = l.schemaContext().manifest.appendMeasured(records, index, block, markdown[l.start(index):l.ends[index]], keys, carry)
		records.appendStored(index, stored)
	}
	return records
}

// appendMeasured appends to records what MeasureBlocks measures of top-level block index, block
// being the block as written and own the bytes the render wrote for it, keys the keys of the
// document's footnote labels and carry the state the readers of the document's text carry into
// it: its record (measureBlock) and the schema version it needs, which records holds for every
// block before it, and its uncreatable elements, approval readings and carried state, which
// records holds for the blocks that have them. It answers the block's stored readings, which the
// caller files (appendStored, or a splice's shared slice: splicer.measure), and the state carried
// past the block. MeasureBlocks and a splice install each measured fact of a block here alone,
// but for its carry unit, which each reads off the one writing of the block it makes
// (readsItsBytes, splicer.measure).
func (records *blockRecords) appendMeasured(index int, block *Node, own string, keys FootnoteLabelKeys, carry blockCarry) (blockStored, blockCarry) {
	return active.Load().appendMeasured(records, index, block, own, keys, carry)
}

func (m *compiledManifest) appendMeasured(records *blockRecords, index int, block *Node, own string, keys FootnoteLabelKeys, carry blockCarry) (blockStored, blockCarry) {
	record, stored := m.measureBlock(block, own, index == 0, keys)
	records.blocks = append(records.blocks, record)
	records.since = append(records.since, int32(m.documentSince(block)))
	m.recordUncreatable(records, index, block)
	m.recordApproval(records, index, block)
	return stored, records.recordCarry(index, carry, own)
}

// holdsFlaggedBlock reports whether a block of l holds text the renderer writes as it stands that
// does not read back at its place (blockVerbatimText), which no block reads as its own bytes beside.
func (l *Layout) holdsFlaggedBlock() bool {
	for _, flags := range l.flags {
		if flags&blockVerbatimText != 0 {
			return true
		}
	}
	return false
}

// measureBlock is the record of one top-level block: its task items, the cells the parser pads
// reading its own rendering, and what one parse of markdown, the bytes the render wrote for it,
// counts of them. first says the block opens the document, where front matter is recognised,
// and labels are the keys of the document's footnote labels.
func measureBlock(block *Node, markdown string, first bool, labels FootnoteLabelKeys) (blockRecord, blockStored) {
	return active.Load().measureBlock(block, markdown, first, labels)
}

func (m *compiledManifest) measureBlock(block *Node, markdown string, first bool, labels FootnoteLabelKeys) (blockRecord, blockStored) {
	progress := CountTasks(block)
	spanless, written := m.blockPaddingCounts(block)
	return m.measured(blockRecord{
		spanless: saturatedCount(spanless), written: saturatedCount(written),
		tasks: int32(progress.Total), checked: int32(progress.Done),
	}, block, markdown, first, labels)
}

// saturatedCount is count as a record keeps it: an int32, which a count past math.MaxInt32 - the
// cells the parser pads a table it charges whole before it checks the budget - holds as
// math.MaxInt32, so no count wraps to a small one. A sum of records is taken in int64.
func saturatedCount(count int) int32 {
	if count > math.MaxInt32 {
		return math.MaxInt32
	}
	return int32(count)
}

// measured is record with what one parse of markdown, one block's bytes standing where first
// says, counts of them: the counts a block's place in its document gives it, which the rest of
// the record does not depend on.
func measured(record blockRecord, block *Node, markdown string, first bool, labels FootnoteLabelKeys) (blockRecord, blockStored) {
	return active.Load().measured(record, block, markdown, first, labels)
}

func (m *compiledManifest) measured(record blockRecord, block *Node, markdown string, first bool, labels FootnoteLabelKeys) (blockRecord, blockStored) {
	nodes, measure := m.readRenderingBlock(markdown, first, blockStandIns(markdown, labels))
	record.weight, record.nodes, record.padding = saturatedCount(measure.weight), saturatedCount(measure.nodes), saturatedCount(measure.padding)
	record.flags &^= blockReadsBack | blockPaddingRefused | blockCounted | blockReadsOneNode | blockReadsAsWritten
	if measure.read == nil {
		record.flags |= blockReadsBack
	} else if measure.paddingRefused {
		record.flags |= blockPaddingRefused
	}
	if measure.counted {
		record.flags |= blockCounted
	}
	if measure.read == nil {
		stored := m.recordStored(block, nodes, &record)
		return record, stored
	}
	return record, blockStored{}
}

// recordUncreatable records the elements block holds that this build reads but cannot create, if
// any: almost every document holds none, and a build whose manifest stages nothing reads no block
// at all.
func (records *blockRecords) recordUncreatable(index int, block *Node) {
	active.Load().recordUncreatable(records, index, block)
}

func (m *compiledManifest) recordUncreatable(records *blockRecords, index int, block *Node) {
	manifest := m
	if len(manifest.uncreatable) == 0 {
		return
	}
	var held []Element
	manifest.eachElement([]*Node{block}, func(element Element) bool {
		if manifest.uncreatable[element] && !slices.Contains(held, element) {
			held = append(held, element)
		}
		return true
	})
	if len(held) > 0 {
		records.uncreatable = append(records.uncreatable, blockElements{block: int32(index), elements: held})
	}
}

// TasksRecorded is the task items the document l was recorded with holds and the checked ones,
// the sums of its blocks' (CountTasks), and whether l holds what that sum is taken from: a record
// of every top-level block, which MeasureBlocks measures and a splice of a measured layout keeps
// (splicer.carry), or the totals an edit's copy carries (WithDocumentTotals), which a splice of
// that copy keeps. A layout holding neither answers the zero TaskProgress and false, so a caller
// writing a version's task counts never writes 0 tasks for a document whose tasks it could not
// count.
//
// It asks nothing of measuredBlocks, which Layout.Measure asks of its own counts: a block's task
// items are counted from the block's node (CountTasks), not from a parse of the block's bytes, so
// a document the render measured whole (text the renderer writes as it stands) still has every
// block's task count recorded.
func (l *Layout) TasksRecorded() (TaskProgress, bool) {
	if l.HoldsDocumentTotals() {
		return TaskProgress{Total: int(l.partial.totals.Tasks), Done: int(l.partial.totals.Checked)}, true
	}
	records := l.recorded()
	if l == nil || len(records.blocks) != len(l.ends) {
		return TaskProgress{}, false
	}
	var progress TaskProgress
	for _, record := range records.blocks {
		progress.Total += int(record.tasks)
		progress.Done += int(record.checked)
	}
	return progress, true
}

// Measure is what the blocks of markdown, the rendering l was recorded with, weigh and count: the
// summed element weight, the summed nodes the parser's guard reads, the summed cells its parses
// pad their tables' short rows with, and the DocumentSize those give, which is
// MeasureDocument(markdown). Each block's counts are the ones MeasureBlocks measured, or the
// splice that wrote it. A layout whose blocks were not measured, or whose schema read refused a
// block before it could record its complete syntax weight, measures the markdown whole.
func (l *Layout) Measure(markdown string) (weight, nodes, padding int, size DocumentSize) {
	if l.HoldsDocumentTotals() && l.measuredBlocks && l.partial.totals.Uncounted == 0 {
		// The totals an edit carries (WithDocumentTotals) are the sums of the records MeasureBlocks
		// would measure, so the document is weighed as the measured path below weighs it.
		totals := l.partial.totals
		return measuredSize(len(markdown), int(totals.Weight), int(totals.Nodes), int(totals.Padding))
	}
	records := l.recorded()
	if l == nil || !l.measuredBlocks || len(records.blocks) != len(l.ends) {
		return measureMarkdown(markdown)
	}
	counted := true
	for _, record := range records.blocks {
		weight += int(record.weight)
		nodes += int(record.nodes)
		padding += int(record.padding)
		counted = counted && record.flags&blockCounted != 0
	}
	if !counted {
		return measureMarkdown(markdown)
	}
	return measuredSize(len(markdown), weight, nodes, padding)
}

// measuredSize is what blocks of markdown, bytes long, weighing weight in all, read with nodes
// nodes in all and padding cells padded in all, measure: the DocumentSize MeasureDocument answers
// of the same markdown.
func measuredSize(bytes, weight, nodes, padding int) (int, int, int, DocumentSize) {
	size := DocumentSize{Bytes: bytes}
	if nodes <= nodeGuard*MaxDocumentElements && padding <= maxTablePaddingCells {
		size.Elements, size.Counted = weight, true
	}
	return weight, nodes, padding, size
}
