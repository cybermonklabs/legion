package main

import (
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	large := make([]struct{ blocks, same, refused int }, len(largeFrom))
	for _, one := range cutBlocks(s) {
		block, text := one.block, one.text
		got := spell(engine, "", text, one.notes, one.before)
		for at, from := range largeFrom {
			if len(text) < from {
				continue
			}
			large[at].blocks++
			if got.Content == nil {
				large[at].refused++
			} else if got.Markdown == text {
				large[at].same++
			}
		}
		switch {
		case got.Content == nil:
			refused++
			continue
		case got.Markdown == text:
			same++
			continue
		}
		seen := map[kind]bool{}
		for _, place := range spelledOtherwise(text, got.Markdown) {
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
	for at, from := range largeFrom {
		tell("LARGE", field{"doc", h.doc}, field{"from", from}, field{"blocks", large[at].blocks}, field{"same", large[at].same}, field{"refused", large[at].refused})
	}
	kinds := slices.SortedFunc(maps.Keys(count), func(a, b kind) int { return count[b] - count[a] })
	for _, one := range kinds[:min(len(kinds), 24)] {
		tell("SPELLING", field{"doc", h.doc}, field{"block", one.block}, field{"from", one.from}, field{"to", one.to}, field{"blocks", count[one]}, field{"bytes", bytes[one]})
	}
}

// largeFrom are the sizes in bytes from which the blocks are counted.
var largeFrom = []int{1 << 10, 4 << 10, 8 << 10, 16 << 10, 32 << 10}

// standing is a block as it stands in a document or in a typed block.
type standing struct {
	block  *pmdoc.Node
	text   string
	notes  []string
	before string
}

// cutBlocks are the blocks out of which a stretch is cut: those of the document, and in place of a
// typed block those in it.
func cutBlocks(s *subject) []standing {
	var out []standing
	before := listsBefore(s.tree.Children, s.text)
	for index, block := range s.tree.Children {
		text := s.text(index)
		if h := holderOf(goReader{}, block, text, s.notes); h != nil {
			out = append(out, cutBlocks(h.sub)...)
			continue
		}
		out = append(out, standing{block, text, s.notesOf(text), before[index]})
	}
	return out
}

// spelledOtherwise gives the places where two spellings of one text differ, each up to the next letters
// that are the same in both. It gives up where none come soon.
func spelledOtherwise(a, b string) []wordPlace {
	const same, far = 12, 400
	var out []wordPlace
	for at, by := 0, 0; ; {
		from := commonPrefix(a[at:], b[by:])
		at, by = at+from, by+from
		if at == len(a) && by == len(b) {
			return out
		}
		place, found := wordPlace{span{at, len(a)}, span{by, len(b)}}, false
		for far, both := min(far, len(a)-at+len(b)-by), 1; both <= far && !found; both++ {
			for i := max(both-(len(b)-by), 0); i <= min(both, len(a)-at) && !found; i++ {
				j := both - i
				size := min(same, len(a)-at-i, len(b)-by-j)
				if found = a[at+i:at+i+size] == b[by+j:by+j+size] && (size == same || len(a)-at-i == len(b)-by-j); found {
					place = wordPlace{span{at, at + i}, span{by, by + j}}
				}
			}
		}
		out = append(out, place)
		at, by = place.old.to, place.next.to
	}
}

// beside is the span with a few letters before and after it.
func beside(text string, at span) string {
	return strings.ToValidUTF8(text[max(at.from-3, 0):min(at.to+3, len(text))], "")
}
