package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

const maxMultiblockUnits = 240

func MultiblockRange(doc *Node, r Range) (Range, bool) {
	var blocks []Range
	units := 0
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if !isTextblock(node.Type) {
			return true
		}
		from, to := pos+1, end-2
		if r.To <= from || r.From >= to {
			return true
		}
		blocks = append(blocks, Range{From: from, To: end - 1})
		units += max(to-from, 0)
		return len(blocks) <= 2
	})
	if len(blocks) != 2 || units > maxMultiblockUnits {
		return Range{}, false
	}
	return Range{From: blocks[0].From, To: blocks[1].To}, true
}

// QuoteSourcePoint locates a boundary within an identified textblock or block leaf.
type QuoteSourcePoint struct {
	BlockID string
	Offset  int
}

type quoteNode struct {
	depth int
	kind  string
	id    string
	text  strings.Builder
	attrs []string
	marks [][]string
}

// VerifyQuoteSourceRange compares the browser's fingerprint with the text range
// or table rectangle at the same block-relative positions in the current document.
func (d ValidDocument) VerifyQuoteSourceRange(start, end QuoteSourcePoint, digest string, tableCells bool) error {
	if d.doc == nil {
		return wantsDocument("VerifyQuoteSourceRange")
	}
	ids := make(map[string]bool)
	var first, last nodeLocation
	var sizes []int
	measure(d.doc, &sizes)
	walkNode(d.doc, nil, 0, sizes, 0, func(node *Node, path []int, pos, stop int) bool {
		id := node.ID()
		if id == "" || isInlineNodeType(node.Type) {
			return true
		}
		_, duplicate := ids[id]
		ids[id] = duplicate
		if id == start.BlockID {
			first = nodeLocation{path: slices.Clone(path), pos: pos, end: stop}
		}
		if id == end.BlockID {
			last = nodeLocation{path: slices.Clone(path), pos: pos, end: stop}
		}
		return true
	})
	if first.path == nil || last.path == nil || ids[start.BlockID] || ids[end.BlockID] {
		return ErrTargetNotFound
	}
	var extents []Range
	if tableCells {
		if start.Offset != 0 || end.Offset != 0 {
			return ErrTargetNotFound
		}
		extents = quoteTableIntervals(d.doc, first, last)
	} else {
		from := quoteSourcePosition(nodeAtPath(d.doc, first.path), first.pos, first.end, start.Offset, false)
		to := quoteSourcePosition(nodeAtPath(d.doc, last.path), last.pos, last.end, end.Offset, true)
		if from >= 0 && from < to {
			extents = []Range{{From: from, To: to}}
		}
	}
	if len(extents) == 0 {
		return ErrTargetNotFound
	}
	var fragment []*quoteNode
	hasContent := false
	_, verified := walkNode(d.doc, nil, 0, sizes, 0, func(node *Node, path []int, pos, stop int) bool {
		for len(extents) > 0 && extents[0].To <= pos {
			extents = extents[1:]
		}
		if len(path) == 0 || len(extents) == 0 || stop <= extents[0].From {
			return true
		}
		if ids[node.ID()] {
			return false
		}
		depth := len(path) - 1
		marks := quoteFormatting(node)
		var selected string
		switch node.Type {
		case "text":
			part, err := slice16(node.Text, max(0, extents[0].From-pos), min(stop, extents[0].To)-pos)
			if err != nil {
				return false
			}
			selected = nulAsReplacement(part)
			hasContent = hasContent || strings.TrimSpace(selected) != ""
			if len(fragment) != 0 {
				last := fragment[len(fragment)-1]
				if last.kind == "text" && last.depth == depth && slices.EqualFunc(last.marks, marks, slices.Equal[[]string]) {
					last.text.WriteString(selected)
					return true
				}
			}
		case "image", "hr", "html", "footnote_reference":
			hasContent = true
		}
		var parent *Node
		if node.Type == "list_item" {
			parent = nodeAtPath(d.doc, path[:depth])
		}
		entry := &quoteNode{depth: depth, kind: node.Type, id: node.ID(), attrs: quoteAttributes(node, parent, path[depth]), marks: marks}
		entry.text.WriteString(selected)
		fragment = append(fragment, entry)
		return true
	})
	if !verified || !hasContent {
		return ErrTargetNotFound
	}
	// The browser writes the same UTF-8 JSON tuples and trailing newline.
	nodes := make([][6]any, 0, len(fragment))
	for _, node := range fragment {
		nodes = append(nodes, [6]any{node.depth, node.kind, node.id, node.text.String(), node.attrs, node.marks})
	}
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode([3]any{[2]any{start.BlockID, start.Offset}, [2]any{end.BlockID, end.Offset}, nodes}); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return ErrTargetNotFound
	}
	return nil
}

func quoteSourcePosition(node *Node, pos, stop, offset int, end bool) int {
	switch {
	case isTextblock(node.Type) || node.Type == "frontmatter":
		size := stop - pos - 2
		if offset >= 0 && offset <= size && (end && offset > 0 || !end && offset < size) {
			return pos + 1 + offset
		}
	case isLeafNodeType(node.Type):
		if !end && offset == 0 || end && offset == 1 {
			return pos + offset
		}
	}
	return -1
}

func quoteTableIntervals(doc *Node, first, last nodeLocation) []Range {
	firstDepth, lastDepth := len(first.path), len(last.path)
	if firstDepth < 2 || lastDepth < 2 || first.pos > last.pos {
		return nil
	}
	tablePath := first.path[:firstDepth-2]
	if !samePath(tablePath, last.path[:lastDepth-2]) {
		return nil
	}
	table := nodeAtPath(doc, tablePath)
	if table.Type != "table" {
		return nil
	}
	firstCell, lastCell := nodeAtPath(doc, first.path), nodeAtPath(doc, last.path)
	locations := make(map[*Node]Range)
	walk(table, func(node *Node, path []int, pos, end int) bool {
		if len(path) == 2 {
			locations[node] = Range{From: pos, To: end}
		}
		return true
	})
	base := first.pos - locations[firstCell].From
	grid, _ := (&renderer{spanBudget: maxSpanCells}).tableGrid(table)
	top, left, bottom, right := len(grid), -1, -1, -1
	for r, row := range grid {
		for c, cell := range row {
			if cell != firstCell && cell != lastCell {
				continue
			}
			attrs, _ := cell.Attrs.Core.(TableCellAttrs)
			if left < 0 {
				left = c
			}
			top, left = min(top, r), min(left, c)
			bottom = max(bottom, r+min(len(grid)-r, max(1, IntOr(attrs.Rowspan, 1))))
			right = max(right, c+min(maxColspan, max(1, IntOr(attrs.Colspan, 1))))
		}
	}
	var intervals []Range
	for r := top; r < bottom; r++ {
		for c := left; c < min(right, len(grid[r])); c++ {
			if located, ok := locations[grid[r][c]]; ok {
				intervals = append(intervals, Range{From: base + located.From, To: base + located.To})
			}
		}
	}
	return intervals
}

func quoteAttributes(node, parent *Node, index int) []string {
	switch node.Type {
	case "heading":
		attrs, _ := node.Attrs.Core.(HeadingAttrs)
		return []string{strconv.FormatFloat(attrs.Level.Or(1), 'f', -1, 64)}
	case "code_block":
		attrs, _ := node.Attrs.Core.(CodeBlockAttrs)
		return []string{attrs.Language.Value()}
	case "image":
		attrs, _ := node.Attrs.Core.(ImageAttrs)
		return []string{attrs.Src.Value(), attrs.Alt.Value(), attrs.Title.Value()}
	case "hardbreak":
		attrs, _ := node.Attrs.Core.(HardbreakAttrs)
		return []string{strconv.FormatBool(attrs.IsInline.Value())}
	case "html":
		attrs, _ := node.Attrs.Core.(HTMLAttrs)
		return []string{attrs.Value.Value()}
	case "list_item":
		attrs, _ := node.Attrs.Core.(ListItemAttrs)
		checked, ordinal := "", ""
		if value, ok := attrs.Checked.Get(); ok {
			checked = strconv.FormatBool(value)
		}
		if parent.Type == "ordered_list" {
			list, _ := parent.Attrs.Core.(OrderedListAttrs)
			ordinal = strconv.FormatFloat(list.Order.Or(1)+float64(index), 'f', -1, 64)
		}
		return []string{checked, ordinal}
	case "table_cell", "table_header":
		attrs, _ := node.Attrs.Core.(TableCellAttrs)
		return []string{strconv.FormatFloat(attrs.Colspan.Or(1), 'f', -1, 64), strconv.FormatFloat(attrs.Rowspan.Or(1), 'f', -1, 64), attrs.Alignment.Or("none")}
	case "footnote_definition", "footnote_reference":
		attrs, _ := node.Attrs.Core.(FootnoteAttrs)
		return []string{attrs.Label.Value()}
	default:
		return nil
	}
}

func quoteFormatting(node *Node) [][]string {
	var marks [][]string
	for _, mark := range node.Marks {
		if !renderedMarkTypes[mark.Type] {
			continue
		}
		if mark.Type == "link" {
			target := markLinkTarget(mark)
			marks = append(marks, []string{mark.Type, target.href, target.title})
		} else {
			marks = append(marks, []string{mark.Type})
		}
	}
	slices.SortFunc(marks, func(left, right []string) int { return strings.Compare(left[0], right[0]) })
	return marks
}
