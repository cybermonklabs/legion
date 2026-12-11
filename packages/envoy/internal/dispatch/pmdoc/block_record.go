package pmdoc

import (
	"bytes"
	"math"
	"slices"
)

// What a render records of each top-level block beside its end and its flags:
// the weight, the node count and the table padding its bytes make, which
// the document's own measure is the sum of (Layout.Measure), the cells the parser pads reading
// the block's own rendering, which a read-back's budget is seeded with (blockPaddingCounts),
// the task items it holds, the footnote labels it defines, as its nodes name them and as its
// parse spells them, and the elements it holds that this build reads but cannot create. An edit
// then weighs, reads back and parses the blocks it touched and takes every other block's share
// from here, so its work is in proportion to its change.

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

// blockMarked is one top-level block the writer rule marks (VerbatimTextCause), as written,
// kept under the block's index: a splice that changes the block after it decides its narrowed
// flag again from this node and the block's retained rendering, reading no tree
// (splicer.decide). A front-matter node is flagged by its place alone and keeps none.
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

// measure records what each top-level block of written, the document as the render wrote it,
// measures in markdown, the bytes it wrote: the labels each definition block defines, which it
// keeps beside the set the render escaped against (escaped, the renderer's own
// definedFootnoteLabels); the labels each block's own parse at its place defines, as their source
// bytes spell them (sourceLabelsAt), which the keys every block's parse reads its calls against
// are made from (layoutFootnotes), so no reader of the document keys them again, and whether two
// of them fold to one key (folded); the counts of each block's bytes, the cells the parser pads
// reading each block's own rendering, the question blocks it declares and the state the readers
// of the document's text carry into it (recordCarry); and the narrowed flag of each block the
// writer rule marks (declinesAt), with its node as written (blockMarked).
//
// The labels are collected before any block is measured, since a block's calls read every
// block's definitions; whether a line is a definition depends on no other definition, so each
// block holding `[^` is read for them alone, and every block is then measured once, with the
// stand-ins of the labels it calls.
//
// wholeFront says written's first block opens front matter its own bytes leave open
// (opensFrontMatterItLeavesOpen): no block of it reads as its own bytes alone, so its labels and
// its flags are the whole parse's (flagFromTheWholeParse) and its blocks are measured whole by
// every caller (measuredBlocks), as a document holding a flagged block is. What a block declares
// and what it carries is recorded for such a document too: the carried state is how a
// block-local read of it stands where the document's own read stands.
func (l *Layout) measure(written *Node, markdown []byte, escaped footnoteLabelSet, wholeFront bool) {
	l.emptyRootAttrs = len(writtenAttrs(written)) == 0
	for index, block := range written.Children {
		if l.flags[index]&blockHoldsFootnoteDefinition == 0 {
			continue
		}
		if labels := FootnoteDefinitionLabels(block); len(labels) > 0 {
			l.labels = append(l.labels, blockLabels{block: int32(index), labels: labels})
		}
	}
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
	carry := blockCarry{}
	for index, block := range written.Children {
		own := string(markdown[l.start(index):l.ends[index]])
		record, stored := measureBlock(block, own, index == 0, keys)
		l.blocks[index] = record
		l.appendStored(index, stored)
		l.recordUncreatable(index, block)
		l.recordApproval(index, block)
		carry = l.recordCarry(index, carry, own)
		if wholeFront || VerbatimTextCause(block, index == 0) == "" {
			continue
		}
		if block.Type != "frontmatter" {
			l.marked = append(l.marked, blockMarked{block: int32(index), node: block})
		}
		if l.declinesAt(block, markdown, index, keys) {
			l.flags[index] |= blockVerbatimText
		}
	}
	l.measuredBlocks = !wholeFront && !l.holdsFlaggedBlock()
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

// measure records what the splice measured of the block it has just written, whose bytes start at
// start: the record, the uncreatable elements, the question blocks and the carried state a whole
// render records for it. It answers those bytes. The labels a rendered block defines are recorded
// where it is rendered (splicer.render).
func (s *splicer) measure(written *Node, start int) string {
	index := len(s.next.ends) - 1
	own := string(s.r.b.Bytes()[start:])
	record, stored := measureBlock(written, own, index == 0, s.footnotes.keys)
	s.next.blocks = append(s.next.blocks, record)
	s.next.appendStored(index, stored)
	s.next.recordUncreatable(index, written)
	s.next.recordApproval(index, written)
	s.scan = s.next.recordCarry(index, s.scan, own)
	return own
}

// carry takes old block old's record, labels, uncreatable elements, question blocks and carried
// state into the new layout, under the index the new document gives the block, markdown being the
// block's own bytes. A block the change made the document's first, or left no longer first, is
// measured again: front matter is recognised there and nowhere else, so its bytes read otherwise.
// A kept block the writer rule marks keeps its node as written (blockMarked), and its narrowed
// flag is decided again where the block after it changed (splicer.follow) or its place as the
// document's first did.
//
// The labels are read through a cursor (atLabels) rather than a scan of every definition block:
// a splice carries its kept blocks in document order, and the layout keeps the labels in that
// order too, so a splice carries a document defining thousands of them in one pass.
func (s *splicer) carry(old int, markdown string) {
	index := int32(len(s.next.ends) - 1)
	s.follow(old, markdown == "")
	for s.atStored < len(s.l.stored) && s.l.stored[s.atStored].block < int32(old) {
		s.atStored++
	}
	var stored blockStored
	if s.atStored < len(s.l.stored) && s.l.stored[s.atStored].block == int32(old) {
		stored = s.l.stored[s.atStored]
		s.atStored++
	}
	if old < len(s.l.blocks) {
		record := s.l.blocks[old]
		if (old == 0) != (index == 0) {
			if s.atMoved < len(s.moved) && s.moved[s.atMoved].index == int(index) {
				record, stored = measured(record, s.moved[s.atMoved].written, markdown, index == 0, s.footnotes.keys)
			}
		}
		s.next.blocks = append(s.next.blocks, record)
		s.next.appendStored(int(index), stored)
	}
	if !s.keptLabels {
		for s.atLabels < len(s.l.labels) && s.l.labels[s.atLabels].block < int32(old) {
			s.atLabels++
		}
		for at := s.atLabels; at < len(s.l.labels) && s.l.labels[at].block == int32(old); at++ {
			s.next.labels = append(s.next.labels, blockLabels{block: index, labels: s.l.labels[at].labels})
		}
	}
	if labels := s.sourcesFrom(old); len(labels) > 0 {
		s.next.sources = append(s.next.sources, blockLabels{block: index, labels: labels})
	}
	for s.atMarked < len(s.l.marked) && s.l.marked[s.atMarked].block < int32(old) {
		s.atMarked++
	}
	if s.atMarked < len(s.l.marked) && s.l.marked[s.atMarked].block == int32(old) {
		marked := blockMarked{block: index, node: s.l.marked[s.atMarked].node}
		s.next.marked = append(s.next.marked, marked)
		if (old == 0) != (index == 0) {
			s.decide = append(s.decide, marked)
		} else {
			s.pending, s.pendingOld, s.pendingNode = int(index), old, marked.node
		}
		s.atMarked++
	}
	for s.atElements < len(s.l.uncreatable) && s.l.uncreatable[s.atElements].block < int32(old) {
		s.atElements++
	}
	for s.atElements < len(s.l.uncreatable) && s.l.uncreatable[s.atElements].block == int32(old) {
		elements := s.l.uncreatable[s.atElements]
		s.next.uncreatable = append(s.next.uncreatable, blockElements{block: index, elements: elements.elements})
		s.atElements++
	}
	s.carryScan(old, int(index), markdown)
	s.carryApproval(old, int(index))
	for s.atCarry < len(s.l.carryUnits) && s.l.carryUnits[s.atCarry].block < int32(old) {
		s.atCarry++
	}
	if s.atCarry < len(s.l.carryUnits) && s.l.carryUnits[s.atCarry].block == int32(old) {
		s.next.carryUnits = append(s.next.carryUnits, blockCarryUnit{block: index, unit: s.l.carryUnits[s.atCarry].unit})
		s.atCarry++
	}
}

// measureBlock is the record of one top-level block: its task items, the cells the parser pads
// reading its own rendering, and what one parse of markdown, the bytes the render wrote for it,
// counts of them. first says the block opens the document, where front matter is recognised,
// and labels are the keys of the document's footnote labels.
func measureBlock(block *Node, markdown string, first bool, labels FootnoteLabelKeys) (blockRecord, blockStored) {
	progress := CountTasks(block)
	spanless, written := blockPaddingCounts(block)
	return measured(blockRecord{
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
	nodes, measure := readRenderingBlock(markdown, first, blockStandIns(markdown, labels))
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
		stored := recordStored(block, nodes, &record)
		return record, stored
	}
	return record, blockStored{}
}

// sourcesOf is the labels top-level block index of l's document defines as its parse spells them
// (Layout.sources), none for an index of no block, such as -1 for a block a splice inserts.
func (l *Layout) sourcesOf(index int) []string {
	at, found := slices.BinarySearchFunc(l.sources, int32(index), func(held blockLabels, block int32) int {
		return int(held.block - block)
	})
	if !found {
		return nil
	}
	return l.sources[at].labels
}

// definesSources reports whether any of old blocks [from, to) defines a label by its parse
// (Layout.sources): the blocks a change deletes, whose labels the new document no longer defines.
func (l *Layout) definesSources(from, to int) bool {
	at, _ := slices.BinarySearchFunc(l.sources, int32(from), func(held blockLabels, block int32) int {
		return int(held.block - block)
	})
	return at < len(l.sources) && int(l.sources[at].block) < to
}

// SourceLabels is every footnote label the blocks of l's document define as their own parses at
// their places spell them (sourceLabelsAt), each once and in document order: the labels every
// block's parse reads its calls against (Layout.footnoteKeys).
func (l *Layout) SourceLabels() []string {
	if l == nil {
		return nil
	}
	var labels []string
	for _, block := range l.sources {
		labels = appendUnheldLabels(labels, block.labels)
	}
	return labels
}

// recordUncreatable records the elements block holds that this build reads but cannot create, if
// any: almost every document holds none, and a build whose manifest stages nothing reads no block
// at all.
func (l *Layout) recordUncreatable(index int, block *Node) {
	manifest := active.Load()
	if len(manifest.uncreatable) == 0 {
		return
	}
	var held []Element
	manifest.eachElement([]*Node{block}, func(element Element) bool {
		if manifest.uncreatable[element] && !containsElement(held, element) {
			held = append(held, element)
		}
		return true
	})
	if len(held) > 0 {
		l.uncreatable = append(l.uncreatable, blockElements{block: int32(index), elements: held})
	}
}

func containsElement(elements []Element, element Element) bool {
	for _, held := range elements {
		if held == element {
			return true
		}
	}
	return false
}

// FootnoteLabels is every footnote label the document l was recorded with defines, in document
// order, as FootnoteDefinitionLabels gives them: what a block's own parse reads its calls against
// (ParseBlocks), kept from the render that wrote each block that defines one, so no definition
// block is read again. A document that defines none answers none.
func (l *Layout) FootnoteLabels() []string {
	if l == nil || len(l.labels) == 0 {
		return nil
	}
	if len(l.labels) == 1 {
		return l.labels[0].labels
	}
	labels := make([]string, 0, len(l.labels))
	for _, block := range l.labels {
		labels = append(labels, block.labels...)
	}
	return labels
}

// UncreatableElements is each element this build reads but cannot create that the blocks of l's
// document other than those in touched hold, each once, in document order: what an operation's
// own check asks of the blocks it does not read (refuseUncreatable). touched is ascending.
func (l *Layout) UncreatableElements(touched []int) []Element {
	var held []Element
	for _, block := range l.uncreatable {
		if containsIndex(touched, int(block.block)) {
			continue
		}
		for _, element := range block.elements {
			if !containsElement(held, element) {
				held = append(held, element)
			}
		}
	}
	return held
}

// Tasks is the task items the document l was recorded with holds and the checked ones, the sums
// of its blocks' (CountTasks). A layout that holds no record of its blocks answers none, which
// is what a document with no task item answers too: TasksRecorded tells the two apart.
func (l *Layout) Tasks() TaskProgress {
	progress, _ := l.TasksRecorded()
	return progress
}

// TasksRecorded is Layout.Tasks and whether l holds what that sum is taken from: a record of
// every top-level block, which a whole render writes and a splice keeps (measure, splicer.carry).
// A layout holding fewer records than blocks answers the zero TaskProgress and false, so a caller
// writing a version's task counts does not write 0 tasks for a document whose tasks it could not
// count.
//
// It asks nothing of measuredBlocks, which Layout.Measure asks of its own counts: a block's task
// items are counted from the block's node (CountTasks), not from a parse of the block's bytes, so
// a document the render measured whole (text the renderer writes as it stands) still has every
// block's task count recorded.
func (l *Layout) TasksRecorded() (TaskProgress, bool) {
	if l == nil || len(l.blocks) != len(l.ends) {
		return TaskProgress{}, false
	}
	var progress TaskProgress
	for _, record := range l.blocks {
		progress.Total += int(record.tasks)
		progress.Done += int(record.checked)
	}
	return progress, true
}

// Measure is what the blocks of markdown, the rendering l was recorded with, weigh and count: the
// summed element weight, the summed nodes the parser's guard reads, the summed cells its parses
// pad their tables' short rows with, and the DocumentSize those give, which is
// MeasureDocument(markdown). No block is parsed here: each block's counts are the ones the render
// that wrote it recorded. A layout whose blocks were not measured (measuredBlocks) measures the
// markdown whole.
func (l *Layout) Measure(markdown string) (weight, nodes, padding int, size DocumentSize) {
	if l == nil || !l.measuredBlocks || len(l.blocks) != len(l.ends) {
		return measureMarkdown(markdown)
	}
	counted := true
	for _, record := range l.blocks {
		weight += int(record.weight)
		nodes += int(record.nodes)
		padding += int(record.padding)
		counted = counted && record.flags&blockCounted != 0
	}
	size = DocumentSize{Bytes: len(markdown)}
	if counted && nodes <= nodeGuard*MaxDocumentElements && padding <= maxTablePaddingCells {
		size.Elements, size.Counted = weight, true
	}
	return weight, nodes, padding, size
}

// containsIndex reports whether indexes, ascending, holds index.
func containsIndex(indexes []int, index int) bool {
	for _, held := range indexes {
		if held == index {
			return true
		}
		if held > index {
			return false
		}
	}
	return false
}
