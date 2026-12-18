package pmdoc

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	value    string
	from, to int
}

func (n *mathInline) Kind() ast.NodeKind            { return kindMathInline }
func (n *mathInline) Dump(source []byte, level int) { ast.DumpHelper(n, source, level, nil, nil) }

type mathBlock struct {
	ast.BaseBlock
	fence, indent int
	end           int
	// closed is whether a closing fence closed the block, as fenceClosedAttr records it of a code
	// fence: one no fence closed takes every line after it while its containers go on.
	closed bool
}

func (n *mathBlock) Kind() ast.NodeKind            { return kindMathBlock }
func (n *mathBlock) Dump(source []byte, level int) { ast.DumpHelper(n, source, level, nil, nil) }
func (n *mathBlock) IsRaw() bool                   { return true }

// formulaFenceEnd leaves a closing line's ending outside the formula's range:
// a fence at EOF holds the same formula as one followed by another block.
func formulaFenceEnd(source []byte, end int) int {
	if end > 0 {
		if ending := lineEndingStart(source, end); ending >= 0 {
			return ending
		}
	}
	return end
}

type mathInlineParser struct{}

var readMathKey = parser.NewContextKey()
var keepMathCodeKey = parser.NewContextKey()
var dollarLineKey = parser.NewContextKey()
var mathTextRangesKey = parser.NewContextKey()

// cutReadKey marks a cut read (DisplayGrammar.Cut), on every build: a formula on its last line
// may be one the cut left open (dollarLine). A cut read in the base grammar reads no formula.
var cutReadKey = parser.NewContextKey()

// cutMathKey marks a cut read on a build that creates math (DisplayGrammar.Cut): that build's
// dashboard draws each code block whose language is math as a formula, so the read answers a
// math-language fence the cut leaves open as code with no language (mathFenceAsCodeAttr).
var cutMathKey = parser.NewContextKey()

// mathAllowedAt keeps the base reading throughout a block a cut left open,
// including dollars in its source that would otherwise become inline formulas.
func mathAllowedAt(reader gmtext.Reader, pc parser.Context) bool {
	if !readsMath(pc) {
		return false
	}
	ranges, _ := pc.Get(mathTextRangesKey).([]textRange)
	if len(ranges) == 0 {
		return true
	}
	_, position := reader.Position()
	at, _ := slices.BinarySearchFunc(ranges, position.Start, func(span textRange, at int) int {
		if span.stop <= at {
			return -1
		}
		return 1
	})
	return at == len(ranges) || position.Start < ranges[at].start
}

// unclosedMathRanges uses the parser's closing-fence verdict, not a second
// delimiter scan: a container can end a formula before the text itself ends.
func unclosedMathRanges(root ast.Node, source []byte) []textRange {
	var ranges []textRange
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		end := 0
		switch block := node.(type) {
		case *mathBlock:
			if !block.closed {
				end = block.end
			}
		case *ast.FencedCodeBlock:
			formula, _ := block.Attribute(mathFenceAttr)
			_, closed := block.Attribute(fenceClosedAttr)
			if formula == true && !closed {
				end = max(0, block.Pos())
				for end < len(source) && source[end] != '\r' && source[end] != '\n' {
					end++
				}
				if lines := block.Lines(); lines.Len() > 0 {
					end = max(end, lines.At(lines.Len()-1).Stop)
				}
			}
		}
		if end > 0 {
			start := max(0, node.Pos())
			start = bytes.LastIndexByte(source[:start], '\n') + 1
			ranges = append(ranges, textRange{start, end})
		}
		return ast.WalkContinue, nil
	})
	return ranges
}

// dollarLine is what the tries of one piece of a physical line share. A piece runs from its first
// try's opener to the line's first CR after it, or to the line's end (to): goldmark ends a
// paragraph's line only at an LF, and no formula crosses a CR either. The parent, the physical
// line's segment stop (stop) and an opener between from and to identify it, so the piece's tries
// scan for its CR once, and a try after that CR starts a new piece.
//
// The piece's held-group indexes count in bytes from from, which the first try to pass the early
// checks moves to its own opener when it builds them (index). A try records the ends of groups it
// skips. If it fails, a later opener inside a skipped group must still be tried, but fails on
// reaching that group's end: the remaining scan is the earlier try's. A successful try consumes
// its groups, so later tries cannot reach their ends. These stops keep nested failed tries linear
// without hiding formulas such as `$\text{$x$}`.
//
// On the last line of a cut read's text (cut), the cut may have taken the rest of the line. A try
// whose verdict the rest could change - its closer would lie past the cut, or it passes a `\text{`
// whose group the cut left open, which could close past the cut and hold its dollars - fails, and
// so does every later try on the piece (uncertain): in the uncut text that try's formula may hold
// them. A closer that ends the text still closes, since a text that ends there reads the same.
type dollarLine struct {
	parent         ast.Node
	from, to, stop int
	indexed        bool
	cut, uncertain bool
	held           map[int]int
	passed         map[int]struct{}
}

// textGroupOpener lets lines without held-group candidates avoid a copy to string.
var textGroupOpener = []byte(`\text{`)

var mathFenceAttr = []byte("pmdoc-math-fence")

// mathFenceAsCodeAttr marks a fence whose language is math that a cut read leaves open, or reads
// inside a math form the cut leaves open. It is answered as code with no language, as a creating
// dashboard draws every code block whose language is math as a formula.
var mathFenceAsCodeAttr = []byte("pmdoc-math-fence-as-code")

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

// readsMath reports whether the parse run in pc reads a formula between dollars and a dollar fence
// as math: as its reader chose (markdownReader's math, parseInlineWithDefinitions,
// ParseInlineHolding), or, where it chose nothing, as this build creates both math nodes
// (createsMath), which it records for the rest of the parse.
func readsMath(pc parser.Context) bool {
	if allowed, ok := pc.Get(readMathKey).(bool); ok {
		return allowed
	}
	allowed := createsMath()
	pc.Set(readMathKey, allowed)
	return allowed
}

// writesMath is the one rule for whether a document's Markdown is written in the math grammar,
// each formula between dollars or in a dollar fence and each text dollar that would read as one
// escaped, where holds says whether the document holds math (holdsMath): where it holds math or
// this build creates both math nodes. The rendering (renderBlocks) and an exchange's inline bodies
// (RenderExchange) are written by it, a read-back of the rendering (readBackWritten,
// ReadBackBlock) reads by it, so each reads the grammar its writer wrote, and a stored rendering's
// stamp follows it (WritesMath).
func writesMath(holds bool) bool {
	return holds || createsMath()
}

// WritesMath reports whether this build's rendering of doc is written in the math grammar
// (writesMath), so that a stored rendering of doc is stamped by the grammar its writer chose (docs'
// renderStampOf): a read of a rendering written in the math grammar reads its formulas as math
// nodes, and one written in the base grammar may spell a text dollar bare. An inline formula whose
// canonical source is empty counts for nothing, as the renderer writes no formula for it.
func WritesMath(doc *Node) bool {
	return writesMath(holdsMath(doc))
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

// ParseRendered reads markdown the server rendered from an existing tree, in the grammar that
// render used (WritesMath, Layout.WritesMath; a stored version's stamp, ParseStoredRendering):
// a formula between dollars as a math_inline and a dollar fence as a math_block where math says
// so and as text where it does not, whatever this build creates, and a fence whose language is
// math as code. Its tables' padding spends the read-back's budget. It is no reader of fresh
// request input: a write's markdown keeps its write parser and this build's creation gate, so a
// write admits no syntax this build does not create.
func ParseRendered(markdown string, math bool) (*Node, error) {
	return parseRendered(markdown, math, mintBlockID)
}

// parseRendered is ParseRendered with mint minting the id of every block the markdown leaves
// without one, under ParseWithBlockIDs' contract for mint: the one body of ParseRendered and
// ParseRenderingWithBlockIDs, so both read a rendering with one reader and one budget.
func parseRendered(markdown string, math bool, mint func() string) (*Node, error) {
	doc, err := parseMarkdown(blockReader.withMath(math, true), markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), nil)
	if err != nil {
		return nil, err
	}
	ensureBlockIDs(doc, mint)
	return doc, nil
}

// ParseStoredRendering is ParseRendering of a stored rendering whose version's renderer_version is
// rendererVersion, nil where no renderer stamped it, read by its stamp alone and never by what this
// build creates. A rendering stamped at or above MathRendererVersion is read with both math nodes,
// as the read-back of a tree holding math reads them (ParseRendered): its writer used the
// math grammar (WritesMath), so it escaped each text dollar that would read as a formula, and
// every formula the rendering spells is one its tree held. Read as ParseRendering reads it on a
// build that does not create math, each formula would become text, which a creating build then
// writes escaped. Every other rendering may spell text dollars bare, which the math read would
// turn into formulas its tree never held, so it is read with every dollar as text on every build:
// a base-grammar rendering of this release, one an older renderer wrote, one a newer renderer that
// creates no math wrote (a stamp above RendererVersion and below MathRendererVersion), and one no
// renderer stamped. Reading makes no creation legal: a write of the tree it answers is held to
// what this build creates as any write is, and keeps a formula only where the document already
// holds it (refuseUncreatable, UpdateHolding).
func ParseStoredRendering(markdown string, rendererVersion *int) (*Node, error) {
	return ParseRendered(markdown, StampReadsMath(rendererVersion))
}

// StampReadsMath reports whether a stored rendering stamped stamp (a version's renderer_version,
// nil where no renderer stamped it) is read in the math grammar: at or above MathRendererVersion,
// whatever this build creates. It is ParseStoredRendering's choice, which every comparison of a
// stored rendering takes for that rendering's side (RenderingOf, FragmentReadsAs,
// RenderingOutline's readMath).
func StampReadsMath(stamp *int) bool {
	return stamp != nil && *stamp >= MathRendererVersion
}

// ReadsAlikeInEitherGrammar reports whether markdown, a stored rendering or a slice of one, reads
// as one tree in the math grammar and in the base grammar, as a stored rendering is read
// (ParseRendered, a math-language fence as code in both): where it holds no `$`, the one byte
// either math parser opens on (mathInlineParser's and mathBlockParser's Trigger), the two reads
// are one parse. Markdown holding a `$` may read otherwise in the two, as `$y$` does, a formula in
// one and text in the other.
func ReadsAlikeInEitherGrammar(markdown string) bool {
	return !strings.Contains(markdown, "$")
}

// ReadsApart reports whether markdown, a stored rendering or a slice of one, read in the grammar
// math names and in the grammar otherMath names, may be two trees: where the two grammars differ
// and markdown holds a `$` (ReadsAlikeInEitherGrammar). Two readings of the same bytes are one text
// unless it holds, so a comparison of two sides' readings, or a key that keeps them apart, looks
// at their grammars only where it does.
func ReadsApart(markdown string, math, otherMath bool) bool {
	return math != otherMath && !ReadsAlikeInEitherGrammar(markdown)
}

// mayHoldMathFence reports whether markdown may hold a fenced code block whose language is math:
// where it holds the word math, as the info string of every such fence does. Markdown without the
// word holds no such fence, so no grammar can read one in it as a formula.
func mayHoldMathFence(markdown string) bool {
	return strings.Contains(markdown, "math")
}

// holdsMathFence reports whether tree holds a code block whose language is math.
func holdsMathFence(tree *Node) bool {
	held := false
	Walk(tree, func(node *Node) bool {
		attrs, code := node.Attrs.Core.(CodeBlockAttrs)
		held = code && node.Type == "code_block" && attrs.Language.Value() == "math"
		return !held
	})
	return held
}

// UnheldError is InputGrammarText's refusal of a text the input grammar cannot hold as its stamp
// reads it: Holds names what the text holds that the input grammar has no spelling for.
type UnheldError struct{ Holds string }

func (e *UnheldError) Error() string { return "it holds " + e.Holds }

// InputGrammarText is text, cut from a stored rendering whose stamp reads it in the grammar
// stampMath names (StampReadsMath), written in this build's input grammar, the grammar this build
// reads text with no stamp in (DisplayGrammarNow), so that it reads there as its stamp read it.
// Where the two grammars are one, or text holds no `$` (ReadsApart), that is text byte for byte.
// Otherwise text is read by its stamp (ParseRendered) and written again by the writer
// (RenderWritingMath), which writes in that same grammar (createsMath), without the line feed that
// ends what the writer writes: a base-grammar `$x$` written for the math grammar is `\$x\$`, text
// in both.
//
// Where the input grammar cannot hold text as its stamp reads it, the refusal is an *UnheldError
// naming what text holds. The writer writes a tree holding a formula in the math grammar, which
// the base grammar has no spelling for. A stored rendering's read keeps a fence whose language is
// math as code in either grammar, so where the input grammar reads that fence as a formula, a text
// holding one has no spelling there either, whatever its stamp. Which fence the input grammar
// reads as a formula is fenceFormula's rule (DisplayGrammar.fenceFormula), and text is read for
// such a fence only where it may hold one (mayHoldMathFence). A refusal of the reader is answered
// as it is, and one of the writer, which comes after the text was read, wrapped in an error that
// names the write. A panic of either (ErrPanic) is answered as it is.
func InputGrammarText(text string, stampMath bool) (string, error) {
	now := DisplayGrammarNow()
	apart := ReadsApart(text, stampMath, now.math)
	fenceFormula := now.fenceFormula() && mayHoldMathFence(text)
	if !apart && !fenceFormula {
		return text, nil
	}
	tree, err := ParseRendered(text, stampMath)
	if err != nil {
		return "", err
	}
	if fenceFormula && holdsMathFence(tree) {
		return "", &UnheldError{Holds: "a code block whose language is math, which this build cannot write as code: " +
			"it creates math, and the input grammar reads that fence as a formula"}
	}
	if !apart {
		return text, nil
	}
	written, wroteMath, err := RenderWritingMath(tree)
	if errors.Is(err, ErrPanic) {
		return "", err
	}
	if err != nil {
		return "", fmt.Errorf("write it in this build's input grammar: %w", err)
	}
	if wroteMath != now.math {
		return "", &UnheldError{Holds: "a formula, which this build cannot write: it creates no math, " +
			"and the input grammar has no formula"}
	}
	return strings.TrimSuffix(written, "\n"), nil
}

// GrammarOf is the grammar that tells markdown read in the grammar math names apart from the
// same bytes read in the other grammar: math where markdown holds a `$`, and the base grammar
// (false) where it reads alike in either grammar (ReadsAlikeInEitherGrammar). A key of a reading
// holds it rather than math, so dollar-free bytes read in the two grammars share one key, as they
// share one tree, and bytes holding a `$` take one key in each grammar.
func GrammarOf(markdown string, math bool) bool {
	return math && !ReadsAlikeInEitherGrammar(markdown)
}

func (mathInlineParser) Trigger() []byte { return []byte{'$'} }

// Parse reads the formula a `$` opens as Pandoc 3.9's tex_math_dollars does (mathInlineWith).
// Where the try from the `$` fails (closingDollar), the `$` is text and the line reads on after
// it, where a later `$` may open: `$a $b$` is the text `$a ` and the formula `b`, `$x$5 y$` the
// text `$x` and the formula `5 y`, and `$\text{if $x>0$}$` one formula. A `$` right after the
// closing dollar of a formula opens as any other does: `$x$$y$` is the formulas `x` and `y`. No
// formula crosses a line ending, a CR among them, as the browser's reader reads one.
func (mathInlineParser) Parse(parent ast.Node, reader gmtext.Reader, pc parser.Context) ast.Node {
	if !mathAllowedAt(reader, pc) {
		return nil
	}
	line, segment := reader.PeekLine()
	// Goldmark ends a paragraph's line only at an LF, so the try's line ends at its first CR too:
	// neither the closing dollar nor a held text group is read past it, and a try after that CR
	// reads a piece of its own (dollarLineOf).
	tries := dollarLineOf(pc, parent, reader.Source(), line, segment)
	if tries.uncertain {
		return nil
	}
	line = line[:len(line)-(segment.Stop-tries.to)]
	// A `$` written as a backslash escape is text, as one written as a character reference is,
	// and keeps no following `$` from opening a formula, as Pandoc reads it: `a\$$y$` is the text
	// `a$` and the formula `y`. A formula's closing dollar, which that formula took, keeps none
	// from opening either (followsFormula). Only a text `$` written bare keeps it from opening.
	if len(line) < 3 || line[1] == '$' || reader.PrecendingCharacter() == '$' &&
		!followsFormula(parent) &&
		!oddBackslashesBefore(reader.Source(), segment.Start-1) {
		return nil
	}
	next, _ := utf8.DecodeRune(line[1:])
	if unicode.IsSpace(next) {
		return nil
	}
	tries.index(line, segment.Start)
	end := closingDollar(tries, line, segment.Start-tries.from)
	if end < 0 {
		return nil
	}
	// The linkify guard is asked at a `$` only after this parser, so the text it split at its last
	// cut, which can end the line before, is given back before the formula follows it.
	settleCut(pc, parent)
	reader.Advance(end + 1)
	return &mathInline{value: string(line[1:end]), from: segment.Start, to: segment.Start + end + 1}
}

// followsFormula reports whether the last node goldmark's inline loop gave parent is a formula, so
// that the `$` right before the character the loop offers next is that formula's closing dollar:
// the loop appends the text it read since its last inline node as parent's last child before it
// offers a parser the next character (escapedTilde).
func followsFormula(parent ast.Node) bool {
	_, formula := parent.LastChild().(*mathInline)
	return formula
}

// dollarLineOf is the piece of the physical line that holds this opener: an earlier try's, or one
// read from this opener, whose end is the line's first CR after it or the line's end. A piece read
// here holds no held-group indexes yet (index).
func dollarLineOf(pc parser.Context, parent ast.Node, source, line []byte, segment gmtext.Segment) *dollarLine {
	tries, _ := pc.Get(dollarLineKey).(*dollarLine)
	if tries != nil && tries.parent == parent && tries.stop == segment.Stop &&
		segment.Start >= tries.from && segment.Start <= tries.to {
		return tries
	}
	if tries == nil {
		tries = &dollarLine{}
		pc.Set(dollarLineKey, tries)
	}
	tries.parent, tries.from, tries.to, tries.stop = parent, segment.Start, segment.Stop, segment.Stop
	tries.indexed, tries.held = false, nil
	clear(tries.passed)
	tries.uncertain = false
	tries.cut = pc.Get(cutReadKey) == true && bytes.IndexAny(source[segment.Start:], "\r\n") < 0
	if cr := bytes.IndexByte(line, '\r'); cr >= 0 {
		tries.to -= len(line) - cr
	}
	return tries
}

// index builds the piece's held-group indexes once, from opener, the first of its tries to pass
// the early checks, whose line up to the piece's end is line: the tries before it read none of
// them, and the later tries share them.
func (tries *dollarLine) index(line []byte, opener int) {
	if tries.indexed {
		return
	}
	tries.indexed, tries.from = true, opener
	// heldTextGroups reads a string, which a line holding no `\text{` is not copied into.
	if bytes.Contains(line, textGroupOpener) {
		tries.held = heldTextGroups(string(line))
	}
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
				if tries.cut && bytes.HasPrefix(text[end:], textGroupOpener) {
					tries.uncertain = true
					return -1
				}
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
		tries.uncertain = tries.cut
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
	if !mathAllowedAt(reader, pc) {
		return nil, parser.NoChildren
	}
	line, segment := reader.PeekLine()
	indent, offset := util.IndentWidth(line, reader.LineOffset())
	fence := bytes.Trim(line[offset:], " \t\n")
	if indent >= 4 || len(fence) < 2 || bytes.Count(fence, []byte("$")) != len(fence) {
		return nil, parser.NoChildren
	}
	reader.AdvanceToEOL()
	// Each line the formula holds ends at a CR no line feed follows, as micromark ends it, so the
	// containers around the formula take their prefix after it too (lastLineColumns).
	reader.(*lastLineColumns).splitNext = true
	return &mathBlock{fence: len(fence), indent: indent, end: segment.Stop}, parser.NoChildren
}
func (mathBlockParser) Continue(node ast.Node, reader gmtext.Reader, _ parser.Context) parser.State {
	line, segment := reader.PeekLine()
	indent, offset := util.IndentWidth(line, reader.LineOffset())
	fence := bytes.Trim(line[offset:], " \t\r\n")
	block := node.(*mathBlock)
	block.end = segment.Stop
	if indent < 4 && len(fence) >= block.fence && bytes.Count(fence, []byte("$")) == len(fence) {
		block.closed = true
		block.end = formulaFenceEnd(reader.Source(), segment.Stop)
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
	reader.(*lastLineColumns).splitNext = true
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

// WithoutChild is textblock less its child at index, with the text on each side of it joined where
// both carry the same marks (joinTexts). An edit that leaves an inline formula empty takes it out
// so: no writer writes such a formula (asWritten) and no read makes one (readChildren), so what
// reads the edit's tree before it is written reads the runs and positions the writer writes.
func WithoutChild(textblock *Node, index int) *Node {
	children := make([]*Node, 0, len(textblock.Children)-1)
	children = append(append(children, textblock.Children[:index]...), textblock.Children[index+1:]...)
	copied := *textblock
	copied.Children = joinTexts(children)
	return &copied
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

// inlineFormulaMarkdown spells one inline source in a paragraph, or in a one-column table cell.
func inlineFormulaMarkdown(source string, cell bool) string {
	markdown := "Before $" + escapeTablePipes(source, cell) + "$ after.\n"
	if cell {
		markdown = "| h |\n| --- |\n| " + strings.TrimSuffix(markdown, "\n") + " |\n"
	}
	return markdown
}

// readsBackAsItself asks the Markdown reader whether the writer's dollar spelling holds exactly
// this source. Math is enabled independently of the creation gate, as on a creating build. The
// Goldmark tree is inspected before conversion or writing; this read never canonicalizes a source.
func readsBackAsItself(source string, cell bool) bool {
	// The reader ends a formula's try at a CR or an LF, so a source holding one never reads back,
	// and a long source of many lines is not parsed to learn it.
	if strings.ContainsAny(source, "\r\n") {
		return false
	}
	markdown := inlineFormulaMarkdown(source, cell)
	root, err := blockReader.withMath(true, true).parse([]byte(nulAsReplacement(markdown)), false, readBackBudget(), fromStart)
	if err != nil {
		return false
	}
	count, same := 0, false
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if formula, ok := node.(*mathInline); entering && ok {
			count++
			same = formula.value == source
			if count > 1 || !same {
				return ast.WalkStop, nil
			}
		}
		return ast.WalkContinue, nil
	})
	return count == 1 && same
}

// CanonicalInlineSource keeps source byte for byte when Markdown reads it back from its own
// dollar spelling, in a table cell where cell says. Every rewrite below reaches only a source
// that does not read back that way. It is the source every writer writes and Go's document read
// gives. The browser's canonicalInlineSource and testdata/math-canonical-source.json share the rule.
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
// since it would escape the closing `$`. A verb region that ends the source keeps all its bytes,
// and a token `\char` takes there keeps its character (below).
// Each remaining LF or CR, with the whitespace around it outside verb regions, is written as one
// space: an inline formula's dollars hold one line. The fold reads the regions once, leaving
// their whitespace delimiters intact until respelling (`\verb a ` then LF then `b` becomes
// `\verb|a| b`). The trim reads that line again, where a verb a line ending cut may close at the
// end, and reads the respelled line where a source region no longer shields its ending.
//
// Every `\verb` and `\verb*`, closed or unclosed on its line, keeps its delimiter only where it
// is one of `|`, `!`, `+`, `/`, `:`, `;` and `=`, its content does not hold it, and the cell and
// open-set rules below allow it. Otherwise it takes the first of that list its content does not
// hold. A content that holds all seven takes the first fallback it does not hold: a code point
// from U+00A1 to U+FFFF that is no White_Space and no surrogate (verbFallback). KaTeX reads a
// delimiter as one UTF-16 unit, so a code point above U+FFFF is none, and a content holds the two
// surrogates of each such code point it holds. Thus `\verb$a$` is `\verb|a|`, `\verb\a$b\` is
// `\verb|a\$b|` (its dollar written below), and `\text{\verb\a}a\$y$}` is
// `\text{\verb|a}a|\(y\)}`, which KaTeX draws as `a}ay`.
//
// In a table cell no delimiter puts a backslash right before a `|`: a `|` takes no content that
// ends in an odd run of backslashes. A content holding a backslash right before a `|` is split
// between the two, each part a verb whose delimiter follows the same rule (`\verb!a\|b!` is
// `\verb!a\!\verb!|b!`). An unclosed verb's content is the rest of its written line, after later
// verbs and cell bars have their final spelling. No delimiter taken is that of an earlier verb
// left unclosed on that line, up to a U+2028 or U+2029 that survives there (`\verb|x` then LF,
// `\verb`, LF, `a` and LF is `\verb|x \verb!a!`). A verb that only the join makes is read on the
// joined line; its source was a KaTeX error.
//
// A closed verb whose content holds every free listed delimiter and fallback is split repeatedly.
// From left to right, each piece ends just before the code point that would complete that set;
// a cell's `|` is not counted because the piece may end in an odd run of backslashes. Each piece
// then takes a delimiter by the same rules. Three copies of all candidates require four pieces.
// Listed open delimiters are reserved first. Closed fallback choices come before open fallback
// choices, so an open verb avoids later verbs' final delimiters rather than provisional ones, and
// no closed verb takes the delimiter of an earlier unclosed verb of its line. If no delimiter can
// keep a verb open, its line's first unclosed verb is closed at the line's end and split as
// needed. Its content includes the final spelling of later verbs on that line. Its source was a
// KaTeX error. The passes run once more to read the newly closed content.
//
// On that one-line source an unescaped `\text{` whose group balances holds its dollars wherever
// it opens: one in a verb's content is held too, as Markdown's dollar rule, which knows no verbs,
// holds it (`\verb|\text{$x$}|` stays as it is). For this test, every `{` adds depth and every `}`
// takes one; a run of backslashes and the character after it count nothing. A held group holds
// only its own bytes: where its closing brace is a `}` of a verb's content, the rest of that verb
// is a verb region outside the group (`\text{\verb|}$a$|}` holds `\text{\verb|}`, and is
// `\text{\verb|}\$a\$|}`). No other control word or spacing before `{` holds a group.
//
// Each unescaped `$` outside verb regions is paired with the next one at the same brace depth in
// the same group, counting braces as KaTeX's lexer reads them: backslash pairs escape the next
// character, and verb regions, which the lexer reads as single tokens, hide every brace they hold.
// An unescaped `{` opens a group; an unescaped `}` closes the innermost group, leaving any pending
// dollar there unpaired. An unmatched `}` changes nothing. A pair wholly inside one held group
// stays as it is. Every other pair is written `\(` and `\)`, including a pair whose first dollar
// is held and whose second is not: a brace inside a verb can end Markdown's held group before
// KaTeX's group ends (`\text{$\verb|}|$}` is `\text{\(\verb|}|\)}`). In text mode KaTeX's `$` and
// `\(` open the same math body, closed by `$` and `\)` respectively (functions/math.ts), so this
// keeps their drawing and leaves no dollar at which Markdown would end the formula.
// Each unpaired dollar outside held groups, and every unescaped dollar inside a verb region
// outside a held group, is written `\$`: these literal dollars cannot stand between Markdown's
// dollars. Here a run of backslashes counts every byte, as Markdown's dollar rule reads it: a
// dollar the run already escapes needs no further backslash. The held groups and verb regions are
// the ones the written source holds, which its next read finds.
//
// Some tokens are data to KaTeX rather than commands, braces or math shifts. After the backtick of
// `\char` (an unescaped backslash outside verb regions and comments, then `char` and no further
// letter or `@`, then any spaces, tabs, LFs and CRs, then any comments, then the backtick),
// KaTeX's `\char` macro takes the next lexer token after any comments, whole and unexpanded, as
// its character (src/macros.ts), wherever it stands: a run of whitespace, a control space, one
// code point with its combining marks, a verb token, a control word with the whitespace after it,
// or a control symbol. No `\char` starts inside that token: where it is another `\char`, the
// backtick after it is text and a `$` after that backtick is a math shift. A brace in it opens or
// closes no group. A `$` in it pairs with nothing, stays as it is inside a held group and is
// written `\$` outside one, since `\char` reads the control symbol `\$` as the same character.
//
// That character is the token's first UTF-16 unit, or the unit after its backslash, and U+0020
// for a run of whitespace and for a control space. No pass changes it. Before any other pass, such
// a token that the passes would read as a `\verb` (verbOpener) is written `v`, the character
// `\char` reads from it (charVerbsAsV): a closed verb, and the control word `\verb` with the
// whitespace after it, where its delimiter closes nothing on its line. That delimiter and the rest
// of the line are then source of their own, as KaTeX reads them: `\char`\verb!a\|b!` is
// `\char`v`, and `\char`\verb{x`, an LF and `{y}}` is `\char`v{x {y}}`, where a new delimiter, a
// split or the line the fold joins would make another verb. That pass reads the source as
// written, its comments as KaTeX skips them, since dropping a comment joins its line to the next.
// Where the end trim would take the character, with the whitespace, the control space or the
// backslash before White_Space that ends the source, the backtick and the token are written as
// the character's decimal number, which the macro reads as the same character: `\char` ` and
// `\char`\ ` are `\char32`. A `\char` whose backtick ends the source is a KaTeX error, and
// `\char`\space` draws `s`. The trim takes only whitespace after the character off a longer token
// (`\char`\alpha ` is `\char`\alpha`).
//
// In a table cell an escaped `|`, with its last backslash, is written `\Vert`, followed by a space
// where a letter or `@` follows; one that `\char` takes as its character is written as the `|`
// alone, the same character, where `\char`\Vert` would draw `V` (`\char`\|` is `\char`|`). A cell
// escapes each remaining `|` and reads that backslash off again (unescapeTablePipes); `\\|` would
// end the cell in both parsers.
//
// KaTeX draws a valid source and its canonical form alike, with five exceptions: inside text-mode
// arguments (`\text{…}`, `\fbox{…}`, `\colorbox` and others), a space or a control word before a
// comment whose next line starts with whitespace can lose a space; a dollar inside `\verb` outside
// a held group of the written form gains a visible backslash; a split verb, in a table cell or
// where its content leaves no delimiter free, draws the same MathML and visible text with one more
// `texttt` span per split, except only in a table cell where a macro or accent takes as its argument
// a verb whose content holds a backslash immediately before a pipe: splitting that verb may change
// the drawing, but both source and canonical form must draw without an error; and inside text-mode
// arguments a control space whose whitespace holds two or more LF bytes loses a space: KaTeX's
// control space takes the spaces, tabs and CRs after its backslash
// with at most one LF and the spaces, tabs and CRs after that, so KaTeX draws the whitespace from
// the second LF on as a space of its own, which the fold writes into the control space. No
// one-line spelling draws that space in text mode while drawing none in math mode without a macro
// expansion, which a source near KaTeX's expansion limit cannot spare. The rule is its own fixed
// point. A source whose canonical form is empty is an empty formula (emptyInlineSource).
func CanonicalInlineSource(source string, cell bool) string {
	canonical, closed := canonicalInlinePass(source, cell)
	if closed {
		// A second run closes nothing, so the rule needs no third. A run closes a verb only where
		// an unclosed verb has no free delimiter: no closed verb or split ever lacks one, since a
		// closed verb reserves only listed delimiters. A closing leaves its line no unclosed verb,
		// since it closes the first one and holds the rest. Every other line keeps its final
		// text, where each unclosed verb's delimiter is still outside its suffix and so free. The
		// new verb regions only take `$`, braces and comments out of the dollar and comment passes,
		// which change no delimiter, and the one line holds no line ending that the fold reads.
		canonical, _ = canonicalInlinePass(canonical, cell)
	}
	if canonical != source && readsBackAsItself(source, cell) {
		return source
	}
	return canonical
}

// canonicalInlinePass is one run of CanonicalInlineSource's passes, and whether it closed a verb
// that no delimiter could keep unclosed (respelledVerbs).
func canonicalInlinePass(source string, cell bool) (string, bool) {
	source = trimInlineSource(withoutComments(charVerbsAsV(source)))
	if strings.ContainsAny(source, "\n\r") {
		// The one line can close a `\verb` a line ending cut, at its end: trim that line too.
		source = trimInlineSource(oneLineSource(source))
	}
	source, closed := respelledVerbs(source, cell)
	source = escapedDollars(trimInlineSource(source))
	if cell && strings.Contains(source, "|") {
		source = cellVerts(source)
	}
	return settledOpenVerbs(source), closed
}

// charVerbsAsV is source with each token a `\char` takes (charTokens) that the passes would read as
// a `\verb` (verbOpener) written `v`, the character `\char` reads from that token: a closed verb
// token, or the control word `\verb`, with the whitespace after it, whose delimiter closes nothing
// on its line (CanonicalInlineSource). It reads source with its comments, as KaTeX's lexer does.
func charVerbsAsV(source string) string {
	if !strings.Contains(source, `\verb`) || !strings.Contains(source, `\char`) {
		return source
	}
	var out strings.Builder
	written := 0
	for _, token := range charTokens(source, closedVerbs(source)) {
		if _, _, _, verb := verbOpener(source, token.start); !verb {
			continue
		}
		if written == 0 {
			out.Grow(len(source))
		}
		out.WriteString(source[written:token.start])
		out.WriteByte('v')
		written = token.end
	}
	if written == 0 {
		return source
	}
	out.WriteString(source[written:])
	return out.String()
}

// cellVerts is source with each `|` that ends an odd run of backslashes written, with that last
// backslash, `\Vert`, and a space after it where a letter or `@` follows; a `\|` that `\char`
// takes as its character (charTokens) is written as the `|` alone (CanonicalInlineSource).
func cellVerts(source string) string {
	// The verbs are read only for a source that may hold a `\char`.
	var chars []charToken
	if strings.Contains(source, `\char`) {
		chars = charTokens(source, closedVerbs(source))
	}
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
		for len(chars) > 0 && chars[0].end <= index {
			chars = chars[1:]
		}
		if len(chars) > 0 && chars[0].start == index-1 {
			out.WriteByte('|')
		} else {
			out.WriteString(`\Vert`)
			if next := index + 1; next < len(source) && controlWordLetter(source[next]) {
				out.WriteByte(' ')
			}
		}
		written = index + 1
	}
	if written == 0 {
		return source
	}
	out.WriteString(source[written:])
	return out.String()
}

// escapedDollars writes the replacements unescapedDollars chooses; a zero replacement keeps the
// dollar in its held group (CanonicalInlineSource).
func escapedDollars(source string) string {
	dollars := unescapedDollars(source)
	var out strings.Builder
	written := 0
	for _, dollar := range dollars {
		if dollar.replacement == 0 {
			continue
		}
		if written == 0 {
			out.Grow(len(source) + len(dollars))
		}
		out.WriteString(source[written:dollar.at])
		out.WriteByte('\\')
		out.WriteByte(dollar.replacement)
		written = dollar.at + 1
	}
	if written == 0 {
		return source
	}
	out.WriteString(source[written:])
	return out.String()
}

// oneLineSource folds each LF or CR, with the whitespace around it outside verb regions, into one
// space, and writes each verb whose delimiter is a line feed or a carriage return, which one line
// cannot hold, with freeVerbDelimiter of its content (writeVerb): a verb's whitespace delimiter
// before a line ending stays. It reads the regions once, so the line it writes holds no LF or CR.
// No delimiter it takes is that of a `\verb` earlier on the line it writes that no delimiter
// closes on its own line of the source, which the taken one would close on the next read
// (respelledVerbs reads a `\verb` that only the join makes on the joined line); a U+2028 or U+2029
// that line keeps ends a line there, as respelledVerbs reads it.
//
// Where those earlier verbs take every delimiter but at most one, which the content holds, so no
// split leaves each piece one (verbWritable), the verb is written with a U+2028 or U+2029
// delimiter instead. No verb but one with that delimiter closes at a line terminator, so it takes
// the one that the last earlier unclosed verb with a terminator delimiter, if its next
// terminator is still to come, does not have. respelledVerbs then respells it with the whole line
// in view, and closes the line's first unclosed verb where nothing is free.
func oneLineSource(source string) string {
	var verbs []verbToken
	eachVerb(source, func(verb verbToken) { verbs = append(verbs, verb) })
	// open holds the delimiters of the unclosed verbs before index on the line being written, and
	// pending the terminator delimiter of an unclosed verb at pendingAt whose next terminator on
	// that line is still to come, or 0.
	var open verbTaken
	pending, pendingAt := rune(0), 0
	var out strings.Builder
	out.Grow(len(source))
	written := 0
	for index := 0; index < len(source); {
		if len(verbs) > 0 && verbs[0].start == index {
			verb := verbs[0]
			verbs = verbs[1:]
			if verb.end < 0 {
				open.add(verbUnit(verb.delimiter))
				if verb.delimiter == '\u2028' || verb.delimiter == '\u2029' {
					pending, pendingAt = verb.delimiter, verb.at
				}
			} else {
				switch verb.delimiter {
				case '\n', '\r':
					content := verb.content(source)
					out.WriteString(source[written:verb.start])
					if verbWritable(content, &open) {
						writeVerb(&out, source[verb.start:verb.at], verb.delimiter, content, false, &open)
					} else {
						terminator := '\u2028'
						if pending == terminator {
							terminator = '\u2029'
						}
						out.WriteString(source[verb.start:verb.at])
						out.WriteRune(terminator)
						out.WriteString(content)
						out.WriteRune(terminator)
						pending = 0
					}
					written = verb.end
				case '\u2028', '\u2029':
					open, pending = verbTaken{}, 0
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
		end, breaks, ends, after := index, false, false, false
		for end < len(source) {
			space, size := utf8.DecodeRuneInString(source[end:])
			if !unicode.IsSpace(space) {
				break
			}
			breaks = breaks || space == '\n' || space == '\r'
			terminator := space == '\u2028' || space == '\u2029'
			ends = ends || terminator
			after = after || terminator && end > pendingAt
			end += size
		}
		if breaks {
			out.WriteString(source[written:index])
			out.WriteByte(' ')
			written = end
			if index <= pendingAt && pendingAt < end {
				// The fold writes the pending verb's delimiter as a space.
				pending = 0
			}
		} else if ends {
			open = verbTaken{}
			if after {
				pending = 0
			}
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
	scanVerbs(source, false, visit)
}

// scanVerbs reads eachVerb's tokens. When respelling, an unclosed verb's delimiter is already
// treated as its replacement: it escapes nothing and starts no comment in the written form.
func scanVerbs(source string, respelling bool, visit func(verbToken)) {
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
			if respelling {
				index, escaped = at+width-1, false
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

// reach makes line the line that holds offset from, which lies at or after the line it was. Each
// line takes a map of its own: clearing one a long line filled costs that line's length again.
func (line *verbLine) reach(source string, from int) {
	if !line.read {
		line.read, line.end = true, lineTerminatorFrom(source, 0)
	}
	for from > line.end {
		_, size := utf8.DecodeRuneInString(source[line.end:])
		line.start = line.end + size
		line.end = lineTerminatorFrom(source, line.start)
		line.last = nil
	}
}

// lastOf is the last offset in the line of each delimiter unit.
func (line *verbLine) lastOf(source string) map[rune]int {
	if line.last == nil {
		line.last = make(map[rune]int)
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

// closedVerbs is the verb tokens of source that a delimiter closes, in order.
func closedVerbs(source string) []verbToken {
	var verbs []verbToken
	eachVerb(source, func(verb verbToken) {
		if verb.end >= 0 {
			verbs = append(verbs, verb)
		}
	})
	return verbs
}

// verbDelimiters is the list of canonical verb delimiters, in preference order.
const verbDelimiters = "|!+/:;="

// verbListed is the index of unit in verbDelimiters, or -1.
func verbListed(unit rune) int {
	return strings.IndexRune(verbDelimiters, unit)
}

// verbFallbackFirst and verbFallbackLast bound a fallback delimiter: KaTeX 0.16.47 and eachVerb
// read a delimiter as one UTF-16 unit, which no code point above U+FFFF is.
const (
	verbFallbackFirst rune = 0xa1
	verbFallbackLast  rune = 0xffff
)

// verbFallback reports whether unit may be a fallback delimiter (CanonicalInlineSource): from
// verbFallbackFirst to verbFallbackLast, no White_Space and no surrogate.
func verbFallback(unit rune) bool {
	return verbFallbackFirst <= unit && unit <= verbFallbackLast && !unicode.IsSpace(unit) && !utf16.IsSurrogate(unit)
}

// nextVerbFallback is the first fallback at or after unit, or a unit past verbFallbackLast.
func nextVerbFallback(unit rune) rune {
	for unit = max(unit, verbFallbackFirst); unit <= verbFallbackLast && !verbFallback(unit); unit++ {
		if utf16.IsSurrogate(unit) {
			unit = 0xdfff
		}
	}
	return unit
}

// verbFallbackCount is how many fallbacks there are, counted where a split first needs it.
var verbFallbackCount = sync.OnceValue(func() int {
	count := 0
	for unit := nextVerbFallback(0); unit <= verbFallbackLast; unit = nextVerbFallback(unit + 1) {
		count++
	}
	return count
})

// verbTaken is the delimiters the unclosed verbs of a line take, as UTF-16 units: the listed ones
// as bits in the order of verbDelimiters, and each fallback with a unit at or past the next one
// not taken, so a search steps over a run of taken fallbacks at once. No search reads any other
// unit, so add drops it.
type verbTaken struct {
	listed    uint8
	fallbacks map[rune]rune
}

func (taken *verbTaken) has(unit rune) bool {
	if index := verbListed(unit); index >= 0 {
		return taken.listed&(1<<index) != 0
	}
	_, ok := taken.fallbacks[unit]
	return ok
}

func (taken *verbTaken) add(unit rune) {
	if index := verbListed(unit); index >= 0 {
		taken.listed |= 1 << index
	} else if verbFallback(unit) {
		if taken.fallbacks == nil {
			taken.fallbacks = make(map[rune]rune)
		}
		taken.fallbacks[unit] = nextVerbFallback(unit + 1)
	}
}

// free is the first fallback at or after unit that taken does not hold, or a unit past
// verbFallbackLast. Each taken fallback it passes then points at that one.
func (taken *verbTaken) free(unit rune) rune {
	unit = nextVerbFallback(unit)
	root := unit
	for next, ok := taken.fallbacks[root]; ok; next, ok = taken.fallbacks[root] {
		root = next
	}
	for unit != root {
		next := taken.fallbacks[unit]
		taken.fallbacks[unit] = root
		unit = next
	}
	return root
}

// freeVerbFallback is the first fallback at or after from that neither held nor taken holds, if
// one is left. Each step after the first stands on a fallback that held holds.
func freeVerbFallback(from rune, held map[rune]bool, taken *verbTaken) (rune, bool) {
	for unit := taken.free(from); unit <= verbFallbackLast; unit = taken.free(unit + 1) {
		if !held[unit] {
			return unit, true
		}
	}
	return 0, false
}

// verbHeld is what a verb's content holds, read by UTF-16 unit as KaTeX reads a delimiter: a code
// point above U+FFFF holds two surrogates, which no delimiter is.
type verbHeld interface {
	// has reports whether the content holds unit, a listed delimiter or a fallback.
	has(unit rune) bool
	// fallback is the first fallback that neither the content nor taken holds, if one is left.
	fallback(taken *verbTaken) (rune, bool)
}

// freeVerbDelimiter is the delimiter a verb whose content holds held takes in place of its own:
// the first of verbDelimiters that keepsVerbDelimiter allows, or else the first fallback that
// neither held nor taken holds. None is free where the content and taken hold them all.
func freeVerbDelimiter(held verbHeld, taken *verbTaken, bar bool) (rune, bool) {
	for _, delimiter := range verbDelimiters {
		if keepsVerbDelimiter(delimiter, held.has(delimiter), bar, taken) {
			return delimiter, true
		}
	}
	return held.fallback(taken)
}

// keepsVerbDelimiter is the one rule for a listed delimiter: a verb takes delimiter, or keeps it
// as its own, only where it is listed, `|` only where bar, its content does not hold it (held is
// whether it does), and no earlier unclosed verb of its line has it (taken).
func keepsVerbDelimiter(delimiter rune, held, bar bool, taken *verbTaken) bool {
	return verbListed(delimiter) >= 0 && (bar || delimiter != '|') && !held && !taken.has(delimiter)
}

// keepsOwnVerb reports whether a closed verb holding content keeps its own delimiter, own.
func keepsOwnVerb(own rune, content string, cell bool, taken *verbTaken) bool {
	return keepsVerbDelimiter(own, verbListed(own) >= 0 && strings.ContainsRune(content, own), verbBar(content, cell), taken)
}

// verbBar reports whether a verb holding content may take `|`: out of a cell, or where the
// content ends in no odd run of backslashes, so that a cell never reads that backslash and the
// `|` as `\Vert`.
func verbBar(content string, cell bool) bool {
	return !cell || !oddBackslashesBefore(content, len(content))
}

// verbText is a closed verb's content, or a part of it, as verbHeld reads it: has searches the
// text, and the first fallback search sets down the fallbacks it holds.
type verbText struct {
	text      string
	fallbacks map[rune]bool
}

func (content *verbText) has(unit rune) bool {
	return strings.ContainsRune(content.text, unit)
}

func (content *verbText) fallback(taken *verbTaken) (rune, bool) {
	if content.fallbacks == nil {
		content.fallbacks = make(map[rune]bool)
		for _, char := range content.text {
			if verbFallback(char) {
				content.fallbacks[char] = true
			}
		}
	}
	return freeVerbFallback(verbFallbackFirst, content.fallbacks, taken)
}

// verbSuffix is what the rest of a line holds from a point that only moves back
// (settledOpenVerbs), so every fallback below low, its search's place, stays held.
type verbSuffix struct {
	units map[rune]bool
	low   rune
}

func (suffix *verbSuffix) add(text string) {
	for _, char := range text {
		suffix.addUnit(char)
	}
}

func (suffix *verbSuffix) addUnit(unit rune) {
	if verbFallback(unit) || verbListed(unit) >= 0 {
		suffix.units[unit] = true
	}
}

func (suffix *verbSuffix) has(unit rune) bool {
	return suffix.units[unit]
}

func (suffix *verbSuffix) fallback(taken *verbTaken) (rune, bool) {
	suffix.low = nextVerbFallback(suffix.low)
	for suffix.low <= verbFallbackLast && suffix.units[suffix.low] {
		suffix.low = nextVerbFallback(suffix.low + 1)
	}
	return freeVerbFallback(suffix.low, suffix.units, taken)
}

// writeVerb writes, after opener (`\verb` or `\verb*`), a verb holding content: with its own
// delimiter where keepsOwnVerb allows, else with freeVerbDelimiter's. A content that leaves
// no delimiter free is written as the verbs of its pieces (verbPieces). taken leaves at least two
// delimiters free, or one the content does not hold (verbWritable): a piece that starts with the
// code point that ended the one before needs a second one. A caller whose taken holds no
// fallback leaves thousands.
func writeVerb(out *strings.Builder, opener string, own rune, content string, cell bool, taken *verbTaken) {
	if !keepsOwnVerb(own, content, cell, taken) {
		delimiter, ok := freeVerbDelimiter(&verbText{text: content}, taken, verbBar(content, cell))
		if !ok {
			for _, piece := range verbPieces(content, cell, taken) {
				writeVerb(out, opener, own, piece, cell, taken)
			}
			return
		}
		own = delimiter
	}
	out.WriteString(opener)
	out.WriteRune(own)
	out.WriteString(content)
	out.WriteRune(own)
}

// verbWritable reports whether writeVerb can write content, out of a cell, with no delimiter of
// taken: one is free for it, or two are free in all, so that each piece of a split has one.
func verbWritable(content string, taken *verbTaken) bool {
	if _, ok := freeVerbDelimiter(&verbText{text: content}, taken, true); ok {
		return true
	}
	return verbFreeCount(false, taken) >= 2
}

// verbPieces is content, which leaves no delimiter free of taken, cut from left to right into the
// longest pieces that each leave one free: each piece ends right before the code point that would
// complete in it the delimiters verbFree counts. A code point above U+FFFF counts none.
func verbPieces(content string, cell bool, taken *verbTaken) []string {
	free := verbFreeCount(cell, taken)
	var pieces []string
	held := make(map[rune]bool)
	start := 0
	for offset, char := range content {
		if held[char] || !verbFree(char, cell, taken) {
			continue
		}
		if len(held)+1 == free {
			pieces = append(pieces, content[start:offset])
			start, held = offset, make(map[rune]bool)
		}
		held[char] = true
	}
	return append(pieces, content[start:])
}

// verbFree reports whether unit is a delimiter free of taken that verbPieces counts: a fallback or
// a listed delimiter, but for a cell's `|`, which a piece's end can forbid.
func verbFree(unit rune, cell bool, taken *verbTaken) bool {
	return (verbFallback(unit) || verbListed(unit) >= 0 && !(cell && unit == '|')) && !taken.has(unit)
}

// verbFreeCount is how many units verbFree counts.
func verbFreeCount(cell bool, taken *verbTaken) int {
	count := verbFallbackCount() - len(taken.fallbacks)
	for _, delimiter := range verbDelimiters {
		if verbFree(delimiter, cell, taken) {
			count++
		}
	}
	return count
}

// respelledVerbs plans listed open delimiters in source order, then writes verbs from right to
// left. A closed verb reserves earlier listed open delimiters, but not provisional fallbacks:
// those openers choose from the final suffix, including this verb's final delimiter. Reading each
// written line backwards visits its content once and keeps the fallback search's place.
func respelledVerbs(source string, cell bool) (string, bool) {
	var verbs []plannedVerb
	var removed map[int]bool
	scanVerbs(source, true, func(verb verbToken) {
		verbs = append(verbs, plannedVerb{verbToken: verb})
		if strings.ContainsRune(verbLineTerminators, verb.delimiter) {
			if removed == nil {
				removed = make(map[int]bool)
			}
			removed[verb.at] = true
			if verb.end >= 0 {
				removed[verb.end-verb.width] = true
			}
		}
	})
	if len(verbs) == 0 {
		return source, false
	}
	var endings []int
	for at, char := range source {
		if strings.ContainsRune(verbLineTerminators, char) && !removed[at] {
			endings = append(endings, at)
		}
	}
	endings = append(endings, len(source))
	var last [len(verbDelimiters)]int
	var taken verbTaken
	line, firstOpen, indexed := 0, -1, false
	for index := range verbs {
		verb := &verbs[index]
		for endings[line] < verb.start {
			line++
			taken, firstOpen, indexed = verbTaken{}, -1, false
		}
		verb.taken, verb.writtenEnd = taken.listed, endings[line]
		if verb.end < 0 {
			if firstOpen < 0 {
				firstOpen = index
			}
			if !indexed {
				for at := range len(verbDelimiters) {
					last[at] = verb.start + strings.LastIndexByte(source[verb.start:endings[line]], verbDelimiters[at])
				}
				indexed = true
			}
			from := verb.at + verb.width
			if at := verbListed(verb.delimiter); keepsVerbDelimiter(verb.delimiter, at >= 0 && last[at] >= from, true, &taken) {
				verb.listed = verb.delimiter
			} else {
				for at, candidate := range verbDelimiters {
					if keepsVerbDelimiter(candidate, last[at] >= from, true, &taken) {
						verb.listed = candidate
						break
					}
				}
			}
			taken.add(verb.listed)
		}
		verb.firstOpen = firstOpen
	}
	var edits []verbRewrite
	var held verbSuffix
	scanned, end, lineEdits, closed := 0, -1, 0, false
	for index := len(verbs) - 1; index >= 0; index-- {
		verb := verbs[index]
		if verb.writtenEnd != end {
			end, scanned, lineEdits = verb.writtenEnd, verb.writtenEnd, len(edits)
			held = verbSuffix{units: make(map[rune]bool)}
		}
		reserved := verbTaken{listed: verb.taken}
		opener := source[verb.start:verb.at]
		if verb.end >= 0 {
			held.add(source[verb.end:scanned])
			content := verb.content(source)
			text := source[verb.start:verb.end]
			if (cell && oddBarIn(content) >= 0) || !keepsOwnVerb(verb.delimiter, content, cell, &reserved) {
				text = verbSpelling(opener, verb.delimiter, content, cell, &reserved)
			}
			if text != source[verb.start:verb.end] {
				edits = append(edits, verbRewrite{verb.start, verb.end, text})
			}
			held.add(text)
			scanned = verb.start
			continue
		}
		from := verb.at + verb.width
		held.add(source[from:scanned])
		delimiter, ok := verb.listed, true
		if delimiter == 0 {
			delimiter, ok = freeVerbDelimiter(&held, &reserved, true)
		}
		if ok {
			edits = append(edits, verbRewrite{verb.at, from, string(delimiter)})
			held.addUnit(delimiter)
			scanned = verb.at
			continue
		}
		// No delimiter can leave this line open: its one rewrite replaces the edits made for it so
		// far, and the loop goes on before the line's first unclosed verb.
		rewrite := closeLine(source, verbs[verb.firstOpen:index+1], end, edits[lineEdits:], cell)
		edits = append(edits[:lineEdits], rewrite)
		held = verbSuffix{units: make(map[rune]bool)}
		held.add(rewrite.text)
		scanned, index, closed = rewrite.start, verb.firstOpen, true
	}
	return applyVerbRewrites(source, 0, len(source), edits), closed
}

// plannedVerb is a verb token of respelledVerbs with its plan: taken, the listed delimiters that
// earlier unclosed verbs of its written line take; listed, the one it takes while it stays
// unclosed, or 0 where it takes a fallback if one is free; writtenEnd, its written line's end;
// and firstOpen, the index of that line's first unclosed verb up to it, or -1.
type plannedVerb struct {
	verbToken
	taken                 uint8
	listed                rune
	writtenEnd, firstOpen int
}

// lineClosedDelimiter is what closeLine writes in place of the delimiter of an unclosed verb that
// a line terminator delimits, which the closed verb's content then holds, since that content can
// hold no line terminator. KaTeX reads `|` there as itself, the comment, dollar and brace rules
// read nothing in it, and it follows the `b` or `*` of its `\verb` or `\verb*`, so it ends no odd
// run of backslashes that a cell would write as `\Vert`.
const lineClosedDelimiter = "|"

// closeLine is the one rewrite of a written line on which the unclosed verb verbs[len(verbs)-1]
// has no free delimiter: the line's first unclosed verb, verbs[0], closed at the line's end, end,
// and split as needed. edits are the rewrites already made for the line's verbs after verbs, from
// right to left, and the returned rewrite replaces them. The closed verb's content is the rest of
// the line as edits leave it, with each verb of verbs after the first that a line terminator
// delimits respelled, so that the content holds no line terminator.
func closeLine(source string, verbs []plannedVerb, end int, edits []verbRewrite, cell bool) verbRewrite {
	for index := len(verbs) - 1; index > 0; index-- {
		verb := verbs[index]
		switch {
		case !strings.ContainsRune(verbLineTerminators, verb.delimiter):
		case verb.end >= 0:
			text := verbSpelling(source[verb.start:verb.at], verb.delimiter, verb.content(source), cell, &verbTaken{})
			edits = append(edits, verbRewrite{verb.start, verb.end, text})
		default:
			edits = append(edits, verbRewrite{verb.at, verb.at + verb.width, lineClosedDelimiter})
		}
	}
	first := verbs[0]
	content := applyVerbRewrites(source, first.at+first.width, end, edits)
	return verbRewrite{first.start, end, verbSpelling(source[first.start:first.at], first.delimiter, content, cell, &verbTaken{})}
}

// verbRewrite replaces a disjoint source span; readers append these from right to left.
type verbRewrite struct {
	start, end int
	text       string
}

func applyVerbRewrites(source string, from, to int, edits []verbRewrite) string {
	if len(edits) == 0 {
		return source[from:to]
	}
	var out strings.Builder
	out.Grow(to - from)
	for index := len(edits) - 1; index >= 0; index-- {
		edit := edits[index]
		out.WriteString(source[from:edit.start])
		out.WriteString(edit.text)
		from = edit.end
	}
	out.WriteString(source[from:to])
	return out.String()
}

// verbSpelling writes a closed verb, with cell splits before delimiter-exhaustion splits.
func verbSpelling(opener string, own rune, content string, cell bool, taken *verbTaken) string {
	var out strings.Builder
	for first := true; content != "" || first; first = false {
		cut := len(content)
		if cell {
			if split := oddBarIn(content); split >= 0 {
				cut = split
			}
		}
		writeVerb(&out, opener, own, content[:cut], cell, taken)
		content = content[cut:]
	}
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

// settledOpenVerbs chooses an unclosed verb's fallback from its written content, after later
// verbs and cell bars have their final spelling. Listed delimiters stay; earlier listed open
// verbs reserve theirs. It reads each line's suffixes backwards, so each content byte once, and
// its fallback search keeps its place, since what the rest of a line holds only grows as the read
// moves back (verbSuffix). A delimiter is always free: respelledVerbs chose each fallback outside
// the verb's suffix, the passes since take only `$`, `|`, whitespace and backslashes out of that
// suffix and put only ASCII that no delimiter is into it, and each later verb here takes its own
// fallback again or a `|` that a cell's `\Vert` freed.
func settledOpenVerbs(source string) string {
	type openVerb struct {
		verbToken
		taken uint8
	}
	var verbs []openVerb
	var taken uint8
	lineEnd := -1
	fallback := false
	eachVerb(source, func(verb verbToken) {
		if verb.end >= 0 {
			return
		}
		if verb.lineEnd != lineEnd {
			taken, lineEnd = 0, verb.lineEnd
		}
		verbs = append(verbs, openVerb{verbToken: verb, taken: taken})
		if index := verbListed(verb.delimiter); index >= 0 {
			taken |= 1 << index
		} else {
			fallback = true
		}
	})
	if !fallback {
		return source
	}
	var held verbSuffix
	scanned, end, changed := len(source), -1, false
	for index := len(verbs) - 1; index >= 0; index-- {
		verb := &verbs[index]
		if verb.lineEnd != end {
			held = verbSuffix{units: make(map[rune]bool)}
			end, scanned = verb.lineEnd, verb.lineEnd
		}
		held.add(source[verb.at+verb.width : scanned])
		if verbListed(verb.delimiter) < 0 {
			if delimiter, ok := freeVerbDelimiter(&held, &verbTaken{listed: verb.taken}, true); ok {
				changed = changed || delimiter != verb.delimiter
				verb.delimiter = delimiter
			}
		}
		held.addUnit(verb.delimiter)
		scanned = verb.at
	}
	if !changed {
		return source
	}
	var out strings.Builder
	out.Grow(len(source))
	written := 0
	for _, verb := range verbs {
		out.WriteString(source[written:verb.at])
		out.WriteRune(verb.delimiter)
		written = verb.at + verb.width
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
	replacement byte // zero keeps a dollar in its held group
	held        int  // the held group's exclusive end, zero outside one
}

// unescapedDollars locates unescaped dollars and the replacement each needs: zero keeps one in its
// held group, '$' escapes one outside, and '(' and ')' write a pair not wholly inside one held
// group. Pairing follows KaTeX's braces across held-group boundaries, while heldTextGroups decides
// which dollars Markdown holds, in verb content too. Verb regions hide their braces and dollars
// from pairing, but only a held group keeps their dollars bare. The one scan visits held groups'
// content rather than skipping them, so it can pair a dollar inside one with a partner beyond it.
// The token `\char` takes after its backtick (charTokens) is data: no `\char` starts
// inside it, a brace in it opens or closes no group, and a dollar in it pairs with nothing. A run
// of backslashes counts every byte here, a verb region's too, as Markdown's dollar rule reads it: a
// `$` it reads as escaped needs no backslash, and one it reads bare outside a held group gets one.
func unescapedDollars(source string) []inlineDollar {
	if !strings.Contains(source, "$") {
		return nil
	}
	held := heldTextGroups(source)
	// The verb regions in order, each read once, by the loop where it starts, and the tokens
	// `\char` takes, each left behind once the loop passes its end.
	verbs := closedVerbs(source)
	chars := charTokens(source, verbs)
	var dollars []inlineDollar
	pending := []int{-1}
	backslashes, verbEnd, heldEnd := 0, 0, 0
	for index := 0; index < len(source); index++ {
		if len(verbs) > 0 && verbs[0].start == index {
			verbEnd = max(verbEnd, verbs[0].end)
			verbs = verbs[1:]
		}
		char := source[index]
		if index >= heldEnd {
			heldEnd = 0
			if char == '\\' && backslashes%2 == 0 {
				heldEnd = held[index]
			}
		}
		for len(chars) > 0 && chars[0].end <= index {
			chars = chars[1:]
		}
		consumed := len(chars) > 0 && chars[0].start <= index
		switch {
		case index < verbEnd:
			if char == '$' && backslashes%2 == 0 && heldEnd == 0 {
				dollars = append(dollars, inlineDollar{at: index, replacement: '$'})
			}
		case backslashes%2 == 1:
		default:
			switch char {
			case '$':
				replacement := byte(0)
				if heldEnd == 0 {
					replacement = '$'
				}
				dollars = append(dollars, inlineDollar{at: index, replacement: replacement, held: heldEnd})
				depth := len(pending) - 1
				switch open := pending[depth]; {
				case consumed:
					// `\char` takes this dollar as its character: it pairs with nothing.
				case open >= 0:
					if heldEnd == 0 || dollars[open].held != heldEnd {
						dollars[open].replacement, dollars[len(dollars)-1].replacement = '(', ')'
					}
					pending[depth] = -1
				default:
					pending[depth] = len(dollars) - 1
				}
			// A brace `\char` takes as its character opens or closes no group.
			case '{':
				if !consumed {
					pending = append(pending, -1)
				}
			case '}':
				if !consumed && len(pending) > 1 {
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

// charToken is the token a `\char` takes as its character: backtick is the offset of that
// `\char`'s backtick (charTokenAt), start the token's first byte, after any comments KaTeX's lexer
// skips, and end the token's exclusive end (charTokenEnd).
type charToken struct{ backtick, start, end int }

// charTokens is the token each `\char` of source takes as its character, in order; verbs are
// source's closed verb tokens, in order (closedVerbs). A `\char` is read at a backslash that no
// odd run of backslashes escapes, as KaTeX's lexer reads it (withoutComments), outside verb
// regions, comments and the token an earlier `\char` takes. A comment is a `%` that a line feed
// follows, through that line feed, as withoutComments drops it; a source the comment pass has read
// holds none. Every pass that must keep such a token reads it here. The one scan is linear, and a
// source that holds no `\char` is not scanned.
func charTokens(source string, verbs []verbToken) []charToken {
	if !strings.Contains(source, `\char`) {
		return nil
	}
	lastFeed := strings.LastIndexByte(source, '\n')
	var tokens []charToken
	verbEnd, charEnd := 0, 0
	// escaped is whether an odd run of backslashes, which holds no byte of a verb region, ends
	// right before index.
	escaped := false
	for index := 0; index < len(source); index++ {
		for len(verbs) > 0 && verbs[0].start <= index {
			verbEnd = max(verbEnd, verbs[0].end)
			verbs = verbs[1:]
		}
		outside := index >= verbEnd && index >= charEnd && !escaped
		if outside {
			if end := afterComments(source, index, lastFeed); end > index {
				// A comment holds no `\char`, and its line feed escapes nothing.
				index = end - 1
				continue
			}
		}
		backslash := source[index] == '\\'
		if backslash && outside {
			if at := charTokenAt(source, index, lastFeed); at > 0 {
				start := afterComments(source, at, lastFeed)
				charEnd = charTokenEnd(source, start, verbs)
				tokens = append(tokens, charToken{at - 1, start, charEnd})
			}
		}
		escaped = backslash && index >= verbEnd && !escaped
	}
	return tokens
}

// afterComments is the offset past the comments that start at at, each a `%` that a line feed
// follows, through that line feed, as withoutComments drops one, or at where none starts there:
// KaTeX's lexer skips them between any two tokens. lastFeed is the offset of source's last line
// feed, or -1, so a `%` after it, which no line feed follows, costs no search.
func afterComments(source string, at, lastFeed int) int {
	for at < lastFeed && source[at] == '%' {
		at += strings.IndexByte(source[at:], '\n') + 1
	}
	return at
}

// charTokenAt is the offset just past the backtick of a `\char` that KaTeX reads at index, an
// unescaped backslash outside verb regions and comments, and zero where none stands there: the
// control word `\char`, then any spaces, tabs, LFs and CRs, which KaTeX's lexer reads into the
// control word, then any comments (afterComments, lastFeed as there), which the lexer skips, then
// a backtick. Whitespace after a comment is a token of its own, which `\char` would take in place
// of a backtick. KaTeX's `\char` macro (src/macros.ts) takes the token after that backtick, and
// after any comments there, as its character, unexpanded (charTokenEnd).
func charTokenAt(source string, index, lastFeed int) int {
	const word = `\char`
	if !strings.HasPrefix(source[index:], word) {
		return 0
	}
	at := index + len(word)
	if at < len(source) && controlWordLetter(source[at]) {
		return 0
	}
	for at < len(source) && strings.IndexByte(" \t\n\r", source[at]) >= 0 {
		at++
	}
	at = afterComments(source, at, lastFeed)
	if at < len(source) && source[at] == '`' {
		return at + 1
	}
	return 0
}

// charTokenEnd is the offset just past the token KaTeX's `\char` macro takes as its character at
// at, where that token starts (charTokens); verbs, in order, are the closed verb tokens of source
// after that `\char`. The macro pops the one token KaTeX's lexer (src/Lexer.ts, tokenRegexString)
// reads there, unexpanded: a run of spaces, tabs, LFs and CRs; a control space; a verb token; a
// control word with the spaces, tabs, LFs and CRs after it; a control symbol, a backslash then one
// UTF-16 unit that is no surrogate; or one code point, a surrogate pair being one, with the
// combining marks (U+0300 to U+036F) after it. That token is data: none of its bytes is a command,
// a brace or a math shift. No comment starts at at, so a `%` there, which no line feed follows, is
// one code point. At the source's end the token is empty, and a backslash before the end or before
// a code point above U+FFFF, which KaTeX refuses, is a token of its own.
func charTokenEnd(source string, at int, verbs []verbToken) int {
	if at == len(source) {
		return at
	}
	if len(verbs) > 0 && verbs[0].start == at {
		return verbs[0].end
	}
	end := at + 1
	over := func(set string) {
		for end < len(source) && strings.IndexByte(set, source[end]) >= 0 {
			end++
		}
	}
	switch char := source[at]; {
	case strings.IndexByte(" \t\n\r", char) >= 0:
		over(" \t\n\r")
	case char != '\\':
		_, width := utf8.DecodeRuneInString(source[at:])
		end = at + width
		for combiningMarkAt(source, end) {
			end += len("\u0300")
		}
	case end == len(source):
		// A backslash at the end, which KaTeX refuses.
	case strings.IndexByte(" \t\n\r", source[end]) >= 0:
		// A control space: spaces, tabs and CRs, at most one LF, then spaces, tabs and CRs.
		over(" \t\r")
		if end < len(source) && source[end] == '\n' {
			end++
		}
		over(" \t\r")
	case controlWordLetter(source[end]):
		for end < len(source) && controlWordLetter(source[end]) {
			end++
		}
		over(" \t\n\r")
	default:
		if symbol, width := utf8.DecodeRuneInString(source[end:]); symbol <= 0xffff {
			end += width
		}
	}
	return end
}

// takenCharNumber is the decimal number of the character KaTeX's `\char` macro reads from token,
// the last token a `\char` of source takes, where a trim that keeps source up to end would take
// that character with it: the token's first UTF-16 unit, or the one after its backslash, and 32
// for a run of whitespace and for a control space, whose token texts are a space and a backslash
// then a space (src/Lexer.ts). ok is false where source holds no such token, where the trim
// leaves the character, and where the token is a backslash alone, which has none.
func takenCharNumber(source string, token charToken, end int) (number string, ok bool) {
	at := token.start
	if at < token.end && source[at] == '\\' {
		at++
	}
	if end > at || at >= token.end {
		return "", false
	}
	char, _ := utf8.DecodeRuneInString(source[at:])
	if strings.ContainsRune(" \t\n\r", char) {
		char = ' '
	}
	return strconv.Itoa(int(verbUnit(char))), true
}

// trimInlineSource is source with the whitespace at either end and an ending backslash that
// escapes nothing taken off, until neither is left, and an ending control space written `\space`:
// `x \` loses its backslash, then its space, and `x\ ` is `x\space`. The last verb region keeps
// all its bytes, none of which is part of the ending run of backslashes. Where that would take
// the character of the token the last `\char` takes, the `\char`'s backtick and that token are
// written as the character's number instead (takenCharNumber): `\char` ` and `\char`\ ` are
// `\char32` (CanonicalInlineSource).
func trimInlineSource(source string) string {
	source = strings.TrimLeftFunc(source, unicode.IsSpace)
	verbs := closedVerbs(source)
	verbEnd := 0
	if len(verbs) > 0 {
		// The verbs are in order and apart, so the last one ends last.
		verbEnd = verbs[len(verbs)-1].end
	}
	var taken charToken
	if chars := charTokens(source, verbs); len(chars) > 0 {
		taken = chars[len(chars)-1]
	}
	whole := source
	for {
		end := max(len(strings.TrimRightFunc(source, unicode.IsSpace)), verbEnd)
		run := 0
		for end-run > verbEnd && source[end-run-1] == '\\' {
			run++
		}
		space := run%2 == 1 && end < len(source) && strings.IndexByte(" \t\n\r", source[end]) >= 0
		if run%2 == 1 && !space {
			source = source[:end-1]
			continue
		}
		if number, ok := takenCharNumber(whole, taken, end); ok {
			return whole[:taken.backtick] + number
		}
		if space {
			return source[:end] + "space"
		}
		return source[:end]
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
