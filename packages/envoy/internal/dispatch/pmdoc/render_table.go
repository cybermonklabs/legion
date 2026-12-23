package pmdoc

import (
	"fmt"
	"slices"
	"strings"
)

func (r *renderer) table(table *Node, prefix string) {
	if len(table.Children) == 0 || table.Children[0].Type != "table_header_row" {
		r.err = fmt.Errorf("%w: table requires a header row", ErrSchema)
		return
	}
	grid, _ := r.tableGrid(table)
	r.tableRow(table.Children[0], grid[0], true, prefix)
	r.writeSyntax("\n" + prefix + "| ")
	for i, cell := range grid[0] {
		if i > 0 {
			r.writeSyntax(" | ")
		}
		r.writeSyntax(tableAlignment(attrsOf[TableCellAttrs](cell.Attrs.Core).Alignment.Value()))
	}
	r.writeSyntax(" |")
	for index, row := range table.Children[1:] {
		if len(row.Children) == 0 {
			continue
		}
		r.writeSyntax("\n" + prefix)
		r.tableRow(row, grid[index+1], false, prefix)
	}
}

func (r *renderer) tableRow(row *Node, cells []*Node, header bool, prefix string) {
	want := "table_cell"
	rowType := "table_row"
	if header {
		want = "table_header"
		rowType = "table_header_row"
	}
	if row.Type != rowType {
		r.err = fmt.Errorf("%w: unexpected table row %q", ErrSchema, row.Type)
		return
	}
	r.writeSyntax("| ")
	for i, cell := range cells {
		if cell.Type != want {
			r.err = fmt.Errorf("%w: table row contains %q", ErrSchema, cell.Type)
			return
		}
		if i > 0 {
			r.writeSyntax(" | ")
		}
		if len(cell.Children) != 1 || cell.Children[0].Type != "paragraph" {
			r.err = fmt.Errorf("%w: table cell requires one paragraph", ErrSchema)
			return
		}
		written, _ := codePipesOutOfCode(hardBreaksAsSpaces(cell.Children[0].Children))
		r.tableCellInline(written, prefix)
	}
	r.writeSyntax(" |")
}

func codePipesOutOfCode(nodes []*Node) ([]*Node, []string) {
	if !slices.ContainsFunc(nodes, func(node *Node) bool {
		if strings.IndexByte(node.Text, '|') < 0 {
			return false
		}
		_, code := codeSpanMarks(node)
		return code
	}) {
		return nodes, nil
	}
	var out []*Node
	var held []string
	run, opens, heldOpens := 0, -1, -1
	var marks []Mark
	for index, node := range nodes {
		written, code := codeSpanMarks(node)
		if !code {
			run, opens = 0, -1
			if out != nil {
				out = append(out, node)
			}
			continue
		}
		if opens < 0 || !marksEqual(written, marks) {
			run, opens, marks = 0, index, written
		}
		from := 0
		for at := range len(node.Text) {
			char := node.Text[at]
			if char == '|' && run%2 == 1 {
				if out == nil {
					out = append(make([]*Node, 0, len(nodes)+2), nodes[:index]...)
				}
				if heldOpens != opens {
					held, heldOpens = append(held, codeSpanText(nodes, opens, marks)), opens
				}
				if at > from {
					out = append(out, &Node{Type: "text", Text: node.Text[from:at], Marks: node.Marks})
				}
				out = append(out, &Node{Type: "text", Text: "|", Marks: withoutMark(slices.Clone(node.Marks), "inlineCode")})
				from = at + 1
			}
			if char == '\\' {
				run++
			} else {
				run = 0
			}
		}
		switch {
		case out == nil:
		case from == 0:
			out = append(out, node)
		case from < len(node.Text):
			out = append(out, &Node{Type: "text", Text: node.Text[from:], Marks: node.Marks})
		}
	}
	if out == nil {
		return nodes, nil
	}
	return out, held
}

func codeSpanMarks(node *Node) ([]Mark, bool) {
	if node.Type != "text" || !HasMark(node, "inlineCode") {
		return nil, false
	}
	return writtenMarks(node, true, true), true
}

func codeSpanText(nodes []*Node, opens int, marks []Mark) string {
	var text strings.Builder
	for _, node := range nodes[opens:] {
		if written, code := codeSpanMarks(node); !code || !marksEqual(written, marks) {
			break
		}
		text.WriteString(node.Text)
	}
	return text.String()
}

// TableCodePipes is each code span, in a cell of a table in block, a document-level block, whose
// text holds a `|` after an odd run of backslashes, which no markdown of a cell writes
// (codePipesOutOfCode), in document order: a cell holding two such spans is in it twice. A write a
// caller makes that adds one is refused with it (TableCodePipe.Error); a browser edit holding one
// is stored with the `|` written after the code, as tableRow writes it. The error is a panic
// (ErrPanic) walking the tree, this package's bug.
func TableCodePipes(block *Node) (cells []TableCodePipe, err error) {
	defer recoverPanic(&cells, &err, "finding code a table cell cannot write")
	Walk(block, func(node *Node) bool {
		if node.Type != "table" {
			return true
		}
		for rowIndex, row := range node.Children {
			for column, cell := range row.Children {
				if len(cell.Children) != 1 {
					continue
				}
				_, held := codePipesOutOfCode(cell.Children[0].Children)
				for _, code := range held {
					cells = append(cells, TableCodePipe{Table: node, Row: rowIndex, Column: column, Code: code})
				}
			}
		}
		return true
	})
	return cells, nil
}

// TableCodePipe is a code span in a table cell whose text holds a `|` after an odd run of
// backslashes (TableCodePipes): the table, the cell's row and column, and the code span's text.
// It is also the refusal (ErrSchema) of a write that adds it, naming the cell: the table's block
// id, the row's index among the table's rows (0 the header row), the cell's index in its row (the
// indexes delete_row and delete_column take), and the header cell drawn above it, and saying what
// to write instead. The header is found with the table laid out on its own (headerAbove on a full
// span budget), so it can differ from the one GET /blocks names only once earlier tables in the
// document have spent the span budget (spansBefore).
type TableCodePipe struct {
	Table       *Node
	Row, Column int
	Code        string
}

func (cell TableCodePipe) Error() string {
	table := "a table"
	if id := cell.Table.ID(); id != "" {
		table = fmt.Sprintf("table %q", id)
	}
	where := fmt.Sprintf("row %d, column %d", cell.Row, cell.Column)
	if cell.Row == 0 {
		where += " (the header row)"
	} else if header, found := headerAbove(&renderer{spanBudget: maxSpanCells}, cell.Table, cell.Row, cell.Column); found {
		where += fmt.Sprintf(" (under the header \"%s\")", header)
	}
	return fmt.Sprintf("%s holds code in %s whose text has a | right after a backslash, \"%s\", which a table cell's markdown cannot write: "+
		"in a cell a | is written \\|, in code too, \\\\| ends the cell, and a backslash escapes nothing in code; "+
		"drop the backslash before the |, or end the code before the | and write the | as text", table, where, cell.Code)
}

func (TableCodePipe) Unwrap() error { return ErrSchema }

func (r *renderer) tableGrid(table *Node) (grid [][]*Node, headerCells int) {
	covered := map[[2]int]*Node{}
	lastCovered := make([]int, len(table.Children))
	limit := maxColspan
	for index, row := range table.Children {
		lastCovered[index] = -1
		limit = max(limit, len(row.Children))
	}
	grid = make([][]*Node, len(table.Children))
	width := 0
	for rowIndex, row := range table.Children {
		kind := "table_cell"
		if row.Type == "table_header_row" {
			kind = "table_header"
		}
		var cells []*Node
		fill := func(until int) {
			for {
				spanning, spanned := covered[[2]int{rowIndex, len(cells)}]
				if !spanned && (len(cells) >= until || r.spanBudget == 0) {
					return
				}
				if !spanned {
					r.spanBudget--
				}
				cells = append(cells, emptyTableCell(kind, spanning))
			}
		}
		for _, cell := range row.Children {
			fill(0)
			column := len(cells)
			spans := attrsOf[TableCellAttrs](cell.Attrs.Core)
			columns := max(1, min(IntOr(spans.Colspan, 1), maxColspan, limit-column))
			rows := min(max(1, IntOr(spans.Rowspan, 1)), len(table.Children)-rowIndex)
			cells = append(cells, cell)
			tail := min(columns-1, r.spanBudget)
			r.spanBudget -= tail
			for range tail {
				cells = append(cells, emptyTableCell(kind, cell))
			}
			for below := 1; below < rows && r.spanBudget > 0; below++ {
				covers := min(1+tail, r.spanBudget)
				r.spanBudget -= covers
				for offset := range covers {
					covered[[2]int{rowIndex + below, column + offset}] = cell
				}
				lastCovered[rowIndex+below] = max(lastCovered[rowIndex+below], column+covers-1)
			}
		}
		fill(lastCovered[rowIndex] + 1)
		grid[rowIndex] = cells
		width = max(width, len(cells))
	}
	headerCells = len(grid[0])
	for column := headerCells; column < width; column++ {
		var under *Node
		for _, row := range grid[1:] {
			if column < len(row) {
				under = row[column]
				break
			}
		}
		grid[0] = append(grid[0], emptyTableCell("table_header", under))
	}
	return grid, headerCells
}

const maxColspan = 1000

const maxSpanCells = 100_000

func emptyTableCell(kind string, like *Node) *Node {
	return &Node{
		Type:     kind,
		Attrs:    paddedCellAttrs(like),
		Children: []*Node{{Type: "paragraph"}},
	}
}

func tableAlignment(alignment string) string {
	switch alignment {
	case "left":
		return ":---"
	case "center":
		return ":---:"
	case "right":
		return "---:"
	default:
		return "---"
	}
}
