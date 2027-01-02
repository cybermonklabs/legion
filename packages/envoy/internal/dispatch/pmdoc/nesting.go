package pmdoc

import (
	"bytes"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"sort"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
)

const maxNesting = 100

const maxTypedNesting = 32

type nestingGuard struct {
	parser.BlockParser
	withChild bool
}

var nestingRefusalKey = parser.NewContextKey()

func (g nestingGuard) Open(parent ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	line, position := reader.Position()
	node, state := g.BlockParser.Open(parent, reader, pc)
	if node == nil {
		return node, state
	}
	opens := 1
	if g.withChild {
		opens = 2
	}
	refusal := nestingError{line: line}
	switch {
	case opensPastBound(parent, opens):
	case node.Kind() == kindTypedDirective && typedNesting(parent) >= maxTypedNesting:
		refusal.typed = true
	default:
		return node, state
	}
	reader.SetPosition(line, position)
	if pc.Get(nestingRefusalKey) == nil {
		pc.Set(nestingRefusalKey, refusal)
	}
	return nil, parser.NoChildren
}

func opensPastBound(parent ast.Node, opens int) bool {
	nesting := opens
	for node := parent; node.Kind() != ast.KindDocument; node = node.Parent() {
		if nesting++; nesting > maxNesting {
			return true
		}
	}
	return false
}

func typedNesting(parent ast.Node) int {
	typed := 0
	for node := parent; node.Kind() != ast.KindDocument; node = node.Parent() {
		if node.Kind() == kindTypedDirective {
			typed++
		}
	}
	return typed
}

const maxInlineNesting = 100

// ErrOpenMarks is matched by the refusal of text that holds more marks open at one place than a document nests.
var ErrOpenMarks = errors.New("more marks open at one place than a document nests")

func inlineNesting(root ast.Node, source []byte, measured map[*ast.Image]int) (refusal nestingError, found bool) {
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || node.Type() != ast.TypeInline {
			return ast.WalkContinue, nil
		}
		if markNesting(node, measured) > maxInlineNesting {
			refusal, found = nestingError{line: textblockLine(node, source), inline: true}, true
			return ast.WalkStop, nil
		}
		return ast.WalkSkipChildren, nil
	})
	return refusal, found
}

func openMarksRefusal(root ast.Node, source []byte) (refusal nestingError, found bool) {
	eachTextblock(root, func(block ast.Node) bool {
		if opensPastMarkBound(block, source) {
			refusal, found = openMarksError(block, source), true
		}
		return !found
	})
	return refusal, found
}

func openMarksError(textblock ast.Node, source []byte) nestingError {
	return nestingError{line: textblockLine(textblock, source), inline: true, open: true}
}

func opensPastMarkBound(textblock ast.Node, source []byte) bool {
	return !eachOpenMark(textblock, source, 0, nil, func(_ ast.Node, marks int, _ *openAnchorMark) bool {
		return marks <= maxInlineNesting
	})
}

func holdsInline(node ast.Node) bool {
	first := node.FirstChild()
	return node.Type() != ast.TypeInline && first != nil && first.Type() == ast.TypeInline
}

func eachTextblock(root ast.Node, visit func(ast.Node) bool) {
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || !holdsInline(node) {
			return ast.WalkContinue, nil
		}
		if !visit(node) {
			return ast.WalkStop, nil
		}
		return ast.WalkSkipChildren, nil
	})
}

// openAnchorMark is the innermost open annotation span of a place in a text, with the number of the
// spans open there and the bytes of all their attributes.
type openAnchorMark struct {
	below        *openAnchorMark
	depth, bytes int
}

func (a *openAnchorMark) open(mark Mark) *openAnchorMark {
	bytes := 0
	_, _ = mark.Attrs.mapStrings(mark.Type, true, func(value string) string {
		bytes += len(value)
		return value
	})
	if a == nil {
		return &openAnchorMark{depth: 1, bytes: bytes}
	}
	return &openAnchorMark{below: a, depth: a.depth + 1, bytes: a.bytes + bytes}
}

func (a *openAnchorMark) close() *openAnchorMark {
	if a == nil {
		return nil
	}
	return a.below
}

func (a *openAnchorMark) marks() int {
	if a == nil {
		return 0
	}
	return a.depth
}

func (a *openAnchorMark) attributeBytes() int {
	if a == nil {
		return 0
	}
	return a.bytes
}

// eachOpenMark visits the inline nodes under parent in order, each with the marks that are open at
// its content, until a visit answers false, and reports whether none did. An annotation span is a
// pair of sibling tags, so it stays open over the siblings after it and ends with the node that holds it.
func eachOpenMark(parent ast.Node, source []byte, nesting int, anchors *openAnchorMark, visit func(node ast.Node, marks int, anchors *openAnchorMark) bool) bool {
	for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
		if link, ok := child.(*ast.Link); ok {
			if _, whole := wholeImage(link); whole {
				continue
			}
		}
		within := nesting
		switch current := child.(type) {
		case *ast.Image:
			continue
		case *ast.AutoLink:
			within++
		case *ast.RawHTML:
			value := segmentsText(current.Segments, source)
			if closesAnchor(value) {
				anchors = anchors.close()
			} else if mark, opens := parseAnchorMark(value); opens {
				anchors = anchors.open(mark)
			}
		default:
			if child.HasChildren() {
				within++
			}
		}
		if !visit(child, within+anchors.marks(), anchors) {
			return false
		}
		if child.HasChildren() && !eachOpenMark(child, source, within, anchors, visit) {
			return false
		}
	}
	return true
}

func isPiece(node ast.Node) bool {
	switch node.(type) {
	case *ast.Text, *ast.String, *ast.AutoLink:
		return true
	}
	return false
}

type imageNesting struct {
	goldmarkLinkParser
}

type goldmarkLinkParser interface {
	parser.InlineParser
	parser.CloseBlocker
}

var imageNestingKey = parser.NewContextKey()

type lineSeeker struct {
	gmtext.Reader
	lines *gmtext.Segments
}

func (r lineSeeker) Value(segment gmtext.Segment) []byte {
	lines, source := r.lines.Sliced(0, r.lines.Len()), r.Source()
	first := sort.Search(len(lines), func(index int) bool { return lines[index].Start > segment.Start }) - 1
	value := make([]byte, 0, segment.Stop-segment.Start+1)
	for _, line := range lines[first:] {
		value = line.ConcatPadding(value)
		if start, stop := max(segment.Start, line.Start), min(segment.Stop, line.Stop); start < stop {
			value = append(value, source[start:stop]...)
		}
		if line.Stop > segment.Stop {
			break
		}
	}
	return value
}

func (p imageNesting) Parse(parent ast.Node, block gmtext.Reader, pc parser.Context) ast.Node {
	if line, _ := block.PeekLine(); line[0] != ']' {
		node := p.goldmarkLinkParser.Parse(parent, block, pc)
		if node != nil {
			delimiters := delimitersOf(pc)
			delimiters.openLabel(delimiters.pushed)
		}
		return node
	}
	delimiters, _ := pc.Get(delimitersKey).(*delimiterList)
	bottom, open := delimiters.closeLabel()
	node := p.goldmarkLinkParser.Parse(parent, lineSeeker{Reader: block, lines: parent.Lines()}, pc)
	switch node.(type) {
	case nil:
		mergeTrailingText(parent)
	case *ast.Link, *ast.Image:
		if open {
			delimiters.pairLabel(bottom)
		}
	}
	image, ok := node.(*ast.Image)
	if !ok {
		return node
	}
	measured, _ := pc.Get(imageNestingKey).(map[*ast.Image]int)
	if measured == nil {
		measured = make(map[*ast.Image]int)
		pc.Set(imageNestingKey, measured)
	}
	nesting := markNesting(image, measured)
	if nesting > maxInlineNesting {
		image.RemoveChildren(image)
	}
	measured[image] = nesting
	return node
}

func mergeTrailingText(parent ast.Node) {
	last, ok := parent.LastChild().(*ast.Text)
	if !ok {
		return
	}
	before, ok := last.PreviousSibling().(*ast.Text)
	if !ok || before.Segment.Stop != last.Segment.Start || before.SoftLineBreak() || before.HardLineBreak() ||
		before.IsRaw() || last.IsRaw() {
		return
	}
	before.Segment = before.Segment.WithStop(last.Segment.Stop)
	before.SetSoftLineBreak(last.SoftLineBreak())
	before.SetHardLineBreak(last.HardLineBreak())
	parent.RemoveChild(parent, last)
}

func markNesting(root ast.Node, measured map[*ast.Image]int) int {
	deepest, depth := 0, 0
	for node := root; ; {
		image, isImage := node.(*ast.Image)
		if nesting, seen := measured[image]; isImage && seen {
			deepest = max(deepest, depth+nesting)
		} else if child := node.FirstChild(); child != nil {
			if depth++; depth > maxInlineNesting {
				return depth
			}
			deepest = max(deepest, depth)
			node = child
			continue
		}
		for node != root && node.NextSibling() == nil {
			node = node.Parent()
			depth--
		}
		if node == root {
			return deepest
		}
		node = node.NextSibling()
	}
}

var displayParseKey = parser.NewContextKey()

var boundedMarksKey = parser.NewContextKey()

func nestingRefusal(root ast.Node, source []byte, pc parser.Context) error {
	if refused, ok := pc.Get(nestingRefusalKey).(nestingError); ok && pc.Get(displayParseKey) == nil {
		return refused
	}
	measured, _ := pc.Get(imageNestingKey).(map[*ast.Image]int)
	if found, ok := inlineNesting(root, source, measured); ok {
		return found
	}
	if pc.Get(boundedMarksKey) != nil {
		if found, ok := openMarksRefusal(root, source); ok {
			return found
		}
	}
	return nil
}

func textblockLine(node ast.Node, source []byte) int {
	for ; node != nil; node = node.Parent() {
		if node.Type() == ast.TypeBlock && node.Lines().Len() > 0 {
			return bytes.Count(source[:node.Lines().At(0).Start], []byte("\n"))
		}
	}
	return 0
}

type nestingError struct {
	line   int
	inline bool
	typed  bool
	open   bool
}

func (e nestingError) Error() string {
	if e.inline {
		return fmt.Sprintf("%v: line %d starts text nested inside more than %d inline marks; a document nests at most %d inline marks (emphasis, strong, strikethrough, links, images and code)", ErrSchema, e.line+1, maxInlineNesting, maxInlineNesting)
	}
	if e.typed {
		return fmt.Sprintf("%v: line %d opens a typed block inside %d typed blocks; %s", ErrSchema, e.line+1, maxTypedNesting, typedBlockBound)
	}
	return fmt.Sprintf("%v: line %d opens a block inside %d blocks; %s", ErrSchema, e.line+1, maxNesting, blockBound)
}

func (nestingError) Unwrap() error { return ErrSchema }

func (e nestingError) Is(target error) bool { return e.open && target == ErrOpenMarks }

var blockBound = fmt.Sprintf("a document nests at most %d blocks (quotes, lists and their items, typed blocks and footnote definitions)", maxNesting)

var typedBlockBound = fmt.Sprintf("a document nests at most %d typed blocks", maxTypedNesting)

func renderedNesting(doc *Node, err error) error {
	nesting := nestingError{}
	switch {
	case !errors.As(err, &nesting) || nesting.inline:
		return err
	case nesting.typed:
		return fmt.Errorf("%w: the result nests %d typed blocks inside one another; %s", ErrSchema, blockNesting(doc, true), typedBlockBound)
	default:
		return fmt.Errorf("%w: the result nests %d blocks inside one another; %s", ErrSchema, blockNesting(doc, false), blockBound)
	}
}

func blockNesting(node *Node, typedOnly bool) int {
	deepest := 0
	for _, child := range node.Children {
		deepest = max(deepest, blockNesting(child, typedOnly))
	}
	switch node.Type {
	case "blockquote", "bullet_list", "ordered_list", "list_item", "footnote_definition":
		if !typedOnly {
			deepest++
		}
	default:
		if IsTypedBlock(node.Type) {
			deepest++
		}
	}
	return deepest
}

const MaxTreeDepth = 1_000

func treeDepthError(depth int) error {
	if depth <= MaxTreeDepth {
		return nil
	}
	return fmt.Errorf("%w: a node %d levels deep; a document nests at most %d levels", ErrSchema, depth, MaxTreeDepth)
}

const ygoValueNesting = 100

const maxNodeAttrNesting = ygoValueNesting

const maxMarkAttrNesting = ygoValueNesting - 1

func attrNestingError(kind, typ string, limit int, block BlockValues, carried carriedAttrs) error {
	var first string
	found := false
	for _, attrs := range [...]map[string]any{block, carried} {
		for name, value := range attrs {
			if (!found || name < first) && nestsPast(value, limit) {
				first, found = name, true
			}
		}
	}
	if found {
		return fmt.Errorf("%w: %s %q attribute %q nests more than %d arrays and objects", ErrSchema, kind, typ, first, limit)
	}
	return nil
}

func nestsPast(value any, limit int) bool {
	past := func(items iter.Seq[any]) bool {
		if limit < 1 {
			return true
		}
		for item := range items {
			if nestsPast(item, limit-1) {
				return true
			}
		}
		return false
	}
	switch v := value.(type) {
	case []any:
		return past(slices.Values(v))
	case map[string]any:
		return past(maps.Values(v))
	case BlockValues:
		return past(maps.Values(v))
	case []string, []float64:
		return limit < 1
	}
	return false
}
