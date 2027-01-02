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
	markerQuote   MarkerKind = "blockquote"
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

func (d ValidDocument) MarkerAt(position int) (BlockMarker, bool) {
	var marker BlockMarker
	found := false
	d.near(Range{From: position, To: position})(func(node *Node, path []int, pos, _ int) bool {
		if !isTextblock(node.Type) || pos+1 != position {
			return true
		}
		found = true
		marker = textblockMarker(d.doc, node, path)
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
	return containingTextblock(doc, position, walkOf(doc))
}

func (d ValidDocument) ContainingTextblock(position int) (TextblockAt, bool) {
	return containingTextblock(d.doc, position, d.near(Range{From: position, To: position}))
}

func containingTextblock(doc *Node, position int, walk treeWalk) (TextblockAt, bool) {
	var at TextblockAt
	found := false
	walk(func(node *Node, path []int, pos, end int) bool {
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

func BlockIDSpans(tree *Node, ids map[string]struct{}) map[string][]BlockSpan {
	spans := make(map[string][]BlockSpan, len(ids))
	if len(ids) == 0 {
		return spans
	}
	walk(tree, func(node *Node, _ []int, pos, end int) bool {
		addSpanOf(node, pos, end, ids, spans)
		return true
	})
	return spans
}

func addSpanOf(node *Node, pos, end int, ids map[string]struct{}, spans map[string][]BlockSpan) {
	id, carried := node.Attrs.BlockID.Get()
	if _, wanted := ids[id]; carried && wanted {
		spans[id] = append(spans[id], BlockSpan{Node: node, Content: Range{From: pos + 1, To: end - 1}})
	}
}

func (at TextblockAt) OneLine() bool {
	parent := at.Ancestors[0]
	return at.Node.Type == "heading" || parent.Type == "table_cell" || parent.Type == "table_header"
}

// WithoutNamedMarkers is quote and text, each without the list and quote markers that both open with and
// that the line of this textblock has. own says whether one of them is the marker beside the textblock's text.
// Both stay whole where text opens with other markers than quote, and where the only marker to take is that
// of the list item whose text the textblock is.
func (at TextblockAt) WithoutNamedMarkers(quote, text string) (restOfQuote, restOfText string, own bool) {
	opening := strings.TrimLeft(quote, " \t\n")
	named, own := at.namedMarkers(opening)
	count, written := len(named), openingMarkers(text)
	if count == 0 || len(written) < count || !slices.Equal(written[:count], named) {
		return quote, text, false
	}
	if own && count == 1 && named[0] != markerQuote {
		return quote, text, false
	}
	return withoutOpeningMarkers(opening, count), withoutOpeningMarkers(text, count), own
}

// OpensWithMarker says whether the first line of markdown opens with the marker of a list item or a blockquote.
func OpensWithMarker(markdown string) bool {
	return len(openingMarkers(markdown)) > 0
}

// NamesOwnMarker says whether quote opens with the marker of the list item or blockquote whose text the textblock is.
func (at TextblockAt) NamesOwnMarker(quote string) bool {
	_, own := at.namedMarkers(strings.TrimLeft(quote, " \t\n"))
	return own
}

func (at TextblockAt) namedMarkers(opening string) (named []MarkerKind, own bool) {
	named, line := openingMarkers(opening), at.lineMarkers()
	count := 0
	for _, kind := range line {
		if count < len(named) && named[count] == kind {
			count++
		}
	}
	return named[:count], count > 0 && named[count-1] == line[len(line)-1]
}

func (at TextblockAt) lineMarkers() []MarkerKind {
	var markers []MarkerKind
	if at.Node.Type == "heading" {
		markers = append(markers, MarkerHeading)
	}
	inner, opens := at.Node, true
	for index, holder := range at.Ancestors {
		written := holder.Children
		if holder.Type == "list_item" && opensWithUnwrittenParagraph(holder) {
			written = written[1:]
		}
		opens = opens && written[0] == inner
		switch holder.Type {
		case "blockquote":
			markers = append(markers, markerQuote)
		case "list_item":
			if opens && at.Ancestors[index+1].Type == "ordered_list" {
				markers = append(markers, MarkerOrdered)
			} else if opens {
				markers = append(markers, MarkerBullet)
			}
		case "bullet_list", "ordered_list":
		default:
			opens = false
		}
		inner = holder
	}
	slices.Reverse(markers)
	return markers
}

func openingMarkers(markdown string) []MarkerKind {
	first, _, _ := strings.Cut(LineFeeds(markdown), "\n")
	var markers []MarkerKind
	for _, block := range openedMarkers(scanBlocks(first, false).opened) {
		markers = append(markers, block.marker())
	}
	return markers
}

func openedMarkers(opened []*scanBlock) []*scanBlock {
	var markers []*scanBlock
	for _, block := range opened {
		switch block.kind {
		case scanQuote, scanItem:
			markers = append(markers, block)
		case scanList:
		default:
			return markers
		}
	}
	return markers
}

func (block *scanBlock) marker() MarkerKind {
	switch {
	case block.kind == scanQuote:
		return markerQuote
	case block.parent.char == '.' || block.parent.char == ')':
		return MarkerOrdered
	default:
		return MarkerBullet
	}
}

func withoutOpeningMarkers(markdown string, count int) string {
	lines := strings.Split(LineFeeds(markdown), "\n")
	scan, document := newBlockScan(lines), &scanBlock{kind: scanDocument}
	var open []*scanBlock
	rest := make([]string, 0, len(lines)+1)
	for index, written := range lines {
		scan.index = index
		scan.readLine(document, &scanLine{text: written})
		if index == 0 {
			open = openedMarkers(scan.opened)[:count]
		}
		closed := slices.IndexFunc(open, func(block *scanBlock) bool { return !slices.Contains(scan.opened, block) })
		if closed >= 0 {
			open = open[:closed]
			if strings.TrimSpace(written) != "" && rest[len(rest)-1] != "" {
				rest = append(rest, "")
			}
		}
		line := scanLine{text: written}
		for _, block := range open {
			if !line.takeMarker(block, index == 0) {
				break
			}
		}
		rest = append(rest, line.rest())
	}
	return strings.Join(rest, "\n")
}

func (line *scanLine) takeMarker(block *scanBlock, opens bool) bool {
	if block.kind == scanQuote {
		return quoteMarker(line)
	}
	width := block.offset
	if !opens {
		indent, _ := line.indent()
		if indent < width && !line.blank() {
			return false
		}
		width = min(indent, width)
	}
	line.skip(width)
	return true
}

func (d ValidDocument) SetHeadingLevel(position, level int) (*Node, error) {
	var target []int
	d.near(Range{From: position, To: position})(func(node *Node, path []int, pos, _ int) bool {
		if node.Type != "heading" || pos+1 != position {
			return true
		}
		target = append([]int(nil), path...)
		return false
	})
	if target == nil {
		return nil, fmt.Errorf("%w: heading at position %d", ErrTargetNotFound, position)
	}
	out, heading := pathCopy(d.doc, target)
	attrs := attrsOf[HeadingAttrs](heading.Attrs.Core)
	attrs.Level = Some(float64(level))
	heading.Attrs.Core = attrs
	heading.Attrs = heading.Attrs.withoutCarried("level")
	if err := d.validateChanged(out); err != nil {
		return nil, err
	}
	return out, nil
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
