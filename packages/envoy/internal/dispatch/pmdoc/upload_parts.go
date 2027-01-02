package pmdoc

import (
	"slices"
	"sort"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

// ParseWrittenParts is ParseWritten of markdown for the document that d renders, where live is the tree of that
// document. It reads only the parts of markdown that differ from the rendering, each with the blocks beside it. Of a
// table it reads the header and the rows that differ, and of a typed block its first line, its closing line and the
// blocks in it that differ. A part grows over the blocks that do not read as they are stored beside it. The answer is
// false where the parts cannot decide, where they hold half of markdown or more, and where a part is refused. Only
// ParseWritten answers then, with the line of the refusal. It changes neither d nor live, and no node of them stands
// in its answer.
func (d *RenderedDocument) ParseWrittenParts(markdown string, live *Node) (*Node, *StandIns, WrittenReadBack, bool) {
	upload, ok := d.uploadOf(LineFeeds(markdown), live)
	if !ok || !upload.readWindows() {
		return nil, nil, WrittenReadBack{}, false
	}
	doc := &Node{Type: d.Tree.Type, Attrs: d.Tree.Attrs, Children: upload.written()}
	if len(doc.Children) == 0 || validateBesideChildren(doc, 0) != nil {
		return nil, nil, WrittenReadBack{}, false
	}
	doc, stands, err := identifiedForWrite(doc, live, live, false)
	if err != nil {
		return nil, nil, WrittenReadBack{}, false
	}
	read, proved := upload.reader.stored.provedParts(doc)
	if !proved {
		var found misread
		var refused error
		if read, found, refused, err = documentMisread(doc, nil); err != nil || refused != nil || found.reason != "" {
			return nil, nil, WrittenReadBack{}, false
		}
	}
	stands.givePageIDs()
	return doc, stands, read, ServedSchema() == d.Schema
}

type uploadReader struct {
	stored *RenderedDocument
	labels footnoteMarks
	counts textCounts
	left   int
}

type uploadParts struct {
	reader       *uploadReader
	holders      []*Node
	at           int
	stored, text string
	blocks       []textparts.Block
	parts        []textparts.Part
	windows      []uploadWindow
	head, foot   string
}

type uploadWindow struct {
	blocks blockSpan
	inside func() ([]*Node, bool)
	read   bool
	nodes  []*Node
}

type changedRows struct {
	stored blockSpan
	lines  string
}

func (d *RenderedDocument) uploadOf(markdown string, live *Node) (*uploadParts, bool) {
	reading := d.Layout.Reading()
	if live == nil || !reading.Known() || reading.schema != ServedSchema() || d.Schema != reading.schema ||
		laidOutOf(d).readsAcrossBlocks() || d.Tree != live && !d.Tree.EqualWithBlockIDs(live) ||
		strings.IndexByte(markdown, 0) >= 0 {
		return nil, false
	}
	if !strings.HasSuffix(markdown, "\n") {
		markdown += "\n"
	}
	blocks := make([]textparts.Block, len(d.Tree.Children))
	for index, block := range d.Tree.Children {
		blocks[index] = textparts.Block{Range: textparts.Range{Start: d.Layout.start(index), End: int(d.Layout.ends[index])}, Kind: block.Type}
	}
	parts, whole := textparts.Changed(d.Markdown, blocks, markdown)
	if whole != "" {
		return nil, false
	}
	stored, ok := readForm(asWritten(d.Tree))
	if !ok {
		return nil, false
	}
	upload := &uploadParts{
		reader: &uploadReader{
			stored: &RenderedDocument{Tree: stored, Markdown: d.Markdown, Offsets: d.Offsets, Layout: d.Layout, Schema: d.Schema},
			labels: footnoteMarks{labels: d.Layout.footnoteLabels()}, counts: reading.counts, left: (len(markdown)+1)/2 - 1,
		},
		holders: []*Node{stored}, stored: d.Markdown, text: markdown, blocks: blocks,
	}
	upload.changedIn(parts)
	return upload, true
}

func (u *uploadParts) changedIn(parts []textparts.Part) {
	u.parts, u.windows = parts, make([]uploadWindow, len(parts))
	for index, part := range parts {
		blocks := blockSpan{u.blockAt(part.Stored.Start), u.blockAt(part.Stored.End)}
		u.windows[index] = uploadWindow{blocks: blocks}
		if blocks.end == blocks.first+1 {
			u.windows[index].inside = u.insideOf(blocks.first, part)
		}
	}
}

func (u *uploadParts) holder() *Node { return u.holders[len(u.holders)-1] }

func (u *uploadParts) blockAt(offset int) int {
	return sort.Search(len(u.blocks), func(block int) bool { return u.blocks[block].Start >= offset })
}

func (u *uploadParts) insideOf(block int, part textparts.Part) func() ([]*Node, bool) {
	stored := u.holder().Children[block]
	if stored.Type == "table" {
		return u.rowsOf(block, part)
	}
	from, to := u.blocks[block].Start, u.blocks[block].End
	next, ok := strings.CutSuffix(u.text[part.New.Start:part.New.End], u.stored[to:part.Stored.End])
	if !ok || !IsTypedBlock(stored.Type) {
		return nil
	}
	offsets := laidOutOf(u.reader.stored).childOffsets(u.at+from, u.at+to, stored.Children)
	if offsets == nil {
		return nil
	}
	first := offsets[0].From - u.at - from
	blocks := make([]textparts.Block, len(offsets))
	for index, offset := range offsets {
		blocks[index] = textparts.Block{Range: textparts.Range{Start: offset.From - u.at - from, End: offset.To - u.at - from}, Kind: stored.Children[index].Type}
	}
	parts, ok := textparts.Inside(u.stored[from:to], blocks, next)
	if !ok {
		return nil
	}
	for index := range blocks {
		blocks[index].Start, blocks[index].End = blocks[index].Start-first, blocks[index].End-first
	}
	for index, part := range parts {
		parts[index] = textparts.Part{
			Stored: textparts.Range{Start: part.Stored.Start - first, End: part.Stored.End - first},
			New:    textparts.Range{Start: part.New.Start - first, End: part.New.End - first},
		}
	}
	last := first + blocks[len(blocks)-1].End + 1
	inner := &uploadParts{
		reader: u.reader, holders: append(slices.Clone(u.holders), stored), at: u.at + from + first, blocks: blocks,
		stored: u.stored[from+first : from+last], text: next[first : len(next)-(to-from-last)],
		head: u.head + next[:first], foot: u.stored[from+last:to] + "\n" + u.foot,
	}
	inner.changedIn(parts)
	return func() ([]*Node, bool) {
		if !inner.readWindows() {
			return nil, false
		}
		shell := *stored
		shell.Children = nil
		written := cloneNode(&shell)
		written.Children = inner.written()
		return []*Node{written}, len(written.Children) > 0 && validateBesideChildren(written, len(u.holders)) == nil
	}
}

func (u *uploadParts) rowsOf(block int, part textparts.Part) func() ([]*Node, bool) {
	table := u.holder().Children[block]
	ends := rowEnds(u.stored, u.blocks[block].Start, u.blocks[block].End, len(table.Children))
	next := u.text[part.New.Start:part.New.End]
	parts, ok := textparts.Rows(u.stored[part.Stored.Start:part.Stored.End], next)
	if !ok || ends == nil || !plainTable(table, nil) {
		return nil
	}
	rowAt := func(offset int) int {
		return 1 + sort.Search(len(ends)-1, func(row int) bool { return ends[row]+1 >= part.Stored.Start+offset })
	}
	rows := make([]changedRows, len(parts))
	for index, part := range parts {
		rows[index] = changedRows{blockSpan{rowAt(part.Stored.Start), rowAt(part.Stored.End)}, next[part.New.Start:part.New.End]}
	}
	return func() ([]*Node, bool) { return u.readRows(block, rows) }
}

func (u *uploadParts) readWindows() bool {
	for {
		u.joinWindows()
		unread := slices.IndexFunc(u.windows, func(window uploadWindow) bool { return !window.read })
		if unread < 0 {
			return true
		}
		window := &u.windows[unread]
		if window.inside == nil {
			if !u.readWindow(window) {
				return false
			}
		} else if window.nodes, window.read = window.inside(); !window.read {
			window.inside = nil
		}
	}
}

func (u *uploadParts) joinWindows() {
	joined := u.windows[:0]
	for _, window := range u.windows {
		if last := len(joined) - 1; last >= 0 && u.meet(joined[last], window) {
			joined[last] = uploadWindow{blocks: blockSpan{joined[last].blocks.first, max(joined[last].blocks.end, window.blocks.end)}}
			continue
		}
		joined = append(joined, window)
	}
	u.windows = joined
}

func (u *uploadParts) meet(a, b uploadWindow) bool {
	if a.inside != nil || b.inside != nil {
		return b.blocks.first < a.blocks.end
	}
	before, after := u.before(b), u.after(a)
	return before < after || before == after && !u.isTable(after)
}

func (u *uploadParts) isTable(block int) bool {
	return block >= 0 && block < len(u.blocks) && u.blocks[block].Kind == "table"
}

func (u *uploadParts) before(window uploadWindow) int {
	block := window.blocks.first - 1
	for block >= 0 && !isWritten(u.holder(), block) {
		block--
	}
	return block
}

func (u *uploadParts) after(window uploadWindow) int {
	block := window.blocks.end
	for block < len(u.blocks) && !isWritten(u.holder(), block) {
		block++
	}
	return block
}

func (u *uploadParts) readWindow(window *uploadWindow) bool {
	blocks := u.holder().Children
	before, after := u.before(*window), u.after(*window)
	from, to := 0, len(u.text)
	head, foot := "", ""
	if u.isTable(before) {
		head, from = u.tableHead(before), u.movedEnd(u.blocks[before].End+1)
	} else if before >= 0 {
		from = u.movedStart(u.blocks[before].Start)
	}
	if u.isTable(after) {
		foot, to = u.tableHead(after), u.movedStart(u.blocks[after].Start)
	} else if after < len(blocks) {
		to = u.movedStart(u.blocks[after].Start) + u.blocks[after].End - u.blocks[after].Start + 1
	}
	read, ok := u.readText(head+u.text[from:to]+foot, before < 0 && len(u.holders) == 1, blockSpan{max(before, 0), min(after+1, len(blocks))})
	if !ok {
		return false
	}
	lead, tail := 0, len(read)
	if before >= 0 {
		lead++
	}
	if after < len(blocks) {
		tail--
	}
	leads := before < 0 || lead <= tail && readsBesideAsStored(read[0], blocks[before])
	trails := after == len(blocks) || lead <= tail && readsBesideAsStored(read[tail], blocks[after])
	if leads && trails {
		window.read, window.nodes = true, read[lead:tail]
		return true
	}
	if !leads {
		window.blocks.first = before
	}
	if !trails {
		window.blocks.end = after + 1
	}
	return true
}

func (u *uploadParts) readRows(block int, changed []changedRows) ([]*Node, bool) {
	stored := u.holder().Children[block]
	var lines strings.Builder
	lines.WriteString(u.tableHead(block))
	for _, rows := range changed {
		lines.WriteString(rows.lines)
	}
	read, ok := u.readText(lines.String(), false, blockSpan{})
	if !ok || len(read) != 1 || read[0].Type != "table" || !readsAsStored(read[0].Children[0], stored.Children[0]) {
		return nil, false
	}
	table, next, kept := &Node{Type: stored.Type}, read[0].Children[1:], 0
	keep := func(end int) {
		for ; kept < end; kept++ {
			table.Children = append(table.Children, withoutUntypedIDs(stored.Children[kept]))
		}
	}
	for _, rows := range changed {
		count := strings.Count(rows.lines, "\n")
		if count == 0 || count > len(next) ||
			rows.stored.first > 1 && !readsAsStored(next[0], stored.Children[rows.stored.first]) ||
			rows.stored.end < len(stored.Children) && !readsAsStored(next[count-1], stored.Children[rows.stored.end-1]) {
			return nil, false
		}
		keep(rows.stored.first)
		table.Children = append(table.Children, next[:count]...)
		next, kept = next[count:], rows.stored.end
	}
	keep(len(stored.Children))
	return []*Node{table}, len(next) == 0
}

func (u *uploadParts) tableHead(block int) string {
	table := u.stored[u.blocks[block].Start : u.blocks[block].End+1]
	header := strings.IndexByte(table, '\n') + 1
	return table[:header+strings.IndexByte(table[header:], '\n')+1]
}

func readsBesideAsStored(read, stored *Node) bool {
	if stored.Type == "table" {
		return read.Type == "table" && readsAsStored(read.Children[0], stored.Children[0])
	}
	return readsAsStored(read, stored)
}

func readsAsStored(read, stored *Node) bool {
	return read.EqualWithBlockIDs(withoutUntypedIDs(stored))
}

func (u *uploadParts) movedStart(offset int) int {
	return u.movedPast(offset, sort.Search(len(u.parts), func(part int) bool { return u.parts[part].Stored.End > offset }))
}

func (u *uploadParts) movedEnd(offset int) int {
	return u.movedPast(offset, sort.Search(len(u.parts), func(part int) bool { return u.parts[part].Stored.Start >= offset }))
}

func (u *uploadParts) movedPast(offset, parts int) int {
	if parts == 0 {
		return offset
	}
	return offset + u.parts[parts-1].New.End - u.parts[parts-1].Stored.End
}

func (u *uploadParts) readText(markdown string, opens bool, beside blockSpan) ([]*Node, bool) {
	markdown = u.head + markdown + u.foot
	own := FootnoteDefinitionLabels(documentPart(u.holder(), beside))
	standIns := labelsBut(u.reader.labels.named(changedPart{next: documentText{markdown: markdown}}), own)
	size, countable := standInDefinitionsSize(markdown, standIns)
	if u.reader.left -= size; u.reader.left < 0 || !countable {
		return nil, false
	}
	var definitions linkDefinitions
	reader, budget := writtenReader, NewWriteBudget()
	reader.definitions = &definitions
	countPartRead(size)
	read, err := parseMarkdown(reader, WithStandInDefinitions(markdown, standIns), fromStart, keepLeadingMark, opens, "", budget, nil)
	if err != nil || definitions.found || !cutStandIns(read, standIns) || !slices.Equal(FootnoteDefinitionLabels(read), own) {
		return nil, false
	}
	blocks := read.Children
	for _, holder := range u.holders[1:] {
		if len(blocks) != 1 || blocks[0].Type != holder.Type || blocks[0].ID() != holder.ID() {
			return nil, false
		}
		blocks = blocks[0].Children
	}
	counts := u.reader.counts.replace(textCounts{}, countsOf(budget))
	u.reader.counts = counts
	return blocks, counts.elements <= MaxDocumentElements && counts.nodes <= nodeGuard*MaxDocumentElements && counts.cells <= maxTablePaddingCells
}

func (u *uploadParts) written() []*Node {
	blocks := make([]*Node, 0, len(u.blocks))
	next := 0
	keep := func(end int) {
		for ; next < end; next++ {
			if isWritten(u.holder(), next) {
				blocks = append(blocks, withoutUntypedIDs(u.holder().Children[next]))
			}
		}
	}
	for _, window := range u.windows {
		keep(window.blocks.first)
		blocks = append(blocks, window.nodes...)
		next = window.blocks.end
	}
	keep(len(u.blocks))
	return blocks
}

func (d *RenderedDocument) provedParts(doc *Node) (WrittenReadBack, bool) {
	runs := d.RunsTo(doc)
	blocksOf := func(tree *Node) func(int) (*Node, error) {
		return func(block int) (*Node, error) { return tree.Children[block], nil }
	}
	markdown, offsets, layout, spliced := d.Layout.Splice(d.Markdown, d.Offsets, runs, blocksOf(doc), blocksOf(d.Tree))
	if !spliced {
		return WrittenReadBack{}, false
	}
	written := &RenderedDocument{Tree: doc, Markdown: markdown, Offsets: offsets, Layout: layout, Schema: d.Schema}
	reading := d.ReadChanges(written, runs, nil)
	written.Layout = layout.WithReading(reading)
	return WrittenReadBack{Markdown: markdown, Tree: cloneNode(doc), reading: reading, schema: d.Schema, written: written}, reading.Known()
}
