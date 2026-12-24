package pmdoc

import (
	"bytes"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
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
		Name: name, Attrs: attrs, fence: colonRun(line[offset:]), indent: indent,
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
	if indent < 4 && offset < len(line) && fenceColons(string(line[offset:])) >= directive.fence {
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
			for _, text := range node.Children {
				for _, line := range strings.Split(text.Text, "\n") {
					if colons := fenceColons(line); colons >= 3 && textColumn(line, at)-column <= 3 {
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
	for _, child := range n.Children {
		visit(child, column)
	}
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

func fenceColons(line string) int {
	return colonLine(strings.Trim(line, " \t\n"))
}

func colonLine(line string) int {
	if line == "" || strings.Trim(line, ":") != "" {
		return 0
	}
	return len(line)
}

func colonRun[Line string | []byte](line Line) int {
	count := 0
	for count < len(line) && line[count] == ':' {
		count++
	}
	return count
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
	return parseTypedDirectiveOpenAt(line, nil)
}

// parseTypedDirectiveOpenAt is ParseTypedDirectiveOpen, filling spans, where the caller hands a
// map over, with the byte range of each named attribute's value in line: the raw text between the
// quotes of a `name="value"`, and the empty range after a name written alone, whose value is the
// empty string. The ranges index line as the parser passes it - past its indentation and its
// containers' markers - so a reader of the whole markdown adds the offset of the line itself
// (AnswerAttributeSpans). A line this refuses may leave the ranges it read before the refusal:
// its one caller with a map hands a map of its own to each opener and reads none of a refused
// line's (blockScan.openDirective).
func parseTypedDirectiveOpenAt(line string, spans map[string][2]int) (string, BlockValues, bool) {
	colons := colonRun(line)
	if colons < 3 {
		return "", nil, false
	}
	rest := strings.TrimRight(line[colons:], " \t")
	nameEnd := 0
	for nameEnd < len(rest) && directiveNameByte(rest[nameEnd]) {
		nameEnd++
	}
	if nameEnd == 0 || nameEnd == len(rest) || rest[nameEnd] != '{' || !strings.HasSuffix(rest, "}") {
		return "", nil, false
	}
	name := rest[:nameEnd]
	attrs, err := parseDirectiveAttributes(rest[nameEnd+1:len(rest)-1], spans, colons+nameEnd+1)
	if err != nil {
		return "", nil, false
	}
	return name, attrs, true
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
	colons := colonRun(line)
	name := strings.TrimRight(line[colons:], " \t")
	return name, colons >= 3 && IsTypedBlock(name)
}

// parseDirectiveAttributes reads the attributes between a typed block opener's braces, and
// records the byte range of each named attribute's value it reads in spans, where the caller holds
// one (parseTypedDirectiveOpenAt). The ranges are into value, moved by at, which is where value
// stands in the line the caller reads ranges of.
func parseDirectiveAttributes(value string, spans map[string][2]int, at int) (BlockValues, error) {
	attrs := BlockValues{}
	for offset := 0; offset < len(value); {
		for offset < len(value) && unicode.IsSpace(rune(value[offset])) {
			offset++
		}
		if offset == len(value) {
			break
		}
		switch value[offset] {
		case '#':
			start := offset + 1
			offset = start
			for offset < len(value) && strings.IndexByte(typedBlockIDShortcutExcluded, value[offset]) < 0 {
				offset++
			}
			if start == offset || attrs[BlockIDAttr] != nil {
				return nil, fmt.Errorf("invalid id attribute")
			}
			attrs[BlockIDAttr] = value[start:offset]
		case '.':
			start := offset + 1
			offset = start
			for offset < len(value) && directiveNameByte(value[offset]) {
				offset++
			}
			if start == offset {
				return nil, fmt.Errorf("invalid class attribute")
			}
			class := value[start:offset]
			if previous, ok := attrs["class"].(string); ok {
				attrs["class"] = previous + " " + class
			} else {
				attrs["class"] = class
			}
		default:
			start := offset
			for offset < len(value) && directiveNameByte(value[offset]) {
				offset++
			}
			if start == offset {
				return nil, fmt.Errorf("expected key=\"value\"")
			}
			name := value[start:offset]
			if name == "id" {
				id, end, err := quotedTypedBlockID(value, offset)
				if err != nil {
					return nil, err
				}
				if attrs[BlockIDAttr] != nil {
					return nil, fmt.Errorf("invalid id attribute")
				}
				attrs[BlockIDAttr], offset = id, end
				break
			}
			if name == BlockIDAttr {
				return nil, fmt.Errorf("attribute %q is not an id; write #id or id=\"id\"", name)
			}
			if attrs[name] != nil {
				return nil, fmt.Errorf("repeated attribute %q", name)
			}
			if offset == len(value) || value[offset] == ' ' {
				attrs[name] = ""
				recordAttributeSpan(spans, at, name, offset, offset)
				continue
			}
			if value[offset] != '=' {
				return nil, fmt.Errorf("expected key=\"value\"")
			}
			offset++
			if offset == len(value) || value[offset] != '"' {
				return nil, fmt.Errorf("expected quoted value for %q", name)
			}
			offset++
			start = offset
			for offset < len(value) && value[offset] != '"' {
				offset++
			}
			if offset == len(value) {
				return nil, fmt.Errorf("unterminated value for %q", name)
			}
			attrs[name] = html.UnescapeString(value[start:offset])
			recordAttributeSpan(spans, at, name, start, offset)
			offset++
		}
		if offset < len(value) && !unicode.IsSpace(rune(value[offset])) {
			return nil, fmt.Errorf("attributes must be separated by whitespace")
		}
	}
	return attrs, nil
}

// recordAttributeSpan records the byte range [start, end) of one attribute's value in spans,
// which is nil for a caller that reads no range (ParseTypedDirectiveOpen), moved by at, where the
// text the range is into stands in the line the caller reads ranges of.
func recordAttributeSpan(spans map[string][2]int, at int, name string, start, end int) {
	if spans != nil {
		spans[name] = [2]int{at + start, at + end}
	}
}

// typedBlockIDShortcutExcluded is each character a typed block's written `#id` cannot hold. The
// browser editor's parser (micromark-extension-directive) ends the shortcut at a space, a tab, a
// line ending, `#`, `.` or `}`, and reads a line whose shortcut holds a quote, `<`, `=`, `>` or a
// backtick as no directive. An `&` ends nothing there, but that parser decodes a character
// reference in the shortcut and Go's reader refuses one holding `&`, so the two never read one
// back alike.
const typedBlockIDShortcutExcluded = "\t\n\r \"#&'.<=>`}"

var typedBlockIDReferences = strings.NewReplacer("&", "&amp;", `"`, "&#x22;", "\n", "&#xA;", "\r", "&#xD;")

func TypedBlockIDAttribute(id string) string {
	if id != "" && !strings.ContainsAny(id, typedBlockIDShortcutExcluded) {
		return "#" + id
	}
	return `id="` + typedBlockIDReferences.Replace(id) + `"`
}

func quotedTypedBlockID(value string, offset int) (string, int, error) {
	if !strings.HasPrefix(value[offset:], `="`) {
		return "", 0, fmt.Errorf("expected id=\"value\"")
	}
	start := offset + len(`="`)
	length := strings.IndexByte(value[start:], '"')
	if length < 0 {
		return "", 0, fmt.Errorf("unterminated value for \"id\"")
	}
	id := html.UnescapeString(value[start : start+length])
	if id == "" {
		return "", 0, fmt.Errorf("invalid id attribute")
	}
	return id, start + length + 1, nil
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

func directiveNameByte(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-'
}

func paragraphDirectiveReason(lines *gmtext.Segments, source []byte, firstLine int) (string, bool) {
	for index := range lines.Len() {
		segment := lines.At(index)
		written := bytes.TrimRight(bytes.TrimLeft(segment.Value(source), " \t"), " \t\n")
		if index > 0 && paragraphTypedOpening.Match(written) {
			number := firstLine + bytes.Count(source[:segment.Start], []byte("\n"))
			return fmt.Sprintf("line %d, %q, continues a paragraph, so it is the paragraph's text rather than a typed block: a typed block opens on a line of its own, indented less than four columns past the lines around it, and inline text holds no block; put it in code to write it as text", number, written), true
		}
		start := segment.Start
		if index > 0 {
			start = lines.At(index - 1).Stop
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
	if strings.HasPrefix(line, "::") && len(line) > 2 && directiveNameByte(line[2]) {
		return "leaf directives (::name) are not supported", true
	}
	if strings.HasPrefix(line, ":") && len(line) > 1 && directiveNameByte(line[1]) && strings.Contains(line, "{") {
		return "text directives (:name{...}) are not supported", true
	}
	return "", false
}
