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

// TakenMarkers is what WithoutNamedMarkers leaves of a quote and a text. Count is how many markers it took off
// both, and Own says whether the last of them is the marker beside the textblock's text.
type TakenMarkers struct {
	Quote, Text string
	Count       int
	Own         bool
}

// WithoutNamedMarkers takes off quote and text the list and quote markers that both open with and that the line
// of this textblock has. It takes none where text has a second line, line feeds at its end left out, where a tab
// or an indent of code stands behind the last marker, and where either nests more blocks than a document may.
func (at TextblockAt) WithoutNamedMarkers(quote, text string) TakenMarkers {
	whole := TakenMarkers{Quote: quote, Text: text}
	line := strings.TrimRight(text, "\r\n")
	if strings.ContainsAny(line, "\r\n") {
		return whole
	}
	opening := strings.TrimLeft(quote, " \t\r\n")
	first := opening
	if end := strings.IndexAny(opening, "\r\n"); end >= 0 {
		first = opening[:end]
	}
	inQuote, inText := openingMarkers(first), openingMarkers(line)
	count, own := at.namedMarkers(inQuote)
	sameKind := func(a, b openingMarker) bool { return a.kind == b.kind }
	if count == 0 || len(inText) < count || !slices.EqualFunc(inQuote[:count], inText[:count], sameKind) {
		return whole
	}
	restOfQuote, restOfText := inQuote[count-1], inText[count-1]
	if restOfQuote.code || restOfText.code {
		return whole
	}
	return TakenMarkers{Quote: restOfQuote.rest + opening[len(first):], Text: restOfText.rest, Count: count, Own: own}
}

func (at TextblockAt) namedMarkers(opening []openingMarker) (count int, own bool) {
	line := at.lineMarkers()
	for _, kind := range line {
		if count < len(opening) && opening[count].kind == kind {
			count++
		}
	}
	return count, count > 0 && opening[count-1].kind == line[len(line)-1]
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

type openingMarker struct {
	kind MarkerKind
	rest string
	code bool
}

func openingMarkers(text string) []openingMarker {
	line := &scanLine{text: strings.TrimRight(text, " \t")}
	firstBreak, lastBreak := thematicBreaks(line.text)
	var markers []openingMarker
	for nested := 0; ; {
		width, at := line.indent()
		if at == len(line.text) || width > 3 || firstBreak <= at && at <= lastBreak {
			return markers
		}
		marker := openingMarker{kind: markerQuote}
		if quoteMarker(line) {
			nested++
		} else if item, ok := line.listMarker(); ok {
			nested += 2
			marker.kind = MarkerBullet
			if item.number != "" {
				marker.kind = MarkerOrdered
			}
			spacing := line.spacesAt(item.end)
			if item.empty || spacing > 4 {
				spacing = 1
			}
			line.advanceTo(item.end)
			line.skip(spacing)
		} else {
			return markers
		}
		if nested > maxNesting {
			return nil
		}
		width, at = line.indent()
		marker.code = width > 3 || strings.Contains(text[line.pos:at], "\t")
		if at < len(line.text) {
			marker.rest = text[at:]
		}
		markers = append(markers, marker)
	}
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
