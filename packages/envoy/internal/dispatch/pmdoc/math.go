package pmdoc

import (
	"bytes"
	"slices"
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
	// closed is whether a closing fence closed the block, as fenceClosedAttr records it of a code
	// fence: one no fence closed takes every line after it while its containers go on.
	closed bool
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

// parseMathRendering is ParseRendering of markdown the renderer wrote, reading a formula between
// dollars as a math_inline and a dollar fence as a math_block where readMath says so or this build
// creates both nodes (readsMath), and a fence whose language is math as code.
func parseMathRendering(markdown string, readMath bool) (*Node, error) {
	doc, err := parseMarkdownReadingMath(markdown, fromStart, true, "", readBackBudget(), nil, readMath, true)
	if err != nil {
		return nil, err
	}
	EnsureBlockIDs(doc)
	return doc, nil
}

// ParseStoredRendering is ParseRendering of a stored rendering whose version's renderer_version is
// rendererVersion, nil where no renderer stamped it. A rendering stamped above RendererVersion is
// read with both math nodes whether or not this build may create them, as the read-back of a tree
// holding math reads them (parseMathRendering): only a renderer that creates math stands past
// RendererVersion (RendererVersion's rule), so it wrote each text dollar that would read as a
// formula escaped, and each formula the rendering spells is one its tree held. Read as
// ParseRendering reads it on a build that does not create math, each formula would become text,
// which a creating build then writes escaped. A rendering this renderer or an older one wrote, or
// one no renderer stamped, may spell text dollars bare, which the math read would turn into
// formulas its tree never held, so it is read as ParseRendering reads it. It reads and makes no
// creation legal: a write of the tree it answers is held to what this build creates as any write
// is, and keeps a formula only where the document already holds it (refuseUncreatable,
// UpdateHolding).
func ParseStoredRendering(markdown string, rendererVersion *int) (*Node, error) {
	if rendererVersion == nil || *rendererVersion <= RendererVersion {
		return ParseRendering(markdown)
	}
	return parseMathRendering(markdown, true)
}

func (mathInlineParser) Trigger() []byte { return []byte{'$'} }
func (mathInlineParser) Parse(parent ast.Node, reader gmtext.Reader, pc parser.Context) ast.Node {
	if !readsMath(pc) {
		return nil
	}
	line, segment := reader.PeekLine()
	// A `$` written as a backslash escape is text, as one written as a character reference is,
	// and keeps no following `$` from opening a formula, as Pandoc reads it: `a\$$y$` is the text
	// `a$` and the formula `y`. Only a `$` written bare keeps it from opening.
	if len(line) < 3 || line[1] == '$' || reader.PrecendingCharacter() == '$' && !oddBackslashesBefore(reader.Source(), segment.Start-1) {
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
	block := node.(*mathBlock)
	if indent < 4 && len(fence) >= block.fence && bytes.Count(fence, []byte("$")) == len(fence) {
		block.closed = true
		reader.AdvanceToEOL()
		return parser.Close
	}
	// As with a code fence, remove up to the opening fence's indentation.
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

// MathSource is a formula's source: the text of its children, which a formula holds with no
// marks.
func MathSource(node *Node) string {
	if len(node.Children) == 1 {
		return node.Children[0].Text
	}
	var source strings.Builder
	for _, child := range node.Children {
		source.WriteString(child.Text)
	}
	return source.String()
}

// emptyMathInline reports whether node is an inline formula whose canonical source
// (CanonicalInlineSource) is empty: every reader and writer here leaves such a formula out, as it
// does one with no source at all.
func emptyMathInline(node *Node) bool {
	return node.Type == "math_inline" && emptyInlineSource(MathSource(node))
}

// emptyInlineSource reports whether an inline formula's source has an empty canonical form
// (CanonicalInlineSource), in a table cell as out of one.
func emptyInlineSource(source string) bool {
	return trimInlineSource(withoutComments(source)) == ""
}

// readDropsFormula reports whether Read leaves out an inline formula whose children's text is
// source: one whose canonical source is empty (emptyInlineSource), while the installed manifest
// declares math_inline. Read asks it of each inline formula it reads (readChildren), and the walk
// that places a room's texts asks it of each inline formula element (yFragmentLocations), so each
// position the walk counts names the place Read's tree names.
func readDropsFormula(source string) bool {
	return emptyInlineSource(source) && active.Load().nodes["math_inline"]
}

// CanonicalInlineSource is the one form of an inline formula's source: what every writer writes
// between its dollars and what Go's read of a document gives, so that it reads back as itself;
// cell is whether the formula stands in a table cell. The browser editor's math.ts holds the same
// rule (canonicalInlineSource), and testdata/math-canonical-source.json holds the rows both are
// held to.
//
// A `%` that no backslash escapes, after an even run of them or none, on a line that a line
// ending follows inside the source, is dropped with the rest of that line and that line ending (a
// CRLF is one), as TeX reads a comment: the next line's leading whitespace stays, and one space is
// written where a control word (a backslash ending an odd run, then letters or `@`) would
// otherwise run into a letter or `@` the next line starts with. A `%` on the last line, and so
// every `%` of a source on one line, is kept. Then whitespace at either end is dropped: the
// White_Space characters (unicode.IsSpace) that both parsers' dollar rules refuse right after an
// opening `$` and right before a closing one. A control space that ends the source, a backslash
// ending an odd run and then a space, a tab or a line ending, is written `\space`, which KaTeX
// draws as it draws that control space; any other backslash that ends the source and escapes
// nothing, the last of an odd run, is dropped: it would escape the closing `$`. Each other line
// ending inside it, LF or CR (a CRLF is both), the line endings both parsers read, is written with
// the whitespace around it as one space: an inline formula's dollars hold one line. The `$` signs
// that no backslash escapes would close the formula: they are paired from left to right, each
// pair written `\(` and `\)`, which KaTeX reads as it reads a pair of dollars inside `\text{…}`,
// and the last, where their number is odd, written `\$`. In a table cell a `|` that ends an odd
// run of backslashes is written, with that last backslash, `\Vert`, and a space after it where a
// letter or `@` follows, which KaTeX reads into a control word: a cell writes each `|` of a source
// `\|` and reads one backslash off each again (unescapeTablePipes), and `\\|` ends the cell in
// both parsers, so `\|` has no other spelling there, and KaTeX draws `\Vert` as it draws `\|`. The
// rule is its own fixed point, and a source whose canonical form is empty is an empty formula
// (emptyInlineSource).
func CanonicalInlineSource(source string, cell bool) string {
	source = canonicalLineSource(source)
	if cell && strings.Contains(source, "|") {
		source = cellVerts(source)
	}
	return source
}

// cellVerts is source with each `|` that ends an odd run of backslashes written, with that last
// backslash, `\Vert`, and a space after it where a letter or `@` follows (CanonicalInlineSource).
func cellVerts(source string) string {
	var out strings.Builder
	written := 0
	for index := range len(source) {
		if source[index] != '|' || !oddBackslashesBefore(source, index) {
			continue
		}
		if written == 0 {
			out.Grow(len(source) + 8)
		}
		out.WriteString(source[written : index-1])
		out.WriteString(`\Vert`)
		if next := index + 1; next < len(source) && controlWordLetter(source[next]) {
			out.WriteByte(' ')
		}
		written = index + 1
	}
	if written == 0 {
		return source
	}
	out.WriteString(source[written:])
	return out.String()
}

// canonicalLineSource is CanonicalInlineSource outside a table cell.
func canonicalLineSource(source string) string {
	source = trimInlineSource(withoutComments(source))
	dollars := unescapedDollars(source)
	var out strings.Builder
	changed := false
	written, backslashes, paired := 0, 0, 0
	for index := 0; index < len(source); {
		char, width := utf8.DecodeRuneInString(source[index:])
		if unicode.IsSpace(char) {
			end, breaks := index, false
			for end < len(source) {
				space, size := utf8.DecodeRuneInString(source[end:])
				if !unicode.IsSpace(space) {
					break
				}
				breaks = breaks || space == '\n' || space == '\r'
				end += size
			}
			if breaks {
				if !changed {
					changed = true
					out.Grow(len(source) + dollars)
				}
				out.WriteString(source[written:index])
				out.WriteByte(' ')
				written = end
			}
			index, backslashes = end, 0
			continue
		}
		if char == '$' && backslashes%2 == 0 {
			if !changed {
				changed = true
				out.Grow(len(source) + dollars)
			}
			out.WriteString(source[written:index])
			switch {
			case paired%2 == 1:
				out.WriteString(`\)`)
			case paired+1 < dollars:
				out.WriteString(`\(`)
			default:
				out.WriteString(`\$`)
			}
			paired++
			written = index + 1
		}
		if char == '\\' {
			backslashes++
		} else {
			backslashes = 0
		}
		index += width
	}
	if !changed {
		return source
	}
	out.WriteString(source[written:])
	return out.String()
}

// withoutComments is source with each `%` that no backslash escapes, on a line that a line ending
// (LF, CR or CRLF) follows, dropped with the rest of that line and that line ending, and a space
// written where a control word would otherwise run into a letter the next line starts with
// (CanonicalInlineSource). A `%` on the last line is kept.
func withoutComments(source string) string {
	var out strings.Builder
	changed := false
	written := 0
	for index := 0; index < len(source); index++ {
		if source[index] != '%' || oddBackslashesBefore(source, index) {
			continue
		}
		end := strings.IndexAny(source[index:], "\n\r")
		if end < 0 {
			break
		}
		next := index + end + 1
		if source[next-1] == '\r' && next < len(source) && source[next] == '\n' {
			next++
		}
		if !changed {
			changed = true
			out.Grow(len(source))
		}
		out.WriteString(source[written:index])
		if next < len(source) && controlWordLetter(source[next]) && endsInControlWord(out.String()) {
			out.WriteByte(' ')
		}
		written = next
		index = next - 1
	}
	if !changed {
		return source
	}
	out.WriteString(source[written:])
	return out.String()
}

// controlWordLetter reports whether KaTeX reads char into a control word: an ASCII letter or `@`.
func controlWordLetter(char byte) bool {
	return 'a' <= char && char <= 'z' || 'A' <= char && char <= 'Z' || char == '@'
}

// endsInControlWord reports whether text ends in a control word: a backslash that ends an odd run
// of them, then one or more letters (controlWordLetter).
func endsInControlWord(text string) bool {
	start := len(text)
	for start > 0 && controlWordLetter(text[start-1]) {
		start--
	}
	return start < len(text) && oddBackslashesBefore(text, start)
}

// unescapedDollars is how many `$` of source no backslash escapes: those after an even run of
// backslashes, or none.
func unescapedDollars(source string) int {
	count, backslashes := 0, 0
	for index := range len(source) {
		switch source[index] {
		case '$':
			if backslashes%2 == 0 {
				count++
			}
			backslashes = 0
		case '\\':
			backslashes++
		default:
			backslashes = 0
		}
	}
	return count
}

// trimInlineSource is source with the whitespace at either end and an ending backslash that
// escapes nothing taken off, until neither is left, and an ending control space written `\space`:
// `x \` loses its backslash, then its space, and `x\ ` is `x\space`. Escaping a dollar adds
// neither, so the canonical form's ends are these.
func trimInlineSource(source string) string {
	source = strings.TrimLeftFunc(source, unicode.IsSpace)
	for {
		end := len(strings.TrimRightFunc(source, unicode.IsSpace))
		if !oddBackslashesBefore(source, end) {
			return source[:end]
		}
		if end < len(source) && strings.IndexByte(" \t\n\r", source[end]) >= 0 {
			return source[:end] + "space"
		}
		source = source[:end-1]
	}
}

// oddBackslashesBefore reports whether an odd run of backslashes ends right before text[at], so
// that the last of them escapes what stands at at.
func oddBackslashesBefore[T string | []byte](text T, at int) bool {
	run := 0
	for at-run > 0 && text[at-run-1] == '\\' {
		run++
	}
	return run%2 == 1
}

// canonicalFormula is an inline formula's children holding its canonical source
// (CanonicalInlineSource; cell is whether it stands in a table cell), and whether that differs
// from its own children. A source a child of which is no unmarked text is left as it is, for
// validateNode to refuse.
func canonicalFormula(node *Node, cell bool) ([]*Node, bool) {
	for _, child := range node.Children {
		if child.Type != "text" || len(child.Marks) != 0 {
			return node.Children, false
		}
	}
	source := MathSource(node)
	canonical := CanonicalInlineSource(source, cell)
	if canonical == source && len(node.Children) <= 1 {
		return node.Children, false
	}
	return mathText(canonical), true
}

// tableCellNode reports whether a node of nodeType is a table cell, where an inline formula's
// canonical source is a cell's (CanonicalInlineSource).
func tableCellNode(nodeType string) bool {
	return nodeType == "table_cell" || nodeType == "table_header"
}

// InTableCell reports whether the textblock stands in a table cell, as the one paragraph a cell
// holds: where an inline formula's canonical source is a cell's (CanonicalInlineSource), and where
// a write may put no block of its own.
func (at TextblockAt) InTableCell() bool {
	return slices.ContainsFunc(at.Ancestors, func(node *Node) bool { return tableCellNode(node.Type) })
}
