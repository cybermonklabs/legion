package pmdoc

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/yuin/goldmark/ast"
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
// Builds of a writer change that this build does not hold stamped version 11, so the next change
// to what the renderer writes takes 12 or above, never 11 again.
//
// Version 13 writes the five writers that write their text as it stands so that a tree markdown
// spells reads back as written: a link's or an image's title holding a line feed in its shortest
// faithful spelling (writeTitle), a level-1 or level-2 heading setext where a code span or an HTML
// value in it holds a line feed or where that is shorter for a title, and a code block's language
// with each character its info string cannot hold as a reference or behind a backslash
// (spelledLanguage), which a document's read decodes, where versions 10 and 12 moved a language's
// lines after its first line ending into the code. A shape no markdown spells it writes in its
// nearest spelling (Spell). A title or a code span a parse read keeps the spelling its markdown
// wrote, where that is one of its faithful spellings and reads back. It writes an image's `link`
// and `linkTitle` as the link around the image, and the write parse spells a reference-style link
// inline.
//
// Version 12 writes a plan task's size as the plain integer the plan document spells (size="90"),
// since block schema 19 creates size; builds at version 10 of block schema 16 to 18 wrote it in its
// stored form, the minutes and one `m` (size="90m"), which a write of a build that creates size
// refuses (parseTypedAttributeValue).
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
const RendererVersion = 13

type renderer struct {
	b                bytes.Buffer
	inlineCodeFence  string
	inlineCodePadded bool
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
	// openers is each text `<` the inline run being written wrote as it is (angleOpener), and
	// escapedOpeners those of them its writing again escapes (writeInlineRun).
	openers, escapedOpeners []angleOpener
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
	// footnoteLabels is every footnote label the document defines (footnoteLabelSet).
	footnoteLabels footnoteLabelSet
	// bareEmptyCode writes an empty code block in a typed block in a list item as its fences alone,
	// and wroteBlankEmptyCode records one written with a line between them (emptyCodeWrittenBare).
	bareEmptyCode, wroteBlankEmptyCode bool
	// spanBudget is how many more empty cells the tables' spans may add: maxSpanCells, or none in
	// a spanless render (renderSpanlessIn).
	spanBudget   int
	err          error
	blockOffsets []BlockOffset
	// layout, when the render records one (RenderWithLayout), is what it records of the
	// document's top-level blocks as it writes them.
	layout *Layout
	// mode is how the render writes the five writers that write their text as they stand
	// (renderMode).
	mode renderMode
	// inlinePrefix is the prefix the inline run being written writes its later lines behind, which
	// a title judges the line it opens with (writeTitle).
	inlinePrefix string
	// rungs is what the render writes otherwise than its first choice for the nodes Spell stepped
	// down their ladders (spellRungs), named by topBlock, the index of the top-level block being
	// written. Where rungs is set, tops records each top-level block's bytes, which Spell reads
	// back block by block (blockSpeller.check).
	rungs    *spellRungs
	topBlock int
	tops     []topRange
	// memo is the answers one Spell's renders share (spellMemo); nil outside Spell.
	memo *spellMemo
	// budget is the spelling's or render's search the renderer writes for, which counts the bytes
	// it appends (spellBudget); nil for a render outside a speller.
	budget *spellBudget
}

// topRange is where a top-level block's bytes stand in the markdown, the separator after it
// excluded.
type topRange struct{ from, to int }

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

// renderSpanlessIn is Render writing no cell for a table's spans, its search made through q
// (searcher): each cell once, and the header as wide as the widest row as it holds cells
// (tableGrid). The read-back of one document-level block at a time (ReadBackBlock) reads it so. It
// runs once for each block a write changed, where a budget for each render would let a write across
// many tables add maxSpanCells cells for every one of them; a render of the whole document, the one
// a write stores or reads back (NewMisread), spends one budget in all. It writes each node no
// markdown spells as LossyAsBaseBytes does, as the release before wrote it, so a write that leaves
// one is refused where that release refuses it.
func renderSpanlessIn(doc *Node, q *searcher) (string, error) {
	r, err := renderDocumentWithIn(doc, 0, true, false, renderAsGiven, nil, q)
	if err != nil {
		return "", err
	}
	return r.b.String(), nil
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
	r, err := renderDocument(doc, maxSpanCells, validate, false)
	if err != nil {
		return "", nil, err
	}
	return r.b.String(), r.blockOffsets, nil
}

func render(doc *Node, spanCells int) (*renderer, error) {
	return renderDocument(doc, spanCells, true, false)
}

// renderIn is render making its search through q (searcher).
func renderIn(doc *Node, spanCells int, q *searcher) (*renderer, error) {
	return renderDocumentIn(doc, spanCells, true, false, q)
}

// renderMode is how a render writes the five writers that write their text as they stand.
type renderMode int

const (
	// renderSpelled writes a tree in this build's spelling (writeTitle, spelledLanguage, heading),
	// with each rung Spell gave its nodes (spellRungs).
	renderSpelled renderMode = iota
	// renderAsGiven writes a tree no spelling replaced anything in: each node of the five writers
	// that no markdown spells as the release before wrote it, a level-one or level-two heading whose
	// code span's line feed no markdown spells ATX among them, and every other node in this build's
	// spelling (LossyAsBaseBytes).
	renderAsGiven
	// renderBase writes each of the five writers as the release before wrote it, never spelled
	// (BaseBytes): a title's line feeds raw, a language's lines after its first in the code
	// (languagesAsTheBaseWrites), and a heading setext only where it holds a hard break.
	renderBase
)

// renderDocument is render, validating doc first only when validate says so and recording the
// renderer's layout as well when recordLayout says so: ValidDocument's rendering passes false for
// the tree it validated once already. It writes doc as Spell stores it: a tree holding a candidate
// (HoldsCandidate) down each node's ladder until each block reads back (documentSpeller), and any
// other tree in one render. A nil or non-doc tree is refused either way, every refusal of the
// renderer's own runs either way, and a panic is an ErrPanic either way.
func renderDocument(doc *Node, spanCells int, validate, recordLayout bool) (r *renderer, err error) {
	return renderDocumentIn(doc, spanCells, validate, recordLayout, nil)
}

// renderDocumentIn is renderDocument making its search through q (searcher): the renderer it
// answers is the one q's memo keeps where q is a write's, which the caller only reads.
func renderDocumentIn(doc *Node, spanCells int, validate, recordLayout bool, q *searcher) (r *renderer, err error) {
	defer recoverPanic(&r, &err, "rendering a document")
	if err := checkedDoc(doc, validate); err != nil {
		return nil, err
	}
	if !HoldsCandidate(doc) {
		return writeDocument(doc, spanCells, recordLayout, renderSpelled, nil)
	}
	if q != nil {
		searched, err := q.settled(doc, spanCells)
		if err != nil {
			return nil, err
		}
		return searched.speller.r, nil
	}
	s := newDocumentSpeller(doc, spanCells, recordLayout)
	if err := s.settle(); err != nil {
		return nil, err
	}
	return s.r, nil
}

// renderDocumentWith is renderDocument writing doc once, the five writers as mode says: a render of
// a tree as given (renderAsGiven) at the rungs Spell writes its faithful nodes at (asGivenRungs).
// The spelling u, where a spelling's judgement renders doc, counts what the render writes and reads.
func renderDocumentWith(doc *Node, spanCells int, validate, recordLayout bool, mode renderMode, u *spellBudget) (r *renderer, err error) {
	return renderDocumentWithIn(doc, spanCells, validate, recordLayout, mode, u, nil)
}

// renderDocumentWithIn is renderDocumentWith making the search for a tree's rungs as given through
// q (searcher).
func renderDocumentWithIn(doc *Node, spanCells int, validate, recordLayout bool, mode renderMode, u *spellBudget, q *searcher) (r *renderer, err error) {
	defer recoverPanic(&r, &err, "rendering a document")
	if err := checkedDoc(doc, validate); err != nil {
		return nil, err
	}
	var rungs *spellRungs
	if mode == renderAsGiven {
		if rungs, err = asGivenRungsIn(doc, spanCells, q); err != nil {
			return nil, err
		}
	}
	return writeDocumentDeciding(doc, spanCells, recordLayout, mode, rungs, true, u)
}

// checkedDoc refuses a nil or non-doc tree, and an invalid one where validate says so.
func checkedDoc(doc *Node, validate bool) error {
	if doc == nil {
		return fmt.Errorf("%w: Render wants a doc, got nil", ErrSchema)
	}
	if doc.Type != "doc" {
		return fmt.Errorf("%w: Render wants a doc, got %q", ErrSchema, doc.Type)
	}
	if validate {
		return doc.Validate()
	}
	return nil
}

// writeDocument is one render of doc, whose rungs and writers mode says.
func writeDocument(doc *Node, spanCells int, recordLayout bool, mode renderMode, rungs *spellRungs) (*renderer, error) {
	return writeDocumentDeciding(doc, spanCells, recordLayout, mode, rungs, true, nil)
}

// writeDocumentDeciding is writeDocument deciding whether its empty code blocks are written bare
// (emptyCodeWrittenBare) only where decide says: a caller that reads only blocks holding no such
// block reads the same bytes for them either way. The spelling u, where a spelling makes the render,
// counts what it writes and reads.
func writeDocumentDeciding(doc *Node, spanCells int, recordLayout bool, mode renderMode, rungs *spellRungs, decide bool, u *spellBudget) (*renderer, error) {
	// Anchor marks render nothing, but one that starts or ends inside a word splits its text into
	// runs, and an escape is decided within one run: rendering the document without them merges
	// the runs, so a mark never changes the markdown (`snake_case`, never `snake\_case`). The line
	// breaks the browser editor holds that markdown has no form for are written as it draws them.
	written := asWritten(doc)
	if mode == renderBase {
		written = languagesAsTheBaseWrites(written)
	}
	breakLineHTML := htmlOnBreakLines(doc, written)
	doc = written
	if holdsOnlyAnEmptyParagraph(doc) {
		r := &renderer{spanBudget: spanCells, rungs: rungs}
		if rungs != nil {
			r.tops = []topRange{{}}
		}
		if recordLayout {
			r.layout = onlyAnEmptyParagraphLayout()
		}
		return r, nil
	}
	labels := definedFootnoteLabels(doc)
	r := renderBlocks(doc, labels, breakLineHTML, false, spanCells, recordLayout, mode, rungs, u)
	blankEmptyCode := r.wroteBlankEmptyCode
	// An empty code block in a typed block in a spread list item is written with a line between its
	// fences, except in a document holding a shape this parser reads only as the browser editor
	// does, where that line is refused (emptyCodeWrittenBare): there the document is written again
	// with the fences alone.
	if decide && r.err == nil && r.wroteBlankEmptyCode && holdsBrowserOnlyShape(r.b.Bytes(), u) {
		r = renderBlocks(doc, labels, breakLineHTML, true, spanCells, recordLayout, mode, rungs, u)
	}
	if r.err != nil {
		return nil, r.err
	}
	if recordLayout {
		r.layout.finish(doc, spanCells, r, blankEmptyCode)
	}
	return r, nil
}

func renderBlocks(doc *Node, labels footnoteLabelSet, breakLineHTML map[*Node]bool, bareEmptyCode bool, spanCells int, recordLayout bool, mode renderMode, rungs *spellRungs, u *spellBudget) *renderer {
	r := &renderer{footnoteLabels: labels, breakLineHTML: breakLineHTML, bareEmptyCode: bareEmptyCode, spanBudget: spanCells, mode: mode, rungs: rungs, budget: u}
	if recordLayout {
		r.layout = newLayout(len(doc.Children))
	}
	r.blocks(doc.Children, "")
	if r.err != nil {
		return r
	}
	r.openingRule(doc)
	return r
}

// openingRule writes a rule opening doc, which r rendered, `---`, as it always was, except where
// that is misread; there it is `***`, the same length. A `---` there opens front matter: a later
// line that is `---` - a second rule, a code line - closes it and everything up to there reads as
// front matter, and with no such line the browser editor's parser, having tried the front matter
// to the document's end, reads no list, quote, footnote definition or typed block in the rest.
func (r *renderer) openingRule(doc *Node) {
	if doc.Children[0].Type == "hr" {
		if front, _, _ := parseFrontmatterBlock(r.b.Bytes()); front != nil || holdsAContainerTheBrowserDrops(doc) {
			copy(r.b.Bytes(), "***")
		}
	}
}

// holdsBrowserOnlyShape reports whether markdown holds a shape only the browser editor's parser
// reads (browserOnlyShape), the empty-code decision's reading, which the spelling u counts.
func holdsBrowserOnlyShape(markdown []byte, u *spellBudget) bool {
	_, rest, unclosed := parseFrontmatterBlock(markdown)
	root, err := blockReader.parse(markdown[rest:], unclosed, u.reading(readBackBudget()), fromStart)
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
		r.topBlock = i
		from := r.b.Len()
		r.block(n, prefix)
		if r.rungs != nil {
			r.tops = append(r.tops, topRange{from, r.b.Len()})
		}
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
		r.paragraphInline(n.Children, prefix)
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
	case "code_block":
		language := attrsOf[CodeBlockAttrs](n.Attrs.Core).Language.Value()
		fence := codeBlockFence(n)
		if r.mode != renderBase {
			language = spelledLanguage(language, fence[0])
		}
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
		r.footnoteLineAt, r.footnoteLabel = r.b.Len(), escapeFootnoteLabel(label)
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

// heading writes heading n. An ATX heading is one line, so a heading holding a line break is
// written setext, its lines as a paragraph's and an underline after them, as the browser editor
// writes it. Only levels one and two have that form; past them the break is written as a space, as
// the browser editor also writes it. A code span holding a line feed in a level-one or level-two
// heading forces the setext form too; a render of the tree as given (renderAsGiven) writes it so
// only where Spell wrote that code span faithful (spellRungs.writesSetext), and ATX, as the
// release before does, where it is lossy. An HTML value holding a line feed, which the ATX form's
// one line cannot hold, forces the setext form too, except in a render of the tree as given. A
// title holding a line break takes the setext form where that is shorter than the ATX form, whose
// one line writes every such break as a reference (writeTitle), and a code span that took its
// heading's other form takes it as well (spellRungs.otherHeadingForm).
func (r *renderer) heading(n *Node, prefix string) {
	level := HeadingLevel(n)
	if holdsHardBreak(n.Children) {
		if level <= 2 {
			r.setextHeading(n.Children, prefix, level)
			return
		}
		r.writeSyntax(strings.Repeat("#", level) + " ")
		r.headingInline(hardBreaksAsSpaces(n.Children), prefix)
		return
	}
	if r.mode != renderBase && level <= 2 {
		switch {
		case holdsCodeLineFeed(n.Children):
			if r.mode != renderAsGiven || r.rungs.writesSetext(r.topBlock, n) {
				r.setextHeading(n.Children, prefix, level)
				return
			}
		case r.mode != renderAsGiven && holdsHTMLLineFeed(n.Children):
			r.setextHeading(n.Children, prefix, level)
			return
		case holdsTitleLineBreak(n.Children) && (len(n.Children) == 0 || n.Children[0].Type != "html"):
			r.shorterHeading(n, prefix, level)
			return
		case r.rungs.otherHeadingForm(r.topBlock, n):
			r.setextHeading(n.Children, prefix, level)
			return
		}
	}
	r.writeSyntax(strings.Repeat("#", level) + " ")
	r.headingInline(n.Children, prefix)
}

func (r *renderer) setextHeading(nodes []*Node, prefix string, level int) {
	underline := "---"
	if level == 1 {
		underline = "==="
	}
	r.setextInline(nodes, prefix)
	r.writeSyntax("\n" + prefix + underline)
}

// shorterHeading writes a level-one or level-two heading holding a title with a line break in the
// shorter of its two forms, ATX on a tie.
func (r *renderer) shorterHeading(n *Node, prefix string, level int) {
	start := r.b.Len()
	r.setextHeading(n.Children, prefix, level)
	if r.err != nil {
		return
	}
	setext := string(r.b.Bytes()[start:])
	r.b.Truncate(start)
	r.writeSyntax(strings.Repeat("#", level) + " ")
	r.headingInline(n.Children, prefix)
	if r.err == nil && len(setext) < r.b.Len()-start {
		r.b.Truncate(start)
		r.writeSyntax(setext)
	}
}

// holdsCodeLineFeed reports whether a textblock's nodes hold a code span holding a line feed.
func holdsCodeLineFeed(nodes []*Node) bool {
	for _, node := range nodes {
		if isCodeText(node) && strings.IndexByte(node.Text, '\n') >= 0 {
			return true
		}
	}
	return false
}

// holdsHTMLLineFeed reports whether a textblock's nodes hold an HTML value holding a line feed.
func holdsHTMLLineFeed(nodes []*Node) bool {
	for _, node := range nodes {
		if node.Type == "html" && strings.IndexByte(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value(), '\n') >= 0 {
			return true
		}
	}
	return false
}

// holdsTitleLineBreak reports whether a textblock's nodes hold a link's or an image's title holding
// a line feed.
func holdsTitleLineBreak(nodes []*Node) bool {
	for _, node := range nodes {
		if node.Type == "image" && imageTitleLineFeed(node) {
			return true
		}
		if _, titled := titledLink(node); node.Type == "text" && titled {
			return true
		}
	}
	return false
}

func (r *renderer) list(n *Node, prefix string) {
	other := r.otherListMarker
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
		// An empty first paragraph is written as nothing, with the next block on the marker's line:
		// a blank line after an empty marker line would end the item, and both parsers read an item
		// that opens with another block as holding an empty paragraph first (`- # h`). A rule there
		// is written with the other character from the marker's, since `- ---` and `* ***` are
		// thematic breaks at the list's level: `***`, and `---` after `* `.
		children := item.Children
		skipped := opensWithUnwrittenParagraph(item)
		if skipped {
			children = children[1:]
		}
		r.enterItem(item, indent, readsLoose)
		r.itemBlocks(children, listSpread(item).Value(), prefix, indent, skipped && marker != "* ")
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
		if index > 0 {
			blanks := 0
			previous := blocks[index-1]
			// A block of HTML on the line after a paragraph, or a block after one that ends on its
			// own last line, needs no blank line, which would spread a tight item.
			joins := afterParagraph && (r.interruptsParagraph(child) || r.closedHTMLBlock(previous))
			if spread || afterParagraph && child.Type == "paragraph" && !joins || previous.Type == "table" && continuesTable(child) ||
				!opensAfterBlock(previous, child) && blockEndsInParagraph(previous) && !joins || mergesIntoQuote(previous, child) {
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
		}
		r.asteriskRule = child.Type == "hr" && (afterParagraph && !spread || firstRule && index == 0)
		r.otherListMarker = otherMarkers[index]
		r.block(child, indent)
	}
}

// interruptsParagraph reports whether paragraph is a block of HTML that opens on the line after a
// paragraph: one whose first line opens a block of kind 1 to 6, the kinds that interrupt a
// paragraph in both parsers, as the browser editor's writer writes it there.
func (r *renderer) interruptsParagraph(paragraph *Node) bool {
	value, ok := r.blockOfHTML(paragraph)
	if !ok {
		return false
	}
	first, _, _ := strings.Cut(value, "\n")
	kind := htmlFlowKind(first, 0)
	return kind != 0 && kind != ast.HTMLBlockType7
}

// closedHTMLBlock reports whether paragraph is a block of HTML of kind 1 to 5 whose last line holds
// its end marker, so the line after it opens a block of its own in both parsers, as the browser
// editor's writer writes it there. A block of kind 6 or 7 runs on to a blank line.
func (r *renderer) closedHTMLBlock(paragraph *Node) bool {
	value, ok := r.blockOfHTML(paragraph)
	if !ok {
		return false
	}
	first, _, _ := strings.Cut(value, "\n")
	last := value[strings.LastIndexByte(value, '\n')+1:]
	switch htmlFlowKind(first, 0) {
	case ast.HTMLBlockType1:
		last = strings.ToLower(last)
		return strings.Contains(last, "</script>") || strings.Contains(last, "</pre>") || strings.Contains(last, "</style>") || strings.Contains(last, "</textarea>")
	case ast.HTMLBlockType2:
		return strings.Contains(last, "-->")
	case ast.HTMLBlockType3:
		return strings.Contains(last, "?>")
	case ast.HTMLBlockType4:
		return strings.Contains(last, ">")
	case ast.HTMLBlockType5:
		return strings.Contains(last, "]]>")
	}
	return false
}

// blockOfHTML is the value of paragraph's one html node, where paragraph holds that node alone and
// a document's read takes it as a block of HTML. A render in the release before's bytes (renderBase)
// writes every paragraph apart, a blank line between two of them in a tight item too.
func (r *renderer) blockOfHTML(paragraph *Node) (string, bool) {
	if r.mode == renderBase || paragraph.Type != "paragraph" || len(paragraph.Children) != 1 || paragraph.Children[0].Type != "html" {
		return "", false
	}
	return attrsOf[HTMLAttrs](paragraph.Children[0].Attrs.Core).Value.Value(), true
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
	if frame := r.scope(); frame.footnote != nil && frame.quotes == frame.footnote.quotes && blankLineAhead(rest) {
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

// escapeLinkDestination writes a link's href as its destination (escapeDestination), an ampersand
// that would open a character reference written as `&amp;`, so a stored destination such as
// `x?a=1&amp;amp;b=2` keeps its bytes.
func escapeLinkDestination(href string, escapePipes bool) string {
	return escapeDestination(href, escapePipes, "&amp;")
}

func escapeImageSource(src string, escapePipes bool) string {
	return escapeDestination(src, escapePipes, `\&`)
}

// escapeDestination writes href as a destination that both readers, which decode a destination's
// escapes and character references, read back as href: a backslash before ASCII punctuation,
// before a character written as a reference or ending href, which would escape what follows it
// (a reference by its `&`), is escaped, an ampersand where it would open a character reference
// (characterReferenceAt) is written as ampersand, an ASCII control character (asciiControl), which
// ends a destination or is none to the engine's parser, is written as its numeric reference, and
// a pipe in a table cell is escaped. An href holding a space or a parenthesis is written between
// angle brackets, a `<` or `>` in it escaped; any other is written bare, a `<` opening it escaped.
func escapeDestination(href string, escapePipes bool, ampersand string) string {
	angle := strings.ContainsAny(href, " ()")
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
		case asciiControl(rune(char)):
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

// writeTitle writes a link's or an image's title, and a linked image's link title, delimited, so
// that both readers, which decode a title's escapes and character references, read it back: a
// backslash and the delimiter are escaped, an ampersand only where it would open a character
// reference (characterReferenceAt), in a table a pipe as well, and a carriage return, which a
// reader that normalizes line endings (LineFeeds) reads as a line feed and every reader of stored
// text reads as a line ending where it is lone (loneCRAt), is written as its reference `&#13;`
// (titleText). A title holding no line feed, and one whose raw line feeds each open a line that
// reads on as the title's text, keeps the bytes the release before wrote, in double quotes
// (quotedTitle). Any other is written in its shortest faithful spelling (spelledTitle) in the
// delimiter, `"`, `'` or `(…)`, that makes it shortest, `"` on a tie. A title that took its
// references rung (spellRungs.titleReferences) writes every line feed as `&#10;`, in that shortest
// delimiter. A base render (BaseBytes) writes the release before's bytes for every title.
func (r *renderer) writeTitle(title string, context inlineContext) {
	if title == "" {
		return
	}
	escapePipes := context.tableCell
	references := r.rungs.titleReferences(r.topBlock, title)
	if !references && (r.mode == renderBase || strings.IndexByte(title, '\n') < 0) {
		r.writeSyntax(quotedTitle(title, '"', escapePipes))
		return
	}
	oneLine := references || context.tableCell || context.heading
	var lineSoFar string
	if !oneLine {
		lineSoFar = r.titleLine()
	}
	key := titleKey{title: title, lineSoFar: lineSoFar, escapePipes: escapePipes, oneLine: oneLine, inContainer: len(r.scopes) > 0}
	written, held := r.memo.spelledTitle(key)
	switch {
	case held:
	case oneLine:
		written = oneLineTitle(title, escapePipes)
	case r.titleLinesReadOn(lineSoFar, title, escapePipes):
		written = quotedTitle(title, '"', escapePipes)
	default:
		for _, delimiter := range []byte{'"', '\'', '('} {
			if spelled := r.spelledTitle(lineSoFar, title, delimiter, escapePipes); written == "" || len(spelled) < len(written) {
				written = spelled
			}
		}
	}
	if !held {
		r.memo.keepTitle(key, written)
	}
	r.writeSyntax(written)
}

// quotedTitle is title as the release before writes it, a line feed as it stands, between
// delimiter and its closer (titleText).
func quotedTitle(title string, delimiter byte, escapePipes bool) string {
	return " " + string(delimiter) + titleText(title, 0, len(title), delimiter, escapePipes) + string(titleCloser(delimiter))
}

func titleCloser(delimiter byte) byte {
	if delimiter == '(' {
		return ')'
	}
	return delimiter
}

// titleText is title[from:to] written inside a title delimited by delimiter: a backslash, the
// delimiter (and for `(…)` either parenthesis), a pipe in a table and an ampersand opening a
// character reference escaped, a carriage return as its reference, and every other character as
// it stands.
func titleText(title string, from, to int, delimiter byte, escapePipes bool) string {
	var written strings.Builder
	written.Grow(to - from)
	for index := from; index < to; index++ {
		char := title[index]
		switch {
		case char == '\\' || char == delimiter || delimiter == '(' && char == ')' || char == '|' && escapePipes:
			written.WriteByte('\\')
		case char == '&':
			if _, _, ok := characterReferenceAt(title, index); ok {
				written.WriteByte('\\')
			}
		case char == '\r':
			written.WriteString(numericEntity('\r'))
			continue
		}
		written.WriteByte(char)
	}
	return written.String()
}

// titleLines is a title's text between its line feeds, each written inside delimiter (titleText).
func titleLines(title string, delimiter byte, escapePipes bool) []string {
	var lines []string
	for from := 0; ; {
		end := strings.IndexByte(title[from:], '\n')
		if end < 0 {
			return append(lines, titleText(title, from, len(title), delimiter, escapePipes))
		}
		lines = append(lines, titleText(title, from, from+end, delimiter, escapePipes))
		from += end + 1
	}
}

// titleLinesReadOn reports whether each raw line feed of title, written in double quotes as the
// release before writes it after lineSoFar (titleLine), opens a line that reads on as the title's
// text after the line before it as written, the title's raw line before it (titleLineReadsOn).
func (r *renderer) titleLinesReadOn(lineSoFar, title string, escapePipes bool) bool {
	lines := titleLines(title, '"', escapePipes)
	before := titleHead(lineSoFar, lines[0], '"')
	for index := 1; index < len(lines); index++ {
		line := lines[index]
		if index == len(lines)-1 {
			line += `")`
		}
		if !r.titleLineReadsOn(before, line) {
			return false
		}
		before = appendToLine("", lines[index])
	}
	return true
}

// titleLine is the line of markdown a title is written on, as written up to the title: the
// textblock's current line, past the prefix its later lines are written behind where it opens with
// that prefix.
func (r *renderer) titleLine() string {
	written := r.b.Bytes()
	start := markdownLineStart(written, len(written))
	line := r.heldEscaped(start, min(len(written), start+len(r.inlinePrefix)+lineBeforeBytes))
	return strings.TrimPrefix(string(line), r.inlinePrefix)
}

// titleHead is the line of markdown a title's first line is written on, as written: line
// (titleLine), then the title's delimiter and first line, cut to lineBeforeBytes as appendToLine
// cuts it.
func titleHead(line, first string, delimiter byte) string {
	if len(line) >= lineBeforeBytes {
		return line[:lineBeforeBytes]
	}
	var head strings.Builder
	head.Grow(min(len(line)+2+len(first), lineBeforeBytes+1))
	head.WriteString(line)
	head.WriteByte(' ')
	head.WriteByte(delimiter)
	head.WriteString(first[:min(len(first), max(lineBeforeBytes-head.Len(), 0))])
	return head.String()[:min(head.Len(), lineBeforeBytes)]
}

// heldEscaped is the markdown written from from to to with the current line's first text
// character, held until the line ends (heldLineStart), escaped: it is escaped then where it would
// open a block, so a line judged after it reads it as the paragraph's line either way. BaseBytes
// reads it as the release before did, as written.
func (r *renderer) heldEscaped(from, to int) []byte {
	written := r.b.Bytes()[from:to]
	if held := r.heldLineStart; r.mode != renderBase && held != nil && held.at >= from && held.at < to {
		return slices.Concat(written[:held.at-from], []byte{'\\'}, written[held.at-from:])
	}
	return written
}

// titleLineReadsOn reports whether line, a title's text written raw after a line feed, reads on as
// the title's after before, the line as written ahead of it: it opens with no whitespace, which a
// paragraph's line drops, and opens nothing other than the paragraph's next line
// (paragraphLineOpens).
func (r *renderer) titleLineReadsOn(before, line string) bool {
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return false
	}
	return !paragraphLineOpens(func() string { return before }, line, len(r.scopes) > 0, r.budget)
}

// oneLineTitle is title on one line, each line feed its reference, `&#10;`, in the delimiter that
// makes it shortest, `"` on a tie: how a heading's or a table cell's title is written, and every
// title at its references rung.
func oneLineTitle(title string, escapePipes bool) string {
	var written string
	for _, delimiter := range []byte{'"', '\'', '('} {
		lines := titleLines(title, delimiter, escapePipes)
		spelled := " " + string(delimiter) + strings.Join(lines, numericEntity('\n')) + string(titleCloser(delimiter))
		if written == "" || len(spelled) < len(written) {
			written = spelled
		}
	}
	return written
}

// spelledTitle is title's shortest faithful spelling in delimiter, written after lineSoFar
// (titleLine), outside a heading and a table cell. Each line feed in turn takes its cheapest
// spelling that reads back after the line before it as written: raw, a byte, where the line it
// opens reads on as the title's (titleLineReadsOn); raw with one backslash before that line's first
// punctuation, two bytes, where that reads on (titleBackslashed); and `&#10;`, five bytes,
// otherwise, which joins the line to the one before. A raw line feed opening an
// empty line makes the next one a reference, since a raw one would write a blank line, which ends
// the paragraph; a reference in its place costs no less with the line feed after it and leaves the
// one after those no freer, so the cheapest spelling at each line feed writes the fewest bytes, and
// the first line feeds are raw where two spellings cost the same: `a\n\nb` is `a\n&#10;b`.
func (r *renderer) spelledTitle(lineSoFar, title string, delimiter byte, escapePipes bool) string {
	lines := titleLines(title, delimiter, escapePipes)
	closer := string(titleCloser(delimiter))
	var written strings.Builder
	written.WriteString(" " + string(delimiter) + lines[0])
	// before is the line of markdown the next line feed ends, as written: empty only where a raw
	// line feed opened an empty line.
	before := titleHead(lineSoFar, lines[0], delimiter)
	for index := 1; index < len(lines); index++ {
		next, tail := lines[index], ""
		if index == len(lines)-1 {
			tail = closer + ")"
		}
		if before != "" {
			// An empty line opens with the closer or with the next line feed, a reference.
			if next == "" || r.titleLineReadsOn(before, next+tail) {
				written.WriteString("\n" + next)
				before = appendToLine("", next)
				continue
			}
			if line, ok := titleBackslashed(next); ok && r.titleLineReadsOn(before, line+tail) {
				written.WriteString("\n" + line)
				before = appendToLine("", line)
				continue
			}
		}
		written.WriteString(numericEntity('\n') + next)
		before = appendToLine(before, numericEntity('\n'), next)
	}
	written.WriteString(closer)
	return written.String()
}

// titleBackslashed is a title's line with one backslash before the punctuation that makes it open
// a block: an ordered list marker's `.` or `)`, or its first character.
func titleBackslashed(line string) (string, bool) {
	digits := 0
	for digits < len(line) && digits < 9 && line[digits] >= '0' && line[digits] <= '9' {
		digits++
	}
	if digits > 0 && digits < len(line) && (line[digits] == '.' || line[digits] == ')') {
		return line[:digits] + `\` + line[digits:], true
	}
	if isASCIIPunctuation(line[0]) && line[0] != '\\' {
		return `\` + line, true
	}
	return "", false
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
// A label that reads back as written stays as it is.
func escapeFootnoteLabel(label string) string {
	var written strings.Builder
	written.Grow(len(label))
	for index, char := range label {
		switch {
		case char == '[' || char == ']' || char == '|':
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

func hardBreaksAsSpaces(nodes []*Node) []*Node {
	out := make([]*Node, len(nodes))
	for index, n := range nodes {
		if n.Type == "hardbreak" {
			n = &Node{Type: "text", Text: " "}
		}
		out[index] = n
	}
	return out
}

// asWritten is doc as its markdown writes it: without the marks the rendering does not write
// (renderedMarkTypes) and with adjacent text runs under equal marks merged (writtenTree, which is
// what StripAnchorMarks copies), merging marks that differ only in an unwritten marker,
// with each line break its textblocks hold in the one form markdown carries, with each U+0000 as
// U+FFFD, and with each lone carriage return of code, raw HTML or front matter as a line feed
// (charactersWrittenTree). Those characters are written last, once
// every merge is decided, so each decision is taken on the values as they are: two runs whose
// links differ only in a U+0000 and a U+FFFD stay two runs. The browser editor holds two more line
// breaks. A soft line break it keeps from a paste (a hard break with isInline) it draws as a
// space, and one is written: both parsers read a soft break as one too. A line feed in text
// outside code it draws as a line break (white-space: break-spaces), and a hard break is written,
// which both parsers read back as the editor draws it, except where nothing but whitespace follows
// it in its textblock: a hard break there reads back as a backslash, and a line feed as nothing,
// as trailing whitespace does.
//
// It never writes doc, and shares doc's nodes, their attributes and their marks wherever they are
// written as they are: only a node written otherwise, and the nodes above it, is a copy, so a
// document with no anchor mark, no line break to rewrite, no U+0000 and no lone carriage return in
// a literal is doc itself. What it returns is only read.
func asWritten(doc *Node) *Node {
	return charactersWrittenTree(writtenTree(doc, true, true), true)
}

// writtenTree is node as asWritten writes it before charactersWrittenTree rewrites characters
// after every merge is decided (childrenAsWritten); node itself where nothing under it is
// written otherwise. lineBreaks is whether a paragraph or heading at or under node has its line
// breaks written (writtenLineBreaks): not under a textblock or a code block, and under none of
// them for StripAnchorMarks, which copies what it gives with lineBreaks false.
// alike also merges runs whose marks differ only in unwritten attributes.
// StripAnchorMarks leaves those distinct because its result is a tree a write keeps.
func writtenTree(node *Node, lineBreaks, alike bool) *Node {
	marks, marksKept := renderedMarks(node.Marks)
	children, childrenKept := childrenAsWritten(node, lineBreaks, alike)
	if marksKept && childrenKept {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: marks, Children: children, source: node.source}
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
// then have their line breaks written where they hold one to rewrite (holdsLineBreakToWrite).
// Nothing here writes a U+0000. charactersWrittenTree does that after every merge, so two runs
// whose links differ only in a U+0000 and a U+FFFD stay two runs.
func childrenAsWritten(node *Node, lineBreaks, alike bool) ([]*Node, bool) {
	textblock := lineBreaks && (node.Type == "paragraph" || node.Type == "heading")
	childLineBreaks := lineBreaks && !textblock && node.Type != "code_block"
	children := node.Children
	// out is nil while the children written so far are node's own; run is the texts of the merge
	// of runs at out's end, joined once the merge ends (join), so a merge copies its text once.
	var out []*Node
	var run []string
	join := func() {
		if len(run) == 0 {
			return
		}
		last := out[len(out)-1]
		last.Text = strings.Join(run, "")
		run = run[:0]
	}
	for index, child := range children {
		clean := writtenTree(child, childLineBreaks, alike)
		var previous *Node
		if out != nil {
			previous = out[len(out)-1]
		} else if index > 0 {
			previous = children[index-1]
		}
		mergeable := previous != nil && previous.Type == "text" && clean.Type == "text" &&
			(marksEqual(previous.Marks, clean.Marks) || alike && sameWrittenMarks(previous.Marks, clean.Marks))
		if mergeable && len(run) > 0 {
			run = append(run, clean.Text)
			continue
		}
		if out == nil && (mergeable || clean != child) {
			out = make([]*Node, index, len(children))
			copy(out, children[:index])
		}
		if mergeable {
			out[len(out)-1] = &Node{Type: "text", Attrs: previous.Attrs, Marks: previous.Marks, Children: previous.Children, source: previous.source}
			run = append(run, previous.Text, clean.Text)
			continue
		}
		join()
		if out != nil {
			out = append(out, clean)
		}
	}
	join()
	kept := out == nil
	if kept {
		out = children
	}
	if textblock && holdsLineBreakToWrite(out) {
		out = writtenLineBreaks(out)
		kept = false
	}
	return out, kept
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
// each lone carriage return of code, raw HTML or front matter as a line feed (literalLineFeeds).
// It is node itself where it writes none of them. literalBlocks is whether a code block or front
// matter is written so too, as the rendering writes it (asWritten), or kept as the tree holds it,
// as an exchange writes its text and attributes byte for byte (RenderExchange), which refuses
// what it cannot write so (exchangeTreeError, exchangeAttributeFault).
func charactersWrittenTree(node *Node, literalBlocks bool) *Node {
	if !literalBlocks && exchangeBodyOf(node.Type) == exchangeTextBody {
		return node
	}
	children, kept := node.Children, true
	for index, child := range children {
		written := charactersWrittenTree(child, literalBlocks)
		if written == child {
			continue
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
		written = &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children, source: node.source}
	}
	return literalLineFeeds(written)
}

// literalLineFeeds is node with each lone carriage return (loneCRAt) of a literal it holds - a
// code span's text, raw HTML, a code block's text, front matter - written as a line feed, and node
// itself where it holds none. Every reader of stored text reads a raw lone carriage return as a
// line ending (parseMarkdown), and a literal reads no character reference, so the writer writes the
// line feed, behind the prefix of the containers around it as it writes every line feed of code. A
// carriage return a line feed follows is half of a CR LF and stays. A code block's language reads
// its references (decodeLanguages), so its line endings are written as references
// (spelledLanguage). Text outside code keeps its carriage return, which the writer escapes as a
// character reference (needsInlineEscape).
func literalLineFeeds(node *Node) *Node {
	switch node.Type {
	case "text":
		if !HasMark(node, "inlineCode") || !HoldsALoneCR(node.Text) {
			return node
		}
		return &Node{Type: node.Type, Attrs: node.Attrs, Text: LoneCRLineFeeds(node.Text), Marks: node.Marks, Children: node.Children, source: node.source}
	case "html":
		value, held := attrsOf[HTMLAttrs](node.Attrs.Core).Value.Get()
		if !held || !HoldsALoneCR(value) {
			return node
		}
		attrs := node.Attrs
		attrs.Core = HTMLAttrs{Value: Some(LoneCRLineFeeds(value))}
		return &Node{Type: node.Type, Attrs: attrs, Text: node.Text, Marks: node.Marks, Children: node.Children, source: node.source}
	case "frontmatter":
		if children, changed := textLineFeeds(node.Children); changed {
			return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children, source: node.source}
		}
	case "code_block":
		return codeBlockLineFeeds(node)
	}
	return node
}

// codeBlockLineFeeds is code block node with each lone carriage return of its text a line feed.
func codeBlockLineFeeds(node *Node) *Node {
	children, changed := textLineFeeds(node.Children)
	if !changed {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children, source: node.source}
}

// languagesAsTheBaseWrites is node, a tree as written (asWritten), with each code block's language
// as the release before writes it (BaseBytes, languageLinesAsCode); node itself where no language
// holds a line ending.
func languagesAsTheBaseWrites(node *Node) *Node {
	if node.Type == "code_block" {
		return languageLinesAsCode(node)
	}
	var children []*Node
	for index, child := range node.Children {
		written := languagesAsTheBaseWrites(child)
		if written == child {
			continue
		}
		if children == nil {
			children = slices.Clone(node.Children)
		}
		children[index] = written
	}
	if children == nil {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children, source: node.source}
}

// languageLinesAsCode is code block node with the lines after its language's first line ending
// moved into the code text, as the release before writes such a language, whose info string ends
// there. They then take the code's container prefixes and count toward its fence length. They are
// the whole code where the block holds none, and the code's first lines otherwise, ended by a line
// feed.
func languageLinesAsCode(node *Node) *Node {
	core := attrsOf[CodeBlockAttrs](node.Attrs.Core)
	language, held := core.Language.Get()
	if !held || !strings.ContainsAny(language, "\r\n") {
		return node
	}
	first, rest := languageLines(language)
	core.Language = Some(first)
	attrs := node.Attrs
	attrs.Core = core
	moved := rest
	if !emptyCode(node) {
		moved += "\n"
	}
	children := node.Children
	switch {
	case len(children) > 0 && children[0].Type == "text":
		children = slices.Clone(children)
		text := children[0]
		children[0] = &Node{Type: text.Type, Attrs: text.Attrs, Text: moved + text.Text, Marks: text.Marks, Children: text.Children}
	case moved != "":
		children = append([]*Node{{Type: "text", Text: moved}}, children...)
	}
	return &Node{Type: node.Type, Attrs: attrs, Text: node.Text, Marks: node.Marks, Children: children, source: node.source}
}

// languageLines is a code block's language cut where the release before ends its info string, at
// its first line ending: that first line, and the lines after it, which that release writes as the
// code's (languageLinesAsCode).
func languageLines(language string) (first, rest string) {
	first, rest, _ = strings.Cut(LoneCRLineFeeds(language), "\n")
	return strings.TrimSuffix(first, "\r"), rest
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
		out[index] = &Node{Type: node.Type, Attrs: node.Attrs, Text: LoneCRLineFeeds(node.Text), Marks: node.Marks, Children: node.Children, source: node.source}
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
// with no copy.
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
	out := &Node{Type: node.Type, Attrs: attrs, Text: nulAsReplacement(node.Text), Marks: slices.Clone(node.Marks), Children: children, source: node.source}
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
// many lines costs one walk of its nodes, not a walk of the rest of them at each line.
func writtenLineBreaks(nodes []*Node) []*Node {
	out := make([]*Node, 0, len(nodes))
	appendText := func(text string, marks []Mark, source sourceRungs) {
		if text == "" {
			return
		}
		if last := len(out) - 1; last >= 0 && out[last].Type == "text" && marksEqual(out[last].Marks, marks) {
			out[last] = &Node{Type: "text", Text: out[last].Text + text, Marks: marks, source: out[last].source}
			return
		}
		out = append(out, &Node{Type: "text", Text: text, Marks: marks, source: source})
	}
	onlyWhitespaceAfter := make([]bool, len(nodes))
	whitespace := true
	for index := len(nodes) - 1; index >= 0; index-- {
		onlyWhitespaceAfter[index] = whitespace
		node := nodes[index]
		whitespace = whitespace && node.Type == "text" && strings.TrimSpace(node.Text) == ""
	}
	for index, node := range nodes {
		switch {
		case node.Type == "hardbreak" && attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Value():
			appendText(" ", nil, sourceRungs{})
		case node.Type == "text" && !HasMark(node, "inlineCode") && strings.Contains(node.Text, "\n"):
			value := node.Text
			lastNonWhitespace := len(strings.TrimRightFunc(value, unicode.IsSpace))
			lineStart := 0
			for {
				lineEnd := strings.IndexByte(value[lineStart:], '\n')
				if lineEnd < 0 {
					appendText(value[lineStart:], node.Marks, node.source)
					break
				}
				lineEnd += lineStart
				appendText(value[lineStart:lineEnd], node.Marks, node.source)
				if lastNonWhitespace <= lineEnd+1 && onlyWhitespaceAfter[index] {
					appendText("\n", node.Marks, node.source)
				} else {
					out = append(out, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}})
				}
				lineStart = lineEnd + 1
			}
		case node.Type == "text":
			appendText(node.Text, node.Marks, node.source)
		default:
			out = append(out, node)
		}
	}
	return out
}
