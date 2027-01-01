package pmdoc

import (
	"slices"
	"sort"
)

const searchesOfTheNodes = 2

type blockParts struct {
	blocks []*Node
	starts []int
	texts  [2]searched[blockText]
	ids    searched[[]string]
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
// works out about a top-level block then holds for as long as the edits keep that block's node.
func (d ValidDocument) ForEdits() ValidDocument {
	if d.doc != nil {
		d.parts = newBlockParts(d.doc.Children, nil)
	}
	return d
}

// Edited answers for next, which an edit made of d, what ValidateDocument does, and answers it for
// edits as ForEdits does. It checks no top-level block that d holds too, since d is valid. A zero d
// holds none.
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
	if prior == nil {
		prior = &blockParts{}
	}
	eachKept(prior.blocks, blocks, func(index, from int) {
		size := 0
		if from < 0 {
			size = nodeSize(blocks[index])
		} else {
			size = prior.starts[from+1] - prior.starts[from]
		}
		p.starts[index+1] = p.starts[index] + size
	})
	for form := range p.texts {
		p.texts[form] = prior.texts[form].after(prior.blocks, blocks, textForm(form).read)
	}
	p.ids = prior.ids.after(prior.blocks, blocks, heldBlockIDs)
	return p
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

func (d ValidDocument) blockHolding(blockID string) (index int, held bool) {
	if d.parts != nil {
		if ids := d.parts.ids.of(d.parts.blocks, heldBlockIDs); ids != nil {
			index = slices.IndexFunc(ids, func(ids []string) bool { return slices.Contains(ids, blockID) })
			return index, index >= 0
		}
	}
	index = slices.IndexFunc(d.doc.Children, func(block *Node) bool {
		Walk(block, func(node *Node) bool {
			id, named := node.Attrs.BlockID.Get()
			held = named && id == blockID && !isInlineNodeType(node.Type)
			return !held
		})
		return held
	})
	return index, held
}

func heldBlockIDs(block *Node) []string {
	var ids []string
	Walk(block, func(node *Node) bool {
		if id, held := node.Attrs.BlockID.Get(); held && !isInlineNodeType(node.Type) {
			ids = append(ids, id)
		}
		return true
	})
	return ids
}

func (d ValidDocument) near(r Range) treeWalk {
	return func(visit func(n *Node, path []int, pos, end int) bool) {
		starts := d.blockStarts()
		for index := sort.SearchInts(starts[1:], r.From); index < len(d.doc.Children) && starts[index] <= r.To; index++ {
			if !walkFrom(d.doc.Children[index], []int{index}, starts[index], visit) {
				return
			}
		}
	}
}

type textPlace struct {
	doc        *Node
	text       flattenedText
	start      int
	textblocks []Range
	counted    bool
	units      int
}

func (p *textPlace) read() flattenedText {
	if p.text.forms == nil {
		p.text = buildFlattenedText(p.doc, false)
	}
	return p.text
}

func (p *textPlace) inOneTextblock(r Range) bool {
	if p.textblocks == nil {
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
	texts := p.texts[form].of(p.blocks, form.read)
	if texts == nil {
		return p.searchNodes(form, needle, []blockSpan{{end: len(p.blocks)}})
	}
	scan := newTextScan(textWritten, needle)
	for index, text := range texts {
		if text.held {
			scan.enter(scannedPiece{block: index})
			scan.runs.text(text.value)
		}
	}
	return p.searchNodes(form, needle, scan.held.blocks)
}

func (p *blockParts) searchNodes(form textForm, needle string, spans []blockSpan) heldText {
	scan := newTextScan(form, needle)
	for _, span := range spans {
		scan.restart()
		for index := span.first; index < span.end; index++ {
			scan.enter(scannedPiece{block: index})
			scan.runs.node(p.blocks[index])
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

// textblockPlaces answers a place for each textblock. The place of a list item's first paragraph is
// its list, holding that paragraph alone, so that it still shows the marker of the item.
func (p *blockParts) textblockPlaces(found []scannedPiece) []textPlace {
	places := make([]textPlace, 0, len(found))
	var above []*Node
	var place func(node *Node, pos int) int
	place = func(node *Node, pos int) int {
		countTreeWork(1)
		if isOpaqueNodeType(node.Type) {
			return pos + opaqueNodeSize(node.Type, node.Text)
		}
		if node == found[len(places)].textblock {
			alone, start := node, pos
			if depth := len(above); depth > 1 && above[depth-1].Type == "list_item" && above[depth-1].Children[0] == node {
				item := copyHolding(above[depth-1], []*Node{node})
				alone, start = copyHolding(above[depth-2], []*Node{item}), pos-2
			}
			places = append(places, textPlace{doc: &Node{Type: "doc", Children: []*Node{alone}}, start: start})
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
		block := found[len(places)].block
		place(p.blocks[block], p.starts[block])
	}
	return places
}

func (p *blockParts) inOneTextblock(r Range) bool {
	index := sort.SearchInts(p.starts, r.From+1) - 1
	return index >= 0 && index < len(p.blocks) && textblockHolds(p.blocks[index], p.starts[index], r)
}

func textblockHolds(node *Node, pos int, r Range) bool {
	if isTextblock(node.Type) {
		return pos < r.From && r.To < pos+nodeSize(node)
	}
	pos += boundaryTokens(node.Type) / 2
	for _, child := range node.Children {
		end := pos + nodeSize(child)
		if r.From < end {
			return textblockHolds(child, pos, r)
		}
		pos = end
	}
	return false
}
