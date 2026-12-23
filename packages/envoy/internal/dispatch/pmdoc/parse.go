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

// markdownReader is a goldmark configuration Dispatch reads markdown with. Its only way in is
// parse. Front matter is read apart from it (parseFrontmatterBlock), so an unclosed opener is
// ordinary markdown. Its list parser opens no empty item that would interrupt a paragraph
// (emptyItemGuard). display marks the one reader whose parse is for display alone
// (displayReader), which refuses nothing a reader must still be shown. stored marks the reader of
// a stored version's own bytes (storedVersionReader, parseStoredDirectiveOpen). written marks the
// reader of markdown a caller writes (writtenReader), whose typed blocks' attributes are read as a
// write takes them (typedDirective.written). options is what the reader reads beyond Parse
// (parseOptions).
type markdownReader struct {
	md      goldmark.Markdown
	display bool
	stored  bool
	written bool
	options parseOptions
}

// parseOptions configures the parse of a document's markdown beyond what Parse reads:
// inlineReferenceLinks is the document write parse, which spells resolved reference-style links
// inline and drops their definitions rather than refusing a definition block (writtenReader);
// decodeLanguages is every read of a document's markdown, which reads a code block's language as
// the browser editor does, its escapes and character references decoded, where Parse and the
// readers of a body refuse it (blockRefusal): the write parses, a rendering's read-back
// (renderingReader), a stored version's (storedVersionReader), and the display read's
// DisplayLatest and DisplayVersion, so a language the renderer spells (spelledLanguage) reads
// back. readBlockHTML is the same reads but the display's, which draws a block of HTML itself
// (drawDisplayHTML): each reads a block of HTML goldmark opens as the browser editor does, a
// paragraph holding one html node (blocksOfHTMLRead), where that editor reads the same block
// (browserReadsBlockOfHTML) and Parse and the readers of a body refuse it (ErrBlockHTML), so the
// html value the renderer writes alone on its line reads back.
type parseOptions struct {
	inlineReferenceLinks bool
	decodeLanguages      bool
	readBlockHTML        bool
}

var documentReadOptions = parseOptions{decodeLanguages: true, readBlockHTML: true}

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

// writtenReader is blockReader marked as the reader of markdown a caller writes
// (markdownReader.written): every write of markdown parses with it (parseForWriteHolding,
// ParseWrittenAsReplacement), and every read of a stored document with blockReader or
// renderingReader. A write reads `minutes` values as this build takes them: where this build
// creates the attribute a write takes the plain count, and refuses digits followed by one `m`
// (parseStoredTypedAttributeValue), which a stored document's parse reads; where it does not
// create it yet, a write takes the grammar of the version-16 build that stored that form
// (parseUncreatedMinutesAttribute) (typedDirectiveRefusal). It also spells a reference-style link
// inline, reads a code block's language decoded and reads a block of HTML (parseOptions).
var writtenReader = markdownReader{md: blockReader.md, written: true, options: parseOptions{inlineReferenceLinks: true, decodeLanguages: true, readBlockHTML: true}}

// blockHTMLRefusingWrittenReader is writtenReader refusing a block of HTML as Parse does
// (ParseFragmentRefusingBlockHTML).
var blockHTMLRefusingWrittenReader = markdownReader{md: blockReader.md, written: true, options: parseOptions{inlineReferenceLinks: true, decodeLanguages: true}}

// renderingReader is blockReader reading a code block's language decoded and a block of HTML, as
// the read-back of a rendering (ParseRendering, RenderingOutline) reads a document's markdown.
var renderingReader = markdownReader{md: blockReader.md, options: documentReadOptions}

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
// tree's: its padding spends a budget of its own (readBackBudget), not a caller write's. A code
// block's language is read decoded (renderingReader).
func ParseRendering(markdown string) (*Node, error) {
	return parseRenderingWithBlockIDs(markdown, mintBlockID)
}

// parseRenderingWithBlockIDs keeps the read-back budget while the caller supplies the block IDs,
// under the same mint contract as ParseWithBlockIDs.
func parseRenderingWithBlockIDs(markdown string, mint func() string) (*Node, error) {
	return parseRenderingOn(markdown, mint, readBackBudget())
}

// parseRenderingOn is parseRenderingWithBlockIDs spending budget, a read-back's: the hold path's,
// whose spelling counts the bytes it reads.
func parseRenderingOn(markdown string, mint func() string, budget *WriteBudget) (*Node, error) {
	doc, err := parseMarkdown(renderingReader, markdown, fromStart, dropLeadingMark, true, "", budget, nil)
	if err != nil {
		return nil, err
	}
	ensureBlockIDs(doc, mint)
	return doc, nil
}

// ParseRenderingWithBlockIDs is ParseRendering with mint, rather than the package-level generator
// (SetBlockIDGenerator), minting the id of every block the rendering leaves without one, so a
// reader whose ids come from the rendering itself (docs.VersionRenderingBlocks) stamps a read-back
// from it without installing it for the whole process. mint must not be nil, and it must keep
// returning ids that are new and not empty, as ParseWithBlockIDs' mint must.
func ParseRenderingWithBlockIDs(markdown string, mint func() string) (*Node, error) {
	return parseRenderingWithBlockIDs(markdown, mint)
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
// its Outline: its headings and typed blocks as the parser places them. A list item's fenced code
// or typed block, whose closing line carries the item's indentation, so holds no heading after the
// item and closes none of the document's typed blocks. A caller reads a heading's level and title
// from its line, from its Start on. Markdown the parser refuses answers that refusal and no
// outline.
func RenderingOutline(markdown string) (Outline, error) {
	var outline Outline
	_, err := parseMarkdown(renderingReader, markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), func(_ *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets) {
		outline = outlineOf(root, source, rest, offsets)
	})
	if err != nil {
		return Outline{}, err
	}
	return outline, nil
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
	doc, err := parseAsReplacement(markdown)
	if err != nil {
		return nil, WrittenReadBack{}, err
	}
	return withWrittenReadBack(doc)
}

// parseAsReplacement is ParseWrittenAsReplacement's parse, before its read-back.
func parseAsReplacement(markdown string) (*Node, error) {
	doc, err := parseMarkdown(writtenReader, LineFeeds(markdown), fromStart, dropLeadingMark, true, "", NewWriteBudget(), nil)
	if err != nil {
		return nil, err
	}
	EnsureBlockIDs(doc)
	return doc, nil
}

// withWrittenReadBack is doc, the tree a write parsed, with the read-back of the markdown it is
// stored as (WrittenReadBack), or the refusal of a document that reads back otherwise
// (RefuseMisreadDocument), which ParseWritten and ParseWrittenAsReplacement share.
func withWrittenReadBack(doc *Node) (*Node, WrittenReadBack, error) {
	return withWrittenReadBackIn(doc, nil)
}

// withWrittenReadBackIn is withWrittenReadBack making its search through q (searcher).
func withWrittenReadBackIn(doc *Node, q *searcher) (*Node, WrittenReadBack, error) {
	read, misread, refused, err := documentMisreadIn(doc, q)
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

// ParseFragmentRefusingBlockHTML is ParseFragmentHolding refusing a block of HTML goldmark opens as
// Parse does (ErrBlockHTML), and reading every other markdown to ParseFragmentHolding's tree. A
// replace's `with` continues the text it lands in, so one that holds such a block is written there
// as inline text (docs' readReplacementWith), where the HTML opens no block, rather than as blocks
// of its own.
func ParseFragmentRefusingBlockHTML(markdown string, opensDocument bool, budget *WriteBudget, live *Node) (*Node, error) {
	return parseForWriteReading(blockHTMLRefusingWrittenReader, markdown, nil, live, opensDocument, "", keepLeadingMark, budget, nil)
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

// parseForWrite is the parse of a whole text a caller writes (ParseWritten), which drops the byte
// order mark the text may start with (dropLeadingMark); the fragments' parses (ParseFragment)
// share parseForWriteHolding with it. The markdown's tree is judged for repeated ids
// (RepeatedBlockID) with only the ids it names, then takes the ids of the blocks of live it leaves
// unchanged (carryBlockIDs), and only then is an id minted for each block still without one
// (EnsureBlockIDs), so the refusal and the carry see only the ids the markdown named. The tree is
// held to the content rule of each block a live document keeps in any order (writtenContentError),
// since a caller wrote it in one piece.
func parseForWrite(markdown string, live *Node, budget *WriteBudget) (*Node, error) {
	return parseForWriteHolding(markdown, live, live, true, "", dropLeadingMark, budget)
}

// parseForWriteHolding is parseForWrite whose markdown may keep an element held holds that this
// build cannot create (refuseUncreatable), live being the tree whose block ids it carries:
// ParseFragment, ParseFragmentHolding and ParseFragmentInto carry none, and the last two hold the
// live document they write into. Markdown that carries held's ids replaces held whole; markdown
// written into held without them is a fragment of it (refuseUncreatableFragment). With no held
// document the two judge alike. leading says whether the markdown is a whole text or a piece of
// one (leadingMark). within is the type of the block whose children the markdown's blocks are, ""
// for a document's (validateWithin).
func parseForWriteHolding(markdown string, live, held *Node, readFrontmatter bool, within string, leading leadingMark, budget *WriteBudget) (*Node, error) {
	return parseForWriteReading(writtenReader, markdown, live, held, readFrontmatter, within, leading, budget, nil)
}

// parseForWriteReading is parseForWriteHolding reading with reader, writtenReader or one refusing
// what it reads beyond it, and handing read what parseMarkdown hands it, before the write's own
// refusals judge the tree: the hold path reads where each top-level block starts.
func parseForWriteReading(reader markdownReader, markdown string, live, held *Node, readFrontmatter bool, within string, leading leadingMark, budget *WriteBudget,
	read func(doc *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets),
) (*Node, error) {
	doc, err := parseMarkdown(reader, LineFeeds(markdown), fromStart, leading, readFrontmatter, within, budget, read)
	if err != nil {
		return nil, err
	}
	if err := writtenContentError(doc); err != nil {
		return nil, err
	}
	if err := RepeatedBlockID(live, doc, doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSchema, err)
	}
	// A write may keep an element held holds that this build cannot create, never add one.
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
	return parseMarkdown(blockReader, markdown, fromStart, dropLeadingMark, true, "", budget, nil)
}

// leadingMark is what a parse makes of a U+FEFF its markdown starts with. A whole text read from
// its start (dropLeadingMark) drops that one character, a byte order mark, before it reads the
// first line, as the browser's parser does (micromark's preprocess) and as cmark skips one at the
// start of its input; a second U+FEFF after it, and one a character reference writes, is text. A
// piece of a text read alone (keepLeadingMark) - a fragment a caller writes into a document, a
// find's quote, the inline body of an exchange, the rows a table insert writes - does not stand at
// that text's start, so a U+FEFF it starts with is its first character. The block index of a
// comment or a message reads its whole body so too (ParseWithSourceStarts), so that it cuts the
// body as every build serving the database cuts it.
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

// parseMarkdown is parseUnstamped whose top-level children are those of a block of type within
// where within names one (validateWithin), of markdown leading says is a whole text or a piece of
// one (leadingMark), and that, given read, also hands it what the parse read once the tree is
// converted and valid: the tree, the goldmark tree root it was converted from, the source root's
// offsets count, rest, how many bytes of front matter the parse read ahead of that source, 0
// where it read none (a closed front-matter block is never empty), and offsets, which maps an
// offset into the text the parse read, front matter included, to the byte of markdown it stands
// at (markdownOffsets). ParseWithSourceStarts reads its starts there (sourceStarts),
// RenderingOutline its outline (outlineOf) and VersionSource its listing (sourceBlocks). reader is
// the goldmark configuration the parse reads with: blockReader, but for VersionSource's
// storedVersionReader and a write's writtenReader.
//
// The byte order mark of a whole text is dropped before anything else is read, front matter and
// U+0000 included, so the text reads exactly as it would without it: front matter behind it is
// front matter, and its first line opens the block it would open at the text's start. The mark
// belongs to no block and holds no line feed, so it moves no refusal's line number, and every
// offset taken after it is three bytes short of markdown's until offsets adds them back. A piece
// has no mark to drop, and the block index of a comment or a message keeps the one its body starts
// with, so keepLeadingMark leaves markdown as it is.
//
// Every U+0000 in markdown is read as U+FFFD (nulAsReplacement) before any parser sees a byte of
// it, as CommonMark requires of a reader (§2.3 Insecure characters) and the browser editor's parser
// does. Goldmark keeps the character as it is, while the rendering writes it as U+FFFD
// (withNulsWritten), so a write holding one was accepted and left the live tree holding a character
// the markdown it is stored as does not: the tree a read serves and the bytes a version carries
// then disagreed. The replacement is three bytes where the character was one, so every offset taken
// after it is an offset into source and never into markdown: a refusal's line number counts
// source's line feeds, which the replacement neither adds nor removes, at.server measures a
// prefix the server itself wrote ahead of the caller's text (parseTableRows), which holds no
// U+0000 and so keeps its length, and the offsets read hands on are offsets into source until
// offsets maps each of them back to the byte of markdown it stands at.
//
// Every carriage return that no line feed follows, a lone one, is read as a line feed
// (loneCRsAsLineFeeds) before any parser sees the source, as CommonMark, the browser editor's
// parser and the display read end a line there, where goldmark reads it as a character of the
// line. Each is one byte where the line feed is one, so no offset moves, and a CR LF stays the two
// bytes it is, so an offset past one counts markdown's bytes. Where that reading refuses
// markdown, it is read once more with its lone carriage returns as goldmark reads them, on the
// budget as it stood before the first reading, so markdown read before lone carriage returns
// ended lines - such as `a`, a lone carriage return and `::x`, a leaf directive's line once the
// return ends `a`'s - is read as it was then rather than refused. A text holding no lone carriage
// return is read once, as it always was, and markdown both readings refuse answers the line-feed
// reading's refusal, with what that reading spent of budget.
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
		// Each U+0000 was read as three bytes, so replaced is longer than unmarked exactly where
		// unmarked holds one.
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

// parseMarkdownSource is parseMarkdown's one reading of source, markdown past the byte order mark
// parseMarkdown dropped, with each U+0000 read as U+FFFD and each lone carriage return as
// parseMarkdown reads it this time. offsets maps an offset into source, front matter included,
// back to markdown's (markdownOffsets), and is handed to read as it stands.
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

// sourceStarts is where each of doc's top-level children starts in the text parseMarkdown read:
// front matter at 0, and every other child where the block of root it was converted from starts
// (sourceStart), past the front matter's offset bytes. offset is not 0 exactly when the parse read
// front matter, which then opens doc (parseMarkdown). Each of root's blocks converts to one child
// (parseBlocks); a child past root's last block, the empty paragraph of a document with no blocks,
// answers -1.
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
					// The closing line of the typed block holding it closes both.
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

// opensATXHeading reports whether text, a heading's text from where it starts, opens as an ATX
// heading's line does, as goldmark's ATX heading parser reads it: one to six `#`, then a space
// character or nothing. A setext heading's first line never does, since that parser reads such a
// line before a paragraph can open on it.
func opensATXHeading(text []byte) bool {
	marker := 0
	for marker < len(text) && text[marker] == '#' {
		marker++
	}
	return marker >= 1 && marker <= 6 && (marker == len(text) || util.IsSpace(text[marker]))
}

// startsInMarkdown is starts, offsets into the text the parse read (sourceStarts), as offsets into
// markdown itself, the bytes the caller wrote (markdownOffsets). ParseWithSourceStarts promises
// the caller's own offsets, and itemblocks.Split cuts the caller's body at them, so a start left
// unmapped would cut a body holding a U+0000 inside a block instead of between two.
//
// ParseWithSourceStarts drops no byte order mark, so the starts of markdown whose parse read no
// U+0000 are answered as they are, which is every document a route carries today (decodeJSON
// refuses U+0000), and the mapping costs nothing there.
func startsInMarkdown(starts []int, offsets markdownOffsets) []int {
	if offsets.moves() {
		for index := range starts {
			offsets.inMarkdown(&starts[index])
		}
	}
	return starts
}

// markdownOffsets maps an offset into the text parseMarkdown read, front matter included, to the
// byte of the markdown it was handed that stands there (inMarkdown). mark is how many bytes the
// parse dropped ahead of that text, the byte order mark of a whole text
// (text.WithoutLeadingMark), and nuls is where it read each U+0000 after them as the three bytes
// of U+FFFD (nulAsReplacement), nil where it read none: three bytes where the caller wrote one, so
// an offset past one of them stands two bytes further on in the text read than in markdown, two
// bytes past two, and so on.
type markdownOffsets struct {
	mark int
	nuls nulReplacements
}

// moves reports whether the map moves any offset: whether the parse dropped a mark or read a
// U+0000.
func (offsets markdownOffsets) moves() bool {
	return offsets.mark > 0 || len(offsets.nuls) > 0
}

// inMarkdown moves offset, an offset into the text the parse read, to the byte of markdown it
// stands at: back over each U+FFFD read in place of a U+0000 before it, then on past the mark,
// which stands before every byte of that text. -1, which names no place, stays -1.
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

// inlineParserOptions is how inline markdown is read: a paragraph is the only block, so a leading
// list marker, heading marker, fence, or directive is text, and the inline syntax is Parse's, its
// delimiter runs read by rules, `~` runs among them (tildeParser).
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

// inlineReader reads one textblock's inline markdown (inlineParserOptions): run alone, and with
// footnote definitions after it so that the references in it read as references
// (parseInlineWithDefinitions).
type inlineReader struct {
	run, withDefinitions parser.Parser
}

func newInlineReader(rules delimiterRules) inlineReader {
	return inlineReader{
		run:             parser.NewParser(inlineParserOptions(rules)...),
		withDefinitions: parser.NewParser(append(inlineParserOptions(rules), footnoteParserOptions()...)...),
	}
}

// inlineMarkdown reads inline markdown as Parse does (editorRules). storedMarkdown and
// flankingMarkdown read it with its delimiter runs read as Parse read them before (storedRules and
// flankingRules), the rules most stored markdown was written under, which the renderer keeps
// writing a run's bytes to read back under where it can (inlineWithEscapes, altReadsBack).
var inlineMarkdown, storedMarkdown, flankingMarkdown = newInlineReader(editorRules), newInlineReader(storedRules), newInlineReader(flankingRules)

// parseInlineWithDefinitions reads one textblock's inline markdown with reader as ParseInline
// does, after a definition for each of labels, the footnote labels it refers to. It is the
// renderer's read-back of a run it wrote, where a reference is only a reference beside its
// definition. diverged is whether the parse, under editorRules or storedRules, read a `*` or `_`
// run that could open or close otherwise under flankingRules (flankingDivergenceKey); where it did
// not, flankingMarkdown reads the same source as storedMarkdown does, to the same nodes and error.
func parseInlineWithDefinitions(markdown string, labels []string, reader inlineReader) (nodes []*Node, diverged bool, err error) {
	return parseInlineWithDefinitionsIn(markdown, labels, reader, nil)
}

// parseInlineWithDefinitionsIn is parseInlineWithDefinitions made for the spelling u, which counts
// the bytes it reads.
func parseInlineWithDefinitionsIn(markdown string, labels []string, reader inlineReader, u *spellBudget) (nodes []*Node, diverged bool, err error) {
	context := withSpelling(parser.NewContext(), u)
	if len(labels) == 0 {
		nodes, err = readInline(markdown, reader.run, context, nil)
		return nodes, context.Get(flankingDivergenceKey) != nil, err
	}
	source := []byte(WithStandInDefinitions(markdown, labels))
	spellCopyWork.Add(uint64(len(source)))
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

// ParseInlineReadingDefinitions is ParseInline of markdown less each link reference definition a
// write's parse takes out of it at the document's level, each use of one in the text left read
// as that parse reads it, a link to the definition's address and title. A replace's `with` that
// holds a block of HTML is written as inline text where it lands, where the HTML opens no block
// (docs' readReplacementWith), and a definition in it is read as every write reads one rather
// than as that text. The definitions are found by a parse of their own, which spends a budget of
// its own; a definition inside a list item or a quote is not looked for, and stays the text it
// is to ParseInline.
func ParseInlineReadingDefinitions(markdown string, budget *WriteBudget) ([]*Node, error) {
	source := []byte(LineFeeds(markdown))
	root, err := blockReader.parse(source, false, NewWriteBudget(), fromStart)
	if err != nil {
		return nil, err
	}
	context := parser.NewContext()
	rest := make([]byte, 0, len(source))
	from := 0
	for block := root.FirstChild(); block != nil; block = block.NextSibling() {
		definition, ok := block.(*ast.LinkReferenceDefinition)
		if !ok {
			continue
		}
		context.AddReference(parser.NewReference(definition.Label, definition.Destination, definition.Title))
		lines := definition.Lines()
		end, last := len(source), lines.At(lines.Len()-1).Stop
		if newline := bytes.IndexByte(source[last:], '\n'); newline >= 0 {
			end = last + newline + 1
		}
		rest = append(rest, source[from:lineStart(source, lines.At(0).Start)]...)
		from = end
	}
	nodes, err := readInline(string(append(rest, source[from:]...)), inlineMarkdown.run, context, budget)
	if err != nil {
		return nil, err
	}
	if err := refuseUncreatableFragment(nodes, nil); err != nil {
		return nil, err
	}
	return nodes, nil
}

// readInline is ParseInline read with inline, one of an inlineReader's parsers, in context, a new
// parse context its caller may read after the parse (parseInlineWithDefinitions), counting the
// elements it makes on budget, a caller write's, or none when budget is nil (a read-back). Its
// source is the caller's markdown with its line endings and its U+0000 characters read as the
// parser of a document's markdown reads them (LineFeeds, nulAsReplacement, parseUnstamped); a
// read-back's markdown, which the renderer wrote, holds neither, so both leave it as it is. The
// lines the parse recorded as opening a block of HTML for the browser editor's parser are dropped
// before the tree is converted (dropHTMLFlowLines), since this markdown opens no block where it
// lands.
func readInline(markdown string, inline parser.Parser, context parser.Context, budget *WriteBudget) (nodes []*Node, err error) {
	defer recoverPanic(&nodes, &err, "reading inline markdown")
	source := []byte(nulAsReplacement(LineFeeds(markdown)))
	spellCopyWork.Add(uint64(len(source)))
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
	// Block is what a block holding a list or a table (holdsDerived) reads back as on its own,
	// which SettleDerived reads, nil where Read is not nil, where the markdown reads back as other
	// blocks than the one block, and for every other block, so a cache of read-backs keeps no tree
	// nothing reads.
	Block *Node
}

// ReadBackBlock reads a document-level block's markdown back once and answers both verdicts
// (BlockReadBack). A table in it is written spanless (renderSpanlessIn): the cells a span adds are
// empty, which the parser refuses nowhere, and the header still reaches every cell a row holds, so
// the parser's verdict is the one its markdown written with the spans gets, while each row reads
// back as wide as its widest row as it holds cells, where written with its spans a row would read
// back wider wherever a span covers a cell. A block the renderer or the parser refuses has that
// refusal as both verdicts: its markdown reads back as nothing to compare.
func ReadBackBlock(block *Node) BlockReadBack {
	return readBackBlockIn(block, nil)
}

// readBackBlockIn is ReadBackBlock making its search through q (searcher), whose failure is both
// verdicts as a refusal is.
func readBackBlockIn(block *Node, q *searcher) BlockReadBack {
	doc, back, err := readBlockAloneIn(block, q)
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

// readBlockAloneIn is block's markdown read back on its own: the document it is read in
// (readAlone), written spanless, its search made through q (searcher), and what that markdown reads
// back as (ParseRendering). err is the renderer's refusal, or the parser's, a refusal of blocks
// nested past the bound told by how many blocks block nests (renderedNesting).
func readBlockAloneIn(block *Node, q *searcher) (alone, back *Node, err error) {
	alone = readAlone(block)
	markdown, err := renderSpanlessIn(alone, q)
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

// textOutside is the first line of text after the paragraph's last line. The inline parser knows
// only paragraphs and stops at the first line it cannot open one on - an indented code block
// after a blank line - so everything from there on is skipped rather than refused, and a caller
// who is told nothing loses it. A second paragraph is refused before this is asked.
func textOutside(paragraph ast.Node, source []byte) string {
	lines := paragraph.Lines()
	rest := strings.TrimSpace(string(source[lines.At(lines.Len()-1).Stop:]))
	if end := strings.IndexByte(rest, '\n'); end >= 0 {
		rest = strings.TrimSpace(rest[:end])
	}
	return rest
}

// parseTableRows reads markdown as body rows of a table width cells wide, under a header it writes
// itself, and reports false when it is not table rows alone. Whether a row is too wide is decided
// by the parse, as for a whole document (markWideRows), so one row gets one answer on every write
// path; here that refusal is ErrTableWidth.
func parseTableRows(markdown string, width int, budget *WriteBudget) ([]*Node, bool, error) {
	if width == 0 {
		return nil, false, nil
	}
	// Blank lines at either end are no rows, and nothing else is trimmed. goldmark's table
	// transformer trims a row with the Segment trims, whose set is IsSpace's (tab, line feed,
	// carriage return and space) and not the byte-slice util.TrimLeftSpace's, so a vertical tab, a
	// form feed or a space outside ASCII is a cell's text; and the first row's indentation decides
	// whether it is a row at all (markBlockRows), as on every other line.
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

	// The parse reads the caller's rows under two header lines the caller never wrote, after the
	// blank lines skipped above, so it numbers its lines from the caller's: a refusal names the line
	// in the insert's own markdown. Those two lines are the server's, so they charge the write's
	// element budget nothing, and no refusal of its elements names one.
	header := syntheticTableHeader(width)
	firstLine := 1 + strings.Count(markdown[:start], "\n") - strings.Count(header, "\n")
	parsed, err := parseStampedAt(header+markdown[start:end]+"\n", origin{line: firstLine, server: len(header)}, keepLeadingMark, budget, mintBlockID)
	// The parse opens with the header written above, so the table under it is the one document-level
	// table with nothing before it; any other is the fragment's own and keeps its own refusal.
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

// rowSpace is what goldmark's table transformer trims from a row and its cells (util.IsSpace: tab,
// line feed, carriage return, space). A vertical tab, a form feed or a space outside ASCII is a
// cell's text to it, so the bare-row line check trims no more.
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

// convert is the one way into the tree's conversion: every block refusal first, in document order
// (refuseBlocks, which numbers source's lines from firstLine), and then the conversion, which reads
// what they leave on the tree (typedDirective.values).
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
		// A document's read decodes the language's escapes and character references, as the
		// browser editor's parser does (decodeMarkdownText); Parse and a body's readers refuse a
		// language they would change (blockRefusal) before the conversion reaches here.
		language := string(current.Language(source))
		if languagesDecoded(current) {
			language = decodeMarkdownText(current.Language(source))
		}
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
	case *ast.HTMLBlock:
		// refuseBlocks passes a block of HTML only in a document's read (blocksOfHTMLRead), and
		// there only one the browser editor reads so (browserReadsBlockOfHTML), which it takes as
		// the display draws it, a paragraph holding one html node.
		return parseBlock(displayHTMLOf(current, source), source, footnotes, depth)
	default:
		// refuseBlocks refuses every block outside convertedBlocks before conversion starts.
		panic(fmt.Sprintf("conversion reached a %s block, which refuseBlocks passed and parseBlock does not convert (convertedBlocks)", node.Kind()))
	}
}

// blockType names the Proof node the conversion makes of one of goldmark's blocks: the name
// parseBlock writes into the node it builds, read from one place so that a second reader of these
// names cannot drift from the conversion (decision_card.go, which names the block a refused body's
// decision card stands in). A typed block is its own type, declared by the schema or not, since
// that is the block its author wrote. A block the conversion refuses rather than converts is named
// by its goldmark kind, which is what a reader outside the conversion is left with; parseBlock
// never reads that name, since refuseBlocks refuses such a block before the conversion starts.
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
	// A typed block whose schema content opens with a paragraph is read holding one ahead of what
	// the markdown wrote (opensWithAParagraph), and the display read marks the blocks it keeps
	// whose content rule wants one for the same reason (displayFillAttr, displayContentFit). So is
	// one whose markdown opens with a block it admits after its content (a decision holding its
	// readings alone): ProseMirror fills the content its rule wants ahead of them with a paragraph.
	_, fill := directive.Attribute(displayFillAttr)
	opensAdmitted := len(children) > 0 && AdmitsAfterContent(directive.Name, children[0].Type)
	return &Node{
		Type:     directive.Name,
		Attrs:    directive.values,
		Children: emptyParagraphFirst(children, fill || opensAdmitted || opensWithAParagraph(directive.Name)),
	}, nil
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
			// refuseBlocks refuses every block outside convertedBlocks, and goldmark builds a list of items.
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

// emptyParagraphFirst is a container's blocks as the browser editor's parser reads them: a
// container that holds nothing holds one empty paragraph, as does a list item that opens with
// another block (firstParagraph), ahead of it (`- # h`). The Proof schema needs both.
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
			// refuseBlocks refuses every block outside convertedBlocks, and goldmark builds a table of rows.
			panic(fmt.Sprintf("conversion reached a table holding a %s block, which parseTable does not convert", child.Kind()))
		}
	}
	// A table with no body row holds one empty row, as the browser editor's parser reads it.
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
			// refuseBlocks refuses every block outside convertedBlocks, and goldmark builds a row of cells.
			panic(fmt.Sprintf("conversion reached a table row holding a %s block, which parseTableRow does not convert", child.Kind()))
		}
		content, err := parseInline(cell, source, nil, footnotes)
		if err != nil {
			return nil, err
		}
		// A cell takes its column's alignment. goldmark gives each written cell its column's, but
		// the cells it pads a short row with none, and the renderer writes a padded cell as a cell
		// of its column, which reads back with the column's alignment. A column its delimiter row
		// aligns nowhere (`---`) has no alignment, as the browser editor reads it; goldmark names
		// that "none".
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

// parseImage converts image. Its alt text is its label's plain text as the browser editor's parser
// takes it (mdast-util-to-string): every text in the label, marked or not, the alt text of an
// image in it, and the value of a literal node, which that function writes before it looks at an
// alt or at children — its `one` returns `value.value` for any node carrying a `value` field. Raw
// HTML is such a literal node: mdast reads `<b>`, `</b>`, a comment, a declaration, a processing
// instruction and CDATA each into one `html` node, and mdast's `html` is a literal, so the one
// `html` arm here covers every kind of raw HTML a label can hold, writing its characters as
// written from the node's `value` attribute. A `<span data-proof=…>` and its `</span>` are that
// arm's too: parseInlineMarks reads them as the anchor mark on the text between them everywhere
// but in an image's label, where they are the raw HTML they are (insideImage), since a label is
// alt text and holds no mark, so an anchored label's characters reach this builder as the
// browser editor's reader holds them in its alt.
// inlineNesting holds images within maxInlineNesting of one another, so each alt text is copied
// into at most that many others.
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
	title := titleOrNil(image.Title)
	node := &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{
		Src:   Some(decodeMarkdownText(image.Destination)),
		Alt:   Some(text.String()),
		Title: title,
	}}}
	if holdsLineFeed(title.Value()) {
		node.source.title = titleSourceRung(source, image, title.Value())
	}
	return node, nil
}

// linkedImage reads link as a linked image, a README badge, where it is a link around one whole
// image: its label holds that image and nothing else, and its destination, decoded as a text link's
// href is, is not empty. The image takes that destination as its `link` and the link's title, where
// it has one, as its `linkTitle`, and carries no link mark, as the browser editor's reader reads the
// same markdown (remarkLinkedImages, packages/proof-editor/src/editor/schema/linked-image.ts). It
// answers nil for every other link, which keeps the base's reading, the image without the link and
// the link on the text around it: text or white space beside the image (`[a ![x](i.png) b](u)`,
// `[ ![x](i.png) ](u)`), a mark between the link and the image (`[**![x](i.png)**](u)`), an
// autolink beside it (`[![x](i.png)<https://u.test>](u)`, which that reader's nested-link hoist
// splits only after it reads this rule) and an empty destination (`[![x](i.png)]()`). A mark around
// the link (`**[![x](i.png)](u)**`) keeps the link, and the image drops the mark as it drops every
// mark. The rule reads goldmark's link before its children are converted, so it holds in every
// parse, a write's or not; a linked image inside another image's label reaches that label's alt as
// its own alt alone, as every image there does. Only a linked image holds the two keys, so the tree
// of every image no link holds whole is the one the base stored.
func linkedImage(link *ast.Link, href string, source []byte, footnotes map[int]string) (*Node, error) {
	image, whole := link.FirstChild().(*ast.Image)
	if !whole || link.ChildCount() != 1 || href == "" {
		return nil, nil
	}
	node, err := parseImage(image, source, footnotes)
	if err != nil {
		return nil, err
	}
	core := attrsOf[ImageAttrs](node.Attrs.Core)
	core.Link = Some(href)
	if title, titled := titleOrNil(link.Title).Get(); titled {
		core.LinkTitle = Some(title)
		// The image's one title ladder writes both titles at one rung, so it starts at their
		// references only where each title's bytes are that rung's.
		imageTitle := core.Title.Value()
		if holdsLineFeed(title) || holdsLineFeed(imageTitle) {
			node.source.title = rungAsWritten
			if titleSourceRung(source, link, title) == rungReferences &&
				(imageTitle == "" || titleSourceRung(source, image, imageTitle) == rungReferences) {
				node.source.title = rungReferences
			}
		}
	}
	node.Attrs.Core = core
	return node, nil
}

func parseInline(parent ast.Node, source []byte, initial []Mark, footnotes map[int]string) ([]*Node, error) {
	children, _, err := parseInlineMarks(parent, source, initial, footnotes)
	return children, err
}

// parseInlineMarks reads parent's inline children under initial as the browser editor's parser
// reads marks, which a text holds as a set: a mark opened where the same mark is already open adds
// nothing, and its close ends that mark for the rest of the text around it, up to the node that
// opened it, whose own close would have ended it. So `*x *y* z*` is `x y` in emphasis and ` z`
// without, and `****a****` is strong once. ended is the marks of initial such a close inside parent
// ended, which the text after parent does not carry either.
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
			// Goldmark's text stops before its line's ending, so only what the break trims is taken
			// off, and off the text as written: a reference to a line feed or a space before the
			// break is text to both parsers.
			raw := current.Value(source)
			hard, soft := current.HardLineBreak(), current.SoftLineBreak()
			if hard || soft {
				if _, run, backslash := lineSuffix(current, source); backslash {
					raw = bytes.TrimSuffix(raw, []byte("  "))
				} else {
					// The browser editor's parser reads the spaces and tabs a line ends with, which
					// trimLineSuffixes took off, as a hard break only where they are two spaces
					// or more and no tab; goldmark breaks hard at any two spaces ending the line.
					hard = len(run) >= 2 && !strings.Contains(run, "\t")
					soft = !hard
				}
			}
			children = appendTextPiece(children, parseTextValue(current, raw, active), active)
			if hard {
				children = append(children, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}})
			}
			if soft {
				// A soft break is a space, as CommonMark renders it; the browser editor's
				// white-space: break-spaces would show a literal newline as a line break. An
				// image's alt text keeps its line feed, which that parser reads as written.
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
				from := len(children)
				children = appendTextPiece(children, value, append(append([]Mark(nil), active...), Mark{Type: "inlineCode"}))
				readCodeRung(current, source, children[from:])
				continue
			}
			content, err := within(current, Mark{Type: "inlineCode"})
			if err != nil {
				return nil, nil, err
			}
			readCodeRung(current, source, content)
			children = append(children, content...)
		case *ast.Link:
			// A destination's escapes and character references are decoded, as the browser editor's
			// parser decodes them (escapeLinkDestination writes it back).
			href := decodeMarkdownText(current.Destination)
			image, err := linkedImage(current, href, source, footnotes)
			if err != nil {
				return nil, nil, err
			}
			if image != nil {
				children = append(children, image)
				continue
			}
			title := titleOrNil(current.Title)
			content, err := within(current, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: title}}})
			if err != nil {
				return nil, nil, err
			}
			if holdsLineFeed(title.Value()) {
				read := titleSourceRung(source, current, title.Value())
				for _, node := range content {
					if node.Type == "text" {
						node.source.title = read
					}
				}
			}
			children = append(children, content...)
		case *ast.AutoLink:
			// The autolink's own link takes the place of a link the label around it opened, on the
			// autolink's text alone: a text carries one link, as ProseMirror's Mark.addToSet holds
			// it, where a mark excludes another of its own type, so the label's link leaves the set
			// the autolink's enters. The label's link is not ended by it, so the text after the
			// autolink carries it again, as the text before it does. Stacking the two would write a
			// text under two links, a tree ProseMirror cannot hold and a rendering that does not
			// read back as itself, so ParseForWrite would refuse a document a person can write in a
			// comment. withoutMark filters in place, so it is given a copy and active is left as it
			// is.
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
			// An image is read without the marks around it, as the browser editor reads it: its store
			// (y-prosemirror) keeps a mark on text alone, so the editor drops every mark on an image,
			// a link's among them. A link around one whole image is no mark: linkedImage reads it as
			// the image's own `link` and `linkTitle` before its label reaches here.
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
			// The browser editor's parser decodes a label's escapes and character references, and
			// matches a reference to its definition by the label as written. Both labels are
			// stored decoded and written from that, so one matching only as written, before
			// decoding (`[^&AUML;]` beside `[^&auml;]: `), would not match once written.
			decoded := decodeMarkdownText([]byte(label))
			if definition := decodeMarkdownText([]byte(definitionLabel)); FootnoteLabelKey(decoded) != FootnoteLabelKey(definition) {
				return nil, nil, fmt.Errorf("%w: footnote reference %q matches its definition %q only as written, before their character references are decoded, which the document's markdown cannot keep", ErrSchema, decoded, definition)
			}
			children = append(children, &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(decoded)}}})
		case *ast.RawHTML:
			value := segmentsText(current.Segments, source)
			// An anchor mark reaches nothing inside an image's label: the label is the alt text,
			// an attribute, which carries no mark, so reading a `<span data-proof=…>` as a mark
			// there would leave the document without the mark and the alt without the span's
			// characters. The browser editor's reader keeps them, since
			// mdast-util-from-markdown builds the alt with resume() as the label closes, before
			// remarkProofMarks turns such a span into a mark, so the alt it writes holds the
			// span's bytes. Here the span is the raw HTML it is, which parseImage writes into the
			// alt; everywhere else it is the anchor mark on the text up to its `</span>`.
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

// parseTextValue is the text value of node, under marks, as the browser editor reads it:
// code as written, and other text decoded (decodeMarkdownText) with each line feed it holds a
// space, as that editor's import reads every line feed in text (remarkSoftBreakAsSpace in
// packages/proof-editor/src/dispatch-soft-breaks.ts), a decoded `&#10;` included. An image's alt
// text keeps its line feeds: that import reads the alt as an attribute, as written.
func parseTextValue(node ast.Node, value []byte, marks []Mark) string {
	for _, mark := range marks {
		if mark.Type == "inlineCode" {
			return string(value)
		}
	}
	// A raw text outside code is an autolink put back as the text it showed, inside a
	// `dispatch://` address (keepAddressesWhole). Only the tokenizer's comes back raw, its source
	// as written, as it showed linked and as the engine shows it; the transform's comes back
	// decoded, as its label was.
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

func titleOrNil(title []byte) Attr[string] {
	if len(title) == 0 {
		return Null[string]()
	}
	return Some(decodeMarkdownText(title))
}

// titleSourceRung is the rung a title ladder (inlineLadders) starts title, the title of link, a link
// or an image, at: its references where the markdown of link ends in the bytes that rung writes for
// it (oneLineTitle), its delimiters included, then only white space and the closing parenthesis,
// and its first choice otherwise, as for a title a reference definition gives or a title written
// another way.
func titleSourceRung(source []byte, link ast.Node, title string) rung {
	value, _ := link.Attribute(sourceEndAttr)
	end, recorded := value.(int)
	if !recorded || end < 1 || end > len(source) || source[end-1] != ')' {
		return rungAsWritten
	}
	end--
	for end > 0 && (source[end-1] == ' ' || source[end-1] == '\t' || source[end-1] == '\n') {
		end--
	}
	spelled := oneLineTitle(title, inTableCell(link))[1:]
	if end >= len(spelled) && string(source[end-len(spelled):end]) == spelled {
		return rungReferences
	}
	return rungAsWritten
}

// inTableCell reports whether node, an inline node, stands in a table cell.
func inTableCell(node ast.Node) bool {
	block := node.Parent()
	for block != nil && block.Type() != ast.TypeBlock {
		block = block.Parent()
	}
	_, cell := block.(*extensionast.TableCell)
	return cell
}

// readCodeRung sets nodes, what span reads as, at the rung its markdown writes it at
// (codeSourceRung) where they are one node, as one span's text is, padded as the renderer pads it
// (codePaddedAsWritten); a span holding no text has none.
func readCodeRung(span *ast.CodeSpan, source []byte, nodes []*Node) {
	if len(nodes) == 1 && codePaddedAsWritten(span, source, nodes[0].Text) {
		nodes[0].source.code = codeSourceRung(nodes[0].Text, codeSpanFence(span, source), inSetextHeading(span, source))
	}
}

// codePaddedAsWritten reports whether span's markdown pads text as every rung writes it: a space
// inside each fence where inlineCodePadding writes one, and nothing where it writes none.
func codePaddedAsWritten(span *ast.CodeSpan, source []byte, text string) bool {
	first, _ := span.FirstChild().(*ast.Text)
	last, _ := span.LastChild().(*ast.Text)
	if first == nil || last == nil {
		return false
	}
	padded := first.Segment.Start > 0 && source[first.Segment.Start-1] != '`'
	if padded != inlineCodePadding(text) {
		return false
	}
	return !padded || source[first.Segment.Start-1] == ' ' && last.Segment.Stop < len(source) && source[last.Segment.Stop] == ' '
}

// codeSpanFence is how many backticks open and close span, counted on its closer in source, since
// its opener can follow a backslash-escaped backtick: the run right after its text, past the space
// or line feed the parser took off each end, or, where that text ends its line, the first on the
// next line, past that line's container prefix. It is 0 for a span holding no text.
func codeSpanFence(span *ast.CodeSpan, source []byte) int {
	first, _ := span.FirstChild().(*ast.Text)
	last, _ := span.LastChild().(*ast.Text)
	if first == nil || last == nil {
		return 0
	}
	at := last.Segment.Stop
	if first.Segment.Start > 0 && source[first.Segment.Start-1] != '`' {
		at++
	}
	if at > last.Segment.Start && source[at-1] == '\n' {
		next := bytes.IndexByte(source[at:], '`')
		if next < 0 {
			return 0
		}
		at += next
	}
	end := at
	for end < len(source) && source[end] == '`' {
		end++
	}
	return end - at
}

// inSetextHeading reports whether inline node stands in a heading its markdown writes setext as
// every rung writes one (setextHeading): its first line opens no ATX heading (opensATXHeading), and
// the line after its last is `===` at level one or `---` at level two, after its containers' prefix.
func inSetextHeading(node ast.Node, source []byte) bool {
	block := node.Parent()
	for block != nil && block.Type() != ast.TypeBlock {
		block = block.Parent()
	}
	heading, isHeading := block.(*ast.Heading)
	if !isHeading || heading.Level > 2 || heading.Lines().Len() == 0 {
		return false
	}
	start := sourceStart(block)
	if start < 0 {
		return false
	}
	if opensATXHeading(source[start:]) {
		return false
	}
	at := heading.Lines().At(heading.Lines().Len() - 1).Stop
	if at > 0 && source[at-1] != '\n' {
		next := bytes.IndexByte(source[at:], '\n')
		if next < 0 {
			return false
		}
		at += next + 1
	}
	end := bytes.IndexByte(source[at:], '\n')
	if end < 0 {
		end = len(source) - at
	}
	underline := strings.TrimLeft(string(source[at:at+end]), " \t>")
	return underline == "===" && heading.Level == 1 || underline == "---" && heading.Level == 2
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
