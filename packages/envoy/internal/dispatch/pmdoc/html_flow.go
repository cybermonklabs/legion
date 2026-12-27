package pmdoc

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
)

var (
	htmlFlowLinesKey  = parser.NewContextKey()
	htmlFlowLinesAttr = []byte("pmdoc-html-flow-lines")
)

func recordHTMLFlowLine(kind ast.HTMLBlockType, continued bool, start int, pc parser.Context) {
	if kind == 0 || continued && !interruptsAParagraph(kind) {
		return
	}
	recorded, _ := pc.Get(htmlFlowLinesKey).(map[int]ast.HTMLBlockType)
	if recorded == nil {
		recorded = make(map[int]ast.HTMLBlockType)
		pc.Set(htmlFlowLinesKey, recorded)
	}
	recorded[start] = kind
}

func htmlFlowLines(node ast.Node) map[int]ast.HTMLBlockType {
	recorded, _ := parseRoot(node).Attribute(htmlFlowLinesAttr)
	lines, _ := recorded.(map[int]ast.HTMLBlockType)
	return lines
}

func dropHTMLFlowLines(root ast.Node) {
	root.SetAttribute(htmlFlowLinesAttr, map[int]ast.HTMLBlockType(nil))
}

const browserBlockHTML = "opens with HTML the browser editor's parser reads as a block of HTML where goldmark reads the text of a paragraph: that parser takes a tab in the line's indentation, inside the tag or after it as goldmark takes spaces, and reads a closing tag of script, pre or style as a block as well; escape the < to write it as text"

func htmlFlowRefusal(node ast.Node, recorded map[int]ast.HTMLBlockType, source []byte, firstLine int) error {
	if recorded == nil {
		return nil
	}
	lines := node.Lines()
	for index := range lines.Len() {
		start := lineStart(source, lines.At(index).Start)
		kind, opens := recorded[start]
		if !opens {
			continue
		}
		if kind == ast.HTMLBlockType7 && lines.Len() < 2 && readAloneBeforeABlankLine(node) {
			return nil
		}
		end := bytes.IndexByte(source[start:], '\n')
		if end < 0 {
			end = len(source) - start
		}
		number := firstLine + bytes.Count(source[:start], []byte("\n"))
		written := strings.TrimRight(string(source[start:start+end]), "\r")
		return fmt.Errorf("%w: line %d, %q, %s", ErrBlockHTML, number, written, browserBlockHTML)
	}
	return nil
}

func readAloneBeforeABlankLine(node ast.Node) bool {
	if _, heading := node.(*ast.Heading); heading {
		return false
	}
	next := node.NextSibling()
	return next == nil || next.HasBlankPreviousLines()
}

func browserReadsBlockOfHTML(block *ast.HTMLBlock, source []byte) bool {
	first := block.Lines().At(0)
	return htmlFlowKind(source[first.Start:first.Stop], 0) == block.HTMLBlockType
}

func htmlFlowKind[T string | []byte](line T, column int) ast.HTMLBlockType {
	indent, position := 0, 0
	for ; position < len(line); position++ {
		if line[position] == ' ' {
			indent++
		} else if line[position] == '\t' {
			indent += 4 - (column+indent)%4
		} else {
			break
		}
	}
	if indent >= 4 {
		return 0
	}
	line = line[position:]
	if end := htmlLineEnd(line); end >= 0 {
		line = line[:end]
	}
	if len(line) < 2 || line[0] != '<' {
		return 0
	}
	switch {
	case htmlOpensWith(line, "<!--"):
		return ast.HTMLBlockType2
	case line[1] == '?':
		return ast.HTMLBlockType3
	case htmlOpensWith(line, "<![CDATA["):
		return ast.HTMLBlockType5
	case line[1] == '!':
		if opensDeclaration(line) {
			return ast.HTMLBlockType4
		}
		return 0
	}
	index := 1
	next := func() byte {
		if index < len(line) {
			return line[index]
		}
		return 0
	}
	closing := next() == '/'
	if closing {
		index++
	}
	if !isASCIILetter(next()) {
		return 0
	}
	nameStart := index
	for char := next(); isASCIILetter(char) || char >= '0' && char <= '9' || char == '-'; char = next() {
		index++
	}
	if char := next(); char != 0 && char != '/' && char != '>' && !htmlSpace(char) {
		return 0
	}
	raw, block := htmlNamed(line[nameStart:index])
	slash := next() == '/'
	switch {
	case raw && !slash && !closing:
		return ast.HTMLBlockType1
	case block && slash:
		if index+1 < len(line) && line[index+1] == '>' {
			return ast.HTMLBlockType6
		}
		return 0
	case block:
		return ast.HTMLBlockType6
	}
	if closing {
		for htmlSpace(next()) {
			index++
		}
	} else if !completeAttributes(line, &index) {
		return 0
	}
	if next() != '>' {
		return 0
	}
	index++
	for htmlSpace(next()) {
		index++
	}
	if index != len(line) {
		return 0
	}
	return ast.HTMLBlockType7
}

func htmlBlockStart(line string, interrupt bool) bool {
	kind := htmlFlowKind(line, 0)
	return kind != 0 && (!interrupt || interruptsAParagraph(kind))
}

func interruptsAParagraph(kind ast.HTMLBlockType) bool {
	return kind != 0 && kind != ast.HTMLBlockType7
}

func htmlFlowEnds(kind ast.HTMLBlockType, line string) bool {
	switch kind {
	case ast.HTMLBlockType1:
		line = strings.ToLower(line)
		return strings.Contains(line, "</script>") || strings.Contains(line, "</pre>") || strings.Contains(line, "</style>") || strings.Contains(line, "</textarea>")
	case ast.HTMLBlockType2:
		return strings.Contains(line, "-->")
	case ast.HTMLBlockType3:
		return strings.Contains(line, "?>")
	case ast.HTMLBlockType4:
		return strings.Contains(line, ">")
	case ast.HTMLBlockType5:
		return strings.Contains(line, "]]>")
	}
	return false
}

func completeAttributes[T string | []byte](line T, at *int) bool {
	char := func() byte {
		if *at < len(line) {
			return line[*at]
		}
		return 0
	}
	nameStart := func(char byte) bool { return char == ':' || char == '_' || isASCIILetter(char) }
	nameChar := func(char byte) bool {
		return nameStart(char) || char >= '0' && char <= '9' || char == '-' || char == '.'
	}
	const (
		nameBefore = iota
		nameAfter
		valueBefore
	)
	for state := nameBefore; ; {
		switch current := char(); state {
		case nameBefore:
			switch {
			case current == '/':
				*at++
				return true
			case nameStart(current):
				for nameChar(char()) {
					*at++
				}
				state = nameAfter
			case htmlSpace(current):
				*at++
			default:
				return true
			}
		case nameAfter:
			switch {
			case current == '=':
				*at++
				state = valueBefore
			case htmlSpace(current):
				*at++
			default:
				state = nameBefore
			}
		case valueBefore:
			switch {
			case current == 0 || current == '<' || current == '=' || current == '>' || current == '`':
				return false
			case current == '"' || current == '\'':
				*at++
				end := htmlIndexByte(line[*at:], current)
				if end < 0 {
					return false
				}
				*at += end + 1
				if after := char(); after != '/' && after != '>' && !htmlSpace(after) {
					return false
				}
				state = nameBefore
			case htmlSpace(current):
				*at++
			default:
				for value := char(); value != 0 && !htmlSpace(value) && !htmlValueEnd(value); value = char() {
					*at++
				}
				state = nameAfter
			}
		}
	}
}

func htmlSpace(char byte) bool { return char == ' ' || char == '\t' }

func htmlValueEnd(char byte) bool {
	switch char {
	case '"', '\'', '/', '<', '=', '>', '`':
		return true
	}
	return false
}

func htmlLineEnd[T string | []byte](line T) int {
	for index := range len(line) {
		if line[index] == '\n' || line[index] == '\r' {
			return index
		}
	}
	return -1
}

func htmlOpensWith[T string | []byte](line T, prefix string) bool {
	if len(line) < len(prefix) {
		return false
	}
	for index := range len(prefix) {
		if line[index] != prefix[index] {
			return false
		}
	}
	return true
}

func htmlIndexByte[T string | []byte](line T, char byte) int {
	for index := range len(line) {
		if line[index] == char {
			return index
		}
	}
	return -1
}

func htmlNamed[T string | []byte](name T) (raw, block bool) {
	return htmlNameIn(htmlRawNames, name), htmlNameIn(htmlBlockNames, name)
}

func htmlNameIn[T string | []byte](names []string, name T) bool {
	for _, known := range names {
		if len(known) != len(name) {
			continue
		}
		folded := true
		for position := range len(name) {
			char := name[position]
			if char >= 'A' && char <= 'Z' {
				char += 'a' - 'A'
			}
			if char != known[position] {
				folded = false
				break
			}
		}
		if folded {
			return true
		}
	}
	return false
}

var (
	htmlRawNames   = []string{"pre", "script", "style", "textarea"}
	htmlBlockNames = []string{
		"address", "article", "aside", "base", "basefont", "blockquote", "body", "caption", "center",
		"col", "colgroup", "dd", "details", "dialog", "dir", "div", "dl", "dt", "fieldset",
		"figcaption", "figure", "footer", "form", "frame", "frameset", "h1", "h2", "h3", "h4", "h5",
		"h6", "head", "header", "hr", "html", "iframe", "legend", "li", "link", "main", "menu",
		"menuitem", "nav", "noframes", "ol", "optgroup", "option", "p", "param", "search", "section",
		"summary", "table", "tbody", "td", "tfoot", "th", "thead", "title", "tr", "track", "ul",
	}
)
