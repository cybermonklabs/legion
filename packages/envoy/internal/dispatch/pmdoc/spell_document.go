package pmdoc

import (
	"log/slog"
	"slices"
)

type documentSpeller struct {
	doc       *Node
	spanCells int
	// written is each block of doc as asWritten writes it, read by every render of a block that
	// holds no candidate: asWritten walks every text of its block.
	written      []*Node
	recordLayout bool
	notes        footnoteContext
	labels       footnoteLabelSet
	blocks       []*blockSpeller
	rendered     []int
	r            *renderer
	parts        []boundBlock
	blankCode    bool
	contextParts []boundBlock
	browserOnly  bool
	fits         bool
	memo         *spellMemo
}

func newDocumentSpeller(doc *Node, spanCells int, recordLayout bool) *documentSpeller {
	written := make([]*Node, len(doc.Children))
	for index, block := range doc.Children {
		written[index] = asWritten(block)
	}
	s := &documentSpeller{doc: doc, spanCells: spanCells, written: written, recordLayout: recordLayout, notes: documentFootnotes(doc), fits: true,
		labels: definedFootnoteLabels(&Node{Type: "doc", Children: written}), blocks: make([]*blockSpeller, len(doc.Children)), rendered: make([]int, len(doc.Children)),
		memo: newSpellMemo()}
	s.newBlocks()
	return s
}

func (s *documentSpeller) newBlocks() {
	for index, block := range s.doc.Children {
		if holdsCandidate(block) {
			s.blocks[index] = newBlockSpeller(block, index == 0)
		}
	}
}

// spellDocument is a documentSpeller of doc whose blocks each read back or take no more rung.
func spellDocument(doc *Node, spanCells int, recordLayout bool) (s *documentSpeller, err error) {
	defer recoverPanic(&s, &err, "spelling a document")
	s = newDocumentSpeller(doc, spanCells, recordLayout)
	if err := s.settle(); err != nil {
		return nil, err
	}
	return s, nil
}

// Empty-code spacing depends on a document-wide parser decision, not just its block.
func (s *documentSpeller) settle() error {
	r, written, err := s.write(false)
	if err != nil {
		return err
	}
	blank := r.wroteBlankEmptyCode
	s.blankCode = blank
	s.browserOnly = blank && holdsBrowserOnlyShape(r.b.Bytes())
	s.contextParts = slices.Clone(s.parts)
	s.r = r
	if s.browserOnly {
		return s.writeBare()
	}
	if r.layout != nil && written != nil {
		r.layout.finish(written, s.spanCells, r, blank)
	}
	return nil
}

// writeBare writes the document again with each empty code block bare, spelling again only the
// blocks that wrote one with a line between its fences (blank): the bare decision changes no other
// block's bytes or reading.
func (s *documentSpeller) writeBare() error {
	t := newBoundRendering(s)
	t.bare = true
	for index, part := range s.parts {
		if !part.blank || part.removed {
			continue
		}
		if s.blocks[index] != nil {
			s.blocks[index] = newBlockSpeller(s.doc.Children[index], index == 0)
		}
		if err := t.refresh(index); err != nil {
			return err
		}
	}
	s.r, s.rendered = t.rendering(true)
	return nil
}

func (s *documentSpeller) write(bare bool) (*renderer, *Node, error) {
	r := &renderer{footnoteLabels: s.labels, bareEmptyCode: bare, spanBudget: s.spanCells, mode: renderSpelled, memo: s.memo}
	if s.recordLayout {
		r.layout = newLayout(len(s.doc.Children))
	}
	s.parts = make([]boundBlock, len(s.doc.Children))
	blank := false
	var markers listMarkers
	var written []*Node
	for index := range s.doc.Children {
		s.rendered[index] = -1
		separator := r.mark()
		if len(written) > 0 {
			r.writeSyntax("\n\n")
		}
		part, err := s.place(r, index, len(written), markers, false)
		if err != nil {
			return nil, nil, err
		}
		if s.parts[index] = part; part.removed {
			r.reset(separator)
			continue
		}
		r.tops = append(r.tops, topRange{part.origin, r.b.Len()})
		if r.layout != nil {
			r.layout.record(r, part.tree, part.marker, part.spans)
		}
		s.rendered[index] = len(written)
		markers = part.after
		blank = blank || part.blank
		written = append(written, part.tree)
	}
	r.wroteBlankEmptyCode = blank
	doc := &Node{Type: "doc", Attrs: s.doc.Attrs, Children: written}
	r, empty := s.finish(r, doc, s.recordLayout)
	if empty {
		return r, nil, nil
	}
	for index, at := range s.rendered {
		if at >= 0 {
			top := r.tops[at]
			s.parts[index].bytes = r.b.Bytes()[top.from:top.to]
		}
	}
	return r, doc, nil
}

// place writes the index-th block of the document at r's end, at rank among the blocks written,
// after list markers that end at before: as written where it holds no candidate, else spelled
// (spellAt), with its raw titles restored where rawTitles. The part it reports is removed where the
// block is taken out.
func (s *documentSpeller) place(r *renderer, index, rank int, before listMarkers, rawTitles bool) (boundBlock, error) {
	b, w := s.blocks[index], s.written[index]
	removed := boundBlock{removed: true, tree: w}
	if b != nil {
		if b.removed {
			return removed, nil
		}
		w = b.want
	}
	markers := before
	other := markers.next(markerClass(w))
	r.otherListMarker, r.topBlock = other, rank
	start := r.mark()
	r.wroteBlankEmptyCode = false
	if b == nil {
		r.rungs = nil
		r.topLevel(s.doc.Children[index], w)
	} else {
		at := blockPlace{index: rank, first: rank == 0, last: index == len(s.doc.Children)-1, notes: s.notes, start: start}
		if err := b.spellAt(r, at); err != nil {
			return boundBlock{}, err
		}
		if rawTitles {
			if err := b.restoreRawTitles(r, at); err != nil {
				return boundBlock{}, err
			}
		}
	}
	if r.err != nil {
		return boundBlock{}, r.err
	}
	if b != nil {
		if b.removed {
			return removed, nil
		}
		w = b.want
	}
	return boundBlock{
		bytes: r.b.Bytes()[start.length:], offsets: r.blockOffsets[start.offsets:], origin: start.length,
		tree: w, spans: start.spans, spent: start.spans - r.spanBudget, before: before, after: markers,
		first: rank == 0, blank: r.wroteBlankEmptyCode, marker: other, safe: r.carriesNothingPastABlock(),
	}, nil
}

// finish ends r, the rendering of doc: a document holding no block, or only an empty paragraph, is
// written as nothing, by the empty renderer finish reports, with its layout where layout; any other
// ends with a line feed, its opening rule spelled (openingRule).
func (s *documentSpeller) finish(r *renderer, doc *Node, layout bool) (*renderer, bool) {
	if len(doc.Children) == 0 || holdsOnlyAnEmptyParagraph(doc) {
		empty := &renderer{spanBudget: s.spanCells, tops: []topRange{{}}}
		if layout {
			empty.layout = onlyAnEmptyParagraphLayout()
		}
		return empty, true
	}
	r.writeSyntax("\n")
	r.openingRule(doc)
	return r, false
}

// losses is every node the spelling stores otherwise than written, in document order.
func (s *documentSpeller) losses() []Loss {
	var losses []Loss
	for _, b := range s.blocks {
		if b == nil {
			continue
		}
		losses = append(losses, b.deleted...)
		for _, n := range b.nodes {
			for _, shape := range n.shapes() {
				losses = append(losses, Loss{BlockID: n.blockID, Writer: n.kind.writer(), Shape: shape, Cause: n.cause()})
			}
		}
	}
	return losses
}

// spellerState is where the speller stands, which restore puts back: each block's reading and
// rungs, by its index, and the rendering they wrote.
type spellerState struct {
	blocks       []blockState
	r            *renderer
	rendered     []int
	parts        []boundBlock
	blank        bool
	contextParts []boundBlock
	browserOnly  bool
}

type blockState struct {
	reading blockReading
	rungs   []nodeRung
}

type nodeRung struct {
	at    int
	bound bool
}

func (s *documentSpeller) save() spellerState {
	state := spellerState{blocks: make([]blockState, len(s.blocks)), r: s.r, rendered: slices.Clone(s.rendered), parts: slices.Clone(s.parts),
		blank: s.blankCode, contextParts: s.contextParts, browserOnly: s.browserOnly}
	for index, b := range s.blocks {
		if b != nil {
			state.blocks[index] = blockState{reading: b.reading, rungs: b.rungs()}
		}
	}
	return state
}

func (s *documentSpeller) restore(state spellerState) {
	s.r, s.rendered, s.parts, s.blankCode = state.r, state.rendered, state.parts, state.blank
	s.contextParts, s.browserOnly = state.contextParts, state.browserOnly
	for index, b := range s.blocks {
		if b != nil {
			b.reading = state.blocks[index].reading
			b.setRungs(state.blocks[index].rungs)
			b.build()
		}
	}
}

// spelling is the document as the speller stores it. Both parses read the whole rendering:
// ParseRendering's reading is the WrittenReadBack, and each block whose reading there runs past
// none of its bytes and that takes its last rung, or that read back on its own but not there, is
// the block that parse gives. A block that read back on its own but not there, and one whose bytes
// read otherwise and that is stored as its nodes' rungs write it, since its reading runs into a
// later block or no parse gives one, are each logged at Error and returned in missed: a case its
// own reading missed.
func (s *documentSpeller) spelling() (spelling DocumentSpelling, missed []int, err error) {
	markdown := s.r.b.String()
	spellCopyWork.Add(uint64(len(markdown)))
	reading, err := s.readWhole(markdown)
	if err != nil {
		return DocumentSpelling{}, nil, err
	}
	spelling = DocumentSpelling{Losses: s.losses(), Rendered: true, Markdown: markdown, Offsets: s.r.blockOffsets, Layout: s.r.layout, Fits: s.fits,
		ReadBack: WrittenReadBack{Markdown: markdown, Tree: reading.tree}}
	taken := map[int][]*Node{}
	for index, b := range s.blocks {
		at := s.rendered[index]
		if b == nil || at < 0 || !b.reading.done {
			continue
		}
		readsBack, parsed, crossing := reading.block(at)
		miss := b.reading.readsBack && !readsBack
		take := (miss || b.reading.parsed) && !crossing && reading.tree != nil
		if take {
			taken[index] = parsed
		}
		switch {
		case !readsBack && !take:
			missed = append(missed, index)
			for _, n := range b.nodes {
				for _, shape := range n.shapes() {
					slog.Error("pmdoc: a block whose bytes read otherwise is stored as its nodes' rungs write it",
						"block", b.written.ID(), "writer", n.kind.writer(), "shape", shape, "cause", n.cause())
				}
			}
		case miss:
			missed = append(missed, index)
			slog.Error("pmdoc: a block that read back on its own reads back otherwise in its document", "block", b.written.ID())
		}
	}
	spelling.Tree = s.storedTree(taken)
	return spelling, missed, nil
}

// storedTree is the tree whose rendering the speller stores: each block holding no ladder node as
// written, each whose nodes all stand as written as written too, with its id, each taken from the
// parse in taken as the parse gives it, its first block with the block's id, and each other block
// as its nodes' rungs write it. It is the document itself where every block is.
func (s *documentSpeller) storedTree(taken map[int][]*Node) *Node {
	children := make([]*Node, 0, len(s.doc.Children))
	changed := false
	for index, block := range s.doc.Children {
		b := s.blocks[index]
		switch parsed, take := taken[index]; {
		case b == nil:
			children = append(children, block)
		case b.removed:
			changed = true
		case take:
			for at, node := range parsed {
				copied := *node
				if id := block.ID(); at == 0 && id != "" {
					copied.Attrs = cloneAttrs(node.Attrs)
					copied.Attrs.BlockID = Some(id)
				}
				children = append(children, &copied)
			}
			changed = true
		case b.unchanged():
			children = append(children, block)
		default:
			children = append(children, b.tree)
			changed = true
		}
	}
	if !changed {
		return s.doc
	}
	if len(children) == 0 {
		children = []*Node{{Type: "paragraph"}}
	}
	return &Node{Type: "doc", Attrs: s.doc.Attrs, Text: s.doc.Text, Marks: s.doc.Marks, Children: children}
}
