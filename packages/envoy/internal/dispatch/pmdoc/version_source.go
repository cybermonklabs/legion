package pmdoc

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SourceBlock is one block of a stored document version as VersionSource lists it, read from the
// version's own bytes rather than from a rendering of them.
type SourceBlock struct {
	Path    string
	Type    string
	SavedID string
	Typed   *TypedSource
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
// The parse reads markdown as every reader of a document does: each CR LF and each lone carriage
// return ends a line (LineFeeds), a byte order mark the version starts with is dropped, and each
// U+0000 reads as U+FFFD (parseMarkdown). Each range is mapped back to the bytes markdown holds,
// so it cuts them, mark, line endings and all. It reads with the document parser
// (storedVersionReader), refusing what that parser refuses except the opening line
// parseStoredDirectiveOpen reads. A version holding an element this build does not know is
// ErrUnknownElement, as a stored rendering read back is refused (ParseRenderingWithBlockIDs). The
// parse spends the read-back's budget, since a stored version is a reading of what a write stored.
// It mints no block id, so it reads the same listing from the same bytes every time.
func VersionSource(markdown string) ([]SourceBlock, error) {
	normalized := LineFeeds(markdown)
	var blocks []SourceBlock
	_, err := parseMarkdown(storedVersionReader, normalized, fromStart, dropLeadingMark, true, "", readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		blocks = sourceBlocks(doc, typedSpans(root), storedOffsets(markdown, normalized, rest, offsets))
	})
	if err != nil {
		return nil, err
	}
	return blocks, nil
}

var storedVersionReader = markdownReader{md: blockReader.md, stored: true}

type typedSpan struct {
	name     string
	attrs    BlockValues
	from, to int
}

func typedSpans(root ast.Node) []typedSpan {
	var spans []typedSpan
	var walk func(parent ast.Node, enclosing int)
	walk = func(parent ast.Node, enclosing int) {
		for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
			directive, typed := child.(*typedDirective)
			if !typed {
				if first := child.FirstChild(); first != nil && first.Type() == ast.TypeBlock {
					walk(child, -1)
				}
				continue
			}
			span := typedSpan{name: directive.Name, attrs: directive.Attrs, from: directive.opener, to: directive.end}
			if !directive.Closed && enclosing >= 0 {
				span.to = enclosing
			}
			spans = append(spans, span)
			walk(directive, span.to)
		}
	}
	walk(root, -1)
	return spans
}

func storedOffsets(markdown, normalized string, rest int, offsets markdownOffsets) func(int) int {
	var joined []int
	if len(markdown) != len(normalized) {
		joined = joinedLineEndings(markdown, len(markdown)-len(normalized))
	}
	return func(offset int) int {
		offset += rest
		offsets.inMarkdown(&offset)
		earlier, _ := slices.BinarySearch(joined, offset)
		return offset + earlier
	}
}

func joinedLineEndings(markdown string, joins int) []int {
	joined := make([]int, 0, joins)
	for index := 0; index+1 < len(markdown); index++ {
		if markdown[index] == '\r' && markdown[index+1] == '\n' {
			joined = append(joined, index-len(joined))
			index++
		}
	}
	return joined
}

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
					panic(fmt.Sprintf("the listing of a version reached typed block %s, a %s, past what the goldmark tree holds", block.Path, child.Type))
				}
				span := spans[next]
				next++
				block.Typed = &TypedSource{From: stored(span.from), To: stored(span.to), Attributes: heldAttributes(span, child)}
			}
			blocks = append(blocks, block)
			walk(child, append(path, '.'))
		}
	}
	walk(doc, nil)
	if next != len(spans) {
		panic(fmt.Sprintf("the listing of a version holds %d typed blocks where the goldmark tree holds %d", next, len(spans)))
	}
	return blocks
}

func heldAttributes(span typedSpan, node *Node) []model.BlockAttributeValue {
	typ, _ := typedBlock(span.name)
	var held []model.BlockAttributeValue
	for _, attribute := range typ.Attributes {
		if value, ok := span.attrs[attribute.Name].(string); ok {
			listed := model.BlockAttributeValue{Name: attribute.Name, Value: value, Kind: string(attribute.Kind)}
			if attribute.Kind == BlockAttributeMinutes {
				listed.Minutes = minutesDigits(node.Attrs.Block[attribute.Name])
			}
			held = append(held, listed)
		}
	}
	return held
}
