package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"unsafe"
)

type BlockPath struct {
	ID    string
	Type  string
	Path  []BlockPathEntry
	Table *TablePosition
}

// BlockPathEntry is one node on a block's path: its type, its block id (empty for a node the live
// document has not stamped yet) and its index among its parent's children.
type BlockPathEntry struct {
	Type  string
	ID    string
	Index int
}

// TablePosition places a block in the table holding it. Row is the row's index among the table's
// rows, 0 the header row, and Column the cell's index in its row - the indexes DeleteTableRow and
// DeleteTableColumn take, so a cell spanning columns (a pasted HTML table's colspan) counts once.
// Row is nil for the table block itself; Column and Header are nil for the table and for a row
// block. Header is the text of the header cell drawn above the cell: the one covering the column
// the renderer writes the cell in once the colspans before it and the rowspans reaching down from
// the rows above take their places, with the table laid out as a render of its document writes it
// (tableLayout), "" where no header cell covers that column. Cells is each cell of the row as its
// opening words, by child index; nil for the table block.
type TablePosition struct {
	ID     string
	Row    *int
	Column *int
	Header *string
	Cells  []string
}

func BlockPathOf(doc *Node, blockID string) (BlockPath, error) {
	if _, err := ValidateDocument(doc, "BlockPathOf"); err != nil {
		return BlockPath{}, err
	}
	indexes, _, ok := findBlock(doc, blockID)
	if !ok {
		return BlockPath{}, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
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

func headerAbove(spans *tableSpans, table *Node, row, column int) (string, bool) {
	header := layoutTable(spans, table).cellHeaders(table, row)[column]
	if header < 0 {
		return "", false
	}
	return oneLineText(table.Children[0].Children[header]), true
}

func spansBefore(doc, table *Node) *tableSpans {
	spans := &tableSpans{budget: maxSpanCells}
	Walk(doc, func(node *Node) bool {
		if node == table {
			return false
		}
		if node.Type == "table" && spans.budget > 0 {
			spans.grid(node)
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

// tableLayout is a table laid out whole, as a write of its document writes it (tableSpans): on the
// span budget the tables before it in document order left (spans), so the table is the one GET
// /text draws, a table past the budget with its spans adding nothing. grid is each row as written,
// cell by cell, and covering is, for each column the header row writes before it is widened to the
// widest row, the index among the header row's children of the header cell covering it. The header
// row is the first, so no rowspan reaches it: each header cell stands at its own first column,
// followed by the columns its colspan adds.
type tableLayout struct {
	grid     [][]*Node
	covering []int
}

func layoutTable(spans *tableSpans, table *Node) tableLayout {
	grid, headerCells := spans.grid(table)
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

// cellHeaders is, for each cell of the table's row at rowIndex in child order, the index among the
// header row's cells of the header cell drawn above it, or -1 where none is: the one covering the
// column the renderer writes the cell in. Every cell stands in its row's grid in child order, so
// one pass over the row places them all.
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

// TableRow is one row of a table as TableRows lists it: its block id ("" for a row the live
// document has not stamped yet), its index among the table's rows (0 the header row, the index
// DeleteTableRow takes) and each of its cells, by child index.
type TableRow struct {
	ID    string
	Index int
	Cells []TableCell
}

// TableCell is one cell of a table row as TableRows lists it: its block id ("" for a cell the live
// document has not stamped yet), its Row and Column (its index in its row, the index
// DeleteTableColumn takes, so a cell spanning columns counts once), the opening words of the header
// cell drawn above it ("" where none is) and its own opening words. A header is listed by its
// opening words, as the header row lists it, so a long header repeated under every row of a long
// table adds no more than they do to each.
type TableCell struct {
	ID     string
	Row    int
	Column int
	Header string
	Text   string
}

// TableRows is every row of every table carrying a block id, keyed by the table's id, each row and
// each cell placed as BlockPathOf places it, with the document's tables laid out once each, in
// document order, on one span budget (tableLayout) and no block's path built. Where two tables
// carry one id, the first in document order is listed under it, as BlockPathOf finds it. A table it
// does not list is laid out only for what its spans spend, and only while the budget lasts. It
// validates doc first (ValidateDocument).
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
	spans := &tableSpans{budget: maxSpanCells}
	Walk(doc, func(node *Node) bool {
		if node.Type != "table" {
			return true
		}
		id := node.ID()
		if _, earlier := rows[id]; id == "" || earlier {
			if spans.budget > 0 {
				spans.grid(node)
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

// BlockPathsAndTableRows is the path of every block carrying a block id, keyed by that id, each as
// BlockPathOf finds it (where two blocks carry one id, the first in document order), and TableRows,
// from one walk. It lays each table out once, in document order, on the document's one span budget
// (tableLayout), for both, so its cost is linear in the document's size: every path of a row shares
// one read-only Cells slice, every block in a cell shares one read-only TablePosition, their Row,
// Column and Header point into storage the table's paths share, and a listed cell's opening words
// and header are the strings its path holds. It validates doc first (ValidateDocument).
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
	walker := blockPathWalker{paths: map[string]BlockPath{}, rows: map[string][]TableRow{}, spans: &tableSpans{budget: maxSpanCells}}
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
	spans *tableSpans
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
	// ordinals[i] is i, so every Row and Column points into one slice rather than an int each.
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

// oneLineText is node's text on one line, as the renderer writes a table cell (hard breaks as
// spaces).
func oneLineText(node *Node) string {
	return strings.Join(strings.Fields(TextContent(node)), " ")
}

// BlockPathIndex keeps every block's path in one parent-linked slice so a cached document read
// retains one entry per block instead of cloning the full ancestor slice at every block.
type BlockPathIndex struct {
	nodes []blockPathNode
	byID  map[string]int32
}

type blockPathNode struct {
	parent int32
	index  int32
	typ    string
	id     string
	table  *TablePosition
}

func BlockPathIndexAndTableRows(doc *Node) (*BlockPathIndex, map[string][]TableRow, error) {
	valid, err := ValidateDocument(doc, "BlockPathIndexAndTableRows")
	if err != nil {
		return nil, nil, err
	}
	return valid.BlockPathIndexAndTableRows()
}

func (d ValidDocument) BlockPathIndexAndTableRows() (*BlockPathIndex, map[string][]TableRow, error) {
	if d.doc == nil {
		return BlockPathIndexAndTableRows(nil)
	}
	nodeCount, idCount := countBlockNodes(d.doc)
	walker := blockPathIndexWalker{
		index: &BlockPathIndex{
			nodes: make([]blockPathNode, 0, nodeCount),
			byID:  make(map[string]int32, idCount),
		},
		rows:  map[string][]TableRow{},
		spans: &tableSpans{budget: maxSpanCells},
	}
	walker.children(d.doc, -1, nil)
	return walker.index, walker.rows, nil
}

func (idx *BlockPathIndex) Lookup(id string) (BlockPath, bool) {
	if idx == nil {
		return BlockPath{}, false
	}
	slot, ok := idx.byID[id]
	if !ok {
		return BlockPath{}, false
	}
	depth := 0
	for cur := slot; cur >= 0; cur = idx.nodes[cur].parent {
		depth++
	}
	entries := make([]BlockPathEntry, depth)
	for cur, pos := slot, depth-1; cur >= 0; cur, pos = idx.nodes[cur].parent, pos-1 {
		node := idx.nodes[cur]
		entries[pos] = BlockPathEntry{Type: node.typ, ID: node.id, Index: int(node.index)}
	}
	leaf := idx.nodes[slot]
	return BlockPath{ID: leaf.id, Type: leaf.typ, Path: entries, Table: leaf.table}, true
}

// HeapBytes is the retained heap weight of idx's slice, lookup map and node strings, adding every
// distinct TablePosition into positions so the caller weighs shared table storage once.
func (idx *BlockPathIndex) HeapBytes(positions map[*TablePosition]struct{}) int64 {
	if idx == nil {
		return 0
	}
	weight := int64(unsafe.Sizeof(BlockPathIndex{})) + int64(cap(idx.nodes))*int64(unsafe.Sizeof(blockPathNode{}))
	if len(idx.byID) > 0 {
		slots := int64(8)
		for slots*7/8 < int64(len(idx.byID)) {
			slots *= 2
		}
		slotSize := int64(unsafe.Sizeof(struct {
			k string
			v int32
		}{})) + 1
		weight += 48 + slots*slotSize
	}
	for index := range idx.nodes {
		node := &idx.nodes[index]
		weight += int64(len(node.id) + len(node.typ))
		if node.table != nil && positions != nil {
			positions[node.table] = struct{}{}
		}
	}
	return weight
}

func countBlockNodes(parent *Node) (nodes, ids int) {
	for _, child := range parent.Children {
		if isInlineNodeType(child.Type) {
			continue
		}
		nodes++
		if _, hasID := child.Attrs.BlockID.Get(); hasID {
			ids++
		}
		childNodes, childIDs := countBlockNodes(child)
		nodes += childNodes
		ids += childIDs
	}
	return nodes, ids
}

type blockPathIndexWalker struct {
	index *BlockPathIndex
	rows  map[string][]TableRow
	spans *tableSpans
}

func (w *blockPathIndexWalker) appendNode(parent int32, index int, node *Node, id string, hasID bool, table *TablePosition) int32 {
	slot := int32(len(w.index.nodes))
	w.index.nodes = append(w.index.nodes, blockPathNode{
		parent: parent,
		index:  int32(index),
		typ:    node.Type,
		id:     id,
		table:  table,
	})
	if hasID {
		if _, taken := w.index.byID[id]; !taken {
			w.index.byID[id] = slot
		}
	}
	return slot
}

func (w *blockPathIndexWalker) children(parent *Node, parentSlot int32, table *TablePosition) {
	for index, child := range parent.Children {
		if isInlineNodeType(child.Type) {
			continue
		}
		id, hasID := child.Attrs.BlockID.Get()
		if child.Type == "table" {
			w.table(child, parentSlot, index, id, hasID)
		} else {
			slot := w.appendNode(parentSlot, index, child, id, hasID, table)
			w.children(child, slot, table)
		}
	}
}

func (w *blockPathIndexWalker) table(table *Node, parentSlot int32, index int, id string, hasID bool) {
	tableSlot := w.appendNode(parentSlot, index, table, id, hasID, &TablePosition{ID: id})
	layout := layoutTable(w.spans, table)
	headers := make([]string, len(table.Children[0].Children))
	for cellIndex, cell := range table.Children[0].Children {
		headers[cellIndex] = oneLineText(cell)
	}
	widest := len(table.Children)
	for _, row := range table.Children {
		widest = max(widest, len(row.Children))
	}
	ordinals := make([]int, widest)
	for ordinal := range ordinals {
		ordinals[ordinal] = ordinal
	}
	cells, heads := make([][]string, len(table.Children)), make([][]int, len(table.Children))
	var noHeader string
	for rowIndex, row := range table.Children {
		rowID, rowHasID := row.Attrs.BlockID.Get()
		cells[rowIndex], heads[rowIndex] = cellOpenings(row), layout.cellHeaders(table, rowIndex)
		rowSlot := w.appendNode(tableSlot, rowIndex, row, rowID, rowHasID, &TablePosition{ID: id, Row: &ordinals[rowIndex], Cells: cells[rowIndex]})
		for column, cell := range row.Children {
			header := &noHeader
			if h := heads[rowIndex][column]; h >= 0 {
				header = &headers[h]
			}
			position := &TablePosition{ID: id, Row: &ordinals[rowIndex], Column: &ordinals[column], Header: header, Cells: cells[rowIndex]}
			cellID, cellHasID := cell.Attrs.BlockID.Get()
			cellSlot := w.appendNode(rowSlot, column, cell, cellID, cellHasID, position)
			w.children(cell, cellSlot, position)
		}
	}
	if _, earlier := w.rows[id]; id != "" && !earlier {
		w.rows[id] = listRows(table, cells, heads)
	}
}
