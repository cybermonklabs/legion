package pmdoc

import (
	"slices"
	"sort"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

// ParseWrittenParts is ParseWritten of markdown for the document that d renders, where live is the tree of that
// document. It reads only the parts of markdown that differ from the rendering, each with the blocks beside it. A
// part grows over the blocks that do not read as they are stored beside it. The answer is false where the parts
// cannot decide, where they hold half of markdown or more, and where a part is refused. Only ParseWritten answers
// then, with the line of the refusal. It changes neither d nor live, and no node of them stands in its answer.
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
		strings.HasPrefix(markdown, text.ByteOrderMark) || strings.IndexByte(markdown, 0) >= 0 {
		return nil, false
	}
	parts, whole := textparts.Changed(d.Markdown, d.textBlocks(), markdown)
	if whole != "" {
		return nil, false
	}
	upload := &uploadParts{text: markdown, parts: parts, labels: footnoteMarks{labels: d.Layout.footnoteLabels()}, counts: reading.counts, left: (len(markdown)+1)/2 - 1}
	upload.windows = make([]uploadWindow, len(parts))
	for index, part := range parts {
		upload.windows[index] = uploadWindow{blocks: blockSpan{d.Layout.blockAt(part.Stored.Start), d.Layout.blockAt(part.Stored.End)}, grows: 1}
	}
	stored, ok := readForm(asWritten(d.Tree))
	upload.stored = &RenderedDocument{Tree: stored, Markdown: d.Markdown, Offsets: d.Offsets, Layout: d.Layout, Schema: d.Schema}
	return upload, ok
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

type uploadWindow struct {
	blocks blockSpan
	grows  int
	read   bool
	nodes  []*Node
}

func (w *uploadWindow) growBefore(beside int) {
	w.blocks.first = max(0, beside+1-w.grows)
}

func (w *uploadWindow) growAfter(beside, blocks int) {
	w.blocks.end = min(blocks, beside+w.grows)
}

func (u *uploadParts) readWindows() bool {
	for {
		u.joinWindows()
		unread := slices.IndexFunc(u.windows, func(window uploadWindow) bool { return !window.read })
		if unread < 0 {
			return true
		}
		if !u.readWindow(&u.windows[unread]) {
			return false
		}
	}
}

func (u *uploadParts) joinWindows() {
	joined := u.windows[:0]
	for _, window := range u.windows {
		if last := len(joined) - 1; last >= 0 && u.before(window) <= u.after(joined[last]) {
			joined[last] = uploadWindow{blocks: blockSpan{joined[last].blocks.first, max(joined[last].blocks.end, window.blocks.end)}, grows: max(joined[last].grows, window.grows)}
			continue
		}
		joined = append(joined, window)
	}
	u.windows = joined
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
	if before >= 0 {
		from = u.moved(u.stored.Layout.start(before))
	}
	if after < len(blocks) {
		to = u.moved(u.stored.Layout.start(after)) + int(u.stored.Layout.ends[after]) - u.stored.Layout.start(after) + 1
	}
	read, ok := u.readText(from, to, blockSpan{max(before, 0), min(after+1, len(blocks))})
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
	leads := before < 0 || lead <= tail && readsAsStored(read[0], blocks[before])
	trails := after == len(blocks) || lead <= tail && readsAsStored(read[tail], blocks[after])
	if leads && trails {
		window.read, window.nodes = true, read[lead:tail]
		return true
	}
	if !leads {
		window.growBefore(before)
	}
	if !trails {
		window.growAfter(after, len(blocks))
	}
	window.grows *= 2
	return true
}

func readsAsStored(read, stored *Node) bool {
	return read.EqualWithBlockIDs(withoutUntypedIDs(stored))
}

func (u *uploadParts) moved(offset int) int {
	after := sort.Search(len(u.parts), func(part int) bool { return u.parts[part].Stored.End > offset })
	if after == 0 {
		return offset
	}
	return offset + u.parts[after-1].New.End - u.parts[after-1].Stored.End
}

func (u *uploadParts) readText(from, to int, beside blockSpan) ([]*Node, bool) {
	markdown, own := u.text[from:to], FootnoteDefinitionLabels(documentPart(u.stored.Tree, beside))
	standIns := labelsBut(u.labels.named(changedPart{next: documentText{markdown: markdown}}), own)
	size, countable := standInDefinitionsSize(markdown, standIns)
	if u.left -= size; u.left < 0 || !countable {
		return nil, false
	}
	var definitions linkDefinitions
	reader, budget := writtenReader, NewWriteBudget()
	reader.definitions = &definitions
	countPartRead(size)
	read, err := parseMarkdown(reader, WithStandInDefinitions(markdown, standIns), fromStart, keepLeadingMark, from == 0, "", budget, nil)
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
