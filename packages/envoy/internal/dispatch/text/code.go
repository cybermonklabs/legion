package text

import (
	"cmp"
	"slices"
	"strings"
)

type CodeRange struct {
	Start int
	End   int
	Block bool
}

type container struct {
	quote    bool
	colons   int
	offset   int
	listType byte
	empty    bool
	nest     int
	quotes   int
	last     childKind
	content  int
}

type childKind uint8

const (
	noChild childKind = iota
	otherChild
	quoteChild
	listChild
)

type rowKind uint8

const (
	blankRow rowKind = iota
	quoteRow
	textRow
)

const tabWidth = 4

const maxBlockNesting = 100

type leafKind uint8

const (
	noLeaf leafKind = iota
	fencedLeaf
	indentedLeaf
	htmlLeaf
)

func codeRanges(body string) []CodeRange {
	return CodeRangesBesideLinks(body, nil)
}

func readCodeRanges(text string, tail LinkTail) []CodeRange {
	blocks, breaks, quoted, _ := codeBlocks(text)
	html := newHTMLReader(text, quoted)
	if len(blocks) == 0 {
		return appendCodeSpans(nil, &html, 0, len(text), breaks, tail)
	}
	ranges := make([]CodeRange, 0, 2*len(blocks)+1)
	at := 0
	for _, block := range blocks {
		ranges = appendCodeSpans(ranges, &html, at, block.Start, breaks, tail)
		if block.Block {
			ranges = append(ranges, block)
		}
		at = block.End
	}
	return appendCodeSpans(ranges, &html, at, len(text), breaks, tail)
}

func CodeBlockLines(body string) (code, opens []bool) {
	unmarked, _ := WithoutLeadingMark(body)
	blocks, _, _, _ := codeBlocks(unmarked)
	blocks = slices.DeleteFunc(blocks, func(block CodeRange) bool { return !block.Block })
	lines := strings.Count(unmarked, "\n") + 1
	code, opens = make([]bool, 0, lines), make([]bool, 0, lines)
	for start := 0; ; {
		_, first := slices.BinarySearchFunc(blocks, start, func(block CodeRange, line int) int {
			return cmp.Compare(block.Start, line)
		})
		code, opens = append(code, InCode(blocks, start)), append(opens, first)
		end := strings.IndexByte(unmarked[start:], '\n')
		if end < 0 {
			return code, opens
		}
		start += end + 1
	}
}

// Fence is one fenced code block, the lines text[Start:End]. Info is what its opening line says after the marker. Body is the lines
// between its fences, each with the markers of the containers that hold the block. Open tells a block that no fence closes: it ends
// where its container does, or the text. Where the opening line also opens a container that goes on after the block, such as a list
// item, that container's content starts at Marker on that line and goes on at Next. Else both are 0.
type Fence struct {
	Start, End   int
	Marker, Next int
	Info, Body   string
	Open         bool
}

// Fences reports the fenced code blocks of text in their order.
func Fences(text string) []Fence {
	unmarked, mark := WithoutLeadingMark(text)
	_, _, _, fences := codeBlocks(unmarked)
	for index := range fences {
		fences[index].Start += mark
		fences[index].End += mark
		if fences[index].Marker > 0 {
			fences[index].Marker += mark
			fences[index].Next += mark
		}
	}
	return fences
}

const ByteOrderMark = "\ufeff"

func WithoutLeadingMark(text string) (rest string, mark int) {
	rest, found := strings.CutPrefix(text, ByteOrderMark)
	if found {
		mark = len(ByteOrderMark)
	}
	return rest, mark
}

func CodeRanges(body string) []CodeRange {
	return codeRanges(body)
}

type LinkTail func(opener, closer, end int) int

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

type blockReader struct {
	stack          []container
	last           childKind
	paragraph      bool
	table          ParagraphTable
	emptyThenBlank bool
	row, before    rowKind
	code           struct {
		live, holdsLists bool
		depth            int
		since            rowKind
	}
}

func codeBlocks(body string) (blocks []CodeRange, breaks []int, quoted []quotedLine, fences []Fence) {
	var reader blockReader
	leaf := noLeaf
	start, last := 0, 0
	var fenceChar byte
	fenceWidth, content := 0, 0
	info, ended := "", false
	var html HTMLBlockKind
	from, unclosed := frontMatterEnd(body)
	if from > 0 {
		breaks = append(breaks, from)
	}

	for at := from; at < len(body); {
		end, next := lineBounds(body, at)
		reader.before, reader.row = reader.row, readRow(body, at, end)
		line := lineCursor{body: body, end: end, at: at}
		matched, sameList := reader.match(&line)
		open := matched == len(reader.stack)
		width, indent, column := line.indent()

		switch leaf {
		case fencedLeaf:
			if open {
				if width <= 3 && closesFence(body, indent, end, fenceChar, fenceWidth) {
					blocks = append(blocks, CodeRange{Start: start, End: next, Block: true})
					fences = append(fences, Fence{Start: start, End: next, Info: info, Body: body[content:at]})
					leaf, ended = noLeaf, true
				}
				at = next
				continue
			}
			blocks = append(blocks, CodeRange{Start: start, End: at, Block: true})
			fences = append(fences, Fence{Start: start, End: at, Info: info, Body: body[content:at], Open: true})
			leaf, ended = noLeaf, true
		case htmlLeaf:
			if open {
				if ClosesHTMLBlock(html, body[line.at:end]) {
					blocks = append(blocks, CodeRange{Start: start, End: next})
					leaf = noLeaf
				}
				at = next
				continue
			}
			blocks = append(blocks, CodeRange{Start: start, End: at})
			leaf = noLeaf
		case indentedLeaf:
			if open {
				if indent >= end {
					reader.code.since = max(reader.code.since, reader.row)
					at = next
					continue
				}
				if width >= 4 {
					reader.code.since = blankRow
					last, at = next, next
					continue
				}
			}
			blocks = append(blocks, CodeRange{Start: start, End: last, Block: true})
			leaf = noLeaf
		}

		if ended && indent < end {
			ended = false
			if fence := &fences[len(fences)-1]; matched > 0 && reader.stack[matched-1].content > fence.Start {
				fence.Marker, fence.Next = reader.stack[matched-1].content, indent
				if width > 3 {
					fence.Next = line.at
				}
			}
		}

		depth := matched
		around := 0
		if matched > 0 {
			around = reader.stack[matched-1].nest
		}
		continues := reader.paragraph
		thematic := false
		alone := false
		for indent < end && width <= 3 {
			if depth > matched {
				reader.stack[depth-1].content = indent
			}
			if continues && open && depth == matched && isSetextUnderline(body, indent, end) {
				heading, ends := reader.table.Underlined(body[indent:end])
				if heading {
					alone = true
					break
				}
				if ends {
					continues, reader.paragraph = false, false
				}
			}
			held := unclosed && depth == 0
			if body[indent] == '>' {
				if held || around+1 > maxBlockNesting {
					break
				}
				around++
				reader.open(depth, quoteChild, container{quote: true, nest: around})
				depth++
				line.takeQuoteMarker(indent, column)
				continues = false
				width, indent, column = line.indent()
				continue
			}
			if isThematicBreak(body, indent, end) {
				thematic = true
				break
			}
			if past, ok := footnoteDefinition(body, indent, end); ok {
				if held {
					break
				}
				note := container{offset: 4}
				if depth > 0 {
					note.nest = reader.stack[depth-1].nest
				}
				reader.open(depth, otherChild, note)
				around = 0
				depth++
				line.moveTo(past)
				continues = false
				width, indent, column = line.indent()
				continue
			}
			if _, _, ok := ParseDirectiveOpen(body[indent:end], nil); ok {
				if held || around+1 > maxBlockNesting {
					break
				}
				alone = true
				reader.open(depth, otherChild, container{colons: ColonRun(body[indent:end]), offset: width, nest: around + 1})
				depth++
				line.moveTo(end)
				width, indent, _ = line.indent()
				break
			}
			marker, ok := readListMarker(body, indent, end)
			sibling := sameList && depth == matched
			if !ok || held || !sibling && !marker.interrupts && reader.refusesList(matched, depth, open) {
				break
			}
			nest := around + 2
			if sibling {
				nest = reader.stack[depth].nest
			} else if nest > maxBlockNesting {
				break
			}
			around = nest
			outer := line.column
			line.moveTo(marker.end)
			spacing, _, _ := line.indent()
			if marker.empty || spacing > 4 {
				spacing = 1
			}
			reader.open(depth, listChild, container{
				offset: line.column - outer + spacing, listType: body[marker.end-1], empty: marker.empty, nest: nest,
			})
			reader.emptyThenBlank = false
			depth++
			if !marker.empty {
				line.skip(spacing)
			}
			continues = false
			width, indent, column = line.indent()
		}

		ends := depth > matched
		heading := false
		prose := false
		switch {
		case alone:
			ends, heading = true, true
		case indent >= end || thematic:
			ends = true
		case width >= 4 && !continues:
			leaf, start, last = indentedLeaf, at, next
		case width <= 3:
			char, run, ok := fenceOpener(body, indent, end)
			html = line.opensHTML(indent, continues)
			switch {
			case ok:
				leaf, start, fenceChar, fenceWidth = fencedLeaf, at, char, run
				info, content = strings.Trim(body[indent+run:end], " \t"), next
			case isATXHeading(body, indent, end):
				ends, heading = true, true
			case html != NoHTMLBlock:
				leaf, start = htmlLeaf, at
				if ClosesHTMLBlock(html, body[indent:end]) {
					blocks = append(blocks, CodeRange{Start: start, End: next})
					leaf = noLeaf
				}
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
		lazy := prose && continues
		if lazy && strings.IndexByte(body[at:line.at], '>') >= 0 {
			quoted = append(quoted, quotedLine{start: at, text: line.at})
		}
		if !lazy {
			reader.stack = reader.stack[:depth]
		}
		switch {
		case indent >= end:
			reader.code.live = reader.code.live && depth == matched && depth >= reader.code.depth
			reader.code.since = max(reader.code.since, reader.row)
		case leaf == indentedLeaf:
			before := reader.childAt(depth)
			reader.code.live, reader.code.depth, reader.code.since = true, depth, blankRow
			reader.code.holdsLists = before == listChild || before == quoteChild && reader.before != blankRow
			reader.hold(depth, otherChild)
		case !lazy:
			reader.code.live = false
			reader.hold(depth, otherChild)
		}
		if prose {
			row := body[indent:end]
			if width > 3 {
				row = ""
			}
			reader.table.Read(row, !lazy, open)
		}
		reader.paragraph = prose
		at = next
	}

	switch leaf {
	case htmlLeaf:
		blocks = append(blocks, CodeRange{Start: start, End: len(body)})
	case fencedLeaf:
		blocks = append(blocks, CodeRange{Start: start, End: len(body), Block: true})
		fences = append(fences, Fence{Start: start, End: len(body), Info: info, Body: body[content:], Open: true})
	case indentedLeaf:
		blocks = append(blocks, CodeRange{Start: start, End: last, Block: true})
	}
	return blocks, breaks, quoted, fences
}

// FrontMatterEnd is where the text after body's front matter starts, and 0 for a body that opens with
// none, one whose opening `---` nothing closes among them.
func FrontMatterEnd(body string) int {
	unmarked, mark := WithoutLeadingMark(body)
	past, _ := frontMatterEnd(unmarked)
	if past == 0 {
		return 0
	}
	return mark + past
}

func frontMatterEnd(body string) (past int, unclosed bool) {
	for at := 0; at < len(body); {
		end, next := lineBounds(body, at)
		if strings.TrimRight(body[at:end], " \t") == "---" {
			if at > 0 {
				return next, false
			}
			unclosed = true
		} else if at == 0 {
			return 0, false
		}
		at = next
	}
	return 0, unclosed
}

func readRow(body string, at, end int) rowKind {
	switch {
	case isBlank(body, at, end):
		return blankRow
	case strings.Trim(body[at:end], " \t>") == "":
		return quoteRow
	}
	return textRow
}

func (r *blockReader) childAt(depth int) childKind {
	if depth == 0 {
		return r.last
	}
	return r.stack[depth-1].last
}

func (r *blockReader) hold(depth int, child childKind) {
	if depth == 0 {
		r.last = child
		return
	}
	r.stack[depth-1].last, r.stack[depth-1].empty = child, false
}

func (r *blockReader) open(depth int, child childKind, opened container) {
	r.stack = r.stack[:depth]
	r.hold(depth, child)
	opened.quotes = r.quotesWithin(depth)
	if opened.quote {
		opened.quotes++
	}
	r.stack = append(r.stack, opened)
}

func (r *blockReader) quotesWithin(depth int) int {
	if depth == 0 {
		return 0
	}
	return r.stack[depth-1].quotes
}

func (r *blockReader) refusesList(matched, depth int, open bool) bool {
	if !open {
		return false
	}
	if r.paragraph {
		return depth == matched || !r.table.Found
	}
	if !r.code.live || r.code.depth != matched || r.code.holdsLists {
		return false
	}
	return r.code.since == blankRow || depth == matched && r.code.since == quoteRow
}

func (r *blockReader) match(line *lineCursor) (matched int, sameList bool) {
	for matched < len(r.stack) {
		open := &r.stack[matched]
		width, at, column := line.indent()
		blank := at >= line.end
		if blank && r.quotesWithin(matched) == r.quotesWithin(len(r.stack)) {
			r.emptyThenBlank = r.emptyThenBlank || r.stack[len(r.stack)-1].empty
			return len(r.stack), false
		}
		switch {
		case open.quote:
			if width > 3 || blank || line.body[at] != '>' {
				return matched, false
			}
			line.takeQuoteMarker(at, column)
		case open.colons > 0:
			if width <= 3 && ClosingColons(line.body[at:line.end]) >= open.colons {
				line.moveTo(line.end)
				return matched, false
			}
			if !blank {
				line.skip(min(width, open.offset))
			}
		case blank:
			if open.listType != 0 {
				r.emptyThenBlank = r.emptyThenBlank || open.empty
				line.skip(min(width, open.offset))
			}
		case open.listType == 0:
			if width < open.offset {
				return matched, false
			}
			line.skip(open.offset)
		default:
			var marker listMarker
			marked := false
			if width <= 3 {
				marker, marked = readListMarker(line.body, at, line.end)
			}
			short := width < open.offset
			var continues bool
			switch {
			case marked && (short || open.empty):
				continues = line.body[marker.end-1] == open.listType && !isThematicBreak(line.body, at, line.end)
			case !short:
				continues = !r.emptyThenBlank
			}
			if !continues && (short || !open.empty || r.before != textRow) {
				return matched, false
			}
			if marked && (short || open.empty && r.emptyThenBlank) {
				return matched, true
			}
			line.skip(min(width, open.offset))
		}
		matched++
	}
	return matched, false
}

type lineCursor struct {
	body              string
	end               int
	at, start, column int
	text, textColumn  int
}

func nextColumn(column int, char byte) int {
	if char == '\t' {
		return column + tabWidth - column%tabWidth
	}
	return column + 1
}

func (c *lineCursor) indent() (width, at, column int) {
	if c.at >= c.text {
		c.text, c.textColumn = c.at, c.start
		for c.text < c.end && (c.body[c.text] == ' ' || c.body[c.text] == '\t') {
			c.textColumn = nextColumn(c.textColumn, c.body[c.text])
			c.text++
		}
	}
	return c.textColumn - c.column, c.text, c.textColumn
}

func (c *lineCursor) opensHTML(at int, inParagraph bool) HTMLBlockKind {
	from := c.at
	if c.column > c.start {
		from++
	}
	if c.body[at] != '<' || strings.IndexByte(c.body[from:max(from, at)], '\t') >= 0 {
		return NoHTMLBlock
	}
	return OpensHTMLBlock(c.body[at:c.end], inParagraph)
}

func (c *lineCursor) skip(columns int) {
	c.column += columns
	for c.at < c.end {
		next := nextColumn(c.start, c.body[c.at])
		if next > c.column {
			return
		}
		c.at, c.start = c.at+1, next
	}
}

func (c *lineCursor) moveTo(at int) {
	for c.at < at {
		c.start = nextColumn(c.start, c.body[c.at])
		c.at++
	}
	c.column = c.start
}

func (c *lineCursor) takeQuoteMarker(at, column int) {
	c.at, c.start, c.column = at+1, column+1, column+1
	if c.at < c.end && (c.body[c.at] == ' ' || c.body[c.at] == '\t') {
		c.skip(1)
	}
}

type listMarker struct {
	end        int
	empty      bool
	interrupts bool
}

func readListMarker(body string, at, end int) (listMarker, bool) {
	past := at
	one := true
	switch body[at] {
	case '-', '+', '*':
	default:
		for past < end && IsDigitByte(body[past]) {
			past++
		}
		if past == at || past-at > 9 || past >= end || body[past] != '.' && body[past] != ')' {
			return listMarker{}, false
		}
		one = past-at == 1 && body[at] == '1'
	}
	past++
	if past < end && body[past] != ' ' && body[past] != '\t' {
		return listMarker{}, false
	}
	empty := isBlank(body, past, end)
	return listMarker{end: past, empty: empty, interrupts: one && !empty}, true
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
	if !strings.HasPrefix(body[from:end], "[^") {
		return from, false
	}
	at := from + 2
	for ; at < end && body[at] != ']'; at++ {
		if body[at] == '[' {
			return from, false
		}
		if body[at] == '\\' && at+1 < end && isASCIIPunctuation(body[at+1]) {
			at++
		}
	}
	if label, past := trimMarkdownSpace(body, from+2, at); label == past || at+1 >= end || body[at+1] != ':' {
		return from, false
	}
	at += 2
	for past := at; past < end; past++ {
		if body[past] != ' ' && body[past] != '\t' {
			return past, true
		}
	}
	return at, true
}

func isASCIIPunctuation(char byte) bool {
	return char > ' ' && char < 0x7f && !isASCIIAlphanumeric(char)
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
	var runs backtickRuns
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
		closer := runs.next(body, opener, to, width)
		if closer < 0 {
			at = opener
			continue
		}
		spans = append(spans, CodeRange{Start: at, End: closer + width})
		at = closer + width
	}
	return spans
}

func BacktickRunEnd(text string, offset, to int) int {
	for offset < to && text[offset] == '`' {
		offset++
	}
	return offset
}

type backtickRuns struct {
	last map[int]int
}

func (r *backtickRuns) next(text string, from, to, width int) int {
	if r.last != nil && r.last[width] < from {
		return -1
	}
	found := nextBacktickRun(text, from, to, width)
	if found < 0 {
		r.last = map[int]int{}
		for at := from; at < to; {
			start := strings.IndexByte(text[at:to], '`')
			if start < 0 {
				break
			}
			end := BacktickRunEnd(text, at+start, to)
			r.last[end-at-start] = at + start
			at = end
		}
	}
	return found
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
