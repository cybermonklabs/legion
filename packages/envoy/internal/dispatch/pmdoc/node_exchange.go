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
// heading's level is its attribute), a code block's, front matter's or display formula's text
// exactly, and nothing for every other block, whose content is its children. One line feed after
// the body frames it: an empty body is one empty line, and a body ending in line feeds keeps each
// of them. N is the greater of three and one more than the longest run of colons that opens a line
// of any body, so no line of a body is a delimiter, whatever it holds; a reader takes N from the
// first block's opening line.
//
// The document's header says whether the document holds a formula (ExchangeHeader's Math), and
// that alone says how a body of inline Markdown reads, whatever the build reading it creates.
// Every body of inline Markdown of a document that holds one is written and read as the canonical
// rendering of such a document is: a pair of dollars is an inline formula, and a text dollar that
// would pair with another is escaped, in a body holding no formula too. Every body of any other
// document is written as this build renders a document holding no math (writesMath), and read
// with every dollar as text: a text dollar a build that creates no math writes bare, and one that
// creates math writes escaped, reads as the same text on every build.
//
// So an exchange carries every block, its id and every attribute as its typed attributes hold it,
// a null apart from an attribute left out, and code, front matter and display formulas byte for
// byte, a lone carriage return among them, but a paragraph's or a heading's inline content only as
// its canonical inline projection: what the canonical rendering writes of it (asWritten), which is
// all ParseExchange reads back. Six distinctions inside such a block do not survive it: a hard
// break marked isInline, written as a space; a line feed inside a text node, written as a hard
// break, or as nothing where only white space follows it in its block; a paragraph's or a heading's
// final run of hard breaks, written as nothing; a lone carriage return in a code span or raw HTML,
// written as a line feed (literalLineFeeds); adjacent text runs under the same marks, written as one
// run; and the anchor and record marks, which the rendering does not write (renderedMarkTypes). A
// tree holding any of them reads back as its projection, which is then written again to the same
// bytes.
//
// Canonical JSON writes object keys in byte order, leaves out a header's Math where it is false,
// and escapes a string as encoding/json does with HTML escaping off. A reader takes a header only
// in that spelling, so one exchange has one spelling of every value, and a value read back is
// written back to the same bytes.
const ExchangeFormat = "dispatch-exchange-v1"

const (
	exchangeNodeMarker     = "dispatch-node"
	exchangeChildrenMarker = "dispatch-children"
	// exchangeLeastColons is the least N the grammar takes, so a delimiter opens with four colons
	// at least.
	exchangeLeastColons = 3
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

// ExchangeHeader is what an exchange's first line says of its document: the document's identity,
// the base transaction the export read it at, and whether the document holds math. The first two
// are its caller's data: ParseExchange compares the document with the one its caller names, and
// reads the base as written. Math is the tree's: RenderExchange sets it where the tree holds a
// display formula or an inline formula that is not empty (holdsMath), whatever its caller passed,
// and ParseExchange reads every inline body of an exchange whose header holds it with both math
// nodes, and of one whose header does not with every dollar as text, whatever the reading build
// creates (ExchangeFormat). Where it is false it is left out of the line, and a line without it
// reads as false. Its fields stand in the byte order of their JSON names, which is the order
// encoding/json writes them in, so the line is canonical JSON (ExchangeFormat); a field added goes
// where its name sorts.
type ExchangeHeader struct {
	Base     string `json:"base"`
	Document string `json:"document"`
	Math     bool   `json:"math,omitempty"`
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

// exchangeEnvelopeHeader is an envelope's header, its fields in the byte order of their JSON
// names, so encoding/json writes its keys in that order. Attributes is the block's attributes but
// its id in the JSON form Node.JSON writes them in (Attrs.asMap), which decodeNodeAttrs reads back
// into the same typed attributes; a number that is not finite, which JSON cannot write, is refused
// rather than written as null.
type exchangeEnvelopeHeader struct {
	Attributes map[string]any `json:"attrs"`
	ID         string         `json:"id"`
	Kind       ElementKind    `json:"kind"`
	Revision   string         `json:"revision"`
	Type       string         `json:"type"`
}

// RenderExchange writes doc, a valid tree whose every block holds an id of its own, as the
// exchange ExchangeFormat describes, under header, whose Math it sets to whether doc holds math,
// whatever header holds there. It calls revision once for each block, in document order, with the
// block's id, and writes what it answers as that block's base revision. Every id, attribute and
// code, front matter or display formula text is written as the tree holds it, a lone carriage
// return among them, and every inline body as its block's canonical inline projection in a
// document holding math or none, as Math says (ExchangeFormat). So a tree holding U+0000 or a
// string that is not UTF-8, which no stored value holds and which canonical JSON and the rendering
// would write as another character, is refused, as is a block with no id (storedBlockID) or one
// whose id another block holds. So is a built-in block holding an attribute outside the names and
// shapes ParseExchange reads (exchangeBuiltInAttributes), a code language holding a carriage return
// among them: its export is refused (ErrSchema, naming the block), rather than its exchange at
// import. doc itself is not changed.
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
	// The tree as the rendering writes it (asWritten), but with each code block, front matter and
	// display formula as the tree holds it, since the exchange writes their text and attributes
	// byte for byte: a lone carriage return in code is kept, and one in a code language is refused
	// below (fenceLanguageReadsBack) rather than split into the code as the rendering splits it
	// (codeBlockLineFeeds).
	var ends runEnds
	written := charactersWrittenTree(writtenTreeRecording(doc, true, true, false, &ends), false, &ends)
	header.Math = holdsMath(written)
	writer := exchangeWriter{labels: definedFootnoteLabels(written), math: writesMath(header.Math), holdsFormula: header.Math, revision: revision, runEnds: ends}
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
	// Exactly what write writes: the first line, and for each block what size counts with N colons
	// on each of its three delimiters, its two markers, a space and four line feeds.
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

// exchangeWriter is one exchange's rendering: the footnote labels its document defines, which
// every inline body is written against as the document's rendering writes it, whether that
// rendering writes math (renderer.math) and holds a formula (renderer.holdsFormula), the caller's
// revisions, each block's envelope header and body in document order, the longest run of colons
// opening a line of any body, the deepest block's level, and the bytes that differ between block
// envelopes: each header and body, and the d colons past N on each of its three delimiters at level d.
type exchangeWriter struct {
	labels       footnoteLabelSet
	math         bool
	holdsFormula bool
	revision     func(blockID string) string
	blocks       []exchangeBlock
	longest      int
	deepest      int
	size         int

	// runEnds is the written tree's, recorded as asWrittenWithRunEnds records the rendering's
	// (RenderExchange), so that each inline body is written as the document's rendering writes it.
	runEnds runEnds
}

type exchangeBlock struct {
	header []byte
	body   string
}

// collect records block, at level depth, and each block below it, in document order.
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
	// A block holding no attribute but its id has an empty JSON form, which asMap gives as nil and
	// the header writes as {}: open refuses null attrs.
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

// body is the text block owns (exchangeBodyOf), as its envelope's body writes it.
func (w *exchangeWriter) body(block *Node) (string, error) {
	switch exchangeBodyOf(block.Type) {
	case exchangeInlineBody:
		if len(block.Children) == 0 {
			return "", nil
		}
		// The paragraph is written as the document's own rendering writes it (renderBlocks):
		// against the labels its document defines, so a call of one of them is written as a call
		// and text shaped like one is escaped, with the whole document's math, so a text dollar
		// that would pair is escaped in a block holding no formula too, and with the written
		// tree's run ends (runEnds). block writes it without the line feed that ends a rendering.
		// Every inline body, a heading's included, is written as a paragraph and read back as one
		// (ParseExchange), so the HTML after a hard break is written as a paragraph's is
		// (htmlOnBreakLines). The body holds the written tree's nodes (RenderExchange), where a
		// line feed in text is a hard break, so the HTML after it is written so too.
		paragraph := &Node{Type: "paragraph", Children: block.Children}
		r := &renderer{footnoteLabels: w.labels, math: w.math, holdsFormula: w.holdsFormula, breakLineHTML: htmlOnBreakLines(paragraph, paragraph), runEnds: w.runEnds}
		r.block(paragraph, "")
		if r.err != nil {
			return "", r.err
		}
		return r.b.String(), nil
	case exchangeTextBody:
		// Validate holds these to text children, and exchangeTreeError refused the U+0000 that
		// TextContent reads as U+FFFD, so this is the tree's text byte for byte.
		return TextContent(block), nil
	}
	return "", nil
}

// write writes block's envelope, whose delimiters open with fence colons, with the envelopes of
// the blocks it holds, one colon longer, inside it, taking each block's header and body from
// w.blocks at next, in the order collect recorded them. colons is as many colons as the deepest
// block's delimiters hold, which each delimiter is cut from.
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
// stand-in definition of each footnote label the document's definitions carry that it calls, with
// both math nodes where the header's Math says the document holds math and with every dollar as
// text where it does not, whatever this build creates (ExchangeFormat).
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
	// The text holds no U+0000, but the header's JSON can escape one, which decodes to it.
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
	keys := KeyFootnoteLabels(FootnoteDefinitionLabels(doc), header.Math)
	for _, inline := range reader.inline {
		children, err := readExchangeInline(inline.body, keys, inline.line, header.Math, budget)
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

// exchangeReader reads an exchange's envelopes one line at a time: text from at on, the number of
// the line read last, N (colons), the write's budget, which each block is charged to as it is read
// (charge), the weight deferred to the parses of the bodies of inline Markdown, each block id with
// the line that opened its block, each block's revision, and each body of inline Markdown, read once
// every envelope is, when the document's footnote labels are known.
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

// blocks reads the document's envelopes, which every line after the first belongs to, into a
// document holding each block as its envelope wrote it and no inline content yet. The first
// opening line names N: its colons are N+1.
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

// envelope reads the envelope of a block at level depth whose opening line is opening, the line
// read last, through its closing line.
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

// opens reports whether line is the opening line of a block at level depth.
func (p *exchangeReader) opens(line string, depth int) bool {
	fence := p.colons + depth
	return colonRun(line) == fence && strings.HasPrefix(line[fence:], exchangeNodeMarker+" ")
}

// delimits reports whether line is fence colons and then rest: a closing line where rest is "",
// and a children line where rest is the children marker.
func delimits(line string, fence int, rest string) bool {
	return colonRun(line) == fence && line[fence:] == rest
}

// exchangeBlockName is how a refusal names block: its type and its id.
func exchangeBlockName(block *Node) string {
	return fmt.Sprintf("%s %q", BlockNoun(block.Type), block.ID())
}

// open reads an opening line's header, value, into the block it opens: its id, and its attributes
// those the header names, decoded into their typed fields as their JSON form is
// (decodeNodeAttrs). The header is the block's: its id is no other block's, its type is one of a
// block the installed manifest declares, its kind is that type's, and a built-in block's
// attributes are the ones its writers give it (exchangeBuiltInAttributes).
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

// own gives block the text its envelope's body, starting at line, holds (exchangeBodyOf), and
// charges the write the block (charge). Code's, front matter's or a display formula's text is the
// block's at once. Inline Markdown is read once every envelope is, and the parse that reads it
// charges the paragraph it reads as, so until then a block's weight is held back for that parse
// (deferred); a body of blank lines alone, from which goldmark reads no block, reads as holding
// nothing and is charged here. Any other block owns no text, so its body is empty.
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

// charge spends weight of the write's elements (elementCount.spend) on the block whose envelope is
// read to the line read last, holding back the weight deferred to the bodies' parses, and refuses
// the exchange once that takes the write past its limit.
func (p *exchangeReader) charge(weight int) error {
	elements := &p.budget.elements
	if elements.spend(weight, p.deferred) {
		return nil
	}
	return elements.tooMany("exchange", "passing that at line", p.line, "")
}

// exchangeBlockWeight is what reading the envelope of a block of type typeName costs: a block's
// weight, and for a table cell what a cell weighs less the paragraph it holds, which is charged as
// every paragraph is. Markdown's front matter is read apart from goldmark and weighs nothing, and
// is charged a block's weight here, since an exchange can write any number of it. The block an
// empty container is read as holding (impliedBlockWeight) is an envelope of its own, and is charged
// as one. Code, front matter and display formula text weighs nothing, as the lines of a code block
// or a display formula weigh nothing in markdown.
func exchangeBlockWeight(typeName string) int {
	if typeName == "table_cell" || typeName == "table_header" {
		return tableCellWeight - blockWeight
	}
	return blockWeight
}

// blankMarkdown reports whether body is blank lines alone, as goldmark reads a line (util.IsSpace),
// from which it reads no block.
func blankMarkdown(body string) bool {
	for index := range len(body) {
		if !util.IsSpace(body[index]) {
			return false
		}
	}
	return true
}

// nextLine is the line after the one read last, without its line feed, and false past the last
// line. A last line with no line feed is refused: every line of an exchange ends with one.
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

// readExchangeInline reads body, one paragraph's or heading's inline Markdown starting at line
// of the exchange and not blank (blankMarkdown), as Parse reads a paragraph, after a stand-in
// definition (writeStandInDefinition) of each label of keys it calls, so a call of a label the
// document defines reads as a reference, as it does in the document's rendering. Where readMath
// says the document holds math, a pair of dollars reads as a formula, as the read-back of such a
// document reads its rendering (ParseRendered), and where it does not, every dollar reads as
// text, whatever this build creates: the header the exchange carries decides it (ExchangeFormat).
// Markdown that reads as anything but one paragraph is refused, since a paragraph's text is all a
// body of inline Markdown holds, and so is markdown that a stand-in takes any line of. body is a
// piece of the exchange, so a U+FEFF it starts with is its first character (keepLeadingMark).
func readExchangeInline(body string, keys FootnoteLabelKeys, line int, readMath bool, budget *WriteBudget) ([]*Node, error) {
	labels := keys.Written(body)
	var standIns strings.Builder
	for _, label := range labels {
		writeStandInDefinition(&standIns, label, readMath)
		standIns.WriteString("\n\n")
	}
	prefix := standIns.String()
	reader := blockReader.withMath(readMath, true)
	doc, err := parseMarkdown(reader, prefix+body, origin{line: line - strings.Count(prefix, "\n"), server: len(prefix)}, keepLeadingMark, false, "", budget, nil)
	if err != nil {
		return nil, err
	}
	// goldmark continues a definition with a line indented four columns, across blank lines too,
	// so a stand-in can take in a body's first lines, or all of it: those lines would be lost.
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

// standInReadsAsItself reports whether block, read where a stand-in definition stands
// (writeStandInDefinition), is that definition and nothing more: a footnote definition holding one
// paragraph of standInDefinitionText.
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

// exchangeBody is what the body of a block's envelope holds (ExchangeFormat). The writer and the
// reader both take it from exchangeBodyOf, so a block owns the same text on both sides.
type exchangeBody int

const (
	// exchangeNoBody is the body of a block whose content is its children's envelopes: empty.
	exchangeNoBody exchangeBody = iota
	// exchangeInlineBody is a textblock's inline content, as the canonical rendering writes a
	// paragraph's.
	exchangeInlineBody
	// exchangeTextBody is the text of code, front matter or a display formula, byte for byte.
	exchangeTextBody
)

// exchangeBodyOf is what the body of a block of type typeName holds.
func exchangeBodyOf(typeName string) exchangeBody {
	switch typeName {
	case "paragraph", "heading":
		return exchangeInlineBody
	case "code_block", "frontmatter", "math_block":
		return exchangeTextBody
	}
	return exchangeNoBody
}

// exchangeKind is the kind of element (ElementKind) the installed manifest declares typeName as, a
// node of the Proof schema or a typed block, and false for a type that names no block: the
// document, an inline node, or one the manifest does not declare.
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

// exchangeAttribute is the rule one attribute of a built-in block is held to past the type of its
// typed field (nodeAttrCodecs), which a value of another type never reaches: the decoder keeps
// such a value in carried, and the exchange refuses it. null says whether the attribute may be
// null, holds whether a held value, of its field's type, has the shape (nil where every value its
// field holds has it), and want says the shape as a refusal names it.
type exchangeAttribute struct {
	null  bool
	holds func(value any) bool
	want  string
}

// admits reports whether entry, an attribute as Attrs.appendEntries lists it, has the shape: a
// value its typed field holds (attrEntry.core), null only where the rule takes null, and a held
// value that holds takes.
func (a exchangeAttribute) admits(entry attrEntry) bool {
	switch {
	case !entry.core:
		return false
	case entry.value == nil:
		return a.null
	}
	return a.holds == nil || a.holds(entry.value)
}

// exchangeBuiltInAttributes is, by type, each attribute a built-in block holds besides its id, in
// the shape its two writers give it: the parser (parseBlock, parseList, parseListItem,
// parseTableRow) and the browser editor, whose schema declares it (nodeAttrCodecs) and which
// alone writes some of its values, such as an ordered item's label and type, a heading's slug and
// a column's width. A built-in block of a type it does not name holds no attribute but its id. The
// canonical rendering writes several of these values as they are, so each shape is one it writes
// back as the block alone: a heading's level is the number of its marker's #s, one to six, and an
// ordered list's first number is written in the nine digits at most that both parsers read as a
// list's first number, the values those typed fields' decoders take (coreHeadingLevel,
// coreListOrder), which a value written to the field in Go is held to as well; and a code block's
// language is the first word of its opening fence's info string, so it is a word that fence reads
// back as written (fenceLanguageReadsBack). A cell's colspan and rowspan are the editor's as it
// stores them, whole numbers of 1 or more, of which the rendering writes at most maxColspan columns
// and the rows its table has left (tableGrid), and its widths are numbers JSON writes, none of them
// NaN or an infinity.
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

// fenceLanguageReadsBack reports whether language, a code block's, is read back as written from
// the opening fence the canonical rendering writes for it, its fence (codeBlockFence) and then
// language. Parse reads a code block's language as the first word of its fence's info string:
// goldmark trims the info string's white space at either end (util.IsSpace) and ends its first
// word at a space. A fence's run takes in a language that opens with the fence's character
// (codeFenceChar), and Parse refuses a language that decodes (languageDecodes). The empty
// language, which is written as a bare fence, is the editor's reading of a bare fence, and null
// the parser's.
func fenceLanguageReadsBack(language string) bool {
	if language == "" {
		return true
	}
	if strings.ContainsAny(language, " \n\r") || util.IsSpace(language[0]) || util.IsSpace(language[len(language)-1]) {
		return false
	}
	return language[0] != codeFenceChar(language) && !languageDecodes(language)
}

// exchangeAttributeFault says how attrs, a built-in block's, break exchangeBuiltInAttributes: the
// first attribute but the id in byte order (Attrs.entries), the empty name among them, that a
// block of type typeName holds no attribute of, or holds in another shape, a value its typed field
// does not hold among them; "" where none does. The decoder keeps a name in its typed field or in
// carried, never in both, so each name is one entry. A refusal names the value as JSON writes it,
// or as fmt does one JSON cannot write, such as a width that is NaN.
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

// exchangeTreeError refuses doc, a valid tree, where a block has no id of its own or shares one
// (storedBlockID), or where a text, an attribute or a written mark's attribute holds U+0000 or a
// string that is not UTF-8 (exchangeValueFault, exchangeAttributesFault): the exchange writes each
// as it is.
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

// exchangeHeaderFault reports whether header holds U+0000 or a string that is not UTF-8
// (exchangeValueFault), which no document's identity or transaction holds: RenderExchange refuses
// to write such a header, and ParseExchange refuses one whose JSON escapes U+0000, which the check
// of its text does not see and which decodes to U+0000.
func exchangeHeaderFault(header ExchangeHeader) bool {
	return exchangeValueFault(header.Base) || exchangeValueFault(header.Document)
}

// exchangeAttributesFault reports whether an attribute of entries, as Attrs.appendEntries and
// MarkAttrs.appendEntries list a node's or a mark's, holds U+0000 or a byte that is not UTF-8 in
// its name or in a string inside its value (exchangeValueFault).
func exchangeAttributesFault(entries []attrEntry) bool {
	for _, entry := range entries {
		if exchangeValueFault(entry.name) || exchangeValueFault(entry.value) {
			return true
		}
	}
	return false
}

// exchangeValueFault reports whether value, or a string, key or item inside it, holds U+0000 or a
// byte that is not UTF-8 (exchangeTextFault).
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

// exchangeTextFault is the offset of text's first U+0000 or byte that is not UTF-8, and whether it
// holds one. Text holding neither is told so without decoding it a rune at a time.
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

// exchangeJSON is value as canonical JSON: encoding/json's spelling, which writes a map's keys in
// byte order and a struct's fields in their declared order, with HTML escaping off.
func exchangeJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

// decodeExchangeJSON reads text, a header, into into, a pointer to a header's struct, refusing a
// key the struct does not name and any spelling but canonical JSON's (exchangeJSON), so one value
// has one spelling: a key repeated, out of order or spaced, and a number or a string written
// another way are all refused.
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

// longestLeadingColons is the longest run of colons that opens a line of text.
func longestLeadingColons(text string) int {
	longest := 0
	for line := range strings.SplitSeq(text, "\n") {
		longest = max(longest, colonRun(line))
	}
	return longest
}
