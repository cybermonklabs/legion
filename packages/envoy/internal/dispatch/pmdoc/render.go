package pmdoc

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// RendererVersion numbers what this build writes of a document: its rendering (Render,
// RenderWithBlockOffsets) and the token a read answers beside it (EncodeTokenJSON). A stored
// rendering is served in place of rendering the document again only while the version that stored
// it was written by a build standing at this number (docs' TextWithToken), so a change to either
// raises it and every stored rendering made before it is rendered again. The stamp does not
// rewrite numbered historical versions. The golden testdata/renderer-version.json holds it beside
// a hash of the corpus's renderings and one of the corpus's document tokens, and
// TestRendererVersionGoldenHoldsTheCorpus holds this build to both.
// A hash also moves when the corpus itself gains or loses a document, which changes nothing a
// stored rendering holds: that writes the new hash and leaves this number where it is. Only a
// change to what the renderer writes of a document raises it, whether or not the corpus holds such
// a document, and a change to the parser can be one: the writer keeps a run's spelling only where
// the run reads back as written (inlineWithEscapes), so a parser change that moves what a run
// reads back as moves what the renderer writes of it, and raises this number too.
//
// Version 11 writes a list item that opens with an empty paragraph before a list it cannot write on
// its marker's line (writesSublistOnMarkerLine) as its marker alone, the list on the lines after it,
// since a line of markers alone, as `- - - `, reads as a thematic break; writes a blank line between
// a list item's paragraph and a list after it whose first line holds list markers alone
// (firstLineHoldsMarkersAlone), which interrupts no paragraph and would read as its text; writes
// the line a text's trailing line feed opens in a quote with the quote's markers
// (writeInlineText), where an empty line would end the quote; and writes no break for the final
// run of hard breaks of a paragraph or a heading (childrenAsWritten), since CommonMark has no form
// for a hard break at the end of a block: a backslash there reads back as text, a heading of level
// 1 or 2 that holds one is written setext, which then reads back as paragraphs, and one of level 3
// to 6 writes it as a trailing space. A final run that holds a soft line break is written as nothing
// too, where the soft break would have been written as a space that ends the block.
// A list after a table among an item's blocks takes a blank line before it where its first item
// holds only an empty paragraph: an ordered list always, or a bullet list when a paragraph holding
// text stands right before the table (continuesTable). Its marker would otherwise read as one more
// row or as that text's setext underline. The marker-alone rule keeps one exception: a first item
// right after a table's last row keeps its list on its marker's line (listAfterTable), for the same
// reason.
// A strong or emphasis mark whose whole span holds spaces or tabs alone uses `__` or `_` beside
// another `*` mark, rather than fuse their delimiter runs (spaceOnlyMark, chooseDelimiters), and
// each open mark keeps the delimiter it was written with for the fusion and flanking checks. Where
// no writing with those underscores reads back, as where the rule of three refuses a pair to an
// asterisk run beside one, the run is searched again with the mark written with `*`
// (runSpelling.starredSpaces). A mark on a space that, in the stored tree, also holds the last
// word of a text merged from runs whose markers differ does not hold spaces alone, and is written
// with `*` (runEnds). A character past U+FFFF beside a text under a
// space-only strong, emphasis or strikethrough mark is written as one character reference
// (hasSpaceOnlyDelimiter), since the browser reads one UTF-16 unit for flanking where Go reads a
// whole rune. So is such a character that Go's reader counts as punctuation right after a
// delimiter run that closes a mark with whitespace or punctuation before it, inside a run of
// touching marked texts that holds a text of spaces or tabs alone as gen/compare-writers.ts's
// space-only-text shape counts one (closesBeforeAstralPunctuation), as an italic over a space and
// the bold text after it is closed after the space and opened again inside the bold: the browser
// lets that run close only before whitespace or punctuation. In a run of marks that all hold
// words, the character is written as itself.
//
// Version 10 writes a U+FEFF a text starts with as the reference `&#xFEFF;` where it would be the
// rendering's first character, since the parser now drops a U+FEFF a whole text starts with as a
// byte order mark (text.WithoutLeadingMark), as the browser editor's parser does.
//
// Version 9 writes a lone carriage return in code, raw HTML and front matter as a line feed, where
// every reader of stored text reads it as a line ending.
//
// Version 8 writes a carriage return as `&#13;` in a text node outside code, in a link or image
// title and in an image alt, where earlier versions wrote the character, which a reader that
// normalizes line endings (LineFeeds) reads as a line feed. It writes a literal backslash as `\\`
// right before a carriage return in text, right before any control character in a destination and
// right before white space in a footnote label, each written as a reference, so that the backslash
// does not escape the reference's `&`.
//
// Version 7 writes a hard break before inline HTML in a setext heading as in a paragraph.
//
// Version 6 writes a paragraph line with its colon escaped where the browser editor's reading
// would refuse it as a directive after whitespace it trims, such as a no-break space.
//
// Version 5 writes inline HTML right after a hard break in a paragraph four columns in where Go's
// reader would read that line at its start as a block of HTML (indentHTMLLine), and judges each
// later line of such a value after the line above it (writeInlineHTML). Earlier builds at version 4
// wrote every one of those lines as the tree holds them and later ones as version 5 does, so a
// rendering stamped 4 can hold either.
//
// Version 4 writes each blank line between two items of a list once; versions 1 and 3 wrote two
// lines for each blank line they counted there, the first carrying its containers' prefix with the
// space after it. Version 2 was that change alone, on a build without version 3's.
//
// This number is free below MathRendererVersion for changes that create no math. This release
// reads math but does not create it. Its stored renderings use this number for the base grammar
// and MathRendererVersion for the math grammar (WritesMath, docs' renderStampOf). Both a build
// that creates math and this read-only build rendering an existing formula write the math grammar:
// each text dollar that would read as a formula is escaped. A build that makes both math nodes
// creatable raises this number above MathRendererVersion, to 101 or more, so it renders this
// release's 100-stamped versions again rather than serving them as its own. A read-only build
// keeps this number below MathRendererVersion.
// TestRendererVersionPassesMathRendererVersionExactlyWhereTheBuildCreatesMath holds that rule.
const RendererVersion = 11

// MathRendererVersion is the fixed first stamp for the math grammar: a stored rendering stamped
// at or above it reads with its formulas as math nodes, and one stamped below it with every dollar
// as text, on every build (ParseStoredRendering). This release uses 100 when WritesMath chooses the
// math grammar, including when a read-only build renders existing math. The number never moves:
// deployed builds read later stamps against their embedded boundary. An actual build that creates
// both math nodes raises RendererVersion above 100; staged test hooks do not change that constant.
// It is the contract's boundary (contracts.MathRendererVersion), which a client reads a version's
// text by too.
const MathRendererVersion = contracts.MathRendererVersion

type renderer struct {
	b                bytes.Buffer
	inlineCodeFence  string
	inlineCodePadded bool
	math             bool
	// holdsFormula selects the attention-boundary repair only for a document holding math,
	// independently of whether this build creates math (math).
	holdsFormula bool
	// labelBrackets is decided when a link opens, over the whole label it opens, and read by every
	// text node of that label. One node cannot judge it: what pairs with a bracket may sit in a
	// sibling node of the same link.
	labelBrackets labelBrackets
	// heldLineStart is the current line's first text character, held until the line is written.
	heldLineStart *lineCandidate
	// textFrom is where the inline run being written begins in the markdown: its textblock's text,
	// past the markers that open the block's first line (writeInlineRun).
	textFrom int
	// htmlLineAt is where the line inline HTML opens after a hard break starts, past the
	// textblock's prefix, until that line ends (indentHTMLLine), and 0 otherwise: the break is
	// written before any such line, so none starts at the markdown's first byte.
	htmlLineAt int
	// htmlLine is where the last line of inline HTML the inline run being written wrote starts
	// where the line after it reads only after it: a line indentHTMLLine indented four columns in, or
	// the last line of a value holding a line feed on the line a hard break opens (writeInlineHTML);
	// 0 before any such line.
	htmlLine int
	// breakLineHTML is each html node of the tree being written that stands on the line a hard
	// break node opens, in a paragraph outside a table cell or in a heading of level 1 or 2, in the
	// tree as the caller gave it (htmlOnBreakLines): indentHTMLLine judges the line of those alone,
	// and writeInlineHTML their later lines.
	breakLineHTML map[*Node]bool
	// runEnds is the marks at the end of each text of the tree being written that asWritten
	// merged from runs whose strong or emphasis markers differ (asWrittenWithRunEnds), which
	// spaceOnlyMark reads; nil where it merged none.
	runEnds runEnds
	// openers is each text `<` the inline run being written wrote as it is (angleOpener), and
	// escapedOpeners those of them its writing again escapes (writeInlineRun).
	openers, escapedOpeners []angleOpener
	// bareLinks records bare URL spans in a math rendering so writeInlineRun can check their
	// boundaries against the following markdown as written, including its dollar escapes.
	bareLinks []bareLinkSpan
	// escapedBraces is each `}` of the inline run being written, in its text, an image's alt text
	// or a link's or an image's resource (textBrace), that is written `\}`, so no `\text{` group a
	// formula on its line leaves open closes around the formula's closing dollar
	// (formulaBoundaries), in writing order.
	escapedBraces []textBrace
	// explicitWWW is each brace-bearing www link of the inline run being written that is written as
	// an explicit link, so that the Go and browser boundary scans see the same bytes
	// (boundaryWWWNodes).
	explicitWWW map[*Node]bool
	// lineSlots is each text space of the inline run being written that is written as a line
	// ending, in writing order, and lineCode each code span of it whose value is written after a
	// line ending and before a space: the slots at which the line scan keeps a `}` it cannot
	// escape off the line of a formula whose `\text{` group that brace would close
	// (formulaBoundaries). slotLineAt is where the line such a text line ending opens starts in
	// the markdown, 0 where the run wrote none: HTML written right there stands at that line's
	// start, and its line is judged as the line a hard break opens is (indentHTMLLine).
	lineSlots  []textBrace
	lineCode   []*Node
	slotLineAt int
	// codeFences holds the boundary-only fence chosen where a code span uses a line slot.
	codeFences map[*Node]string
	// segments records cuts and spellings while a run is searched or written by segments.
	segments *runSegments
	// markRuns records delimiter runs beside text for the first writing's flanking check.
	markRuns []markRun
	// footnoteLineAt is where the last footnote definition's first line begins in the markdown,
	// and footnoteLabel is its label as written, so that the line is read after a reference to it.
	footnoteLineAt int
	footnoteLabel  string
	// checkboxEnd is where the last task item's checkbox (`[ ] `, `[x] `) ends in the markdown, or 0
	// before any, so that the text written after it on its line is not read as the line's first
	// (holdLineStart).
	checkboxEnd int
	// scopes is a frame for each container the blocks being written stand in, outermost first
	// (scope).
	scopes []scope
	// asteriskRule makes the next rule written `***` rather than `---` (list).
	asteriskRule bool
	// otherListMarker makes the next list written with its kind's other marker (otherListMarkers).
	otherListMarker bool
	// listAfterTable reports that the next list written opens on the line right after a table's
	// last row (itemBlocks), where its first item's marker cannot stand alone before its blocks
	// (list).
	listAfterTable bool
	// footnoteLabels is every footnote label the document defines (footnoteLabelSet).
	footnoteLabels footnoteLabelSet
	// bareEmptyCode writes an empty code block in a typed block in a list item as its fences alone,
	// and wroteBlankEmptyCode records one written with a line between them (emptyCodeWrittenBare).
	bareEmptyCode, wroteBlankEmptyCode bool
	// spanBudget is how many more empty cells the tables' spans may add: maxSpanCells, or none in
	// a spanless render (renderSpanless).
	spanBudget   int
	err          error
	blockOffsets []BlockOffset
	// layout, when the render records one (RenderWithLayout), is what it records of the
	// document's top-level blocks as it writes them.
	layout *Layout
}

// BlockOffset identifies one rendered block in byte offsets of the markdown, with the
// attributes a typed block's opening line wrote (renderTypedAttributes), nil for every other
// block and for a typed block carrying none: the render encodes each value once, and no reader
// of the rendered document walks the tree again for them.
type BlockOffset struct {
	ID         string
	Type       string
	From       int
	To         int
	Attributes []model.BlockAttributeValue
}

// Render returns doc as canonical Markdown. A mark the rendering does not write
// (renderedMarkTypes) cannot change it: the document is rendered with its anchor marks stripped,
// which merges the text runs an anchor split, and an escape is decided over a whole run.
func Render(doc *Node) (string, error) {
	r, err := render(doc, maxSpanCells)
	if err != nil {
		return "", err
	}
	return r.b.String(), nil
}

// RenderWritingMath is Render with whether that rendering is written in the math grammar
// (writesMath, WritesMath of doc), as the one render that wrote it chose: a comparison of two
// renderings holds the grammar beside the bytes, since equal bytes in two grammars are two trees
// (`$y$` is a formula in one and text in the other), and takes it here without walking doc again.
func RenderWritingMath(doc *Node) (string, bool, error) {
	r, err := render(doc, maxSpanCells)
	if err != nil {
		return "", false, err
	}
	return r.b.String(), r.math, nil
}

// renderSpanless is the renderer of Render writing no cell for a table's spans: each cell once,
// and the header as wide as the widest row as it holds cells (tableGrid). The read-back of one
// document-level block at a time (ReadBackBlock) reads it so. It runs once for each block a write
// changed, where a budget for each render would let a write across many tables add maxSpanCells
// cells for every one of them; a render of the whole document, the one a write stores or reads
// back (NewMisread), spends one budget in all.
func renderSpanless(doc *Node) (*renderer, error) {
	return render(doc, 0)
}

// SpanBudget is one budget of the empty cells tables' spans add (maxSpanCells) that several renders
// share, where together they write what one render of a document writes: each spends what its
// tables' spans add, and the next has what is left.
type SpanBudget struct{ cells int }

func NewSpanBudget() *SpanBudget {
	return &SpanBudget{cells: maxSpanCells}
}

func (b *SpanBudget) Render(doc *Node) (string, error) {
	r, err := render(doc, b.cells)
	if err != nil {
		return "", err
	}
	b.cells = r.spanBudget
	return r.b.String(), nil
}

func RenderWithBlockOffsets(doc *Node) (string, []BlockOffset, error) {
	return renderWithBlockOffsets(doc, true)
}

// RenderWithBlockOffsets is RenderWithBlockOffsets of d's tree without validating it again: the
// renderer's own refusals still run, and a panic in it is still an ErrPanic. The zero
// ValidDocument is RenderWithBlockOffsets' error for a nil tree.
func (d ValidDocument) RenderWithBlockOffsets() (string, []BlockOffset, error) {
	return renderWithBlockOffsets(d.doc, false)
}

func renderWithBlockOffsets(doc *Node, validate bool) (string, []BlockOffset, error) {
	r, err := renderDocument(doc, maxSpanCells, validate, false, writesMath)
	if err != nil {
		return "", nil, err
	}
	return r.b.String(), r.blockOffsets, nil
}

// RenderWithBlockOffsetsIn is RenderWithBlockOffsets written in the grammar math names rather than
// in the one this build chooses (writesMath): in the math grammar where math says so or doc holds
// math (holdsMath), since the base grammar has no spelling for a formula, and in the base grammar
// otherwise, whatever this build creates. wroteMath is the grammar it wrote. It is for a tree read
// from a stored rendering by its stamp (ParseStoredRendering): rendered in the grammar that stamp
// reads (StampReadsMath), it is that version's own rendering on every build, the one its writer
// stored, where this build's grammar could write the same tree otherwise (a base-grammar version's
// bare `$x$` escaped on a build that creates math).
func RenderWithBlockOffsetsIn(doc *Node, math bool) (markdown string, offsets []BlockOffset, wroteMath bool, err error) {
	r, err := renderDocument(doc, maxSpanCells, true, false, func(holds bool) bool { return holds || math })
	if err != nil {
		return "", nil, false, err
	}
	return r.b.String(), r.blockOffsets, r.math, nil
}

func render(doc *Node, spanCells int) (*renderer, error) {
	return renderDocument(doc, spanCells, true, false, writesMath)
}

// renderDocument is render, validating doc first only when validate says so, recording the
// renderer's layout as well when recordLayout says so, and writing in the grammar writes picks from
// whether doc holds math (writesMath for this build's rendering): ValidDocument's rendering passes
// false for the tree it validated once already. A nil or non-doc tree is refused either way, every
// refusal of the renderer's own runs either way, and a panic is an ErrPanic either way.
func renderDocument(doc *Node, spanCells int, validate, recordLayout bool, writes func(holds bool) bool) (r *renderer, err error) {
	// The renderer reads back what it writes (blockKinds, parseInlineWithDefinitions).
	defer recoverPanic(&r, &err, "rendering a document")
	if doc == nil || doc.Type != "doc" {
		if doc == nil {
			return nil, fmt.Errorf("%w: Render wants a doc, got nil", ErrSchema)
		}
		return nil, fmt.Errorf("%w: Render wants a doc, got %q", ErrSchema, doc.Type)
	}
	if validate {
		if err := doc.Validate(); err != nil {
			return nil, err
		}
	}
	// Anchor marks render nothing, but one that starts or ends inside a word splits its text into
	// runs, and an escape is decided within one run: rendering the document without them merges
	// the runs, so a mark never changes the markdown (`snake_case`, never `snake\_case`). The line
	// breaks the browser editor holds that markdown has no form for are written as it draws them,
	// but the final run of hard breaks of a paragraph or a heading, which no markdown ends a block
	// with, is written as nothing, as the browser editor's writers write it; a final run that holds
	// a soft line break is written as nothing too (childrenAsWritten).
	written, ends := asWrittenWithRunEnds(doc)
	breakLineHTML := htmlOnBreakLines(doc, written)
	doc = written
	if holdsOnlyAnEmptyParagraph(doc) {
		// Such a document writes nothing, in either grammar; its renderer still states the grammar
		// the rule chooses (writes), as a version's stamp of it does.
		r = &renderer{spanBudget: spanCells, math: writes(false)}
		if recordLayout {
			r.layout = onlyAnEmptyParagraphLayout(r.math)
		}
		return r, nil
	}
	labels := definedFootnoteLabels(doc)
	r = renderBlocks(doc, labels, breakLineHTML, ends, false, spanCells, recordLayout, writes)
	blankEmptyCode := r.wroteBlankEmptyCode
	// An empty code block in a typed block in a spread list item is written with a line between its
	// fences, as the writer before sjawhar/legion#1464 wrote it, except in a document holding a
	// shape this parser reads only as the browser editor does, where that line is refused
	// (emptyCodeWrittenBare): there the document is written again with the fences alone.
	if r.err == nil && r.wroteBlankEmptyCode && holdsBrowserOnlyShape(r.b.Bytes(), r.math) {
		r = renderBlocks(doc, labels, breakLineHTML, ends, true, spanCells, recordLayout, writes)
	}
	if r.err != nil {
		return nil, r.err
	}
	if recordLayout {
		r.layout.finish(doc, spanCells, r, blankEmptyCode)
	}
	return r, nil
}

func renderBlocks(doc *Node, labels footnoteLabelSet, breakLineHTML map[*Node]bool, ends runEnds, bareEmptyCode bool, spanCells int, recordLayout bool, writes func(holds bool) bool) *renderer {
	holds := holdsMath(doc)
	r := &renderer{footnoteLabels: labels, breakLineHTML: breakLineHTML, runEnds: ends, bareEmptyCode: bareEmptyCode, spanBudget: spanCells, math: writes(holds), holdsFormula: holds}
	if recordLayout {
		r.layout = newLayout(len(doc.Children))
	}
	r.blocks(doc.Children, "")
	if r.err != nil {
		return r
	}
	// A rule opening the document is written `---`, as it always was, except where that is
	// misread; there it is `***`, the same length. A `---` there opens front matter: a later line
	// that is `---` - a second rule, a code line - closes it and everything up to there reads as
	// front matter, and with no such line the browser editor's parser, having tried the front
	// matter to the document's end, reads no list, quote, footnote definition or typed block in the
	// rest.
	if doc.Children[0].Type == "hr" {
		if front, _, _ := parseFrontmatterBlock(r.b.Bytes()); front != nil || holdsAContainerTheBrowserDrops(doc) {
			copy(r.b.Bytes(), "***")
		}
	}
	return r
}

func holdsBrowserOnlyShape(markdown []byte, math bool) bool {
	_, rest, unclosed := parseFrontmatterBlock(markdown)
	root, err := blockReader.withMath(math, true).parse(markdown[rest:], unclosed, readBackBudget(), fromStart)
	return err == nil && browserOnlyShape(root) != ""
}

// holdsAContainerTheBrowserDrops reports whether doc holds, at its top level, a block the browser
// editor's parser reads no more after an unclosed `---` opener: a list, a quote, a footnote
// definition or a typed block (frontmatterAttempt).
func holdsAContainerTheBrowserDrops(doc *Node) bool {
	for _, child := range doc.Children {
		switch child.Type {
		case "bullet_list", "ordered_list", "blockquote", "footnote_definition":
			return true
		}
		if IsTypedBlock(child.Type) {
			return true
		}
	}
	return false
}

// footnoteLabelSet is every label a document's footnote definitions carry, wherever they stand,
// kept two ways: as the browser editor's parser compares labels (FootnoteLabelKey), since it
// matches a reference to its definition whatever the case, and lowercased, as this renderer
// compared them before it did, since text escaped then must be escaped still.
type footnoteLabelSet struct {
	keys, lowered    map[string]bool
	longestRuneCount int
	hasBracket       bool
}

// refersTo reports whether text shaped like a reference with label is escaped: it would read as a
// reference to a defined label, or this renderer escaped it when it lowercased labels. An escape
// the parser does not need reads back as the same text. footnoteReferenceText asks only of a label
// no longer than a defined one could fold to, so the folds of a text are linear in it.
func (labels footnoteLabelSet) refersTo(label string) bool {
	return labels.keys[FootnoteLabelKey(label)] || labels.lowered[strings.ToLower(label)]
}

func definedFootnoteLabels(doc *Node) footnoteLabelSet {
	labels := footnoteLabelSet{keys: make(map[string]bool), lowered: make(map[string]bool)}
	var walk func(*Node)
	walk = func(node *Node) {
		if node.Type == "footnote_definition" {
			if label, ok := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Get(); ok {
				labels.keys[FootnoteLabelKey(label)] = true
				labels.lowered[strings.ToLower(label)] = true
				runeCount := 0
				for range label {
					runeCount++
				}
				labels.longestRuneCount = max(labels.longestRuneCount, runeCount)
				labels.hasBracket = labels.hasBracket || strings.Contains(label, "[")
			}
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(doc)
	return labels
}

func (r *renderer) blocks(nodes []*Node, prefix string) {
	otherMarkers := otherListMarkers(nodes)
	for i, n := range nodes {
		if i > 0 {
			r.writeSyntax("\n" + strings.TrimRight(prefix, " ") + "\n")
		}
		r.otherListMarker = otherMarkers[i]
		spans := r.spanBudget
		r.block(n, prefix)
		if r.layout != nil {
			r.layout.record(r, n, otherMarkers[i], spans)
		}
	}
	if len(nodes) > 0 {
		r.writeSyntax("\n")
	}
}

func (r *renderer) blocksNoTrailing(nodes []*Node, prefix string) {
	otherMarkers := otherListMarkers(nodes)
	for i, n := range nodes {
		if i > 0 {
			blanks := 1
			if previous := nodes[i-1]; isList(previous) {
				blanks, _ = r.blanksAfterList(previous, n)
			}
			r.writeSyntax("\n" + strings.Repeat(strings.TrimRight(prefix, " ")+"\n", blanks) + prefix)
		}
		r.otherListMarker = otherMarkers[i]
		r.block(n, prefix)
	}
}

// otherListMarkers reports, for each of a container's blocks, whether it is a list written with
// its kind's other marker (`*` for `-`, `)` for `.`): a list of the same kind as the block before
// it, past any empty paragraph, which is written as nothing, takes the marker that list did not,
// so the two read back as two lists, as the browser editor writes them. Written with one marker,
// two lists side by side read back as one.
func otherListMarkers(blocks []*Node) []bool {
	other := make([]bool, len(blocks))
	var markers listMarkers
	for index, block := range blocks {
		other[index] = markers.next(markerClass(block))
	}
	return other
}

// CommonMark uses only the first marker to set a list's start. Repeating the largest
// marker keeps later items in the list instead of writing a tenth digit.
func orderedListNumber(start, index int) int {
	return min(start+index, maxOrderedListNumber)
}

func listItemMarker(ordered bool, number int, other bool) string {
	switch {
	case ordered && other:
		return strconv.Itoa(number) + ") "
	case ordered:
		return strconv.Itoa(number) + ". "
	case other:
		return "* "
	default:
		return "- "
	}
}

func (r *renderer) block(n *Node, prefix string) {
	start := r.b.Len()
	blockOffset := -1
	if n.Type != "doc" && !isInlineNodeType(n.Type) {
		if id := n.ID(); id != "" {
			blockOffset = len(r.blockOffsets)
			r.blockOffsets = append(r.blockOffsets, BlockOffset{ID: id, Type: n.Type, From: start})
		}
	}
	defer func() {
		if blockOffset >= 0 {
			r.blockOffsets[blockOffset].To = r.b.Len()
		}
	}()
	if r.err != nil {
		return
	}
	switch n.Type {
	case "paragraph":
		r.paragraphInline(n.Children, prefix, textblockBoundaries(n, n.Children, false))
	case "heading":
		r.heading(n, prefix)
	case "blockquote":
		r.writeSyntax("> ")
		r.enter(n, prefix+"> ")
		r.blocksNoTrailing(n.Children, prefix+"> ")
		r.blanksEndingQuotedList(n.Children, prefix+"> ", r.quoteEndsAtFence())
		r.leave()
	case "bullet_list", "ordered_list":
		r.list(n, prefix)
	case "math_block":
		// Native display fences stay distinct from legacy code_block(language=math).
		source := MathSource(n)
		fence := strings.Repeat("$", max(2, longestRun(source, '$')+1))
		r.writeSyntax(fence)
		r.writeSyntax("\n")
		if source != "" {
			// Each line of the source takes the containers' prefix as a code block's line does,
			// a blank one in a footnote definition without its indentation (writeCodeLinePrefix):
			// after a line feed, and after a CR that no line feed follows, at which micromark and
			// Go's reader (lastLineColumns) end the formula's line, as the browser's writer does.
			// A CR that ends the source takes none: the line feed written after it ends that line
			// with it.
			written := 0
			if prefix != "" {
				// writeCodeLinePrefix reads the line ahead only in a footnote definition with no
				// quote inside it (inFootnoteBelowQuotes); elsewhere every line takes the whole
				// prefix. The frame is the same for every line, so that is decided once here.
				footnote := r.scope().inFootnoteBelowQuotes()
				r.writeDisplayLinePrefix(source, prefix, footnote)
				for index := range len(source) {
					if char := source[index]; char == '\n' || char == '\r' && index+1 < len(source) && source[index+1] != '\n' {
						r.writeText(source[written : index+1])
						r.writeDisplayLinePrefix(source[index+1:], prefix, footnote)
						written = index + 1
					}
				}
			}
			r.writeText(source[written:])
			r.writeSyntax("\n")
		}
		r.writeSyntax(prefix)
		r.writeSyntax(fence)
	case "code_block":
		language := attrsOf[CodeBlockAttrs](n.Attrs.Core).Language.Value()
		fence := codeBlockFence(n)
		if emptyCode(n) && r.emptyCodeWrittenBare() {
			r.writeSyntax(fence + language + "\n" + prefix + fence)
			return
		}
		r.writeSyntax(fence + language + "\n")
		var text strings.Builder
		for _, child := range n.Children {
			text.WriteString(child.Text)
		}
		r.writeCodeLinePrefix(text.String(), prefix)
		for _, child := range n.Children {
			if child.Type != "text" {
				r.err = fmt.Errorf("%w: code block contains %q", ErrSchema, child.Type)
				return
			}
			r.writeCodeText(child, prefix)
		}
		r.writeSyntax("\n" + prefix + fence)
	case "hr":
		if r.asteriskRule {
			r.writeSyntax("***")
			r.asteriskRule = false
		} else {
			r.writeSyntax("---")
		}
	case "frontmatter":
		for _, child := range n.Children {
			if child.Type != "text" {
				r.err = fmt.Errorf("%w: frontmatter contains %q", ErrSchema, child.Type)
				return
			}
			r.writeText(child.Text)
		}
	case "table":
		r.table(n, prefix)
	case "footnote_definition":
		label := attrsOf[FootnoteAttrs](n.Attrs.Core).Label.Value()
		r.footnoteLineAt, r.footnoteLabel = r.b.Len(), escapeFootnoteLabel(label, r.math)
		if r.definitionOpensOnALaterLine() {
			r.writeSyntax("[^" + r.footnoteLabel + "]:\n" + prefix + definitionIndent)
		} else {
			r.writeSyntax("[^" + r.footnoteLabel + "]: ")
		}
		// The browser editor's parser reads the lines of a definition a list item holds as the
		// item's, so in a tight item a blank line between two of its blocks would spread the item.
		tightAround := r.inTightItemBelowQuotes()
		r.enter(n, prefix+definitionIndent)
		if tightAround {
			r.itemBlocks(n.Children, false, prefix, prefix+definitionIndent, false)
		} else {
			r.blocksNoTrailing(n.Children, prefix+definitionIndent)
		}
		r.leave()
	default:
		typ, typed := typedBlock(n.Type)
		if !typed {
			r.err = fmt.Errorf("%w: cannot render block %q", ErrSchema, n.Type)
			return
		}
		attrs, values, err := renderTypedAttributes(n, typ)
		if err != nil {
			r.err = err
			return
		}
		if blockOffset >= 0 {
			r.blockOffsets[blockOffset].Attributes = values
		}
		colons := typedFence(n, len(prefix))
		fence := strings.Repeat(":", colons)
		if holdsOnlyAnEmptyParagraph(n) && r.itemBelowQuotes() != nil && !itemWritesOnly(r.itemBelowQuotes(), n) {
			// Its empty paragraph written as a line would be a blank line in a typed block in a
			// list item, which the browser editor reads as spacing the item; written as nothing,
			// both parsers read the typed block back holding it. The one place that line is
			// written is a spread item this block alone fills (itemWritesOnly), where nothing else
			// of the item carries the spread - not a tight item, not a spread one whose other
			// blocks a blank line already stands between, and not a footnote definition the item
			// holds, where that line is read as the definition's end and as the item's alike
			// (readSpreads).
			r.writeSyntax(fence + n.Type + "{" + attrs + "}\n" + prefix + fence)
			return
		}
		r.writeSyntax(fence + n.Type + "{" + attrs + "}\n" + prefix)
		tight := r.inTightItemBelowQuotes()
		// The block's own schema fills an empty paragraph in ahead of another block
		// (opensWithAParagraph, emptyParagraphFirst), so writing that paragraph's line would put a
		// blank line in the block that neither parser reads back as it: written as nothing, both
		// read the block holding it again.
		children := n.Children
		if opensWithAParagraph(n.Type) && opensWithUnwrittenParagraph(n) {
			children = children[1:]
		}
		r.enterTyped(n, prefix, colons)
		if tight {
			// A typed block's lines are the list item's, so a tight item's typed block writes its
			// blocks as the item writes its own (itemBlocks): a blank line between two of them
			// would be a blank line of the item, which the browser editor reads as spacing it.
			r.itemBlocks(children, false, prefix, prefix, false)
		} else {
			r.blocksNoTrailing(children, prefix)
		}
		r.blanksEndingQuotedList(n.Children, prefix, true)
		// A spread item whose only written block is this one has no blank line between two of its
		// own blocks to be spread by, so the line that spreads it stands inside the typed block,
		// above its closing fence, where the browser editor's parser reads it as the item's
		// (readSpreads). A footnote definition the item holds reads that line as its end and as the
		// item's alike, so the writer puts none inside one.
		if !r.inFootnote() && !holdsOnlyAnEmptyParagraph(n) && itemWritesOnly(r.itemBelowQuotes(), n) {
			r.writeSyntax("\n" + strings.TrimRight(prefix, " "))
		}
		r.leave()
		r.writeSyntax("\n" + prefix + fence)
	}
}

// loosenessReadsSpread reports whether goldmark's looseness reads list's and its items' spread as
// list holds them (parseList): an item is spread exactly where it writes more than one block, an
// empty paragraph beside other blocks writing nothing, and the list only where no item is.
func loosenessReadsSpread(list *Node) bool {
	anySpread := false
	for _, item := range list.Children {
		written := 0
		for _, child := range item.Children {
			if child.Type != "paragraph" || len(child.Children) > 0 {
				written++
			}
		}
		spread := listSpread(item).Value()
		if spread != (written > 1) {
			return false
		}
		anySpread = anySpread || spread
	}
	return !anySpread || !listSpread(list).Value()
}

// holdsOnlyAnEmptyParagraph reports whether container n holds nothing but one empty paragraph,
// which both parsers read an empty container as holding (emptyParagraphFirst).
func holdsOnlyAnEmptyParagraph(n *Node) bool {
	return len(n.Children) == 1 && n.Children[0].Type == "paragraph" && len(n.Children[0].Children) == 0
}

// typedFence is the number of colons a typed block whose lines start at column is written with:
// three, or one more than the longest line of colons inside it that could close it
// (closingColons). A renderer prefix is spaces and `> `, so its length is that column.
func typedFence(n *Node, column int) int {
	return max(3, closingColons(n, column)+1)
}

// heading writes heading n as asWritten gives it, without its final run of hard breaks
// (childrenAsWritten): a heading of hard breaks alone is an empty heading, and each hard break left
// stands before another inline node. It is written in the form textblockBoundaries gives it:
// setext, its lines as a paragraph's and an underline after them, or ATX, each hard break written
// as a space.
func (r *renderer) heading(n *Node, prefix string) {
	level := HeadingLevel(n)
	boundaries := textblockBoundaries(n, n.Children, false)
	if !boundaries.heading {
		underline := "---"
		if level == 1 {
			underline = "==="
		}
		r.setextInline(n.Children, prefix, boundaries)
		r.writeSyntax("\n" + prefix + underline)
		return
	}
	r.writeSyntax(strings.Repeat("#", level) + " ")
	r.inlineAfterSyntax(hardBreaksAsSpaces(n.Children), prefix, boundaries)
}

func (r *renderer) list(n *Node, prefix string) {
	other, afterTable := r.otherListMarker, r.listAfterTable
	r.listAfterTable = false
	start := 1
	if n.Type == "ordered_list" {
		start = IntOr(attrsOf[OrderedListAttrs](n.Attrs.Core).Order, 1)
	}
	readsLoose := loosenessReadsSpread(n)
	for index, item := range n.Children {
		if item.Type != "list_item" {
			r.err = fmt.Errorf("%w: list contains %q", ErrSchema, item.Type)
			return
		}
		if index > 0 {
			var blanks int
			if previous := n.Children[index-1]; r.definitionEndsItem(previous) {
				blanks = r.blanksAfterDefinitionItem(previous, item)
			} else {
				blanks = r.blanksAfterItem(n, previous)
			}
			r.writeSyntax("\n" + strings.Repeat(strings.TrimRight(prefix, " ")+"\n", blanks) + prefix)
		}
		marker := listItemMarker(n.Type == "ordered_list", orderedListNumber(start, index), other)
		r.writeSyntax(marker)
		// A task item whose first paragraph is empty is written as the plain item, checked or not:
		// the same list with the emptied item's box removed. No form of the marker alone reads back
		// as a task, `- [ ]` reads back as an item holding the text `[ ]`, and a box before another
		// block on the marker's line would read back as that block's text. The blocks after it keep
		// their own boxes.
		if checked, ok := attrsOf[ListItemAttrs](item.Attrs.Core).Checked.Get(); ok && !opensWithEmptyParagraph(item) {
			if checked {
				r.writeSyntax("[x] ")
			} else {
				r.writeSyntax("[ ] ")
			}
			r.checkboxEnd = r.b.Len()
		}
		indent := prefix + strings.Repeat(" ", len(marker))
		// An empty first paragraph is written as nothing: a blank line after an empty marker line
		// would end the item, and both parsers read an item that opens with another block as
		// holding an empty paragraph first (`- # h`). The next block is written on the marker's
		// line, a list only where that line then holds more than list markers and can interrupt a
		// paragraph (writesSublistOnMarkerLine). Before any other list the item writes its marker
		// alone (bare), and the list on the next line at the item's indent, with no blank line
		// between them even where the item is spread, since an empty marker line and a blank line
		// after it end the item. A rule on the marker's line is written with the other character
		// from the marker's, since `- ---` and `* ***` are thematic breaks at the list's level:
		// `***`, and `---` after `* `.
		//
		// The one exception is the first item of a list on the line right after a table's last
		// row: goldmark reads the table as a paragraph, which an empty item does not interrupt, so
		// a marker alone there would be the table's row, which Parse refuses (markBlockRows), and a
		// lone `-` the setext underline of any text standing before the table in that paragraph,
		// which Parse refuses too. That item writes its list on its marker's line, as `- - ` or
		// `1. - `, which both readers read there as an item holding the list: a marker with
		// something after it interrupts the table, and the line holds two markers at most, which
		// are no thematic break. A list whose first item holds only an empty paragraph has nothing
		// to write after its marker, and opens after a blank line where its marker alone would
		// not read back (continuesTable).
		children := item.Children
		skipped := opensWithUnwrittenParagraph(item)
		bare := skipped && firstLineHoldsMarkersAlone(item) && !(index == 0 && afterTable)
		if skipped {
			children = children[1:]
		}
		r.enterItem(item, indent, readsLoose)
		if bare {
			r.writeSyntax("\n" + indent)
		}
		r.itemBlocks(children, listSpread(item).Value(), prefix, indent, skipped && !bare && marker != "* ")
		r.leave()
	}
}

// spreadElsewhere reports whether a blank line a spread item writes between two of blocks, its
// own, spreads it wherever it stands: one after a block that is neither a list nor a footnote
// definition, whose blank lines after them can be theirs.
func spreadElsewhere(blocks []*Node) bool {
	for index := 1; index < len(blocks); index++ {
		if previous := blocks[index-1]; previous.Type != "footnote_definition" && !isList(previous) {
			return true
		}
	}
	return false
}

// itemWritesOnly reports whether block is the one block item writes, an empty paragraph it opens
// with writing nothing (opensWithUnwrittenParagraph): no blank line between two of item's blocks
// is written there, so a spread item is spread by a line inside block alone.
func itemWritesOnly(item, block *Node) bool {
	if item == nil || !listSpread(item).Value() {
		return false
	}
	children := item.Children
	if opensWithUnwrittenParagraph(item) {
		children = children[1:]
	}
	return len(children) == 1 && children[0] == block
}

func opensWithUnwrittenParagraph(item *Node) bool {
	return len(item.Children) > 1 && opensWithEmptyParagraph(item)
}

// writesSublistOnMarkerLine reports whether list item item, which opens with an empty paragraph
// written as nothing (opensWithUnwrittenParagraph), writes the list after it on its marker's line:
// a list that opens on the line after a paragraph alone (opensAfterParagraphAlone), a bullet list or
// an ordered list starting at 1, whose first item's first line holds more than list markers
// (firstLineHoldsMarkersAlone). Both parsers decide once for a line whether it interrupts the
// paragraph above it, and a marker with nothing after it, or an ordered marker past 1, does not
// (emptyItemGuard), whatever stands before it on the line: `- P\n  - - ` reads back as an item
// holding the text `-`, and `- P\n  - 2. B` as one holding `2. B`. A line of markers alone can be a
// thematic break as well, as `- - - ` is. Any other list after the empty paragraph is written on the
// line after the item's marker alone, except where that marker would stand alone on the line right
// after a table (list). The browser editor's writer holds the same rule
// (packages/proof-editor/src/empty-list-paragraph.ts), but writes a block that is neither such a
// list nor a heading on a line of its own, but for the cases that file names, where this writer
// writes it on the marker's line.
func writesSublistOnMarkerLine(item *Node) bool {
	return opensWithUnwrittenParagraph(item) && isList(item.Children[1]) && opensAfterParagraphAlone(item.Children[1])
}

// firstLineHoldsMarkersAlone reports whether the first line list item item writes holds its list
// markers and nothing after them: it opens with an empty paragraph and holds nothing else, or a list
// after it that it does not write on its marker's line (writesSublistOnMarkerLine), so its marker
// stands alone on that line. Every other block after an empty paragraph is written on the marker's
// line (list). It calls writesSublistOnMarkerLine, which calls opensAfterParagraphAlone, which calls
// it again on the first item of the list after the empty paragraph: each round goes one list level
// deeper, down the first items alone, so the tree's depth bounds them.
func firstLineHoldsMarkersAlone(item *Node) bool {
	if !opensWithEmptyParagraph(item) {
		return false
	}
	return len(item.Children) == 1 || isList(item.Children[1]) && !writesSublistOnMarkerLine(item)
}

// opensWithEmptyParagraph reports whether list item item's first paragraph is empty, alone or
// before other blocks: a task item that does is written as a plain item (list), so it counts as
// no task (CountTasks).
func opensWithEmptyParagraph(item *Node) bool {
	children := item.Children
	return len(children) > 0 && children[0].Type == "paragraph" && len(children[0].Children) == 0
}

// itemBlocks writes blocks the browser editor's parser reads as a list item's lines - the item's
// own, those of a footnote definition the item holds, or those of a typed block it holds - at
// indent, their lines' prefix, where prefix is the list's. A tight item writes its blocks on consecutive lines, where a paragraph
// would run on into a paragraph after it and underline itself with a rule's `---`, and a block
// whose first line would be a row of a table before it (continuesTable) would be one. The browser
// editor's writer puts a blank line between two paragraphs (the item then reads back spread) and
// writes a rule `***`, and so does this renderer, which writes a blank line after such a table too;
// firstRule reports whether a rule opening the blocks is written `***` too.
//
// One blank line is written wherever the block after would otherwise be absorbed: a block that
// cannot open on the line after the block before it (opensAfterBlock, mergesIntoQuote), written after a block that
// ends in a paragraph a lazy line continues (blockEndsInParagraph), would be read as that
// paragraph's own text - a paragraph taken into the quote before it, a list that interrupts no
// paragraph read as text, an empty item's marker read as a setext underline. The item then reads
// back spread. Whole-document writes refuse a tree that still holds the item tight
// (RefuseMisreadDocument); an edit takes that spread before its stored text is judged
// (SettleDerived, RefuseMisreadStored), while settlement stores its rendering unjudged.
func (r *renderer) itemBlocks(blocks []*Node, spread bool, prefix, indent string, firstRule bool) {
	otherMarkers := otherListMarkers(blocks)
	for index, child := range blocks {
		afterParagraph := index > 0 && blocks[index-1].Type == "paragraph"
		afterTable := false
		if index > 0 {
			blanks := 0
			previous := blocks[index-1]
			// A tight item writes a table on the line after a paragraph before it, which goldmark
			// reads with the table as one paragraph (continuesTable).
			textBeforeTable := index > 1 && blocks[index-2].Type == "paragraph" && len(blocks[index-2].Children) > 0
			if spread || afterParagraph && child.Type == "paragraph" || previous.Type == "table" && continuesTable(child, textBeforeTable) ||
				!opensAfterBlock(previous, child) && blockEndsInParagraph(previous) || mergesIntoQuote(previous, child) {
				blanks = 1
			}
			if isList(previous) {
				if after, exact := r.blanksAfterList(previous, child); exact {
					blanks = after
				}
			} else if previous.Type == "footnote_definition" && r.scope().quotes > 0 && !quoteListOrDefinition(child) {
				// In a quote the blank lines after a footnote definition are the definition's, an
				// empty definition's own line being one of them (definitionSpreadBlanks). A spread
				// item writes what spreads it where no blank line between two of its other blocks
				// does, and a tight one writes one only to keep a block that cannot open on the
				// line after a paragraph off the definition's, and none after a definition ending
				// in a list no line continues (endsInClosedList) or an empty one.
				own := 0
				if holdsOnlyAnEmptyParagraph(previous) {
					own = 1
				}
				switch {
				case spread && !spreadElsewhere(blocks):
					blanks = definitionSpreadBlanks(child) - own
				case spread || own == 0 && !opensAfterParagraphAlone(child) && !endsInClosedList(previous):
					blanks = 1
				}
			}
			r.writeSyntax("\n" + strings.Repeat(strings.TrimRight(prefix, " ")+"\n", blanks) + indent)
			// A quote on the line after a paragraph opens there, and a list opening it whose first
			// item cannot interrupt a paragraph would not: a quote line first leaves the list its
			// own line.
			if blanks == 0 && afterParagraph && opensWithListThatCannotInterrupt(child) {
				r.writeSyntax(">\n" + indent)
			}
			afterTable = blanks == 0 && previous.Type == "table"
		}
		r.asteriskRule = child.Type == "hr" && (afterParagraph && !spread || firstRule && index == 0)
		r.otherListMarker = otherMarkers[index]
		r.listAfterTable = afterTable && isList(child)
		r.block(child, indent)
	}
}

func (r *renderer) writeCodeText(node *Node, prefix string) {
	value := node.Text
	for offset := 0; offset < len(value); {
		newline := strings.IndexByte(value[offset:], '\n')
		if newline < 0 {
			r.writeText(value[offset:])
			return
		}
		end := offset + newline + 1
		r.writeText(value[offset:end])
		r.writeCodeLinePrefix(value[end:], prefix)
		offset = end
	}
}

// writeCodeLinePrefix writes prefix ahead of a code line, the first of rest. A blank line does not
// take a footnote definition's indentation, and both parsers keep what it holds as the code's, while
// every other container around the code takes its own columns from it, a list item no more than its
// width. So a blank code line there, where no quote stands inside the definition to carry its
// marker after that indentation, is written without the definition's indentation, and one holding
// nothing with no indentation after the prefix's last quote marker (`> `) - the code's first line
// as well as a later one.
func (r *renderer) writeCodeLinePrefix(rest, prefix string) {
	if frame := r.scope(); frame.inFootnoteBelowQuotes() && blankLineAhead(rest) {
		switch marker := strings.LastIndex(prefix, "> "); {
		case rest != "" && rest[0] != '\n':
			prefix = prefix[:frame.footnote.indentAt] + prefix[frame.footnote.indentAt+len(definitionIndent):]
		case marker >= 0:
			prefix = prefix[:marker+len("> ")]
		default:
			prefix = ""
		}
	}
	r.writeSyntax(prefix)
}

func blankLineAhead(text string) bool {
	end := strings.IndexByte(text, '\n')
	if end < 0 {
		end = len(text)
	}
	return strings.Trim(text[:end], " \t") == ""
}

// displayLineAhead is the first line of rest, a display formula's source from a line's start,
// without its line ending: up to its first CR or line feed, either of which ends a formula's line
// (lastLineColumns), the CR before the line feed written after the source included.
func displayLineAhead(rest string) string {
	if end := strings.IndexAny(rest, "\r\n"); end >= 0 {
		return rest[:end]
	}
	return rest
}

// writeDisplayLinePrefix writes prefix ahead of the display formula's line that rest starts with,
// as writeCodeLinePrefix writes a code line's where footnote says a blank line can drop a footnote
// definition's indentation, and whole where it cannot.
func (r *renderer) writeDisplayLinePrefix(rest, prefix string, footnote bool) {
	if footnote {
		r.writeCodeLinePrefix(displayLineAhead(rest), prefix)
		return
	}
	r.writeSyntax(prefix)
}

func emptyCode(node *Node) bool {
	for _, child := range node.Children {
		if child.Text != "" {
			return false
		}
	}
	return true
}

// codeBlockFence is a code block's fence: a run of its fence character (codeFenceChar), one longer
// than the longest run of that character in its text and at least three long.
func codeBlockFence(node *Node) string {
	fence := codeFenceChar(attrsOf[CodeBlockAttrs](node.Attrs.Core).Language.Value())
	longest := 0
	for _, child := range node.Children {
		longest = max(longest, longestRun(child.Text, fence))
	}
	return strings.Repeat(string(fence), max(longest, 2)+1)
}

// codeFenceChar is the character of the fence of a code block in language: a backtick, or a tilde
// where language holds a backtick, which a backtick fence's info string cannot hold.
func codeFenceChar(language string) byte {
	if strings.Contains(language, "`") {
		return '~'
	}
	return '`'
}

func longestRun(text string, char byte) int {
	longest, run := 0, 0
	for index := range len(text) {
		if text[index] != char {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	return longest
}

func isBareURLLink(node *Node, marks []Mark, escapePipes bool) bool {
	for _, mark := range marks {
		if mark.Type != "link" {
			continue
		}
		link := attrsOf[LinkAttrs](mark.Attrs.Core)
		href, title := link.Href.Value(), link.Title.Value()
		return (!escapePipes || !strings.Contains(node.Text, "|")) && href == node.Text && title == "" && isBareAutolink(node.Text)
	}
	return false
}

// isBareAutolink reports whether a link whose text is its href can be written as that bare text for
// the readers to link again. A backtick in it would be written escaped, and the tokenizer reads the
// escape's backslash into the URL, so such a link is written as an autolink (isAngleURLLink). A URL
// the tokenizer reads at all (literalLength), its scheme in any case, must be read whole: one ending
// in punctuation the tokenizer leaves out of a URL before an end (literalTrail) is never read back
// whole. One the tokenizer refuses, such as a host opening with `-`, the transform reads from the
// text's decoding, and must be read whole there (findURLs).
func isBareAutolink(value string) bool {
	if value == "" || strings.ContainsAny(value, " \t\n<>`") || len(value) >= len("www.") && strings.EqualFold(value[:len("www.")], "www.") {
		return false
	}
	if length := literalLength(value); length != 0 {
		return length == len(value)
	}
	urls := findURLs(value)
	return len(urls) == 1 && urls[0].start == 0 && urls[0].end == len(value)
}

// isBareWWWLink reports whether node is a www link, its href `http://` and its text, that the
// tokenizer reads whole from that text (literalLength), which is written as the bare text where the
// character before it is one the readers read a www URL after (renderer.wwwMayFollow) and its run
// reads back so (inlineWithEscapes), and as an explicit link otherwise (runSpelling.angleURLs). Text
// the tokenizer reads an email from is not one: it tries an email first.
func isBareWWWLink(node *Node, marks []Mark, escapePipes bool) bool {
	for _, mark := range marks {
		if mark.Type != "link" {
			continue
		}
		link := attrsOf[LinkAttrs](mark.Attrs.Core)
		href, title := link.Href.Value(), link.Title.Value()
		value := node.Text
		return title == "" && href == "http://"+value && len(value) > len("www.") && strings.EqualFold(value[:len("www.")], "www.") &&
			!strings.ContainsAny(value, " \t\n<>`") && !(escapePipes && strings.Contains(value, "|")) && literalEmail([]byte(value)) == 0 &&
			literalLength(value) == len(value)
	}
	return false
}

// isBareEmailLink reports whether node is an email link: its text an address the transform's email
// pattern matches whole and links standing alone (findEmails), its href that address's (emailHref).
// Such a link is written explicit, and as its text, escaped as text is, only where its run reads
// back in no other spelling (runSpelling.bareEmails): after an explicit link the engine begins a
// text node, which it searches for an address of its own, so text after the link that holds one
// at its start reads back linked; written bare, the link and that text are one text node, searched
// once.
func isBareEmailLink(node *Node, marks []Mark) bool {
	for _, mark := range marks {
		if mark.Type != "link" {
			continue
		}
		link := attrsOf[LinkAttrs](mark.Attrs.Core)
		href, title := link.Href.Value(), link.Title.Value()
		value := node.Text
		if title != "" || href != emailHref(value) {
			return false
		}
		found := findEmails(nil, value, 0, len(value))
		return len(found) == 1 && found[0].start == 0 && found[0].end == len(value)
	}
	return false
}

// literalLength is the length of the URL the browser editor's tokenizer reads from value, or 0. A
// bare URL it reads is written as its bytes are: the tokenizer reads a URL's escapes and
// references as written. The transform, which reads one the tokenizer refuses, reads it from the
// decoded text, so its text is escaped as other text is.
func literalLength(value string) int {
	length, _ := literalURL([]byte(value), &literalDomains{from: -1, end: -1})
	return length
}

// isAngleURLLink reports whether node is a link whose text is its href, holding a backtick, which
// is written `<href>`, as the browser editor writes it: both parsers read an autolink's text as
// written, escapes and references included, where bare text would be escaped and the tokenizer
// would read the escape's backslash into the URL. One an autolink cannot hold (whitespace, `<`,
// `>`, a pipe in a table cell) is written as an explicit link.
func isAngleURLLink(node *Node, marks []Mark, escapePipes bool) bool {
	for _, mark := range marks {
		if mark.Type != "link" {
			continue
		}
		link := attrsOf[LinkAttrs](mark.Attrs.Core)
		href, title := link.Href.Value(), link.Title.Value()
		value := node.Text
		return href == value && title == "" && strings.Contains(value, "`") &&
			len(value) > len("https://") && (strings.EqualFold(value[:len("http://")], "http://") || strings.EqualFold(value[:len("https://")], "https://")) &&
			!strings.ContainsAny(value, " \t\n\r<>") && !(escapePipes && strings.Contains(value, "|"))
	}
	return false
}

// angleAutolinkable reports whether value holds no character CommonMark's autolink refuses
// between `<` and `>`: an ASCII control, a space, `<`, `>` or DEL. The browser editor's writer
// writes a link as an autolink only then (mdast-util-to-markdown's formatLinkAsAutolink), and
// micromark reads one only then.
func angleAutolinkable(value string) bool {
	return !strings.ContainsFunc(value, func(char rune) bool { return char <= ' ' || char == '<' || char == '>' || char == 0x7f })
}

// writtenAsAddress reports whether a link node is written as its own address, bare or between
// `<` and `>` (isBareURLLink, isAngleURLLink), rather than as an explicit link. A document holding
// a formula (formula) writes one whose text CommonMark's autolink refuses (angleAutolinkable) as an
// explicit link instead, as the browser editor does: there it brackets every address it writes.
func writtenAsAddress(node *Node, marks []Mark, escapePipes, formula bool) bool {
	return (isBareURLLink(node, marks, escapePipes) || isAngleURLLink(node, marks, escapePipes)) &&
		(!formula || angleAutolinkable(node.Text))
}

// escapeLinkDestination writes a link's href as its destination (escapeDestination), an ampersand
// that would open a character reference written as `&amp;`, so a stored destination such as
// `x?a=1&amp;amp;b=2` keeps its bytes.
func escapeLinkDestination(href string, escapePipes, formula bool) string {
	return escapeDestination(href, escapePipes, "&amp;", formula)
}

func escapeImageSource(src string, escapePipes, formula bool) string {
	return escapeDestination(src, escapePipes, `\&`, formula)
}

// linkResource is the destination and title the writer writes between a link's `](` and `)`.
// Where a `}` in them would close a `\text{` group a formula before it on its line leaves open,
// the inline writer adds a backslash before it (formulaBoundaries), which both readers decode.
func linkResource(link Mark, escapePipes, formula bool) string {
	attrs := attrsOf[LinkAttrs](link.Attrs.Core)
	return escapeLinkDestination(attrs.Href.Value(), escapePipes, formula) + titleSuffix(attrs.Title.Value(), escapePipes)
}

// imageResource is the source and title the writer writes between an image's `](` and `)`, which
// take a backslash before a `}` as a link's resource does (linkResource).
func imageResource(image ImageAttrs, escapePipes, formula bool) string {
	return escapeImageSource(image.Src.Value(), escapePipes, formula) + titleSuffix(image.Title.Value(), escapePipes)
}

// escapeDestination writes href as a destination that both readers, which decode a destination's
// escapes and character references, read back as href: a backslash before ASCII punctuation,
// before a character written as a reference or ending href, which would escape what follows it
// (a reference by its `&`), is escaped, an ampersand where it would open a character reference
// (characterReferenceAt) is written as ampersand, an ASCII control character (asciiControl), which
// ends a destination or is none to the engine's parser, is written as its numeric reference, and
// a pipe in a table cell is escaped. An href holding a space or a parenthesis is written between
// angle brackets, a `<` or `>` in it escaped; any other is written bare, a `<` opening it escaped.
// A document holding a formula (formula) writes an href holding an ASCII control other than a line
// ending between angle brackets too, with each such control as it is, as the browser editor does:
// both readers read it back there, where its reference reads as U+FFFD.
func escapeDestination(href string, escapePipes bool, ampersand string, formula bool) string {
	rawControl := func(char rune) bool { return formula && asciiControl(char) && char != '\n' && char != '\r' }
	angle := strings.ContainsAny(href, " ()") || strings.ContainsFunc(href, rawControl)
	var written strings.Builder
	written.Grow(len(href) + 4)
	if angle {
		written.WriteByte('<')
	}
	for index := range len(href) {
		char := href[index]
		switch {
		case char == '\\' && (index+1 == len(href) || isASCIIPunctuation(href[index+1]) || asciiControl(rune(href[index+1]))),
			char == '|' && escapePipes,
			char == '<' && (angle || index == 0),
			char == '>' && angle:
			written.WriteByte('\\')
		case char == '&':
			if _, _, ok := characterReferenceAt(href, index); ok {
				written.WriteString(ampersand)
				continue
			}
		case asciiControl(rune(char)) && !rawControl(rune(char)):
			written.WriteString(numericEntity(rune(char)))
			continue
		}
		written.WriteByte(char)
	}
	if angle {
		written.WriteByte('>')
	}
	return written.String()
}

func asciiControl(char rune) bool {
	return char < ' ' || char == 0x7f
}

// titleSuffix writes a link or image title, quoted, so that the browser editor's parser, which
// decodes a title's escapes and character references, reads it back: a backslash and a quote are
// escaped, an ampersand only where it would open a character reference (characterReferenceAt),
// and in a table a pipe as well. A carriage return, which a reader that normalizes line endings
// (LineFeeds) reads as a line feed and every reader of stored text reads as a line ending where it
// is lone (loneCRAt), is written as its reference `&#13;`.
func titleSuffix(title string, escapePipes bool) string {
	if title == "" {
		return ""
	}
	var written strings.Builder
	written.Grow(len(title) + len(` ""`))
	written.WriteString(` "`)
	for index := range len(title) {
		char := title[index]
		switch {
		case char == '\\' || char == '"' || char == '|' && escapePipes:
			written.WriteByte('\\')
		case char == '&':
			if _, _, ok := characterReferenceAt(title, index); ok {
				written.WriteByte('\\')
			}
		case char == '\r':
			written.WriteString("&#13;")
			continue
		}
		written.WriteByte(char)
	}
	written.WriteByte('"')
	return written.String()
}

func escapeTablePipes(value string, escapePipes bool) string {
	if !escapePipes {
		return value
	}
	return strings.ReplaceAll(value, "|", "\\|")
}

func escapeTableHTMLPipes(value string, escapePipes bool) string {
	if !escapePipes {
		return value
	}
	return strings.ReplaceAll(value, "|", "&#124;")
}

// escapeFootnoteLabel writes label so that the browser editor's parser, which decodes a label's
// escapes and character references, reads it back: a bracket, a pipe, and a backslash before ASCII
// punctuation, before white space or at the label's end are escaped, an ampersand only where it
// opens a run shaped as a character reference (characterReferenceLength), and white space, which
// no label holds as written, is a numeric character reference, whose `&` a backslash right before
// it would escape.
// In the math grammar a `}` is escaped too, so a label cannot close an earlier formula's held
// group. Base-grammar documents keep their existing spelling.
func escapeFootnoteLabel(label string, math bool) string {
	var written strings.Builder
	written.Grow(len(label))
	for index, char := range label {
		switch {
		case char == '[' || char == ']' || char == '|' || math && char == '}':
			written.WriteByte('\\')
		case char == '\\' && (index+1 == len(label) || isASCIIPunctuation(label[index+1]) || unicode.IsSpace(firstRune(label[index+1:]))):
			written.WriteByte('\\')
		case char == '&' && characterReferenceLength(label, index) > 0:
			written.WriteByte('\\')
		case unicode.IsSpace(char):
			written.WriteString("&#" + strconv.Itoa(int(char)) + ";")
			continue
		}
		written.WriteRune(char)
	}
	return written.String()
}

func holdsHardBreak(nodes []*Node) bool {
	for _, n := range nodes {
		if n.Type == "hardbreak" {
			return true
		}
	}
	return false
}

// hardBreaksAsSpaces is nodes with each hard break written as a space, and nodes itself where they
// hold none.
func hardBreaksAsSpaces(nodes []*Node) []*Node {
	var out []*Node
	for index, n := range nodes {
		if n.Type != "hardbreak" {
			continue
		}
		if out == nil {
			out = slices.Clone(nodes)
		}
		out[index] = &Node{Type: "text", Text: " "}
	}
	if out == nil {
		return nodes
	}
	return out
}

// asWritten is doc as its markdown writes it: without the marks the rendering does not write
// (renderedMarkTypes), with each inline formula's source in its canonical form
// (CanonicalInlineSource) as its line writes it (formulaBoundaries) and with adjacent text runs
// under equal marks merged (writtenTree, which is what StripAnchorMarks copies), merging marks that
// differ only in an unwritten marker, with each line break its textblocks hold in the one form
// markdown carries, with each U+0000 as U+FFFD, and with each lone carriage return of code, raw
// HTML or front matter as a line feed (charactersWrittenTree); a display formula's source is no
// such literal, and keeps each carriage return it holds. Those characters are written last, once
// every merge is decided, so each decision is taken on the values as they are: two runs whose
// links differ only in a U+0000 and a U+FFFD stay two runs. The browser editor holds two more line
// breaks. A soft line break it keeps from a paste (a hard break with isInline) it draws as a
// space, and one is written: both parsers read a soft break as one too. A line feed in text
// outside code it draws as a line break (white-space: break-spaces), and a hard break is written,
// which both parsers read back as the editor draws it, except where nothing but whitespace follows
// it in its textblock: a hard break there reads back as a backslash, and a line feed as nothing,
// as trailing whitespace does. For the same reason the final run of hard breaks of a paragraph or a
// heading, those after its last other inline node, is written as nothing, as the browser editor's
// writers write it (childrenAsWritten): both parsers read back the block's words alone, a heading
// at its level, and a paragraph or a heading of hard breaks alone as the empty one it is then
// written as.
//
// It never writes doc, and shares doc's nodes, their attributes and their marks wherever they are
// written as they are: only a node written otherwise, and the nodes above it, is a copy, so a
// document with no anchor mark, no line break to rewrite, no U+0000 and no lone carriage return in
// a literal is doc itself. What it returns is only read.
func asWritten(doc *Node) *Node {
	return charactersWrittenTree(writtenTreeRecording(doc, true, true, false, nil), true, nil)
}

// runEnds is, for each text asWritten merged from runs whose marks differ only in a strong or
// emphasis marker, the marks of the last of those runs: the merged text carries the first run's
// marks, which decide what the writer closes and opens around it, and its end carries the last
// run's, which a mark of the text after it continues. A mark that continues one of a merged text's
// words holds more than spaces or tabs though the text's own marks do not hold it
// (spaceOnlyMark). It is nil where asWritten merged no such runs, and allocated only where it
// does; its keys follow the copies asWritten makes after a merge (writtenLineBreaks,
// charactersWrittenTree), and the table cell writer adds one for the last piece of a code text it
// splits (codePipesOutOfCode). A heading's hard breaks written as spaces leave its texts as they
// are (hardBreaksAsSpaces).
type runEnds map[*Node][]Mark

// asWrittenWithRunEnds is asWritten's tree with its runEnds, for the writers of its inline
// Markdown: Render and the layout's splicer. The exchange writer records its own on a tree that
// keeps code and front matter as the tree holds them (RenderExchange).
func asWrittenWithRunEnds(doc *Node) (*Node, runEnds) {
	var ends runEnds
	written := charactersWrittenTree(writtenTreeRecording(doc, true, true, false, &ends), true, &ends)
	return written, ends
}

// record keeps end, the marks of the last run merged into written, which differ from written's own
// only in a strong or emphasis marker (runEnds).
func (ends *runEnds) record(written *Node, end []Mark) {
	if *ends == nil {
		*ends = runEnds{}
	}
	(*ends)[written] = end
}

// move hands the end recorded for from, where there is one, to to, the copy written in from's
// place (runEnds). It writes only where from holds an end, so never to a nil map.
func (ends runEnds) move(from, to *Node) {
	if end, held := ends[from]; held {
		ends[to] = end
		delete(ends, from)
	}
}

// writtenTree is node as asWritten writes it before charactersWrittenTree rewrites characters
// after every merge is decided (childrenAsWritten); node itself where nothing under it is
// written otherwise. lineBreaks is whether a paragraph or heading at or under node has its line
// breaks written (writtenLineBreaks) and its final run of hard breaks taken off
// (childrenAsWritten): not under a textblock or a code block, and under none of them for
// StripAnchorMarks, which copies what it gives with lineBreaks false.
// alike also merges runs whose marks differ only in unwritten attributes.
// StripAnchorMarks leaves those distinct because its result is a tree a write keeps. cell is
// whether node stands in a table cell, where an inline formula's canonical source is a cell's.
func writtenTree(node *Node, lineBreaks, alike, cell bool) *Node {
	return writtenTreeRecording(node, lineBreaks, alike, cell, nil)
}

// writtenTreeRecording is writtenTree recording in ends, where it is not nil, the end of each
// text it merges from runs whose markers differ (runEnds).
func writtenTreeRecording(node *Node, lineBreaks, alike, cell bool, ends *runEnds) *Node {
	marks, marksKept := renderedMarks(node.Marks)
	children, childrenKept := childrenAsWritten(node, lineBreaks, alike, cell, ends)
	if marksKept && childrenKept {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: marks, Children: children}
}

func renderedMarks(marks []Mark) ([]Mark, bool) {
	rendered := 0
	for _, mark := range marks {
		if renderedMarkTypes[mark.Type] {
			rendered++
		}
	}
	switch rendered {
	case len(marks):
		return marks, true
	case 0:
		return nil, false
	}
	out := make([]Mark, 0, rendered)
	for _, mark := range marks {
		if renderedMarkTypes[mark.Type] {
			out = append(out, mark)
		}
	}
	return out, false
}

// childrenAsWritten is node's children as asWritten writes them, and whether that is node's own
// slice. Each child is written (writtenTree), and adjacent text runs whose written marks are equal
// merge into one that keeps the first's attributes and children. A paragraph or heading's children
// then have their line breaks written where they hold one to rewrite (holdsLineBreakToWrite), and
// then lose their final run of hard breaks, whether or not they held one to rewrite: CommonMark has
// no form for a hard break at the end of a block, where a backslash reads back as text, a heading
// of level 1 or 2 that holds a break is written setext (heading) and one of level 3 to 6 writes it
// as a trailing space, so the block is written as its inline nodes before that run, and one of hard
// breaks alone as an empty one. Every hard break before the run is written as it is, a heading's by
// heading, and a soft break is a space by then. Every final run that holds a soft line break goes
// first, before that soft break is written as a space that would end the block in whitespace. The
// browser editor's writers write such a run as nothing where the run's one soft break ends it, as
// Milkdown drops a paragraph's or a heading's last break and writes an earlier soft break as a
// line ending; they also write a list item's first paragraph of breaks alone as nothing, whatever
// the breaks' order (withFirstParagraphEmptied, packages/proof-editor/src/empty-list-paragraph.ts).
// Last, their formulas' sources are written as their lines write them (withFormulaBoundaries).
// Nothing here writes a U+0000. charactersWrittenTree does that after every merge, so two runs
// whose links differ only in a U+0000 and a U+FFFD stay two runs. Where ends is not nil it records
// the end of each text merged from runs whose markers differ (runEnds).
func childrenAsWritten(node *Node, lineBreaks, alike, cell bool, ends *runEnds) ([]*Node, bool) {
	if node.Type == "math_inline" {
		// A formula is written with its canonical source, which reads back as itself.
		children, changed := canonicalFormula(node, cell)
		return children, !changed
	}
	textblock := lineBreaks && (node.Type == "paragraph" || node.Type == "heading")
	childLineBreaks := lineBreaks && !textblock && node.Type != "code_block" && node.Type != "math_block"
	children := node.Children
	// out is nil while the children written so far are node's own; merged is whether its last
	// node is a merge of runs this pass made, whose text a later run may extend.
	var out []*Node
	merged := false
	for index, child := range children {
		if emptyMathInline(child) {
			if out == nil {
				out = make([]*Node, index, len(children))
				copy(out, children[:index])
			}
			continue
		}
		clean := writtenTreeRecording(child, childLineBreaks, alike, cell || tableCellNode(node.Type), ends)
		var previous *Node
		if len(out) > 0 {
			previous = out[len(out)-1]
		} else if out == nil && index > 0 {
			previous = children[index-1]
		}
		// equal is whether the two runs' marks are equal, so that a merge of them records no end.
		var mergeable, equal bool
		if previous != nil && previous.Type == "text" && clean.Type == "text" {
			equal = marksEqual(previous.Marks, clean.Marks)
			mergeable = equal || alike && sameWrittenMarks(previous.Marks, clean.Marks)
		}
		if mergeable && merged {
			previous.Text += clean.Text
			switch {
			case ends == nil:
			case equal:
				delete(*ends, previous)
			default:
				ends.record(previous, clean.Marks)
			}
			continue
		}
		if out == nil && (mergeable || clean != child) {
			out = make([]*Node, index, len(children))
			copy(out, children[:index])
		}
		if mergeable {
			out[len(out)-1] = &Node{Type: "text", Attrs: previous.Attrs, Text: previous.Text + clean.Text, Marks: previous.Marks, Children: previous.Children}
			if ends != nil && !equal {
				ends.record(out[len(out)-1], clean.Marks)
			}
			merged = true
			continue
		}
		merged = false
		if out != nil {
			out = append(out, clean)
		}
	}
	kept := out == nil
	if kept {
		out = children
	}
	// A final run that holds a soft line break goes before that break is written as a space, which
	// would end the block in whitespace.
	for at := len(out) - 1; textblock && at >= 0 && out[at].Type == "hardbreak"; at-- {
		if attrsOf[HardbreakAttrs](out[at].Attrs.Core).IsInline.Value() {
			out, kept = withoutFinalBreaks(out, kept)
			break
		}
	}
	if textblock && holdsLineBreakToWrite(out) {
		out = writtenLineBreaks(out, ends)
		kept = false
	}
	// Every hard break left here is a line break: holdsLineBreakToWrite names any soft break, which
	// writtenLineBreaks writes as a space.
	if textblock {
		out, kept = withoutFinalBreaks(out, kept)
	}
	// Every reading of a textblock, with its line breaks written or not, writes its formulas'
	// sources as the line they are written on needs (formulaBoundaries). It reads the nodes the
	// writer writes, so a final run of hard breaks written as nothing decides no heading's form.
	if node.Type == "paragraph" || node.Type == "heading" {
		if spaced, changed := withFormulaBoundaries(out, textblockBoundaries(node, out, cell)); changed {
			out, kept = spaced, false
		}
	}
	return out, kept
}

// withoutFinalBreaks is nodes, a textblock's inline nodes, without their final run of hard breaks,
// and whether that is the slice the caller's node holds, which nodes is where kept says so.
func withoutFinalBreaks(nodes []*Node, kept bool) ([]*Node, bool) {
	end := len(nodes)
	for end > 0 && nodes[end-1].Type == "hardbreak" {
		end--
	}
	switch {
	case end == len(nodes):
		return nodes, kept
	case end == 0:
		return nil, false
	}
	// Capped, so an append to the written slice never overwrites node's own children.
	return nodes[:end:end], false
}

func holdsLineBreakToWrite(nodes []*Node) bool {
	for _, node := range nodes {
		switch node.Type {
		case "hardbreak":
			if attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Value() {
				return true
			}
		case "text":
			if node.Text == "" || node.Attrs.BlockID.Present() || len(node.Attrs.carried) > 0 || len(node.Children) > 0 ||
				strings.IndexByte(node.Text, '\n') >= 0 && !HasMark(node, "inlineCode") {
				return true
			}
		}
	}
	return false
}

// nulAsReplacement is text with each U+0000 written as U+FFFD, which is what CommonMark reads the
// character as (§2.3 Insecure characters), so no markdown carries one back; PostgreSQL's text and
// jsonb cannot store one either. Every reader of a caller's markdown reads the character that way
// too, as the browser editor's parser does, where it takes the caller's bytes in (parseUnstamped,
// readInline): goldmark keeps a U+0000 in the tree it builds, so a write holding one would
// otherwise be accepted into a tree whose rendering holds U+FFFD instead.
//
// A browser's edit can still put one in a live document, past every check a route makes, so text
// Dispatch takes from a document's tree passes through this: its rendering (asWritten), an anchor's
// quote (FindMark), an ask block's question and options and a heading's text (TextContent), and the
// text a quote is matched against (buildFlattenedText). A document's settlement and every write
// that versions it store that text, so one U+0000 left in it as it is would fail all of them, and
// text copied from what a read serves would match nothing.
func nulAsReplacement(text string) string {
	if strings.IndexByte(text, 0) < 0 {
		return text
	}
	return strings.ReplaceAll(text, "\x00", "\uFFFD")
}

func holdsNul(node *Node) bool {
	if strings.IndexByte(node.Text, 0) >= 0 {
		return true
	}
	a := node.Attrs
	id, held := a.BlockID.Get()
	if held && strings.IndexByte(id, 0) >= 0 || attrsHoldNul(a.Block) || attrsHoldNul(a.carried) {
		return true
	}
	if c, ok := nodeAttrCodecs[node.Type]; ok && a.Core != nil && c.holdsNul(a.Core) {
		return true
	}
	for _, mark := range node.Marks {
		if attrsHoldNul(mark.Attrs.carried) {
			return true
		}
		if c, ok := markAttrCodecs[mark.Type]; ok && mark.Attrs.Core != nil && c.holdsNul(mark.Attrs.Core) {
			return true
		}
	}
	return false
}

func attrsHoldNul(attrs map[string]any) bool {
	for _, value := range attrs {
		if text, ok := value.(string); ok && strings.IndexByte(text, 0) >= 0 {
			return true
		}
	}
	return false
}

// charactersWrittenTree is node with each character under it that markdown cannot carry as the
// tree holds it written as markdown reads it back: each U+0000 as U+FFFD (withNulsWritten), and
// each lone carriage return of code, raw HTML or front matter as a line feed (literalLineFeeds),
// and each code language's lines after its first as the code's first lines (codeBlockLineFeeds).
// It is node itself where it writes none of them. literalBlocks is whether a code block or front
// matter is written so too, as the rendering writes it (asWritten), or kept as the tree holds it,
// as an exchange writes its text and attributes byte for byte (RenderExchange), which refuses
// what it cannot write so (exchangeTreeError, exchangeAttributeFault). Where ends is not nil, the
// copy written in place of a merged text, after every rewrite of its characters, keeps the merged
// text's end (runEnds).
func charactersWrittenTree(node *Node, literalBlocks bool, ends *runEnds) *Node {
	if !literalBlocks && exchangeBodyOf(node.Type) == exchangeTextBody {
		return node
	}
	children, kept := node.Children, true
	for index, child := range children {
		written := charactersWrittenTree(child, literalBlocks, ends)
		if written == child {
			continue
		}
		if ends != nil {
			ends.move(child, written)
		}
		if kept {
			children, kept = slices.Clone(children), false
		}
		children[index] = written
	}
	written := node
	switch {
	case holdsNul(node):
		written = withNulsWritten(node, children)
	case !kept:
		written = &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
	}
	return literalLineFeeds(written)
}

// literalLineFeeds is node with each lone carriage return (loneCRAt) of a literal it holds - a
// code span's text, raw HTML, a code block's text and language, front matter - written as a line
// feed, and node itself where it holds none and no code language holds a line ending. Every reader
// of stored text reads a raw lone carriage return as a line ending (parseMarkdown), and a literal
// reads no character reference, so the writer writes the line feed, behind the prefix of the
// containers around it as it writes every line feed of code. A carriage return a line feed follows
// is half of a CR LF and stays. A code block's language ends at its first line ending, as the
// fence's info string does, whichever ending that is, so the lines after it are the code's first
// lines (codeBlockLineFeeds). Text outside code keeps its carriage return, which the writer escapes
// as a character reference (needsInlineEscape).
func literalLineFeeds(node *Node) *Node {
	switch node.Type {
	case "text":
		if !HasMark(node, "inlineCode") || !HoldsALoneCR(node.Text) {
			return node
		}
		return &Node{Type: node.Type, Attrs: node.Attrs, Text: LoneCRLineFeeds(node.Text), Marks: node.Marks, Children: node.Children}
	case "html":
		value, held := attrsOf[HTMLAttrs](node.Attrs.Core).Value.Get()
		if !held || !HoldsALoneCR(value) {
			return node
		}
		attrs := node.Attrs
		attrs.Core = HTMLAttrs{Value: Some(LoneCRLineFeeds(value))}
		return &Node{Type: node.Type, Attrs: attrs, Text: node.Text, Marks: node.Marks, Children: node.Children}
	case "frontmatter":
		if children, changed := textLineFeeds(node.Children); changed {
			return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
		}
	case "code_block":
		return codeBlockLineFeeds(node)
	}
	return node
}

// codeBlockLineFeeds moves the lines after a language's first line ending into the code text.
// They then take the code's container prefixes and count toward its fence length. They are the
// whole code where the block holds none, and the code's first lines otherwise, ended by a line
// feed.
func codeBlockLineFeeds(node *Node) *Node {
	children, changed := textLineFeeds(node.Children)
	core := attrsOf[CodeBlockAttrs](node.Attrs.Core)
	language, held := core.Language.Get()
	if !held || !strings.ContainsAny(language, "\r\n") {
		if !changed {
			return node
		}
		return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
	}
	first, rest, _ := strings.Cut(LoneCRLineFeeds(language), "\n")
	core.Language = Some(strings.TrimSuffix(first, "\r"))
	attrs := node.Attrs
	attrs.Core = core
	moved := rest
	if !emptyCode(node) {
		moved += "\n"
	}
	switch {
	case len(children) > 0 && children[0].Type == "text":
		if !changed {
			children = slices.Clone(children)
		}
		text := children[0]
		children[0] = &Node{Type: text.Type, Attrs: text.Attrs, Text: moved + text.Text, Marks: text.Marks, Children: text.Children}
	case moved != "":
		children = append([]*Node{{Type: "text", Text: moved}}, children...)
	}
	return &Node{Type: node.Type, Attrs: attrs, Text: node.Text, Marks: node.Marks, Children: children}
}

// textLineFeeds is nodes with each text holding a lone carriage return written with a line feed
// there, and whether any is: nodes itself where none is.
func textLineFeeds(nodes []*Node) ([]*Node, bool) {
	out, changed := nodes, false
	for index, node := range nodes {
		if node.Type != "text" || !HoldsALoneCR(node.Text) {
			continue
		}
		if !changed {
			out, changed = slices.Clone(nodes), true
		}
		out[index] = &Node{Type: node.Type, Attrs: node.Attrs, Text: LoneCRLineFeeds(node.Text), Marks: node.Marks, Children: node.Children}
	}
	return out, changed
}

// HoldsALoneCR reports whether text holds a carriage return no line feed follows (loneCRAt). It
// reads text in place and makes no copy, so a write can refuse an identifier that holds a lone
// carriage return before it trims or stores the identifier.
func HoldsALoneCR(text string) bool {
	for from := 0; ; {
		index := strings.IndexByte(text[from:], '\r')
		if index < 0 {
			return false
		}
		if loneCRAt(text, from+index) {
			return true
		}
		from += index + 1
	}
}

// LoneCRLineFeeds is text with each carriage return that no line feed follows, a lone one,
// written as a line feed (loneCRsAsLineFeeds). Both are one byte, so the result is as long as
// text, and a CR LF stays the two bytes it is. Text that holds no lone carriage return
// (HoldsALoneCR), text whose only carriage returns open CR LFs among it, is answered as it is,
// with no copy. A text a reader is shown as a display tree, whose display formulas keep their
// bytes, is written so with DisplayGrammar.LoneCRLineFeeds instead.
func LoneCRLineFeeds(text string) string {
	if !HoldsALoneCR(text) {
		return text
	}
	written := []byte(text)
	loneCRsAsLineFeeds(written)
	return string(written)
}

// withNulsWritten is a copy of node, which holds a U+0000 (holdsNul), holding children in place of
// its own children and with each U+0000 the rendering would write as it is - in its text, in a
// string attribute a node or mark writes (a link's href, an image's alt, a code block's language),
// or in a block's id - as U+FFFD (nulAsReplacement). node may be asWritten's input, so the copy's
// attributes and marks are its own before any is written. A typed block's attributes are its own
// case only in that they are written quoted (renderTypedAttributes): that value holds its
// characters as they are, since the browser editor's parser ends it at the next quote and decodes
// character references alone, so a U+0000 there is written as U+FFFD like every other, which is
// what that parser's preprocessor reads one as.
func withNulsWritten(node *Node, children []*Node) *Node {
	attrs, _ := node.Attrs.mapStrings(node.Type, false, nulAsReplacement)
	out := &Node{Type: node.Type, Attrs: attrs, Text: nulAsReplacement(node.Text), Marks: slices.Clone(node.Marks), Children: children}
	for i := range out.Marks {
		mark := &out.Marks[i]
		mark.Attrs, _ = mark.Attrs.mapStrings(mark.Type, false, nulAsReplacement)
	}
	return out
}

// writtenLineBreaks is a textblock's inline nodes with each soft break a space and each line feed
// in text outside code followed by more than whitespace a hard break (asWritten), adjacent text
// with the same marks merged, as the parser reads it. Whether only whitespace follows a node is
// read once for the textblock, walking back from its end (onlyWhitespaceAfter), so a textblock of
// many lines costs one walk of its nodes, not a walk of the rest of them at each line. Where ends
// is not nil, the text a merged text's end is written in takes over that end (runEnds).
func writtenLineBreaks(nodes []*Node, ends *runEnds) []*Node {
	out := make([]*Node, 0, len(nodes))
	appendText := func(text string, marks []Mark) {
		if text == "" {
			return
		}
		if last := len(out) - 1; last >= 0 && out[last].Type == "text" && marksEqual(out[last].Marks, marks) {
			if ends != nil {
				delete(*ends, out[last])
			}
			out[last] = &Node{Type: "text", Text: out[last].Text + text, Marks: marks}
			return
		}
		out = append(out, &Node{Type: "text", Text: text, Marks: marks})
	}
	onlyWhitespaceAfter := make([]bool, len(nodes))
	whitespace := true
	for index := len(nodes) - 1; index >= 0; index-- {
		onlyWhitespaceAfter[index] = whitespace
		node := nodes[index]
		whitespace = whitespace && node.Type == "text" && strings.TrimSpace(node.Text) == ""
	}
	for index, node := range nodes {
		// ownEnd is whether the text last appended to out ends with node's own text, which then
		// takes over node's end (runEnds). It is decided once for node, not at each of its lines.
		ownEnd := false
		switch {
		case node.Type == "hardbreak" && attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Value():
			appendText(" ", nil)
		case node.Type == "text" && !HasMark(node, "inlineCode") && strings.Contains(node.Text, "\n"):
			value := node.Text
			lastNonWhitespace := len(strings.TrimRightFunc(value, unicode.IsSpace))
			lineStart := 0
			for {
				lineEnd := strings.IndexByte(value[lineStart:], '\n')
				if lineEnd < 0 {
					appendText(value[lineStart:], node.Marks)
					break
				}
				lineEnd += lineStart
				appendText(value[lineStart:lineEnd], node.Marks)
				if lastNonWhitespace <= lineEnd+1 && onlyWhitespaceAfter[index] {
					appendText("\n", node.Marks)
				} else {
					out = append(out, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}})
				}
				lineStart = lineEnd + 1
			}
			// lineStart is past the last line feed: node's text ends out where a line follows it,
			// or where that line feed was written as text rather than as a hard break.
			ownEnd = lineStart < len(value) || lastNonWhitespace <= lineStart && onlyWhitespaceAfter[index]
		case node.Type == "text":
			appendText(node.Text, node.Marks)
			ownEnd = node.Text != ""
		default:
			out = append(out, node)
		}
		if ends != nil && ownEnd {
			ends.move(node, out[len(out)-1])
		}
	}
	return out
}
