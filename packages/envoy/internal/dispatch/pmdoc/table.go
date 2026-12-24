package pmdoc

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

type lazyAwareTable struct{}

func unescapeTablePipes(root ast.Node, source []byte) {
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		switch {
		case !entering:
			return ast.WalkContinue, nil
		case node.Kind() == extensionast.KindTableCell:
			_ = ast.Walk(node, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
				if entering && node.Kind() == ast.KindCodeSpan {
					unescapeCodeSpanPipes(node, source)
					return ast.WalkSkipChildren, nil
				}
				return ast.WalkContinue, nil
			})
			return ast.WalkSkipChildren, nil
		}
		if node.Type() == ast.TypeInline {
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
}

func unescapeCodeSpanPipes(span ast.Node, source []byte) {
	for child := span.FirstChild(); child != nil; {
		next := child.NextSibling()
		if text, ok := child.(*ast.Text); ok {
			rest := text
			for index := text.Segment.Start + 1; index < text.Segment.Stop; index++ {
				if source[index] != '|' || source[index-1] != '\\' {
					continue
				}
				before := ast.NewRawTextSegment(rest.Segment.WithStop(index - 1))
				after := ast.NewRawTextSegment(rest.Segment.WithStart(index))
				span.InsertAfter(span, rest, before)
				span.InsertAfter(span, before, after)
				span.RemoveChild(span, rest)
				rest = after
			}
		}
		child = next
	}
}

const maxTablePaddingCells = 10_000

var ErrTablePadding = fmt.Errorf("%w: table padding", ErrSchema)

var (
	tablePaddingErrorKey = parser.NewContextKey()
	writeBudgetKey       = parser.NewContextKey()
	// spellingKey holds the spelling (spellBudget) whose work a parse counts (readSource), where a
	// spelling makes the parse.
	spellingKey = parser.NewContextKey()
	// tallyKey holds the record of what a parse counts (parseTally), where its budget holds one.
	tallyKey = parser.NewContextKey()
)

type tablePadding struct {
	written int
	implied int
}

func (p tablePadding) cells() int {
	return p.implied - p.written
}

// WriteBudget is what one caller write's markdown may cost: the elements it makes (elementCount),
// and the empty cells reading or padding its tables may add to their short rows. A caller write
// takes one (NewWriteBudget) and spends it on every parse of the markdown it sends and every table
// it pads, so the elements and cells it costs are bounded however many operations carry them.
// Reading back a rendering spends a budget of its own (readBackBudget), which counts no elements.
// spelling is the spelling a parse on the budget is made for, which counts the bytes it parses
// (spellBudget.reading), and tally the record of what a parse on it counts, which a write's
// Spellings keeps with a parse it shares (writeMemo.read).
type WriteBudget struct {
	cells    int
	tables   int
	limit    int
	scope    string
	elements elementCount
	spelling *spellBudget
	tally    *parseTally
}

func NewWriteBudget() *WriteBudget {
	return &WriteBudget{limit: maxTablePaddingCells, scope: "this write", elements: newElementCount(MaxDocumentElements)}
}

// writeBudgetState is what a parse reads and spends of a WriteBudget, by which a write's Spellings
// keys a parse it keeps and which it puts back on the budget when the parse is asked again.
type writeBudgetState struct {
	cells, tables, limit int
	scope                string
	elements             elementCount
}

func (b *WriteBudget) state() writeBudgetState {
	return writeBudgetState{cells: b.cells, tables: b.tables, limit: b.limit, scope: b.scope, elements: b.elements}
}

func (b *WriteBudget) setState(state writeBudgetState) {
	b.cells, b.tables, b.limit, b.scope, b.elements = state.cells, state.tables, state.limit, state.scope, state.elements
}

// readBackBudget is the budget of one parse of a rendering. The renderer writes a row short
// where its table's spans are left unwritten (renderSpanlessIn) or past the cells its spans may add
// (maxSpanCells), or where the tree holds a short row, so the cells its parse pads are the tree's
// own, not a caller's: a table the browser editor pads whose spans the renderer writes whole pads
// at most maxSpanCells cells in any read-back. A rendering's elements are its tree's, so they are
// not counted.
func readBackBudget() *WriteBudget {
	return &WriteBudget{limit: maxSpanCells, scope: "this read-back", elements: newElementCount(0)}
}

func quoteBudget() *WriteBudget {
	return &WriteBudget{limit: 0, scope: "a quote", elements: newElementCount(MaxDocumentElements)}
}

func (b *WriteBudget) add(padding tablePadding) error {
	b.tables++
	b.cells += padding.cells()
	if b.cells <= b.limit {
		return nil
	}
	return fmt.Errorf(
		"%w: table %d writes %d cells, which padding its rows to the table's width would make %d, adding %d; tables in %s would add %d cells (limit %d)",
		ErrTablePadding, b.tables, padding.written, padding.implied, padding.cells(), b.scope, b.cells, b.limit,
	)
}

func recordTablePadding(pc parser.Context, padding tablePadding) bool {
	if err := pc.Get(writeBudgetKey).(*WriteBudget).add(padding); err != nil {
		pc.Set(tablePaddingErrorKey, err)
		return true
	}
	return false
}

func (lazyAwareTable) Extend(m goldmark.Markdown) {
	m.Parser().AddOptions(parser.WithParagraphTransformers(util.Prioritized(lazyTableRows{table: extension.NewTableParagraphTransformer()}, 200)))
}

type lazyTableRows struct{ table parser.ParagraphTransformer }

func (t lazyTableRows) Transform(node *ast.Paragraph, reader gmtext.Reader, pc parser.Context) {
	source := reader.Source()
	rows, found, _ := findTableRows(paragraphTableLines(node, source, pc), 1)
	if !found {
		return
	}
	padding := rows.padding(node.Lines(), source)
	if recordTablePadding(pc, padding) {
		return
	}
	if count := countedElements(pc); count != nil && rows.charge(count, node.Lines()) {
		return
	}
	t.transform(node, rows, reader, pc)
}

type tableRows struct{ header, width int }

type tableLines struct {
	lines  *gmtext.Segments
	read   map[int]gmtext.Segment
	lazy   []int
	source []byte
}

func paragraphTableLines(paragraph *ast.Paragraph, source []byte, pc parser.Context) tableLines {
	read, _ := pc.Get(untrimmedLinesKey).(map[int]gmtext.Segment)
	lazy, _ := paragraph.Attribute(lazyLinesAttr)
	starts, _ := lazy.([]int)
	return tableLines{lines: paragraph.Lines(), read: read, lazy: starts, source: source}
}

func (l tableLines) len() int { return l.lines.Len() }

func (l tableLines) at(index int) gmtext.Segment {
	return tabExpandedLine(l.asRead(index), l.source)
}

func (l tableLines) asRead(index int) gmtext.Segment {
	line := l.lines.At(index)
	if read, ok := l.read[line.Start]; ok {
		return read
	}
	return line
}

func (l tableLines) isLazy(index int) bool {
	if len(l.lazy) == 0 {
		return false
	}
	_, lazy := slices.BinarySearch(l.lazy, lineStart(l.source, l.lines.At(index).Start))
	return lazy
}

func findTableRows(lines tableLines, from int) (rows tableRows, found bool, next int) {
	for delimiter := max(from, 1); delimiter < lines.len(); delimiter++ {
		width, ok := tableDelimiterWidth(lines.at(delimiter), lines.source)
		if !ok || lines.isLazy(delimiter) {
			continue
		}
		header := lines.at(delimiter - 1)
		if indent, _ := util.IndentWidth(header.Value(lines.source), 0); indent > 3 {
			continue
		}
		if headerCells(header, lines.source) != width {
			continue
		}
		return tableRows{header: delimiter - 1, width: width}, true, -1
	}
	return tableRows{}, false, lines.len()
}

func (r tableRows) padding(lines *gmtext.Segments, source []byte) tablePadding {
	var padding tablePadding
	for row := r.header; row < lines.Len(); row++ {
		if row == r.header+1 {
			continue
		}
		padding.written += min(tableRowWidth(tabExpandedLine(lines.At(row), source), source), r.width)
		padding.implied += r.width
	}
	return padding
}

func (r tableRows) charge(count *parseCount, lines *gmtext.Segments) bool {
	for row := r.header; row < lines.Len(); row++ {
		if row != r.header+1 && count.charge(r.width, lines.At(row).Start) {
			return true
		}
	}
	return false
}

var tableDelimiterCell = regexp.MustCompile(`^\s*:?-+:?\s*$`)

func tableDelimiterWidth(segment gmtext.Segment, source []byte) (int, bool) {
	line := segment.Value(source)
	if indent, _ := util.IndentWidth(line, 0); indent > 3 {
		return 0, false
	}
	allHyphens := true
	for _, char := range line {
		if char != '-' {
			allHyphens = false
		}
		if !(util.IsSpace(char) || char == '-' || char == '|' || char == ':') {
			return 0, false
		}
	}
	if allHyphens {
		return 0, false
	}
	cells := bytes.Split(line, []byte{'|'})
	if util.IsBlank(cells[0]) {
		cells = cells[1:]
	}
	if len(cells) > 0 && util.IsBlank(cells[len(cells)-1]) {
		cells = cells[:len(cells)-1]
	}
	if len(cells) == 0 {
		return 0, false
	}
	for _, cell := range cells {
		if !tableDelimiterCell.Match(cell) {
			return 0, false
		}
	}
	return len(cells), true
}

func tableRowWidth(segment gmtext.Segment, source []byte) int {
	width := 0
	rowCells(segment, source, func(int, []byte) { width++ })
	return width
}

func headerCells(segment gmtext.Segment, source []byte) int {
	segment = segment.TrimLeftSpace(source)
	segment = segment.TrimRightSpace(source)
	line := segment.Value(source)
	cells, open := 0, len(line) > 0 && line[0] != '|'
	for index, char := range line {
		if char == ' ' || char == '\t' {
			continue
		}
		if open {
			cells++
			open = false
		}
		if char == '|' && !escapedByBackslashes(line, index) {
			open = true
		}
	}
	return cells
}

func rowCells(segment gmtext.Segment, source []byte, visit func(index int, value []byte)) {
	segment = segment.TrimLeftSpace(source)
	segment = segment.TrimRightSpace(source)
	line := segment.Value(source)
	position, limit := 0, len(line)
	if limit > 0 && line[position] == '|' {
		position++
	}
	if limit > 0 && line[limit-1] == '|' {
		limit--
	}
	for index := 0; position < limit; index++ {
		closure := position
		for closure < limit && (line[closure] != '|' || escapedByBackslashes(line, closure)) {
			closure++
		}
		visit(index, line[position:closure])
		position = closure + 1
	}
}

func (t lazyTableRows) transform(node *ast.Paragraph, rows tableRows, reader gmtext.Reader, pc parser.Context) {
	textBeforeTable(node, rows, reader.Source())
	lines := node.Lines()
	first := lines.At(0)
	start := first.TrimLeftSpace(reader.Source()).Start
	parent, previous := node.Parent(), node.PreviousSibling()
	starts := make([]int, lines.Len())
	for index := range starts {
		starts[index] = lineStart(reader.Source(), lines.At(index).Start)
	}
	segments := lines.Sliced(0, lines.Len())
	if read, ok := node.Attribute(readLinesAttr); ok {
		segments = read.([]gmtext.Segment)
	}
	lazy, _ := node.Attribute(lazyLinesAttr)
	lazyStarts, _ := lazy.([]int)
	node.SetLines(tabExpandedLines(lines, reader.Source()))
	t.table.Transform(node, reader, pc)
	var table *extensionast.Table
	rowStarts, rowSegments := starts, segments
	if node.Parent() != nil {
		kept := node.Lines().Len()
		if kept == len(starts) {
			node.SetLines(lines)
			return
		}
		next, ok := node.NextSibling().(*extensionast.Table)
		if !ok {
			return
		}
		table, rowStarts, rowSegments = next, starts[kept:], segments[kept:]
	} else {
		place := parent.FirstChild()
		if previous != nil {
			place = previous.NextSibling()
		}
		placed, ok := place.(*extensionast.Table)
		if !ok {
			return
		}
		placed.SetPos(start)
		table = placed
	}
	markRows(table, rowStarts, lazyStarts, rowSegments, reader.Source())
}

func textBeforeTable(node *ast.Paragraph, rows tableRows, source []byte) {
	lines := node.Lines()
	if rows.header == 0 || firstDelimiterRow(lines, source) == rows.header+1 {
		return
	}
	text := gmtext.NewSegments()
	for index := range rows.header {
		line := lines.At(index)
		text.Append(line.TrimLeftSpace(source))
	}
	last := text.At(rows.header - 1)
	text.Set(rows.header-1, last.TrimRightSpace(source))
	before := ast.NewParagraph()
	before.SetLines(text)
	before.SetBlankPreviousLines(node.HasBlankPreviousLines())
	node.SetBlankPreviousLines(false)
	node.Parent().InsertBefore(node.Parent(), node, before)
	rest := gmtext.NewSegments()
	rest.AppendAll(lines.Sliced(rows.header, lines.Len()))
	node.SetLines(rest)
	if read, ok := node.Attribute(readLinesAttr); ok {
		node.SetAttribute(readLinesAttr, read.([]gmtext.Segment)[rows.header:])
	}
}

func firstDelimiterRow(lines *gmtext.Segments, source []byte) int {
	for index := 1; index < lines.Len(); index++ {
		if _, ok := tableDelimiterWidth(tabExpandedLine(lines.At(index), source), source); ok {
			return index
		}
	}
	return -1
}

func markRows(table *extensionast.Table, starts, lazy []int, lines []gmtext.Segment, source []byte) {
	markLazyRows(table, starts, lazy)
	markBlockRows(table, lines, source)
	markWideRows(table, lines, source)
	splitAtEvenEscapedPipes(table, source)
	keepEscapedClosingPipes(table, lines, source)
}

func splitAtEvenEscapedPipes(table *extensionast.Table, source []byte) {
	width := len(table.Alignments)
	for row := table.FirstChild(); row != nil; row = row.NextSibling() {
		for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
			if cell.Lines().Len() == 0 {
				continue
			}
			segment := cell.Lines().At(0)
			value := source[segment.Start:segment.Stop]
			start := segment.Start
			for index, char := range value {
				if char != '|' || escapedByBackslashes(value, index) {
					continue
				}
				cell.Lines().Set(0, tableCellSegment(start, segment.Start+index, source))
				next := extensionast.NewTableCell()
				next.SetPos(segment.Start + index + 1)
				next.Lines().Append(gmtext.Segment{})
				if after := cell.NextSibling(); after != nil {
					row.InsertBefore(row, after, next)
				} else {
					row.AppendChild(row, next)
				}
				cell, start = next, segment.Start+index+1
			}
			if start != segment.Start {
				cell.Lines().Set(0, tableCellSegment(start, segment.Stop, source))
			}
		}
		column := 0
		for cell := row.FirstChild(); cell != nil; column++ {
			next := cell.NextSibling()
			if column >= width {
				row.RemoveChild(row, cell)
			}
			cell = next
		}
	}
}

func tableCellSegment(start, stop int, source []byte) gmtext.Segment {
	segment := gmtext.NewSegment(start, stop)
	segment = segment.TrimLeftSpace(source)
	return segment.TrimRightSpace(source)
}

var lazyRowAttr = []byte("pmdoc-lazy-row")

func markLazyRows(table *extensionast.Table, rows, lazy []int) {
	if len(rows) < 3 {
		return
	}
	for _, row := range rows[2:] {
		if slices.Contains(lazy, row) {
			table.SetAttribute(lazyRowAttr, true)
			return
		}
	}
}

type underlineAfterTable struct{ parser.BlockParser }

func (p underlineAfterTable) Open(parent ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	paragraph, ok := pc.LastOpenedBlock().Node.(*ast.Paragraph)
	if !ok || paragraph.Parent() != parent {
		return p.BlockParser.Open(parent, reader, pc)
	}
	table, textBefore := scanForTable(paragraph, reader.Source(), pc)
	if !table {
		return p.BlockParser.Open(parent, reader, pc)
	}
	if line, _ := reader.PeekLine(); !bareMarkerLine.Match(bytes.TrimRight(line, "\n")) {
		return nil, parser.NoChildren
	}
	lines := slices.Clone(paragraph.Lines().Sliced(0, paragraph.Lines().Len()))
	node, state := p.BlockParser.Open(parent, reader, pc)
	if node != nil {
		paragraph.SetAttribute(readLinesAttr, lines)
		if textBefore {
			node.SetAttribute(underlinedTextAttr, true)
		}
	}
	return node, state
}

var readLinesAttr = []byte("pmdoc-read-lines")

var underlinedTextAttr = []byte("pmdoc-underlined-text")

var tableScanAttr = []byte("pmdoc-table-scan")

type tableScan struct {
	rows  tableRows
	found bool
	next  int
}

func scanForTable(paragraph *ast.Paragraph, source []byte, pc parser.Context) (table, textBefore bool) {
	value, _ := paragraph.Attribute(tableScanAttr)
	scan, _ := value.(*tableScan)
	if scan == nil {
		scan = &tableScan{next: 1}
		paragraph.SetAttribute(tableScanAttr, scan)
	}
	if scan.next >= 0 {
		scan.rows, scan.found, scan.next = findTableRows(paragraphTableLines(paragraph, source, pc), scan.next)
	}
	return scan.found, scan.found && scan.rows.header > 0
}

func formsTable(paragraph *ast.Paragraph, source []byte, pc parser.Context) (table, textBefore bool) {
	rows, found, _ := findTableRows(paragraphTableLines(paragraph, source, pc), 1)
	return found, found && rows.header > 0
}

var blockRowAttr = []byte("pmdoc-block-row")

func markBlockRows(table *extensionast.Table, lines []gmtext.Segment, source []byte) {
	for index := 2; index < len(lines); index++ {
		segment := lines[index]
		begin := lineStart(source, segment.Start)
		text := segment.Start
		for text < segment.Stop && (source[text] == ' ' || source[text] == '\t') {
			text++
		}
		indent := columnOf(source[begin:text]) - columnOf(source[begin:segment.Start]) + segment.Padding
		if indent >= 4 || listMarkerStart.Match(source[text:segment.Stop]) {
			table.SetAttribute(blockRowAttr, true)
			return
		}
	}
}

var wideRowAttr = []byte("pmdoc-wide-row")

type wideRow struct {
	cells, width int
	opening      string
	firstBlock   bool
}

func (row wideRow) Error() string {
	return fmt.Sprintf("a table row holding %d cells where its table has %d, written \"%s\": a cell ends at every | not written \\|, in code and links too, and at a | after an even run of backslashes (\\\\|), and goldmark drops the cells past the table's width, which the browser editor's parser keeps; write a | inside a cell as \\|, or give the header and delimiter rows as many cells as the row", row.cells, row.width, row.opening)
}

func markWideRows(table *extensionast.Table, lines []gmtext.Segment, source []byte) {
	width := len(table.Alignments)
	for index := 2; index < len(lines); index++ {
		line := tabExpandedLine(lines[index], source)
		cells, text := 0, false
		rowCells(line, source, func(cell int, value []byte) {
			cells++
			text = text || cell >= width && !util.IsBlank(value)
		})
		if text {
			written := line.TrimLeftSpace(source)
			written = written.TrimRightSpace(source)
			table.SetAttribute(wideRowAttr, wideRow{cells: cells, width: width, opening: openingWords(string(written.Value(source)))})
			return
		}
	}
}

func keepEscapedClosingPipes(table *extensionast.Table, lines []gmtext.Segment, source []byte) {
	index := 0
	for row := table.FirstChild(); row != nil; row, index = row.NextSibling(), index+1 {
		line := index
		if index > 0 {
			line++
		}
		segment := tabExpandedLine(lines[line], source)
		segment = segment.TrimRightSpace(source)
		value := segment.Value(source)
		if len(value) < 2 || value[len(value)-1] != '|' || !escapedByBackslashes(value, len(value)-1) {
			continue
		}
		written := tableRowWidth(segment, source)
		if written > row.ChildCount() {
			continue
		}
		cell := row.FirstChild()
		for range written - 1 {
			cell = cell.NextSibling()
		}
		last := cell.Lines().At(cell.Lines().Len() - 1)
		last.Stop = segment.Stop
		cell.Lines().Set(cell.Lines().Len()-1, last)
	}
}
