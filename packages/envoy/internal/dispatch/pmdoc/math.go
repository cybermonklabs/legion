package pmdoc

import (
	"bytes"
	"strings"
	"unicode"
	"unicode/utf16"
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
var dollarLineKey = parser.NewContextKey()

// dollarLine shares held-group indexes between the tries of one line, in bytes from from.
// A try records the ends of groups it skips. If it fails, a later opener inside a skipped group
// must still be tried, but fails on reaching that group's end: the remaining scan is the earlier
// try's. A successful try consumes its groups, so later tries cannot reach their ends. These stops
// keep nested failed tries linear without hiding formulas such as `$\text{$x$}`.
type dollarLine struct {
	parent   ast.Node
	from, to int
	held     map[int]int
	passed   map[int]struct{}
}

// textGroupOpener lets lines without held-group candidates avoid a copy to string.
var textGroupOpener = []byte(`\text{`)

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
	doc, err := parseMarkdown(blockReader.withMath(readMath, true), markdown, fromStart, true, "", readBackBudget(), nil)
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

// Parse reads the formula a `$` opens as Pandoc 3.9's tex_math_dollars does (mathInlineWith).
// Where the try from the `$` fails (closingDollar), the `$` is text and the line reads on after
// it, where a later `$` may open: `$a $b$` is the text `$a ` and the formula `b`, `$x$5 y$` the
// text `$x` and the formula `5 y`, and `$\text{if $x>0$}$` one formula.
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
	tries := dollarLineOf(pc, parent, line, segment)
	end := closingDollar(tries, line, segment.Start-tries.from)
	if end < 0 {
		return nil
	}
	// The linkify guard is asked at a `$` only after this parser, so the text it split at its last
	// cut, which can end the line before, is given back before the formula follows it.
	settleCut(pc, parent)
	reader.Advance(end + 1)
	return &mathInline{value: string(line[1:end])}
}

// dollarLineOf reuses the indexes of an earlier try on this line, or builds them from this opener
// to the line's end. The same parent and segment end identify a line within its container.
func dollarLineOf(pc parser.Context, parent ast.Node, line []byte, segment gmtext.Segment) *dollarLine {
	tries, _ := pc.Get(dollarLineKey).(*dollarLine)
	if tries != nil && tries.parent == parent && tries.to == segment.Stop && segment.Start >= tries.from {
		return tries
	}
	if tries == nil {
		tries = &dollarLine{}
		pc.Set(dollarLineKey, tries)
	}
	tries.parent, tries.from, tries.to, tries.held = parent, segment.Start, segment.Stop, nil
	clear(tries.passed)
	// heldTextGroups reads a string, which a line holding no `\text{` is not copied into.
	if bytes.Contains(line, textGroupOpener) {
		tries.held = heldTextGroups(string(line))
	}
	return tries
}

// pass records that a try went past the held group that ends at end.
func (tries *dollarLine) pass(end int) {
	if tries.passed == nil {
		tries.passed = make(map[int]struct{})
	}
	tries.passed[end] = struct{}{}
}

// closingDollar returns the first `$` outside backslash pairs and held text groups, or -1 if that
// dollar cannot close or the line ends first. Whitespace before it or an ASCII digit after it
// fails the try; neither permits searching for a later closer. text begins at the opener, at
// offset at in tries' line.
func closingDollar(tries *dollarLine, text []byte, at int) int {
	end := 1
	for end < len(text) && text[end] != '$' {
		switch text[end] {
		case '\\':
			if close, held := tries.held[at+end]; held {
				tries.pass(close)
				end = close - at
			} else {
				end += 2
			}
		case '}':
			end++
			if _, passed := tries.passed[at+end]; passed {
				return -1
			}
		default:
			end++
		}
	}
	if end >= len(text) {
		return -1
	}
	previous, _ := utf8.DecodeLastRune(text[:end])
	if unicode.IsSpace(previous) || end+1 < len(text) && text[end+1] >= '0' && text[end+1] <= '9' {
		return -1
	}
	return end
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

// dropsFormula reports whether m leaves out an inline formula with the given source: its
// canonical form is empty (emptyInlineSource) and m declares math_inline. readChildren and
// yFragmentLocations use the installed manifest so the walk's positions match Read's tree.
// eachElement uses its own manifest to omit the formula's elements by the same rule.
func (m *compiledManifest) dropsFormula(source string) bool {
	return emptyInlineSource(source) && m.nodes["math_inline"]
}

// CanonicalInlineSource is the one form of an inline formula's source: what every writer writes
// between its dollars and what Go's read of a document gives, so that it reads back as itself;
// cell is whether the formula stands in a table cell. The browser editor's math.ts holds the same
// rule (canonicalInlineSource), and testdata/math-canonical-source.json holds the rows both are
// held to.
//
// A verb region is the token KaTeX 0.16.47's lexer reads from `\verb` (eachVerb): a backslash that
// ends an odd run, outside a comment, then an optional `*`, a delimiter of one UTF-16 unit (the
// high surrogate of a code point above U+FFFF), and content through the next occurrence of that
// unit. The delimiter may be LF, CR, U+2028 or U+2029, and the content holds none of them; without
// `*`, the delimiter may not be `*` or an ASCII letter either. Without a closing delimiter on its
// line there is no region. A `%` inside such a region, its delimiters included, starts no comment.
// As KaTeX reads it, no byte of a verb region is part of a run of backslashes, for this search,
// the comments and the end trim: a closing backslash delimiter escapes nothing, so the `%` of
// `\verb\x\%c` starts a comment and `\verb\x\\verb|%|` holds two regions.
//
// Elsewhere a `%` after an even run of backslashes, or none, that a line feed follows is dropped
// with everything up to that line feed and the line feed, as KaTeX 0.16.47 reads a comment: a CR
// ends no comment, and one inside it is dropped with it. The next line's leading whitespace stays.
// One space is written only where a control word (an unescaped backslash, then ASCII letters or
// `@`) would otherwise meet a letter or `@`. A verb region ends no control word. A `%` that no line
// feed follows is kept. Then White_Space (unicode.IsSpace) at either end is dropped, as both
// parsers' dollar rules refuse it beside a dollar. An ending control space (an unescaped backslash
// then space, tab, LF or CR) is written `\space`; any other ending unescaped backslash is dropped,
// since it would escape the closing `$`. A verb region that ends the source keeps all its bytes.
// Each remaining LF or CR, with the whitespace around it outside verb regions, is written as one
// space, and a verb that LF or CR delimits takes another delimiter, as below: an inline formula's
// dollars hold one line, and a verb's whitespace delimiter stays (`\verb a ` then LF then `b` is
// `\verb a  b`). The fold reads the regions once, so that line holds no LF or CR. The trim reads
// that line again, where a `\verb` a line ending cut may close at the end.
//
// On that line a `\verb` whose delimiter is a dollar, and one whose delimiter is a backslash and
// whose content holds a dollar, take the first of `|`, `!`, `+`, `/`, `:`, `;` and `=` that their
// content does not hold as their delimiter (`\verb$a$` is `\verb|a|`, and `\verb\a$b\` is
// `\verb|a\$b|`, its dollar written below), since no backslash may stand before a dollar inside
// the one and the other's delimiter is the dollar itself; so does a verb that LF or CR delimits,
// as the lines join (`\verb*` then LF, `a` and LF is `\verb*|a|`). A content that holds all seven
// takes the first code point from U+00A1 on that is no White_Space and that it does not hold. In a
// table cell no delimiter puts a backslash right before a `|`, which the cell would read with that
// backslash as a double bar: a backslash delimiter takes no content that starts with `|`, and a
// `|` none that ends in an odd run of backslashes, as the source wrote it or here, so such a verb
// takes the next delimiter of the list. There a content that holds a backslash right before a `|`
// is split between the two, each part a `\verb` of its own whose delimiter follows the same rules
// (`\verb!a\|b!` is `\verb!a\!\verb!|b!`), unless its delimiter lies above U+FFFF; and a `\verb`
// that no delimiter closes, whose delimiter is a space or a letter of `Vert`, takes another where
// its content holds such a `|`, which `\Vert ` replaces below. Where no delimiter closes a `\verb`
// on its own line of the source, its content is the rest of the line, and no delimiter taken after
// it, as the lines join or on the one line, is its delimiter, up to a U+2028 or U+2029 that ends
// the line (`\verb|x` then LF, `\verb`, LF, `a` and LF is `\verb|x \verb!a!`). A `\verb` that only
// the join makes, out of the content of a verb the source closes on its own line, is not read
// for this: its source is a KaTeX error, since a `\verb` before it closes on no line, and its
// canonical form is still a fixed point. Then `{}` follows a verb whose closing delimiter is a
// backslash wherever a backslash comes right after it, a backslash written before a dollar that
// Markdown reads bare included, or in a table cell a `|`, so that
// neither the dollar rule nor the cell rule reads that delimiter as an escape (`\verb\a\\$` is
// `\verb\a\{}\$`, and `\verb\a\|b` in a cell is `\verb\a\{}|b`, whose `|` the cell escapes). So it
// does after a verb whose closing delimiter is a backslash or White_Space and ends the source
// (`\verb\a\` and `\verb\a\ ` are `\verb\a\{}`, and `\verb a ` is `\verb a {}`): neither delimiter
// can stand before the closing `$`.
//
// On that one-line source an unescaped `\text{` whose group balances is kept whole, including
// every dollar inside it. For this test, every `{` adds depth and every `}` takes one; a run of
// backslashes and the character after it count nothing. The scan resumes after the held group's
// closing brace; where that brace is a `}` of a verb's content, the rest of that verb is a verb
// region outside the group (`\text{\verb|}$a$|}` holds `\text{\verb|}`, and is
// `\text{\verb|}\$a\$|}`). No other control word or spacing before `{` holds a group.
//
// Outside held groups each unescaped `$` is paired with the next one at the same brace depth in
// the same group, and the pair is written `\(` and `\)`. An unescaped `{` opens a group; an
// unescaped `}` closes the innermost group, leaving any pending dollar there unpaired. An
// unmatched `}` changes nothing. Braces inside verb regions take no part; a held group is one
// atom. Each unpaired dollar, and every unescaped dollar inside a verb region outside a held
// group, is written `\$`: these literal dollars cannot stand between Markdown's dollars. Here
// a run of backslashes counts every byte, as Markdown's dollar rule reads it: the `$` of
// `\verb\a\$` is escaped, and a backslash written before it would let it close the formula. The
// verb regions here are the ones the written source holds, which its next read finds; a `\verb`
// that no `(` or `)` closes yet reads to the end, since a parenthesis written after it would
// close it.
// In a table cell an escaped `|`, with its last backslash, is written `\Vert`, followed by a space
// where a letter or `@` follows. A cell escapes each remaining `|` and reads that backslash off
// again (unescapeTablePipes); `\\|` would end the cell in both parsers.
//
// KaTeX draws a valid source and its canonical form alike, with five exceptions: inside
// `\text{…}`, a space or a control word before a comment whose next line starts with whitespace
// can lose a space; a dollar inside `\verb` gains a visible backslash; the `{}` after a `\verb`
// draws the same text with one more empty group; and a verb split in a table cell draws the same
// text in one more `texttt` span per split. The rule is its own fixed point. A source whose
// canonical form is empty is an empty formula (emptyInlineSource).
func CanonicalInlineSource(source string, cell bool) string {
	source = trimInlineSource(withoutComments(source))
	if strings.ContainsAny(source, "\n\r") {
		// The one line can close a `\verb` a line ending cut, at its end: trim that line too.
		source = trimInlineSource(oneLineSource(source))
	}
	// The braces change which text groups hold their dollars, so they come before the dollars.
	source = escapedDollars(verbBraces(respelledVerbs(source, cell), cell))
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

// escapedDollars is source with each dollar unescapedDollars finds written with a backslash
// before it, in its place or as `\(` or `\)` (CanonicalInlineSource).
func escapedDollars(source string) string {
	dollars := unescapedDollars(source)
	if len(dollars) == 0 {
		return source
	}
	var out strings.Builder
	out.Grow(len(source) + len(dollars))
	written := 0
	for _, dollar := range dollars {
		out.WriteString(source[written:dollar.at])
		out.WriteByte('\\')
		out.WriteByte(dollar.replacement)
		written = dollar.at + 1
	}
	out.WriteString(source[written:])
	return out.String()
}

// oneLineSource folds each LF or CR, with the whitespace around it outside verb regions, into one
// space, and writes each verb whose delimiter is a line feed or a carriage return, which one line
// cannot hold, with freeVerbDelimiter of its content: a verb's whitespace delimiter before a line
// ending stays. It reads the regions once, so the line it writes holds no LF or CR. No delimiter it
// takes is that of a `\verb` earlier on the line it writes that no delimiter closes on its own line
// of the source, which the taken one would close on the next read (a `\verb` that only the join
// makes is not read: CanonicalInlineSource); a U+2028 or U+2029 that line keeps ends a line there,
// as respelledVerbs reads it.
func oneLineSource(source string) string {
	var verbs []verbToken
	eachVerb(source, func(verb verbToken) { verbs = append(verbs, verb) })
	// open holds the delimiters of the unclosed verbs before index on the line being written.
	var open map[rune]bool
	var out strings.Builder
	out.Grow(len(source))
	written := 0
	for index := 0; index < len(source); {
		if len(verbs) > 0 && verbs[0].start == index {
			verb := verbs[0]
			verbs = verbs[1:]
			if verb.end < 0 {
				if open == nil {
					open = make(map[rune]bool)
				}
				open[verbUnit(verb.delimiter)] = true
			} else {
				switch verb.delimiter {
				case '\n', '\r':
					content := verb.content(source)
					delimiter := freeVerbDelimiter(content, true, open)
					out.WriteString(source[written:verb.at])
					out.WriteRune(delimiter)
					out.WriteString(content)
					out.WriteRune(delimiter)
					written = verb.end
				case '\u2028', '\u2029':
					clear(open)
				}
				index = verb.end
				continue
			}
		}
		char, width := utf8.DecodeRuneInString(source[index:])
		if !unicode.IsSpace(char) {
			index += width
			continue
		}
		end, breaks, ends := index, false, false
		for end < len(source) {
			space, size := utf8.DecodeRuneInString(source[end:])
			if !unicode.IsSpace(space) {
				break
			}
			breaks = breaks || space == '\n' || space == '\r'
			ends = ends || space == '\u2028' || space == '\u2029'
			end += size
		}
		if breaks {
			out.WriteString(source[written:index])
			out.WriteByte(' ')
			written = end
		} else if ends {
			clear(open)
		}
		index = end
	}
	out.WriteString(source[written:])
	return out.String()
}

// withoutComments drops each comment outside verb regions, which ends at a line feed as KaTeX
// reads it, with that line feed and any CR inside it, and preserves control-word boundaries.
func withoutComments(source string) string {
	if !strings.Contains(source, "%") {
		return source
	}
	regions := verbRegions(source)
	var out strings.Builder
	written, verbEnd := 0, 0
	// escaped is whether an odd run of backslashes, which holds no byte of a verb region, ends
	// right before index: a verb's closing backslash escapes no `%` after it.
	word, escaped := false, false
	for index := 0; index < len(source); index++ {
		if end := regions[index]; end > index {
			verbEnd = end
		}
		char := source[index]
		if index >= verbEnd && char == '%' && !escaped {
			end := strings.IndexByte(source[index:], '\n')
			if end < 0 {
				break
			}
			next := index + end + 1
			if written == 0 {
				out.Grow(len(source))
			}
			out.WriteString(source[written:index])
			if word && next < len(source) && controlWordLetter(source[next]) {
				out.WriteByte(' ')
				word = false
			}
			written, index = next, next-1
			continue
		}
		// Keep the output's lexer state as it is written, including across dropped comments.
		if index < verbEnd {
			word, escaped = false, false
		} else if char == '\\' {
			word, escaped = false, !escaped
		} else {
			word = controlWordLetter(char) && (word || escaped)
			escaped = false
		}
	}
	if written == 0 {
		return source
	}
	out.WriteString(source[written:])
	return out.String()
}

// controlWordLetter reports whether KaTeX reads char into a control word: an ASCII letter or `@`.
func controlWordLetter(char byte) bool {
	return 'a' <= char && char <= 'z' || 'A' <= char && char <= 'Z' || char == '@'
}

// verbToken is a `\verb` KaTeX reads, or would read if a delimiter closed it: start is its
// backslash, at its delimiter, of width bytes, and end its exclusive end, or -1 where no delimiter
// closes it before lineEnd, the line terminator, or the source's end, that ends its content.
type verbToken struct {
	start, at, width, end, lineEnd int
	delimiter                      rune
}

// content is what follows the token's delimiter, up to its closing delimiter, or to the end of
// that line where none closes it.
func (verb verbToken) content(source string) string {
	if verb.end < 0 {
		return source[verb.at+verb.width : verb.lineEnd]
	}
	return source[verb.at+verb.width : verb.end-verb.width]
}

// verbLineTerminators are the units the `.` of KaTeX's verb patterns does not match.
const verbLineTerminators = "\n\r\u2028\u2029"

// eachVerb calls visit with each `\verb` of source where KaTeX 0.16.47's lexer reads one, in order.
// Its token pattern (node_modules/katex/src/Lexer.ts, tokenRegexString) reads `\verb\*([^]).*?\4`
// and `\verb([^*a-zA-Z]).*?\5` at the start of a token: a delimiter of one UTF-16 unit, a line
// terminator among them, then units that hold none, through the next unit that is the delimiter.
// A token starts at a backslash that ends an odd run, which holds no unit of a verb token, and
// not after a `%` that a combining mark does not follow, which comments out its line through the
// next line feed. A code point above U+FFFF is two units there, and its first, the high surrogate,
// is the delimiter: here such a token ends after the code point whose high surrogate closes it,
// whose second unit KaTeX then refuses.
func eachVerb(source string, visit func(verbToken)) {
	if !strings.Contains(source, `\verb`) {
		return
	}
	var line verbLine
	escaped := false
	for index := 0; index < len(source); index++ {
		char := source[index]
		switch {
		case escaped:
		case char == '%' && !combiningMarkAt(source, index+1):
			next := strings.IndexByte(source[index+1:], '\n')
			if next < 0 {
				return
			}
			index += next + 1
			continue
		case char == '\\':
			at, delimiter, width, ok := verbOpener(source, index)
			if !ok {
				break
			}
			verb := verbToken{start: index, at: at, width: width, end: -1, delimiter: delimiter}
			from := at + width
			line.reach(source, from)
			verb.lineEnd = line.end
			if strings.ContainsRune(verbLineTerminators, delimiter) {
				if closing, size := utf8.DecodeRuneInString(source[line.end:]); closing == delimiter {
					verb.end = line.end + size
				}
			} else if unit := verbUnit(delimiter); line.lastOf(source)[unit] >= from {
				// A failed candidate never searches the rest of its line. Successful searches
				// cover disjoint tokens, so all delimiter searches are linear.
				close := from + strings.IndexFunc(source[from:line.end], func(char rune) bool { return verbUnit(char) == unit })
				_, size := utf8.DecodeRuneInString(source[close:])
				verb.end = close + size
			}
			visit(verb)
			if verb.end >= 0 {
				index = verb.end - 1
				continue
			}
		}
		escaped = char == '\\' && !escaped
	}
}

// verbLine is a line of a source, up to a line terminator (verbLineTerminators) or the source's
// end, and the last offset in it of each verb delimiter unit (verbUnit), read once it is needed.
type verbLine struct {
	start, end int
	read       bool
	last       map[rune]int
}

// reach makes line the line that holds offset from, which lies at or after the line it was.
func (line *verbLine) reach(source string, from int) {
	if !line.read {
		line.read, line.end = true, lineTerminatorFrom(source, 0)
	}
	for from > line.end {
		_, size := utf8.DecodeRuneInString(source[line.end:])
		line.start = line.end + size
		line.end = lineTerminatorFrom(source, line.start)
		clear(line.last)
	}
}

// lastOf is the last offset in the line of each delimiter unit.
func (line *verbLine) lastOf(source string) map[rune]int {
	if line.last == nil {
		line.last = make(map[rune]int)
	}
	if len(line.last) == 0 {
		for offset, char := range source[line.start:line.end] {
			line.last[verbUnit(char)] = line.start + offset
		}
	}
	return line.last
}

// lineTerminatorFrom is the offset of the first line terminator at or after from, or the source's
// length.
func lineTerminatorFrom(source string, from int) int {
	if offset := strings.IndexAny(source[from:], verbLineTerminators); offset >= 0 {
		return from + offset
	}
	return len(source)
}

// verbUnit is the UTF-16 unit that KaTeX's lexer reads where char begins: char itself, or its high
// surrogate where it lies above U+FFFF.
func verbUnit(char rune) rune {
	if char > 0xffff {
		high, _ := utf16.EncodeRune(char)
		return high
	}
	return char
}

// combiningMarkAt reports whether a combining diacritical mark (U+0300 to U+036F) begins at
// offset at of source, which KaTeX's lexer reads into the token before it.
func combiningMarkAt(source string, at int) bool {
	char, _ := utf8.DecodeRuneInString(source[at:])
	return 0x300 <= char && char <= 0x36f
}

// verbRegions maps each verb token's start to its exclusive end, measured in bytes.
func verbRegions(source string) map[int]int {
	var regions map[int]int
	eachVerb(source, func(verb verbToken) {
		if verb.end < 0 {
			return
		}
		if regions == nil {
			regions = make(map[int]int)
		}
		regions[verb.start] = verb.end
	})
	return regions
}

// verbDelimiters is the order in which a `\verb` that no backslash or dollar may delimit takes
// another delimiter (respelledVerbs).
const verbDelimiters = "|!+/:;="

// respelledVerbs is source with each `\verb` that its delimiter cannot hold in the canonical form
// delimited by freeVerbDelimiter of its content (verbToken.content): one whose delimiter is a
// dollar, and one whose delimiter is a backslash and whose content holds a dollar. In a table cell
// (cell) no delimiter puts a backslash right before a `|`, which the cell would read as KaTeX's
// double bar: a backslash takes no content that starts with `|`, and a `|` none that ends in an odd
// run of backslashes, as the source wrote it or here. There a verb is split between each `|` of its
// content and the odd run of backslashes right before it, and each part takes a delimiter by the
// same rules; one whose delimiter lies above U+FFFF is not, since KaTeX reads only that delimiter's
// high surrogate and its content starts with the low one. There too a `\verb` that no delimiter
// closes takes another where its delimiter is a space or a letter of `Vert` and its content holds
// such a `|`, since the `\Vert ` cellVerts writes for that `|` would close it. No delimiter taken
// here is one of a `\verb` earlier on its line that no delimiter closes, which it would close on
// the next read. A dollar left in a content is escaped as in any verb region
// (CanonicalInlineSource).
func respelledVerbs(source string, cell bool) string {
	var out strings.Builder
	written, scanned := 0, 0
	open := make(map[rune]bool)
	eachVerb(source, func(verb verbToken) {
		if strings.ContainsAny(source[scanned:verb.start], verbLineTerminators) {
			clear(open)
		}
		scanned = verb.start
		content := verb.content(source)
		closed := verb.end >= 0
		respell := true
		switch verb.delimiter {
		case '$':
		case '\\':
			respell = strings.Contains(content, "$") || cell && strings.HasPrefix(content, "|")
		case '|':
			respell = cell && closed && oddBackslashesBefore(content, len(content))
		default:
			respell = cell && oddBarIn(content) >= 0 &&
				(closed && verb.delimiter <= 0xffff || !closed && strings.ContainsRune(" Vert", verb.delimiter))
		}
		if !respell {
			if !closed {
				open[verbUnit(verb.delimiter)] = true
			}
			return
		}
		if written == 0 {
			out.Grow(len(source) + 8)
		}
		out.WriteString(source[written:verb.at])
		written = verb.at + verb.width
		if !closed {
			delimiter := freeVerbDelimiter(content, true, open)
			out.WriteRune(delimiter)
			open[verbUnit(delimiter)] = true
			return
		}
		for first := true; content != "" || first; first = false {
			bar := len(content)
			if cell {
				if split := oddBarIn(content); split >= 0 {
					bar = split
				}
			}
			part := content[:bar]
			content = content[bar:]
			if !first {
				out.WriteString(source[verb.start:verb.at])
			}
			delimiter := freeVerbDelimiter(part, !cell || !oddBackslashesBefore(part, len(part)), open)
			out.WriteRune(delimiter)
			out.WriteString(part)
			out.WriteRune(delimiter)
		}
		written = verb.end
	})
	if written == 0 {
		return source
	}
	out.WriteString(source[written:])
	return out.String()
}

// oddBarIn is the offset of the first `|` of content that ends an odd run of backslashes, or -1.
func oddBarIn(content string) int {
	run := 0
	for index := range len(content) {
		switch content[index] {
		case '\\':
			run++
			continue
		case '|':
			if run%2 == 1 {
				return index
			}
		}
		run = 0
	}
	return -1
}

// freeVerbDelimiter is the first of verbDelimiters that content does not hold, `|` only where bar,
// or where it holds all of them the first code point from U+00A1 on that is no White_Space and
// that it does not hold, and in either case none of taken (verbUnit).
func freeVerbDelimiter(content string, bar bool, taken map[rune]bool) rune {
	for _, delimiter := range verbDelimiters {
		if (bar || delimiter != '|') && !taken[delimiter] && !strings.ContainsRune(content, delimiter) {
			return delimiter
		}
	}
	held := make(map[rune]bool)
	for _, char := range content {
		held[char] = true
	}
	delimiter := rune(0xa1)
	for held[delimiter] || taken[delimiter] || unicode.IsSpace(delimiter) || utf16.IsSurrogate(delimiter) {
		delimiter++
	}
	return delimiter
}

// verbBraces is source with `{}` after each verb region whose closing delimiter is a backslash
// where a backslash follows it, a written one before a dollar that Markdown reads bare included,
// or in a table cell (cell) a `|`, and after each whose closing delimiter is a backslash or
// White_Space where it ends the source (CanonicalInlineSource).
func verbBraces(source string, cell bool) string {
	var out strings.Builder
	written := 0
	eachVerb(source, func(verb verbToken) {
		switch {
		case verb.end < 0:
			return
		case verb.end == len(source):
			if verb.delimiter != '\\' && !unicode.IsSpace(verb.delimiter) {
				return
			}
		case verb.delimiter != '\\':
			return
		default:
			next := source[verb.end]
			if next != '\\' && (next != '$' || oddBackslashesBefore(source, verb.end)) && (!cell || next != '|') {
				return
			}
		}
		out.WriteString(source[written:verb.end])
		out.WriteString("{}")
		written = verb.end
	})
	if written == 0 {
		return source
	}
	out.WriteString(source[written:])
	return out.String()
}

// verbOpener reads the `\verb` or `\verb*` at index of source: at is where its delimiter stands,
// delimiter is that code point and width its bytes, and ok whether KaTeX may read a verb token
// with that delimiter there (CanonicalInlineSource).
func verbOpener(source string, index int) (at int, delimiter rune, width int, ok bool) {
	if !strings.HasPrefix(source[index:], `\verb`) {
		return 0, 0, 0, false
	}
	at = index + len(`\verb`)
	star := at < len(source) && source[at] == '*'
	if star {
		at++
	}
	if at == len(source) {
		return 0, 0, 0, false
	}
	delimiter, width = utf8.DecodeRuneInString(source[at:])
	letter := 'a' <= delimiter && delimiter <= 'z' || 'A' <= delimiter && delimiter <= 'Z'
	return at, delimiter, width, star || delimiter != '*' && !letter
}

// heldTextGroups indexes balanced `\text{…}` groups as Pandoc reads them, in bytes. It deliberately
// knows nothing of verb tokens: backslash runs and their following character alone escape braces
// (textGroupBraces). Each group's start is the backslash of its `\text`, whether or not a
// backslash before that one escapes it, and its end is just past its closing brace; a reader
// holds a group only at a backslash it reads as the start of a pair (unescapedDollars,
// closingDollar).
func heldTextGroups(source string) map[int]int {
	if !strings.Contains(source, `\text{`) {
		return nil
	}
	var groups map[int]int
	var pending []int
	textGroupBraces(source, false, func(at int, char byte) {
		if char == '{' {
			pending = append(pending, at)
			return
		}
		if len(pending) == 0 {
			return
		}
		open := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if opensTextGroup(source, open) {
			if groups == nil {
				groups = make(map[int]int)
			}
			groups[open-len(`\text`)] = at + 1
		}
	})
	return groups
}

// textGroupBraces calls brace with the offset of each `{` and `}` of source that heldTextGroups
// counts: a run of backslashes and the code point after it count nothing. escaped is whether a
// run of backslashes just before source takes its first code point, and the answer whether one
// at its end takes the code point after it.
func textGroupBraces(source string, escaped bool, brace func(at int, char byte)) bool {
	for index, char := range source {
		switch {
		case char == '\\':
			escaped = true
		case escaped:
			escaped = false
		case char == '{' || char == '}':
			brace(index, byte(char))
		}
	}
	return escaped
}

// opensTextGroup reports whether the `{` at open in source follows `\text`, as the brace that
// opens a held group does (heldTextGroups).
func opensTextGroup(source string, open int) bool {
	return open >= len(`\text`) && source[open-len(`\text`):open] == `\text`
}

type inlineDollar struct {
	at          int
	replacement byte
}

// unescapedDollars locates the dollars the canonical form writes with a backslash before them:
// outside held text groups each pairs at its brace depth, and inside verb regions each stays a
// dollar. A held group holds only its own bytes: where a `}` of a verb region's content closes
// the group, that region holds each dollar after the group's end as any verb region does. A run
// of backslashes counts every byte here, a verb region's too, as Markdown's dollar rule reads it
// (closingDollar): a `$` it reads as escaped needs no backslash, and one it reads bare gets one. A
// `\verb` that no `(` or `)` closes yet reads to the end, since a parenthesis written after it
// would close it on the next read.
func unescapedDollars(source string) []inlineDollar {
	if !strings.Contains(source, "$") {
		return nil
	}
	held := heldTextGroups(source)
	// The verb regions in order, each read once: by the loop where it starts, or by the jump over
	// the held group it starts in.
	var verbs []verbToken
	eachVerb(source, func(verb verbToken) {
		switch {
		case verb.end >= 0:
		case verb.delimiter == '(' || verb.delimiter == ')':
			verb.end = len(source)
		default:
			return
		}
		verbs = append(verbs, verb)
	})
	var dollars []inlineDollar
	pending := []int{-1}
	backslashes, verbEnd := 0, 0
	for index := 0; index < len(source); index++ {
		if len(verbs) > 0 && verbs[0].start == index {
			verbEnd = max(verbEnd, verbs[0].end)
			verbs = verbs[1:]
		}
		char := source[index]
		switch {
		case index < verbEnd:
			if char == '$' && backslashes%2 == 0 {
				dollars = append(dollars, inlineDollar{index, '$'})
			}
		case backslashes%2 == 1:
		case held[index] > index:
			end := held[index]
			for ; len(verbs) > 0 && verbs[0].start < end; verbs = verbs[1:] {
				verbEnd = max(verbEnd, verbs[0].end)
			}
			index, backslashes = end-1, 0
			continue
		default:
			switch char {
			case '$':
				dollars = append(dollars, inlineDollar{index, '$'})
				depth := len(pending) - 1
				if open := pending[depth]; open >= 0 {
					dollars[open].replacement, dollars[len(dollars)-1].replacement = '(', ')'
					pending[depth] = -1
				} else {
					pending[depth] = len(dollars) - 1
				}
			case '{':
				pending = append(pending, -1)
			case '}':
				if len(pending) > 1 {
					pending = pending[:len(pending)-1]
				}
			}
		}
		if char == '\\' {
			backslashes++
		} else {
			backslashes = 0
		}
	}
	return dollars
}

// trimInlineSource is source with the whitespace at either end and an ending backslash that
// escapes nothing taken off, until neither is left, and an ending control space written `\space`:
// `x \` loses its backslash, then its space, and `x\ ` is `x\space`. The last verb region keeps
// all its bytes, none of which is part of the ending run of backslashes (CanonicalInlineSource).
func trimInlineSource(source string) string {
	source = strings.TrimLeftFunc(source, unicode.IsSpace)
	verbEnd := 0
	for _, end := range verbRegions(source) {
		verbEnd = max(verbEnd, end)
	}
	for {
		end := max(len(strings.TrimRightFunc(source, unicode.IsSpace)), verbEnd)
		run := 0
		for end-run > verbEnd && source[end-run-1] == '\\' {
			run++
		}
		if run%2 == 0 {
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
// from its own children. A formula that is not plain (plainFormula) is left as it is, for
// validateNode to refuse.
func canonicalFormula(node *Node, cell bool) ([]*Node, bool) {
	if !plainFormula(node) {
		return node.Children, false
	}
	source := MathSource(node)
	canonical := CanonicalInlineSource(source, cell)
	if canonical == source && len(node.Children) <= 1 {
		return node.Children, false
	}
	return mathText(canonical), true
}

// plainFormula reports whether each child of formula is a text under no mark, the only source Read
// puts in canonical form (canonicalFormula).
func plainFormula(formula *Node) bool {
	for _, child := range formula.Children {
		if child.Type != "text" || len(child.Marks) != 0 {
			return false
		}
	}
	return true
}
