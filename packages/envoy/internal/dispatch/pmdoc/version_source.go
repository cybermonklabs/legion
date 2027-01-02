package pmdoc

import (
	"slices"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
)

// SourceBlock is a block of a Markdown text. From and To are its bytes there: those that the writer
// gives the same block in BlockOffset, or -1 for a block that no byte stands for.
type SourceBlock struct {
	Path     string
	Type     string
	SavedID  string
	From, To int
	Typed    *TypedSource
}

type TypedSource struct {
	From, To   int
	Attributes []blockwire.BlockAttributeValue
}

func VersionSource(markdown string) ([]SourceBlock, error) {
	normalized := lineending.ToLF(markdown)
	var blocks []SourceBlock
	_, err := parseMarkdown(storedVersionReader, normalized, fromStart, dropLeadingMark, true, "", readBackBudget(), func(doc *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets) {
		blocks = sourceBlocks(doc, sourceText{markdown: markdown, root: root, source: source, rest: rest, stored: storedOffsets(markdown, normalized, rest, offsets)})
	})
	if err != nil {
		return nil, err
	}
	return blocks, nil
}

var storedVersionReader = markdownReader{md: blockReader.md, stored: true}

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

func heldAttributes(directive *typedDirective, node *Node) []blockwire.BlockAttributeValue {
	typ, _ := typedBlock(directive.Name)
	var held []blockwire.BlockAttributeValue
	for _, attribute := range typ.Attributes {
		if value, ok := directive.Attrs[attribute.Name].(string); ok {
			listed := blockwire.BlockAttributeValue{Name: attribute.Name, Value: value, Kind: string(attribute.Kind)}
			if attribute.Kind == BlockAttributeMinutes {
				listed.Minutes = minutesDigits(node.Attrs.Block[attribute.Name])
			}
			held = append(held, listed)
		}
	}
	return held
}
