package artifactcmd

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

type headedOpener struct {
	*typedOpener
	head string
}

func headedOpenerOf(line string) *headedOpener {
	if !strings.HasSuffix(line, "}") {
		return nil
	}
	for at := 0; at < len(line); at += max(1, runOf(line, at, ':')) {
		brace := typedFenceBrace(line, at)
		if brace == -1 {
			continue
		}
		opener := typedOpenerAt(line, at)
		if opener == nil {
			return nil
		}
		return &headedOpener{typedOpener: opener, head: line[:brace+1]}
	}
	return nil
}

func attributesByName(attributes []directiveAttribute) map[string]int {
	byName := make(map[string]int, len(attributes))
	for index, attribute := range attributes {
		byName[attribute.name] = index
	}
	if len(byName) != len(attributes) {
		return nil
	}
	return byName
}

type alignedOpener struct {
	line      string
	reordered bool
	respelled bool
}

func gapAt(gaps []string, index int) string {
	if index < len(gaps) {
		return gaps[index]
	}
	return ""
}

func inStoredOrder(given, stored *headedOpener) *alignedOpener {
	written := attributesByName(given.attributes)
	if written == nil || attributesByName(stored.attributes) == nil || len(stored.attributes) != len(given.attributes) {
		return nil
	}
	line := given.head + gapAt(given.gaps, 0)
	reordered, respelled := false, false
	for index, attribute := range stored.attributes {
		at, ok := written[attribute.name]
		if !ok {
			return nil
		}
		source := given.attributes[at]
		reordered = reordered || at != index
		text := source.text
		if sameAttributeValue(source, attribute) {
			text = attribute.text
		}
		respelled = respelled || text != source.text
		line += text + gapAt(given.gaps, index+1)
	}
	return &alignedOpener{line: line + "}", reordered: reordered, respelled: respelled}
}

func acceptedOpener(given *headedOpener, held string, stored *headedOpener) *alignedOpener {
	if given == nil || stored == nil {
		return nil
	}
	aligned := inStoredOrder(given, stored)
	if aligned == nil || aligned.line != held {
		return nil
	}
	return aligned
}

func rebuiltLineClause(aligned *alignedOpener) string {
	switch {
	case aligned == nil:
		return ""
	case aligned.respelled && aligned.reordered:
		return ", with its attributes written and ordered as Dispatch stores them,"
	case aligned.respelled:
		return ", with its attribute values written as Dispatch stores them,"
	case aligned.reordered:
		return ", with its attributes put in the order Dispatch stores,"
	}
	return ""
}

func reorderedBlockLine(line int, opener *headedOpener) string {
	named := opener.typ + " block"
	if opener.id != nil {
		named += " " + *opener.id
	}
	names := make([]string, len(opener.attributes))
	for i, attribute := range opener.attributes {
		names[i] = attribute.name
	}
	return fmt.Sprintf("This upload put the attributes of %s (line %d) in the order Dispatch stores: %s.", named, line, strings.Join(names, ", "))
}

func attributeOrderNotices(given, stored string) ([]string, bool) {
	written := strings.Split(withoutFinalLineFeed(given), "\n")
	holds := strings.Split(withoutFinalLineFeed(stored), "\n")
	if len(written) != len(holds) {
		return nil, false
	}
	lines := []string{}
	for index, held := range holds {
		wrote := written[index]
		if wrote == held {
			continue
		}
		opener := headedOpenerOf(held)
		if opener == nil {
			return nil, false
		}
		aligned := acceptedOpener(headedOpenerOf(wrote), held, opener)
		if aligned == nil {
			return nil, false
		}
		if aligned.reordered {
			lines = append(lines, reorderedBlockLine(index+1, opener))
		}
	}
	return lines, true
}

const storedLineQuoted = 200

func jsQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func quotedStoredLine(characters []rune, from int) string {
	end := min(len(characters), from+storedLineQuoted)
	shown := characters[min(from, end):end]
	quote := jsQuote(string(shown))
	cutAfter := from+len(shown) < len(characters)
	if from == 0 && !cutAfter {
		return quote
	}
	cut := "before the last"
	switch {
	case from == 0:
		cut = "after"
	case cutAfter:
		cut = "before and after"
	}
	return fmt.Sprintf("%s (cut %s %d of its %d characters)", quote, cut, len(shown), len(characters))
}

func jsSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0xfeff, 0x2028, 0x2029:
		return true
	}
	return unicode.Is(unicode.Zs, r)
}

type lineWord struct {
	text      string
	attribute bool
}

func plainWords(text string) []lineWord {
	var words []lineWord
	start := 0
	var space bool
	for at, r := range text {
		s := jsSpace(r)
		if at > start && s != space {
			words = append(words, lineWord{text: text[start:at]})
			start = at
		}
		space = s
	}
	if start < len(text) {
		words = append(words, lineWord{text: text[start:]})
	}
	return words
}

func lineWords(line string, opener *headedOpener) []lineWord {
	if opener == nil {
		return plainWords(line)
	}
	words := plainWords(opener.head)
	for index, gap := range opener.gaps {
		if gap != "" {
			words = append(words, lineWord{text: gap})
		}
		if index < len(opener.attributes) {
			words = append(words, lineWord{text: opener.attributes[index].text, attribute: true})
		}
	}
	return append(words, lineWord{text: "}"})
}

func hasNonSpace(text string) bool {
	for _, r := range text {
		if !jsSpace(r) {
			return true
		}
	}
	return false
}

func wordText(word lineWord, from int, characters []rune) string {
	if word.attribute {
		return "the attribute " + word.text
	}
	kind := "the space"
	if hasNonSpace(word.text) {
		kind = "the word"
	}
	return kind + " " + quotedStoredLine(characters, from)
}

func wordDifference(written, holds []lineWord) string {
	before := 0
	for index := range max(len(written), len(holds)) {
		var given, stored *lineWord
		if index < len(written) {
			given = &written[index]
		}
		if index < len(holds) {
			stored = &holds[index]
		}
		if given != nil && stored != nil && given.text == stored.text {
			before += len([]rune(given.text))
			continue
		}
		if given == nil && stored != nil {
			return fmt.Sprintf("ends after character %d, where Dispatch goes on with %s", before, wordText(*stored, 0, []rune(stored.text)))
		}
		if given != nil && stored == nil {
			return fmt.Sprintf("reads %s at character %d, where Dispatch ends the line", wordText(*given, 0, []rune(given.text)), before+1)
		}
		wrote := []rune(given.text)
		held := []rune(stored.text)
		from := 0
		if !given.attribute && !stored.attribute && max(len(wrote), len(held)) > storedLineQuoted {
			for from < len(wrote) && from < len(held) && wrote[from] == held[from] {
				from++
			}
			tail := max(0, from-storedLineQuoted)
			if from == len(wrote) {
				return fmt.Sprintf("ends %s after character %d, where Dispatch goes on with %s", wordText(*given, tail, wrote), before+from, wordText(*stored, from, held))
			}
			if from == len(held) {
				return fmt.Sprintf("reads %s at character %d, where Dispatch ends %s", wordText(*given, from, wrote), before+from+1, wordText(*stored, tail, held))
			}
		}
		return fmt.Sprintf("reads %s at character %d, where Dispatch stores %s", wordText(*given, from, wrote), before+from+1, wordText(*stored, from, held))
	}
	return "differs from the line Dispatch stores"
}

func attributeDifference(line int, given, stored *headedOpener) (string, bool) {
	written := attributesByName(given.attributes)
	if written == nil {
		return "", false
	}
	for _, attribute := range stored.attributes {
		at, ok := written[attribute.name]
		if !ok {
			return fmt.Sprintf("Dispatch adds the attribute %s to line %d", attribute.text, line), true
		}
		source := given.attributes[at]
		if !sameAttributeValue(source, attribute) {
			return fmt.Sprintf("line %d holds the attribute %s, which Dispatch stores as %s", line, source.text, attribute.text), true
		}
	}
	held := map[string]bool{}
	for _, attribute := range stored.attributes {
		held[attribute.name] = true
	}
	for _, attribute := range given.attributes {
		if !held[attribute.name] {
			return fmt.Sprintf("line %d holds the attribute %s, which Dispatch drops", line, attribute.text), true
		}
	}
	return "", false
}

func lineDifference(line int, wrote string, given *headedOpener, held string, stored *headedOpener) string {
	if given == nil || stored == nil {
		return fmt.Sprintf("line %d %s", line, wordDifference(lineWords(wrote, nil), lineWords(held, nil)))
	}
	if attribute, ok := attributeDifference(line, given, stored); ok {
		return attribute
	}
	aligned := inStoredOrder(given, stored)
	source := wrote
	if aligned != nil {
		source = aligned.line
	}
	opener := given
	if source != wrote {
		opener = headedOpenerOf(source)
	}
	return fmt.Sprintf("line %d%s %s", line, rebuiltLineClause(aligned), wordDifference(lineWords(source, opener), lineWords(held, stored)))
}

type textLine struct {
	text      string
	blank     bool
	underline bool
	words     map[string]bool
	phrase    string
}

var (
	entityPattern = regexp.MustCompile(`&#?\w+;`)
	wordPattern   = regexp.MustCompile(`[\p{L}\p{N}]+`)
)

func jsTrim(s string) string { return strings.TrimFunc(s, jsSpace) }

func underlineText(line string) bool {
	t := jsTrim(line)
	if t == "" {
		return false
	}
	return strings.Trim(t, "-") == "" || strings.Trim(t, "=") == ""
}

func splitTextLines(text string) []string {
	var lines []string
	start := 0
	for at := range len(text) {
		switch {
		case text[at] == '\n':
			lines = append(lines, text[start:at])
			start = at + 1
		case text[at] == '\r' && (at+1 >= len(text) || text[at+1] != '\n'):
			lines = append(lines, text[start:at+1])
			start = at + 1
		}
	}
	return append(lines, text[start:])
}

func textLines(text string) []textLine {
	raw := splitTextLines(withoutFinalLineFeed(text))
	lines := make([]textLine, len(raw))
	for index, line := range raw {
		words := wordPattern.FindAllString(entityPattern.ReplaceAllString(line, " "), -1)
		set := make(map[string]bool, len(words))
		for _, word := range words {
			set[word] = true
		}
		previous := ""
		if index > 0 {
			previous = raw[index-1]
		}
		lines[index] = textLine{
			text:      line,
			blank:     jsTrim(line) == "",
			underline: underlineText(line) && jsTrim(previous) != "",
			words:     set,
			phrase:    " " + strings.Join(words, " ") + " ",
		}
	}
	return lines
}

const (
	alignedLines    = 256
	leftAtWindowEnd = 0.5
	movePair        = 0
	moveDrop        = 1
	moveWrite       = 2
	moveJoin        = 3
)

func aloneCost(line textLine) float64 {
	if line.blank {
		return 0.1
	}
	return 1
}

func pairCost(wrote, held textLine, shared float64) float64 {
	sameRole := wrote.underline == held.underline
	if wrote.text == held.text {
		if sameRole {
			return 0
		}
		return 1
	}
	if wrote.blank != held.blank {
		return math.Inf(1)
	}
	if wrote.blank {
		return aloneCost(wrote)
	}
	fewer := float64(min(len(wrote.words), len(held.words)))
	if fewer == 0 {
		if sameRole && len(wrote.words) == len(held.words) {
			return 1
		}
		return 1.95
	}
	if shared < fewer {
		return 1.95 - (0.9*shared)/fewer
	}
	if strings.HasPrefix(held.phrase, wrote.phrase) || strings.HasPrefix(wrote.phrase, held.phrase) {
		return 1
	}
	return 1.05
}

func joinCost(wrote, held textLine, shared float64) float64 {
	size := float64(len(wrote.words))
	var kept bool
	if size == 0 {
		kept = !wrote.blank && strings.Contains(held.text, jsTrim(wrote.text))
	} else {
		kept = shared*2 > size
	}
	if !kept {
		return math.Inf(1)
	}
	if strings.Contains(held.phrase, wrote.phrase) {
		return 0.55
	}
	return 1.1 - shared/max(1, size)/2
}

func lineMoves(written []textLine, before *textLine, holds []textLine, writtenGoesOn, holdsGoesOn bool) []uint8 {
	width := len(holds) + 1
	moves := make([]uint8, (len(written)+1)*width)
	for i := len(written) * width; i < len(moves); i++ {
		moves[i] = moveWrite
	}
	joinable := make([]*textLine, 0, width)
	joinable = append(joinable, before)
	for i := range holds {
		joinable = append(joinable, &holds[i])
	}
	columnsAfter := map[string][]int{}
	for column, held := range joinable {
		if held == nil {
			continue
		}
		for word := range held.words {
			columnsAfter[word] = append(columnsAfter[word], column)
		}
	}
	heldLeft := 1.0
	if writtenGoesOn {
		heldLeft = leftAtWindowEnd
	}
	writtenLeft := 1.0
	if holdsGoesOn {
		writtenLeft = leftAtWindowEnd
	}
	below := make([]float64, width)
	for column := len(holds) - 1; column >= 0; column-- {
		below[column] = below[column+1] + aloneCost(holds[column])*heldLeft
	}
	inf := math.Inf(1)
	for row := len(written) - 1; row >= 0; row-- {
		wrote := written[row]
		shared := make([]float64, width)
		for word := range wrote.words {
			for _, column := range columnsAfter[word] {
				shared[column]++
			}
		}
		costs := make([]float64, width)
		for column := len(holds); column >= 0; column-- {
			paired, joined, added := inf, inf, inf
			if column < len(holds) {
				paired = below[column+1] + pairCost(wrote, holds[column], shared[column+1])
				added = costs[column+1] + aloneCost(holds[column])
			}
			if previous := joinable[column]; previous != nil {
				joined = below[column] + joinCost(wrote, *previous, shared[column])
			}
			alone := aloneCost(wrote)
			if column >= len(holds) {
				alone *= writtenLeft
			}
			dropped := below[column] + alone
			cost := min(paired, joined, dropped, added)
			costs[column] = cost
			switch cost {
			case joined:
				moves[row*width+column] = moveJoin
			case paired:
				moves[row*width+column] = movePair
			case dropped:
				moves[row*width+column] = moveDrop
			default:
				moves[row*width+column] = moveWrite
			}
		}
		below = costs
	}
	return moves
}

type numberedLine struct {
	line int
	text string
}

type linePair struct {
	given  []numberedLine
	stored *numberedLine
}

func lineTextAt(lines []textLine, at int) (string, bool) {
	if at < 0 || at >= len(lines) {
		return "", false
	}
	return lines[at].text, true
}

func differingLines(givenText, storedText string) []linePair {
	written := textLines(givenText)
	holds := textLines(storedText)
	var pairs []linePair
	row, column := 0, 0
	for row < len(written) || column < len(holds) {
		w, wok := lineTextAt(written, row)
		h, hok := lineTextAt(holds, column)
		if wok == hok && w == h {
			row++
			column++
			continue
		}
		top, left := row, column
		window := holds[left:min(len(holds), left+alignedLines)]
		var before *textLine
		if left > 0 {
			before = &holds[left-1]
		}
		moves := lineMoves(written[top:min(len(written), top+alignedLines)], before, window, top+alignedLines < len(written), left+alignedLines < len(holds))
		for (row < len(written) || column < len(holds)) && max(row-top, column-left) < alignedLines/2 {
			move := moves[(row-top)*(len(window)+1)+column-left]
			given, gok := "", false
			if move != moveWrite {
				given, gok = lineTextAt(written, row)
			}
			stored, sok := "", false
			if move == movePair || move == moveWrite {
				stored, sok = lineTextAt(holds, column)
			}
			accepted := gok == sok && given == stored || gok && sok && acceptedOpener(headedOpenerOf(given), stored, headedOpenerOf(stored)) != nil
			var givenLines []numberedLine
			if gok {
				givenLines = []numberedLine{{line: row + 1, text: given}}
			}
			if last := len(pairs) - 1; move == moveJoin && last >= 0 && pairs[last].stored != nil && pairs[last].stored.line == column {
				pairs[last].given = append(pairs[last].given, givenLines...)
			} else if !accepted {
				pair := linePair{given: givenLines}
				if sok {
					pair.stored = &numberedLine{line: column + 1, text: stored}
				}
				pairs = append(pairs, pair)
			}
			if move != moveWrite {
				row++
			}
			if move == movePair || move == moveWrite {
				column++
			}
		}
	}
	return pairs
}

func pairDifference(pair linePair) string {
	var given *numberedLine
	if len(pair.given) > 0 {
		given = &pair.given[0]
	}
	if pair.stored == nil {
		line, text := "undefined", ""
		if given != nil {
			line, text = strconv.Itoa(given.line), given.text
		}
		return fmt.Sprintf("the store drops line %s, %s", line, quotedStoredLine([]rune(text), 0))
	}
	if given == nil {
		return fmt.Sprintf("the store writes a line %d, %s", pair.stored.line, quotedStoredLine([]rune(pair.stored.text), 0))
	}
	return lineDifference(given.line, given.text, headedOpenerOf(given.text), pair.stored.text, headedOpenerOf(pair.stored.text))
}

type span struct{ from, to int }

type partedSpan struct{ given, stored span }

const (
	meetingLength = 8
	meetingReach  = 1000
)

func nextMeeting(wrote []rune, row int, held []rune, column int) (int, int) {
	writtenLeft := len(wrote) - row
	heldLeft := len(held) - column
	reach := min(meetingReach, writtenLeft+heldLeft)
	for distance := 1; distance <= reach; distance++ {
		most := min(distance, writtenLeft)
		for skipped := max(0, distance-heldLeft); skipped <= most; skipped++ {
			added := distance - skipped
			same := 0
			for same < meetingLength && runeAt(wrote, row+skipped+same) == runeAt(held, column+added+same) {
				same++
			}
			if same == meetingLength {
				return skipped, added
			}
		}
	}
	return min(meetingReach, writtenLeft), min(meetingReach, heldLeft)
}

func runeAt(characters []rune, at int) rune {
	if at < 0 || at >= len(characters) {
		return -1
	}
	return characters[at]
}

func partedSpans(wrote, held []rune) []partedSpan {
	if max(len(wrote), len(held)) <= storedLineQuoted {
		return []partedSpan{{given: span{0, len(wrote)}, stored: span{0, len(held)}}}
	}
	around := storedLineQuoted / 2
	var spans []partedSpan
	row, column := 0, 0
	for row < len(wrote) || column < len(held) {
		if runeAt(wrote, row) == runeAt(held, column) {
			row++
			column++
			continue
		}
		given, stored := max(0, row-around), max(0, column-around)
		if last := len(spans) - 1; last >= 0 && spans[last].given.to >= row-around {
			given, stored = spans[last].given.from, spans[last].stored.from
			spans = spans[:last]
		}
		skipped, added := nextMeeting(wrote, row, held, column)
		row += skipped
		column += added
		spans = append(spans, partedSpan{
			given:  span{given, min(len(wrote), row+around)},
			stored: span{stored, min(len(held), column+around)},
		})
	}
	return spans
}

func quotedPart(name string, characters []rune, s span) []string {
	whole := s.from <= 0 && s.to >= len(characters)
	first := max(0, s.from)
	end := min(len(characters), s.to)
	if !whole && first >= end {
		return nil
	}
	quote := jsQuote(string(characters[first:max(first, end)]))
	place := ""
	if !whole {
		place = fmt.Sprintf(" (characters %d to %d of %d)", first+1, end, len(characters))
	}
	return []string{name + ": " + quote + place}
}

func bothForms(pair linePair) string {
	type numbered struct {
		line       int
		characters []rune
	}
	lines := make([]numbered, len(pair.given))
	texts := make([]string, len(pair.given))
	for i, given := range pair.given {
		lines[i] = numbered{given.line, []rune(given.text)}
		texts[i] = given.text
	}
	if pair.stored == nil {
		var out []string
		for _, line := range lines {
			out = append(out, fmt.Sprintf("given line %d: %s", line.line, quotedStoredLine(line.characters, 0)))
		}
		return strings.Join(append(out, "stored: no line"), "\n")
	}
	wrote := []rune(strings.Join(texts, "\n"))
	held := []rune(pair.stored.text)
	var out []string
	for _, spans := range partedSpans(wrote, held) {
		start := 0
		var parts []string
		for _, line := range lines {
			s := span{spans.given.from - start, spans.given.to - start}
			start += len(line.characters) + 1
			parts = append(parts, quotedPart(fmt.Sprintf("given line %d", line.line), line.characters, s)...)
		}
		if len(lines) == 0 {
			parts = []string{"given: no line"}
		}
		out = append(out, parts...)
		out = append(out, quotedPart(fmt.Sprintf("stored line %d", pair.stored.line), held, spans.stored)...)
	}
	return strings.Join(out, "\n")
}

const storedTextPrinted = 2000

func storedTextShown(stored string) (string, string) {
	units := utf16.Encode([]rune(stored))
	if len(units) <= storedTextPrinted {
		return stored, ""
	}
	end := storedTextPrinted
	for ; end > 0; end-- {
		last := units[end-1]
		high := last >= 0xd800 && last <= 0xdbff
		low := last >= 0xdc00 && last <= 0xdfff
		if !(high || low && !(end >= 2 && units[end-2] >= 0xd800 && units[end-2] <= 0xdbff)) {
			break
		}
	}
	head := units[:end]
	for i := len(head) - 1; i >= 0; i-- {
		if head[i] == '\n' {
			head = head[:i+1]
			break
		}
	}
	return string(utf16.Decode(head)), fmt.Sprintf("\nThe text below is cut after %d of its %d characters: change the lines named above and send the text again.", len(head), len(units))
}

const pathKeepsBytes = "--path <file> in the CLI, under a name with a non-Markdown extension. If the name has no extension, use a path that does not end in .md or .markdown. A .md or .markdown name always imports as Markdown. Ignore trailing numeric extensions: rows.jsonl.1 uses .jsonl and Plan v1.2 has no extension"

func storedTextProblem(given, stored, name string) string {
	asBytes := ""
	if pathKeepsBytesOf(name) {
		asBytes = " To keep the text as you wrote it, send it as a file with " + pathKeepsBytes + "."
	}
	printed, cut := storedTextShown(stored)
	differences := differingLines(given, stored)
	difference := "each line reads the same, but the characters that end the lines differ"
	heading := ""
	if len(differences) > 0 {
		difference = pairDifference(differences[0])
		heading = "\nEach line that differs, as given and as Dispatch stores it:\n"
	}
	forms := make([]string, len(differences))
	for i, pair := range differences {
		forms[i] = bothForms(pair)
	}
	return "Dispatch stores this text under another spelling: " + difference + "." +
		" Send the text Dispatch stores, which is between the two marker lines below." + asBytes +
		heading + strings.Join(forms, "\n") +
		cut + "\n--- the text Dispatch stores ---\n" + printed +
		"--- end of the text Dispatch stores ---"
}

func withoutFinalLineFeed(text string) string {
	return strings.TrimSuffix(text, "\n")
}

type storedSpelling struct {
	sent      string
	reordered []string
	refusal   string
}

func storedUpload(given, stored, name string) storedSpelling {
	return storedSpelling{}
	if withoutFinalLineFeed(stored) == withoutFinalLineFeed(given) {
		return storedSpelling{sent: given, reordered: []string{}}
	}
	reordered, ok := attributeOrderNotices(given, stored)
	if !ok {
		return storedSpelling{refusal: storedTextProblem(given, stored, name)}
	}
	return storedSpelling{sent: stored, reordered: reordered}
}
