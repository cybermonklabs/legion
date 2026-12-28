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

func MarkerAt(doc *Node, position int) (BlockMarker, bool) {
	marker, _, found := markerAt(doc, position)
	return marker, found
}

// topLevelItemDepth is the depth of the first textblock of an item of a list doc holds itself:
// the list, the item and the textblock.
const topLevelItemDepth = 3

// markerAt is MarkerAt with the depth of the textblock whose text begins at position.
func markerAt(doc *Node, position int) (marker BlockMarker, depth int, found bool) {
	walk(doc, func(node *Node, path []int, pos, _ int) bool {
		if !isTextblock(node.Type) || pos+1 != position {
			return true
		}
		found, depth = true, len(path)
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

func (at TextblockAt) OneLine() bool {
	parent := at.Ancestors[0]
	return at.Node.Type == "heading" || parent.Type == "table_cell" || parent.Type == "table_header"
}

// SetHeadingLevel is a copy of doc with the heading whose text begins at position at level, the
// path to it copied and every node off it shared with doc.
func (c SchemaContext) SetHeadingLevel(sparse *SparseDocument, position, level int) (*SparseDocument, error) {
	doc := sparse.node()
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
	out, heading := pathCopy(doc, target)
	attrs := attrsOf[HeadingAttrs](heading.Attrs.Core)
	attrs.Level = Some(float64(level))
	heading.Attrs.Core = attrs
	heading.Attrs = heading.Attrs.withoutCarried("level")
	if err := c.manifest.validateChanged(out, target[0]); err != nil {
		return nil, err
	}
	return sparse.derived(out), nil
}

func HeadingMarker(quote string) string {
	marker := atxHeadingMarker(quote)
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
