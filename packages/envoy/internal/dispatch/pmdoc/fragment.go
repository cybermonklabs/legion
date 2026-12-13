package pmdoc

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// SearchSnippetWords is how many words ts_headline's window holds (headlineOptions in
// internal/dispatch/api/search.go: MaxWords=24). A source of no more words than that is one the
// window held whole, so its snippet is the whole source; and a headline SearchSnippet cannot find
// in its source is read as a cut only when it is that wide.
const SearchSnippetWords = 24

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
// the parser places in the source (text.ReadSyntax) and every tag the text-search parser reads
// (headlineTags) it starts or ends strictly inside.
// ts_headline writes a tag as a space and starts and ends its window at a word, so
// `<a href="https://x.example/a">zqai</a>` with short words before it, searched for zqai, comes
// back from zqai on, and the token zqai stands in starts inside the tag: the cut takes the tag
// whole and shows it as written, never from its `href=` on. A source of no more than
// SearchSnippetWords words is the whole source, since ts_headline's window held it all and what
// it left out is the edge words it trims. A headline that starts inside what text.ReadSyntax reads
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
// the cut. A removal the balancer makes can too: "```a`" without its last backtick opens a fenced
// code block, and a removal inside what the display read draws as code, a line of a fenced block
// the cut ends in or a code span it pairs otherwise than cutSpans does, takes a byte out of that
// code.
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
//
// The code and links a cut keeps whole are the parser's (text.ReadSyntax), so a source the
// Markdown engine reads no syntax tree of answers the engine's error, and no snippet.
func SearchSnippet(headline, source, start, stop string, mode DisplayMode) (string, error) {
	return searchSnippet(headline, source, start, stop, func(markdown string) displayPlaces {
		return readDisplayPlaces(markdown, mode, start, stop)
	})
}

// searchSnippet is SearchSnippet with read for its display reads, which a test counts.
func searchSnippet(headline, source, start, stop string, read func(markdown string) displayPlaces) (string, error) {
	plain := strings.NewReplacer(start, "", stop, "").Replace(headline)
	// tags is every tag the text-search parser reads in source, read once and only where the source
	// holds a `<`, which opens every tag: for the place of the headline and the widening of its cut.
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
	// marks is how many matches the headline marks, each a start sentinel: an answer that draws no
	// code and whose tree marks at least as many skips the whole-hit read.
	marks := 0
	if start != "" {
		marks = strings.Count(headline, start)
	}
	if at < 0 {
		// A fallback for a source ts_headline did not read verbatim: with nothing to set the
		// headline back into, it is read alone, whole when it is shorter than the window and
		// balanced as a cut when it is the window wide, but where the balanced headline marks
		// fewer matches, or draws code where the headline, its own source here, draws none, or its
		// tree marks fewer matches than the headline's.
		if countWords(headline) < SearchSnippetWords {
			return headline, nil
		}
		balanced, kept, err := balanceCutMarkdown(headline)
		if err != nil {
			return "", err
		}
		if balanced == headline || marksFewer(balanced, headline, start, stop) {
			return headline, nil
		}
		if drawn := read(balanced); drawn.drawsCode() || drawn.marks < marks {
			if held := read(headline); drawn.marks < held.marks || held.drawsOutside(drawn, kept, takenFrom(kept, len(headline))) {
				return headline, nil
			}
		}
		return balanced, nil
	}
	if countWords(source) <= SearchSnippetWords {
		return source[:at] + headline + source[end:], nil
	}
	setBack := headlineSetBack{headline: headline, start: start, stop: stop, at: at, end: end}
	syntax, err := text.ReadSyntax(source)
	if err != nil {
		return "", err
	}
	code := syntax.Code
	// whole is the whole hit, the headline set back in source, and held where its display read
	// draws code, as places of source, and how many matches its tree marks. readWhole reads them
	// once: in the code-block branch where the cut starts below its block's first line, and else
	// where the answer draws some code or its tree marks fewer matches than the headline. whole is
	// empty until then and never after, since the headline is not.
	var whole string
	var held displayPlaces
	readWhole := func() {
		if whole == "" {
			whole = source[:at] + headline + source[end:]
			held = read(whole).in(setBack.pieces(nil, 0, 0, len(source)))
		}
	}
	// answer is the snippet the hit answers, unless it draws code where source draws none or its
	// tree marks fewer matches than the whole hit's; pieces maps it into source; taken is what the
	// balancer took out of source; and [from, to) is the range of source it is cut from.
	var answer string
	var pieces []sourcePiece
	var taken []textRange
	var from, to int
	if block, ok := codeBlockHolding(code, at); ok {
		from, to = snippetLineStart(source, at), snippetLineEnd(source, end)
		fence := ""
		if from > block.Start {
			// The block's first line is put in front where the source's display read opens a
			// fenced block on it, with its own line ending, a line feed, a CR LF or a lone carriage
			// return, as the source has them: an indented block's first line is code of its own,
			// whatever it holds, and a display mode can read a block differently from raw syntax.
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
		from, to = widenSnippet(source, at, end, code, syntax.Links, tags)
		snippet := source[from:at] + headline + source[end:to]
		if from == 0 && to == len(source) {
			return snippet, nil
		}
		answer, pieces = snippet, setBack.pieces(nil, 0, from, to)
		balanced, kept, err := balanceCutMarkdown(snippet)
		if err != nil {
			return "", err
		}
		if balanced != snippet && !marksFewer(balanced, snippet, start, stop) {
			answer, taken = balanced, sourceRanges(takenFrom(kept, len(snippet)), pieces)
			pieces = composedPieces(kept, pieces)
		}
	}
	// An answer cut from past the source's first byte is a piece of the source, read and answered
	// as one (pieceSpelled), after the balancer, which reads the cut as it stands.
	answer, pieces = pieceSpelled(answer, pieces)
	// The three reads: the source, before the answer where the code-block branch reads it and
	// else where the answer draws some code or marks fewer matches than the headline; the answer;
	// and the run, where the answer draws code where the source draws none or marks fewer matches
	// than the source.
	drawn := read(answer)
	if !drawn.drawsCode() && drawn.marks >= marks {
		return answer, nil
	}
	readWhole()
	if drawn.marks >= held.marks && !held.drawsOutside(drawn, pieces, taken) {
		return answer, nil
	}
	if from, to = held.run(source, from, to); from > 0 || to < len(source) {
		run, runPieces := pieceSpelled(source[from:at]+headline+source[end:to], setBack.pieces(nil, 0, from, to))
		if ran := read(run); ran.marks >= held.marks && !held.drawsOutside(ran, runPieces, nil) {
			return run, nil
		}
	}
	return whole, nil
}

// headlineSetBack is a headline set back into its source in place of source[at:end]: the headline
// is source[at:end] with the sentinels start and stop in it.
type headlineSetBack struct {
	headline, start, stop string
	at, end               int
}

// pieces maps text, which is source[from:at], the headline and source[end:to] in that order from
// its byte offset on, into source, after pieces.
func (setBack headlineSetBack) pieces(pieces []sourcePiece, offset, from, to int) []sourcePiece {
	pieces = appendPiece(pieces, offset, offset+setBack.at-from, from)
	pieces = appendUnmarkedPieces(pieces, offset+setBack.at-from, setBack.headline, setBack.at, setBack.start, setBack.stop)
	offset += setBack.at - from + len(setBack.headline)
	return appendPiece(pieces, offset, offset+to-setBack.end, setBack.end)
}

// widenSnippet widens [from, to) within source until nothing moves: to token edges, and over each
// code span, inline link and text-search tag that holds either edge strictly inside it. A
// construct can hold whitespace, and the token beyond it can start another construct, so the
// steps repeat until neither edge moves.
func widenSnippet(source string, from, to int, code []text.CodeRange, links []text.LinkRange, tags []headlineTag) (int, int) {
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
			if link.Address[0] < 0 {
				continue
			}
			// A link written on one line with no bracket in its words is taken whole; a
			// link whose words hold a bracket or a line ending stays within ts_headline's
			// window so the balancer mends only the part the cut holds.
			words := link.Open + 1
			if source[link.Open] == '!' {
				words++
			}
			if words <= link.Words && strings.ContainsAny(source[words:link.Words], "[]\r\n") {
				continue
			}
			widen(link.Open, link.Close)
		}
		for _, tag := range tags {
			widen(tag.start, tag.end)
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

// snippetLineStart is where the line holding offset starts, after the line ending before it, or
// the start of source, a line ending where snippetLineEnd reads one.
func snippetLineStart(source string, offset int) int {
	return strings.LastIndexAny(source[:offset], "\r\n") + 1
}

// snippetLineEnd is where the line holding offset ends, before its line ending, or the end of
// source. A line ends where LineFeeds ends one, at a CR LF, a line feed or a lone carriage return.
func snippetLineEnd(source string, offset int) int {
	if next := strings.IndexAny(source[offset:], "\r\n"); next >= 0 {
		return offset + next
	}
	return len(source)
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

// balanceCutMarkdown removes the cut's unmatched inline delimiters as the parser reports them.
// A link cut at either edge keeps its words. A code span left open at the end is removed only
// where no prose follows its opener. Removals keep text-search tags and never join backticks.
// It answers the balanced text and the pieces of fragment it keeps.
func balanceCutMarkdown(fragment string) (string, []sourcePiece, error) {
	kept := appendPiece(nil, 0, len(fragment), 0)
	current := fragment
	root, err := ReadInlineSyntax(current)
	if err != nil {
		return "", nil, err
	}
	for _, destination := range []bool{true, false} {
		mended, removals := mendCutLink(current, root, destination)
		if mended == current {
			continue
		}
		current, kept = mended, takenOut(kept, removals[:])
		root, err = ReadInlineSyntax(current)
		if err != nil {
			return "", nil, err
		}
	}
	mended, tailRemovals, err := mendCutLinkTail(current, root)
	if err != nil {
		return "", nil, err
	}
	if mended != current {
		current, kept = mended, takenOut(kept, tailRemovals[:])
		root, err = ReadInlineSyntax(current)
		if err != nil {
			return "", nil, err
		}
	}
	var removals []cutRemoval
	var lastTick *mdengine.InlineSourceFact
	if root.Data != nil {
		for index := range root.Data.InlineSource {
			fact := &root.Data.InlineSource[index]
			switch fact.Type {
			case "attention":
				if fact.Open || fact.Close {
					removals = append(removals, cutRemoval{fact.Start, fact.End})
				}
			case "codeTextUnclosed":
				if lastTick == nil || fact.Start > lastTick.Start {
					lastTick = fact
				}
			}
		}
	}
	spans := cutSpansOf(current, root)
	if lastTick != nil && !proseFollows(current[lastTick.End:]) &&
		!slices.ContainsFunc(spans, func(span cutSpan) bool { return !span.tag && span.end > lastTick.Start }) {
		same := true
		if lastTick.Start > 0 && current[lastTick.Start-1] == '`' {
			same, err = spansKept(current, spans, lastTick.Start, lastTick.End)
			if err != nil {
				return "", nil, err
			}
		}
		if same {
			removals = append(removals, cutRemoval{lastTick.Start, lastTick.End})
		}
	}
	slices.SortFunc(removals, func(a, b cutRemoval) int { return a.start - b.start })
	removals = slices.Compact(removals)
	balanced, taken := withoutRemovals(current, outsideTags(current, removals))
	return balanced, takenOut(kept, taken), nil
}

// marksFewer reports whether balanced, cut as balanceCutMarkdown balances it, marks fewer matches
// than cut: it holds fewer start sentinels, or fewer stop sentinels. An empty sentinel is none.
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

// takenOut is pieces, which map a text into another (sourcePiece), mapping the text without
// removals instead: removals are ranges of the text, in its order and disjoint, an empty one
// taking nothing out.
func takenOut(pieces []sourcePiece, removals []cutRemoval) []sourcePiece {
	if !slices.ContainsFunc(removals, func(removal cutRemoval) bool { return removal.start < removal.stop }) {
		return pieces
	}
	kept := make([]sourcePiece, 0, len(pieces)+len(removals))
	// written is how many bytes of the text are kept before the piece being read.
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

// mendCutLink mends one link the cut left open at its end: the resource case keeps its words and
// drops the destination, while the text case drops only the opening bracket. The parser's unresolved
// label and resource attempts locate the syntax; text-search tags still constrain removals.
func mendCutLink(source string, root *SyntaxNode, destination bool) (string, [2]cutRemoval) {
	var none [2]cutRemoval
	if root.Data == nil {
		return source, none
	}
	facts := root.Data.InlineSource
	start, words, wordsEnd := -1, -1, len(source)
	if destination {
		for _, label := range facts {
			if label.Type != "labelUnresolved" || label.LabelEnd == nil {
				continue
			}
			for _, attempt := range facts {
				if attempt.Type == "resourceAttempt" && attempt.Start == label.End &&
					!attempt.Closed && attempt.End == len(source) {
					start, wordsEnd = label.Start, *label.LabelEnd
					if label.Image {
						start++
					}
					words = start + 1
				}
			}
		}
	} else {
		for _, fact := range facts {
			if fact.Type == "labelMarker" && (fact.Kind == "labelLink" || fact.Kind == "labelImage") && fact.Start > start {
				start, words = fact.End-1, fact.End
			}
		}
		for _, fact := range facts {
			if fact.Type == "labelUnresolved" && (fact.Start >= start-1 || fact.LabelEnd != nil && *fact.LabelEnd > start) ||
				fact.Type == "labelMarker" && fact.Start > start {
				return source, none
			}
		}
		WalkSyntax(root, func(node *SyntaxNode) bool {
			if (node.Type == "link" || node.Type == "image" || node.Type == "footnoteReference") && node.From >= words {
				start = -1
			}
			return true
		})
	}
	if start < 0 {
		return source, none
	}
	end := len(source)
	if words == wordsEnd {
		if joinsBackticks(source, start, end) {
			return source, none
		}
	} else if joinsBackticks(source, start, words) || joinsBackticks(source, wordsEnd, end) {
		return source, none
	}
	for _, tag := range headlineTags(source) {
		if (takesTag(tag, start, words) || takesTag(tag, wordsEnd, end)) &&
			(!destination || tag.start < wordsEnd+2 || tag.end > end) {
			return source, none
		}
	}
	for _, span := range cutSpansOf(source, root) {
		if span.end <= start || span.start >= end {
			continue
		}
		if span.start < start || span.end > end || span.start <= start && start < span.end ||
			destination && span.start <= wordsEnd && wordsEnd < span.end {
			return source, none
		}
	}
	return source[:start] + source[words:wordsEnd], [2]cutRemoval{{start, words}, {wordsEnd, end}}
}

// mendCutLinkTail mends a closed link's tail at the start of a cut whose opening `[` was cut off.
// The engine decides destination, angle brackets, parentheses and title by reading "[" + source
// inline; Go checks only the balancer's backtick, text-search tag and code-span constraints.
func mendCutLinkTail(source string, root *SyntaxNode) (string, [2]cutRemoval, error) {
	var none [2]cutRemoval
	if strings.IndexByte(source, ']') < 0 {
		return source, none, nil
	}
	probed, err := ReadInlineSyntax("[" + source)
	if err != nil {
		return "", none, err
	}
	wordsEnd, end := -1, -1
	WalkSyntax(probed, func(node *SyntaxNode) bool {
		if node.Type == "link" && node.From == 0 && node.Data != nil && node.Data.Resource != nil &&
			node.To <= len(source)+1 && node.Data.Resource.LabelEnd > 0 && node.Data.Resource.LabelEnd+2 <= node.To {
			wordsEnd = node.Data.Resource.LabelEnd - 1
			end = node.To - 1
			return false
		}
		return true
	})
	if wordsEnd < 0 {
		return source, none, nil
	}
	if joinsBackticks(source, wordsEnd, end) {
		return source, none, nil
	}
	for _, tag := range headlineTags(source) {
		if takesTag(tag, wordsEnd, end) && (tag.start < wordsEnd+2 || tag.end > end-1) {
			return source, none, nil
		}
	}
	for _, span := range cutSpansOf(source, root) {
		if span.end <= 0 || span.start >= end {
			continue
		}
		if span.end > end ||
			(span.start <= wordsEnd && wordsEnd < span.end) ||
			(span.start <= wordsEnd+1 && wordsEnd+1 < span.end) ||
			(span.start <= end-1 && end-1 < span.end) {
			return source, none, nil
		}
	}
	return source[:wordsEnd] + source[end:], [2]cutRemoval{{0, 0}, {wordsEnd, end}}, nil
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

// withoutRemovals is text without removals, which are in text order and disjoint, under the
// balancer's rule (balanceCutMarkdown), and the ranges of text it took out, in order. Removals
// side by side are one to the rule; where the bytes kept before and after such a group are both
// backticks, the removals at its end stay, from the last back, until taking out the rest joins no
// backticks: of two leftovers side by side between two code spans the first goes and the second
// stays. So a leftover stays only where the backticks on both sides of it stay. One pass writes
// what is kept, and the ranges taken out are written over removals, each group's at or before
// its first.
func withoutRemovals(text string, removals []cutRemoval) (string, []cutRemoval) {
	var kept strings.Builder
	taken := removals[:0]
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
		taken = append(taken, cutRemoval{start: start, stop: stop})
	}
	if len(taken) == 0 {
		return text, nil
	}
	kept.WriteString(text[written:])
	return kept.String(), taken
}

// joinsBackticks reports whether taking [start, stop) out of text sets two backticks side by side:
// the byte before it and the byte after it are both backticks.
func joinsBackticks(text string, start, stop int) bool {
	return start > 0 && stop < len(text) && text[start-1] == '`' && text[stop] == '`'
}

func spansKept(source string, spans []cutSpan, start, stop int) (bool, error) {
	kept, err := cutSpans(source[:start] + source[stop:])
	if err != nil {
		return false, err
	}
	if len(kept) != len(spans) {
		return false, nil
	}
	for index, span := range spans {
		if span.start >= stop {
			span.start -= stop - start
			span.end -= stop - start
		}
		if kept[index] != span {
			return false, nil
		}
	}
	return true, nil
}

type cutSpan struct {
	start, end int
	tag        bool
}

func cutSpans(source string) ([]cutSpan, error) {
	root, err := ReadInlineSyntax(source)
	if err != nil {
		return nil, err
	}
	return cutSpansOf(source, root), nil
}

// cutSpansOf is code spans as the parser reads them and text-search tags as PostgreSQL reads them.
// Whichever starts first hides any overlapping span, as SearchSnippet's tag placement requires.
func cutSpansOf(source string, root *SyntaxNode) []cutSpan {
	var code []cutSpan
	WalkSyntax(root, func(node *SyntaxNode) bool {
		if node.Type == "inlineCode" {
			code = append(code, cutSpan{start: node.From, end: node.To})
			return false
		}
		return true
	})
	reader := newHeadlineTagReader(source)
	var spans []cutSpan
	next := 0
	for at := 0; at < len(source); {
		for next < len(code) && code[next].start < at {
			next++
		}
		tag := strings.IndexByte(source[at:], '<')
		if next < len(code) && (tag < 0 || code[next].start <= at+tag) {
			spans = append(spans, code[next])
			at = code[next].end
			next++
		} else if tag >= 0 {
			at += tag
			if end := reader.tagEnd(at); end >= 0 {
				spans = append(spans, cutSpan{start: at, end: end, tag: true})
				at = end
			} else {
				at++
			}
		} else {
			break
		}
	}
	return spans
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
