package docs

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	alikeBudget      = 1 << 26
	refusingQuarters = 3
)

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
	uploadedAt     map[*pmdoc.Node]int
	liveTexts      map[string]struct{}
	stands         map[*pmdoc.Node]*pmdoc.Node
	standing       map[*pmdoc.Node]standsBy
	left           int
	undecided      map[*pmdoc.Node]bool
}

func newAlikeBlocks(u uploadAnchors) *alikeBlocks {
	alike := &alikeBlocks{
		liveAt: map[*pmdoc.Node]int{}, uploadedAt: map[*pmdoc.Node]int{}, liveTexts: map[string]struct{}{},
		stands: u.stands, standing: make(map[*pmdoc.Node]standsBy, len(u.stands)), left: alikeBudget, undecided: map[*pmdoc.Node]bool{},
	}
	known := map[string]int32{}
	for _, span := range everyTextblock(u.live) {
		text := pmdoc.QuotableText(span.Node)
		alike.liveTexts[text] = struct{}{}
		alike.liveAt[span.Node] = len(alike.live)
		alike.live = append(alike.live, alikeBlock{BlockSpan: span, text: text, words: pmdoc.WordsOf(text, known)})
	}
	for _, span := range everyTextblock(u.target) {
		text := pmdoc.QuotableText(span.Node)
		alike.uploadedAt[span.Node] = len(alike.uploaded)
		alike.uploaded = append(alike.uploaded, alikeBlock{BlockSpan: span, text: text, words: pmdoc.WordsOf(text, known)})
	}
	for _, live := range alike.live {
		index, stands := alike.uploadedAt[u.stands[live.Node]]
		if !stands {
			continue
		}
		stand := alike.uploaded[index]
		switch {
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
	refusing, inOrder := (refusingQuarters*shared+3)/4, a.inOrder(at, next)
	for index, live := range a.live {
		if index == at || !pmdoc.MarkAllowedInTextblock(markType, live.Node.Type) || !asAlike(stand, live) {
			continue
		}
		if a.standing[a.stands[live.Node]] < standsByWords || !inOrder && a.shared(stand, live, refusing) >= refusing {
			return pmdoc.BlockSpan{}, false
		}
	}
	return stand.BlockSpan, true
}

func (a *alikeBlocks) inOrder(at, next int) bool {
	unchanged := func(live int) (uploaded int, stays bool) {
		stand := a.stands[a.live[live].Node]
		return a.uploadedAt[stand], a.standing[stand] == standsUnchanged
	}
	first, last := -1, len(a.live)
	above, below := -1, len(a.uploaded)
	for live := at - 1; live >= 0; live-- {
		if uploaded, stays := unchanged(live); stays {
			first, above = live, uploaded
			break
		}
	}
	for live := at + 1; live < len(a.live); live++ {
		if uploaded, stays := unchanged(live); stays {
			last, below = live, uploaded
			break
		}
	}
	return next-above == at-first && below-next == last-at
}

func (a *alikeBlocks) moreThanHalf(one, other alikeBlock) bool {
	alike, read := pmdoc.ShareMoreThanHalf(one.words, other.words)
	a.left -= read
	return alike
}

func (a *alikeBlocks) shared(one, other alikeBlock, needed int) int {
	shared, read := pmdoc.SharedWords(one.words, other.words, needed)
	a.left -= read
	return shared
}
