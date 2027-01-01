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

type editionPart struct {
	id, nodeType string
	text         *string
}

type placedPart struct {
	id, nodeType string
	from, to     int
}

type textEditionRow struct {
	number  int
	wordsIn string
	words   *string
	wording int
	parts   []placedPart
}

type textEditionsMatch struct {
	rows                   []textEditionRow
	lost, unplaced, gaveUp int
}

func matchTextEditions(wordings []string, editions [][]editionPart, created *string, deleted bool) textEditionsMatch {
	m := editionMatcher{deleted: deleted}
	for _, words := range wordings {
		m.wordings = append(m.wordings, newWordingCut(words))
	}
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
	return m.match
}

type editionMatcher struct {
	wordings []*wordingCut
	editions []editionTexts
	deleted  bool
	match    textEditionsMatch
}

func (m *editionMatcher) repeated(index int) bool {
	return index+1 < len(m.wordings) && m.wordings[index].words == m.wordings[index+1].words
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

func (m *editionMatcher) build(numbers []int, created *string) {
	rows := make([]textEditionRow, 0, len(numbers)+len(m.editions))
	var after *string
	for index := len(numbers) - 1; index >= 0; index-- {
		cut := m.wordings[index]
		row := textEditionRow{number: numbers[index], wordsIn: wordsInHere, words: &cut.words, wording: index}
		switch {
		case index == len(numbers)-1:
			row.wordsIn = wordsInItem
		case after != nil && *after == cut.words:
			row.wordsIn = wordsInNext
		}
		if row.number > 0 {
			row.parts, _ = m.place(cut, row.number)
		}
		rows, after = append(rows, row), row.words
		if row.number == 0 {
			continue
		}
		older := 0
		for before := index - 1; before >= 0 && older == 0; before-- {
			older = numbers[before]
		}
		for number := row.number - 1; number > older; number-- {
			unkept := m.unkept(number, after, created)
			rows, after = append(rows, unkept), unkept.words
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

func (m *editionMatcher) unkept(number int, after, created *string) textEditionRow {
	row := textEditionRow{number: number, wording: -1}
	if number == 1 && created != nil && (after == nil || *created != *after) {
		if parts, fit := m.place(newWordingCut(*created), number); fit || m.deleted {
			row.wordsIn, row.words, row.parts = wordsInEvent, created, parts
			return row
		}
	}
	if after != nil {
		parts, fit := m.place(newWordingCut(*after), number)
		if fit || m.deleted && number == 1 && created != nil && *created == *after {
			row.wordsIn, row.words, row.parts = wordsInNext, after, parts
			return row
		}
	}
	row.wordsIn, row.parts = wordsLost, m.editions[number-1].unplaced()
	return row
}

func (m *editionMatcher) place(cut *wordingCut, number int) ([]placedPart, bool) {
	edition := m.editions[number-1]
	if m.deleted {
		return nil, false
	}
	spans, gaveUp := edition.spans(cut)
	if gaveUp && !cut.gaveUp {
		cut.gaveUp = true
		m.match.gaveUp++
	}
	if spans == nil {
		return edition.unplaced(), false
	}
	return edition.placed(cut, spans, number == len(m.editions)), true
}

type wordingCut struct {
	words  string
	lf     string
	breaks []int
	blocks []itemblocks.Block
	texts  map[string]int
	weight int
	gaveUp bool
}

func newWordingCut(words string) *wordingCut {
	cut := &wordingCut{words: words, lf: lineFeeds(words), blocks: itemblocks.Split(words), texts: map[string]int{}}
	if len(cut.lf) < len(words) {
		for from := 0; ; {
			at := strings.Index(words[from:], "\r\n")
			if at < 0 {
				break
			}
			cut.breaks = append(cut.breaks, from+at-len(cut.breaks))
			from += at + len("\r\n")
		}
	}
	for index := range cut.blocks {
		cut.texts[lineFeeds(cut.blocks[index].Text)]++
	}
	cut.weight = inkWeight(cut.lf)
	return cut
}

func (cut *wordingCut) stored(offset int) int {
	before, _ := slices.BinarySearch(cut.breaks, offset)
	return offset + before
}

func lineFeeds(words string) string { return strings.ReplaceAll(words, "\r\n", "\n") }

func isPartWhiteSpace(sign byte) bool { return strings.IndexByte(partWhiteSpace, sign) >= 0 }

func inkWeight(words string) int {
	weight := len(words)
	for _, space := range []byte(partWhiteSpace) {
		weight -= strings.Count(words, string(space))
	}
	return weight
}

type editionTexts struct {
	parts   []editionPart
	byText  map[string][]int
	weight  int
	unheard int
}

func newEditionTexts(parts []editionPart) editionTexts {
	edition := editionTexts{parts: parts, byText: make(map[string][]int, len(parts))}
	for index, part := range parts {
		if part.text == nil {
			edition.unheard++
			continue
		}
		text := lineFeeds(*part.text)
		edition.byText[text] = append(edition.byText[text], index)
		edition.weight += inkWeight(text)
	}
	return edition
}

type partSpan struct {
	part, from, to int
	nodeType       string
}

func (e editionTexts) spans(cut *wordingCut) (spans []partSpan, gaveUp bool) {
	if spans := e.spansOfBlocks(cut); spans != nil {
		return spans, false
	}
	if e.unheard == 0 && cut.weight != e.weight || e.unheard > 0 && cut.weight <= e.weight {
		return nil, false
	}
	search := newPartSearch(cut.lf, e)
	if !search.from(0, false) {
		return nil, search.steps > partSearchSteps
	}
	taken := make(map[string]int, len(e.byText))
	spans = make([]partSpan, len(search.found))
	for index, found := range search.found {
		text := search.texts[found.text]
		spans[index] = partSpan{part: e.byText[text][taken[text]], from: cut.stored(found.at), to: cut.stored(found.at + len(text))}
		taken[text]++
	}
	return spans, false
}

func (e editionTexts) spansOfBlocks(cut *wordingCut) []partSpan {
	heard := len(e.parts) - e.unheard
	if e.unheard == 0 && len(cut.blocks) != heard || e.unheard > 0 && len(cut.blocks) <= heard {
		return nil
	}
	for text, parts := range e.byText {
		if cut.texts[text] < len(parts) {
			return nil
		}
	}
	taken := make(map[string]int, len(e.byText))
	spans := make([]partSpan, 0, heard)
	for _, block := range cut.blocks {
		text := lineFeeds(block.Text)
		if parts := e.byText[text]; taken[text] < len(parts) {
			spans = append(spans, partSpan{part: parts[taken[text]], from: block.From, to: block.To, nodeType: block.Type})
			taken[text]++
		}
	}
	return spans
}

func (e editionTexts) placed(cut *wordingCut, spans []partSpan, present bool) []placedPart {
	parts := e.unplaced()
	order := make([]int, 0, len(parts))
	characters, reached := 0, 0
	for _, span := range spans {
		part := &parts[span.part]
		characters += utf8.RuneCountInString(cut.words[reached:span.from])
		part.from = characters
		characters += utf8.RuneCountInString(cut.words[span.from:span.to])
		part.to, reached = characters, span.to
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

func newPartSearch(words string, edition editionTexts) *partSearch {
	search := &partSearch{words: words, gaps: edition.unheard > 0, open: len(edition.parts) - edition.unheard}
	for text := range edition.byText {
		search.texts = append(search.texts, text)
	}
	slices.SortFunc(search.texts, func(first, second string) int {
		return cmp.Or(cmp.Compare(len(second), len(first)), cmp.Compare(first, second))
	})
	for _, text := range search.texts {
		search.left = append(search.left, len(edition.byText[text]))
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
