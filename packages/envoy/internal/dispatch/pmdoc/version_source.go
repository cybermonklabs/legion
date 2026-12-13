package pmdoc

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SourceBlock is one block of a stored document version as VersionSource lists it, read from the
// version's own bytes rather than from a rendering of them.
type SourceBlock struct {
	// Path is where the block stands in the version's whole parse: the zero-based index of each
	// block on the way down from the document, in decimal, joined by dots, so "2.0" is the first
	// block of the document's third. Inline nodes have no path, and every other block has one: a
	// typed block, a paragraph, a list and its items, a quote, a table, its rows and its cells, a
	// footnote definition, and the empty paragraph the parse reads where the browser editor's
	// schema needs one (an empty container, a list item opening with another block).
	Path string
	// Type is the block's node type.
	Type string
	// SavedID is the block id the version's markdown names for the block, as its opening line
	// writes it. Only a typed block's opening line names one, so it is "" for every other block
	// and for a typed block whose line names none. Two blocks naming one id both keep it here: no
	// id is repaired or minted.
	SavedID string
	// Typed is where a typed block stands in the version's bytes and what its opening line holds;
	// nil for every other block.
	Typed *TypedSource
}

// TypedSource is a typed block of a stored version as its bytes stand: From and To are byte
// offsets into the version's markdown exactly as it was stored, its line endings, its U+0000
// characters and the byte order mark it may start with included. From is where the block's
// opening fence starts, past the indentation of its line and the markers of the containers that
// hold it; To is where its closing line ends, before that line's line ending. A typed block that
// no line of its own closes ends where the typed block holding it ends, since that block's
// closing line closes both; one that a list item, a quote or a footnote definition holds ends at
// the end of the last line it holds that carries more than spaces and tabs. Attributes is each
// attribute of the type's schema that the opening line holds, in the schema's order, with the
// value as the line writes it, its character references decoded and no quotes, and the kind the
// schema declares it under: an attribute whose schema entry has `markdown: false` is listed too,
// since the version holds it, although the parse leaves it off the tree. It is nil for a line
// holding none.
type TypedSource struct {
	From, To   int
	Attributes []model.BlockAttributeValue
}

// VersionSource lists every block of markdown, a stored document version, in document order, a
// block ahead of the blocks it holds: its path in the version's whole parse, its type, the id its
// markdown names, and for a typed block, at every depth the parser admits one, its byte range in
// markdown and the attributes its opening line holds (TypedSource). It is the source a reader of a
// version's own bytes takes, rather than a rendering of them, whose ranges index markdown that
// was never stored.
//
// The read takes markdown as every reader of a document does: each CR LF and each lone carriage
// return ends a line (LineFeeds), a byte order mark the version starts with is dropped, and each
// U+0000 reads as U+FFFD. Each range is mapped back to the bytes markdown holds, so it cuts them,
// mark, line endings and all. It reads with the strict reader, refusing what that reader refuses
// except a bare opening line of a declared typed block (the engine's stored read, `stored` in
// ./engine-read-options.ts of packages/proof-editor). A version holding an element this build does
// not know is ErrUnknownElement, as a stored rendering read
// back is refused (ParseRenderingWithBlockIDs). The parse spends the read-back's budget, since a
// stored version is a reading of what a write stored. It mints no block id, so it reads the same
// listing from the same bytes every time.
func VersionSource(markdown string) ([]SourceBlock, error) {
	normalized := LineFeeds(markdown)
	policy := serverRead
	policy.Stored = true
	reading, err := readMarkdown(normalized, readOptions{policy: policy, frontmatter: true, budget: readBackBudget(), at: fromStart, syntax: true})
	if err != nil {
		return nil, err
	}
	return sourceBlocks(reading.doc, typedSpans(reading.syntax, normalized), storedOffsets(markdown, normalized)), nil
}

// storedOffsets maps an offset into normalized, LineFeeds of markdown, to the offset of the same
// byte in markdown, the bytes stored: back over each CR LF that normalized holds as one line feed.
// A lone carriage return took one byte and gave one, and moves nothing.
func storedOffsets(markdown, normalized string) func(int) int {
	if len(markdown) == len(normalized) {
		return func(offset int) int { return offset }
	}
	var joined []int
	for index := 0; index+1 < len(markdown); index++ {
		if markdown[index] == '\r' && markdown[index+1] == '\n' {
			joined = append(joined, index-len(joined))
			index++
		}
	}
	return func(offset int) int {
		earlier, _ := slices.BinarySearch(joined, offset)
		return offset + earlier
	}
}

// typedSpan is one typed block of a read's syntax tree: its name, the attributes its opening line
// holds, and its range in the markdown read (TypedSource).
type typedSpan struct {
	name     string
	attrs    BlockValues
	from, to int
}

// typedSpans is every typed block of root, a read's syntax tree, in document order, a block ahead
// of the blocks it holds, which is the order the read builds them into the tree. A typed block a
// line of its own closes ends where that line ends (closedTypedBlock); one held in a typed block
// that no line of its own closes ends where the block holding it ends; any other ends where the
// last line it holds ends, past no blank line, line ending or trailing space after it.
func typedSpans(root *mdengine.SyntaxNode, markdown string) []typedSpan {
	var spans []typedSpan
	var walk func(parent *mdengine.SyntaxNode, enclosing int)
	walk = func(parent *mdengine.SyntaxNode, enclosing int) {
		for index := range parent.Children {
			child := &parent.Children[index]
			if child.Type != "containerDirective" {
				walk(child, -1)
				continue
			}
			span := typedSpan{name: stringOr(child.Name), attrs: openerValues(child.Attributes), from: child.From, to: child.To}
			if !child.Closed {
				span.to = len(strings.TrimRight(markdown[:typedContentEnd(child, markdown)], " \t\r\n"))
				if enclosing >= 0 {
					span.to = enclosing
				}
			}
			spans = append(spans, span)
			walk(child, span.to)
		}
	}
	walk(root, -1)
	return spans
}

// openerValues is a typed block's opening line's attributes as the syntax tree holds them, as
// BlockValues: the id under BlockIDAttr, every other attribute as the string it reads as.
func openerValues(attributes map[string]*string) BlockValues {
	values := BlockValues{}
	for name, value := range attributes {
		if value == nil {
			continue
		}
		if name == "id" {
			name = BlockIDAttr
		}
		values[name] = *value
	}
	return values
}

func stringOr(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// sourceBlocks is the listing of doc, the tree read beside the syntax tree spans were read from:
// each block that is no inline node, in document order, with its path, and each typed one with
// the next of spans. The read makes one typed node of each typed block, in the syntax tree's order,
// and adds no typed node of its own, so the two orders agree; a listing that finds otherwise is a
// fault of the reader's, which readMarkdown answers as ErrPanic.
func sourceBlocks(doc *Node, spans []typedSpan, stored func(int) int) []SourceBlock {
	var blocks []SourceBlock
	next := 0
	var walk func(parent *Node, prefix []byte)
	walk = func(parent *Node, prefix []byte) {
		for index, child := range parent.Children {
			if isInlineNodeType(child.Type) {
				continue
			}
			path := strconv.AppendInt(prefix, int64(index), 10)
			block := SourceBlock{Path: string(path), Type: child.Type, SavedID: child.ID()}
			if IsTypedBlock(child.Type) {
				if next == len(spans) || spans[next].name != child.Type {
					panic(fmt.Sprintf("the listing of a version reached typed block %s, a %s, past what the syntax tree holds", block.Path, child.Type))
				}
				span := spans[next]
				next++
				block.Typed = &TypedSource{From: stored(span.from), To: stored(span.to), Attributes: heldAttributes(span)}
			}
			blocks = append(blocks, block)
			walk(child, append(path, '.'))
		}
	}
	walk(doc, nil)
	if next != len(spans) {
		panic(fmt.Sprintf("the listing of a version holds %d typed blocks where the syntax tree holds %d", next, len(spans)))
	}
	return blocks
}

// heldAttributes is each attribute of span's type that its opening line holds, in the schema's
// order (TypedSource.Attributes). The parse refused the line before this where it holds one the
// schema does not declare (typedDirectiveRefusal).
func heldAttributes(span typedSpan) []model.BlockAttributeValue {
	typ, _ := typedBlock(span.name)
	var held []model.BlockAttributeValue
	for _, attribute := range typ.Attributes {
		if value, ok := span.attrs[attribute.Name].(string); ok {
			held = append(held, model.BlockAttributeValue{Name: attribute.Name, Value: value, Kind: string(attribute.Kind)})
		}
	}
	return held
}
