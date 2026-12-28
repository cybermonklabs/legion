package pmdoc

import (
	"slices"
	"strings"
)

type BlockPath struct {
	ID    string
	Type  string
	Path  []BlockPathEntry
	Table *TablePosition
}

type BlockPathEntry struct {
	Type  string
	ID    string
	Index int
}

type TablePosition struct {
	ID     string
	Row    *int
	Column *int
	Header *string
	Cells  []string
}

// BlockPathOf is BlockPathOf under the installed manifest.
func BlockPathOf(doc *Node, blockID string) (BlockPath, error) {
	return CurrentSchemaContext().BlockPathOf(doc, blockID)
}

// BlockPathOf returns the path from doc's root to its block blockID, with doc validated under
// this context.
func (c SchemaContext) BlockPathOf(doc *Node, blockID string) (BlockPath, error) {
	if _, err := c.ValidateDocument(doc, "BlockPathOf"); err != nil {
		return BlockPath{}, err
	}
	indexes, _, ok := findBlock(doc, blockID)
	if !ok {
		return BlockPath{}, missingBlock(doc, blockID)
	}
	path := BlockPath{ID: blockID, Path: make([]BlockPathEntry, len(indexes))}
	node := doc
	for depth, index := range indexes {
		node = node.Children[index]
		id := node.ID()
		path.Path[depth] = BlockPathEntry{Type: node.Type, ID: id, Index: index}
		if node.Type == "table" {
			path.Table = tablePosition(doc, node, id, indexes[depth+1:])
		}
	}
	path.Type = node.Type
	return path, nil
}

func tablePosition(doc, table *Node, id string, below []int) *TablePosition {
	position := &TablePosition{ID: id}
	if len(below) == 0 {
		return position
	}
	row := below[0]
	position.Row, position.Cells = &row, cellOpenings(table.Children[row])
	if len(below) == 1 {
		return position
	}
	column := below[1]
	header, _ := headerAbove(spansBefore(doc, table), table, row, column)
	position.Column, position.Header = &column, &header
	return position
}

func headerAbove(spans *renderer, table *Node, row, column int) (string, bool) {
	header := layoutTable(spans, table).cellHeaders(table, row)[column]
	if header < 0 {
		return "", false
	}
	return oneLineText(table.Children[0].Children[header]), true
}

func spansBefore(doc, table *Node) *renderer {
	spans := &renderer{spanBudget: maxSpanCells}
	Walk(doc, func(node *Node) bool {
		if node == table {
			return false
		}
		if node.Type == "table" && spans.spanBudget > 0 {
			spans.tableGrid(node)
		}
		return true
	})
	return spans
}

func cellOpenings(row *Node) []string {
	cells := make([]string, len(row.Children))
	for index, cell := range row.Children {
		cells[index] = openingWords(oneLineText(cell))
	}
	return cells
}

type tableLayout struct {
	grid     [][]*Node
	covering []int
}

func layoutTable(spans *renderer, table *Node) tableLayout {
	grid, headerCells := spans.tableGrid(table)
	headerRow := table.Children[0].Children
	layout := tableLayout{grid: grid, covering: make([]int, headerCells)}
	next := 0
	for column, cell := range grid[0][:headerCells] {
		if next < len(headerRow) && cell == headerRow[next] {
			next++
		}
		layout.covering[column] = next - 1
	}
	return layout
}

func (layout tableLayout) cellHeaders(table *Node, rowIndex int) []int {
	row := table.Children[rowIndex].Children
	heads := make([]int, len(row))
	written := layout.grid[rowIndex]
	at := 0
	for column, cell := range row {
		for written[at] != cell {
			at++
		}
		heads[column] = -1
		if at < len(layout.covering) {
			heads[column] = layout.covering[at]
		}
	}
	return heads
}

type TableRow struct {
	ID    string
	Index int
	Cells []TableCell
}

type TableCell struct {
	ID     string
	Row    int
	Column int
	Header string
	Text   string
}

func TableRows(doc *Node) (map[string][]TableRow, error) {
	valid, err := ValidateDocument(doc, "TableRows")
	if err != nil {
		return nil, err
	}
	return valid.TableRows()
}

func (d ValidDocument) TableRows() (map[string][]TableRow, error) {
	if d.doc == nil {
		return TableRows(nil)
	}
	doc := d.doc
	rows := map[string][]TableRow{}
	spans := &renderer{spanBudget: maxSpanCells}
	Walk(doc, func(node *Node) bool {
		if node.Type != "table" {
			return true
		}
		id := node.ID()
		if _, earlier := rows[id]; id == "" || earlier {
			if spans.spanBudget > 0 {
				spans.tableGrid(node)
			}
			return true
		}
		layout := layoutTable(spans, node)
		cells, heads := make([][]string, len(node.Children)), make([][]int, len(node.Children))
		for rowIndex, row := range node.Children {
			cells[rowIndex], heads[rowIndex] = cellOpenings(row), layout.cellHeaders(node, rowIndex)
		}
		rows[id] = listRows(node, cells, heads)
		return true
	})
	return rows, nil
}

func BlockPathsAndTableRows(doc *Node) (map[string]BlockPath, map[string][]TableRow, error) {
	valid, err := ValidateDocument(doc, "BlockPathsAndTableRows")
	if err != nil {
		return nil, nil, err
	}
	return valid.BlockPathsAndTableRows()
}

func (d ValidDocument) BlockPathsAndTableRows() (map[string]BlockPath, map[string][]TableRow, error) {
	if d.doc == nil {
		return BlockPathsAndTableRows(nil)
	}
	walker := blockPathWalker{paths: map[string]BlockPath{}, rows: map[string][]TableRow{}, spans: &renderer{spanBudget: maxSpanCells}}
	walker.children(d.doc, nil)
	return walker.paths, walker.rows, nil
}

func listRows(table *Node, cells [][]string, heads [][]int) []TableRow {
	listed := make([]TableRow, len(table.Children))
	for rowIndex, row := range table.Children {
		rowID := row.ID()
		listed[rowIndex] = TableRow{ID: rowID, Index: rowIndex, Cells: make([]TableCell, len(row.Children))}
		for column, cell := range row.Children {
			cellID := cell.ID()
			header := ""
			if h := heads[rowIndex][column]; h >= 0 {
				header = cells[0][h]
			}
			listed[rowIndex].Cells[column] = TableCell{ID: cellID, Row: rowIndex, Column: column, Header: header, Text: cells[rowIndex][column]}
		}
	}
	return listed
}

type blockPathWalker struct {
	paths map[string]BlockPath
	rows  map[string][]TableRow
	stack []BlockPathEntry
	spans *renderer
}

func (w *blockPathWalker) children(parent *Node, table *TablePosition) {
	for index, child := range parent.Children {
		if isInlineNodeType(child.Type) {
			continue
		}
		id, hasID := child.Attrs.BlockID.Get()
		w.stack = append(w.stack, BlockPathEntry{Type: child.Type, ID: id, Index: index})
		if child.Type == "table" {
			w.table(child, id, hasID)
		} else {
			w.record(child, id, hasID, table)
			w.children(child, table)
		}
		w.stack = w.stack[:len(w.stack)-1]
	}
}

func (w *blockPathWalker) record(node *Node, id string, hasID bool, table *TablePosition) {
	if !hasID {
		return
	}
	if _, taken := w.paths[id]; taken {
		return
	}
	w.paths[id] = BlockPath{ID: id, Type: node.Type, Path: slices.Clone(w.stack), Table: table}
}

func (w *blockPathWalker) table(table *Node, id string, hasID bool) {
	w.record(table, id, hasID, &TablePosition{ID: id})
	layout := layoutTable(w.spans, table)
	headers := make([]string, len(table.Children[0].Children))
	for index, cell := range table.Children[0].Children {
		headers[index] = oneLineText(cell)
	}
	widest := len(table.Children)
	for _, row := range table.Children {
		widest = max(widest, len(row.Children))
	}
	ordinals := make([]int, widest)
	for index := range ordinals {
		ordinals[index] = index
	}
	cells, heads := make([][]string, len(table.Children)), make([][]int, len(table.Children))
	var noHeader string
	for rowIndex, row := range table.Children {
		rowID, rowHasID := row.Attrs.BlockID.Get()
		w.stack = append(w.stack, BlockPathEntry{Type: row.Type, ID: rowID, Index: rowIndex})
		cells[rowIndex], heads[rowIndex] = cellOpenings(row), layout.cellHeaders(table, rowIndex)
		w.record(row, rowID, rowHasID, &TablePosition{ID: id, Row: &ordinals[rowIndex], Cells: cells[rowIndex]})
		for column, cell := range row.Children {
			header := &noHeader
			if h := heads[rowIndex][column]; h >= 0 {
				header = &headers[h]
			}
			position := &TablePosition{ID: id, Row: &ordinals[rowIndex], Column: &ordinals[column], Header: header, Cells: cells[rowIndex]}
			cellID, cellHasID := cell.Attrs.BlockID.Get()
			w.stack = append(w.stack, BlockPathEntry{Type: cell.Type, ID: cellID, Index: column})
			w.record(cell, cellID, cellHasID, position)
			w.children(cell, position)
			w.stack = w.stack[:len(w.stack)-1]
		}
		w.stack = w.stack[:len(w.stack)-1]
	}
	if _, earlier := w.rows[id]; id != "" && !earlier {
		w.rows[id] = listRows(table, cells, heads)
	}
}

func oneLineText(node *Node) string {
	return strings.Join(strings.Fields(TextContent(node)), " ")
}
