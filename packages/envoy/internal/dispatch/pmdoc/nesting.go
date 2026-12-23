package pmdoc

import (
	"bytes"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"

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

// imageNesting is goldmark's link parser measuring every image it makes. Goldmark checks the label
// of each link it closes for a link inside it by recursing through the label's nodes
// (containsLink, parser/link.go:218-231 at v1.8.6), and an image closed inside that label already
// holds its marks nested, so that walk takes a frame per level of them while goldmark parses,
// before parseSource checks either bound. An image whose marks nest past maxInlineNesting has its
// children dropped as soon as it is made, so no later walk enters them, and its measure refuses its
// textblock (inlineNesting).
//
// It also pairs the delimiter runs of each label that forms a link or an image
// (delimiterList.pairLabel), where goldmark's parser pairs its own list, which pmdoc's runs never
// join (processLinkLabel). It keeps on the delimiter list the bottoms goldmark's parser keeps, how
// many runs were pushed when each label opened: one opened at every `[` and `![` that opens a label
// (delimiterList.openLabel), closed at every `]` that finds a label open (delimiterList.closeLabel),
// on every path the parser takes from there (parser/link.go:124-215). A textblock gets a delimiter
// list here only once a label opens in it. The label's runs are paired once its nodes are the
// link's children, as goldmark pairs them just before it moves them there, and before the image is
// measured, so the measure counts its marks. Each link and image it makes with a title holds, as
// sourceEndAttr, the offset in source where its markdown ends, which goldmark keeps nowhere
// (titleSourceRung).
type imageNesting struct {
	goldmarkLinkParser
}

type goldmarkLinkParser interface {
	parser.InlineParser
	parser.CloseBlocker
}

var imageNestingKey = parser.NewContextKey()

var sourceEndAttr = []byte("pmdoc-source-end")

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
	node := p.goldmarkLinkParser.Parse(parent, block, pc)
	var title []byte
	switch link := node.(type) {
	case nil:
		mergeTrailingText(parent)
		return node
	case *ast.Link:
		title = link.Title
	case *ast.Image:
		title = link.Title
	}
	if open {
		delimiters.pairLabel(bottom)
	}
	if len(title) > 0 {
		_, at := block.Position()
		node.SetAttribute(sourceEndAttr, at.Start)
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

func nestingRefusal(root ast.Node, source []byte, pc parser.Context) error {
	if refused, ok := pc.Get(nestingRefusalKey).(nestingError); ok && pc.Get(displayParseKey) == nil {
		return refused
	}
	measured, _ := pc.Get(imageNestingKey).(map[*ast.Image]int)
	if found, ok := inlineNesting(root, source, measured); ok {
		return found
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
