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
	spanBudget                         int
	err                                error
	blockOffsets                       []BlockOffset
	layout                             *Layout
	mode                               renderMode
	inlinePrefix                       string
	rungs                              *spellRungs
	topBlock                           int
	tops                               []topRange
	memo                               *spellMemo
	budget                             *spellBudget
}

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

func renderSpanlessIn(doc *Node, q *searcher) (string, error) {
	r, err := renderAsGivenIn(doc, 0, q)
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

func renderIn(doc *Node, spanCells int, q *searcher) (*renderer, error) {
	return renderDocumentIn(doc, spanCells, true, false, q)
}

type renderMode int

const (
	renderSpelled renderMode = iota
	renderAsGiven
	renderBase
)

func renderDocument(doc *Node, spanCells int, validate, recordLayout bool) (r *renderer, err error) {
	return renderDocumentIn(doc, spanCells, validate, recordLayout, nil)
}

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

func renderDocumentWith(doc *Node, spanCells int, validate, recordLayout bool, mode renderMode, u *spellBudget) (r *renderer, err error) {
	defer recoverPanic(&r, &err, "rendering a document")
	if err := checkedDoc(doc, validate); err != nil {
		return nil, err
	}
	return writeDocumentDeciding(doc, spanCells, recordLayout, mode, nil, true, u)
}

func renderAsGivenIn(doc *Node, spanCells int, q *searcher) (r *renderer, err error) {
	defer recoverPanic(&r, &err, "rendering a document")
	if err := checkedDoc(doc, true); err != nil {
		return nil, err
	}
	rungs, err := asGivenRungsIn(doc, spanCells, q)
	if err != nil {
		return nil, err
	}
	return writeDocumentDeciding(doc, spanCells, false, renderAsGiven, rungs, true, nil)
}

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

func writeDocument(doc *Node, spanCells int, recordLayout bool, mode renderMode, rungs *spellRungs) (*renderer, error) {
	return writeDocumentDeciding(doc, spanCells, recordLayout, mode, rungs, true, nil)
}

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

func (r *renderer) openingRule(doc *Node) {
	if doc.Children[0].Type == "hr" {
		if front, _, _ := parseFrontmatterBlock(r.b.Bytes()); front != nil || holdsAContainerTheBrowserDrops(doc) {
			copy(r.b.Bytes(), "***")
		}
	}
}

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

func holdsCodeLineFeed(nodes []*Node) bool {
	for _, node := range nodes {
		if isCodeText(node) && strings.IndexByte(node.Text, '\n') >= 0 {
			return true
		}
	}
	return false
}

func holdsHTMLLineFeed(nodes []*Node) bool {
	for _, node := range nodes {
		if node.Type == "html" && strings.IndexByte(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value(), '\n') >= 0 {
			return true
		}
	}
	return false
}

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

func (r *renderer) interruptsParagraph(paragraph *Node) bool {
	_, kind := r.blockOfHTML(paragraph)
	return interruptsAParagraph(kind)
}

func (r *renderer) closedHTMLBlock(paragraph *Node) bool {
	value, kind := r.blockOfHTML(paragraph)
	return htmlFlowEnds(kind, value[strings.LastIndexByte(value, '\n')+1:])
}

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

func quotedTitle(title string, delimiter byte, escapePipes bool) string {
	return " " + string(delimiter) + titleText(title, 0, len(title), delimiter, escapePipes) + string(titleCloser(delimiter))
}

func titleCloser(delimiter byte) byte {
	if delimiter == '(' {
		return ')'
	}
	return delimiter
}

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

func (r *renderer) titleLine() string {
	written := r.b.Bytes()
	start := markdownLineStart(written, len(written))
	line := r.heldEscaped(start, min(len(written), start+len(r.inlinePrefix)+lineBeforeBytes))
	return strings.TrimPrefix(string(line), r.inlinePrefix)
}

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

func (r *renderer) heldEscaped(from, to int) []byte {
	written := r.b.Bytes()[from:to]
	if held := r.heldLineStart; r.mode != renderBase && held != nil && held.at >= from && held.at < to {
		return slices.Concat(written[:held.at-from], []byte{'\\'}, written[held.at-from:])
	}
	return written
}

func (r *renderer) titleLineReadsOn(before, line string) bool {
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return false
	}
	return !paragraphLineOpens(func() string { return before }, line, len(r.scopes) > 0, r.budget)
}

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

func (r *renderer) spelledTitle(lineSoFar, title string, delimiter byte, escapePipes bool) string {
	lines := titleLines(title, delimiter, escapePipes)
	closer := string(titleCloser(delimiter))
	var written strings.Builder
	written.WriteString(" " + string(delimiter) + lines[0])
	before := titleHead(lineSoFar, lines[0], delimiter)
	for index := 1; index < len(lines); index++ {
		next, tail := lines[index], ""
		if index == len(lines)-1 {
			tail = closer + ")"
		}
		if before != "" {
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
	var out []*Node
	var run strings.Builder
	merged := false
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
		if mergeable && merged {
			run.WriteString(clean.Text)
			continue
		}
		if out == nil && (mergeable || clean != child) {
			out = make([]*Node, index, len(children))
			copy(out, children[:index])
		}
		if mergeable {
			out[len(out)-1] = &Node{Type: "text", Attrs: previous.Attrs, Marks: previous.Marks, Children: previous.Children, source: previous.source}
			run.WriteString(previous.Text)
			run.WriteString(clean.Text)
			merged = true
			continue
		}
		if merged {
			out[len(out)-1].Text = run.String()
			run.Reset()
			merged = false
		}
		if out != nil {
			out = append(out, clean)
		}
	}
	if merged {
		out[len(out)-1].Text = run.String()
	}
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

func codeBlockLineFeeds(node *Node) *Node {
	children, changed := textLineFeeds(node.Children)
	if !changed {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children, source: node.source}
}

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
