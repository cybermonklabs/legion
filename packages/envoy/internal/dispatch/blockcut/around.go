package blockcut

import (
	"slices"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

const sides = "a0 ."

type signs [utf8.RuneSelf][len(sides) * len(sides)]int

func sideOf(char rune) int {
	switch {
	case char >= '0' && char <= '9':
		return 1
	case unicode.IsSpace(char):
		return 2
	case unicode.IsPunct(char), unicode.IsSymbol(char):
		return 3
	}
	return 0
}

func (s *signs) add(text string, within textparts.Range, by int) {
	for at := within.Start; at < within.End; at++ {
		char := text[at]
		if char >= utf8.RuneSelf || sideOf(rune(char)) != 3 {
			continue
		}
		before, after := 3, 3
		if at > 0 {
			last, _ := utf8.DecodeLastRuneInString(text[:at])
			before = sideOf(last)
		}
		if at+1 < len(text) {
			next, _ := utf8.DecodeRuneInString(text[at+1:])
			after = sideOf(next)
		}
		s[char][before*len(sides)+after] += by
	}
}

func (b *block) count(into *signs, p *paragraph, letters textparts.Range, by int) {
	for _, r := range b.runs {
		if r.in != p || r.node.Type != "text" || pmdoc.HasMark(r.node, "inlineCode") {
			continue
		}
		into.add(r.node.Text, textparts.Range{
			Start: max(letters.Start, r.letters.Start) - r.letters.Start,
			End:   min(letters.End, r.letters.End) - r.letters.Start,
		}, by)
	}
}

func (b *block) around(p *paragraph, letters textparts.Range) (found, marks []string) {
	if p.signs == nil {
		p.signs = &signs{}
		b.count(p.signs, p, p.letters, 1)
	}
	rest := *p.signs
	b.count(&rest, p, letters, -1)
	found, marks = []string{}, []string{}
	for char := range rest {
		for beside, times := range rest[char] {
			if times > 0 {
				found = append(found, string([]byte{sides[beside/len(sides)], byte(char), sides[beside%len(sides)]}))
			}
		}
	}
	for _, r := range b.runs {
		if r.in != p || r.letters.Start >= letters.Start && r.letters.End <= letters.End {
			continue
		}
		for _, mark := range r.node.Marks {
			if !slices.Contains(marks, mark.Type) {
				marks = append(marks, mark.Type)
			}
		}
	}
	return found, marks
}
