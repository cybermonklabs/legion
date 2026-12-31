package pmdoc

import (
	"math"
	"unsafe"
)

type splicer struct {
	l          *Layout
	markdown   string
	offsets    []BlockOffset
	read       func(int) (*Node, error)
	was        func(int) (*Node, error)
	r          *renderer
	next       *Layout
	markers    listMarkers
	touched    []touchedBlock
	at         int
	keptLabels bool
	atLabels   int
	atCharges  int
	census     censusSplice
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
		return false
	}
	for old := from; old < to; old++ {
		index := len(s.next.ends)
		s.next.ends = append(s.next.ends, uint32(int(s.l.ends[old])+shift))
		s.next.flags = append(s.next.flags, s.l.flags[old])
		if charge := s.charge(old); charge > 0 {
			s.next.charges = append(s.next.charges, blockCharge{block: int32(index), cells: int32(charge)})
		}
		s.carry(old)
	}
	taken, ok := s.takeOffsets(from, to)
	if !ok {
		return false
	}
	for _, offset := range taken {
		offset.From += shift
		offset.To += shift
		s.r.blockOffsets = append(s.r.blockOffsets, offset)
	}
	return true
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
		return false
	}
	s.r.spanBudget += s.charge(old)
	written := asWritten(node)
	return s.render(touchedBlock{node: node, written: written, labels: FootnoteDefinitionLabels(written)}, old)
}

func (s *splicer) render(block touchedBlock, old int) bool {
	index := len(s.next.ends)
	s.separate()
	node, written, r := block.node, block.written, s.r
	if !isBlockNodeType(node.Type) || validateNode(node, 1) != nil || index == 0 && node.Type == "hr" {
		return false
	}
	if old >= 0 {
		if _, ok := s.takeOffsets(old, old+1); !ok {
			return false
		}
	}
	other := s.markers.next(markerClass(written))
	r.otherListMarker = other
	spans, start := r.spanBudget, r.b.Len()
	r.breakLineHTML = htmlOnBreakLines(node, written)
	if s.census.held {
		r.beginCarryBlock()
	}
	r.rowLines, r.copied = nil, 0
	if old >= 0 && s.was != nil && node.Type == "table" {
		before, err := s.was(old)
		if err != nil || before == nil {
			return false
		}
		r.rowLines = unchangedRowLines(before, node, written, s.markdown[s.l.start(old):s.l.ends[old]])
	}
	start := r.b.Len()
	r.block(written, "")
	countBlockWork(r.b.Len() - start - r.copied)
	if r.err != nil || !r.carriesNothingPastABlock() || uint64(r.b.Len()) > math.MaxUint32 || r.wroteBlankEmptyCode || r.spansCutShort {
		return false
	}
	if s.census.held {
		own := r.b.Bytes()[start:]
		s.census.render(old, index, carryUnitOf(index, written, r, unsafe.String(unsafe.SliceData(own), len(own))))
	}
	if len(block.labels) > 0 && !s.keptLabels {
		s.next.labels = append(s.next.labels, blockLabels{block: int32(index), labels: block.labels})
	}
	s.next.appendRendered(renderedFlags(written, other), r.b.Len(), spans-r.spanBudget)
	return true
}

func (s *splicer) carry(old int) {
	s.census.keep(old, len(s.next.ends)-1)
	if !s.keptLabels {
		labels, at := s.l.labelsFrom(s.atLabels, old)
		s.atLabels = at
		if len(labels) > 0 {
			s.next.labels = append(s.next.labels, blockLabels{block: int32(len(s.next.ends) - 1), labels: labels})
		}
	}
}
