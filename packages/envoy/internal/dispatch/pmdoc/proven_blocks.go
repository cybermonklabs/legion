package pmdoc

import (
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ReadBacksOf is the WrittenReadBack of one edit of d, where rendered is a rendering of d, or nil.
// Where the text of that rendering is known to read back as the document, RefuseMisreadWrite and
// AgreeWithReadBack read only the blocks of their own document that changed since the last one of the
// edit that is known to read back: the changed rows of a table, the changed children of a typed
// container, and blocks that refer to footnotes beside short definitions.
// RenderedDocument.ReadChanges takes what they have read. They read the whole document where those
// blocks do not read back as they were written or cannot decide, and where they hold half of d's text
// or more. Where nothing says that the text of rendered reads back, the first whole text of the edit
// that does takes the place of d. Once a whole text does not read back as its document, they read
// whole texts alone. So they answer what they answer for an edit that knows nothing.
func (d ValidDocument) ReadBacksOf(rendered *RenderedDocument) *WrittenReadBack {
	return &WrittenReadBack{proven: &provenBlocks{start: d.doc, rendered: rendered, reads: d.NodeReads()}}
}

type provenBlocks struct {
	start    *Node
	rendered *RenderedDocument
	next     *RenderedDocument
	alone    bool
	blocks   []*Node
	cells    int
	read     map[partText]partRead
	held     int
	marks    footnoteMarks
	reads    *NodeReads
	from     laidOut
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
	places []changedPlace
	blocks []*Node
	parts  []partRead
	cells  int
}

func (p *provenBlocks) begin() bool {
	if p == nil {
		return false
	}
	if p.rendered == nil {
		p.startFromNext()
	}
	if p.rendered == nil {
		return false
	}
	if p.blocks == nil {
		if !p.rendered.readsBlockByBlock() || p.rendered.Tree != p.start && !p.rendered.Tree.EqualWithBlockIDs(p.start) {
			p.rendered = nil
			return false
		}
		p.blocks, p.cells = p.start.Children, p.rendered.Layout.reading.counts.cells
		p.marks.labels = p.rendered.Layout.footnoteLabels()
		p.from = laidOutOf(p.rendered)
		p.from.tree = p.start
	}
	return p.rendered.Layout.reading.schema == ServedSchema()
}

func (p *provenBlocks) startFromNext() {
	next := p.next
	p.next = nil
	if next == nil {
		return
	}
	r, err := renderDocument(next.Tree, maxSpanCells, false, true)
	if err == nil && r.b.String() == next.Markdown {
		next.Offsets, next.Layout = r.blockOffsets, r.layout.WithReading(next.Layout.Reading())
	}
	if p.alone = !next.readsBlockByBlock(); !p.alone {
		p.start, p.rendered = next.Tree, next
	}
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
	for index, blocks := range read.blocks {
		if !readsAlike(asWritten(blocks), read.parts[index].back, skip{}) {
			return false
		}
	}
	p.blocks, p.cells = doc.Children, p.cells+read.cells
	return true
}

func (p *provenBlocks) agree(out *Node, first, last int, stood func(*Node) bool) (settled *Node, ok bool) {
	if !p.begin() || pairsByASearch(out.Children) {
		return nil, false
	}
	read, ok := p.readChanged(out)
	if !ok {
		return nil, false
	}
	spreads := map[*Node]Attr[bool]{}
	for index, place := range read.places {
		blocks, back := read.blocks[index], read.parts[index].back
		if !readsAlike(asWritten(blocks), back, spreadAside) {
			return nil, false
		}
		spreadDifferences(blocks, back, first-place.next.first, last-place.next.first, func(node, read *Node) {
			ok = ok && !stood(node)
			spreads[node] = listSpread(read)
		})
	}
	if !ok {
		return nil, false
	}
	return p.reads.withListSpreads(out, spreads), true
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
	case p == nil || p.alone:
	case !same:
		p.alone, p.rendered = true, nil
	case !p.begin():
		if read.reading.Known() {
			p.next = &RenderedDocument{Tree: doc, Markdown: read.Markdown, Layout: &Layout{reading: read.reading}, Schema: read.schema}
		}
	case read.reading.Known() && len(doc.Children) > 0 && !strings.Contains(read.Markdown, "[^") && !opensAsFrontmatter(read.Markdown, doc.Children[0]):
		p.blocks, p.cells = doc.Children, read.reading.counts.cells
	}
}

func (p *provenBlocks) readChanged(doc *Node) (changedRead, bool) {
	if len(doc.Children) < 2 {
		return changedRead{}, false
	}
	places, ok := p.from.placesChangedTo(doc.Children, blockRuns(p.start.Children, doc.Children), p.reads)
	if !ok {
		return changedRead{}, false
	}
	old := make(map[blockSpan]thinSpan, len(places))
	for _, place := range places {
		old[place.next] = place.oldSpan()
	}
	free, fits := p.from.leftBelowHalf(maps.Values(old))
	if !fits {
		return changedRead{}, false
	}
	if !slices.Equal(p.blocks, p.start.Children) {
		if places, ok = changedPlaces(p.blocks, doc.Children, blockRuns(p.blocks, doc.Children), p.reads); !ok {
			return changedRead{}, false
		}
	}
	read := changedRead{places: places, blocks: make([]*Node, len(places))}
	written := make([]changedPart, len(places))
	markers := markersOf{blocks: doc.Children}
	for index, place := range places {
		read.blocks[index] = place.blocksRead(doc)
		next, ok := p.textOf(read.blocks[index], place.next.first, markers.before(place.next.first))
		if !ok {
			return changedRead{}, false
		}
		written[index].next = next
		if span, whole := old[place.next]; whole && len(p.marks.labels) > 0 {
			written[index].old = p.from.part(span)
		}
	}
	sources, fits := p.marks.beside(written, free)
	if !fits {
		return changedRead{}, false
	}
	if read.parts, ok = p.partsOf(sources); !ok {
		return changedRead{}, false
	}
	for _, part := range read.parts {
		read.cells += part.counts.cells
	}
	return read, true
}

func (p *provenBlocks) partsOf(sources []documentText) (parts []partRead, ok bool) {
	for _, source := range sources {
		part, err := p.part(source)
		if err != nil {
			break
		}
		parts = append(parts, part)
	}
	if p.held > len(p.rendered.Markdown) {
		p.read, p.held = nil, 0
		for index, part := range parts {
			p.keep(sources[index].key(), part)
		}
	}
	return parts, len(parts) == len(sources)
}

func (p *provenBlocks) textOf(blocks *Node, first int, markers listMarkers) (documentText, bool) {
	markdown, err := renderPart(blocks, first, markers, p.rendered.Layout.footnotes)
	if err != nil || markdown == "" || strings.ContainsAny(markdown, "\x00\r") || first == 0 && opensAsFrontmatter(markdown, blocks.Children[0]) {
		return documentText{}, false
	}
	return documentText{doc: blocks, markdown: markdown, opens: first == 0}, true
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

func documentPart(doc *Node, blocks blockSpan) *Node {
	return &Node{Type: doc.Type, Attrs: doc.Attrs, Children: doc.Children[blocks.first:blocks.end]}
}

func renderPart(blocks *Node, first int, markers listMarkers, labels footnoteLabelSet) (markdown string, err error) {
	defer recoverPanic(&markdown, &err, "rendering the blocks that an edit changed")
	r := &renderer{footnoteLabels: labels, spanBudget: maxSpanCells}
	if first > 0 {
		r.b.WriteString("\n\n")
	}
	lead := r.b.Len()
	for index, node := range blocks.Children {
		if index > 0 {
			r.b.WriteString("\n\n")
		}
		written := asWritten(node)
		if !r.blockAtItsPlace(node, written, first+index, markers.next(markerClass(written))) || r.spanBudget != maxSpanCells {
			return "", nil
		}
	}
	r.b.WriteByte('\n')
	return r.b.String()[lead:], nil
}

func writtenClass(block *Node) blockFlags {
	if block.Type == "paragraph" && !slices.ContainsFunc(block.Children, showsText) {
		block = asWritten(block)
	}
	return markerClass(block)
}

func showsText(node *Node) bool {
	return strings.ContainsFunc(node.Text, func(char rune) bool { return !unicode.IsSpace(char) })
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
