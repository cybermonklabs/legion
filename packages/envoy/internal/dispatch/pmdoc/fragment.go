package pmdoc

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// notSpaceOrParen is the browser's `[^()\s]`, the characters a link destination the cut left
// open may hold: Go's own `\s` is the five ASCII blanks alone, so the Unicode separators
// JavaScript's `\s` holds stand beside it.
const notSpaceOrParen = `[^()\s\v\p{Zs}\x{2028}\x{2029}\x{feff}]`

// The three shapes a cut leaves a link in, each the browser's own pattern: a link whose
// destination the cut left open, a link whose text it left open, and a link whose opening the cut
// at the fragment's start took. Each keeps the link's words and drops its syntax.
var (
	cutOpenLinkDestination = regexp.MustCompile(`\[([^\[\]]*)\]\(` + notSpaceOrParen + `*$`)
	cutOpenLinkText        = regexp.MustCompile(`\[([^\[\]]*)$`)
	cutClosedLinkTail      = regexp.MustCompile(`^([^\[\]]*)\]\(` + notSpaceOrParen + `*\)`)
)

// A fragment cut out of a Markdown body: one the server cut before anybody read it, which today
// is a search hit's ts_headline snippet (the 24 words around the match), widened back to the
// source's own constructs (SearchSnippet). A cut can still land inside a mark, and the half it
// leaves renders as its characters. The balancer below drops the delimiters that CommonMark would
// have paired had the cut not happened, save where a removal would take a byte of a tag that is no
// cut link's destination or join two runs of backticks (BalanceCutMarkdown), and nothing else: a
// run the parser would read as literal text anyway (`Use ** for bold`, `2 * 3`, `snake_case`) is
// the author's and stays, and nothing inside a code span or a tag (cutSpans) is ever a delimiter
// or a link's syntax. Where the balanced text's display read would draw as code a text the cut's
// own does not, the cut comes back as it stands, and a search snippet that would still draw as
// code a text its source does not is the cut's block of the source, or the whole source
// (SearchSnippet).
//
// This began as the port of the browser's own balancer, which the palette ran on a snippet
// before the server read one. That reading is gone from the browser with the rest of its
// markdown parsing (the server sends the snippet's tree now), so this is the one balancer left
// and the shapes it must hold are the ones fragment_test.go pins. The browser's markdownHead
// was never ported, since nothing on the server cuts a body's head.

// SearchSnippetWords is how many words ts_headline's window holds (headlineOptions in
// internal/dispatch/api/search.go: MaxWords=24). A source of no more words than that is one the
// window held whole, so its snippet is the whole source; and a headline SearchSnippet cannot find
// in its source is read as a cut only when it is that wide.
const SearchSnippetWords = 24

// searchSnippetLink is an inline link `[text](dest)` written on one line, its text holding no
// bracket: the link BalanceCutMarkdown's three patterns mend when a cut lands inside one, so a
// snippet widened past every such link leaves the balancer no link of that shape to mend.
var searchSnippetLink = regexp.MustCompile(`\[[^\[\]\n]*\]\(` + notSpaceOrParen + `*\)`)

// SearchSnippet is the Markdown to read for a search hit: headline, the text ts_headline answered
// with the start and stop sentinels around what the query matched, set back into source, the
// text ts_headline read, and widened to the constructs of source it cut into. The sentinels stay
// in the answer for the display read and the HTML snippet to mark.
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
// nothing moves: to whitespace-delimited token edges, and over every code span and every inline
// link it starts or ends strictly inside. A source of no more than SearchSnippetWords words is the
// whole source, since ts_headline's window held it all and what it left out is the edge words it
// trims. A headline that starts inside what text.CodeRanges reads as a fenced or indented code
// block is answered as the whole lines it stands on, with the fence's opening line in front of
// them when the cut left that line out, so it reads as the code it is; the balancer never runs
// there, since it would take characters out of code. Those lines draw as code no text that the
// source does not, as every answer must, but a text they draw passes where a text the source
// draws as code holds it, since they are a part of the source's code block. They can fail
// because text.CodeRanges reads no block of HTML: a fence line inside one opens a code block to
// it and none to the display read, so "<details>\n```\nx" draws no code, while the lines under
// the fence, with the fence in front of them, draw a code block
// (TestASearchSnippetDrawsNoCodeBlockAFenceInsideHTMLDoesNotOpen). Where they fail, the headline
// is read as it is anywhere else: the result is balanced when it is a cut of the source, and
// answered as it is when it is the whole of it, which draws only what the source draws and is
// read for nothing.
//
// Balancing never takes a match out. Where the balanced cut holds fewer start sentinels or fewer
// stop sentinels than the cut (marksFewer), the answer is the cut as it stands, which is then
// checked as every other answer is, below. The text-search parser reads a word after a `#` or a
// backtick as a word of its own, so ts_headline can mark a word inside a link's destination and
// end its headline there: "see [docs](a.md#zqai", searched for zqai, comes back with zqai marked
// at its end, and the mend of that cut link to its words would drop the destination, and the
// match with it (TestASearchSnippetKeepsAMatchACutLinksDestinationHolds). A headline read alone
// keeps its matches the same way. The sentinels are counted, not read.
//
// A cut draws as code no text that its source does not. Each text is read as a reader is shown
// it (ReadForDisplay with DisplayLatest), without the sentinels, which are in the cut and not in
// the source. Where the balanced cut draws as code - a text an inline code mark marks, or a code
// block's text - a text that the cut's own read does not draw as code, the answer is the cut as
// it stands, as BalanceCutMarkdown answers it. Where the answer, the balanced cut or the cut as
// it stands, draws as code a text that the whole source does not, the answer is whole lines of
// the source, with the headline set back in them and nothing taken out: the smallest run of
// lines around the cut that draws no such text (snippetLines). That is the cut's block, the
// lines around the cut from one blank line to the next, where the block draws none; a longer run
// where the block, read alone, draws one too; and the whole source only where no shorter run
// that snippetLines tries draws none.
//
// The cut can draw code the source does not because it reads alone what the source reads in its
// line: a code span after a comment that starts the line is the text of a block of HTML in the
// source and code in the cut; three backticks in the middle of a line are text there and open a
// fenced code block where the cut starts with them; and a backtick inside a comment is none to
// the display read, which pairs the two after it otherwise than the cut does. The block can
// because a block of HTML holds blank lines: a comment that starts a line runs to the line that
// holds its `-->`, and a paragraph between the two is the comment's text in the source and a
// paragraph of its own when it is read alone, so the run starts at the line that opens the
// comment (TestASearchSnippetThatWouldDrawNewCodeIsWholeLinesOfItsSource).
//
// The rule costs one read of the answer for every cut, and one of the code block's lines where
// the headline starts in one; one of the source, which is the text ts_headline read, where an
// answer draws some code, made once for both; and one of each run tried where the answer draws
// code that the source does not, which are at most twice as many as the source's lines.
//
// The headline is found by the text ts_headline writes for the source: the source's own, but for
// each tag its parser reads, which it writes as one space (placeTaggedHeadline), so
// "zqai <img src=x> kept", which comes back as "zqai   kept" for zqai, is set back with its tag.
// No headline holds a byte of a tag, so where the first place the source holds the headline's text
// takes a byte of one, as it does where a comment holds a copy of the words after it, that is no
// place ts_headline read it at, and the headline is found in the text ts_headline writes then too.
func SearchSnippet(headline, source, start, stop string) string {
	unmarked := strings.NewReplacer(start, "", stop, "")
	plain := unmarked.Replace(headline)
	at := -1
	if plain != "" {
		at = strings.Index(source, plain)
	}
	end := at + len(plain)
	if at >= 0 && strings.IndexByte(source[:end], '<') >= 0 &&
		slices.ContainsFunc(headlineTags(source), func(tag headlineTag) bool { return takesTag(tag, at, end) }) {
		at = -1
	}
	if at < 0 {
		if placed, from, to, ok := placeTaggedHeadline(headline, plain, source, start, stop); ok {
			headline, at, end = placed, from, to
		}
	}
	if at < 0 {
		// A fallback for a source ts_headline did not read verbatim: with nothing to set the
		// headline back into, it is read alone, whole when it is shorter than the window and
		// balanced as a cut when it is the window wide, but where the balanced headline marks
		// fewer matches.
		if countWords(headline) < SearchSnippetWords {
			return headline
		}
		balanced := balanceCut(headline)
		if marksFewer(balanced, headline, start, stop) {
			return headline
		}
		return balancedOrCut(headline, balanced)
	}
	if countWords(source) <= SearchSnippetWords {
		return source[:at] + headline + source[end:]
	}
	code := text.CodeRanges(source)
	// Each text is read once at most: the code block's lines, where the headline starts in one;
	// the balanced cut; the cut, where the balanced cut is another text and draws some code; the
	// source, where an answer draws some code, read once for both answers (heldRead); and the
	// runs of lines snippetLines tries, where the answer draws code the source does not.
	var held []string
	heldRead := false
	if block, ok := codeBlockHolding(code, at); ok {
		from := strings.LastIndexByte(source[:at], '\n') + 1
		fence := ""
		if opener := source[block.Start:snippetLineEnd(source, block.Start)]; from > block.Start && opensFence(opener) {
			fence = opener + "\n"
		}
		lines := fence + source[from:at] + headline + source[end:snippetLineEnd(source, end)]
		drawn := displayCodeTexts(unmarked.Replace(lines))
		if len(drawn) == 0 {
			return lines
		}
		held, heldRead = displayCodeTexts(source), true
		if !drawsCodeOutside(drawn, held) {
			return lines
		}
	}
	from, to := widenSnippet(source, at, end, code)
	snippet := source[from:at] + headline + source[end:to]
	if from == 0 && to == len(source) {
		return snippet
	}
	answer := balanceCut(snippet)
	if marksFewer(answer, snippet, start, stop) {
		answer = snippet
	}
	drawn := displayCodeTexts(unmarked.Replace(answer))
	if answer != snippet && len(drawn) > 0 {
		if cut := displayCodeTexts(unmarked.Replace(snippet)); drawsNewCode(drawn, cut) {
			answer, drawn = snippet, cut
		}
	}
	if len(drawn) == 0 {
		return answer
	}
	if !heldRead {
		held = displayCodeTexts(source)
	}
	if !drawsNewCode(drawn, held) {
		return answer
	}
	linesFrom, linesTo := snippetLines(source, from, to, code, held)
	return source[linesFrom:at] + headline + source[end:linesTo]
}

// widenSnippet widens [from, to) within source until nothing moves: to the edges of the
// whitespace-delimited tokens it cuts, and over every code span (a range of code that is no
// block) and every inline link (searchSnippetLink) that holds from or to strictly inside it. A
// span or a link may hold whitespace of its own, and the token past its edge may start another,
// so the steps repeat until one pass moves neither edge.
func widenSnippet(source string, from, to int, code []text.CodeRange) (int, int) {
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
		if !moved {
			return from, to
		}
	}
}

// snippetSpace reports whether a byte of the source separates two tokens. Every byte of a
// multi-byte character is above ASCII, so the token edges widenSnippet moves to never split one.
func snippetSpace(char byte) bool {
	switch char {
	case ' ', '\t', '\n', '\v', '\f', '\r':
		return true
	}
	return false
}

// snippetLines is the lines of source that answer for the cut [from, to) where the cut draws as
// code a text that held, every text the whole source draws as code (displayCodeTexts), does not
// hold: the smallest run of whole lines around the cut whose own read draws no such text, of the
// runs it tries. It tries them in this order and answers the first that passes:
//
//   - the cut's block (snippetBlock);
//   - the block grown upward, one line at a time, to the source's first line;
//   - the run from the source's first line to the block's end grown downward, one line at a
//     time, to the source's last line, where it is the whole source, which passes with no read;
//   - the first of those that passes, with its start moved down again: to the block's first
//     line, and then up from there, one line at a time.
//
// So the answer is the smallest run that passes of those that end where the block ends, and
// where none of them passes, of those that end where the shortest passing run from the source's
// first line ends. The whole source is the answer only where no run of either kind passes.
//
// The order is upward first because what makes a block read otherwise alone than in its source
// stands above it in every shape a differential of 40,000 generated sources found (INFRA-6924):
// a block of HTML that a comment opened lines before and that holds blank lines. The run that
// passes then starts at the line that opens the comment, and no shorter run of whole lines
// around the block passes. The last two steps are for a block whose read hangs on lines below
// it too, as the lines of a fenced code block do that text.CodeRanges does not read as one. A
// run starts and ends with a line that is not blank, so no run is tried for a blank line; one is
// tried for a line inside what text.CodeRanges reads as a code block, since the display read may
// read those lines otherwise. The runs tried are at most twice as many as the source's lines,
// and each is read once.
func snippetLines(source string, from, to int, code []text.CodeRange, held []string) (int, int) {
	from, to = snippetBlock(source, from, to, code)
	passes := func(from, to int) bool {
		return from == 0 && to == len(source) || !drawsNewCode(displayCodeTexts(source[from:to]), held)
	}
	if passes(from, to) {
		return from, to
	}
	top := from
	for above := snippetLineAbove(source, top); above < top; above = snippetLineAbove(source, top) {
		if top = above; passes(top, to) {
			return top, to
		}
	}
	bottom, passed := to, false
	for below := snippetLineBelow(source, bottom); below > bottom && !passed; below = snippetLineBelow(source, bottom) {
		bottom = below
		passed = passes(top, bottom)
	}
	if !passed {
		return 0, len(source)
	}
	for start := from; start > top; start = snippetLineAbove(source, start) {
		if passes(start, bottom) {
			return start, bottom
		}
	}
	return top, bottom
}

// snippetLineAbove is where the nearest line above the line that starts at start, of those that
// are not blank, starts. It is start where only blank lines stand above it.
func snippetLineAbove(source string, start int) int {
	for at := start; at > 0; {
		end := at - 1
		at = strings.LastIndexByte(source[:end], '\n') + 1
		if !snippetBlank(source[at:end]) {
			return at
		}
	}
	return start
}

// snippetLineBelow is where the nearest line below the line that ends at end, of those that are
// not blank, ends. It is end where only blank lines stand below it.
func snippetLineBelow(source string, end int) int {
	for at := end; at < len(source); {
		start := at + 1
		at = snippetLineEnd(source, start)
		if !snippetBlank(source[start:at]) {
			return at
		}
	}
	return end
}

// snippetBlock is the block of source that holds [from, to): the lines around it from the nearest
// blank line before it to the nearest after it, or to an end of source where no blank line stands
// on that side, and every code block of code it holds a part of, so that it splits none. A fenced
// code block holds blank lines of its own and may stand right under a paragraph, so the lines
// past a code block's edge are read on to the next blank line too, until nothing moves.
func snippetBlock(source string, from, to int, code []text.CodeRange) (int, int) {
	for {
		start, end := from, to
		from = strings.LastIndexByte(source[:from], '\n') + 1
		for from > 0 {
			previous := strings.LastIndexByte(source[:from-1], '\n') + 1
			if snippetBlank(source[previous : from-1]) {
				break
			}
			from = previous
		}
		// The range's last line is the one that holds its last byte.
		lineEnd := snippetLineEnd(source, to-1)
		for lineEnd < len(source) {
			next := snippetLineEnd(source, lineEnd+1)
			if snippetBlank(source[lineEnd+1 : next]) {
				break
			}
			lineEnd = next
		}
		to = max(to, lineEnd)
		for _, block := range code {
			if block.Start >= to {
				break
			}
			if !block.Block || block.End <= from {
				continue
			}
			if last := snippetCodeEnd(source, block); last > from {
				from, to = min(from, block.Start), max(to, last)
			}
		}
		if from == start && to == end {
			return from, to
		}
	}
}

// snippetBlank reports whether line, a line of a source without its line feed, is blank: it holds
// only spaces and tabs, and the carriage return of a line that ends in CR LF, which the display
// read reads as a line feed alone (LineFeeds).
func snippetBlank(line string) bool {
	return strings.Trim(line, " \t\r") == ""
}

// snippetCodeEnd is where the last line of the code block block that is not blank ends in
// source. The block's range runs on past that line's line feed, and past the blank lines under a
// fence that nothing closes, which are no lines of a block or a run of the source.
func snippetCodeEnd(source string, block text.CodeRange) int {
	return snippetLineEnd(source, len(strings.TrimRight(source[:block.End], " \t\r\n")))
}

// codeBlockHolding is the fenced or indented code block of code that holds the byte at offset.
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

// snippetLineEnd is where the line holding offset ends, before its line feed, or the end of
// source.
func snippetLineEnd(source string, offset int) int {
	if next := strings.IndexByte(source[offset:], '\n'); next >= 0 {
		return offset + next
	}
	return len(source)
}

// opensFence reports whether line, a code block's first line, opens a fenced block: past its
// indentation and its containers' markers - a block quote's `>`, a list item's bullet or number -
// it starts with three or more backticks or tildes. An indented block's first line is code
// itself and starts with neither.
func opensFence(line string) bool {
	for {
		line = strings.TrimLeft(line, " \t")
		marker := containerMarkerWidth(line)
		if marker == 0 {
			break
		}
		line = line[marker:]
	}
	return strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~")
}

// containerMarkerWidth is the width of the container marker line starts with - a block quote's
// `>`, or a list item's `-`, `+`, `*`, or one to nine digits and a `.` or `)`, followed by a
// space or a tab - or 0 when it starts with none.
func containerMarkerWidth(line string) int {
	if strings.HasPrefix(line, ">") {
		return 1
	}
	width := 0
	switch {
	case line != "" && strings.IndexByte("-+*", line[0]) >= 0:
		width = 1
	default:
		for width < len(line) && width < 9 && line[width] >= '0' && line[width] <= '9' {
			width++
		}
		if width == 0 || width == len(line) || (line[width] != '.' && line[width] != ')') {
			return 0
		}
		width++
	}
	if width < len(line) && (line[width] == ' ' || line[width] == '\t') {
		return width
	}
	return 0
}

// countWords is how many whitespace-separated words text holds, which is what the browser's
// `snippet.split(/\s+/u).filter(word => word !== "")` counts.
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

// BalanceCutMarkdown is fragment with every delimiter the cut left unmatched removed. Runs are
// paired as the parser would pair them (a closer with the nearest earlier opener of the same
// character, the run lengths consumed in order); whatever run, or part of a run, is left over on
// either side could only have been matched across the cut, so it goes. A link cut inside its text
// or URL at either edge keeps its words (mendCutLink), and a run of backticks that opens a code
// span the cut took the closer of goes. The code spans and the tags of the text (cutSpans) are
// spans the balancer does not read: no run it drops and no backtick it removes stands inside one,
// no link it mends starts, ends or has its syntax inside one, and each span comes back byte for
// byte but one that a mended link holds whole in its destination.
//
// The balancer only takes bytes out, and each removal it makes - a leftover, a link's syntax and
// destination, a run of backticks - keeps two rules. It takes no byte of a tag the text-search
// parser reads in the text (headlineTags), whatever code span the tag starts in, but for a tag a
// mended link's destination holds whole, which is that destination: the pairing reads a code span
// first (cutSpans), so a tag whose `<` stands inside one is no span to it, but ts_headline wrote
// that tag as a space all the same and SearchSnippet set it back as the source has it. And it is
// made only where the byte kept before it and the byte kept after it are not both backticks. Two
// runs of backticks set side by side are one run, which closes neither code span they stood
// between and pairs as neither did, so no removal joins two. Removals that stand side by side are
// one removal to that rule.
//
// Where the balanced text is not fragment, it is read as a reader is shown it (ReadForDisplay with
// DisplayLatest), and where it draws as code - a text an inline code mark marks, or a code block's
// text - a text that fragment's own read does not draw as code, fragment comes back as it stands;
// fragment is read only where the balanced text draws some code. A removal can draw code through
// what the display read reads and the balancer does not: "```a`" without its last backtick opens
// a fenced code block; a literal URL can hold the backticks after it, and the mend of a link's
// tail takes the URL out (TestABalancedCutThatWouldDrawNewCodeComesBackAsItWasCut).
//
// BalanceCutMarkdown knows no sentinels, and a removal can take a match out with them: the mend
// of a link whose destination the cut left open drops the destination, and with it a match it
// holds ("see [docs](a.md#zqai" comes back as "see docs"). SearchSnippet, which is given the
// sentinels, answers the cut as it stands where the balanced text marks fewer matches
// (marksFewer), for a cut set back in its source and for a headline read alone.
func BalanceCutMarkdown(fragment string) string {
	return balancedOrCut(fragment, balanceCut(fragment))
}

// balancedOrCut is balanced, fragment as balanceCut balances it, or fragment where balanced draws
// as code a text that fragment's own read does not (BalanceCutMarkdown). Each is read once at
// most: balanced where it is not fragment, and fragment where balanced draws some code.
func balancedOrCut(fragment, balanced string) string {
	if balanced == fragment {
		return balanced
	}
	if drawn := displayCodeTexts(balanced); len(drawn) > 0 && drawsNewCode(drawn, displayCodeTexts(fragment)) {
		return fragment
	}
	return balanced
}

// marksFewer reports whether balanced, cut as balanceCut balances it, marks fewer matches than
// cut: it holds fewer start sentinels, or fewer stop sentinels. An empty sentinel is none.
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

// balanceCut is fragment without what the balancer takes out of it (BalanceCutMarkdown), before
// any read of what it draws as code: the caller reads it, and answers the cut where it must.
func balanceCut(fragment string) string {
	text := mendCutLink(fragment, cutOpenLinkDestination)
	text = mendCutLink(text, cutOpenLinkText)
	text = mendCutLink(text, cutClosedLinkTail)

	spans := cutSpans(text)
	runs := cutDelimiterRuns(text, spans)
	// Remaining unmatched length per run, consumed as pairs are made.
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
				// GFM pairs a tilde run only with a closer of its own length (`~~a~` is plain
				// text); CommonMark's emphasis pairs one or two characters of a `*` or `_` run
				// at a time.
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

	// A backtick run with no closer is a code span the cut opened when the span it opened would
	// run to the fragment's end: the cut took its closer. The text after it is the code the cut
	// left - a path, an identifier - with no space-separated prose in it (`\`dispatch-deploy.y`).
	// A lone tick followed by ordinary words (`press the \` key then`) is the author's, as
	// CommonMark reads it. This reads the text with the leftovers still in it, whose spans are the
	// ones above: no leftover is a backtick or stands inside a span.
	//
	// Where a backslash escapes the run's first backtick, that backtick stays, and the byte before
	// start is a backtick (a run is every backtick side by side). A backslash escapes nothing
	// inside a code span, so the backtick left could close an earlier run that had no closer and
	// read the text between as code: the rest of the run goes only where the text without it reads
	// the same spans (spansKept).
	start, stop, code := lastBacktickRun(text, spans)
	if start >= 0 && !code && !proseFollows(text[stop:]) &&
		(start == 0 || text[start-1] != '`' || spansKept(text, spans, start, stop)) {
		// The run stands outside the spans and no leftover is a backtick, so it overlaps none.
		at := len(removals)
		for at > 0 && removals[at-1].start > start {
			at--
		}
		removals = slices.Insert(removals, at, cutRemoval{start: start, stop: stop})
	}
	return withoutRemovals(text, outsideTags(text, removals))
}

// drawsNewCode reports whether drawn, every text one display read draws as code
// (displayCodeTexts), holds a text that held, every text another read draws as code, does not.
func drawsNewCode(drawn, held []string) bool {
	for _, code := range drawn {
		if !slices.Contains(held, code) {
			return true
		}
	}
	return false
}

// drawsCodeOutside reports whether drawn, every text the display read of a code block's lines
// draws as code (displayCodeTexts), holds a text that no text of held, every text the source
// draws as code, holds. The lines are a part of the source's code block, so where the source
// draws that block, each text they draw is a part of one the source draws.
func drawsCodeOutside(drawn, held []string) bool {
	for _, code := range drawn {
		if !slices.ContainsFunc(held, func(source string) bool { return strings.Contains(source, code) }) {
			return true
		}
	}
	return false
}

// displayCodeTexts is every text the display read of markdown draws as code, in document order:
// each text an inline code mark marks, and each code block's text.
func displayCodeTexts(markdown string) []string {
	var codes []string
	Walk(ReadForDisplay(markdown, DisplayLatest), func(node *Node) bool {
		switch {
		case node.Type == "code_block":
			codes = append(codes, TextContent(node))
		case node.Type == "text" && HasMark(node, "inlineCode"):
			codes = append(codes, node.Text)
		}
		return true
	})
	return codes
}

// mendCutLink is text with the cut link that link, one of the three patterns, matches mended to
// its words, the pattern's first group. Each pattern is anchored at an edge of text, so it
// matches once at most. The mend drops the match outside its first group: the link's syntax, which
// is the `[` that opens the match, the `](` after the first group and the `)` that closes a closed
// link's tail, and the destination between. It is no mend, and text comes back as it is, where it
// would break one of BalanceCutMarkdown's two rules: where a byte it drops is a byte of a tag the
// text-search parser reads (headlineTags) that the destination does not hold whole, or where it
// would join two runs of backticks. Nor is it one where a span of text (cutSpans) holds a byte of
// that syntax, which is then the span's, or crosses an edge of the match: starts before the match
// and ends inside it, or starts inside it and ends past it. Nor is it one where a `[` or `]` of
// that syntax stands after an odd run of backslashes (escapedByBackslashes): CommonMark reads an
// escaped bracket as text, not as a link's syntax, so "alpha \[ and beta" is no cut link, and
// taking its `[` out would leave the backslash to read as text. A span or a tag the match holds
// whole with none of that syntax is fine: one the words hold stays with them, and one the
// destination holds is the destination's, as `<a.md>` right after `](` is a link's destination
// to CommonMark, and goes with the rest.
func mendCutLink(text string, link *regexp.Regexp) string {
	match := link.FindStringSubmatchIndex(text)
	if match == nil {
		return text
	}
	start, words, wordsEnd, end := match[0], match[2], match[3], match[1]
	// The mend takes out [start, words) and [wordsEnd, end), one removal where the words are empty.
	if words == wordsEnd {
		if joinsBackticks(text, start, end) {
			return text
		}
	} else if joinsBackticks(text, start, words) || joinsBackticks(text, wordsEnd, end) {
		return text
	}
	// The offsets of the link syntax the mend drops, -1 where the pattern has none, and the
	// destination [destination, destinationEnd) between, empty where it has none.
	syntax := [...]int{-1, -1, -1, -1}
	destination, destinationEnd := end, end
	if words > start {
		syntax[0] = start // the `[`
	}
	if wordsEnd < end {
		syntax[1], syntax[2] = wordsEnd, wordsEnd+1 // the `](`
		destination = wordsEnd + 2
		// No destination holds a `)`, so a match ending in one is a closed link's tail.
		if text[end-1] == ')' {
			syntax[3] = end - 1
			destinationEnd = end - 1
		}
	}
	// The brackets, syntax[0] and syntax[1], are no link's syntax where a backslash escapes one.
	for _, at := range syntax[:2] {
		if at >= 0 && escapedByBackslashes(text, at) {
			return text
		}
	}
	for _, tag := range headlineTags(text) {
		if (takesTag(tag, start, words) || takesTag(tag, wordsEnd, end)) &&
			(tag.start < destination || tag.end > destinationEnd) {
			return text
		}
	}
	for _, span := range cutSpans(text) {
		if span.end <= start || span.start >= end {
			continue
		}
		if span.start < start || span.end > end {
			return text
		}
		for _, at := range syntax {
			if span.start <= at && at < span.end {
				return text
			}
		}
	}
	return text[:start] + text[words:wordsEnd] + text[end:]
}

// cutRemoval is a range [start, stop) of a fragment the balancer takes out.
type cutRemoval struct {
	start, stop int
}

// takesTag reports whether taking [start, stop) out of a text takes a byte of tag.
func takesTag(tag headlineTag, start, stop int) bool {
	return start < stop && tag.start < stop && start < tag.end
}

// outsideTags is removals, which are in text order and disjoint, without each one that takes a byte
// of a tag the text-search parser reads in text (headlineTags), which are in text order too.
func outsideTags(text string, removals []cutRemoval) []cutRemoval {
	if len(removals) == 0 {
		return removals
	}
	tags := headlineTags(text)
	kept := removals[:0]
	// tag is the first tag that ends past the start of the removal the walk is at.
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

// cutLeftovers is the characters of every run the pairing left over, in text order. The unmatched
// characters go from the side nearer the cut: an opener keeps its tail, a closer its head. The
// runs are in text order and their leftovers never overlap.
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

// withoutRemovals is text without removals, which are in text order and disjoint, under the
// balancer's rule (BalanceCutMarkdown). Removals side by side are one to the rule; where the
// bytes kept before and after such a group are both backticks, the removals at its end stay, from
// the last back, until taking out the rest joins no backticks: of two leftovers side by side
// between two code spans the first goes and the second stays. So a leftover stays only where the
// backticks on both sides of it stay. One pass writes what is kept.
func withoutRemovals(text string, removals []cutRemoval) string {
	var kept strings.Builder
	written := 0
	for first := 0; first < len(removals); {
		// last is the last removal of the group side by side that starts at first.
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
	}
	if written == 0 {
		return text
	}
	kept.WriteString(text[written:])
	return kept.String()
}

// joinsBackticks reports whether taking [start, stop) out of text sets two backticks side by side:
// the byte before it and the byte after it are both backticks.
func joinsBackticks(text string, start, stop int) bool {
	return start > 0 && stop < len(text) && text[start-1] == '`' && text[stop] == '`'
}

// spansKept reports whether text without [start, stop), a range outside every span of text, reads
// the spans of text (cutSpans), each span past the range moved back by its length.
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

// cutDelimiterRun is one run of `*`, `_` or `~` the parser could pair: where it stands in the text,
// and whether CommonMark's flanking rules let it open or close emphasis.
type cutDelimiterRun struct {
	char       byte
	start, end int
	canOpen    bool
	canClose   bool
}

// cutDelimiterRuns is the runs of `*`, `_` and `~` outside the spans of text (cutSpans), each with
// whether CommonMark's flanking rules let it open or close emphasis (the left- and right-flanking
// rules, with `_`'s word-internal restriction). A run whose first character a backslash escapes
// (escapedByBackslashes) reads as a run of backticks does (cutSpans): that character is literal
// text, the run is the rest of it, and a run of one escaped character is none. The flanking rules
// read the run as it stands after the escaped character, which is then the character before it. A
// run that can do neither is literal text and is never a candidate.
func cutDelimiterRuns(text string, spans []cutSpan) []cutDelimiterRun {
	var runs []cutDelimiterRun
	// next is the first span the scan has not stepped over. A span starts with a backtick or a
	// `<`, which no delimiter run holds, so the scan reaches each span at its first byte.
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
		// GFM ends the strikethrough sequence at a third marker, so `~~~` is literal text rather
		// than a delimiter of any length.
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

// cutSpan is a span of a cut fragment the balancer does not read (cutSpans): a code span, or a tag
// where tag is set.
type cutSpan struct {
	start, end int
	tag        bool
}

// cutSpans is the spans of text the balancer does not read, its code spans and its tags, in text
// order and disjoint, read in one scan from the left with the precedence CommonMark gives code
// spans and HTML tags (0.31, section 6.1): the one that starts first hides what it holds.
//
// A code span is read as CommonMark reads one: a run of backticks opens a code span that runs to
// the next run of its own length, past any `<`, and a run with no such closer is literal text.
// Outside a code span a backtick after an odd number of backslashes is escaped, and literal: a run
// that starts with one opens with the backticks after it alone, and a run of one opens none
// (cutBacktickRuns). Inside a code span a backslash is literal and escapes nothing, so a closer
// after one closes the span all the same.
//
// A tag is read with PostgreSQL's text-search grammar (headlineTagReader), not CommonMark's:
// ts_headline wrote each tag its parser reads as a space, or left it out when it is longer than
// headlineTagMaxBytes, and SearchSnippet set it back as the source has it, so no byte of one is a
// delimiter, a link's syntax or a backtick. A `<` outside a code span opens the tag the parser
// reads there, if it reads one, so `<!-->` runs to the next `-->`, where CommonMark 0.31 ends that
// comment at its own `>`. A tag the parser reads from a `<` inside a code span is none here, and
// what it holds past the span is text the balancer reads: in "`<!--` a <b> `-->` c" the parser
// reads one tag from the first code span's `<!--` to the second's `-->`, and this reads the two
// code spans and the tag <b> between them.
func cutSpans(text string) []cutSpan {
	ticks := cutBacktickRuns(text)
	tags := newHeadlineTagReader(text)
	var spans []cutSpan
	// tick is the first run of ticks the scan has not passed.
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
				// The `<` opens no tag and is text; the next `<` may open one.
				at++
				continue
			}
			spans = append(spans, cutSpan{start: at, end: end, tag: true})
			at = end
			continue
		}
		// The scan steps over every run it meets whole, and a tag ends with `>`, so the backtick
		// it reaches starts a run.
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

// cutBacktickRun is one run of backticks in a cut fragment: where it starts and stops; open, where
// the backticks that open a code span start, one past start when a backslash escapes the first
// (escapedByBackslashes); and closer, the index of the next run as long as those opening
// backticks, which closes the code span they open, or -1 when none follows or they are none.
type cutBacktickRun struct {
	start, open, stop, closer int
}

// cutBacktickRuns is every run of backticks in text, in order, each with its closer, read as
// cutSpans reads them. A walk back over the runs, which keeps the nearest later run of each
// length, finds each run's closer in one step.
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
	// later is the index of the nearest run of each length past the one the walk is at.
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

// indexFrom is where needle next stands in text at or after from, or -1 when it does not.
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

// lastBacktickRun is where the opening backticks of the last run of backticks in text outside the
// tags of spans start and stop, or -1 when text holds none or that run opens none, and whether a
// code span of spans holds it: the browser's /`+(?!.*`)/su, which matches the final run whole,
// with every backtick inside a tag read as none and an escaped first backtick read as text, as
// cutSpans reads it. It walks back through text and spans together, so it reads each once.
func lastBacktickRun(text string, spans []cutSpan) (start, stop int, code bool) {
	// held is the last span that starts before the backtick at stop-1.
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
	// The backslashes read as cutSpans reads them.
	if !code && escapedByBackslashes(text, start) {
		start++
	}
	if start == stop {
		return -1, 0, false
	}
	return start, stop, code
}

// proseFollows reports whether text holds space-separated prose: the browser's /\s\S+\s\S/u, a
// whitespace, a word, a whitespace and the start of another word. Code the cut left - a path, an
// identifier - holds none.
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

// fragmentGroup is the group micromark's classifyCharacter puts a character in: whitespace,
// punctuation, or neither, which is what the flanking rules read.
type fragmentGroup int

const (
	fragmentWord fragmentGroup = iota
	fragmentSpace
	fragmentPunctuation
)

// classifyBefore is the group of the code point ending at index, or whitespace at the fragment's
// start, which is what the tokenizer classifies there. The code point is taken whole, so an
// astral character is the character CommonMark reads rather than a trailing surrogate of it: a
// `**` after an emoji follows punctuation (every emoji is `\p{S}`), which decides whether that
// run can open emphasis.
func classifyBefore(text string, index int) fragmentGroup {
	if index <= 0 {
		return fragmentSpace
	}
	char, _ := utf8.DecodeLastRuneInString(text[:index])
	return classifyFragmentCharacter(char)
}

// classifyAt is the group of the code point standing at index, or whitespace at the fragment's
// end, where the tokenizer classifies the absent character.
func classifyAt(text string, index int) fragmentGroup {
	if index >= len(text) {
		return fragmentSpace
	}
	char, _ := utf8.DecodeRuneInString(text[index:])
	return classifyFragmentCharacter(char)
}

// classifyFragmentCharacter is micromark's classifyCharacter (micromark-util-classify-character):
// whitespace first, then punctuation, which it reads as `\p{P}|\p{S}` exactly as the directive
// name reader does (directivePunctuation).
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
