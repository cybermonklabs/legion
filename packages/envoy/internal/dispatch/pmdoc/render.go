package pmdoc

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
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
	b                                  bytes.Buffer
	inlineCodeFence                    string
	inlineCodePadded                   bool
	labelBrackets                      labelBrackets
	heldLineStart                      *lineCandidate
	textFrom                           int
	htmlLineAt                         int
	htmlLine                           int
	breakLineHTML                      map[*Node]bool
	openers, escapedOpeners            []angleOpener
	segments                           *runSegments
	markRuns                           []markRun
	footnoteLineAt                     int
	footnoteLabel                      string
	checkboxEnd                        int
	scopes                             []scope
	asteriskRule                       bool
	otherListMarker                    bool
	footnoteLabels                     footnoteLabelSet
	bareEmptyCode, wroteBlankEmptyCode bool
	// spanBudget is how many more empty cells the tables' spans may add: maxSpanCells, or none in
	// a spanless render (renderSpanlessIn).
	spanBudget   int
	err          error
	blockOffsets []BlockOffset
	layout       *Layout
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

type BlockOffset struct {
	ID         string
	Type       string
	From       int
	To         int
	Attributes []blockwire.BlockAttributeValue
}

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

type footnoteLabelSet struct {
	keys, lowered    map[string]bool
	longestRuneCount int
	hasBracket       bool
}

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

func otherListMarkers(blocks []*Node) []bool {
	other := make([]bool, len(blocks))
	var markers listMarkers
	for index, block := range blocks {
		other[index] = markers.next(markerClass(block))
	}
	return other
}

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
		r.paragraphInline(n, prefix)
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
			r.writeSyntax(fence + n.Type + "{" + attrs + "}\n" + prefix + fence)
			return
		}
		r.writeSyntax(fence + n.Type + "{" + attrs + "}\n" + prefix)
		tight := r.inTightItemBelowQuotes()
		children := n.Children
		if opensWithAParagraph(n.Type) && opensWithUnwrittenParagraph(n) {
			children = children[1:]
		}
		r.enterTyped(n, prefix, colons)
		if tight {
			r.itemBlocks(children, false, prefix, prefix, false)
		} else {
			r.blocksNoTrailing(children, prefix)
		}
		r.blanksEndingQuotedList(n.Children, prefix, true)
		if !r.inFootnote() && !holdsOnlyAnEmptyParagraph(n) && itemWritesOnly(r.itemBelowQuotes(), n) {
			r.writeSyntax("\n" + strings.TrimRight(prefix, " "))
		}
		r.leave()
		r.writeSyntax("\n" + prefix + fence)
	}
}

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

func holdsOnlyAnEmptyParagraph(n *Node) bool {
	return len(n.Children) == 1 && n.Children[0].Type == "paragraph" && len(n.Children[0].Children) == 0
}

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
		if checked, ok := attrsOf[ListItemAttrs](item.Attrs.Core).Checked.Get(); ok && !opensWithEmptyParagraph(item) {
			if checked {
				r.writeSyntax("[x] ")
			} else {
				r.writeSyntax("[ ] ")
			}
			r.checkboxEnd = r.b.Len()
		}
		indent := prefix + strings.Repeat(" ", len(marker))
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

func spreadElsewhere(blocks []*Node) bool {
	for index := 1; index < len(blocks); index++ {
		if previous := blocks[index-1]; previous.Type != "footnote_definition" && !isList(previous) {
			return true
		}
	}
	return false
}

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

func opensWithEmptyParagraph(item *Node) bool {
	children := item.Children
	return len(children) > 0 && children[0].Type == "paragraph" && len(children[0].Children) == 0
}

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
// paragraph (interruptsAParagraph), as the browser editor's writer writes it there.
func (r *renderer) interruptsParagraph(paragraph *Node) bool {
	_, kind := r.blockOfHTML(paragraph)
	return interruptsAParagraph(kind)
}

// closedHTMLBlock reports whether paragraph is a block of HTML whose last line holds the end
// marker of the kind its first line opens (htmlFlowEnds), so the line after it opens a block of
// its own in both parsers, as the browser editor's writer writes it there.
func (r *renderer) closedHTMLBlock(paragraph *Node) bool {
	value, kind := r.blockOfHTML(paragraph)
	return htmlFlowEnds(kind, value[strings.LastIndexByte(value, '\n')+1:])
}

// blockOfHTML is the value of paragraph's one html node and the kind of block of HTML its first
// line opens (htmlFlowKind), 0 for none, where paragraph holds that node alone; the renderer writes
// such a value as the block of HTML a document's read takes it as (browserReadsBlockOfHTML). A
// render in the release before's bytes (renderBase) writes every paragraph apart, a blank line
// between two of them in a tight item too, so it takes none.
func (r *renderer) blockOfHTML(paragraph *Node) (string, ast.HTMLBlockType) {
	if r.mode == renderBase || paragraph.Type != "paragraph" || len(paragraph.Children) != 1 || paragraph.Children[0].Type != "html" {
		return "", 0
	}
	value := attrsOf[HTMLAttrs](paragraph.Children[0].Attrs.Core).Value.Value()
	first, _, _ := strings.Cut(value, "\n")
	return value, htmlFlowKind(first, 0)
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

func codeBlockFence(node *Node) string {
	fence := codeFenceChar(attrsOf[CodeBlockAttrs](node.Attrs.Core).Language.Value())
	longest := 0
	for _, child := range node.Children {
		longest = max(longest, longestRun(child.Text, fence))
	}
	return strings.Repeat(string(fence), max(longest, 2)+1)
}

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

func literalLength(value string) int {
	length, _ := literalURL([]byte(value), &literalDomains{from: -1, end: -1})
	return length
}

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

func escapeLinkDestination(href string, escapePipes bool) string {
	return escapeDestination(href, escapePipes, "&amp;")
}

func escapeImageSource(src string, escapePipes bool) string {
	return escapeDestination(src, escapePipes, `\&`)
}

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

func asWritten(doc *Node) *Node {
	return charactersWrittenTree(writtenTree(doc, true, true), true)
}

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

func LoneCRLineFeeds(text string) string {
	if !HoldsALoneCR(text) {
		return text
	}
	written := []byte(text)
	loneCRsAsLineFeeds(written)
	return string(written)
}

func withNulsWritten(node *Node, children []*Node) *Node {
	attrs, _ := node.Attrs.mapStrings(node.Type, false, nulAsReplacement)
	out := &Node{Type: node.Type, Attrs: attrs, Text: nulAsReplacement(node.Text), Marks: slices.Clone(node.Marks), Children: children, source: node.source}
	for i := range out.Marks {
		mark := &out.Marks[i]
		mark.Attrs, _ = mark.Attrs.mapStrings(mark.Type, false, nulAsReplacement)
	}
	return out
}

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
