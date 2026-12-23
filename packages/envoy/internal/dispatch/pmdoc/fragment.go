package pmdoc

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const notSpaceOrParen = `[^()\s\v\p{Zs}\x{2028}\x{2029}\x{feff}]`

var (
	cutOpenLinkDestination = regexp.MustCompile(`\[([^\[\]]*)\]\(` + notSpaceOrParen + `*$`)
	cutOpenLinkText        = regexp.MustCompile(`\[([^\[\]]*)$`)
	cutClosedLinkTail      = regexp.MustCompile(`^([^\[\]]*)\]\(` + notSpaceOrParen + `*\)`)
)

// SearchSnippetWords is how many words ts_headline's window holds (headlineOptions in
// internal/dispatch/api/search.go: MaxWords=24). A source of no more words than that is one the
// window held whole, so its snippet is the whole source; and a headline SearchSnippet cannot find
// in its source is read as a cut only when it is that wide.
const SearchSnippetWords = 24

var searchSnippetLink = regexp.MustCompile(`\[[^\[\]\n]*\]\(` + notSpaceOrParen + `*\)`)

// SearchCut is a search snippet and the byte provenance of its unchanged marked Markdown.
// Pieces are transient: they map back to the SQL window, never to a display-tree cache.
// A headline read alone has no source provenance.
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

// SearchSnippet is the Markdown to read for a search hit: headline, the text ts_headline answered
// with the start and stop sentinels around what the query matched, set back into source, the
// text ts_headline read, and widened to the constructs of source it cut into. start and stop are
// each one character of the private-use area U+E000 to U+F8FF, and source holds neither: the
// search passes the row's pair where it is free (searchSentinelLateralSQL in
// internal/dispatch/api/search.go), and no source where it is not (scanSearchRows there), so no
// character of source is read as a match. The sentinels stay in the answer for the display read
// and the HTML snippet to mark. mode is the mode the hit's snippet is read for display in
// (DisplaySnippetJSON), the mode of the text it was cut from (texttrees.ModeOfKind), and so the
// mode SearchSnippet reads where an answer and its source draw code in: the check reads the tree
// the reader is shown.
//
// The source is read because the headline alone does not say what its words are. ts_headline
// chooses a window of words and drops the punctuation it does not count as words, so the cut
// lands inside a construct, and the cut text reads as something the stored text never wrote
// (measured on PostgreSQL 18 with headlineOptions). "Run `CORE-1` locally", searched
// for CORE-1, comes back as "CORE-1` locally": the opening backtick is lost, so code reads as
// prose and the key as a reference. "See [the gyroscope](dispatch://CORE-1) now", searched for
// CORE-1 too, comes back as "gyroscope](dispatch://CORE-1", a link's broken tail. "Ask
// dispatch://person/alice first", searched for first, comes back as "person/alice first", an
// address without its scheme. And "The release is blocked on CORE-99 until it lands" comes back
// without its first word, so a headline is rarely the whole body even when the body is short.
//
// So the headline is found in the source, and the range [from, to) it stands at is widened until
// nothing moves: to whitespace-delimited token edges, and over every code span, every inline link
// and every tag the text-search parser reads (headlineTags) it starts or ends strictly inside.
// ts_headline writes a tag as a space and starts and ends its window at a word, so
// `<a href="https://x.example/a">zqai</a>` with short words before it, searched for zqai, comes
// back from zqai on, and the token zqai stands in starts inside the tag: the cut takes the tag
// whole and shows it as written, never from its `href=` on. A source of no more than
// SearchSnippetWords words is the whole source, since ts_headline's window held it all and what
// it left out is the edge words it trims. A headline that starts inside what text.CodeRanges reads
// as a fenced or indented code block is answered as the whole lines it stands on
// (snippetLineStart, snippetLineEnd). Where they start below the block's first line and the
// source's display read opens a fenced block on that line (displayPlaces.opensFenceOn), the line
// is put in front of them, so they read as that block's code where they need none of the
// containers the cut leaves out; an indented block's first line is code of its own, whatever it
// holds, and is never put in front. The balancer never runs there, since it would take characters
// out of code. Any other cut is balanced (balanceCutMarkdown).
//
// The cut widened as above never starts or ends inside a tag. The whole lines of a code block are
// not widened, and neither is the run of top-level blocks an answer falls back to (below), so
// either can start or end inside a tag the text-search parser reads: in an indented block,
// `    x <a\n    href="y"> zqai`, searched for zqai, is answered as its second line, which starts
// inside the tag `<a\n    href="y">`. Neither takes a byte out, so the part of a tag either holds
// stands as the source writes it.
//
// Balancing never takes a match out. Where the balanced cut holds fewer start sentinels or fewer
// stop sentinels than the cut (marksFewer), the answer is the cut as it stands, decided with no
// read. The text-search parser reads a word after a `#` or a backtick as a word of its own, so
// ts_headline can mark a word inside a link's destination and end its headline there: "see
// [docs](a.md#zqai", searched for zqai, comes back with zqai marked at its end, and the mend of
// that cut link to its words would drop the destination, and the match with it
// (TestASearchSnippetKeepsAMatchACutLinksDestinationHolds). The sentinels are counted, not read.
//
// An answer whose first byte is a byte of the source past its first, as a cut from a later
// paragraph, a code block's lines or a run of blocks (below) can be, is a piece of the source, and
// is spelled as one before it is read (PieceMarkdown): where it starts with U+FEFF, with one line
// feed in front of it, after the balancer. A reader of a whole text, the display read among them,
// drops a U+FEFF at the text's first byte as a byte order mark, so a later paragraph that opens
// with the character and then `# words`, answered as it stands, would lose that character and read
// as a heading, where the source reads a paragraph whose text starts with it. The line feed is no
// byte of the source and maps to none. Neither an answer that starts at the source's first byte,
// as the whole source does, nor a headline found nowhere in its source is spelled so: a U+FEFF at
// the source's first byte is its own byte order mark, and the headline's place in its text is
// unknown.
//
// An answer draws code only where its source draws code, byte for byte. The answer is read as a
// reader is shown it, its sentinels in, by the display read's own driver in mode, the mode the
// hit's snippet is read in, which says where it draws code (readDisplayPlaces): the bytes the
// text of a code span or a code block is written from, and no byte the read leaves out
// of that text, as the backslash of a table cell's `\|` or the indentation a list item's lines
// open with; and apart from them, each fenced block's opening line, which draws a code block but
// none of whose text, its info string among it, the read draws as code. Each byte it draws as code
// is mapped to the byte of the source it is (sourcePiece): the balancer reports the bytes it
// keeps, the fence line put in front of a code block's lines is that block's opening line, and a
// sentinel is no byte of the source and maps to none. The source is read as the whole hit would
// be shown, with the headline and its sentinels set back in it, and what that read draws is mapped
// to the source's own bytes the same way, so that a construct a sentinel breaks, as one before a
// URL's scheme keeps it from being a link, reads alike in the answer and the source: every answer
// that marks the match reads it so, and no fallback could draw it otherwise. Where a byte of code
// text the answer draws maps to one the source's read draws no code text at, or a byte the answer
// leaves out of the middle of a code text maps to one that read draws as code (skipsCode), as a
// table cell's `\|` does where the source holds the table in a fenced block, or a fence line it
// opens maps to one where that read draws neither code text nor a fence line
// (displayPlaces.drawsOutside), or the bytes of one code range map to the source with bytes
// between them taken out, or two bytes of one code text on either side of bytes the answer's read
// leaves out of it map to the source with bytes between them that the source's read does not
// leave out of a code text, so that the answer joins what the source draws apart
// (drawsCodeOutside), or the balancer took out a byte the source's read draws as code (takenFrom),
// so that a code text of the answer is shorter than the source's, the answer is the run of the
// source's top-level blocks that holds the cut, from the start of the block holding its first byte
// to the end of the block holding its last, with the headline set back in it and nothing taken out
// (displayPlaces.run). The run is read once to confirm that it draws code only where the source
// does, and where it does not, the answer is the whole source.
//
// An answer's tree marks as many of the headline's matches as the whole hit's tree marks. The
// display read that says where a text draws code counts the matches of the tree a reader is shown
// too, after the mode's steps, with the walk that marks them for DisplaySnippetJSON
// (highlightSnippet): the start sentinels it cuts a text node or an html node's value at. Where
// the answer's tree marks fewer than the whole hit's, the answer falls back as for drawn code: the
// run, which must draw code only where the source does and mark as many matches as the whole hit,
// else the whole source. A cut can lose a mark so because it reads alone what the source reads in
// its line: in a body the line `To <!--zqai <b>bold</b>`, searched for zqai, comes back from zqai
// on, and the cut, widened to `<!--zqai`, opens a block of HTML of which a body shows nothing,
// where the source's line is a paragraph whose `<!--` closes nothing and is text. The tree marks
// no attribute, so a match inside one, such as a fenced block's info string, a link's address or
// an image's alt text, is one the whole hit's tree marks none of, and so, in a body, is a match
// inside an HTML comment, since a body draws no comment: such a match asks nothing of the answer.
//
// A numeric character reference that names a private-use character can make the snippet the
// whole source.
//
// The cut can draw code where the source draws none because it reads alone what the source reads
// in its line or its block: a code span after a comment that starts the line is the text of a
// block of HTML in the source and code in the cut; three backticks in the middle of a line are
// text there and open a fenced code block where the cut starts with them; a backtick inside a
// comment is none to the display read, which pairs the two after it otherwise than the cut does;
// a comment that starts a line runs its block of HTML over blank lines to the line that holds its
// `-->`, so a paragraph under it is that block's text in the source and a paragraph of its own in
// the cut; and a fence line inside a block of HTML opens a code block to text.CodeRanges and none
// to the display read (TestASearchSnippetDrawsNoCodeBlockAFenceInsideHTMLDoesNotOpen). A removal
// the balancer makes can too: "```a`" without its last backtick opens a fenced code block, and a
// removal inside what the display read draws as code, a line of a fenced block the cut ends in or
// a code span it pairs otherwise than cutSpans does, takes a byte out of that code.
//
// A hit is read three times at most, each read one display parse of a text no longer than the
// source with the headline set back: the source so, before the answer where a cut inside a code
// block starts below the block's first line, and else where the answer draws some code or its tree
// marks fewer matches than the headline holds start sentinels; the answer; and the run, where the
// answer draws code where the source draws none or marks fewer matches than the source. A source
// of no more than SearchSnippetWords words, a cut widened to the whole source and the whole source
// answered for a run that fails are read for nothing. A headline found nowhere in its source is
// read alone, whole when it is shorter than the window, and balanced when it is the window wide,
// with the same rule and the headline as its own source: where the balanced headline marks fewer
// matches, or draws code where the headline draws none, or its tree marks fewer matches than the
// headline's, the answer is the headline as it stands, so it is read twice at most.
//
// The headline is found by the text ts_headline writes for the source: the source's own, but for
// each tag its parser reads, which it writes as one space (placeTaggedHeadline), so
// "zqai <img src=x> kept", which comes back as "zqai   kept" for zqai, is set back with its tag.
// No headline holds a byte of a tag, so where the first place the source holds the headline's text
// takes a byte of one, as it does where a comment holds a copy of the words after it, that is no
// place ts_headline read it at, and the headline is found in the text ts_headline writes then too.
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

// CodeSpans is the code spans of text as CommonMark pairs backtick runs into them: a run opens a
// span that the next run of the same length closes, and a run that no such run follows is text.
// Each span is the offset of its opening run and the offset past its closing run, in text order.
// A backtick a backslash escapes (escapedByBackslashes) opens no span, and the rest of its run is
// a run of its own; inside a span a backslash escapes nothing, so a closing run is never escaped.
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

// WithoutBacktickEscapes is text that lies outside every code span of a line (CodeSpans), with
// the backslash that escapes a backtick (escapedByBackslashes) taken off: it says that backtick is
// text and opens no span, and is no text itself. Every other backslash is text. text starts at its
// line's start or just past a span's closing backtick, so the backslashes before each of its
// backticks are all in it.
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
