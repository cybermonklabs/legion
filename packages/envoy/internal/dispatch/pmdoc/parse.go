package pmdoc

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/text/plain"
)

func Parse(markdown string) (*Node, error) {
	return parseStamped(markdown, dropLeadingMark, NewWriteBudget())
}

// ParseWithBlockIDs is Parse with mint, rather than the package-level generator
// (SetBlockIDGenerator), minting the id of every block the markdown leaves without one, so a
// caller whose ids come from a counter of its own (cmd/dispatch-seed's renderVersion) stamps a
// parse from it without installing it for the whole process. mint must not be nil, and it must
// keep returning ids that are new and not empty: the stamp asks it again until it gets one, so a
// mint that repeats itself never returns.
func ParseWithBlockIDs(markdown string, mint func() string) (*Node, error) {
	return parseStampedAt(markdown, fromStart, dropLeadingMark, NewWriteBudget(), mint)
}

// ParseRendering is Parse of markdown the renderer wrote, a read-back, whose short rows are the
// tree's: its padding spends a budget of its own (readBackBudget), not a caller write's.
func ParseRendering(markdown string) (*Node, error) {
	return parseRenderingWithBlockIDs(markdown, mintBlockID)
}

// parseRenderingWithBlockIDs keeps the read-back budget while the caller supplies the block IDs,
// under the same mint contract as ParseWithBlockIDs.
func parseRenderingWithBlockIDs(markdown string, mint func() string) (*Node, error) {
	return parseStampedAt(markdown, fromStart, dropLeadingMark, readBackBudget(), mint)
}

// ParseRenderingWithBlockIDs is ParseRendering with mint, rather than the package-level generator
// (SetBlockIDGenerator), minting the id of every block the rendering leaves without one, so a
// reader whose ids come from the rendering itself (docs.VersionRenderingBlocks) stamps a read-back
// from it without installing it for the whole process. mint must not be nil, and it must keep
// returning ids that are new and not empty, as ParseWithBlockIDs' mint must.
func ParseRenderingWithBlockIDs(markdown string, mint func() string) (*Node, error) {
	return parseStampedAt(markdown, fromStart, dropLeadingMark, readBackBudget(), mint)
}

// ParseWithSourceStarts parses markdown as Parse does, but for a U+FEFF it starts with, and also
// answers, for each of the tree's top-level children, the byte offset in markdown where the block
// it was read from starts: the first byte of its first line past that line's indentation, so a
// paragraph's first character, a heading at its marker, an indented code block at its code, a
// fenced code block at its opening fence, a table at its header row and a typed block at its
// opener. Front matter starts at 0. A child read from no block of the markdown (the empty
// paragraph of a document with no blocks) answers -1. Each offset counts markdown's own bytes, so
// a caller cutting markdown at them cuts it where its blocks begin (itemblocks.Split).
//
// It reads a U+FEFF markdown starts with as text, its first character (keepLeadingMark), as the
// block index of a comment or a message cuts its body (itemblocks.Split), where Parse drops it as a
// byte order mark: the mark is read as any other character is, so `\ufeff---` opens no front
// matter, `\ufeff# H\ntext` is one paragraph whose text starts with the mark, and the first block
// of such markdown starts at its first byte, on the mark. Every build serving the database writes
// that index's rows (comment_blocks, message_blocks) for the bodies it is handed, and a build
// whose parse reads the mark as text cuts such a body at these starts: two builds serving one
// database write the same rows for one body, the same count of blocks and, for each, the same
// position, type and text hash, and neither reads the other's rows as misaligned with the body.
func ParseWithSourceStarts(markdown string) (*Node, []int, error) {
	reading, err := readMarkdown(markdown, readOptions{frontmatter: true, budget: NewWriteBudget(), at: fromStart, leading: keepLeadingMark})
	if err != nil {
		return nil, nil, err
	}
	starts := make([]int, len(reading.doc.Children))
	for index := range starts {
		starts[index] = -1
		if span, ok := spanAt(reading.spans, []int{index}); ok {
			start := span.From
			for start < span.To && (markdown[start] == ' ' || markdown[start] == '\t') {
				start++
			}
			starts[index] = start
		}
	}
	EnsureBlockIDs(reading.doc)
	return reading.doc, starts, nil
}

// Outline is where a rendering's typed blocks and ATX headings stand (RenderingOutline). Each
// typed block is one the document holds, or a typed block holds at that level, with no list item,
// quote, footnote definition, table or other container between them and the document. Each
// heading is one the document or such a typed block holds, directly or inside a list, a quote or
// a footnote definition (OutlineHeading.ContainerEnd). Each offset counts markdown's own bytes,
// the byte order mark the parse drops ahead of the first line included.
type Outline struct {
	// Headings is each ATX heading, in document order.
	Headings []OutlineHeading
	// TypedBlocks is each typed block, in document order, a block ahead of the blocks it holds.
	TypedBlocks []OutlineTypedBlock
}

// OutlineHeading is one heading of an Outline. LineStart is where its line starts in the
// markdown, and Start where its `#` stands on that line: past the markers of a list, a quote or a
// footnote definition that holds it, and at the line's start for every other heading the renderer
// writes. Within is the index in the Outline's TypedBlocks of the innermost of them that holds it,
// or -1 where none does. ContainerEnd is where the outermost list, quote or footnote definition
// that holds it ends, its last line's end before the line feed, or -1 where none does: that
// container is a block of the document or of the typed block that holds it.
type OutlineHeading struct {
	LineStart    int
	Start        int
	Within       int
	ContainerEnd int
}

// OutlineTypedBlock is one typed block of an Outline: Start is where its opening line starts in
// the markdown, End where its closing line ends, before its line feed, and Within is the index in
// the Outline's TypedBlocks of the innermost typed block that holds it, or -1 where none does. A
// typed block no line of its own closes ends where the typed block holding it ends, since that
// block's closing line closes both; the parser refuses one at the document's level.
type OutlineTypedBlock struct {
	Start, End int
	Within     int
}

// RenderingOutline reads markdown the renderer wrote, a stored rendering, with the parse
// ParseRendering makes of it, its tables' padding spending the read-back's budget, and answers
// its Outline: its headings and typed blocks as the parser places them (outlineOf). A list item's
// fenced code or typed block, whose closing line carries the item's indentation, so holds no
// heading after the item and closes none of the document's typed blocks. A caller reads a
// heading's level and title from its line, from its Start on. Markdown the parser refuses answers
// that refusal and no outline.
func RenderingOutline(markdown string) (Outline, error) {
	reading, err := readMarkdown(markdown, readOptions{frontmatter: true, budget: readBackBudget(), at: fromStart, syntax: true})
	if err != nil {
		return Outline{}, err
	}
	return outlineOf(reading.syntax, markdown), nil
}

// parseStamped is Parse, spending budget, of markdown that leading says is a whole text or a
// piece of one (leadingMark): Parse reads a whole text, and a find's quote is a piece of the text
// it is found in (renderedMarkdownQuote).
func parseStamped(markdown string, leading leadingMark, budget *WriteBudget) (*Node, error) {
	return parseStampedAt(markdown, fromStart, leading, budget, mintBlockID)
}

// parseStampedAt is parseStamped of markdown that stands at at in what the caller wrote, so a
// refusal names the caller's line and charges nothing for what the server wrote ahead of it, with
// mint minting the id of every block left without one (ensureBlockIDs).
func parseStampedAt(markdown string, at origin, leading leadingMark, budget *WriteBudget, mint func() string) (*Node, error) {
	reading, err := readMarkdown(markdown, readOptions{frontmatter: true, budget: budget, at: at, leading: leading})
	if err != nil {
		return nil, err
	}
	ensureBlockIDs(reading.doc, mint)
	return reading.doc, nil
}

// ParseForWrite parses markdown a caller is writing as Parse does, except that a block id the
// markdown names on two blocks is refused (ErrSchema) instead of repaired, since the repair would
// silently give the id to whichever block comes first. live is the document the markdown replaces
// whole, or nil for a fragment or a new document: a repeat live already carries is not refused
// (RepeatedBlockID), and the repair keeps it for its first block, as settlement would. Each untyped
// block of live the markdown leaves unchanged keeps its id (carryBlockIDs), which the markdown
// cannot name, so the write leaves it as it was. A block id of any length is written; one longer
// than text.MaxBlockIDBytes is simply no graph node (refs.PlanBlocks). A document whose rendering,
// the markdown it is stored as, reads back otherwise is refused (RefuseMisreadDocument);
// ParseWritten is this parse with that read-back, for a write that goes on to read the same
// rendering.
func ParseForWrite(markdown string, live *Node) (*Node, error) {
	doc, _, err := ParseWritten(markdown, live)
	return doc, err
}

// ParseWritten is ParseForWrite with the read-back its refusal of a document that reads back
// otherwise already made: the markdown the document is stored as and that markdown's tree
// (WrittenReadBack). A write that stores that rendering and reads it again - for its task items,
// for its blocks - shares this parse rather than making a second one of the same markdown. A
// refused parse answers the zero read-back.
func ParseWritten(markdown string, live *Node) (*Node, WrittenReadBack, error) {
	defer HoldSharedReads()()
	// The parse asks for a syntax tree it does not use, so that where markdown is its own
	// rendering, the read-back, which answers that tree, takes this read rather than a second one
	// (sharedReads).
	doc, err := parseForWriteHolding(markdown, live, live, true, "", dropLeadingMark, NewWriteBudget(), true)
	if err != nil {
		return nil, WrittenReadBack{}, err
	}
	return withWrittenReadBack(doc)
}

// ParseWrittenAsReplacement is ParseWritten of markdown as the most permissive replacement of a
// whole document parses it: one whose live document holds every block id the markdown names on
// two blocks and every element in it this build cannot create yet, so that it makes neither
// refusal of a repeated id (RepeatedBlockID) nor of an element this build cannot create
// (refuseUncreatable), which ParseWritten over no live document makes. It is the parse a
// replacement makes when its live document holds the same, and every refusal it makes is one
// every replacement of a whole document makes too. Every other step is ParseWritten's, as a
// replacement makes it: the write budget, the schema, the ids, where a block id named twice stays
// on its first block and each later block naming it is minted another (EnsureBlockIDs), and the
// read-back. The live document it stands for is no document in particular, so it carries no id
// onto a block the markdown leaves unchanged (carryBlockIDs), and a block naming none is minted
// one, as a new document's is.
func ParseWrittenAsReplacement(markdown string) (*Node, WrittenReadBack, error) {
	defer HoldSharedReads()()
	doc, err := parseUnstamped(LineFeeds(markdown), NewWriteBudget())
	if err != nil {
		return nil, WrittenReadBack{}, err
	}
	EnsureBlockIDs(doc)
	return withWrittenReadBack(doc)
}

// withWrittenReadBack is doc, the tree a write parsed, with the read-back of the markdown it is
// stored as (WrittenReadBack), or the refusal of a document that reads back otherwise
// (RefuseMisreadDocument), which ParseWritten and ParseWrittenAsReplacement share.
func withWrittenReadBack(doc *Node) (*Node, WrittenReadBack, error) {
	read, misread, refused, err := documentMisread(doc)
	if err := refuseMisread(misread, refused, err); err != nil {
		return nil, WrittenReadBack{}, err
	}
	return doc, read, nil
}

// ParseFragment parses markdown a caller writes into a document, rather than one that begins it,
// as ParseForWrite parses a fragment: a leading `---` line is a horizontal rule, as it is anywhere
// after a document's start. Written where the document begins (opensDocument), a closed
// front-matter block opening the markdown is front matter, as Parse reads it. Its tables' short
// rows are padded on budget, the caller write's, which its other fragments share. It judges the
// markdown against no document, so an element this build cannot create yet is refused wherever
// it is written: a write into a live document parses with ParseFragmentHolding. The markdown is a
// piece of the text it is written into, so a U+FEFF it starts with is its first character
// (keepLeadingMark), wherever it is written.
func ParseFragment(markdown string, opensDocument bool, budget *WriteBudget) (*Node, error) {
	return parseForWriteHolding(markdown, nil, nil, opensDocument, "", keepLeadingMark, budget, false)
}

// ParseFragmentHolding is ParseFragment of markdown written into live - an insert, a replace's
// `with`, an accepted suggestion - which carries none of live's block IDs into the fragment. An
// element live already holds need not be creatable by this build, as an upload of the whole
// document over live may keep it.
func ParseFragmentHolding(markdown string, opensDocument bool, budget *WriteBudget, live *Node) (*Node, error) {
	return parseForWriteHolding(markdown, nil, live, opensDocument, "", keepLeadingMark, budget, false)
}

// ParseFragmentInto parses markdown a caller writes inside a block of type parent of live, after
// that block's last child, as ParseFragmentHolding parses one written between blocks: its blocks
// are read as that block's children rather than a document's, so a block of a type whose parents
// name parent - a reading in a decision or an ask (TypedContent) - is read where it is written, as
// it is nowhere at a document's level. A block's children hold no front matter, so none is read.
// It carries none of live's block IDs, and an element live already holds need not be creatable by
// this build. The tree is a document holding those blocks, as ParseFragment's is; whether they may
// close the block is InsertInto's to judge, against the children the block holds already.
func ParseFragmentInto(markdown, parent string, budget *WriteBudget, live *Node) (*Node, error) {
	return parseForWriteHolding(markdown, nil, live, false, parent, keepLeadingMark, budget, false)
}

// parseForWrite is the parse of a whole text a caller writes, which drops the byte order mark the
// text may start with (dropLeadingMark); the fragments' parses (ParseFragment) share
// parseForWriteHolding with it. The markdown's tree is judged for repeated ids (RepeatedBlockID)
// with only the ids it names, then takes the ids of the blocks of live it leaves unchanged
// (carryBlockIDs), and only then is an id minted for each block still without one
// (EnsureBlockIDs), so the refusal and the carry see only the ids the markdown named. The tree is
// held to the content rule of each block a live document keeps in any order
// (writtenContentError), since a caller wrote it in one piece.
func parseForWrite(markdown string, live *Node, budget *WriteBudget) (*Node, error) {
	return parseForWriteHolding(markdown, live, live, true, "", dropLeadingMark, budget, false)
}

// parseForWriteHolding is parseForWrite whose markdown may keep an element held holds that this
// build cannot create (refuseUncreatable), live being the tree whose block ids it carries:
// ParseFragment, ParseFragmentHolding and ParseFragmentInto carry none, and the last two hold the
// live document they write into. within is the type of the block whose children the markdown's
// blocks are, "" for a document's (validateWithin). leading says whether the markdown is a whole
// text or a piece of one (leadingMark). syntax asks the engine for the syntax tree as well, which
// the parse does not use.
func parseForWriteHolding(markdown string, live, held *Node, readFrontmatter bool, within string, leading leadingMark, budget *WriteBudget, syntax bool) (*Node, error) {
	reading, err := readMarkdown(LineFeeds(markdown), readOptions{frontmatter: readFrontmatter, within: within, budget: budget, at: fromStart, syntax: syntax, leading: leading})
	if err != nil {
		return nil, err
	}
	doc := reading.doc
	if err := writtenContentError(doc); err != nil {
		return nil, err
	}
	if err := RepeatedBlockID(live, doc, doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSchema, err)
	}
	// A write may keep an element live holds that this build cannot create, never add one.
	if err := refuseUncreatable([]*Node{doc}, func() *Node { return held }); err != nil {
		return nil, err
	}
	carryBlockIDs(doc, live)
	EnsureBlockIDs(doc)
	return doc, nil
}

// LineFeeds is text with each CR LF and each lone carriage return written as a line feed. Both
// end a line in CommonMark and in the browser editor, so text a caller writes into a document is
// converted where it enters (ParseForWrite, ParseInline, and the server's other writes of caller
// text), so the parser sees line feeds alone; a carriage return a character reference decodes
// stays in the text, and the renderer writes it back as `&#13;` (needsInlineEscape). A reader of
// stored text reads a lone carriage return as a line feed in place instead (loneCRsAsLineFeeds),
// which keeps each offset into the text it was given.
func LineFeeds(text string) string {
	if !strings.Contains(text, "\r") {
		return text
	}
	return lineEndings.Replace(text)
}

var lineEndings = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// loneCRsAsLineFeeds writes each carriage return of source that no line feed follows, a lone one,
// as a line feed, in place, and reports whether it wrote one. Both are one byte, so every offset
// into source stands where it stood, and a CR LF stays the two bytes it is. It is where every
// reader of stored text reads a lone carriage return as the line ending CommonMark, the browser
// editor and the display read take it for: the document's parse (parseMarkdown), the first
// decision card (findDecisionCard) and the writer's reading of a line's blocks (blockKinds).
func loneCRsAsLineFeeds(source []byte) bool {
	wrote := false
	for from := 0; ; {
		index := bytes.IndexByte(source[from:], '\r')
		if index < 0 {
			return wrote
		}
		at := from + index
		if at+1 == len(source) || source[at+1] != '\n' {
			source[at] = '\n'
			wrote = true
		}
		from = at + 1
	}
}

func LineFeedAttrs(attrs map[string]any) map[string]any {
	if attrs == nil {
		return nil
	}
	out := make(map[string]any, len(attrs))
	for name, value := range attrs {
		switch value := value.(type) {
		case string:
			out[name] = LineFeeds(value)
		case []string:
			items := make([]string, len(value))
			for index, item := range value {
				items[index] = LineFeeds(item)
			}
			out[name] = items
		case []any:
			items := make([]any, len(value))
			for index, item := range value {
				if text, ok := item.(string); ok {
					item = LineFeeds(text)
				}
				items[index] = item
			}
			out[name] = items
		default:
			out[name] = value
		}
	}
	return out
}

// parseUnstamped is Parse before EnsureBlockIDs of markdown, a whole text read from its start:
// blocks keep the ids their markdown names, and a block that names none has none yet. A closed
// front-matter block opening it is front matter, a refusal's line number counts from its first
// line, and the byte order mark it may start with is dropped (dropLeadingMark).
func parseUnstamped(markdown string, budget *WriteBudget) (*Node, error) {
	reading, err := readMarkdown(markdown, readOptions{frontmatter: true, budget: budget, at: fromStart})
	return reading.doc, err
}

// leadingMark is what a read makes of a U+FEFF its markdown starts with. A whole text read from
// its start (dropLeadingMark) drops that one character, a byte order mark, before it reads the
// first line, as the engine's parser does (micromark's preprocess); a second U+FEFF after it, and
// one a character reference writes, is text. A piece of a text read alone (keepLeadingMark) - a
// fragment a caller writes into a document, a find's quote - does not stand at that text's start,
// so a U+FEFF it starts with is its first character, and the read takes it behind a line ending
// (readEngineSource). The block index of a comment or a message reads its whole body so too
// (ParseWithSourceStarts), so that it cuts the body as every build serving the database cuts it.
type leadingMark int

const (
	dropLeadingMark leadingMark = iota
	keepLeadingMark
)

// PieceMarkdown is piece, a text cut from inside a whole text to be read alone - a block's text,
// its excerpt, a typed block's content, the block a reply quotes - written so that a reader of a
// whole text reads it as the piece: as it is, but where it starts with U+FEFF, with one line feed
// before it. A read of a whole text drops a U+FEFF at the text's first byte as a byte order mark
// (dropLeadingMark, ReadForDisplay), and one at no other byte, so a piece read alone through such
// a reader would lose a character that is content where the piece stands in its text. Behind the
// line feed the character stands at no text's first byte, and the piece's first line still starts
// with it, as that line does in its text, so the line opens the block it opens there and each
// delimiter on it flanks as it does there; the blank line before it reads as nothing. A character
// reference (`&#xFEFF;`, which the writer writes at a rendering's first byte) would read as the
// character too, but as punctuation to the flanking rules, so `_a_` after it would open emphasis
// the text does not. The line feed moves every offset and line number the read takes one on, so
// a caller reads none of them from it: a tree, a quote's matches, a block's words. A piece that
// does not start with the mark is answered as it came, uncopied.
func PieceMarkdown(piece string) string {
	if strings.HasPrefix(piece, plain.ByteOrderMark) {
		return "\n" + piece
	}
	return piece
}

// outlineOf is the Outline of markdown read from its syntax tree root, every place taken from the
// parser's: each typed block the document holds, or a typed block holds at its level, from the
// start of its opening line to the end of its closing line; and each ATX heading that the document
// or such a typed block holds, directly or inside a list, a quote or a footnote definition. A
// heading's Start is where its `#` stands, past the markers of the containers holding it, and its
// LineStart where its line starts. A container's end, which a heading inside it names, is where
// the container's last line ends before the line ending: up to the line the next block starts on,
// or to the closing line of the typed block holding it, or to the markdown's end. A typed block a
// line of its own closes holds children that end before its closing line; one no line of its own
// closes ends where the typed block holding it ends, since that block's closing line closes both.
func outlineOf(root *mdengine.SyntaxNode, markdown string) Outline {
	var outline Outline
	// A setext heading's place is its text's first line, which never opens with `#`.
	atx := func(heading *mdengine.SyntaxNode) bool {
		return heading.From >= 0 && heading.From < len(markdown) && markdown[heading.From] == '#'
	}
	addHeading := func(heading *mdengine.SyntaxNode, within, containerEnd int) {
		outline.Headings = append(outline.Headings, OutlineHeading{
			LineStart: sourceLineStart(markdown, heading.From), Start: heading.From, Within: within, ContainerEnd: containerEnd,
		})
	}
	var held func(node *mdengine.SyntaxNode, within, containerEnd int)
	held = func(node *mdengine.SyntaxNode, within, containerEnd int) {
		for index := range node.Children {
			child := &node.Children[index]
			switch {
			case child.Type == "heading":
				if atx(child) {
					addHeading(child, within, containerEnd)
				}
			case syntaxContainers[child.Type]:
				held(child, within, containerEnd)
			}
		}
	}
	var walk func(parent *mdengine.SyntaxNode, within, last int)
	walk = func(parent *mdengine.SyntaxNode, within, last int) {
		for index := range parent.Children {
			child := &parent.Children[index]
			if child.From < 0 {
				continue
			}
			switch child.Type {
			case "heading":
				if atx(child) {
					addHeading(child, within, -1)
				}
			case "containerDirective":
				closer, end := last, len(markdown)
				switch {
				case child.Closed:
					closer, end = sourceLineStart(markdown, child.To), child.To
				case within >= 0:
					end = outline.TypedBlocks[within].End
				}
				outline.TypedBlocks = append(outline.TypedBlocks, OutlineTypedBlock{Start: sourceLineStart(markdown, child.From), End: end, Within: within})
				walk(child, len(outline.TypedBlocks)-1, closer)
			case "list", "blockquote", "footnoteDefinition":
				containerEnd := last
				for next := index + 1; next < len(parent.Children); next++ {
					if at := parent.Children[next].From; at >= 0 {
						containerEnd = sourceLineStart(markdown, at)
						break
					}
				}
				containerEnd = child.From + len(strings.TrimRight(markdown[child.From:containerEnd], "\n\r"))
				held(child, within, containerEnd)
			}
		}
	}
	walk(root, -1, len(markdown))
	return outline
}

// typedContentEnd is the end of an unclosed typed block's last content line, before any trailing
// blank lines. The parser's children already exclude the container prefixes of those blank lines.
func typedContentEnd(node *mdengine.SyntaxNode, markdown string) int {
	for index := len(node.Children) - 1; index >= 0; index-- {
		if child := node.Children[index]; child.To >= 0 {
			return child.To
		}
	}
	end := node.From
	for end < len(markdown) && markdown[end] != '\n' && markdown[end] != '\r' {
		end++
	}
	return end
}

// ParseInline converts one textblock's worth of inline markdown into inline nodes, spending
// budget, its caller write's, on the elements it makes. It is read as one paragraph's inline
// content (the engine's inline read), so a leading list marker, heading marker, fence, quote marker
// or directive is text. Markdown that forms more than one paragraph is ErrSchema. Every U+0000 in
// it is read as U+FFFD, as it is in a document's markdown.
func ParseInline(markdown string, budget *WriteBudget) (nodes []*Node, err error) {
	policy := serverRead
	policy.Inline = true
	reading, err := readMarkdown(LineFeeds(markdown), readOptions{policy: policy, budget: budget, at: fromStart})
	if err != nil {
		return nil, err
	}
	switch blocks := reading.doc.Children; {
	case len(blocks) > 1:
		return nil, fmt.Errorf("%w: inline markdown forms %d paragraphs", ErrSchema, len(blocks))
	case len(blocks) == 0 || blocks[0].Type != "paragraph":
		return nil, fmt.Errorf("%w: inline markdown forms no paragraph", ErrSchema)
	}
	nodes = reading.doc.Children[0].Children
	if err := refuseUncreatable(nodes, nil); err != nil {
		return nil, err
	}
	return nodes, nil
}

// BlockReadBack is what one rendering and parse of a document-level block says of it: Read is the
// parser's refusal of its markdown, nil where the parser reads it back, and Shape what that
// markdown reads back as when it is not blocks of the same kinds nested the same way - the first
// block that reads back as another - nil where it reads back so. What a textblock holds is not
// compared, and every Shape verdict is ErrSchema, as the parser's own refusals are. A write runs
// both checks over the blocks it changed (docs' refuseUnreadableReplacement and
// refuseReshapedReplacement, refuseUnreadableAccept and refuseReshapedAccept), and a caller that
// takes the two from one read-back renders and parses each block once rather than once a check:
// the block a write lands in can hold the whole document's text, and a one-word edit of a
// mebibyte-long paragraph rendered and parsed it four times (sjawhar/legion#2519).
type BlockReadBack struct {
	Read  error
	Shape error
	// Block is what a block holding a list or a table (holdsDerived) reads back as on its own,
	// which SettleDerived reads, nil where Read is not nil, where the markdown reads back as other
	// blocks than the one block, and for every other block, so a cache of read-backs keeps no tree
	// nothing reads.
	Block *Node
}

// ReadBackBlock reads a document-level block's markdown back once and answers both verdicts
// (BlockReadBack). A table in it is written spanless (renderSpanless): the cells a span adds are
// empty, which the parser refuses nowhere, and the header still reaches every cell a row holds, so
// the parser's verdict is the one its markdown written with the spans gets, while each row reads
// back as wide as its widest row as it holds cells, where written with its spans a row would read
// back wider wherever a span covers a cell. A block the renderer or the parser refuses has that
// refusal as both verdicts: its markdown reads back as nothing to compare.
func ReadBackBlock(block *Node) BlockReadBack {
	doc, back, err := readBlockAlone(block)
	if err != nil {
		return BlockReadBack{Read: err, Shape: err}
	}
	var read BlockReadBack
	if holdsDerived(block) {
		read.Block = blockReadAlone(block, doc, back)
	}
	if reason := readDifference(doc, back, shapeOnly); reason != "" {
		read.Shape = readsBackAs(reason)
	}
	return read
}

// readBlockAlone is block's markdown read back on its own: the document it is read in (readAlone),
// written spanless, and what that markdown reads back as (ParseRendering). err is the renderer's
// refusal, or the parser's, a refusal of blocks nested past the bound told by how many blocks
// block nests (renderedNesting).
func readBlockAlone(block *Node) (alone, back *Node, err error) {
	alone = readAlone(block)
	markdown, err := renderSpanless(alone)
	if err != nil {
		return alone, nil, err
	}
	if back, err = ParseRendering(markdown); err != nil {
		return alone, nil, renderedNesting(block, err)
	}
	return alone, back, nil
}

// blockReadAlone is block as back, what alone (readAlone of block) reads back as, holds it: the
// block read back in block's place, nil where back holds another number of blocks than alone or
// another kind of block there.
func blockReadAlone(block, alone, back *Node) *Node {
	if len(back.Children) != len(alone.Children) {
		return nil
	}
	if read := back.Children[len(back.Children)-1]; read.Type == block.Type {
		return read
	}
	return nil
}

type readsBackAs string

func (reason readsBackAs) Error() string { return string(reason) }

func (readsBackAs) Unwrap() error { return ErrSchema }

func endOf(nodeType string) string {
	if nodeType == "doc" {
		return "the document's end"
	}
	return "the " + strings.ReplaceAll(nodeType, "_", " ") + "'s end"
}

// readAlone is the document a block is read in on its own. It follows a paragraph, as a block
// holding a match does, since at a document's start a `---` line opens front matter; front matter
// is read first, where it is written, and a footnote definition after a reference to it, since
// the parser reads a definition only when something refers to it.
func readAlone(block *Node) *Node {
	switch block.Type {
	case "frontmatter":
		return &Node{Type: "doc", Children: []*Node{block}}
	case "footnote_definition":
		reference := &Node{Type: "footnote_reference", Attrs: Attrs{Core: attrsOf[FootnoteAttrs](block.Attrs.Core)}}
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{reference}}, block}}
	default:
		lead := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Before."}}}
		return &Node{Type: "doc", Children: []*Node{lead, block}}
	}
}

// parseTableRows reads markdown as body rows of a table width cells wide, under a header it writes
// itself, and reports false when it is not table rows alone: the parse reads one table, which
// holds a row for each line of markdown that is not blank, and each of those lines holds a `|` the
// parse reads as a delimiter of its cells (rowsDelimited). A line without one, which the table
// reads as one more row, is the caller's paragraph, and the caller's block path inserts it. Whether
// a row is too wide is decided by the parse, as for a whole document (settleTables), so one row
// gets one answer on every write path; here that refusal is ErrTableWidth.
func parseTableRows(markdown string, width int, budget *WriteBudget) ([]*Node, bool, error) {
	if width == 0 {
		return nil, false, nil
	}
	// Blank lines at either end are no rows, and nothing else is trimmed.
	lines := strings.Split(markdown, "\n")
	blank := func(line string) bool { return strings.Trim(line, " \t\r") == "" }
	start, end := 0, len(markdown)
	for len(lines) > 0 && blank(lines[0]) {
		start += len(lines[0]) + 1
		lines = lines[1:]
	}
	for len(lines) > 0 && blank(lines[len(lines)-1]) {
		end -= len(lines[len(lines)-1]) + 1
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return nil, false, nil
	}

	// The parse reads the caller's rows under two header lines the caller never wrote, after the
	// blank lines skipped above, so it numbers its lines from the caller's: a refusal names the line
	// in the insert's own markdown. Those two lines are the server's, so they charge the write's
	// element budget nothing, and no refusal of its elements names one.
	header, err := syntheticTableHeader(width)
	if err != nil {
		return nil, false, err
	}
	firstLine := 1 + strings.Count(markdown[:start], "\n") - strings.Count(header, "\n")
	reading, err := readMarkdown(header+markdown[start:end]+"\n", readOptions{
		frontmatter: true, budget: budget, at: origin{line: firstLine, server: len(header)}, syntax: true,
	})
	// The parse opens with the header written above, so the table under it is the one document-level
	// table with nothing before it; any other is the fragment's own and keeps its own refusal.
	if wide := (wideRow{}); errors.As(err, &wide) && wide.firstBlock {
		return nil, true, fmt.Errorf("%w: got %d cells, table has %d", ErrTableWidth, wide.cells, wide.width)
	}
	if err != nil {
		return nil, false, err
	}
	ensureBlockIDs(reading.doc, mintBlockID)
	parsed := reading.doc
	if len(parsed.Children) != 1 || parsed.Children[0].Type != "table" {
		return nil, false, nil
	}
	rows := parsed.Children[0].Children[1:]
	if len(rows) != len(lines) || !rowsDelimited(reading.syntax) {
		return nil, false, nil
	}
	return rows, true, nil
}

// rowsDelimited reports whether each body row of the one table syntax holds a `|` the parser read
// as a delimiter of its cells (the row's cellDelimiters).
func rowsDelimited(syntax *SyntaxNode) bool {
	if syntax == nil || len(syntax.Children) != 1 || syntax.Children[0].Type != "table" {
		return false
	}
	rows := syntax.Children[0].Children
	for index := 1; index < len(rows); index++ {
		if rows[index].Data == nil || len(rows[index].Data.CellDelimiters) == 0 {
			return false
		}
	}
	return true
}

func syntheticTableHeader(width int) (string, error) {
	headers := make([]*Node, width)
	body := make([]*Node, width)
	for index := range headers {
		headers[index] = &Node{Type: "table_header", Children: []*Node{{
			Type: "paragraph", Children: []*Node{{Type: "text", Text: "header"}},
		}}}
		body[index] = &Node{Type: "table_cell", Children: []*Node{{
			Type: "paragraph", Children: []*Node{{Type: "text", Text: "row"}},
		}}}
	}
	rendered, err := Render(&Node{Type: "doc", Children: []*Node{{
		Type: "table", Children: []*Node{
			{Type: "table_header_row", Children: headers},
			{Type: "table_row", Children: body},
		},
	}}})
	if err != nil {
		return "", err
	}
	syntax, err := ReadSyntax(rendered)
	if err != nil {
		return "", err
	}
	if len(syntax.Children) != 1 || syntax.Children[0].Type != "table" || len(syntax.Children[0].Children) < 2 {
		return "", fmt.Errorf("pmdoc: synthetic table header read back as no table")
	}
	bodyStart := syntax.Children[0].Children[1].From
	if bodyStart <= 0 || bodyStart > len(rendered) {
		return "", fmt.Errorf("pmdoc: synthetic table header has no body row offset")
	}
	return rendered[:bodyStart], nil
}

// opensWithAParagraph reports whether this typed block's schema content begins with a paragraph,
// which the browser editor's own schema fills in when the markdown opens the block with another
// block: an `ask` written with a list first is read holding an empty paragraph ahead of it, since
// ProseMirror fills a node's content expression from its left (`paragraph+ bullet_list?`). A
// block whose content is `block+` takes what it is given, and so does one this build's manifest
// does not declare, whose content rule it does not know (typedBlock).
func opensWithAParagraph(name string) bool {
	typ, ok := typedBlock(name)
	if !ok {
		return false
	}
	return typ.Content == BlockContentParagraphs || typ.Content == BlockContentParagraphsOptionalBulletList
}

func appendInline(target *[]*Node, nodes []*Node) {
	for _, node := range nodes {
		if node.Type == "text" {
			appendText(target, node.Text, node.Marks)
			continue
		}
		*target = append(*target, node)
	}
}

func appendText(target *[]*Node, value string, marks []Mark) {
	node := textNode(value, marks)
	if node == nil {
		return
	}
	if len(*target) > 0 {
		last := (*target)[len(*target)-1]
		if last.Type == "text" && marksEqual(last.Marks, node.Marks) {
			last.Text += value
			return
		}
	}
	*target = append(*target, node)
}

func textNode(value string, marks []Mark) *Node {
	if value == "" {
		return nil
	}
	marks = append([]Mark(nil), marks...)
	sortMarks(marks)
	return &Node{Type: "text", Text: value, Marks: marks}
}

// joinTexts is nodes with each run of text nodes under the same marks written as one, as
// appendText joins them. A paragraph's lines are its pieces, so they are joined once, where adding
// each to the text before it copied that text again for every line.
func joinTexts(nodes []*Node) []*Node {
	out := nodes[:0]
	for index := 0; index < len(nodes); {
		node, end := nodes[index], index+1
		size := len(node.Text)
		if node.Type == "text" {
			for end < len(nodes) && nodes[end].Type == "text" && marksEqual(nodes[end].Marks, node.Marks) {
				size += len(nodes[end].Text)
				end++
			}
		}
		if end > index+1 {
			var text strings.Builder
			text.Grow(size)
			for _, piece := range nodes[index:end] {
				text.WriteString(piece.Text)
			}
			node = &Node{Type: "text", Text: text.String(), Marks: node.Marks}
		}
		out = append(out, node)
		index = end
	}
	return out
}
