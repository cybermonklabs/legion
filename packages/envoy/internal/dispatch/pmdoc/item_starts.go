package pmdoc

import (
	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
)

// ItemBlock is one top-level block of markdown as ItemStarts reads it: Type is its node type,
// Start the byte of markdown where it starts, as ParseWithSourceStarts answers it (-1 where the
// parse records none), and Items the start of the line of each row of a table and of each item of
// a list the block holds, at any depth, in the order markdown writes them. A table's header row is
// no row here.
type ItemBlock struct {
	Type  string
	Start int
	Items []int
}

// ItemStarts reads markdown as ParseWithSourceStarts does, a leading U+FEFF as text included, but
// with no bound on the elements it makes, as a rendering is read (readBackBudget), and answers its
// top-level blocks with the rows and items each holds (ItemBlock). It is for a caller that must cut
// a text too large for one write, such as a report it posts in part, at the blocks, rows and items
// Dispatch reads in it, rather than at those another reader finds: Dispatch's own block parsers
// keep a list whose first item is empty open over the ordered list under it (emptyItemGuard), and
// read a typed block (`:::`) and a footnote definition as one block across their empty lines,
// where goldmark's stock CommonMark parsers read paragraphs and code. Each offset is markdown's
// own, mapped back as ParseWithSourceStarts maps its starts (startsInMarkdown).
func ItemStarts(markdown string) ([]ItemBlock, error) {
	var blocks []ItemBlock
	_, err := parseMarkdown(blockReader, markdown, fromStart, keepLeadingMark, true, "", readBackBudget(), func(doc *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets) {
		starts := startsInMarkdown(sourceStarts(doc, root, rest), offsets)
		blocks = make([]ItemBlock, len(doc.Children))
		index := 0
		if rest > 0 {
			blocks[0] = ItemBlock{Type: doc.Children[0].Type, Start: starts[0]}
			index = 1
		}
		for block := root.FirstChild(); index < len(blocks); index++ {
			blocks[index] = ItemBlock{Type: doc.Children[index].Type, Start: starts[index]}
			if block == nil {
				continue
			}
			_ = ast.Walk(block, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
				switch node.(type) {
				case *ast.ListItem, *extensionast.TableRow:
					if at := sourceStart(node); entering && at >= 0 {
						at = rest + lineStart(source, at)
						offsets.inMarkdown(&at)
						blocks[index].Items = append(blocks[index].Items, at)
					}
				}
				return ast.WalkContinue, nil
			})
			block = block.NextSibling()
		}
	})
	if err != nil {
		return nil, err
	}
	return blocks, nil
}
