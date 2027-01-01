package pmdoc

import (
	"slices"
	"strings"
)

// ReadBacksOf is the WrittenReadBack of one edit of the document start, which rendered answers the
// rendering of. Where the text of that rendering is known to read back as the document,
// RefuseMisreadWrite and AgreeWithReadBack read only the blocks that the edit changed, each with
// the next written block on both sides. Of a table they read its header and its changed rows, and
// of a typed container its first, its last and its changed children. Blocks that refer to
// footnotes are read beside a short definition of each label that the document defines elsewhere,
// and an edit that adds or removes a label reads the whole document. They read the whole document
// wherever those blocks do not read back as they were written, so what they answer is what they
// answer for an edit that knows nothing. Where what they would read makes half of a document or
// more, a later check of the edit reads the whole text in any case, so the document is read whole
// at once and that reading is kept for it. rendered is called once at most, and answers nil where
// there is no rendering.
func ReadBacksOf(start *Node, rendered func() *RenderedDocument) *WrittenReadBack {
	return &WrittenReadBack{proven: &provenBlocks{start: start, rendered: rendered}}
}

type provenBlocks struct {
	start    *Node
	rendered func() *RenderedDocument
	schema   Schema
	blocks   []*Node
	labels   []string
	written  footnoteLabelSet
	cells    int
	most     int
	known    bool
	pairs    PairReads
}

func (p *provenBlocks) begin() bool {
	if p == nil {
		return false
	}
	if p.rendered != nil {
		rendered := p.rendered()
		p.rendered = nil
		if rendered.readsBlockByBlock() && (rendered.Tree == p.start || rendered.Tree.EqualWithBlockIDs(p.start)) {
			reading := rendered.Layout.reading
			p.known, p.schema, p.blocks, p.cells = true, reading.schema, p.start.Children, reading.counts.cells
			p.labels, p.written = rendered.Layout.footnoteLabels(), rendered.Layout.footnotes
			p.most = len(rendered.Markdown) / 2
		}
	}
	return p.known && p.schema == ServedSchema()
}

func (d *RenderedDocument) readsBlockByBlock() bool {
	return d != nil && d.Layout != nil && d.Layout.reading.Known() && d.Layout.incremental && len(d.Layout.charges) == 0 &&
		!laidOutOf(d).readsAcrossBlocks()
}

func (p *provenBlocks) prove(doc *Node) bool {
	if !p.begin() {
		return false
	}
	read, windows, few := p.windowsOf(doc)
	if !few {
		return false
	}
	cells := p.cells
	for _, window := range windows {
		back, padding, ok := p.readBackPart(read, window)
		if !ok || readDifference(asWritten(documentPart(read, window)), back, skip{}) != "" {
			return false
		}
		cells += padding
	}
	if cells > maxTablePaddingCells {
		return false
	}
	p.blocks, p.cells = doc.Children, cells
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
	read, windows, few := p.windowsOf(out)
	if !few {
		return false
	}
	var settled []settling
	for _, window := range windows {
		part := documentPart(read, window)
		back, _, ok := p.readBackPart(read, window)
		if !ok || readDifference(asWritten(part), back, spreadAside) != "" {
			return false
		}
		spreadDifferences(part, back, first-window.first, last-window.first, func(node, read *Node) {
			settled = append(settled, settling{node, listSpread(read)})
		})
	}
	for _, list := range settled {
		setListSpread(list.node, list.spread)
	}
	return true
}

func (p *provenBlocks) windowsOf(doc *Node) (read *Node, windows []blockSpan, few bool) {
	const markup = 3
	changed := changedStretches(p.blocks, doc.Children)
	if !keepsFootnoteLabels(p.blocks, doc.Children, changed) {
		return nil, nil, false
	}
	windows = readingWindows(changed, doc.Children)
	read = withChangedPartsAlone(p.blocks, doc, windows, &p.pairs)
	left := p.most
	for _, window := range windows {
		for _, block := range read.Children[window.first:window.end] {
			Walk(block, func(node *Node) bool {
				left -= len(node.Text) + markup
				return left > 0
			})
			if left <= 0 {
				return nil, nil, false
			}
		}
	}
	return read, windows, true
}

func withChangedPartsAlone(before []*Node, doc *Node, windows []blockSpan, kept *PairReads) *Node {
	read := doc
	var was map[string]*Node
	for _, window := range windows {
		for index := window.first; index < window.end; index++ {
			block := doc.Children[index]
			if !readsInParts(block) {
				continue
			}
			if was == nil {
				was = blocksNamedOnce(&Node{Children: before}, readsInParts)
			}
			small, ok := kept.changedPartsOf(was[block.ID()], block)
			if !ok {
				continue
			}
			if read == doc {
				read = &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
			}
			read.Children[index] = small
		}
	}
	return read
}

func readsInParts(block *Node) bool {
	_, typed := typedBlock(block.Type)
	return typed || block.Type == "table"
}

func (kept *PairReads) changedPartsOf(before, after *Node) (*Node, bool) {
	if after.Type != "table" {
		return kept.containerOfChangedChildren(before, after)
	}
	was, now, ok := unchangedRows(before, after, kept)
	if !ok {
		return nil, false
	}
	return tableOfRows(after, rowsToRead(now, was)), true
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

func documentPart(doc *Node, blocks blockSpan) *Node {
	return &Node{Type: doc.Type, Attrs: doc.Attrs, Children: doc.Children[blocks.first:blocks.end]}
}

func (p *provenBlocks) readBackPart(doc *Node, blocks blockSpan) (back *Node, padding int, ok bool) {
	markdown, err := renderPart(doc, blocks, p.written)
	if err != nil || markdown == "" || strings.ContainsAny(markdown, "\x00\r") || blocks.first == 0 && opensAsFrontmatter(markdown, doc.Children[0]) {
		return nil, 0, false
	}
	var standIns []string
	if strings.Contains(markdown, "[^") {
		standIns = labelsBut(p.labels, FootnoteDefinitionLabels(documentPart(doc, blocks)))
	}
	back, counts, err := readPart(WithStandInDefinitions(markdown, standIns), blocks.first == 0, standIns)
	return back, counts.cells, err == nil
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

func readingWindows(changed []changedWindow, after []*Node) []blockSpan {
	var windows []blockSpan
	for _, stretch := range changed {
		window := stretch.next
		for window.first > 0 {
			window.first--
			if writtenClass(after[window.first]) != blockEmptyParagraph {
				break
			}
		}
		for list := blockFlags(0); window.end < len(after); {
			class := writtenClass(after[window.end])
			if list != 0 && class != list && class != blockEmptyParagraph {
				break
			}
			window.end++
			if class == 0 {
				break
			}
			if class != blockEmptyParagraph {
				list = class
			}
		}
		if last := len(windows) - 1; last >= 0 && window.first < windows[last].end {
			windows[last].end = max(windows[last].end, window.end)
			continue
		}
		windows = append(windows, window)
	}
	return windows
}

const sharedBlockReach = 64

func changedStretches(before, after []*Node) []changedWindow {
	var changed []changedWindow
	old, next := 0, 0
	for old < len(before) || next < len(after) {
		if old < len(before) && next < len(after) && before[old] == after[next] {
			old, next = old+1, next+1
			continue
		}
		skippedOld, skippedNext := nextSharedBlock(before[old:], after[next:])
		changed = append(changed, changedWindow{blockSpan{old, old + skippedOld}, blockSpan{next, next + skippedNext}})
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
