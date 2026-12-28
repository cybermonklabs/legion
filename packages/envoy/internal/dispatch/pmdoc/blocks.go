package pmdoc

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

var ErrMoveInsideItself = errors.New("move anchor lies inside the moved block")

func findBlock(doc *Node, blockID string) ([]int, Range, bool) {
	var found []int
	var r Range
	walk(doc, func(node *Node, path []int, pos, end int) bool {
		if id, held := node.Attrs.BlockID.Get(); node.Type == "doc" || isInlineNodeType(node.Type) || !held || id != blockID {
			return true
		}
		found = append([]int(nil), path...)
		r = Range{From: pos, To: end}
		return false
	})
	return found, r, found != nil
}

func (d ValidDocument) BlockRange(blockID string) (Range, error) {
	if d.doc == nil {
		return Range{}, wantsDocument("BlockRange")
	}
	_, r, ok := findBlock(d.doc, blockID)
	if !ok {
		return Range{}, missingBlock(d.doc, blockID)
	}
	return r, nil
}

func (d ValidDocument) BlockDescendantIDs(blockID string) ([]string, error) {
	if d.doc == nil {
		return nil, wantsDocument("BlockDescendantIDs")
	}
	path, _, ok := findBlock(d.doc, blockID)
	if !ok {
		return nil, missingBlock(d.doc, blockID)
	}
	var ids []string
	var collect func(*Node)
	collect = func(node *Node) {
		if !isInlineNodeType(node.Type) {
			if id := node.ID(); id != "" {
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

func TableDescendantIDs(doc *Node) (map[string][]string, error) {
	valid, err := ValidateDocument(doc, "TableDescendantIDs")
	if err != nil {
		return nil, err
	}
	return valid.TableDescendantIDs()
}

func (d ValidDocument) TableDescendantIDs() (map[string][]string, error) {
	if d.doc == nil {
		return TableDescendantIDs(nil)
	}
	if err := wholeDocumentStandIn(d.doc, "TableDescendantIDs"); err != nil {
		return nil, err
	}
	doc := d.doc
	tables := make(map[string][]string)
	var descendants func(*Node, *[]string, map[string]struct{})
	descendants = func(node *Node, ids *[]string, seen map[string]struct{}) {
		if !isInlineNodeType(node.Type) {
			if id := node.ID(); id != "" {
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
		tableID := node.ID()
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

func DeleteBlock(doc *Node, blockID string) (*Node, error) {
	valid, err := ValidateDocument(doc, "DeleteBlock")
	if err != nil {
		return nil, err
	}
	return valid.DeleteBlock(blockID)
}

func (d ValidDocument) DeleteBlock(blockID string) (*Node, error) {
	return d.deleteBlock("DeleteBlock", blockID, nil)
}

var ErrKeptBlocksDoNotFit = errors.New("the blocks kept from the deleted block cannot stand where it stood")

type KeptBlocksDoNotFitError struct {
	StandsInside bool
	err          error
}

func (e *KeptBlocksDoNotFitError) Error() string {
	return fmt.Sprintf("%v: %v", ErrKeptBlocksDoNotFit, e.err)
}

func (e *KeptBlocksDoNotFitError) Unwrap() []error { return []error{ErrKeptBlocksDoNotFit, e.err} }

func (d ValidDocument) DeleteBlockKeeping(blockID string, held map[string]struct{}) (*Node, error) {
	return d.deleteBlock("DeleteBlockKeeping", blockID, held)
}

func (d ValidDocument) deleteBlock(method, blockID string, held map[string]struct{}) (*Node, error) {
	if d.doc == nil {
		return nil, wantsDocument(method)
	}
	path, _, ok := findBlock(d.doc, blockID)
	if !ok {
		return nil, missingBlock(d.doc, blockID)
	}
	out, _ := pathCopy(d.doc, path[:len(path)-1])
	m := d.SchemaContext().manifest
	kept, standsInside := m.keptBlocks(nodeAtPath(out, path), held)
	if len(kept) == 0 {
		removeAtPath(out, path)
	} else {
		parent, index := nodeAtPath(out, path[:len(path)-1]), path[len(path)-1]
		children := slices.Concat(parent.Children[:index], kept, parent.Children[index+1:])
		if rule, broken := m.introducedContentBreak(parent, func() []*Node { return children }); broken != "" {
			return nil, &KeptBlocksDoNotFitError{StandsInside: standsInside, err: m.keptBreak(parent, index, kept, rule, broken)}
		}
		parent.Children = children
	}
	if len(out.Children) == 0 {
		out.Children = []*Node{{Type: "paragraph"}}
	}
	if err := m.validateRemoval(d.doc, out, path, len(kept)); err != nil {
		if len(kept) > 0 {
			return nil, &KeptBlocksDoNotFitError{StandsInside: standsInside, err: err}
		}
		return nil, err
	}
	return out, nil
}

func (m *compiledManifest) keptBreak(parent *Node, index int, kept []*Node, rule BlockContentRule, broken string) error {
	misfit := m.breakOf(parent, rule, broken, parent.Children[:index], kept, parent.Children[index+1:])
	return fmt.Errorf("%w: they would stand in the %s %q, %s", ErrSchema, BlockNoun(misfit.HolderType), misfit.HolderID, misfit.Clause())
}

func (m *compiledManifest) keptBlocks(node *Node, held map[string]struct{}) (kept []*Node, standsInside bool) {
	if held == nil {
		return nil, false
	}
	for _, child := range node.Children {
		if isInlineNodeType(child.Type) {
			continue
		}
		if id, ok := storedBlockID(child); ok {
			if _, own := held[id]; !own {
				kept = append(kept, child)
				standsInside = standsInside || m.admitted[node.Type][child.Type]
				continue
			}
		}
		inner, inside := m.keptBlocks(child, held)
		kept = append(kept, inner...)
		standsInside = standsInside || inside
	}
	switch {
	case len(kept) == 0:
		return nil, standsInside
	case isList(node), node.Type == "list_item" && kept[0].Type == "paragraph":
		shell := &Node{Type: node.Type, Attrs: cloneAttrs(node.Attrs), Children: kept}
		shell.SetID(mintBlockID())
		return []*Node{shell}, standsInside
	case node.Type == "list_item" && !slices.ContainsFunc(kept, func(block *Node) bool { return !isList(block) }):
		var items []*Node
		for _, list := range kept {
			items = append(items, list.Children...)
		}
		return items, standsInside
	}
	return kept, standsInside
}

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

func (c SchemaContext) editTable(doc *Node, blockID, operation string) ([]int, *Node, error) {
	if _, err := c.ValidateDocument(doc, operation); err != nil {
		return nil, nil, err
	}
	return tableAt(doc, blockID)
}

func tableAt(doc *Node, blockID string) ([]int, *Node, error) {
	path, _, ok := findBlock(doc, blockID)
	if !ok {
		return nil, nil, missingBlock(doc, blockID)
	}
	table := nodeAtPath(doc, path)
	if table.Type != "table" {
		return nil, nil, fmt.Errorf("%w: block %q is %s, not a table", ErrSchema, blockID, table.Type)
	}
	return path, table, nil
}

// TableIndexErrorFor describes problem with the index of the table blockID under this context.
func (c SchemaContext) TableIndexErrorFor(doc *SparseDocument, blockID, axis, index, problem string) error {
	_, table, err := c.editTable(doc.node(), blockID, "TableIndexErrorFor")
	if err != nil {
		return err
	}
	return tableIndexError(table, axis, index, problem)
}

func TableRowMarks(doc *Node, blockID string, index int) ([]MarkRef, error) {
	valid, err := ValidateDocument(doc, "TableRowMarks")
	if err != nil {
		return nil, err
	}
	return valid.TableRowMarks(blockID, index)
}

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

func TableColumnMarks(doc *Node, blockID string, index int) ([]MarkRef, error) {
	valid, err := ValidateDocument(doc, "TableColumnMarks")
	if err != nil {
		return nil, err
	}
	return valid.TableColumnMarks(blockID, index)
}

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
				id := mark.Attrs.ID().Value()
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

func PadTables(doc *Node, first, last int, cut CutRows, budget *WriteBudget) (*Node, error) {
	out := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: append([]*Node(nil), doc.Children...)}
	for index := first; index <= last && index < len(out.Children); index++ {
		if out.Children[index].unfilled() {
			continue
		}
		block := cloneNode(doc.Children[index])
		if err := padTables(doc.Children[index], block, cut, budget); err != nil {
			return nil, err
		}
		out.Children[index] = block
	}
	return out, nil
}

func padTables(node, out *Node, cut CutRows, budget *WriteBudget) error {
	if node.Type == "table" {
		return padTable(node, out, cut, budget)
	}
	for index, child := range node.Children {
		if err := padTables(child, out.Children[index], cut, budget); err != nil {
			return err
		}
	}
	return nil
}

func padTable(table, out *Node, cut CutRows, budget *WriteBudget) error {
	widths := make([]int, len(out.Children))
	width := 0
	var widest *Node
	for index, row := range out.Children {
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
	firstCut, lastCut := -1, -1
	for index, row := range table.Children {
		if widths[index] < width && cut.holds(row) {
			if firstCut < 0 {
				firstCut = index
			}
			lastCut = index
		}
	}
	for index, row := range out.Children {
		if widths[index] == width {
			continue
		}
		kind := "table_cell"
		if row.Type == "table_header_row" {
			kind = "table_header"
		}
		atStart := (index == 0 || firstCut == index-1) && lastCut == index
		column := len(row.Children)
		if atStart {
			column = 0
		}
		cells := make([]*Node, 0, width-widths[index])
		for range width - widths[index] {
			cells = append(cells, emptyTableCell(kind, widest.Children[column]))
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

func DeleteTableRow(doc *Node, blockID string, index int) (*Node, error) {
	valid, err := ValidateDocument(doc, "DeleteTableRow")
	if err != nil {
		return nil, err
	}
	return valid.DeleteTableRow(blockID, index)
}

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

	out, outTable := pathCopy(d.doc, path)
	children := make([]*Node, 0, len(outTable.Children)-1)
	if index == 0 {
		header := shallowCopy(outTable.Children[1])
		header.Type = "table_header_row"
		for at, cell := range header.Children {
			head := shallowCopy(cell)
			head.Type = "table_header"
			header.Children[at] = head
		}
		children = append(children, header)
		children = append(children, outTable.Children[2:]...)
	} else {
		children = append(children, outTable.Children[:index]...)
		children = append(children, outTable.Children[index+1:]...)
	}
	outTable.Children = children
	if err := d.SchemaContext().manifest.validateChanged(out, path[0]); err != nil {
		return nil, err
	}
	return out, nil
}

func DeleteTableColumn(doc *Node, blockID string, index int) (*Node, error) {
	valid, err := ValidateDocument(doc, "DeleteTableColumn")
	if err != nil {
		return nil, err
	}
	return valid.DeleteTableColumn(blockID, index)
}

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

	out, outTable := pathCopy(d.doc, path)
	for at, row := range outTable.Children {
		cut := shallowCopy(row)
		cut.Children = append(cut.Children[:index:index], cut.Children[index+1:]...)
		outTable.Children[at] = cut
	}
	if err := d.SchemaContext().manifest.validateChanged(out, path[0]); err != nil {
		return nil, err
	}
	return out, nil
}

func removeAtPath(root *Node, path []int) {
	if len(path) == 0 {
		return
	}
	path = removalRoot(root, path)
	parent := nodeAtPath(root, path[:len(path)-1])
	index := path[len(path)-1]
	parent.Children = append(parent.Children[:index:index], parent.Children[index+1:]...)
	if len(parent.Children) == 0 && parent.Type == "footnote_definition" {
		parent.Children = []*Node{{Type: "paragraph"}}
	}
}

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

func wrapsBlocks(nodeType string) bool {
	switch nodeType {
	case "bullet_list", "ordered_list", "list_item", "blockquote":
		return true
	}
	return false
}

var ErrListItemContent = errors.New("list item has content besides its text")

func (d ValidDocument) DeleteTextblock(r Range) (*Node, bool, error) {
	if d.doc == nil {
		return nil, false, wantsDocument("DeleteTextblock")
	}
	doc := d.doc
	if err := standInWithin(doc, r); err != nil {
		return nil, false, err
	}
	removePath, hoistNested, found, err := textblockRemoval(doc, r)
	if err != nil || !found {
		return nil, false, err
	}
	out, _ := pathCopy(doc, removePath[:len(removePath)-1])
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
	if err := d.SchemaContext().manifest.validateRemoval(doc, out, removePath, 0); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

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
		id := parent.ID()
		return nil, false, fmt.Errorf(`%w: %w; delete {block:%q} removes the item with its content`, ErrSchema, ErrListItemContent, id)
	}
}

func MoveBlock(doc *Node, blockID string, target Range, after bool) (*Node, error) {
	valid, err := ValidateDocument(doc, "MoveBlock")
	if err != nil {
		return nil, err
	}
	return valid.MoveBlock(blockID, target, after)
}

func (d ValidDocument) MoveBlock(blockID string, target Range, after bool) (*Node, error) {
	out, tops, err := d.moveBlock(blockID, target, after)
	if err != nil {
		return nil, err
	}
	return d.SchemaContext().manifest.agreeAtTops(d.doc, out, nil, tops[:]...), nil
}

// moveBlock is MoveBlock without the agreement of the lists it touches with how they read back:
// the document the move leaves, and the top-level blocks of it whose lists the move changed (the
// one it landed in and the one it left, either of them nil where the move touched no list there).
func (d ValidDocument) moveBlock(blockID string, target Range, after bool) (*Node, [2]*Node, error) {
	var none [2]*Node
	if d.doc == nil {
		return nil, none, wantsDocument("MoveBlock")
	}
	doc := d.doc
	m := d.SchemaContext().manifest
	if err := standInWithin(doc, target); err != nil {
		return nil, none, err
	}
	path, moved, ok := findBlock(doc, blockID)
	if !ok {
		return nil, none, missingBlock(doc, blockID)
	}
	if target.From < target.To && target.From >= moved.From && target.To <= moved.To {
		return nil, none, fmt.Errorf("%w: block %q", ErrMoveInsideItself, blockID)
	}
	if out, tops, relocated, err := m.moveListItem(doc, path, blockID, target, after); err != nil {
		return nil, none, err
	} else if relocated {
		return out, tops, nil
	}
	if node := nodeAtPath(doc, path); !m.isBlockNodeType(node.Type) {
		if parent := nodeAtPath(doc, path[:len(path)-1]); m.admitted[parent.Type][node.Type] {
			noun := BlockNoun(parent.Type)
			return nil, none, fmt.Errorf("%w: %s %q moves only with the %s %q holding it; move that %s", ErrSchema, node.Type, blockID, noun, parent.ID(), noun)
		}
		return nil, none, fmt.Errorf("%w: %s %q cannot stand beside the anchor's block; move its enclosing block", ErrSchema, node.Type, blockID)
	}
	boundary, err := d.boundary("MoveBlock", target, after, false)
	if err != nil {
		return nil, none, err
	}
	// A block whose boundary stands right before or right after it in its own parent lands where
	// it stands: the move changes nothing, so it answers the document's own blocks, as a path copy
	// shares every block a write leaves as it was, rather than copies of the paths to it.
	if at := path[len(path)-1]; slices.Equal(boundary.path, path[:len(path)-1]) && (boundary.Index == at || boundary.Index == at+1) {
		return shallowCopy(doc), none, nil
	}
	out := shallowCopy(doc)
	copiedPath(doc, out, path[:len(path)-1])
	source := out.Children[path[0]]
	copiedPath(doc, out, boundary.path)
	holder := nodeAtPath(out, boundary.path)
	anchorIndex := boundary.Index
	if after {
		anchorIndex--
	}
	anchor := holder.Children[anchorIndex]
	block := nodeAtPath(out, path)
	var top *Node
	if len(boundary.path) > 0 {
		top = out.Children[boundary.path[0]]
	}
	var left *Node
	node := out
	for _, index := range path[:len(path)-1] {
		if node = node.Children[index]; node.Type == "list_item" {
			left = out.Children[path[0]]
			break
		}
	}
	removeAtPath(out, path)
	index := childIndex(holder, anchor)
	if index == len(holder.Children) || !holdsNode(out, holder) {
		return nil, none, fmt.Errorf("%w: the anchor block was emptied by moving block %q out of it", ErrSchema, blockID)
	}
	if after {
		index++
	}
	children := slices.Concat(holder.Children[:index], []*Node{block}, holder.Children[index:])
	if rule, broken := m.introducedContentBreak(boundary.Holder, func() []*Node { return children }); broken != "" {
		return nil, none, &MoveDoesNotFitError{
			RuleBreak:  m.breakOf(holder, rule, broken, holder.Children[:index], []*Node{block}, holder.Children[index:]),
			OuterBlock: m.outerOf(boundary),
		}
	}
	holder.Children = children
	if err := m.validateMovedItem(out, source, top); err != nil {
		return nil, none, err
	}
	var landed *Node
	if holder.Type == "list_item" {
		landed = top
	}
	return out, [2]*Node{landed, left}, nil
}

func (m *compiledManifest) agreeAtTops(doc, out *Node, count WholeRenderCount, tops ...*Node) *Node {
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
	return m.agreeWithReadBack(doc, out, first, last, false, count)
}

type MoveDoesNotFitError struct {
	RuleBreak
	OuterBlock
}

func (e *MoveDoesNotFitError) Error() string {
	return fmt.Sprintf("%v: the moved block lands inside the %s %q, %s", ErrSchema, BlockNoun(e.HolderType), e.HolderID, e.Clause())
}

func (e *MoveDoesNotFitError) Unwrap() error { return ErrSchema }

var ErrHoldsNoBlocks = errors.New("holds no blocks")

func (m *compiledManifest) typeHoldsBlocks(typeName string) bool {
	switch typeName {
	case "blockquote", "list_item", "footnote_definition":
		return true
	}
	_, typed := m.typedBlock(typeName)
	return typed
}

func (d ValidDocument) InsertInto(blockID string, parse func(parent string) (*Node, error)) (out, fragment *Node, err error) {
	if d.doc == nil {
		return nil, nil, wantsDocument("InsertInto")
	}
	path, _, ok := findBlock(d.doc, blockID)
	if !ok {
		return nil, nil, missingBlock(d.doc, blockID)
	}
	holder := nodeAtPath(d.doc, path)
	m := d.SchemaContext().manifest
	if !m.typeHoldsBlocks(holder.Type) {
		return nil, nil, fmt.Errorf("block %q is %s, which %w", blockID, blockName(holder.Type), ErrHoldsNoBlocks)
	}
	fragment, err = parse(holder.Type)
	if err != nil {
		return nil, nil, err
	}
	if fragment == nil || fragment.Type != "doc" {
		return nil, nil, fmt.Errorf("%w: invalid insert into block %q", ErrSchema, blockID)
	}
	if err := m.refuseUncreatableIn(fragment.Children, func() *Node { return d.doc }, nil, d.layout); err != nil {
		return nil, nil, err
	}
	out, block := pathCopy(d.doc, path)
	for _, child := range fragment.Children {
		block.Children = append(block.Children, cloneNode(child))
	}
	if err := m.validateNode(block, len(path)); err != nil {
		return nil, nil, err
	}
	if typ, typed := m.typedBlock(block.Type); typed && m.keepsAnyOrder(block.Type) {
		if err := m.typedContentError(block, typ); err != nil {
			return nil, nil, err
		}
	}
	return out, fragment, nil
}

func (m *compiledManifest) moveListItem(doc *Node, path []int, blockID string, target Range, after bool) (*Node, [2]*Node, bool, error) {
	var none [2]*Node
	if target.From == target.To {
		return nil, none, false, nil
	}
	if item, ok := listItemOfOnlyChild(doc, path); ok {
		path = item
	}
	if nodeAtPath(doc, path).Type != "list_item" {
		return nil, none, false, nil
	}
	found, ok := listAnchor(doc, target)
	if !ok {
		return nil, none, false, nil
	}
	out := shallowCopy(doc)
	item := copiedPath(doc, out, path)
	anchor := copiedPath(doc, out, found.path)
	source, into := out.Children[path[0]], out.Children[found.path[0]]
	list := anchor
	if anchor.Type == "list_item" {
		list = nodeAtPath(out, found.path[:len(found.path)-1])
	}
	left, landed := out.Children[path[0]], out.Children[found.path[0]]
	removeAtPath(out, path)
	if !holdsNode(out, list) {
		return nil, none, true, fmt.Errorf("%w: the anchor list was emptied by moving block %q out of it", ErrSchema, blockID)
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
	shareUnchanged(doc, out, blockIndexOf(out, source), blockIndexOf(out, into))
	if err := m.validateMovedItem(out, source, into); err != nil {
		return nil, none, true, err
	}
	return out, [2]*Node{landed, left}, true, nil
}

func (m *compiledManifest) validateMovedItem(out, source, into *Node) error {
	from, to := blockIndexOf(out, source), blockIndexOf(out, into)
	switch {
	case from < 0 && to < 0:
		return m.validateChanged(out)
	case from < 0 || from == to:
		return m.validateChanged(out, to)
	case to < 0:
		return m.validateChanged(out, from)
	case from < to:
		return m.validateChanged(out, from, to)
	}
	return m.validateChanged(out, to, from)
}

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

func holdsNode(tree, node *Node) bool {
	found := false
	Walk(tree, func(candidate *Node) bool {
		found = found || candidate == node
		return !found
	})
	return found
}

func childIndex(parent, child *Node) int {
	for index, candidate := range parent.Children {
		if candidate == child {
			return index
		}
	}
	return len(parent.Children)
}
