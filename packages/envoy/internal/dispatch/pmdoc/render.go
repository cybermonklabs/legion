package pmdoc

import (
	"slices"
	"strings"
	"unicode"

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
// Version 10 writes whitespace outside ASCII that stands right inside a strong, emphasis or
// strikethrough run, such as a no-break space, as its numeric reference, and the letter outside
// the run as one where the run would otherwise not open or close, and so a character outside the
// Basic Multilingual Plane there, such as U+1F600, which goldmark takes for punctuation and the
// browser editor's engine for a letter (flanksOutside). It writes a character right beside a fused
// run of `*` that closes one mark and opens another as its reference where either reader would not
// turn the run from the one to the other (flanksJoinedRun), a literal backslash right before such
// a reference as `\\`, and a strong or emphasis mark as one mark whatever marker it holds, so that
// two that differ only in their marker close and open no run between them (spelledMark). It
// escapes a `*`, `_` or `~` in text right beside a character the two readers class apart, such as
// U+1F600, a byte-order mark or U+0085 (besideClassifiedApart), and writes a byte-order mark that
// opens a line of a paragraph or setext heading as its reference. It writes U+000B and U+0085 as
// they are, and a textblock with either at a text's edge as the first writing that Parse reads
// back and the browser editor's engine reads back too, as far as the writer reads it
// (engineMarkdown); else the first that Parse reads back and the engine reads less only marks
// whose delimiter run stands right beside either character, their delimiters read as text
// (losesOnlyBesideAsIs). It searches placements with delimiter marks outside links, crossing marks
// included (textblockInline), and writes a strong or emphasis mark whose run of `*` the engine
// cannot open or close beside U+0085 as the same mark held with `_` inside one held with `*`, and
// such a strikethrough with one `~` (runSyntax). It writes such a mark as no mark only where no
// writing of a tree that keeps it reads back either way. It writes an escaped tilde right before a
// closing run of `*` with U+0085 right after it as `\~`, never as its reference: the engine closes
// the run beside `~` but not beside the reference's `;` (tildeBeforeAsIs). It keeps open a strong,
// emphasis or strikethrough mark that goes on across U+000B or U+0085 at the joint of two texts,
// rather than closing it and opening it again beside the character (keptAcrossAsIs), and, in a
// final resort that writes every letter beside a run as its reference, writes the character of a
// text that holds one alone as it is where either run beside it has U+0085 beyond it, unless the
// engine may lose that run's mark (asIsBeyondRuns).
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
const RendererVersion = 10

// BlockOffset identifies one written block in byte offsets of the markdown, with the attributes a
// typed block's opening line wrote, nil for every other block and for a typed block carrying none:
// the editor's serializer reports both as it writes (engineBlockOffsets), so no reader of the
// written document walks the tree again for them.
type BlockOffset struct {
	ID         string
	Type       string
	From       int
	To         int
	Attributes []model.BlockAttributeValue
}

// Render returns doc as canonical Markdown, which the editor's serializer writes
// (renderViaEngine). A mark the rendering does not write (renderedMarkTypes) cannot change it: the
// document is written with its anchor marks stripped, which merges the text runs an anchor split.
func Render(doc *Node) (string, error) {
	markdown, _, err := renderMarkdown(doc, maxSpanCells)
	return markdown, err
}

// renderSpanless is Render writing no cell for a table's spans: each cell once, and the header as
// wide as the widest row as it holds cells (tableGrid). The read-back of one document-level block
// at a time (ReadBackBlock) reads it so. It runs once for each block a write changed, where a
// budget for each render would let a write across many tables add maxSpanCells cells for every one
// of them; a render of the whole document, the one a write stores or reads back (NewMisread),
// spends one budget in all.
func renderSpanless(doc *Node) (string, error) {
	return renderForReadBack(doc, 0)
}

// renderMarkdown is Render with cells for the tables' spans, answering the cells it left.
func renderMarkdown(doc *Node, cells int) (string, int, error) {
	r, err := renderViaEngine(doc, cells, engineWriting{validate: true})
	if err != nil {
		return "", cells, err
	}
	return r.Markdown, r.left, nil
}

// renderForReadBack is renderMarkdown of a rendering a read-back reads. The serializer writes every
// row of a table as wide as its header, so the read of the rendering pads no row; the cells it
// added to each table's short rows (tableSpans.padding) are charged here, table by table, on a
// read-back's own budget (readBackBudget), and a rendering whose tables add more than that is
// refused as the read-back refuses one (ErrTablePadding).
func renderForReadBack(doc *Node, cells int) (string, error) {
	r, err := renderViaEngine(doc, cells, engineWriting{validate: true})
	if err != nil {
		return "", err
	}
	budget := readBackBudget()
	for _, padding := range r.padding {
		if err := budget.add(padding); err != nil {
			return "", err
		}
	}
	return r.Markdown, nil
}

// SpanBudget is one budget of the empty cells tables' spans add (maxSpanCells) that several renders
// share, where together they write what one render of a document writes: each spends what its
// tables' spans add, and the next has what is left.
type SpanBudget struct{ cells int }

func NewSpanBudget() *SpanBudget {
	return &SpanBudget{cells: maxSpanCells}
}

func (b *SpanBudget) Render(doc *Node) (string, error) {
	markdown, left, err := renderMarkdown(doc, b.cells)
	if err != nil {
		return "", err
	}
	b.cells = left
	return markdown, nil
}

func RenderWithBlockOffsets(doc *Node) (string, []BlockOffset, error) {
	return renderWithBlockOffsets(doc, true)
}

// RenderWithBlockOffsets is RenderWithBlockOffsets of d's tree without validating it again: the
// serializer's own refusals still run, and a panic is still an ErrPanic. The zero ValidDocument is
// RenderWithBlockOffsets' error for a nil tree.
func (d ValidDocument) RenderWithBlockOffsets() (string, []BlockOffset, error) {
	return renderWithBlockOffsets(d.doc, false)
}

func renderWithBlockOffsets(doc *Node, validate bool) (string, []BlockOffset, error) {
	r, err := renderViaEngine(doc, maxSpanCells, engineWriting{validate: validate})
	if err != nil {
		return "", nil, err
	}
	return r.Markdown, r.offsets, nil
}

// holdsOnlyAnEmptyParagraph reports whether container n holds nothing but one empty paragraph,
// which both parsers read an empty container as holding (emptyParagraphFirst).
func holdsOnlyAnEmptyParagraph(n *Node) bool {
	return len(n.Children) == 1 && n.Children[0].Type == "paragraph" && len(n.Children[0].Children) == 0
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

func emptyCode(node *Node) bool {
	for _, child := range node.Children {
		if child.Text != "" {
			return false
		}
	}
	return true
}

func isList(n *Node) bool {
	return n.Type == "bullet_list" || n.Type == "ordered_list"
}

// loneCRAt reports whether value holds a lone carriage return at index: one no line feed follows,
// which every reader of stored text reads as a line ending (literalLineFeeds).
func loneCRAt(value string, index int) bool {
	return value[index] == '\r' && (index+1 == len(value) || value[index+1] != '\n')
}

func isASCIIAlphaNumeric(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' || value >= '0' && value <= '9'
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
	return charactersWrittenTree(writtenTree(doc, true, true))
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
// then have their line breaks written where they hold one to rewrite (holdsLineBreakToWrite).
// Nothing here writes a U+0000. charactersWrittenTree does that after every merge, so two runs
// whose links differ only in a U+0000 and a U+FFFD stay two runs.
func childrenAsWritten(node *Node, lineBreaks, alike bool) ([]*Node, bool) {
	textblock := lineBreaks && (node.Type == "paragraph" || node.Type == "heading")
	childLineBreaks := lineBreaks && !textblock && node.Type != "code_block"
	children := node.Children
	// out is nil while the children written so far are node's own; merged is whether its last
	// node is a merge of runs this pass made, whose text a later run may extend.
	var out []*Node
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
			previous.Text += clean.Text
			continue
		}
		if out == nil && (mergeable || clean != child) {
			out = make([]*Node, index, len(children))
			copy(out, children[:index])
		}
		if mergeable {
			out[len(out)-1] = &Node{Type: "text", Attrs: previous.Attrs, Text: previous.Text + clean.Text, Marks: previous.Marks, Children: previous.Children}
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
	if held && strings.IndexByte(id, 0) >= 0 || len(a.Block) > 0 && attrsHoldNul(a.Block) || len(a.carried) > 0 && attrsHoldNul(a.carried) {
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
// It is node itself where it writes none of them.
func charactersWrittenTree(node *Node) *Node {
	children, kept := node.Children, true
	for index, child := range children {
		written := charactersWrittenTree(child)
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
// many lines costs one walk of its nodes, not a walk of the rest of them at each line.
func writtenLineBreaks(nodes []*Node) []*Node {
	out := make([]*Node, 0, len(nodes))
	appendText := func(text string, marks []Mark) {
		if text == "" {
			return
		}
		if last := len(out) - 1; last >= 0 && out[last].Type == "text" && marksEqual(out[last].Marks, marks) {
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
		case node.Type == "text":
			appendText(node.Text, node.Marks)
		default:
			out = append(out, node)
		}
	}
	return out
}
