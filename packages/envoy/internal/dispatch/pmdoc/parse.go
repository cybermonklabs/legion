package pmdoc

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/util"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var anchorAttribute = regexp.MustCompile(`([a-zA-Z0-9_-]+)="([^"]*)"`)

type markdownReader struct {
	md      goldmark.Markdown
	display bool
	stored  bool
	written bool
}

var blockReader = markdownReader{md: goldmark.New(
	goldmark.WithParser(parser.NewParser(
		parser.WithBlockParsers(blockParsers()...),
		parser.WithInlineParsers(inlineParsers(editorRules)...),
		parser.WithParagraphTransformers(util.Prioritized(linkReferenceDefinitions{parser.LinkReferenceParagraphTransformer}, 100)),
	)),
	goldmark.WithExtensions(linkify{}, lazyAwareTable{}, taskList{}, footnotes{}),
	goldmark.WithParserOptions(
		parser.WithBlockParsers(
			util.Prioritized(elementBlockCounter{}, -1),
			util.Prioritized(frontmatterAttempt{nestingGuard{BlockParser: &typedDirectiveParser{}}}, 950),
			util.Prioritized(&unsupportedDirectiveParser{}, 900),
			util.Prioritized(lineRecordingParagraph{parser.NewParagraphParser()}, 999),
		),
		parser.WithInlineParsers(util.Prioritized(elementInlineCounter{}, -1)),
	),
)}

var writtenReader = markdownReader{md: blockReader.md, written: true}

func blockParsers() []util.PrioritizedValue {
	parsers := parser.DefaultBlockParsers()
	listParser := reflect.TypeOf(parser.NewListParser())
	listItemParser := reflect.TypeOf(parser.NewListItemParser())
	setextParser := reflect.TypeOf(parser.NewSetextHeadingParser())
	fenceParser := reflect.TypeOf(parser.NewFencedCodeBlockParser())
	quoteParser := reflect.TypeOf(parser.NewBlockquoteParser())
	codeParser := reflect.TypeOf(parser.NewCodeBlockParser())
	htmlParser := reflect.TypeOf(parser.NewHTMLBlockParser())
	for index, prioritized := range parsers {
		block := prioritized.Value.(parser.BlockParser)
		switch reflect.TypeOf(block) {
		case listParser:
			parsers[index].Value = elementListGuard{frontmatterAttempt{tabIndented{endsContainers{emptyItemGuard{nestingGuard{BlockParser: block, withChild: true}}}, listMarkerStart}}}
		case listItemParser:
			parsers[index].Value = tabIndented{endsContainers{listItemColumns{block}}, listMarkerStart}
		case quoteParser:
			parsers[index].Value = frontmatterAttempt{tabIndented{endsContainers{nestingGuard{BlockParser: block}}, nil}}
		case setextParser:
			parsers[index].Value = tabIndented{underlineAfterTable{block}, setextUnderline}
		case fenceParser:
			parsers[index].Value = tabIndented{fenceClosure{block}, fenceStart}
		case codeParser:
			parsers[index].Value = tabIndented{codeColumns{block}, nil}
		case htmlParser:
			parsers[index].Value = tabIndented{declarationBlockParser{block}, nil}
		default:
			parsers[index].Value = tabIndented{block, nil}
		}
	}
	return parsers
}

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
// answers, for each of the tree's top-level children, the byte offset in markdown where the
// goldmark block it was converted from starts (startOf): a paragraph's first line, and every other
// block's recorded position, so a fenced code block starts at its opening fence. Front matter
// starts at 0. A child converted from no goldmark block (the empty paragraph of a document with no
// blocks), or from one that records no position, answers -1. Each offset counts markdown's own
// bytes, the U+0000 the parse reads as U+FFFD included (startsInMarkdown), so a caller cutting
// markdown at them cuts it where its blocks begin (itemblocks.Split).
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
	var starts []int
	doc, err := parseMarkdown(blockReader, markdown, fromStart, keepLeadingMark, true, "", NewWriteBudget(), func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		starts = startsInMarkdown(sourceStarts(doc, root, rest), offsets)
	})
	if err != nil {
		return nil, nil, err
	}
	EnsureBlockIDs(doc)
	return doc, starts, nil
}

// Outline is where a rendering's typed blocks and ATX headings stand (RenderingOutline). Each
// typed block is one the document holds, or a typed block holds at that level, with no list item,
// quote, footnote definition, table or other container between them and the document. Each
// heading is one the document or such a typed block holds, directly or inside a list, a quote or
// a footnote definition (OutlineHeading.ContainerEnd). Each offset counts markdown's own bytes,
// the byte order mark the parse drops ahead of the first line and the U+0000 it reads as U+FFFD
// included (markdownOffsets).
type Outline struct {
	Headings    []OutlineHeading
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
// its Outline: its headings and typed blocks as the parser places them. A list item's fenced code
// or typed block, whose closing line carries the item's indentation, so holds no heading after the
// item and closes none of the document's typed blocks. A caller reads a heading's level and title
// from its line, from its Start on. Markdown the parser refuses answers that refusal and no
// outline.
func RenderingOutline(markdown string) (Outline, error) {
	var outline Outline
	_, err := parseMarkdown(blockReader, markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), func(_ *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets) {
		outline = outlineOf(root, source, rest, offsets)
	})
	if err != nil {
		return Outline{}, err
	}
	return outline, nil
}

func parseStamped(markdown string, leading leadingMark, budget *WriteBudget) (*Node, error) {
	return parseStampedAt(markdown, fromStart, leading, budget, mintBlockID)
}

func parseStampedAt(markdown string, at origin, leading leadingMark, budget *WriteBudget, mint func() string) (*Node, error) {
	doc, err := parseMarkdown(blockReader, markdown, at, leading, true, "", budget, nil)
	if err != nil {
		return nil, err
	}
	ensureBlockIDs(doc, mint)
	return doc, nil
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
	doc, err := parseForWrite(markdown, live, NewWriteBudget())
	if err != nil {
		return nil, WrittenReadBack{}, err
	}
	return withWrittenReadBack(doc)
}

// ParseWrittenAsReplacement is ParseWritten of markdown as the most permissive replacement of a
// whole document parses it: one whose live document holds every block id the markdown names on
// two blocks, every element in it this build cannot create yet and every `minutes` count outside
// the bound on its block, so that it makes no refusal of a repeated id (RepeatedBlockID), of an
// element this build cannot create (refuseUncreatable) or of such a count (refuseSetMinutes),
// which ParseWritten over no live document makes. It is the parse a replacement makes when its
// live document holds the same, and every refusal it makes is one every replacement of a whole
// document makes too, the refusal of a `minutes` value no write's grammar takes among them
// (writtenReader). Every other step is ParseWritten's, as a replacement makes it: the write
// budget, the schema, the ids, where a block id named twice stays on its first block and each
// later block naming it is minted another (EnsureBlockIDs), and the read-back. The live document
// it stands for is no document in particular, so it carries no id onto a block the markdown leaves
// unchanged (carryBlockIDs), and a block naming none is minted one, as a new document's is.
func ParseWrittenAsReplacement(markdown string) (*Node, WrittenReadBack, error) {
	doc, err := parseMarkdown(writtenReader, LineFeeds(markdown), fromStart, dropLeadingMark, true, "", NewWriteBudget(), nil)
	if err != nil {
		return nil, WrittenReadBack{}, err
	}
	EnsureBlockIDs(doc)
	return withWrittenReadBack(doc)
}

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
	return parseForWriteHolding(markdown, nil, nil, opensDocument, "", keepLeadingMark, budget)
}

// ParseFragmentHolding is ParseFragment of markdown written into live - an insert, a replace's
// `with`, an accepted suggestion - which carries none of live's block IDs into the fragment. An
// element live already holds need not be creatable by this build, as an upload of the whole
// document over live may keep it; a `minutes` value outside the bound of an attribute this build
// creates is still refused where the fragment sets or changes it (refuseUncreatable).
func ParseFragmentHolding(markdown string, opensDocument bool, budget *WriteBudget, live *Node) (*Node, error) {
	return parseForWriteHolding(markdown, nil, live, opensDocument, "", keepLeadingMark, budget)
}

// ParseFragmentInto parses markdown a caller writes inside a block of type parent of live, as
// ParseFragmentHolding parses one written between a document's blocks: after that block's last
// child (InsertInto), or anywhere among its children, beside the child an insert is anchored on
// (ValidDocument.BlockBoundary). Its blocks are read as that block's children rather than a
// document's, so a block of a type whose parents name parent - a reading in a decision or an ask
// (TypedContent) - is read where it is written, as it is nowhere at a document's level. A block's
// children hold no front matter, so none is read. It carries none of live's block IDs, and an
// element live already holds need not be creatable by this build, though a `minutes` value
// outside the bound of an attribute this build creates is refused where the fragment sets or
// changes it (refuseUncreatable). The tree is a document holding those blocks, as ParseFragment's
// is; whether they may stand where they land is judged against the children the block holds
// already, by InsertInto, and for the anchored insert by docs' insertDoesNotFit.
func ParseFragmentInto(markdown, parent string, budget *WriteBudget, live *Node) (*Node, error) {
	return parseForWriteHolding(markdown, nil, live, false, parent, keepLeadingMark, budget)
}

func parseForWrite(markdown string, live *Node, budget *WriteBudget) (*Node, error) {
	return parseForWriteHolding(markdown, live, live, true, "", dropLeadingMark, budget)
}

func parseForWriteHolding(markdown string, live, held *Node, readFrontmatter bool, within string, leading leadingMark, budget *WriteBudget) (*Node, error) {
	doc, err := parseMarkdown(writtenReader, LineFeeds(markdown), fromStart, leading, readFrontmatter, within, budget, nil)
	if err != nil {
		return nil, err
	}
	if err := writtenContentError(doc); err != nil {
		return nil, err
	}
	if err := RepeatedBlockID(live, doc, doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSchema, err)
	}
	refuse := refuseUncreatable
	if live != held {
		refuse = refuseUncreatableFragment
	}
	if err := refuse([]*Node{doc}, func() *Node { return held }); err != nil {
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

func parseUnstamped(markdown string, budget *WriteBudget) (*Node, error) {
	return parseMarkdown(blockReader, markdown, fromStart, dropLeadingMark, true, "", budget, nil)
}

type leadingMark int

const (
	keepLeadingMark leadingMark = iota
	dropLeadingMark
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
// reference (`&#xFEFF;`, which the renderer writes at a rendering's first byte) would read as the
// character too, but as punctuation to the flanking rules, so `_a_` after it would open emphasis
// the text does not. The line feed moves every offset and line number the read takes one on, so
// a caller reads none of them from it: a tree, a quote's matches, a block's words. A piece that
// does not start with the mark is answered as it came, uncopied.
func PieceMarkdown(piece string) string {
	if strings.HasPrefix(piece, text.ByteOrderMark) {
		return "\n" + piece
	}
	return piece
}

func parseMarkdown(
	reader markdownReader, markdown string, at origin, leading leadingMark, readFrontmatter bool, within string, budget *WriteBudget,
	read func(doc *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets),
) (*Node, error) {
	unmarked, mark := markdown, 0
	if leading == dropLeadingMark {
		unmarked, mark = text.WithoutLeadingMark(markdown)
	}
	replaced := nulAsReplacement(unmarked)
	offsets := markdownOffsets{mark: mark}
	if read != nil && len(replaced) != len(unmarked) {
		offsets.nuls = replacementsIn(unmarked)
	}
	source := []byte(replaced)
	if !loneCRsAsLineFeeds(source) {
		return parseMarkdownSource(reader, source, at, readFrontmatter, within, budget, offsets, read)
	}
	before := *budget
	doc, err := parseMarkdownSource(reader, source, at, readFrontmatter, within, budget, offsets, read)
	if err == nil {
		return doc, nil
	}
	spent := *budget
	*budget = before
	if legacy, legacyErr := parseMarkdownSource(reader, []byte(replaced), at, readFrontmatter, within, budget, offsets, read); legacyErr == nil {
		return legacy, nil
	}
	*budget = spent
	return nil, err
}

func parseMarkdownSource(
	reader markdownReader, source []byte, at origin, readFrontmatter bool, within string, budget *WriteBudget,
	offsets markdownOffsets, read func(doc *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets),
) (doc *Node, err error) {
	defer recoverPanic(&doc, &err, "reading markdown")
	var front *Node
	unclosedFrontmatter := false
	rest := 0
	if readFrontmatter {
		front, rest, unclosedFrontmatter = parseFrontmatterBlock(source)
		at.line += bytes.Count(source[:rest], []byte("\n"))
		at.server = max(0, at.server-rest)
		source = source[rest:]
	}
	root, err := reader.parse(source, unclosedFrontmatter, budget, at)
	if nesting := (nestingError{}); errors.As(err, &nesting) {
		nesting.line += at.line - 1
		return nil, nesting
	}
	if err != nil {
		return nil, err
	}
	if err := browserListSpacing(root, source); err != nil {
		return nil, err
	}
	doc, err = convert(root, source, at.line, footnoteLabels(root))
	if err != nil {
		return nil, err
	}
	if front != nil {
		doc.Children = append([]*Node{front}, doc.Children...)
	}
	if len(doc.Children) == 0 {
		doc.Children = []*Node{{Type: "paragraph"}}
	}
	sortNodeMarks(doc)
	if err := validateWithin(doc, within); err != nil {
		return nil, err
	}
	if read != nil {
		read(doc, root, source, rest, offsets)
	}
	return doc, nil
}

func sourceStarts(doc *Node, root ast.Node, offset int) []int {
	starts := make([]int, len(doc.Children))
	index := 0
	if offset > 0 {
		index = 1
	}
	for block := root.FirstChild(); index < len(starts); index++ {
		starts[index] = -1
		if block == nil {
			continue
		}
		if start := sourceStart(block); start >= 0 {
			starts[index] = offset + start
		}
		block = block.NextSibling()
	}
	return starts
}

func outlineOf(root ast.Node, source []byte, rest int, offsets markdownOffsets) Outline {
	var outline Outline
	addHeading := func(start, within, containerEnd int) {
		outline.Headings = append(outline.Headings, OutlineHeading{
			LineStart: rest + lineStart(source, start), Start: rest + start, Within: within, ContainerEnd: containerEnd,
		})
	}
	var held func(node ast.Node, within, containerEnd int)
	held = func(node ast.Node, within, containerEnd int) {
		for child := node.FirstChild(); child != nil; child = child.NextSibling() {
			if _, heading := child.(*ast.Heading); heading {
				if start := sourceStart(child); start >= 0 && opensATXHeading(source[start:]) {
					addHeading(start, within, rest+containerEnd)
				}
			} else if first := child.FirstChild(); first != nil && first.Type() == ast.TypeBlock {
				held(child, within, containerEnd)
			}
		}
	}
	var walk func(parent ast.Node, within, last int)
	walk = func(parent ast.Node, within, last int) {
		for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
			start := sourceStart(child)
			if start < 0 {
				continue
			}
			switch block := child.(type) {
			case *ast.Heading:
				if opensATXHeading(source[start:]) {
					addHeading(start, within, -1)
				}
			case *typedDirective:
				closer, end := last, rest+len(source)
				switch {
				case block.Closed:
					closer, end = block.closer, rest+block.end
				case within >= 0:
					end = outline.TypedBlocks[within].End
				}
				outline.TypedBlocks = append(outline.TypedBlocks, OutlineTypedBlock{Start: rest + lineStart(source, start), End: end, Within: within})
				walk(block, len(outline.TypedBlocks)-1, closer)
			case *ast.List, *ast.Blockquote, *extensionast.Footnote:
				containerEnd := last
				for next := child.NextSibling(); next != nil; next = next.NextSibling() {
					if at := sourceStart(next); at >= 0 {
						containerEnd = lineStart(source, at)
						break
					}
				}
				containerEnd = start + len(bytes.TrimRight(source[start:containerEnd], "\n"))
				held(child, within, containerEnd)
			}
		}
	}
	walk(root, -1, len(source))
	if !offsets.moves() {
		return outline
	}
	for index := range outline.Headings {
		heading := &outline.Headings[index]
		offsets.inMarkdown(&heading.LineStart)
		offsets.inMarkdown(&heading.Start)
		offsets.inMarkdown(&heading.ContainerEnd)
	}
	for index := range outline.TypedBlocks {
		block := &outline.TypedBlocks[index]
		offsets.inMarkdown(&block.Start)
		offsets.inMarkdown(&block.End)
	}
	return outline
}

func opensATXHeading(text []byte) bool {
	marker := 0
	for marker < len(text) && text[marker] == '#' {
		marker++
	}
	return marker >= 1 && marker <= 6 && (marker == len(text) || util.IsSpace(text[marker]))
}

func startsInMarkdown(starts []int, offsets markdownOffsets) []int {
	if offsets.moves() {
		for index := range starts {
			offsets.inMarkdown(&starts[index])
		}
	}
	return starts
}

type markdownOffsets struct {
	mark int
	nuls nulReplacements
}

func (offsets markdownOffsets) moves() bool {
	return offsets.mark > 0 || len(offsets.nuls) > 0
}

func (offsets markdownOffsets) inMarkdown(offset *int) {
	if *offset >= 0 {
		offsets.nuls.inMarkdown(offset)
		*offset += offsets.mark
	}
}

type nulReplacements []int

func replacementsIn(markdown string) nulReplacements {
	var replacements nulReplacements
	for index := range len(markdown) {
		if markdown[index] == 0 {
			replacements = append(replacements, index+2*len(replacements))
		}
	}
	return replacements
}

func (replacements nulReplacements) inMarkdown(offset *int) {
	if *offset >= 0 {
		earlier, _ := slices.BinarySearch(replacements, *offset)
		*offset -= 2 * earlier
	}
}

func sourceStart(block ast.Node) int {
	if (isParagraph(block) || block.Pos() < 0) && block.Lines().Len() == 0 {
		return -1
	}
	return startOf(block)
}

func inlineParserOptions(rules delimiterRules) []parser.Option {
	return []parser.Option{
		parser.WithBlockParsers(
			util.Prioritized(elementBlockCounter{}, -1),
			util.Prioritized(lineRecordingParagraph{parser.NewParagraphParser()}, 1000),
		),
		parser.WithInlineParsers(inlineParsers(rules)...),
		parser.WithInlineParsers(
			util.Prioritized(elementInlineCounter{}, -1),
		),
		parser.WithInlineParsers(linkifyParsers()...),
	}
}

type inlineReader struct {
	run, withDefinitions parser.Parser
}

func newInlineReader(rules delimiterRules) inlineReader {
	return inlineReader{
		run:             parser.NewParser(inlineParserOptions(rules)...),
		withDefinitions: parser.NewParser(append(inlineParserOptions(rules), footnoteParserOptions()...)...),
	}
}

var inlineMarkdown, storedMarkdown, flankingMarkdown = newInlineReader(editorRules), newInlineReader(storedRules), newInlineReader(flankingRules)

func parseInlineWithDefinitions(markdown string, labels []string, reader inlineReader) (nodes []*Node, diverged bool, err error) {
	context := parser.NewContext()
	if len(labels) == 0 {
		nodes, err = readInline(markdown, reader.run, context, nil)
		return nodes, context.Get(flankingDivergenceKey) != nil, err
	}
	source := []byte(WithStandInDefinitions(markdown, labels))
	root, err := parseSource(reader.withDefinitions, source, context)
	diverged = context.Get(flankingDivergenceKey) != nil
	if err != nil {
		return nil, diverged, err
	}
	first, ok := root.FirstChild().(*ast.Paragraph)
	if !ok {
		return nil, diverged, fmt.Errorf("%w: inline markdown does not read as a paragraph", ErrSchema)
	}
	paragraph, err := convert(first, source, 1, footnoteLabels(root))
	if err != nil {
		return nil, diverged, err
	}
	sortNodeMarks(paragraph)
	return paragraph.Children, diverged, nil
}

func referencedLabels(nodes []*Node) []string {
	var labels []string
	for _, node := range nodes {
		if node.Type != "footnote_reference" {
			continue
		}
		if label, ok := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Get(); ok && !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	return labels
}

// ParseInline converts one textblock's worth of inline markdown into inline nodes, spending
// budget, its caller write's, on the elements it makes. Markdown that forms more than one
// paragraph, or holds text after its paragraph's last line, is ErrSchema. Every U+0000 in it is
// read as U+FFFD, as it is in a document's markdown (readInline, parseUnstamped).
func ParseInline(markdown string, budget *WriteBudget) (nodes []*Node, err error) {
	if nodes, err = readInline(markdown, inlineMarkdown.run, parser.NewContext(), budget); err != nil {
		return nil, err
	}
	if err := refuseUncreatableFragment(nodes, nil); err != nil {
		return nil, err
	}
	return nodes, nil
}

func readInline(markdown string, inline parser.Parser, context parser.Context, budget *WriteBudget) (nodes []*Node, err error) {
	defer recoverPanic(&nodes, &err, "reading inline markdown")
	source := []byte(nulAsReplacement(LineFeeds(markdown)))
	var count *parseCount
	if budget != nil {
		context.Set(writeBudgetKey, budget)
		count = budget.elements.countParse(context, 0)
	}
	root, err := parseSource(inline, source, context)
	if err != nil {
		return nil, err
	}
	dropHTMLFlowLines(root)
	count.weigh(root, source)
	if refusal := count.refusal(source, 1); refusal != nil {
		return nil, refusal
	}
	if root.ChildCount() > 1 {
		return nil, fmt.Errorf("%w: inline markdown forms %d paragraphs", ErrSchema, root.ChildCount())
	}
	if root.ChildCount() == 0 {
		return nil, nil
	}
	if dropped := textOutside(root.FirstChild(), source); dropped != "" {
		return nil, fmt.Errorf("%w: inline markdown holds text outside its paragraph, %q, which would be lost", ErrSchema, dropped)
	}
	paragraph, err := convert(root.FirstChild(), source, 1, nil)
	if err != nil {
		return nil, err
	}
	sortNodeMarks(paragraph)
	return paragraph.Children, nil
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

func textOutside(paragraph ast.Node, source []byte) string {
	lines := paragraph.Lines()
	rest := strings.TrimSpace(string(source[lines.At(lines.Len()-1).Stop:]))
	if end := strings.IndexByte(rest, '\n'); end >= 0 {
		rest = strings.TrimSpace(rest[:end])
	}
	return rest
}

func parseTableRows(markdown string, width int, budget *WriteBudget) ([]*Node, bool, error) {
	if width == 0 {
		return nil, false, nil
	}
	lines := strings.Split(markdown, "\n")
	blank := func(line string) bool { return strings.Trim(line, rowSpace) == "" }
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
	for _, line := range lines {
		cells, ok := tableRowCells(line)
		if !ok || tableDelimiterRow(cells) {
			return nil, false, nil
		}
	}

	header := syntheticTableHeader(width)
	firstLine := 1 + strings.Count(markdown[:start], "\n") - strings.Count(header, "\n")
	parsed, err := parseStampedAt(header+markdown[start:end]+"\n", origin{line: firstLine, server: len(header)}, keepLeadingMark, budget, mintBlockID)
	if wide := (wideRow{}); errors.As(err, &wide) && wide.firstBlock {
		return nil, true, fmt.Errorf("%w: got %d cells, table has %d", ErrTableWidth, wide.cells, wide.width)
	}
	if err != nil {
		return nil, false, err
	}
	if len(parsed.Children) != 1 || parsed.Children[0].Type != "table" {
		return nil, false, nil
	}
	rows := parsed.Children[0].Children[1:]
	if len(rows) != len(lines) {
		return nil, false, nil
	}
	return rows, true, nil
}

func syntheticTableHeader(width int) string {
	headers := make([]string, width)
	delimiters := make([]string, width)
	for index := range headers {
		headers[index] = "header"
		delimiters[index] = "---"
	}
	return "| " + strings.Join(headers, " | ") + " |\n| " + strings.Join(delimiters, " | ") + " |\n"
}

const rowSpace = " \t\n\r"

func tableRowCells(line string) ([]string, bool) {
	line = strings.Trim(line, rowSpace)
	if line == "" {
		return nil, false
	}

	cells := make([]string, 0, 2)
	var cell strings.Builder
	separatorCount := 0
	endsWithSeparator := false
	for index, char := range line {
		if char == '|' && !escapedByBackslashes(line, index) {
			cells = append(cells, cell.String())
			cell.Reset()
			separatorCount++
			endsWithSeparator = true
			continue
		}
		cell.WriteRune(char)
		endsWithSeparator = false
	}
	cells = append(cells, cell.String())
	if separatorCount == 0 {
		return nil, false
	}
	if line[0] == '|' {
		cells = cells[1:]
	}
	if endsWithSeparator {
		cells = cells[:len(cells)-1]
	}
	if len(cells) == 0 {
		return nil, false
	}
	return cells, true
}

func tableDelimiterRow(cells []string) bool {
	for _, cell := range cells {
		value := strings.Trim(cell, rowSpace)
		value = strings.TrimPrefix(value, ":")
		value = strings.TrimSuffix(value, ":")
		if len(value) < 3 || strings.Trim(value, "-") != "" {
			return false
		}
	}
	return true
}

func footnoteLabels(root ast.Node) map[int]string {
	labels := make(map[int]string)
	var walk func(ast.Node)
	walk = func(node ast.Node) {
		if definition, ok := node.(*extensionast.Footnote); ok && definition.Index > 0 {
			labels[definition.Index] = string(definition.Ref)
		}
		for child := node.FirstChild(); child != nil; child = child.NextSibling() {
			walk(child)
		}
	}
	walk(root)
	return labels
}

func convert(node ast.Node, source []byte, firstLine int, footnotes map[int]string) (*Node, error) {
	if err := refuseBlocks(node, source, firstLine); err != nil {
		return nil, err
	}
	return parseBlock(node, source, footnotes, 0)
}

func parseBlock(node ast.Node, source []byte, footnotes map[int]string, depth int) (*Node, error) {
	if err := treeDepthError(depth); err != nil {
		return nil, err
	}
	switch current := node.(type) {
	case *ast.Document:
		children, err := parseBlocks(current, source, footnotes, depth)
		if err != nil {
			return nil, err
		}
		return &Node{Type: blockType(current), Children: children}, nil
	case *ast.Paragraph:
		children, err := parseInline(current, source, nil, footnotes)
		if err != nil {
			return nil, err
		}
		return &Node{Type: blockType(current), Children: children}, nil
	case *ast.TextBlock:
		children, err := parseInline(current, source, nil, footnotes)
		if err != nil {
			return nil, err
		}
		return &Node{Type: blockType(current), Children: children}, nil
	case *ast.Heading:
		children, err := parseInline(current, source, nil, footnotes)
		if err != nil {
			return nil, err
		}
		return &Node{Type: blockType(current), Attrs: Attrs{Core: HeadingAttrs{Level: Some(float64(current.Level)), ID: Some("")}}, Children: children}, nil
	case *ast.Blockquote:
		children, err := parseBlocks(current, source, footnotes, depth)
		if err != nil {
			return nil, err
		}
		return &Node{Type: blockType(current), Children: emptyParagraphFirst(children, false)}, nil
	case *ast.List:
		return parseList(current, source, footnotes, depth)
	case *ast.ListItem:
		return parseListItem(current, source, footnotes, depth)
	case *ast.FencedCodeBlock:
		language := string(current.Language(source))
		value := Null[string]()
		if language != "" {
			value = Some(language)
		}
		return &Node{
			Type:     blockType(current),
			Attrs:    Attrs{Core: CodeBlockAttrs{Language: value}},
			Children: fencedCodeText(current, source),
		}, nil
	case *ast.CodeBlock:
		return &Node{
			Type:     blockType(current),
			Attrs:    Attrs{Core: CodeBlockAttrs{Language: Null[string]()}},
			Children: codeBlockText(current.Lines(), source),
		}, nil
	case *ast.ThematicBreak:
		return &Node{Type: blockType(current)}, nil
	case *extensionast.Footnote:
		children, err := parseBlocks(current, source, footnotes, depth)
		if err != nil {
			return nil, err
		}
		return &Node{Type: blockType(current), Attrs: Attrs{Core: FootnoteAttrs{Label: Some(decodeMarkdownText(current.Ref))}}, Children: emptyParagraphFirst(children, false)}, nil
	case *typedDirective:
		return parseTypedDirective(current, source, footnotes, depth)
	case *extensionast.Table:
		return parseTable(current, source, footnotes)
	case *displayText:
		return &Node{Type: "paragraph", Children: displayLiteral(current.text)}, nil
	case *displayHTML:
		return &Node{Type: "paragraph", Children: []*Node{{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(current.value)}}}}}, nil
	default:
		panic(fmt.Sprintf("conversion reached a %s block, which refuseBlocks passed and parseBlock does not convert (convertedBlocks)", node.Kind()))
	}
}

func blockType(block ast.Node) string {
	switch current := block.(type) {
	case *ast.Document:
		return "doc"
	case *ast.Paragraph, *ast.TextBlock:
		return "paragraph"
	case *ast.Heading:
		return "heading"
	case *ast.Blockquote:
		return "blockquote"
	case *ast.List:
		if current.IsOrdered() {
			return "ordered_list"
		}
		return "bullet_list"
	case *ast.ListItem:
		return "list_item"
	case *ast.FencedCodeBlock, *ast.CodeBlock:
		return "code_block"
	case *ast.ThematicBreak:
		return "hr"
	case *extensionast.Footnote:
		return "footnote_definition"
	case *extensionast.Table:
		return "table"
	case *typedDirective:
		return current.Name
	}
	return block.Kind().String()
}

func parseBlocks(parent ast.Node, source []byte, footnotes map[int]string, depth int) ([]*Node, error) {
	children := make([]*Node, 0, parent.ChildCount())
	for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
		parsed, err := parseBlock(child, source, footnotes, depth+1)
		if err != nil {
			return nil, err
		}

		children = append(children, parsed)
	}
	return children, nil
}

func parseTypedDirective(directive *typedDirective, source []byte, footnotes map[int]string, depth int) (*Node, error) {
	children, err := parseBlocks(directive, source, footnotes, depth)
	if err != nil {
		return nil, err
	}
	_, fill := directive.Attribute(displayFillAttr)
	opensAdmitted := len(children) > 0 && AdmitsAfterContent(directive.Name, children[0].Type)
	return &Node{
		Type:     directive.Name,
		Attrs:    directive.values,
		Children: emptyParagraphFirst(children, fill || opensAdmitted || opensWithAParagraph(directive.Name)),
	}, nil
}

func opensWithAParagraph(name string) bool {
	typ, ok := typedBlock(name)
	if !ok {
		return false
	}
	return typ.Content == BlockContentParagraphs || typ.Content == BlockContentParagraphsOptionalBulletList
}

func parseList(list *ast.List, source []byte, footnotes map[int]string, depth int) (*Node, error) {
	browserSpread, browser := list.Attribute(browserSpreadAttr)
	spread := Some(!list.IsTight)
	if browser {
		spread = Some(browserSpread.(bool))
	}
	children := make([]*Node, 0, list.ChildCount())
	for child := list.FirstChild(); child != nil; child = child.NextSibling() {
		item, ok := child.(*ast.ListItem)
		if !ok {
			panic(fmt.Sprintf("conversion reached a list holding a %s block, which parseList does not convert", child.Kind()))
		}
		parsed, err := parseListItem(item, source, footnotes, depth+1)
		if err != nil {
			return nil, err
		}
		itemSpread := Some(!list.IsTight && item.ChildCount() > 1)
		if browser {
			if value, ok := item.Attribute(browserSpreadAttr); ok {
				itemSpread = Some(value.(bool))
			} else {
				itemSpread = Null[bool]()
			}
		} else if itemSpread.Value() {
			spread = Some(false)
		}
		setListSpread(parsed, itemSpread)
		children = append(children, parsed)
	}
	var core CoreAttrs = BulletListAttrs{Spread: spread}
	if list.IsOrdered() {
		core = OrderedListAttrs{Order: Some(float64(list.Start)), Spread: spread}
	}
	return &Node{Type: blockType(list), Attrs: Attrs{Core: core}, Children: children}, nil
}

func parseListItem(item *ast.ListItem, source []byte, footnotes map[int]string, depth int) (*Node, error) {
	attrs := tightListItemCore
	if checkbox := taskCheckbox(item); checkbox != nil {
		attrs.Checked = Some(checkbox.IsChecked)
	}
	children, err := parseBlocks(item, source, footnotes, depth)
	if err != nil {
		return nil, err
	}
	return &Node{Type: blockType(item), Attrs: Attrs{Core: attrs}, Children: emptyParagraphFirst(children, true)}, nil
}

func emptyParagraphFirst(children []*Node, firstParagraph bool) []*Node {
	if len(children) == 0 || firstParagraph && children[0].Type != "paragraph" {
		return append([]*Node{{Type: "paragraph"}}, children...)
	}
	return children
}

func parseTable(table *extensionast.Table, source []byte, footnotes map[int]string) (*Node, error) {
	children := make([]*Node, 0, table.ChildCount())
	for child := table.FirstChild(); child != nil; child = child.NextSibling() {
		switch row := child.(type) {
		case *extensionast.TableHeader:
			parsed, err := parseTableRow(row, true, source, footnotes)
			if err != nil {
				return nil, err
			}
			children = append(children, parsed)
		case *extensionast.TableRow:
			parsed, err := parseTableRow(row, false, source, footnotes)
			if err != nil {
				return nil, err
			}
			children = append(children, parsed)
		default:
			panic(fmt.Sprintf("conversion reached a table holding a %s block, which parseTable does not convert", child.Kind()))
		}
	}
	if len(children) == 1 {
		children = append(children, &Node{Type: "table_row"})
	}
	return &Node{Type: blockType(table), Children: children}, nil
}

func parseTableRow(row ast.Node, header bool, source []byte, footnotes map[int]string) (*Node, error) {
	nodeType := "table_row"
	cellType := "table_cell"
	if header {
		nodeType = "table_header_row"
		cellType = "table_header"
	}
	columns := row.Parent().(*extensionast.Table).Alignments
	children := make([]*Node, 0, row.ChildCount())
	index := 0
	for child := row.FirstChild(); child != nil; child, index = child.NextSibling(), index+1 {
		cell, ok := child.(*extensionast.TableCell)
		if !ok {
			panic(fmt.Sprintf("conversion reached a table row holding a %s block, which parseTableRow does not convert", child.Kind()))
		}
		content, err := parseInline(cell, source, nil, footnotes)
		if err != nil {
			return nil, err
		}
		alignment := Null[string]()
		if column := columns[index]; column != extensionast.AlignNone {
			alignment = Some(column.String())
		}
		children = append(children, &Node{
			Type:  cellType,
			Attrs: tableCellAttrs(alignment),
			Children: []*Node{{
				Type:     "paragraph",
				Children: content,
			}},
		})
	}
	return &Node{Type: nodeType, Children: children}, nil
}

func parseImage(image *ast.Image, source []byte, footnotes map[int]string) (*Node, error) {
	alt, err := parseInline(image, source, nil, footnotes)
	if err != nil {
		return nil, err
	}
	var text strings.Builder
	for _, child := range alt {
		switch child.Type {
		case "text":
			text.WriteString(child.Text)
		case "image":
			text.WriteString(attrsOf[ImageAttrs](child.Attrs.Core).Alt.Value())
		case "html":
			text.WriteString(attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value())
		}
	}
	return &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{
		Src:   Some(decodeMarkdownText(image.Destination)),
		Alt:   Some(text.String()),
		Title: titleOrNil(image.Title),
	}}}, nil
}

func parseInline(parent ast.Node, source []byte, initial []Mark, footnotes map[int]string) ([]*Node, error) {
	children, _, err := parseInlineMarks(parent, source, initial, footnotes)
	return children, err
}

func parseInlineMarks(parent ast.Node, source []byte, initial []Mark, footnotes map[int]string) (children []*Node, ended []Mark, err error) {
	trimLineSuffixes(parent, source)
	active := append([]Mark(nil), initial...)
	within := func(node ast.Node, marks ...Mark) ([]*Node, error) {
		next := append([]Mark(nil), active...)
		for _, mark := range marks {
			if !containsSameMark(active, mark) {
				next = append(next, mark)
			}
		}
		content, inner, err := parseInlineMarks(node, source, next, footnotes)
		if err != nil {
			return nil, err
		}
		for _, mark := range marks {
			if containsSameMark(active, mark) {
				active = withoutSameMark(active, mark)
				ended = append(ended, mark)
			}
		}
		for _, mark := range inner {
			if !containsSameMark(marks, mark) && containsSameMark(active, mark) {
				active = withoutSameMark(active, mark)
				ended = append(ended, mark)
			}
		}
		return content, nil
	}
	for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
		switch current := child.(type) {
		case *ast.Text:
			raw := current.Value(source)
			hard, soft := current.HardLineBreak(), current.SoftLineBreak()
			if hard || soft {
				if _, run, backslash := lineSuffix(current, source); backslash {
					raw = bytes.TrimSuffix(raw, []byte("  "))
				} else {
					hard = len(run) >= 2 && !strings.Contains(run, "\t")
					soft = !hard
				}
			}
			children = appendTextPiece(children, parseTextValue(current, raw, active), active)
			if hard {
				children = append(children, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}})
			}
			if soft {
				if insideImage(current) {
					children = appendTextPiece(children, "\n", active)
				} else {
					children = appendTextPiece(children, " ", active)
				}
			}
		case *ast.String:
			children = appendTextPiece(children, parseTextValue(current, current.Value, active), active)
		case *ast.Emphasis:
			var marks []Mark
			if current.Level >= 2 {
				marks = append(marks, Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}})
			}
			if current.Level%2 == 1 {
				marks = append(marks, Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("*")}}})
			}
			content, err := within(current, marks...)
			if err != nil {
				return nil, nil, err
			}
			children = append(children, content...)
		case *ast.CodeSpan:
			if value, ok := multilineCodeSpanText(current, source); ok {
				children = appendTextPiece(children, value, append(append([]Mark(nil), active...), Mark{Type: "inlineCode"}))
				continue
			}
			content, err := within(current, Mark{Type: "inlineCode"})
			if err != nil {
				return nil, nil, err
			}
			children = append(children, content...)
		case *ast.Link:
			href := decodeMarkdownText(current.Destination)
			content, err := within(current, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: titleOrNil(current.Title)}}})
			if err != nil {
				return nil, nil, err
			}
			children = append(children, content...)
		case *ast.AutoLink:
			label, href := autolinkText(current, source)
			link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: Null[string]()}}}
			children = appendTextPiece(children, label, append(withoutMark(slices.Clone(active), "link"), link))
		case *extensionast.Strikethrough:
			content, err := within(current, Mark{Type: "strike_through"})
			if err != nil {
				return nil, nil, err
			}
			children = append(children, content...)
		case *extensionast.TaskCheckBox:
			continue
		case *ast.Image:
			image, err := parseImage(current, source, footnotes)
			if err != nil {
				return nil, nil, err
			}
			children = append(children, image)
		case *extensionast.FootnoteLink:
			definitionLabel, ok := footnotes[current.Index]
			if !ok {
				return nil, nil, fmt.Errorf("%w: footnote reference %d has no definition", ErrSchema, current.Index)
			}
			label := definitionLabel
			if written, set := current.AttributeString(string(referenceLabelAttr)); set {
				label = written.(string)
			}
			decoded := decodeMarkdownText([]byte(label))
			if definition := decodeMarkdownText([]byte(definitionLabel)); FootnoteLabelKey(decoded) != FootnoteLabelKey(definition) {
				return nil, nil, fmt.Errorf("%w: footnote reference %q matches its definition %q only as written, before their character references are decoded, which the document's markdown cannot keep", ErrSchema, decoded, definition)
			}
			children = append(children, &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(decoded)}}})
		case *ast.RawHTML:
			value := segmentsText(current.Segments, source)
			if !insideImage(current) {
				if strings.EqualFold(strings.TrimSpace(value), "</span>") {
					var removed bool
					active, removed = closeAnchorMark(active)
					if removed {
						continue
					}
				}
				if anchor, ok := parseAnchorMark(value); ok {
					active = append(active, anchor)
					continue
				}
			}
			children = append(children, &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}})
		default:
			return nil, nil, fmt.Errorf("%w: unsupported markdown inline %s", ErrSchema, child.Kind())
		}
	}
	return joinTexts(children), ended, nil
}

func parseTextValue(node ast.Node, value []byte, marks []Mark) string {
	for _, mark := range marks {
		if mark.Type == "inlineCode" {
			return string(value)
		}
	}
	if text, ok := node.(*ast.Text); ok && text.IsRaw() {
		return string(value)
	}
	decoded := decodeMarkdownText(value)
	if strings.IndexByte(decoded, '\n') < 0 || insideImage(node) {
		return decoded
	}
	return strings.ReplaceAll(decoded, "\n", " ")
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

func appendTextPiece(nodes []*Node, value string, marks []Mark) []*Node {
	if node := textNode(value, marks); node != nil {
		return append(nodes, node)
	}
	return nodes
}

func textNode(value string, marks []Mark) *Node {
	if value == "" {
		return nil
	}
	marks = append([]Mark(nil), marks...)
	sortMarks(marks)
	return &Node{Type: "text", Text: value, Marks: marks}
}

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

func titleOrNil(title []byte) Attr[string] {
	if len(title) == 0 {
		return Null[string]()
	}
	return Some(decodeMarkdownText(title))
}

func parseAnchorMark(value string) (Mark, bool) {
	if !strings.HasPrefix(strings.TrimSpace(value), "<span") {
		return Mark{}, false
	}
	attrs := map[string]string{}
	for _, match := range anchorAttribute.FindAllStringSubmatch(value, -1) {
		attrs[match[1]] = match[2]
	}
	if kind := attrs["data-proof"]; kind == "comment" {
		return Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(attrs["data-id"]), By: Some(attrs["data-by"])}}}, true
	} else if kind == "suggestion" {
		return Mark{Type: "proofSuggestion", Attrs: MarkAttrs{Core: SuggestionMarkAttrs{ID: Some(attrs["data-id"]), By: Some(attrs["data-by"]), Kind: Some(attrs["data-kind"])}}}, true
	}
	if attrs["data-dispatch"] == "ask" {
		return Mark{Type: "dispatchAsk", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(attrs["data-id"]), By: Some(attrs["data-by"])}}}, true
	}
	return Mark{}, false
}

func closeAnchorMark(marks []Mark) ([]Mark, bool) {
	for index := len(marks) - 1; index >= 0; index-- {
		if strings.HasPrefix(marks[index].Type, "proof") || marks[index].Type == "dispatchAsk" {
			return append(marks[:index], marks[index+1:]...), true
		}
	}
	return marks, false
}
