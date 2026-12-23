package pmdoc

import (
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/util"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// DisplayMode is which of a stored text's three readings for display ReadForDisplay makes: a
// document as it stands now, a past version of one, or the body of a comment, a message or a
// reply. The three read one text into different trees, so the mode is part of every key a tree
// is kept under (displayCacheKey, texttrees).
type DisplayMode int

const (
	// DisplayLatest is the reading of a document as it stands now: every attribute the schema
	// marks `server` takes its default (StripServerOwnedAttrs), since outside a document no
	// server wrote them, so a body's `:::ask{state="answered"}` reads as the open decision its
	// author wrote. The browser's read-only engine drops the same attributes
	// (dropServerAttributes, proof-editor's read-only-directives.ts).
	DisplayLatest DisplayMode = iota
	// DisplayVersion is the reading of a past version's text, and of the baseline a change mark
	// is drawn against: the attributes the server wrote into that text are kept, since an answer
	// a version recorded is part of what that version said.
	DisplayVersion
	// DisplayBody is the reading of a comment's, a message's (a broadcast is a message) or a
	// reply's body: DisplayLatest, and then every HTML comment in the tree's raw HTML is dropped,
	// as the browser drops it when it parses a body itself (remarkRawHtmlAsText, proof-editor's
	// raw-html.ts, the headless parser's `rawHtml: 'text'` policy). A body's author writes what
	// they like, and an agent's body ends in a `<!-- legion: … -->` footer GitHub draws as
	// nothing, so a reader of the tree the server sent must not be shown it either. A document
	// is never read in this mode: it keeps an HTML comment byte for byte and writes it back as it
	// was written, so DisplayLatest, which serves documents too, keeps the comment's node.
	DisplayBody
)

// ReadForDisplay reads markdown as the tree a reader is shown, and never refuses: a document the
// writer would not store is still a document somebody has to read. It is Parse with six
// differences, the first four of them the rules of the browser's read-only engine
// (remarkReadOnlyDirectives and remarkDecideTypedBlocks, proof-editor's read-only-directives.ts
// and typed-block-drawing.ts, and for a body remarkRawHtmlAsText, raw-html.ts), which this reading
// must agree with block for block:
//
//   - A typed block the block schema refuses, one whose content breaks its content rule, and a
//     container directive of a name the schema does not know are drawn in place as their literal
//     fence lines, the content between them read as the markdown it is (drawDisplayBlocks).
//   - A leaf directive (`::name`), a text directive (`:name{…}`), a Pandoc fenced div
//     (`::: name`) and a directive opener standing inside maxTypedNesting open directives are the
//     paragraph text the browser's tokenizer leaves them as: no parser of displayReader opens
//     them, and the nesting guard declines the opener rather than refusing the document.
//   - Under DisplayLatest and DisplayBody every server-owned attribute takes its schema default.
//   - Under DisplayBody raw HTML reads as the text a body shows for it (bodyRawHTML): every HTML
//     comment in it is dropped and what is left trimmed, and a node left with nothing goes. A
//     block of HTML left with nothing is dropped where the drawing meets it (drawDisplayHTML),
//     before the conversion and before the directive around it is decided, as the browser drops
//     the node before it wraps it in a paragraph and before it decides a typed block: the
//     container it stood in is then read exactly as one written without it. Raw HTML inside a
//     paragraph, a heading or a table cell is rewritten in the converted tree (readAsBody).
//   - A block Parse refuses reads as one paragraph of its literal text, and every other block
//     keeps its formatting.
//   - A block carries the id the markdown named for it and no other. A display tree is a thing
//     to draw, never a thing to edit: no ask row, anchor or margin card is keyed on an id this
//     read invented, because only a typed block's markdown writes an id (TypedBlockIDAttribute),
//     and a paragraph's never reaches the text. A minted id was therefore of no use to any
//     reader, cost about a tenth of a tree's bytes, and, being random, made the tree different
//     on every read - which defeats compression and leaves the kept encoding (DisplayJSON, keyed
//     by the SHA-256 of the text and the mode) holding a tree no second read would produce. The
//     browser mints what it needs itself: the editor surfaces stamp every block the server's
//     tree left unnamed as they load it (proof-editor's blockIdsPlugin, which answers the local
//     transaction setDocumentJSON dispatches), and the drawn surfaces that read `data-block-id`
//     (the margin's block offsets, the reading pane's section bar, a decision card's anchor and
//     a thread's) look blocks up by ids that stand in a stored document, which are exactly the
//     ids the markdown names.
//
// Which refusal can be answered for one block, and which only for the whole document:
//
//   - One block's. Every blockRefusal verdict (refusals.go), ErrBlockHTML among them, names the
//     block it walked to; every Validate verdict (node.go) names a node, which stands under one
//     of the document's blocks; browserListSpacing names a list; and ErrTablePadding and
//     ErrTableWidth name a table. Each of those is answered by reading the document's top-level
//     blocks one at a time (displayBlockByBlock): a block that still refuses reads as one
//     paragraph of its literal text, and the blocks around it are read as they stand.
//   - The whole document's. ErrTooManyElements (elements.go) is the weight of everything the
//     markdown makes, and the guard that carries it stops the parse part-way through, so no tree
//     reaches the blocks after it and no block can be named; a recovered panic (panic.go) leaves
//     no tree at all; and inline marks nested past maxInlineNesting leave a tree no walk may
//     enter. Each of those reads as one paragraph of literal text per part between blank lines
//     (literalDocument), which costs one pass over the markdown and no parse.
//
// The one refusal of Parse that stays a refusal of nothing here is markdown nested past
// maxNesting or maxTypedNesting: the guard declines the opener, which is then the paragraph text
// the browser's tokenizer reads it as, so there is no refusal left to answer.
//
// A U+FEFF the text starts with, a byte order mark, is dropped before anything else is read, as
// the browser's reader drops it (micromark's preprocess) and Parse does (parseMarkdown), so a
// text that starts with it is shown exactly as the same text without it: front matter behind it
// is front matter, and its first line opens the block it would open at the text's start. It is
// dropped once, from the whole text, and never from a block the read reads on its own
// (displayBlockByBlock), which stands inside the text; a second U+FEFF after it is text.
//
// The text is read with line feeds alone (LineFeeds), as every write of caller text is, since a
// text stored before that was true of a message or a comment still holds the carriage returns it
// was sent with. CR LF and a lone carriage return each end a line for the browser's reader
// (micromark's rule, proof-editor's typed-block-drawing.ts), so a read that ended a line at the
// line feed alone showed a reader lines run together where that reader's browser draws them one
// under the other: goldmark leaves the stray carriage return on the line, which is enough for a
// directive opener to be refused, and leaves a lone carriage return inside a text node, which
// HTML draws as no break at all. Normalizing here, above every split, is what keeps the whole
// read - the parse, the fence lines it draws and the literal text it falls back to - seeing one
// line ending.
//
// Every U+0000 is read as U+FFFD (nulAsReplacement) before any parser sees a byte of the text,
// as CommonMark requires of a reader (§2.3 Insecure characters), as Parse does at the same seam
// and as both browser engines do in their own preprocessor. A reader was otherwise shown a tree
// whose text, and whose attribute values, carried a character every other reading of those bytes
// carries as the replacement, and which PostgreSQL's text and jsonb cannot hold at all.
//
// It is read here, above the parse, rather than written into each node the read makes, because
// the display read takes text from the source in more places than a text node - a fence's info
// string, a link's destination, an image's alt text and title, a directive's attribute value, a
// mark's attributes, the fence lines a drawn directive shows and the literal text a refused
// block falls back to - and because the parse itself must see what the browser's parse sees:
// U+0000 is neither punctuation nor a symbol and U+FFFD is both, so the replacement ends a
// directive's name where the raw character would have stood inside it (displayDirectiveName).
func ReadForDisplay(markdown string, mode DisplayMode) *Node {
	return displayModeSteps(readForDisplay(markdown, mode, unvisitedDisplay{}), mode)
}

func displayModeSteps(doc *Node, mode DisplayMode) *Node {
	if mode != DisplayVersion {
		StripServerOwnedAttrs(doc)
	}
	if mode == DisplayBody {
		readAsBody(doc)
	}
	return doc
}

func readForDisplay(markdown string, mode DisplayMode, visit displayVisitor) *Node {
	unmarked, _ := text.WithoutLeadingMark(markdown)
	return displayDocument(nulAsReplacement(LineFeeds(unmarked)), mode, visit)
}

type displayVisitor interface {
	spans(body int, spans []textRange)
	parsed(root ast.Node, body []byte, offset int)
	drawn(root ast.Node, body []byte, offset int)
	literal()
}

type unvisitedDisplay struct{}

func (unvisitedDisplay) spans(int, []textRange)       {}
func (unvisitedDisplay) parsed(ast.Node, []byte, int) {}
func (unvisitedDisplay) drawn(ast.Node, []byte, int)  {}
func (unvisitedDisplay) literal()                     {}

var displayReader = markdownReader{display: true, md: goldmark.New(
	goldmark.WithParser(parser.NewParser(
		parser.WithBlockParsers(blockParsers()...),
		parser.WithInlineParsers(inlineParsers(editorRules)...),
		parser.WithParagraphTransformers(util.Prioritized(linkReferenceDefinitions{parser.LinkReferenceParagraphTransformer}, 100)),
	)),
	goldmark.WithExtensions(linkify{}, lazyAwareTable{}, taskList{}, footnotes{}),
	goldmark.WithParserOptions(
		parser.WithBlockParsers(
			util.Prioritized(elementBlockCounter{}, -1),
			util.Prioritized(frontmatterAttempt{nestingGuard{BlockParser: &typedDirectiveParser{display: true}}}, 950),
			util.Prioritized(lineRecordingParagraph{parser.NewParagraphParser()}, 999),
		),
		parser.WithInlineParsers(util.Prioritized(elementInlineCounter{}, -1)),
	),
)}

func displayDocument(markdown string, mode DisplayMode, visit displayVisitor) (doc *Node) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("pmdoc: the display read panicked", "panic", recovered, "stack", string(debug.Stack()))
			doc = literalDocument(markdown)
			visit.literal()
		}
	}()
	source := []byte(markdown)
	front, rest, unclosedFrontmatter := parseFrontmatterBlock(source)
	body := source[rest:]
	root, context, err := displayRoot(body, unclosedFrontmatter, NewWriteBudget())
	if err != nil {
		visit.literal()
		return literalDocument(markdown)
	}
	spans := displaySpans(body, root)
	visit.spans(rest, spans)
	visit.parsed(root, body, 0)
	children, err := displayChildren(body, root, context, mode)
	if err == nil {
		visit.drawn(root, body, 0)
	} else {
		children = displayBlockByBlock(body, spans, mode, visit)
	}
	if front != nil {
		children = append([]*Node{front}, children...)
	}
	if len(children) == 0 {
		children = []*Node{{Type: "paragraph"}}
	}
	return &Node{Type: "doc", Children: children}
}

func displayRoot(body []byte, unclosedFrontmatter bool, budget *WriteBudget) (ast.Node, parser.Context, error) {
	root, count, context, err := displayReader.read(body, unclosedFrontmatter, budget, 0)
	if err != nil {
		return nil, nil, err
	}
	count.weigh(root, body)
	if refusal := count.refusal(body, 1); refusal != nil {
		return nil, nil, refusal
	}
	return root, context, nil
}

func displayChildren(body []byte, root ast.Node, context parser.Context, mode DisplayMode) ([]*Node, error) {
	if padding, _ := context.Get(tablePaddingErrorKey).(error); padding != nil {
		return nil, padding
	}
	if err := browserListSpacing(root, body); err != nil {
		return nil, err
	}
	drawDisplayBlocks(root, body, mode)
	if err := displayRefusals(root, body); err != nil {
		return nil, err
	}
	doc, err := parseBlock(root, body, footnoteLabels(root), 0)
	if err != nil {
		return nil, err
	}
	sortNodeMarks(doc)
	for _, child := range doc.Children {
		if !isBlockNodeType(child.Type) {
			return nil, errUnreadableForDisplay
		}
		if err := child.Validate(); err != nil {
			return nil, err
		}
	}
	return doc.Children, nil
}

var errUnreadableForDisplay = fmt.Errorf("%w: the display read cannot hold this block at a document's level", ErrSchema)

type textRange struct{ start, stop int }

func displaySpans(body []byte, root ast.Node) []textRange {
	var spans []textRange
	for block := root.FirstChild(); block != nil; block = block.NextSibling() {
		start := sourceStart(block)
		if start < 0 || (len(spans) > 0 && start <= spans[len(spans)-1].start) {
			continue
		}
		if len(spans) > 0 {
			spans[len(spans)-1].stop = start
		}
		spans = append(spans, textRange{start: start, stop: len(body)})
	}
	if len(spans) == 0 {
		return []textRange{{start: 0, stop: len(body)}}
	}
	spans[0].start = 0
	return spans
}

func displayBlockByBlock(body []byte, spans []textRange, mode DisplayMode, visit displayVisitor) []*Node {
	budget := NewWriteBudget()
	children := make([]*Node, 0, len(spans))
	for _, span := range spans {
		children = append(children, displaySpanNodes(body[span.start:span.stop], span.start, budget, mode, visit)...)
	}
	return children
}

func displaySpanNodes(part []byte, offset int, budget *WriteBudget, mode DisplayMode, visit displayVisitor) []*Node {
	if root, context, err := displayRoot(part, false, budget); err == nil {
		visit.parsed(root, part, offset)
		if children, err := displayChildren(part, root, context, mode); err == nil {
			visit.drawn(root, part, offset)
			return children
		}
	}
	text := strings.Trim(string(part), "\n")
	if strings.TrimLeft(text, " \t\n") == "" {
		return nil
	}
	return []*Node{{Type: "paragraph", Children: displayLiteral(text)}}
}

func literalDocument(markdown string) *Node {
	doc := &Node{Type: "doc"}
	for _, part := range displayParts(markdown) {
		doc.Children = append(doc.Children, &Node{Type: "paragraph", Children: displayLiteral(part)})
	}
	if len(doc.Children) == 0 {
		doc.Children = []*Node{{Type: "paragraph"}}
	}
	return doc
}

func displayParts(text string) []string {
	var parts []string
	for rest := text; rest != ""; {
		line, tail, _ := strings.Cut(rest, "\n")
		rest = tail
		if strings.Trim(line, " \t\r") == "" {
			continue
		}
		part := strings.Builder{}
		part.WriteString(line)
		for rest != "" {
			line, tail, _ = strings.Cut(rest, "\n")
			if strings.Trim(line, " \t\r") == "" {
				break
			}
			rest = tail
			part.WriteByte('\n')
			part.WriteString(line)
		}
		parts = append(parts, part.String())
	}
	return parts
}

func displayLiteral(text string) []*Node {
	lines := strings.Split(text, "\n")
	room := len(lines) - 1
	for _, line := range lines {
		if line != "" {
			room++
		}
	}
	children := make([]*Node, 0, room)
	for index, line := range lines {
		if index > 0 {
			children = append(children, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}})
		}
		if line != "" {
			children = append(children, &Node{Type: "text", Text: line})
		}
	}
	return children
}

var kindDisplayText = ast.NewNodeKind("DisplayText")

type displayText struct {
	ast.BaseBlock
	text string
}

func (n *displayText) Dump(source []byte, level int) {
	ast.DumpHelper(n, source, level, nil, nil)
}

func (n *displayText) Kind() ast.NodeKind {
	return kindDisplayText
}

var kindDisplayHTML = ast.NewNodeKind("DisplayHTML")

type displayHTML struct {
	ast.BaseBlock
	value string
}

func (n *displayHTML) Dump(source []byte, level int) {
	ast.DumpHelper(n, source, level, nil, nil)
}

func (n *displayHTML) Kind() ast.NodeKind {
	return kindDisplayHTML
}

var displayFillAttr = []byte("pmdoc-display-fill-paragraph")

func drawDisplayBlocks(parent ast.Node, source []byte, mode DisplayMode) {
	for child := parent.FirstChild(); child != nil; {
		next := child.NextSibling()
		if entersDisplayBlocks(child) {
			drawDisplayBlocks(child, source, mode)
		}
		switch block := child.(type) {
		case *typedDirective:
			drawDisplayDirective(parent, block, source)
		case *ast.HTMLBlock:
			drawDisplayHTML(parent, block, source, mode)
		default:
			drawn := child.Kind() == kindDisplayText || child.Kind() == kindDisplayHTML
			if child.Type() == ast.TypeBlock && !convertedBlocks[child.Kind()] && !drawn {
				parent.ReplaceChild(parent, child, displayTextOf(child, source))
			}
		}
		child = next
	}
}

func entersDisplayBlocks(node ast.Node) bool {
	switch node.Kind() {
	case ast.KindBlockquote, ast.KindList, ast.KindListItem, kindTypedDirective, extensionast.KindFootnote:
		return true
	}
	return false
}

func drawDisplayDirective(parent ast.Node, directive *typedDirective, source []byte) {
	if values, known := displayTypedValues(directive); known {
		if fill, fits := displayContentFit(directive.Name, displayChildTypes(directive)); fits {
			directive.values = values
			if fill {
				directive.SetAttribute(displayFillAttr, true)
			}
			return
		}
	}
	opening := &displayText{text: displayOpeningLine(directive, source)}
	opening.SetPos(startOf(directive))
	parent.InsertBefore(parent, directive, opening)
	for child := directive.FirstChild(); child != nil; {
		next := child.NextSibling()
		directive.RemoveChild(directive, child)
		parent.InsertBefore(parent, directive, child)
		child = next
	}
	if closing := displayClosingFence(directive, source); closing != "" {
		fence := &displayText{text: closing}
		fence.SetPos(directive.closer)
		parent.InsertBefore(parent, directive, fence)
	}
	parent.RemoveChild(parent, directive)
}

func displayOpeningLine(directive *typedDirective, source []byte) string {
	start := startOf(directive)
	stop := start
	for stop < len(source) && source[stop] != '\n' && source[stop] != '\r' {
		stop++
	}
	return string(source[start:stop])
}

func displayClosingFence(directive *typedDirective, source []byte) string {
	if !directive.Closed || directive.closer < 0 || directive.closer > len(source) {
		return ""
	}
	stop := directive.closer
	for stop < len(source) && source[stop] != '\n' && source[stop] != '\r' {
		stop++
	}
	colons := fenceColons(string(source[directive.closer:stop]))
	if colons == 0 {
		return ""
	}
	return strings.Repeat(":", colons)
}

func displayTextOf(block ast.Node, source []byte) *displayText {
	node := &displayText{text: strings.TrimRight(segmentsText(block.Lines(), source), "\n")}
	node.SetPos(max(sourceStart(block), 0))
	return node
}

func displayHTMLOf(block *ast.HTMLBlock, source []byte) *displayHTML {
	value := segmentsText(block.Lines(), source)
	if block.HasClosure() {
		value += string(block.ClosureLine.Value(source))
	}
	node := &displayHTML{value: strings.TrimLeft(strings.TrimRight(value, "\n"), " \t")}
	node.SetPos(max(sourceStart(block), 0))
	return node
}

func drawDisplayHTML(parent ast.Node, block *ast.HTMLBlock, source []byte, mode DisplayMode) {
	drawn := displayHTMLOf(block, source)
	if mode == DisplayBody {
		drawn.value = bodyRawHTML(drawn.value)
		if drawn.value == "" {
			parent.RemoveChild(parent, block)
			return
		}
	}
	parent.ReplaceChild(parent, block, drawn)
}

func displayTypedValues(directive *typedDirective) (Attrs, bool) {
	typ, known := typedBlock(directive.Name)
	if !known {
		return Attrs{}, false
	}
	if err := undeclaredAttributes(directive.Name, directive.Attrs, typ.Attributes); err != nil {
		return Attrs{}, false
	}
	values := Attrs{Block: defaultAttributes(typ)}
	for name, raw := range directive.Attrs {
		if name == BlockIDAttr {
			values.BlockID = Some(raw.(string))
			continue
		}
		definition := typ.Attributes.Get(name)
		if !definition.InMarkdown() {
			continue
		}
		value, err := parseStoredTypedAttributeValue(directive.Name, name, definition, raw)
		if err != nil {
			return Attrs{}, false
		}
		values.Block[name] = value
	}
	return values, true
}

func displayChildTypes(directive *typedDirective) []string {
	types := make([]string, 0, directive.ChildCount())
	for child := directive.FirstChild(); child != nil; child = child.NextSibling() {
		types = append(types, displayNodeType(child))
	}
	return types
}

func displayNodeType(block ast.Node) string {
	switch current := block.(type) {
	case *ast.Paragraph, *ast.TextBlock, *displayText, *displayHTML:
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
	case *ast.FencedCodeBlock, *ast.CodeBlock:
		return "code_block"
	case *ast.ThematicBreak:
		return "hr"
	case *typedDirective:
		return current.Name
	}
	switch block.Kind() {
	case extensionast.KindFootnote:
		return "footnote_definition"
	case extensionast.KindTable:
		return "table"
	}
	return ""
}

func displayContentFit(name string, children []string) (fill, fits bool) {
	typ, known := typedBlock(name)
	if !known {
		return false, false
	}
	content := children
	for len(content) > 0 && AdmitsAfterContent(name, content[len(content)-1]) {
		content = content[:len(content)-1]
	}
	empty := len(content) == 0 && len(children) > 0
	switch typ.Content {
	case BlockContentBlocks:
		for _, child := range content {
			if !isBlockNodeType(child) {
				return false, false
			}
		}
		return empty, true
	case BlockContentParagraphs:
		for _, child := range content {
			if child != "paragraph" {
				return false, false
			}
		}
		return empty, true
	case BlockContentParagraphsOptionalBulletList:
		rest := content
		for len(rest) > 0 && rest[0] == "paragraph" {
			rest = rest[1:]
		}
		if len(rest) > 0 && rest[0] == "bullet_list" {
			rest = rest[1:]
		}
		if len(rest) > 0 {
			return false, false
		}
		return len(children) > 0 && children[0] != "paragraph", true
	}
	return false, false
}

func displayRefusals(root ast.Node, source []byte) error {
	htmlFlow := htmlFlowLines(root)
	return ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node.(type) {
		case *ast.Paragraph, *ast.TextBlock:
			return ast.WalkSkipChildren, nil
		case *displayText, *displayHTML:
			return ast.WalkSkipChildren, nil
		case *typedDirective:
			return ast.WalkContinue, nil
		}
		if err := blockRefusal(node, source, 1, htmlFlow); err != nil {
			return ast.WalkStop, err
		}
		switch node.(type) {
		case *ast.Heading, *extensionast.TableCell:
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
}

func parseDisplayDirectiveOpen(line string) (string, BlockValues, bool) {
	colons := colonRun(line)
	if colons < 3 {
		return "", nil, false
	}
	name, rest, ok := displayDirectiveName(line[colons:])
	if !ok {
		return "", nil, false
	}
	if strings.HasPrefix(rest, "[") {
		if rest, ok = displayDirectiveLabel(rest); !ok {
			return "", nil, false
		}
	}
	attrs := BlockValues{}
	if strings.HasPrefix(rest, "{") {
		inner, after, closed := displayDirectiveAttributes(rest)
		if !closed {
			return "", nil, false
		}
		parsed, err := parseDirectiveAttributes(inner)
		if err != nil {
			return "", nil, false
		}
		attrs, rest = parsed, after
	}
	if strings.Trim(rest, " \t") != "" {
		return "", nil, false
	}
	return name, attrs, true
}

func displayDirectiveName(rest string) (string, string, bool) {
	if rest == "" {
		return "", "", false
	}
	char, size := utf8.DecodeRuneInString(rest)
	if jsWhitespace(char) || directivePunctuation(char) {
		return "", "", false
	}
	end, last := size, char
	for end < len(rest) {
		next, width := utf8.DecodeRuneInString(rest[end:])
		if jsWhitespace(next) || directivePunctuation(next) && next != '-' && next != '_' {
			break
		}
		end, last = end+width, next
	}
	if last == '-' || last == '_' {
		return "", "", false
	}
	return rest[:end], rest[end:], true
}

func directivePunctuation(char rune) bool {
	return unicode.IsPunct(char) || unicode.IsSymbol(char)
}

func displayDirectiveLabel(rest string) (string, bool) {
	balance := 0
	for index := 1; index < len(rest); index++ {
		switch rest[index] {
		case '[':
			if balance++; balance > maxDirectiveLabelBrackets {
				return "", false
			}
		case ']':
			if balance == 0 {
				return rest[index+1:], true
			}
			balance--
		case '\\':
			if index+1 < len(rest) && strings.IndexByte(`[\]`, rest[index+1]) >= 0 {
				index++
			}
		}
	}
	return "", false
}

const maxDirectiveLabelBrackets = 32

func displayDirectiveAttributes(rest string) (inner, after string, closed bool) {
	quote := byte(0)
	for index := 1; index < len(rest); index++ {
		switch char := rest[index]; {
		case quote != 0:
			if char == quote {
				quote = 0
			}
		case char == '"' || char == '\'':
			quote = char
		case char == '}':
			return rest[1:index], rest[index+1:], true
		}
	}
	return "", "", false
}
