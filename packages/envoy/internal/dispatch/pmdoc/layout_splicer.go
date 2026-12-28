package pmdoc

import (
	"math"
	"slices"
)

// One splice under way (splicer): the kept blocks it copies with what the layout keeps of them, and
// the blocks it renders and records through the one record writer a whole render records with
// (Layout.appendRendered).

// splicer is one Splice under way: the old rendering, the old offsets of the old blocks it has not
// taken yet, the renderer writing the new markdown and recording the new offsets, the new layout so
// far, the list markers of the new blocks so far, and what one pass over the runs read of the
// change (readChange).
type splicer struct {
	l        *Layout
	markdown string
	offsets  []BlockOffset
	read     func(index int) (*Node, error)
	r        *renderer
	next     *Layout
	// old is the old layout's records and records the new layout's, both nil where the old
	// layout's records are not measured (MeasureBlocks): the splice then reads and writes none, and
	// the new layout's are measured by the first read that needs them.
	old, records *blockRecords
	// partial is the new layout's totals where the old layout is an edit's copy holding totals
	// (WithDocumentTotals): the old totals less the blocks the change replaces or deletes, to which
	// the splice adds the record of each block it renders (measure) and the change in the record of
	// a kept block whose place as the document's first changed (carry). It is nil otherwise, and
	// where a room's splice cannot keep it exact; an agent edit's splice declines there.
	partial *partialRecords
	// census is the new layout's carry census, which shares the old layout's while the splice may
	// (sharedBlockRecords), where the old layout's records are not measured and it holds one
	// (renderer.blocks): a kept block keeps its unit (carry), and each rendered block takes the
	// one read off the writing the splice makes (measure). censused says the splice keeps one.
	census       sharedBlockRecords[blockCarryUnit]
	taskIDs      sharedBlockRecords[blockTaskIDs]
	taskContext  SchemaContext
	changedBytes bool
	censused     bool
	markers      listMarkers
	// touched is the blocks the change changed or inserted, in document order, and at is how
	// many of them the splice has taken.
	touched []touchedBlock
	at      int
	// moved is the kept blocks whose place as the document's first the change changed, with the
	// flags they carry there (movedFirstBlock): the old first block and the new one, so two at
	// the most.
	moved []movedFirstBlock
	// rendered is the index in the new document of each block the splice rendered beyond those
	// (G5), ascending.
	rendered []int
	// agent says this splice is an agent edit's, which declines a document holding a block the
	// narrowed rule flags (AgentSplice).
	agent bool
	// cause is why the splice declined, "" while it has not.
	cause string
	// footnotes is the new document's footnote labels as its readers take them, the set every
	// block it renders escapes against and the keys every block it measures reads its calls
	// against: the ones the old layout holds where the change leaves every definition alone
	// (spliceChange.labelsKept), which is the same document's, and the new labels' own
	// otherwise. The new layout takes them, so no later reader of it keys them again.
	footnotes layoutFootnotes
	// keptLabels says the new layout took the old one's label records whole, since the change
	// leaves every definition alone and moves no block's index (blocksKeepTheirIndexes): the
	// splice writes none of them, and atLabels is unread.
	keptLabels bool
	// keptSources says the new layout took the old one's source records whole, since the change
	// moves no block's index (blocksKeepTheirIndexes): the splice writes none of them unless a
	// block it renders defines other labels by its own parse than its old block did
	// (sourcesChanged), where it rebuilds them from ownSources, the rendered blocks' own records,
	// and the old ones of every block not among renderedBlocks (rebuiltSources).
	keptSources    bool
	sourcesChanged bool
	ownSources     []blockLabels
	renderedBlocks []int32
	// stored and carryUnits are the new layout's stored readings and carry units, which share the
	// old layout's while the splice may (sharedBlockRecords).
	stored     sharedBlockRecords[blockStored]
	carryUnits sharedBlockRecords[blockCarryUnit]
	// atLabels is how far the splice has read the old layout's labels while it carries its kept
	// blocks (splicer.carry), which it carries in document order.
	atLabels         int
	atCharges        int
	atMoved          int
	atElements       int
	atQuestions      int
	atCarried        int
	atAskAttributes  int
	atCheckMarks     int
	atRerenderLabels int
	atSources        int
	atMarked         int
	// decide is each block of the new document the writer rule marks whose narrowed flag the
	// splice decides once every byte of it is written (declinesAt): each such block it renders,
	// with its node as written, and each kept one whose place as the first it changed, or whose
	// follower it changed, with no node, which the splice reads then. pending is the new index of
	// the last kept block the writer rule marks whose follower the splice has not written yet, -1
	// where there is none, with its old index (splicer.follow).
	decide     []blockMarked
	pending    int
	pendingOld int
	// scan is what the readers of the document's text carry into the next block the splice
	// writes (blockCarry): the fence open where it begins and whether the document's front
	// matter is still open there. The splice keeps what the layout recorded for the blocks it
	// keeps while it stands where that render stood, and reads a block again where a block it
	// rendered left another state behind (carryScan).
	scan blockCarry
}

// follow takes the next block of the new document, old block old kept where old is not -1 and a
// rendered block otherwise, empty where its rendering is no byte, as the follower of the pending
// kept block the writer rule marks: the block right after it in the old document keeps it
// pending past an empty one and settles it past any other, since its follower is the one it had,
// and any other block makes its narrowed flag one the splice decides again.
func (s *splicer) follow(old int, empty bool) {
	if s.pending < 0 {
		return
	}
	if old >= 0 && old == s.pendingOld+1 {
		if empty {
			s.pendingOld = old
			return
		}
		s.pending = -1
		return
	}
	s.decide = append(s.decide, blockMarked{block: int32(s.pending)})
	s.pending = -1
}

// sourcesFrom is the labels old block old defines as its parse spells them (Layout.sources), read
// through a cursor, since the splice asks for them in document order.
func (s *splicer) sourcesFrom(old int) []string {
	for s.atSources < len(s.l.sources) && s.l.sources[s.atSources].block < int32(old) {
		s.atSources++
	}
	if s.atSources < len(s.l.sources) && s.l.sources[s.atSources].block == int32(old) {
		return s.l.sources[s.atSources].labels
	}
	return nil
}

// takeBlock is the records of old block old, read through the cursor at: it passes the records
// of every block before old, answers old's own and leaves at past them. records are in block
// order, the order a splice carries its kept blocks in.
func takeBlock[T any](records []T, at *int, block func(T) int32, old int) []T {
	for *at < len(records) && block(records[*at]) < int32(old) {
		*at++
	}
	from := *at
	for *at < len(records) && block(records[*at]) == int32(old) {
		*at++
	}
	return records[from:*at]
}

// sharedBlockRecords is one of the measured records a splice files into the new layout's (next):
// entries in block order for the blocks that hold one, block naming an entry's block. While no
// block index moves and no run touches a block holding an entry (keep), next is the old layout's
// slice (old) itself, which neither layout writes; a rendered block that files an entry, or a list
// rendered again for its marker, first copies the entries before it (unshare). Otherwise the
// splice files each kept block's entries again under its new index, read through the cursor at in
// document order (take).
type sharedBlockRecords[T any] struct {
	old   []T
	next  *[]T
	block func(T) int32
	kept  bool
	at    int
}

// keep starts the splice's entries: old itself where keepIndexes says no block index moves and no
// run touches a block holding an entry (runsTouchSorted), and an empty slice with old's room
// otherwise.
func (s *sharedBlockRecords[T]) keep(runs []BlockRun, keepIndexes bool) {
	s.kept = keepIndexes && len(s.old) > 0 && !runsTouchSorted(runs, s.old, s.block)
	switch {
	case s.kept:
		*s.next = s.old
	case len(s.old) > 0:
		*s.next = make([]T, 0, len(s.old))
	}
}

// unshare copies the old entries of the blocks before block before into a slice of the splice's
// own, which it files the rest in, where next still shares old.
func (s *sharedBlockRecords[T]) unshare(before int) {
	if !s.kept {
		return
	}
	s.kept = false
	at, _ := slices.BinarySearchFunc(s.old, int32(before), func(record T, target int32) int {
		return int(s.block(record) - target)
	})
	dst := make([]T, at, len(s.old)+1)
	copy(dst, s.old[:at])
	*s.next = dst
	s.at = at
}

// take is old block old's entries, for the splice to file under the block's new index (takeBlock):
// none where next shares old, which holds them already.
func (s *sharedBlockRecords[T]) take(old int) []T {
	if s.kept {
		return nil
	}
	return takeBlock(s.old, &s.at, s.block, old)
}

func (s *sharedBlockRecords[T]) finish() {
	if len(*s.next) == 0 {
		*s.next = nil
	}
}

// touchedBlock keeps each written tree beside its block, so rendering needs no second projection
// of the block.
type touchedBlock struct {
	node, written *Node
	labels        []string
}

// decline records why the splice declined and answers false, the answer every step of it gives
// for a decline.
func (s *splicer) decline(cause string) bool {
	s.cause = cause
	return false
}

// takeTouched is the next block the change changed or inserted, in document order.
func (s *splicer) takeTouched() touchedBlock {
	block := s.touched[s.at]
	s.at++
	return block
}

func (s *splicer) separate() {
	if len(s.next.ends) > 0 {
		s.r.b.WriteString("\n\n")
	}
}

// takeOffsets takes the old offsets of old blocks [from, to) from those not taken yet: every one
// that starts no later than the blocks end, each of which must lie inside them (G0).
func (s *splicer) takeOffsets(from, to int) ([]BlockOffset, bool) {
	start, end := s.l.start(from), int(s.l.ends[to-1])
	count := 0
	for count < len(s.offsets) && s.offsets[count].From <= end {
		if offset := s.offsets[count]; offset.From < start || offset.To < offset.From || offset.To > end {
			return nil, false
		}
		count++
	}
	taken := s.offsets[:count]
	s.offsets = s.offsets[count:]
	return taken, true
}

// keep writes old blocks [from, to) into the new document: the stretches the change leaves as they
// are as their old bytes, and rendered again every block whose other-list-marker flag the change
// flips, with the marker its place now gives it (G5), and every block whose leading U+FEFF its new
// place spells otherwise (G10).
func (s *splicer) keep(from, to int) bool {
	for from < to {
		markers, end := s.markers, from
		for end < to {
			if s.l.leadingMarkMoves(s.markdown, end, len(s.next.ends)+end-from) {
				break
			}
			flags, ahead := s.l.flags[end], markers
			if ahead.next(flags&blockMarkerClass) != (flags&blockOtherListMarker != 0) {
				break
			}
			markers, end = ahead, end+1
		}
		if end > from {
			if !s.keepRun(from, end) {
				return false
			}
			s.markers = markers
		}
		if end < to {
			if !s.rerender(end) {
				return false
			}
			end++
		}
		from = end
	}
	return true
}

// keepRun writes old blocks [from, to), unchanged, into the new document: their bytes, their flags,
// their ends, the per-block values the layout keeps of them and their offsets, each moved by as
// many bytes as their start moved. Each keeps its recorded other-list-marker flag, which keep made
// sure the change leaves as it was (G5).
func (s *splicer) keepRun(from, to int) bool {
	s.separate()
	start := s.l.start(from)
	shift := s.r.b.Len() - start
	s.r.b.WriteString(s.markdown[start:s.l.ends[to-1]])
	if uint64(s.r.b.Len()) > math.MaxUint32 {
		return s.decline(causeNotSpliceable)
	}
	for index := from; index < to; index++ {
		at := len(s.next.ends)
		flags := s.keptFlags(index, at)
		if s.agent && flags&blockVerbatimText != 0 {
			// The change made this block no longer the document's first, where its front
			// matter writes markdown that reads otherwise (G9).
			return s.decline(causeFirstBlockChanged)
		}
		s.next.ends = append(s.next.ends, uint32(int(s.l.ends[index])+shift))
		s.next.flags = append(s.next.flags, flags)
		if charge := s.charge(index); charge > 0 {
			s.next.charges = append(s.next.charges, blockCharge{block: int32(at), cells: int32(charge)})
		}
		if !s.carry(index, s.markdown[s.l.start(index):s.l.ends[index]]) {
			return false
		}
	}
	taken, ok := s.takeOffsets(from, to)
	if !ok {
		return s.decline(causeNotSpliceable)
	}
	for _, offset := range taken {
		offset.From += shift
		offset.To += shift
		s.r.blockOffsets = append(s.r.blockOffsets, offset)
	}
	return true
}

// keptFlags is the flags old block old carries at index, its place in the new document: the ones
// the layout recorded for it, or the ones read anew where the change made it the document's first
// or left it no longer first (movedFirstBlock).
func (s *splicer) keptFlags(old, index int) blockFlags {
	for s.atMoved < len(s.moved) && s.moved[s.atMoved].index < index {
		s.atMoved++
	}
	if s.atMoved < len(s.moved) && s.moved[s.atMoved].index == index {
		return s.moved[s.atMoved].flags
	}
	return s.l.flags[old]
}

// charge reads span charges in old-block order, skipping deleted and replaced entries.
func (s *splicer) charge(index int) int {
	for s.atCharges < len(s.l.charges) && s.l.charges[s.atCharges].block < int32(index) {
		s.atCharges++
	}
	if s.atCharges < len(s.l.charges) && s.l.charges[s.atCharges].block == int32(index) {
		return int(s.l.charges[s.atCharges].cells)
	}
	return 0
}

// rerender reads old block old, which the change left as it was, and renders it again: the change
// flipped its other-list-marker flag, so its list writes the other marker (G5), or moved it into
// the first place or out of it with a U+FEFF its new place spells otherwise (G10). The answer
// reports it among the blocks rendered beyond the change's own.
func (s *splicer) rerender(old int) bool {
	s.stored.unshare(old)
	s.carryUnits.unshare(old)
	s.census.unshare(old)
	s.taskIDs.unshare(old)
	index := len(s.next.ends)
	node, err := s.read(index)
	if err != nil || node == nil {
		return s.decline(causeBlockRefused)
	}
	labels, at := s.l.labelsFrom(s.atRerenderLabels, old)
	s.atRerenderLabels = at
	s.rendered = append(s.rendered, index)
	written := asWritten(node)
	if s.partial != nil {
		// The splice renders this kept block again (measure adds its new record to the totals), so
		// its record as the old layout held it is taken away first, measured from its old bytes:
		// the totals' kept share counted it as kept. Its old readings are kept for the stored
		// verdict, which the old layout holds no record of them for.
		oldBlock := s.r.manifest.measureOneBlock(old, written, s.markdown[s.l.start(old):s.l.ends[old]], s.footnotes.keys)
		s.partial.totals.add(oldBlock, s.l.writtenAt(old), -1)
		if oldBlock.stored.nonEmpty() {
			oldBlock.stored.block = int32(old)
			s.partial.rerendered = append(s.partial.rerendered, oldBlock.stored)
		}
	}
	return s.render(touchedBlock{node: node, written: written, labels: labels}, old)
}

// render writes block, the new document's next block, which stands for old block old, or for no
// old block where old is -1 (G3, G4, G6, G7, G8, G9). The renderer records the offsets of the
// blocks it identifies as it writes them. A block the writer rule marks takes its narrowed flag
// once the block after it is written too (splicer.decide), a front-matter node by its place.
func (s *splicer) render(block touchedBlock, old int) bool {
	index := len(s.next.ends)
	s.follow(-1, false)
	s.separate()
	node, written := block.node, block.written
	r := s.r
	if !r.manifest.isBlockNodeType(node.Type) || r.manifest.validateNode(node, 1) != nil {
		return s.decline(causeBlockRefused)
	}
	if index == 0 && node.Type == "hr" {
		return s.decline(causeRuleFirst)
	}
	if index == 0 && written.Type == "frontmatter" && !closedFrontMatter(written) {
		// A first block that opens front matter its own bytes leave open makes a document no
		// splice continues (finish).
		return s.decline(verbatimTextCause)
	}
	class := markerClass(written)
	other := s.markers.next(class)
	if old >= 0 {
		if _, ok := s.takeOffsets(old, old+1); !ok {
			return s.decline(causeNotSpliceable)
		}
	}
	r.otherListMarker = other
	// The budget the block's own spans held in the old rendering is the budget's again, so that
	// it writes here what a whole render of the new document writes there (G6).
	charge := 0
	if old >= 0 {
		charge = s.charge(old)
		r.spanBudget += charge
	}
	spans := r.spanBudget
	start := r.b.Len()
	r.breakLineHTML = htmlOnBreakLines(node, written)
	if s.records != nil || s.censused {
		// The block's carry unit is read off this writing (splicer.measure).
		r.beginCarryBlock()
	}
	r.block(written, "")
	switch {
	case r.err != nil || !r.carriesNothingPastABlock() || uint64(r.b.Len()) > math.MaxUint32:
		return s.decline(causeBlockRefused)
	case r.wroteBlankEmptyCode:
		return s.decline(causeBlankEmptyCode)
	case r.spansCutShort:
		return s.decline(causeSpansPastTheBudget)
	}
	flags := s.r.manifest.renderedFlags(written, other)
	marked := VerbatimTextCause(written, index == 0) != ""
	if marked && written.Type == "frontmatter" {
		// A front-matter node after another block writes `---`, which reads there as a rule.
		if s.agent {
			return s.decline(verbatimTextCause)
		}
		flags |= blockVerbatimText
	}
	if holdsFootnoteDefinition(written) {
		flags |= blockHoldsFootnoteDefinition
	}
	if len(block.labels) > 0 && !s.keptLabels {
		s.next.labels = append(s.next.labels, blockLabels{block: int32(index), labels: block.labels})
	}
	s.next.spanCells -= charge
	cells := spans - r.spanBudget
	if cells > 0 {
		s.next.spanCells += cells
	}
	s.next.appendRendered(flags, r.b.Len(), cells)
	own := s.measure(written, node, start)
	if !s.changedBytes && old >= 0 && own != s.markdown[s.l.start(old):s.l.ends[old]] {
		s.changedBytes = true
	}
	s.recordTaskIDs(index, own)
	// The block's own parse defines the labels it defined, or others the splice records under it,
	// which leaves the new layout's source records its own (G4).
	sources := s.r.manifest.sourceLabelsAt(own, index == 0)
	if !slices.Equal(sources, s.l.sourcesOf(old)) {
		s.sourcesChanged = true
	}
	switch {
	case s.keptSources:
		s.renderedBlocks = append(s.renderedBlocks, int32(index))
		if len(sources) > 0 {
			s.ownSources = append(s.ownSources, blockLabels{block: int32(index), labels: sources})
		}
	case len(sources) > 0:
		s.next.sources = append(s.next.sources, blockLabels{block: int32(index), labels: sources})
	}
	if marked && written.Type != "frontmatter" {
		s.next.marked = append(s.next.marked, int32(index))
		s.decide = append(s.decide, blockMarked{block: int32(index), node: written})
	}
	return true
}

// rebuiltSources is the new layout's source records where the splice took the old ones whole
// (keptSources) and a block it rendered defines other labels by its own parse than its old block
// did: every block keeps its index, so the old record of each block the splice did not render
// stands, and each rendered block's own replaces its old one.
func (s *splicer) rebuiltSources() []blockLabels {
	sources := make([]blockLabels, 0, len(s.l.sources)+len(s.ownSources))
	own, rendered := 0, 0
	for _, kept := range s.l.sources {
		for own < len(s.ownSources) && s.ownSources[own].block < kept.block {
			sources = append(sources, s.ownSources[own])
			own++
		}
		for rendered < len(s.renderedBlocks) && s.renderedBlocks[rendered] < kept.block {
			rendered++
		}
		if rendered < len(s.renderedBlocks) && s.renderedBlocks[rendered] == kept.block {
			continue
		}
		sources = append(sources, kept)
	}
	return append(sources, s.ownSources[own:]...)
}

// measure records what the splice measured of the block it has just written, as written and as
// the tree holds it (source), whose bytes start at start, where the old layout's records are
// measured: the record, the uncreatable elements, the question blocks and the carried state
// MeasureBlocks records for it (appendMeasured), and its carry unit, read off the writing the
// splice has just made (carryUnitOf, recording begun in splicer.render), as MeasureBlocks reads
// it off its own (readsItsBytes). It answers those bytes. The labels a rendered block defines are
// recorded where it is rendered (splicer.render).
func (s *splicer) measure(written, source *Node, start int) string {
	own := string(s.r.b.Bytes()[start:])
	index := len(s.next.ends) - 1
	if s.records == nil {
		if s.partial != nil {
			block := s.r.manifest.measureOneBlock(index, written, own, s.footnotes.keys)
			s.partial.totals.add(block, s.next.flags[index]&blockEmptyParagraph == 0, 1)
			s.partial.blocks[index] = block
		}
		if s.censused {
			if unit := carryUnitOf(index, written, source, s.r, own); unit != nil {
				s.census.unshare(index)
				*s.census.next = append(*s.census.next, blockCarryUnit{block: int32(index), unit: unit})
			}
		}
		return own
	}
	var stored blockStored
	stored, s.scan = s.r.manifest.appendMeasured(s.records, index, written, own, s.footnotes.keys, s.scan)
	if stored.nonEmpty() {
		s.stored.unshare(index)
		s.records.appendStored(index, stored)
	}
	if unit := carryUnitOf(index, written, source, s.r, own); unit != nil {
		s.carryUnits.unshare(index)
		s.records.carryUnits = append(s.records.carryUnits, blockCarryUnit{block: int32(index), unit: unit})
	}
	return own
}

// carry takes old block old's labels and narrowed-rule node into the new layout, and its records
// where the old layout's are measured (carryRecords), under the index the new document gives the
// block, markdown being the block's own bytes. A kept block the writer rule marks keeps its index
// (Layout.marked), and its narrowed flag is decided again where the block after it changed
// (splicer.follow) or its place as the document's first did. It answers false where the splice
// declines for it (carryFirstTotals).
//
// The labels are read through a cursor (atLabels) rather than a scan of every definition block:
// a splice carries its kept blocks in document order, and the layout keeps the labels in that
// order too, so a splice carries a document defining thousands of them in one pass.
func (s *splicer) carry(old int, markdown string) bool {
	index := int32(len(s.next.ends) - 1)
	s.follow(old, markdown == "")
	s.carryTaskIDs(old, index, markdown)
	if s.records != nil {
		s.carryRecords(old, index, markdown)
	} else if s.partial != nil && (old == 0) != (index == 0) && !s.carryFirstTotals(old, int(index), markdown) {
		return false
	}
	if taken := s.census.take(old); len(taken) > 0 {
		*s.census.next = append(*s.census.next, blockCarryUnit{block: index, unit: taken[0].unit})
	}
	if !s.keptLabels {
		for s.atLabels < len(s.l.labels) && s.l.labels[s.atLabels].block < int32(old) {
			s.atLabels++
		}
		for at := s.atLabels; at < len(s.l.labels) && s.l.labels[at].block == int32(old); at++ {
			s.next.labels = append(s.next.labels, blockLabels{block: index, labels: s.l.labels[at].labels})
		}
	}
	if labels := s.sourcesFrom(old); len(labels) > 0 && !s.keptSources {
		s.next.sources = append(s.next.sources, blockLabels{block: index, labels: labels})
	}
	if taken := takeBlock(s.l.marked, &s.atMarked, func(block int32) int32 { return block }, old); len(taken) > 0 {
		s.next.marked = append(s.next.marked, index)
		if (old == 0) != (index == 0) {
			s.decide = append(s.decide, blockMarked{block: index})
		} else {
			s.pending, s.pendingOld = int(index), old
		}
	}
	return true
}

// carryFirstTotals keeps the splice's totals exact for kept block old, which the change made the
// document's first or left no longer first, now at index: front matter is recognised in the first
// block alone, so its bytes, markdown, may read otherwise there, and the totals take its record at
// its old place away and its record at its new place in. The change read the block as written
// (movedFirstBlock); where it did not, an agent edit's splice declines, as for a block that does
// not read, and a room's drops the totals rather than guess them. It answers false for a decline.
func (s *splicer) carryFirstTotals(old, index int, markdown string) bool {
	if s.atMoved >= len(s.moved) || s.moved[s.atMoved].index != index {
		if s.agent {
			return s.decline(causeBlockRefused)
		}
		s.partial = nil
		return true
	}
	written := s.moved[s.atMoved].written
	s.partial.totals.add(s.r.manifest.measureOneBlock(old, written, markdown, s.footnotes.keys), s.l.writtenAt(old), -1)
	s.partial.totals.add(s.r.manifest.measureOneBlock(index, written, markdown, s.footnotes.keys), s.next.flags[index]&blockEmptyParagraph == 0, 1)
	return true
}

// carryRecords takes old block old's record, stored readings, uncreatable elements, question
// blocks, carried state and approval readings into the new layout's records, under index. A block
// the change made the document's first, or left no longer first, is measured again: front matter
// is recognised there and nowhere else, so its bytes read otherwise.
func (s *splicer) carryRecords(old int, index int32, markdown string) {
	var stored blockStored
	if taken := s.stored.take(old); len(taken) > 0 {
		stored = taken[0]
	}
	if old < len(s.old.blocks) {
		record := s.old.blocks[old]
		if (old == 0) != (index == 0) {
			if s.atMoved < len(s.moved) && s.moved[s.atMoved].index == int(index) {
				record, stored = s.r.manifest.measured(record, s.moved[s.atMoved].written, markdown, index == 0, s.footnotes.keys)
			}
		}
		s.records.blocks = append(s.records.blocks, record)
		s.records.since = append(s.records.since, s.old.since[old])
		if !s.stored.kept {
			s.records.appendStored(int(index), stored)
		}
	}
	for _, elements := range takeBlock(s.old.uncreatable, &s.atElements, func(record blockElements) int32 { return record.block }, old) {
		s.records.uncreatable = append(s.records.uncreatable, blockElements{block: index, elements: elements.elements})
	}
	s.carryScan(old, int(index), markdown)
	s.carryApproval(old, int(index))
	if taken := s.carryUnits.take(old); len(taken) > 0 {
		s.records.carryUnits = append(s.records.carryUnits, blockCarryUnit{block: index, unit: taken[0].unit})
	}
}
