package pmdoc

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

type inlineContext struct {
	// tableCell reports whether the run is a table cell, whose pipes are syntax.
	tableCell bool
	// startsLine reports whether the run begins a markdown line of its own, so that a marker at
	// the start of its text would open a block.
	startsLine bool
	// heading reports whether the run is a heading's text, whose trailing run of `#` would read
	// as the heading's closing sequence.
	heading bool
	// paragraph reports whether the run is a paragraph's text, each line of which the browser
	// editor's reading refuses where it reads as a directive (paragraphDirectiveReason).
	paragraph bool
	// firstLineHTML reports whether the run opens its textblock's first line with an html node an
	// empty link keeps there (firstLineInline), whose line endLine judges (keepFirstLineHTML), and
	// firstLineUnguarded whether that textblock is one of the renderer's unguardedBlocks.
	firstLineHTML      bool
	firstLineUnguarded bool
}

// setextInline writes a setext heading's children, each line of which may open a block.
func (r *renderer) setextInline(heading *Node, prefix string) {
	r.firstLineInline(heading, prefix, inlineContext{startsLine: true})
}

// paragraphInline writes a paragraph's children.
func (r *renderer) paragraphInline(paragraph *Node, prefix string) {
	r.firstLineInline(paragraph, prefix, inlineContext{startsLine: true, paragraph: true})
}

// emptyLink is the link of no text and no destination that firstLineInline writes before an html
// node: both readers read it as nothing, and a line it opens opens no block of HTML.
const emptyLink = "[]()"

// firstLineInline writes the children of a paragraph or of a heading written setext
// (inlineWithEscapes), whose first line may open with an html node: where the renderer judges such
// a line (keepsFirstLineHTML), the node's value holds no line ending, and the node is the first
// thing its line writes past its containers' prefix, with no task item's box before it
// (firstLineHTMLValue). Where that line, as written from the node to its end, would open a block
// of HTML in either reader (opensHTMLBlockAlone) - micromark's seven kinds, or one goldmark opens
// beyond them, which Go's reader refuses - the block would end there, a list item's sublist and
// later items read as HTML in the browser editor's parser, and Go's reader would refuse the
// document. Where Go's inline reader reads an empty link and then the value as one html node of
// that value, and the value is no mark span (htmlMarkSpan), the node is kept (firstLineHTMLKept):
// the empty link `[]()` is written right before it once the line ends (keepFirstLineHTML). Both
// readers read the empty link as nothing, and a line that opens with a link opens no block, so the
// node and everything after it stay the textblock's. A line that opens no block, and every other
// value, is written as it is. In a textblock of the renderer's unguardedBlocks the empty link is
// left out too, and the render reports that it left it out (withheldGuard).
//
// Only the canonical writers judge a first line: the node exchange writes such a node as it is
// (renderBlocks).
func (r *renderer) firstLineInline(block *Node, prefix string, context inlineContext) {
	if value, opens := r.firstLineHTMLValue(block.Children); opens && firstLineHTMLKept(value) {
		context.firstLineHTML = true
		context.firstLineUnguarded = r.unguardedBlocks[block.ID()]
	}
	r.inlineWithEscapes(block.Children, prefix, context)
}

// firstLineHTMLValue is the value of the html node nodes open with, where the renderer judges first
// lines (keepsFirstLineHTML), the value is not empty and holds no line ending, and no task item's
// box stands before the node on its line (checkboxEnd): the node is then the first thing its line
// writes past its containers' prefix, since a textblock's first node is written before any mark's
// marker or text.
func (r *renderer) firstLineHTMLValue(nodes []*Node) (string, bool) {
	if !r.keepsFirstLineHTML || len(nodes) == 0 || nodes[0].Type != "html" {
		return "", false
	}
	value := attrsOf[HTMLAttrs](nodes[0].Attrs.Core).Value.Value()
	if value == "" || strings.ContainsAny(value, "\r\n") || r.checkboxEnd > markdownLineStart(r.b.Bytes(), r.b.Len()) {
		return "", false
	}
	return value, true
}

// firstLineHTMLKept reports whether an empty link before an html node of value keeps it: Go's
// inline reader, the one the renderer reads its runs back with (inlineMarkdown), reads the empty
// link and value as one html node of that value and nothing else, and value is no mark span, which
// the browser editor's reader may take as a mark's opening where Go's does not (htmlMarkSpan).
func firstLineHTMLKept(value string) bool {
	if htmlMarkSpan(value) {
		return false
	}
	nodes, err := readInline(emptyLink+value, inlineMarkdown.run, parser.NewContext(), nil)
	return err == nil && len(nodes) == 1 && nodes[0].Type == "html" && len(nodes[0].Marks) == 0 &&
		attrsOf[HTMLAttrs](nodes[0].Attrs.Core).Value.Value() == value
}

// firstLineOf is written up to its first line feed.
func firstLineOf(written []byte) []byte {
	if end := bytes.IndexByte(written, '\n'); end >= 0 {
		return written[:end]
	}
	return written
}

// opensHTMLBlockAlone reports whether line, a textblock's first line from its first node on,
// written alone, opens a block of HTML in either reader: one of the seven kinds the browser
// editor's parser opens (htmlFlowKind), or one Go's reader refuses the line for, goldmark's own
// beyond them included (refusesBlockHTML).
func opensHTMLBlockAlone(line []byte) bool {
	return htmlFlowKind(line, 0) != 0 || refusesBlockHTML(line)
}

// endHTMLLine ends a line inline HTML opens, where one is waiting for its end: a run's first line
// an html node opens (keepFirstLineHTML), or the line inline HTML opens after a hard break
// (indentHTMLLine). The first line ends at the run's first line ending, and the second opens only
// past a hard break, so the two never wait at once. Every other line asks this one condition alone,
// so a line's ending costs one test whatever HTML the run holds.
func (r *renderer) endHTMLLine() {
	if !r.firstLineHTML && r.htmlLineAt == 0 {
		return
	}
	r.keepFirstLineHTML()
	r.indentHTMLLine()
}

// keepFirstLineHTML ends the first line of a run that opens with an html node an empty link keeps
// (firstLineHTML), the node at textFrom: where the line, from the node to the end of the markdown
// written or the first line feed in it, opens a block of HTML (opensHTMLBlockAlone), the empty link
// is written right before the node, and each offset recorded past it (shiftOffsets) moves with it,
// except in a textblock of the renderer's unguardedBlocks, where the render only records that it
// left the empty link out (withheldGuard). It runs at the first end of a line after the node
// (endLine), before any later line is judged, so each later line is read after the line as
// written; no text character starts the line, so no line start is held on it (heldLineStart).
func (r *renderer) keepFirstLineHTML() {
	if !r.firstLineHTML {
		return
	}
	r.firstLineHTML = false
	at := r.textFrom
	if !opensHTMLBlockAlone(firstLineOf(r.b.Bytes()[at:])) {
		return
	}
	if r.firstLineUnguarded {
		r.withheldGuard = true
		return
	}
	r.writeSyntax(emptyLink)
	written := r.b.Bytes()
	copy(written[at+len(emptyLink):], written[at:len(written)-len(emptyLink)])
	copy(written[at:], emptyLink)
	r.shiftOffsets(at-1, len(emptyLink))
}

// htmlMarkSpan reports whether value is of the mark-span class: an opening `<span>` tag one of the
// readers' recognizers takes as a mark's opening, so that the reader reads a mark there and no html
// node. Their union: Go's parseAnchorMark takes a data-proof of comment or suggestion and a
// data-dispatch of ask, a missing data-id read as an empty one; the browser editor's engine takes
// any data-proof value that is not empty (parseProofSpanToken, of remarkProofMarks) and any such
// data-dispatch value (parseDispatchSpanToken, of remarkDispatchMarks), refusing every document
// whose data-dispatch is not ask. An empty value opens no mark in either reader, and a lone
// `</span>` opens none, so neither is of the class.
func htmlMarkSpan(value string) bool {
	if _, taken := parseAnchorMark(value); taken {
		return true
	}
	attrs, opens := engineSpanAttributes(value)
	return opens && (attrs["data-proof"] != "" || attrs["data-dispatch"] != "")
}

// engineSpanAttributes is the attributes of value as the browser editor's engine reads an opening
// span (parseProofSpanToken and parseDispatchSpanToken): value without the white space JavaScript's
// trim takes off matches `^<span\b([^>]*)>$`, its name in either case of ASCII, as the expression's
// i flag reads it without the u flag, and the attributes inside it read (engineAttributes). It
// answers false where value is no such span or its attributes do not read.
func engineSpanAttributes(value string) (map[string]string, bool) {
	const open = "<span"
	trimmed := strings.TrimFunc(value, jsWhitespace)
	if len(trimmed) <= len(open) || trimmed[0] != '<' || trimmed[len(trimmed)-1] != '>' {
		return nil, false
	}
	for index := 1; index < len(open); index++ {
		if trimmed[index]|0x20 != open[index] {
			return nil, false
		}
	}
	inside := trimmed[len(open) : len(trimmed)-1]
	if strings.IndexByte(inside, '>') >= 0 || inside != "" && engineWordByte(inside[0]) {
		return nil, false
	}
	return engineAttributes(strings.TrimFunc(inside, jsWhitespace))
}

// engineWordByte reports whether char is a word character to a JavaScript regular expression's
// `\b`, which reads ASCII letters, digits and `_` alone.
func engineWordByte(char byte) bool {
	return char == '_' || '0' <= char && char <= '9' || 'a' <= char && char <= 'z' || 'A' <= char && char <= 'Z'
}

// engineAttributes reads a span's attributes as the engine's parseAttributes does: each a name of
// characters other than white space and `=`, then, after an `=`, a value in double or single quotes
// or one of characters other than white space; a name with no `=` holds the empty value, and a
// later name replaces an earlier one. It answers false where a name is empty or a quote is not
// closed. White space is JavaScript's `\s` (jsWhitespace), which a character outside the Basic
// Multilingual Plane, two code units to JavaScript, is never.
func engineAttributes(input string) (map[string]string, bool) {
	attrs := map[string]string{}
	space := func(at int) int {
		for at < len(input) {
			char, width := utf8.DecodeRuneInString(input[at:])
			if !jsWhitespace(char) {
				break
			}
			at += width
		}
		return at
	}
	until := func(at int, stops func(rune) bool) int {
		for at < len(input) {
			char, width := utf8.DecodeRuneInString(input[at:])
			if stops(char) {
				break
			}
			at += width
		}
		return at
	}
	for at := space(0); at < len(input); at = space(at) {
		end := until(at, func(char rune) bool { return char == '=' || jsWhitespace(char) })
		if end == at {
			return nil, false
		}
		name := input[at:end]
		at = space(end)
		value := ""
		if at < len(input) && input[at] == '=' {
			at = space(at + 1)
			if at < len(input) && (input[at] == '"' || input[at] == '\'') {
				quote := input[at]
				closing := strings.IndexByte(input[at+1:], quote)
				if closing < 0 {
					return nil, false
				}
				value = input[at+1 : at+1+closing]
				at += closing + 2
			} else {
				end := until(at, jsWhitespace)
				value, at = input[at:end], end
			}
		}
		attrs[name] = value
	}
	return attrs, true
}

// headingInline writes a heading's children. The `## ` is already on the line, so nothing in the
// text can open a block of its own.
func (r *renderer) headingInline(nodes []*Node, prefix string) {
	r.inlineWithEscapes(nodes, prefix, inlineContext{heading: true})
}

func (r *renderer) tableCellInline(nodes []*Node, prefix string) {
	r.inlineWithEscapes(nodes, prefix, inlineContext{tableCell: true})
}

type inlinePosition struct {
	// atLineStart reports whether the next text character is the first on a markdown line of its
	// own, after any mark's marker, so that the line may read as a block. A heading's or a table
	// cell's text does not begin one.
	atLineStart bool
	// atTextStart reports whether the next character starts an inline run's text or a new line in
	// it, where the writer has always escaped a list, heading, quote or ordered-list marker - in a
	// heading, a cell and inside a mark too. Those escapes read back, and dropping them would
	// rewrite every stored document that carries one, so they stay exactly where they were.
	atTextStart bool
	// afterLine reports whether any line precedes this one in the textblock. A setext underline
	// needs a line to underline, and it may have ended at a newline in an earlier text node or at
	// a hard break, neither of which the current node's own offsets can show.
	afterLine bool
	// afterMarker reports whether a mark's marker is written on this line before its text.
	afterMarker bool
}

// lineCandidate is a line's first text character, when it is one that can begin a block form
// only the whole line decides: the writer writes it unescaped, finishes the line, and then asks
// the parser (endLine).
type lineCandidate struct {
	at int
	// char is the character.
	char rune
	// afterLine reports whether the line continues its textblock, so the line before is read
	// with it.
	afterLine bool
	// firstOnLine reports whether the character is the first the line writes after its prefix, no
	// mark's marker, escaped indentation or task item's checkbox before it, where the engine opens
	// an HTML block at a `<` it starts (htmlBlockStart). Both parsers read the checkbox inside the
	// item's paragraph, after its blocks are decided, so no HTML block opens after it on its line.
	firstOnLine bool
	// closesTyped reports whether a lone `:::` line of the textblock is escaped as one that could
	// close the typed block around it: the textblock is written at the typed block's own prefix, or,
	// in a block fenced with three colons, less than four columns past it with no quote marker
	// between (typedFenceReach).
	closesTyped bool
	// prefix is the prefix the textblock's lines are written at.
	prefix string
	// paragraph reports whether the line is a paragraph's, which the browser editor's reading
	// refuses where it reads as a directive (refusedByTheBrowserReading).
	paragraph bool
}

// markRun is a delimiter run the marks of an inline run wrote beside a text: where it stands in the
// markdown, and whether it closes marks, opens them, or both, a fused run.
type markRun struct {
	start, end    int
	opens, closes bool
}

// recordMarkRuns records the delimiter runs that the marks written from from to the markdown's end,
// their closers ending at closed, wrote beside a text: the run they begin with and the run they end
// with, where each is a run of `*` or `~`. A run between two of their links' or code spans' syntax
// has punctuation on both sides, which lets it open and close alike.
func (r *renderer) recordMarkRuns(from, closed int) {
	if from == r.b.Len() {
		return
	}
	written := r.b.Bytes()
	to := len(written)
	if char := written[from]; char == '*' || char == '~' {
		end := from
		for end < to && written[end] == char {
			end++
		}
		r.markRuns = append(r.markRuns, markRun{start: from, end: end, closes: from < closed, opens: end > closed})
		if end == to {
			return
		}
	}
	if char := written[to-1]; char == '*' || char == '~' {
		start := to - 1
		for start > from && written[start-1] == char {
			start--
		}
		r.markRuns = append(r.markRuns, markRun{start: start, end: to, closes: start < closed, opens: to > closed})
	}
}

// misflanked reports whether a delimiter run the marks of the inline run written from from wrote
// beside a text (markRun) cannot open or close where it must: CommonMark and GFM let a run open
// only where it is left-flanking and close only where it is right-flanking (flanks), which the
// characters on its two sides decide, the start and end of a line counting as whitespace. A run
// whose first writing holds one is read back, so finalResorts can write it again where it reads
// back otherwise.
func (r *renderer) misflanked(from int) bool {
	written := r.b.Bytes()
	for _, run := range r.markRuns {
		before, after := ' ', ' '
		if run.start > from {
			before, _ = utf8.DecodeLastRune(written[:run.start])
		}
		if run.end < len(written) {
			after, _ = utf8.DecodeRune(written[run.end:])
		}
		left, right := flanks(before, after)
		if run.opens && !left || run.closes && !right {
			return true
		}
	}
	return false
}

// closesAfterPunctuation reports whether the markdown written so far ends in a delimiter run with
// whitespace or punctuation before it, or nothing: a run that closes only before one of them.
func (r *renderer) closesAfterPunctuation() bool {
	written := r.b.Bytes()
	start := len(written)
	for start > 0 && (written[start-1] == '*' || written[start-1] == '~') {
		start--
	}
	if start == len(written) {
		return false
	}
	before, _ := utf8.DecodeLastRune(written[:start])
	return start == 0 || flankingNeutral(before)
}

// inlineMarks is the marks a text is written under, outermost first, with the delimiter each is
// written with (delimiter): `*` or `~` (markDelimiter), `_` for a strong or emphasis mark
// chooseDelimiters writes with underscores, or 0 for a mark written with no delimiter run. The
// schema lets a text carry one mark of each of the five rendered types, so written holds the
// delimiters of the first five; a mark past those, which only a text holding one type twice
// reaches, is written with its markDelimiter.
type inlineMarks struct {
	marks   []Mark
	written [5]byte
}

func inlineMarksOf(marks []Mark) inlineMarks {
	out := inlineMarks{marks: marks}
	for depth := range min(len(marks), len(out.written)) {
		out.written[depth] = markDelimiter(marks[depth])
	}
	return out
}

// delimiter is the delimiter the mark at depth of marks is written with.
func (marks inlineMarks) delimiter(depth int) byte {
	if depth < len(marks.written) {
		return marks.written[depth]
	}
	return markDelimiter(marks.marks[depth])
}

// chooseDelimiters sets the delimiter each mark of marks opens with past those it shares with
// active, the marks written open before it, which keep the delimiter they were opened with: common
// of them from the outermost (sharedMarks), as the caller has already counted. A strong or emphasis
// mark whose whole span holds spaces or tabs alone (spaceOnlyMark) is written with `__` or `_` where
// a `*` run stands beside it: the one the outermost mark active closes before it writes, or the one
// the outermost mark of following, the marks not yet opened after it, opens, so that the two runs do
// not fuse into one. Where underscores is false (runSpelling.starredSpaces) every such mark keeps
// `*`, and where marks opens no mark of its own there is none to choose.
func (spaces *inlineSpaceAnswers) chooseDelimiters(marks *inlineMarks, active inlineMarks, common, index int, following []Mark, underscores bool) {
	copy(marks.written[:min(common, len(marks.written))], active.written[:])
	if !underscores || common >= min(len(marks.marks), len(marks.written)) {
		return
	}
	after := sharedMarks(marks.marks, following)
	besideStars := common < len(active.marks) && active.delimiter(common) == '*' ||
		after < len(marks.marks) && after < len(following) && markDelimiter(following[after]) == '*'
	for depth := common; depth < min(len(marks.marks), len(marks.written)); depth++ {
		if marks.written[depth] == '*' && besideStars && spaces.spaceOnlyMark(index, marks.marks[depth]) {
			marks.written[depth] = '_'
		}
	}
}

// opensBeforePunctuation reports whether the text after nodes[index], written under next, opens a
// delimiter run with nothing closed before it and whitespace or punctuation after it - the text's
// own first character, or a link's or code span's syntax opened inside the run: a run that opens
// only after one of them.
func opensBeforePunctuation(nodes []*Node, index int, next, following inlineMarks) bool {
	if index+1 >= len(nodes) || nodes[index+1].Type != "text" || sharedMarks(next.marks, following.marks) != len(next.marks) || len(following.marks) == len(next.marks) || following.delimiter(len(next.marks)) == 0 {
		return false
	}
	for depth := len(next.marks) + 1; depth < len(following.marks); depth++ {
		if following.delimiter(depth) == 0 {
			return true
		}
	}
	return flankingNeutral(firstRune(nodes[index+1].Text))
}

// fusesRuns reports whether a text written under after, right after one written under before, is
// written behind one fused delimiter run: the marks of before past shared close and those of after
// past shared open, and the outermost of each, the last closed and the first opened, are written
// with the same delimiter character, which the parser reads as one run.
func fusesRuns(before, after inlineMarks, shared int) bool {
	return shared < len(before.marks) && shared < len(after.marks) && before.delimiter(shared) != 0 && before.delimiter(shared) == after.delimiter(shared)
}

// writtenWith reports whether every one of marks is written with the delimiter run of delimiter,
// so that the marks write one run of that character and nothing else.
func writtenWith(marks inlineMarks, from int, delimiter byte) bool {
	for depth := from; depth < len(marks.marks); depth++ {
		if marks.delimiter(depth) != delimiter {
			return false
		}
	}
	return true
}

// fusesBeforePunctuation reports whether the text nodes[index], written under next, ends right
// before a fused delimiter run (fusesRuns) that the text after it, written under following, opens
// with whitespace or punctuation after it: the next text's own first character, or the syntax of
// another mark opened inside the run. Such a run closes and opens only after whitespace or
// punctuation too (flankingFused).
func fusesBeforePunctuation(nodes []*Node, index int, next, following inlineMarks) bool {
	if index+1 >= len(nodes) || nodes[index+1].Type != "text" {
		return false
	}
	shared := sharedMarks(next.marks, following.marks)
	if !fusesRuns(next, following, shared) || !writtenWith(next, shared, next.delimiter(shared)) {
		return false
	}
	return !writtenWith(following, shared, next.delimiter(shared)) || flankingNeutral(firstRune(nodes[index+1].Text))
}

// delimiterRunAfter reports whether the markdown written right after the text nodes[index],
// written under next, begins with a delimiter run: the innermost mark the text closes there, or,
// where it closes none, the first mark the text after it, written under following, opens.
func delimiterRunAfter(nodes []*Node, index int, next, following inlineMarks) bool {
	if index+1 >= len(nodes) || nodes[index+1].Type != "text" {
		return adjacentDelimiter(next.marks) != 0
	}
	shared := sharedMarks(next.marks, following.marks)
	if shared < len(next.marks) {
		return adjacentDelimiter(next.marks) != 0
	}
	return shared < len(following.marks) && following.delimiter(shared) != 0
}

// opensLabel reports whether a `[` is written right after a text written under marks, the node
// after it, after, written under following, the two sharing shared marks from the outermost
// (sharedMarks): a footnote reference's after a text no mark closes after, or a link's opened
// before any other mark of following with none of marks closed.
func opensLabel(marks, following []Mark, shared int, after *Node) bool {
	if after.Type == "footnote_reference" {
		return len(marks) == 0
	}
	return shared == len(marks) && shared < len(following) && following[shared].Type == "link"
}

// wwwMayFollow reports whether the markdown written so far ends where the browser editor's engine,
// and Go with it, reads a www URL from bare text: at a line's head or after whitespace,
// punctuation or a symbol, where its tokenizer begins one (literalURLFollows) or its transform finds
// one in the decoded text (transformBoundary). After a letter or a digit neither reads one, so a www
// link is written as an explicit link there.
func (r *renderer) wwwMayFollow() bool {
	written := r.b.Bytes()
	if len(written) == 0 {
		return true
	}
	char, _ := utf8.DecodeLastRune(written)
	return transformBoundary(char)
}

// writeInlineRun writes nodes in spelling, reporting whether it fused two delimiter runs: closed a
// mark and at once opened one written with the same delimiter character, which the parser reads as
// one run.
//
// A text `<` the escape rules leave as it is (angleConstruct judges it within its own node) can
// still open an autolink or inline raw HTML with what the run writes after it, out to a `>` in a
// later node: the text after an address, which the readers split off from the text before it, or
// a link's syntax (`&lt;javascript:void(a@b.cc)>` written `<javascript:void([a@b.cc](mailto:a@b.cc))>`
// reads as one autolink to a `javascript:` address, `x &lt;!-- a@b.cc --> y` written
// `x <!-- [a@b.cc](mailto:a@b.cc) --> y` as one HTML comment). So the run is written, and where
// the markdown it wrote opens an autolink (autolinkAt) or raw HTML (rawHTMLScan) at such a `<`, it
// is written again with each of those escaped. That markdown reads back as no run that holds the
// `<` as text, so a run that reads back keeps its bytes; and escaping a `<` changes neither at
// another: an autolink stops at any `<`, and the backslash comes before a `<`, which no closer of
// raw HTML holds and a tag holds only inside a quoted value.
//
// A spelling that orders marks otherwise than as written is never kept once it fuses a delimiter
// run (runSpelling.discardsFused), so its writing is thrown away here and in the search
// (inlineWithEscapes) - except where the run's segments are recorded (runSegments), whose search
// reads each segment the writing fused nothing in back on its own, and except a spelling of
// finalResorts (flankingFused), which is kept fused, so the writing is finished.
func (r *renderer) writeInlineRun(nodes []*Node, prefix string, context inlineContext, spelling runSpelling) (fused bool) {
	from := r.b.Len()
	r.textFrom = from
	r.openers = r.openers[:0]
	r.markRuns = r.markRuns[:0]
	r.segments.reset(from)
	fused = r.writeInlineNodes(nodes, prefix, context, spelling)
	if r.err != nil || fused && spelling.discardsFused() && r.segments == nil {
		return fused
	}
	written := r.b.Bytes()
	var escaped []angleOpener
	html := rawHTMLScan{written: written, from: from, prefix: prefix}
	for _, opener := range r.openers {
		if written[opener.at] == '<' && (autolinkAt(written[opener.at+1:]) || html.opensAt(opener.at)) {
			escaped = append(escaped, opener)
		}
	}
	if len(escaped) == 0 {
		return fused
	}
	r.b.Truncate(from)
	r.escapedOpeners = escaped
	r.markRuns = r.markRuns[:0]
	r.segments.reset(from)
	fused = r.writeInlineNodes(nodes, prefix, context, spelling)
	r.escapedOpeners = nil
	return fused
}

// angleOpener is a text `<` written as it is: where it stands in the markdown, and the node and
// offset in its text it is written from.
type angleOpener struct {
	at     int
	node   *Node
	offset int
}

// autolinkAt reports whether markdown written after a `<` closes it into an autolink, as goldmark
// reads one and CommonMark defines it: an email address or a scheme and its URL, then the `>`.
// Neither holds whitespace, a control character, `<` or `>`, so only the bytes before the first of
// those are read, which a `<` after this one bounds.
func autolinkAt(after []byte) bool {
	end := 0
	for end < len(after) && after[end] > ' ' && after[end] != '<' && after[end] != '>' && after[end] != 0x7f {
		end++
	}
	if end == 0 || end == len(after) || after[end] != '>' {
		return false
	}
	address := after[:end]
	return util.FindURLIndex(address) == end || util.FindEmailIndex(address) == end
}

// rawHTMLParser is the package's inline raw HTML parser (inlineRawHTMLParser), which every reader
// of Parse's reads raw HTML with (inlineParsers), so the writer's scan and the readers read a
// comment, a processing instruction, a declaration, a CDATA section and a closing tag by the one
// parser; an open tag the scan matches against openTagPattern instead.
var rawHTMLParser = inlineRawHTMLParser{parser.NewRawHTMLParser()}

// openTagPattern is an open tag as CommonMark 0.31 and the browser editor's engine (micromark's
// html-text) read one, which is goldmark's pattern with CommonMark's unquoted attribute value: one
// that holds no space, tab, line ending, `"`, `'`, `=`, `<`, `>` or backtick, though it may hold a
// control character goldmark's does not. Every tag goldmark reads matches it.
var openTagPattern = regexp.MustCompile("^<[A-Za-z][A-Za-z0-9-]*" +
	`(?:[\r\n \t]+[a-zA-Z_:][a-zA-Z0-9:._-]*(?:[\r\n \t]*=[\r\n \t]*(?:[^"'=<>` + "`" + `\t\n\r ]+|'[^']*'|"[^"]*"))?)*` +
	`(?:[ \t]|(?:\r\n|\n){0,1})*/?>`)

// htmlEndUnasked and htmlEndNone are what a kind's entry in rawHTMLScan.ends holds beside the end
// of a construct: before any ask of that kind, and where the last ask found no closer. The end of
// a construct is never 0.
const (
	htmlEndUnasked = 0
	htmlEndNone    = -1
)

// rawHTMLScan reports whether the markdown a run wrote, from its start at from to the end of
// written, opens inline raw HTML at each text `<` (opensAt), in the order they are written, as
// either goldmark (rawHTMLParser) or the browser editor's engine would read it: an escaped `<`
// reads as text in both, so one that only one of them reads as raw HTML is escaped too. goldmark
// reads less as raw HTML than CommonMark 0.31 and the engine do, so it is asked only for a closing
// tag, a comment, a processing instruction and a CDATA section, which it reads as they do or
// more; an open tag is matched against CommonMark's (openTagPattern), and a declaration, `<!` and
// any ASCII letter where goldmark reads one only after an uppercase letter, is read by the parser
// the readers read one with. It reads the run's lines as the readers do, each later line without
// the prefix written after the line feed (as readsBackUnder takes it off), so a `>` of a quote
// marker closes nothing.
//
// An open or closing tag reads past a `<` only inside a quoted attribute value, which ends at the
// next quote of its kind, so no more than one asked tag is read at any byte per kind of quote, and
// one outside both. A comment, processing instruction, declaration or CDATA section ends at the
// first of its closer (`-->`, `?>`, `>`, `]]>`) after its `<`, which is searched for out to the
// run's end, so one is asked only where the last of its kind asked does not answer for it: a
// later `<` of that kind before the end of the construct that one found ends at the same closer,
// and none after one that found no closer finds one. The scan passes its own counted reader to
// parseWalk so the parser does not have to allocate one for each ask. Each byte is read for at
// most one of each kind, and the run's scan is linear.
type rawHTMLScan struct {
	written []byte
	from    int
	prefix  string
	// lines are the run's lines the reader reads, made at the first ask, the run's lines being
	// one block to the parser; line is the one the last `<` asked about is on.
	lines  text.Segments
	reader walkedLines
	line   int
	// ends is, for each kind rawHTMLCloser tells apart, where the construct its last ask found
	// ends, htmlEndNone where that ask found none, and htmlEndUnasked before any ask.
	ends [htmlCloserKinds]int
}

// opensAt reports whether the markdown written from the `<` at at reads as inline raw HTML to
// goldmark or to the engine; at is after the `<` asked about before.
func (s *rawHTMLScan) opensAt(at int) bool {
	if at+1 >= len(s.written) || !opensAngleConstruct(s.written[at+1]) {
		return false
	}
	if s.reader.Reader == nil {
		s.readLines()
	}
	for s.lines.At(s.line).Stop <= at {
		s.line++
	}
	s.reader.SetPosition(s.line, text.NewSegment(at, s.lines.At(s.line).Stop))
	line, _ := s.reader.Reader.PeekLine()
	kind := rawHTMLCloser(line)
	if kind != htmlNoCloser {
		switch end := s.ends[kind]; {
		case end == htmlEndNone:
			return false
		case end != htmlEndUnasked && at < end:
			// The `<` is before that construct's closer, which holds no `<`.
			return true
		}
	}
	if isASCIILetter(s.written[at+1]) {
		return s.reader.Match(openTagPattern)
	}
	html := rawHTMLParser.parseWalk(nil, &s.reader, nil, kind)
	if kind != htmlNoCloser {
		s.ends[kind] = htmlEndNone
		if html != nil {
			segments := html.(*ast.RawHTML).Segments
			s.ends[kind] = segments.At(segments.Len() - 1).Stop
		}
	}
	return html != nil
}

// readLines makes the run's lines and a reader over them.
func (s *rawHTMLScan) readLines() {
	for start := s.from; start < len(s.written); {
		stop, next := blockLine(s.written, start, s.prefix)
		s.lines.Append(text.NewSegment(start, stop))
		start = next
	}
	s.reader.Reader = text.NewBlockReader(s.written, &s.lines)
}

// blockLine is the line of written that starts at start: where it stops, after its line feed or
// at the end of written, and where the next line's own content begins, past the prefix the
// textblock's later lines are written behind, or past that prefix with its trailing spaces trimmed,
// which the line a trailing line feed opens is written behind (writeInlineText). Both readers of a
// run's lines take that prefix off this way, since the readers read the run without it
// (readsBackUnder, rawHTMLScan).
func blockLine(written []byte, start int, prefix string) (stop, next int) {
	end := bytes.IndexByte(written[start:], '\n')
	if end < 0 {
		return len(written), len(written)
	}
	stop = start + end + 1
	next = stop
	if len(written)-next >= len(prefix) && string(written[next:next+len(prefix)]) == prefix {
		next += len(prefix)
	} else if markers := strings.TrimRight(prefix, " "); len(written)-next >= len(markers) &&
		string(written[next:next+len(markers)]) == markers {
		next += len(markers)
	}
	return stop, next
}

// escapesOpener reports whether the text `<` at offset in node is the next of the openers the run's
// writing escapes (writeInlineRun), which the writing reaches in the order it recorded them.
func (r *renderer) escapesOpener(node *Node, offset int) bool {
	if len(r.escapedOpeners) == 0 || r.escapedOpeners[0].node != node || r.escapedOpeners[0].offset != offset {
		return false
	}
	r.escapedOpeners = r.escapedOpeners[1:]
	return true
}

// writeInlineNodes writes nodes in spelling for writeInlineRun, recording each text `<` it writes
// as it is (angleOpener).
func (r *renderer) writeInlineNodes(nodes []*Node, prefix string, context inlineContext, spelling runSpelling) (fused bool) {
	escapePipes := context.tableCell
	r.htmlLine = 0
	r.firstLineHTML = context.firstLineHTML
	r.firstLineUnguarded = context.firstLineUnguarded
	var active inlineMarks
	// All space predicates share answers within this writing, including lookahead, lookbehind
	// and the bareHere loop. A retry by writeInlineRun starts a fresh set of answers.
	spaces := inlineSpaceAnswers{nodes: nodes, ends: r.runEnds}
	// closeActive closes the marks of active from depth from on, innermost first, and reports
	// whether it closed one written with `_`.
	closeActive := func(from int) (underscore bool) {
		for depth := len(active.marks) - 1; depth >= from; depth-- {
			if active.delimiter(depth) == '_' {
				underscore = true
				r.writeSyntax(underscoreMark(active.marks[depth]))
			} else {
				r.closeInlineMark(active.marks[depth], escapePipes)
			}
		}
		return underscore
	}
	// Text transitions record the closing and opening syntax together; other nodes close it all.
	// With no mark open it writes nothing and records no run.
	closeAll := func() {
		if len(active.marks) == 0 {
			return
		}
		from := r.b.Len()
		closeActive(0)
		r.recordMarkRuns(from, r.b.Len())
	}
	position := inlinePosition{atLineStart: context.startsLine, atTextStart: true}
	segment := 0
	for index, n := range nodes {
		if r.err != nil {
			return fused
		}
		switch n.Type {
		case "text":
			cuts := r.segments.cutsIn(index, segment)
			first := r.segments.spellingOf(segment, spelling)
			spelling = r.segments.spellingOf(segment+len(cuts), spelling)
			textSegment := segment
			segment += len(cuts)
			wwwBare := !spelling.angleURLs
			// A www link is written bare only where the character written before it is one a www
			// URL may follow (wwwMayFollow); elsewhere its marks are written again with the link.
			// Every delimiter a mark closes or opens with ends in punctuation, a symbol or a space,
			// which a www URL may follow, so the link is written again only where no mark closed or
			// opened before it: the first writing wrote nothing and changed no state to take back.
			bareHere := wwwBare
			marks := visibleMarks(n.Marks)
			var next, following inlineMarks
			var common, after int
			var flankFirst bool
			for {
				orderedNext, orderedFollowing := orderMarks(active.marks, spelledMarks(n, escapePipes, bareHere, spelling), nodes, index, escapePipes, wwwBare, spelling)
				next, following = inlineMarksOf(orderedNext), inlineMarks{marks: orderedFollowing}
				common = sharedMarks(active.marks, next.marks)
				spaces.chooseDelimiters(&next, active, common, index, following.marks, !spelling.starredSpaces)
				after = sharedMarks(next.marks, following.marks)
				// The marks the next text shares with this one keep their delimiters, and a mark
				// it opens is chosen as that text will choose it, for the flanking checks of the run
				// between the two (opensBeforePunctuation, fusesBeforePunctuation, delimiterRunAfter),
				// which only a spelling with flanking, flankingFused or flankingAll makes. Those
				// checks alone read following's delimiters, so they are set here alone.
				if spelling.flanking || spelling.flankingFused || spelling.flankingAll {
					following = inlineMarksOf(orderedFollowing)
					spaced := !spelling.starredSpaces && index+1 < len(nodes) && after < len(following.marks) && spaces.hasSpaceOnlyDelimiter(index+1)
					var afterFollowing []Mark
					if spaced {
						_, afterFollowing = orderMarks(next.marks, orderedFollowing, nodes, index+1, escapePipes, wwwBare, spelling)
					}
					spaces.chooseDelimiters(&following, next, after, index+1, afterFollowing, spaced)
				}
				marksFrom := r.b.Len()
				closedUnderscore := closeActive(common)
				closed := r.b.Len()
				if fusesRuns(active, next, common) {
					fused = true
					r.segments.fuse(textSegment)
				}
				// A delimiter run the marks just closed, with nothing opened after it, stands
				// before this text's first character.
				afterRun := len(active.marks) != common && len(next.marks) == common && first.flanking ||
					fusesRuns(active, next, common) && writtenWith(next, common, next.delimiter(common)) && first.flankingFused
				// The last two cases write a first character past U+FFFF as a reference
				// (hasSpaceOnlyDelimiter, closesBeforeAstralPunctuation), so only such a character
				// asks them.
				flankFirst = (len(next.marks) == common && closedUnderscore || afterRun && r.closesAfterPunctuation()) && !flankingNeutral(firstRune(n.Text)) ||
					firstRune(n.Text) > 0xffff && (index > 0 && spaces.hasSpaceOnlyDelimiter(index-1) || r.closesBeforeAstralPunctuation(index, active, next, common, &spaces))
				for depth := common; depth < len(next.marks); depth++ {
					mark := next.marks[depth]
					if next.delimiter(depth) == '_' {
						r.writeSyntax(underscoreMark(mark))
					} else {
						r.openInlineMark(mark, nodes, index, spelling.codeAlone)
					}
				}
				r.recordMarkRuns(marksFrom, closed)
				wroteRun := r.b.Len() > marksFrom && (r.endsWith('*') || r.endsWith('~'))
				flankFirst = flankFirst || first.flankingAll && wroteRun && !flankingNeutral(firstRune(n.Text))
				if position.atLineStart && (len(active.marks) != common || len(next.marks) != common) {
					position.afterMarker = true
				}
				if !bareHere || !isBareWWWLink(n, marks, escapePipes) || r.wwwMayFollow() {
					break
				}
				bareHere = false
			}
			// An email link the spelling writes as its address is text outside a link to the escapes.
			hasLink := containsMark(marks, "link") && !(spelling.bareEmails && isBareEmailLink(n, marks))
			active = next
			if isAngleURLLink(n, marks, escapePipes) || spelling.angleURLs && isBareURLLink(n, marks, escapePipes) {
				// An autolink's text is literal to both parsers, so it takes no escape.
				r.writeSyntax("<" + n.Text + ">")
				position.atLineStart, position.atTextStart, position.afterMarker = false, false, false
				continue
			}
			// bareURL reports whether this text is a URL the tokenizer reads whole, which is
			// written as its bytes unless the spelling writes it as text with its scheme colon
			// escaped (bareURLColons): the tokenizer then reads no URL there, so a delimiter run
			// written after it stays a delimiter run rather than being read on into the URL, and
			// the transform, which reads the decoded text, links the URL again.
			bareURL := isBareURLLink(n, marks, escapePipes) && literalLength(n.Text) != 0
			if bareURL && !spelling.bareURLColons || bareHere && isBareWWWLink(n, marks, escapePipes) {
				// The tokenizer reads a bare URL's bytes as they are written, a backslash among
				// them, so its text takes no escape either. A www URL begins only after some
				// characters; where its run does not read back, the angleURLs spelling writes it as
				// an explicit link.
				r.writeSyntax(n.Text)
				position.atLineStart, position.atTextStart, position.afterMarker = false, false, false
				continue
			}
			beforeRun := spelling.flanking && opensBeforePunctuation(nodes, index, next, following) ||
				spelling.flankingFused && fusesBeforePunctuation(nodes, index, next, following) ||
				spelling.flankingAll && delimiterRunAfter(nodes, index, next, following)
			flankLast := beforeRun && !flankingNeutral(lastRune(n.Text)) ||
				index+1 < len(nodes) && lastRune(n.Text) > 0xffff && spaces.hasSpaceOnlyDelimiter(index+1)
			// The brackets rule follows the marks actually written, not hasLink: an autolink's
			// link mark is stripped above. The verdict itself was taken when the link opened.
			label := labelBracketsNone
			if containsMark(next.marks, "link") {
				label = r.labelBrackets
			}
			text := escapeContext{
				footnoteLabels: r.footnoteLabels,
				tableCell:      escapePipes,
				label:          label,
				followed:       index+1 < len(nodes) || len(next.marks) > 0,
				beforeLabel:    index+1 < len(nodes) && opensLabel(next.marks, following.marks, after, nodes[index+1]),
				heading:        context.heading,
				paragraph:      context.paragraph,
				marked:         len(next.marks) > 0,
				opener:         adjacentDelimiter(next.marks[common:]),
				closer:         adjacentDelimiter(next.marks[after:]),
				flankFirst:     flankFirst,
				flankLast:      flankLast,
				cuts:           cuts,
				segment:        textSegment,
			}
			text.spell(first, hasLink, bareURL)
			r.writeInlineText(n, &position, prefix, text)
		case "hardbreak":
			closeAll()
			active = inlineMarks{}
			// A hard break is a backslash or two spaces before the newline. After text that
			// already ends in a backslash the first form reads as one escaped backslash and a
			// soft break, losing the line break, so the break is written as two spaces there.
			if r.endsWith('\\') {
				r.writeSyntax("  ")
			} else {
				r.writeSyntax("\\")
			}
			r.endLine(true)
			r.writeSyntax("\n" + prefix)
			// Inline HTML right after the break stands at the start of the next line, where HTML
			// on which a reader opens a block of HTML ends the paragraph: the browser editor's
			// parser where micromark opens one, and Go's reader, which keeps goldmark's block
			// parser, where goldmark does as well, and Go's reader refuses either block
			// (ErrBlockHTML). Whether one opens can turn on the whole line, the text after the HTML
			// included: goldmark opens one on `<meta\ta="b">` alone on its line and none on it
			// before more text. So the line is written as it is and judged once it ends
			// (indentHTMLLine): where Go's reader refuses it, it is written four columns past the
			// paragraph's content, where no block opens and the indented code the line would be
			// cannot interrupt a paragraph, so the line stays the paragraph's and both readers take
			// the spaces off it. HTML on which neither reader opens a block, such as `<i>`, stands
			// at the line's start. The browser editor's writer spells the break so too
			// (packages/proof-editor/src/hard-break-before-html.ts). The line is judged only where
			// breakLineHTML holds the HTML: in a paragraph outside a table cell or in a heading of
			// level 1 or 2, which is written setext, its lines as a paragraph's, after a hard break
			// node, which a line feed in text the tree holds is not (writtenLineBreaks).
			if index+1 < len(nodes) && nodes[index+1].Type == "html" && r.breakLineHTML[nodes[index+1]] {
				r.htmlLineAt = r.b.Len()
			}
			position = inlinePosition{atLineStart: true, atTextStart: true, afterLine: true}
		case "image":
			closeAll()
			active = inlineMarks{}
			image := attrsOf[ImageAttrs](n.Attrs.Core)
			src, alt, title := image.Src.Value(), image.Alt.Value(), image.Title.Value()
			r.writeSyntax("![" + imageAlt(alt, context) + "](" + escapeImageSource(src, escapePipes) + titleSuffix(title, escapePipes) + ")")
			position.atLineStart, position.atTextStart = false, false
		case "html":
			closeAll()
			active = inlineMarks{}
			value := attrsOf[HTMLAttrs](n.Attrs.Core).Value.Value()
			r.writeInlineHTML(escapeTableHTMLPipes(value, escapePipes), prefix, r.breakLineHTML[n])
			position.atLineStart, position.atTextStart = false, false
		case "footnote_reference":
			closeAll()
			active = inlineMarks{}
			label := attrsOf[FootnoteAttrs](n.Attrs.Core).Label.Value()
			r.writeSyntax("[^" + escapeFootnoteLabel(label) + "]")
			position.atLineStart, position.atTextStart = false, false
		default:
			r.err = fmt.Errorf("%w: cannot render inline %q", ErrSchema, n.Type)
		}
	}
	closeAll()
	r.endLine(false)
	return fused
}

// underscoreMark is the alternate attention spelling, with no string allocation.
func underscoreMark(mark Mark) string {
	if mark.Type == "strong" {
		return "__"
	}
	return "_"
}

// inlineSpaceAnswers belongs to one writeInlineNodes call. The touching interval avoids a scan
// per emoji; the walk memo avoids a span walk per whitespace text for all three spaceOnlyMark callers.
// Nodes and runEnds stay unchanged during that writing.
type inlineSpaceAnswers struct {
	nodes    []*Node
	ends     runEnds
	touching touchingRun
	// A node's slots are its own marks followed by its runEnds marks. Offsets and walks are
	// allocated on the first walk through whitespace, never for a nonblank-only walk.
	offsets []int
	walks   []spaceOnlyWalks
}

type spaceOnlyWalkAnswer uint8

const (
	spaceWalkUnasked spaceOnlyWalkAnswer = iota
	spaceWalkBlank
	spaceWalkOther
)

type spaceOnlyWalks struct {
	before, after spaceOnlyWalkAnswer
}

// prepareWalks allocates one flat memo for this writing, with no allocation per node or query.
func (spaces *inlineSpaceAnswers) prepareWalks() {
	if spaces.offsets != nil {
		return
	}
	spaces.offsets = make([]int, len(spaces.nodes))
	slots := 0
	for index, node := range spaces.nodes {
		spaces.offsets[index] = slots
		slots += len(node.Marks) + len(spaces.ends[node])
	}
	spaces.walks = make([]spaceOnlyWalks, slots)
}

// markSlot uses the same identity as containsSameMark, including attributes, not just mark type.
// Only a backward walk accepts runEnds. Duplicate equal marks always select the first slot.
func (spaces *inlineSpaceAnswers) markSlot(index int, mark Mark, backward bool) int {
	node := spaces.nodes[index]
	for slot, held := range node.Marks {
		if sameMark(held, mark) {
			return slot
		}
	}
	if backward {
		for slot, held := range spaces.ends[node] {
			if sameMark(held, mark) {
				return len(node.Marks) + slot
			}
		}
	}
	return -1
}

func (spaces *inlineSpaceAnswers) walkAnswer(index, slot, direction int) *spaceOnlyWalkAnswer {
	walk := &spaces.walks[spaces.offsets[index]+slot]
	if direction < 0 {
		return &walk.before
	}
	return &walk.after
}

// spaceOnlyWalk is spaceOnlyMark's walk in one direction: -1 accepts own marks or runEnds, and +1
// accepts own marks alone. It stops at a missing mark, a nonblank node or an answer already known
// in that direction. Every blank slot passed has that same answer, which the fill loop after the
// walk writes into each. Each slot is filled once per direction, regardless of query order; later
// lookups, including a touching-run scan before or after lookahead, stop at the memo.
func (spaces *inlineSpaceAnswers) spaceOnlyWalk(index int, mark Mark, direction int) bool {
	at := index
	answer := spaceWalkBlank
	for at >= 0 && at < len(spaces.nodes) {
		slot := spaces.markSlot(at, mark, direction < 0)
		if slot < 0 {
			break
		}
		if spaces.offsets != nil {
			if known := *spaces.walkAnswer(at, slot, direction); known != spaceWalkUnasked {
				answer = known
				break
			}
		}
		node := spaces.nodes[at]
		if node.Type != "text" || node.Text == "" || !blankText(node.Text) {
			answer = spaceWalkOther
			break
		}
		spaces.prepareWalks()
		at += direction
	}
	for fill := index; fill != at; fill += direction {
		slot := spaces.markSlot(fill, mark, direction < 0)
		*spaces.walkAnswer(fill, slot, direction) = answer
	}
	return answer == spaceWalkBlank
}

// spaceOnlyMark reports whether the whole contiguous span of mark around nodes[index] holds
// only spaces or tabs, including texts carrying other marks inside it. It stops at the first
// node of the span that holds anything else, on either side of nodes[index]. A text before
// nodes[index] that asWritten merged from runs whose markers differ carries the first run's
// marks, and its end, which touches the text after it, the last run's (runEnds): mark continues
// into it where either holds mark, as where the stored tree's last run holds the mark it carries
// on into a space.
func (spaces *inlineSpaceAnswers) spaceOnlyMark(index int, mark Mark) bool {
	return spaces.spaceOnlyWalk(index-1, mark, -1) && spaces.spaceOnlyWalk(index, mark, 1)
}

// hasSpaceOnlyDelimiter identifies the neighbour whose encoded whitespace requires punctuation
// outside its delimiter too. An astral neighbour is encoded whole because the browser's flanking
// check otherwise classifies just one UTF-16 unit, unlike Go's rune-based check.
func (spaces *inlineSpaceAnswers) hasSpaceOnlyDelimiter(index int) bool {
	for _, mark := range spaces.nodes[index].Marks {
		if markDelimiter(mark) != 0 && spaces.spaceOnlyMark(index, mark) {
			return true
		}
	}
	return false
}

// touchingRun keeps the last interval and spaceOnlyText answer that writeInlineNodes asked for.
// first is inclusive and end exclusive; the zero value holds no node. Nodes and runEnds do not
// change during a writing, so every index in the interval has the same answer.
type touchingRun struct {
	first, end int
	holds      bool
}

// touchingMarksHoldSpaceOnlyText reports whether the run of touching marked texts around
// nodes[index] holds a text of spaces or tabs alone (spaceOnlyText): the adjacent texts each under
// a strong, emphasis or strikethrough mark, nodes[index] among them, with no unmarked text and no
// other node between them. spaces belongs to this writeInlineNodes call. An index inside its
// touching bounds reuses that answer; an index outside them classifies the next interval.
// Lookups advance through the node slice; a repeat at the same index in the bareHere loop reads
// the same interval. A writeInlineRun retry is a new writing, with fresh interval and span answers.
func (spaces *inlineSpaceAnswers) touchingMarksHoldSpaceOnlyText(index int) bool {
	nodes, touching := spaces.nodes, &spaces.touching
	if touching.first <= index && index < touching.end {
		return touching.holds
	}
	marked := func(at int) bool {
		return nodes[at].Type == "text" && hasDelimiterMark(nodes[at].Marks)
	}
	if !marked(index) {
		return false
	}
	first, end := index, index+1
	for first > 0 && marked(first-1) {
		first--
	}
	for end < len(nodes) && marked(end) {
		end++
	}
	holds := false
	for at := first; at < end && !holds; at++ {
		holds = spaces.spaceOnlyText(at)
	}
	*touching = touchingRun{first: first, end: end, holds: holds}
	return holds
}

// spaceOnlyText reports whether nodes[index] is a text of spaces or tabs alone that one of its
// marks holds alone (spaceOnlyMark), or that stands first or last in the run of one of its marks
// beside a node that carries a mark it lacks. These are the whole-mark and beside-another-mark
// tests of the space-only-text shape that gen/compare-writers.ts takes out of a block
// (neutralizeSpaces), so a space between words inside all its marks' runs is not one. The node
// before nodes[index] touches it with its end, which carries the last run's marks where asWritten
// merged it from runs whose markers differ (runEnds).
func (spaces *inlineSpaceAnswers) spaceOnlyText(index int) bool {
	nodes := spaces.nodes
	node := nodes[index]
	if node.Type != "text" || node.Text == "" || !blankText(node.Text) {
		return false
	}
	var before, after []Mark
	if index > 0 {
		before = nodes[index-1].Marks
		if end, merged := spaces.ends[nodes[index-1]]; merged {
			before = end
		}
	}
	if index+1 < len(nodes) {
		after = nodes[index+1].Marks
	}
	beside := carriesOtherMark(before, node.Marks) || carriesOtherMark(after, node.Marks)
	for _, mark := range node.Marks {
		if spaces.spaceOnlyMark(index, mark) || beside && (!containsSameMark(before, mark) || !containsSameMark(after, mark)) {
			return true
		}
	}
	return false
}

// carriesOtherMark reports whether marks holds a mark that held does not.
func carriesOtherMark(marks, held []Mark) bool {
	for _, mark := range marks {
		if !containsSameMark(held, mark) {
			return true
		}
	}
	return false
}

// closesBeforeAstralPunctuation reports whether the text nodes[index] begins with a character past
// U+FFFF that Go's reader counts as punctuation, such as an emoji or a flag, right after a
// delimiter run that closes marks of active past common with whitespace or punctuation before it
// (closesAfterPunctuation), where no mark of next past common opens with another delimiter between
// the run and the character, inside a run of touching marked texts that holds a text of spaces or
// tabs alone (touchingMarksHoldSpaceOnlyText). Go's reader lets the run close before the
// character. The browser reads one UTF-16 unit of it, which its flanking check counts as neither
// whitespace nor punctuation, so the run cannot close there unless a `*`, `_` or `~` stands before
// it, beside which micromark lets a run close. Written as one character reference, the character
// is punctuation to both readers. An italic over a space and the bold text after it is one such
// run: it is closed after the space and opened again inside the bold, and though the italic's
// whole span holds more than spaces (spaceOnlyMark), the space begins the italic's run beside the
// bold text, which carries a mark it lacks (spaceOnlyText). The rule reaches only a run that holds
// such a text, as gen/compare-writers.ts's space-only-text shape counts one: in a run of marks
// that all hold words, such as bold `!` and an italic emoji, or one whose only space stands
// between words inside all its marks' runs, the character is written as itself. spaces keeps the
// interval and mark-span answers for this writing (inlineSpaceAnswers).
func (r *renderer) closesBeforeAstralPunctuation(index int, active, next inlineMarks, common int, spaces *inlineSpaceAnswers) bool {
	first := firstRune(spaces.nodes[index].Text)
	if first <= 0xffff || !flankingNeutral(first) || common == len(active.marks) || !r.closesAfterPunctuation() {
		return false
	}
	written := r.b.Bytes()
	run := written[len(written)-1]
	start := len(written) - 1
	for start > 0 && written[start-1] == run {
		start--
	}
	if start > 0 && (written[start-1] == '*' || written[start-1] == '_' || written[start-1] == '~') {
		return false
	}
	return writtenWith(next, common, run) && spaces.touchingMarksHoldSpaceOnlyText(index)
}

// endLine judges the line just written when its text began with a lineCandidate: the character is
// escaped when the parser reads the line, markers and hard break included, as something other than
// it reads with the character escaped (lineReadsAsText), or when it is a `<` the engine opens an
// HTML block at (htmlBlockStart), as written out to the line's end across the run's later nodes,
// which goldmark can read as a paragraph. A lone `:::` at the prefix of the typed block around it
// closes that block, which the line read on its own cannot show. A line the textblock goes on past,
// at a line ending in its text or a hard break (continues), is judged with a line of text after
// it: a task marker opens a list item only where the paragraph goes on. A paragraph's colon is
// escaped, too, where the browser editor's reading refuses its line (refusedByTheBrowserReading).
// A line inline HTML opens after a hard break is judged first, as a whole (indentHTMLLine), and so
// is the first line of a run that opens with an html node an empty link keeps (keepFirstLineHTML).
// A line right after a line of inline HTML that needs the paragraph above it (htmlLine) is read
// after that line as written, in its containers, behind a paragraph line no table heads
// (htmlProbeHead): that line may stand four columns in or continue its containers lazily, which no
// reading of the lines without their containers' prefix keeps.
func (r *renderer) endLine(continues bool) {
	r.endHTMLLine()
	candidate := r.heldLineStart
	if candidate == nil {
		return
	}
	r.heldLineStart = nil
	written := r.b.Bytes()
	lineFrom := markdownLineStart(written, candidate.at)
	line := string(written[lineFrom:])
	width := utf8.RuneLen(candidate.char)
	escape := escaped(candidate.char)
	refused := candidate.paragraph && candidate.char == ':' && r.refusedByTheBrowserReading(written, lineFrom, candidate)
	if !refused && (!candidate.closesTyped || !closesTypedBlock(line, candidate.prefix)) {
		readFrom, before := lineFrom, ""
		if candidate.afterLine && lineFrom > 0 {
			readFrom = markdownLineStart(written, lineFrom-1)
			before = string(written[readFrom:lineFrom])
		}
		offset := candidate.at - lineFrom
		judged, rewritten := line, line[:offset]+escape+line[offset+width:]
		if continues {
			judged, rewritten = judged+"\nx", rewritten+"\nx"
		}
		htmlBlock := candidate.char == '<' && candidate.firstOnLine && htmlBlockStart(line[offset:], candidate.afterLine)
		var reads bool
		switch {
		case htmlBlock:
		case readFrom != lineFrom && readFrom == r.htmlLine && r.htmlLine > 0:
			head := r.htmlProbeHead() + "\n" + before
			reads = slices.Equal(blockKinds(head+judged), blockKinds(head+rewritten))
		default:
			var footnote string
			if readFrom == r.footnoteLineAt && r.footnoteLabel != "" {
				footnote = r.footnoteLabel
			}
			reads = lineReadsAsText(before, judged, rewritten, candidate.prefix, footnote)
		}
		if reads {
			return
		}
	}
	tail := line[candidate.at-lineFrom+width:]
	r.b.Truncate(candidate.at)
	r.b.WriteString(escape)
	r.b.WriteString(tail)
	r.shiftOffsets(candidate.at, len(escape)-width)
}

// shiftOffsets moves by bytes each offset the inline run being written recorded past after - a
// text `<` written as it is (openers), a delimiter run beside a text (markRuns) and a cut of a run
// whose segments are recorded (runSegments.shift) - where the writer wrote by more bytes at after.
// Each is recorded in the order it is written, so those past after are the last ones recorded.
func (r *renderer) shiftOffsets(after, by int) {
	for index := len(r.openers) - 1; index >= 0 && r.openers[index].at > after; index-- {
		r.openers[index].at += by
	}
	for index := len(r.markRuns) - 1; index >= 0 && r.markRuns[index].start > after; index-- {
		r.markRuns[index].start += by
		r.markRuns[index].end += by
	}
	r.segments.shift(after, by)
}

// refusedByTheBrowserReading reports whether Go's reading of a paragraph line as the browser
// editor's parser reads it refuses the line just written, whose text the held colon at
// candidate.at opens past the whitespace before it (paragraphDirectiveReason, browserLineReason).
// That reading reads a paragraph's first line from where the paragraph's text starts, and a later
// line from its start, a quote's marker included. To that reading a task item's paragraph's text
// starts with the item's checkbox, which opens no directive, so a candidate on the first line, the
// one the checkbox stands on, is never refused.
func (r *renderer) refusedByTheBrowserReading(written []byte, lineFrom int, candidate *lineCandidate) bool {
	readFrom := lineFrom
	if !candidate.afterLine {
		if r.checkboxEnd > lineFrom {
			return false
		}
		readFrom = r.textFrom
	}
	opening := bytes.TrimLeftFunc(written[readFrom:], jsWhitespace)
	if len(written)-len(opening) != candidate.at {
		return false
	}
	_, refused := browserLineReason(string(opening))
	return refused
}

func (r *renderer) openInlineMark(mark Mark, nodes []*Node, index int, alone bool) {
	if mark.Type == "link" {
		r.labelBrackets = linkLabelBrackets(linkLabel(nodes, index, mark))
	}
	if mark.Type != "inlineCode" {
		r.writeSyntax(openMark(mark))
		return
	}
	if alone {
		nodes, index = nodes[index:index+1], 0
	}
	r.inlineCodeFence, r.inlineCodePadded = inlineCodeFence(nodes, index)
	r.writeSyntax(r.inlineCodeFence)
	if r.inlineCodePadded {
		r.writeSyntax(" ")
	}
}

func (r *renderer) closeInlineMark(mark Mark, escapePipes bool) {
	if mark.Type != "inlineCode" {
		r.writeSyntax(closeMark(mark, escapePipes))
		return
	}
	if r.inlineCodePadded {
		r.writeSyntax(" ")
	}
	r.writeSyntax(r.inlineCodeFence)
	r.inlineCodeFence = ""
	r.inlineCodePadded = false
}

func inlineCodeFence(nodes []*Node, index int) (string, bool) {
	var content strings.Builder
	for _, node := range nodes[index:] {
		if node.Type != "text" || !HasMark(node, "inlineCode") {
			break
		}
		content.WriteString(node.Text)
	}
	value := content.String()
	return strings.Repeat("`", longestRun(value, '`')+1), inlineCodePadding(value)
}

// inlineCodePadding reports whether a code span's text is written with a space inside each
// backtick fence: text that begins or ends with a backtick, and text the parser would take a
// space or a line ending off each end of (codeSpanPadded).
func inlineCodePadding(value string) bool {
	if strings.HasPrefix(value, "`") || strings.HasSuffix(value, "`") {
		return true
	}
	return codeSpanPadded(value)
}

// takesCodeLineIndent reports whether the containers around a code span would take columns off the
// whitespace its later line, the first of rest, opens with, were the line written as it is, without
// their prefix, as it is everywhere else: outermost first, each list item and footnote definition
// takes its own columns while that whitespace reaches them, until a quote, which the line does not
// continue, so the rest of the line is the paragraph's, whitespace and all. Where one would, the
// line is written behind the prefix, which the containers take instead.
func (r *renderer) takesCodeLineIndent(rest string) bool {
	whitespace := len(rest) - len(strings.TrimLeft(rest, " \t"))
	columns, taken, from := columnOf([]byte(rest[:whitespace])), 0, 0
	for _, container := range r.scopes {
		width := len(container.prefix) - from
		from = len(container.prefix)
		switch container.node.Type {
		case "blockquote":
			return taken > 0
		case "list_item", "footnote_definition":
			if columns-taken < width {
				return taken > 0
			}
			taken += width
		}
	}
	return taken > 0
}

// codeLineOpensHTML reports whether a code span's later line, the first of rest, holds one
// complete HTML tag and nothing else, which written without its containers' prefix would be a
// lazy continuation line holding a block of HTML of kind 7 (htmlFlowKind). CommonMark lets no
// block of that kind interrupt a paragraph, and goldmark and the browser editor's copy of the
// construct both obey that on a lazy line as on any other
// (packages/proof-editor/src/html-flow.ts), so either reader reads the line as the paragraph's
// and the code's with the prefix or without it. Upstream micromark opens a block there, as the
// browser's engine did before this change, and such a reader ends the paragraph, the containers
// around it and the code with it: writing the prefix makes the stored bytes read the same there
// too, at no cost here, since the containers take the prefix off the code's text again. A line
// the span's closing backticks end holds them after the tag, which opens no block.
func codeLineOpensHTML(rest string) bool {
	line, _, whole := strings.Cut(rest, "\n")
	if !whole || !strings.HasPrefix(strings.TrimLeft(line, " \t"), "<") {
		return false
	}
	return htmlFlowKind(line, 0) == ast.HTMLBlockType7
}

func (r *renderer) writeSyntax(value string) {
	r.b.WriteString(value)
}

func (r *renderer) endsWith(char byte) bool {
	rendered := r.b.Bytes()
	return len(rendered) > 0 && rendered[len(rendered)-1] == char
}

func (r *renderer) writeText(value string) {
	r.b.WriteString(value)
}

// leadingMarkReference is what the renderer writes for a U+FEFF of a text where it would be the
// rendering's first character (writeInlineText): a character reference, which a whole text's
// reader reads as the character, where it drops a U+FEFF written as itself.
const leadingMarkReference = "&#xFEFF;"

func (r *renderer) writeInlineText(node *Node, position *inlinePosition, prefix string, context escapeContext) {
	if HasMark(node, "inlineCode") {
		// A code span's text is written as it is; a line feed in it still ends a line. In a table
		// cell each pipe is written `\|`, which both parsers read back as the code's pipe. Code
		// holding an odd run of backslashes before a pipe has no spelling there, and tableRow takes
		// each such pipe out of the code before it reaches here (codePipesOutOfCode).
		value := escapeTablePipes(node.Text, context.tableCell)
		endsLine := false
		for {
			lineEnd := strings.IndexByte(value, '\n')
			if lineEnd < 0 {
				break
			}
			r.writeText(value[:lineEnd])
			r.endLine(true)
			r.writeText(value[lineEnd : lineEnd+1])
			value = value[lineEnd+1:]
			if r.takesCodeLineIndent(value) || codeLineOpensHTML(value) {
				r.writeSyntax(prefix)
			}
			endsLine, position.afterLine = value == "", true
		}
		r.writeText(value)
		position.atLineStart = endsLine
		position.atTextStart = position.atLineStart
		return
	}

	value := node.Text
	context.scan = newForwardScan(value)
	segmentStart := 0
	lineStart, textLineStart := -1, -1
	if position.atLineStart {
		lineStart = 0
	}
	if position.atTextStart {
		textLineStart = 0
	}
	for byteOffset, char := range value {
		if len(context.cuts) > 0 && context.cuts[0].offset == byteOffset {
			context.segment++
			r.segments.cutAt(r.b.Len()+byteOffset-segmentStart, context.segment, &context)
			context.cuts = context.cuts[1:]
		}
		width := utf8.RuneLen(char)
		context.textLineStart = textLineStart
		context.afterMarker = position.afterMarker
		escape := needsInlineEscape(value, byteOffset, char, context) || char == '<' && r.escapesOpener(node, byteOffset)
		if lineStart >= 0 && r.heldLineStart == nil {
			switch lineStartOf(value, lineStart, byteOffset, char, escape, context.paragraph) {
			case lineStartEscaped:
				escape = true
				lineStart = -1
			case lineStartHeld:
				r.holdLineStart(value[segmentStart:byteOffset], char, position, prefix, byteOffset == lineStart, context.paragraph)
				segmentStart = byteOffset
				lineStart = -1
			case lineStartAsIs:
				lineStart = -1
			}
		}
		flank := byteOffset == 0 && context.flankFirst || byteOffset+width == len(value) && context.flankLast
		if flank {
			// A character reference is punctuation to the flanking rules, where the letter or
			// digit it stands for keeps the delimiter run beside it from opening or closing. A
			// literal backslash written right before it escapes its `&`, so that the writing never
			// reads back, unless the spelling writes that backslash `\\` (pairBackslash).
			r.writeText(value[segmentStart:byteOffset])
			if context.pairBackslash && escapedByBackslashes(r.b.Bytes(), r.b.Len()) {
				r.writeSyntax(`\`)
			}
			r.writeSyntax(numericEntity(char))
			segmentStart = byteOffset + width
		} else if escape {
			r.writeText(value[segmentStart:byteOffset])
			r.writeSyntax(textEscape(char, context.tildeBackslash))
			segmentStart = byteOffset + width
		} else {
			// One switch for the two characters left, so a character that is neither costs the one
			// comparison it cost before either was read here.
			switch char {
			case '\ufeff':
				if r.b.Len()+byteOffset-segmentStart == 0 {
					// A whole text's reader drops the U+FEFF it starts with as a byte order mark
					// (text.WithoutLeadingMark), as the browser editor's parser does, so a U+FEFF of
					// the text that would be the markdown's first byte is written as the reference
					// `&#xFEFF;`, which that reader reads back as the character. Every spelling of the
					// run writes it from the same byte (inlineWithEscapes), so each writes it so, and
					// the run's read-back, which drops no U+FEFF (readsBackUnder), reads the character
					// too. A U+FEFF anywhere else is written as it is: no reader drops it there.
					r.writeSyntax(leadingMarkReference)
					segmentStart = byteOffset + width
				}
			case '<':
				r.openers = append(r.openers, angleOpener{at: r.b.Len() + byteOffset - segmentStart, node: node, offset: byteOffset})
			}
		}
		lineEnd := char == '\n'
		if lineEnd {
			r.writeText(value[segmentStart:byteOffset])
			r.endLine(true)
			r.writeText("\n")
			segmentStart = byteOffset + width
			// A line feed in a paragraph's or a heading's text reaches here only where nothing but
			// whitespace follows it to the textblock's end (asWritten), so the line it opens holds
			// no text. Written without its containers' prefix, that line is empty, which ends a
			// quote around it: the next line the quote writes then opens a second quote, or code.
			// So it is written behind the prefix with its trailing spaces trimmed, as every blank
			// line between blocks is (blocks, itemBlocks), which is nothing outside a quote and the
			// quote's markers inside one, as the browser editor's writer writes that line. A table
			// cell's text is one row and takes no prefix.
			if !context.tableCell {
				r.writeSyntax(strings.TrimRight(prefix, " "))
			}
			lineStart, textLineStart = byteOffset+width, byteOffset+width
			position.afterLine = true
		}
		position.atLineStart = lineEnd
		position.atTextStart = lineEnd
		position.afterMarker = false
	}
	r.writeText(value[segmentStart:])
}

func markdownLineStart(written []byte, offset int) int {
	for index := offset - 1; index >= 0; index-- {
		if written[index] == '\n' {
			return index + 1
		}
	}
	return 0
}

func (r *renderer) holdLineStart(before string, char rune, position *inlinePosition, prefix string, first, paragraph bool) {
	r.writeText(before)
	typed := r.scope().typed
	r.heldLineStart = &lineCandidate{
		at:          r.b.Len(),
		char:        char,
		afterLine:   position.afterLine,
		firstOnLine: first && !position.afterMarker && r.checkboxEnd <= markdownLineStart(r.b.Bytes(), r.b.Len()),
		closesTyped: typed != nil && (typed.prefix == prefix || typed.colons == 3 && typedFenceReach(typed.prefix, prefix)),
		prefix:      prefix,
		paragraph:   paragraph,
	}
}
