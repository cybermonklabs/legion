package pmdoc

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

type MarkerKind string

const (
	MarkerNone    MarkerKind = ""
	MarkerHeading MarkerKind = "heading"
	MarkerOrdered MarkerKind = "ordered list"
	MarkerBullet  MarkerKind = "bullet list"
)

type BlockMarker struct {
	Kind   MarkerKind
	Level  int
	Number int
	Other  bool
}

func (m BlockMarker) Markdown() string {
	switch m.Kind {
	case MarkerHeading:
		return strings.Repeat("#", max(m.Level, 1)) + " "
	case MarkerOrdered:
		return listItemMarker(true, m.Number, m.Other)
	case MarkerBullet:
		return listItemMarker(false, 0, m.Other)
	default:
		return ""
	}
}

var (
	leadingHeadingMarker = regexp.MustCompile(`^[ \t]*(#{1,6})[ \t]+`)
	leadingOrderedMarker = regexp.MustCompile(`^[ \t]*[0-9]{1,9}[.)][ \t]+`)
	leadingBulletMarker  = regexp.MustCompile(`^[ \t]*[-*+][ \t]+`)
)

func LeadingBlockMarker(markdown string) (BlockMarker, int) {
	if match := leadingHeadingMarker.FindStringSubmatch(markdown); match != nil {
		return BlockMarker{Kind: MarkerHeading, Level: len(match[1])}, len(match[0])
	}
	if match := leadingOrderedMarker.FindString(markdown); match != "" {
		return BlockMarker{Kind: MarkerOrdered}, len(match)
	}
	if match := leadingBulletMarker.FindString(markdown); match != "" {
		return BlockMarker{Kind: MarkerBullet}, len(match)
	}
	return BlockMarker{}, 0
}

func markerAt(doc *Node, position int) (BlockMarker, int, bool) {
	var marker BlockMarker
	depth := 0
	found := false
	walk(doc, func(node *Node, path []int, pos, _ int) bool {
		if !isTextblock(node.Type) || pos+1 != position {
			return true
		}
		found = true
		depth = len(path)
		marker = textblockMarker(doc, node, path)
		return false
	})
	return marker, depth, found
}

func HeadingLevel(node *Node) int {
	return IntOr(attrsOf[HeadingAttrs](node.Attrs.Core).Level, 1)
}

func textblockMarker(doc, node *Node, path []int) BlockMarker {
	if node.Type == "heading" {
		return BlockMarker{Kind: MarkerHeading, Level: HeadingLevel(node)}
	}
	if node.Type != "paragraph" {
		return BlockMarker{}
	}
	if len(path) < 2 || path[len(path)-1] != 0 {
		return BlockMarker{}
	}
	if nodeAtPath(doc, path[:len(path)-1]).Type != "list_item" {
		return BlockMarker{}
	}
	item := path[len(path)-2]
	list := nodeAtPath(doc, path[:len(path)-2])
	other := otherListMarkers(nodeAtPath(doc, path[:len(path)-3]).Children)[path[len(path)-3]]
	switch list.Type {
	case "ordered_list":
		start := IntOr(attrsOf[OrderedListAttrs](list.Attrs.Core).Order, 1)
		return BlockMarker{Kind: MarkerOrdered, Number: orderedListNumber(start, item), Other: other}
	case "bullet_list":
		return BlockMarker{Kind: MarkerBullet, Other: other}
	}
	return BlockMarker{}
}

type TextblockAt struct {
	Node      *Node
	Ancestors []*Node
	Content   Range
}

func ContainingTextblock(doc *Node, position int) (TextblockAt, bool) {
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

type BlockSpan struct {
	Node    *Node
	Content Range
}

func TextblocksForRanges(tree *Node, ranges []Range) [][]BlockSpan {
	blocks := make([][]BlockSpan, len(ranges))
	if tree == nil || len(ranges) == 0 {
		return blocks
	}
	order := rangesByStart(ranges)
	started := 0
	var open []int
	walk(tree, func(node *Node, _ []int, pos, end int) bool {
		if !isTextblock(node.Type) {
			return true
		}
		span := BlockSpan{Node: node, Content: Range{From: pos + 1, To: end - 1}}
		for started < len(order) && ranges[order[started]].From <= span.Content.To {
			open = append(open, order[started])
			started++
		}
		kept := open[:0]
		for _, index := range open {
			r := ranges[index]
			switch {
			case span.Content.From <= r.From && r.To <= span.Content.To:
				blocks[index] = []BlockSpan{span}
				continue
			case span.Content.From < r.To && r.From < span.Content.To:
				blocks[index] = append(blocks[index], span)
			case r.To <= span.Content.From:
				continue
			}
			kept = append(kept, index)
		}
		open = kept
		return true
	})
	return blocks
}

func BlockSpansOf(tree *Node, want map[*Node]struct{}) map[*Node]BlockSpan {
	spans := make(map[*Node]BlockSpan, len(want))
	if tree == nil || len(want) == 0 {
		return spans
	}
	walk(tree, func(node *Node, _ []int, pos, end int) bool {
		if _, wanted := want[node]; wanted {
			spans[node] = BlockSpan{Node: node, Content: Range{From: pos + 1, To: end - 1}}
		}
		return true
	})
	return spans
}

func BlockIDSpans(tree *Node, ids map[string]struct{}) map[string][]Range {
	spans := make(map[string][]Range, len(ids))
	walk(tree, func(node *Node, _ []int, pos, end int) bool {
		id, carried := node.Attrs.BlockID.Get()
		if _, wanted := ids[id]; carried && wanted {
			spans[id] = append(spans[id], Range{From: pos + 1, To: end - 1})
		}
		return true
	})
	return spans
}

func (at TextblockAt) OneLine() bool {
	parent := at.Ancestors[0]
	return at.Node.Type == "heading" || parent.Type == "table_cell" || parent.Type == "table_header"
}

// SetHeadingLevel sets the level of the heading whose text starts at position. It validates only
// the top-level block the change copied, and takes d's unread blocks from d's layout. A position
// inside a block no edit read is refused with ErrStandIn.
func (d ValidDocument) SetHeadingLevel(position, level int) (*Node, error) {
	if d.doc == nil {
		return nil, wantsDocument("SetHeadingLevel")
	}
	return setHeadingLevel(d.doc, position, level, d.validateChanged)
}

func setHeadingLevel(doc *Node, position, level int, validate func(*Node) error) (*Node, error) {
	var target []int
	found := false
	index, err := walkBlockAt(doc, position, func(_, node *Node, path []int, pos int) bool {
		if node.Type != "heading" || pos+1 != position {
			return true
		}
		target, found = slices.Clone(path), true
		return false
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%w: heading at position %d", ErrTargetNotFound, position)
	}
	out, heading := pathCopy(doc, append([]int{index}, target...))
	attrs := attrsOf[HeadingAttrs](heading.Attrs.Core)
	attrs.Level = Some(float64(level))
	heading.Attrs.Core = attrs
	heading.Attrs = heading.Attrs.withoutCarried("level")
	if err := validate(out); err != nil {
		return nil, err
	}
	return out, nil
}

func walkBlockAt(doc *Node, position int, visit func(block, node *Node, path []int, pos int) bool) (int, error) {
	index, start, found := topLevelAround(doc, position)
	if !found {
		return -1, nil
	}
	block := doc.Children[index]
	if block.unfilled() {
		return -1, fmt.Errorf("%w: position %d lies inside block %d, which this edit did not read", ErrStandIn, position, block.standInIndex())
	}
	walk(block, func(node *Node, path []int, pos, _ int) bool {
		return visit(block, node, path, start+pos)
	})
	return index, nil
}

func topLevelAround(doc *Node, position int) (index, start int, found bool) {
	if doc == nil {
		return 0, 0, false
	}
	pos := 0
	for index, child := range doc.Children {
		end := pos + nodeSize(child)
		if pos < position && position < end {
			return index, pos, true
		}
		pos = end
	}
	return 0, 0, false
}

func HeadingMarker(quote string) string {
	marker := atxHeadingMarker.FindString(quote)
	if marker == quote {
		return ""
	}
	return marker
}

var unbalancedInlineDelimiters = []string{"**", "`"}

func UnbalancedInlineMark(quote string) (string, bool) {
	for _, delimiter := range unbalancedInlineDelimiters {
		if countUnescaped(quote, delimiter)%2 == 1 {
			return delimiter, true
		}
	}
	return "", false
}

func countUnescaped(text, delimiter string) int {
	count := 0
	for index := 0; index < len(text); {
		if text[index] == '\\' {
			index += 2
			continue
		}
		if strings.HasPrefix(text[index:], delimiter) {
			count++
			index += len(delimiter)
			continue
		}
		index++
	}
	return count
}
