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
// sides, and answers what a read of the whole text would. Of a table it reads the header and the rows
// that the edit changed, and of a typed container its first, its last and its changed children.
// Blocks that refer to footnotes are read beside a short definition of each label that the document
// defines elsewhere; an edit that adds or removes a label says nothing here. runs is what RunsTo
// answers for the tree of after. kept is what ReadBacksOf answered for the edit, or nil: a part that
// an operation of the edit has read is not read again. The answer says nothing where kept holds the whole
// text read back, where the changed blocks cannot decide, where what it would read holds half of d's
// text or more, where the marker of a kept list turns with the list before it, and where one of them
// reads back otherwise. Only a read of the whole text answers then.
func (d *RenderedDocument) ReadChanges(after *RenderedDocument, runs []BlockRun, kept *WrittenReadBack) TextReading {
	if d.Layout == nil || after.Layout == nil || !d.Layout.reading.Known() || d.Layout.reading.schema != ServedSchema() || kept.holds(after.Markdown, ServedSchema()) {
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
	parts := make([]changedPart, len(windows))
	for index, window := range windows {
		parts[index] = changedPartOf(window, from, to)
	}
	if from.halfStandsIn(parts) {
		return TextReading{}
	}
	for index, part := range parts {
		own := FootnoteDefinitionLabels(part.next.doc)
		if !sameLabels(FootnoteDefinitionLabels(part.old.doc), own) {
			return TextReading{}
		}
		parts[index] = part.referring(labels, own)
	}
	var proven *provenBlocks
	if kept != nil {
		proven = kept.proven
	}
	counts := d.Layout.reading.counts
	for _, part := range parts {
		before, err := proven.part(part.old)
		if err != nil {
			return TextReading{}
		}
		after, err := proven.part(part.next)
		if err != nil || readDifference(asWritten(part.next.doc), after.back, skip{}) != "" {
			return TextReading{}
		}
		counts = counts.replace(before.counts, after.counts)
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
	part := documentText{doc: documentPart(d.tree, blocks), opens: blocks.first == 0}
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

func (d documentText) read() (partRead, error) {
	if d.markdown == "" {
		return partRead{}, nil
	}
	back, counts, err := readPart(d.markdown, d.opens, d.standIns)
	return partRead{back: back, counts: counts}, err
}

type changedPart struct{ old, next documentText }

func (p changedPart) mentionsFootnote() bool {
	mentions := strings.Contains(p.old.markdown, "[^") || strings.Contains(p.next.markdown, "[^")
	if mentions || p.next.markdown != "" {
		return mentions
	}
	Walk(p.next.doc, func(node *Node) bool {
		mentions = mentions || node.Type == "footnote_reference" || node.Type == "footnote_definition" || strings.Contains(node.Text, "[^")
		return !mentions
	})
	return mentions
}

func (p changedPart) referring(labels, own []string) changedPart {
	if !strings.Contains(p.old.markdown, "[^") && !strings.Contains(p.next.markdown, "[^") {
		return p
	}
	labels = labelsBut(labels, own)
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
	defined := make(map[string]bool, len(own))
	for _, label := range own {
		defined[label] = true
	}
	return slices.DeleteFunc(slices.Clone(labels), func(label string) bool { return defined[label] })
}

func changedPartOf(window changedWindow, from, to laidOut) changedPart {
	old, next := map[int]documentText{}, map[int]documentText{}
	for _, parted := range partedBlocks(window, from.tree.Children, to.tree.Children) {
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

type partedBlock struct {
	was, now  int
	old, next []int
	alone     *Node
}

func partedBlocks(window changedWindow, before, after []*Node) []partedBlock {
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
		if old, next, ok := partsToRead(before[was], after[block]); ok {
			parted = append(parted, partedBlock{was: was, now: block, old: old, next: next, alone: blockOfParts(after[block], next)})
		}
	}
	return parted
}

func partedAlone(window changedWindow, before, after []*Node) []partedBlock {
	return slices.DeleteFunc(partedBlocks(window, before, after), func(parted partedBlock) bool {
		return !sharesFence(before[parted.was], after[parted.now], parted.alone)
	})
}

func readsInParts(block *Node) bool {
	_, typed := typedBlock(block.Type)
	return typed || block.Type == "table"
}

func partsToRead(before, after *Node) (old, next []int, ok bool) {
	if after.Type == "table" {
		was, now, ok := unchangedRows(before, after)
		if !ok {
			return nil, nil, false
		}
		old, next = rowsToCompare(was, now)
		return old, next, true
	}
	old, next, ok = childrenToRead(before, after)
	return old, next, ok && len(next) < len(after.Children)
}

func blockOfParts(block *Node, parts []int) *Node {
	if block.Type == "table" {
		return tableOfRows(block, parts)
	}
	return containerOfChildren(block, parts)
}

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
	changed, ok := changedSpans(runs, len(from.layout.ends), len(to.layout.ends), func(was, now blockSpan) bool {
		return from.text(was) == to.text(now)
	})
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

func (d laidOut) halfStandsIn(parts []changedPart) bool {
	standIns, _ := standInDefinitionsSize("", d.layout.footnoteLabels())
	read := 0
	for _, part := range parts {
		if read += len(part.old.markdown); standIns > 0 && part.mentionsFootnote() {
			own, _ := standInDefinitionsSize("", FootnoteDefinitionLabels(part.old.doc))
			read += standIns - own
		}
		if 2*read >= len(d.markdown) {
			return true
		}
	}
	return 2*read >= len(d.markdown)
}

func (d laidOut) changedParts(windows []changedWindow, doc *Node) []changedPart {
	parts := make([]changedPart, len(windows))
	for index, window := range windows {
		old, next := map[int]documentText{}, documentPart(doc, window.next)
		next.Children = slices.Clone(next.Children)
		for _, parted := range partedAlone(window, d.tree.Children, doc.Children) {
			if part, _, ok := d.partOf(parted.was, parted.old); ok {
				old[parted.was], next.Children[parted.now-window.next.first] = part, parted.alone
			}
		}
		parts[index] = changedPart{old: d.part(window.old, old), next: documentText{doc: next}}
	}
	return parts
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

func changedSpans(runs []BlockRun, before, after int, stays func(was, now blockSpan) bool) ([]changedWindow, bool) {
	var changed []changedWindow
	old, next, open := 0, 0, false
	for _, run := range runs {
		was, now := blockSpan{old, old}, blockSpan{next, next}
		if run.Edit != BlockInserted {
			was.end += run.Blocks
		}
		if run.Edit != BlockDeleted {
			now.end += run.Blocks
		}
		if was.end > before || now.end > after {
			return nil, false
		}
		old, next = was.end, now.end
		switch {
		case run.Edit == BlockKept:
			if !stays(was, now) {
				return nil, false
			}
			open = false
		case open:
			last := &changed[len(changed)-1]
			last.old.end, last.next.end = old, next
		default:
			changed = append(changed, changedWindow{was, now})
			open = true
		}
	}
	return changed, old == before && next == after
}
