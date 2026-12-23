package pmdoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"
	"github.com/yuin/goldmark/util"
)

// ExchangeFormat names the exchange form of a document, the form a caller asks for explicitly to
// export a document and import it again with every block's identity: its first line opens with
// this name. The canonical rendering (Render) is another form, which carries a typed block's id and
// Markdown attributes alone, and neither reader reads the other's: Parse refuses an exchange, whose
// delimiter lines are no typed block's, and ParseExchange refuses canonical Markdown
// (ErrExchangeFormat).
//
// An exchange is UTF-8 text of lines, each ended by a line feed. Its first line is the format's
// name, a space and the document's header (ExchangeHeader) as canonical JSON. Every other line
// belongs to the envelope of one block: every node of the document but the document itself and
// its inline nodes, so every list item, table row, table cell and cell paragraph and every empty
// block has one. A block at level d of the tree (the document's own blocks are at level 1, as
// MaxTreeDepth counts levels) is written as
//
//	<N+d colons>dispatch-node <header>
//	<body>
//	<N+d colons>dispatch-children
//	<the envelope of each of its children, in order>
//	<N+d colons>
//
// The header is canonical JSON of the block's attributes but its id, in the JSON form Node.JSON
// writes them in (attrs), its id, its kind (ElementKind: a node of the Proof schema or a typed
// block), its base revision and its type. The body is the text the block owns (exchangeBodyOf): a
// paragraph's or a heading's inline content as the canonical rendering writes a paragraph's (the
// heading's level is its attribute), a code block's or front matter's text exactly, and nothing
// for every other block, whose content is its children. One line feed after the body frames it:
// an empty body is one empty line, and a body ending in line feeds keeps each of them. N is the
// greater of three and one more than the longest run of colons that opens a line of any body, so
// no line of a body is a delimiter, whatever it holds; a reader takes N from the first block's
// opening line.
//
// So an exchange carries every block, its id and every attribute as its typed attributes hold it,
// a null apart from an attribute left out, and code and front matter byte for byte, a lone carriage
// return among them, but a paragraph's or a heading's inline content only as its canonical inline
// projection: what the canonical rendering writes of it (asWritten), which is all ParseExchange
// reads back. Five distinctions inside such a block do not survive it: a hard break marked
// isInline, written as a space; a line feed inside a text node, written as a hard break, or as
// nothing where only white space follows it in its block; a lone carriage return in a code span or
// raw HTML, written as a line feed (literalLineFeeds); adjacent text runs under the same marks,
// written as one run; and the anchor and record marks, which the rendering does not write
// (renderedMarkTypes). A tree holding any of them reads back as its projection, which is then
// written again to the same bytes.
//
// Canonical JSON writes object keys in byte order and escapes a string as encoding/json does with
// HTML escaping off. A reader takes a header only in that spelling, so one exchange has one
// spelling of every value, and a value read back is written back to the same bytes.
const ExchangeFormat = "dispatch-exchange-v1"

const (
	exchangeNodeMarker     = "dispatch-node"
	exchangeChildrenMarker = "dispatch-children"
	exchangeLeastColons    = 3
)

// ErrExchange is the refusal of text that is no exchange of the form ExchangeFormat names: a line
// outside the grammar, a delimiter of another level than the envelope it stands in, a header not
// written canonically, a block id named on two blocks, a body a block of its type cannot own. A
// refusal names the line. The tree an exchange describes is held to the schema too, and that
// refusal is ErrSchema, as the parser's own refusals are.
var ErrExchange = errors.New("invalid exchange")

// ErrExchangeFormat is the refusal of text whose first line names no exchange of the format this
// build reads (ExchangeFormat): canonical Markdown, or an exchange of another version.
var ErrExchangeFormat = fmt.Errorf("%w: the first line does not name %s", ErrExchange, ExchangeFormat)

// ErrExchangeDocument is the refusal of an exchange whose header names another document than the
// one its reader reads it for (ParseExchange), so an exchange copied from one document is never
// read as another's.
var ErrExchangeDocument = fmt.Errorf("%w: it is another document's", ErrExchange)

// ExchangeHeader is what an exchange's first line says of its document: the document's identity
// and the base transaction the export read it at. Both are its caller's data: ParseExchange
// compares the document with the one its caller names, and reads the base as written. Its fields
// stand in the byte order of their JSON names, which is the order encoding/json writes them in, so
// the line is canonical JSON (ExchangeFormat); a field added goes where its name sorts.
type ExchangeHeader struct {
	Base     string `json:"base"`
	Document string `json:"document"`
}

// Exchange is an exchange read back (ParseExchange): its header, the document's tree with every
// block's id and attributes as the exchange wrote them, and the base revision its envelope wrote
// for each block, by block id. Nothing in it is checked against any store: the header, the
// revisions and every attribute, a server attribute among them, are what the exchange says.
type Exchange struct {
	Header    ExchangeHeader
	Doc       *Node
	Revisions map[string]string
}

type exchangeEnvelopeHeader struct {
	Attributes map[string]any `json:"attrs"`
	ID         string         `json:"id"`
	Kind       ElementKind    `json:"kind"`
	Revision   string         `json:"revision"`
	Type       string         `json:"type"`
}

// RenderExchange writes doc, a valid tree whose every block holds an id of its own, as the
// exchange ExchangeFormat describes, under header. It calls revision once for each block, in
// document order, with the block's id, and writes what it answers as that block's base revision.
// Every id, attribute and code or front matter text is written as the tree holds it, a lone
// carriage return among them, and every inline body as its block's canonical inline projection
// (ExchangeFormat). So a tree holding U+0000 or a string that is not UTF-8, which no stored value
// holds and which canonical JSON and the rendering would write as another character, is refused,
// as is a block with no id (storedBlockID) or one whose id another block holds. So is a built-in
// block holding an attribute outside the names and shapes ParseExchange reads
// (exchangeBuiltInAttributes), a code language holding a carriage return among them: its export is
// refused (ErrSchema, naming the block), rather than its exchange at import. doc itself is not
// changed.
func RenderExchange(doc *Node, header ExchangeHeader, revision func(blockID string) string) (exchange string, err error) {
	defer recoverPanic(&exchange, &err, "rendering an exchange")
	if revision == nil {
		return "", errors.New("pmdoc: RenderExchange needs a revision for each block")
	}
	if doc == nil || doc.Type != "doc" {
		return "", fmt.Errorf("%w: RenderExchange wants a doc", ErrSchema)
	}
	if header.Document == "" {
		return "", fmt.Errorf("%w: the header names no document", ErrExchange)
	}
	if exchangeHeaderFault(header) {
		return "", fmt.Errorf("%w: the header holds U+0000 or a string that is not UTF-8", ErrExchange)
	}
	if err := doc.Validate(); err != nil {
		return "", err
	}
	if err := exchangeTreeError(doc); err != nil {
		return "", err
	}
	written := charactersWrittenTree(writtenTree(doc, true, true), false)
	writer := exchangeWriter{labels: definedFootnoteLabels(written), revision: revision}
	for _, block := range written.Children {
		if err := writer.collect(block, 1); err != nil {
			return "", err
		}
	}
	first, err := exchangeJSON(header)
	if err != nil {
		return "", fmt.Errorf("%w: the header: %v", ErrExchange, err)
	}
	least := max(exchangeLeastColons, writer.longest+1)
	colons := strings.Repeat(":", least+writer.deepest)
	var out strings.Builder
	out.Grow(len(ExchangeFormat) + len(first) + 2 + writer.size + len(writer.blocks)*(3*least+len(exchangeNodeMarker)+len(exchangeChildrenMarker)+5))
	out.WriteString(ExchangeFormat + " ")
	out.Write(first)
	out.WriteByte('\n')
	next := 0
	for _, block := range written.Children {
		writer.write(&out, block, colons, least+1, &next)
	}
	return out.String(), nil
}

type exchangeWriter struct {
	labels   footnoteLabelSet
	revision func(blockID string) string
	blocks   []exchangeBlock
	longest  int
	deepest  int
	size     int
}

type exchangeBlock struct {
	header []byte
	body   string
}

func (w *exchangeWriter) collect(block *Node, depth int) error {
	w.deepest = max(w.deepest, depth)
	kind, ok := exchangeKind(block.Type)
	if !ok {
		return fmt.Errorf("%w: %q is no block", ErrSchema, block.Type)
	}
	id := block.ID()
	if kind == NodeElement {
		if fault := exchangeAttributeFault(block.Type, block.Attrs); fault != "" {
			return fmt.Errorf("%w: block %q: %s", ErrSchema, id, fault)
		}
	}
	revision := w.revision(id)
	if exchangeValueFault(revision) {
		return fmt.Errorf("%w: the revision of block %q holds U+0000 or is not UTF-8", ErrExchange, id)
	}
	attrs := block.Attrs.withoutID().asMap(block.Type, false)
	if attrs == nil {
		attrs = map[string]any{}
	}
	header, err := exchangeJSON(exchangeEnvelopeHeader{Attributes: attrs, ID: id, Kind: kind, Revision: revision, Type: block.Type})
	if err != nil {
		return fmt.Errorf("%w: %s %q: %v", ErrSchema, BlockNoun(block.Type), id, err)
	}
	body, err := w.body(block)
	if err != nil {
		return err
	}
	w.longest = max(w.longest, longestLeadingColons(body))
	w.size += len(header) + len(body) + 3*depth
	w.blocks = append(w.blocks, exchangeBlock{header: header, body: body})
	if exchangeBodyOf(block.Type) != exchangeNoBody {
		return nil
	}
	for _, child := range block.Children {
		if err := w.collect(child, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (w *exchangeWriter) body(block *Node) (string, error) {
	switch exchangeBodyOf(block.Type) {
	case exchangeInlineBody:
		if len(block.Children) == 0 {
			return "", nil
		}
		paragraph := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: block.Children}}}
		r := renderBlocks(paragraph, w.labels, htmlOnBreakLines(paragraph, paragraph), false, 0, false)
		if r.err != nil {
			return "", r.err
		}
		return strings.TrimSuffix(r.b.String(), "\n"), nil
	case exchangeTextBody:
		return TextContent(block), nil
	}
	return "", nil
}

func (w *exchangeWriter) write(out *strings.Builder, block *Node, colons string, fence int, next *int) {
	recorded := w.blocks[*next]
	*next++
	delimiter := colons[:fence]
	out.WriteString(delimiter)
	out.WriteString(exchangeNodeMarker + " ")
	out.Write(recorded.header)
	out.WriteByte('\n')
	out.WriteString(recorded.body)
	out.WriteByte('\n')
	out.WriteString(delimiter)
	out.WriteString(exchangeChildrenMarker + "\n")
	if exchangeBodyOf(block.Type) == exchangeNoBody {
		for _, child := range block.Children {
			w.write(out, child, colons, fence+1, next)
		}
	}
	out.WriteString(delimiter)
	out.WriteByte('\n')
}

// ParseExchange reads markdown as the exchange ExchangeFormat describes, for document, the identity
// of the document its caller reads it for: an exchange whose header names another is refused
// (ErrExchangeDocument), and a caller that reads it for no document, as a check that stores
// nothing does, passes "". Every body's inline Markdown is read as Parse reads a paragraph, beside a
// stand-in definition of each footnote label the document's definitions carry that it calls.
//
// The exchange spends budget, which must not be nil, as markdown making the same tree spends an
// upload's (elementWeight): every block once (exchangeBlockWeight) and every inline node once, as
// the parse of its body weighs it, so an exchange of a tree past MaxDocumentElements is refused
// (ErrTooManyElements) as that markdown is, whatever its blocks hold. A caller whose write reads
// several exchanges, or an exchange beside other markdown, passes each the same budget, which
// counts them together. Nothing the server writes to read a body, a stand-in definition, is
// charged.
//
// Only MaxTreeDepth bounds how deep an exchange's blocks nest, where a Markdown write is also held
// to maxNesting blocks and maxTypedNesting typed blocks inside one another, so how deep a tree an
// import takes is the importer's to judge.
//
// The tree is held to the schema (Validate), and each built-in block's attributes to the names and
// shapes its writers give them (exchangeBuiltInAttributes), and nothing more: whether a write may
// create what it holds, keep a server attribute or a value it names, or apply the revisions it
// carries is the writer's to judge, so a staged element this build reads and a server attribute
// read back as written. A refusal is ErrExchange for the grammar, naming the line,
// ErrExchangeFormat for a first line that names no exchange, ErrUnknownElement for a block type
// this build does not know, ErrTooManyElements for a write past its elements, and ErrSchema for a
// body, a built-in block's attribute or a tree outside the schema; it is returned before anything
// is read further, and nothing it read is returned.
func ParseExchange(markdown, document string, budget *WriteBudget) (exchange Exchange, err error) {
	defer recoverPanic(&exchange, &err, "reading an exchange")
	if budget == nil {
		return Exchange{}, errors.New("pmdoc: ParseExchange needs the write's budget")
	}
	firstLine, _, terminated := strings.Cut(markdown, "\n")
	format, value, named := strings.Cut(firstLine, " ")
	if format != ExchangeFormat {
		return Exchange{}, fmt.Errorf("%w: it opens with %q", ErrExchangeFormat, openingWords(format))
	}
	if !named || !terminated {
		return Exchange{}, fmt.Errorf("%w: line 1: want %s, a space and the document's header, then a line feed", ErrExchange, ExchangeFormat)
	}
	var header ExchangeHeader
	if err := decodeExchangeJSON(value, &header); err != nil {
		return Exchange{}, fmt.Errorf("%w: line 1: the document's header: %v", ErrExchange, err)
	}
	if header.Document == "" {
		return Exchange{}, fmt.Errorf("%w: line 1: the header names no document", ErrExchange)
	}
	if document != "" && header.Document != document {
		return Exchange{}, fmt.Errorf("%w: its header names document %q, and it is read for %q", ErrExchangeDocument, header.Document, document)
	}
	if offset, fault := exchangeTextFault(markdown); fault {
		return Exchange{}, fmt.Errorf("%w: line %d holds U+0000 or a byte that is not UTF-8, which no document holds", ErrExchange, strings.Count(markdown[:offset], "\n")+1)
	}
	if exchangeHeaderFault(header) {
		return Exchange{}, fmt.Errorf("%w: line 1: the header holds U+0000, which no document holds", ErrExchange)
	}
	reader := exchangeReader{
		text:      markdown,
		at:        len(firstLine) + 1,
		line:      1,
		budget:    budget,
		ids:       map[string]int{},
		revisions: map[string]string{},
	}
	doc, err := reader.blocks()
	if err != nil {
		return Exchange{}, err
	}
	keys := KeyFootnoteLabels(FootnoteDefinitionLabels(doc))
	for _, inline := range reader.inline {
		children, err := readExchangeInline(inline.body, keys, inline.line, budget)
		if err != nil {
			return Exchange{}, fmt.Errorf("the body of the %s at line %d: %w", exchangeBlockName(inline.node), inline.line, err)
		}
		inline.node.Children = children
	}
	if err := doc.Validate(); err != nil {
		return Exchange{}, fmt.Errorf("the exchange's blocks: %w", err)
	}
	return Exchange{Header: header, Doc: doc, Revisions: reader.revisions}, nil
}

type exchangeReader struct {
	text      string
	at        int
	line      int
	colons    int
	budget    *WriteBudget
	deferred  int
	ids       map[string]int
	revisions map[string]string
	inline    []exchangeInline
}

type exchangeInline struct {
	node *Node
	body string
	line int
}

func (p *exchangeReader) blocks() (*Node, error) {
	doc := &Node{Type: "doc"}
	line, ok, err := p.nextLine()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, p.refusal("the exchange holds no block, and a document holds one at least")
	}
	if colons := colonRun(line); colons > exchangeLeastColons && strings.HasPrefix(line[colons:], exchangeNodeMarker+" ") {
		p.colons = colons - 1
	} else {
		return nil, p.refusal("want the first block's opening line, %d colons or more and %q, found %q", exchangeLeastColons+1, exchangeNodeMarker+" ", openingWords(line))
	}
	for ok {
		if !p.opens(line, 1) {
			return nil, p.refusal("want the opening line of a block of the document, %d colons and %q, found %q", p.colons+1, exchangeNodeMarker+" ", openingWords(line))
		}
		block, err := p.envelope(line, 1)
		if err != nil {
			return nil, err
		}
		doc.Children = append(doc.Children, block)
		if line, ok, err = p.nextLine(); err != nil {
			return nil, err
		}
	}
	return doc, nil
}

func (p *exchangeReader) envelope(opening string, depth int) (*Node, error) {
	if err := treeDepthError(depth); err != nil {
		return nil, fmt.Errorf("line %d: %w", p.line, err)
	}
	fence := p.colons + depth
	block, err := p.open(opening[fence+len(exchangeNodeMarker)+1:])
	if err != nil {
		return nil, err
	}
	opened := p.line
	bodyStart := p.at
	for {
		lineStart := p.at
		line, ok, err := p.nextLine()
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, p.refusal("the %s opened at line %d has no line %q", exchangeBlockName(block), opened, strings.Repeat(":", fence)+exchangeChildrenMarker)
		}
		if colonRun(line) < p.colons {
			continue
		}
		if !delimits(line, fence, exchangeChildrenMarker) {
			return nil, p.refusal("want %q, the children line of the %s opened at line %d, found %q: no line of a body opens with %d colons", strings.Repeat(":", fence)+exchangeChildrenMarker, exchangeBlockName(block), opened, openingWords(line), p.colons)
		}
		body, framed := strings.CutSuffix(p.text[bodyStart:lineStart], "\n")
		if !framed {
			return nil, p.refusal("the %s opened at line %d has no line between its opening line and its children line: an empty body is one empty line", exchangeBlockName(block), opened)
		}
		if err := p.own(block, body, opened+1); err != nil {
			return nil, err
		}
		break
	}
	for {
		line, ok, err := p.nextLine()
		if err != nil {
			return nil, err
		}
		switch {
		case !ok:
			return nil, p.refusal("the %s opened at line %d is not closed: want %q", exchangeBlockName(block), opened, strings.Repeat(":", fence))
		case delimits(line, fence, ""):
			return block, nil
		case p.opens(line, depth+1):
			if exchangeBodyOf(block.Type) != exchangeNoBody {
				return nil, p.refusal("the %s opened at line %d holds no blocks: its text is its body", exchangeBlockName(block), opened)
			}
			child, err := p.envelope(line, depth+1)
			if err != nil {
				return nil, err
			}
			block.Children = append(block.Children, child)
		case colonRun(line) >= p.colons:
			return nil, p.refusal("%q is no line of the %s opened at line %d: a block it holds opens with %d colons, and it closes with %d", openingWords(line), exchangeBlockName(block), opened, fence+1, fence)
		default:
			return nil, p.refusal("%q stands outside every body: between two envelopes stand their delimiter lines alone", openingWords(line))
		}
	}
}

func (p *exchangeReader) opens(line string, depth int) bool {
	fence := p.colons + depth
	return colonRun(line) == fence && strings.HasPrefix(line[fence:], exchangeNodeMarker+" ")
}

func delimits(line string, fence int, rest string) bool {
	return colonRun(line) == fence && line[fence:] == rest
}

func exchangeBlockName(block *Node) string {
	return fmt.Sprintf("%s %q", BlockNoun(block.Type), block.ID())
}

func (p *exchangeReader) open(value string) (*Node, error) {
	var header exchangeEnvelopeHeader
	if err := decodeExchangeJSON(value, &header); err != nil {
		return nil, p.refusal("the block's header: %v", err)
	}
	if header.Attributes == nil {
		return nil, p.refusal("the block's attrs are null; a block holding none writes {}")
	}
	if _, named := header.Attributes[BlockIDAttr]; named {
		return nil, p.refusal("the block's attrs name %q; a block's id is its header's id", BlockIDAttr)
	}
	if exchangeValueFault(header.Attributes) || exchangeValueFault(header.ID) || exchangeValueFault(header.Revision) || exchangeValueFault(header.Type) {
		return nil, p.refusal("the block's header holds U+0000, which no document holds")
	}
	if header.ID == "" {
		return nil, p.refusal("the block's header names no id")
	}
	if first, repeated := p.ids[header.ID]; repeated {
		return nil, p.refusal("block id %q names two blocks, the one opened at line %d and this one", header.ID, first)
	}
	kind, ok := exchangeKind(header.Type)
	if !ok {
		if !active.Load().nodes[header.Type] {
			return nil, unknownElement(fmt.Errorf("%w: exchange line %d: node %q", ErrSchema, p.line, header.Type), header.Type)
		}
		return nil, p.refusal("%q is no block: the document is the exchange's first line, and an inline node is its block's body", header.Type)
	}
	if header.Kind != kind {
		return nil, p.refusal("a %s is a %s, and its header names kind %q", BlockNoun(header.Type), kind, header.Kind)
	}
	block := &Node{Type: header.Type, Attrs: decodeNodeAttrs(header.Type, header.Attributes, false, false)}
	if kind == NodeElement {
		if fault := exchangeAttributeFault(header.Type, block.Attrs); fault != "" {
			return nil, fmt.Errorf("%w: exchange line %d: %s", ErrSchema, p.line, fault)
		}
	}
	p.ids[header.ID] = p.line
	p.revisions[header.ID] = header.Revision
	block.SetID(header.ID)
	return block, nil
}

func (p *exchangeReader) own(block *Node, body string, line int) error {
	switch exchangeBodyOf(block.Type) {
	case exchangeInlineBody:
		if !blankMarkdown(body) {
			p.inline = append(p.inline, exchangeInline{node: block, body: body, line: line})
			p.deferred += blockWeight
			return p.charge(0)
		}
	case exchangeTextBody:
		if body != "" {
			block.Children = []*Node{{Type: "text", Text: body}}
		}
	default:
		if body != "" {
			return fmt.Errorf("%w: line %d: %s owns no text, so its body is one empty line: what it holds are its children's envelopes", ErrExchange, line, blockName(block.Type))
		}
	}
	return p.charge(exchangeBlockWeight(block.Type))
}

func (p *exchangeReader) charge(weight int) error {
	elements := &p.budget.elements
	if elements.spend(weight, p.deferred) {
		return nil
	}
	return elements.tooMany("exchange", "passing that at line", p.line, "")
}

func exchangeBlockWeight(typeName string) int {
	if typeName == "table_cell" || typeName == "table_header" {
		return tableCellWeight - blockWeight
	}
	return blockWeight
}

func blankMarkdown(body string) bool {
	for index := range len(body) {
		if !util.IsSpace(body[index]) {
			return false
		}
	}
	return true
}

func (p *exchangeReader) nextLine() (string, bool, error) {
	if p.at >= len(p.text) {
		return "", false, nil
	}
	p.line++
	end := strings.IndexByte(p.text[p.at:], '\n')
	if end < 0 {
		return "", false, p.refusal("the line ends with no line feed; every line of an exchange ends with one")
	}
	line := p.text[p.at : p.at+end]
	p.at += end + 1
	return line, true, nil
}

func (p *exchangeReader) refusal(format string, args ...any) error {
	return fmt.Errorf("%w: line %d: %s", ErrExchange, p.line, fmt.Sprintf(format, args...))
}

func readExchangeInline(body string, keys FootnoteLabelKeys, line int, budget *WriteBudget) ([]*Node, error) {
	labels := keys.Written(body)
	var standIns strings.Builder
	for _, label := range labels {
		writeStandInDefinition(&standIns, label)
		standIns.WriteString("\n\n")
	}
	prefix := standIns.String()
	doc, err := parseMarkdown(blockReader, prefix+body, origin{line: line - strings.Count(prefix, "\n"), server: len(prefix)}, keepLeadingMark, false, "", budget, nil)
	if err != nil {
		return nil, err
	}
	read := min(len(labels), len(doc.Children))
	for index, standIn := range doc.Children[:read] {
		if !standInReadsAsItself(standIn) {
			return nil, fmt.Errorf("%w: its first lines read as part of the stand-in definition of footnote %q that it is read beside, not as the paragraph's text", ErrSchema, labels[index])
		}
	}
	own := doc.Children[read:]
	if len(own) == 0 {
		return nil, fmt.Errorf("%w: it reads as nothing, not as one paragraph's text", ErrSchema)
	}
	if len(own) != 1 || own[0].Type != "paragraph" {
		return nil, fmt.Errorf("%w: it reads as %s, not as one paragraph's text", ErrSchema, BlockNames(own))
	}
	return own[0].Children, nil
}

func standInReadsAsItself(block *Node) bool {
	if block.Type != "footnote_definition" || len(block.Children) != 1 {
		return false
	}
	paragraph := block.Children[0]
	if paragraph.Type != "paragraph" || len(paragraph.Children) != 1 {
		return false
	}
	text := paragraph.Children[0]
	return text.Type == "text" && text.Text == standInDefinitionText && len(text.Marks) == 0
}

type exchangeBody int

const (
	exchangeNoBody exchangeBody = iota
	exchangeInlineBody
	exchangeTextBody
)

func exchangeBodyOf(typeName string) exchangeBody {
	switch typeName {
	case "paragraph", "heading":
		return exchangeInlineBody
	case "code_block", "frontmatter":
		return exchangeTextBody
	}
	return exchangeNoBody
}

func exchangeKind(typeName string) (ElementKind, bool) {
	manifest := active.Load()
	if _, typed := manifest.types[typeName]; typed {
		return TypedBlockElement, true
	}
	if manifest.nodes[typeName] && typeName != "doc" && !isInlineNodeType(typeName) {
		return NodeElement, true
	}
	return "", false
}

type exchangeAttribute struct {
	null  bool
	holds func(value any) bool
	want  string
}

func (a exchangeAttribute) admits(entry attrEntry) bool {
	switch {
	case !entry.core:
		return false
	case entry.value == nil:
		return a.null
	}
	return a.holds == nil || a.holds(entry.value)
}

var exchangeBuiltInAttributes = func() map[string]map[string]exchangeAttribute {
	text := exchangeAttribute{want: "a string"}
	flag := exchangeAttribute{want: "true or false"}
	decodes := func(decode func(any) (float64, bool)) func(any) bool {
		return func(value any) bool {
			_, ok := decode(value)
			return ok
		}
	}
	span := exchangeAttribute{want: "a whole number of 1 or more", holds: func(value any) bool {
		number := value.(float64)
		return number >= 1 && !math.IsInf(number, 1) && number == math.Trunc(number)
	}}
	cell := map[string]exchangeAttribute{
		"alignment": {null: true, want: "null or a string"},
		"colspan":   span,
		"colwidth": {null: true, want: "null or a list of numbers", holds: func(value any) bool {
			return !slices.ContainsFunc(value.([]float64), nonfiniteAttrNumber)
		}},
		"rowspan": span,
	}
	return map[string]map[string]exchangeAttribute{
		"heading": {
			"id":    text,
			"level": {want: "a whole number from 1 to 6", holds: decodes(coreHeadingLevel)},
		},
		"code_block": {
			"language": {null: true, want: "null or a word its opening fence reads back as written", holds: func(value any) bool {
				return fenceLanguageReadsBack(value.(string))
			}},
		},
		"bullet_list": {"spread": flag},
		"ordered_list": {
			"order":  {want: fmt.Sprintf("a whole number from 0 to %d", maxOrderedListNumber), holds: decodes(coreListOrder)},
			"spread": flag,
		},
		"list_item": {
			"checked":  {null: true, want: "null, true or false"},
			"label":    text,
			"listType": text,
			"spread":   flag,
		},
		"table_header": cell,
		"table_cell":   cell,
		"footnote_definition": {
			"label": {want: "a string that is not empty", holds: func(value any) bool {
				return value != ""
			}},
		},
	}
}()

func fenceLanguageReadsBack(language string) bool {
	if language == "" {
		return true
	}
	if strings.ContainsAny(language, " \n\r") || util.IsSpace(language[0]) || util.IsSpace(language[len(language)-1]) {
		return false
	}
	return language[0] != codeFenceChar(language) && !languageDecodes(language)
}

func exchangeAttributeFault(typeName string, attrs Attrs) string {
	declared := exchangeBuiltInAttributes[typeName]
	for _, entry := range attrs.entries(typeName, false) {
		if entry.name == BlockIDAttr {
			continue
		}
		attribute, ok := declared[entry.name]
		if !ok {
			return fmt.Sprintf("%s holds no attribute %q", blockName(typeName), entry.name)
		}
		if attribute.admits(entry) {
			continue
		}
		value, err := exchangeJSON(entry.value)
		shown := string(value)
		if err != nil {
			shown = fmt.Sprint(entry.value)
		}
		return fmt.Sprintf("%s holds %s as its %q, which is %s", blockName(typeName), openingWords(shown), entry.name, attribute.want)
	}
	return ""
}

func exchangeTreeError(doc *Node) error {
	seen := make(map[string]struct{})
	var entries []attrEntry
	var refusal error
	Walk(doc, func(node *Node) bool {
		entries = node.Attrs.appendEntries(entries[:0], node.Type, false)
		faulty := exchangeValueFault(node.Text) || exchangeAttributesFault(entries)
		for _, mark := range node.Marks {
			if !faulty && renderedMarkTypes[mark.Type] {
				entries = mark.Attrs.appendEntries(entries[:0], mark.Type, appendAttrs)
				faulty = exchangeAttributesFault(entries)
			}
		}
		if faulty {
			refusal = fmt.Errorf("%w: a %q node holds U+0000 or a string that is not UTF-8, which the exchange writes as it is", ErrSchema, node.Type)
			return false
		}
		if node.Type == "doc" || isInlineNodeType(node.Type) {
			return true
		}
		id, ok := storedBlockID(node)
		if !ok {
			refusal = fmt.Errorf("%w: %s holds no block id, and the exchange names every block's", ErrSchema, blockName(node.Type))
			return false
		}
		if _, repeated := seen[id]; repeated {
			refusal = fmt.Errorf("%w: block id %q names two blocks", ErrSchema, id)
			return false
		}
		seen[id] = struct{}{}
		return true
	})
	return refusal
}

func exchangeHeaderFault(header ExchangeHeader) bool {
	return exchangeValueFault(header.Base) || exchangeValueFault(header.Document)
}

func exchangeAttributesFault(entries []attrEntry) bool {
	for _, entry := range entries {
		if exchangeValueFault(entry.name) || exchangeValueFault(entry.value) {
			return true
		}
	}
	return false
}

func exchangeValueFault(value any) bool {
	switch current := value.(type) {
	case string:
		_, fault := exchangeTextFault(current)
		return fault
	case []string:
		for _, item := range current {
			if exchangeValueFault(item) {
				return true
			}
		}
	case []any:
		for _, item := range current {
			if exchangeValueFault(item) {
				return true
			}
		}
	case map[string]any:
		for key, item := range current {
			if exchangeValueFault(key) || exchangeValueFault(item) {
				return true
			}
		}
	case crdt.Attributes:
		return exchangeValueFault(map[string]any(current))
	}
	return false
}

func exchangeTextFault(text string) (int, bool) {
	if strings.IndexByte(text, 0) < 0 && utf8.ValidString(text) {
		return 0, false
	}
	for offset := 0; offset < len(text); {
		char, size := utf8.DecodeRuneInString(text[offset:])
		if char == 0 || char == utf8.RuneError && size == 1 {
			return offset, true
		}
		offset += size
	}
	return 0, false
}

func exchangeJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

func decodeExchangeJSON(text string, into any) error {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	canonical, err := exchangeJSON(into)
	if err != nil {
		return err
	}
	if string(canonical) != text {
		return fmt.Errorf("it is not written as canonical JSON, which spells it %s", canonical)
	}
	return nil
}

func longestLeadingColons(text string) int {
	longest := 0
	for line := range strings.SplitSeq(text, "\n") {
		longest = max(longest, colonRun(line))
	}
	return longest
}
