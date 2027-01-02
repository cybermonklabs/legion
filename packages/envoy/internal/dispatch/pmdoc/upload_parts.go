package pmdoc

import (
	"slices"
	"sort"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

// ParseWrittenParts is ParseWritten of markdown for the document that d renders, where live is the tree of that
// document. It reads only the parts of markdown that differ from the rendering, each with the blocks beside it, and
// of a table the header and the rows that differ. A part grows over the blocks that do not read as they are stored
// beside it. The answer is false where the parts cannot decide, where they hold half of markdown or more, and where
// a part is refused. Only ParseWritten answers then, with the line of the refusal. It changes neither d nor live,
// and no node of them stands in its answer.
func (d *RenderedDocument) ParseWrittenParts(markdown string, live *Node) (*Node, *StandIns, WrittenReadBack, bool) {
	upload, ok := d.uploadOf(LineFeeds(markdown), live)
	if !ok || !upload.readWindows() {
		return nil, nil, WrittenReadBack{}, false
	}
	doc := upload.document()
	if len(doc.Children) == 0 || validateBesideChildren(doc, 0) != nil {
		return nil, nil, WrittenReadBack{}, false
	}
	doc, stands, err := identifiedForWrite(doc, live, live, false)
	if err != nil {
		return nil, nil, WrittenReadBack{}, false
	}
	read, proved := upload.stored.provedParts(doc)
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

type uploadParts struct {
	stored  *RenderedDocument
	laid    laidOut
	text    string
	parts   []textparts.Part
	windows []uploadWindow
	labels  footnoteMarks
	counts  textCounts
	left    int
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
	parts, whole := textparts.Changed(d.Markdown, d.textBlocks(), markdown)
	if whole != "" {
		return nil, false
	}
	upload := &uploadParts{text: markdown, parts: parts, labels: footnoteMarks{labels: d.Layout.footnoteLabels()}, counts: reading.counts, left: (len(markdown)+1)/2 - 1}
	stored, ok := readForm(asWritten(d.Tree))
	if !ok {
		return nil, false
	}
	upload.stored = &RenderedDocument{Tree: stored, Markdown: d.Markdown, Offsets: d.Offsets, Layout: d.Layout, Schema: d.Schema}
	upload.laid = laidOutOf(upload.stored)
	upload.windows = make([]uploadWindow, len(parts))
	for index, part := range parts {
		blocks := blockSpan{d.Layout.blockAt(part.Stored.Start), d.Layout.blockAt(part.Stored.End)}
		rows := upload.changedRows(blocks, part)
		upload.windows[index] = uploadWindow{blocks: blocks, rows: rows, inTable: rows != nil}
	}
	return upload, true
}

func (u *uploadParts) changedRows(blocks blockSpan, part textparts.Part) []changedRows {
	table := blocks.first
	if blocks.end != table+1 || u.stored.Tree.Children[table].Type != "table" || !plainTable(u.stored.Tree.Children[table], nil) {
		return nil
	}
	cut := u.laid.cut(table)
	next := u.text[part.New.Start:part.New.End]
	parts, ok := textparts.Rows(u.stored.Markdown[part.Stored.Start:part.Stored.End], next)
	if !ok || cut.ends == nil {
		return nil
	}
	rowAt := func(offset int) int {
		return 1 + sort.Search(len(cut.ends)-1, func(row int) bool { return cut.ends[row]+1 >= part.Stored.Start+offset })
	}
	rows := make([]changedRows, len(parts))
	for index, part := range parts {
		rows[index] = changedRows{blockSpan{rowAt(part.Stored.Start), rowAt(part.Stored.End)}, next[part.New.Start:part.New.End]}
	}
	return rows
}

func (d *RenderedDocument) textBlocks() []textparts.Block {
	blocks := make([]textparts.Block, len(d.Tree.Children))
	for index, block := range d.Tree.Children {
		blocks[index] = textparts.Block{Range: textparts.Range{Start: d.Layout.start(index), End: int(d.Layout.ends[index])}, Kind: block.Type}
	}
	return blocks
}

func (l *Layout) blockAt(offset int) int {
	return sort.Search(len(l.ends), func(block int) bool { return l.start(block) >= offset })
}

type changedRows struct {
	stored blockSpan
	lines  string
}

type uploadWindow struct {
	blocks  blockSpan
	rows    []changedRows
	inTable bool
	read    bool
	nodes   []*Node
}

func (u *uploadParts) readWindows() bool {
	for {
		u.joinWindows()
		unread := slices.IndexFunc(u.windows, func(window uploadWindow) bool { return !window.read })
		if unread < 0 {
			return true
		}
		window := &u.windows[unread]
		if window.inTable {
			window.inTable = u.readRows(window)
			window.read = window.inTable
		} else if !u.readWindow(window) {
			return false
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
	if a.inTable || b.inTable {
		return b.blocks.first < a.blocks.end
	}
	before, after := u.before(b), u.after(a)
	return before < after || before == after && !u.isTable(after)
}

func (u *uploadParts) isTable(block int) bool {
	return block >= 0 && block < len(u.stored.Tree.Children) && u.stored.Tree.Children[block].Type == "table"
}

func (u *uploadParts) before(window uploadWindow) int {
	block := window.blocks.first - 1
	for block >= 0 && !isWritten(u.stored.Tree, block) {
		block--
	}
	return block
}

func (u *uploadParts) after(window uploadWindow) int {
	block := window.blocks.end
	for block < len(u.stored.Tree.Children) && !isWritten(u.stored.Tree, block) {
		block++
	}
	return block
}

func (u *uploadParts) readWindow(window *uploadWindow) bool {
	blocks := u.stored.Tree.Children
	before, after := u.before(*window), u.after(*window)
	from, to := 0, len(u.text)
	var head, foot string
	if u.isTable(before) {
		head, from = u.tableHead(before), u.movedEnd(int(u.stored.Layout.ends[before])+1)
	} else if before >= 0 {
		from = u.movedStart(u.stored.Layout.start(before))
	}
	if u.isTable(after) {
		foot, to = u.tableHead(after), u.movedStart(u.stored.Layout.start(after))
	} else if after < len(blocks) {
		to = u.movedStart(u.stored.Layout.start(after)) + int(u.stored.Layout.ends[after]) - u.stored.Layout.start(after) + 1
	}
	read, ok := u.readText(head+u.text[from:to]+foot, before < 0, blockSpan{max(before, 0), min(after+1, len(blocks))})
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

func (u *uploadParts) readRows(window *uploadWindow) bool {
	stored := u.stored.Tree.Children[window.blocks.first]
	var lines strings.Builder
	lines.WriteString(u.tableHead(window.blocks.first))
	for _, rows := range window.rows {
		lines.WriteString(rows.lines)
	}
	read, ok := u.readText(lines.String(), false, blockSpan{})
	if !ok || len(read) != 1 || read[0].Type != "table" || !readsAsStored(read[0].Children[0], stored.Children[0]) {
		return false
	}
	table, next, kept := &Node{Type: stored.Type}, read[0].Children[1:], 0
	keep := func(end int) {
		for ; kept < end; kept++ {
			table.Children = append(table.Children, withoutUntypedIDs(stored.Children[kept]))
		}
	}
	for _, rows := range window.rows {
		count := strings.Count(rows.lines, "\n")
		if count == 0 || count > len(next) ||
			rows.stored.first > 1 && !readsAsStored(next[0], stored.Children[rows.stored.first]) ||
			rows.stored.end < len(stored.Children) && !readsAsStored(next[count-1], stored.Children[rows.stored.end-1]) {
			return false
		}
		keep(rows.stored.first)
		table.Children = append(table.Children, next[:count]...)
		next, kept = next[count:], rows.stored.end
	}
	keep(len(stored.Children))
	window.nodes = []*Node{table}
	return len(next) == 0
}

func (u *uploadParts) tableHead(block int) string {
	table := u.stored.Markdown[u.stored.Layout.start(block) : u.stored.Layout.ends[block]+1]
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
	own := FootnoteDefinitionLabels(documentPart(u.stored.Tree, beside))
	standIns := labelsBut(u.labels.named(changedPart{next: documentText{markdown: markdown}}), own)
	size, countable := standInDefinitionsSize(markdown, standIns)
	if u.left -= size; u.left < 0 || !countable {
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
	u.counts = textCounts{}.replace(textCounts{}, u.counts).replace(textCounts{}, countsOf(budget))
	return read.Children, u.counts.elements <= MaxDocumentElements && u.counts.nodes <= nodeGuard*MaxDocumentElements && u.counts.cells <= maxTablePaddingCells
}

func (u *uploadParts) document() *Node {
	stored := u.stored.Tree
	doc := &Node{Type: stored.Type, Attrs: stored.Attrs, Children: make([]*Node, 0, len(stored.Children))}
	next := 0
	keep := func(end int) {
		for ; next < end; next++ {
			if isWritten(stored, next) {
				doc.Children = append(doc.Children, withoutUntypedIDs(stored.Children[next]))
			}
		}
	}
	for _, window := range u.windows {
		keep(window.blocks.first)
		doc.Children = append(doc.Children, window.nodes...)
		next = window.blocks.end
	}
	keep(len(stored.Children))
	return doc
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
