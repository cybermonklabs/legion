package pmdoc

import (
	"encoding/hex"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/util"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type DisplayMode int

const (
	DisplayLatest DisplayMode = iota
	DisplayVersion
	DisplayBody
	// DisplayAnswer reads the answer of a short card, whose page draws each single line break in a
	// paragraph as a break where every other mode reads a space.
	DisplayAnswer
	// DisplayQuoteVersion adds source addresses to the saved reading tree.
	// The ordinal distinguishes repeated prose, and the digest keeps changed words from inheriting an address.
	// Front matter uses ordinal zero to preserve the addresses of the blocks that follow it.
	DisplayQuoteVersion
)

func ReadForDisplay(markdown string, mode DisplayMode) *Node {
	return displayModeSteps(readForDisplay(markdown, mode, unvisitedDisplay{}), mode)
}

func displayModeSteps(doc *Node, mode DisplayMode) *Node {
	if mode == DisplayQuoteVersion {
		nameSavedQuoteBlocks(doc, "")
	} else if mode != DisplayVersion {
		StripServerOwnedAttrs(doc)
	}
	if mode == DisplayBody {
		readAsBody(doc)
	}
	return doc
}

const savedQuoteBlockPrefix = "saved-quote-"

func IsSavedQuoteBlockID(id string) bool {
	digest, ok := strings.CutPrefix(id, savedQuoteBlockPrefix)
	if !ok || len(digest) != 64 {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func nameSavedQuoteBlocks(doc *Node, target string) (found *Node) {
	used := make(map[string]bool)
	Walk(doc, func(node *Node) bool {
		if id := node.ID(); id != "" {
			used[id] = true
		}
		return true
	})
	ordinal := 0
	Walk(doc, func(node *Node) bool {
		if isTextblock(node.Type) {
			ordinal++
		} else if node.Type != "frontmatter" {
			return true
		}
		words := TextContent(node)
		if node.ID() == "" && strings.TrimSpace(words) != "" {
			digest := TextSum(strconv.Itoa(ordinal) + "\x00" + node.Type + "\x00" + words)
			id := savedQuoteBlockPrefix + hex.EncodeToString(digest[:])
			if !used[id] {
				node.SetID(id)
				if id == target {
					found = node
				}
			}
		}
		return found == nil
	})
	return found
}

func SavedQuoteBlockText(markdown, id string) (string, bool, error) {
	doc := ReadForDisplay(markdown, DisplayVersion)
	found := nameSavedQuoteBlocks(doc, id)
	if found == nil {
		return "", false, nil
	}
	body, err := Render(&Node{Type: "doc", Children: []*Node{found}})
	return strings.TrimSuffix(body, "\n"), true, err
}

func readForDisplay(markdown string, mode DisplayMode, visit displayVisitor) *Node {
	unmarked, _ := text.WithoutLeadingMark(markdown)
	return displayDocument(nulAsReplacement(lineending.ToLF(unmarked)), mode, visit)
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
	if !budget.spendDisplayLinks(root) {
		return nil, nil, ErrTooManyElements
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
	if mode == DisplayAnswer {
		keepLineBreaks(root)
	}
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

var keptLineBreakAttr = []byte("keptLineBreak")

func keepLineBreaks(root ast.Node) {
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if line, ok := node.(*ast.Text); ok && entering && (line.SoftLineBreak() || line.HardLineBreak()) {
			line.SetAttribute(keptLineBreakAttr, true)
		}
		return ast.WalkContinue, nil
	})
}

func keepsLineBreak(line *ast.Text) bool {
	_, kept := line.Attribute(keptLineBreakAttr)
	return kept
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
		parsed, err := parseDirectiveAttributes(inner, nil, 0)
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
