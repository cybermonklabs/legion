package text

import (
	"cmp"
	"slices"
	"strings"
)

// CodeRange is one code context of a body, the half-open byte range [Start, End) codeRanges
// reads (see there for what it reads and what it deliberately does not). Block is true for a
// fenced or an indented code block, which runs from the first byte of its opening line,
// containers' markers included, to the end of its last line, and false for a code span. codeRanges
// sets it as it places the range, so CodeRanges tells the two apart without working it out again.
type CodeRange struct {
	Start int
	End   int
	Block bool
}

type container struct {
	quote    bool
	content  int
	listType byte
	nest     int
}

const tabWidth = 4

const maxBlockNesting = 100

type leafKind uint8

const (
	noLeaf leafKind = iota
	fencedLeaf
	indentedLeaf
)

func codeRanges(body string) []CodeRange {
	return CodeRangesBesideLinks(body, nil)
}

func readCodeRanges(text string, tail LinkTail) []CodeRange {
	blocks, breaks, quoted := codeBlocks(text)
	html := newHTMLReader(text, quoted)
	if len(blocks) == 0 {
		return appendCodeSpans(nil, &html, 0, len(text), breaks, tail)
	}
	ranges := make([]CodeRange, 0, 2*len(blocks)+1)
	at := 0
	for _, block := range blocks {
		ranges = appendCodeSpans(ranges, &html, at, block.Start, breaks, tail)
		block.Block = true
		ranges = append(ranges, block)
		at = block.End
	}
	return appendCodeSpans(ranges, &html, at, len(text), breaks, tail)
}

// CodeBlockLines reports, for each line of body as strings.Split cuts it at its line feeds,
// whether a fenced or an indented code block holds the line's start, as codeRanges reads body:
// after the one byte order mark body may start with, which holds no line feed, so the lines are
// body's. It is the reading of which lines are code for a reader that scans a body line by line,
// the load test's replay scanners among them. It reads the body whole, a front matter's lines like
// any other lines, and a fence's own lines are its block's.
func CodeBlockLines(body string) []bool {
	unmarked, _ := WithoutLeadingMark(body)
	blocks, _, _ := codeBlocks(unmarked)
	code := make([]bool, 0, strings.Count(unmarked, "\n")+1)
	for start := 0; ; {
		code = append(code, InCode(blocks, start))
		end := strings.IndexByte(unmarked[start:], '\n')
		if end < 0 {
			return code
		}
		start += end + 1
	}
}

// ByteOrderMark is U+FEFF, which a reader of a whole text drops where the text starts with it, as
// the browser's reader does (micromark's preprocess) and pmdoc's parse does: one, before the
// text's first line. A second after it, and one anywhere else, is text.
const ByteOrderMark = "\ufeff"

// WithoutLeadingMark is text without the one byte order mark it may start with, and mark, how many
// bytes that dropped: 3, or 0 where text does not start with it. It reads text's first bytes alone
// and answers a slice of text, so a text without the mark costs nothing.
func WithoutLeadingMark(text string) (rest string, mark int) {
	rest, found := strings.CutPrefix(text, ByteOrderMark)
	if found {
		mark = len(ByteOrderMark)
	}
	return rest, mark
}

// CodeRanges is every code context of body, in order and never overlapping, each telling a block
// from a span: what a reader outside this package needs to cut a body without cutting into its
// code, which a search snippet does (pmdoc.SearchSnippet). It is codeRanges' own answer, each
// range's kind included, so a reference this package reads as written in code is in code for that
// reader too.
func CodeRanges(body string) []CodeRange {
	return codeRanges(body)
}

// LinkTail reads the tail of an inline link for CodeRangesBesideLinks: opener is where the `[` that
// opens the link's words stands, closer where the `]` that closes them stands, and end where the
// text of the paragraph that holds both ends, each an offset into the body. It answers where the
// tail - the address and the title in parentheses right after closer - ends, no further than end,
// or closer+1 where no tail follows closer, which closes no link.
type LinkTail func(opener, closer, end int) int

// CodeRangesBesideLinks is CodeRanges of body read beside the inline links tail reads, where tail
// is set: the code span reader takes each `[` of a paragraph's text that no backslash, code span,
// raw HTML or autolink holds as the opening of a link's words, brackets nesting, asks tail at each
// `]` that closes one, and reads on from where tail answers. So a backtick in a link's address or
// title, which CommonMark reads at the link's `]`, before any code span after it, opens no span
// and closes none, while a `[` or a `]` inside a code span that opened before it is the span's
// text. tail is asked about offsets into body, a leading byte order mark's three bytes in them. A
// reader that reads links itself reads its code with them; CodeRanges, which reads no link, is
// what a reference reads (InCode) and what the dashboard's reader matches.
func CodeRangesBesideLinks(body string, tail LinkTail) []CodeRange {
	unmarked, mark := WithoutLeadingMark(body)
	if tail != nil && mark > 0 {
		inBody := tail
		tail = func(opener, closer, end int) int { return inBody(opener+mark, closer+mark, end+mark) - mark }
	}
	ranges := readCodeRanges(unmarked, tail)
	if mark > 0 {
		for index := range ranges {
			ranges[index].Start += mark
			ranges[index].End += mark
		}
	}
	return ranges
}

// InCode reports whether the byte at offset is inside one of ranges, which codeRanges wrote in
// order: the reference whose first character it is was written in a code context.
func InCode(ranges []CodeRange, offset int) bool {
	_, found := slices.BinarySearchFunc(ranges, offset, func(candidate CodeRange, offset int) int {
		switch {
		case candidate.End <= offset:
			return -1
		case candidate.Start > offset:
			return 1
		}
		return 0
	})
	return found
}

func codeBlocks(body string) (blocks []CodeRange, breaks []int, quoted []quotedLine) {
	var stack []container
	paragraph := false
	leaf := noLeaf
	start, last := 0, 0
	var fenceChar byte
	fenceWidth := 0

	for at := 0; at < len(body); {
		end, next := lineBounds(body, at)
		matched, content, col := matchContainers(body, at, end, stack)
		indent, column := indentEnd(body, content, end, col)

		switch leaf {
		case fencedLeaf:
			if matched == len(stack) {
				if column-col <= 3 && closesFence(body, indent, end, fenceChar, fenceWidth) {
					blocks = append(blocks, CodeRange{Start: start, End: next})
					leaf = noLeaf
				}
				at = next
				continue
			}
			blocks = append(blocks, CodeRange{Start: start, End: at})
			leaf = noLeaf
		case indentedLeaf:
			if matched == len(stack) {
				if indent >= end {
					at = next
					continue
				}
				if column-col >= 4 {
					last, at = next, next
					continue
				}
			}
			blocks = append(blocks, CodeRange{Start: start, End: last})
			leaf = noLeaf
		}

		depth := matched
		around := 0
		if matched > 0 {
			around = stack[matched-1].nest
		}
		thematic := false
		setext := false
		for indent < end && column-col <= 3 {
			if paragraph && depth == matched && matched == len(stack) &&
				isSetextUnderline(body, indent, end) {
				setext = true
				break
			}
			if body[indent] == '>' {
				if around+1 > maxBlockNesting {
					break
				}
				around++
				stack = append(stack[:depth], container{quote: true, nest: around})
				depth++
				content, col = quoteContent(body, indent, end, column)
				paragraph = false
				indent, column = indentEnd(body, content, end, col)
				continue
			}
			if isThematicBreak(body, indent, end) {
				thematic = true
				break
			}
			if past, ok := footnoteDefinition(body, indent, end); ok {
				note := container{content: col + 4}
				if depth > 0 {
					note.nest = stack[depth-1].nest
				}
				stack = append(stack[:depth], note)
				around = 0
				depth++
				content, col = past, column+(past-indent)
				paragraph = false
				indent, column = indentEnd(body, content, end, col)
				continue
			}
			itemContent, itemColumn, itemIndent, listType, ok := listMarker(
				body, indent, end, column, paragraph && matched == len(stack),
			)
			if !ok {
				break
			}
			nest := around + 2
			if depth == matched && depth < len(stack) && stack[depth].listType == listType {
				nest = stack[depth].nest
			} else if nest > maxBlockNesting {
				break
			}
			around = nest
			stack = append(stack[:depth], container{content: itemIndent, listType: listType, nest: nest})
			depth++
			content, col = itemContent, itemColumn
			paragraph = false
			indent, column = indentEnd(body, content, end, col)
		}

		ends := depth > matched
		heading := false
		prose := false
		switch {
		case setext:
			ends, heading = true, true
		case indent >= end || thematic:
			ends = true
		case column-col >= 4 && !paragraph:
			leaf, start, last = indentedLeaf, at, next
		case column-col <= 3:
			char, width, ok := fenceOpener(body, indent, end)
			switch {
			case ok:
				leaf, start, fenceChar, fenceWidth = fencedLeaf, at, char, width
			case isATXHeading(body, indent, end):
				ends, heading = true, true
			default:
				prose = true
			}
		default:
			prose = true
		}
		if ends {
			breaks = append(breaks, at)
		}
		if heading {
			breaks = append(breaks, next)
		}
		if prose && paragraph && depth == matched && strings.IndexByte(body[at:content], '>') >= 0 {
			quoted = append(quoted, quotedLine{start: at, text: content})
		}
		if !prose || !paragraph || depth > matched {
			stack = stack[:depth]
		}
		paragraph = prose
		at = next
	}

	switch leaf {
	case fencedLeaf:
		blocks = append(blocks, CodeRange{Start: start, End: len(body)})
	case indentedLeaf:
		blocks = append(blocks, CodeRange{Start: start, End: last})
	}
	return blocks, breaks, quoted
}

func matchContainers(body string, at, end int, stack []container) (matched, content, col int) {
	content = at
	for matched < len(stack) {
		if stack[matched].quote {
			marker, column := indentEnd(body, content, end, col)
			if marker >= end || column-col > 3 || body[marker] != '>' {
				return
			}
			content, col = quoteContent(body, marker, end, column)
			matched++
			continue
		}
		if isBlank(body, content, end) {
			matched++
			continue
		}
		past, column := indentTo(body, content, end, col, stack[matched].content)
		if column < stack[matched].content {
			return
		}
		content, col = past, column
		matched++
	}
	return
}

func quoteContent(body string, marker, end, col int) (int, int) {
	past, column := marker+1, col+1
	if past < end {
		switch body[past] {
		case ' ':
			return past + 1, column + 1
		case '\t':
			return past + 1, column + tabWidth - column%tabWidth
		}
	}
	return past, column
}

func listMarker(body string, marker, end, col int, paragraph bool) (content, column, indent int, listType byte, ok bool) {
	past := marker
	switch body[marker] {
	case '-', '+', '*':
		past++
	default:
		digits := past
		for past < end && body[past] >= '0' && body[past] <= '9' {
			past++
		}
		if past == digits || past-digits > 9 || past >= end || (body[past] != '.' && body[past] != ')') {
			return 0, 0, 0, 0, false
		}
		if paragraph && (past-digits != 1 || body[digits] != '1') {
			return 0, 0, 0, 0, false
		}
		past++
	}
	listType = body[past-1]
	width := col + past - marker
	spaces, spacesColumn := indentEnd(body, past, end, width)
	if spaces >= end {
		if paragraph {
			return 0, 0, 0, 0, false
		}
		return past, width, width + 1, listType, true
	}
	if spaces == past {
		return 0, 0, 0, 0, false
	}
	if spacesColumn-width > 4 && body[past] == ' ' {
		return past + 1, width + 1, width + 1, listType, true
	}
	return spaces, spacesColumn, spacesColumn, listType, true
}

func isThematicBreak(body string, from, end int) bool {
	char := body[from]
	if char != '-' && char != '_' && char != '*' {
		return false
	}
	count := 0
	for at := from; at < end; at++ {
		switch body[at] {
		case char:
			count++
		case ' ', '\t':
		default:
			return false
		}
	}
	return count >= 3
}

func isATXHeading(body string, from, end int) bool {
	at := from
	for at < end && body[at] == '#' {
		at++
	}
	if at == from || at-from > 6 {
		return false
	}
	return at >= end || body[at] == ' ' || body[at] == '\t'
}

func isSetextUnderline(body string, from, end int) bool {
	if from >= end || (body[from] != '=' && body[from] != '-') {
		return false
	}
	at := from
	for at < end && body[at] == body[from] {
		at++
	}
	return isBlank(body, at, end)
}

func footnoteDefinition(body string, from, end int) (int, bool) {
	if from+1 >= end || body[from] != '[' || body[from+1] != '^' {
		return from, false
	}
	at := from + 2
	for at < end && body[at] != ']' {
		char := body[at]
		if char == '[' || char == ' ' || char == '\t' {
			return from, false
		}
		at++
	}
	if at >= end || at == from+2 || at+1 >= end || body[at+1] != ':' {
		return from, false
	}
	at += 2
	if at < end && (body[at] == ' ' || body[at] == '\t') {
		at++
	}
	return at, true
}

func indentEnd(body string, at, end, col int) (int, int) {
	for at < end {
		switch body[at] {
		case ' ':
			col++
		case '\t':
			col += tabWidth - col%tabWidth
		default:
			return at, col
		}
		at++
	}
	return at, col
}

func indentTo(body string, at, end, col, want int) (int, int) {
	for at < end && col < want {
		switch body[at] {
		case ' ':
			col++
		case '\t':
			col += tabWidth - col%tabWidth
		default:
			return at, col
		}
		at++
	}
	return at, col
}

func appendCodeSpans(spans []CodeRange, html *htmlReader, from, to int, breaks []int, tail LinkTail) []CodeRange {
	index, _ := slices.BinarySearch(breaks, from+1)
	start := from
	for ; index < len(breaks) && breaks[index] < to; index++ {
		spans = appendParagraphSpans(spans, html, start, breaks[index], tail)
		start = breaks[index]
	}
	return appendParagraphSpans(spans, html, start, to, tail)
}

func appendParagraphSpans(spans []CodeRange, html *htmlReader, from, to int, tail LinkTail) []CodeRange {
	body := html.body
	var opens []int
	for at := from; at < to; {
		switch body[at] {
		case '\\':
			at += 2
			continue
		case '<':
			if end := html.constructEnd(at, to); end > at {
				at = end
			} else {
				at++
			}
			continue
		case '[':
			if tail != nil {
				opens = append(opens, at)
			}
			at++
			continue
		case ']':
			if tail == nil || len(opens) == 0 {
				at++
				continue
			}
			open := opens[len(opens)-1]
			opens = opens[:len(opens)-1]
			at = max(tail(open, at, to), at+1)
			continue
		case '`':
		default:
			at++
			continue
		}
		opener := BacktickRunEnd(body, at, to)
		width := opener - at
		closer := nextBacktickRun(body, opener, to, width)
		if closer < 0 {
			at = opener
			continue
		}
		spans = append(spans, CodeRange{Start: at, End: closer + width})
		at = closer + width
	}
	return spans
}

// BacktickRunEnd is the end of the run of backticks starting at offset, within [offset, to).
func BacktickRunEnd(text string, offset, to int) int {
	for offset < to && text[offset] == '`' {
		offset++
	}
	return offset
}

func nextBacktickRun(text string, from, to, width int) int {
	for at := from; at < to; {
		found := strings.IndexByte(text[at:to], '`')
		if found < 0 {
			return -1
		}
		start := at + found
		at = BacktickRunEnd(text, start, to)
		if at-start == width {
			return start
		}
	}
	return -1
}

type quotedLine struct {
	start int
	text  int
}

const (
	commentCloser = iota
	instructionCloser
	cdataCloser
	declarationCloser
	closerKinds
)

var htmlClosers = [closerKinds]string{"-->", "?>", "]]>", ">"}

type htmlReader struct {
	body     string
	quoted   []quotedLine
	searches [closerKinds]closerSearch
}

type closerSearch struct {
	from  int
	found int
}

func newHTMLReader(body string, quoted []quotedLine) htmlReader {
	reader := htmlReader{body: body, quoted: quoted}
	for kind := range reader.searches {
		reader.searches[kind].from = -1
	}
	return reader
}

func (r *htmlReader) constructEnd(at, to int) int {
	if end := autolinkEnd(r.body, at, to); end >= 0 {
		return end
	}
	body := r.body
	if at+2 >= to {
		return -1
	}
	switch next := body[at+1]; {
	case isASCIILetter(next):
		return r.openTagEnd(at+2, to)
	case next == '/':
		if isASCIILetter(body[at+2]) {
			return r.closingTagEnd(at+3, to)
		}
	case next == '?':
		return r.closerEnd(instructionCloser, at+2, to)
	case next == '!':
		switch rest := body[at+2 : to]; {
		case strings.HasPrefix(rest, "--"):
			return r.closerEnd(commentCloser, at+2, to)
		case strings.HasPrefix(rest, "[CDATA["):
			return r.closerEnd(cdataCloser, at+len("<![CDATA["), to)
		case isASCIILetter(rest[0]):
			return r.closerEnd(declarationCloser, at+3, to)
		}
	}
	return -1
}

func (r *htmlReader) openTagEnd(at, to int) int {
	body := r.body
	for at < to && (isASCIIAlphanumeric(body[at]) || body[at] == '-') {
		at++
	}
	for {
		space := r.tagSpaceEnd(at, to)
		if space >= to {
			return -1
		}
		switch char := body[space]; {
		case char == '>':
			return space + 1
		case char == '/':
			if space+1 < to && body[space+1] == '>' {
				return space + 2
			}
			return -1
		case space == at || !isASCIILetter(char) && char != '_' && char != ':':
			return -1
		}
		at = space + 1
		for at < to && (isASCIIAlphanumeric(body[at]) || strings.IndexByte("_.:-", body[at]) >= 0) {
			at++
		}
		equals := r.tagSpaceEnd(at, to)
		if equals >= to || body[equals] != '=' {
			continue
		}
		value := r.tagSpaceEnd(equals+1, to)
		if value >= to {
			return -1
		}
		switch quote := body[value]; quote {
		case '"', '\'':
			closing := strings.IndexByte(body[value+1:to], quote)
			if closing < 0 {
				return -1
			}
			at = value + 1 + closing + 1
		default:
			at = value
			for at < to && strings.IndexByte(" \t\n\r\"'=<>`", body[at]) < 0 {
				at++
			}
			if at == value {
				return -1
			}
		}
	}
}

func (r *htmlReader) closingTagEnd(at, to int) int {
	body := r.body
	for at < to && (isASCIIAlphanumeric(body[at]) || body[at] == '-') {
		at++
	}
	at = r.tagSpaceEnd(at, to)
	if at < to && body[at] == '>' {
		return at + 1
	}
	return -1
}

func (r *htmlReader) tagSpaceEnd(at, to int) int {
	for at < to {
		switch r.body[at] {
		case ' ', '\t', '\r':
			at++
		case '\n':
			at = r.lineText(at + 1)
		default:
			return at
		}
	}
	return at
}

func (r *htmlReader) closerEnd(kind, from, to int) int {
	found := r.closer(kind, from)
	if found < 0 || found+len(htmlClosers[kind]) > to {
		return -1
	}
	return found + len(htmlClosers[kind])
}

func (r *htmlReader) closer(kind, from int) int {
	search := &r.searches[kind]
	if search.from >= 0 && search.from <= from && (search.found < 0 || from <= search.found) {
		return search.found
	}
	found := -1
	for at := from; ; {
		index := strings.Index(r.body[at:], htmlClosers[kind])
		if index < 0 {
			break
		}
		if kind != declarationCloser || !r.isQuoteMarker(at+index) {
			found = at + index
			break
		}
		at += index + 1
	}
	search.from, search.found = from, found
	return found
}

func (r *htmlReader) lineText(start int) int {
	index, found := slices.BinarySearchFunc(r.quoted, start, compareLineStart)
	if found {
		return r.quoted[index].text
	}
	return start
}

func (r *htmlReader) isQuoteMarker(offset int) bool {
	index, found := slices.BinarySearchFunc(r.quoted, offset, compareLineStart)
	if !found {
		index--
	}
	return index >= 0 && offset < r.quoted[index].text
}

func compareLineStart(line quotedLine, offset int) int {
	return cmp.Compare(line.start, offset)
}

func autolinkEnd(body string, at, to int) int {
	end := at + 1
	for end < to && body[end] > ' ' && body[end] != '<' && body[end] != '>' && body[end] != 0x7f {
		end++
	}
	if end >= to || body[end] != '>' {
		return -1
	}
	if address := body[at+1 : end]; isURIAutolink(address) || isEmailAutolink(address) {
		return end + 1
	}
	return -1
}

func isURIAutolink(address string) bool {
	colon := strings.IndexByte(address, ':')
	if colon < 2 || colon > 32 || !isASCIILetter(address[0]) {
		return false
	}
	for index := 1; index < colon; index++ {
		if char := address[index]; !isASCIIAlphanumeric(char) && char != '+' && char != '.' && char != '-' {
			return false
		}
	}
	return true
}

func isEmailAutolink(address string) bool {
	at := strings.IndexByte(address, '@')
	if at < 1 {
		return false
	}
	for index := range at {
		if char := address[index]; !isASCIIAlphanumeric(char) && strings.IndexByte(".!#$%&'*+/=?^_`{|}~-", char) < 0 {
			return false
		}
	}
	for label := at + 1; ; {
		end := label
		for end < len(address) && (isASCIIAlphanumeric(address[end]) || address[end] == '-') {
			end++
		}
		if end == label || end-label > 63 || address[label] == '-' || address[end-1] == '-' {
			return false
		}
		if end == len(address) {
			return true
		}
		if address[end] != '.' {
			return false
		}
		label = end + 1
	}
}

func isASCIILetter(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
}

func isASCIIAlphanumeric(char byte) bool {
	return isASCIILetter(char) || IsDigitByte(char)
}

func lineBounds(body string, offset int) (end, next int) {
	found := strings.IndexByte(body[offset:], '\n')
	if found < 0 {
		return len(body), len(body)
	}
	end = offset + found
	if end > offset && body[end-1] == '\r' {
		return end - 1, end + 1
	}
	return end, end + 1
}

func isBlank(body string, at, end int) bool {
	for ; at < end; at++ {
		if body[at] != ' ' && body[at] != '\t' {
			return false
		}
	}
	return true
}

func fenceOpener(body string, at, end int) (char byte, width int, ok bool) {
	char = body[at]
	if char != '`' && char != '~' {
		return 0, 0, false
	}
	past := at
	for past < end && body[past] == char {
		past++
	}
	width = past - at
	if width < 3 || (char == '`' && strings.IndexByte(body[past:end], '`') >= 0) {
		return 0, 0, false
	}
	return char, width, true
}

func closesFence(body string, at, end int, char byte, width int) bool {
	past := at
	for past < end && body[past] == char {
		past++
	}
	return past-at >= width && isBlank(body, past, end)
}
