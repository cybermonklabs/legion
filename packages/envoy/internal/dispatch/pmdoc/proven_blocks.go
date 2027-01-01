package pmdoc

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ReadBacksOf is the WrittenReadBack of one edit of the document start, where rendered is a rendering
// of start, or nil. Where the text of that rendering is known to read back as the document,
// RefuseMisreadWrite and AgreeWithReadBack read only the blocks of their own document that changed
// since the last one of the edit that is known to read back, and RenderedDocument.ReadChanges takes
// what they have read. They read the whole document where those blocks do not read back as they were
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
}

type partRead struct {
	markdown      string
	opensDocument bool
	back          *Node
	counts        textCounts
}

type changedRead struct {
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
		if readDifference(asWritten(documentPart(doc, window.next)), read.parts[index].back, skip{}) != "" {
			return false
		}
	}
	p.blocks, p.cells = doc.Children, p.cells+read.cells
	return true
}

// agree leaves a document to a read of the whole text where a paragraph with children has nothing in
// the text, as one of line breaks alone: that read then pairs the blocks by a search, not by their place.
func (p *provenBlocks) agree(before, out *Node, first, last int) bool {
	if !p.begin() || slices.ContainsFunc(out.Children, isWrittenAsNothing) {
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
	if slices.ContainsFunc(settled, func(list settling) bool { return holdsUnchanged(before, list.node) }) {
		return false
	}
	for _, list := range settled {
		setListSpread(list.node, list.spread)
	}
	return true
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
	sinceStart, ok := changedFrom(p.start.Children, doc.Children)
	if !ok || laidOutOf(p.rendered).halfStandsIn(sinceStart) {
		return changedRead{}, false
	}
	windows, ok := changedFrom(p.blocks, doc.Children)
	if !ok {
		return changedRead{}, false
	}
	texts := make([]string, len(windows))
	for index, window := range windows {
		markdown, err := renderPart(doc, window.next)
		if err != nil || markdown == "" || strings.ContainsAny(markdown, "\x00\r") || window.next.first == 0 && opensAsFrontmatter(markdown, doc.Children[0]) {
			return changedRead{}, false
		}
		texts[index] = markdown
	}
	read := changedRead{windows: windows}
	for index, window := range windows {
		part, err := p.part(texts[index], window.next.first == 0)
		if err != nil {
			return changedRead{}, false
		}
		read.parts, read.cells = append(read.parts, part), read.cells+part.counts.cells
	}
	p.read = read.parts
	return read, true
}

func (p *provenBlocks) part(markdown string, opensDocument bool) (partRead, error) {
	if p != nil {
		for _, part := range p.read {
			if part.opensDocument == opensDocument && part.markdown == markdown {
				return part, nil
			}
		}
	}
	back, counts, err := readPart(markdown, opensDocument)
	return partRead{markdown: markdown, opensDocument: opensDocument, back: back, counts: counts}, err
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
