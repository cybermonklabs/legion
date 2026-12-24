package pmdoc

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

func segmentsText(segments *gmtext.Segments, source []byte) string {
	return segmentsTextPieces(segments, source, nil)
}

func segmentsTextPieces(segments *gmtext.Segments, source []byte, pieces *[]sourcePiece) string {
	if pieces != nil {
		*pieces = (*pieces)[:0]
	}
	var text strings.Builder
	for index := 0; index < segments.Len(); index++ {
		segment := segments.At(index)
		text.WriteString(strings.Repeat(" ", segment.Padding))
		value := source[segment.Start:segment.Stop]
		if pieces != nil {
			*pieces = appendPiece(*pieces, text.Len(), text.Len()+len(value), segment.Start)
		}
		text.Write(value)
		if segment.ForceNewline && (len(value) == 0 || value[len(value)-1] != '\n') {
			text.WriteByte('\n')
		}
	}
	return text.String()
}

type origin struct{ line, server int }

var fromStart = origin{line: 1}

func (reader markdownReader) parse(source []byte, unclosedFrontmatter bool, budget *WriteBudget, at origin) (ast.Node, error) {
	root, count, pc, err := reader.read(source, unclosedFrontmatter, budget, at.server)
	if err != nil {
		return nil, err
	}
	count.weigh(root, source)
	if refusal := count.refusal(source, at.line); refusal != nil {
		return nil, refusal
	}
	if err, _ := pc.Get(tablePaddingErrorKey).(error); err != nil {
		return nil, err
	}
	if reader.options.inlineReferenceLinks {
		if start, refused := pc.Get(longReferenceParagraphKey).(int); refused {
			line := at.line + bytes.Count(source[:min(start, len(source))], []byte("\n"))
			return nil, fmt.Errorf("%w: line %d opens a paragraph of more than %d lines holding link reference definitions; put a blank line between definitions and the prose after them, or write the links inline",
				ErrSchema, line, maxReferenceLines)
		}
		if err := budget.chargeReferenceSpelling(root, source, at); err != nil {
			return nil, err
		}
		took := removeLinkReferenceDefinitions(root)
		if reader.tookDefinitions != nil {
			*reader.tookDefinitions = took
		}
	}
	if reader.options.decodeLanguages {
		decodeLanguages(root)
	}
	if reader.options.readBlockHTML {
		root.SetAttribute(blocksOfHTMLReadAttr, true)
	}
	return root, nil
}

// decodedLanguagesAttr marks the root of a parse that reads a code block's language decoded
// (parseOptions.decodeLanguages): the conversion reads it decoded and the refusals refuse none.
var decodedLanguagesAttr = []byte("pmdoc-decoded-languages")

// decodeLanguages marks root's parse as one that reads a code block's language decoded.
func decodeLanguages(root ast.Node) {
	root.SetAttribute(decodedLanguagesAttr, true)
}

// languagesDecoded reports whether the parse node stands in reads a code block's language decoded
// (decodeLanguages), which its root records.
func languagesDecoded(node ast.Node) bool {
	_, decoded := parseRoot(node).Attribute(decodedLanguagesAttr)
	return decoded
}

// blocksOfHTMLReadAttr marks the root of a parse that reads a block of HTML as a paragraph holding
// one html node (parseOptions.readBlockHTML): the conversion converts it and the refusals refuse
// none the browser editor reads so (browserReadsBlockOfHTML).
var blocksOfHTMLReadAttr = []byte("pmdoc-blocks-of-html-read")

// blocksOfHTMLRead reports whether the parse node stands in reads a block of HTML
// (blocksOfHTMLReadAttr), which its root records.
func blocksOfHTMLRead(node ast.Node) bool {
	_, read := parseRoot(node).Attribute(blocksOfHTMLReadAttr)
	return read
}

// parseRoot is the root of the parse node stands in, where the parse records what it read.
func parseRoot(node ast.Node) ast.Node {
	for node.Parent() != nil {
		node = node.Parent()
	}
	return node
}

func (reader markdownReader) read(source []byte, unclosedFrontmatter bool, budget *WriteBudget, server int) (ast.Node, *parseCount, parser.Context, error) {
	pc, count := reader.readContext(unclosedFrontmatter, budget, server)
	root, err := parseSource(reader.md.Parser(), source, pc)
	return root, count, pc, err
}

func (reader markdownReader) readContext(unclosedFrontmatter bool, budget *WriteBudget, server int) (parser.Context, *parseCount) {
	pc := parser.NewContext()
	if unclosedFrontmatter {
		pc.Set(unclosedFrontmatterKey, true)
	}
	if reader.display {
		pc.Set(displayParseKey, true)
	}
	if reader.stored {
		pc.Set(storedOpeningKey, true)
	}
	if reader.written {
		pc.Set(writtenTextKey, true)
	}
	// The write parse records a long paragraph of definitions it refuses (linkReferenceDefinitions).
	if reader.options.inlineReferenceLinks {
		pc.Set(inlineReferenceLinksKey, true)
	}
	pc.Set(writeBudgetKey, budget)
	withSpelling(pc, budget.spelling)
	if budget.tally != nil {
		pc.Set(tallyKey, budget.tally)
	}
	return pc, budget.elements.countParse(pc, server)
}

var unclosedFrontmatterKey = parser.NewContextKey()

type frontmatterAttempt struct{ parser.BlockParser }

func (p frontmatterAttempt) Open(parent ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	if parent.Kind() == ast.KindDocument && pc.Get(unclosedFrontmatterKey) != nil {
		return nil, parser.NoChildren
	}
	return p.BlockParser.Open(parent, reader, pc)
}

var bareMarkerLine = regexp.MustCompile(`^ {0,3}(?:[-+*]|[0-9]{1,9}[.)])[ \t]*$`)

type tabIndented struct {
	parser.BlockParser
	opens *regexp.Regexp
}

func (p tabIndented) Open(parent ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	_, start := reader.PeekLine()
	if p.opens != nil && !tabFree(pc) {
		expandTabIndentation(reader, p.opens)
	}
	line, segment := reader.PeekLine()
	text := util.FirstNonSpacePosition(line)
	if text >= 0 {
		pc.SetBlockOffset(text)
	}
	node, state := p.BlockParser.Open(parent, reader, pc)
	if node != nil && text >= segment.Padding {
		pc.SetBlockOffset(segment.Start + text - segment.Padding - start.Start)
	}
	return node, state
}

func (p tabIndented) Continue(node ast.Node, reader gmtext.Reader, pc parser.Context) parser.State {
	if p.opens != nil && !tabFree(pc) {
		expandTabIndentation(reader, p.opens)
	}
	return p.BlockParser.Continue(node, reader, pc)
}

var tabFreeKey = parser.NewContextKey()

func tabFree(pc parser.Context) bool {
	free, _ := pc.Get(tabFreeKey).(bool)
	return free
}

type endsContainers struct{ parser.BlockParser }

func (p endsContainers) Continue(node ast.Node, reader gmtext.Reader, pc parser.Context) parser.State {
	state := p.BlockParser.Continue(node, reader, pc)
	recordEndedContainer(node, state, reader, pc)
	return state
}

var endedContainerKey = parser.NewContextKey()

type endedContainer struct {
	node ast.Node
	line int
}

func recordEndedContainer(node ast.Node, state parser.State, reader gmtext.Reader, pc parser.Context) {
	if line, _ := reader.PeekLine(); state&parser.Close == 0 || util.IsBlank(line) {
		return
	}
	row, _ := reader.Position()
	pc.Set(endedContainerKey, endedContainer{node: node, line: row})
}

var lazyTypedParagraphAttr = []byte("pmdoc-lazy-typed-paragraph")

func lazilyEnded(paragraph ast.Node, reader gmtext.Reader, pc parser.Context) ast.Node {
	ended, ok := pc.Get(endedContainerKey).(endedContainer)
	if row, _ := reader.Position(); !ok || ended.line != row || !isAncestor(ended.node, paragraph) {
		return nil
	}
	return ended.node
}

func lazyTypedParagraph(paragraph, ended ast.Node) {
	if ended == nil {
		return
	}
	for parent := paragraph.Parent(); parent != ended; parent = parent.Parent() {
		if typed, ok := parent.(*typedDirective); ok {
			typed.SetAttribute(lazyTypedParagraphAttr, true)
			return
		}
	}
}

var lazyLinesAttr = []byte("pmdoc-lazy-lines")

type listItemColumns struct{ parser.BlockParser }

var listMarkerOpening = regexp.MustCompile(`^ {0,3}(?:[-+*]|[0-9]{1,9}[.)])`)

func (p listItemColumns) Open(parent ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	line, _ := reader.PeekLine()
	column := reader.LineOffset()
	marker := listMarkerOpening.FindIndex(line)
	if marker == nil || column%4 == 0 {
		return p.BlockParser.Open(parent, reader, pc)
	}
	after := line[marker[1]:]
	if indent := bytes.IndexFunc(after, func(char rune) bool { return char != ' ' && char != '\t' }); bytes.IndexByte(after[:max(indent, 0)], '\t') < 0 {
		return p.BlockParser.Open(parent, reader, pc)
	}
	row, position := reader.Position()
	node, state := p.BlockParser.Open(parent, reader, pc)
	item, ok := node.(*ast.ListItem)
	if !ok || state != parser.HasChildren {
		return node, state
	}
	reader.SetPosition(row, position)
	from := column + marker[1]
	offset, _ := util.IndentWidth(after, from)
	if offset > 4 {
		offset = 1
	}
	advance, padding := util.IndentPosition(after, from, offset)
	item.Offset = marker[1] + offset
	reader.AdvanceAndSetPadding(marker[1]+advance, padding)
	return node, state
}

func (p listItemColumns) Continue(node ast.Node, reader gmtext.Reader, pc parser.Context) parser.State {
	line, _ := reader.PeekLine()
	if !util.IsBlank(line) {
		return p.BlockParser.Continue(node, reader, pc)
	}
	if position, padding := util.IndentPosition(line, reader.LineOffset(), node.(*ast.ListItem).Offset); position >= 0 {
		reader.AdvanceAndSetPadding(position, padding)
	} else {
		reader.AdvanceToEOL()
	}
	return parser.Continue | parser.HasChildren
}

type fenceClosure struct{ parser.BlockParser }

var (
	fenceClosedAttr    = []byte("pmdoc-fence-closed")
	fenceEndsEmptyAttr = []byte("pmdoc-fence-ends-empty")
	fenceIndentAttr    = []byte("pmdoc-fence-indent")
)

func (p fenceClosure) Open(parent ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	indent := pc.BlockOffset()
	node, state := p.BlockParser.Open(parent, reader, pc)
	if node != nil {
		node.SetAttribute(fenceIndentAttr, indent)
	}
	return node, state
}

func (p fenceClosure) Continue(node ast.Node, reader gmtext.Reader, pc parser.Context) parser.State {
	line, segment := reader.PeekLine()
	offset := reader.LineOffset()
	state := p.BlockParser.Continue(node, reader, pc)
	if state == parser.Close {
		node.SetAttribute(fenceClosedAttr, true)
		return state
	}
	if !util.IsBlank(line) {
		return state
	}
	last := node.Lines().Len() - 1
	code := node.Lines().At(last)
	indent, _ := node.Attribute(fenceIndentAttr)
	if position, _ := util.IndentPositionPadding(line, offset, segment.Padding, indent.(int)); position < 0 {
		code = lineFeedOnly(segment, reader.Source())
		code.ForceNewline = true
	}
	if code.Start >= code.Stop && code.Padding == 0 && !bytes.HasSuffix(line, []byte("\n")) {
		node.SetAttribute(fenceEndsEmptyAttr, true)
	}
	node.Lines().Set(last, code)
	return state
}

type codeColumns struct{ parser.BlockParser }

var (
	codeKeptAttr = []byte("pmdoc-code-kept")
	codeHeldAttr = []byte("pmdoc-code-held")
)

func (p codeColumns) Continue(node ast.Node, reader gmtext.Reader, pc parser.Context) parser.State {
	line, segment := reader.PeekLine()
	if !util.IsBlank(line) {
		return p.BlockParser.Continue(node, reader, pc)
	}
	position, padding := util.IndentPosition(line, reader.LineOffset(), 4)
	if position >= 0 {
		reader.AdvanceAndSetPadding(position, padding)
		_, segment = reader.PeekLine()
	} else {
		segment = lineFeedOnly(segment, reader.Source())
	}
	node.Lines().Append(segment)
	if position >= 0 {
		node.SetAttribute(codeKeptAttr, node.Lines().Len())
	}
	reader.AdvanceToEOL()
	return parser.Continue | parser.NoChildren
}

func (p codeColumns) Close(node ast.Node, reader gmtext.Reader, pc parser.Context) {
	p.BlockParser.Close(node, reader, pc)
	if heldOpenBy(node) != nil {
		return
	}
	kept, ok := node.Attribute(codeKeptAttr)
	if !ok {
		return
	}
	if trimmed := node.Lines().Len(); kept.(int) > trimmed {
		node.Lines().SetSliced(0, kept.(int))
		node.SetAttribute(codeHeldAttr, trimmed)
	}
}

func heldOpenBy(code ast.Node) ast.Node {
	switch previous := code.PreviousSibling().(type) {
	case *ast.List:
		return previous
	case *ast.Blockquote:
		if !code.HasBlankPreviousLines() {
			return previous
		}
	}
	return nil
}

func setPadding(reader gmtext.Reader, padding int) {
	reader.SetPadding(padding)
	reader.Advance(0)
}

func lineFeedOnly(segment gmtext.Segment, source []byte) gmtext.Segment {
	return gmtext.NewSegment(lineEnd(source, segment), segment.Stop)
}

var (
	fenceStart      = regexp.MustCompile("^(?:```|~~~)")
	listMarkerStart = regexp.MustCompile(`^(?:[-+*]|[0-9]{1,9}[.)])(?:[ \t]|\n|$)`)
	listMarker      = regexp.MustCompile(`^(?:[-+*]|[0-9]{1,9}[.)])`)
	setextUnderline = regexp.MustCompile(`^(?:=+|-+)[ \t]*(?:\n|$)`)
)

func expandTabIndentation(reader gmtext.Reader, opens *regexp.Regexp) {
	line, _ := reader.PeekLine()
	end := 0
	for end < len(line) && (line[end] == ' ' || line[end] == '\t') {
		end++
	}
	if bytes.IndexByte(line[:end], '\t') < 0 || !opens.Match(line[end:]) {
		return
	}
	if width, _ := util.IndentWidth(line, reader.LineOffset()); width < 4 {
		reader.AdvanceAndSetPadding(end, width)
	}
}

func tabExpandedLines(lines *gmtext.Segments, source []byte) *gmtext.Segments {
	expanded := gmtext.NewSegments()
	for index := range lines.Len() {
		expanded.Append(tabExpandedLine(lines.At(index), source))
	}
	return expanded
}

func tabExpandedLine(line gmtext.Segment, source []byte) gmtext.Segment {
	end := line.Start
	for end < line.Stop && (source[end] == ' ' || source[end] == '\t') {
		end++
	}
	if line.Padding == 0 && bytes.IndexByte(source[line.Start:end], '\t') >= 0 {
		from := lineStart(source, line.Start)
		width, _ := util.IndentWidth(source[line.Start:end], columnOf(source[from:line.Start]))
		line = gmtext.Segment{Start: end, Stop: line.Stop, Padding: width, ForceNewline: line.ForceNewline}
	}
	return line
}

func columnOf(text []byte) int {
	column := 0
	for _, char := range text {
		if char == '\t' {
			column += 4 - column%4
		} else {
			column++
		}
	}
	return column
}

type taskList struct{}

func (taskList) Extend(m goldmark.Markdown) {
	m.Parser().AddOptions(parser.WithInlineParsers(util.Prioritized(taskMarkerParser{}, 0)))
}

type taskMarkerParser struct{}

func (taskMarkerParser) Trigger() []byte { return []byte{'['} }

func (taskMarkerParser) Parse(parent ast.Node, block gmtext.Reader, _ parser.Context) ast.Node {
	if kind := parent.Kind(); kind != ast.KindParagraph && kind != ast.KindTextBlock {
		return nil
	}
	if _, ok := parent.Parent().(*ast.ListItem); !ok || parent.Parent().FirstChild() != parent || parent.HasChildren() {
		return nil
	}
	line, _ := block.PeekLine()
	if len(line) < 4 || !strings.ContainsRune(" \txX", rune(line[1])) || line[2] != ']' {
		return nil
	}
	rest := line[3:]
	blank := len(rest) - len(bytes.TrimLeft(rest, " \t"))
	width := 4
	switch {
	case blank > 0 && !util.IsBlank(rest):
	case blank == len(rest):
		return nil
	case rest[blank] == '\n':
		row, segment := block.Position()
		block.AdvanceLine()
		next, _ := block.PeekLine()
		block.SetPosition(row, segment)
		if next == nil {
			return nil
		}
		width = len(line)
		if spaces := len(rest) - len(bytes.TrimLeft(rest, " ")); spaces >= 2 {
			width = 3
		}
	default:
		return nil
	}
	block.Advance(width)
	return extensionast.NewTaskCheckBox(line[1] == 'x' || line[1] == 'X')
}

type lineRecordingParagraph struct{ parser.BlockParser }

var (
	untrimmedLinesKey  = parser.NewContextKey()
	untrimmedLinesAttr = []byte("pmdoc-untrimmed-lines")
)

func (p lineRecordingParagraph) Open(parent ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	line, segment := reader.PeekLine()
	kind := htmlFlowKind(line, reader.LineOffset())
	node, state := p.BlockParser.Open(parent, reader, pc)
	if node != nil {
		recordLine(segment, reader.Source(), pc)
		recordHTMLFlowLine(kind, false, lineStart(reader.Source(), segment.Start), pc)
	}
	return node, state
}

func (p lineRecordingParagraph) Continue(node ast.Node, reader gmtext.Reader, pc parser.Context) parser.State {
	line, segment := reader.PeekLine()
	kind := htmlFlowKind(line, reader.LineOffset())
	ended := lazilyEnded(node, reader, pc)
	lazyTypedParagraph(node, ended)
	state := p.BlockParser.Continue(node, reader, pc)
	if state != parser.Close {
		recordLine(segment, reader.Source(), pc)
		start := lineStart(reader.Source(), segment.Start)
		if ended != nil {
			lazy, _ := node.Attribute(lazyLinesAttr)
			starts, _ := lazy.([]int)
			node.SetAttribute(lazyLinesAttr, append(starts, start))
		}
		recordHTMLFlowLine(kind, true, start, pc)
	}
	return state
}

func recordLine(line gmtext.Segment, source []byte, pc parser.Context) {
	recorded, _ := pc.Get(untrimmedLinesKey).(map[int]gmtext.Segment)
	if recorded == nil {
		recorded = make(map[int]gmtext.Segment)
		pc.Set(untrimmedLinesKey, recorded)
	}
	recorded[line.TrimLeftSpace(source).Start] = line
}

func parseSource(p parser.Parser, source []byte, context parser.Context) (ast.Node, error) {
	root := readSource(p, source, context)
	if err := nestingRefusal(root, source, context); err != nil {
		return nil, err
	}
	unescapeTablePipes(root, source)
	return root, nil
}

// readSource is the read parseSource holds its bounds against: source parsed with context, each
// footnote definition back where it is written (definitionsInPlace), and the lines
// lineRecordingParagraph recorded left on the document root. It is goldmark's tree as goldmark
// read it, before any bound is held against it, which a reader that answers no refusal reads
// instead of the refusal (FindDecisionCard). A spelling that makes the parse counts its bytes
// (spellingKey), and so does the parse's record of its counts where it keeps one (tallyKey).
func readSource(p parser.Parser, source []byte, context parser.Context) ast.Node {
	spellParseWork.Add(uint64(len(source)))
	spelling, _ := context.Get(spellingKey).(*spellBudget)
	spelling.count(len(source))
	tab := bytes.IndexByte(source, '\t')
	scanWork.Add(indexByteWork(len(source), tab))
	tally := tallyOf(context)
	if tally != nil {
		tally.parsed += uint64(len(source))
		tally.scan(indexByteWork(len(source), tab))
	}
	context.Set(tabFreeKey, tab < 0)
	reader := &lastLineColumns{Reader: gmtext.NewReader(source)}
	root := p.Parse(reader, parser.WithContext(context))
	definitionsInPlace(root, context)
	if recorded := context.Get(untrimmedLinesKey); recorded != nil {
		root.SetAttribute(untrimmedLinesAttr, recorded)
	}
	if recorded := context.Get(htmlFlowLinesKey); recorded != nil {
		root.SetAttribute(htmlFlowLinesAttr, recorded)
	}
	if tally != nil {
		root.SetAttribute(tallyAttr, tally)
	}
	return root
}

type lastLineColumns struct {
	gmtext.Reader
}

func (r *lastLineColumns) PeekLine() ([]byte, gmtext.Segment) {
	line, segment := r.Reader.PeekLine()
	if line == nil && segment.Padding > 0 && segment.Start == len(r.Source()) {
		return segment.Value(r.Source()), segment
	}
	return line, segment
}

func (r *lastLineColumns) AdvanceLine() {
	r.Reader.AdvanceLine()
	if _, segment := r.Reader.Position(); segment.Start >= len(r.Source()) {
		r.Reader.SetPadding(0)
	}
}

func (r *lastLineColumns) AdvanceToEOL() {
	r.Reader.AdvanceToEOL()
	if _, segment := r.Reader.Position(); segment.Start >= len(r.Source()) && segment.Padding > 0 {
		r.Reader.Advance(0)
		r.Reader.SetPadding(0)
	}
}

func (r *lastLineColumns) Advance(n int) {
	_, segment := r.Reader.Position()
	if segment.Start < len(r.Source()) || segment.Padding == 0 {
		r.Reader.Advance(n)
		return
	}
	r.Reader.Advance(0)
	r.Reader.SetPadding(max(segment.Padding-n, 0))
}

func (r *lastLineColumns) AdvanceAndSetPadding(n, padding int) {
	r.Advance(n)
	if _, segment := r.Reader.Position(); padding > segment.Padding {
		r.Reader.SetPadding(padding)
	}
}

func multilineCodeSpanText(span *ast.CodeSpan, source []byte) (text string, ok bool) {
	return multilineCodeSpanTextPieces(span, source, nil)
}

func multilineCodeSpanTextPieces(span *ast.CodeSpan, source []byte, pieces *[]sourcePiece) (text string, ok bool) {
	if pieces != nil {
		*pieces = (*pieces)[:0]
	}
	first, _ := span.FirstChild().(*ast.Text)
	last, _ := span.LastChild().(*ast.Text)
	if first == nil || last == nil {
		return "", false
	}
	trimmed := first.Segment.Start > 0 && source[first.Segment.Start-1] != '`'
	stop := last.Segment.Stop
	if trimmed {
		stop++
	}
	closerAlone := stop > last.Segment.Start && source[stop-1] == '\n'
	if first == last && !closerAlone {
		return "", false
	}
	var content strings.Builder
	split, endsSplit := false, false
	copied := func(from, to int) {
		if pieces != nil {
			*pieces = appendPiece(*pieces, content.Len(), content.Len()+to-from, from)
		}
		content.Write(source[from:to])
	}
	indent := func(start int) {
		columns, whitespace := untrimmedIndent(span, start, source)
		content.WriteString(strings.Repeat(" ", columns))
		copied(start-len(whitespace), start)
		split = split || columns > 0
		endsSplit = columns > 0 && whitespace == ""
	}
	for child := span.FirstChild(); child != nil; child = child.NextSibling() {
		line := child.(*ast.Text).Segment
		from, to := line.Start, line.Stop
		if child == span.FirstChild() && trimmed {
			from--
		} else if child != span.FirstChild() {
			indent(line.Start)
		}
		if child == span.LastChild() && trimmed {
			to++
		}
		copied(from, to)
		endsSplit = endsSplit && from == to
	}
	if closerAlone {
		endsSplit = false
		if next := bytes.IndexByte(source[stop:], '`'); next >= 0 {
			indent(stop + next)
		}
	}
	text = content.String()
	if !endsSplit && (CodeSpanPadded(text) || split && len(text) >= 2 && isCodePadding(text[0]) && isCodePadding(text[len(text)-1])) {
		text = text[1 : len(text)-1]
		if pieces != nil {
			*pieces = piecesWithin(*pieces, 1, len(text)+1)
		}
	}
	return text, true
}

func CodeSpanPadded(text string) bool {
	return len(text) >= 2 && isCodePadding(text[0]) && isCodePadding(text[len(text)-1]) && strings.Trim(text, " \n") != ""
}

func isCodePadding(char byte) bool { return char == ' ' || char == '\n' }

func untrimmedIndent(node ast.Node, start int, source []byte) (columns int, whitespace string) {
	root := node
	for root.Parent() != nil {
		root = root.Parent()
	}
	attribute, _ := root.Attribute(untrimmedLinesAttr)
	recorded, _ := attribute.(map[int]gmtext.Segment)
	line, ok := recorded[start]
	if !ok {
		return 0, ""
	}
	return line.Padding, string(source[line.Start:start])
}

func lineStart(source []byte, position int) int {
	for position > 0 && source[position-1] != '\n' {
		position--
	}
	return position
}

func insideImage(node ast.Node) bool {
	for parent := node.Parent(); parent != nil; parent = parent.Parent() {
		if _, ok := parent.(*ast.Image); ok {
			return true
		}
	}
	return false
}

func parseFrontmatterBlock(source []byte) (front *Node, rest int, unclosed bool) {
	var content []string
	for start, index := 0, 0; start < len(source); index++ {
		end := len(source)
		if next := bytes.IndexByte(source[start:], '\n'); next >= 0 {
			end = start + next + 1
		}
		line := strings.TrimRight(string(bytes.TrimSuffix(source[start:end], []byte("\n"))), " \t")
		switch {
		case index == 0 && line != "---":
			return nil, 0, false
		case index > 0 && line == "---":
			text := "---\n---"
			if joined := strings.Join(content, "\n"); joined != "" {
				text = "---\n" + joined + "\n---"
			}
			return &Node{Type: "frontmatter", Children: []*Node{{Type: "text", Text: text}}}, end, false
		case index > 0:
			content = append(content, string(bytes.TrimSuffix(source[start:end], []byte("\n"))))
		}
		start = end
	}
	return nil, 0, len(source) > 0
}
