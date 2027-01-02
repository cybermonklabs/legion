package pmdoc

import (
	"errors"
	"iter"
	"math"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TextReading says that the Markdown of a document reads back as the document, and what that text
// makes. The zero value says nothing. A Layout holds the reading of the text it was made with, so
// that the next edit reads only the blocks it changes.
type TextReading struct {
	schema Schema
	counts textCounts
	known  bool
}

type textCounts struct {
	elements, nodes, cells int
}

// Known reports whether r says anything.
func (r TextReading) Known() bool { return r.known }

// Size is what MeasureDocument answers for markdown, the text that r is of.
func (r TextReading) Size(markdown string) DocumentSize {
	return DocumentSize{Bytes: len(markdown), Elements: r.counts.elements, Counted: true}
}

func countingBudget() *WriteBudget {
	budget := readBackBudget()
	budget.elements = newElementCount(math.MaxInt / nodeGuard)
	return budget
}

func countsOf(budget *WriteBudget) textCounts {
	return textCounts{elements: budget.elements.made, nodes: budget.elements.nodes, cells: budget.cells}
}

func readingOf(schema Schema, markdown string, counts textCounts) TextReading {
	if counts.nodes > nodeGuard*MaxDocumentElements || counts.cells > MaxTablePaddingCells || strings.ContainsAny(markdown, "\x00\r") {
		return TextReading{}
	}
	return TextReading{schema: schema, counts: counts, known: true}
}

func (c textCounts) replace(before, after textCounts) textCounts {
	return textCounts{
		elements: c.elements - before.elements + after.elements,
		nodes:    c.nodes - before.nodes + after.nodes,
		cells:    c.cells - before.cells + after.cells,
	}
}

// MeasureRendering is MeasureDocument for markdown, the rendering of doc. It reads the text into
// kept, so that RefuseMisreadStored of the same text reads nothing more.
func MeasureRendering(doc *Node, markdown string, kept *WrittenReadBack) DocumentSize {
	if read, err := readKept(doc, markdown, kept); err == nil && read.reading.Known() {
		return read.reading.Size(markdown)
	}
	return MeasureDocument(markdown)
}

// Reading is the reading that l holds of the text it was made with. The zero value says nothing.
func (l *Layout) Reading() TextReading {
	if l == nil {
		return TextReading{}
	}
	return l.reading
}

// WithReading is l with the reading of the text it was made with.
func (l *Layout) WithReading(reading TextReading) *Layout {
	if l == nil || !reading.Known() {
		return l
	}
	with := *l
	with.reading = reading
	return &with
}

// WithoutReading is l without a reading of the text it was made with.
func (l *Layout) WithoutReading() *Layout {
	if l == nil {
		return nil
	}
	without := *l
	without.reading = TextReading{}
	return &without
}

// ReadChanges reads the blocks of after that an edit of d changed, each with the next block on both
// sides, and answers what a read of the whole text would. Of a table it reads the header and the
// rows that the edit changed, and of a typed container its first, its last and its changed children.
// Blocks that refer to footnotes are read beside a short definition of each label that they name and
// the document defines elsewhere; an edit that adds, removes or repeats a label, or moves one to
// another changed place, says nothing here. runs is what RunsTo answers for the tree of after. kept
// is what ReadBacksOf answered for the edit, or nil: a part that an operation of the edit has read
// is not read again. The answer says nothing where kept holds the whole text read back, where the
// changed blocks cannot decide, where what it would read holds half of d's text or more, where the
// marker of a kept list turns with the list before it, and where one of them reads back otherwise.
// Only a read of the whole text answers then.
func (d *RenderedDocument) ReadChanges(after *RenderedDocument, runs []BlockRun, kept *WrittenReadBack) TextReading {
	if d.Layout == nil || after.Layout == nil || !d.Layout.reading.Known() || d.Layout.reading.schema != ServedSchema() || kept.holds(after.Markdown, ServedSchema()) {
		return TextReading{}
	}
	from, to := laidOutOf(d), laidOutOf(after)
	if from.readsAcrossBlocks() || to.readsAcrossBlocks() {
		return TextReading{}
	}
	places, ok := from.placesChangedTo(after.Tree.Children, runs, nil)
	if !ok || !keepsTextBetween(places, from, to) {
		return TextReading{}
	}
	old, next := make([]thinSpan, len(places)), make([]thinSpan, len(places))
	for index, place := range places {
		old[index], next[index] = place.spansIn(from, to)
	}
	free, fits := from.leftBelowHalf(slices.Values(old))
	if !fits {
		return TextReading{}
	}
	parts := make([]changedPart, len(places))
	for index := range places {
		parts[index] = changedPart{old: from.part(old[index]), next: to.part(next[index])}
	}
	marks := footnoteMarks{labels: from.layout.footnoteLabels()}
	besides, fits := marks.beside(parts, free)
	if !fits {
		return TextReading{}
	}
	var proven *provenBlocks
	if kept != nil {
		proven = kept.proven
	}
	counts := d.Layout.reading.counts
	for index, next := range besides {
		before, err := proven.part(parts[index].old.beside(next.standIns))
		if err != nil {
			return TextReading{}
		}
		after, err := proven.part(next)
		if err != nil || !readsAlike(asWritten(next.doc), after.back, skip{}) {
			return TextReading{}
		}
		counts = counts.replace(before.counts, after.counts)
	}
	return readingOf(d.Layout.reading.schema, after.Markdown, counts)
}

func (l *Layout) sharesFootnoteKeys() bool { return len(l.footnotes.keys) != len(l.footnoteLabels()) }

type laidOut struct {
	tree     *Node
	markdown string
	layout   *Layout
	offsets  []BlockOffset
	cuts     map[int]cutBlock
}

func laidOutOf(d *RenderedDocument) laidOut {
	return laidOut{d.Tree, d.Markdown, d.Layout, d.Offsets, map[int]cutBlock{}}
}

type blockSpan struct{ first, end int }

func (s blockSpan) empty() bool { return s.first == s.end }

// ReadsAcrossBlocks reports whether the text of d can read otherwise than its blocks do one by one:
// where d repeats a footnote's name, and where its text opens as front matter that it does not hold.
func (d *RenderedDocument) ReadsAcrossBlocks() bool {
	return d.Layout == nil || laidOutOf(d).readsAcrossBlocks()
}

func (d laidOut) readsAcrossBlocks() bool {
	if len(d.layout.ends) == 0 || len(d.tree.Children) != len(d.layout.ends) || d.layout.sharesFootnoteKeys() {
		return true
	}
	return opensAsFrontmatter(d.markdown, d.tree.Children[0])
}

func opensAsFrontmatter(markdown string, first *Node) bool {
	unmarked, _ := text.WithoutLeadingMark(markdown)
	return strings.HasPrefix(unmarked, "---") && first.Type != "frontmatter"
}

func (d laidOut) text(blocks blockSpan) string {
	if blocks.empty() {
		return ""
	}
	return d.markdown[d.layout.start(blocks.first):min(int(d.layout.ends[blocks.end-1])+1, len(d.markdown))]
}

func (d laidOut) block(index int) documentText {
	return documentText{doc: d.tree.Children[index], markdown: d.markdown[d.layout.start(index):d.layout.ends[index]]}
}

type thinSpan struct {
	blocks blockSpan
	thin   map[int][]int
}

func (d laidOut) part(span thinSpan) documentText {
	part := documentText{doc: documentPart(d.tree, span.blocks), markdown: strings.Join(d.pieces(span), ""), opens: span.blocks.first == 0}
	if len(span.thin) > 0 {
		part.doc.Children = slices.Clone(part.doc.Children)
	}
	for block, parts := range span.thin {
		part.doc.Children[block-span.blocks.first] = blockOfParts(d.tree.Children[block], parts)
	}
	return part
}

func (d laidOut) pieces(span thinSpan) (pieces []string) {
	if len(span.thin) == 0 {
		return []string{d.text(span.blocks)}
	}
	for block := span.blocks.first; block < span.blocks.end; block++ {
		if block > span.blocks.first {
			pieces = append(pieces, "\n\n")
		}
		if parts, found := span.thin[block]; found {
			cut := d.cut(block)
			for _, part := range parts {
				pieces = append(pieces, cut.piece(part))
			}
		} else {
			pieces = append(pieces, d.block(block).markdown)
		}
	}
	return append(pieces, "\n")
}

func (d laidOut) size(span thinSpan) (bytes int) {
	for _, piece := range d.pieces(span) {
		bytes += len(piece)
	}
	return bytes
}

type documentText struct {
	doc      *Node
	markdown string
	opens    bool
	standIns []string
}

func (d documentText) read() (partRead, error) {
	if d.markdown == "" {
		return partRead{}, nil
	}
	back, counts, err := readPart(d.markdown, d.opens, d.standIns)
	return partRead{back: back, counts: counts}, err
}

type changedPart struct{ old, next documentText }

func (d documentText) beside(labels []string) documentText {
	d.markdown, d.standIns = WithStandInDefinitions(d.markdown, labels), labels
	return d
}

func labelsBut(labels, own []string) []string {
	if len(own) == 0 {
		return labels
	}
	defined := make(map[string]bool, len(own))
	for _, label := range own {
		defined[label] = true
	}
	return slices.DeleteFunc(slices.Clone(labels), func(label string) bool { return defined[label] })
}

type changedPlace struct {
	changedWindow
	parted []partedBlock
}

type partedBlock struct {
	was, now int
	nodeParts
}

func changedPlaces(before, after []*Node, runs []BlockRun, reads *NodeReads) ([]changedPlace, bool) {
	were, are := markersOf{blocks: before}, markersOf{blocks: after}
	changed, ok := changedSpans(runs, len(before), len(after), func(was, now blockSpan) bool {
		if (was.first == 0) != (now.first == 0) && isWrittenOtherwiseFirst(after[now.first]) {
			return false
		}
		old, next := were.before(was.first), are.before(now.first)
		for index := now.first; index < now.end && old != next; index++ {
			if class := writtenClass(after[index]); old.next(class) != next.next(class) {
				return false
			}
		}
		return true
	})
	if !ok {
		return nil, false
	}
	windows := withNeighbours(changed, len(after), func(block int) bool { return writtenClass(after[block]) != blockEmptyParagraph })
	places := make([]changedPlace, len(windows))
	for index, window := range windows {
		places[index] = changedPlace{window, partedBlocks(window, before, after, reads)}
	}
	return places, true
}

func (d laidOut) placesChangedTo(after []*Node, runs []BlockRun, reads *NodeReads) ([]changedPlace, bool) {
	places, ok := changedPlaces(d.tree.Children, after, runs, reads)
	if !ok {
		return nil, false
	}
	for index := range places {
		place := &places[index]
		if !slices.Equal(reads.definitions(d.tree.Children[place.old.first:place.old.end]), reads.definitions(after[place.next.first:place.next.end])) {
			return nil, false
		}
		cut := place.parted[:0]
		for _, parted := range place.parted {
			if d.cut(parted.was).ends != nil {
				cut = append(cut, parted)
			}
		}
		place.parted = cut
	}
	return places, true
}

func (c changedPlace) oldSpan() thinSpan {
	span := thinSpan{blocks: c.old, thin: map[int][]int{}}
	for _, parted := range c.parted {
		span.thin[parted.was] = parted.old
	}
	return span
}

func (c changedPlace) spansIn(from, to laidOut) (old, next thinSpan) {
	old, next = thinSpan{c.old, map[int][]int{}}, thinSpan{c.next, map[int][]int{}}
	for _, parted := range c.parted {
		if parted.leavesTheRest(from, to) {
			old.thin[parted.was], next.thin[parted.now] = parted.old, parted.next
		}
	}
	return old, next
}

func (c changedPlace) blocksRead(after *Node) *Node {
	part := documentPart(after, c.next)
	if len(c.parted) > 0 {
		part.Children = slices.Clone(part.Children)
	}
	for _, parted := range c.parted {
		part.Children[parted.now-c.next.first] = parted.alone
	}
	return part
}

func keepsTextBetween(places []changedPlace, from, to laidOut) bool {
	old, next := 0, 0
	for index := range len(places) + 1 {
		place := changedWindow{blockSpan{first: len(from.tree.Children)}, blockSpan{first: len(to.tree.Children)}}
		if index < len(places) {
			place = places[index].changedWindow
		}
		if from.text(blockSpan{old, place.old.first}) != to.text(blockSpan{next, place.next.first}) {
			return false
		}
		old, next = place.old.end, place.next.end
	}
	return true
}

func partedBlocks(window changedWindow, before, after []*Node, reads *NodeReads) []partedBlock {
	places := map[string]int{}
	for block := window.old.first; block < window.old.end; block++ {
		if ReadsInParts(before[block]) {
			places[before[block].ID()] = block
		}
	}
	var parted []partedBlock
	for block := window.next.first; block < window.next.end && len(places) > 0; block++ {
		was, found := places[after[block].ID()]
		if !found || !ReadsInParts(after[block]) {
			continue
		}
		delete(places, after[block].ID())
		if parts := reads.besides(before[was], after[block]); parts.ok {
			parted = append(parted, partedBlock{was, block, parts.nodeParts})
		}
	}
	return parted
}

// ReadsInParts says whether an edit can read a part of block for the whole of it: some rows of a
// table, or some children of a typed container (ReadBackBlockPair).
func ReadsInParts(block *Node) bool {
	_, typed := typedBlock(block.Type)
	return typed || block.Type == "table"
}

func partsToRead(before, after *Node, reads *NodeReads) (old, next []int, ok bool) {
	if after.Type == "table" {
		was, now, ok := unchangedRows(before, after, reads)
		if !ok {
			return nil, nil, false
		}
		old, next = rowsToCompare(was, now)
		return slices.Insert(old, 0, 0), slices.Insert(next, 0, 0), true
	}
	old, next, ok = childrenToRead(before, after)
	return old, next, ok && len(next) < len(after.Children)
}

func blockOfParts(block *Node, parts []int) *Node {
	small := *block
	small.Children = make([]*Node, len(parts))
	for index, part := range parts {
		small.Children[index] = block.Children[part]
	}
	return &small
}

type cutBlock struct {
	markdown string
	from     int
	ends     []int
}

func (c cutBlock) piece(part int) string {
	if part == 0 {
		return c.markdown[c.from:c.ends[0]]
	}
	return c.markdown[c.ends[part-1]:c.ends[part]]
}

func (d laidOut) cut(block int) cutBlock {
	if cut, held := d.cuts[block]; held {
		return cut
	}
	cut := cutBlock{markdown: d.markdown, from: d.layout.start(block)}
	if node, to := d.tree.Children[block], int(d.layout.ends[block]); node.Type == "table" {
		cut.ends = rowEnds(d.markdown, cut.from, to, len(node.Children))
	} else {
		cut.ends = d.childEnds(cut.from, to, node.Children)
	}
	d.cuts[block] = cut
	return cut
}

func (p partedBlock) leavesTheRest(from, to laidOut) bool {
	was, now := from.cut(p.was), to.cut(p.now)
	if now.ends == nil {
		return false
	}
	old, next := p.old, p.next
	for at, stays := 0, 0; ; at, stays = at+1, stays+1 {
		for len(old) > 0 && old[0] == at {
			at, old = at+1, old[1:]
		}
		for len(next) > 0 && next[0] == stays {
			stays, next = stays+1, next[1:]
		}
		if at == len(was.ends) || stays == len(now.ends) {
			return at == len(was.ends) && stays == len(now.ends)
		}
		if was.piece(at) != now.piece(stays) {
			return false
		}
	}
}

var errStandInsRead = errors.New("the definitions that stand in for the rest of the document read back otherwise")

func readPart(markdown string, opensDocument bool, standIns []string) (*Node, textCounts, error) {
	leading := keepLeadingMark
	if opensDocument {
		leading = dropLeadingMark
	}
	countPartRead(len(markdown))
	budget := countingBudget()
	back, err := parseMarkdown(blockReader, markdown, fromStart, leading, opensDocument, "", budget, nil)
	if err != nil {
		return nil, textCounts{}, err
	}
	if !cutStandIns(back, standIns) {
		return nil, textCounts{}, errStandInsRead
	}
	ensureBlockIDs(back, MintBlockID)
	return back, countsOf(budget), nil
}

func cutStandIns(doc *Node, labels []string) bool {
	kept := len(doc.Children) - len(labels)
	if kept < 0 {
		return false
	}
	for index, label := range labels {
		stand := doc.Children[kept+index]
		if stand.Type != "footnote_definition" || attrsOf[FootnoteAttrs](stand.Attrs.Core).Label.Value() != label || TextContent(stand) != standInDefinitionText {
			return false
		}
	}
	doc.Children = slices.Delete(doc.Children, kept, len(doc.Children))
	return true
}

type changedWindow struct{ old, next blockSpan }

func (d laidOut) leftBelowHalf(old iter.Seq[thinSpan]) (free int, fits bool) {
	free = (len(d.markdown)+1)/2 - 1
	for span := range old {
		free -= d.size(span)
	}
	return free, free >= 0
}

func withNeighbours(changed []changedWindow, blocks int, writes func(block int) bool) []changedWindow {
	var windows []changedWindow
	kept := 0
	for index, window := range changed {
		following := blocks
		if index+1 < len(changed) {
			following = changed[index+1].next.first
		}
		end := window.next.end
		for window.next.first > kept {
			window.old.first, window.next.first = window.old.first-1, window.next.first-1
			if writes(window.next.first) {
				break
			}
		}
		for window.next.end < following {
			window.old.end, window.next.end = window.old.end+1, window.next.end+1
			if writes(window.next.end - 1) {
				break
			}
		}
		kept = end
		if last := len(windows) - 1; last >= 0 && window.next.first < windows[last].next.end {
			windows[last].old.end, windows[last].next.end = window.old.end, window.next.end
			continue
		}
		windows = append(windows, window)
	}
	return windows
}

func changedSpans(runs []BlockRun, before, after int, stays func(was, now blockSpan) bool) ([]changedWindow, bool) {
	var changed []changedWindow
	old, next, open := 0, 0, false
	for _, run := range runs {
		was, now := blockSpan{old, old}, blockSpan{next, next}
		if run.Edit != BlockInserted {
			was.end += run.Blocks
		}
		if run.Edit != BlockDeleted {
			now.end += run.Blocks
		}
		if was.end > before || now.end > after {
			return nil, false
		}
		old, next = was.end, now.end
		switch {
		case run.Edit == BlockKept:
			if !stays(was, now) {
				return nil, false
			}
			open = false
		case open:
			last := &changed[len(changed)-1]
			last.old.end, last.next.end = old, next
		default:
			changed = append(changed, changedWindow{was, now})
			open = true
		}
	}
	return changed, old == before && next == after
}
