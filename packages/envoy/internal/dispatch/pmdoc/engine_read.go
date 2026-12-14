package pmdoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/text/plain"
)

// This file is the document service's reading of Markdown through the editor's engine (engine.go):
// each read policy the package's readers take, as an option of the engine's one assembly, and the
// steps the service takes on the engine's tree before a caller sees it: the content rules
// (validateWithin), a table's short rows padded on the caller's budget and its wide rows refused,
// and the elements a write's Markdown makes weighed against its budget.

// serverRead is the read every reader of a document's Markdown that may refuse it takes: a soft
// break read as a space, raw HTML kept as written, typed blocks held to the block schema with the
// document service's checks (the engine's strict reader), and no id minted, since this package
// mints the ids a caller asks for.
var serverRead = mdengine.ReadPolicy{
	SoftBreaks:  mdengine.SoftBreaksSpace,
	RawHTML:     mdengine.RawHTMLRefuse,
	TypedBlocks: mdengine.TypedBlocksStrict,
}

// drawnRead is the read of what the browser draws, which refuses nothing: a typed block the schema
// refuses is drawn as its lines (the engine's read-only reader).
var drawnRead = mdengine.ReadPolicy{
	SoftBreaks:  mdengine.SoftBreaksSpace,
	RawHTML:     mdengine.RawHTMLRefuse,
	TypedBlocks: mdengine.TypedBlocksReadOnly,
}

// readOptions is how one read takes markdown.
type readOptions struct {
	// policy is the engine's read, serverRead where it is the zero policy.
	policy mdengine.ReadPolicy
	// frontmatter reads a closed front-matter block opening the markdown as front matter; without
	// it such a block reads as the blocks its lines make, as anywhere after a document's start.
	frontmatter bool
	// within is the type of the block whose children the markdown's blocks are, "" for a
	// document's (validateWithin).
	within string
	// budget is the caller write's: the cells its tables' short rows are padded with, and, where
	// it counts elements, the elements the markdown makes. nil pads nothing and counts nothing.
	budget *WriteBudget
	// at is where markdown stands in what the caller wrote, which a refusal's line counts from;
	// the bytes at.server names are the server's and charge no element.
	at origin
	// syntax asks the engine for the syntax tree with its places.
	syntax bool
	// settleTables gives display reads the service's table shape; other drawn reads need the
	// browser's unpadded rows.
	settleTables bool
	// measure asks the engine what the markdown's elements weigh (engineReading.elements),
	// against no limit, where budget counts none.
	measure bool
	// leading says whether markdown is a whole text, whose leading U+FEFF the engine drops as a
	// byte order mark, or a piece of one, whose leading U+FEFF is its first character
	// (leadingMark).
	leading leadingMark
}

// engineReading is one read of markdown: the tree, each block's span in markdown and, where the
// read asked for them, the syntax tree, the question blocks it declares and the weight of its
// elements. Every offset is a byte offset into the markdown the caller gave.
type engineReading struct {
	doc       *Node
	spans     []mdengine.BlockSpan
	syntax    *mdengine.SyntaxNode
	askBlocks []mdengine.AskBlock
	elements  int
}

// readMarkdown reads markdown through the engine under options and takes the document service's
// steps on its tree (this file's doc says which). A refusal of the engine's strict reader is
// ErrSchema, or the sentinel its kind names (engineRefusal), its line counted from options.at.
//
// A lone carriage return ends a line, as a line feed does, so markdown holding one is read with
// each written as a line feed in place, which moves no offset. Where that reading is refused, the
// markdown is read as it was before lone carriage returns ended lines, each one text
// (loneCRsAsText), so a text stored then reads as it did; that reading spends the budget as it
// stood before the first, and where it is refused too the first reading's refusal stands.
func readMarkdown(markdown string, options readOptions) (reading engineReading, err error) {
	defer recoverPanic(&reading, &err, "reading markdown")
	lineFeeds, held := loneCRsToLineFeeds(markdown)
	if !held {
		return readEngineSource(markdown, options, 0)
	}
	var before WriteBudget
	if options.budget != nil {
		before = *options.budget
	}
	reading, err = readEngineSource(lineFeeds, options, 0)
	if err == nil {
		return reading, nil
	}
	text, placeholder := loneCRsAsText(markdown)
	if placeholder == 0 {
		return reading, err
	}
	var spent WriteBudget
	if options.budget != nil {
		spent = *options.budget
		*options.budget = before
	}
	if legacy, legacyErr := readEngineSource(text, options, placeholder); legacyErr == nil {
		return legacy, nil
	}
	if options.budget != nil {
		*options.budget = spent
	}
	return reading, err
}

// loneCRsToLineFeeds is markdown with each lone carriage return - one no line feed follows -
// written as a line feed, and whether it held one.
func loneCRsToLineFeeds(markdown string) (string, bool) {
	index := 0
	for index < len(markdown) {
		next := strings.IndexByte(markdown[index:], '\r')
		if next < 0 {
			return markdown, false
		}
		index += next
		if index+1 == len(markdown) || markdown[index+1] != '\n' {
			break
		}
		index += 2
	}
	if index == len(markdown) {
		return markdown, false
	}
	written := []byte(markdown)
	for ; index < len(written); index++ {
		if written[index] == '\r' && (index+1 == len(written) || written[index+1] != '\n') {
			written[index] = '\n'
		}
	}
	return string(written), true
}

// loneCRsAsText is markdown with each lone carriage return written as a control character the
// markdown holds nowhere, nor the JSON escape of, which the engine reads as text and
// readEngineSource writes back as the carriage return, and that character; 0 where the markdown
// holds every candidate.
func loneCRsAsText(markdown string) (string, byte) {
	var placeholder byte
	for candidate := byte(0x01); candidate <= 0x08; candidate++ {
		if strings.IndexByte(markdown, candidate) < 0 && !strings.Contains(markdown, fmt.Sprintf(`\u%04x`, candidate)) {
			placeholder = candidate
			break
		}
	}
	if placeholder == 0 {
		return "", 0
	}
	written := []byte(markdown)
	for index := range written {
		if written[index] == '\r' && (index+1 == len(written) || written[index+1] != '\n') {
			written[index] = placeholder
		}
	}
	return string(written), placeholder
}

// restoreLoneCRs writes placeholder back as the carriage return it stands for in every string of
// result (loneCRsAsText): the document's, the syntax tree's and the question blocks'.
func restoreLoneCRs(result *mdengine.ReadResult, placeholder byte) {
	escaped := fmt.Sprintf(`\u%04x`, placeholder)
	result.Doc = bytes.ReplaceAll(result.Doc, []byte(escaped), []byte(`\r`))
	restore := func(value *string) {
		if value != nil {
			*value = strings.ReplaceAll(*value, string(rune(placeholder)), "\r")
		}
	}
	if result.Syntax != nil {
		walkSyntax(result.Syntax, func(node *mdengine.SyntaxNode) bool {
			for _, field := range []*string{node.Value, node.Name, node.URL, node.Alt, node.Title, node.Lang, node.Meta, node.Label, node.Identifier} {
				restore(field)
			}
			for _, value := range node.Attributes {
				restore(value)
			}
			return true
		})
	}
	for index := range result.AskBlocks {
		restore(&result.AskBlocks[index].ID)
	}
}

// readEngineSource is readMarkdown of markdown that holds no lone carriage return but where
// placeholder, a character loneCRsAsText wrote for one, stands.
func readEngineSource(markdown string, options readOptions, placeholder byte) (engineReading, error) {
	policy := options.policy
	if policy == (mdengine.ReadPolicy{}) {
		policy = serverRead
	}
	policy.Within = options.within
	// The engine reads a closed front-matter block opening the markdown as front matter, and drops
	// one U+FEFF the markdown starts with as a byte order mark. A piece of a text whose first
	// character is U+FEFF, and a read that takes no front matter, read the markdown after a line
	// ending, which opens no block, so the mark stands at no text's first byte and is read as the
	// character it is, and a front-matter block's lines read as they read anywhere after a
	// document's start; every place the engine answers is moved back over it.
	source, inserted := markdown, -1
	switch {
	case options.leading == keepLeadingMark && strings.HasPrefix(markdown, plain.ByteOrderMark):
		inserted = 0
		source = "\n" + markdown
	case (!options.frontmatter || policy.Inline) && opensFrontMatter(markdown):
		_, inserted = plain.WithoutLeadingMark(markdown)
		source = markdown[:inserted] + "\n" + markdown[inserted:]
	}
	// A write that counts elements has the engine weigh the syntax tree against what its budget
	// has left, before the engine builds the document (element-budget.ts in packages/proof-editor),
	// with the bytes the server wrote ahead of the caller's markdown weighing nothing.
	counting := options.budget != nil && options.budget.elements.limit > 0
	if counting || options.measure {
		remaining, limit, nodes, padding := measuredElements, measuredElements, 0, measuredElements
		if counting {
			remaining = options.budget.elements.limit - options.budget.elements.made
			limit = options.budget.elements.limit
			nodes = options.budget.elements.nodes
			padding = options.budget.limit - options.budget.cells
		}
		server := options.at.server
		if inserted >= 0 && server > inserted {
			server++
		}
		policy.Elements = &mdengine.ElementBudget{Remaining: remaining, Server: server, Limit: limit, Nodes: nodes, Padding: padding}
	}
	e, err := engine()
	if err != nil {
		return engineReading{}, err
	}
	result, err := readShared(e, source, policy, options.syntax)
	if err != nil {
		if padding, ok := paddingRefused(err); ok {
			// The engine counted the read's tables and their cells up to the last table past what
			// the write's tables may add; the budget is moved to just before that table so the
			// refusal names it with the write's totals, as a read of the tree would.
			options.budget.tables += padding.Tables - 1
			options.budget.cells += padding.Cells - (padding.Implied - padding.Written)
			return engineReading{}, options.budget.add(tablePadding{written: padding.Written, implied: padding.Implied})
		}
		if at, stopped, ok := elementsPassedAt(err); ok {
			if inserted >= 0 && at > inserted {
				at--
			}
			options.budget.elements.made = options.budget.elements.limit + 1
			passing := "passing that at line"
			if stopped {
				passing = "too many to read past line"
			}
			return engineReading{}, options.budget.elements.tooMany("markdown", passing,
				options.at.line+lineOf(markdown, at), "; an upload of data rather than prose can go up as a file of another content type")
		}
		return engineReading{}, namedRefusal(refusalAt(err, options.at.line, inserted >= 0), markdown, options.at.line)
	}
	if result.Syntax != nil && (placeholder != 0 || inserted >= 0) {
		if result.Syntax, err = cloneSyntax(result.Syntax); err != nil {
			return engineReading{}, err
		}
	}
	if placeholder != 0 {
		restoreLoneCRs(&result, placeholder)
	}
	if inserted >= 0 {
		unshift(&result, inserted)
	}
	doc, err := decodeEngineTree(result.Doc, options.within, options.budget)
	if err != nil {
		return engineReading{}, err
	}
	if options.within != "" {
		dropFilledFirstParagraph(doc, result.Blocks)
	}
	// The service pads short rows in what it stores and displays; other reads of what the browser
	// draws keep the rows as the engine read them.
	var padded []paddedRow
	if policy.TypedBlocks == mdengine.TypedBlocksStrict || options.settleTables {
		padded = settleTables(doc, result.Blocks)
	}
	elements := result.Elements
	if counting {
		options.budget.elements.nodes += result.GuardNodes
		options.budget.elements.spend(elements, 0)
	}
	for _, row := range padded {
		weight := tableCellWeight * row.cells
		elements += weight
		if counting && !options.budget.elements.spend(weight, 0) {
			return engineReading{}, options.budget.elements.tooMany("markdown", "passing that at line",
				options.at.line+lineOf(markdown, max(row.from, 0)), "; an upload of data rather than prose can go up as a file of another content type")
		}
	}
	return engineReading{doc: doc, spans: result.Blocks, syntax: result.Syntax, askBlocks: result.AskBlocks, elements: elements}, nil
}

// measuredElements is the budget a read that only measures its elements weighs them against:
// more than any markdown the engine reads can make.
const measuredElements = 1 << 50

// elementsPassedAt is the byte offset where the engine's count of a read's elements passed its
// budget, where err is that refusal (mdengine.ReadPolicy.Elements), and whether the count that
// passed it was the one the engine's parse keeps as it reads, which stopped the parse there before
// the rest was read, rather than the weight of the whole tree.
func elementsPassedAt(err error) (at int, stopped, ok bool) {
	var refusal *mdengine.Refusal
	if !errors.As(err, &refusal) || refusal.Kind != "elements" {
		return 0, false, false
	}
	var passed struct {
		At      int
		Stopped bool
	}
	if json.Unmarshal([]byte(refusal.Message), &passed) != nil {
		return 0, false, false
	}
	return passed.At, passed.Stopped, true
}

// enginePadding is the engine's refusal of a read's table padding (mdengine.ReadPolicy.Elements).
type enginePadding struct {
	Tables, Cells, Written, Implied int
}

// paddingRefused is the padding the engine refused, where err is that refusal.
func paddingRefused(err error) (enginePadding, bool) {
	var refusal *mdengine.Refusal
	var padding enginePadding
	if !errors.As(err, &refusal) || refusal.Kind != "tablePadding" || json.Unmarshal([]byte(refusal.Message), &padding) != nil {
		return enginePadding{}, false
	}
	return padding, true
}

// opensFrontMatter reports whether markdown, past a byte-order mark, opens with a line the engine
// may read as a front-matter block's opening fence: `---` and nothing after it but spaces and tabs.
func opensFrontMatter(markdown string) bool {
	markdown = strings.TrimPrefix(markdown, "\ufeff")
	line, _, _ := strings.Cut(markdown, "\n")
	return strings.TrimRight(strings.TrimSuffix(line, "\r"), " \t") == "---"
}

// refusalLinePrefix is the line a strict reader's refusal names at the start of its words.
var refusalLinePrefix = regexp.MustCompile(`^line (\d+)`)

// refusalAt is err, the engine's answer to a read, with the line a refusal names counted in what
// the caller wrote: firstLine is the number of the markdown's first line there, and inserted says
// the read took a line ending ahead of the markdown (readMarkdown).
func refusalAt(err error, firstLine int, inserted bool) error {
	var refusal *mdengine.Refusal
	if !errors.As(err, &refusal) || refusal.Line == 0 || firstLine == 1 && !inserted {
		return err
	}
	line := refusal.Line + firstLine - 1
	if inserted {
		line--
	}
	moved := *refusal
	moved.Line = line
	moved.Message = refusalLinePrefix.ReplaceAllString(refusal.Message, "line "+strconv.Itoa(line))
	return &moved
}

// blockHTMLReason is why a block of HTML cannot be stored, after the line that opens it.
const blockHTMLReason = "opens a block of HTML, which the document holds nowhere; escape the < to write it as text"

// attributeReadRefusal names an attribute whose reader refused its value. A block[] value is
// refused as ErrBlockPointer too; the installed schema distinguishes it from an ask attribute,
// whose refusal has the same form.
var attributeReadRefusal = regexp.MustCompile(`^(typed block "([^"]*)" attribute "([^"]*)": )(.*)$`)

// namedRefusal is engineRefusal of err, with the refusals the strict reader answers as facts for
// this package to word: a table row wider than its table (wideRow), an attribute's block reference
// (ErrBlockPointer), and an HTML block on its line (ErrBlockHTML) naming that line as markdown
// writes it, firstLine being the number its first line has in what the caller wrote.
func namedRefusal(err error, markdown string, firstLine int) error {
	var refusal *mdengine.Refusal
	if !errors.As(err, &refusal) {
		return engineRefusal(err)
	}
	if match := attributeReadRefusal.FindStringSubmatch(refusal.Message); match != nil {
		attributes, _ := BlockTypeAttributes(match[2])
		if attributes.Get(match[3]).Kind == BlockAttributeBlockList {
			return &engineReadRefusal{refusal: refusal, err: fmt.Errorf("%w: %s%w: %s", ErrSchema, match[1], ErrBlockPointer, match[4])}
		}
	}
	if refusal.Kind == "wideRow" {
		var row struct {
			Cells, Width int
			Written      string
			FirstBlock   bool
		}
		if json.Unmarshal([]byte(refusal.Message), &row) != nil {
			return engineRefusal(err)
		}
		wide := wideRow{cells: row.Cells, width: row.Width, opening: openingWords(row.Written), firstBlock: row.FirstBlock}
		return &engineReadRefusal{refusal: refusal, err: fmt.Errorf("%w: %w", ErrSchema, wide)}
	}
	if refusal.Kind != "blockHtml" || refusal.Line == 0 {
		return engineRefusal(err)
	}
	written := ""
	if index := refusal.Line - firstLine; index >= 0 {
		lines := strings.Split(LineFeeds(markdown), "\n")
		if index < len(lines) {
			written = lines[index]
		}
	}
	return &engineReadRefusal{refusal: refusal, err: fmt.Errorf("%w: line %d, %q, %s", ErrBlockHTML, refusal.Line, written, blockHTMLReason)}
}

// unshift moves every place of result back over the line ending a read took at inserted.
func unshift(result *mdengine.ReadResult, inserted int) {
	result.MovePlaces(func(offset int) int {
		if offset > inserted {
			return offset - 1
		}
		return offset
	})
}

// decodeEngineTree is the engine's tree as this package's, its marks in the schema's order, held
// to the schema as the children of a block of type within (validateWithin), a document's where
// within is "". A refusal of the schema is answered in this package's own words.
func decodeEngineTree(raw json.RawMessage, within string, budget *WriteBudget) (*Node, error) {
	// A table's padding is weighed on the tree's shape alone, before the tree is decoded whole, so a
	// table past the budget costs no tree.
	if budget != nil && bytes.Contains(raw, []byte(`"type":"table"`)) {
		var shape tableShape
		if err := json.Unmarshal(raw, &shape); err != nil {
			return nil, fmt.Errorf("pmdoc: decode the Markdown engine's tree: %w", err)
		}
		if err := chargeTablePadding(&shape, budget); err != nil {
			return nil, err
		}
	}
	var encoded jsonNode
	if err := json.Unmarshal(raw, &encoded); err != nil {
		return nil, fmt.Errorf("pmdoc: decode the Markdown engine's tree: %w", err)
	}
	dropUnwritten(&encoded)
	doc, err := encoded.toNode(0)
	if err != nil {
		return nil, err
	}
	// A read that mints no id leaves a typed block whose Markdown names none with a null id, which
	// is no id yet: the block is minted one where its caller mints ids (EnsureBlockIDs).
	Walk(doc, func(node *Node) bool {
		if node.Attrs.BlockID.state == attrNull {
			node.Attrs.BlockID = Attr[string]{}
		}
		return true
	})
	sortNodeMarks(doc)
	if err := validateWithin(doc, within); err != nil {
		return nil, err
	}
	return doc, nil
}

// dropUnwritten takes off node, and every node and mark under it, the attributes the editor's
// schema fills with null where the markdown wrote none: a typed block's attributes and a record
// mark's (the `proof` and `dispatch` marks a span of raw HTML writes). This package holds such a
// block or mark with the attributes its markdown wrote alone, as it reads them from a write; a
// block id, which the read answers null where the markdown names none, is left for
// decodeEngineTree.
func dropUnwritten(node *jsonNode) {
	if node == nil {
		return
	}
	if IsTypedBlock(node.Type) {
		for name, value := range node.Attrs {
			if value == nil && name != BlockIDAttr {
				delete(node.Attrs, name)
			}
		}
	}
	for _, mark := range node.Marks {
		if !strings.HasPrefix(mark.Type, "proof") && !strings.HasPrefix(mark.Type, "dispatch") {
			continue
		}
		for name, value := range mark.Attrs {
			if value == nil {
				delete(mark.Attrs, name)
			}
		}
	}
	for _, child := range node.Content {
		dropUnwritten(child)
	}
}

// tableShape is a node of the engine's tree with its type and its children alone, which is all
// chargeTablePadding weighs.
type tableShape struct {
	Type    string       `json:"type"`
	Content []tableShape `json:"content"`
}

// chargeTablePadding spends budget on the cells padding each table's short rows would add, every
// table's in document order, so a table past the budget is refused (ErrTablePadding) before this
// package builds the tree or pads one row. Every later table is past the budget too, and the
// refusal answered is the last one's, whose count of tables and cells holds all of them. A table
// with no body row holds the one empty row the engine reads it with, which no budget pays for.
func chargeTablePadding(node *tableShape, budget *WriteBudget) error {
	if node.Type != "table" {
		var refused error
		for index := range node.Content {
			if err := chargeTablePadding(&node.Content[index], budget); err != nil {
				refused = err
			}
		}
		return refused
	}
	if len(node.Content) == 0 {
		return nil
	}
	rows := node.Content
	if len(rows) == 2 && len(rows[1].Content) == 0 {
		rows = rows[:1]
	}
	width := len(node.Content[0].Content)
	var padding tablePadding
	for _, row := range rows {
		padding.written += min(len(row.Content), width)
		padding.implied += width
	}
	return budget.add(padding)
}

// dropFilledFirstParagraph takes off the empty paragraph the engine fills a document in with
// ahead of blocks that only a typed block admits (a reading), where the markdown's blocks are a
// block's children: the markdown wrote no such paragraph, since a paragraph it writes is never
// empty, and no span places one.
func dropFilledFirstParagraph(doc *Node, spans []mdengine.BlockSpan) {
	if len(doc.Children) < 2 || doc.Children[0].Type != "paragraph" || len(doc.Children[0].Children) != 0 {
		return
	}
	for _, span := range spans {
		if len(span.Path) == 1 && span.Path[0] == 0 {
			return
		}
	}
	doc.Children = doc.Children[1:]
}

// spanAt is the span of the block at path, or false where the read placed none.
func spanAt(spans []mdengine.BlockSpan, path []int) (mdengine.BlockSpan, bool) {
	for _, span := range spans {
		if len(span.Path) != len(path) {
			continue
		}
		same := true
		for index := range path {
			same = same && span.Path[index] == path[index]
		}
		if same {
			return span, true
		}
	}
	return mdengine.BlockSpan{}, false
}

// paddedRow is a table row the read padded, and the cells it added.
type paddedRow struct {
	from  int
	cells int
}

// settleTables holds each table of doc, in document order, to the document service's reading of
// a table, whose padding chargeTablePadding has spent already: every row as wide as its header.
// The strict reader refuses a body row holding text in a cell past the header (wideRow); the empty
// cells past the header are dropped here, and each short row is padded with empty cells of its
// columns' alignments. A table with no body row holds the one empty row the engine reads it with.
// It answers each padded row.
func settleTables(doc *Node, spans []mdengine.BlockSpan) []paddedRow {
	type placedTable struct {
		node *Node
		path []int
	}
	var tables []placedTable
	var collect func(*Node, []int)
	collect = func(node *Node, path []int) {
		if node.Type == "table" {
			tables = append(tables, placedTable{node: node, path: append([]int(nil), path...)})
			return
		}
		if isInlineNodeType(node.Type) {
			return
		}
		for index, child := range node.Children {
			collect(child, append(path, index))
		}
	}
	collect(doc, nil)
	var padded []paddedRow
	// A padded row is placed by its span. The spans are indexed once, and only for a read that pads
	// a row: looking each row's path up among every span would cost the rows times the spans.
	var froms map[string]int
	for _, table := range tables {
		header := table.node.Children[0]
		width := len(header.Children)
		for index, row := range table.node.Children {
			if index == 0 || len(row.Children) == 0 {
				continue
			}
			if len(row.Children) > width {
				row.Children = row.Children[:width]
			}
			if missing := width - len(row.Children); missing > 0 {
				for column := len(row.Children); column < width; column++ {
					alignment := attrsOf[TableCellAttrs](header.Children[column].Attrs.Core).Alignment
					row.Children = append(row.Children, &Node{
						Type: "table_cell", Attrs: tableCellAttrs(alignment), Children: []*Node{{Type: "paragraph"}},
					})
				}
				if froms == nil {
					froms = spanFroms(spans)
				}
				from, placed := froms[pathKey(append(append([]int(nil), table.path...), index))]
				if !placed {
					from = -1
				}
				padded = append(padded, paddedRow{from: from, cells: missing})
			}
		}
	}
	return padded
}

// spanFroms is where each span starts, by its path (pathKey): the first span of a path where two
// share one, as spanAt finds it.
func spanFroms(spans []mdengine.BlockSpan) map[string]int {
	froms := make(map[string]int, len(spans))
	for _, span := range spans {
		key := pathKey(span.Path)
		if _, held := froms[key]; !held {
			froms[key] = span.From
		}
	}
	return froms
}

// pathKey is path as a map key.
func pathKey(path []int) string {
	key := make([]byte, 0, 4*len(path))
	for _, index := range path {
		key = strconv.AppendInt(key, int64(index), 10)
		key = append(key, ',')
	}
	return string(key)
}

// walkSyntax calls visit with node and each node below it, a node ahead of its children, and
// skips the children of a node visit answers false for.
func walkSyntax(node *mdengine.SyntaxNode, visit func(*mdengine.SyntaxNode) bool) {
	if !visit(node) {
		return
	}
	for index := range node.Children {
		walkSyntax(&node.Children[index], visit)
	}
}

// syntaxContainers are the syntax tree's blocks that the document service counts toward
// maxNesting: a quote, a list and its items, a typed block and a footnote definition.
var syntaxContainers = map[string]bool{
	"blockquote": true, "list": true, "listItem": true, "containerDirective": true, "footnoteDefinition": true,
}

// lineOf is the 0-based line markdown's byte at offset stands on: a line ends at a line feed, a
// carriage return and a line feed, or a lone carriage return.
func lineOf(markdown string, offset int) int {
	line := 0
	for index := range min(offset, len(markdown)) {
		switch markdown[index] {
		case '\n':
			line++
		case '\r':
			if index+1 >= len(markdown) || markdown[index+1] != '\n' {
				line++
			}
		}
	}
	return line
}

// sourceLineStart is where the line holding markdown's byte at offset starts: on the first line,
// past the byte order mark markdown may start with, which a whole text's read drops
// (text.WithoutLeadingMark).
func sourceLineStart(markdown string, offset int) int {
	start := offset
	for start > 0 && markdown[start-1] != '\n' && markdown[start-1] != '\r' {
		start--
	}
	if start == 0 {
		_, mark := plain.WithoutLeadingMark(markdown)
		start = min(mark, offset)
	}
	return start
}
