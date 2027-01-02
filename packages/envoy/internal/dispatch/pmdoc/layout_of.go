package pmdoc

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// ErrStretch refuses a text that does not fit its blocks, such as one with a start in the middle of a
// character. It says nothing about the document.
var ErrStretch = errors.New("a text does not fit its blocks")

// TextCounts are what the limits on a document's size count in a text.
type TextCounts struct{ Elements, Nodes, Cells int }

// Grown is the reading of markdown, which the text of r became when it grew by these counts. It says
// nothing where r does, where r is of another block schema than the one that Dispatch serves, and
// where the counts are more than a reading can hold.
func (r TextReading) Grown(markdown string, by TextCounts) TextReading {
	if !r.known || r.schema != ServedSchema() {
		return TextReading{}
	}
	counts := textCounts{elements: r.counts.elements + by.Elements, nodes: r.counts.nodes + by.Nodes, cells: r.counts.cells + by.Cells}
	if counts.elements < 0 || counts.nodes < 0 || counts.cells < 0 {
		return TextReading{}
	}
	return readingOf(r.schema, markdown, counts)
}

// BlockShape is what the writing of other blocks depends on. List is the type of a block that is a
// list. Unwritten says that the block is an empty paragraph, which has no text. Labels are the
// footnotes that it defines.
type BlockShape struct {
	List      string
	Unwritten bool
	Labels    []string
}

// ShapeOf is the shape of block.
func ShapeOf(block *Node) BlockShape {
	written := asWritten(block)
	return shapeOf(markerClass(written), definitionLabels(written))
}

func shapeOf(flags blockFlags, labels []string) BlockShape {
	shape := BlockShape{Unwritten: flags&blockEmptyParagraph != 0, Labels: labels}
	switch {
	case flags&blockBulletList != 0:
		shape.List = "bullet_list"
	case flags&blockOrderedList != 0:
		shape.List = "ordered_list"
	}
	return shape
}

// LaidOutBlock is what a Layout holds of one top-level block: the bytes From to To of the text, and
// its shape. Second says that a list has the second marker of its type, which keeps it apart from a
// list before it. ByEditor are the parts of the block's text, counted from its start, that the document
// editor's code wrote: it reads each, and writes the same bytes again. A part is the whole block, or
// what was put into a text from elsewhere.
type LaidOutBlock struct {
	BlockShape
	From, To int
	Second   bool
	ByEditor []Bytes
}

// Bytes are the bytes From to To of a text.
type Bytes struct{ From, To int }

// Hold says whether inner is a part of b.
func (b Bytes) Hold(inner Bytes) bool { return b.From <= inner.From && inner.To <= b.To }

// Blocks are the top-level blocks of l.
func (l *Layout) Blocks() []LaidOutBlock {
	if l == nil {
		return nil
	}
	blocks := make([]LaidOutBlock, len(l.ends))
	at, written := 0, 0
	for index, flags := range l.flags {
		var labels []string
		labels, at = l.labelsFrom(at, index)
		blocks[index] = LaidOutBlock{
			BlockShape: shapeOf(flags, labels), From: l.start(index), To: int(l.ends[index]), Second: flags&blockOtherListMarker != 0,
		}
		blocks[index].ByEditor, written = l.byEditorFrom(written, index)
	}
	return blocks
}

// WithEditorBytes is l, where each block has the ByEditor that byEditor answers for it.
func (l *Layout) WithEditorBytes(byEditor func(block int) []Bytes) *Layout {
	next := *l
	next.byEditor = nil
	for block := range next.ends {
		next.wroteByEditor(block, byEditor(block))
	}
	return &next
}

func (l *Layout) wroteByEditor(block int, parts []Bytes) {
	for _, part := range parts {
		l.byEditor = append(l.byEditor, blockBytes{block: int32(block), Bytes: part})
	}
}

func (l *Layout) byEditorFrom(at, block int) (parts []Bytes, next int) {
	for at < len(l.byEditor) && l.byEditor[at].block == int32(block) {
		parts, at = append(parts, l.byEditor[at].Bytes), at+1
	}
	return parts, at
}

// FootnoteLabels are the footnotes that the document of l defines, in its order.
func (l *Layout) FootnoteLabels() []string { return l.footnoteLabels() }

// ListsBefore stand for what is right before a list of the type list: one list of that type, or two
// where second says that the last of them has the second marker.
func ListsBefore(list string, second bool) []*Node {
	attrs := Attrs{Core: BulletListAttrs{Spread: Some(false)}}
	if list == "ordered_list" {
		attrs = Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}
	}
	item := &Node{Type: "list_item", Attrs: Attrs{Core: tightListItemCore}, Children: []*Node{standInParagraph()}}
	before := []*Node{{Type: list, Attrs: attrs, Children: []*Node{item}}}
	if second {
		before = append(before, before[0])
	}
	return before
}

// UnitPlace names a top-level block of a document, or with one number in Inside a row of that table
// or a child of that typed block.
type UnitPlace struct {
	Block  int
	Inside []int
}

// UnitRange is where the unit at place stands in the text of its top-level block, in bytes from the
// block's start. The first row of a table has the line below it, which sets the columns. The answer
// is false for a place that the document has not, for a deeper one, and for a text that does not say
// where its rows or children stand. It needs no Tree.
func (d *RenderedDocument) UnitRange(place UnitPlace) (from, to int, ok bool) {
	if d.Layout == nil || place.Block < 0 || place.Block >= len(d.Layout.ends) || len(place.Inside) > 1 {
		return 0, 0, false
	}
	start, end := d.Layout.start(place.Block), int(d.Layout.ends[place.Block])
	if len(place.Inside) == 0 {
		return 0, end - start, true
	}
	var block *Node
	if d.Tree != nil && place.Block < len(d.Tree.Children) {
		block = d.Tree.Children[place.Block]
	}
	markdown := d.Markdown[start:end]
	units := rowRanges(markdown)
	if strings.HasPrefix(markdown, ":::") {
		units = childRanges(markdown, start, OffsetsIn(d.Offsets, start, end), block)
	}
	if block != nil && len(units) != len(block.Children) || place.Inside[0] < 0 || place.Inside[0] >= len(units) {
		return 0, 0, false
	}
	unit := units[place.Inside[0]]
	return unit.from, unit.to, true
}

type unitSpan struct{ from, to int }

func rowRanges(table string) []unitSpan {
	var rows []unitSpan
	line := 0
	for from := 0; from <= len(table); line++ {
		to := len(table)
		if length := strings.IndexByte(table[from:], '\n'); length >= 0 {
			to = from + length
		}
		if line == 1 {
			if text := table[from:to]; !strings.Contains(text, "|") || strings.Trim(text, " \t|:-") != "" {
				return nil
			}
			rows[0].to = to
		} else {
			rows = append(rows, unitSpan{from, to})
		}
		from = to + 1
	}
	if line < 2 {
		return nil
	}
	return rows
}

func childRanges(markdown string, start int, offsets []BlockOffset, block *Node) []unitSpan {
	var children []unitSpan
	end := 0
	for index, offset := range offsets {
		from, to := offset.From-start, offset.To-start
		if index == 0 && from == 0 && to == len(markdown) || len(children) > 0 && from <= end {
			continue
		}
		between := markdown[end:from]
		if len(children) == 0 {
			_, between, _ = strings.Cut(between, "\n")
		}
		if strings.Trim(between, "\n") != "" || block != nil && (len(children) >= len(block.Children) || block.Children[len(children)].ID() != offset.ID) {
			return nil
		}
		children, end = append(children, unitSpan{from, to}), to
	}
	if strings.Trim(markdown[end:], "\n:") != "" {
		return nil
	}
	return children
}

// KeepsItsFrame says whether rows or children of block can be written alone and take their place in
// markdown, the block's stored text. They cannot where the text around them has to change too: where
// a typed block needs a longer line of colons, where a list inside it needs the second marker beside
// another one, where its first paragraph is empty, and where cells of a table span others.
func KeepsItsFrame(block *Node, markdown string) bool {
	if block.Type == "table" {
		return plainTable(block, nil)
	}
	if _, typed := typedBlock(block.Type); !typed {
		return true
	}
	colons := len(markdown) - len(strings.TrimLeft(markdown, ":"))
	if len(block.Children) == 0 || colons < typedFence(block, 0) || opensWithAParagraph(block.Type) && leavesOutItsFirst(block) {
		return false
	}
	var markers listMarkers
	return !slices.ContainsFunc(block.Children, func(child *Node) bool { return markers.next(writtenClass(child)) })
}

// Stretch is a part of a text that Assembled puts together: the top-level blocks From to To of the
// earlier text, or new Blocks. Markdown is then their text, Starts the byte of it where each of them
// starts, and Offsets the places in it of the blocks with an id. ByEditor are the parts of Markdown
// that the document editor's code wrote.
type Stretch struct {
	From, To int
	Blocks   []*Node
	Markdown string
	Starts   []int
	Offsets  []BlockOffset
	ByEditor []Bytes
}

// Assembled is the document that the stretches make, each after the one before. It writes no
// Markdown: a block of d keeps its bytes, and a new one has those that it came with. The one
// exception is a rule --- as the first block: where another such line follows, the text up to there
// would read as front matter, so the rule becomes ***. The Layout holds no reading, and the Tree is
// nil where d has none.
func (d *RenderedDocument) Assembled(stretches []Stretch) (*RenderedDocument, error) {
	made := &assembly{from: d, layout: newLayout(0)}
	for _, stretch := range stretches {
		if stretch.Blocks == nil {
			if d.Layout == nil || stretch.From < 0 || stretch.From >= stretch.To || stretch.To > len(d.Layout.ends) {
				return nil, fmt.Errorf("%w: the document has no blocks %d to %d", ErrStretch, stretch.From, stretch.To)
			}
			made.keep(stretch.From, stretch.To)
			continue
		}
		if err := made.add(stretch); err != nil {
			return nil, err
		}
	}
	return made.document()
}

// LayoutOf is the document of a stored text that reads as blocks and makes counts. starts holds the
// byte of markdown where each block starts, and offsets each block with an id. It is false for a
// text whose blocks do not stand one blank line apart.
func LayoutOf(schema Schema, markdown string, blocks []*Node, starts []int, offsets []BlockOffset, counts TextCounts) (*RenderedDocument, bool) {
	empty := &RenderedDocument{Tree: &Node{Type: "doc"}, Schema: schema}
	document, err := empty.Assembled([]Stretch{{Blocks: blocks, Markdown: markdown, Starts: starts, Offsets: offsets}})
	if err != nil || document.Markdown != markdown {
		return nil, false
	}
	document.Layout = document.Layout.WithReading(readingOf(schema, markdown, textCounts{elements: counts.Elements, nodes: counts.Nodes, cells: counts.Cells}))
	return document, true
}

type assembly struct {
	from    *RenderedDocument
	text    strings.Builder
	offsets []BlockOffset
	blocks  []*Node
	labels  []string
	layout  *Layout
}

func (a *assembly) separate() {
	if len(a.layout.ends) > 0 {
		a.text.WriteString("\n\n")
	}
}

func (a *assembly) append(flags blockFlags, labels []string, byEditor []Bytes, end int) {
	if len(labels) > 0 {
		a.layout.labels = append(a.layout.labels, blockLabels{block: int32(len(a.layout.ends)), labels: labels})
		a.labels = append(a.labels, labels...)
	}
	a.layout.wroteByEditor(len(a.layout.ends), byEditor)
	a.layout.appendRendered(flags, end, 0)
}

func (a *assembly) keep(from, to int) {
	a.separate()
	old := a.from.Layout
	start, end := old.start(from), int(old.ends[to-1])
	shift := a.text.Len() - start
	a.text.WriteString(a.from.Markdown[start:end])
	at := sort.Search(len(old.labels), func(at int) bool { return old.labels[at].block >= int32(from) })
	written := sort.Search(len(old.byEditor), func(at int) bool { return old.byEditor[at].block >= int32(from) })
	for block := from; block < to; block++ {
		var labels []string
		var byEditor []Bytes
		labels, at = old.labelsFrom(at, block)
		byEditor, written = old.byEditorFrom(written, block)
		a.append(old.flags[block], labels, byEditor, int(old.ends[block])+shift)
	}
	for _, offset := range OffsetsIn(a.from.Offsets, start, end) {
		a.offsets = append(a.offsets, offset.moved(shift))
	}
	if a.from.Tree != nil {
		a.blocks = append(a.blocks, a.from.Tree.Children[from:to]...)
	}
}

func (a *assembly) add(stretch Stretch) error {
	body := strings.TrimSuffix(stretch.Markdown, "\n")
	if !utf8.ValidString(body) || len(stretch.Blocks) == 0 || len(stretch.Starts) != len(stretch.Blocks) || stretch.Starts[0] != 0 {
		return fmt.Errorf("%w: %d blocks start at %v", ErrStretch, len(stretch.Blocks), stretch.Starts)
	}
	a.separate()
	base := a.text.Len()
	a.text.WriteString(body)
	for index, block := range stretch.Blocks {
		start, end := stretch.Starts[index], len(body)
		if index+1 < len(stretch.Blocks) {
			next := stretch.Starts[index+1]
			if end = next - len("\n\n"); end < start || next > len(body) || body[end:next] != "\n\n" {
				return fmt.Errorf("%w: no blank line ends the %s at %d", ErrStretch, block.Type, start)
			}
		}
		written := asWritten(block)
		flags := renderedFlags(written, false)
		if (start == end) != (flags&blockEmptyParagraph != 0) {
			return fmt.Errorf("%w: the %s at %d has %d bytes", ErrStretch, block.Type, start, end-start)
		}
		labels := definitionLabels(written)
		if HasSecondMarker(shapeOf(flags, labels).List, body[start:end]) {
			flags |= blockOtherListMarker
		}
		var byEditor []Bytes
		for _, part := range stretch.ByEditor {
			if part := (Bytes{From: max(part.From, start) - start, To: min(part.To, end) - start}); part.From < part.To {
				byEditor = append(byEditor, part)
			}
		}
		a.append(flags, labels, byEditor, base+end)
	}
	last := 0
	for _, offset := range stretch.Offsets {
		if offset.From < last || offset.To < offset.From || offset.To > len(body) {
			return fmt.Errorf("%w: the block %s stands at %d to %d", ErrStretch, offset.ID, offset.From, offset.To)
		}
		last = offset.From
		a.offsets = append(a.offsets, offset.moved(base))
	}
	if a.from.Tree != nil {
		a.blocks = append(a.blocks, stretch.Blocks...)
	}
	return nil
}

func (a *assembly) document() (*RenderedDocument, error) {
	blocks := len(a.layout.ends)
	if blocks == 0 || a.text.Len() >= math.MaxUint32 {
		return nil, fmt.Errorf("%w: %d blocks of %d bytes", ErrStretch, blocks, a.text.Len())
	}
	if blocks > 1 || a.layout.flags[0]&blockEmptyParagraph == 0 {
		a.text.WriteByte('\n')
	}
	markdown := a.text.String()
	if first, rest := markdown[:a.layout.ends[0]], markdown[a.layout.ends[0]:]; strings.TrimRight(first, " \t") == "---" && strings.Contains(rest, "\n---") {
		markdown = "***" + markdown[len("---"):]
	}
	a.layout.incremental = false
	a.layout.footnotes = footnoteLabelsOf(a.labels)
	a.layout.compactStructure()
	document := &RenderedDocument{Markdown: markdown, Offsets: slices.Clip(a.offsets), Layout: a.layout, Schema: a.from.Schema}
	if a.from.Tree != nil {
		document.Tree = &Node{Type: a.from.Tree.Type, Attrs: a.from.Tree.Attrs, Children: a.blocks}
	}
	return document, nil
}

func (o BlockOffset) moved(by int) BlockOffset {
	o.From, o.To = o.From+by, o.To+by
	return o
}

// OffsetsIn are those of offsets that start in the bytes from to to of their text.
func OffsetsIn(offsets []BlockOffset, from, to int) []BlockOffset {
	first := sort.Search(len(offsets), func(at int) bool { return offsets[at].From >= from })
	after := sort.Search(len(offsets), func(at int) bool { return offsets[at].From > to })
	return offsets[first:after]
}

// HasSecondMarker says whether markdown, the text of a list of the type list, starts with the marker
// that keeps it apart from a list before it.
func HasSecondMarker(list, markdown string) bool {
	switch list {
	case "bullet_list":
		return !strings.HasPrefix(markdown, "-")
	case "ordered_list":
		return strings.HasPrefix(strings.TrimLeft(markdown, "0123456789"), ")")
	}
	return false
}
