package pmdoc

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ReadBacksOf is the WrittenReadBack of one edit of the document start, where rendered is a rendering
// of start, or nil. Where the text of that rendering is known to read back as the document,
// RefuseMisreadWrite and AgreeWithReadBack read only the blocks of their own document that changed
// since the last one of the edit that is known to read back, by the rule of
// RenderedDocument.ReadChanges, which takes what they have read: the changed rows of a table, the
// changed children of a typed container, and blocks that refer to footnotes beside short definitions. They read the whole document where those blocks do not read back as they were
// written, and where ReadChanges would leave the edit to a read of the whole text if it ended there.
// So they answer what they answer for an edit that knows nothing.
func ReadBacksOf(start *Node, rendered *RenderedDocument) *WrittenReadBack {
	return &WrittenReadBack{proven: &provenBlocks{start: start, rendered: rendered}}
}

type provenBlocks struct {
	start    *Node
	rendered *RenderedDocument
	blocks   []*Node
	cells    int
	read     []partRead
	pairs    PairReads
}

type partRead struct {
	text   documentText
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

// agree leaves a document to a read of the whole text where a paragraph with children has nothing in
// the text, as one of line breaks alone: that read then pairs the blocks by a search, not by their place.
func (p *provenBlocks) agree(before, out *Node, first, last int) bool {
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
	if slices.ContainsFunc(settled, func(list settling) bool { return holdsUnchanged(before, list.node) }) {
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

func holdsUnchanged(doc, node *Node) bool {
	found := false
	Walk(doc, func(held *Node) bool {
		found = held.ID() != "" && held.ID() == node.ID() && held.Equal(node)
		return !found
	})
	return found
}

func (p *provenBlocks) readWhole(doc *Node, read *WrittenReadBack) {
	if p.begin() && read.reading.Known() && len(doc.Children) > 0 && !strings.Contains(read.Markdown, "[^") && !opensAsFrontmatter(read.Markdown, doc.Children[0]) {
		p.blocks, p.cells = doc.Children, read.reading.counts.cells
	}
}

func (p *provenBlocks) readChanged(doc *Node) (changedRead, bool) {
	start := laidOutOf(p.rendered)
	sinceStart, ok := changedFrom(p.start.Children, doc.Children)
	if !ok || !keepsFootnoteLabels(p.start.Children, doc.Children, sinceStart) || start.halfStandsIn(start.changedParts(sinceStart, doc.Children, &p.pairs)) {
		return changedRead{}, false
	}
	windows, ok := changedFrom(p.blocks, doc.Children)
	if !ok {
		return changedRead{}, false
	}
	read := changedRead{doc: changedPartsAlone(p.blocks, doc, windows, &p.pairs), windows: windows}
	texts := make([]documentText, len(read.windows))
	for index, window := range read.windows {
		if texts[index], ok = p.textOf(read.doc, window.next); !ok {
			return changedRead{}, false
		}
	}
	for _, text := range texts {
		part, err := p.part(text)
		if err != nil {
			return changedRead{}, false
		}
		read.parts, read.cells = append(read.parts, part), read.cells+part.counts.cells
	}
	p.read = read.parts
	return read, true
}

func (p *provenBlocks) textOf(doc *Node, blocks blockSpan) (documentText, bool) {
	layout := p.rendered.Layout
	markdown, err := renderPart(doc, blocks, layout.footnotes)
	if err != nil || markdown == "" || strings.ContainsAny(markdown, "\x00\r") || blocks.first == 0 && opensAsFrontmatter(markdown, doc.Children[0]) {
		return documentText{}, false
	}
	part := documentText{doc: documentPart(doc, blocks), markdown: markdown, opens: blocks.first == 0}
	if strings.Contains(markdown, "[^") {
		part = part.beside(labelsBut(layout.footnoteLabels(), FootnoteDefinitionLabels(part.doc)))
	}
	return part, true
}

func (p *provenBlocks) part(text documentText) (partRead, error) {
	if p != nil {
		for _, part := range p.read {
			if part.text.opens == text.opens && part.text.markdown == text.markdown && slices.Equal(part.text.standIns, text.standIns) {
				return part, nil
			}
		}
	}
	return text.read()
}

func changedPartsAlone(before []*Node, after *Node, windows []changedWindow, kept *PairReads) *Node {
	alone := after
	for _, window := range windows {
		for _, parted := range partedBlocks(window, before, after.Children, kept) {
			next := after.Children[parted.now]
			small := blockOfParts(next, parted.next)
			if !kept.sharesFence(before[parted.was], next, small) {
				continue
			}
			if alone == after {
				alone = &Node{Type: after.Type, Attrs: after.Attrs, Children: slices.Clone(after.Children)}
			}
			alone.Children[parted.now] = small
		}
	}
	return alone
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

func changedFrom(before, after []*Node) ([]changedWindow, bool) {
	changed, ok := differingBlocks(before, after)
	return withNeighbours(changed, len(after), func(block int) bool {
		return writtenClass(after[block]) != blockEmptyParagraph
	}), ok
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

func differingBlocks(before, after []*Node) (changed []changedWindow, ok bool) {
	var was, now listMarkers
	old, next := 0, 0
	for old < len(before) || next < len(after) {
		if old < len(before) && next < len(after) && isSameBlock(before[old], after[next]) {
			if (old == 0) != (next == 0) && isWrittenOtherwiseFirst(after[next]) {
				return nil, false
			}
			if was != now {
				if class := writtenClass(after[next]); was.next(class) != now.next(class) {
					return nil, false
				}
			}
			old, next = old+1, next+1
			continue
		}
		skippedOld, skippedNext := nextSharedBlock(before[old:], after[next:])
		was, now = markersBefore(before, old+skippedOld), markersBefore(after, next+skippedNext)
		changed = append(changed, changedWindow{blockSpan{old, old + skippedOld}, blockSpan{next, next + skippedNext}})
		old, next = old+skippedOld, next+skippedNext
	}
	return changed, true
}

func isSameBlock(before, after *Node) bool {
	return before == after || before.ID() != "" && before.ID() == after.ID() && before.EqualWithBlockIDs(after)
}

func isWrittenOtherwiseFirst(block *Node) bool {
	return block.Type == "hr" || strings.HasPrefix(TextContent(block), text.ByteOrderMark)
}

func nextSharedBlock(before, after []*Node) (skippedOld, skippedNext int) {
	for distance := 1; distance <= sharedBlockReach; distance++ {
		for old := max(0, distance-len(after)+1); old <= min(distance, len(before)-1); old++ {
			if isSameBlock(before[old], after[distance-old]) {
				return old, distance - old
			}
		}
	}
	old, next := len(before), len(after)
	for old > 0 && next > 0 && isSameBlock(before[old-1], after[next-1]) {
		old, next = old-1, next-1
	}
	return old, next
}
