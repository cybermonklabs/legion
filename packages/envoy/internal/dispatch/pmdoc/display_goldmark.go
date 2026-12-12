package pmdoc

import (
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
)

// This file holds the parts of goldmark's display reading that goldmark's conversion (parse.go)
// and its typed-directive opener (directive.go) read. The display read itself reads through the
// editor's engine (engine_display.go) and reaches none of it.

var kindDisplayText = ast.NewNodeKind("DisplayText")

// displayText is a block the display read shows as the markdown it is written as: one paragraph
// of literal text, which conversion makes of it (parseBlock). It carries that text rather than a
// span of the source, since the block it stands for may be written across lines a container
// prefixes.
type displayText struct {
	ast.BaseBlock
	text string
}

func (n *displayText) Dump(source []byte, level int) {
	ast.DumpHelper(n, source, level, nil, nil)
}

func (n *displayText) Kind() ast.NodeKind {
	return kindDisplayText
}

var kindDisplayHTML = ast.NewNodeKind("DisplayHTML")

// displayHTML is a block of HTML the display read shows as the browser's engine draws it: one
// paragraph holding the block's own characters as the schema's inline `html` node, which
// conversion makes of it (parseBlock). The Proof schema has no block of HTML and gains none, so
// the browser wraps the block in a paragraph of its own (remarkHtmlBlockParagraphs,
// proof-editor's html-blocks.ts) and this reads it the same way: one `html` node per block,
// however many lines it spans, so a reader of a comment and a reader of the editor are shown
// one body.
type displayHTML struct {
	ast.BaseBlock
	value string
}

func (n *displayHTML) Dump(source []byte, level int) {
	ast.DumpHelper(n, source, level, nil, nil)
}

func (n *displayHTML) Kind() ast.NodeKind {
	return kindDisplayHTML
}

// displayFillAttr marks a typed block the display read keeps typed whose content Milkdown's
// NodeType.createAndFill would open with an empty paragraph, because the block's content rule
// wants one before what the markdown wrote (displayContentFit). Only the display read sets it;
// conversion reads it as the browser's parser reads the node it builds.
var displayFillAttr = []byte("pmdoc-display-fill-paragraph")

// displayContentFit reports whether Milkdown can build the typed block name around blocks of
// these types, and whether building it would open its content with an empty paragraph: the
// browser's fitsContentRule (proof-editor's typed-block-drawing.ts), which asks
// NodeType.createAndFill, a null there being the block drawn as its fence lines instead. That
// call fills what the rule wants before the content as well as after it, so an ask written with
// its list alone keeps the empty paragraph the rule wants ahead of it (emptyParagraphFirst reads
// displayFillAttr), while one written with a heading fits nowhere and is drawn. The blocks the
// type admits after its content (TypedContent) close it, so the rule reads what stands before
// them, and a block holding them alone is filled with a paragraph ahead of them.
func displayContentFit(name string, children []string) (fill, fits bool) {
	typ, known := typedBlock(name)
	if !known {
		return false, false
	}
	content := children
	for len(content) > 0 && AdmitsAfterContent(name, content[len(content)-1]) {
		content = content[:len(content)-1]
	}
	empty := len(content) == 0 && len(children) > 0
	switch typ.Content {
	case BlockContentBlocks:
		for _, child := range content {
			if !isBlockNodeType(child) {
				return false, false
			}
		}
		return empty, true
	case BlockContentParagraphs:
		for _, child := range content {
			if child != "paragraph" {
				return false, false
			}
		}
		return empty, true
	case BlockContentParagraphsOptionalBulletList:
		rest := content
		for len(rest) > 0 && rest[0] == "paragraph" {
			rest = rest[1:]
		}
		if len(rest) > 0 && rest[0] == "bullet_list" {
			rest = rest[1:]
		}
		if len(rest) > 0 {
			return false, false
		}
		return len(children) > 0 && children[0] != "paragraph", true
	}
	return false, false
}

// parseDisplayDirectiveOpen reads a container directive's opening line as the browser's tokenizer
// reads it (tokenizeDirectiveContainerStart, proof-editor's directive-container.ts): three or
// more colons, a name, an optional `[label]`, optional `{attributes}`, and nothing but spaces and
// tabs to the line's end. A label is the opening line's own text, which the drawing shows and the
// parse holds no block for, so it is read and dropped. Attributes that do not read, or a label
// that does not close, leave the line no directive, as they do there: that tokenizer puts the
// `{` or the `[` back and then finds the line does not end.
func parseDisplayDirectiveOpen(line string) (string, BlockValues, bool) {
	colons := colonRun(line)
	if colons < 3 {
		return "", nil, false
	}
	name, rest, ok := displayDirectiveName(line[colons:])
	if !ok {
		return "", nil, false
	}
	if strings.HasPrefix(rest, "[") {
		if rest, ok = displayDirectiveLabel(rest); !ok {
			return "", nil, false
		}
	}
	attrs := BlockValues{}
	if strings.HasPrefix(rest, "{") {
		inner, after, closed := displayDirectiveAttributes(rest)
		if !closed {
			return "", nil, false
		}
		parsed, err := parseDirectiveAttributes(inner)
		if err != nil {
			return "", nil, false
		}
		attrs, rest = parsed, after
	}
	if strings.Trim(rest, " \t") != "" {
		return "", nil, false
	}
	return name, attrs, true
}

// displayDirectiveName is the name at the start of rest as the browser's factoryName reads it
// (micromark-extension-directive's lib/factory-name.js, copied into proof-editor's
// directive-factories.ts): a run of characters that are neither Unicode punctuation nor
// whitespace, where `-` and `_` may stand inside it but neither may open or end it. It answers
// the name and what follows it.
func displayDirectiveName(rest string) (string, string, bool) {
	if rest == "" {
		return "", "", false
	}
	char, size := utf8.DecodeRuneInString(rest)
	if jsWhitespace(char) || directivePunctuation(char) {
		return "", "", false
	}
	end, last := size, char
	for end < len(rest) {
		next, width := utf8.DecodeRuneInString(rest[end:])
		if jsWhitespace(next) || directivePunctuation(next) && next != '-' && next != '_' {
			break
		}
		end, last = end+width, next
	}
	if last == '-' || last == '_' {
		return "", "", false
	}
	return rest[:end], rest[end:], true
}

// displayDirectiveLabel skips the `[label]` rest opens with as the browser's factoryLabel reads
// it with line endings disallowed: brackets balance up to maxDirectiveLabelBrackets deep, a
// backslash escapes `[`, `\` and `]`, and a label the line does not close is no label.
func displayDirectiveLabel(rest string) (string, bool) {
	balance := 0
	for index := 1; index < len(rest); index++ {
		switch rest[index] {
		case '[':
			if balance++; balance > maxDirectiveLabelBrackets {
				return "", false
			}
		case ']':
			if balance == 0 {
				return rest[index+1:], true
			}
			balance--
		case '\\':
			if index+1 < len(rest) && strings.IndexByte(`[\]`, rest[index+1]) >= 0 {
				index++
			}
		}
	}
	return "", false
}

// maxDirectiveLabelBrackets is how many brackets a directive's label may open inside one another
// before the browser's factoryLabel reads it as no label.
const maxDirectiveLabelBrackets = 32

// displayDirectiveAttributes is the text between the braces rest opens with and what follows the
// closing brace: the brace that closes them is the first one outside a quoted value, as the
// browser's factoryAttributes reads them.
func displayDirectiveAttributes(rest string) (inner, after string, closed bool) {
	quote := byte(0)
	for index := 1; index < len(rest); index++ {
		switch char := rest[index]; {
		case quote != 0:
			if char == quote {
				quote = 0
			}
		case char == '"' || char == '\'':
			quote = char
		case char == '}':
			return rest[1:index], rest[index+1:], true
		}
	}
	return "", "", false
}
