package pmdoc

import (
	"errors"
	"slices"
	"strings"
)

type wholeReading struct {
	tree, written     *Node
	starts, lineFeeds []int
	read              *Node
	tops              []topRange
	lineFeedTops      []topRange
	nextNonempty      []int
}

func (s *documentSpeller) readWhole(markdown string) (*wholeReading, error) {
	if err := s.budget.searching(); err != nil {
		return nil, err
	}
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
	reads := s.budget.write
	tree, starts, err := reads.read(renderingReader, markdown, s.budget.reading(readBackBudget()))
	s.excludeFirstReadings(reading.tops)
	switch {
	case errors.Is(err, ErrSchema):
		return reading, nil
	case err != nil:
		return nil, err
	}
	tree = reads.owned(tree)
	ensureBlockIDs(tree, mintBlockID)
	reading.tree, reading.starts = tree, starts
	lineFed := markdown
	spellScanWork.Add(uint64(len(markdown)))
	if strings.IndexByte(markdown, '\r') >= 0 {
		lineFed = LineFeeds(markdown)
		reading.lineFeedTops = lineFeedRanges(markdown, s.r.tops)
		spellScanWork.Add(uint64(2 * len(markdown)))
		spellCopyWork.Add(uint64(len(lineFed)))
	}
	read, lineFeeds, err := reads.read(writtenReader, lineFed, s.budget.reading(NewWriteBudget()))
	s.excludeFirstReadings(reading.lineFeedTops)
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

func (s *documentSpeller) excludeFirstReadings(tops []topRange) {
	for index, at := range s.rendered {
		if at >= 0 && s.blocks[index] == nil {
			s.budget.excluded += uint64(tops[at].to - tops[at].from)
		}
	}
}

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
