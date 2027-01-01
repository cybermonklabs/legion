package pmdoc

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ReadBacksOf is the WrittenReadBack of one edit of the document start, where rendered is a rendering
// of start, or nil. Where the text of that rendering is known to read back as the document,
// RefuseMisreadWrite and AgreeWithReadBack read only the blocks of their own document that changed
// since the last one of the edit that is known to read back: the changed rows of a table, the changed
// children of a typed container, and blocks that refer to footnotes beside short definitions.
// RenderedDocument.ReadChanges takes what they have read. They read the whole document where those
// blocks do not read back as they were written or cannot decide, and where they hold half of start's
// text or more. Once a whole text does not read back as its document, they read whole texts alone. So
// they answer what they answer for an edit that knows nothing.
func ReadBacksOf(start *Node, rendered *RenderedDocument) *WrittenReadBack {
	return &WrittenReadBack{proven: &provenBlocks{start: start, rendered: rendered}}
}

type provenBlocks struct {
	start    *Node
	rendered *RenderedDocument
	blocks   []*Node
	cells    int
	read     map[partText]partRead
	held     int
}

type partText struct {
	markdown, standIns string
	opensDocument      bool
}

type partRead struct {
	back   *Node
	counts textCounts
}

type changedRead struct {
	doc     *Node
	windows []changedWindow
	parts   []partRead
	cells   int
}

func (p *provenBlocks) begin() bool {
	if p == nil || p.rendered == nil {
		return false
	}
	if p.blocks == nil {
		if !p.rendered.readsBlockByBlock() || p.rendered.Tree != p.start && !p.rendered.Tree.EqualWithBlockIDs(p.start) {
			p.rendered = nil
			return false
		}
		p.blocks, p.cells = p.start.Children, p.rendered.Layout.reading.counts.cells
	}
	return p.rendered.Layout.reading.schema == ServedSchema()
}

func (d *RenderedDocument) readsBlockByBlock() bool {
	return d != nil && d.Layout != nil && d.Layout.reading.Known() && d.Layout.incremental && len(d.Layout.charges) == 0 &&
		!laidOutOf(d).readsAcrossBlocks()
}

func (p *provenBlocks) prove(doc *Node) bool {
	if !p.begin() {
		return false
	}
	read, ok := p.readChanged(doc)
	if !ok || p.cells+read.cells > maxTablePaddingCells {
		return false
	}
	for index, window := range read.windows {
		if readDifference(asWritten(documentPart(read.doc, window.next)), read.parts[index].back, skip{}) != "" {
			return false
		}
	}
	p.blocks, p.cells = doc.Children, p.cells+read.cells
	return true
}

func (p *provenBlocks) agree(out *Node, first, last int, stood func(*Node) bool) bool {
	if !p.begin() || pairsByASearch(out.Children) {
		return false
	}
	type settling struct {
		node   *Node
		spread Attr[bool]
	}
	read, ok := p.readChanged(out)
	if !ok {
		return false
	}
	var settled []settling
	for index, window := range read.windows {
		part, back := documentPart(read.doc, window.next), read.parts[index].back
		if readDifference(asWritten(part), back, spreadAside) != "" {
			return false
		}
		spreadDifferences(part, back, first-window.next.first, last-window.next.first, func(node, read *Node) {
			settled = append(settled, settling{node, listSpread(read)})
		})
	}
	if slices.ContainsFunc(settled, func(list settling) bool { return stood(list.node) }) {
		return false
	}
	for _, list := range settled {
		setListSpread(list.node, list.spread)
	}
	return true
}

func pairsByASearch(blocks []*Node) bool {
	return slices.ContainsFunc(blocks, func(block *Node) bool {
		_, typed := typedBlock(block.Type)
		return isWrittenAsNothing(block) || typed && slices.ContainsFunc(block.Children, isWrittenAsNothing)
	})
}

func isWrittenAsNothing(block *Node) bool {
	last := len(block.Children) - 1
	if block.Type != "paragraph" || last < 0 {
		return false
	}
	end := block.Children[last]
	return (end.Type == "hardbreak" || end.Type == "text" && end.Text == "") && writtenClass(block) == blockEmptyParagraph
}

func (p *provenBlocks) readWhole(doc *Node, read *WrittenReadBack, same bool) {
	switch {
	case !p.begin():
	case !same:
		p.rendered = nil
	case read.reading.Known() && len(doc.Children) > 0 && !strings.Contains(read.Markdown, "[^") && !opensAsFrontmatter(read.Markdown, doc.Children[0]):
		p.blocks, p.cells = doc.Children, read.reading.counts.cells
	}
}

func (p *provenBlocks) readChanged(doc *Node) (changedRead, bool) {
	start := laidOutOf(p.rendered)
	sinceStart, ok := changedFrom(p.start.Children, doc.Children)
	if !ok || !keepsFootnoteLabels(p.start.Children, doc.Children, sinceStart) {
		return changedRead{}, false
	}
	parts := start.changedParts(sinceStart, doc)
	if start.halfStandsIn(parts) {
		return changedRead{}, false
	}
	windows, ok := changedFrom(p.blocks, doc.Children)
	if !ok {
		return changedRead{}, false
	}
	read := changedRead{doc: changedPartsAlone(p.blocks, doc, windows), windows: windows}
	sources := make([]documentText, len(read.windows))
	markers := markersOf{blocks: doc.Children}
	for index, window := range read.windows {
		if sources[index], ok = p.textOf(read.doc, window.next, markers.before(window.next.first)); !ok {
			return changedRead{}, false
		}
	}
	if start.halfStandsIn(partsAsWritten(parts, sinceStart, sources, windows)) {
		return changedRead{}, false
	}
	for index, source := range sources {
		if strings.Contains(source.markdown, "[^") {
			source = source.beside(labelsBut(start.layout.footnoteLabels(), FootnoteDefinitionLabels(source.doc)))
			sources[index] = source
		}
		part, err := p.part(source)
		if err != nil {
			return changedRead{}, false
		}
		read.parts, read.cells = append(read.parts, part), read.cells+part.counts.cells
	}
	if p.held > len(p.rendered.Markdown) {
		p.read, p.held = nil, 0
		for index, source := range sources {
			p.keep(source.key(), read.parts[index])
		}
	}
	return read, true
}

func (p *provenBlocks) textOf(doc *Node, blocks blockSpan, markers listMarkers) (documentText, bool) {
	markdown, err := renderPart(doc, blocks, markers, p.rendered.Layout.footnotes)
	if err != nil || markdown == "" || strings.ContainsAny(markdown, "\x00\r") || blocks.first == 0 && opensAsFrontmatter(markdown, doc.Children[0]) {
		return documentText{}, false
	}
	return documentText{doc: documentPart(doc, blocks), markdown: markdown, opens: blocks.first == 0}, true
}

func partsAsWritten(parts []changedPart, sinceStart []changedWindow, sources []documentText, windows []changedWindow) []changedPart {
	at := 0
	for index, source := range sources {
		if !strings.Contains(source.markdown, "[^") {
			continue
		}
		written := windows[index].next
		for at < len(sinceStart) && sinceStart[at].next.end < written.end {
			at++
		}
		if at < len(sinceStart) && sinceStart[at].next.first <= written.first && parts[at].next.markdown == "" {
			parts[at].next.markdown = source.markdown
		} else {
			parts = append(parts, changedPart{old: documentText{doc: source.doc}, next: source})
		}
	}
	return parts
}

func (p *provenBlocks) part(source documentText) (partRead, error) {
	if p == nil {
		return source.read()
	}
	key := source.key()
	if part, held := p.read[key]; held {
		return part, nil
	}
	part, err := source.read()
	if err == nil {
		p.keep(key, part)
	}
	return part, err
}

func (p *provenBlocks) keep(source partText, part partRead) {
	if p.read == nil {
		p.read = make(map[partText]partRead)
	}
	p.read[source] = part
	p.held += len(source.markdown)
}

func (d documentText) key() partText {
	return partText{markdown: d.markdown, standIns: strings.Join(d.standIns, "\x00"), opensDocument: d.opens}
}

func changedPartsAlone(before []*Node, after *Node, windows []changedWindow) *Node {
	alone := after
	for _, window := range windows {
		for _, parted := range partedAlone(window, before, after.Children) {
			if alone == after {
				alone = &Node{Type: after.Type, Attrs: after.Attrs, Children: slices.Clone(after.Children)}
			}
			alone.Children[parted.now] = parted.alone
		}
	}
	return alone
}

func keepsFootnoteLabels(before, after []*Node, changed []changedWindow) bool {
	var was, now []string
	for _, stretch := range changed {
		was = append(was, FootnoteDefinitionLabels(&Node{Children: before[stretch.old.first:stretch.old.end]})...)
		now = append(now, FootnoteDefinitionLabels(&Node{Children: after[stretch.next.first:stretch.next.end]})...)
	}
	return sameLabels(was, now)
}

func changedFrom(before, after []*Node) ([]changedWindow, bool) {
	were, are := markersOf{blocks: before}, markersOf{blocks: after}
	changed, ok := changedSpans(blockRuns(before, after), len(before), len(after), func(was, now blockSpan) bool {
		if (was.first == 0) != (now.first == 0) && isWrittenOtherwiseFirst(after[now.first]) {
			return false
		}
		old, next := were.before(was.first), are.before(now.first)
		for index := now.first; index < now.end && old != next; index++ {
			if class := writtenClass(after[index]); old.next(class) != next.next(class) {
				return false
			}
		}
		return true
	})
	return withNeighbours(changed, len(after), func(block int) bool {
		return writtenClass(after[block]) != blockEmptyParagraph
	}), ok
}

func documentPart(doc *Node, blocks blockSpan) *Node {
	return &Node{Type: doc.Type, Attrs: doc.Attrs, Children: doc.Children[blocks.first:blocks.end]}
}

func renderPart(doc *Node, blocks blockSpan, markers listMarkers, labels footnoteLabelSet) (markdown string, err error) {
	defer recoverPanic(&markdown, &err, "rendering the blocks that an edit changed")
	if len(doc.Children) < 2 {
		return "", nil
	}
	r := &renderer{footnoteLabels: labels, spanBudget: maxSpanCells}
	if blocks.first > 0 {
		r.b.WriteString("\n\n")
	}
	lead := r.b.Len()
	writes := false
	for index := blocks.first; index < blocks.end; index++ {
		if index > blocks.first {
			r.b.WriteString("\n\n")
		}
		node := doc.Children[index]
		written := asWritten(node)
		class := markerClass(written)
		if !r.blockAtItsPlace(node, written, index, markers.next(class)) || r.spanBudget != maxSpanCells {
			return "", nil
		}
		writes = writes || class != blockEmptyParagraph
	}
	if !writes {
		return "", nil
	}
	r.b.WriteByte('\n')
	return r.b.String()[lead:], nil
}

func writtenClass(block *Node) blockFlags {
	if block.Type == "paragraph" {
		block = asWritten(block)
	}
	return markerClass(block)
}

type markersOf struct {
	blocks  []*Node
	at      int
	markers listMarkers
}

func (m *markersOf) before(index int) listMarkers {
	first := index
	for first > m.at && writtenClass(m.blocks[first-1]) != 0 {
		first--
	}
	if first > m.at {
		m.markers = listMarkers{}
	}
	for _, block := range m.blocks[first:index] {
		m.markers.next(writtenClass(block))
	}
	m.at = index
	return m.markers
}

func isWrittenOtherwiseFirst(block *Node) bool {
	return block.Type == "hr" || strings.HasPrefix(TextContent(block), text.ByteOrderMark)
}
