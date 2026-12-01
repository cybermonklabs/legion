package pmdoc

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// ErrMoveInsideItself reports a move whose anchor lies inside the moved block.
var ErrMoveInsideItself = errors.New("move anchor lies inside the moved block")

// findBlock returns the path and range of the block carrying blockID.
func findBlock(doc *Node, blockID string) ([]int, Range, bool) {
	var found []int
	var r Range
	walk(doc, func(node *Node, path []int, pos, end int) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) || node.Attrs[BlockIDAttr] != blockID {
			return true
		}
		found = append([]int(nil), path...)
		r = Range{From: pos, To: end}
		return false
	})
	return found, r, found != nil
}

// BlockRange is the ProseMirror range covering the block carrying blockID, over the tree d
// validated. The zero ValidDocument wants a document.
func (d ValidDocument) BlockRange(blockID string) (Range, error) {
	if d.doc == nil {
		return Range{}, wantsDocument("BlockRange")
	}
	_, r, ok := findBlock(d.doc, blockID)
	if !ok {
		return Range{}, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
	}
	return r, nil
}

// BlockDescendantIDs is the target block id followed by every block id that deleting it would
// remove as a descendant, over the tree d validated. The zero ValidDocument wants a document.
func (d ValidDocument) BlockDescendantIDs(blockID string) ([]string, error) {
	if d.doc == nil {
		return nil, wantsDocument("BlockDescendantIDs")
	}
	path, _, ok := findBlock(d.doc, blockID)
	if !ok {
		return nil, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
	}
	var ids []string
	var collect func(*Node)
	collect = func(node *Node) {
		if !isInlineNodeType(node.Type) {
			if id, _ := node.Attrs[BlockIDAttr].(string); id != "" {
				ids = append(ids, id)
			}
		}
		for _, child := range node.Children {
			collect(child)
		}
	}
	collect(nodeAtPath(d.doc, path))
	return ids, nil
}

// TableDescendantIDs reports every non-inline descendant block id for each
// table. Table ids themselves are excluded because their direct references are
// counted separately. It validates doc first (ValidateDocument).
func TableDescendantIDs(doc *Node) (map[string][]string, error) {
	valid, err := ValidateDocument(doc, "TableDescendantIDs")
	if err != nil {
		return nil, err
	}
	return valid.TableDescendantIDs()
}

// TableDescendantIDs is TableDescendantIDs of d's tree without validating it again; the zero
// ValidDocument is TableDescendantIDs' error for a nil tree.
func (d ValidDocument) TableDescendantIDs() (map[string][]string, error) {
	if d.doc == nil {
		return TableDescendantIDs(nil)
	}
	doc := d.doc
	tables := make(map[string][]string)
	var descendants func(*Node, *[]string, map[string]struct{})
	descendants = func(node *Node, ids *[]string, seen map[string]struct{}) {
		if !isInlineNodeType(node.Type) {
			if id, _ := node.Attrs[BlockIDAttr].(string); id != "" {
				if _, duplicate := seen[id]; !duplicate {
					seen[id] = struct{}{}
					*ids = append(*ids, id)
				}
			}
		}
		for _, child := range node.Children {
			descendants(child, ids, seen)
		}
	}
	Walk(doc, func(node *Node) bool {
		if node.Type != "table" {
			return true
		}
		tableID, _ := node.Attrs[BlockIDAttr].(string)
		if tableID == "" {
			return true
		}
		ids := make([]string, 0)
		seen := make(map[string]struct{})
		for _, child := range node.Children {
			descendants(child, &ids, seen)
		}
		tables[tableID] = ids
		return true
	})
	return tables, nil
}

// DeleteBlock returns a copy of doc without the block carrying blockID. A list,
// list item, or blockquote the removal empties goes with it, and an emptied
// document or footnote definition keeps one empty paragraph; any other container
// the removal leaves outside its content rule rejects the delete with that rule.
// It validates doc first (ValidateDocument).
func DeleteBlock(doc *Node, blockID string) (*Node, error) {
	valid, err := ValidateDocument(doc, "DeleteBlock")
	if err != nil {
		return nil, err
	}
	return valid.DeleteBlock(blockID)
}

// DeleteBlock is DeleteBlock of d's tree without validating it again; the zero ValidDocument wants
// a document. The tree it returns is a new one, which it validates as DeleteBlock does.
func (d ValidDocument) DeleteBlock(blockID string) (*Node, error) {
	return d.deleteBlock("DeleteBlock", blockID, nil)
}

// ErrKeptBlocksDoNotFit is a delete whose kept blocks (DeleteBlockKeeping) cannot stand where the
// block it deletes stood.
var ErrKeptBlocksDoNotFit = errors.New("the blocks kept from the deleted block cannot stand where it stood")

// DeleteBlockKeeping is DeleteBlock, except that the blocks inside the deleted block that held
// does not name stay where it stood. held is the ids the delete removes: the block's and those of
// the blocks inside it but the ones an earlier write of the caller's edit put there for the delete
// to keep - list content an insert joined to the list it was anchored on, a paragraph an insert
// wrote into a typed block - which a delete of the block holding it now does not name
// (keptBlocks). A nil held keeps nothing, as DeleteBlock does. The tree it returns is a new one,
// which it validates: kept blocks that cannot stand where the block stood are
// ErrKeptBlocksDoNotFit, beside the rule they break.
func (d ValidDocument) DeleteBlockKeeping(blockID string, held map[string]struct{}) (*Node, error) {
	return d.deleteBlock("DeleteBlockKeeping", blockID, held)
}

// deleteBlock is DeleteBlockKeeping, method naming the call a missing document refuses.
func (d ValidDocument) deleteBlock(method, blockID string, held map[string]struct{}) (*Node, error) {
	if d.doc == nil {
		return nil, wantsDocument(method)
	}
	path, _, ok := findBlock(d.doc, blockID)
	if !ok {
		return nil, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
	}
	out := cloneNode(d.doc)
	kept := keptBlocks(nodeAtPath(out, path), held)
	if len(kept) == 0 {
		removeAtPath(out, path)
	} else {
		parent, index := nodeAtPath(out, path[:len(path)-1]), path[len(path)-1]
		children := slices.Concat(parent.Children[:index], kept, parent.Children[index+1:])
		// Validate keeps a block whose type the browser editor keeps in any order off its content
		// rule (keepsAnyOrder), so the kept blocks are weighed by that rule here, as an insert's
		// are: a paragraph an insert wrote into a decision's last reading, kept by a delete of that
		// reading, would stand after the decision's other reading.
		if rule, broken := IntroducedContentBreak(parent, func() []*Node { return children }); broken != "" {
			return nil, fmt.Errorf("%w: %w", ErrKeptBlocksDoNotFit, keptBreak(parent, index, kept, rule, broken))
		}
		parent.Children = children
	}
	if len(out.Children) == 0 {
		out.Children = []*Node{{Type: "paragraph"}}
	}
	if err := out.Validate(); err != nil {
		if len(kept) > 0 {
			return nil, fmt.Errorf("%w: %w", ErrKeptBlocksDoNotFit, err)
		}
		return nil, err
	}
	return out, nil
}

// keptBreak is the ErrSchema refusal of kept, the blocks a delete keeps at index among parent's
// children in place of the block it deletes there, which break parent's content rule, rule, as
// broken names (ContentBreak). Kept blocks that would stand after the blocks parent closes with,
// a decision's readings, break the rule by those blocks, which the refusal names.
func keptBreak(parent *Node, index int, kept []*Node, rule BlockContentRule, broken string) error {
	if ahead := AnchorsBeside(nil, parent, index, kept); ahead.AheadID != "" {
		noun := blockNoun(ahead.AheadType)
		return fmt.Errorf("%w: they would stand in the %s %q after its %s %q, and the %ss it closes with stand last, after its content",
			ErrSchema, blockNoun(parent.Type), blockIDOf(parent), noun, ahead.AheadID, noun)
	}
	return fmt.Errorf("%w: the %s %q, whose content rule, %s, cannot hold %s there", ErrSchema, blockNoun(parent.Type), blockIDOf(parent), rule, broken)
}

// keptBlocks is what stands in node's place when node, a block held names, is deleted: every
// block inside it that held does not name, whole and in document order. A list holding such
// blocks stays a list, and a list item whose kept blocks open with a paragraph stays an item, each
// under a new id and holding those blocks alone, so kept items stay items; a list item whose kept
// blocks are lists alone gives way to their items, as DeleteTextblock hoists a nested list; any
// other block gives way to the blocks it holds. A block carrying no id is node's own, and a nil
// held keeps nothing.
func keptBlocks(node *Node, held map[string]struct{}) []*Node {
	if held == nil {
		return nil
	}
	var kept []*Node
	for _, child := range node.Children {
		if isInlineNodeType(child.Type) {
			continue
		}
		if id, ok := storedBlockID(child); ok {
			if _, own := held[id]; !own {
				kept = append(kept, child)
				continue
			}
		}
		kept = append(kept, keptBlocks(child, held)...)
	}
	switch {
	case len(kept) == 0:
		return nil
	case isList(node), node.Type == "list_item" && kept[0].Type == "paragraph":
		shell := &Node{Type: node.Type, Attrs: cloneAttrs(node.Attrs), Children: kept}
		if shell.Attrs == nil {
			shell.Attrs = Attrs{}
		}
		shell.Attrs[BlockIDAttr] = mintBlockID()
		return []*Node{shell}
	case node.Type == "list_item" && !slices.ContainsFunc(kept, func(block *Node) bool { return !isList(block) }):
		var items []*Node
		for _, list := range kept {
			items = append(items, list.Children...)
		}
		return items
	}
	return kept
}

// TableIndexError describes a row or column index that cannot be applied to a
// table. Its dimensions preserve ragged rows rather than concealing them.
type TableIndexError struct {
	Axis    string
	Index   string
	Rows    int
	Widths  []int
	Problem string
}

func (e *TableIndexError) Error() string {
	dimensions := fmt.Sprintf("table has %d rows", e.Rows)
	if len(e.Widths) > 0 {
		columns := e.Widths[0]
		rectangular := true
		for _, width := range e.Widths[1:] {
			if width != columns {
				rectangular = false
				break
			}
		}
		if rectangular {
			columnName := "columns"
			if columns == 1 {
				columnName = "column"
			}
			dimensions += fmt.Sprintf(" and %d %s", columns, columnName)
		} else {
			dimensions += fmt.Sprintf(" with row widths %v", e.Widths)
		}
	}
	if e.Problem != "" {
		return fmt.Sprintf("%s; %s", e.Problem, dimensions)
	}
	return fmt.Sprintf("%s index %s is out of range; %s", e.Axis, e.Index, dimensions)
}

func tableIndexError(table *Node, axis, index, problem string) error {
	widths := make([]int, len(table.Children))
	for rowIndex, row := range table.Children {
		widths[rowIndex] = len(row.Children)
	}
	return &TableIndexError{
		Axis:    axis,
		Index:   index,
		Rows:    len(table.Children),
		Widths:  widths,
		Problem: problem,
	}
}

// editTable is tableAt behind the validation an exported table edit pays for itself: it validates
// doc (ValidateDocument), naming operation, and then reads the table.
func editTable(doc *Node, blockID, operation string) ([]int, *Node, error) {
	if _, err := ValidateDocument(doc, operation); err != nil {
		return nil, nil, err
	}
	return tableAt(doc, blockID)
}

// tableAt is the path and the node of the table carrying blockID, over a tree its caller has
// validated: a block the tree does not carry is ErrTargetNotFound, and one that is no table is
// ErrSchema naming the type it is.
func tableAt(doc *Node, blockID string) ([]int, *Node, error) {
	path, _, ok := findBlock(doc, blockID)
	if !ok {
		return nil, nil, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
	}
	table := nodeAtPath(doc, path)
	if table.Type != "table" {
		return nil, nil, fmt.Errorf("%w: block %q is %s, not a table", ErrSchema, blockID, table.Type)
	}
	return path, table, nil
}

// TableIndexErrorFor returns a dimension-bearing error for invalid input
// before a table row or column mutation begins.
func TableIndexErrorFor(doc *Node, blockID, axis, index, problem string) error {
	_, table, err := editTable(doc, blockID, "TableIndexErrorFor")
	if err != nil {
		return err
	}
	return tableIndexError(table, axis, index, problem)
}

// TableRowMarks returns the marks in the row a row deletion would remove. It validates doc first
// (ValidateDocument).
func TableRowMarks(doc *Node, blockID string, index int) ([]MarkRef, error) {
	valid, err := ValidateDocument(doc, "TableRowMarks")
	if err != nil {
		return nil, err
	}
	return valid.TableRowMarks(blockID, index)
}

// TableRowMarks is TableRowMarks of d's tree without validating it again; the zero ValidDocument
// wants a document.
func (d ValidDocument) TableRowMarks(blockID string, index int) ([]MarkRef, error) {
	if d.doc == nil {
		return nil, wantsDocument("TableRowMarks")
	}
	_, table, err := tableAt(d.doc, blockID)
	if err != nil {
		return nil, err
	}
	if index < 0 || index >= len(table.Children) {
		return nil, tableIndexError(table, "row", strconv.Itoa(index), "")
	}
	if len(table.Children) == 2 {
		return nil, tableIndexError(table, "row", strconv.Itoa(index), fmt.Sprintf("row index %d would remove the last remaining body row", index))
	}
	return marksInNodes(table.Children[index : index+1]), nil
}

// TableColumnMarks returns the marks in the cells a column deletion would
// remove. It validates doc first (ValidateDocument).
func TableColumnMarks(doc *Node, blockID string, index int) ([]MarkRef, error) {
	valid, err := ValidateDocument(doc, "TableColumnMarks")
	if err != nil {
		return nil, err
	}
	return valid.TableColumnMarks(blockID, index)
}

// TableColumnMarks is TableColumnMarks of d's tree without validating it again; the zero
// ValidDocument wants a document.
func (d ValidDocument) TableColumnMarks(blockID string, index int) ([]MarkRef, error) {
	if d.doc == nil {
		return nil, wantsDocument("TableColumnMarks")
	}
	_, table, err := tableAt(d.doc, blockID)
	if err != nil {
		return nil, err
	}
	if index < 0 {
		return nil, tableIndexError(table, "column", strconv.Itoa(index), "")
	}
	cells := make([]*Node, 0, len(table.Children))
	for rowIndex, row := range table.Children {
		if index >= len(row.Children) {
			return nil, tableIndexError(table, "column", strconv.Itoa(index), fmt.Sprintf("column index %d is out of range for row %d", index, rowIndex))
		}
		if len(row.Children) == 1 {
			return nil, tableIndexError(table, "column", strconv.Itoa(index), fmt.Sprintf("column index %d would remove the last remaining column from row %d", index, rowIndex))
		}
		cells = append(cells, row.Children[index])
	}
	return marksInNodes(cells), nil
}

func marksInNodes(nodes []*Node) []MarkRef {
	seen := make(map[MarkRef]struct{})
	var marks []MarkRef
	var visit func(*Node)
	visit = func(node *Node) {
		if node.Type == "text" {
			for _, mark := range node.Marks {
				if !strings.HasPrefix(mark.Type, "proof") && mark.Type != "dispatchAsk" {
					continue
				}
				id, _ := mark.Attrs["id"].(string)
				if id == "" {
					continue
				}
				ref := MarkRef{Type: mark.Type, ID: id}
				if _, duplicate := seen[ref]; !duplicate {
					seen[ref] = struct{}{}
					marks = append(marks, ref)
				}
			}
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	for _, node := range nodes {
		visit(node)
	}
	return marks
}

// PadTables is doc with each table in its document-level blocks first to last given a full width
// of cells in every row, as the browser editor's table plugin pads a table after any change
// (prosemirror-tables' fixTables): a Splice, like ProseMirror's own replace, can leave a row short,
// which would be written narrower than the table and read back so. The rows that need cells get
// empty ones of their row's kind, a header row header cells; the last such row takes them at its
// start when it is the table's first row, or follows the first such row, and every other row takes
// them at its end, as fixTables places them. A new cell takes its column's alignment from the
// widest row, none where that row's cell has none (a cell read from the live document carries no
// null attribute), where fixTables gives it left: the renderer writes one alignment per column, so
// the column reads back as it was.
// The cells it adds spend budget, the caller write's, which refuses (ErrTablePadding) before they
// are allocated once they pass its limit.
func PadTables(doc *Node, first, last int, budget *WriteBudget) (*Node, error) {
	out := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: append([]*Node(nil), doc.Children...)}
	for index := first; index <= last && index < len(out.Children); index++ {
		block := cloneNode(out.Children[index])
		var paddingErr error
		Walk(block, func(node *Node) bool {
			if node.Type != "table" {
				return true
			}
			if err := padTable(node, budget); err != nil {
				paddingErr = err
			}
			return false
		})
		if paddingErr != nil {
			return nil, paddingErr
		}
		out.Children[index] = block
	}
	return out, nil
}

func padTable(table *Node, budget *WriteBudget) error {
	widths := make([]int, len(table.Children))
	width := 0
	var widest *Node
	for index, row := range table.Children {
		widths[index] = len(row.Children)
		if widest == nil || widths[index] > width {
			widest = row
		}
		width = max(width, widths[index])
	}
	padding := tablePadding{}
	for _, rowWidth := range widths {
		padding.written += rowWidth
		padding.implied += width
	}
	if err := budget.add(padding); err != nil {
		return err
	}
	firstShort, lastShort := -1, -1
	for index := range table.Children {
		if widths[index] < width {
			if firstShort < 0 {
				firstShort = index
			}
			lastShort = index
		}
	}
	for index, row := range table.Children {
		if widths[index] == width {
			continue
		}
		kind := "table_cell"
		if row.Type == "table_header_row" {
			kind = "table_header"
		}
		atStart := (index == 0 || firstShort == index-1) && lastShort == index
		column := len(row.Children)
		if atStart {
			column = 0
		}
		cells := make([]*Node, 0, width-widths[index])
		for range width - widths[index] {
			alignment := widest.Children[column].Attrs["alignment"]
			cells = append(cells, &Node{
				Type:     kind,
				Attrs:    Attrs{"alignment": alignment, "colspan": 1, "colwidth": nil, "rowspan": 1},
				Children: []*Node{{Type: "paragraph"}},
			})
			column++
		}
		if atStart {
			row.Children = append(cells, row.Children...)
		} else {
			row.Children = append(row.Children, cells...)
		}
	}
	return nil
}

// DeleteTableRow returns a copy of doc with the zero-based row removed from
// the table carrying blockID. Row zero is the header; deleting it promotes the
// first body row to the header so the table remains valid. A table's last body
// row is refused so the table block survives.
// It validates doc first (ValidateDocument).
func DeleteTableRow(doc *Node, blockID string, index int) (*Node, error) {
	valid, err := ValidateDocument(doc, "DeleteTableRow")
	if err != nil {
		return nil, err
	}
	return valid.DeleteTableRow(blockID, index)
}

// DeleteTableRow is DeleteTableRow of d's tree without validating it again; the zero
// ValidDocument wants a document. The tree it returns is a new one, which it validates as
// DeleteTableRow does.
func (d ValidDocument) DeleteTableRow(blockID string, index int) (*Node, error) {
	if d.doc == nil {
		return nil, wantsDocument("DeleteTableRow")
	}
	path, table, err := tableAt(d.doc, blockID)
	if err != nil {
		return nil, err
	}
	if index < 0 || index >= len(table.Children) {
		return nil, tableIndexError(table, "row", strconv.Itoa(index), "")
	}
	if len(table.Children) == 2 {
		return nil, tableIndexError(table, "row", strconv.Itoa(index), fmt.Sprintf("row index %d would remove the last remaining body row", index))
	}

	out := cloneNode(d.doc)
	outTable := nodeAtPath(out, path)
	children := make([]*Node, 0, len(outTable.Children)-1)
	if index == 0 {
		header := outTable.Children[1]
		header.Type = "table_header_row"
		for _, cell := range header.Children {
			cell.Type = "table_header"
		}
		children = append(children, header)
		children = append(children, outTable.Children[2:]...)
	} else {
		children = append(children, outTable.Children[:index]...)
		children = append(children, outTable.Children[index+1:]...)
	}
	outTable.Children = children
	if err := out.Validate(); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteTableColumn returns a copy of doc without the zero-based column from
// the table carrying blockID. The column must exist in every row; this keeps a
// ragged table intact rather than silently deleting cells from only some rows.
// Removing a row's only cell is refused so the table block survives.
// It validates doc first (ValidateDocument).
func DeleteTableColumn(doc *Node, blockID string, index int) (*Node, error) {
	valid, err := ValidateDocument(doc, "DeleteTableColumn")
	if err != nil {
		return nil, err
	}
	return valid.DeleteTableColumn(blockID, index)
}

// DeleteTableColumn is DeleteTableColumn of d's tree without validating it again; the zero
// ValidDocument wants a document. The tree it returns is a new one, which it validates as
// DeleteTableColumn does.
func (d ValidDocument) DeleteTableColumn(blockID string, index int) (*Node, error) {
	if d.doc == nil {
		return nil, wantsDocument("DeleteTableColumn")
	}
	path, table, err := tableAt(d.doc, blockID)
	if err != nil {
		return nil, err
	}
	if index < 0 {
		return nil, tableIndexError(table, "column", strconv.Itoa(index), "")
	}
	for rowIndex, row := range table.Children {
		if index >= len(row.Children) {
			return nil, tableIndexError(table, "column", strconv.Itoa(index), fmt.Sprintf("column index %d is out of range for row %d", index, rowIndex))
		}
		if len(row.Children) == 1 {
			return nil, tableIndexError(table, "column", strconv.Itoa(index), fmt.Sprintf("column index %d would remove the last remaining column from row %d", index, rowIndex))
		}
	}

	out := cloneNode(d.doc)
	outTable := nodeAtPath(out, path)
	for _, row := range outTable.Children {
		row.Children = append(row.Children[:index:index], row.Children[index+1:]...)
	}
	if err := out.Validate(); err != nil {
		return nil, err
	}
	return out, nil
}

// removeAtPath removes the node at path and every list, list item, or blockquote that removal
// empties (removalRoot). Other containers keep their emptied shape for Validate to report.
func removeAtPath(root *Node, path []int) {
	if len(path) == 0 {
		return
	}
	path = removalRoot(root, path)
	parent := nodeAtPath(root, path[:len(path)-1])
	index := path[len(path)-1]
	parent.Children = append(parent.Children[:index:index], parent.Children[index+1:]...)
	// Both parsers read `[^1]: ` as a definition holding one empty paragraph, so an emptied
	// definition keeps one, and its reference stays a footnote reference.
	if len(parent.Children) == 0 && parent.Type == "footnote_definition" {
		parent.Children = []*Node{{Type: "paragraph"}}
	}
}

// removalRoot is the path of the outermost node a removal of the node at path takes
// (removeAtPath): that node, or the list, list item or blockquote that holds nothing else, up
// through every such container that holds nothing but the one inside it (wrapsBlocks).
func removalRoot(root *Node, path []int) []int {
	for len(path) > 1 {
		parent := nodeAtPath(root, path[:len(path)-1])
		if len(parent.Children) > 1 || !wrapsBlocks(parent.Type) {
			return path
		}
		path = path[:len(path)-1]
	}
	return path
}

// wrapsBlocks reports a node type that holds blocks and nothing of its own but its attributes: a
// list, a list item or a quote. A removal that empties one takes it too (removalRoot), and a guard
// that covers every block one holds covers it too (uncoveredIn).
func wrapsBlocks(nodeType string) bool {
	switch nodeType {
	case "bullet_list", "ordered_list", "list_item", "blockquote":
		return true
	}
	return false
}

// ErrListItemContent reports a whole-text delete of a list item that holds
// content besides its text and one nested list.
var ErrListItemContent = errors.New("list item has content besides its text")

// DeleteTextblock applies a delete of r when r covers a textblock's entire
// text: the textblock goes, and with it the list, list item, or blockquote it
// empties. A list item whose text goes and whose only other content is one
// nested list hoists that list's items into its place, the way an outliner
// does; an item with any other content is ErrListItemContent, naming the
// block delete that removes the item with its content. It reports
// removed=false when r covers part of a textblock's text or the textblock is a
// table cell's, whose content rule keeps the cell.
// It reads the tree d validated; the zero ValidDocument wants a document. The tree it returns is a
// new one, which it validates.
func (d ValidDocument) DeleteTextblock(r Range) (*Node, bool, error) {
	if d.doc == nil {
		return nil, false, wantsDocument("DeleteTextblock")
	}
	doc := d.doc
	removePath, hoistNested, found, err := textblockRemoval(doc, r)
	if err != nil || !found {
		return nil, false, err
	}
	out := cloneNode(doc)
	if hoistNested {
		list := nodeAtPath(out, removePath[:len(removePath)-1])
		index := removePath[len(removePath)-1]
		hoisted := list.Children[index].Children[1].Children
		children := make([]*Node, 0, len(list.Children)+len(hoisted)-1)
		children = append(children, list.Children[:index]...)
		children = append(children, hoisted...)
		children = append(children, list.Children[index+1:]...)
		list.Children = children
	} else {
		removeAtPath(out, removePath)
	}
	if len(out.Children) == 0 {
		out.Children = []*Node{{Type: "paragraph"}}
	}
	if err := out.Validate(); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// textblockRemoval is what DeleteTextblock(r) removes from doc: the path of the textblock whose
// whole text r covers, or of the list item that goes with that text (listItemRemoval), and
// whether that item's one nested list is hoisted into its place. found is false where r covers
// part of a textblock's text, or a table cell's text, which the cell's content rule keeps.
func textblockRemoval(doc *Node, r Range) (removePath []int, hoistNested, found bool, err error) {
	var textblockPath []int
	walk(doc, func(node *Node, path []int, pos, end int) bool {
		if !isTextblock(node.Type) || r.From != pos+1 || r.To != end-1 {
			return true
		}
		textblockPath = append([]int(nil), path...)
		return false
	})
	if textblockPath == nil {
		return nil, false, false, nil
	}
	if len(textblockPath) > 1 {
		parent := nodeAtPath(doc, textblockPath[:len(textblockPath)-1])
		switch parent.Type {
		case "table_cell", "table_header":
			return nil, false, false, nil
		case "list_item":
			removePath, hoistNested, err = listItemRemoval(parent, textblockPath)
			return removePath, hoistNested, err == nil, err
		}
	}
	return textblockPath, false, true, nil
}

// listItemRemoval decides what deleting the textblock at textblockPath, a child of the list
// item parent, removes: a later paragraph of the item goes alone; the item's text goes with
// the item when nothing else is left, hoisting a sole nested list's items into its place;
// any other remaining content is ErrListItemContent.
func listItemRemoval(parent *Node, textblockPath []int) (removePath []int, hoistNested bool, err error) {
	parentPath := textblockPath[:len(textblockPath)-1]
	rest := parent.Children[1:]
	switch {
	case textblockPath[len(textblockPath)-1] != 0:
		return textblockPath, false, nil
	case len(rest) == 0:
		return parentPath, false, nil
	case len(rest) == 1 && (rest[0].Type == "bullet_list" || rest[0].Type == "ordered_list"):
		return parentPath, true, nil
	default:
		id, _ := parent.Attrs[BlockIDAttr].(string)
		return nil, false, fmt.Errorf(`%w: %w; delete {block:%q} removes the item with its content`, ErrSchema, ErrListItemContent, id)
	}
}

// MoveBlock returns a copy of doc with the block carrying blockID relocated where an insert
// anchored on target lands (BlockBoundary): before or after the block containing target, among the
// children of that block's own parent - the innermost typed block, list item or blockquote holding
// it, or the document where none does - so a block moved beside a requirement's paragraph lands in
// that requirement, beside the paragraph. An empty target at the document start or end selects
// that edge. A list item is relocated inside the innermost list holding target instead
// (moveListItem), the list an insert of list content anchored there joins (ListBoundary) unless a
// typed block or a quote between that list and target holds the content. A target inside the moved
// block is ErrMoveInsideItself; a moved block the parent's content rule cannot hold where it lands
// is a *MoveDoesNotFitError; a block that stands among no parent's blocks, such as a list item no
// list takes, is ErrSchema. It validates doc first (ValidateDocument).
func MoveBlock(doc *Node, blockID string, target Range, after bool) (*Node, error) {
	valid, err := ValidateDocument(doc, "MoveBlock")
	if err != nil {
		return nil, err
	}
	return valid.MoveBlock(blockID, target, after)
}

// MoveBlock is MoveBlock of d's tree without validating it again; the zero ValidDocument wants a
// document. The tree it returns is a new one, which it validates as MoveBlock does.
func (d ValidDocument) MoveBlock(blockID string, target Range, after bool) (*Node, error) {
	if d.doc == nil {
		return nil, wantsDocument("MoveBlock")
	}
	doc := d.doc
	path, moved, ok := findBlock(doc, blockID)
	if !ok {
		return nil, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
	}
	if target.From < target.To && target.From >= moved.From && target.To <= moved.To {
		return nil, fmt.Errorf("%w: block %q", ErrMoveInsideItself, blockID)
	}
	if out, relocated, err := moveListItem(doc, path, blockID, target, after); err != nil || relocated {
		return out, err
	}
	if node := nodeAtPath(doc, path); !isBlockNodeType(node.Type) {
		// A block its parent admits after that parent's content, a decision's reading, stands only
		// there, so it moves with that parent alone.
		if parent := nodeAtPath(doc, path[:len(path)-1]); AdmitsAfterContent(parent.Type, node.Type) {
			noun := blockNoun(parent.Type)
			return nil, fmt.Errorf("%w: %s %q moves only with the %s %q it closes; move that %s", ErrSchema, node.Type, blockID, noun, blockIDOf(parent), noun)
		}
		return nil, fmt.Errorf("%w: %s %q cannot stand beside the anchor's block; move its enclosing block", ErrSchema, node.Type, blockID)
	}
	boundary, holderPath, err := d.boundary("MoveBlock", target, after, false)
	if err != nil {
		return nil, err
	}
	out := cloneNode(doc)
	holder := nodeAtPath(out, holderPath)
	// The anchor is the child of holder whose range holds target, which the boundary stands before
	// or after. It is found again by identity once the block is out, since that removal can shift
	// it: the block may have stood before it in holder, or in a list or quote the removal empties.
	anchorIndex := boundary.Index
	if after {
		anchorIndex--
	}
	anchor := holder.Children[anchorIndex]
	block := nodeAtPath(out, path)
	if anchor == block {
		return out, nil
	}
	var top *Node
	if len(holderPath) > 0 {
		top = out.Children[holderPath[0]]
	}
	// left is the document-level block the block leaves where a list item holds it there: once the
	// block is out, that item, or the list that gives the item up, can be written tight.
	var left *Node
	node := out
	for _, index := range path[:len(path)-1] {
		if node = node.Children[index]; node.Type == "list_item" {
			left = out.Children[path[0]]
			break
		}
	}
	removeAtPath(out, path)
	// Taking the block out takes every list, item or quote it empties (removeAtPath), which can be
	// the anchor, and the holder of the anchor with it: a nested quote's only paragraph, moved
	// beside that quote, empties both quotes. Either way the anchor no longer stands in the
	// document, so there is nothing to land beside. holder is out itself at the document's level.
	index := childIndex(holder, anchor)
	if index == len(holder.Children) || !holdsNode(out, holder) {
		return nil, fmt.Errorf("%w: the anchor block was emptied by moving block %q out of it", ErrSchema, blockID)
	}
	if after {
		index++
	}
	children := slices.Concat(holder.Children[:index], []*Node{block}, holder.Children[index:])
	if rule, broken := IntroducedContentBreak(boundary.Holder, func() []*Node { return children }); broken != "" {
		id, _ := holder.Attrs[BlockIDAttr].(string)
		return nil, &MoveDoesNotFitError{
			HolderType: holder.Type, HolderID: id, Rule: rule, Broken: broken,
			FitAnchors: AnchorsBeside(boundary.Parent, holder, index, []*Node{block}),
		}
	}
	holder.Children = children
	if err := out.Validate(); err != nil {
		return nil, err
	}
	// A list item that takes a block beside its text is written with a blank line between the two,
	// which reads back as a spread item in a spread list, and one that gives such a block up, or a
	// list that gives an item up, can be written tight. So the document-level block holding the item
	// the block landed in, and the one it left, take the spread their markdown reads back with, as
	// an insert's does there.
	var landed *Node
	if holder.Type == "list_item" {
		landed = top
	}
	return agreeAtTops(doc, out, landed, left), nil
}

// agreeAtTops is out, a move's write of doc, with each of tops, the document-level blocks of out
// the move changed, taking the spread its markdown reads back with (AgreeWithReadBack): a list
// that gives up or takes an item, or an item that gives up or takes a block beside its text, can
// be written tight where it was spread, or spread where it was tight. A nil top, and one out no
// longer holds, are passed over. The blocks between two tops are the ones doc holds, and
// AgreeWithReadBack leaves their spread as doc holds it.
func agreeAtTops(doc, out *Node, tops ...*Node) *Node {
	first, last := len(out.Children), -1
	for _, top := range tops {
		if top == nil {
			continue
		}
		if at := childIndex(out, top); at < len(out.Children) {
			first, last = min(first, at), max(last, at)
		}
	}
	if first > last {
		return out
	}
	return AgreeWithReadBack(doc, out, first, last, false)
}

// MoveDoesNotFitError is a move whose block the parent it lands in cannot hold where it lands: Rule
// is that parent's content rule and Broken what of its children breaks it (IntroducedContentBreak),
// HolderType and HolderID are the parent's type and id, and FitAnchors the other blocks a refusal
// names an anchor on (AnchorsBeside). It is ErrSchema.
type MoveDoesNotFitError struct {
	HolderType, HolderID string
	Rule                 BlockContentRule
	Broken               string
	FitAnchors
}

func (e *MoveDoesNotFitError) Error() string {
	return fmt.Sprintf("%v: the moved block lands inside the %s %q, whose content rule, %s, cannot hold %s there", ErrSchema, blockNoun(e.HolderType), e.HolderID, e.Rule, e.Broken)
}

func (e *MoveDoesNotFitError) Unwrap() error { return ErrSchema }

// moveListItem relocates a list item to the boundary inside the innermost list holding target
// (listAnchor): the item becomes a sibling of the item holding target, or, where target is a
// list's own block, that list's first or last item. Where no typed block or quote lies between
// that list and target, that is the boundary an insert of list content takes there
// (ListBoundary); where one does, such an insert stays in that block, and the moved item still
// joins the list, since a list item stands in a list alone. It reports relocated=false for a
// block that is no list item, for a target in no list, and for an empty target, which names a
// document edge rather than a block: each of those lands where an insert anchored there lands
// (MoveBlock).
//
// The block a caller names is the one a listing shows it (documentBlocks), and a list's items are
// listed by the paragraph each holds rather than by the item itself, so a move of an item is
// written against that paragraph's id. Such a paragraph is read as its item, but only where it is
// the item's whole content: an item that also holds a nested list would otherwise carry that list
// along, which is not what a caller naming one paragraph asked for, so that move takes the
// paragraph alone.
func moveListItem(doc *Node, path []int, blockID string, target Range, after bool) (*Node, bool, error) {
	if target.From == target.To {
		return nil, false, nil
	}
	if item, ok := listItemOfOnlyChild(doc, path); ok {
		path = item
	}
	if nodeAtPath(doc, path).Type != "list_item" {
		return nil, false, nil
	}
	found, ok := listAnchor(doc, target)
	if !ok {
		return nil, false, nil
	}
	out := cloneNode(doc)
	item := nodeAtPath(out, path)
	anchor := nodeAtPath(out, found.path)
	list := anchor
	if anchor.Type == "list_item" {
		list = nodeAtPath(out, found.path[:len(found.path)-1])
	}
	// left and landed are the document-level blocks holding the list the item leaves and the one
	// it joins, whose spread the move can change.
	left, landed := out.Children[path[0]], out.Children[found.path[0]]
	removeAtPath(out, path)
	// Taking the item out takes with it every list, item or blockquote it empties (removeAtPath),
	// which can be the list the move anchored on: moving a list's only item to that list's own
	// block leaves no list to put it in.
	if !holdsNode(out, list) {
		return nil, true, fmt.Errorf("%w: the anchor list was emptied by moving block %q out of it", ErrSchema, blockID)
	}
	index := len(list.Children)
	switch {
	case anchor.Type == "list_item":
		index = childIndex(list, anchor)
		if after {
			index++
		}
	case !after:
		index = 0
	}
	children := make([]*Node, 0, len(list.Children)+1)
	children = append(children, list.Children[:index]...)
	children = append(children, item)
	children = append(children, list.Children[index:]...)
	list.Children = children
	if err := out.Validate(); err != nil {
		return nil, true, err
	}
	return agreeAtTops(doc, out, landed, left), true, nil
}

// listItemOfOnlyChild is the path of the list item a block is the whole content of, and false for
// every other block: one at document level, one of an item that holds more than it, and one whose
// parent is no list item at all.
func listItemOfOnlyChild(doc *Node, path []int) ([]int, bool) {
	if len(path) == 0 {
		return nil, false
	}
	parent := nodeAtPath(doc, path[:len(path)-1])
	if parent == nil || parent.Type != "list_item" || len(parent.Children) != 1 {
		return nil, false
	}
	return path[:len(path)-1], true
}

// holdsNode reports whether tree still holds node itself, by identity.
func holdsNode(tree, node *Node) bool {
	found := false
	Walk(tree, func(candidate *Node) bool {
		found = found || candidate == node
		return !found
	})
	return found
}

// childIndex is the index of child among parent's children, by identity, or len(Children) for a
// node parent no longer holds.
func childIndex(parent, child *Node) int {
	for index, candidate := range parent.Children {
		if candidate == child {
			return index
		}
	}
	return len(parent.Children)
}
