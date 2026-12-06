package pmdoc

import (
	"bytes"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

var kindMathInline = ast.NewNodeKind("MathInline")
var kindMathBlock = ast.NewNodeKind("MathBlock")

type mathInline struct {
	ast.BaseInline
	value string
}

func (n *mathInline) Kind() ast.NodeKind            { return kindMathInline }
func (n *mathInline) Dump(source []byte, level int) { ast.DumpHelper(n, source, level, nil, nil) }

type mathBlock struct {
	ast.BaseBlock
	fence, indent int
}

func (n *mathBlock) Kind() ast.NodeKind            { return kindMathBlock }
func (n *mathBlock) Dump(source []byte, level int) { ast.DumpHelper(n, source, level, nil, nil) }
func (n *mathBlock) IsRaw() bool                   { return true }

type mathInlineParser struct{}

var readMathKey = parser.NewContextKey()
var keepMathCodeKey = parser.NewContextKey()
var unclosedMathInlineKey = parser.NewContextKey()

type unclosedMathInline struct {
	parent   ast.Node
	from, to int
}

var mathFenceAttr = []byte("pmdoc-math-fence")

// mathMarksAttr is the math_inline element's surrounding marks in Yjs. Inline leaves keep
// their existing unmarked encoding; raw formula children are always unmarked text.
const mathMarksAttr = "__math_marks"

// New Markdown keeps the base grammar until both nodes are creatable. A read-back
// or replacement of a tree already holding math opts in for that operation only.
func createsMath() bool {
	m := active.Load()
	return m.nodes["math_inline"] && m.nodes["math_block"] &&
		(createStaged.Load() || !m.uncreatable[Element{Kind: NodeElement, Name: "math_inline"}] &&
			!m.uncreatable[Element{Kind: NodeElement, Name: "math_block"}])
}

func readsMath(pc parser.Context) bool {
	if allowed, ok := pc.Get(readMathKey).(bool); ok {
		return allowed
	}
	allowed := createsMath()
	pc.Set(readMathKey, allowed)
	return allowed
}

func holdsMath(node *Node) bool {
	if node == nil {
		return false
	}
	if node.Type == "math_inline" && !emptyMathInline(node) || node.Type == "math_block" {
		return true
	}
	for _, child := range node.Children {
		if holdsMath(child) {
			return true
		}
	}
	return false
}

func parseMathRendering(markdown string, held *Node) (*Node, error) {
	doc, err := parseMarkdownReadingMath(markdown, fromStart, true, readBackBudget(), nil, holdsMath(held), true)
	if err == nil {
		EnsureBlockIDs(doc)
	}
	return doc, err
}

func (mathInlineParser) Trigger() []byte { return []byte{'$'} }
func (mathInlineParser) Parse(parent ast.Node, reader gmtext.Reader, pc parser.Context) ast.Node {
	if !readsMath(pc) {
		return nil
	}
	line, segment := reader.PeekLine()
	if len(line) < 3 || line[1] == '$' || reader.PrecendingCharacter() == '$' {
		return nil
	}
	next, _ := utf8.DecodeRune(line[1:])
	if unicode.IsSpace(next) {
		return nil
	}
	// No later opener in a suffix without a closer needs to scan that suffix again.
	failed, _ := pc.Get(unclosedMathInlineKey).(*unclosedMathInline)
	if failed != nil && failed.parent == parent && failed.to == segment.Stop && segment.Start >= failed.from {
		return nil
	}
	for end := 1; end < len(line); end++ {
		if line[end] == '\\' {
			end++
			continue
		}
		if line[end] != '$' {
			continue
		}
		previous, _ := utf8.DecodeLastRune(line[:end])
		if unicode.IsSpace(previous) || end+1 < len(line) && line[end+1] >= '0' && line[end+1] <= '9' {
			continue
		}
		reader.Advance(end + 1)
		return &mathInline{value: string(line[1:end])}
	}
	if failed == nil {
		failed = &unclosedMathInline{}
		pc.Set(unclosedMathInlineKey, failed)
	}
	*failed = unclosedMathInline{parent: parent, from: segment.Start, to: segment.Stop}
	return nil
}

type mathBlockParser struct{}

func (mathBlockParser) Trigger() []byte { return []byte{'$'} }
func (mathBlockParser) Open(_ ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	if !readsMath(pc) {
		return nil, parser.NoChildren
	}
	line, _ := reader.PeekLine()
	indent, offset := util.IndentWidth(line, reader.LineOffset())
	fence := bytes.Trim(line[offset:], " \t\n")
	if indent >= 4 || len(fence) < 2 || bytes.Count(fence, []byte("$")) != len(fence) {
		return nil, parser.NoChildren
	}
	reader.AdvanceToEOL()
	return &mathBlock{fence: len(fence), indent: indent}, parser.NoChildren
}
func (mathBlockParser) Continue(node ast.Node, reader gmtext.Reader, _ parser.Context) parser.State {
	line, segment := reader.PeekLine()
	indent, offset := util.IndentWidth(line, reader.LineOffset())
	fence := bytes.Trim(line[offset:], " \t\n")
	if indent < 4 && len(fence) >= node.(*mathBlock).fence && bytes.Count(fence, []byte("$")) == len(fence) {
		reader.AdvanceToEOL()
		return parser.Close
	}
	// As with a code fence, remove up to the opening fence's indentation.
	block := node.(*mathBlock)
	pos, padding := util.IndentPositionPadding(line, reader.LineOffset(), segment.Padding, block.indent)
	if pos < 0 {
		pos = max(0, util.FirstNonSpacePosition(line)) - segment.Padding
		padding = 0
	}
	segment = gmtext.NewSegmentPadding(segment.Start+pos, segment.Stop, padding)
	if padding != 0 {
		line, position := reader.Position()
		offset := reader.LineOffset() + block.indent
		reader.SetPosition(line, gmtext.NewSegment(position.Start-1, position.Stop))
		if offset == reader.LineOffset() {
			segment.Padding = 0
			segment.Start--
		}
		reader.SetPosition(line, position)
	}
	node.Lines().Append(segment)
	reader.AdvanceToEOL()
	return parser.Continue | parser.NoChildren
}
func (mathBlockParser) Close(ast.Node, gmtext.Reader, parser.Context) {}
func (mathBlockParser) CanInterruptParagraph() bool                   { return true }
func (mathBlockParser) CanAcceptIndentedLine() bool                   { return false }

func mathText(value string) []*Node {
	if value == "" {
		return nil
	}
	return []*Node{{Type: "text", Text: value}}
}

func mathSource(node *Node) string {
	if len(node.Children) == 1 {
		return node.Children[0].Text
	}
	var source strings.Builder
	for _, child := range node.Children {
		source.WriteString(child.Text)
	}
	return source.String()
}

func emptyMathInline(node *Node) bool {
	return node.Type == "math_inline" && len(node.Children) == 0
}
