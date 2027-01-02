package pmdoc

import (
	"slices"
	"sort"
)

const searchesOfTheNodes = 2

type blockParts struct {
	blocks       []*Node
	starts       []int
	reads        *NodeReads
	texts        [2]searched[[]unitText]
	unnamedTyped bool
}

type searched[P any] struct {
	searches int
	parts    []P
}

func (s *searched[P]) of(blocks []*Node, read func(*Node) P) []P {
	if s.parts == nil {
		if s.searches++; s.searches <= searchesOfTheNodes {
			return nil
		}
		s.parts = keptParts(nil, nil, blocks, read)
	}
	return s.parts
}

func (s *searched[P]) after(prior, blocks []*Node, read func(*Node) P) searched[P] {
	if s.parts == nil {
		return searched[P]{searches: s.searches}
	}
	return searched[P]{parts: keptParts(prior, s.parts, blocks, read)}
}

// ForEdits answers d for one batch of edits, on one goroutine. What a lookup of a quote or a place
// works out about a block, a row of a table or a child of a container then holds for as long as the
// edits keep its node (NodeReads).
func (d ValidDocument) ForEdits() ValidDocument {
	if d.doc != nil {
		d.parts = newBlockParts(d.doc.Children, nil)
	}
	return d
}

// Edited answers for next, which an edit made of d, what ValidateDocument does, and answers it for
// edits as ForEdits does. It checks no block, row or child that d holds too, since d is valid. A
// zero d holds none.
func (d ValidDocument) Edited(next *Node, operation string) (ValidDocument, error) {
	if d.doc == nil || next == nil || next.Type != "doc" {
		valid, err := ValidateDocument(next, operation)
		return valid.ForEdits(), err
	}
	schema := active.Load()
	if err := d.validateChanged(next); err != nil {
		return ValidDocument{}, err
	}
	return ValidDocument{doc: next, schema: schema, parts: newBlockParts(next.Children, d.parts)}, nil
}

func newBlockParts(blocks []*Node, prior *blockParts) *blockParts {
	p := &blockParts{blocks: blocks, starts: make([]int, len(blocks)+1)}
	measure := nodeSize
	if prior == nil {
		prior, p.reads = &blockParts{}, &NodeReads{}
		p.unnamedTyped = slices.ContainsFunc(blocks, holdsUnnamedTypedBlock)
	} else {
		p.reads, measure, p.unnamedTyped = prior.reads, prior.reads.size, prior.unnamedTyped
	}
	eachKept(prior.blocks, blocks, func(index, from int) {
		size := 0
		if from < 0 {
			size = measure(blocks[index])
		} else {
			size = prior.starts[from+1] - prior.starts[from]
		}
		p.starts[index+1] = p.starts[index] + size
	})
	for form := range p.texts {
		p.texts[form] = prior.texts[form].after(prior.blocks, blocks, p.reads.textsIn(textForm(form)))
	}
	p.reads.keepOnly(blocks)
	return p
}

func (d ValidDocument) holdsUnnamedTypedBlock() bool {
	if d.parts != nil {
		return d.parts.unnamedTyped
	}
	return holdsUnnamedTypedBlock(d.doc)
}

func holdsUnnamedTypedBlock(node *Node) bool {
	countTreeWork(1)
	if _, named := node.Attrs.BlockID.Get(); !named && IsTypedBlock(node.Type) {
		return true
	}
	return node.Type != "table" && !isTextblock(node.Type) && slices.ContainsFunc(node.Children, holdsUnnamedTypedBlock)
}

func keptParts[P any](prior []*Node, parts []P, blocks []*Node, read func(*Node) P) []P {
	next := make([]P, len(blocks))
	eachKept(prior, blocks, func(index, from int) {
		if from < 0 {
			next[index] = read(blocks[index])
		} else {
			next[index] = parts[from]
		}
	})
	return next
}

func eachKept(prior, blocks []*Node, visit func(index, from int)) {
	first, end := ChangedBlocks(prior, blocks)
	shift := len(prior) - len(blocks)
	moved := make(map[*Node]int, end+shift-first)
	for index := first; index < end+shift; index++ {
		moved[prior[index]] = index
	}
	for index, block := range blocks {
		from, kept := index, true
		switch {
		case index >= end:
			from += shift
		case index >= first:
			from, kept = moved[block]
		}
		if !kept {
			from = -1
		}
		visit(index, from)
	}
}

func (d ValidDocument) blockStarts() []int {
	if d.parts != nil {
		return d.parts.starts
	}
	starts := make([]int, len(d.doc.Children)+1)
	for index, block := range d.doc.Children {
		starts[index+1] = starts[index] + nodeSize(block)
	}
	return starts
}

func (d ValidDocument) near(r Range) treeWalk {
	return func(visit func(n *Node, path []int, pos, end int) bool) {
		reads, starts := d.NodeReads(), d.blockStarts()
		for index := sort.SearchInts(starts[1:], r.From); index < len(d.doc.Children) && starts[index] <= r.To; index++ {
			if !reads.walkNear(d.doc.Children[index], []int{index}, starts[index], r, visit) {
				return
			}
		}
	}
}

// ChangedTextblock is the ContainingTextblock of next, which an edit made of d, among the blocks that
// the edit changed.
func (d ValidDocument) ChangedTextblock(next *Node, position int) (TextblockAt, bool) {
	return containingTextblock(next, position, func(visit func(n *Node, path []int, pos, end int) bool) {
		reads, near := d.NodeReads(), Range{From: position, To: position}
		first, end := ChangedBlocks(d.doc.Children, next.Children)
		start := d.blockStarts()[first]
		for index := first; index < end && start <= position; index++ {
			after := start + reads.size(next.Children[index])
			if after >= position && !reads.walkNear(next.Children[index], []int{index}, start, near, visit) {
				return
			}
			start = after
		}
	})
}

// Growth is how much longer than d, in positions, next is, which an edit made of d.
func (d ValidDocument) Growth(next *Node) int {
	reads, starts := d.NodeReads(), d.blockStarts()
	first, end := ChangedBlocks(d.doc.Children, next.Children)
	size := starts[first] - starts[len(starts)-1-(len(next.Children)-end)]
	for _, block := range next.Children[first:end] {
		size += reads.size(block)
	}
	return size
}

type textPlace struct {
	doc        *Node
	text       flattenedText
	start      int
	textblocks []Range
}

func (p *textPlace) read() flattenedText {
	if p.text.forms == nil {
		p.text = buildFlattenedText(p.doc, false)
	}
	return p.text
}

func (p *textPlace) inOneTextblock(r Range) bool {
	if p.textblocks == nil {
		p.textblocks = []Range{}
		walk(p.doc, func(node *Node, _ []int, pos, end int) bool {
			if isTextblock(node.Type) {
				p.textblocks = append(p.textblocks, Range{From: p.start + pos + 1, To: p.start + end - 1})
			}
			return true
		})
	}
	at := sort.Search(len(p.textblocks), func(index int) bool { return p.textblocks[index].From > r.From }) - 1
	return at >= 0 && r.To <= p.textblocks[at].To
}

func (p *blockParts) holding(form textForm, needle string) heldText {
	scan := newTextScan(form, needle)
	texts := p.texts[form].of(p.blocks, p.reads.textsIn(form))
	if texts == nil {
		for index, block := range p.blocks {
			scan.enter(scannedPiece{index: index, within: block, at: p.starts[index]})
			scan.runs.node(block)
		}
		return scan.held
	}
	units := 0
	search := newTextScan(textWritten, needle)
	for _, block := range texts {
		for _, text := range block {
			search.enter(scannedPiece{index: units})
			search.runs.text(text.value)
			units++
		}
	}
	units = 0
	spans := search.held.blocks
	for index, block := range texts {
		for _, text := range block {
			if len(spans) > 0 && units == spans[0].end {
				spans = spans[1:]
			}
			if len(spans) == 0 {
				return scan.held
			}
			if units == spans[0].first {
				scan.restart()
			}
			if units >= spans[0].first {
				scan.enter(scannedPiece{index: index, within: text.unit, at: p.starts[index] + text.at})
				scan.runs.node(text.unit)
			}
			units++
		}
	}
	return scan.held
}

func (p *blockParts) blockPlaces(spans []blockSpan) []textPlace {
	places := make([]textPlace, len(spans))
	for index, span := range spans {
		places[index] = textPlace{
			doc:   &Node{Type: "doc", Children: p.blocks[span.first:span.end:span.end]},
			start: p.starts[span.first],
		}
	}
	return places
}

func textblockPlaces(found []scannedPiece) []textPlace {
	places := make([]textPlace, 0, len(found))
	var above []*Node
	var place func(node *Node, pos int) int
	place = func(node *Node, pos int) int {
		countTreeWork(1)
		if isOpaqueNodeType(node.Type) {
			return pos + opaqueNodeSize(node.Type, node.Text)
		}
		if node == found[len(places)].textblock {
			places = append(places, textblockPlace(node, above, pos))
		}
		pos += boundaryTokens(node.Type) / 2
		above = append(above, node)
		for _, child := range node.Children {
			if len(places) == len(found) {
				break
			}
			pos = place(child, pos)
		}
		above = above[:len(above)-1]
		return pos + boundaryTokens(node.Type)/2
	}
	for len(places) < len(found) {
		piece := found[len(places)]
		above = above[:0]
		place(piece.within, piece.at)
	}
	return places
}

func textblockPlace(textblock *Node, above []*Node, pos int) textPlace {
	if depth := len(above); depth > 1 && above[depth-1].Type == "list_item" && above[depth-1].Children[0] == textblock {
		list, item := above[depth-2], above[depth-1]
		item = &Node{Type: item.Type, Attrs: item.Attrs, Children: []*Node{textblock}}
		textblock, pos = &Node{Type: list.Type, Attrs: list.Attrs, Children: []*Node{item}}, pos-2
	}
	return textPlace{doc: &Node{Type: "doc", Children: []*Node{textblock}}, start: pos}
}

func (p *blockParts) inOneTextblock(r Range) bool {
	index := sort.SearchInts(p.starts, r.From+1) - 1
	return index >= 0 && index < len(p.blocks) && p.reads.textblockHolds(p.blocks[index], p.starts[index], r)
}
