package blockcut

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

const (
	mostBlanks    = 128
	lettersBeside = 24
	shortest      = 5
	longest       = 2048
	besideMarks   = 512
)

// border is one blank of a paragraph, in its letters and in the block's text.
type border struct{ letters, text int }

type words struct {
	p            *paragraph
	whole        textparts.Range
	first, last  border
	starts, ends bool
}

func blanks(text string, from, step int, within textparts.Range, yield func(at int) (searched, goOn bool)) {
	tried := 0
	if step > 0 {
		from = max(from, within.Start+1)
	} else {
		from = min(from, within.End-2)
	}
	for at := from; at > within.Start && at < within.End-1 && text[at] != '\n' && tried < mostBlanks; at += step {
		if text[at] != ' ' || strings.IndexByte(" \n", text[at-1]) >= 0 || strings.IndexByte(" \n", text[at+1]) >= 0 {
			continue
		}
		searched, goOn := yield(at)
		if !goOn {
			return
		}
		if searched {
			tried++
		}
	}
}

func (s *search) borderInNodes(p *paragraph, from, step int) (found border, ok bool) {
	blanks(p.letters, from, step, textparts.Range{End: len(p.letters)}, func(at int) (bool, bool) {
		if ok && step*(at-found.letters) > besideMarks {
			return false, false
		}
		words, marked, is := p.wordsAt(at, s.ends)
		if !is || ok && marked {
			return false, true
		}
		key := around(p.letters, at, words, lettersBeside, lettersBeside)
		if key.End-key.Start < shortest {
			return false, true
		}
		letters := p.letters[key.Start:key.End]
		if place, lone := s.text.once(letters); lone && s.onlyAsLetters(p.seeker, letters) {
			found, ok = border{at, place + at - key.Start}, true
			return true, marked
		}
		return true, true
	})
	return found, ok
}

func (s *search) onlyAsLetters(in *seeker, letters string) bool {
	_, lone := in.once(letters)
	return lone && !s.valuesOf().holds(letters)
}

// borderInText looks in the paragraphs for the letters around a blank of the text. Beside a sign of
// Markdown the text has other letters than the paragraph, so it looks for fewer of them as well, and
// for those on one side. Where no stretch may end, it goes on through the paragraph.
func (s *search) borderInText(from, step int, within textparts.Range) (p *paragraph, found border) {
	text, asked := s.text.text, 0
	blanks(text, from, step, within, func(at int) (bool, bool) {
		for beside := lettersBeside; beside > shortest; beside /= 2 {
			for _, sides := range [][2]int{{beside, beside}, {beside, 1}, {0, beside}} {
				key := around(text, at, within, sides[0], sides[1])
				if key.End-key.Start < shortest {
					continue
				}
				asked++
				one, place := s.holderOf(text[key.Start:key.End])
				if one == nil {
					continue
				}
				inner := place + at - key.Start
				words, marked, is := one.wordsAt(place, s.ends)
				is = is && place+key.End-key.Start <= words.End
				if is && !marked {
					p, found = one, border{inner, at}
				} else if next, ok := s.borderInNodes(one, inner, step); ok {
					p, found = one, next
				} else if is {
					p, found = one, border{inner, at}
				}
				return true, false
			}
		}
		return true, asked < mostBlanks
	})
	return p, found
}

func (s *search) holderOf(letters string) (*paragraph, int) {
	all := s.paragraphs()
	at, lone := all.all.once(letters)
	if !lone || s.valuesOf().holds(letters) {
		return nil, 0
	}
	if _, lone := s.text.once(letters); !lone {
		return nil, 0
	}
	index, found := slices.BinarySearch(all.starts, at)
	if !found {
		index--
	}
	return all.each[index], at - all.starts[index]
}

func (s *search) between(p *paragraph, first, last *border) (w words, ok bool) {
	w = words{p: p, starts: first == nil, ends: last == nil}
	near := 0
	switch {
	case first != nil:
		near = first.text
	case last != nil:
		near = last.text
	case s.nested:
		return w, false
	}
	if w.whole, ok = s.textOf(p, near); !ok {
		return w, false
	}
	w.first, w.last = border{0, w.whole.Start}, border{len(p.letters), w.whole.End}
	if first != nil {
		w.first = *first
	}
	if last != nil {
		w.last = *last
	}
	return w, w.first.text >= w.whole.Start && w.last.text <= w.whole.End
}

func (s *search) longer(w *words, by int) bool {
	moved := false
	if !w.starts {
		if next, ok := s.borderInNodes(w.p, w.first.letters-by, -1); ok && next.text < w.first.text {
			w.first, moved = next, true
		}
	}
	if !w.ends {
		if next, ok := s.borderInNodes(w.p, w.last.letters+by, 1); ok && next.text > w.last.text {
			w.last, moved = next, true
		}
	}
	return moved
}

func (s *search) stretch(w words, parts ...textparts.Part) (stretch, bool) {
	if w.first.text > w.last.text || w.first.letters > w.last.letters {
		return stretch{}, false
	}
	for by := lettersBeside; !s.standOnce(w.p.letters[w.first.letters:w.last.letters]); by *= 2 {
		if by > longest || !s.longer(&w, by) {
			return stretch{}, false
		}
	}
	if !w.ends {
		w.last.letters, w.last.text = w.last.letters+1, w.last.text+1
	}
	return stretch{
		p: w.p, letters: textparts.Range{Start: w.first.letters, End: w.last.letters},
		text: textparts.Range{Start: w.first.text, End: w.last.text}, paragraph: w.whole,
		starts: w.starts, ends: w.ends, changes: 1, parts: parts,
	}, true
}

func (s *search) wordsOfNodes(p *paragraph, change pmdoc.Range) (stretch, bool) {
	first, before := s.borderInNodes(p, p.letterAt(change.From-p.start)-1, -1)
	last, after := s.borderInNodes(p, p.letterAt(change.To-p.start), 1)
	w, ok := s.between(p, ifAny(first, before), ifAny(last, after))
	if !ok {
		return stretch{}, false
	}
	return s.stretch(w)
}

func ifAny(found border, ok bool) *border {
	if !ok {
		return nil
	}
	return &found
}

func (s *search) wordsOfText(next string, part textparts.Part, from int) (stretch, bool) {
	before, first := s.borderInText(part.Stored.Start-1, -1, s.lineOfText(part.Stored.Start))
	after, last := s.borderInText(part.Stored.End, 1, s.lineOfText(part.Stored.End))
	p := before
	if p == nil {
		p = after
	}
	if p == nil && !s.nested {
		p = s.paragraphs().each[0]
	}
	if p == nil || before != nil && after != nil && before != after {
		return stretch{}, false
	}
	w, ok := s.between(p, ifAny(first, before != nil), ifAny(last, after != nil))
	if !ok {
		return stretch{}, false
	}
	part, ok = s.movedLeft(next, part, from, w.last.text)
	if !ok || part.Stored.Start < w.first.text {
		return stretch{}, false
	}
	return s.stretch(w, part)
}

// movedLeft is the part that makes the same text and ends at most at a place, if there is one behind
// the part before it.
func (s *search) movedLeft(next string, part textparts.Part, from, to int) (textparts.Part, bool) {
	text := s.text.text
	for part.Stored.End > to {
		if part.Stored.Start <= from || part.New.Start == part.New.End ||
			text[part.Stored.Start-1] >= utf8.RuneSelf || text[part.Stored.End-1] >= utf8.RuneSelf || next[part.New.End-1] != text[part.Stored.End-1] {
			return part, false
		}
		part.Stored = textparts.Range{Start: part.Stored.Start - 1, End: part.Stored.End - 1}
		part.New = textparts.Range{Start: part.New.Start - 1, End: part.New.End - 1}
	}
	return part, true
}
