package pmdoc

import (
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TextReading says that the Markdown of a document reads back as the document, and what that text
// makes. The zero value says nothing. A Layout holds the reading of the text it was made with, so
// that the next edit reads only the blocks it changes.
type TextReading struct {
	schema Schema
	counts textCounts
	known  bool
}

type textCounts struct {
	elements, nodes, cells int
}

// Known reports whether r says anything.
func (r TextReading) Known() bool { return r.known }

// Size is what MeasureDocument answers for markdown, the text that r is of.
func (r TextReading) Size(markdown string) DocumentSize {
	return DocumentSize{Bytes: len(markdown), Elements: r.counts.elements, Counted: true}
}

func countingBudget() *WriteBudget {
	budget := readBackBudget()
	budget.elements = newElementCount(math.MaxInt / nodeGuard)
	return budget
}

func countsOf(budget *WriteBudget) textCounts {
	return textCounts{elements: budget.elements.made, nodes: budget.elements.nodes, cells: budget.cells}
}

func readingOf(schema Schema, markdown string, counts textCounts) TextReading {
	if counts.nodes > nodeGuard*MaxDocumentElements || counts.cells > maxTablePaddingCells || strings.ContainsAny(markdown, "\x00\r") {
		return TextReading{}
	}
	return TextReading{schema: schema, counts: counts, known: true}
}

func (c textCounts) replace(before, after textCounts) textCounts {
	return textCounts{
		elements: c.elements - before.elements + after.elements,
		nodes:    c.nodes - before.nodes + after.nodes,
		cells:    c.cells - before.cells + after.cells,
	}
}

// MeasureRendering is MeasureDocument for markdown, the rendering of doc. It reads the text into
// kept, so that RefuseMisreadStored of the same text reads nothing more.
func MeasureRendering(doc *Node, markdown string, kept *WrittenReadBack) DocumentSize {
	if read, err := readKept(doc, markdown, kept); err == nil && read.reading.Known() {
		return read.reading.Size(markdown)
	}
	return MeasureDocument(markdown)
}

// Reading is the reading that l holds of the text it was made with. The zero value says nothing.
func (l *Layout) Reading() TextReading {
	if l == nil {
		return TextReading{}
	}
	return l.reading
}

// WithReading is l with the reading of the text it was made with.
func (l *Layout) WithReading(reading TextReading) *Layout {
	if l == nil || !reading.Known() {
		return l
	}
	with := *l
	with.reading = reading
	return &with
}

// ReadChanges reads the blocks of after that an edit of d changed, each with the next block on both
// sides, and answers what a read of the whole text would. A list whose marker turns with the list
// before it counts as changed. Of a table it reads the header and the rows that the edit changed, and
// of a typed container its first, its last and its changed children. Blocks that refer to footnotes
// are read beside a short definition of each label that the document defines elsewhere; an edit that
// adds or removes a label says nothing here. runs is what RunsTo answers for the tree of after. The
// answer says nothing where the changed blocks cannot decide, where what it would read holds half of
// d's text or more, and where one of them reads back otherwise. Only a read of the whole text answers
// then.
func (d *RenderedDocument) ReadChanges(after *RenderedDocument, runs []BlockRun) TextReading {
	if d.Layout == nil || after.Layout == nil || !d.Layout.reading.Known() || d.Layout.reading.schema != ServedSchema() {
		return TextReading{}
	}
	from, to := laidOutOf(d), laidOutOf(after)
	labels := to.layout.footnoteLabels()
	if from.readsAcrossBlocks() || to.readsAcrossBlocks() || !sameLabels(from.layout.footnoteLabels(), labels) {
		return TextReading{}
	}
	windows, ok := changedWindows(runs, from, to)
	if !ok {
		return TextReading{}
	}
	parts, size := make([]changedPart, len(windows)), 0
	for index, window := range windows {
		part := changedPartOf(window, from, to)
		own := FootnoteDefinitionLabels(part.next.doc)
		if !sameLabels(FootnoteDefinitionLabels(part.old.doc), own) {
			return TextReading{}
		}
		parts[index] = part.referring(labelsBut(labels, own))
		size += len(parts[index].old.markdown)
	}
	if from.halfStandsIn(size) {
		return TextReading{}
	}
	counts := d.Layout.reading.counts
	for _, part := range parts {
		_, before, err := part.old.read()
		if err != nil {
			return TextReading{}
		}
		back, read, err := part.next.read()
		if err != nil || readDifference(asWritten(part.next.doc), back, skip{}) != "" {
			return TextReading{}
		}
		counts = counts.replace(before, read)
	}
	return readingOf(d.Layout.reading.schema, after.Markdown, counts)
}

func (l *Layout) sharesFootnoteKeys() bool { return len(l.footnotes.keys) != len(l.footnoteLabels()) }

type laidOut struct {
	tree     *Node
	markdown string
	layout   *Layout
	offsets  []BlockOffset
}

func laidOutOf(d *RenderedDocument) laidOut { return laidOut{d.Tree, d.Markdown, d.Layout, d.Offsets} }

type blockSpan struct{ first, end int }

func (s blockSpan) empty() bool { return s.first == s.end }

func (d laidOut) readsAcrossBlocks() bool {
	if len(d.layout.ends) == 0 || len(d.tree.Children) != len(d.layout.ends) || d.layout.sharesFootnoteKeys() {
		return true
	}
	return opensAsFrontmatter(d.markdown, d.tree.Children[0])
}

func opensAsFrontmatter(markdown string, first *Node) bool {
	unmarked, _ := text.WithoutLeadingMark(markdown)
	return strings.HasPrefix(unmarked, "---") && first.Type != "frontmatter"
}

func (d laidOut) text(blocks blockSpan) string {
	if blocks.empty() {
		return ""
	}
	return d.markdown[d.layout.start(blocks.first):min(int(d.layout.ends[blocks.end-1])+1, len(d.markdown))]
}

func (d laidOut) block(index int) documentText {
	return documentText{doc: d.tree.Children[index], markdown: d.markdown[d.layout.start(index):d.layout.ends[index]]}
}

func (d laidOut) writes(block int) bool { return d.layout.flags[block]&blockEmptyParagraph == 0 }

func (d laidOut) part(blocks blockSpan, thin map[int]documentText) documentText {
	part := documentText{
		doc:   &Node{Type: d.tree.Type, Attrs: d.tree.Attrs, Children: d.tree.Children[blocks.first:blocks.end]},
		opens: blocks.first == 0,
	}
	if len(thin) == 0 {
		part.markdown = d.text(blocks)
		return part
	}
	var markdown strings.Builder
	part.doc.Children = slices.Clone(part.doc.Children)
	for index := range part.doc.Children {
		if index > 0 {
			markdown.WriteString("\n\n")
		}
		block, found := thin[blocks.first+index]
		if !found {
			block = d.block(blocks.first + index)
		}
		part.doc.Children[index] = block.doc
		markdown.WriteString(block.markdown)
	}
	markdown.WriteByte('\n')
	part.markdown = markdown.String()
	return part
}

type documentText struct {
	doc      *Node
	markdown string
	opens    bool
	standIns []string
}

func (d documentText) read() (*Node, textCounts, error) {
	if d.markdown == "" {
		return nil, textCounts{}, nil
	}
	return readPart(d.markdown, d.opens, d.standIns)
}

type changedPart struct{ old, next documentText }

func (p changedPart) referring(labels []string) changedPart {
	if !strings.Contains(p.old.markdown, "[^") && !strings.Contains(p.next.markdown, "[^") {
		return p
	}
	return changedPart{old: p.old.beside(labels), next: p.next.beside(labels)}
}

func (d documentText) beside(labels []string) documentText {
	d.markdown, d.standIns = WithStandInDefinitions(d.markdown, labels), labels
	return d
}

func labelsBut(labels, own []string) []string {
	if len(own) == 0 {
		return labels
	}
	return slices.DeleteFunc(slices.Clone(labels), func(label string) bool { return slices.Contains(own, label) })
}

func changedPartOf(window changedWindow, from, to laidOut) changedPart {
	old, next := map[int]documentText{}, map[int]documentText{}
	for _, parted := range partedBlocks(window, from.tree.Children, to.tree.Children, nil) {
		before, left, ok := from.partOf(parted.was, parted.old)
		if !ok {
			continue
		}
		if after, stays, ok := to.partOf(parted.now, parted.next); ok && slices.Equal(left, stays) {
			old[parted.was], next[parted.now] = before, after
		}
	}
	return changedPart{old: from.part(window.old, old), next: to.part(window.next, next)}
}

// partedBlock is a table or a typed container that an edit changed in part: its places before and
// after the edit, and those of its rows or children that are read for it.
type partedBlock struct {
	was, now  int
	old, next []int
}

func partedBlocks(window changedWindow, before, after []*Node, kept *PairReads) []partedBlock {
	places := map[string]int{}
	for block := window.old.first; block < window.old.end; block++ {
		if readsInParts(before[block]) {
			places[before[block].ID()] = block
		}
	}
	var parted []partedBlock
	for block := window.next.first; block < window.next.end && len(places) > 0; block++ {
		was, found := places[after[block].ID()]
		if !found || !readsInParts(after[block]) {
			continue
		}
		delete(places, after[block].ID())
		if old, next, ok := partsToRead(before[was], after[block], kept); ok {
			parted = append(parted, partedBlock{was: was, now: block, old: old, next: next})
		}
	}
	return parted
}

func readsInParts(block *Node) bool {
	_, typed := typedBlock(block.Type)
	return typed || block.Type == "table"
}

func partsToRead(before, after *Node, kept *PairReads) (old, next []int, ok bool) {
	if after.Type == "table" {
		was, now, ok := unchangedRows(before, after, kept)
		if !ok {
			return nil, nil, false
		}
		old, next = rowsToCompare(was, now)
		return old, next, true
	}
	changed, ok := changedChildrenOf(before, after)
	if !ok {
		return nil, nil, false
	}
	old, next = childrenToRead(before, changed.old), childrenToRead(after, changed.next)
	return old, next, len(next) < len(after.Children)
}

func blockOfParts(block *Node, parts []int) *Node {
	if block.Type == "table" {
		return tableOfRows(block, parts)
	}
	return containerOfChildren(block, parts)
}

// partOf is the text of a block with the named rows or children alone. same is the text of the rest,
// which the block must write alike before and after an edit for the part to speak for it.
func (d laidOut) partOf(block int, parts []int) (part documentText, same []string, ok bool) {
	if d.tree.Children[block].Type == "table" {
		return d.block(block).ofRows(parts)
	}
	return d.ofChildren(block, parts)
}

var errStandInsRead = errors.New("the definitions that stand in for the rest of the document read back otherwise")

func readPart(markdown string, opensDocument bool, standIns []string) (*Node, textCounts, error) {
	leading := keepLeadingMark
	if opensDocument {
		leading = dropLeadingMark
	}
	countPartRead(len(markdown))
	budget := countingBudget()
	back, err := parseMarkdown(blockReader, markdown, fromStart, leading, opensDocument, "", budget, nil)
	if err != nil {
		return nil, textCounts{}, err
	}
	if !cutStandIns(back, standIns) {
		return nil, textCounts{}, errStandInsRead
	}
	ensureBlockIDs(back, MintBlockID)
	return back, countsOf(budget), nil
}

func cutStandIns(doc *Node, labels []string) bool {
	kept := len(doc.Children) - len(labels)
	if kept < 0 {
		return false
	}
	for index, label := range labels {
		stand := doc.Children[kept+index]
		if stand.Type != "footnote_definition" || attrsOf[FootnoteAttrs](stand.Attrs.Core).Label.Value() != label || TextContent(stand) != standInDefinitionText {
			return false
		}
	}
	doc.Children = doc.Children[:kept]
	return true
}

type changedWindow struct{ old, next blockSpan }

func changedWindows(runs []BlockRun, from, to laidOut) ([]changedWindow, bool) {
	changed, ok := changedSpans(runs, from, to)
	if !ok {
		return nil, false
	}
	windows := withNeighbours(changed, len(to.layout.ends), to.writes)
	for _, window := range windows {
		written := false
		for block := window.next.first; block < window.next.end && !written; block++ {
			written = to.writes(block)
		}
		if !written {
			return nil, false
		}
	}
	return windows, true
}

func (d laidOut) halfStandsIn(read int) bool { return 2*read >= len(d.markdown) }

// readFor answers how much of d's own text ReadChanges reads for an edit that makes d the document
// of blocks. refers says that the blocks it reads of that document refer to footnotes.
func (d laidOut) readFor(blocks []*Node, refers bool, kept *PairReads) int {
	labels, read := d.layout.footnoteLabels(), 0
	for _, window := range changedFrom(d.tree.Children, blocks) {
		old := map[int]documentText{}
		for _, parted := range partedBlocks(window, d.tree.Children, blocks, kept) {
			if !kept.sharesFence(d.tree.Children[parted.was], blocks[parted.now]) {
				continue
			}
			if part, _, ok := d.partOf(parted.was, parted.old); ok {
				old[parted.was] = part
			}
		}
		part := d.part(window.old, old)
		if refers || strings.Contains(part.markdown, "[^") {
			part = part.beside(labelsBut(labels, FootnoteDefinitionLabels(part.doc)))
		}
		read += len(part.markdown)
	}
	return read
}

func withNeighbours(changed []changedWindow, blocks int, writes func(block int) bool) []changedWindow {
	var windows []changedWindow
	kept := 0
	for index, window := range changed {
		following := blocks
		if index+1 < len(changed) {
			following = changed[index+1].next.first
		}
		end := window.next.end
		for window.next.first > kept {
			window.old.first, window.next.first = window.old.first-1, window.next.first-1
			if writes(window.next.first) {
				break
			}
		}
		for window.next.end < following {
			window.old.end, window.next.end = window.old.end+1, window.next.end+1
			if writes(window.next.end - 1) {
				break
			}
		}
		kept = end
		if last := len(windows) - 1; last >= 0 && window.next.first < windows[last].next.end {
			windows[last].old.end, windows[last].next.end = window.old.end, window.next.end
			continue
		}
		windows = append(windows, window)
	}
	return windows
}

func changedSpans(runs []BlockRun, from, to laidOut) ([]changedWindow, bool) {
	var changed []changedWindow
	old, next := 0, 0
	for _, run := range runs {
		was, now := blockSpan{old, old}, blockSpan{next, next}
		if run.Edit != BlockInserted {
			was.end += run.Blocks
		}
		if run.Edit != BlockDeleted {
			now.end += run.Blocks
		}
		if was.end > len(from.layout.ends) || now.end > len(to.layout.ends) {
			return nil, false
		}
		old, next = was.end, now.end
		if run.Edit != BlockKept {
			changed = appendChanged(changed, changedWindow{was, now})
			continue
		}
		if from.text(was) == to.text(now) {
			continue
		}
		for block := range run.Blocks {
			one := changedWindow{blockSpan{was.first + block, was.first + block + 1}, blockSpan{now.first + block, now.first + block + 1}}
			if from.text(one.old) != to.text(one.next) {
				changed = appendChanged(changed, one)
			}
		}
	}
	return changed, old == len(from.layout.ends) && next == len(to.layout.ends)
}

func appendChanged(changed []changedWindow, window changedWindow) []changedWindow {
	if last := len(changed) - 1; last >= 0 && changed[last].old.end == window.old.first && changed[last].next.end == window.next.first {
		changed[last].old.end, changed[last].next.end = window.old.end, window.next.end
		return changed
	}
	return append(changed, window)
}
