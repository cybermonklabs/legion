package docupload

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

func (r *reader) cut(s *stretch) {
	if s.to != s.from+1 {
		return
	}
	if s.inner = rowsInside(s); s.inner == nil {
		s.inner = itemsInside(s)
	}
	if s.inner == nil {
		s.inner = r.blocksInside(s)
	}
	for _, inner := range s.inner {
		r.cut(inner)
	}
}

func (r *reader) blocksInside(s *stretch) []*stretch {
	l := s.in
	block, place := l.blocks[s.from], l.places[s.from]
	stored := l.text[place.Start:place.End]
	if !strings.HasPrefix(stored, ":::") || len(block.Children) == 0 {
		return nil
	}
	within := l.base + place.Start
	at := within
	if s.outer == nil {
		within = 0
	} else {
		at += s.top()
	}
	places, ok := placesOf(block.Children, r.stored.Offsets, stored, at)
	if !ok || slices.ContainsFunc(places, func(place textparts.Block) bool { return place.Start == place.End }) {
		return nil
	}
	next := strings.Trim(s.text, "\n")
	parts, ok := textparts.Inside(stored, places, next)
	if !ok {
		return nil
	}
	first, last := places[0].Start, places[len(places)-1].End
	inner := &level{blocks: block.Children, places: places, text: stored[first : last+1], first: l.first + place.Start + first, base: within + first, parent: block.Type, gap: "\n\n"}
	for index := range places {
		places[index].Start -= first
		places[index].End -= first
	}
	for index := range parts {
		parts[index].Stored.Start -= first
		parts[index].Stored.End -= first
	}
	return inner.stretches(parts, next, s.inside(), s)
}

// inside is where the text of s starts after its empty lines.
func (s *stretch) inside() int {
	return s.begin + len(s.text) - len(strings.TrimLeft(s.text, "\n"))
}

func (s *stretch) top() int {
	for s.outer != nil {
		s = s.outer
	}
	return s.in.base + s.in.places[s.from].Start
}
