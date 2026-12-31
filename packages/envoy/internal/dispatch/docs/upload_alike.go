package docs

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const alikeBudget = 1 << 26

type alikeBlock struct {
	pmdoc.BlockSpan
	text  string
	words []int32
}

type standsBy uint8

const (
	standsForNone standsBy = iota
	standsByPlace
	standsByWords
	standsUnchanged
)

type alikeBlocks struct {
	live, uploaded []alikeBlock
	liveAt         map[*pmdoc.Node]int
	liveTexts      map[string]struct{}
	standing       map[*pmdoc.Node]standsBy
	left           int
	undecided      map[*pmdoc.Node]bool
}

func newAlikeBlocks(u uploadAnchors) *alikeBlocks {
	alike := &alikeBlocks{
		liveAt: map[*pmdoc.Node]int{}, liveTexts: map[string]struct{}{}, standing: make(map[*pmdoc.Node]standsBy, len(u.stands)),
		left: alikeBudget, undecided: map[*pmdoc.Node]bool{},
	}
	known := map[string]int32{}
	for _, span := range everyTextblock(u.live) {
		text := pmdoc.QuotableText(span.Node)
		alike.liveTexts[text] = struct{}{}
		alike.liveAt[span.Node] = len(alike.live)
		alike.live = append(alike.live, alikeBlock{BlockSpan: span, text: text, words: wordsOf(text, known)})
	}
	blocks := make(map[*pmdoc.Node]alikeBlock)
	for _, span := range everyTextblock(u.target) {
		text := pmdoc.QuotableText(span.Node)
		uploaded := alikeBlock{BlockSpan: span, text: text, words: wordsOf(text, known)}
		alike.uploaded = append(alike.uploaded, uploaded)
		blocks[span.Node] = uploaded
	}
	for _, live := range alike.live {
		stand, stands := blocks[u.stands[live.Node]]
		switch {
		case !stands:
		case stand.text == live.text:
			alike.standing[stand.Node] = standsUnchanged
		case alike.moreThanHalf(live, stand):
			alike.standing[stand.Node] = standsByWords
		default:
			alike.standing[stand.Node] = standsByPlace
		}
	}
	return alike
}

func (a *alikeBlocks) countsFor(own, uploaded alikeBlock, markType string) bool {
	_, copied := a.liveTexts[uploaded.text]
	return pmdoc.MarkAllowedInTextblock(markType, uploaded.Node.Type) && (!copied || uploaded.text == own.text)
}

func (a *alikeBlocks) keepsItsPlace(block, stand *pmdoc.Node, markType, quote string) bool {
	if a.standing[stand] >= standsByWords {
		return true
	}
	own := a.live[a.liveAt[block]]
	return a.left > 0 && !slices.ContainsFunc(a.uploaded, func(uploaded alikeBlock) bool {
		a.left -= len(uploaded.words)
		return strings.Contains(uploaded.text, quote) && a.standing[uploaded.Node] != standsUnchanged &&
			a.countsFor(own, uploaded, markType) && a.moreThanHalf(own, uploaded)
	})
}

func (a *alikeBlocks) standInFor(block *pmdoc.Node, markType, quote string) (pmdoc.BlockSpan, bool) {
	if a.left <= 0 {
		a.undecided[block] = true
		return pmdoc.BlockSpan{}, false
	}
	at := a.liveAt[block]
	own, next := a.live[at], -1
	for index, uploaded := range a.uploaded {
		a.left -= len(uploaded.words)
		if !strings.Contains(uploaded.text, quote) || !a.countsFor(own, uploaded, markType) {
			continue
		}
		if stands := a.standing[uploaded.Node]; stands >= standsByWords || (stands == standsByPlace && !a.moreThanHalf(own, uploaded)) {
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
	if !a.moreThanHalf(own, stand) {
		return pmdoc.BlockSpan{}, false
	}
	larger, shared := max(len(own.words), len(stand.words)), a.shared(own, stand, 0)
	asAlike := func(one, other alikeBlock) bool {
		needed := (shared*max(len(one.words), len(other.words)) + larger - 1) / larger
		return a.shared(one, other, needed) >= needed
	}
	for index, uploaded := range a.uploaded {
		if index != next && a.standing[uploaded.Node] < standsByWords && a.countsFor(own, uploaded, markType) && asAlike(own, uploaded) {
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

func (a *alikeBlocks) moreThanHalf(one, other alikeBlock) bool {
	half := max(len(one.words), len(other.words)) / 2
	return a.shared(one, other, half+1) > half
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
