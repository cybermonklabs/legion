package pmdoc

import (
	"fmt"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
)

type escapeContext struct {
	scan                          *forwardScan
	footnoteLabels                footnoteLabelSet
	textLineStart                 int
	tableCell                     bool
	schemeColons, wwwDots, ats    bool
	label                         labelBrackets
	followed                      bool
	beforeLabel                   bool
	delimiters                    delimiterEscapes
	heading                       bool
	paragraph                     bool
	marked                        bool
	afterMarker                   bool
	opener, closer                byte
	flankFirst, flankLast         bool
	pairBackslash, tildeBackslash bool
	cuts                          []runCut
	segment                       int
}

func (c *escapeContext) spell(spelling runSpelling, hasLink, bareURL bool) {
	c.schemeColons = spelling.schemeColons && !hasLink || bareURL
	c.wwwDots = spelling.wwwDots && !hasLink
	c.ats = spelling.ats && !hasLink
	c.delimiters = spelling.escapes
	c.pairBackslash = spelling.pairBackslash
	c.tildeBackslash = spelling.tildeBackslash
}

func needsInlineEscape(value string, offset int, char rune, context escapeContext) bool {
	textLineStart := context.textLineStart
	switch char {
	case '\\':
		return offset+1 < len(value) && isASCIIPunctuation(value[offset+1]) ||
			offset+1 < len(value) && value[offset+1] == '\r' ||
			offset+1 < len(value) && value[offset+1] == '\n' ||
			offset+1 == len(value) && context.followed ||
			offset+1 < len(value) && (value[offset+1] == ' ' || value[offset+1] == '\t') &&
				needsInlineEscape(value, offset+1, rune(value[offset+1]), context)
	case '*':
		return (blockStart(value, textLineStart, offset) && markerTerminator(value, offset+1)) ||
			emphasisDelimiter(value, offset, '*', context.scan) || besideDelimiter(value, offset, '*', context) ||
			context.delimiters == delimitersAll
	case '_':
		return emphasisDelimiter(value, offset, '_', context.scan) || context.delimiters == delimitersAll
	case '`':
		return true
	case '~':
		return context.delimiters >= delimitersTildes
	case '!':
		return offset+1 == len(value) && context.beforeLabel
	case '[':
		return context.label == labelBracketsEscaped ||
			context.label != labelBracketsWritten && (linkOpener(value, offset, context.scan) || footnoteReferenceText(value, offset, context.footnoteLabels, context.scan))
	case '(':
		return offset > 0 && value[offset-1] == ']'
	case ']':
		return context.label == labelBracketsEscaped
	case '<':
		return angleConstruct(value, offset, context.scan)
	case '&':
		return entityReference(value, offset)
	case '#':
		return blockStart(value, textLineStart, offset) && atxHeadingRun(value, offset) ||
			context.heading && !context.followed && closingSequence(value, offset)
	case '>':
		return blockStart(value, textLineStart, offset)
	case '-', '+':
		return blockStart(value, textLineStart, offset) && markerTerminator(value, offset+1)
	case '|':
		return context.tableCell
	case ':':
		return context.schemeColons && urlSchemeColon(value, offset)
	case '@':
		return context.ats
	case '\r':
		return true
	case ' ', '\t':
		return offset == textLineStart && !context.afterMarker && !context.marked ||
			offset+1 == len(value) && !context.followed ||
			offset+1 < len(value) && value[offset+1] == '\n' ||
			offset == 0 && context.opener != 0 ||
			offset+1 == len(value) && context.closer != 0
	case '.', ')':
		return orderedListMarkerPunctuation(value, offset, textLineStart) || char == '.' && context.wwwDots && wwwDot(value, offset)
	default:
		return false
	}
}

func escaped(char rune) string {
	switch char {
	case '&':
		return "&amp;"
	case ' ', '\t', '\r':
		return numericEntity(char)
	default:
		return "\\" + string(char)
	}
}

func loneCRAt(value string, index int) bool {
	return value[index] == '\r' && (index+1 == len(value) || value[index+1] != '\n')
}

func textEscape(char rune, tildeBackslash bool) string {
	if char == '~' && !tildeBackslash {
		return numericEntity(char)
	}
	return escaped(char)
}

type delimiterEscapes int

const (
	delimitersAsRuled delimiterEscapes = iota
	delimitersTildes
	delimitersAll
)

func delimitersInText(nodes []*Node) (held, lastHeld delimiterEscapes) {
	stars, codeStars, underscores := 0, 0, 0
	for _, node := range nodes {
		if node.Type != "text" {
			continue
		}
		marked := HasMark(node, "strong") || HasMark(node, "emphasis")
		if HasMark(node, "inlineCode") {
			if marked {
				codeStars++
			}
			continue
		}
		if strings.ContainsRune(node.Text, '~') {
			return delimitersTildes, delimitersTildes
		}
		stars += freeDelimiterRuns(node.Text, '*')
		underscores += freeDelimiterRuns(node.Text, '_')
		if marked {
			stars++
		}
	}
	return delimitersPairing(stars, underscores), delimitersPairing(stars+codeStars, underscores)
}

func delimitersPairing(stars, underscores int) delimiterEscapes {
	if stars >= 2 || underscores >= 2 {
		return delimitersAll
	}
	return delimitersAsRuled
}

func freeDelimiterRuns(text string, delimiter byte) int {
	runs := 0
	for start := 0; start < len(text); start++ {
		if text[start] != delimiter {
			continue
		}
		end := start + 1
		for end < len(text) && text[end] == delimiter {
			end++
		}
		before, after := byte('!'), byte('!')
		if start > 0 {
			before = text[start-1]
		}
		if end < len(text) {
			after = text[end]
		}
		if !isASCIIAlphaNumeric(before) && !isASCIIAlphaNumeric(after) && !(isLineWhitespace(before) && isLineWhitespace(after)) {
			runs++
		}
		start = end - 1
	}
	return runs
}

func isLineWhitespace(value byte) bool {
	return value == ' ' || value == '\t' || value == '\n'
}

// inlineSignature is what a run's read back is held to: each text's characters under its marks,
// a link's address and title among them, and each other node's type, its value, source and label,
// and a linked image's link and link title (imageLink), so a writing that loses or moves either
// does not read back.
func inlineSignature(nodes []*Node) []string {
	var signature []string
	lastMarks := ""
	for _, node := range nodes {
		if node.Type != "text" {
			value := attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()
			src := attrsOf[ImageAttrs](node.Attrs.Core).Src.Value()
			label := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value()
			link, linkTitle, _ := imageLink(node)
			signature = append(signature, node.Type+"|"+value+"|"+src+"|"+label+"|"+link+"|"+linkTitle)
			lastMarks = "\x00"
			continue
		}
		var marks []string
		for _, mark := range visibleMarks(node.Marks) {
			link := attrsOf[LinkAttrs](mark.Attrs.Core)
			href, title := link.Href.Value(), link.Title.Value()
			marks = append(marks, mark.Type+"|"+href+"|"+title)
		}
		key := strings.Join(marks, ",")
		if len(signature) > 0 && key == lastMarks {
			signature[len(signature)-1] += node.Text
			continue
		}
		signature = append(signature, key+"\x00"+node.Text)
		lastMarks = key
	}
	return signature
}

type lineStartVerdict int

const (
	lineStartUndecided lineStartVerdict = iota
	lineStartAsIs
	lineStartEscaped
	lineStartHeld
)

func lineStartOf(value string, lineStart, offset int, char rune, escape, paragraph bool) lineStartVerdict {
	switch {
	case offset == lineStart && (char == ' ' || char == '\t') && indentedCodeRun(value, offset):
		if escape {
			return lineStartEscaped
		}
		return lineStartHeld
	case paragraph && char != '\n' && jsWhitespace(char):
		return lineStartUndecided
	case paragraph && char == ':' && !escape:
		return lineStartHeld
	case char != ' ' && char != '\t' && blockStart(value, lineStart, offset):
		if !escape && lineStartMarker(value, offset, char) {
			return lineStartHeld
		}
		return lineStartAsIs
	case !blockStart(value, lineStart, offset):
		return lineStartAsIs
	}
	return lineStartUndecided
}

func lineStartMarker(value string, offset int, char rune) bool {
	if char == '[' {
		return taskCheckboxText(value, offset)
	}
	return strings.ContainsRune("-*_=~:<|", char)
}

func taskCheckboxText(value string, offset int) bool {
	rest := value[offset:]
	return len(rest) >= 3 && rest[0] == '[' && strings.ContainsRune(" xX", rune(rest[1])) && rest[2] == ']' &&
		(len(rest) == 3 || strings.IndexByte(" \t\n", rest[3]) >= 0)
}

func closesTypedBlock(line, prefix string) bool {
	return fenceColons(strings.TrimPrefix(line, prefix)) == 3
}

func typedFenceReach(typed, prefix string) bool {
	rest, ok := strings.CutPrefix(prefix, typed)
	return ok && len(rest) < 4 && strings.Trim(rest, " ") == ""
}

// lineReadsAsText reports whether a written line reads the same with its text's first character
// escaped as without it, so that the character needs no escape. When the line continues the same
// textblock, before is the line above it, and otherwise it is empty; a line right after inline
// HTML that needs the paragraph above it is read apart (endLine). A setext underline or a table delimiter
// row reads differently after a paragraph line. A line of another block, read without the lines
// above it, can make a block of its own - a previous list item's `---` or `<br>` - that is no reason
// to escape anything here. The lines are read as the content of the blockquotes their prefix opens, without
// the list indentation they share up to the indentation of that prefix, so a deeply nested item
// is not read as indented code while text that is itself indented still is. footnote is the
// label, as written, of the footnote definition the read begins with, or empty: its opener stands
// in the columns its later lines are indented, so the lines are read as its content with the
// opener written as those columns' spaces, and a quote opening its first line is read as the one
// its later lines carry. The spelling u, where a spelling judges the line, counts what it reads.
func lineReadsAsText(before, line, rewrittenLine, prefix, footnote string, u *spellBudget) bool {
	if footnote != "" {
		opener := "[^" + footnote + "]: "
		if before != "" {
			before = definitionIndent + strings.TrimPrefix(before, opener)
		} else {
			line = definitionIndent + strings.TrimPrefix(line, opener)
			rewrittenLine = definitionIndent + strings.TrimPrefix(rewrittenLine, opener)
		}
	}
	quote, indentation := splitPrefix(prefix)
	written := dedent(unquote(before+line, quote), indentation)
	rewritten := dedent(unquote(before+rewrittenLine, quote), indentation)
	return slices.Equal(blockKindsIn(written, u), blockKindsIn(rewritten, u))
}

const definitionIndent = "    "

func splitPrefix(prefix string) (quote string, indentation int) {
	if last := strings.LastIndexByte(prefix, '>'); last >= 0 {
		quote, prefix = prefix[:last+1], prefix[last+1:]
		if strings.HasPrefix(prefix, " ") {
			quote, prefix = quote+" ", prefix[1:]
		}
	}
	return quote, len(prefix) - len(strings.TrimLeft(prefix, " "))
}

func unquote(lines, quote string) string {
	if quote == "" {
		return lines
	}
	blank := strings.TrimRight(quote, " ")
	parts := strings.Split(lines, "\n")
	for index, line := range parts {
		if quotedBy(line, quote) {
			parts[index] = line[len(quote):]
		} else if quotedBy(line, blank) {
			parts[index] = line[len(blank):]
		}
	}
	return strings.Join(parts, "\n")
}

func quotedBy(line, quote string) bool {
	if len(line) < len(quote) {
		return false
	}
	for index := range len(quote) {
		if quote[index] != line[index] && (quote[index] != ' ' || !strings.ContainsRune("-+*.)0123456789", rune(line[index]))) {
			return false
		}
	}
	return true
}

func blockKinds(markdown string) []ast.NodeKind {
	return blockKindsIn(markdown, nil)
}

// blockKindsIn is blockKinds read for the spelling u, which counts what it reads.
func blockKindsIn(markdown string, u *spellBudget) []ast.NodeKind {
	source := []byte(markdown)
	if !loneCRsAsLineFeeds(source) {
		return sourceBlockKinds(source, u)
	}
	if kinds := sourceBlockKinds(source, u); kinds != nil {
		return kinds
	}
	return sourceBlockKinds([]byte(markdown), u)
}

func sourceBlockKinds(source []byte, u *spellBudget) []ast.NodeKind {
	root, err := blockReader.parse(source, false, u.reading(readBackBudget()), fromStart)
	if err != nil {
		return nil
	}
	var kinds []ast.NodeKind
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && (node.Type() == ast.TypeBlock || node.Kind() == extensionast.KindTaskCheckBox) {
			kinds = append(kinds, node.Kind())
		}
		return ast.WalkContinue, nil
	})
	return kinds
}

func dedent(lines string, limit int) string {
	shared := limit
	parts := strings.Split(lines, "\n")
	for _, line := range parts {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if spaces := len(line) - len(strings.TrimLeft(line, " ")); spaces < shared {
			shared = spaces
		}
	}
	if shared <= 0 {
		return lines
	}
	for index, line := range parts {
		if len(line) >= shared {
			parts[index] = line[shared:]
		} else {
			parts[index] = strings.TrimLeft(line, " ")
		}
	}
	return strings.Join(parts, "\n")
}

func blockStart(value string, lineStart, offset int) bool {
	if lineStart < 0 || lineStart > offset {
		return false
	}
	spaces := 0
	for index := lineStart; index < offset; index++ {
		switch value[index] {
		case ' ':
			spaces++
		case '\t':
		default:
			return false
		}
	}
	return spaces <= 3
}

func markerTerminator(value string, offset int) bool {
	return offset >= len(value) || value[offset] == ' ' || value[offset] == '\t' || value[offset] == '\n'
}

func atxHeadingRun(value string, offset int) bool {
	hashes := markerRun(value, offset)
	return hashes <= 6 && markerTerminator(value, offset+hashes)
}

func closingSequence(value string, offset int) bool {
	if offset > 0 && value[offset-1] != ' ' && value[offset-1] != '\t' {
		return false
	}
	return strings.Trim(value[offset+markerRun(value, offset):], " \t") == ""
}

func markerRun(value string, offset int) int {
	marker := value[offset]
	end := offset
	for end < len(value) && value[end] == marker {
		end++
	}
	return end - offset
}

func indentedCodeRun(value string, offset int) bool {
	spaces := 0
	for index := offset; index < len(value); index++ {
		switch value[index] {
		case '\t':
			return true
		case ' ':
			spaces++
			if spaces >= 4 {
				return true
			}
		default:
			return false
		}
	}
	return false
}

func numericEntity(char rune) string {
	return fmt.Sprintf("&#%d;", char)
}

func besideDelimiter(value string, offset int, delimiter byte, context escapeContext) bool {
	start, end := context.scan.delimiterBounds(offset, delimiter)
	return start == 0 && context.opener == delimiter || end == len(value) && context.closer == delimiter
}

func emphasisDelimiter(value string, offset int, delimiter byte, scan *forwardScan) bool {
	start, end := scan.delimiterBounds(offset, delimiter)
	before := start > 0 && isASCIIAlphaNumeric(value[start-1])
	after := end < len(value) && isASCIIAlphaNumeric(value[end])
	return (delimiter != '_' || !before || !after) && (before || after)
}

func footnoteReferenceText(value string, offset int, labels footnoteLabelSet, scan *forwardScan) bool {
	if offset+1 >= len(value) || value[offset+1] != '^' || len(labels.keys) == 0 {
		return false
	}
	closing := scan.indexFrom(offset+2, ']')
	if closing <= offset+2 {
		return false
	}
	label := value[offset+2 : closing]
	if len(label) > 4*labels.longestRuneCount || strings.Contains(label, "[") && !labels.hasBracket {
		return false
	}
	return labels.refersTo(label)
}

func linkOpener(value string, offset int, scan *forwardScan) bool {
	closing := scan.indexFrom(offset+1, ']')
	if closing < 0 {
		return false
	}
	return linkCloser(value, closing)
}

type forwardScan struct {
	value     string
	closer    [2]scanSlot
	delimiter [2]delimiterRun
}

type scanSlot struct {
	next, asked int
	seen        bool
}

type delimiterRun struct {
	start, end int
	seen       bool
}

func newForwardScan(value string) *forwardScan {
	return &forwardScan{value: value}
}

func (s *forwardScan) indexFrom(offset int, b byte) int {
	var slot *scanSlot
	switch b {
	case ']':
		slot = &s.closer[0]
	case '>':
		slot = &s.closer[1]
	default:
		panic("forwardScan asked for an unsupported closer")
	}
	if !slot.seen || offset < slot.asked || offset > slot.next {
		slot.seen, slot.asked = true, offset
		found := strings.IndexByte(s.value[offset:], b)
		if found < 0 {
			slot.next = len(s.value)
		} else {
			slot.next = offset + found
		}
		renderWork.Add(indexByteWork(len(s.value)-offset, found))
	}
	if slot.next == len(s.value) {
		return -1
	}
	return slot.next
}

func (s *forwardScan) delimiterBounds(offset int, b byte) (int, int) {
	var run *delimiterRun
	switch b {
	case '*':
		run = &s.delimiter[0]
	case '_':
		run = &s.delimiter[1]
	default:
		panic("forwardScan asked for an unsupported delimiter")
	}
	if !run.seen || offset < run.start || offset >= run.end {
		run.seen, run.start, run.end = true, offset, offset+1
		for run.start > 0 && s.value[run.start-1] == b {
			run.start--
		}
		for run.end < len(s.value) && s.value[run.end] == b {
			run.end++
		}
	}
	return run.start, run.end
}

func linkCloser(value string, offset int) bool {
	return offset+1 < len(value) && (value[offset+1] == '(' || value[offset+1] == ':')
}

type labelBrackets int

const (
	labelBracketsNone labelBrackets = iota
	labelBracketsWritten
	labelBracketsParagraph
	labelBracketsEscaped
)

func linkLabelBrackets(label string) labelBrackets {
	if bracketsBalance(label, false) {
		return labelBracketsWritten
	}
	if bracketsBalance(label, true) {
		return labelBracketsParagraph
	}
	return labelBracketsEscaped
}

func bracketsBalance(value string, paragraphRule bool) bool {
	depth := 0
	for offset := 0; offset < len(value); offset++ {
		switch value[offset] {
		case '[':
			depth++
		case paragraphEscapedBracket:
			if !paragraphRule {
				depth++
			}
		case ']':
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

const paragraphEscapedBracket = '\x00'

func linkLabel(nodes []*Node, index int, link Mark) string {
	var label strings.Builder
	for _, node := range nodes[index:] {
		if node.Type != "text" {
			break
		}
		marks := visibleMarks(node.Marks)
		if len(marks) == 0 || !sameMark(marks[0], link) {
			break
		}
		if HasMark(node, "inlineCode") {
			continue
		}
		scan := newForwardScan(node.Text)
		for offset := 0; offset < len(node.Text); offset++ {
			if node.Text[offset] == '[' && linkOpener(node.Text, offset, scan) {
				label.WriteByte(paragraphEscapedBracket)
				continue
			}
			label.WriteByte(node.Text[offset])
		}
	}
	return label.String()
}

func opensAngleConstruct(char byte) bool {
	return isASCIIAlphaNumeric(char) || char == '/' || char == '!' || char == '?'
}

func angleConstruct(value string, offset int, scan *forwardScan) bool {
	if offset+1 >= len(value) || !opensAngleConstruct(value[offset+1]) {
		return false
	}
	return scan.indexFrom(offset+1, '>') >= 0
}

func entityReference(value string, offset int) bool {
	end := offset + 1
	for end < len(value) && (isASCIIAlphaNumeric(value[end]) || value[end] == '#') {
		end++
	}
	return end < len(value) && value[end] == ';'
}

func urlSchemeColon(value string, offset int) bool {
	return offset >= len("http") && strings.EqualFold(value[offset-len("http"):offset], "http") ||
		offset >= len("https") && strings.EqualFold(value[offset-len("https"):offset], "https")
}

func wwwDot(value string, offset int) bool {
	return offset >= len("www") && strings.EqualFold(value[offset-len("www"):offset], "www")
}

func isASCIIAlphaNumeric(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' || value >= '0' && value <= '9'
}

func isASCIIPunctuation(value byte) bool {
	return value >= '!' && value <= '/' || value >= ':' && value <= '@' || value >= '[' && value <= '`' || value >= '{' && value <= '~'
}

func orderedListMarkerPunctuation(value string, offset int, lineStart int) bool {
	if !markerTerminator(value, offset+1) {
		return false
	}
	start := offset
	for start > 0 && value[start-1] >= '0' && value[start-1] <= '9' {
		start--
	}
	return start < offset && blockStart(value, lineStart, start)
}

func imageAlt(alt string, context inlineContext) string {
	if plainAlt(alt) {
		return strings.ReplaceAll(alt, "\r", "&#13;")
	}
	written := escapeTablePipes(strings.ReplaceAll(strings.ReplaceAll(alt, "]", "\\]"), "\r", "&#13;"), context.tableCell)
	writtenDepth := altReadsBack(written, alt, context)
	if writtenDepth == 2 {
		return written
	}
	var out strings.Builder
	for index := range len(alt) {
		switch {
		case alt[index] == '\n':
			out.WriteString("&#10;")
		case alt[index] == '\r':
			out.WriteString("&#13;")
		case isASCIIPunctuation(alt[index]) && (alt[index] != '|' || !context.tableCell):
			out.WriteString(escaped(rune(alt[index])))
		default:
			out.WriteByte(alt[index])
		}
	}
	fallback := escapeTablePipes(out.String(), context.tableCell)
	if altReadsBack(fallback, alt, context) > writtenDepth {
		return fallback
	}
	return written
}

func plainAlt(alt string) bool {
	for index := range len(alt) {
		if isASCIIPunctuation(alt[index]) || alt[index] == '\n' {
			return false
		}
	}
	return true
}

func altReadsBack(written, alt string, context inlineContext) int {
	image := "![" + written + "](u)"
	var markdown string
	switch {
	case context.tableCell:
		markdown = "| h |\n| - |\n| " + image + " |\n"
	case context.heading:
		markdown = "# " + image + "\n"
	default:
		markdown = image + "\n"
	}
	doc, err := parseStamped(markdown, dropLeadingMark, context.spelling.reading(NewWriteBudget()))
	if err != nil || len(doc.Children) != 1 {
		return 0
	}
	block := doc.Children[0]
	if context.tableCell {
		if block.Type != "table" || len(block.Children) != 2 {
			return 0
		}
		block = block.Children[1].Children[0].Children[0]
	}
	if !isAlt(block.Children, alt) {
		return 0
	}
	if nodes, err := readInline(image, storedMarkdown.run, withSpelling(parser.NewContext(), context.spelling), nil); err == nil && isAlt(nodes, alt) {
		return 2
	}
	return 1
}

func isAlt(nodes []*Node, alt string) bool {
	if len(nodes) != 1 || nodes[0].Type != "image" {
		return false
	}
	got := attrsOf[ImageAttrs](nodes[0].Attrs.Core).Alt.Value()
	return got == alt
}

// escapedByBackslashes reports whether the character at index stands after an odd run of
// backslashes. The browser editor's parser pairs backslashes before a pipe, so in a table row a
// `|` after an odd run is the cell's text and one after an even run, none included, ends the cell;
// goldmark's own split takes any backslash right before a pipe as escaping it, and the reader
// splits its cells again where the two differ (splitAtEvenEscapedPipes), so both parses pair them.
func escapedByBackslashes[T string | []byte](value T, index int) bool {
	run := 0
	for run < index && value[index-1-run] == '\\' {
		run++
	}
	return run%2 == 1
}
