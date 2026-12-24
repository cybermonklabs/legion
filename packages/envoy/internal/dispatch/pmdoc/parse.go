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

	"github.com/sjawhar/envoy/dispatchbody/lineending"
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
// (parseOptions). tookDefinitions, set on one call's copy of a reader that spells reference-style
// links inline, is where its parse records whether it took a link reference definition out
// (ParseFragmentRefusingBlockHTML), since the refusal of a block of HTML after it hands no tree back.
type markdownReader struct {
	md              goldmark.Markdown
	display         bool
	stored          bool
	written         bool
	options         parseOptions
	tookDefinitions *bool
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

func ParseWithBlockIDs(markdown string, mint func() string) (*Node, error) {
	return parseStampedAt(markdown, fromStart, dropLeadingMark, NewWriteBudget(), mint)
}

// ParseRendering is Parse of markdown the renderer wrote, a read-back, whose short rows are the
// tree's: its padding spends a budget of its own (readBackBudget), not a caller write's. A code
// block's language is read decoded (renderingReader).
func ParseRendering(markdown string) (*Node, error) {
	return parseRenderingWithBlockIDs(markdown, mintBlockID)
}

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

func ParseRenderingWithBlockIDs(markdown string, mint func() string) (*Node, error) {
	return parseRenderingWithBlockIDs(markdown, mint)
}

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

type Outline struct {
	Headings    []OutlineHeading
	TypedBlocks []OutlineTypedBlock
}

type OutlineHeading struct {
	LineStart    int
	Start        int
	Within       int
	ContainerEnd int
}

type OutlineTypedBlock struct {
	Start, End int
	Within     int
}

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

func ParseForWrite(markdown string, live *Node) (*Node, error) {
	doc, _, err := ParseWritten(markdown, live)
	return doc, err
}

func ParseWritten(markdown string, live *Node) (*Node, WrittenReadBack, error) {
	doc, err := parseForWrite(markdown, live, NewWriteBudget())
	if err != nil {
		return nil, WrittenReadBack{}, err
	}
	return withWrittenReadBack(doc)
}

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

func ParseFragment(markdown string, opensDocument bool, budget *WriteBudget) (*Node, error) {
	return parseForWriteHolding(markdown, nil, nil, opensDocument, "", keepLeadingMark, budget)
}

func ParseFragmentHolding(markdown string, opensDocument bool, budget *WriteBudget, live *Node) (*Node, error) {
	return parseForWriteHolding(markdown, nil, live, opensDocument, "", keepLeadingMark, budget)
}

// ParseFragmentRefusingBlockHTML is ParseFragmentHolding refusing a block of HTML goldmark opens as
// Parse does (ErrBlockHTML), and reading every other markdown to ParseFragmentHolding's tree. A
// replace's `with` continues the text it lands in, so one that holds such a block is written there
// as inline text (docs' readReplacementWith), where the HTML opens no block, rather than as blocks
// of its own. definitions reports whether the parse took a link reference definition out of
// markdown, where it reads markdown and where it refuses a block of HTML in it: an inline read
// takes none out (ParseInline), so a `with` it took one out of is read as every write reads it.
func ParseFragmentRefusingBlockHTML(markdown string, opensDocument bool, budget *WriteBudget, live *Node) (doc *Node, definitions bool, err error) {
	reader := blockHTMLRefusingWrittenReader
	reader.tookDefinitions = &definitions
	doc, err = parseForWriteReading(reader, markdown, nil, live, opensDocument, "", keepLeadingMark, budget, nil)
	return doc, definitions, err
}

func ParseFragmentInto(markdown, parent string, budget *WriteBudget, live *Node) (*Node, error) {
	return parseForWriteHolding(markdown, nil, live, false, parent, keepLeadingMark, budget)
}

func parseForWrite(markdown string, live *Node, budget *WriteBudget) (*Node, error) {
	return parseForWriteHolding(markdown, live, live, true, "", dropLeadingMark, budget)
}

// parseForWriteIn is parseForWrite on a budget of its own, its parse of markdown read through m
// (writeMemo.read), which the write's refusals judge on a copy.
func parseForWriteIn(m *writeMemo, markdown string, live *Node) (*Node, error) {
	doc, _, err := m.read(writtenReader, LineFeeds(markdown), NewWriteBudget())
	if err != nil {
		return nil, err
	}
	return judgedWrite(m.owned(doc), live, live)
}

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
	return judgedWrite(doc, live, held)
}

// judgedWrite is doc, a write's parse over live holding held, judged by the write's own refusals,
// with the block ids live names carried into it and every other block given one.
func judgedWrite(doc, live, held *Node) (*Node, error) {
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

func LineFeeds(text string) string {
	return lineending.ToLF(text)
}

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

type BlockReadBack struct {
	Read  error
	Shape error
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
			// comment.
			label, href := autolinkText(current, source)
			link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: Null[string]()}}}
			children = appendTextPiece(children, label, append(withoutMark(active, "link"), link))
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
		nodes[0].source.code = codeSourceRung(nodes[0].Text, codeSpanFence(span, source), inSetextHeading(span, source), tallyIn(span))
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
