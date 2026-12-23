package pmdoc

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
)

// htmlFlowLinesKey holds, while a document parses, which kind of block of HTML the browser
// editor's parser opens on each line goldmark gave to a paragraph and that parser reads as opening
// one (htmlFlowKind), by where the line starts, and htmlFlowLinesAttr holds the same on the parsed
// document root afterwards (parseSource). Both parsers read the seven kinds of block CommonMark
// names, but that parser's grammar is micromark's own tokenizer where goldmark's is a handful of
// patterns (parser/html_block.go), and the two disagree at the edges: micromark takes a tab where
// those patterns take only a space, in the line's indentation, between a tag's parts and after the
// tag, and it reads a closing tag of a raw text name as a block as well. So `> </a\t>` and
// `> a\n> \t<div>` open a block of HTML in the browser and are the text of a paragraph to
// goldmark. The browser editor drops the block it reads there together with the container around
// it, so such a document cannot read back: blockRefusal refuses the paragraph, text block or setext
// heading holding such a line (htmlFlowRefusal). Where goldmark's own patterns open a block of HTML,
// Parse refuses that block (ErrBlockHTML) and a document's read takes it as the browser editor
// does, a paragraph holding one html node, where that parser reads the same block
// (blocksOfHTMLRead, browserReadsBlockOfHTML); either way the line belongs to no paragraph, so
// nothing is recorded for it, and the lines recorded here are the ones those patterns miss.
//
// A declaration opening with a lower-case letter (`<!x>`) was one of those lines until PR #2518,
// which has this package's reader open that block itself wherever micromark does
// (declarationBlockParser, opensDeclaration): goldmark's tree holds a block of HTML there now, so
// the line belongs to no paragraph and the two parsers no longer disagree about it, except where
// a tab stands in its indentation, which that parser alone still reads as a block.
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

// htmlFlowRefusal is why node, a paragraph, text block or setext heading, cannot be stored when
// the browser editor's parser reads one of its lines as opening a block of HTML (recorded, from
// htmlFlowLines), naming the first such line as source's markdown numbers it from firstLine, or
// nil where it reads none of them so. It wraps ErrBlockHTML, Parse's refusal of the block of HTML
// goldmark opens itself, because the document is unreadable for the same reason and a caller
// telling the two apart would learn nothing (docs/edits.go, unreadableReason).
//
// A node that is read alike is not refused: a block of kind 7, one complete tag and nothing else,
// runs to the first blank line, and the editor draws such a block as a paragraph holding its text
// as inline HTML (packages/proof-editor, remarkHtmlBlockParagraphs), which is goldmark's own
// reading of the one line. So the two agree where the block holds that line and nothing else: the
// line opens a block of that kind, the node holds no other line, and nothing stands between it and
// the blank line or the container's end - no block opening right under it (a heading, a list, a
// fence, a rule, a table), which goldmark reads as its own and that parser swallows, and no setext
// underline, which goldmark takes into the heading and that parser swallows the same way.
//
// A block of kind 6 runs to the first blank line as kind 7 does, and is not exempt: a tag of a
// block-level name opens kind 6 however unfinished it is, where kind 7 asks for one whole tag and
// nothing after it, and it is the unfinished tag the two read apart. `- a\n\n  \t<div x\n` is such
// a line, alone before the container's end, whose block that parser draws as a paragraph holding
// the inline HTML `<div x`, while this reader reads the text `<div x` and the writer stores it as
// `\<div x`, which reads back as text. The exemption cannot tell that tag from a whole one, so
// kind 6 is refused like the rest.
//
// A block of kinds 1 to 5 runs to an end marker of its own instead (`</script>`, `-->`, `>`, `?>`,
// `]]>`) and swallows every line up to it, blank lines among them. Where the marker ends the block
// on its own line the two do read it alike - `> \t<!-- c -->` is a paragraph holding the inline
// HTML `<!-- c -->` to both - but Parse refuses the same block written without the tab, which
// goldmark's own patterns open (ErrBlockHTML), so refusing the tab form treats the two writings
// alike there, and a document's read, which takes the block without the tab (blocksOfHTMLRead),
// refuses the tab form as well.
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

// browserReadsBlockOfHTML reports whether the browser editor's engine reads block, a block of HTML
// goldmark opened, as a paragraph holding one html node: its grammar opens a block of the same kind
// on the block's first line (htmlFlowKind). The engine's own readings show it so at the top level
// and in list items, quotes, typed blocks and footnote definitions, nested in any of those, which
// are every container a block of HTML can stand in. Goldmark's patterns open blocks that grammar
// opens none of, or one of another kind - a closing tag with a space before its name (`</ div>`),
// which that grammar reads as text, `meta`, which it reads as no block-level name, a raw text name
// that `/>` ends - so a document's read refuses each of those as Parse does, in every container.
func browserReadsBlockOfHTML(block *ast.HTMLBlock, source []byte) bool {
	// Goldmark's patterns open a block after three spaces at most and no tab, the columns a
	// container left of a tab included, so the line read without those columns opens the same kind
	// from any column.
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

// CommonMark's kind 7 needs a block boundary: a complete tag alone cannot interrupt a paragraph.
// Both parsers also treat a lazy continuation as paragraph text, so it opens no HTML block there.
func interruptsAParagraph(kind ast.HTMLBlockType) bool {
	return kind != 0 && kind != ast.HTMLBlockType7
}

// htmlFlowEnds reports whether line holds the end marker of a block of HTML of kind, which ends
// the block on that line in both parsers: `</script>`, `</pre>`, `</style>` or `</textarea>` in any
// case for kind 1, `-->` for kind 2, `?>` for kind 3, `>` for kind 4 and `]]>` for kind 5. A block of
// kind 6 or 7 has none and runs on to a blank line.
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
