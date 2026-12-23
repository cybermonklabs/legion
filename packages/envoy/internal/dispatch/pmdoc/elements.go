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

// MaxDocumentElements is how many elements one document's markdown may make, and the markdown one
// caller write sends, weighed as nodeWeight weighs them and as an upload's parse counts them.
// What a byte of markdown makes ranges from nothing to an element per byte, and every element costs
// the server memory in each stage a write runs - goldmark's tree, the Proof tree, the renderer's
// read-back of each run, the read-back of the whole document, the live document - and in every read
// and settlement of the document it stores: a mebibyte of `)_` makes 786,432 of them and held a
// gigabyte (LEGION-481). The heaviest document of each shape measured at this limit holds at most
// about 220 MiB above the server's idle memory to store and settle (spans of `<b>*a*</b>`), and
// 170 MiB to read (cmd/dispatch's memory tests, and the shapes the reviews measured beside them).
// Over this repository's 618 markdown files (MeasureDocument), every one of 4 KiB or more weighs 1.5
// to 379 elements a kibibyte, so prose passes to the 1 MiB cap and the densest, a comparison matrix,
// to about 173 KiB; smaller files run denser, up to 1,421 a kibibyte for a 147-byte test fixture of
// empty list items.
const MaxDocumentElements = 65_536

const nodeGuard = 2

// ErrTooManyElements is the refusal of markdown that makes more elements than one write may
// (MaxDocumentElements). It is not ErrSchema: the markdown is well formed, and too large to store.
var ErrTooManyElements = errors.New("document too large to store")

type elementCount struct {
	limit, made int
	nodes       int
}

func newElementCount(limit int) elementCount {
	return elementCount{limit: limit}
}

type parseCount struct {
	write    *elementCount
	at, last int
	stopped  bool
	server   int
	parent   ast.Node
	children int
}

var elementCountKey = parser.NewContextKey()

func (c *elementCount) countParse(pc parser.Context, server int) *parseCount {
	if c.limit == 0 {
		return nil
	}
	count := &parseCount{write: c, at: -1, server: server}
	pc.Set(elementCountKey, count)
	return count
}

func (c *elementCount) spend(weight, reserved int) bool {
	if c.limit == 0 {
		return true
	}
	c.made += weight
	return c.made+reserved <= c.limit
}

func (c *elementCount) tooMany(what, passing string, line int, advice string) error {
	return fmt.Errorf("%w: this write's %s makes more than %d elements, %s %d; %s. Shorten the change, or split the document%s",
		ErrTooManyElements, what, c.limit, passing, line, weights, advice)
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
)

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

// MaxDocumentBytes is the most bytes of markdown one document may hold: what one upload of a
// markdown document may send, and what a write may grow a stored document's rendering to. It is
// the contract's bound (contracts.MarkdownDocumentMaxBytes), which `dispatch artifact` holds
// inline text to before it sends.
const MaxDocumentBytes = contracts.MarkdownDocumentMaxBytes

type DocumentSize struct {
	Bytes    int
	Elements int
	Counted  bool
}

func (s DocumentSize) TooLong() bool { return s.Bytes > MaxDocumentBytes }

func (s DocumentSize) TooHeavy() bool { return !s.Counted || s.Elements > MaxDocumentElements }

// MeasureDocument is the DocumentSize of markdown, a whole document. Its elements are counted
// exactly as an upload's parse counts them, its guard included, so markdown MeasureDocument finds
// within both limits is what one upload may send, as far as its size goes. Markdown an upload's
// parse refuses for its shape - nested past the parse's bounds, or tables whose short rows would
// take more padding cells than one write may add, which the parse leaves as a paragraph that weighs
// next to nothing - measures as markdown past the element limit: a 101-column header over 200
// one-cell rows measured 407 elements where it weighs 82,111 written whole. The renderer refuses a
// tree nested that deep, and writes such short rows only where it leaves browser-made spans
// unwritten. A byte order mark the markdown starts with is dropped before the front matter and
// the blocks are read (text.WithoutLeadingMark), as the upload's parse drops it, so the elements
// are those of the markdown without it; Bytes counts the markdown as given, the mark included.
func MeasureDocument(markdown string) DocumentSize {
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
		if !p.write.spend(nodeWeight(node, source), 0) {
			p.at = nodeOffset(node)
			return
		}
	}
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
	return p.write.tooMany("markdown", passing, line, "; an upload of data rather than prose can go up as a file of another content type")
}

const plainTextSyntax = "\\*_~`[]<"

const lineFeedWeight = (blockWeight + inlineWeight) / 2

// PlainTextLineFeedWeight returns the minimum element weight charged for a line feed in plain text.
func PlainTextLineFeedWeight() int { return lineFeedWeight }

// PlainTextEscapeWeight returns the minimum element weight of a syntax character in plain text.
func PlainTextEscapeWeight() int { return escapeWeight }

// RefusePlainText is the refusal of texts, which a caller writes into a document as plain text -
// an ask's question and its options - when their rendering's minimum weight would take the write
// past its element limit: an element for each syntax character (plainTextSyntax) or lone carriage
// return written as a reference, and lineFeedWeight for each line feed. Plain text is made into
// nodes, rendered escaped and read back run by run (inlineWithEscapes) before any parse counts what it
// makes: a 920 KB option description of `)_` held 417 MiB to render, and one of 330,000 lines
// did not finish its write in twenty minutes. Nothing is charged here; the parse of the rendering
// charges the write what it makes.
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
