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

type mathBlock struct{ ast.BaseBlock }

func (n *mathBlock) Kind() ast.NodeKind            { return kindMathBlock }
func (n *mathBlock) Dump(source []byte, level int) { ast.DumpHelper(n, source, level, nil, nil) }
func (n *mathBlock) IsRaw() bool                   { return true }

type mathInlineParser struct{}

func (mathInlineParser) Trigger() []byte { return []byte{'$'} }
func (mathInlineParser) Parse(_ ast.Node, reader gmtext.Reader, _ parser.Context) ast.Node {
	line, _ := reader.PeekLine()
	if len(line) < 3 || line[1] == '$' || reader.PrecendingCharacter() == '$' {
		return nil
	}
	next, _ := utf8.DecodeRune(line[1:])
	if unicode.IsSpace(next) {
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
	return nil
}

type mathBlockParser struct{}

func (mathBlockParser) Trigger() []byte { return []byte{'$'} }
func (mathBlockParser) Open(_ ast.Node, reader gmtext.Reader, _ parser.Context) (ast.Node, parser.State) {
	line, _ := reader.PeekLine()
	indent, offset := util.IndentWidth(line, reader.LineOffset())
	if indent >= 4 || !bytes.Equal(bytes.Trim(line[offset:], " \t\n"), []byte("$$")) {
		return nil, parser.NoChildren
	}
	reader.AdvanceToEOL()
	return &mathBlock{}, parser.NoChildren
}
func (mathBlockParser) Continue(node ast.Node, reader gmtext.Reader, _ parser.Context) parser.State {
	line, segment := reader.PeekLine()
	if bytes.Equal(bytes.Trim(line, " \t\n"), []byte("$$")) {
		reader.AdvanceToEOL()
		return parser.Close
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
