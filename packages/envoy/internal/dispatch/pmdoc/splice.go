package pmdoc

import (
	"errors"
	"fmt"
)

// Splice returns a copy of d's tree with r replaced by with, using Proof's
// ProseMirror-compatible range-fitting rules. It reads the splice's shape (spliceShape), then
// validates with, the replacement, in that order, and only then fits the replacement into the
// range; the document itself was validated once, when the ValidDocument was made. The
// replacement's validation refuses one holding an element this build may not create yet that d's
// tree does not hold already, judged as a fragment of that tree (refuseUncreatableFragment). The
// zero ValidDocument is a splice whose shape cannot be read.
func (d ValidDocument) Splice(r Range, with *Node) (*Node, error) {
	out, _, err := d.SpliceCut(r, with)
	return out, err
}

// CutRows records the rows a splice cut and shortened, as it built them (SpliceCut): the
// remainders of the rows at its range's start and end, and the empty header row it gives a table
// whose header row it removed, which stands for that header. Each is the row in the returned
// tree, recorded only where it holds fewer cells than the row it stands for held, and nil
// otherwise. Rows copied or inserted whole are not recorded, even when they move into a removed
// row's position. The zero value records no rows.
type CutRows struct {
	start, end, header *Node
}

func (rows CutRows) holds(row *Node) bool {
	return row == rows.start || row == rows.end || row == rows.header
}

// keepRow records in row out, the remainder a splice builds of node, where node is a row: the
// boundary row at its range's start (CutRows.start) or end (CutRows.end). The splice changes out
// no further once it keeps it, so out is recorded only where it holds fewer cells than node, and
// row is nil otherwise (shortenedRow).
func keepRow(row **Node, node, out *Node) {
	if isTableRow(node) {
		*row = shortenedRow(node, out)
	}
}

func shortenedRow(original, out *Node) *Node {
	if out != nil && len(out.Children) < len(original.Children) {
		return out
	}
	return nil
}

func isTableRow(node *Node) bool {
	return node.Type == "table_row" || node.Type == "table_header_row"
}

// SpliceCut is Splice with the rows it cut recorded for PadTables (CutRows). Each fitting attempt
// records the nodes it builds; only a successful attempt supplies the returned CutRows.
func (d ValidDocument) SpliceCut(r Range, with *Node) (*Node, CutRows, error) {
	var cut CutRows
	if err := spliceShape(d.doc, r, with); err != nil {
		return nil, cut, err
	}
	doc := d.doc
	if err := standInWithin(doc, r); err != nil {
		return nil, cut, err
	}
	if err := with.Validate(); err != nil {
		return nil, cut, err
	}
	if err := refuseUncreatableInLayout(with.Children, func() *Node { return doc }, d.layout); err != nil {
		return nil, cut, err
	}
	if r.From == r.To {
		out, err := insertAt(doc, r.From, with, &cut)
		return out, cut, err
	}
	selection, err := selectRange(doc, r)
	if err != nil {
		return nil, cut, err
	}
	if out, ok, err := spliceInlineSelection(doc, selection, r, with); err != nil || ok {
		return out, cut, err
	}
	if out, ok, err := joinAcrossBoundary(doc, selection, r, with, &cut); err != nil || ok {
		return out, cut, err
	}
	out, err := ascend(doc, selection, r, with, &cut)
	return out, cut, err
}

func spliceShape(doc *Node, r Range, with *Node) error {
	if doc == nil || with == nil || doc.Type != "doc" || with.Type != "doc" || r.From > r.To {
		return fmt.Errorf("%w: invalid splice", ErrSchema)
	}
	return nil
}

var ErrTableWidth = errors.New("table row exceeds table width")

// ErrReplacementDoesNotFit is a range replacement that no level of the document can hold where the
// range sits: a code block over the whole text of a table cell, whose only content is inline text.
var ErrReplacementDoesNotFit = errors.New("replacement does not fit document")

// ErrJoinEmptiesTypedBlock is an inline replacement over a range that runs into a typed block's
// text from the text before it, at any depth: ProseMirror's join would pull the rest of that
// block's first textblock out to the open side and leave the typed block with nothing, which its
// content rule refuses. The browser editor drops that block, so the join is refused rather than
// repaired.
var ErrJoinEmptiesTypedBlock = errors.New("the range runs into a typed block from the text before it, and joining them would leave that block empty")

// Boundary is where an insert anchored on a block lands (ValidDocument.BlockBoundary,
// ValidDocument.ListBoundary): Position, between two children of Holder, the block whose children
// the insert joins - the innermost typed block, list item or blockquote holding the anchor, a
// list for list content, or the document (Holder nil); Index, the place among those children
// the inserted blocks take; and Parent, the block whose children hold Holder, the document for a
// Holder at its level (nil with Holder), whose anchor a refusal of the write names where Parent
// admits Holder after its content (OuterOf).
type Boundary struct {
	Position int
	Index    int
	Holder   *Node
	Parent   *Node
	// path is Holder's place in the tree the boundary was read from, the index of each block down
	// to it, and empty for the document (InsertAt).
	path []int
}

// InsertAt is a copy of d's tree in which with's blocks stand among the children of boundary's
// Holder at its Index, where an insert anchored there lands. boundary is one d read
// (BlockBoundary, ListBoundary), and the Holder is found by its place in d's tree, not by its id,
// which a block enclosing it can carry too. Splice validates with as a document of its own, where
// a block that stands only inside its parent - a decision's reading - stands nowhere; InsertAt
// writes with's blocks as the Holder's children, where such a block stands. Whether the Holder's
// content rule holds them there is the caller's to judge (IntroducedContentBreak). The copy is a
// path copy to the Holder, so a sparse document's stand-ins stay what they are, and only the
// top-level blocks the insert changed are validated, as SetBlockBody's are
// (validateChangedTransform). The zero ValidDocument wants a document.
func (d ValidDocument) InsertAt(boundary Boundary, with *Node) (*Node, error) {
	if d.doc == nil {
		return nil, wantsDocument("InsertAt")
	}
	holder := nodeAtPath(d.doc, boundary.path)
	children := make([]*Node, 0, len(holder.Children)+len(with.Children))
	children = append(children, holder.Children[:boundary.Index]...)
	for _, child := range with.Children {
		children = append(children, cloneNode(child))
	}
	children = append(children, holder.Children[boundary.Index:]...)
	var out *Node
	from, to := boundary.Index, boundary.Index+len(with.Children)
	if depth := len(boundary.path); depth == 0 {
		out = copyHolding(d.doc, children)
	} else {
		var parent *Node
		out, parent = pathCopy(d.doc, boundary.path[:depth-1])
		parent.Children[boundary.path[depth-1]] = copyHolding(holder, children)
		from, to = boundary.path[0], boundary.path[0]+1
	}
	changed := make([]int, 0, to-from)
	for index := from; index < to; index++ {
		changed = append(changed, index)
	}
	if err := validateChanged(out, changed...); err != nil {
		return nil, err
	}
	if err := refuseUncreatableIn(out.Children[from:to], func() *Node { return d.doc }, func() []*Node { return out.Children }, d.layout); err != nil {
		return nil, err
	}
	return out, nil
}

// BlockBoundary is the boundary before or after the block containing target among the children
// of that block's own parent, over the tree d validated: the innermost typed block, list item or
// blockquote whose content holds target, or the document where none does. An insert anchored on a
// paragraph of a requirement, an ask or a callout lands in that typed block, beside the
// paragraph; one anchored on a list item's text lands in the item, beside its text; and one
// anchored on a quote's paragraph lands in the quote. One anchored on such a block's own range
// lands beside that block, among its parent's children - a list item's beside its list, since a
// list holds items alone - and one anchored in a table lands after the whole table, whose cells
// hold one paragraph each. The zero ValidDocument wants a document.
func (d ValidDocument) BlockBoundary(target Range, after bool) (Boundary, error) {
	return d.boundary("BlockBoundary", target, after, false)
}

// ListBoundary is BlockBoundary for list content (ListContent), which joins the list its anchor
// stands in: the boundary before or after the item holding target, among the children of that
// item's list, so the content becomes a sibling of the item, or, where target is a list's own
// block, the boundary inside that list before its first item or past its last, rather than beside
// the list, where markdown would write a second list that reads back as one with it. It is the
// same descent as BlockBoundary's, with a list as the parent where BlockBoundary takes the item,
// so a typed block or a quote between the list and target holds the content, as it holds a
// paragraph: list content anchored on a requirement's paragraph inside a list item stays in the
// requirement, and one anchored on a quote's paragraph lands in the quote. Where no list holds
// target inside its parent, ListBoundary is BlockBoundary. The zero ValidDocument wants a
// document.
func (d ValidDocument) ListBoundary(target Range, after bool) (Boundary, error) {
	return d.boundary("ListBoundary", target, after, true)
}

// boundary is BlockBoundary, or ListBoundary where list is true. It goes down the blocks holding
// target, each the first of its parent's children whose range holds it (childBlock), until no
// child of the block holds it or the block holds no children: each parent on the way whose
// children hold target moves the boundary in among them (holdsInsert), so the last is the
// innermost's. For list content, a list the descent stops at, target being that list's own block,
// takes the content as its first or last item.
func (d ValidDocument) boundary(method string, target Range, after, list bool) (Boundary, error) {
	if d.doc == nil {
		return Boundary{}, wantsDocument(method)
	}
	if err := standInWithin(d.doc, target); err != nil {
		return Boundary{}, err
	}
	index, start, end, err := childBlock(d.doc, 0, target)
	if err != nil {
		return Boundary{}, err
	}
	boundary := besideChild(nil, index, start, end, after)
	// path only grows, so a holder path taken from it keeps its elements as the descent goes on.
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

// holdsInsert reports whether node is a parent an insert anchored on one of its children joins:
// a typed block or a blockquote, and a list item for blocks or a list for list content, which
// joins the list rather than the item.
func holdsInsert(node *Node, list bool) bool {
	switch {
	case node.Type == "blockquote":
		return true
	case node.Type == "list_item":
		return !list
	case isList(node):
		return list
	}
	_, typed := typedBlock(node.Type)
	return typed
}

// besideChild is the boundary before or after the child at index of holder, whose range is start
// to end, among holder's children.
func besideChild(holder *Node, index, start, end int, after bool) Boundary {
	if after {
		return Boundary{Position: end, Index: index + 1, Holder: holder}
	}
	return Boundary{Position: start, Index: index, Holder: holder}
}

// insideList is the boundary inside list, before its first item or, where after, past its last.
func insideList(list *Node, content Range, after bool) Boundary {
	if after {
		return Boundary{Position: content.To, Index: len(list.Children), Holder: list}
	}
	return Boundary{Position: content.From, Holder: list}
}

// childBlock is the index and the ProseMirror range of the child of parent holding target, the
// first whose range holds it, where parent's children start at from, over a document its caller
// has validated; with the document as parent and 0 as from, the document-level block holding it.
func childBlock(parent *Node, from int, target Range) (index, start, end int, err error) {
	position := from
	for index, block := range parent.Children {
		end := position + nodeSize(block)
		if target.From >= position && target.To <= end {
			return index, position, end, nil
		}
		position = end
	}
	return 0, 0, 0, ErrTargetNotFound
}

// listAnchorFound is where a list anchor stands: the node, its path and its ProseMirror range.
type listAnchorFound struct {
	node  *Node
	path  []int
	start int
	end   int
}

// listAnchor is the innermost list item or list holding target: the item a moved item stands
// beside, or the list it joins where target is that list's own block (moveListItem). The
// innermost wins, so a block of a nested item answers that item rather than the one holding its
// list, and a nested list's own block answers the nested list. Containers of target are visited
// from the outermost in (walk), so the last of them seen is the innermost. A target in no list
// has none.
func listAnchor(doc *Node, target Range) (listAnchorFound, bool) {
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

func ListContent(fragment *Node) bool {
	if fragment == nil || len(fragment.Children) == 0 {
		return false
	}
	for _, child := range fragment.Children {
		if !isList(child) {
			return false
		}
	}
	return true
}

// BlockIndexes is the index of the document-level block holding target's start and of the one
// holding its end, both by childBlock's rule over the document - the first block whose range
// holds the position - found in one pass over the document's children. A write reads the blocks
// it changed from the two, so it walks the document once rather than once an endpoint. Either
// endpoint lying in no block is ErrTargetNotFound, as a lookup of that endpoint alone gives it,
// and the zero ValidDocument wants a document.
func (d ValidDocument) BlockIndexes(target Range) (first, last int, err error) {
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

// InsertTableRows inserts a pipe-table row fragment beside the row containing target, each of its
// cells taking its column's alignment and its rows padded to the table's width on budget, the
// caller write's. It reports inserted=false when target is outside a table or markdown is not
// exclusively table rows.
func (d ValidDocument) InsertTableRows(target Range, markdown string, after bool, budget *WriteBudget) (*Node, bool, error) {
	doc := d.doc
	if doc == nil {
		return nil, false, wantsDocument("InsertTableRows")
	}
	if err := standInWithin(doc, target); err != nil {
		return nil, false, err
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
	// The rows are parsed on a copy of the budget, which is spent only when they are inserted:
	// markdown that is not rows alone goes to the block path, which parses it again on budget,
	// and the elements and padding it costs are charged once.
	trial := *budget
	rows, supported, err := parseTableRows(markdown, width, &trial)
	if err != nil || !supported {
		return nil, supported, err
	}
	*budget = trial
	alignTableRows(rows, table.Children[0])

	out, outTable := pathCopy(doc, tablePath)
	index := rowIndex
	if after {
		index++
	}
	children := make([]*Node, 0, len(outTable.Children)+len(rows))
	children = append(children, outTable.Children[:index]...)
	children = append(children, rows...)
	children = append(children, outTable.Children[index:]...)
	outTable.Children = children
	if err := validateChanged(out, tablePath[0]); err != nil {
		return nil, true, err
	}
	if err := refuseUncreatableFragment(rows, func() *Node { return doc }); err != nil {
		return nil, true, err
	}
	return out, true, nil
}

// alignTableRows gives every cell of rows, the body rows parseTableRows read, its column's
// alignment: the header cell's above it (INFRA-4345 R20). The parse read them under a synthetic
// header that aligns no column, so each cell held none, the empty ones goldmark pads a short row
// with to the header's width included, while the stored markdown writes each cell under its own
// column's delimiter, which reads it back with that column's alignment. No row holds more cells
// than the header: goldmark cuts every body row at its synthetic header's width, and the parse
// refuses one holding text past it (markWideRows).
func alignTableRows(rows []*Node, header *Node) {
	for _, row := range rows {
		for column, cell := range row.Children {
			core := attrsOf[TableCellAttrs](cell.Attrs.Core)
			core.Alignment = attrsOf[TableCellAttrs](header.Children[column].Attrs.Core).Alignment
			cell.Attrs.Core = core
		}
	}
}

type insertionBoundary struct {
	path  []int
	index int
}

// insertAt applies ProseMirror's point-insertion fitting. Textblock points
// retain inline replacements and split around inserted blocks; other points
// insert at the deepest block-container child boundary that accepts them.
func insertAt(doc *Node, pos int, with *Node, rows *CutRows) (*Node, error) {
	var inline *nodeLocation
	var boundaries []insertionBoundary
	walk(doc, func(node *Node, path []int, start, end int) bool {
		// Only a node whose range holds pos can hold an inline point or a child boundary at pos, so
		// skipping the rest keeps childBoundary, which measures every child, off nodes that cannot.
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
			out, block := pathCopy(doc, inline.path)
			if err := spliceInline(block, Range{From: pos, To: pos}, inline.pos, with.Children[0].Children); err != nil {
				return nil, err
			}
			if err := validateChanged(out, inline.path[0]); err != nil {
				return nil, err
			}
			return out, nil
		}
		selection := spliceSelection{
			first:      *inline,
			last:       *inline,
			parentPath: append([]int(nil), inline.path[:len(inline.path)-1]...),
		}
		return ascend(doc, selection, Range{From: pos, To: pos}, with, rows)
	}

	for index := len(boundaries) - 1; index >= 0; index-- {
		boundary := boundaries[index]
		parent := nodeAtPath(doc, boundary.path)
		replacement, fits := fitReplacement(parent, with, enclosingListItem(doc, boundary.path), parent.Children[:boundary.index])
		if !fits {
			continue
		}
		children := make([]*Node, 0, len(parent.Children)+len(replacement))
		children = append(children, parent.Children[:boundary.index]...)
		children = append(children, replacement...)
		children = append(children, parent.Children[boundary.index:]...)
		candidate := copyHolding(parent, children)
		if err := validateInserted(candidate, boundary.path, boundary.index, len(replacement)); err != nil {
			continue
		}
		return replaceFittedContent(doc, boundary.path, candidate)
	}
	return nil, fmt.Errorf("%w: %w", ErrSchema, ErrReplacementDoesNotFit)
}

// validateInserted is Validate of candidate, the node a point insertion gave count children at
// index, where candidate stands at path in a document validated already. A candidate that is
// the document itself (an empty path) is held to the children the insertion gave it and to the
// document's own rule (validateChanged); any other is one top-level block's own node, and is
// validated whole.
func validateInserted(candidate *Node, path []int, index, count int) error {
	if len(path) > 0 {
		return candidate.Validate()
	}
	inserted := make([]int, 0, count)
	for at := index; at < index+count; at++ {
		inserted = append(inserted, at)
	}
	return validateChanged(candidate, inserted...)
}

// childBoundary is the index of node's child the position pos is the boundary before, and whether
// pos is a boundary between node's children at all. A node that holds no child the tree can reach
// - an opaque node, and a block of a sparse document no edit read - has no such boundary.
func childBoundary(node *Node, nodeStart, pos int) (int, bool) {
	if isOpaqueNode(node) {
		return 0, false
	}
	childPos := nodeStart + boundaryTokens(node.Type)/2
	for index, child := range node.Children {
		if childPos == pos {
			return index, true
		}
		childPos += nodeSize(child)
	}
	return len(node.Children), childPos == pos
}

type spliceSelection struct {
	first      nodeLocation
	last       nodeLocation
	inline     *nodeLocation
	parentPath []int
}

func selectRange(doc *Node, r Range) (spliceSelection, error) {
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

func spliceInlineSelection(doc *Node, selection spliceSelection, r Range, with *Node) (*Node, bool, error) {
	if selection.inline == nil || !inlineDocument(with) {
		return nil, false, nil
	}
	out, block := pathCopy(doc, selection.inline.path)
	if err := spliceInline(block, r, selection.inline.pos, with.Children[0].Children); err != nil {
		return nil, false, err
	}
	if err := validateChanged(out, selection.inline.path[0]); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// ascend fits the replacement into the innermost parent of the range that holds it (fitContent),
// recording in rows what that fit made of the rows it cut.
func ascend(doc *Node, selection spliceSelection, r Range, with *Node, rows *CutRows) (*Node, error) {
	openingItem := enclosingListItem(doc, selection.first.path)
	for path := selection.parentPath; ; path = path[:len(path)-1] {
		candidate, cut, ok, err := fitContent(nodeAtPath(doc, path), selection, path, r, with, openingItem)
		if err != nil {
			return nil, err
		}
		if ok {
			out, err := replaceFittedContent(doc, path, candidate)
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

func sliceBoundaries(parent *Node, selection spliceSelection, path []int, r Range, rows *CutRows) (*Node, *Node, error) {
	before, err := beforeRange(parent, selection.first.path[len(path):], selection.first.pos, r.From, rows)
	if err != nil {
		return nil, nil, err
	}
	after, err := afterRange(parent, selection.last.path[len(path):], selection.last.pos, r.To, rows)
	if err != nil {
		return nil, nil, err
	}
	return before, after, nil
}

// fitContent applies the target parent's permitted Proof content shape, with what it made of the
// rows it cut. fitReplacement fits nothing into a table or a row, so each row that beforeRange or
// afterRange records lies inside the fragments, which combineFragments places whole: each stands
// in the candidate.
func fitContent(parent *Node, selection spliceSelection, path []int, r Range, with, openingItem *Node) (*Node, CutRows, bool, error) {
	var cut CutRows
	before, after, err := sliceBoundaries(parent, selection, path, r, &cut)
	if err != nil {
		return nil, CutRows{}, false, err
	}
	var kept []*Node
	if before != nil {
		kept = before.Children
	}
	replacement, fits := fitReplacement(parent, with, openingItem, kept)
	if !fits {
		return nil, CutRows{}, false, nil
	}
	children, open := combineFragments(before, replacement, after)
	candidate := copyHolding(parent, children)
	if candidate.Type == "doc" && len(candidate.Children) == 0 {
		candidate.Children = []*Node{{Type: "paragraph"}}
	}
	if err := validateFitted(candidate, path, open, len(replacement)); err != nil {
		return nil, CutRows{}, false, nil
	}
	return candidate, cut, true, nil
}

// validateFitted is Validate of candidate, the parent at path whose children a range
// replacement fitted: at the document level the children the fit made - the block its open side
// cut, the replacement's own and the block its close side cut - and the document's own rule,
// every other block being one the document already held, shared by pointer; anywhere else the
// node whole, which one top-level block holds. open is how many of candidate's children came
// from the open side (combineFragments).
func validateFitted(candidate *Node, path []int, open, replaced int) error {
	if len(path) > 0 {
		return candidate.Validate()
	}
	var changed []int
	for index := max(0, open-1); index <= min(len(candidate.Children)-1, open+replaced); index++ {
		changed = append(changed, index)
	}
	return validateChanged(candidate, changed...)
}

// combineFragments is the children of a fitted parent - the open side's, the replacement's and
// the close side's - and how many of them the open side gave, which is where the replacement
// stands among them (validateFitted).
func combineFragments(before *Node, replacement []*Node, after *Node) ([]*Node, int) {
	var children []*Node
	if before != nil {
		children = append(children, before.Children...)
	}
	open := len(children)
	children = append(children, replacement...)
	if after != nil {
		children = append(children, after.Children...)
	}
	return children, open
}

func replaceFittedContent(doc *Node, path []int, candidate *Node) (*Node, error) {
	if len(path) == 0 {
		return candidate, nil
	}
	out, parent := pathCopy(doc, path[:len(path)-1])
	parent.Children[path[len(path)-1]] = candidate
	if err := validateChanged(out, path[0]); err != nil {
		return nil, err
	}
	return out, nil
}

type nodeLocation struct {
	path []int
	pos  int
	end  int
}

func isTextblock(nodeType string) bool {
	switch nodeType {
	case "paragraph", "heading", "code_block":
		return true
	default:
		return false
	}
}

func commonParentPath(left, right []int) []int {
	limit := len(left)
	if len(right) < limit {
		limit = len(right)
	}
	index := 0
	for index < limit && left[index] == right[index] {
		index++
	}
	return append([]int(nil), left[:index]...)
}

func samePath(left, right []int) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func nodeAtPath(node *Node, path []int) *Node {
	for _, index := range path {
		node = node.Children[index]
	}
	return node
}

func enclosingListItem(doc *Node, path []int) *Node {
	for depth := len(path); depth > 0; depth-- {
		node := nodeAtPath(doc, path[:depth])
		if node.Type == "list_item" {
			return node
		}
	}
	return nil
}

func replaceNodeAtPath(root *Node, path []int, replacement *Node) {
	parent := nodeAtPath(root, path[:len(path)-1])
	parent.Children[path[len(path)-1]] = replacement
}

// joinAcrossBoundary applies ProseMirror's close rule when an inline range
// spans distinct textblocks.
func joinAcrossBoundary(doc *Node, selection spliceSelection, r Range, with *Node, rows *CutRows) (*Node, bool, error) {
	if !inlineDocument(with) || samePath(selection.first.path, selection.last.path) {
		return nil, false, nil
	}
	leftPath := selection.first.path[len(selection.parentPath):]
	rightPath := selection.last.path[len(selection.parentPath):]
	if len(leftPath) == 0 || len(rightPath) == 0 {
		return nil, false, nil
	}
	mergedTextblock, ok, err := buildMergedTextblock(doc, selection, r, with)
	if err != nil || !ok {
		return nil, ok, err
	}
	return joinSiblingsAtBoundary(doc, selection.parentPath, leftPath, rightPath, mergedTextblock, rows)
}

// buildMergedTextblock forms the ProseMirror close node: the open (left)
// textblock's type and pre-cut content, the replacement, and the close
// (right) textblock's post-cut content. Joining requires matching types or
// equal attrs, mirroring Fragment.append's compatibility check.
func buildMergedTextblock(doc *Node, selection spliceSelection, r Range, with *Node) (*Node, bool, error) {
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

// joinSiblingsAtBoundary replaces the shared parent's open/close child range
// with the merged node, followed by the close side's unconsumed remaining
// children re-emitted as siblings (ProseMirror never drops content past the
// close boundary that the selection did not cover). It records in rows what it made of the rows it
// cut, once the join stands: a parent that is a row holds both ends, and the join writes it again.
func joinSiblingsAtBoundary(doc *Node, parentPath, leftPath, rightPath []int, mergedTextblock *Node, rows *CutRows) (*Node, bool, error) {
	var cut CutRows
	parent := nodeAtPath(doc, parentPath)
	leftIndex, rightIndex := leftPath[0], rightPath[0]
	merged, ok := closeOpenSide(parent.Children[leftIndex], leftPath[1:], mergedTextblock, &cut)
	if !ok {
		return nil, false, nil
	}
	closeRemainder := closeSideRemainder(parent.Children[rightIndex], rightPath[1:], &cut)
	if holdsEmptyTypedBlock(closeRemainder) {
		return nil, false, fmt.Errorf("%w: %w", ErrSchema, ErrJoinEmptiesTypedBlock)
	}
	out, outParent := pathCopy(doc, parentPath)
	children := append([]*Node{}, outParent.Children[:leftIndex]...)
	children = append(children, merged)
	if closeRemainder != nil {
		children = append(children, closeRemainder)
	}
	children = append(children, outParent.Children[rightIndex+1:]...)
	outParent.Children = children
	keepRow(&cut.start, parent, outParent)
	keepRow(&cut.end, parent, outParent)
	if err := validateJoined(out, parentPath, leftIndex, closeRemainder != nil); err != nil {
		return nil, false, err
	}
	*rows = cut
	return out, true, nil
}

// validateJoined is Validate of out, the document a join across a boundary made: where the
// parent it joined in is the document itself, the nodes it wrote there - the merged node and
// the close side's remainder - and anywhere else the top-level block that parent stands in.
// Every other block is one the document already held, shared by pointer.
func validateJoined(out *Node, parentPath []int, leftIndex int, remainder bool) error {
	if len(parentPath) > 0 {
		return validateChanged(out, parentPath[0])
	}
	if remainder {
		return validateChanged(out, leftIndex, leftIndex+1)
	}
	return validateChanged(out, leftIndex)
}

func holdsEmptyTypedBlock(node *Node) bool {
	found := false
	Walk(node, func(child *Node) bool {
		_, typed := typedBlock(child.Type)
		found = typed && len(child.Children) == 0
		return !found
	})
	return found
}

func closeOpenSide(node *Node, path []int, replacement *Node, rows *CutRows) (*Node, bool) {
	if len(path) == 0 {
		return cloneNode(replacement), true
	}
	index := path[0]
	if index >= len(node.Children) {
		return nil, false
	}
	child, ok := closeOpenSide(node.Children[index], path[1:], replacement, rows)
	if !ok {
		return nil, false
	}
	children := append(make([]*Node, 0, index+1), node.Children[:index]...)
	out := copyHolding(node, append(children, child))
	keepRow(&rows.start, node, out)
	return out, true
}

func closeSideRemainder(node *Node, path []int, rows *CutRows) *Node {
	if len(path) == 0 {
		return nil
	}
	index := path[0]
	if index >= len(node.Children) {
		return nil
	}
	child := closeSideRemainder(node.Children[index], path[1:], rows)
	rest := node.Children[index+1:]
	children := make([]*Node, 0, len(rest)+1)
	if child != nil {
		children = append(children, child)
	}
	out := copyHolding(node, append(children, rest...))
	if out = normalizeCut(out, node, rows); out != nil {
		keepRow(&rows.end, node, out)
	}
	return out
}

func beforeRange(node *Node, path []int, textblockStart, cut int, rows *CutRows) (*Node, error) {
	if len(path) == 0 {
		if cut == textblockStart {
			return nil, nil
		}
		children, err := inlineRange(node, textblockStart, textblockStart+1, cut)
		if err != nil || len(children) == 0 {
			return nil, err
		}
		return copyHolding(node, children), nil
	}
	index := path[0]
	child, err := beforeRange(node.Children[index], path[1:], textblockStart, cut, rows)
	if err != nil {
		return nil, err
	}
	if index == 0 && child == nil {
		return nil, nil
	}
	children := append(make([]*Node, 0, index+1), node.Children[:index]...)
	if child != nil {
		children = append(children, child)
	}
	out := normalizeCut(copyHolding(node, children), node, rows)
	keepRow(&rows.start, node, out)
	return out, nil
}

func afterRange(node *Node, path []int, textblockStart, cut int, rows *CutRows) (*Node, error) {
	if len(path) == 0 {
		if cut == textblockStart+nodeSize(node) {
			return nil, nil
		}
		children, err := inlineRange(node, textblockStart, cut, textblockStart+nodeSize(node)-1)
		if err != nil || len(children) == 0 {
			return nil, err
		}
		return copyHolding(node, children), nil
	}
	index := path[0]
	child, err := afterRange(node.Children[index], path[1:], textblockStart, cut, rows)
	if err != nil {
		return nil, err
	}
	rest := node.Children[index+1:]
	if child == nil && len(rest) == 0 {
		return nil, nil
	}
	children := make([]*Node, 0, len(rest)+1)
	if child != nil {
		children = append(children, child)
	}
	out := normalizeCut(copyHolding(node, append(children, rest...)), node, rows)
	keepRow(&rows.end, node, out)
	return out, nil
}

// EmptyDocument reports whether doc holds nothing but the one empty paragraph a document with no
// content holds (Parse of empty markdown, DeleteBlock of its last block).
func EmptyDocument(doc *Node) bool {
	return len(doc.Children) == 1 && doc.Children[0].Type == "paragraph" && len(doc.Children[0].Children) == 0
}

// fitReplacement is with's blocks as parent holds them, where they land after kept, the children
// of parent the splice keeps ahead of them: an insert's are the children before its boundary, and
// a range replacement's the fragment of parent before the range (sliceBoundaries). It reports
// false where parent holds no such blocks, so the fit climbs to the parent above.
func fitReplacement(parent, with, openingListItem *Node, kept []*Node) ([]*Node, bool) {
	var source []*Node
	if !EmptyDocument(with) {
		source = make([]*Node, 0, len(with.Children))
		for _, node := range with.Children {
			source = append(source, cloneNode(node))
		}
	}
	switch parent.Type {
	case "doc", "blockquote", "footnote_definition":
		return source, true
	case "bullet_list", "ordered_list":
		if len(source) == 1 && source[0].Type == parent.Type {
			return source[0].Children, true
		}
		items := make([]*Node, 0, len(source))
		for _, node := range source {
			if node.Type == "list_item" {
				items = append(items, node)
				continue
			}
			item := &Node{Type: "list_item", Attrs: listItemAttrs(openingListItem)}
			if node.Type == "paragraph" {
				item.Children = []*Node{node}
			} else {
				item.Children = []*Node{{Type: "paragraph"}, node}
			}
			items = append(items, item)
		}
		return items, true
	case "list_item":
		// A list item opens with its text, a paragraph, and holds any block after it (paragraph
		// block*). Blocks that land after that text, which kept opens with, are written as they
		// are: an empty paragraph ahead of them would stand between the text and them, written
		// as a line of indentation alone that a read of the markdown drops. Only blocks that open
		// the item need a paragraph ahead of a first block that is none.
		if len(source) == 0 || source[0].Type == "paragraph" || len(kept) > 0 && kept[0].Type == "paragraph" {
			return source, true
		}
		return append([]*Node{{Type: "paragraph"}}, source...), true
	default:
		// A typed block takes the replacement as it is, and fitContent's Validate applies the
		// block's content rule, which for an ask admits any block (validateTypedBlock), so a fit
		// never climbs out of a typed block to replace it, as ProseMirror fits one into a callout.
		// The one exception is a replacement holding exactly one block of the typed block's own
		// type under its id, at any depth: that is the block rewritten (the same id, new text), so
		// the fit climbs and the rewrite replaces the block, with the replacement's other blocks,
		// and any it sits inside, where they stand, instead of nesting inside it under the same id.
		// A block of the type under another id, or a minted one, is a different block and stays
		// inside.
		if _, typed := typedBlock(parent.Type); typed {
			if RewritesBlock(source, parent) {
				return nil, false
			}
			return source, true
		}
		return nil, false
	}
}

func RewritesBlock(source []*Node, block *Node) bool {
	rewrites := 0
	for _, node := range source {
		Walk(node, func(child *Node) bool {
			if child.Type == block.Type && equalAttr(child.Attrs.BlockID, block.Attrs.BlockID) {
				rewrites++
			}
			return rewrites < 2
		})
	}
	return rewrites == 1
}

func listItemAttrs(item *Node) Attrs {
	if item != nil {
		return cloneAttrs(item.Attrs)
	}
	core := tightListItemCore
	core.Checked = Attr[bool]{}
	return Attrs{Core: core}
}

// normalizeCut is out, which a splice built from original by cutting it, as the content rules
// hold it: nil for a quote, list, footnote definition, list item, table, body row or cell left
// with nothing, and a list item that lost its opening paragraph given an empty one. A table that
// lost its header row gets an empty one, which stands for the header row the splice removed: it
// is that row with its cells cut away, and rows records it. Only out itself is read. Its children
// are whole nodes it kept, which stay as they were, an empty body row among them, and the one child
// built along the cut, which was normalized as it was built.
func normalizeCut(out, original *Node, rows *CutRows) *Node {
	switch out.Type {
	case "blockquote", "bullet_list", "ordered_list", "footnote_definition", "table_row", "table_cell", "table_header":
		if len(out.Children) == 0 {
			return nil
		}
	case "list_item":
		if len(out.Children) == 0 {
			return nil
		}
		if out.Children[0].Type != "paragraph" {
			out.Children = append([]*Node{{Type: "paragraph"}}, out.Children...)
		}
	case "table":
		if len(out.Children) == 0 {
			return nil
		}
		if out.Children[0].Type != "table_header_row" {
			header := &Node{Type: "table_header_row"}
			out.Children = append([]*Node{header}, out.Children...)
			rows.header = shortenedRow(original.Children[0], header)
		}
	}
	return out
}

func inlineRange(block *Node, blockStart, from, to int) ([]*Node, error) {
	if from < blockStart+1 || to > blockStart+nodeSize(block)-1 || from > to {
		return nil, fmt.Errorf("%w: inline range is outside %s", ErrSchema, block.Type)
	}
	var children []*Node
	position := blockStart + 1
	for _, child := range block.Children {
		end := position + nodeSize(child)
		if to <= position {
			break
		}
		if from >= end {
			position = end
			continue
		}
		if child.Type == "text" {
			start := max(from, position) - position
			stop := min(to, end) - position
			text, err := slice16(child.Text, start, stop)
			if err != nil {
				return nil, err
			}
			appendText(&children, text, child.Marks)
		} else {
			if from > position || to < end {
				return nil, fmt.Errorf("%w: splice partially selects inline leaf", ErrSchema)
			}
			appendInline(&children, []*Node{cloneNode(child)})
		}
		position = end
	}
	return children, nil
}

func inlineDocument(doc *Node) bool {
	if len(doc.Children) != 1 || doc.Children[0].Type != "paragraph" {
		return false
	}
	for _, child := range doc.Children[0].Children {
		if child.Type != "text" && !isLeafNodeType(child.Type) {
			return false
		}
	}
	return true
}

func spliceInline(block *Node, r Range, blockStart int, replacement []*Node) error {
	position := blockStart + 1
	children := make([]*Node, 0, len(block.Children)+len(replacement))
	inserted := false
	for _, child := range block.Children {
		size := nodeSize(child)
		end := position + size
		if !inserted && r.From == r.To && r.From == position {
			for _, node := range replacement {
				appendInline(&children, []*Node{cloneNode(node)})
			}
			inserted = true
		}
		if r.To <= position || r.From >= end {
			appendInline(&children, []*Node{cloneNode(child)})
			position = end
			continue
		}
		if child.Type == "text" {
			if r.From > position {
				text, err := slice16(child.Text, 0, r.From-position)
				if err != nil {
					return err
				}
				appendText(&children, text, child.Marks)
			}
			if !inserted {
				for _, node := range replacement {
					appendInline(&children, []*Node{cloneNode(node)})
				}
				inserted = true
			}
			if r.To < end {
				text, err := slice16(child.Text, r.To-position, size)
				if err != nil {
					return err
				}
				appendText(&children, text, child.Marks)
			}
		} else {
			if r.From > position || r.To < end {
				return fmt.Errorf("%w: splice partially selects inline leaf", ErrSchema)
			}
			if !inserted {
				for _, node := range replacement {
					appendInline(&children, []*Node{cloneNode(node)})
				}
				inserted = true
			}
		}
		position = end
	}
	if !inserted && r.From == r.To && r.From == position {
		for _, node := range replacement {
			appendInline(&children, []*Node{cloneNode(node)})
		}
		inserted = true
	}
	if !inserted {
		return ErrTargetNotFound
	}
	block.Children = children
	return nil
}

func cloneNode(node *Node) *Node {
	if node == nil {
		return nil
	}
	out := &Node{Type: node.Type, Attrs: cloneAttrs(node.Attrs), Text: node.Text, Marks: cloneMarks(node.Marks)}
	for _, child := range node.Children {
		out.Children = append(out.Children, cloneNode(child))
	}
	return out
}

func cloneMarks(marks []Mark) []Mark {
	if len(marks) == 0 {
		return nil
	}
	out := make([]Mark, len(marks))
	for index, mark := range marks {
		out[index] = Mark{Type: mark.Type, Attrs: cloneMarkAttrs(mark.Attrs)}
	}
	return out
}
