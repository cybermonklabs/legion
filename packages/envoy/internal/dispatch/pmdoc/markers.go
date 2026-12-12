package pmdoc

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

type MarkerKind string

const (
	MarkerNone    MarkerKind = ""
	MarkerHeading MarkerKind = "heading"
	MarkerOrdered MarkerKind = "ordered list"
	MarkerBullet  MarkerKind = "bullet list"
)

// BlockMarker is one block marker. Level carries a heading's level; Number carries an ordered
// item's own number, the one the serializer writes before its text; Other reports a list item
// written with its list kind's other marker (`-`, `)`), as a list beside a list of its kind is
// (writtenListMarkers).
type BlockMarker struct {
	Kind   MarkerKind
	Level  int
	Number int
	Other  bool
}

// Markdown is the marker as the editor's serializer writes it: `*` for a bullet item and `-` for
// one with the other marker, `N.` for an ordered item and `N)` for one with the other marker.
func (m BlockMarker) Markdown() string {
	switch m.Kind {
	case MarkerHeading:
		return strings.Repeat("#", max(m.Level, 1)) + " "
	case MarkerOrdered:
		if m.Other {
			return strconv.Itoa(m.Number) + ") "
		}
		return strconv.Itoa(m.Number) + ". "
	case MarkerBullet:
		if m.Other {
			return "- "
		}
		return "* "
	default:
		return ""
	}
}

// LeadingBlockMarker reports the block marker markdown opens with and how many bytes of markdown
// it spans, so a caller can tell the marker apart from the text that follows it, as the parser
// reads markdown's first block: an ATX heading, or a list's first item, up to where its text
// starts. Leading spaces belong to the marker: a nested item's replacement carries the indent its
// level renders with.
func LeadingBlockMarker(markdown string) (BlockMarker, int) {
	block, ok := leadingSyntaxBlock(markdown)
	if !ok {
		return BlockMarker{}, 0
	}
	return blockMarkerOf(markdown, block)
}

func blockMarkerOf(markdown string, block *mdengine.SyntaxNode) (BlockMarker, int) {
	switch block.Type {
	case "heading":
		if text, ok := firstPlacedChild(block); ok && markdown[block.From] == '#' && block.Depth != nil {
			return BlockMarker{Kind: MarkerHeading, Level: *block.Depth}, text.From
		}
	case "list":
		if len(block.Children) == 0 {
			break
		}
		item := &block.Children[0]
		width := -1
		if text, ok := firstPlacedChild(item); ok && item.Checked == nil {
			width = text.From
		} else if item.Data != nil && item.Data.Marker != nil {
			// A task item's text starts past its checkbox, which is no part of the marker
			// (LeadingTaskCheckbox reads it), and an item of its marker alone holds no text: the
			// marker ends where the parser puts the item's content, past the bullet or number and
			// the spaces after it it counts.
			width = item.Data.Marker.ContentStart
		}
		if width < 0 {
			break
		}
		if block.Ordered != nil && *block.Ordered {
			return BlockMarker{Kind: MarkerOrdered}, width
		}
		return BlockMarker{Kind: MarkerBullet}, width
	}
	return BlockMarker{}, 0
}

// leadingSyntaxBlock is the first block of markdown's syntax tree, as the browser draws it
// (drawnRead), which refuses nothing, and false where it holds none.
func leadingSyntaxBlock(markdown string) (*mdengine.SyntaxNode, bool) {
	reading, err := readMarkdown(markdown, readOptions{policy: drawnRead, syntax: true})
	if err != nil || reading.syntax == nil || len(reading.syntax.Children) == 0 {
		return nil, false
	}
	block := &reading.syntax.Children[0]
	return block, block.From >= 0
}

// firstPlacedChild is node's first child, where the parser placed it.
func firstPlacedChild(node *mdengine.SyntaxNode) (*mdengine.SyntaxNode, bool) {
	if len(node.Children) == 0 || node.Children[0].From < 0 {
		return nil, false
	}
	return &node.Children[0], true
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
	other := writtenListMarkers(nodeAtPath(doc, path[:len(path)-3]).Children)[path[len(path)-3]]
	switch list.Type {
	case "ordered_list":
		// mdast-util-to-markdown numbers each item from the list's start.
		start := IntOr(attrsOf[OrderedListAttrs](list.Attrs.Core).Order, 1)
		return BlockMarker{Kind: MarkerOrdered, Number: start + item, Other: other}
	case "bullet_list":
		return BlockMarker{Kind: MarkerBullet, Other: other}
	}
	return BlockMarker{}
}

// writtenListMarkers reports, for each of a container's blocks, whether it is a list the editor's
// serializer writes with its kind's other marker (mdast-util-to-markdown's list handler): a list
// whose marker the list right before it used, which every block that is no list resets, so a run
// of lists of one kind alternates; and a bullet list with an item opening with a rule, whose `*`
// would read as part of the rule.
func writtenListMarkers(blocks []*Node) []bool {
	other := make([]bool, len(blocks))
	for index, block := range blocks {
		if !isList(block) {
			continue
		}
		if previous := index - 1; previous >= 0 && blocks[previous].Type == block.Type {
			other[index] = !other[previous]
		}
		if block.Type == "bullet_list" && slices.ContainsFunc(block.Children, func(item *Node) bool {
			return len(item.Children) > 0 && item.Children[0].Type == "hr"
		}) {
			other[index] = true
		}
	}
	return other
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
// empty string when it carries none: the quote's first line, as the parser reads it, an ATX
// heading opening at the quote's start and holding text, up to where its text starts. The level is
// not matched, only the heading-ness.
func HeadingMarker(quote string) string {
	if !strings.HasPrefix(quote, "#") {
		return ""
	}
	block, ok := leadingSyntaxBlock(quote)
	if !ok || block.Type != "heading" || block.From != 0 || quote[0] != '#' {
		return ""
	}
	text, ok := firstPlacedChild(block)
	if !ok {
		return ""
	}
	return quote[:text.From]
}

// unbalancedInlineDelimiters are the delimiters UnbalancedInlineMark names, in the order it asks
// after them.
var unbalancedInlineDelimiters = []string{"**", "`"}

// UnbalancedInlineMark reports the inline delimiter a quote opens and never closes, as the parser
// reads the quote's inline Markdown: a `**` or a backtick it reads as text rather than as a mark's
// or a code span's delimiter, unescaped. Such a quote can never match the text as rendered, so
// the miss is about the quote, not the document.
func UnbalancedInlineMark(quote string) (string, bool) {
	policy := drawnRead
	policy.Inline = true
	reading, err := readMarkdown(quote, readOptions{policy: policy, syntax: true})
	if err != nil || reading.syntax == nil {
		return "", false
	}
	return unbalancedInlineMarkIn(quote, reading.syntax)
}

func unbalancedInlineMarkIn(quote string, syntax *mdengine.SyntaxNode) (string, bool) {
	var texts [][2]int
	walkSyntax(syntax, func(node *mdengine.SyntaxNode) bool {
		if node.Type == "text" && node.From >= 0 {
			texts = append(texts, [2]int{node.From, node.To})
		}
		return node.Type != "inlineCode"
	})
	var escapes []int
	if syntax.Data != nil {
		escapes = syntax.Data.Escapes
	}
	for _, delimiter := range unbalancedInlineDelimiters {
		for _, text := range texts {
			for from := text[0]; from < text[1]; {
				found := strings.Index(quote[from:text[1]], delimiter)
				if found < 0 {
					break
				}
				at := from + found
				if !slices.Contains(escapes, at-1) {
					return delimiter, true
				}
				from = at + 1
			}
		}
	}
	return "", false
}
