package pmdoc

import (
	"sort"
	"strings"
)

type blockParts struct {
	blocks []*Node
	parts  []*blockPart
	starts []int
	joined [2]*joinedText
}

type blockPart struct {
	node           *Node
	size           int
	ids            []string
	idsRead        bool
	holdsText      bool
	textRead       bool
	value          string
	units          int
	normalized     string
	normalizedRead bool
	text           *flattenedText
	textblocks     []Range
	textblocksRead bool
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
	p.parts = keptParts(prior.blocks, prior.parts, blocks, newBlockPart)
	for index, part := range p.parts {
		p.starts[index+1] = p.starts[index] + part.size
	}
	return p
}

func newBlockPart(node *Node) *blockPart {
	return &blockPart{node: node, size: nodeSize(node)}
}

func keptParts[P any](prior []*Node, parts []P, blocks []*Node, read func(*Node) P) []P {
	next := make([]P, len(blocks))
	first, last, priorLast := 0, len(blocks), len(prior)
	for first < min(last, priorLast) && blocks[first] == prior[first] {
		next[first] = parts[first]
		first++
	}
	for min(last, priorLast) > first && blocks[last-1] == prior[priorLast-1] {
		last, priorLast = last-1, priorLast-1
		next[last] = parts[priorLast]
	}
	moved := make(map[*Node]int, priorLast-first)
	for index := first; index < priorLast; index++ {
		moved[prior[index]] = index
	}
	for index := first; index < last; index++ {
		if from, kept := moved[blocks[index]]; kept {
			next[index] = parts[from]
		} else {
			next[index] = read(blocks[index])
		}
	}
	return next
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

func (d ValidDocument) blockIDs(index int) []string {
	if d.parts == nil {
		return heldBlockIDs(d.doc.Children[index])
	}
	return d.parts.parts[index].blockIDs()
}

func (p *blockPart) blockIDs() []string {
	if !p.idsRead {
		p.idsRead = true
		p.ids = heldBlockIDs(p.node)
	}
	return p.ids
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

type textForm int

const (
	textWritten textForm = iota
	textNormalized
)

type joinedText struct {
	value  string
	blocks []int
	starts []int
	units  []int
}

func (p *blockParts) text(form textForm) *joinedText {
	if p.joined[form] != nil {
		return p.joined[form]
	}
	joined := &joinedText{}
	size := 0
	for _, part := range p.parts {
		size += len(part.textAs(form)) + 1
	}
	var value strings.Builder
	value.Grow(size)
	units := 0
	for index, part := range p.parts {
		own := part.textAs(form)
		if !part.holdsText || form == textNormalized && own == "" {
			continue
		}
		if len(joined.blocks) > 0 {
			value.WriteByte(' ')
			units++
		}
		joined.blocks = append(joined.blocks, index)
		joined.starts = append(joined.starts, value.Len())
		joined.units = append(joined.units, units)
		value.WriteString(own)
		units += part.units
	}
	joined.value = value.String()
	p.joined[form] = joined
	return joined
}

func (p *blockPart) textAs(form textForm) string {
	if !p.textRead {
		p.textRead = true
		text := buildFlattenedText(p.node, false)
		p.value, p.units, p.holdsText = text.value, len(text.positions), holdsTextNode(p.node)
	}
	if form == textWritten {
		return p.value
	}
	if !p.normalizedRead {
		p.normalizedRead = true
		normalized, _ := normalizedRanges(p.value)
		p.normalized = string(normalized)
	}
	return p.normalized
}

func holdsTextNode(block *Node) bool {
	found := false
	Walk(block, func(node *Node) bool {
		found = node.Type == "text"
		return !found
	})
	return found
}

type textPlace struct {
	doc          *Node
	text         flattenedText
	start, units int
}

func (p *blockParts) places(form textForm, needle string) []textPlace {
	joined := p.text(form)
	written := p.text(textWritten)
	var places []textPlace
	for _, run := range joined.holding(needle) {
		first, last := joined.blocks[run.first], joined.blocks[run.last]
		place := textPlace{
			doc:   &Node{Type: "doc", Children: p.blocks[first : last+1 : last+1]},
			start: p.starts[first],
			units: written.units[sort.SearchInts(written.blocks, first)],
		}
		if first < last {
			place.text = buildFlattenedText(place.doc, false)
		} else {
			place.text = p.parts[first].flattened()
		}
		places = append(places, place)
	}
	return places
}

func (p *blockPart) flattened() flattenedText {
	if p.text == nil {
		text := buildFlattenedText(p.node, false)
		p.text = &text
	}
	return *p.text
}

type pieceRun struct{ first, last int }

func (t *joinedText) holding(needle string) []pieceRun {
	var runs []pieceRun
	add := func(from int) pieceRun {
		run := pieceRun{first: t.pieceAt(from), last: t.pieceAt(from + len(needle))}
		if last := len(runs) - 1; last >= 0 && run.first <= runs[last].last {
			runs[last].last = max(runs[last].last, run.last)
		} else {
			runs = append(runs, run)
		}
		return run
	}
	for at := 0; ; {
		found := strings.Index(t.value[at:], needle)
		if found < 0 {
			return runs
		}
		from := at + found
		run := add(from)
		if run.first < run.last {
			for _, offset := range findAll([]byte(t.value[from:]), []byte(needle)) {
				add(from + offset)
			}
			return runs
		}
		if run.last+1 == len(t.starts) {
			return runs
		}
		at = max(from+1, t.starts[run.last+1]-len(needle))
	}
}

func (t *joinedText) pieceAt(offset int) int {
	return sort.SearchInts(t.starts, offset+1) - 1
}

func (p *blockParts) inOneTextblock(r Range) bool {
	index := sort.SearchInts(p.starts, r.From+1) - 1
	if index < 0 || index >= len(p.parts) {
		return false
	}
	return p.parts[index].inOneTextblock(Range{From: r.From - p.starts[index], To: r.To - p.starts[index]})
}

func (p *blockPart) inOneTextblock(r Range) bool {
	if !p.textblocksRead {
		p.textblocksRead = true
		walk(p.node, func(node *Node, _ []int, pos, end int) bool {
			if isTextblock(node.Type) {
				p.textblocks = append(p.textblocks, Range{From: pos + 1, To: end - 1})
			}
			return true
		})
	}
	at := sort.Search(len(p.textblocks), func(index int) bool { return p.textblocks[index].From > r.From }) - 1
	return at >= 0 && r.To <= p.textblocks[at].To
}
