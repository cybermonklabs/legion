package pmdoc

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type SourceBlock struct {
	Path    string
	Type    string
	SavedID string
	Typed   *TypedSource
}

type TypedSource struct {
	From, To   int
	Attributes []blockwire.BlockAttributeValue
}

func VersionSource(markdown string) ([]SourceBlock, error) {
	return CurrentSchemaContext().VersionSource(markdown)
}

// VersionSource lists stored blocks using this context for the complete read.
func (c SchemaContext) VersionSource(markdown string) ([]SourceBlock, error) {
	if c.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	normalized := LineFeeds(markdown)
	var blocks []SourceBlock
	_, err := c.manifest.parseMarkdown(storedVersionReader, normalized, fromStart, dropLeadingMark, true, "", readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		blocks = c.manifest.sourceBlocks(doc, typedSpans(root), storedOffsets(markdown, normalized, rest, offsets))
	})
	if err != nil {
		return nil, err
	}
	return blocks, nil
}

func StoredVersionHasTypedBlock(markdown, blockType string) (found bool, err error) {
	return CurrentSchemaContext().StoredVersionHasTypedBlock(markdown, blockType)
}

// StoredVersionHasTypedBlock reports whether stored markdown opens blockType under this context.
func (c SchemaContext) StoredVersionHasTypedBlock(markdown, blockType string) (found bool, err error) {
	if c.manifest == nil {
		return false, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	defer recoverPanic(&found, &err, "finding typed blocks in stored markdown")
	unmarked, _ := text.WithoutLeadingMark(LineFeeds(markdown))
	source := []byte(nulAsReplacement(unmarked))
	_, rest, unclosed := parseFrontmatterBlock(source)
	root, _, _, err := storedVersionReader.readWithManifest(c.manifest, source[rest:], unclosed, readBackBudget(), 0)
	if err != nil {
		return false, err
	}
	err = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			if directive, ok := node.(*typedDirective); ok && directive.Name == blockType {
				found = true
				return ast.WalkStop, nil
			}
		}
		return ast.WalkContinue, nil
	})
	return found, err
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

func (m *compiledManifest) sourceBlocks(doc *Node, spans []typedSpan, stored func(int) int) []SourceBlock {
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
			if _, typed := m.types[child.Type]; typed {
				if next == len(spans) || spans[next].name != child.Type {
					panic(fmt.Sprintf("the listing of a version reached typed block %s, a %s, past what the goldmark tree holds", block.Path, child.Type))
				}
				span := spans[next]
				next++
				block.Typed = &TypedSource{From: stored(span.from), To: stored(span.to), Attributes: m.heldAttributes(span, child)}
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

func (m *compiledManifest) heldAttributes(span typedSpan, node *Node) []blockwire.BlockAttributeValue {
	typ, _ := m.typedBlock(span.name)
	var held []blockwire.BlockAttributeValue
	for _, attribute := range typ.Attributes {
		if value, ok := span.attrs[attribute.Name].(string); ok {
			listed := blockwire.BlockAttributeValue{Name: attribute.Name, Value: value, Kind: string(attribute.Kind)}
			if attribute.Kind == BlockAttributeMinutes {
				listed.Minutes = minutesDigits(node.Attrs.Block[attribute.Name])
			}
			held = append(held, listed)
		}
	}
	return held
}
