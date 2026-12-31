package pmdoc

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

type frozenDocument struct{ doc *Node }

func (d frozenDocument) Splice(r Range, with *Node) (*Node, error) {
	out, _, err := d.SpliceCut(r, with)
	return out, err
}

func (d frozenDocument) SpliceCut(r Range, with *Node) (*Node, CutRows, error) {
	var cut CutRows
	if err := spliceShape(d.doc, r, with); err != nil {
		return nil, cut, err
	}
	doc := d.doc
	if err := with.Validate(); err != nil {
		return nil, cut, err
	}
	if err := refuseUncreatableFragment(with.Children, func() *Node { return doc }); err != nil {
		return nil, cut, err
	}
	if r.From == r.To {
		out, err := frozenInsertAt(doc, r.From, with, &cut)
		return out, cut, err
	}
	selection, err := frozenSelectRange(doc, r)
	if err != nil {
		return nil, cut, err
	}
	if out, ok, err := frozenSpliceInlineSelection(doc, selection, r, with); err != nil || ok {
		return out, cut, err
	}
	if out, ok, err := frozenJoinAcrossBoundary(doc, selection, r, with, &cut); err != nil || ok {
		return out, cut, err
	}
	out, err := frozenAscend(doc, selection, r, with, &cut)
	return out, cut, err
}

func (d frozenDocument) InsertAt(boundary Boundary, with *Node) (*Node, error) {
	if d.doc == nil {
		return nil, wantsDocument("InsertAt")
	}
	out := cloneNode(d.doc)
	holder := nodeAtPath(out, boundary.path)
	children := make([]*Node, 0, len(holder.Children)+len(with.Children))
	children = append(children, holder.Children[:boundary.Index]...)
	for _, child := range with.Children {
		children = append(children, cloneNode(child))
	}
	holder.Children = append(children, holder.Children[boundary.Index:]...)
	if err := validateTransformed(out, d.doc); err != nil {
		return nil, err
	}
	return out, nil
}

func (d frozenDocument) BlockBoundary(target Range, after bool) (Boundary, error) {
	return d.boundary("BlockBoundary", target, after, false)
}

func (d frozenDocument) ListBoundary(target Range, after bool) (Boundary, error) {
	return d.boundary("ListBoundary", target, after, true)
}

func (d frozenDocument) boundary(method string, target Range, after, list bool) (Boundary, error) {
	if d.doc == nil {
		return Boundary{}, wantsDocument(method)
	}
	index, start, end, err := childBlock(d.doc, 0, target)
	if err != nil {
		return Boundary{}, err
	}
	boundary := besideChild(nil, index, start, end, after)
	var holder []int
	path := []int{index}
	for node, from, to := d.doc.Children[index], start, end; !isOpaqueNodeType(node.Type); {
		content := Range{From: from + 1, To: to - 1}
		if index, start, end, err = childBlock(node, content.From, target); err != nil {
			if list && isList(node) {
				boundary, holder = insideList(node, content, after), path
			}
			break
		}
		if holdsInsert(node, list) {
			boundary, holder = besideChild(node, index, start, end, after), path
		}
		node, from, to = node.Children[index], start, end
		path = append(path, index)
	}
	if len(holder) > 0 {
		boundary.Parent = nodeAtPath(d.doc, holder[:len(holder)-1])
	}
	boundary.path = holder
	return boundary, nil
}

func (d frozenDocument) BlockIndexes(target Range) (first, last int, err error) {
	if d.doc == nil {
		return 0, 0, wantsDocument("BlockIndexes")
	}
	first, last = -1, -1
	position := 0
	for index, block := range d.doc.Children {
		end := position + nodeSize(block)
		if first < 0 && target.From >= position && target.From <= end {
			first = index
		}
		if last < 0 && target.To >= position && target.To <= end {
			last = index
		}
		if first >= 0 && last >= 0 {
			break
		}
		position = end
	}
	if first < 0 || last < 0 {
		return 0, 0, ErrTargetNotFound
	}
	return first, last, nil
}

func (d frozenDocument) InsertTableRows(target Range, markdown string, after bool, labels []string, budget *WriteBudget) (*Node, bool, error) {
	doc := d.doc
	if doc == nil {
		return nil, false, wantsDocument("InsertTableRows")
	}

	var tablePath []int
	rowIndex := -1
	walk(doc, func(node *Node, path []int, pos, end int) bool {
		if (node.Type != "table_header_row" && node.Type != "table_row") ||
			target.From < pos+1 || target.To > end-1 || len(path) == 0 {
			return true
		}
		parentPath := path[:len(path)-1]
		if nodeAtPath(doc, parentPath).Type != "table" {
			return true
		}
		tablePath = append([]int(nil), parentPath...)
		rowIndex = path[len(path)-1]
		return false
	})
	if rowIndex < 0 {
		return doc, false, nil
	}

	table := nodeAtPath(doc, tablePath)
	width := len(table.Children[0].Children)
	trial := *budget
	rows, supported, err := parseTableRows(markdown, width, labels, &trial)
	if err != nil || !supported {
		return nil, supported, err
	}
	*budget = trial
	dropNewImageLinks(rows, doc, budget)
	alignTableRows(rows, table.Children[0])

	out := cloneNode(doc)
	outTable := nodeAtPath(out, tablePath)
	index := rowIndex
	if after {
		index++
	}
	children := make([]*Node, 0, len(outTable.Children)+len(rows))
	children = append(children, outTable.Children[:index]...)
	children = append(children, rows...)
	children = append(children, outTable.Children[index:]...)
	outTable.Children = children
	if err := out.Validate(); err != nil {
		return nil, true, err
	}
	if err := refuseUncreatableFragment(rows, func() *Node { return doc }); err != nil {
		return nil, true, err
	}
	return out, true, nil
}

func (d frozenDocument) BlockDescendantIDs(blockID string) ([]string, error) {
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

func (d frozenDocument) BlockRange(blockID string) (Range, error) {
	if d.doc == nil {
		return Range{}, wantsDocument("BlockRange")
	}
	_, r, ok := findBlock(d.doc, blockID)
	if !ok {
		return Range{}, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
	}
	return r, nil
}

func (d frozenDocument) DeleteBlockKeeping(blockID string, held map[string]struct{}) (*Node, error) {
	return d.deleteBlock("DeleteBlockKeeping", blockID, held)
}

func (d frozenDocument) DeleteTableColumn(blockID string, index int) (*Node, error) {
	if d.doc == nil {
		return nil, wantsDocument("DeleteTableColumn")
	}
	path, table, err := frozenTableAt(d.doc, blockID)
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

func (d frozenDocument) DeleteTableRow(blockID string, index int) (*Node, error) {
	if d.doc == nil {
		return nil, wantsDocument("DeleteTableRow")
	}
	path, table, err := frozenTableAt(d.doc, blockID)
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

func (d frozenDocument) DeleteTextblock(r Range) (*Node, bool, error) {
	if d.doc == nil {
		return nil, false, wantsDocument("DeleteTextblock")
	}
	doc := d.doc
	removePath, hoistNested, found, err := frozenTextblockRemoval(doc, r)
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

func (d frozenDocument) InsertInto(blockID string, parse func(parent string) (*Node, error)) (out, fragment *Node, err error) {
	if d.doc == nil {
		return nil, nil, wantsDocument("InsertInto")
	}
	path, _, ok := findBlock(d.doc, blockID)
	if !ok {
		return nil, nil, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
	}
	holder := nodeAtPath(d.doc, path)
	if !typeHoldsBlocks(holder.Type) {
		return nil, nil, fmt.Errorf("block %q is %s, which %w", blockID, blockName(holder.Type), ErrHoldsNoBlocks)
	}
	fragment, err = parse(holder.Type)
	if err != nil {
		return nil, nil, err
	}
	if fragment == nil || fragment.Type != "doc" {
		return nil, nil, fmt.Errorf("%w: invalid insert into block %q", ErrSchema, blockID)
	}
	if err := refuseUncreatableFragment(fragment.Children, func() *Node { return d.doc }); err != nil {
		return nil, nil, err
	}
	out = cloneNode(d.doc)
	block := nodeAtPath(out, path)
	for _, child := range fragment.Children {
		block.Children = append(block.Children, cloneNode(child))
	}
	if err := validateNode(block, len(path)); err != nil {
		return nil, nil, err
	}
	if typ, typed := typedBlock(block.Type); typed && keepsAnyOrder(block.Type) {
		if err := typedContentError(block, typ); err != nil {
			return nil, nil, err
		}
	}
	return out, fragment, nil
}

func (d frozenDocument) MoveBlock(blockID string, target Range, after bool, kept *WrittenReadBack) (*Node, error) {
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
	if out, relocated, err := frozenMoveListItem(doc, path, blockID, target, after, kept); err != nil || relocated {
		return out, err
	}
	if node := nodeAtPath(doc, path); !isBlockNodeType(node.Type) {
		if parent := nodeAtPath(doc, path[:len(path)-1]); AdmitsAfterContent(parent.Type, node.Type) {
			noun := BlockNoun(parent.Type)
			return nil, fmt.Errorf("%w: %s %q moves only with the %s %q holding it; move that %s", ErrSchema, node.Type, blockID, noun, parent.ID(), noun)
		}
		return nil, fmt.Errorf("%w: %s %q cannot stand beside the anchor's block; move its enclosing block", ErrSchema, node.Type, blockID)
	}
	boundary, err := d.boundary("MoveBlock", target, after, false)
	if err != nil {
		return nil, err
	}
	out := cloneNode(doc)
	holder := nodeAtPath(out, boundary.path)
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
		return nil, fmt.Errorf("%w: the anchor block was emptied by moving block %q out of it", ErrSchema, blockID)
	}
	if after {
		index++
	}
	children := slices.Concat(holder.Children[:index], []*Node{block}, holder.Children[index:])
	if rule, broken := IntroducedContentBreak(boundary.Holder, func() []*Node { return children }); broken != "" {
		return nil, &MoveDoesNotFitError{
			RuleBreak:  BreakOf(holder, rule, broken, holder.Children[:index], []*Node{block}, holder.Children[index:]),
			OuterBlock: OuterOf(boundary),
		}
	}
	holder.Children = children
	if err := out.Validate(); err != nil {
		return nil, err
	}
	var landed *Node
	if holder.Type == "list_item" {
		landed = top
	}
	return agreeAtTops(doc, out, kept, landed, left), nil
}

func (d frozenDocument) TableColumnMarks(blockID string, index int) ([]MarkRef, error) {
	if d.doc == nil {
		return nil, wantsDocument("TableColumnMarks")
	}
	_, table, err := frozenTableAt(d.doc, blockID)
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

func (d frozenDocument) TableRowMarks(blockID string, index int) ([]MarkRef, error) {
	if d.doc == nil {
		return nil, wantsDocument("TableRowMarks")
	}
	_, table, err := frozenTableAt(d.doc, blockID)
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

func (d frozenDocument) deleteBlock(method, blockID string, held map[string]struct{}) (*Node, error) {
	if d.doc == nil {
		return nil, wantsDocument(method)
	}
	path, _, ok := findBlock(d.doc, blockID)
	if !ok {
		return nil, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
	}
	out := cloneNode(d.doc)
	kept, standsInside := keptBlocks(nodeAtPath(out, path), held)
	if len(kept) == 0 {
		removeAtPath(out, path)
	} else {
		parent, index := nodeAtPath(out, path[:len(path)-1]), path[len(path)-1]
		children := slices.Concat(parent.Children[:index], kept, parent.Children[index+1:])
		if rule, broken := IntroducedContentBreak(parent, func() []*Node { return children }); broken != "" {
			return nil, &KeptBlocksDoNotFitError{StandsInside: standsInside, err: keptBreak(parent, index, kept, rule, broken)}
		}
		parent.Children = children
	}
	if len(out.Children) == 0 {
		out.Children = []*Node{{Type: "paragraph"}}
	}
	if err := out.Validate(); err != nil {
		if len(kept) > 0 {
			return nil, &KeptBlocksDoNotFitError{StandsInside: standsInside, err: err}
		}
		return nil, err
	}
	return out, nil
}

func (d frozenDocument) BlockRemoval(blockID string, held map[string]struct{}) ([]int, error) {
	if d.doc == nil {
		return nil, wantsDocument("BlockRemoval")
	}
	path, _, ok := findBlock(d.doc, blockID)
	if !ok {
		return nil, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
	}
	if kept, _ := keptBlocks(nodeAtPath(d.doc, path), held); len(kept) > 0 {
		return path, nil
	}
	return removalRoot(d.doc, path), nil
}

func (d frozenDocument) TextblockRemoval(r Range) ([]int, error) {
	if d.doc == nil {
		return nil, wantsDocument("TextblockRemoval")
	}
	removePath, hoistNested, found, err := frozenTextblockRemoval(d.doc, r)
	if err != nil || !found {
		return nil, err
	}
	if hoistNested {
		removePath = append(slices.Clip(removePath), 0)
	} else {
		removePath = removalRoot(d.doc, removePath)
	}
	return removePath, nil
}

func (d frozenDocument) FindHeading(title string, occurrence *int) (Range, error) {
	if d.doc == nil {
		return Range{}, wantsDocument("FindHeading")
	}
	return frozenFindHeading(d.doc, title, occurrence)
}

func (d frozenDocument) EditQuoteFinder() *frozenQuoteFinder {
	return &frozenQuoteFinder{doc: d.doc, valid: true, inOneTextblock: true}
}

func frozenAfterRange(node *Node, path []int, textblockStart, cut int, rows *CutRows) (*Node, error) {
	if len(path) == 0 {
		if cut == textblockStart+nodeSize(node) {
			return nil, nil
		}
		children, err := inlineRange(node, textblockStart, cut, textblockStart+nodeSize(node)-1)
		if err != nil || len(children) == 0 {
			return nil, err
		}
		out := cloneNode(node)
		out.Children = children
		return out, nil
	}
	index := path[0]
	out := cloneNode(node)
	out.Children = out.Children[index+1:]
	child, err := frozenAfterRange(node.Children[index], path[1:], textblockStart, cut, rows)
	if err != nil {
		return nil, err
	}
	if child != nil {
		out.Children = append([]*Node{child}, out.Children...)
	}
	if len(out.Children) == 0 {
		return nil, nil
	}
	out = normalizeCut(out, node, rows)
	keepRow(&rows.end, node, out)
	return out, nil
}

func frozenAscend(doc *Node, selection spliceSelection, r Range, with *Node, rows *CutRows) (*Node, error) {
	openingItem := enclosingListItem(doc, selection.first.path)
	for path := selection.parentPath; ; path = path[:len(path)-1] {
		candidate, cut, ok, err := frozenFitContent(nodeAtPath(doc, path), selection, path, r, with, openingItem)
		if err != nil {
			return nil, err
		}
		if ok {
			out, err := frozenReplaceFittedContent(doc, path, candidate)
			if err == nil {
				*rows = cut
			}
			return out, err
		}
		if len(path) == 0 {
			return nil, fmt.Errorf("%w: %w", ErrSchema, ErrReplacementDoesNotFit)
		}
	}
}

func frozenBeforeRange(node *Node, path []int, textblockStart, cut int, rows *CutRows) (*Node, error) {
	if len(path) == 0 {
		if cut == textblockStart {
			return nil, nil
		}
		children, err := inlineRange(node, textblockStart, textblockStart+1, cut)
		if err != nil || len(children) == 0 {
			return nil, err
		}
		out := cloneNode(node)
		out.Children = children
		return out, nil
	}
	index := path[0]
	out := cloneNode(node)
	out.Children = out.Children[:index]
	child, err := frozenBeforeRange(node.Children[index], path[1:], textblockStart, cut, rows)
	if err != nil {
		return nil, err
	}
	if child != nil {
		out.Children = append(out.Children, child)
	}
	if len(out.Children) == 0 {
		return nil, nil
	}
	out = normalizeCut(out, node, rows)
	keepRow(&rows.start, node, out)
	return out, nil
}

func frozenBuildMergedTextblock(doc *Node, selection spliceSelection, r Range, with *Node) (*Node, bool, error) {
	left := nodeAtPath(doc, selection.first.path)
	right := nodeAtPath(doc, selection.last.path)
	if left.Type == right.Type && !attrsEqualButBlockID(left.Attrs, right.Attrs) {
		return nil, false, nil
	}
	prefix, err := inlineRange(left, selection.first.pos, selection.first.pos+1, r.From)
	if err != nil {
		return nil, false, err
	}
	suffix, err := inlineRange(right, selection.last.pos, r.To, selection.last.end-1)
	if err != nil {
		return nil, false, err
	}
	merged := cloneNode(left)
	merged.Children = nil
	appendInline(&merged.Children, prefix)
	appendInline(&merged.Children, with.Children[0].Children)
	appendInline(&merged.Children, suffix)
	return merged, true, nil
}

func frozenCloseOpenSide(node *Node, path []int, replacement *Node, rows *CutRows) (*Node, bool) {
	if len(path) == 0 {
		return cloneNode(replacement), true
	}
	index := path[0]
	if index >= len(node.Children) {
		return nil, false
	}
	child, ok := frozenCloseOpenSide(node.Children[index], path[1:], replacement, rows)
	if !ok {
		return nil, false
	}
	out := cloneNode(node)
	out.Children = out.Children[:index]
	out.Children = append(out.Children, child)
	keepRow(&rows.start, node, out)
	return out, true
}

func frozenCloseSideRemainder(node *Node, path []int, rows *CutRows) *Node {
	if len(path) == 0 {
		return nil
	}
	index := path[0]
	if index >= len(node.Children) {
		return nil
	}
	child := frozenCloseSideRemainder(node.Children[index], path[1:], rows)
	out := cloneNode(node)
	out.Children = out.Children[:0]
	if child != nil {
		out.Children = append(out.Children, child)
	}
	for _, sibling := range node.Children[index+1:] {
		out.Children = append(out.Children, cloneNode(sibling))
	}
	if out = normalizeCut(out, node, rows); out != nil {
		keepRow(&rows.end, node, out)
	}
	return out
}

func frozenFitContent(parent *Node, selection spliceSelection, path []int, r Range, with, openingItem *Node) (*Node, CutRows, bool, error) {
	var cut CutRows
	before, after, err := frozenSliceBoundaries(parent, selection, path, r, &cut)
	if err != nil {
		return nil, CutRows{}, false, err
	}
	var kept []*Node
	if before != nil {
		kept = before.Children
	}
	replacement, fits := fitReplacement(parent, with, openingItem, kept, holdsBlockID(before, openingItem))
	if !fits {
		return nil, CutRows{}, false, nil
	}
	candidate := cloneNode(parent)
	candidate.Children = combineFragments(before, replacement, after)
	if candidate.Type == "doc" && len(candidate.Children) == 0 {
		candidate.Children = []*Node{{Type: "paragraph"}}
	}
	if err := candidate.Validate(); err != nil {
		return nil, CutRows{}, false, nil
	}
	return candidate, cut, true, nil
}

func frozenInsertAt(doc *Node, pos int, with *Node, rows *CutRows) (*Node, error) {
	var inline *nodeLocation
	var boundaries []insertionBoundary
	walk(doc, func(node *Node, path []int, start, end int) bool {
		if pos < start || pos > end {
			return true
		}
		if isTextblock(node.Type) && start+1 <= pos && pos <= end-1 {
			location := nodeLocation{path: append([]int(nil), path...), pos: start, end: end}
			inline = &location
		}
		if index, ok := childBoundary(node, start, pos); ok {
			boundaries = append(boundaries, insertionBoundary{
				path:  append([]int(nil), path...),
				index: index,
			})
		}
		return true
	})
	if inline != nil {
		if inlineDocument(with) {
			out := cloneNode(doc)
			block := nodeAtPath(out, inline.path)
			if err := spliceInline(block, Range{From: pos, To: pos}, inline.pos, with.Children[0].Children); err != nil {
				return nil, err
			}
			if err := out.Validate(); err != nil {
				return nil, err
			}
			return out, nil
		}
		selection := spliceSelection{
			first:      *inline,
			last:       *inline,
			parentPath: append([]int(nil), inline.path[:len(inline.path)-1]...),
		}
		return frozenAscend(doc, selection, Range{From: pos, To: pos}, with, rows)
	}

	for index := len(boundaries) - 1; index >= 0; index-- {
		boundary := boundaries[index]
		parent := nodeAtPath(doc, boundary.path)
		replacement, fits := fitReplacement(parent, with, enclosingListItem(doc, boundary.path), parent.Children[:boundary.index], true)
		if !fits {
			continue
		}
		candidate := cloneNode(parent)
		children := make([]*Node, 0, len(candidate.Children)+len(replacement))
		children = append(children, candidate.Children[:boundary.index]...)
		children = append(children, replacement...)
		children = append(children, candidate.Children[boundary.index:]...)
		candidate.Children = children
		if err := candidate.Validate(); err != nil {
			continue
		}
		return frozenReplaceFittedContent(doc, boundary.path, candidate)
	}
	return nil, fmt.Errorf("%w: %w", ErrSchema, ErrReplacementDoesNotFit)
}

func frozenJoinAcrossBoundary(doc *Node, selection spliceSelection, r Range, with *Node, rows *CutRows) (*Node, bool, error) {
	if !inlineDocument(with) || samePath(selection.first.path, selection.last.path) {
		return nil, false, nil
	}
	leftPath := selection.first.path[len(selection.parentPath):]
	rightPath := selection.last.path[len(selection.parentPath):]
	if len(leftPath) == 0 || len(rightPath) == 0 {
		return nil, false, nil
	}
	mergedTextblock, ok, err := frozenBuildMergedTextblock(doc, selection, r, with)
	if err != nil || !ok {
		return nil, ok, err
	}
	return frozenJoinSiblingsAtBoundary(doc, selection.parentPath, leftPath, rightPath, mergedTextblock, rows)
}

func frozenJoinSiblingsAtBoundary(doc *Node, parentPath, leftPath, rightPath []int, mergedTextblock *Node, rows *CutRows) (*Node, bool, error) {
	var cut CutRows
	parent := nodeAtPath(doc, parentPath)
	leftIndex, rightIndex := leftPath[0], rightPath[0]
	merged, ok := frozenCloseOpenSide(parent.Children[leftIndex], leftPath[1:], mergedTextblock, &cut)
	if !ok {
		return nil, false, nil
	}
	closeRemainder := frozenCloseSideRemainder(parent.Children[rightIndex], rightPath[1:], &cut)
	if holdsEmptyTypedBlock(closeRemainder) {
		return nil, false, fmt.Errorf("%w: %w", ErrSchema, ErrJoinEmptiesTypedBlock)
	}
	out := cloneNode(doc)
	outParent := nodeAtPath(out, parentPath)
	children := append([]*Node{}, outParent.Children[:leftIndex]...)
	children = append(children, merged)
	if closeRemainder != nil {
		children = append(children, closeRemainder)
	}
	children = append(children, outParent.Children[rightIndex+1:]...)
	outParent.Children = children
	keepRow(&cut.start, parent, outParent)
	keepRow(&cut.end, parent, outParent)
	if err := out.Validate(); err != nil {
		return nil, false, err
	}
	*rows = cut
	return out, true, nil
}

func frozenListAnchor(doc *Node, target Range) (listAnchorFound, bool) {
	var found listAnchorFound
	ok := false
	walk(doc, func(node *Node, path []int, pos, stop int) bool {
		if target.From < pos || target.To > stop {
			return true
		}
		if node.Type == "list_item" || isList(node) {
			found = listAnchorFound{node: node, path: append([]int(nil), path...), start: pos, end: stop}
			ok = true
		}
		return true
	})
	return found, ok
}

func frozenReplaceFittedContent(doc *Node, path []int, candidate *Node) (*Node, error) {
	if len(path) == 0 {
		return candidate, nil
	}
	out := cloneNode(doc)
	frozenReplaceNodeAtPath(out, path, candidate)
	if err := out.Validate(); err != nil {
		return nil, err
	}
	return out, nil
}

func frozenReplaceNodeAtPath(root *Node, path []int, replacement *Node) {
	parent := nodeAtPath(root, path[:len(path)-1])
	parent.Children[path[len(path)-1]] = replacement
}

func frozenSelectRange(doc *Node, r Range) (spliceSelection, error) {
	var textblocks []nodeLocation
	var inline *nodeLocation
	walk(doc, func(node *Node, path []int, pos, end int) bool {
		if !isTextblock(node.Type) || r.From >= end-1 || r.To <= pos+1 {
			return true
		}
		location := nodeLocation{path: append([]int(nil), path...), pos: pos, end: end}
		textblocks = append(textblocks, location)
		if r.From >= pos+1 && r.To <= end-1 {
			inline = &location
		}
		return true
	})
	if len(textblocks) == 0 {
		return spliceSelection{}, ErrTargetNotFound
	}
	first, last := textblocks[0], textblocks[len(textblocks)-1]
	parentPath := commonParentPath(first.path, last.path)
	if samePath(first.path, last.path) {
		parentPath = parentPath[:len(parentPath)-1]
	}
	return spliceSelection{first: first, last: last, inline: inline, parentPath: parentPath}, nil
}

func frozenSliceBoundaries(parent *Node, selection spliceSelection, path []int, r Range, rows *CutRows) (*Node, *Node, error) {
	before, err := frozenBeforeRange(parent, selection.first.path[len(path):], selection.first.pos, r.From, rows)
	if err != nil {
		return nil, nil, err
	}
	after, err := frozenAfterRange(parent, selection.last.path[len(path):], selection.last.pos, r.To, rows)
	if err != nil {
		return nil, nil, err
	}
	return before, after, nil
}

func frozenSpliceInlineSelection(doc *Node, selection spliceSelection, r Range, with *Node) (*Node, bool, error) {
	if selection.inline == nil || !inlineDocument(with) {
		return nil, false, nil
	}
	out := cloneNode(doc)
	block := nodeAtPath(out, selection.inline.path)
	if err := spliceInline(block, r, selection.inline.pos, with.Children[0].Children); err != nil {
		return nil, false, err
	}
	if err := out.Validate(); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

func frozenMoveListItem(doc *Node, path []int, blockID string, target Range, after bool, kept *WrittenReadBack) (*Node, bool, error) {
	if target.From == target.To {
		return nil, false, nil
	}
	if item, ok := listItemOfOnlyChild(doc, path); ok {
		path = item
	}
	if nodeAtPath(doc, path).Type != "list_item" {
		return nil, false, nil
	}
	found, ok := frozenListAnchor(doc, target)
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
	left, landed := out.Children[path[0]], out.Children[found.path[0]]
	removeAtPath(out, path)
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
	return agreeAtTops(doc, out, kept, landed, left), true, nil
}

func frozenTableAt(doc *Node, blockID string) ([]int, *Node, error) {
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

func frozenTextblockRemoval(doc *Node, r Range) (removePath []int, hoistNested, found bool, err error) {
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

func frozenRetypeBlock(doc *Node, blockID, typeName string, attributes map[string]any) (*Node, error) {
	if doc == nil || doc.Type != "doc" {
		return nil, fmt.Errorf("%w: RetypeBlock wants a doc", ErrSchema)
	}
	if blockID == "" {
		return nil, fmt.Errorf("%w: retype block id is required", ErrSchema)
	}
	typ, known := typedBlock(typeName)
	if !known {
		return nil, fmt.Errorf("%w: %w %q", ErrSchema, ErrUnknownBlockType, typeName)
	}

	targetPath, _, found := findBlock(doc, blockID)
	if !found {
		return nil, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
	}
	target := nodeAtPath(doc, targetPath)
	_, typed := typedBlock(target.Type)
	if target.Type != "paragraph" && !typed {
		return nil, fmt.Errorf("%w: %w: block %q is a %s; retype accepts a paragraph or a typed block", ErrSchema, ErrBlockNotRetypable, blockID, target.Type)
	}

	out := cloneNode(doc)
	body := nodeAtPath(out, targetPath)
	children := body.Children
	if !typed {
		body.Attrs = body.Attrs.withoutID()
		children = []*Node{body}
	}
	attrs := defaultAttributes(typ)
	for name, value := range attributes {
		if name == BlockIDAttr || typ.Attributes.Get(name).Server {
			continue
		}
		attrs[name] = decodeBlockValue(typ.Attributes.Get(name), value, true)
	}
	retyped := &Node{Type: typeName, Attrs: Attrs{BlockID: Some(blockID), Block: attrs}, Children: children}
	frozenReplaceNodeAtPath(out, targetPath, retyped)
	if err := validateTransformed(out, doc); err != nil {
		return nil, err
	}
	return out, nil
}

func frozenSetTaskChecked(doc *Node, position int, checked bool) (*Node, error) {
	path := frozenTaskItemPathAt(doc, position)
	if path == nil {
		return nil, fmt.Errorf("%w: task item at position %d", ErrTargetNotFound, position)
	}
	out := cloneNode(doc)
	item := nodeAtPath(out, path)
	core := attrsOf[ListItemAttrs](item.Attrs.Core)
	core.Checked = Some(checked)
	item.Attrs.Core = core
	item.Attrs = item.Attrs.withoutCarried("checked")
	if err := out.Validate(); err != nil {
		return nil, err
	}
	return out, nil
}

func frozenTaskItemAt(doc *Node, position int) bool {
	return frozenTaskItemPathAt(doc, position) != nil
}

func frozenTaskItemPathAt(doc *Node, position int) []int {
	var item []int
	walk(doc, func(node *Node, path []int, pos, _ int) bool {
		if node.Type != "paragraph" || pos+1 != position {
			return true
		}
		if path[len(path)-1] != 0 {
			return false
		}
		parent := nodeAtPath(doc, path[:len(path)-1])
		if _, task := attrsOf[ListItemAttrs](parent.Attrs.Core).Checked.Get(); parent.Type == "list_item" && task {
			item = slices.Clone(path[:len(path)-1])
		}
		return false
	})
	return item
}

func frozenMarkerAt(doc *Node, position int) (BlockMarker, bool) {
	var marker BlockMarker
	found := false
	walk(doc, func(node *Node, path []int, pos, _ int) bool {
		if !isTextblock(node.Type) || pos+1 != position {
			return true
		}
		found = true
		marker = textblockMarker(doc, node, path)
		return false
	})
	return marker, found
}

func frozenContainingTextblock(doc *Node, position int) (TextblockAt, bool) {
	var at TextblockAt
	found := false
	walk(doc, func(node *Node, path []int, pos, end int) bool {
		if !isTextblock(node.Type) || position < pos+1 || position > end-1 {
			return true
		}
		at = TextblockAt{Node: node, Content: Range{From: pos + 1, To: end - 1}}
		for depth := len(path) - 1; depth >= 0; depth-- {
			at.Ancestors = append(at.Ancestors, nodeAtPath(doc, path[:depth]))
		}
		found = true
		return false
	})
	return at, found
}

func frozenSetHeadingLevel(doc *Node, position, level int) (*Node, error) {
	var target []int
	walk(doc, func(node *Node, path []int, pos, _ int) bool {
		if node.Type != "heading" || pos+1 != position {
			return true
		}
		target = append([]int(nil), path...)
		return false
	})
	if target == nil {
		return nil, fmt.Errorf("%w: heading at position %d", ErrTargetNotFound, position)
	}
	out := cloneNode(doc)
	heading := nodeAtPath(out, target)
	attrs := attrsOf[HeadingAttrs](heading.Attrs.Core)
	attrs.Level = Some(float64(level))
	heading.Attrs.Core = attrs
	heading.Attrs = heading.Attrs.withoutCarried("level")
	if err := out.Validate(); err != nil {
		return nil, err
	}
	return out, nil
}

func frozenMarksCovering(doc *Node, r Range) (anchors, spans []Mark) {
	var covering []Mark
	first := true
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if pos >= r.To {
			return false
		}
		if node.Type != "text" || end <= r.From {
			return true
		}
		if first {
			first = false
			for _, mark := range node.Marks {
				if anchorMarkTypes[mark.Type] || renderedMarkTypes[mark.Type] {
					covering = append(covering, Mark{Type: mark.Type, Attrs: cloneMarkAttrs(mark.Attrs)})
				}
			}
			return len(covering) > 0
		}
		kept := covering[:0]
		for _, mark := range covering {
			if containsSameMark(node.Marks, mark) {
				kept = append(kept, mark)
			}
		}
		covering = kept
		return len(covering) > 0
	})
	for _, mark := range covering {
		if anchorMarkTypes[mark.Type] {
			anchors = append(anchors, mark)
		} else {
			spans = append(spans, mark)
		}
	}
	return anchors, spans
}

func frozenWithoutWholeLinkWrittenAsItsText(doc *Node, spans []Mark, r Range) []Mark {
	index := slices.IndexFunc(spans, func(mark Mark) bool { return mark.Type == "link" })
	if index < 0 {
		return spans
	}
	link := spans[index]
	whole, reached := true, false
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if pos >= r.To {
			return false
		}
		if !isTextblock(node.Type) || end <= r.From {
			return true
		}
		at := TextblockAt{Node: node, Content: Range{From: pos + 1, To: end - 1}}
		at.eachLink(r, func(mark Mark, runs []*Node, span Range) bool {
			if sameMark(mark, link) {
				reached = true
				whole = r.From <= span.From && span.To <= r.To && writtenAsItsText(mark, runs)
			}
			return whole
		})
		return whole
	})
	if !reached || !whole {
		return spans
	}
	return slices.Delete(spans, index, index+1)
}

func frozenBlockIDForRange(tree *Node, r Range) (string, error) {
	if tree == nil || tree.Type != "doc" {
		return "", ErrTargetNotFound
	}
	var blockID string
	walk(tree, func(node *Node, _ []int, pos, end int) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) || r.From < pos || r.To > end {
			return true
		}
		if id, ok := storedBlockID(node); ok {
			blockID = id
		}
		return true
	})
	return blockID, nil
}

func frozenListMarks(doc *Node) []Marked {
	seen := make(map[MarkRef]int)
	var marked []Marked
	var lastRun []int
	run := 0
	Walk(doc, func(node *Node) bool {
		if node.Type != "text" {
			return true
		}
		run++
		for _, mark := range node.Marks {
			if !strings.HasPrefix(mark.Type, "proof") && mark.Type != "dispatchAsk" {
				continue
			}
			id, ok := mark.Attrs.ID().Get()
			if !ok {
				continue
			}
			ref := MarkRef{Type: mark.Type, ID: id}
			if at, ok := seen[ref]; ok {
				marked[at].Split = marked[at].Split || lastRun[at] < run-1
				lastRun[at] = run
				continue
			}
			seen[ref] = len(marked)
			by := mark.Attrs.By().Value()
			marked = append(marked, Marked{MarkRef: ref, By: by})
			lastRun = append(lastRun, run)
		}
		return true
	})
	return marked
}

type frozenQuoteFinder struct {
	doc            *Node
	valid          bool
	prepared       bool
	err            error
	text           flattenedText
	inOneTextblock bool
	textblocks     []Range
	textblocksDone bool
}

var (
	frozenQuoteCascade   = [...]func(flattenedText, string) []quoteMatch{exactQuoteMatches, normalizedQuoteMatches, frozenMarkdownQuoteMatches}
	frozenWrittenCascade = frozenQuoteCascade[:2]
)

func (f *frozenQuoteFinder) FindListItem(quote string, occurrence *int) (Range, Spelling, error) {
	if err := f.prepare(); err != nil {
		return Range{}, Spelling{}, err
	}
	item := ParseListItemQuote(quote)
	if item.Text == "" {
		return Range{}, Spelling{}, quoteNotFound(f.doc, quote)
	}
	match, err := f.choose(quote, frozenListItemQuoteMatches(f.doc, f.text, item), occurrence, nil)
	if err != nil {
		return Range{}, Spelling{}, err
	}
	return match.Range, f.text.spelling(match), nil
}

func (f *frozenQuoteFinder) FindSpelling(quote string, occurrence, near *int) (Range, Spelling, error) {
	matches, err := f.matches(quote)
	if err != nil {
		return Range{}, Spelling{}, err
	}
	match, err := f.choose(quote, matches, occurrence, near)
	if err != nil {
		return Range{}, Spelling{}, err
	}
	return match.Range, f.text.spelling(match), nil
}

func (f *frozenQuoteFinder) FindWritten(quote string, occurrence *int) (Range, error) {
	if err := f.prepare(); err != nil {
		return Range{}, err
	}
	matches := f.cascade(frozenWrittenCascade, quote)
	match, err := f.choose(quote, matches, occurrence, nil)
	if err != nil {
		return Range{}, err
	}
	return match.Range, nil
}

func (f *frozenQuoteFinder) ListItemOccurrenceOf(quote string, r Range) (occurrence, matches int, found bool) {
	item := ParseListItemQuote(quote)
	if item.Text == "" || f.prepare() != nil {
		return 0, 0, false
	}
	return occurrenceIn(frozenListItemQuoteMatches(f.doc, f.text, item), r)
}

func (f *frozenQuoteFinder) OccurrenceOf(quote string, r Range) (occurrence, matches int, found bool) {
	all, err := f.matches(quote)
	if err != nil {
		return 0, 0, false
	}
	return occurrenceIn(all, r)
}

func (f *frozenQuoteFinder) SpansBlocks(r Range) bool { return !f.insideOneTextblock(r) }

func (f *frozenQuoteFinder) cascade(matchers []func(flattenedText, string) []quoteMatch, quote string) []quoteMatch {
	var spans []quoteMatch
	for _, matcher := range matchers {
		matches := matcher(f.text, quote)
		if len(matches) == 0 {
			continue
		}
		if !f.inOneTextblock {
			return matches
		}
		if inside := f.withinTextblocks(matches); len(inside) > 0 {
			return inside
		}
		if spans == nil {
			spans = matches
		}
	}
	return spans
}

func (f *frozenQuoteFinder) choose(quote string, matches []quoteMatch, occurrence, near *int) (quoteMatch, error) {
	doc := f.doc
	if len(matches) == 0 {
		return quoteMatch{}, quoteNotFound(doc, quote)
	}
	if f.inOneTextblock && !f.insideOneTextblock(matches[0].Range) {
		return matches[0], nil
	}
	if occurrence != nil {
		if *occurrence < 0 || *occurrence >= len(matches) {
			miss := quoteNotFound(doc, quote)
			var missing *ErrQuoteNotFound
			if errors.As(miss, &missing) {
				missing.Matches = len(matches)
			}
			return quoteMatch{}, miss
		}
		return matches[*occurrence], nil
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if near != nil {
		return slices.MinFunc(matches, nearerFirst(*near)), nil
	}

	candidates := make([]Candidate, 0, len(matches))
	around := contexts16{value: f.text.value}
	for _, match := range matches {
		candidates = append(candidates, Candidate{
			Range:   match.Range,
			Context: around.between(max(0, match.textFrom-40), match.textTo+40),
		})
	}
	return quoteMatch{}, &ErrTargetAmbiguous{Target: quote, Candidates: candidates}
}

func (f *frozenQuoteFinder) insideOneTextblock(r Range) bool {
	if !f.textblocksDone {
		f.textblocksDone = true
		walk(f.doc, func(node *Node, _ []int, pos, end int) bool {
			if isTextblock(node.Type) {
				f.textblocks = append(f.textblocks, Range{From: pos + 1, To: end - 1})
			}
			return true
		})
	}
	at := sort.Search(len(f.textblocks), func(index int) bool { return f.textblocks[index].From > r.From }) - 1
	return at >= 0 && r.To <= f.textblocks[at].To
}

func (f *frozenQuoteFinder) matches(quote string) ([]quoteMatch, error) {
	if err := f.prepare(); err != nil {
		return nil, err
	}
	if marker := atxHeadingMarker.FindString(quote); marker != "" && marker != quote {
		return frozenHeadingQuoteMatches(f.doc, f.text, quote[len(marker):]), nil
	}
	return f.cascade(frozenQuoteCascade[:], quote), nil
}

func (f *frozenQuoteFinder) prepare() error {
	if f.doc == nil {
		return fmt.Errorf("%w: FindQuote wants a document", ErrSchema)
	}
	if !f.prepared {
		f.prepared = true
		if !f.valid {
			f.err = f.doc.Validate()
		}
		if f.err == nil {
			f.text = buildFlattenedText(f.doc, false)
		}
	}
	return f.err
}

func (f *frozenQuoteFinder) withinTextblocks(matches []quoteMatch) []quoteMatch {
	for index, match := range matches {
		if f.insideOneTextblock(match.Range) {
			continue
		}
		inside := slices.Clone(matches[:index])
		for _, rest := range matches[index+1:] {
			if f.insideOneTextblock(rest.Range) {
				inside = append(inside, rest)
			}
		}
		return inside
	}
	return matches
}

func frozenFindHeading(doc *Node, title string, occurrence *int) (Range, error) {
	var matches []Candidate
	pos := 0
	for _, child := range doc.Children {
		end := pos + nodeSize(child)
		if child.Type == "heading" {
			headingText := TextContent(child)
			if headingText == title {
				matches = append(matches, Candidate{
					Range:   Range{From: pos, To: end},
					Context: headingText,
				})
			}
		}
		pos = end
	}
	if len(matches) == 0 {
		return Range{}, headingNotFound(doc, title)
	}
	if occurrence != nil {
		if *occurrence < 0 || *occurrence >= len(matches) {
			return Range{}, headingNotFound(doc, title)
		}
		return matches[*occurrence].Range, nil
	}
	if len(matches) == 1 {
		return matches[0].Range, nil
	}
	return Range{}, &ErrTargetAmbiguous{Target: title, Candidates: matches}
}

func frozenHeadingQuoteMatches(doc *Node, text flattenedText, title string) []quoteMatch {
	if strings.TrimSpace(title) == "" {
		return nil
	}
	var headings []Range
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if node.Type == "heading" {
			headings = append(headings, Range{From: pos + 1, To: end - 1})
		}
		return true
	})
	if len(headings) == 0 {
		return nil
	}
	wholeHeadings := func(candidates []quoteMatch) []quoteMatch {
		var matches []quoteMatch
		for _, match := range candidates {
			index := sort.Search(len(headings), func(index int) bool { return headings[index].To > match.From })
			if index < len(headings) && wholeText(text, match, headings[index]) {
				matches = append(matches, match)
			}
		}
		return matches
	}
	for _, step := range frozenQuoteCascade {
		if matches := wholeHeadings(step(text, title)); len(matches) > 0 {
			return matches
		}
	}
	return nil
}

func frozenListItemQuoteMatches(doc *Node, text flattenedText, item ListItemQuote) []quoteMatch {
	type start struct{ from, end int }
	var starts []start
	walk(doc, func(node *Node, path []int, pos, end int) bool {
		if node.Type != "paragraph" || textblockMarker(doc, node, path).Kind != item.Kind {
			return true
		}
		if item.Checked != nil {
			checked, task := attrsOf[ListItemAttrs](nodeAtPath(doc, path[:len(path)-1]).Attrs.Core).Checked.Get()
			if !task || checked != *item.Checked {
				return true
			}
		}
		starts = append(starts, start{from: pos + 1, end: end - 1})
		return true
	})
	if len(starts) == 0 {
		return nil
	}
	for _, matcher := range frozenQuoteCascade {
		var matches []quoteMatch
		for _, match := range matcher(text, item.Text) {
			for _, s := range starts {
				if match.From == s.from && match.To <= s.end {
					matches = append(matches, match)
					break
				}
			}
		}
		if len(matches) > 0 {
			return matches
		}
	}
	return nil
}

func frozenMarkdownQuoteMatches(text flattenedText, quote string) []quoteMatch {
	rendered, marked := renderedMarkdownQuote(quote)
	if !marked {
		return nil
	}
	matches := normalizedMarkdownQuoteMatches(text, &rendered)
	if unicode.IsSpace(lastRune(quote)) || unicode.IsSpace(lastRune(rendered.value)) {
		return text.throughEndSpace(matches)
	}
	return matches
}
