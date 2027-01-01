package pmdoc

import (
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
// sides, and answers what a read of the whole text would. Of a table it reads the header and the
// rows that the edit changed. runs is what RunsTo answers for after, and markdown and layout are
// what after was rendered as. The answer says nothing where the changed blocks cannot decide, and
// where one of them reads back otherwise. Only a read of the whole text answers then.
func (d *RenderedDocument) ReadChanges(after *Node, markdown string, layout *Layout, runs []BlockRun) TextReading {
	if d.Layout == nil || layout == nil || !d.Layout.reading.Known() || d.Layout.reading.schema != ServedSchema() {
		return TextReading{}
	}
	from, to := laidOut{d.Tree, d.Markdown, d.Layout}, laidOut{after, markdown, layout}
	if from.readsAcrossBlocks() || to.readsAcrossBlocks() {
		return TextReading{}
	}
	windows, ok := changedWindows(runs, from, to)
	if !ok {
		return TextReading{}
	}
	parts, size := make([]changedPart, len(windows)), 0
	for index, window := range windows {
		parts[index] = partOf(window, from, to)
		size += len(parts[index].old.markdown) + len(parts[index].next.markdown)
	}
	if size >= len(markdown) {
		return TextReading{}
	}
	counts := d.Layout.reading.counts
	for _, part := range parts {
		_, before, err := part.old.read()
		if err != nil {
			return TextReading{}
		}
		back, after, err := part.next.read()
		if err != nil || readDifference(asWritten(part.next.doc), back, skip{}) != "" {
			return TextReading{}
		}
		counts = counts.replace(before, after)
	}
	return readingOf(d.Layout.reading.schema, markdown, counts)
}

type laidOut struct {
	tree     *Node
	markdown string
	layout   *Layout
}

type blockSpan struct{ first, end int }

func (s blockSpan) empty() bool { return s.first == s.end }

func (d laidOut) readsAcrossBlocks() bool {
	if len(d.layout.ends) == 0 || len(d.tree.Children) != len(d.layout.ends) || len(d.layout.labels) > 0 || len(d.layout.footnotes.keys) > 0 {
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
}

func (d documentText) read() (*Node, textCounts, error) {
	if len(d.doc.Children) == 0 {
		return nil, textCounts{}, nil
	}
	return readPart(d.markdown, d.opens)
}

type changedPart struct{ old, next documentText }

func partOf(window changedWindow, from, to laidOut) changedPart {
	tables := map[string]int{}
	for block := window.old.first; block < window.old.end; block++ {
		if table := from.tree.Children[block]; table.Type == "table" {
			tables[table.ID()] = block
		}
	}
	var old, next map[int]documentText
	for block := window.next.first; block < window.next.end && len(tables) > 0; block++ {
		table := to.tree.Children[block]
		was, found := tables[table.ID()]
		if table.Type != "table" || !found {
			continue
		}
		delete(tables, table.ID())
		before, after, ok := changedRowsOf(from.block(was), to.block(block))
		if !ok {
			continue
		}
		if old == nil {
			old, next = map[int]documentText{}, map[int]documentText{}
		}
		old[was], next[block] = before, after
	}
	return changedPart{old: from.part(window.old, old), next: to.part(window.next, next)}
}

func readPart(markdown string, opensDocument bool) (*Node, textCounts, error) {
	leading := keepLeadingMark
	if opensDocument {
		leading = dropLeadingMark
	}
	budget := countingBudget()
	back, err := parseMarkdown(blockReader, markdown, fromStart, leading, opensDocument, "", budget, nil)
	if err != nil {
		return nil, textCounts{}, err
	}
	ensureBlockIDs(back, MintBlockID)
	return back, countsOf(budget), nil
}

type changedWindow struct{ old, next blockSpan }

func changedWindows(runs []BlockRun, from, to laidOut) ([]changedWindow, bool) {
	changed, ok := changedSpans(runs, from, to)
	if !ok {
		return nil, false
	}
	var windows []changedWindow
	kept := 0
	for index, window := range changed {
		following := len(to.layout.ends)
		if index+1 < len(changed) {
			following = changed[index+1].next.first
		}
		end := window.next.end
		for window.next.first > kept {
			window.old.first, window.next.first = window.old.first-1, window.next.first-1
			if to.writes(window.next.first) {
				break
			}
		}
		for window.next.end < following {
			window.old.end, window.next.end = window.old.end+1, window.next.end+1
			if to.writes(window.next.end - 1) {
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

func changedSpans(runs []BlockRun, from, to laidOut) ([]changedWindow, bool) {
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
		if was.end > len(from.layout.ends) || now.end > len(to.layout.ends) {
			return nil, false
		}
		old, next = was.end, now.end
		switch {
		case run.Edit == BlockKept:
			if from.text(was) != to.text(now) {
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
	return changed, old == len(from.layout.ends) && next == len(to.layout.ends)
}
