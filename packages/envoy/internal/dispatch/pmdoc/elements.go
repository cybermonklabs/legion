package pmdoc

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

const MaxDocumentElements = 65_536

const nodeGuard = 2

// ErrTooManyElements is the refusal of markdown that makes more elements than one write may
// (MaxDocumentElements), or whose reference-style links, spelled inline, add more bytes than a
// document may hold (MaxDocumentBytes).
var ErrTooManyElements = errors.New("document too large to store")

type elementCount struct {
	limit, made          int
	nodes                int
	linkLimit, linkBytes int
	crowding             int
	anchorBytes          int
}

func newElementCount(limit int) elementCount {
	return elementCount{limit: limit, linkLimit: MaxDisplayLinkBytes}
}

type parseCount struct {
	write    *elementCount
	at, last int
	stopped  bool
	marks    bool
	server   int
	parent   ast.Node
	children int
}

var elementCountKey = parser.NewContextKey()

func (c *elementCount) countParse(pc parser.Context, server int) *parseCount {
	if c.limit == 0 {
		return nil
	}
	count := &parseCount{write: c, at: -1, server: server, marks: pc.Get(boundedMarksKey) != nil}
	pc.Set(elementCountKey, count)
	return count
}

func (c *elementCount) spend(weight int) bool {
	if c.limit == 0 {
		return true
	}
	c.made += weight
	return c.made <= c.limit
}

func (c *elementCount) tooMany(passing string, line int) error {
	return fmt.Errorf("%w: this write's markdown makes more than %d elements, %s %d; %s. Shorten the change, or split the document; an upload of data rather than prose can go up as a file of another content type",
		ErrTooManyElements, c.limit, passing, line, weights)
}

func (p *parseCount) charge(n, offset int) bool {
	if p.passed() || offset < p.server {
		return p.passed()
	}
	p.write.nodes += n
	if p.write.nodes > nodeGuard*p.write.limit {
		p.at, p.stopped = offset, true
		return true
	}
	return false
}

func (p *parseCount) passed() bool {
	return p.at >= 0
}

func countedElements(pc parser.Context) *parseCount {
	count, _ := pc.Get(elementCountKey).(*parseCount)
	return count
}

const (
	inlineWeight            = 1
	autolinkWeight          = 2
	blockWeight             = 3
	impliedBlockWeight      = blockWeight
	tableCellWeight         = 4
	hardbreakWeight         = 3
	rawHTMLWeight           = 2
	imageWeight             = 3
	footnoteReferenceWeight = 2
	escapeWeight            = 1
	crowdingMarkWeight      = 1
)

const uncountedPieceMarks = 5

func crowdingWeight(marks int) int { return crowdingMarkWeight * max(0, marks-uncountedPieceMarks) }

func nodeWeight(node ast.Node, source []byte) int {
	weight := elementWeight(node)
	if text, ok := node.(*ast.Text); ok && node.Parent().Kind() != ast.KindCodeSpan {
		weight += escapeWeight * escapes(text.Segment.Value(source))
	}
	return weight
}

func escapes(value []byte) int {
	count := 0
	for index := 0; index < len(value); index++ {
		switch value[index] {
		case '\\':
			if index+1 < len(value) && util.IsPunct(value[index+1]) {
				count++
				index++
			}
		case '&':
			if length := characterReferenceLength(value, index); length > 0 {
				count++
				index += length - 1
			}
		}
	}
	return count
}

func elementWeight(node ast.Node) int {
	switch {
	case node.Kind() == ast.KindDocument:
		return 0
	case node.Kind() == extensionast.KindTableCell:
		return tableCellWeight
	case node.Type() == ast.TypeBlock:
		return blockWeight + impliedBlockWeight*impliedBlocks(node)
	case node.Kind() == ast.KindText && node.(*ast.Text).HardLineBreak():
		return inlineWeight + hardbreakWeight
	case node.Kind() == ast.KindAutoLink:
		return autolinkWeight
	case node.Kind() == ast.KindRawHTML:
		return rawHTMLWeight
	case node.Kind() == ast.KindImage:
		return imageWeight
	case node.Kind() == extensionast.KindFootnoteLink:
		return footnoteReferenceWeight
	}
	return inlineWeight
}

func impliedBlocks(block ast.Node) int {
	switch block.Kind() {
	case ast.KindListItem:
		if first := block.FirstChild(); first == nil || first.Kind() != ast.KindParagraph && first.Kind() != ast.KindTextBlock {
			return 1
		}
	case ast.KindBlockquote, extensionast.KindFootnote, kindTypedDirective:
		if block.FirstChild() == nil {
			return 1
		}
	case extensionast.KindTable:
		if block.ChildCount() == 1 {
			return 1
		}
	}
	return 0
}

var weighed = []struct {
	what   string
	weight int
}{
	{"a block", blockWeight},
	{"the empty block an empty container is read as holding", impliedBlockWeight},
	{"a table cell", tableCellWeight},
	{"a hard line break", hardbreakWeight},
	{"an image", imageWeight},
	{"a piece of inline HTML", rawHTMLWeight},
	{"an autolink", autolinkWeight},
	{"a footnote reference", footnoteReferenceWeight},
	{"an escape", escapeWeight},
	{fmt.Sprintf("each mark past %d on one piece of text", uncountedPieceMarks), crowdingMarkWeight},
	{"each piece of inline syntax, mark and line of text", inlineWeight},
}

var weights = func() string {
	named := make([]string, len(weighed))
	for index, entry := range weighed {
		switch index {
		case 0:
			named[index] = fmt.Sprintf("%s weighs %d elements", entry.what, entry.weight)
		case len(weighed) - 1:
			named[index] = fmt.Sprintf("and %s %d", entry.what, entry.weight)
		default:
			named[index] = fmt.Sprintf("%s %d", entry.what, entry.weight)
		}
	}
	return strings.Join(named, ", ")
}()

const MaxDocumentBytes = contracts.MarkdownDocumentMaxBytes

type DocumentSize struct {
	Bytes    int
	Elements int
	Counted  bool
}

func (s DocumentSize) TooHeavy() bool { return !s.Counted || s.Elements > MaxDocumentElements }

func MeasureDocument(markdown string) DocumentSize {
	countReadBack(len(markdown))
	size := DocumentSize{Bytes: len(markdown)}
	unmarked, _ := text.WithoutLeadingMark(markdown)
	source := []byte(unmarked)
	_, rest, unclosedFrontmatter := parseFrontmatterBlock(source)
	root, count, pc, err := blockReader.read(source[rest:], unclosedFrontmatter, NewWriteBudget(), 0)
	if err != nil || count.passed() {
		return size
	}
	if refused, _ := pc.Get(tablePaddingErrorKey).(error); refused != nil {
		return size
	}
	for node := root; node != nil; node = nextInTree(root, node) {
		size.Elements += nodeWeight(node, source[rest:])
	}
	size.Counted = true
	return size
}

func (p *parseCount) weigh(root ast.Node, source []byte) {
	if p == nil || p.passed() {
		return
	}
	for node := root; node != nil; node = nextInTree(root, node) {
		if p.server > 0 && nodeOffset(node) < p.server {
			continue
		}
		if !p.write.spend(nodeWeight(node, source)) {
			p.at = nodeOffset(node)
			return
		}
		if p.marks && holdsInline(node) {
			p.weighMarks(node, source)
			if p.passed() {
				return
			}
		}
	}
}

func (p *parseCount) weighMarks(textblock ast.Node, source []byte) {
	eachOpenMark(textblock, source, 0, nil, func(node ast.Node, marks, _ int) bool {
		if marks > maxInlineNesting {
			return false
		}
		if isPiece(node) && !p.write.spend(crowdingWeight(marks)) {
			p.at = nodeOffset(node)
		}
		return !p.passed()
	})
}

func (p *parseCount) refusal(source []byte, firstLine int) error {
	if p == nil || !p.passed() {
		return nil
	}
	passing := "passing that at line"
	if p.stopped {
		passing = "too many to read past line"
	}
	line := firstLine + bytes.Count(source[:min(p.at, len(source))], []byte("\n"))
	return p.write.tooMany(passing, line)
}

const plainTextSyntax = "\\*_~`[]<"

const lineFeedWeight = (blockWeight + inlineWeight) / 2

func PlainTextLineFeedWeight() int { return lineFeedWeight }

func PlainTextEscapeWeight() int { return escapeWeight }

func (b *WriteBudget) RefusePlainText(texts ...string) error {
	weight := 0
	for _, text := range texts {
		for index := range len(text) {
			switch {
			case text[index] == '\n':
				weight += lineFeedWeight
			case loneCRAt(text, index) || strings.IndexByte(plainTextSyntax, text[index]) >= 0:
				weight += escapeWeight
			}
		}
	}
	if b.elements.made+weight <= b.elements.limit {
		return nil
	}
	return fmt.Errorf("%w: this write's text weighs at least %d elements as markdown - its line feeds and the characters its markdown writes escaped or reads as syntax (%s) - past the %d one write may make (%s); shorten it, or split the document",
		ErrTooManyElements, weight, plainTextSyntax, b.elements.limit, weights)
}

func nextInTree(root, node ast.Node) ast.Node {
	if child := node.FirstChild(); child != nil {
		return child
	}
	for node != root {
		if next := node.NextSibling(); next != nil {
			return next
		}
		node = node.Parent()
	}
	return nil
}

func nodeOffset(node ast.Node) int {
	for ; node != nil; node = node.Parent() {
		if text, ok := node.(*ast.Text); ok {
			return text.Segment.Start
		}
		if position := node.Pos(); position >= 0 {
			return position
		}
		if node.Type() == ast.TypeBlock && node.Lines().Len() > 0 {
			return node.Lines().At(0).Start
		}
	}
	return 0
}

type elementBlockCounter struct{}

var everyByte = func() []byte {
	all := make([]byte, 0, 256)
	for b := range 256 {
		all = append(all, byte(b))
	}
	return all
}()

func (elementBlockCounter) Trigger() []byte { return everyByte }

func (elementBlockCounter) Open(parent ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	count := countedElements(pc)
	if count == nil {
		return nil, parser.NoChildren
	}
	_, segment := reader.Position()
	if !count.charge(1, segment.Start) || parent.Kind() == ast.KindList {
		return nil, parser.NoChildren
	}
	return ast.NewCodeBlock(), parser.NoChildren
}

func (elementBlockCounter) Continue(ast.Node, gmtext.Reader, parser.Context) parser.State {
	return parser.Continue | parser.NoChildren
}

func (elementBlockCounter) Close(ast.Node, gmtext.Reader, parser.Context) {}

func (elementBlockCounter) CanInterruptParagraph() bool { return true }

func (elementBlockCounter) CanAcceptIndentedLine() bool { return true }

type elementListGuard struct{ parser.BlockParser }

func (p elementListGuard) Continue(node ast.Node, reader gmtext.Reader, pc parser.Context) parser.State {
	if count := countedElements(pc); count != nil && count.passed() {
		return parser.Close
	}
	return p.BlockParser.Continue(node, reader, pc)
}

type elementInlineCounter struct{}

var inlineTriggers = []byte{' ', '*', '_', '~', '(', '`', '[', ']', '!', '<'}

func (elementInlineCounter) Trigger() []byte { return inlineTriggers }

func (elementInlineCounter) Parse(parent ast.Node, block gmtext.Reader, pc parser.Context) ast.Node {
	settleCut(pc, parent)
	count := countedElements(pc)
	if count == nil {
		return nil
	}
	line, segment := block.PeekLine()
	count.last = segment.Start
	if count.parent != parent {
		count.parent, count.children = parent, 0
	}
	if grown := parent.ChildCount() - count.children; grown > 0 {
		count.charge(grown, segment.Start)
	}
	count.children = parent.ChildCount()
	if !count.passed() {
		return nil
	}
	rest := len(line)
	if rest > 0 && line[rest-1] == '\n' {
		rest--
	}
	if rest == 0 {
		return nil
	}
	block.Advance(rest)
	return ast.NewTextSegment(segment.WithStop(segment.Start + rest))
}
