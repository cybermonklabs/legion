package pmdoc

const maxColspan = 1000

const maxSpanCells = 100_000

// gridBudget is how many more cells the tables of a document may get for the cells that others
// span, and whether a table got fewer than its spans ask for.
type gridBudget struct {
	left     int
	cutShort bool
}

func newGridBudget() *gridBudget { return &gridBudget{left: maxSpanCells} }

func tableGrid(table *Node, budget *gridBudget) (grid [][]*Node, headerCells int) {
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
				if !spanned && (len(cells) >= until || budget.left == 0) {
					budget.cutShort = budget.cutShort || len(cells) < until
					return
				}
				if !spanned {
					budget.left--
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
			tail := min(columns-1, budget.left)
			budget.cutShort = budget.cutShort || tail < columns-1
			budget.left -= tail
			for range tail {
				cells = append(cells, emptyTableCell(kind, cell))
			}
			for below := 1; below < rows; below++ {
				covers := min(1+tail, budget.left)
				budget.cutShort = budget.cutShort || covers < 1+tail
				if covers == 0 {
					break
				}
				budget.left -= covers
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

func emptyTableCell(kind string, like *Node) *Node {
	return &Node{
		Type:     kind,
		Attrs:    paddedCellAttrs(like),
		Children: []*Node{{Type: "paragraph"}},
	}
}
