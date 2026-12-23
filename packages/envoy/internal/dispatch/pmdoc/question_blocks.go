package pmdoc

import (
	"strings"

	"github.com/google/uuid"
	"github.com/yuin/goldmark/util"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// QuestionBlock is one question block a document's text declares: its id and, for a copy, the
// uuid of the ask settlement wrote into it as copied_from, which the copy's block node's
// copied_from tuple holds too and refs' question map reads first (refs.QuestionMap).
type QuestionBlock struct {
	ID, CopiedFrom string
}

// QuestionBlocks is every question block markdown declares, in document order, the first of each
// id: each typed block of a type that waits on a person (TypeWaitsOnPerson) that holds an id,
// where this package's parser opens one. A fenced example of a directive is code to the parser,
// and a line of front matter is no markdown to it, so a `copied_from` either carries names no
// question of this document. refs' question map reads a document's question blocks with it
// (refs.QuestionMap).
//
// It reads the document's blocks line by line as goldmark (github.com/yuin/goldmark v1.8.6) and
// this package's own block parsers read them, and builds no tree: ParseRendering of an 848 kB
// document took 224 ms, and this read of it 5 ms, measured on one machine. It stands beside the
// parsers whose rules it copies by name (emptyItemGuard, frontmatterAttempt,
// interruptsOpenBlock), so a change to one of them is made here too. The CLI and the web read ask
// openers with a TypeScript twin of this reader (readAskBlocks, packages/contracts'
// dispatch-block-reader.ts). The rules:
//
//   - A line first goes past the containers it continues: a quote's `>` and one column after it, a
//     list item's content columns, and a footnote definition's four columns. A blank line continues
//     a list item and a footnote definition, but not a quote.
//   - A block opens only within three columns of those containers. A line four columns or more past
//     them continues the paragraph before it, or else opens indented code. So the later line of an
//     inline code span, which keeps its spaces, opens no block there.
//   - A container opens within three columns too: a `>`, a list marker (`-`, `*`, `+`, or one to
//     nine digits and `.` or `)`) followed by a space, a tab or the line's end, or a footnote label
//     (footnoteLabelEnd). Every space and tab after a label belongs to it.
//   - An empty list item, or one numbered other than 1, opens no list where it would interrupt a
//     paragraph, or a block that the browser editor's parser holds open (interruptsOpenBlock).
//   - A list stays open at a line that reaches its empty last item's content column, with no blank
//     line before it (emptyItemGuard).
//   - A fence is three or more backticks or tildes, and a backtick fence's info string holds no
//     backtick. A run of the same character at least as long closes it, within three columns of its
//     containers and with only spaces and tabs after it. A container that ends ends the fence in it.
//   - A typed block's opening line is read by ParseTypedDirectiveOpen. The block closes at a
//     line of as many colons or more, whatever block inside it the line would otherwise continue.
//   - A line that a container does not continue, and that opens no block, continues the paragraph
//     in that container (a lazy line), and the container stays open.
//   - No line of the front matter the document opens with opens a block (frontMatterEnd). After a
//     front-matter opener that no later line closes, no quote, list, footnote definition or typed
//     block opens at the document's level (frontmatterAttempt).
//   - A byte order mark the document starts with is dropped before its first line is read
//     (text.WithoutLeadingMark), as the parser drops it, so front matter behind it is front matter
//     and an `ask` opened behind it opens; a second mark after it is the first line's first
//     character.
//
// HTML blocks, which the server refuses in a write, are not read.
func QuestionBlocks(markdown string) []QuestionBlock {
	unmarked, _ := text.WithoutLeadingMark(markdown)
	lines := strings.Split(unmarked, "\n")
	for index, line := range lines {
		lines[index] = strings.TrimSuffix(line, "\r")
	}
	start, unclosed := frontMatterEnd(lines)
	scan := blockScan{
		lines:               lines[start:],
		unclosedFrontMatter: unclosed,
		blocks:              []QuestionBlock{},
		seen:                map[string]struct{}{},
	}
	document := &scanBlock{kind: scanDocument}
	var line scanLine
	for index, written := range scan.lines {
		scan.index = index
		line = scanLine{text: written}
		scan.readLine(document, &line)
	}
	return scan.blocks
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
	lines                             []string
	index                             int
	opened                            []*scanBlock
	emptyItemWithBlankLines, skipList bool
	unclosedFrontMatter               bool
	blocks                            []QuestionBlock
	seen                              map[string]struct{}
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
)

type scanBlock struct {
	kind           scanKind
	parent         *scanBlock
	previous, last *scanBlock
	children       int
	lastLine       int
	table          bool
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
		if isTableDelimiterRow(line.text[line.pos:]) {
			last.table = true
		}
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
	text := line.text[at:]
	last := scan.lastOpened()
	switch char := text[0]; char {
	case '-', '=', '*', '_', '+', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		if (char == '-' || char == '=') && last != nil && last.kind == scanParagraph && last.parent == parent && isSetextUnderline(text) {
			return scan.leaf(parent, line), false
		}
		if (char == '-' || char == '*' || char == '_') && thematicBreak(text) {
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
		if run := runOf(text, '#'); run <= 6 && (run == len(text) || text[run] == ' ' || text[run] == '\t') {
			return scan.leaf(parent, line), false
		}
	case '`', '~':
		run := runOf(text, char)
		if run < 3 || char == '`' && strings.IndexByte(text[run:], '`') >= 0 {
			break
		}
		line.takeAll()
		fence := scan.block(scanFence, parent)
		fence.char, fence.run = char, run
		return fence, false
	case '>':
		if !scan.frontMatterHolds(parent) && quoteMarker(line) {
			return scan.block(scanQuote, parent), true
		}
	case ':':
		if block, ok := scan.openDirective(parent, line, width, text); ok {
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
	line.takeAll()
	paragraph := scan.block(scanParagraph, parent)
	paragraph.lastLine = scan.index
	return paragraph, false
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

func (scan *blockScan) openDirective(parent *scanBlock, line *scanLine, width int, text string) (*scanBlock, bool) {
	if !strings.HasPrefix(text, ":::") {
		if strings.HasPrefix(text, "::") && len(text) > 2 && directiveNameByte(text[2]) ||
			len(text) > 1 && directiveNameByte(text[1]) && strings.Contains(text, "{") {
			return scan.leaf(parent, line), true
		}
		return nil, false
	}
	if text == ":::" {
		return nil, false
	}
	name, attrs, ok := ParseTypedDirectiveOpen(text)
	if !ok {
		return scan.leaf(parent, line), true
	}
	if scan.frontMatterHolds(parent) {
		return nil, false
	}
	if TypeWaitsOnPerson(name) {
		scan.record(attrs)
	}
	line.takeAll()
	typed := scan.block(scanTyped, parent)
	typed.run, typed.offset = runOf(text, ':'), width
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
		return opensContainers && !previous.table && scan.index-previous.lastLine <= 1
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
		if width < 4 && at < len(line.text) && fenceColons(line.text[at:]) >= block.run {
			line.takeAll()
			return scanClose
		}
		if at < len(line.text) {
			line.skip(min(width, block.offset))
		}
		return scanChildren
	case scanFence:
		width, at := line.indent()
		if run := runOf(line.text[at:], block.char); width < 4 && run >= block.run && blankText(line.text[at+run:]) {
			line.takeAll()
			return scanClose
		}
		line.takeAll()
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

func isTableDelimiterRow(text string) bool {
	text = strings.Trim(text, " \t")
	if !strings.Contains(text, "|") {
		return false
	}
	text = strings.TrimPrefix(text, "|")
	text = strings.TrimSuffix(text, "|")
	for cell := range strings.SplitSeq(text, "|") {
		cell = strings.TrimPrefix(strings.TrimSuffix(strings.Trim(cell, " \t"), ":"), ":")
		if cell == "" || strings.Trim(cell, "-") != "" {
			return false
		}
	}
	return true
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
