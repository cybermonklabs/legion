package main

import (
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// tellSpellings counts by the kind of the first change what the engine writes otherwise than the
// stored text of each block of the newest version. Of the texts it names punctuation alone.
func tellSpellings(engine *mdengine.Engine, h *history) {
	s := h.newest
	if s == nil {
		tell("UNREAD", field{"doc", h.doc})
		return
	}
	type kind struct{ block, from, to word }
	count, bytes := map[kind]int{}, map[kind]int{}
	same, refused := 0, 0
	before := listsBefore(s.tree.Children, s.text)
	for index, block := range s.tree.Children {
		text := s.text(index)
		got := spell(engine, "", text, s.notesOf(text), before[index])
		switch {
		case got.Content == nil:
			refused++
			continue
		case got.Markdown == text:
			same++
			continue
		}
		seen := map[kind]bool{}
		for _, place := range placesIn(text, got.Markdown, 0) {
			old, next := text[place.old.from:place.old.to], got.Markdown[place.next.from:place.next.to]
			if old == "" || next == "" {
				old, next = beside(text, place.old), beside(got.Markdown, place.next)
			}
			one := kind{wordOf(block.Type), wordOf(shapeOf(old)), wordOf(shapeOf(next))}
			if !seen[one] {
				seen[one] = true
				count[one]++
				bytes[one] = max(bytes[one], len(text))
			}
		}
	}
	tell("SPELLINGS", field{"doc", h.doc}, field{"blocks", len(s.tops)}, field{"same", same}, field{"refused", refused})
	kinds := slices.SortedFunc(maps.Keys(count), func(a, b kind) int { return count[b] - count[a] })
	for _, one := range kinds[:min(len(kinds), 24)] {
		tell("SPELLING", field{"doc", h.doc}, field{"block", one.block}, field{"from", one.from}, field{"to", one.to}, field{"blocks", count[one]}, field{"bytes", bytes[one]})
	}
}

// beside is the span with a few letters before and after it.
func beside(text string, at span) string {
	return strings.ToValidUTF8(text[max(at.from-3, 0):min(at.to+3, len(text))], "")
}
