package pmdoc

import (
	"fmt"
	"regexp"
	"strings"
)

type MarkerKind string

const (
	MarkerNone    MarkerKind = ""
	MarkerHeading MarkerKind = "heading"
	MarkerOrdered MarkerKind = "ordered list"
	MarkerBullet  MarkerKind = "bullet list"
)

// BlockMarker is one block marker. Level carries a heading's level; Number carries an ordered
// item's own number, the one the renderer writes before its text; Other reports a list item
// written with its list kind's other marker (`*`, `)`), as a list beside a list of its kind is
// (otherListMarkers).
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

// LeadingBlockMarker reports the block marker markdown opens with and how many bytes of markdown
// it spans, so a caller can tell the marker apart from the text that follows it. Leading spaces
// belong to the marker: a nested item's replacement carries the indent its level renders with.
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

// MarkerAt returns the marker of the textblock whose own text begins at position, and reports
// false anywhere else. Only a replacement landing where the renderer has just written a marker
// can repeat it; one landing mid-block is ordinary text.
func MarkerAt(doc *Node, position int) (BlockMarker, bool) {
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

func HeadingLevel(node *Node) int {
	return IntOr(attrsOf[HeadingAttrs](node.Attrs.Core).Level, 1)
}

func textblockMarker(doc, node *Node, path []int) BlockMarker {
	if node.Type == "heading" {
		return BlockMarker{Kind: MarkerHeading, Level: HeadingLevel(node)}
	}
	// Only a paragraph can be carrying a list item's marker: a code block's first line follows a
	// fence, and its content is literal.
	if node.Type != "paragraph" {
		return BlockMarker{}
	}
	// A list item renders its marker before its first child only; every later child of the same
	// item is indented under it.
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
	Node *Node
	// Ancestors are the nodes around it, the nearest first and the document last.
	Ancestors []*Node
	// Content is the range its content covers.
	Content Range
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

// BlockSpan is where one block stands in a tree: the block itself and the range its content
// covers, which is where its text stands.
type BlockSpan struct {
	Node    *Node
	Content Range
}

// TextblocksForRanges is, for each of ranges, the textblocks of tree it lies in, in document
// order and in one walk: the one textblock holding the whole range, where one does, and
// otherwise every textblock the range covers, which is where a mark across textblocks
// (TargetSpansBlocks) stands.
//
// The walk reads the ranges in the order of their starts (rangesByStart) beside the textblocks in
// document order, and keeps open only the ranges that have started and not yet ended, so each
// textblock reads the ranges that reach it and each range is dropped at the first textblock past
// it: the work grows with the textblocks plus the textblocks each range covers, never with the
// textblocks times the ranges. An upload carries over every anchor of the document it replaces.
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
				// A textblock holds no other, so the one holding the range is the only block the
				// range lies in, and no later textblock reaches it.
				blocks[index] = []BlockSpan{span}
				continue
			case span.Content.From < r.To && r.From < span.Content.To:
				blocks[index] = append(blocks[index], span)
			case r.To <= span.Content.From:
				// The range ended before this textblock, and so before every later one.
				continue
			}
			kept = append(kept, index)
		}
		open = kept
		return true
	})
	return blocks
}

// BlockSpansOf is where each block of want stands in tree, in one walk.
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

// OneLine reports whether the textblock is written on one markdown line - a heading, or a table
// cell's paragraph - where a hard break would end the block.
func (at TextblockAt) OneLine() bool {
	parent := at.Ancestors[0]
	return at.Node.Type == "heading" || parent.Type == "table_cell" || parent.Type == "table_header"
}

// SetHeadingLevel returns a copy of doc with the level of the heading whose own text begins at
// position set to level. A `replace` that carried a heading marker through `find` is renaming the
// heading, so a different level in its replacement is how the caller says "and make it that one".
func SetHeadingLevel(doc *Node, position, level int) (*Node, error) {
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

// HeadingMarker returns the ATX marker a quote carries to select a heading by its text, or the
// empty string when it carries none. The level is not matched, only the heading-ness.
func HeadingMarker(quote string) string {
	marker := atxHeadingMarker.FindString(quote)
	if marker == quote {
		return ""
	}
	return marker
}

var unbalancedInlineDelimiters = []string{"**", "`"}

// UnbalancedInlineMark reports the inline delimiter a quote opens and never closes. Such a quote
// can never match the text as rendered, so the miss is about the quote, not the document.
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
