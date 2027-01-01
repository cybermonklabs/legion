package pmdoc

import (
	"slices"
	"strings"
)

// ReadBacksOf is the WrittenReadBack of one edit of the document start, where rendered is a rendering
// of start, or nil. Where the text of that rendering is known to read back as the document,
// RefuseMisreadWrite and AgreeWithReadBack read only the blocks that the edit changed, by the rule of
// RenderedDocument.ReadChanges: the changed rows of a table, the changed children of a typed
// container, and blocks that refer to footnotes beside short definitions. They read the whole
// document wherever those blocks do not read back as they were written. So what they answer is what
// they answer for an edit that knows nothing. Where ReadChanges would leave the edit to a read of the
// whole text if it ended there, they read the whole text at once and keep that reading for it, unless
// the edit has spared as much text as those blocks hold. So an edit reads no more text than one that
// knows nothing.
func ReadBacksOf(start *Node, rendered *RenderedDocument) *WrittenReadBack {
	return &WrittenReadBack{proven: &provenBlocks{start: start, rendered: rendered}}
}

type provenBlocks struct {
	start    *Node
	rendered *RenderedDocument
	blocks   []*Node
	bytes    int
	labels   []string
	written  footnoteLabelSet
	cells    int
	spared   int
	read     []partRead
	pairs    PairReads
}

type partRead struct {
	text          string
	markdown      string
	opensDocument bool
	standIns      []string
	back          *Node
	cells         int
}

type changedRead struct {
	before, doc *Node
	windows     []changedWindow
	parts       []partRead
	bytes       int
	spares      int
	cells       int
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
		layout := p.rendered.Layout
		p.blocks, p.bytes, p.cells = p.start.Children, len(p.rendered.Markdown), layout.reading.counts.cells
		p.labels, p.written = layout.footnoteLabels(), layout.footnotes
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
		if readDifference(asWritten(documentPart(read.doc, window.next)), read.parts[index].back, skip{}) != "" {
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
		part, back := documentPart(read.doc, window.next), read.parts[index].back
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
		p.labels, p.written = nil, footnoteLabelSet{}
	}
}

func (p *provenBlocks) readChanged(doc *Node) (changedRead, bool) {
	changed := differingBlocks(p.blocks, doc.Children)
	if !keepsFootnoteLabels(p.blocks, doc.Children, changed) {
		return changedRead{}, false
	}
	read := changedRead{windows: besideWritten(changed, doc.Children)}
	read.before, read.doc = changedPartsAlone(&Node{Type: p.start.Type, Attrs: p.start.Attrs, Children: p.blocks}, doc, read.windows, &p.pairs)
	unread, refers := 0, false
	for _, window := range read.windows {
		part, ok := p.partOf(read.doc, window.next)
		if !ok {
			return changedRead{}, false
		}
		if part.back == nil {
			unread += len(part.markdown)
		}
		refers = refers || part.standIns != nil
		read.parts = append(read.parts, part)
	}
	if unread > p.spared {
		if start := laidOutOf(p.rendered); start.halfStandsIn(start.readFor(doc.Children, refers, &p.pairs)) {
			return changedRead{}, false
		}
	}
	read.bytes, read.spares = p.textOf(read)
	p.spared -= unread
	for index := range read.parts {
		part := &read.parts[index]
		if part.back == nil {
			back, counts, err := readPart(part.markdown, part.opensDocument, part.standIns)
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
	rewritten, changed := false, 0
	bytes = p.bytes
	for index, window := range read.windows {
		text := read.parts[index].text
		was, err := renderPart(read.before, window.old, p.written)
		if changed += len(text); err != nil || was == "" {
			bytes = 0
		}
		bytes, rewritten = bytes+len(text)-len(was), rewritten || was != text
	}
	if bytes = max(bytes, changed); rewritten {
		spares = bytes
	}
	return bytes, spares
}

func (p *provenBlocks) partOf(doc *Node, blocks blockSpan) (partRead, bool) {
	markdown, err := renderPart(doc, blocks, p.written)
	if err != nil || markdown == "" || strings.ContainsAny(markdown, "\x00\r") || blocks.first == 0 && opensAsFrontmatter(markdown, doc.Children[0]) {
		return partRead{}, false
	}
	part := partRead{text: markdown, markdown: markdown, opensDocument: blocks.first == 0}
	if strings.Contains(markdown, "[^") {
		part.standIns = labelsBut(p.labels, FootnoteDefinitionLabels(documentPart(doc, blocks)))
		part.markdown = WithStandInDefinitions(markdown, part.standIns)
	}
	for _, read := range p.read {
		if read.opensDocument == part.opensDocument && read.markdown == part.markdown && slices.Equal(read.standIns, part.standIns) {
			return read, true
		}
	}
	return part, true
}

func changedPartsAlone(before, after *Node, windows []changedWindow, kept *PairReads) (was, now *Node) {
	was, now = before, after
	for _, window := range windows {
		for _, parted := range partedBlocks(window, before.Children, after.Children, kept) {
			old, next := before.Children[parted.was], after.Children[parted.now]
			small := blockOfParts(next, parted.next)
			if !kept.sharesFence(old, next, small) {
				continue
			}
			if now == after {
				was = &Node{Type: before.Type, Attrs: before.Attrs, Children: slices.Clone(before.Children)}
				now = &Node{Type: after.Type, Attrs: after.Attrs, Children: slices.Clone(after.Children)}
			}
			was.Children[parted.was], now.Children[parted.now] = blockOfParts(old, parted.old), small
		}
	}
	return was, now
}

func keepsFootnoteLabels(before, after []*Node, changed []changedWindow) bool {
	var was, now []string
	defines := func(labels *[]string) func(*Node) {
		return func(node *Node) {
			if label, ok := definitionLabel(node); ok {
				*labels = append(*labels, label)
			}
		}
	}
	for _, stretch := range changed {
		eachChangedNode(before[stretch.old.first:stretch.old.end], after[stretch.next.first:stretch.next.end], defines(&was), defines(&now))
	}
	return sameLabels(was, now)
}

func changedFrom(before, after []*Node) []changedWindow {
	return besideWritten(differingBlocks(before, after), after)
}

func besideWritten(changed []changedWindow, after []*Node) []changedWindow {
	return withNeighbours(changed, len(after), func(block int) bool {
		return writtenClass(after[block]) != blockEmptyParagraph
	})
}

func documentPart(doc *Node, blocks blockSpan) *Node {
	return &Node{Type: doc.Type, Attrs: doc.Attrs, Children: doc.Children[blocks.first:blocks.end]}
}

func renderPart(doc *Node, blocks blockSpan, labels footnoteLabelSet) (markdown string, err error) {
	defer recoverPanic(&markdown, &err, "rendering the blocks that an edit changed")
	if len(doc.Children) < 2 {
		return "", nil
	}
	r := &renderer{footnoteLabels: labels, spanBudget: maxSpanCells}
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
