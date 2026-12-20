package pmdoc

import (
	"bytes"
	"slices"
)

type boundBlock struct {
	bytes                 []byte
	offsets               []BlockOffset
	origin, spans, spent  int
	tree                  *Node
	before, after         listMarkers
	first, removed, blank bool
	marker                bool
	safe                  bool
}

// Prefix totals keep a block trial independent of the bytes and block count before it.
type boundTotals struct {
	bytes, spans, blocks []int
}

func (t *boundTotals) add(index, bytes, spans, blocks int) {
	for at := index + 1; at < len(t.bytes); at += at & -at {
		t.bytes[at] += bytes
		t.spans[at] += spans
		t.blocks[at] += blocks
	}
}

func boundPrefix(values []int, end int) int {
	total := 0
	for ; end > 0; end -= end & -end {
		total += values[end]
	}
	return total
}

func (t *boundTotals) block(rank int) int {
	index, bit := 0, 1
	for bit < len(t.blocks) {
		bit <<= 1
	}
	for ; bit > 0; bit >>= 1 {
		next := index + bit
		if next < len(t.blocks) && t.blocks[next] <= rank {
			rank -= t.blocks[next]
			index = next
		}
	}
	return index
}

type boundRendering struct {
	s           *documentSpeller
	totals      boundTotals
	bare        bool
	dirty       bool
	context     []boundBlock
	different   []bool
	differences int
	pending     []int
	recorded    []bool
	browserOnly bool
	contextKey  string
	// blankCandidates is how many blocks holding a candidate wrote an empty code block with a
	// line between its fences (blank): only those depend on emptyCode between two length checks.
	blankCandidates int
	// gen counts each part's replacements, and other is each blank part's length written the
	// other way than bare, as of a generation (otherLength); both are kept only where the
	// document holds a blank block. otherSum is how much longer the counted blank parts are
	// written so, as of sumBare; stale is each blank part replaced since (otherTotal).
	gen      []int
	other    []otherLength
	otherSum int
	sumBare  bool
	stale    []int
}

type otherLength struct {
	gen, length, delta int
	bare, held         bool
	counted, queued    bool
}

func newBoundRendering(s *documentSpeller) *boundRendering {
	size := len(s.parts) + 1
	t := &boundRendering{s: s, bare: s.r.bareEmptyCode, totals: boundTotals{
		bytes: make([]int, size), spans: make([]int, size), blocks: make([]int, size),
	}}
	t.context = slices.Clone(s.contextParts)
	t.different = make([]bool, len(s.parts))
	t.recorded = make([]bool, len(s.parts))
	if s.blankCode {
		t.gen = make([]int, len(s.parts))
		t.other = make([]otherLength, len(s.parts))
		t.sumBare = t.bare
	}
	t.browserOnly = s.browserOnly
	t.contextKey = boundContextKey(t.context)
	for index, part := range s.parts {
		if !part.removed {
			t.totals.add(index, len(part.bytes), part.spent, 1)
		}
		if part.blank && s.blocks[index] != nil {
			t.blankCandidates++
		}
		if t.gen != nil && part.blank && !part.removed {
			t.queue(index)
		}
		if s.blankCode && !sameBoundBytes(part, t.context[index]) {
			t.different[index] = true
			t.differences++
			t.pending = append(t.pending, index)
			t.recorded[index] = true
		}
	}
	return t
}

func (t *boundRendering) length() int {
	end := len(t.s.parts)
	count := boundPrefix(t.totals.blocks, end)
	if count == 0 {
		return 0
	}
	first := t.s.parts[t.totals.block(0)].tree
	if count == 1 && first.Type == "paragraph" && len(first.Children) == 0 {
		return 0
	}
	return boundPrefix(t.totals.bytes, end) + 2*(count-1) + 1
}

func sameBoundBytes(a, b boundBlock) bool {
	if a.removed != b.removed || len(a.bytes) != len(b.bytes) {
		return false
	}
	// A part kept since the snapshot holds the very bytes the snapshot does.
	if len(a.bytes) == 0 || &a.bytes[0] == &b.bytes[0] {
		return true
	}
	spellScanWork.Add(uint64(2 * len(a.bytes)))
	return bytes.Equal(a.bytes, b.bytes)
}

func (t *boundRendering) replace(index int, next boundBlock) {
	old := t.s.parts[index]
	count := 0
	if old.removed != next.removed {
		if next.removed {
			count = -1
		} else {
			count = 1
		}
	}
	t.totals.add(index, len(next.bytes)-len(old.bytes), next.spent-old.spent, count)
	if t.s.blankCode {
		different := !sameBoundBytes(next, t.context[index])
		if different != t.different[index] {
			if different {
				t.differences++
			} else {
				t.differences--
			}
			t.different[index] = different
		}
		if !t.recorded[index] {
			t.pending = append(t.pending, index)
			t.recorded[index] = true
		}
	}
	if t.s.blocks[index] != nil && old.blank != next.blank {
		if next.blank {
			t.blankCandidates++
		} else {
			t.blankCandidates--
		}
	}
	t.s.parts[index] = next
	if t.gen != nil {
		t.gen[index]++
		if other := &t.other[index]; other.counted {
			t.otherSum -= other.delta
			other.counted = false
		}
		if next.blank && !next.removed {
			t.queue(index)
		}
	}
	t.dirty = t.dirty || !sameBoundBytes(old, next) || old.first != next.first || old.marker != next.marker || old.spans != next.spans || old.tree.Type != next.tree.Type
}

func (t *boundRendering) queue(index int) {
	if !t.other[index].queued {
		t.other[index].queued = true
		t.stale = append(t.stale, index)
	}
}

// otherLength is the length of the blank part at index written the other way than bare. Only a
// part holding no candidate is read so, whose render moves no rung.
func (t *boundRendering) otherLength(index int) (int, error) {
	if other := t.other[index]; other.held && other.gen == t.gen[index] && other.bare != t.bare {
		return other.length, nil
	}
	t.bare = !t.bare
	part, err := t.render(index, false)
	t.bare = !t.bare
	if err != nil {
		return 0, err
	}
	other := &t.other[index]
	other.gen, other.length, other.bare, other.held = t.gen[index], len(part.bytes), !t.bare, true
	return len(part.bytes), nil
}

// otherTotal is how many bytes longer the rendering is with each blank part written the other way
// than bare. It counts again only the parts replaced since its last call (stale), and every blank
// part where bare changed since, so a length check reads each part once for each change of it.
func (t *boundRendering) otherTotal() (int, error) {
	if t.sumBare != t.bare {
		for index, part := range t.s.parts {
			t.other[index].counted = false
			if part.blank && !part.removed {
				t.queue(index)
			}
		}
		t.otherSum, t.sumBare = 0, t.bare
	}
	for len(t.stale) > 0 {
		index := t.stale[len(t.stale)-1]
		t.stale = t.stale[:len(t.stale)-1]
		t.other[index].queued = false
		if part := t.s.parts[index]; part.blank && !part.removed && !t.other[index].counted {
			length, err := t.otherLength(index)
			if err != nil {
				return 0, err
			}
			other := &t.other[index]
			other.delta, other.counted = length-len(part.bytes), true
			t.otherSum += other.delta
		}
	}
	return t.otherSum, nil
}

// excess is how many bytes the rendering passes room by, its blank blocks written as the
// empty-code decision (emptyCode) writes them. Where no block holding a candidate is blank, the
// decision changes only the lengths of blank blocks, which hold no candidate, so it is made only
// where the two ways of writing them would act otherwise: one fits room and the other does not,
// or same reports that the two excesses take otherwise (a nil same, that they never do).
func (t *boundRendering) excess(room int, same func(low, high int) bool) (int, error) {
	if t.blankCandidates == 0 && t.dirty && t.s.blankCode && t.gen != nil {
		other, err := t.otherTotal()
		if err != nil {
			return 0, err
		}
		here := t.length()
		there := here + other
		low, high := min(here, there)-room, max(here, there)-room
		if high <= 0 {
			return high, nil
		}
		if low > 0 && (low == high || same == nil || same(low, high)) {
			return low, nil
		}
	}
	if err := t.emptyCode(); err != nil {
		return 0, err
	}
	return t.length() - room, nil
}

// A separator ends every backward line read in the renderer; only the document's first
// block lacks it. List markers, footnote labels and the remaining span budget are explicit.
func (t *boundRendering) render(index int, rawTitles bool) (boundBlock, error) {
	s, old := t.s, t.s.parts[index]
	rank := boundPrefix(t.totals.blocks, index)
	var before listMarkers
	if rank > 0 {
		before = s.parts[t.totals.block(rank-1)].after
	}
	r := &renderer{footnoteLabels: s.labels, bareEmptyCode: t.bare, spanBudget: s.spanCells - boundPrefix(t.totals.spans, index), mode: renderSpelled, memo: s.memo}
	if rank > 0 {
		r.writeSyntax("\n\n")
	}
	part, err := s.place(r, index, rank, before, rawTitles)
	if err != nil || part.removed {
		return part, err
	}
	if part.blank = part.blank || t.bare && old.blank; part.blank {
		s.blankCode = true
	}
	return part, nil
}

func (t *boundRendering) refresh(index int) error {
	return t.refreshWith(index, false)
}

func (t *boundRendering) refreshWith(index int, rawTitles bool) error {
	for {
		next, err := t.render(index, rawTitles)
		if err != nil {
			return err
		}
		t.replace(index, next)
		rawTitles = false
		rank := boundPrefix(t.totals.blocks, index+1)
		if rank == boundPrefix(t.totals.blocks, len(t.s.parts)) {
			return nil
		}
		index = t.totals.block(rank)
		part := t.s.parts[index]
		var before listMarkers
		if rank > 0 {
			before = t.s.parts[t.totals.block(rank-1)].after
		}
		if part.first == (rank == 0) && part.spans == t.s.spanCells-boundPrefix(t.totals.spans, index) && part.before == before {
			return nil
		}
	}
}

func boundContextKey(parts []boundBlock) string {
	var first *Node
	container := false
	for _, part := range parts {
		if part.removed {
			continue
		}
		if first == nil {
			first = part.tree
		}
		switch part.tree.Type {
		case "bullet_list", "ordered_list", "blockquote", "footnote_definition":
			container = true
		default:
			container = container || IsTypedBlock(part.tree.Type)
		}
	}
	if first == nil {
		return "empty"
	}
	if first.Type == "hr" && container {
		return "rule-container"
	}
	if first.Type == "paragraph" && len(first.Children) == 0 {
		return "empty-paragraph"
	}
	return first.Type
}

// emptyCodeBetween is emptyCode where no length check follows: there only a block holding a
// candidate reads its decision, a blank one's bytes and rungs, so it runs only where one is blank.
func (t *boundRendering) emptyCodeBetween() error {
	if t.blankCandidates == 0 {
		return nil
	}
	return t.emptyCode()
}

// The parser's empty-code decision can change when a fallback changes another block.
// Only this global decision needs trial bytes assembled before the final result.
func (t *boundRendering) emptyCode() error {
	if !t.dirty || !t.s.blankCode {
		return nil
	}
	t.bare = false
	for index, part := range t.s.parts {
		if part.blank && !part.removed {
			if err := t.refresh(index); err != nil {
				return err
			}
		}
	}
	key := boundContextKey(t.s.parts)
	if t.differences > 0 || key != t.contextKey {
		r, _ := t.rendering(false)
		t.browserOnly = holdsBrowserOnlyShape(r.b.Bytes())
		for _, index := range t.pending {
			t.context[index] = t.s.parts[index]
			t.different[index] = false
		}
		t.differences = 0
		t.contextKey = key
	}
	for _, index := range t.pending {
		t.recorded[index] = false
	}
	t.pending = t.pending[:0]
	if t.browserOnly {
		t.bare = true
		for index, part := range t.s.parts {
			if part.blank && !part.removed {
				if b := t.s.blocks[index]; b != nil {
					b.reading = blockReading{}
				}
				if err := t.refresh(index); err != nil {
					return err
				}
			}
		}
	}
	t.dirty = false
	return nil
}

func (t *boundRendering) rendering(final bool) (*renderer, []int) {
	s := t.s
	r := &renderer{footnoteLabels: s.labels, bareEmptyCode: t.bare, spanBudget: s.spanCells, mode: renderSpelled}
	if s.recordLayout && final {
		r.layout = newLayout(len(s.parts))
	}
	rendered := make([]int, len(s.parts))
	written := make([]*Node, 0, len(s.parts))
	r.b.Grow(t.length())
	for index, part := range s.parts {
		rendered[index] = -1
		if part.removed {
			continue
		}
		if len(written) > 0 {
			r.writeSyntax("\n\n")
		}
		start := r.b.Len()
		r.b.Write(part.bytes)
		spellCopyWork.Add(uint64(len(part.bytes)))
		if final {
			for _, offset := range part.offsets {
				offset.From += start - part.origin
				offset.To += start - part.origin
				r.blockOffsets = append(r.blockOffsets, offset)
			}
			r.tops = append(r.tops, topRange{start, r.b.Len()})
		}
		spans := r.spanBudget
		r.spanBudget -= part.spent
		if r.layout != nil {
			r.layout.record(r, part.tree, part.marker, spans)
			r.layout.incremental = r.layout.incremental && part.safe
		}
		rendered[index] = len(written)
		written = append(written, part.tree)
	}
	r.wroteBlankEmptyCode = s.blankCode && !t.bare
	doc := &Node{Type: "doc", Attrs: s.doc.Attrs, Children: written}
	r, empty := s.finish(r, doc, s.recordLayout && final)
	if !empty && r.layout != nil {
		r.layout.finish(doc, s.spanCells, r, s.blankCode)
	}
	return r, rendered
}

func (t *boundRendering) assemble() {
	t.s.r, t.s.rendered = t.rendering(true)
}
