package refs

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

const (
	wordsInItem  = "item"
	wordsInNext  = "next"
	wordsInHere  = "here"
	wordsInEvent = "event"
	wordsLost    = "lost"
)

const (
	partSearchSteps = 10_000
	partWhiteSpace  = " \t\r\n"
)

type partText struct {
	lf, hash string
	ink      ink
}

func newPartText(text string) *partText {
	lf := lineFeeds(text)
	return &partText{lf: lf, hash: itemblocks.BodySHA256(lf), ink: inkOf(lf)}
}

type editionPart struct {
	id, nodeType string
	text         *partText
}

type placedPart struct {
	id, nodeType string
	from, to     int
}

type textEditionRow struct {
	number  int
	wordsIn string
	sum     string
	wording int
	parts   []placedPart
}

type textEditionsMatch struct {
	rows                   []textEditionRow
	lost, unplaced, gaveUp int
}

func matchTextEditions(wordings []*wordingCut, editions [][]editionPart, created *wordingCut, deleted bool, awake func() error) (textEditionsMatch, error) {
	m := editionMatcher{wordings: wordings, deleted: deleted, awake: awake, gaveUp: map[*wordingCut]bool{}}
	for _, parts := range editions {
		m.editions = append(m.editions, newEditionTexts(parts))
	}
	var numbers []int
	if deleted {
		numbers = m.numbersByOrder()
	} else {
		numbers = m.numbersByParts()
	}
	m.build(numbers, created)
	m.match.gaveUp = len(m.gaveUp)
	return m.match, m.err
}

type editionMatcher struct {
	wordings []*wordingCut
	editions []editionTexts
	deleted  bool
	awake    func() error
	gaveUp   map[*wordingCut]bool
	match    textEditionsMatch
	err      error
}

func (m *editionMatcher) repeated(index int) bool {
	return index+1 < len(m.wordings) && m.wordings[index].sum == m.wordings[index+1].sum
}

func (m *editionMatcher) numbersByOrder() []int {
	numbers := make([]int, len(m.wordings))
	var earlier []int
	for index := range len(m.wordings) - 1 {
		if !m.repeated(index) {
			earlier = append(earlier, index)
		}
	}
	without := max(len(m.editions)-1-len(earlier), 0)
	for order, index := range earlier {
		if number := without + order + 1; number < len(m.editions) {
			numbers[index] = number
		}
	}
	numbers[len(numbers)-1] = len(m.editions)
	return numbers
}

func (m *editionMatcher) numbersByParts() []int {
	present, earlier := len(m.wordings)-1, len(m.editions)-1
	fits := make([][]bool, present)
	most := make([][]int, present+1)
	most[0] = make([]int, earlier+1)
	for index := range present {
		m.err = cmp.Or(m.err, m.awake())
		fits[index], most[index+1] = make([]bool, earlier), make([]int, earlier+1)
		for number := 1; number <= earlier; number++ {
			most[index+1][number] = max(most[index][number], most[index+1][number-1])
			if m.repeated(index) {
				continue
			}
			if _, fit := m.place(m.wordings[index], number); fit {
				fits[index][number-1] = true
				most[index+1][number] = max(most[index+1][number], most[index][number-1]+1)
			}
		}
	}
	numbers := make([]int, present+1)
	numbers[present] = earlier + 1
	below := earlier
	for index := present - 1; index >= 0; index-- {
		for number := below; number > 0; number-- {
			if fits[index][number-1] && most[index][number-1]+1 == most[index+1][below] {
				numbers[index], below = number, number-1
				break
			}
		}
	}
	return numbers
}

func (m *editionMatcher) build(numbers []int, created *wordingCut) {
	rows := make([]textEditionRow, 0, len(numbers)+len(m.editions))
	var after *wordingCut
	for index := len(numbers) - 1; index >= 0; index-- {
		m.err = cmp.Or(m.err, m.awake())
		cut := m.wordings[index]
		row := textEditionRow{number: numbers[index], wordsIn: wordsInHere, sum: cut.sum, wording: index}
		switch {
		case index == len(numbers)-1:
			row.wordsIn = wordsInItem
		case after != nil && after.sum == cut.sum:
			row.wordsIn = wordsInNext
		}
		if row.number > 0 {
			row.parts, _ = m.place(cut, row.number)
		}
		rows, after = append(rows, row), cut
		if row.number == 0 {
			continue
		}
		older := 0
		for before := index - 1; before >= 0 && older == 0; before-- {
			older = numbers[before]
		}
		for number := row.number - 1; number > older; number-- {
			var unkept textEditionRow
			unkept, after = m.unkept(number, after, created)
			rows = append(rows, unkept)
		}
	}
	slices.Reverse(rows)
	for _, row := range rows {
		if row.wordsIn == wordsLost {
			m.match.lost++
		} else if row.number > 0 && slices.ContainsFunc(row.parts, m.editions[row.number-1].unseen) {
			m.match.unplaced++
		}
	}
	m.match.rows = rows
}

func (m *editionMatcher) unkept(number int, after, created *wordingCut) (textEditionRow, *wordingCut) {
	row := textEditionRow{number: number, wording: -1}
	if number == 1 && created != nil && (after == nil || created.sum != after.sum) {
		if parts, fit := m.place(created, number); fit || m.deleted {
			row.wordsIn, row.sum, row.parts = wordsInEvent, created.sum, parts
			return row, created
		}
	}
	if after != nil {
		parts, fit := m.place(after, number)
		if fit || m.deleted && number == 1 && created != nil && created.sum == after.sum {
			row.wordsIn, row.sum, row.parts = wordsInNext, after.sum, parts
			return row, after
		}
	}
	row.wordsIn, row.parts = wordsLost, m.editions[number-1].unplaced()
	return row, nil
}

func (m *editionMatcher) place(cut *wordingCut, number int) ([]placedPart, bool) {
	edition := m.editions[number-1]
	if m.deleted {
		return nil, false
	}
	spans := edition.spansOfBlocks(cut)
	if spans == nil && edition.mayHold(cut) && m.err == nil {
		words, err := cut.again()
		if err != nil {
			m.err = err
			return nil, false
		}
		var gaveUp bool
		if spans, gaveUp = edition.spansBySearch(words); gaveUp {
			m.gaveUp[cut] = true
		}
	}
	if spans == nil {
		return edition.unplaced(), false
	}
	return edition.placed(spans, number == len(m.editions)), true
}

type cutBlock struct {
	hash, nodeType string
	from, to       int
}

type wordingCut struct {
	sum         string
	blocks      []cutBlock
	ink, inside ink
	again       func() (string, error)
}

func newWordingCut(words string, again func() (string, error)) *wordingCut {
	cut := &wordingCut{sum: itemblocks.BodySHA256(words), ink: inkOf(words), again: again}
	characters, reached := 0, 0
	for _, block := range itemblocks.Split(words) {
		characters += utf8.RuneCountInString(words[reached:block.From])
		placed := cutBlock{hash: block.Hash, nodeType: block.Type, from: characters}
		characters += utf8.RuneCountInString(words[block.From:block.To])
		placed.to, reached = characters, block.To
		cut.blocks = append(cut.blocks, placed)
		cut.inside = cut.inside.and(inkOf(block.Text))
	}
	return cut
}

func lineFeeds(words string) string { return strings.ReplaceAll(words, "\r\n", "\n") }

func isPartWhiteSpace(sign byte) bool { return strings.IndexByte(partWhiteSpace, sign) >= 0 }

type ink struct {
	weight int
	runs   uint64
}

func (i ink) and(other ink) ink {
	return ink{weight: i.weight + other.weight, runs: i.runs + other.runs}
}

func inkOf(words string) ink {
	const basis, prime = 14695981039346656037, 1099511628211
	all, run := ink{}, uint64(basis)
	for index := range len(words) + 1 {
		if index < len(words) && !isPartWhiteSpace(words[index]) {
			all.weight++
			run = (run ^ uint64(words[index])) * prime
			continue
		}
		if run != basis {
			all.runs += (run ^ run>>32) * prime
			run = basis
		}
	}
	return all
}

type editionTexts struct {
	parts   []editionPart
	ink     ink
	unheard int
}

func newEditionTexts(parts []editionPart) editionTexts {
	edition := editionTexts{parts: parts}
	for _, part := range parts {
		if part.text == nil {
			edition.unheard++
			continue
		}
		edition.ink = edition.ink.and(part.text.ink)
	}
	return edition
}

func (e editionTexts) mayHold(cut *wordingCut) bool {
	if e.unheard == 0 {
		return cut.ink == e.ink
	}
	return cut.ink.weight > e.ink.weight
}

type partSpan struct {
	part, from, to int
	nodeType       string
}

func (e editionTexts) spansOfBlocks(cut *wordingCut) []partSpan {
	heard := len(e.parts) - e.unheard
	if e.unheard == 0 && (len(cut.blocks) != heard || cut.inside != e.ink) || e.unheard > 0 && len(cut.blocks) <= heard {
		return nil
	}
	open := make(map[string][]int, heard)
	for index, part := range e.parts {
		if part.text != nil {
			open[part.text.hash] = append(open[part.text.hash], index)
		}
	}
	spans := make([]partSpan, 0, heard)
	for _, block := range cut.blocks {
		if parts := open[block.hash]; len(parts) > 0 {
			spans = append(spans, partSpan{part: parts[0], from: block.from, to: block.to, nodeType: block.nodeType})
			open[block.hash] = parts[1:]
		}
	}
	if len(spans) < heard {
		return nil
	}
	return spans
}

func (e editionTexts) spansBySearch(words string) (spans []partSpan, gaveUp bool) {
	lf := lineFeeds(words)
	open := make(map[string][]int, len(e.parts))
	for index, part := range e.parts {
		if part.text != nil {
			open[part.text.lf] = append(open[part.text.lf], index)
		}
	}
	search := newPartSearch(lf, open, e.unheard > 0)
	if !search.from(0, false) {
		return nil, search.steps > partSearchSteps
	}
	spans = make([]partSpan, len(search.found))
	characters, reached := 0, 0
	to := func(offset int) int {
		for ; reached < offset; reached++ {
			if lf[reached] == '\n' && strings.HasPrefix(words, "\r\n") {
				characters++
				words = words[1:]
			}
			if utf8.RuneStart(words[0]) {
				characters++
			}
			words = words[1:]
		}
		return characters
	}
	for index, found := range search.found {
		text := search.texts[found.text]
		spans[index] = partSpan{part: open[text][0], from: to(found.at), to: to(found.at + len(text))}
		open[text] = open[text][1:]
	}
	return spans, false
}

func (e editionTexts) placed(spans []partSpan, present bool) []placedPart {
	parts := e.unplaced()
	order := make([]int, 0, len(parts))
	for _, span := range spans {
		part := &parts[span.part]
		part.from, part.to = span.from, span.to
		if !present {
			part.nodeType = cmp.Or(span.nodeType, part.nodeType)
		}
		order = append(order, span.part)
	}
	if present {
		return parts
	}
	for index, part := range e.parts {
		if part.text == nil {
			order = append(order, index)
		}
	}
	ordered := make([]placedPart, len(order))
	for place, index := range order {
		ordered[place] = parts[index]
	}
	return ordered
}

func (e editionTexts) unplaced() []placedPart {
	parts := make([]placedPart, len(e.parts))
	for index, part := range e.parts {
		parts[index] = placedPart{id: part.id, nodeType: part.nodeType, from: -1, to: -1}
	}
	return parts
}

func (e editionTexts) unseen(placed placedPart) bool {
	return placed.from < 0 && slices.ContainsFunc(e.parts, func(part editionPart) bool {
		return part.id == placed.id && part.text != nil
	})
}

type partSearch struct {
	words string
	texts []string
	left  []int
	open  int
	gaps  bool
	steps int
	found []foundPart
}

type foundPart struct{ text, at int }

func newPartSearch(words string, open map[string][]int, gaps bool) *partSearch {
	search := &partSearch{words: words, gaps: gaps}
	for text := range open {
		search.texts = append(search.texts, text)
	}
	slices.SortFunc(search.texts, func(first, second string) int {
		return cmp.Or(cmp.Compare(len(second), len(first)), cmp.Compare(first, second))
	})
	for _, text := range search.texts {
		search.left = append(search.left, len(open[text]))
		search.open += len(open[text])
	}
	return search
}

func (s *partSearch) from(at int, skipped bool) bool {
	for ; ; at++ {
		if !skipped || at == 0 || isPartWhiteSpace(s.words[at-1]) {
			if s.tryAt(at) {
				return true
			}
		}
		switch {
		case s.steps > partSearchSteps:
			return false
		case at == len(s.words):
			return s.open == 0
		case isPartWhiteSpace(s.words[at]):
		case s.gaps:
			skipped = true
		default:
			return false
		}
	}
}

func (s *partSearch) tryAt(at int) bool {
	for index, text := range s.texts {
		end := at + len(text)
		if s.left[index] == 0 || !strings.HasPrefix(s.words[at:], text) || end < len(s.words) && !isPartWhiteSpace(s.words[end]) {
			continue
		}
		if s.steps++; s.steps > partSearchSteps {
			return false
		}
		s.left[index]--
		s.open--
		s.found = append(s.found, foundPart{text: index, at: at})
		if s.from(end, false) {
			return true
		}
		s.found = s.found[:len(s.found)-1]
		s.open++
		s.left[index]++
	}
	return false
}
