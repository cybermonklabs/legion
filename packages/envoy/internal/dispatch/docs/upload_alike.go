package docs

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const alikeBudget = 1 << 26

type alikeBlock struct {
	pmdoc.BlockSpan
	text  string
	words []int32
}

type alikeBlocks struct {
	live, uploaded []alikeBlock
	liveTexts      map[string]struct{}
	left           int
	undecided      map[*pmdoc.Node]bool
}

func newAlikeBlocks(u uploadAnchors) *alikeBlocks {
	alike := &alikeBlocks{liveTexts: map[string]struct{}{}, left: alikeBudget, undecided: map[*pmdoc.Node]bool{}}
	known := map[string]int32{}
	for _, span := range everyTextblock(u.live) {
		text := pmdoc.QuotableText(span.Node)
		alike.liveTexts[text] = struct{}{}
		if u.stands[span.Node] == nil {
			alike.live = append(alike.live, alikeBlock{BlockSpan: span, text: text, words: wordsOf(text, known)})
		}
	}
	joined := make(map[*pmdoc.Node]bool, len(u.stands))
	for _, stand := range u.stands {
		joined[stand] = true
	}
	for _, span := range everyTextblock(u.target) {
		if !joined[span.Node] {
			text := pmdoc.QuotableText(span.Node)
			alike.uploaded = append(alike.uploaded, alikeBlock{BlockSpan: span, text: text, words: wordsOf(text, known)})
		}
	}
	return alike
}

func (a *alikeBlocks) standInFor(block *pmdoc.Node, markType, quote string) (pmdoc.BlockSpan, bool) {
	if a.left <= 0 {
		a.undecided[block] = true
		return pmdoc.BlockSpan{}, false
	}
	at := slices.IndexFunc(a.live, func(live alikeBlock) bool { return live.Node == block })
	own, next := a.live[at], -1
	counts := func(uploaded alikeBlock) bool {
		_, copied := a.liveTexts[uploaded.text]
		return pmdoc.MarkAllowedInTextblock(markType, uploaded.Node.Type) && (!copied || uploaded.text == own.text)
	}
	for index, uploaded := range a.uploaded {
		a.left -= len(uploaded.words)
		if !strings.Contains(uploaded.text, quote) || !counts(uploaded) {
			continue
		}
		if next >= 0 {
			return pmdoc.BlockSpan{}, false
		}
		next = index
	}
	if next < 0 {
		return pmdoc.BlockSpan{}, false
	}
	stand := a.uploaded[next]
	larger := max(len(own.words), len(stand.words))
	shared := a.shared(own, stand, larger/2+1)
	if shared <= larger/2 {
		return pmdoc.BlockSpan{}, false
	}
	asAlike := func(one, other alikeBlock) bool {
		needed := (shared*max(len(one.words), len(other.words)) + larger - 1) / larger
		return a.shared(one, other, needed) >= needed
	}
	for index, uploaded := range a.uploaded {
		if index != next && counts(uploaded) && asAlike(own, uploaded) {
			return pmdoc.BlockSpan{}, false
		}
	}
	for index, live := range a.live {
		if index != at && pmdoc.MarkAllowedInTextblock(markType, live.Node.Type) && asAlike(stand, live) {
			return pmdoc.BlockSpan{}, false
		}
	}
	return stand.BlockSpan, true
}

func (a *alikeBlocks) shared(one, other alikeBlock, needed int) int {
	shared, i, j := 0, 0, 0
	for i < len(one.words) && j < len(other.words) && shared+min(len(one.words)-i, len(other.words)-j) >= needed {
		switch {
		case one.words[i] < other.words[j]:
			i++
		case one.words[i] > other.words[j]:
			j++
		default:
			shared, i, j = shared+1, i+1, j+1
		}
	}
	a.left -= i + j
	return shared
}

func wordsOf(text string, known map[string]int32) []int32 {
	var words []int32
	for from := 0; from < len(text); {
		first, width := utf8.DecodeRuneInString(text[from:])
		to := from + width
		for isWordRune(first) && to < len(text) {
			next, width := utf8.DecodeRuneInString(text[to:])
			if !isWordRune(next) {
				break
			}
			to += width
		}
		if !unicode.IsSpace(first) {
			number, seen := known[text[from:to]]
			if !seen {
				number = int32(len(known))
				known[text[from:to]] = number
			}
			words = append(words, number)
		}
		from = to
	}
	slices.Sort(words)
	return words
}

func isWordRune(char rune) bool { return unicode.IsLetter(char) || unicode.IsDigit(char) }
