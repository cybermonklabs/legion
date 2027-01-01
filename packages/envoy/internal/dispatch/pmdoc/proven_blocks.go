package pmdoc

import "strings"

// ReadBacksOf is the WrittenReadBack of one edit of the document start, where rendered is a rendering
// of start, or nil. Where the text of that rendering is known to read back as the document,
// RefuseMisreadWrite and AgreeWithReadBack read only the blocks that the edit changed, by the rule of
// RenderedDocument.ReadChanges, and they read the whole document wherever those blocks do not read
// back as they were written. So what they answer is what they answer for an edit that knows nothing.
// Where ReadChanges would leave the edit to a read of the whole text if it ended there, they read
// the whole text at once and keep that reading for it, unless the edit has spared as much text as
// those blocks hold. So an edit reads no more text than one that knows nothing.
func ReadBacksOf(start *Node, rendered *RenderedDocument) *WrittenReadBack {
	return &WrittenReadBack{proven: &provenBlocks{start: start, rendered: rendered}}
}

type provenBlocks struct {
	start    *Node
	rendered *RenderedDocument
	blocks   []*Node
	bytes    int
	cells    int
	spared   int
	read     []partRead
}

type partRead struct {
	markdown      string
	opensDocument bool
	back          *Node
	cells         int
}

type changedRead struct {
	windows []changedWindow
	parts   []partRead
	bytes   int
	spares  int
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
		p.blocks, p.bytes, p.cells = p.start.Children, len(p.rendered.Markdown), p.rendered.Layout.reading.counts.cells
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
	if !ok {
		return false
	}
	for index, window := range read.windows {
		if readDifference(asWritten(documentPart(doc, window.next)), read.parts[index].back, skip{}) != "" {
			return false
		}
	}
	if p.cells+read.cells > maxTablePaddingCells {
		return false
	}
	p.blocks, p.bytes, p.cells = doc.Children, read.bytes, p.cells+read.cells
	p.spared += read.spares
	return true
}

func (p *provenBlocks) agree(before, out *Node, first, last int) bool {
	if !p.prove(before) {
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
		part, back := documentPart(out, window.next), read.parts[index].back
		if readDifference(asWritten(part), back, spreadAside) != "" {
			return false
		}
		spreadDifferences(part, back, first-window.next.first, last-window.next.first, func(node, read *Node) {
			settled = append(settled, settling{node, listSpread(read)})
		})
	}
	for _, list := range settled {
		setListSpread(list.node, list.spread)
	}
	p.spared += read.spares
	return true
}

func (p *provenBlocks) readWhole(doc *Node, read *WrittenReadBack) {
	if p.begin() && read.reading.Known() && len(doc.Children) > 0 && !strings.Contains(read.Markdown, "[^") && !opensAsFrontmatter(read.Markdown, doc.Children[0]) {
		p.blocks, p.bytes, p.cells = doc.Children, len(read.Markdown), read.reading.counts.cells
	}
}

func (p *provenBlocks) readChanged(doc *Node) (changedRead, bool) {
	read := changedRead{windows: changedFrom(p.blocks, doc.Children)}
	unread := 0
	for _, window := range read.windows {
		markdown, err := renderPart(doc, window.next)
		if err != nil || markdown == "" || strings.ContainsAny(markdown, "\x00\r") || window.next.first == 0 && opensAsFrontmatter(markdown, doc.Children[0]) {
			return changedRead{}, false
		}
		part := p.held(markdown, window.next.first == 0)
		if part.back == nil {
			unread += len(markdown)
		}
		read.parts = append(read.parts, part)
	}
	if unread > p.spared && laidOutOf(p.rendered).halfStandsIn(changedFrom(p.start.Children, doc.Children)) {
		return changedRead{}, false
	}
	read.bytes, read.spares = p.textOf(read)
	p.spared -= unread
	for index := range read.parts {
		part := &read.parts[index]
		if part.back == nil {
			back, counts, err := readPart(part.markdown, part.opensDocument)
			if err != nil {
				return changedRead{}, false
			}
			part.back, part.cells = back, counts.cells
		}
		read.cells += part.cells
	}
	p.read = read.parts
	return read, true
}

// textOf answers how long the text of the document is that read is of, and how much of it an edit
// that knows nothing would read here: all of it, or none where the operation leaves the text as it is.
func (p *provenBlocks) textOf(read changedRead) (bytes, spares int) {
	before := &Node{Type: p.start.Type, Attrs: p.start.Attrs, Children: p.blocks}
	rewritten, changed := false, 0
	bytes = p.bytes
	for index, window := range read.windows {
		markdown := read.parts[index].markdown
		was, err := renderPart(before, window.old)
		if changed += len(markdown); err != nil || was == "" {
			bytes = 0
		}
		bytes, rewritten = bytes+len(markdown)-len(was), rewritten || was != markdown
	}
	if bytes = max(bytes, changed); rewritten {
		spares = bytes
	}
	return bytes, spares
}

func (p *provenBlocks) held(markdown string, opensDocument bool) partRead {
	for _, part := range p.read {
		if part.opensDocument == opensDocument && part.markdown == markdown {
			return part
		}
	}
	return partRead{markdown: markdown, opensDocument: opensDocument}
}

func changedFrom(before, after []*Node) []changedWindow {
	return withNeighbours(differingBlocks(before, after), len(after), func(block int) bool {
		return writtenClass(after[block]) != blockEmptyParagraph
	})
}

func documentPart(doc *Node, blocks blockSpan) *Node {
	return &Node{Type: doc.Type, Attrs: doc.Attrs, Children: doc.Children[blocks.first:blocks.end]}
}

func renderPart(doc *Node, blocks blockSpan) (markdown string, err error) {
	defer recoverPanic(&markdown, &err, "rendering the blocks that an edit changed")
	if len(doc.Children) < 2 {
		return "", nil
	}
	r := &renderer{spanBudget: maxSpanCells}
	if blocks.first > 0 {
		r.b.WriteString("\n\n")
	}
	lead := r.b.Len()
	markers, writes := markersBefore(doc.Children, blocks.first), false
	for index := blocks.first; index < blocks.end; index++ {
		if index > blocks.first {
			r.b.WriteString("\n\n")
		}
		node := doc.Children[index]
		written := asWritten(node)
		class := markerClass(written)
		if holdsFootnoteDefinition(written) || !r.blockAtItsPlace(node, written, index, markers.next(class)) || r.spanBudget != maxSpanCells {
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

func markersBefore(blocks []*Node, index int) listMarkers {
	first := index
	for first > 0 && writtenClass(blocks[first-1]) != 0 {
		first--
	}
	var markers listMarkers
	for _, block := range blocks[first:index] {
		markers.next(writtenClass(block))
	}
	return markers
}

const sharedBlockReach = 64

func differingBlocks(before, after []*Node) []changedWindow {
	var changed []changedWindow
	var was, now listMarkers
	old, next := 0, 0
	for old < len(before) || next < len(after) {
		skippedOld, skippedNext := 1, 1
		if old < len(before) && next < len(after) && before[old] == after[next] {
			if was == now {
				old, next = old+1, next+1
				continue
			}
			if class := writtenClass(after[next]); was.next(class) == now.next(class) {
				old, next = old+1, next+1
				continue
			}
		} else {
			skippedOld, skippedNext = nextSharedBlock(before[old:], after[next:])
			was, now = markersBefore(before, old+skippedOld), markersBefore(after, next+skippedNext)
		}
		changed = appendChanged(changed, changedWindow{blockSpan{old, old + skippedOld}, blockSpan{next, next + skippedNext}})
		old, next = old+skippedOld, next+skippedNext
	}
	return changed
}

func nextSharedBlock(before, after []*Node) (skippedOld, skippedNext int) {
	for distance := 1; distance <= sharedBlockReach; distance++ {
		for old := max(0, distance-len(after)+1); old <= min(distance, len(before)-1); old++ {
			if before[old] == after[distance-old] {
				return old, distance - old
			}
		}
	}
	old, next := len(before), len(after)
	for old > 0 && next > 0 && before[old-1] == after[next-1] {
		old, next = old-1, next-1
	}
	return old, next
}
