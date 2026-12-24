package pmdoc

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
)

type inlineContext struct {
	tableCell  bool
	startsLine bool
	heading    bool
	paragraph  bool
	// htmlBlock reports whether the run is a paragraph's one html node, whose first line opens a
	// block of HTML, which it is written as (renderer.blockOfHTML).
	htmlBlock bool
	// spelling is the spelling the run is written for, which counts what an image's alt reads back
	// (altReadsBack).
	spelling *spellBudget
}

func (r *renderer) setextInline(nodes []*Node, prefix string) {
	r.inlineWithEscapes(nodes, prefix, inlineContext{startsLine: true})
}

// paragraphInline writes paragraph's children.
func (r *renderer) paragraphInline(paragraph *Node, prefix string) {
	_, kind := r.blockOfHTML(paragraph)
	r.inlineWithEscapes(paragraph.Children, prefix, inlineContext{startsLine: true, paragraph: true, htmlBlock: kind != 0})
}

func (r *renderer) headingInline(nodes []*Node, prefix string) {
	r.inlineWithEscapes(nodes, prefix, inlineContext{heading: true})
}

func (r *renderer) tableCellInline(nodes []*Node, prefix string) {
	r.inlineWithEscapes(nodes, prefix, inlineContext{tableCell: true})
}

type inlinePosition struct {
	atLineStart bool
	atTextStart bool
	afterLine   bool
	afterMarker bool
}

type lineCandidate struct {
	at          int
	char        rune
	afterLine   bool
	firstOnLine bool
	closesTyped bool
	prefix      string
	paragraph   bool
}

type markRun struct {
	start, end    int
	opens, closes bool
}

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

func fusesRuns(before, after []Mark, shared int) bool {
	return shared < len(before) && shared < len(after) && markDelimiter(before[shared]) != 0 && markDelimiter(before[shared]) == markDelimiter(after[shared])
}

func writtenWith(marks []Mark, delimiter byte) bool {
	for _, mark := range marks {
		if markDelimiter(mark) != delimiter {
			return false
		}
	}
	return true
}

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

func (r *renderer) wwwMayFollow() bool {
	written := r.b.Bytes()
	if len(written) == 0 {
		return true
	}
	char, _ := utf8.DecodeLastRune(written)
	return transformBoundary(char)
}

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

func (r *renderer) writeInlineNodes(nodes []*Node, prefix string, context inlineContext, spelling runSpelling) (fused bool) {
	escapePipes := context.tableCell
	r.inlinePrefix = prefix
	ahead := &marksAhead{nodes: nodes, escapePipes: escapePipes}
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
			bareHere := wwwBare
			var next, following []Mark
			var common int
			var flankFirst bool
			for {
				next, following = orderMarks(active, spelledMarks(n, escapePipes, spelledAs{wwwBare: bareHere, bareEmails: spelling.bareEmails}), ahead, index, spelledAs{wwwBare: wwwBare, bareEmails: spelling.bareEmails}, spelling.order)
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
			hasLink := containsMark(marks, "link") && !(spelling.bareEmails && isBareEmailLink(n, marks))
			active = next
			if isAngleURLLink(n, marks, escapePipes) || spelling.angleURLs && isBareURLLink(n, marks, escapePipes) {
				r.writeSyntax("<" + n.Text + ">")
				position.atLineStart, position.atTextStart, position.afterMarker = false, false, false
				continue
			}
			bareURL := isBareURLLink(n, marks, escapePipes) && literalLength(n.Text) != 0
			if bareURL && !spelling.bareURLColons || bareHere && isBareWWWLink(n, marks, escapePipes) {
				r.writeSyntax(n.Text)
				position.atLineStart, position.atTextStart, position.afterMarker = false, false, false
				continue
			}
			beforeRun := spelling.flanking && opensBeforePunctuation(nodes, index, next, following) ||
				spelling.flankingFused && fusesBeforePunctuation(nodes, index, next, following) ||
				spelling.flankingAll && delimiterRunAfter(nodes, index, next, following)
			flankLast := beforeRun && !flankingNeutral(lastRune(n.Text))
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
			// parser, where goldmark does as well; Parse refuses either block (ErrBlockHTML), and a
			// document's read takes goldmark's as a paragraph of its own. Whether one opens can turn
			// on the whole line, the text after the HTML included: goldmark opens one on
			// `<meta\ta="b">` alone on its line and none on it before more text. So the line is
			// written as it is and judged once it ends (indentHTMLLine): where Parse refuses it, it
			// is written four columns past the paragraph's content, where no block opens and the
			// indented code the line would be cannot interrupt a paragraph, so the line stays the
			// paragraph's and both readers take the spaces off it. HTML on which neither reader
			// opens a block, such as `<i>`, stands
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
			altContext := context
			altContext.spelling = r.budget
			r.writeSyntax("![" + imageAlt(alt, altContext) + "](" + escapeImageSource(src, escapePipes))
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
			r.writeInlineHTML(escapeTableHTMLPipes(value, escapePipes), prefix, r.breakLineHTML[n], context.htmlBlock)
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
	width := utf8.RuneLen(candidate.char)
	escape := escaped(candidate.char)
	refused := candidate.paragraph && candidate.char == ':' && r.refusedByTheBrowserReading(written, lineFrom, candidate)
	if !refused && (!candidate.closesTyped || !closesTypedBlock(line, candidate.prefix)) {
		readFrom, before := lineFrom, ""
		if candidate.afterLine && lineFrom > 0 {
			readFrom = markdownLineStart(written, lineFrom-1)
			before = string(written[readFrom:lineFrom])
			// Raw continuation lines need their containers' prefix for lineReadsAsText to remove
			// it. A definition's opener supplies its own indentation there; adding the prefix
			// first would prevent that replacement.
			if r.mode != renderBase && !quotedBy(before, candidate.prefix) &&
				(readFrom != r.footnoteLineAt || r.footnoteLabel == "") {
				before = candidate.prefix + before
			}
		}
		offset := candidate.at - lineFrom
		judged, rewritten := line, line[:offset]+escape+line[offset+width:]
		if continues {
			next := "\n" + candidate.prefix + "x"
			if r.mode == renderBase {
				// BaseBytes is the release before's bytes, and the release before judged the next
				// line without the prefix.
				next = "\nx"
			}
			judged, rewritten = judged+next, rewritten+next
		}
		htmlBlock := candidate.char == '<' && candidate.firstOnLine && htmlBlockStart(line[offset:], candidate.afterLine)
		var reads bool
		switch {
		case htmlBlock:
		case readFrom != lineFrom && readFrom == r.htmlLine && r.htmlLine > 0:
			head := r.htmlProbeHead() + "\n" + before
			key := lineKey{before: head, judged: judged, rewritten: rewritten, afterHTML: true}
			held := false
			if reads, held = r.memo.lineReads(key); !held {
				reads = slices.Equal(blockKindsIn(head+judged, r.budget), blockKindsIn(head+rewritten, r.budget))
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
			}
			key := lineKey{before: before, judged: judged, rewritten: rewritten, prefix: candidate.prefix, footnote: footnote}
			held := false
			if reads, held = r.memo.lineReads(key); !held {
				reads = lineReadsAsText(before, judged, rewritten, candidate.prefix, footnote, r.budget)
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
	if index+1 == len(nodes) || !isCodeText(nodes[index+1]) {
		return nodes[index].Text
	}
	var content strings.Builder
	for _, node := range nodes[index:] {
		if !isCodeText(node) {
			break
		}
		content.WriteString(node.Text)
	}
	return content.String()
}

func inlineCodePadding(value string) bool {
	if strings.HasPrefix(value, "`") || strings.HasSuffix(value, "`") {
		return true
	}
	return CodeSpanPadded(value)
}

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

func codeLineOpensHTML(rest string) bool {
	line, _, whole := strings.Cut(rest, "\n")
	if !whole || !strings.HasPrefix(strings.TrimLeft(line, " \t"), "<") {
		return false
	}
	return htmlFlowKind(line, 0) == ast.HTMLBlockType7
}

func (r *renderer) writeSyntax(value string) {
	r.b.WriteString(value)
	spellRenderWork.Add(uint64(len(value)))
	r.budget.count(len(value))
}

func (r *renderer) endsWith(char byte) bool {
	rendered := r.b.Bytes()
	return len(rendered) > 0 && rendered[len(rendered)-1] == char
}

func (r *renderer) writeText(value string) {
	r.b.WriteString(value)
	spellRenderWork.Add(uint64(len(value)))
	r.budget.count(len(value))
}

const leadingMarkReference = "&#xFEFF;"

func (r *renderer) writeInlineText(node *Node, position *inlinePosition, prefix string, context escapeContext) {
	if HasMark(node, "inlineCode") {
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
			switch char {
			case '\ufeff':
				if r.b.Len()+byteOffset-segmentStart == 0 {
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
