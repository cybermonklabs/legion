package pmdoc

import (
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/yuin/goldmark/util"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type QuestionBlock struct {
	ID, CopiedFrom string
}

func QuestionBlocks(markdown string) []QuestionBlock {
	return scanBlocks(markdown, nil).blocks
}

// AnswerSpan is one byte range of a document's markdown, half-open [Start, End): the value of an
// answer attribute of an ask block's opening line (AnswerAttributeSpans). Its one reader drops
// each mention of the markdown that starts inside one (refs.DocumentIndexed).
type AnswerSpan struct {
	Start int
	End   int
}

// AnswerAttributeSpans is the byte range in markdown of the value of each `selected` and
// `answer` attribute an ask block's opening line carries, in the order the lines write them.
// Those two attributes hold the words a person's answer was given in, which a version written
// while a build that kept an answered ask's words in its opener served keeps there and only a new
// write of the document takes off: the ask is the one source of its own answer, so a document's
// index reads no reference written in one of them (refs.DocumentIndexed). Every other attribute of
// the line stays read: `answered_by` holds a login, and `copied_from` names the ask a block was
// copied from.
//
// It reads the document's blocks with the block scan QuestionBlocks reads them with, so it finds
// exactly the ask openers that scan opens, and reads each opener's attributes with the one reader
// of that grammar (text.ParseDirectiveOpen, which records each value's range). A range is of the
// raw text between the value's quotes, so a caller compares it with the offset of a mention into
// the same markdown. An attribute holding the empty string writes no range, since no mention falls
// in one. An id the document declares twice writes a range for each of its openers, where
// QuestionBlocks keeps the first alone: a mention in either opener is the answer's all the same.
func AnswerAttributeSpans(markdown string) []AnswerSpan {
	var spans []AnswerSpan
	for _, value := range scanBlocks(markdown, func(string) []string { return askAnswerAttributes[:] }).values {
		if value.Start < value.End {
			spans = append(spans, value.AnswerSpan)
		}
	}
	return spans
}

// WithoutAskState is markdown, a document as a build of Dispatch writes it, with the attributes that Dispatch itself
// writes (ServerAttributesInMarkdown) left out of the opening line of each ask block. A line in a code block that only
// looks like one stays as it is.
func WithoutAskState(markdown string) string {
	if !HoldsWaitingOpener(markdown) {
		return markdown
	}
	var bare strings.Builder
	kept := 0
	for _, value := range scanBlocks(markdown, ServerAttributesInMarkdown).values {
		opening := " " + value.name + `="`
		if !strings.HasSuffix(markdown[kept:value.Start], opening) || !strings.HasPrefix(markdown[value.End:], `"`) {
			continue
		}
		bare.WriteString(markdown[kept : value.Start-len(opening)])
		kept = value.End + len(`"`)
	}
	if kept == 0 {
		return markdown
	}
	bare.WriteString(markdown[kept:])
	return bare.String()
}

// scanBlocks reads markdown's blocks line by line, as QuestionBlocks describes, and answers the
// scan it leaves: the question blocks it found always, and, where valuesOf is given, the range of
// each attribute of an ask opener that it names for the opener's type. The ranges cost the scan the
// byte offset of each line and a map per opener. The offsets count the byte order mark the scan
// reads past.
func scanBlocks(markdown string, valuesOf func(typeName string) []string) *blockScan {
	unmarked, mark := text.WithoutLeadingMark(markdown)
	lines := strings.Split(unmarked, "\n")
	var starts []int
	if valuesOf != nil {
		starts = make([]int, len(lines))
		at := mark
		for index, line := range lines {
			starts[index] = at
			at += len(line) + 1
		}
	}
	for index, line := range lines {
		lines[index] = strings.TrimSuffix(line, "\r")
	}
	start, unclosed := frontMatterEnd(lines)
	scan := &blockScan{
		lines:               lines[start:],
		unclosedFrontMatter: unclosed,
		blocks:              []QuestionBlock{},
		seen:                map[string]struct{}{},
		waitingTypes:        active.Load().waitingTypes,
		valuesOf:            valuesOf,
	}
	if valuesOf != nil {
		scan.starts = starts[start:]
	}
	document := &scanBlock{kind: scanDocument}
	var line scanLine
	for index, written := range scan.lines {
		scan.index = index
		line = scanLine{text: written}
		scan.readLine(document, &line)
	}
	return scan
}

func frontMatterEnd(lines []string) (end int, unclosed bool) {
	if !frontMatterFence(lines[0]) {
		return 0, false
	}
	for index := 1; index < len(lines); index++ {
		if frontMatterFence(lines[index]) {
			return index + 1, false
		}
	}
	return 0, true
}

func frontMatterFence(line string) bool {
	return strings.TrimRight(line, " \t") == "---"
}

type blockScan struct {
	// lines is the markdown's lines past its front matter, and index the one being read. starts
	// is the byte offset of each of them in the markdown, which only a scan that records the
	// ranges of attributes holds (scanBlocks).
	lines                             []string
	starts                            []int
	index                             int
	opened                            []*scanBlock
	emptyItemWithBlankLines, skipList bool
	unclosedFrontMatter               bool
	blocks                            []QuestionBlock
	seen                              map[string]struct{}
	waitingTypes                      map[string]bool
	// valuesOf names the attributes of an ask opener whose ranges this scan records in values, in
	// byte order.
	valuesOf func(typeName string) []string
	values   []attributeValue
}

type attributeValue struct {
	name string
	AnswerSpan
}

type scanKind uint8

const (
	scanDocument scanKind = iota
	scanQuote
	scanFootnote
	scanLeaf
	scanParagraph
	scanCode
	scanList
	scanItem
	scanTyped
	scanFence
	scanHTML
)

type scanBlock struct {
	kind           scanKind
	parent         *scanBlock
	previous, last *scanBlock
	children       int
	lastLine       int
	table          text.ParagraphTable
	html           text.HTMLBlockKind
	blankBefore    bool
	char           byte
	run            int
	offset         int
}

type scanContinuation uint8

const (
	scanClose scanContinuation = iota
	scanContinue
	scanChildren
)

type scanOpened uint8

const (
	openedNone scanOpened = iota
	openedBlock
	continuedParagraph
)

type scanLine struct {
	text               string
	pos, start, column int
	measured           bool
	ahead, aheadColumn int
}

func nextColumn(column int, char byte) int {
	if char == '\t' {
		return column + 4 - column%4
	}
	return column + 1
}

func (line *scanLine) columnAt(index int) int {
	column := line.start
	for at := line.pos; at < index; at++ {
		column = nextColumn(column, line.text[at])
	}
	return column
}

func (line *scanLine) afterSpaces(index int) int {
	for index < len(line.text) && (line.text[index] == ' ' || line.text[index] == '\t') {
		index++
	}
	return index
}

func (line *scanLine) spacesAt(index int) int {
	return line.columnAt(line.afterSpaces(index)) - line.columnAt(index)
}

func (line *scanLine) indent() (width, at int) {
	if !line.measured || line.pos > line.ahead {
		line.ahead = line.afterSpaces(line.pos)
		line.aheadColumn = line.columnAt(line.ahead)
		line.measured = true
	}
	return line.aheadColumn - line.column, line.ahead
}

func (line *scanLine) blank() bool {
	_, at := line.indent()
	return at == len(line.text)
}

func (line *scanLine) skip(columns int) {
	line.column += columns
	for line.pos < len(line.text) {
		next := nextColumn(line.start, line.text[line.pos])
		if next > line.column {
			return
		}
		line.pos, line.start = line.pos+1, next
	}
}

func (line *scanLine) advanceTo(index int) {
	line.start = line.columnAt(index)
	line.pos, line.column = index, line.start
}

func (line *scanLine) takeAll() {
	line.pos, line.start = len(line.text), line.column
}

func (scan *blockScan) lastOpened() *scanBlock {
	if len(scan.opened) == 0 {
		return nil
	}
	return scan.opened[len(scan.opened)-1]
}

func (scan *blockScan) readLine(document *scanBlock, line *scanLine) {
	if len(scan.opened) == 0 {
		if !line.blank() {
			scan.openBlocks(document, line)
		}
		return
	}
	last := len(scan.opened) - 1
	for index := range last + 1 {
		block := scan.opened[index]
		if block.kind != scanParagraph {
			continuation := scan.continueBlock(block, line)
			if continuation == scanChildren && index == last {
				scan.openBlocks(block, line)
				return
			}
			if continuation != scanClose {
				continue
			}
		}
		parent := document
		if index > 0 {
			parent = scan.opened[index-1]
		}
		if scan.openBlocks(parent, line) != continuedParagraph {
			scan.opened = append(scan.opened[:index], scan.opened[last+1:]...)
		}
		return
	}
}

func (scan *blockScan) openBlocks(parent *scanBlock, line *scanLine) scanOpened {
	last := scan.lastOpened()
	continuable := last != nil && last.kind == scanParagraph
	result := openedNone
	for into := parent; ; {
		width, at := line.indent()
		if at == len(line.text) {
			break
		}
		block, children := scan.openBlock(into, line, width, at, continuable && result == openedNone)
		if block == nil {
			break
		}
		into.children++
		into.last = block
		scan.opened = append(scan.opened, block)
		result = openedBlock
		if !children {
			break
		}
		into = block
	}
	if result == openedNone && continuable && !line.blank() {
		last.table.Read(tableRow(line), false, last.parent == parent)
		last.lastLine = scan.index
		return continuedParagraph
	}
	return result
}

func (scan *blockScan) block(kind scanKind, parent *scanBlock) *scanBlock {
	return &scanBlock{kind: kind, parent: parent, previous: parent.last}
}

func (scan *blockScan) leaf(parent *scanBlock, line *scanLine) *scanBlock {
	line.takeAll()
	return scan.block(scanLeaf, parent)
}

func (scan *blockScan) frontMatterHolds(parent *scanBlock) bool {
	return scan.unclosedFrontMatter && parent.kind == scanDocument
}

func (scan *blockScan) openBlock(parent *scanBlock, line *scanLine, width, at int, interrupting bool) (*scanBlock, bool) {
	if width > 3 {
		if interrupting {
			return nil, false
		}
		line.skip(4)
		code := scan.block(scanCode, parent)
		code.lastLine = scan.index
		code.blankBefore = scan.index == 0 || blankText(scan.lines[scan.index-1])
		return code, false
	}
	written := line.text[at:]
	last := scan.lastOpened()
	switch char := written[0]; char {
	case '-', '=', '*', '_', '+', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		if (char == '-' || char == '=') && last != nil && last.kind == scanParagraph && last.parent == parent &&
			isSetextUnderline(written) {
			heading, ends := last.table.Underlined(written)
			if heading {
				return scan.leaf(parent, line), false
			}
			if ends {
				last, interrupting = nil, false
			}
		}
		if (char == '-' || char == '*' || char == '_') && thematicBreak(written) {
			return scan.leaf(parent, line), false
		}
		if char == '=' || char == '_' {
			break
		}
		if list := scan.openList(parent, line, last); list != nil {
			return list, true
		}
		if item, children := scan.openItem(parent, line); item != nil {
			return item, children
		}
	case '#':
		if run := runOf(written, '#'); run <= 6 && (run == len(written) || written[run] == ' ' || written[run] == '\t') {
			return scan.leaf(parent, line), false
		}
	case '`', '~':
		_, run, ok := text.OpensFence(written)
		if !ok {
			break
		}
		line.takeAll()
		fence := scan.block(scanFence, parent)
		fence.char, fence.run = char, run
		return fence, false
	case '<':
		if block := scan.openHTML(parent, line, at, interrupting); block != nil {
			return block, false
		}
	case '>':
		if !scan.frontMatterHolds(parent) && quoteMarker(line) {
			return scan.block(scanQuote, parent), true
		}
	case ':':
		if block, ok := scan.openDirective(parent, line, width, written); ok {
			return block, block.kind == scanTyped
		}
	case '[':
		label, ok := footnoteLabelEnd(line.text, at)
		if !ok || scan.frontMatterHolds(parent) {
			break
		}
		if content := line.afterSpaces(label); content < len(line.text) {
			label = content
		}
		line.advanceTo(label)
		return scan.block(scanFootnote, parent), true
	}
	if interrupting {
		return nil, false
	}
	paragraph := scan.block(scanParagraph, parent)
	paragraph.table.Read(tableRow(line), true, true)
	line.takeAll()
	paragraph.lastLine = scan.index
	return paragraph, false
}

func tableRow(line *scanLine) string {
	width, at := line.indent()
	if width > 3 {
		return ""
	}
	return line.text[at:]
}

func (scan *blockScan) openHTML(parent *scanBlock, line *scanLine, at int, inParagraph bool) *scanBlock {
	from := line.pos
	if line.column > line.start {
		from++
	}
	if strings.Contains(line.text[from:max(from, at)], "\t") {
		return nil
	}
	kind := text.OpensHTMLBlock(line.text[at:], inParagraph)
	if kind == text.NoHTMLBlock {
		return nil
	}
	if text.ClosesHTMLBlock(kind, line.text[at:]) {
		return scan.leaf(parent, line)
	}
	line.takeAll()
	block := scan.block(scanHTML, parent)
	block.html = kind
	return block
}

func (scan *blockScan) openList(parent *scanBlock, line *scanLine, last *scanBlock) *scanBlock {
	if last != nil && last.kind == scanList || scan.skipList {
		scan.skipList = false
		return nil
	}
	marker, ok := line.listMarker()
	if !ok || scan.frontMatterHolds(parent) {
		return nil
	}
	if marker.empty || marker.number != "" && marker.number != "1" {
		if last != nil && last.kind == scanParagraph && last.parent == parent || scan.interruptsOpenBlock(parent) {
			return nil
		}
	}
	scan.emptyItemWithBlankLines = false
	list := scan.block(scanList, parent)
	list.char = marker.char
	return list
}

func (scan *blockScan) openItem(parent *scanBlock, line *scanLine) (*scanBlock, bool) {
	if parent.kind != scanList {
		return nil, false
	}
	previous := 0
	if parent.last != nil && parent.last.kind == scanItem {
		previous = parent.last.offset
	}
	marker, ok := line.listMarker()
	if !ok || marker.indent-previous > 3 {
		return nil, false
	}
	scan.emptyItemWithBlankLines = false
	spacing := line.spacesAt(marker.end)
	if marker.empty || spacing > 4 {
		spacing = 1
	}
	item := scan.block(scanItem, parent)
	item.offset = line.columnAt(marker.end) - line.column + spacing
	if marker.empty {
		return item, false
	}
	line.advanceTo(marker.end)
	line.skip(spacing)
	return item, true
}

func (scan *blockScan) openDirective(parent *scanBlock, line *scanLine, width int, written string) (*scanBlock, bool) {
	if !strings.HasPrefix(written, ":::") {
		if strings.HasPrefix(written, "::") && len(written) > 2 && text.DirectiveNameByte(written[2]) ||
			len(written) > 1 && text.DirectiveNameByte(written[1]) && strings.Contains(written, "{") {
			return scan.leaf(parent, line), true
		}
		return nil, false
	}
	if written == ":::" {
		return nil, false
	}
	var spans map[string][2]int
	if scan.valuesOf != nil {
		spans = map[string][2]int{}
	}
	name, attrs, ok := text.ParseDirectiveOpen(written, spans)
	if !ok {
		return scan.leaf(parent, line), true
	}
	if scan.frontMatterHolds(parent) {
		return nil, false
	}
	if scan.waitingTypes[name] {
		scan.record(attrs)
		scan.recordValues(name, len(line.text)-len(written), spans)
	}
	line.takeAll()
	typed := scan.block(scanTyped, parent)
	typed.run, typed.offset = runOf(written, ':'), width
	return typed, true
}

func (scan *blockScan) record(attrs BlockValues) {
	id, _ := attrs[BlockIDAttr].(string)
	if id == "" {
		return
	}
	if _, repeated := scan.seen[id]; repeated {
		return
	}
	scan.seen[id] = struct{}{}
	block := QuestionBlock{ID: id}
	if copied, ok := AskOfValues(&attrs).CopiedFrom(); ok {
		if parsed, err := uuid.Parse(copied); err == nil {
			block.CopiedFrom = parsed.String()
		}
	}
	scan.blocks = append(scan.blocks, block)
}

// askAnswerAttributes are the two attributes of an ask block's opening line that carry the words
// a person's answer was given in, in the order the browser editor writes them: the labels it
// selected and the text it was written with. Only a version stored while a build that kept them
// in the opener served writes them, so a document's index leaves the answer to the ask
// (AnswerAttributeSpans).
var askAnswerAttributes = [...]string{"selected", "answer"}

// recordValues records the byte range in the markdown of each attribute that valuesOf names of the
// ask opener the scan just read: spans holds each value's range in the line as the parser passed
// it, at is where that text starts in the line, and the line's own offset is the scan's
// (blockScan.starts). The ranges of one line go in byte order, so the whole list is in byte order.
func (scan *blockScan) recordValues(typeName string, at int, spans map[string][2]int) {
	if scan.valuesOf == nil {
		return
	}
	first, start := len(scan.values), scan.starts[scan.index]+at
	for _, name := range scan.valuesOf(typeName) {
		if span, held := spans[name]; held {
			scan.values = append(scan.values, attributeValue{name: name, AnswerSpan: AnswerSpan{Start: start + span[0], End: start + span[1]}})
		}
	}
	slices.SortFunc(scan.values[first:], func(a, b attributeValue) int { return a.Start - b.Start })
}

func (scan *blockScan) interruptsOpenBlock(parent *scanBlock) bool {
	previous := parent.last
	opensContainers := previous == nil
	for node := parent; previous == nil && node != nil && node.kind != scanDocument; node = node.parent {
		previous = node.previous
	}
	if previous == nil {
		return false
	}
	switch previous.kind {
	case scanParagraph:
		return opensContainers && !previous.table.Found && scan.index-previous.lastLine <= 1
	case scanCode:
		if before := previous.previous; before != nil && (before.kind == scanList || before.kind == scanQuote && !previous.blankBefore) {
			return false
		}
		for _, row := range scan.lines[previous.lastLine+1 : scan.index] {
			if !blankText(row) && (opensContainers || strings.Trim(row, " \t>") != "") {
				return false
			}
		}
		return true
	}
	return false
}

func (scan *blockScan) continueBlock(block *scanBlock, line *scanLine) scanContinuation {
	switch block.kind {
	case scanQuote:
		if quoteMarker(line) {
			return scanChildren
		}
		return scanClose
	case scanList:
		return scan.continueList(block, line)
	case scanItem:
		return scan.continueItem(block, line)
	case scanFootnote:
		if line.blank() {
			return scanChildren
		}
		if width, _ := line.indent(); width < 4 {
			return scanClose
		}
		line.skip(4)
		return scanChildren
	case scanTyped:
		width, at := line.indent()
		if width < 4 && at < len(line.text) && text.ClosingColons(line.text[at:]) >= block.run {
			line.takeAll()
			return scanClose
		}
		if at < len(line.text) {
			line.skip(min(width, block.offset))
		}
		return scanChildren
	case scanFence:
		width, at := line.indent()
		if width < 4 && text.ClosesFence(line.text[at:], block.char, block.run) {
			line.takeAll()
			return scanClose
		}
		line.takeAll()
		return scanContinue
	case scanHTML:
		closes := text.ClosesHTMLBlock(block.html, line.text[line.pos:])
		line.takeAll()
		if closes {
			return scanClose
		}
		return scanContinue
	case scanCode:
		if line.blank() {
			return scanContinue
		}
		if width, _ := line.indent(); width < 4 {
			return scanClose
		}
		block.lastLine = scan.index
		line.takeAll()
		return scanContinue
	}
	return scanClose
}

func (scan *blockScan) continueList(list *scanBlock, line *scanLine) scanContinuation {
	last := list.last
	if line.blank() {
		if last == nil || last.children == 0 {
			scan.emptyItemWithBlankLines = true
		}
		return scanChildren
	}
	width, at := line.indent()
	continuation := scan.continueListAt(list, line, width, at)
	if continuation == scanClose && last != nil && last.kind == scanItem && last.children == 0 && width >= last.offset &&
		scan.index > 0 && strings.Trim(scan.lines[scan.index-1], " \t>") != "" {
		return scanChildren
	}
	return continuation
}

func (scan *blockScan) continueListAt(list *scanBlock, line *scanLine, width, at int) scanContinuation {
	last := list.last
	lastIsEmpty := last == nil || last.children == 0
	offset := 0
	if last != nil && last.kind == scanItem {
		offset = last.offset
	}
	if width < offset || lastIsEmpty {
		if marker, ok := line.listMarker(); ok && width < 4 && marker.indent-offset < 4 {
			if marker.char != list.char {
				return scanClose
			}
			text := line.text[at:]
			opened := scan.lastOpened()
			heading := opened != nil && opened.kind == scanParagraph && isSetextUnderline(text)
			if thematicBreak(text) && !heading {
				return scanClose
			}
			return scanChildren
		}
		if !lastIsEmpty {
			return scanClose
		}
	}
	if lastIsEmpty && width < offset {
		return scanClose
	}
	if scan.emptyItemWithBlankLines {
		return scanClose
	}
	return scanChildren
}

func (scan *blockScan) continueItem(item *scanBlock, line *scanLine) scanContinuation {
	width, _ := line.indent()
	if line.blank() {
		line.skip(min(width, item.offset))
		return scanChildren
	}
	isEmpty := item.children == 0 && scan.emptyItemWithBlankLines
	if (isEmpty || width < item.offset) && width < 4 {
		if _, ok := line.listMarker(); ok {
			scan.skipList = true
			return scanClose
		}
		if !isEmpty {
			return scanClose
		}
	}
	line.skip(min(width, item.offset))
	return scanChildren
}

type scanListMarker struct {
	indent, end int
	char        byte
	number      string
	empty       bool
}

func (line *scanLine) listMarker() (marker scanListMarker, ok bool) {
	width, at := line.indent()
	if width > 3 || at == len(line.text) {
		return scanListMarker{}, false
	}
	text := line.text
	end := at
	if first := text[at]; first == '-' || first == '*' || first == '+' {
		end++
	} else {
		for end < len(text) && end-at <= 9 && text[end] >= '0' && text[end] <= '9' {
			end++
		}
		if end == at || end-at > 9 || end == len(text) || text[end] != '.' && text[end] != ')' {
			return scanListMarker{}, false
		}
		marker.number = text[at:end]
		end++
	}
	if end < len(text) && text[end] != ' ' && text[end] != '\t' {
		return scanListMarker{}, false
	}
	marker.indent, marker.end, marker.char, marker.empty = width, end, text[end-1], blankText(text[end:])
	return marker, true
}

func quoteMarker(line *scanLine) bool {
	width, at := line.indent()
	if width > 3 || at == len(line.text) || line.text[at] != '>' {
		return false
	}
	line.advanceTo(at + 1)
	if at+1 < len(line.text) && (line.text[at+1] == ' ' || line.text[at+1] == '\t') {
		line.skip(1)
	}
	return true
}

func footnoteLabelEnd(text string, at int) (end int, ok bool) {
	if !strings.HasPrefix(text[at:], "[^") {
		return 0, false
	}
	bracket := at + 2
	for ; bracket < len(text) && text[bracket] != ']'; bracket++ {
		if text[bracket] == '[' {
			return 0, false
		}
		if text[bracket] == '\\' && bracket+1 < len(text) && util.IsPunct(text[bracket+1]) {
			bracket++
		}
	}
	if bracket+1 >= len(text) || text[bracket+1] != ':' || util.IsBlank([]byte(text[at+2:bracket])) {
		return 0, false
	}
	return bracket + 2, true
}

func thematicBreak(text string) bool {
	var mark byte
	count := 0
	for index := range len(text) {
		switch char := text[index]; {
		case char == ' ' || char == '\t':
		case char != '*' && char != '-' && char != '_', mark != 0 && char != mark:
			return false
		default:
			mark = char
			count++
		}
	}
	return count >= 3
}

func isSetextUnderline(text string) bool {
	run := runOf(text, text[0])
	return (text[0] == '=' || text[0] == '-') && blankText(text[run:])
}

func runOf(text string, char byte) int {
	run := 0
	for run < len(text) && text[run] == char {
		run++
	}
	return run
}

func blankText(text string) bool {
	return strings.Trim(text, " \t") == ""
}
