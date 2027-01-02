package pmdoc

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var kindTypedDirective = ast.NewNodeKind("TypedDirective")
var kindUnsupportedDirective = ast.NewNodeKind("UnsupportedDirective")

type typedDirective struct {
	ast.BaseBlock
	Name        string
	Attrs       BlockValues
	Closed      bool
	closer      int
	opener, end int
	fence       int
	indent      int
	written     bool
	values      Attrs
	converted   *Node
}

func (n *typedDirective) Dump(source []byte, level int) {
	ast.DumpHelper(n, source, level, nil, nil)
}

func (n *typedDirective) Kind() ast.NodeKind {
	return kindTypedDirective
}

type unsupportedDirective struct {
	ast.BaseBlock
	Reason string
}

func (n *unsupportedDirective) Dump(source []byte, level int) {
	ast.DumpHelper(n, source, level, nil, nil)
}

func (n *unsupportedDirective) Kind() ast.NodeKind {
	return kindUnsupportedDirective
}

type typedDirectiveParser struct{ display bool }

func (p *typedDirectiveParser) Trigger() []byte {
	return []byte{':'}
}

func (p *typedDirectiveParser) Open(_ ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	line, segment := reader.PeekLine()
	indent, offset := util.IndentWidth(line, reader.LineOffset())
	if indent >= 4 || offset >= len(line) {
		return nil, parser.NoChildren
	}
	opening := strings.TrimRight(string(line[offset:]), "\n")
	read := ParseTypedDirectiveOpen
	switch {
	case p.display:
		read = parseDisplayDirectiveOpen
	case pc.Get(storedOpeningKey) != nil:
		read = parseStoredDirectiveOpen
	}
	name, attrs, ok := read(opening)
	if !ok {
		return nil, parser.NoChildren
	}
	reader.AdvanceToEOL()
	return &typedDirective{
		Name: name, Attrs: attrs, fence: text.ColonRun(line[offset:]), indent: indent,
		opener: segment.Start + offset - segment.Padding, end: lineEnd(reader.Source(), segment),
		written: pc.Get(writtenTextKey) != nil,
	}, parser.HasChildren
}

func (p *typedDirectiveParser) Continue(node ast.Node, reader gmtext.Reader, _ parser.Context) parser.State {
	directive, ok := node.(*typedDirective)
	if !ok {
		return parser.Close
	}
	line, segment := reader.PeekLine()
	indent, offset := util.IndentWidth(line, reader.LineOffset())
	if indent < 4 && offset < len(line) && text.ClosingColons(string(line[offset:])) >= directive.fence {
		directive.Closed = true
		directive.closer = segment.Start
		directive.end = lineEnd(reader.Source(), segment)
		reader.AdvanceToEOL()
		return parser.Close
	}
	if offset < len(line) && line[offset] != '\n' {
		directive.end = lineEnd(reader.Source(), segment)
	}
	if strip := min(indent, directive.indent); strip > 0 {
		pos, padding := util.IndentPosition(line, reader.LineOffset(), strip)
		reader.AdvanceAndSetPadding(pos, padding)
	}
	return parser.Continue | parser.HasChildren
}

func (p *typedDirectiveParser) Close(_ ast.Node, _ gmtext.Reader, _ parser.Context) {}

func lineEnd(source []byte, segment gmtext.Segment) int {
	if segment.Stop > segment.Start && source[segment.Stop-1] == '\n' {
		return segment.Stop - 1
	}
	return segment.Stop
}

func closingColons(n *Node, column int) int {
	longest := 0
	for _, child := range n.Children {
		longest = max(longest, closingColonsIn(child, column))
	}
	return longest
}

func closingColonsIn(child *Node, column int) int {
	longest := 0
	var visit func(node *Node, at int)
	visit = func(node *Node, at int) {
		if at-column > 3 {
			return
		}
		if _, typed := typedBlock(node.Type); typed {
			longest = max(longest, typedFence(node, at))
			return
		}
		switch node.Type {
		case "code_block":
			for _, written := range node.Children {
				for _, line := range strings.Split(written.Text, "\n") {
					if colons := text.ClosingColons(line); colons >= 3 && textColumn(line, at)-column <= 3 {
						longest = max(longest, colons)
					}
				}
			}
		case "blockquote", "footnote_definition":
		case "bullet_list", "ordered_list":
			start := IntOr(attrsOf[OrderedListAttrs](node.Attrs.Core).Order, 1)
			for index, item := range node.Children {
				marker := 2
				if node.Type == "ordered_list" {
					marker = len(strconv.Itoa(start+index)) + 2
				}
				for _, child := range item.Children {
					visit(child, at+marker)
				}
			}
		default:
			for _, child := range node.Children {
				visit(child, at)
			}
		}
	}
	visit(child, column)
	return longest
}

func textColumn(line string, column int) int {
	for _, char := range line {
		switch char {
		case ' ':
			column++
		case '\t':
			column += 4 - column%4
		default:
			return column
		}
	}
	return column
}

func (p *typedDirectiveParser) CanInterruptParagraph() bool {
	return true
}

func (p *typedDirectiveParser) CanAcceptIndentedLine() bool {
	return false
}

type unsupportedDirectiveParser struct{}

func (p *unsupportedDirectiveParser) Trigger() []byte {
	return []byte{':'}
}

func (p *unsupportedDirectiveParser) Open(_ ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	line, _ := reader.PeekLine()
	indent, offset := util.IndentWidth(line, reader.LineOffset())
	if indent >= 4 || offset >= len(line) {
		return nil, parser.NoChildren
	}
	opening := strings.TrimRight(string(line[offset:]), "\n")
	if pc.Get(storedOpeningKey) != nil {
		if _, bare := storedBareOpener(opening); bare {
			return nil, parser.NoChildren
		}
	}
	reason, ok := unsupportedDirectiveReason(opening)
	if !ok {
		return nil, parser.NoChildren
	}
	reader.AdvanceToEOL()
	return &unsupportedDirective{Reason: reason}, parser.NoChildren
}

func (p *unsupportedDirectiveParser) Continue(ast.Node, gmtext.Reader, parser.Context) parser.State {
	return parser.Close
}

func (p *unsupportedDirectiveParser) Close(ast.Node, gmtext.Reader, parser.Context) {}

func (p *unsupportedDirectiveParser) CanInterruptParagraph() bool {
	return true
}

func (p *unsupportedDirectiveParser) CanAcceptIndentedLine() bool {
	return false
}

func ParseTypedDirectiveOpen(line string) (string, BlockValues, bool) {
	return text.ParseDirectiveOpen(line, nil)
}

var storedOpeningKey = parser.NewContextKey()

var writtenTextKey = parser.NewContextKey()

func parseStoredDirectiveOpen(line string) (string, BlockValues, bool) {
	if name, attrs, ok := ParseTypedDirectiveOpen(line); ok {
		return name, attrs, true
	}
	if name, bare := storedBareOpener(line); bare {
		return name, BlockValues{}, true
	}
	return "", nil, false
}

func storedBareOpener(line string) (string, bool) {
	colons := text.ColonRun(line)
	name := strings.TrimRight(line[colons:], " \t")
	return name, colons >= 3 && IsTypedBlock(name)
}

var typedBlockIDReferences = strings.NewReplacer("&", "&amp;", `"`, "&#x22;", "\n", "&#xA;", "\r", "&#xD;")

func TypedBlockIDAttribute(id string) string {
	if id != "" && !strings.ContainsAny(id, text.DirectiveIDShortcutExcluded) {
		return "#" + id
	}
	return `id="` + typedBlockIDReferences.Replace(id) + `"`
}

func TypedBlockAttribute(name, value string) string {
	return name + `="` + escapeDirectiveAttribute(value) + `"`
}

func directiveName(name string) bool {
	if name == "" {
		return false
	}
	for _, char := range name {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-') {
			return false
		}
	}
	return true
}

func paragraphDirectiveReason(lines *gmtext.Segments, from int, source []byte, firstLine int) (string, bool) {
	for index := from; index < lines.Len(); index++ {
		segment := lines.At(index)
		start := segment.Start
		if index > 0 {
			start = lines.At(index - 1).Stop
		}
		if bytes.IndexByte(source[start:segment.Stop], ':') < 0 {
			continue
		}
		written := bytes.TrimRight(bytes.TrimLeft(segment.Value(source), " \t"), " \t\n")
		if index > 0 && paragraphTypedOpening.Match(written) {
			number := firstLine + bytes.Count(source[:segment.Start], []byte("\n"))
			return fmt.Sprintf("line %d, %q, continues a paragraph, so it is the paragraph's text rather than a typed block: a typed block opens on a line of its own, indented less than four columns past the lines around it, and inline text holds no block; put it in code to write it as text", number, written), true
		}
		read := string(bytes.TrimLeftFunc(bytes.TrimSuffix(source[start:segment.Stop], []byte("\n")), jsWhitespace))
		if reason, ok := browserLineReason(read); ok {
			return reason, true
		}
	}
	return "", false
}

func browserLineReason(read string) (string, bool) {
	switch {
	case read == ":::" || paragraphTypedOpening.MatchString(read):
		return "", false
	case strings.HasPrefix(read, ":::"):
		return malformedDirectiveReason, true
	}
	return unsupportedDirectiveReason(read)
}

func jsWhitespace(char rune) bool {
	switch char {
	case '\t', '\n', '\v', '\f', '\r', '\ufeff', '\u2028', '\u2029':
		return true
	}
	return unicode.Is(unicode.Zs, char)
}

var paragraphTypedOpening = regexp.MustCompile(`^:::[A-Za-z0-9_-]+\{[^\x{2028}\x{2029}]*\}$`)

const malformedDirectiveReason = "typed block directives use :::name{...}; Pandoc fenced divs and malformed directives are not supported"

func unsupportedDirectiveReason(line string) (string, bool) {
	if strings.HasPrefix(line, ":::") {
		if line == ":::" {
			return "", false
		}
		if _, _, ok := ParseTypedDirectiveOpen(line); !ok {
			return malformedDirectiveReason, true
		}
		return "", false
	}
	if strings.HasPrefix(line, "::") && len(line) > 2 && text.DirectiveNameByte(line[2]) {
		return "leaf directives (::name) are not supported", true
	}
	if strings.HasPrefix(line, ":") && len(line) > 1 && text.DirectiveNameByte(line[1]) && strings.Contains(line, "{") {
		return "text directives (:name{...}) are not supported", true
	}
	return "", false
}
