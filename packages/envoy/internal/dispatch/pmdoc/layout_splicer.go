package pmdoc

import (
	"math"
	"slices"
	"unsafe"
)

type splicer struct {
	l              *Layout
	markdown       string
	offsets        []BlockOffset
	read           func(int) (*Node, error)
	was            func(int) (*Node, error)
	r              *renderer
	next           *Layout
	markers        listMarkers
	touched        []touchedBlock
	at             int
	moved          []movedFirstBlock
	rendered       []int
	agent          bool
	cause          string
	keptLabels     bool
	keptSources    bool
	sourcesChanged bool
	ownSources     []blockLabels
	renderedBlocks []int32
	atLabels       int
	atSources      int
	atCharges      int
	atMarked       int
	atMoved        int
	decide         []blockMarked
	pending        int
	pendingOld     int
	census         censusSplice
}

func (s *splicer) decline(cause string) bool {
	s.cause = cause
	return false
}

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

func (s *splicer) keepRun(from, to int) bool {
	s.separate()
	shift := s.r.b.Len() - s.l.start(from)
	s.r.b.WriteString(s.markdown[s.l.start(from):s.l.ends[to-1]])
	if uint64(s.r.b.Len()) > math.MaxUint32 {
		return s.decline(causeNotSpliceable)
	}
	for old := from; old < to; old++ {
		index := len(s.next.ends)
		flags := s.keptFlags(old, index)
		if s.agent && flags&blockVerbatimText != 0 {
			return s.decline(causeFirstBlockChanged)
		}
		s.next.ends = append(s.next.ends, uint32(int(s.l.ends[old])+shift))
		s.next.flags = append(s.next.flags, flags)
		if charge := s.charge(old); charge > 0 {
			s.next.charges = append(s.next.charges, blockCharge{block: int32(index), cells: int32(charge)})
		}
		s.carry(old)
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

func (s *splicer) keptFlags(old, index int) blockFlags {
	for s.atMoved < len(s.moved) && s.moved[s.atMoved].index < index {
		s.atMoved++
	}
	if s.atMoved < len(s.moved) && s.moved[s.atMoved].index == index {
		return s.moved[s.atMoved].flags
	}
	return s.l.flags[old]
}

func (s *splicer) charge(index int) int {
	for s.atCharges < len(s.l.charges) && int(s.l.charges[s.atCharges].block) < index {
		s.atCharges++
	}
	if s.atCharges < len(s.l.charges) && int(s.l.charges[s.atCharges].block) == index {
		return int(s.l.charges[s.atCharges].cells)
	}
	return 0
}

func (s *splicer) rerender(old int) bool {
	index := len(s.next.ends)
	node, err := s.read(index)
	if err != nil || node == nil {
		return s.decline(causeBlockRefused)
	}
	charge := s.charge(old)
	s.r.spanBudget += charge
	s.next.spanCells -= charge
	s.rendered = append(s.rendered, index)
	written := asWritten(node)
	return s.render(touchedBlock{node: node, written: written, labels: FootnoteDefinitionLabels(written)}, old)
}

func (s *splicer) render(block touchedBlock, old int) bool {
	index := len(s.next.ends)
	s.follow(-1, false)
	s.separate()
	node, written, r := block.node, block.written, s.r
	if !isBlockNodeType(node.Type) || validateNode(node, 1) != nil {
		return s.decline(causeBlockRefused)
	}
	if index == 0 && node.Type == "hr" {
		return s.decline(causeRuleFirst)
	}
	if index == 0 && written.Type == "frontmatter" && !closedFrontMatter(written) {
		return s.decline(verbatimTextCause)
	}
	if old >= 0 {
		if _, ok := s.takeOffsets(old, old+1); !ok {
			return s.decline(causeNotSpliceable)
		}
	}
	other := s.markers.next(markerClass(written))
	r.otherListMarker = other
	spans := r.spanBudget
	r.breakLineHTML = htmlOnBreakLines(node, written)
	if s.census.held {
		r.beginCarryBlock()
	}
	r.rowLines, r.copied = nil, 0
	if old >= 0 && s.was != nil && node.Type == "table" {
		before, err := s.was(old)
		if err != nil || before == nil && !s.agent {
			return s.decline(causeBlockRefused)
		}
		if before != nil {
			r.rowLines = unchangedRowLines(before, node, written, s.markdown[s.l.start(old):s.l.ends[old]])
		}
	}
	start := r.b.Len()
	r.block(written, "")
	countBlockWork(r.b.Len() - start - r.copied)
	switch {
	case r.err != nil || !r.carriesNothingPastABlock() || uint64(r.b.Len()) > math.MaxUint32:
		return s.decline(causeBlockRefused)
	case r.wroteBlankEmptyCode:
		return s.decline(causeBlankEmptyCode)
	case r.spansCutShort:
		return s.decline(causeSpansPastTheBudget)
	}
	if s.census.held {
		own := r.b.Bytes()[start:]
		s.census.render(old, index, carryUnitOf(index, written, node, r, unsafe.String(unsafe.SliceData(own), len(own))))
	}
	flags := renderedFlags(written, other)
	marked := VerbatimTextCause(written, index == 0) != ""
	if marked && written.Type == "frontmatter" {
		if s.agent {
			return s.decline(verbatimTextCause)
		}
		flags |= blockVerbatimText
	}
	if len(block.labels) > 0 && !s.keptLabels {
		s.next.labels = append(s.next.labels, blockLabels{block: int32(index), labels: block.labels})
	}
	cells := spans - r.spanBudget
	s.next.spanCells += cells
	s.next.appendRendered(flags, r.b.Len(), cells)
	sources := sourceLabelsAt(string(r.b.Bytes()[start:]), index == 0)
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

func (s *splicer) carry(old int) {
	index := int32(len(s.next.ends) - 1)
	s.census.keep(old, int(index))
	s.follow(old, int(s.l.ends[old]) == s.l.start(old))
	if !s.keptLabels {
		labels, at := s.l.labelsFrom(s.atLabels, old)
		s.atLabels = at
		if len(labels) > 0 {
			s.next.labels = append(s.next.labels, blockLabels{block: index, labels: labels})
		}
	}
	if !s.keptSources {
		for s.atSources < len(s.l.sources) && int(s.l.sources[s.atSources].block) < old {
			s.atSources++
		}
		if s.atSources < len(s.l.sources) && int(s.l.sources[s.atSources].block) == old {
			s.next.sources = append(s.next.sources, blockLabels{block: index, labels: s.l.sources[s.atSources].labels})
		}
	}
	for s.atMarked < len(s.l.marked) && int(s.l.marked[s.atMarked]) < old {
		s.atMarked++
	}
	if s.atMarked < len(s.l.marked) && int(s.l.marked[s.atMarked]) == old {
		s.next.marked = append(s.next.marked, index)
		if (old == 0) != (index == 0) {
			s.decide = append(s.decide, blockMarked{block: index})
		} else {
			s.pending, s.pendingOld = int(index), old
		}
	}
}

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
