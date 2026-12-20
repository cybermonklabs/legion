package pmdoc

import (
	"bytes"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
)

type documentSpeller struct {
	doc       *Node
	spanCells int
	// written is each block of doc as asWritten writes it, read by every render of a block that
	// holds no candidate: asWritten walks every text of its block.
	written           []*Node
	recordLayout      bool
	notes             footnoteContext
	labels            footnoteLabelSet
	blocks            []*blockSpeller
	rendered          []int
	r                 *renderer
	writes            int
	baseWrites        int
	assemblies        int
	contextAssemblies int
	parts             []boundBlock
	blankCode         bool
	contextParts      []boundBlock
	browserOnly       bool
	fits              bool
	memo              *spellMemo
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
	s.writes++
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
	s.writes++
	r := &renderer{footnoteLabels: s.labels, bareEmptyCode: bare, spanBudget: s.spanCells, mode: renderSpelled, memo: s.memo}
	if s.recordLayout {
		r.layout = newLayout(len(s.doc.Children))
	}
	s.parts = make([]boundBlock, len(s.doc.Children))
	blank := false
	var markers listMarkers
	var written []*Node
	for index, block := range s.doc.Children {
		s.rendered[index] = -1
		s.parts[index].tree = s.written[index]
		s.parts[index].removed = true
		b := s.blocks[index]
		if b != nil && b.removed {
			continue
		}
		before, separator := markers, r.mark()
		if len(written) > 0 {
			r.writeSyntax("\n\n")
		}
		w := s.written[index]
		if b != nil {
			w = b.want
		}
		other := markers.next(markerClass(w))
		r.otherListMarker, r.topBlock = other, len(written)
		start := r.mark()
		r.wroteBlankEmptyCode = false
		if b == nil {
			r.rungs = nil
			r.topLevel(block, w)
		} else if err := b.spellAt(r, blockPlace{index: len(written), first: len(written) == 0, last: index == len(s.doc.Children)-1, notes: s.notes, start: start}); err != nil {
			return nil, nil, err
		}
		if r.err != nil {
			return nil, nil, r.err
		}
		if b != nil {
			if b.removed {
				r.reset(separator)
				markers = before
				continue
			}
			w = b.want
		}
		r.tops = append(r.tops, topRange{start.length, r.b.Len()})
		if r.layout != nil {
			r.layout.record(r, w, other, start.spans)
		}
		s.rendered[index] = len(written)
		s.parts[index] = boundBlock{
			bytes: r.b.Bytes()[start.length:], offsets: r.blockOffsets[start.offsets:], origin: start.length,
			tree: w, spans: start.spans, spent: start.spans - r.spanBudget,
			before: before, after: markers, blank: r.wroteBlankEmptyCode, safe: r.carriesNothingPastABlock(),
			first:  len(written) == 0,
			marker: other,
		}
		blank = blank || r.wroteBlankEmptyCode
		written = append(written, w)
	}
	r.wroteBlankEmptyCode = blank
	doc := &Node{Type: "doc", Attrs: s.doc.Attrs, Children: written}
	if len(written) == 0 || holdsOnlyAnEmptyParagraph(doc) {
		empty := &renderer{spanBudget: s.spanCells, tops: []topRange{{}}}
		if s.recordLayout {
			empty.layout = onlyAnEmptyParagraphLayout()
		}
		return empty, nil, nil
	}
	r.writeSyntax("\n")
	// An opening rule must not hide later blocks behind an attempted front-matter parse.
	if written[0].Type == "hr" {
		if front, _, _ := parseFrontmatterBlock(r.b.Bytes()); front != nil || holdsAContainerTheBrowserDrops(doc) {
			copy(r.b.Bytes(), "***")
		}
	}
	for index, at := range s.rendered {
		if at >= 0 {
			top := r.tops[at]
			s.parts[index].bytes = r.b.Bytes()[top.from:top.to]
		}
	}
	return r, doc, nil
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

type spellerState struct {
	nodes        []nodeRung
	blocks       []blockReading
	r            *renderer
	rendered     []int
	parts        []boundBlock
	blank        bool
	contextParts []boundBlock
	browserOnly  bool
}

type nodeRung struct {
	at    int
	bound bool
}

func (s *documentSpeller) save() spellerState {
	state := spellerState{r: s.r, rendered: slices.Clone(s.rendered), parts: slices.Clone(s.parts), blank: s.blankCode,
		contextParts: s.contextParts, browserOnly: s.browserOnly}
	for _, b := range s.blocks {
		if b == nil {
			continue
		}
		state.blocks = append(state.blocks, b.reading)
		for _, n := range b.nodes {
			state.nodes = append(state.nodes, nodeRung{n.at, n.bound})
		}
	}
	return state
}

func (s *documentSpeller) restore(state spellerState) {
	block, node := 0, 0
	s.r, s.rendered, s.parts, s.blankCode = state.r, state.rendered, state.parts, state.blank
	s.contextParts, s.browserOnly = state.contextParts, state.browserOnly
	for _, b := range s.blocks {
		if b == nil {
			continue
		}
		b.reading = state.blocks[block]
		block++
		for _, n := range b.nodes {
			n.at, n.bound = state.nodes[node].at, state.nodes[node].bound
			node++
		}
		b.build()
	}
}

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
	// document holds a blank block.
	gen   []int
	other []otherLength
}

type otherLength struct {
	gen, length int
	bare, held  bool
}

func newBoundRendering(s *documentSpeller) *boundRendering {
	size := len(s.parts) + 1
	t := &boundRendering{s: s, bare: s.r.bareEmptyCode, totals: boundTotals{
		bytes: make([]int, size), spans: make([]int, size), blocks: make([]int, size),
	}}
	t.context = slices.Clone(s.contextParts)
	if len(t.context) != len(s.parts) {
		t.context = make([]boundBlock, len(s.parts))
		for index := range t.context {
			t.context[index].removed = true
		}
	}
	t.different = make([]bool, len(s.parts))
	t.recorded = make([]bool, len(s.parts))
	if s.blankCode {
		t.gen = make([]int, len(s.parts))
		t.other = make([]otherLength, len(s.parts))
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
	}
	t.dirty = t.dirty || !sameBoundBytes(old, next) || old.first != next.first || old.marker != next.marker || old.spans != next.spans || old.tree.Type != next.tree.Type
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
	t.other[index] = otherLength{gen: t.gen[index], length: len(part.bytes), bare: !t.bare, held: true}
	return len(part.bytes), nil
}

// excess is how many bytes the rendering passes room by, its blank blocks written as the
// empty-code decision (emptyCode) writes them. Where no block holding a candidate is blank, the
// decision changes only the lengths of blank blocks, which hold no candidate, so it is made only
// where the two ways of writing them would act otherwise: one fits room and the other does not,
// or same reports that the two excesses take otherwise (a nil same, that they never do).
func (t *boundRendering) excess(room int, same func(low, high int) bool) (int, error) {
	if t.blankCandidates == 0 && t.dirty && t.s.blankCode && t.gen != nil {
		here := t.length()
		there := here
		for index, part := range t.s.parts {
			if part.blank && !part.removed {
				length, err := t.otherLength(index)
				if err != nil {
					return 0, err
				}
				there += length - len(part.bytes)
			}
		}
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
	b, w := s.blocks[index], s.written[index]
	if b != nil {
		if b.removed {
			return boundBlock{removed: true, tree: old.tree}, nil
		}
		w = b.want
	}
	rank := boundPrefix(t.totals.blocks, index)
	var before listMarkers
	if rank > 0 {
		before = s.parts[t.totals.block(rank-1)].after
	}
	markers := before
	other := markers.next(markerClass(w))
	spans := s.spanCells - boundPrefix(t.totals.spans, index)
	r := &renderer{footnoteLabels: s.labels, bareEmptyCode: t.bare, spanBudget: spans, mode: renderSpelled, otherListMarker: other, topBlock: rank, memo: s.memo}
	if rank > 0 {
		r.writeSyntax("\n\n")
	}
	start := r.mark()
	if b == nil {
		r.topLevel(s.doc.Children[index], w)
	} else {
		if err := b.spellAt(r, blockPlace{index: rank, first: rank == 0, last: index == len(s.blocks)-1, notes: s.notes, start: start}); err != nil {
			return boundBlock{}, err
		}
		if rawTitles {
			if err := b.restoreRawTitles(r, blockPlace{index: rank, first: rank == 0, last: index == len(s.blocks)-1, notes: s.notes, start: start}); err != nil {
				return boundBlock{}, err
			}
		}
		if b.removed {
			return boundBlock{removed: true, tree: old.tree}, nil
		}
		w = b.want
	}
	if r.err != nil {
		return boundBlock{}, r.err
	}
	blank := r.wroteBlankEmptyCode || t.bare && old.blank
	if blank {
		s.blankCode = true
	}
	return boundBlock{
		bytes: r.b.Bytes()[start.length:], offsets: r.blockOffsets, origin: start.length,
		tree: w, spans: spans, spent: spans - r.spanBudget, before: before, after: markers,
		first: rank == 0, blank: blank, marker: other, safe: r.carriesNothingPastABlock(),
	}, nil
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
		t.s.contextAssemblies++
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
	doc := &Node{Type: "doc", Attrs: s.doc.Attrs, Children: written}
	if len(written) == 0 || holdsOnlyAnEmptyParagraph(doc) {
		r = &renderer{spanBudget: s.spanCells, tops: []topRange{{}}}
		if s.recordLayout && final {
			r.layout = onlyAnEmptyParagraphLayout()
		}
		return r, rendered
	}
	r.wroteBlankEmptyCode = s.blankCode && !t.bare
	r.writeSyntax("\n")
	if written[0].Type == "hr" {
		if front, _, _ := parseFrontmatterBlock(r.b.Bytes()); front != nil || holdsAContainerTheBrowserDrops(doc) {
			copy(r.b.Bytes(), "***")
		}
	}
	if r.layout != nil {
		r.layout.finish(doc, s.spanCells, r, s.blankCode)
	}
	return r, rendered
}

func (t *boundRendering) assemble() {
	t.s.assemblies++
	t.s.r, t.s.rendered = t.rendering(true)
}

func (t *boundRendering) restoreRawTitles(room int) error {
	for index := len(t.s.blocks) - 1; index >= 0; index-- {
		if excess, err := t.excess(room, nil); err != nil || excess <= 0 {
			return err
		}
		b := t.s.blocks[index]
		if b == nil || b.removed {
			continue
		}
		for _, n := range b.nodes {
			if (n.kind == ladderLinkTitle || n.kind == ladderImageTitle) && !n.bound && n.rung() == rungReferences {
				if err := t.refreshWith(index, true); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

// fitCandidate is a node fit may take to its fallback, and the index of the block holding it.
type fitCandidate struct {
	block int
	node  *ladderNode
}

// takeStop is where fit's take stops for excess, moving no node: the first pass's next candidate,
// and, where that pass takes none, the second pass's place in later (pastFallbacks).
func takeStop(candidates []fitCandidate, fallback int, later []fitCandidate, excess int) [2]int {
	saved, took := 0, false
	for fallback < len(candidates) && saved < excess {
		n := candidates[fallback].node
		fallback++
		if _, moves := n.fallbackMove(); moves {
			saved += max(n.upper, 1)
			took = true
		}
	}
	if took {
		return [2]int{fallback, -1}
	}
	at := 0
	for ; at < len(later) && saved < excess; at++ {
		if n := later[at].node; n.movesPastFallback() {
			saved += max(n.upper, 1)
		}
	}
	return [2]int{fallback, at}
}

func (s *documentSpeller) fit(room int) (bool, error) {
	trial := newBoundRendering(s)
	if err := trial.restoreRawTitles(room); err != nil {
		return false, err
	}
	if excess, err := trial.excess(room, nil); err != nil || excess <= 0 {
		if err == nil {
			err = trial.emptyCode()
		}
		if err != nil {
			return false, err
		}
		trial.assemble()
		return true, nil
	}
	base, err := s.baseBytes(trial.blankCandidates > 0)
	if err != nil {
		return false, err
	}
	var candidates []fitCandidate
	for index := len(s.blocks) - 1; index >= 0; index-- {
		if b := s.blocks[index]; b != nil {
			for at := len(b.nodes) - 1; at >= 0; at-- {
				candidates = append(candidates, fitCandidate{index, b.nodes[at]})
			}
		}
	}
	fallback := 0
	later := slices.Clone(candidates)
	sameTake := func(low, high int) bool {
		return takeStop(candidates, fallback, later, low) == takeStop(candidates, fallback, later, high)
	}
	for {
		excess, err := trial.excess(room, sameTake)
		if err != nil {
			return false, err
		}
		if excess <= 0 {
			break
		}
		saved := 0
		var touched []int
		for fallback < len(candidates) && saved < excess {
			c := candidates[fallback]
			fallback++
			if c.node.toFallback() {
				c.node.bound = true
				saved += max(c.node.upper, 1)
				touched = appendBlock(touched, c.block)
			}
		}
		if len(touched) > 0 {
			if err := s.readBound(trial, touched, base); err != nil {
				return false, err
			}
			continue
		}
		stepped, err := s.pastFallbacks(trial, &later, base, room, excess)
		if err != nil || !stepped {
			return false, err
		}
	}
	if err := trial.emptyCode(); err != nil {
		return false, err
	}
	trial.assemble()
	return true, nil
}

// appendBlock is touched with the block at index, where it does not end with that block already:
// candidates come block by block, so a block's candidates are taken in a row.
func appendBlock(touched []int, index int) []int {
	if len(touched) == 0 || touched[len(touched)-1] != index {
		touched = append(touched, index)
	}
	return touched
}

// readBound writes again each touched block whose nodes the bound moved, shortens it to the
// release before's bytes for it (shorten), and writes it again for its next reading.
func (s *documentSpeller) readBound(trial *boundRendering, touched []int, base map[int]int) error {
	for _, index := range touched {
		s.blocks[index].build()
		if err := trial.refresh(index); err != nil {
			return err
		}
	}
	if err := trial.emptyCodeBetween(); err != nil {
		return err
	}
	if err := s.shorten(trial, touched, base); err != nil {
		return err
	}
	for _, index := range touched {
		s.blocks[index].reading = blockReading{}
		if err := trial.refresh(index); err != nil {
			return err
		}
	}
	return nil
}

// pastFallbacks steps nodes past their fallback, one rung each from the document's end, where
// every node took its fallback and the rendering still passes room: as many as their fallbacks'
// upper bounds (ladderNode.upper) say cover excess. A step past a fallback can save far more than
// that, so once the steps bring the rendering within room, the fewest of them, in their order, that
// do are found by halves and kept. It reports whether a node stepped.
func (s *documentSpeller) pastFallbacks(trial *boundRendering, later *[]fitCandidate, base map[int]int, room, excess int) (bool, error) {
	var steps []fitCandidate
	var touched []int
	for saved, at := 0, 0; at < len(*later) && saved < excess; at++ {
		if c := (*later)[at]; c.node.movesPastFallback() {
			steps = append(steps, c)
			saved += max(c.node.upper, 1)
			touched = appendBlock(touched, c.block)
		}
	}
	if len(steps) == 0 {
		return false, nil
	}
	var held []nodeRung
	for _, index := range touched {
		for _, n := range s.blocks[index].nodes {
			held = append(held, nodeRung{n.at, n.bound})
		}
	}
	apply := func(count int) (int, error) {
		at := 0
		for _, index := range touched {
			for _, n := range s.blocks[index].nodes {
				n.at, n.bound = held[at].at, held[at].bound
				at++
			}
		}
		for _, c := range steps[:count] {
			c.node.at++
			c.node.bound = true
		}
		if err := s.readBound(trial, touched, base); err != nil {
			return 0, err
		}
		return trial.excess(room, nil)
	}
	over, err := apply(len(steps))
	if err != nil {
		return false, err
	}
	if over <= 0 && len(steps) > 1 {
		fewer, enough, last := 0, len(steps), len(steps)
		for enough-fewer > 1 {
			last = (fewer + enough) / 2
			if over, err = apply(last); err != nil {
				return false, err
			}
			if over <= 0 {
				enough = last
			} else {
				fewer = last
			}
		}
		if last != enough {
			if _, err := apply(enough); err != nil {
				return false, err
			}
		}
	}
	kept := (*later)[:0]
	for _, c := range *later {
		if c.node.at < len(c.node.ladder)-1 {
			kept = append(kept, c)
		}
	}
	*later = kept
	return true, nil
}

// shorten steps on, from each touched block's end, the nodes the bound took (stepBound) until the
// block is no longer than the release before's bytes for it (base). The bytes a step saves are
// predicted (savedBy) without the escapes and padding the renderer writes around them, so a batch
// of steps can take more than the block needs: once a batch brings the block within those bytes,
// the fewest of its steps that do, in their order, are found by halves and kept.
func (s *documentSpeller) shorten(trial *boundRendering, touched []int, base map[int]int) error {
	for _, index := range touched {
		span, measured := base[index]
		if !measured {
			continue
		}
		b := s.blocks[index]
		read := func() error {
			b.build()
			if err := trial.refresh(index); err != nil {
				return err
			}
			return trial.emptyCodeBetween()
		}
		shortest, best := len(s.parts[index].bytes), b.rungs()
		for len(s.parts[index].bytes) > span {
			start := b.rungs()
			var steps []int
			for over := len(s.parts[index].bytes) - span; over > 0; {
				at, saved, ok := b.stepBound()
				if !ok {
					break
				}
				steps = append(steps, at)
				over -= max(saved, 1)
			}
			if len(steps) == 0 {
				break
			}
			if err := read(); err != nil {
				return err
			}
			if length := len(s.parts[index].bytes); length > span {
				if length < shortest {
					shortest, best = length, b.rungs()
				}
				continue
			}
			replay := func(count int) error {
				b.setRungs(start)
				for _, at := range steps[:count] {
					b.nodes[at].at++
				}
				return read()
			}
			fewer, enough, last := 0, len(steps), len(steps)
			for enough-fewer > 1 {
				last = (fewer + enough) / 2
				if err := replay(last); err != nil {
					return err
				}
				if len(s.parts[index].bytes) <= span {
					enough = last
				} else {
					fewer = last
				}
			}
			if last != enough {
				if err := replay(enough); err != nil {
					return err
				}
			}
			break
		}
		if len(s.parts[index].bytes) > shortest {
			b.setRungs(best)
			if err := read(); err != nil {
				return err
			}
		}
	}
	return nil
}

// stepBound steps one of the block's nodes the bound took one byte rung, from the block's end:
// each down to its removal first, then each between two texts to one space. It reports the node
// it stepped, the bytes the step is predicted to save (savedBy) and whether one stepped.
func (b *blockSpeller) stepBound() (int, int, bool) {
	for at := len(b.nodes) - 1; at >= 0; at-- {
		if n := b.nodes[at]; n.bound && n.at < n.removal() {
			saved := n.savedBy(n.at + 1)
			n.at++
			return at, saved, true
		}
	}
	for at := len(b.nodes) - 1; at >= 0; at-- {
		if n := b.nodes[at]; n.bound && n.at < len(n.ladder)-1 && n.ladder[len(n.ladder)-1] == rungSpace {
			saved := n.savedBy(n.at + 1)
			n.at++
			return at, saved, true
		}
	}
	return 0, 0, false
}

// baseBytes is the bytes the release before writes for each top-level block of the document as
// written, by its index (BaseBytesWithOffsets): a block's offsets are its id's, and a block with
// none but a typed block's, whose id its opening line writes, is weighed under one only this
// reading gives it. Only blocks holding a candidate are read, so the document is written again
// with its empty code blocks bare only where one of them wrote one with a line between its fences
// (blankCandidates).
func (s *documentSpeller) baseBytes(blankCandidates bool) (map[int]int, error) {
	children := slices.Clone(s.doc.Children)
	ids := make([]string, len(children))
	for index, block := range children {
		ids[index] = block.ID()
		if ids[index] != "" || IsTypedBlock(block.Type) {
			continue
		}
		ids[index] = "spell-measured-" + strconv.Itoa(index)
		copied := *block
		copied.Attrs = cloneAttrs(block.Attrs)
		copied.Attrs.BlockID = Some(ids[index])
		children[index] = &copied
	}
	tree := BaseForm.Tree(&Node{Type: "doc", Attrs: s.doc.Attrs, Children: children})
	if err := checkedDoc(tree, true); err != nil {
		return nil, err
	}
	r, err := writeDocumentDeciding(tree, maxSpanCells, false, renderBase, nil, blankCandidates)
	if err != nil {
		return nil, err
	}
	s.baseWrites++
	if r.bareEmptyCode {
		s.baseWrites++
	}
	spans := make(map[string]int, len(r.blockOffsets))
	for _, offset := range r.blockOffsets {
		if _, held := spans[offset.ID]; !held {
			spans[offset.ID] = offset.To - offset.From
		}
	}
	base := make(map[int]int, len(ids))
	for index, id := range ids {
		if span, held := spans[id]; held && id != "" {
			base[index] = span
		}
	}
	return base, nil
}

// spelling is the document as the speller stores it. With readBack, both parses read the whole
// rendering: ParseRendering's reading is the WrittenReadBack, and each block whose reading there
// runs past none of its bytes and that takes its last rung, or that read back on its own but not
// there, is the block that parse gives. A block that read back on its own but not there, and one
// whose bytes read otherwise and that is stored as its nodes' rungs write it, since its reading
// runs into a later block or no parse gives one, are each logged at Error and returned in missed:
// a case its own reading missed.
func (s *documentSpeller) spelling(readBack bool) (spelling DocumentSpelling, missed []int, err error) {
	markdown := s.r.b.String()
	spelling = DocumentSpelling{Losses: s.losses(), Rendered: true, Markdown: markdown, Offsets: s.r.blockOffsets, Layout: s.r.layout, Fits: s.fits}
	taken := map[int][]*Node{}
	if readBack {
		reading, err := s.readWhole(markdown)
		if err != nil {
			return DocumentSpelling{}, nil, err
		}
		spelling.ReadBack = WrittenReadBack{Markdown: markdown, Tree: reading.tree}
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

// wholeReading is a rendering read back whole in both parses, with each top-level block's start,
// and the blocks it rendered, as written, with their places.
type wholeReading struct {
	tree, written     *Node
	starts, lineFeeds []int
	read              *Node
	tops              []topRange
	lineFeedTops      []topRange
	nextNonempty      []int
}

func (s *documentSpeller) readWhole(markdown string) (*wholeReading, error) {
	reading := &wholeReading{tops: s.r.tops, lineFeedTops: s.r.tops}
	reading.nextNonempty = make([]int, len(s.r.tops))
	next := -1
	for index := len(s.r.tops) - 1; index >= 0; index-- {
		reading.nextNonempty[index] = next
		if top := s.r.tops[index]; top.to > top.from {
			next = index
		}
	}
	var children []*Node
	for index := range s.doc.Children {
		if s.rendered[index] < 0 {
			continue
		}
		w := s.written[index]
		if b := s.blocks[index]; b != nil {
			w = b.want
		}
		children = append(children, w)
	}
	if len(children) == 0 {
		children = []*Node{{Type: "paragraph"}}
	}
	reading.written = &Node{Type: "doc", Children: children}
	tree, starts, err := readBlockSource(renderingReader, markdown, readBackBudget())
	switch {
	case errors.Is(err, ErrSchema):
		return reading, nil
	case err != nil:
		return nil, err
	}
	ensureBlockIDs(tree, mintBlockID)
	reading.tree, reading.starts = tree, starts
	lineFed := markdown
	if strings.IndexByte(markdown, '\r') >= 0 {
		lineFed = LineFeeds(markdown)
		reading.lineFeedTops = lineFeedRanges(markdown, s.r.tops)
	}
	read, lineFeeds, err := readBlockSource(writtenReader, lineFed, NewWriteBudget())
	switch {
	case errors.Is(err, ErrSchema):
		reading.tree = nil
		return reading, nil
	case err != nil:
		return nil, err
	}
	reading.read, reading.lineFeeds = read, lineFeeds
	return reading, nil
}

// lineFeedRanges is tops, ranges in ascending order of markdown, as they stand in
// LineFeeds(markdown), which writes each CR LF as one line feed: each offset less the CR LF pairs
// that end before it, counted in one pass.
func lineFeedRanges(markdown string, tops []topRange) []topRange {
	moved := make([]topRange, len(tops))
	pairs, scanned := 0, 0
	at := func(offset int) int {
		for ; scanned+1 < offset; scanned++ {
			if markdown[scanned] == '\r' && markdown[scanned+1] == '\n' {
				pairs++
			}
		}
		return offset - pairs
	}
	for index, top := range tops {
		moved[index] = topRange{at(top.from), at(top.to)}
	}
	return moved
}

// block reports whether the at-th block rendered reads back as written in both whole readings,
// the blocks ParseRendering's gives for its bytes, and whether a reading runs past them into a
// later block.
func (reading *wholeReading) block(at int) (readsBack bool, parsed []*Node, crossing bool) {
	if reading.tree == nil {
		return false, nil, true
	}
	want := reading.written.Children[at]
	readsBack = true
	for pass, doc := range []*Node{reading.tree, reading.read} {
		starts, tops := reading.starts, reading.tops
		if pass == 1 {
			starts, tops = reading.lineFeeds, reading.lineFeedTops
		}
		sentinel := -1
		if next := reading.nextNonempty[at]; next >= 0 {
			sentinel = tops[next].from
		}
		verdict := judgeReading(want, doc, starts, tops[at].from, tops[at].to, -1)
		_, holdsSentinel := slices.BinarySearch(starts, sentinel)
		if sentinel >= 0 && !holdsSentinel {
			verdict.crossing, verdict.readsBack = true, false
		}
		readsBack = readsBack && verdict.readsBack
		crossing = crossing || verdict.crossing
		if pass == 0 {
			parsed = verdict.parsed
		}
	}
	return readsBack, parsed, crossing
}
