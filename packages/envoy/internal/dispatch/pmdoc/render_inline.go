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
	tableCell  bool
	startsLine bool
	heading    bool
	paragraph  bool
}

func (r *renderer) setextInline(nodes []*Node, prefix string) {
	r.inlineWithEscapes(nodes, prefix, inlineContext{startsLine: true})
}

func (r *renderer) paragraphInline(nodes []*Node, prefix string) {
	r.inlineWithEscapes(nodes, prefix, inlineContext{startsLine: true, paragraph: true})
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
	afterNote   bool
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
		left, right := letterMarkRules.flanks(before, after)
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

func opensLabel(marks, following []Mark, after *Node) bool {
	if after.Type == "footnote_reference" || after.Type == "image" && linkedImageNode(after) {
		return len(marks) == 0
	}
	shared := sharedMarks(marks, following)
	return shared == len(marks) && shared < len(following) && following[shared].Type == "link"
}

func linkedImageNode(node *Node) bool {
	_, _, linked := imageLink(node)
	return linked
}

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
	if len(r.openers) == 0 {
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
	r.addresses.reset()
	fused = r.writeInlineNodes(nodes, prefix, context, spelling)
	r.escapedOpeners = nil
	return fused
}

type angleOpener struct {
	at     int
	node   *Node
	offset int
}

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

var rawHTMLParser = inlineRawHTMLParser{parser.NewRawHTMLParser()}

var openTagPattern = regexp.MustCompile("^<[A-Za-z][A-Za-z0-9-]*" +
	`(?:[\r\n \t]+[a-zA-Z_:][a-zA-Z0-9:._-]*(?:[\r\n \t]*=[\r\n \t]*(?:[^"'=<>` + "`" + `\t\n\r ]+|'[^']*'|"[^"]*"))?)*` +
	`(?:[ \t]|(?:\r\n|\n){0,1})*/?>`)

const (
	htmlEndUnasked = 0
	htmlEndNone    = -1
)

type rawHTMLScan struct {
	written []byte
	from    int
	prefix  string
	lines   text.Segments
	reader  walkedLines
	line    int
	ends    [htmlCloserKinds]int
}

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

func (s *rawHTMLScan) readLines() {
	for start := s.from; start < len(s.written); {
		stop, next := blockLine(s.written, start, s.prefix)
		s.lines.Append(text.NewSegment(start, stop))
		start = next
	}
	s.reader.Reader = text.NewBlockReader(s.written, &s.lines)
}

func blockLine(written []byte, start int, prefix string) (stop, next int) {
	end := bytes.IndexByte(written[start:], '\n')
	if end < 0 {
		return len(written), len(written)
	}
	stop = start + end + 1
	next = stop
	if len(written)-next >= len(prefix) && string(written[next:next+len(prefix)]) == prefix {
		next += len(prefix)
	}
	return stop, next
}

func (r *renderer) escapesOpener(node *Node, offset int) bool {
	if len(r.escapedOpeners) == 0 || r.escapedOpeners[0].node != node || r.escapedOpeners[0].offset != offset {
		return false
	}
	r.escapedOpeners = r.escapedOpeners[1:]
	return true
}

func (r *renderer) writeInlineNodes(nodes []*Node, prefix string, context inlineContext, spelling runSpelling) (fused bool) {
	escapePipes := context.tableCell
	ahead := &marksAhead{nodes: nodes, escapePipes: escapePipes}
	r.htmlLine = 0
	var active []Mark
	position := inlinePosition{atLineStart: context.startsLine, atTextStart: true}
	segment := 0
	for index, n := range nodes {
		if r.err != nil {
			return fused
		}
		afterNote := position.afterNote
		position.afterNote = false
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
			marks := visibleMarks(n.Marks)
			for {
				next, following = orderMarks(active, spelledMarks(n, escapePipes, spelledAs{wwwBare: bareHere, bareEmails: spelling.bareEmails}), ahead, index, spelledAs{wwwBare: wwwBare, bareEmails: spelling.bareEmails}, spelling.order)
				common = sharedMarks(active, next)
				marksFrom := r.b.Len()
				for i := len(active) - 1; i >= common; i-- {
					r.closeInlineMark(active[i], escapePipes)
				}
				closed := r.b.Len()
				if fusesRuns(active, next, common) {
					fused = true
					r.segments.fuse(textSegment)
				}
				afterRun := len(active) != common && len(next) == common && first.flanking ||
					fusesRuns(active, next, common) && writtenWith(next[common:], markDelimiter(next[common])) && first.flankingFused
				flankFirst = afterRun && r.closesAfterPunctuation() && !letterMarkRules.neutral(firstRune(n.Text))
				for _, mark := range next[common:] {
					opensLine := position.atLineStart && r.b.Len() == marksFrom && (marksFrom == 0 || marksFrom != r.checkboxEnd)
					r.openInlineMark(mark, nodes, index, spelling.codeAlone, opensLine)
				}
				r.recordMarkRuns(marksFrom, closed)
				wroteRun := r.b.Len() > marksFrom && (r.endsWith('*') || r.endsWith('~'))
				flankFirst = flankFirst || first.flankingAll && wroteRun && !letterMarkRules.neutral(firstRune(n.Text))
				if position.atLineStart && (len(active) != common || len(next) != common) {
					position.afterMarker = true
				}
				if !bareHere || !isBareWWWLink(n, marks, escapePipes) || r.wwwMayFollow() {
					break
				}
				bareHere = false
			}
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
			flankLast := beforeRun && !letterMarkRules.neutral(lastRune(n.Text))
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
				afterNote:      afterNote,
				flankFirst:     flankFirst,
				flankLast:      flankLast,
				cuts:           cuts,
				segment:        textSegment,
			}
			text.spell(first, hasLink, bareURL)
			r.writeInlineText(n, &position, prefix, text)
		case "hardbreak":
			r.closeMarks(active, escapePipes)
			active = nil
			if r.endsWith('\\') {
				r.writeSyntax("  ")
			} else {
				r.writeSyntax("\\")
			}
			r.endLine(true)
			r.writeSyntax("\n" + prefix)
			if index+1 < len(nodes) && nodes[index+1].Type == "html" && r.breakLineHTML[nodes[index+1]] {
				r.htmlLineAt = r.b.Len()
			}
			position = inlinePosition{atLineStart: true, atTextStart: true, afterLine: true}
		case "image":
			r.closeMarks(active, escapePipes)
			active = nil
			r.writeSyntax(imageMarkdown(n, context))
			position.atLineStart, position.atTextStart = false, false
		case "html":
			r.closeMarks(active, escapePipes)
			active = nil
			value := attrsOf[HTMLAttrs](n.Attrs.Core).Value.Value()
			r.writeInlineHTML(escapeTableHTMLPipes(value, escapePipes), prefix, r.breakLineHTML[n])
			position.atLineStart, position.atTextStart = false, false
		case "footnote_reference":
			r.closeMarks(active, escapePipes)
			active = nil
			label := attrsOf[FootnoteAttrs](n.Attrs.Core).Label.Value()
			position.afterNote = position.atLineStart && (r.b.Len() == 0 || r.b.Len() != r.checkboxEnd)
			r.writeSyntax("[^" + escapeFootnoteLabel(label) + "]")
			position.atLineStart, position.atTextStart = false, false
		default:
			r.err = fmt.Errorf("%w: cannot render inline %q", ErrSchema, n.Type)
		}
	}
	r.closeMarks(active, escapePipes)
	r.endLine(false)
	return fused
}

func (r *renderer) endLine(continues bool) {
	r.indentHTMLLine()
	candidate := r.heldLineStart
	if candidate == nil {
		return
	}
	r.heldLineStart = nil
	written := r.b.Bytes()
	lineFrom := markdownLineStart(written, candidate.at)
	line, offset := string(written[lineFrom:]), candidate.at-lineFrom
	checkbox := taskCheckboxText(line, offset) && (line[offset+1] != '\t' || checkboxTab(line[:offset+1]))
	if candidate.char == '[' && !checkbox && !strings.Contains(line, "]:") {
		return
	}
	width := utf8.RuneLen(candidate.char)
	escape := escaped(candidate.char)
	refused := candidate.paragraph && candidate.char == ':' && r.refusedByTheBrowserReading(written, lineFrom, candidate)
	if !refused && (!candidate.closesTyped || !closesTypedBlock(line, candidate.prefix)) {
		readFrom, before := lineFrom, ""
		if candidate.afterLine && lineFrom > 0 {
			readFrom = markdownLineStart(written, lineFrom-1)
			before = string(written[readFrom:lineFrom])
		}
		judged, rewritten := line, line[:offset]+escape+line[offset+width:]
		if checkbox {
			judged = line[:offset] + "[ " + line[offset+2:]
		}
		if continues {
			continued := "\n" + candidate.prefix + "x"
			judged, rewritten = judged+continued, rewritten+continued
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
	tail := line[offset+width:]
	r.b.Truncate(candidate.at)
	r.b.WriteString(escape)
	r.b.WriteString(tail)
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
	r.addresses.shift(after, by)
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

func (r *renderer) closeMarks(marks []Mark, escapePipes bool) {
	from := r.b.Len()
	for i := len(marks) - 1; i >= 0; i-- {
		r.closeInlineMark(marks[i], escapePipes)
	}
	r.recordMarkRuns(from, r.b.Len())
}

func (r *renderer) openInlineMark(mark Mark, nodes []*Node, index int, alone, opensLine bool) {
	if mark.Type == "link" {
		r.labelBrackets = linkLabelBrackets(bracketsInLinkLabel(nodes, index, mark))
	}
	if mark.Type != "inlineCode" {
		r.writeSyntax(openMark(mark))
		return
	}
	end := index + 1
	for !alone && end < len(nodes) && isCodeText(nodes[end]) {
		end++
	}
	value := inlineCodeText(nodes[:end], index)
	r.inlineCodeFence, r.inlineCodePadded = inlineCodeFence(value)
	if len(r.inlineCodeFence) > 2 && opensCodeBlock(value, nodes, end, opensLine) {
		r.inlineCodeFence = shortestCodeFence(value)
	}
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

func inlineCodeFence(value string) (string, bool) {
	return strings.Repeat("`", longestRun(value, '`')+1), inlineCodePadding(value)
}

func inlineCodeText(nodes []*Node, index int) string {
	var content strings.Builder
	for _, node := range nodes[index:] {
		if !isCodeText(node) {
			break
		}
		content.WriteString(node.Text)
	}
	return content.String()
}

func isCodeText(node *Node) bool {
	return node.Type == "text" && HasMark(node, "inlineCode")
}

func opensCodeBlock(value string, nodes []*Node, end int, opensLine bool) bool {
	first := strings.IndexByte(value, '\n')
	if first < 0 {
		return false
	}
	if opensLine && !strings.Contains(value[:first], "`") {
		return true
	}
	indent := value[strings.LastIndexByte(value, '\n')+1:]
	if inlineCodePadding(value) {
		indent += " "
	}
	if len(indent) > 3 || strings.Trim(indent, " ") != "" {
		return false
	}
	return !backtickFollowsOnLine(nodes, end)
}

func backtickFollowsOnLine(nodes []*Node, end int) bool {
	link, linked := linkMark(nodes[end-1])
	for index := end; index <= len(nodes); index++ {
		var written string
		var next Mark
		var continues bool
		if index < len(nodes) {
			written = inlineSource(nodes[index])
			next, continues = linkMark(nodes[index])
		}
		if linked && (!continues || !sameMark(link, next)) {
			written = closeMark(link, false) + written
		}
		link, linked = next, continues
		line, _, ended := strings.Cut(written, "\n")
		if strings.Contains(line, "`") {
			return true
		}
		if ended {
			return false
		}
	}
	return false
}

func linkMark(node *Node) (Mark, bool) {
	if node.Type == "text" {
		for _, mark := range node.Marks {
			if mark.Type == "link" {
				return mark, true
			}
		}
	}
	return Mark{}, false
}

func inlineSource(node *Node) string {
	switch node.Type {
	case "hardbreak":
		return "\n"
	case "image":
		return imageMarkdown(node, inlineContext{})
	case "html":
		return attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()
	case "footnote_reference":
		return attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value()
	}
	if isCodeText(node) {
		return "`"
	}
	return node.Text
}

func imageMarkdown(node *Node, context inlineContext) string {
	image := attrsOf[ImageAttrs](node.Attrs.Core)
	picture := "![" + imageAlt(image.Alt.Value(), context) + "](" + escapeImageSource(image.Src.Value(), context.tableCell) +
		titleSuffix(image.Title.Value(), context.tableCell) + ")"
	if link, title, linked := imageLink(node); linked {
		return "[" + picture + "](" + escapeLinkDestination(link, context.tableCell) + titleSuffix(title, context.tableCell) + ")"
	}
	return picture
}

func shortestCodeFence(value string) string {
	countScanWork(len(value))
	held, run := map[int]bool{}, 0
	for index := range len(value) {
		if value[index] == '`' {
			run++
			continue
		}
		held[run] = true
		run = 0
	}
	held[run] = true
	length := 1
	for held[length] {
		length++
	}
	return strings.Repeat("`", length)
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
}

func (r *renderer) endsWith(char byte) bool {
	rendered := r.b.Bytes()
	return len(rendered) > 0 && rendered[len(rendered)-1] == char
}

func (r *renderer) writeText(value string) {
	r.b.WriteString(value)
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
	plainTo := len(value)
	if context.flankLast || context.closer != 0 {
		plainTo = max(0, plainTo-utf8.UTFMax)
		for plainTo > 0 && !utf8.RuneStart(value[plainTo]) {
			plainTo--
		}
	}
	if writesEachCharacter() {
		plainTo = 0
	}
	for byteOffset := 0; byteOffset < len(value); {
		if first := value[byteOffset]; (plainBytes[first] || first == ' ') && r.addresses == nil && lineStart < 0 && (byteOffset > 0 || r.b.Len() > 0 && !context.flankFirst && context.opener == 0) {
			to := plainTo
			if len(context.cuts) > 0 {
				to = min(to, context.cuts[0].offset)
			}
			if end := plainRunEnd(value, byteOffset, to, max(0, textLineStart)); end > byteOffset {
				byteOffset = end
				position.atLineStart, position.atTextStart, position.afterMarker = false, false, false
				continue
			}
		}
		char, size := utf8.DecodeRuneInString(value[byteOffset:])
		if len(context.cuts) > 0 && context.cuts[0].offset == byteOffset {
			context.segment++
			r.segments.cutAt(r.b.Len()+byteOffset-segmentStart, context.segment, &context)
			context.cuts = context.cuts[1:]
		}
		width := utf8.RuneLen(char)
		context.textLineStart = textLineStart
		context.afterMarker = position.afterMarker
		escape := mayNeedEscape(char) && needsInlineEscape(value, byteOffset, char, &context) || char == '<' && r.escapesOpener(node, byteOffset)
		if r.addresses != nil {
			escape = r.escapesTyped(node, byteOffset, char, value[segmentStart:byteOffset], escape)
		}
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
		if byteOffset == 0 && char == ':' && context.afterNote && !escape && r.endsWith(']') {
			r.holdLineStart("", char, position, prefix, false, context.paragraph)
		}
		if byteOffset == 0 && context.flankFirst || byteOffset+width == len(value) && context.flankLast {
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
			case byteOrderMark:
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
		byteOffset += size
	}
	r.writeText(value[segmentStart:])
}

func plainRunEnd(value string, from, to, lineStart int) int {
	for ; from < to; from++ {
		if plainBytes[value[from]] {
			continue
		}
		if value[from] != ' ' || from == lineStart || from+1 == to || !plainBytes[value[from+1]] {
			break
		}
	}
	return from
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
