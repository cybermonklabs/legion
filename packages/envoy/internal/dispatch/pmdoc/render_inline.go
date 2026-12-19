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
}

// setextInline writes a setext heading's children, each line of which may open a block.
func (r *renderer) setextInline(nodes []*Node, prefix string) {
	r.inlineWithEscapes(nodes, prefix, inlineContext{startsLine: true})
}

// paragraphInline writes a paragraph's children.
func (r *renderer) paragraphInline(nodes []*Node, prefix string) {
	r.inlineWithEscapes(nodes, prefix, inlineContext{startsLine: true, paragraph: true})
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
	written := r.b.Bytes()
	to := len(written)
	if from == to {
		return
	}
	if char := written[from]; char == '*' || char == '~' {
		end := from
		for end < to && written[end] == char {
			end++
		}
		spellScanWork.Add(uint64(min(end-from+1, to-from)))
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
		spellScanWork.Add(uint64(min(to-start+1, to-from)))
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
	spellScanWork.Add(uint64(min(len(written)-start+1, len(written))))
	if start == len(written) {
		return false
	}
	before, _ := utf8.DecodeLastRune(written[:start])
	return start == 0 || flankingNeutral(before)
}

// opensBeforePunctuation reports whether the text after nodes[index], written under next, opens a
// delimiter run with nothing closed before it and whitespace or punctuation after it - the text's
// own first character, or a link's or code span's syntax opened inside the run: a run that opens
// only after one of them.
func opensBeforePunctuation(nodes []*Node, index int, next, following []Mark) bool {
	if index+1 >= len(nodes) || nodes[index+1].Type != "text" || sharedMarks(next, following) != len(next) || len(following) == len(next) || markDelimiter(following[len(next)]) == 0 {
		return false
	}
	for _, mark := range following[len(next)+1:] {
		if markDelimiter(mark) == 0 {
			return true
		}
	}
	return flankingNeutral(firstRune(nodes[index+1].Text))
}

// fusesRuns reports whether a text written under after, right after one written under before, is
// written behind one fused delimiter run: the marks of before past shared close and those of after
// past shared open, and the outermost of each, the last closed and the first opened, are written
// with the same delimiter character, which the parser reads as one run.
func fusesRuns(before, after []Mark, shared int) bool {
	return shared < len(before) && shared < len(after) && markDelimiter(before[shared]) != 0 && markDelimiter(before[shared]) == markDelimiter(after[shared])
}

// writtenWith reports whether every one of marks is written with the delimiter run of delimiter,
// so that the marks write one run of that character and nothing else.
func writtenWith(marks []Mark, delimiter byte) bool {
	for _, mark := range marks {
		if markDelimiter(mark) != delimiter {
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
func fusesBeforePunctuation(nodes []*Node, index int, next, following []Mark) bool {
	if index+1 >= len(nodes) || nodes[index+1].Type != "text" {
		return false
	}
	shared := sharedMarks(next, following)
	if !fusesRuns(next, following, shared) || !writtenWith(next[shared:], markDelimiter(next[shared])) {
		return false
	}
	return !writtenWith(following[shared:], markDelimiter(next[shared])) || flankingNeutral(firstRune(nodes[index+1].Text))
}

// delimiterRunAfter reports whether the markdown written right after the text nodes[index],
// written under next, begins with a delimiter run: the innermost mark the text closes there, or,
// where it closes none, the first mark the text after it, written under following, opens.
func delimiterRunAfter(nodes []*Node, index int, next, following []Mark) bool {
	if index+1 >= len(nodes) || nodes[index+1].Type != "text" {
		return adjacentDelimiter(next) != 0
	}
	shared := sharedMarks(next, following)
	if shared < len(next) {
		return adjacentDelimiter(next) != 0
	}
	return shared < len(following) && markDelimiter(following[shared]) != 0
}

// opensLabel reports whether a `[` is written right after a text written under marks, the node
// after it, after, written under following: a footnote reference's or a linked image's after a
// text no mark closes after, or a link's opened before any other mark of following with none of
// marks closed.
func opensLabel(marks, following []Mark, after *Node) bool {
	switch after.Type {
	case "footnote_reference":
		return len(marks) == 0
	case "image":
		if _, _, linked := imageLink(after); linked {
			return len(marks) == 0
		}
	}
	shared := sharedMarks(marks, following)
	return shared == len(marks) && shared < len(following) && following[shared].Type == "link"
}

// imageLink is the address and the title of the link node, a linked image (linkedImage), is
// written inside, and whether node is one: an image whose `link` is not empty. An image with no
// link holds none (a parse sets none), a null one (the live document's "", read back) or the
// browser editor's "".
func imageLink(node *Node) (link, linkTitle string, linked bool) {
	if node.Type != "image" {
		return "", "", false
	}
	image := attrsOf[ImageAttrs](node.Attrs.Core)
	link, linkTitle = image.Link.Value(), image.LinkTitle.Value()
	return link, linkTitle, link != ""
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
	spellScanWork.Add(uint64(min(end+1, len(after))))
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
		spellScanWork.Add(uint64(len(line)))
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
// textblock's later lines are written behind. Both readers of a run's lines take that prefix off
// this way, since the readers read the run without it (readsBackUnder, rawHTMLScan).
func blockLine(written []byte, start int, prefix string) (stop, next int) {
	end := bytes.IndexByte(written[start:], '\n')
	spellScanWork.Add(indexByteWork(len(written)-start, end))
	if end < 0 {
		return len(written), len(written)
	}
	stop = start + end + 1
	next = stop
	spellScanWork.Add(uint64(min(len(written)-next, len(prefix))))
	if len(written)-next >= len(prefix) && string(written[next:next+len(prefix)]) == prefix {
		next += len(prefix)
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
	r.inlinePrefix = prefix
	r.htmlLine = 0
	var active []Mark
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
			var next, following []Mark
			var common int
			var flankFirst bool
			for {
				next, following = orderMarks(active, spelledMarks(n, escapePipes, bareHere, spelling), nodes, index, escapePipes, wwwBare, spelling)
				common = sharedMarks(active, next)
				marksFrom := r.b.Len()
				for i := len(active) - 1; i >= common; i-- {
					r.closeInlineMark(active[i], context)
				}
				closed := r.b.Len()
				if fusesRuns(active, next, common) {
					fused = true
					r.segments.fuse(textSegment)
				}
				// A delimiter run the marks just closed, with nothing opened after it, stands
				// before this text's first character.
				afterRun := len(active) != common && len(next) == common && first.flanking ||
					fusesRuns(active, next, common) && writtenWith(next[common:], markDelimiter(next[common])) && first.flankingFused
				flankFirst = afterRun && r.closesAfterPunctuation() && !flankingNeutral(firstRune(n.Text))
				for _, mark := range next[common:] {
					r.openInlineMark(mark, nodes, index, spelling.codeAlone)
				}
				r.recordMarkRuns(marksFrom, closed)
				wroteRun := r.b.Len() > marksFrom && (r.endsWith('*') || r.endsWith('~'))
				flankFirst = flankFirst || first.flankingAll && wroteRun && !flankingNeutral(firstRune(n.Text))
				if position.atLineStart && (len(active) != common || len(next) != common) {
					position.afterMarker = true
				}
				if !bareHere || !isBareWWWLink(n, visibleMarks(n.Marks), escapePipes) || r.wwwMayFollow() {
					break
				}
				bareHere = false
			}
			marks := visibleMarks(n.Marks)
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
			flankLast := beforeRun && !flankingNeutral(lastRune(n.Text))
			// The brackets rule follows the marks actually written, not hasLink: an autolink's
			// link mark is stripped above. The verdict itself was taken when the link opened.
			label := labelBracketsNone
			if containsMark(next, "link") {
				label = r.labelBrackets
			}
			text := escapeContext{
				footnoteLabels: r.footnoteLabels,
				tableCell:      escapePipes,
				label:          label,
				followed:       index+1 < len(nodes) || len(next) > 0,
				beforeLabel:    index+1 < len(nodes) && opensLabel(next, following, nodes[index+1]),
				heading:        context.heading,
				paragraph:      context.paragraph,
				marked:         len(next) > 0,
				opener:         adjacentDelimiter(next[common:]),
				closer:         adjacentDelimiter(next[sharedMarks(next, following):]),
				flankFirst:     flankFirst,
				flankLast:      flankLast,
				cuts:           cuts,
				segment:        textSegment,
			}
			text.spell(first, hasLink, bareURL)
			r.writeInlineText(n, &position, prefix, text)
		case "hardbreak":
			r.closeMarks(active, context)
			active = nil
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
			r.closeMarks(active, context)
			active = nil
			image := attrsOf[ImageAttrs](n.Attrs.Core)
			src, alt, title := image.Src.Value(), image.Alt.Value(), image.Title.Value()
			// A linked image is written inside its link, whose closer escapes its address and
			// title as a text link's does (closeInlineMark, writeTitle).
			link, linkTitle, linked := imageLink(n)
			if linked {
				r.writeSyntax("[")
			}
			r.writeSyntax("![" + imageAlt(alt, context) + "](" + escapeImageSource(src, escapePipes))
			r.writeTitle(title, context)
			r.writeSyntax(")")
			if linked {
				r.writeSyntax("](" + escapeLinkDestination(link, escapePipes))
				r.writeTitle(linkTitle, context)
				r.writeSyntax(")")
			}
			position.atLineStart, position.atTextStart = false, false
		case "html":
			r.closeMarks(active, context)
			active = nil
			value := attrsOf[HTMLAttrs](n.Attrs.Core).Value.Value()
			r.writeInlineHTML(escapeTableHTMLPipes(value, escapePipes), prefix, r.breakLineHTML[n])
			position.atLineStart, position.atTextStart = false, false
		case "footnote_reference":
			r.closeMarks(active, context)
			active = nil
			label := attrsOf[FootnoteAttrs](n.Attrs.Core).Label.Value()
			r.writeSyntax("[^" + escapeFootnoteLabel(label) + "]")
			position.atLineStart, position.atTextStart = false, false
		default:
			r.err = fmt.Errorf("%w: cannot render inline %q", ErrSchema, n.Type)
		}
	}
	r.closeMarks(active, context)
	r.endLine(false)
	return fused
}

// endLine judges the line just written when its text began with a lineCandidate: the character is
// escaped when the parser reads the line, markers and hard break included, as something other than
// it reads with the character escaped (lineReadsAsText), or when it is a `<` the engine opens an
// HTML block at (htmlBlockStart), as written out to the line's end across the run's later nodes,
// which goldmark can read as a paragraph. A lone `:::` at the prefix of the typed block around it
// closes that block, which the line read on its own cannot show. A line the textblock goes on past,
// at a line ending in its text or a hard break (continues), is judged with a line of text after
// it, behind the textblock's prefix as that line is written, so a footnote definition's lines read
// as its content: a task marker opens a list item only where the paragraph goes on. A paragraph's
// colon is escaped, too, where the browser editor's reading refuses its line
// (refusedByTheBrowserReading).
// A line inline HTML opens after a hard break is judged first, as a whole (indentHTMLLine). A line
// right after a line of inline HTML that needs the paragraph above it (htmlLine) is read after that
// line as written, in its containers, behind a paragraph line no table heads (htmlProbeHead): that
// line may stand four columns in or continue its containers lazily, which no reading of the lines
// without their containers' prefix keeps.
func (r *renderer) endLine(continues bool) {
	r.indentHTMLLine()
	candidate := r.heldLineStart
	if candidate == nil {
		return
	}
	r.heldLineStart = nil
	written := r.b.Bytes()
	lineFrom := markdownLineStart(written, candidate.at)
	line := string(written[lineFrom:])
	spellCopyWork.Add(uint64(len(line)))
	width := utf8.RuneLen(candidate.char)
	escape := escaped(candidate.char)
	refused := candidate.paragraph && candidate.char == ':' && r.refusedByTheBrowserReading(written, lineFrom, candidate)
	if !refused && (!candidate.closesTyped || !closesTypedBlock(line, candidate.prefix)) {
		readFrom, before := lineFrom, ""
		if candidate.afterLine && lineFrom > 0 {
			readFrom = markdownLineStart(written, lineFrom-1)
			before = string(written[readFrom:lineFrom])
			spellCopyWork.Add(uint64(len(before)))
			// Raw continuation lines need their containers' prefix for lineReadsAsText to remove
			// it. A definition's opener supplies its own indentation there; adding the prefix
			// first would prevent that replacement.
			if r.mode != renderBase && !quotedBy(before, candidate.prefix) &&
				(readFrom != r.footnoteLineAt || r.footnoteLabel == "") {
				before = candidate.prefix + before
				spellCopyWork.Add(uint64(len(before)))
			}
		}
		offset := candidate.at - lineFrom
		judged, rewritten := line, line[:offset]+escape+line[offset+width:]
		spellCopyWork.Add(uint64(len(rewritten)))
		if continues {
			next := "\n" + candidate.prefix + "x"
			if r.mode == renderBase {
				// BaseBytes is the release before's bytes, and the release before judged the next
				// line without the prefix.
				next = "\nx"
			}
			judged, rewritten = judged+next, rewritten+next
			spellCopyWork.Add(uint64(len(judged) + len(rewritten)))
		}
		htmlBlock := candidate.char == '<' && candidate.firstOnLine && htmlBlockStart(line[offset:], candidate.afterLine)
		var reads bool
		switch {
		case htmlBlock:
		case readFrom != lineFrom && readFrom == r.htmlLine && r.htmlLine > 0:
			head := r.htmlProbeHead() + "\n" + before
			spellCopyWork.Add(uint64(len(head)))
			key := lineKey{before: head, judged: judged, rewritten: rewritten, afterHTML: true}
			held := false
			if reads, held = r.memo.lineReads(key); !held {
				spellCopyWork.Add(uint64(2*len(head) + len(judged) + len(rewritten)))
				reads = slices.Equal(blockKinds(head+judged), blockKinds(head+rewritten))
				r.memo.keepLine(key, reads)
			}
		default:
			var footnote string
			if readFrom == r.footnoteLineAt && r.footnoteLabel != "" {
				footnote = r.footnoteLabel
			}
			// The line above that is not the textblock's first continues its paragraph, as a
			// title's or an HTML value's raw line does: read alone it can open a block it does not
			// open there (`10. b`), so a paragraph line is read ahead of it.
			if r.mode != renderBase && before != "" && readFrom > markdownLineStart(written, r.textFrom) {
				before = candidate.prefix + "x\n" + before
				spellCopyWork.Add(uint64(len(before)))
			}
			key := lineKey{before: before, judged: judged, rewritten: rewritten, prefix: candidate.prefix, footnote: footnote}
			held := false
			if reads, held = r.memo.lineReads(key); !held {
				reads = lineReadsAsText(before, judged, rewritten, candidate.prefix, footnote)
				r.memo.keepLine(key, reads)
			}
		}
		if reads {
			return
		}
	}
	tail := line[candidate.at-lineFrom+width:]
	r.b.Truncate(candidate.at)
	r.writeSyntax(escape)
	r.writeSyntax(tail)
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
	spellScanWork.Add(uint64(min(len(written)-readFrom-len(opening)+utf8.UTFMax, len(written)-readFrom)))
	if len(written)-len(opening) != candidate.at {
		return false
	}
	_, refused := browserLineReason(string(opening))
	spellCopyWork.Add(uint64(len(opening)))
	return refused
}

func (r *renderer) closeMarks(marks []Mark, context inlineContext) {
	from := r.b.Len()
	for i := len(marks) - 1; i >= 0; i-- {
		r.closeInlineMark(marks[i], context)
	}
	r.recordMarkRuns(from, r.b.Len())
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
	value := inlineCodeText(nodes, index)
	r.inlineCodeFence, r.inlineCodePadded = r.rungs.codeFence(r.topBlock, value), inlineCodePadding(value)
	r.writeSyntax(r.inlineCodeFence)
	if r.inlineCodePadded {
		r.writeSyntax(" ")
	}
}

func (r *renderer) closeInlineMark(mark Mark, context inlineContext) {
	if mark.Type == "link" {
		link := attrsOf[LinkAttrs](mark.Attrs.Core)
		href, title := link.Href.Value(), link.Title.Value()
		r.writeSyntax("](" + escapeLinkDestination(href, context.tableCell))
		r.writeTitle(title, context)
		r.writeSyntax(")")
		return
	}
	if mark.Type != "inlineCode" {
		r.writeSyntax(closeMark(mark))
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
	value := inlineCodeText(nodes, index)
	return strings.Repeat("`", longestRun(value, '`')+1), inlineCodePadding(value)
}

// inlineCodeText is the text of the code span the run of code text nodes from index writes.
func inlineCodeText(nodes []*Node, index int) string {
	var content strings.Builder
	for _, node := range nodes[index:] {
		if node.Type != "text" || !HasMark(node, "inlineCode") {
			break
		}
		content.WriteString(node.Text)
		spellCopyWork.Add(uint64(len(node.Text)))
	}
	return content.String()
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
	spellScanWork.Add(uint64(min(whitespace+1, len(rest))))
	spellCopyWork.Add(uint64(whitespace))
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
	spellScanWork.Add(uint64(min(len(line)+1, len(rest))))
	if !whole {
		return false
	}
	bare := strings.TrimLeft(line, " \t")
	spellScanWork.Add(uint64(min(len(line)-len(bare)+1, len(line))))
	if !strings.HasPrefix(bare, "<") {
		return false
	}
	return htmlFlowKind(line, 0) == ast.HTMLBlockType7
}

func (r *renderer) writeSyntax(value string) {
	r.b.WriteString(value)
	spellRenderWork.Add(uint64(len(value)))
}

func (r *renderer) endsWith(char byte) bool {
	rendered := r.b.Bytes()
	return len(rendered) > 0 && rendered[len(rendered)-1] == char
}

func (r *renderer) writeText(value string) {
	r.b.WriteString(value)
	spellRenderWork.Add(uint64(len(value)))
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
			spellScanWork.Add(indexByteWork(len(value), lineEnd))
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
	spellScanWork.Add(uint64(len(value)))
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
		escape := needsInlineEscape(value, byteOffset, char, &context) || char == '<' && r.escapesOpener(node, byteOffset)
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
			segmentStart = byteOffset
			r.endLine(true)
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
			spellScanWork.Add(uint64(offset - index))
			return index + 1
		}
	}
	spellScanWork.Add(uint64(offset))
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
