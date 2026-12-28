package pmdoc

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const notSpaceOrParen = `[^()\s\v\p{Zs}\x{2028}\x{2029}\x{feff}]`

var (
	cutOpenLinkDestination = regexp.MustCompile(`\[([^\[\]]*)\]\(` + notSpaceOrParen + `*$`)
	cutOpenLinkText        = regexp.MustCompile(`\[([^\[\]]*)$`)
	cutClosedLinkTail      = regexp.MustCompile(`^([^\[\]]*)\]\(` + notSpaceOrParen + `*\)`)
)

const SearchSnippetWords = 24

var searchSnippetLink = regexp.MustCompile(`\[[^\[\]\n]*\]\(` + notSpaceOrParen + `*\)`)

type SearchCut struct {
	Markdown  string
	pieces    []sourcePiece
	placement headlineSetBack
	from, to  int
	placed    bool
}

func (cut SearchCut) sourcePieces() []sourcePiece {
	if cut.pieces != nil || !cut.placed {
		return cut.pieces
	}
	return cut.placement.pieces(nil, 0, cut.from, cut.to)
}

func SearchSnippet(headline, source, start, stop string, mode DisplayMode) SearchCut {
	return searchSnippet(headline, source, start, stop, func(markdown string) displayPlaces {
		return readDisplayPlaces(markdown, mode, start, stop)
	})
}

func searchSnippet(headline, source, start, stop string, read func(markdown string) displayPlaces) SearchCut {
	plain := strings.NewReplacer(start, "", stop, "").Replace(headline)
	var tags []headlineTag
	if strings.IndexByte(source, '<') >= 0 {
		tags = headlineTags(source)
	}
	at := -1
	if plain != "" {
		at = strings.Index(source, plain)
	}
	end := at + len(plain)
	if at >= 0 && slices.ContainsFunc(tags, func(tag headlineTag) bool { return takesTag(tag, at, end) }) {
		at = -1
	}
	if at < 0 {
		if placed, from, to, ok := placeTaggedHeadline(headline, plain, source, tags, start, stop); ok {
			headline, at, end = placed, from, to
		}
	}
	marks := 0
	if start != "" {
		marks = strings.Count(headline, start)
	}
	if at < 0 {
		if countWords(headline) < SearchSnippetWords {
			return SearchCut{Markdown: headline}
		}
		balanced, kept := balanceCutMarkdown(headline)
		if balanced == headline || marksFewer(balanced, headline, start, stop) {
			return SearchCut{Markdown: headline}
		}
		if drawn := read(balanced); drawn.drawsCode() || drawn.marks < marks {
			if held := read(headline); drawn.marks < held.marks || held.drawsOutside(drawn, kept, takenFrom(kept, len(headline))) {
				return SearchCut{Markdown: headline}
			}
		}
		return SearchCut{Markdown: balanced}
	}
	setBack := headlineSetBack{headline: headline, start: start, stop: stop, at: at, end: end}
	if countWords(source) <= SearchSnippetWords {
		return SearchCut{Markdown: source[:at] + headline + source[end:], placement: setBack, to: len(source), placed: true}
	}
	code := text.CodeRanges(source)
	var whole string
	var held displayPlaces
	readWhole := func() {
		if whole == "" {
			whole = source[:at] + headline + source[end:]
			held = read(whole).in(setBack.pieces(nil, 0, 0, len(source)))
		}
	}
	var answer string
	var pieces []sourcePiece
	var taken []textRange
	var from, to int
	if block, ok := codeBlockHolding(code, at); ok {
		from, to = snippetLineStart(source, at), snippetLineEnd(source, end)
		fence := ""
		if from > block.Start {
			readWhole()
			if openerEnd := snippetLineEnd(source, block.Start); held.opensFenceOn(block.Start, openerEnd) {
				if strings.HasPrefix(source[openerEnd:], "\r\n") {
					openerEnd++
				}
				fence = source[block.Start : openerEnd+1]
				pieces = appendPiece(pieces, 0, len(fence), block.Start)
			}
		}
		answer, pieces = fence+source[from:at]+headline+source[end:to], setBack.pieces(pieces, len(fence), from, to)
	} else {
		from, to = widenSnippet(source, at, end, code, tags)
		snippet := source[from:at] + headline + source[end:to]
		if from == 0 && to == len(source) {
			return SearchCut{Markdown: snippet, placement: setBack, to: len(source), placed: true}
		}
		answer, pieces = snippet, setBack.pieces(nil, 0, from, to)
		if balanced, kept := balanceCutMarkdown(snippet); balanced != snippet && !marksFewer(balanced, snippet, start, stop) {
			answer, taken = balanced, sourceRanges(takenFrom(kept, len(snippet)), pieces)
			pieces = composedPieces(kept, pieces)
		}
	}
	answer, pieces = pieceSpelled(answer, pieces)
	drawn := read(answer)
	if !drawn.drawsCode() && drawn.marks >= marks {
		return SearchCut{Markdown: answer, pieces: pieces}
	}
	readWhole()
	if drawn.marks >= held.marks && !held.drawsOutside(drawn, pieces, taken) {
		return SearchCut{Markdown: answer, pieces: pieces}
	}
	if from, to = held.run(source, from, to); from > 0 || to < len(source) {
		run, runPieces := pieceSpelled(source[from:at]+headline+source[end:to], setBack.pieces(nil, 0, from, to))
		if ran := read(run); ran.marks >= held.marks && !held.drawsOutside(ran, runPieces, nil) {
			return SearchCut{Markdown: run, pieces: runPieces}
		}
	}
	return SearchCut{Markdown: whole, placement: setBack, to: len(source), placed: true}
}

type headlineSetBack struct {
	headline, start, stop string
	at, end               int
}

func (setBack headlineSetBack) pieces(pieces []sourcePiece, offset, from, to int) []sourcePiece {
	pieces = appendPiece(pieces, offset, offset+setBack.at-from, from)
	pieces = appendUnmarkedPieces(pieces, offset+setBack.at-from, setBack.headline, setBack.at, setBack.start, setBack.stop)
	offset += setBack.at - from + len(setBack.headline)
	return appendPiece(pieces, offset, offset+to-setBack.end, setBack.end)
}

func widenSnippet(source string, from, to int, code []text.CodeRange, tags []headlineTag) (int, int) {
	links := searchSnippetLink.FindAllStringIndex(source, -1)
	for {
		moved := false
		for from > 0 && !snippetSpace(source[from-1]) {
			from--
			moved = true
		}
		for to < len(source) && !snippetSpace(source[to]) {
			to++
			moved = true
		}
		widen := func(start, end int) {
			if start < from && from < end {
				from, moved = start, true
			}
			if start < to && to < end {
				to, moved = end, true
			}
		}
		for _, span := range code {
			if !span.Block {
				widen(span.Start, span.End)
			}
		}
		for _, link := range links {
			widen(link[0], link[1])
		}
		for _, tag := range tags {
			widen(tag.start, tag.end)
		}
		if !moved {
			return from, to
		}
	}
}

func snippetSpace(char byte) bool {
	switch char {
	case ' ', '\t', '\n', '\v', '\f', '\r':
		return true
	}
	return false
}

func codeBlockHolding(code []text.CodeRange, offset int) (text.CodeRange, bool) {
	for _, candidate := range code {
		if candidate.Start > offset {
			break
		}
		if candidate.Block && offset < candidate.End {
			return candidate, true
		}
	}
	return text.CodeRange{}, false
}

func snippetLineStart(source string, offset int) int {
	return strings.LastIndexAny(source[:offset], "\r\n") + 1
}

func snippetLineEnd(source string, offset int) int {
	if next := strings.IndexAny(source[offset:], "\r\n"); next >= 0 {
		return offset + next
	}
	return len(source)
}

func countWords(text string) int {
	words, inWord := 0, false
	for _, char := range text {
		if literalEnd(char) {
			inWord = false
			continue
		}
		if !inWord {
			words++
			inWord = true
		}
	}
	return words
}

func balanceCutMarkdown(fragment string) (string, []sourcePiece) {
	kept := appendPiece(nil, 0, len(fragment), 0)
	text := fragment
	for _, link := range [...]*regexp.Regexp{cutOpenLinkDestination, cutOpenLinkText, cutClosedLinkTail} {
		var mended [2]cutRemoval
		text, mended = mendCutLink(text, link)
		kept = takenOut(kept, mended[:])
	}

	spans := cutSpans(text)
	runs := cutDelimiterRuns(text, spans)
	remaining := make([]int, len(runs))
	for index := range runs {
		remaining[index] = runs[index].end - runs[index].start
	}
	openers := make([]int, 0, len(runs))
	for index := range runs {
		run := runs[index]
		if run.canClose {
			for o := len(openers) - 1; o >= 0 && remaining[index] > 0; o-- {
				opener := runs[openers[o]]
				if opener.char != run.char || remaining[openers[o]] == 0 {
					continue
				}
				take := 0
				if run.char == '~' {
					if remaining[openers[o]] == remaining[index] {
						take = remaining[index]
					}
				} else {
					take = min(remaining[openers[o]], remaining[index], 2)
				}
				if take == 0 {
					continue
				}
				remaining[openers[o]] -= take
				remaining[index] -= take
				if remaining[openers[o]] == 0 {
					openers = append(openers[:o], openers[o+1:]...)
				}
			}
		}
		if run.canOpen && remaining[index] > 0 {
			openers = append(openers, index)
		}
	}
	removals := cutLeftovers(runs, remaining)

	start, stop, code := lastBacktickRun(text, spans)
	if start >= 0 && !code && !proseFollows(text[stop:]) &&
		(start == 0 || text[start-1] != '`' || spansKept(text, spans, start, stop)) {
		at := len(removals)
		for at > 0 && removals[at-1].start > start {
			at--
		}
		removals = slices.Insert(removals, at, cutRemoval{start: start, stop: stop})
	}
	balanced, taken := withoutRemovals(text, outsideTags(text, removals))
	return balanced, takenOut(kept, taken)
}

func marksFewer(balanced, cut, start, stop string) bool {
	if balanced == cut {
		return false
	}
	for _, sentinel := range [...]string{start, stop} {
		if sentinel != "" && strings.Count(balanced, sentinel) < strings.Count(cut, sentinel) {
			return true
		}
	}
	return false
}

func takenOut(pieces []sourcePiece, removals []cutRemoval) []sourcePiece {
	if !slices.ContainsFunc(removals, func(removal cutRemoval) bool { return removal.start < removal.stop }) {
		return pieces
	}
	kept := make([]sourcePiece, 0, len(pieces)+len(removals))
	written, next := 0, 0
	for _, piece := range pieces {
		for from := piece.from; from < piece.to; {
			for next < len(removals) && removals[next].stop <= from {
				next++
			}
			to := piece.to
			if next < len(removals) && removals[next].start < to {
				to = max(removals[next].start, from)
			}
			kept = appendPiece(kept, written, written+to-from, piece.at+from-piece.from)
			written += to - from
			if to == piece.to {
				break
			}
			from = min(removals[next].stop, piece.to)
		}
	}
	return kept
}

func mendCutLink(text string, link *regexp.Regexp) (string, [2]cutRemoval) {
	var unmended [2]cutRemoval
	match := link.FindStringSubmatchIndex(text)
	if match == nil {
		return text, unmended
	}
	start, words, wordsEnd, end := match[0], match[2], match[3], match[1]
	if words == wordsEnd {
		if joinsBackticks(text, start, end) {
			return text, unmended
		}
	} else if joinsBackticks(text, start, words) || joinsBackticks(text, wordsEnd, end) {
		return text, unmended
	}
	syntax := [...]int{-1, -1, -1, -1}
	destination, destinationEnd := end, end
	if words > start {
		syntax[0] = start
	}
	if wordsEnd < end {
		syntax[1], syntax[2] = wordsEnd, wordsEnd+1
		destination = wordsEnd + 2
		if text[end-1] == ')' {
			syntax[3] = end - 1
			destinationEnd = end - 1
		}
	}
	for _, at := range syntax[:2] {
		if at >= 0 && escapedByBackslashes(text, at) {
			return text, unmended
		}
	}
	for _, tag := range headlineTags(text) {
		if (takesTag(tag, start, words) || takesTag(tag, wordsEnd, end)) &&
			(tag.start < destination || tag.end > destinationEnd) {
			return text, unmended
		}
	}
	for _, span := range cutSpans(text) {
		if span.end <= start || span.start >= end {
			continue
		}
		if span.start < start || span.end > end {
			return text, unmended
		}
		for _, at := range syntax {
			if span.start <= at && at < span.end {
				return text, unmended
			}
		}
	}
	return text[:start] + text[words:wordsEnd] + text[end:], [2]cutRemoval{{start, words}, {wordsEnd, end}}
}

type cutRemoval struct {
	start, stop int
}

func takesTag(tag headlineTag, start, stop int) bool {
	return start < stop && tag.start < stop && start < tag.end
}

func outsideTags(text string, removals []cutRemoval) []cutRemoval {
	if len(removals) == 0 {
		return removals
	}
	tags := headlineTags(text)
	kept := removals[:0]
	tag := 0
	for _, removal := range removals {
		for tag < len(tags) && tags[tag].end <= removal.start {
			tag++
		}
		if tag == len(tags) || !takesTag(tags[tag], removal.start, removal.stop) {
			kept = append(kept, removal)
		}
	}
	return kept
}

func cutLeftovers(runs []cutDelimiterRun, remaining []int) []cutRemoval {
	var leftovers []cutRemoval
	for index, run := range runs {
		if remaining[index] == 0 {
			continue
		}
		start, stop := run.end-remaining[index], run.end
		if run.canOpen && !run.canClose {
			start, stop = run.start, run.start+remaining[index]
		}
		leftovers = append(leftovers, cutRemoval{start: start, stop: stop})
	}
	return leftovers
}

func withoutRemovals(text string, removals []cutRemoval) (string, []cutRemoval) {
	var kept strings.Builder
	taken := removals[:0]
	written := 0
	for first := 0; first < len(removals); {
		last := first
		for last+1 < len(removals) && removals[last+1].start == removals[last].stop {
			last++
		}
		next := last + 1
		start, stop := removals[first].start, removals[last].stop
		for start < stop && joinsBackticks(text, start, stop) {
			stop = removals[last].start
			last--
		}
		first = next
		if start == stop {
			continue
		}
		if kept.Len() == 0 {
			kept.Grow(len(text))
		}
		kept.WriteString(text[written:start])
		written = stop
		taken = append(taken, cutRemoval{start: start, stop: stop})
	}
	if len(taken) == 0 {
		return text, nil
	}
	kept.WriteString(text[written:])
	return kept.String(), taken
}

func joinsBackticks(text string, start, stop int) bool {
	return start > 0 && stop < len(text) && text[start-1] == '`' && text[stop] == '`'
}

func spansKept(text string, spans []cutSpan, start, stop int) bool {
	kept := cutSpans(text[:start] + text[stop:])
	if len(kept) != len(spans) {
		return false
	}
	for index, span := range spans {
		if span.start >= stop {
			span.start -= stop - start
			span.end -= stop - start
		}
		if kept[index] != span {
			return false
		}
	}
	return true
}

type cutDelimiterRun struct {
	char       byte
	start, end int
	canOpen    bool
	canClose   bool
}

func cutDelimiterRuns(text string, spans []cutSpan) []cutDelimiterRun {
	var runs []cutDelimiterRun
	next := 0
	for index := 0; index < len(text); {
		if next < len(spans) && index == spans[next].start {
			index = spans[next].end
			next++
			continue
		}
		char := text[index]
		if char != '*' && char != '_' && char != '~' {
			index++
			continue
		}
		start, end := index, index
		for end < len(text) && text[end] == char {
			end++
		}
		index = end
		if escapedByBackslashes(text, start) {
			start++
		}
		if start == end {
			continue
		}
		if char == '~' && end-start > 2 {
			continue
		}
		before, after := classifyBefore(text, start), classifyAt(text, end)
		leftFlanking := after != fragmentSpace &&
			(after != fragmentPunctuation || before == fragmentSpace || before == fragmentPunctuation)
		rightFlanking := before != fragmentSpace &&
			(before != fragmentPunctuation || after == fragmentSpace || after == fragmentPunctuation)
		canOpen, canClose := leftFlanking, rightFlanking
		if char == '_' {
			canOpen = leftFlanking && (!rightFlanking || before == fragmentPunctuation)
			canClose = rightFlanking && (!leftFlanking || after == fragmentPunctuation)
		}
		if canOpen || canClose {
			runs = append(runs, cutDelimiterRun{char: char, start: start, end: end, canOpen: canOpen, canClose: canClose})
		}
	}
	return runs
}

type cutSpan struct {
	start, end int
	tag        bool
}

func cutSpans(text string) []cutSpan {
	ticks := cutBacktickRuns(text)
	tags := newHeadlineTagReader(text)
	var spans []cutSpan
	tick := 0
	for at := 0; ; {
		next := strings.IndexAny(text[at:], "`<")
		if next < 0 {
			return spans
		}
		at += next
		if text[at] == '<' {
			end := tags.tagEnd(at)
			if end < 0 {
				at++
				continue
			}
			spans = append(spans, cutSpan{start: at, end: end, tag: true})
			at = end
			continue
		}
		for ticks[tick].start < at {
			tick++
		}
		run := ticks[tick]
		if run.closer < 0 {
			at = run.stop
			continue
		}
		at = ticks[run.closer].stop
		spans = append(spans, cutSpan{start: run.open, end: at})
	}
}

type cutBacktickRun struct {
	start, open, stop, closer int
}

func cutBacktickRuns(text string) []cutBacktickRun {
	var runs []cutBacktickRun
	for at := 0; ; {
		next := strings.IndexByte(text[at:], '`')
		if next < 0 {
			break
		}
		start := at + next
		at = start + 1
		for at < len(text) && text[at] == '`' {
			at++
		}
		open := start
		if escapedByBackslashes(text, start) {
			open++
		}
		runs = append(runs, cutBacktickRun{start: start, open: open, stop: at, closer: -1})
	}
	if len(runs) == 0 {
		return nil
	}
	later := make(map[int]int)
	for index := len(runs) - 1; index >= 0; index-- {
		run := &runs[index]
		if closer, ok := later[run.stop-run.open]; ok {
			run.closer = closer
		}
		later[run.stop-run.start] = index
	}
	return runs
}

func indexFrom(text, needle string, from int) int {
	if from >= len(text) {
		return -1
	}
	at := strings.Index(text[from:], needle)
	if at < 0 {
		return -1
	}
	return from + at
}

func lastBacktickRun(text string, spans []cutSpan) (start, stop int, code bool) {
	held := len(spans) - 1
	stop = len(text)
	for {
		stop = strings.LastIndexByte(text[:stop], '`') + 1
		if stop == 0 {
			return -1, 0, false
		}
		for held >= 0 && spans[held].start >= stop {
			held--
		}
		if held < 0 || spans[held].end < stop {
			break
		}
		if !spans[held].tag {
			code = true
			break
		}
		stop = spans[held].start
	}
	start = stop - 1
	for start > 0 && text[start-1] == '`' {
		start--
	}
	if !code && escapedByBackslashes(text, start) {
		start++
	}
	if start == stop {
		return -1, 0, false
	}
	return start, stop, code
}

func proseFollows(text string) bool {
	for index, char := range text {
		if !literalEnd(char) {
			continue
		}
		rest := text[index+utf8.RuneLen(char):]
		word := 0
		for word < len(rest) {
			next, size := utf8.DecodeRuneInString(rest[word:])
			if literalEnd(next) {
				break
			}
			word += size
		}
		if word == 0 || word >= len(rest) {
			continue
		}
		_, size := utf8.DecodeRuneInString(rest[word:])
		if tail := rest[word+size:]; tail != "" {
			if next, _ := utf8.DecodeRuneInString(tail); !literalEnd(next) {
				return true
			}
		}
	}
	return false
}

type fragmentGroup int

const (
	fragmentWord fragmentGroup = iota
	fragmentSpace
	fragmentPunctuation
)

func classifyBefore(text string, index int) fragmentGroup {
	if index <= 0 {
		return fragmentSpace
	}
	char, _ := utf8.DecodeLastRuneInString(text[:index])
	return classifyFragmentCharacter(char)
}

func classifyAt(text string, index int) fragmentGroup {
	if index >= len(text) {
		return fragmentSpace
	}
	char, _ := utf8.DecodeRuneInString(text[index:])
	return classifyFragmentCharacter(char)
}

func classifyFragmentCharacter(char rune) fragmentGroup {
	switch {
	case literalEnd(char):
		return fragmentSpace
	case directivePunctuation(char):
		return fragmentPunctuation
	default:
		return fragmentWord
	}
}

func CodeSpans(text string) [][2]int {
	var spans [][2]int
	for index := 0; index < len(text); {
		if text[index] != '`' || escapedByBackslashes(text, index) {
			index++
			continue
		}
		runEnd := index
		for runEnd < len(text) && text[runEnd] == '`' {
			runEnd++
		}
		fence := text[index:runEnd]
		closer := indexFrom(text, fence, runEnd)
		for closer >= 0 && closer+len(fence) < len(text) && text[closer+len(fence)] == '`' {
			past := closer
			for past < len(text) && text[past] == '`' {
				past++
			}
			closer = indexFrom(text, fence, past)
		}
		if closer < 0 {
			index = runEnd
			continue
		}
		spans = append(spans, [2]int{index, closer + len(fence)})
		index = closer + len(fence)
	}
	return spans
}

func WithoutBacktickEscapes(text string) string {
	if !strings.Contains(text, "\\`") {
		return text
	}
	var unescaped strings.Builder
	unescaped.Grow(len(text))
	for index := range len(text) {
		if text[index] == '\\' && index+1 < len(text) && text[index+1] == '`' && escapedByBackslashes(text, index+1) {
			continue
		}
		unescaped.WriteByte(text[index])
	}
	return unescaped.String()
}
