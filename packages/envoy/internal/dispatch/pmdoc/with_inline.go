package pmdoc

import "slices"

// WithInline is block with the inline nodes of one textblock in it replaced. start is the place of
// that textblock's first inline node, counted as ProseMirror counts with block at 0, and r is a range
// of the textblock's content. The nodes that stay are those of block.
func WithInline(block *Node, start int, r Range, with []*Node) (*Node, error) {
	out := *block
	if start == 1 {
		return &out, spliceInline(&out, Range{From: r.From + 1, To: r.To + 1}, 0, with)
	}
	position := 1
	for index, child := range block.Children {
		size := nodeSize(child)
		if start > position && start < position+size {
			inner, err := WithInline(child, start-position, r, with)
			if err != nil {
				return nil, err
			}
			out.Children = slices.Clone(block.Children)
			out.Children[index] = inner
			return &out, nil
		}
		position += size
	}
	return nil, ErrTargetNotFound
}

// InlineIn is the inline nodes that stand in a range of a textblock's content, with a text node cut
// where the range cuts it.
func InlineIn(textblock *Node, r Range) ([]*Node, error) {
	return inlineRange(textblock, 0, r.From+1, r.To+1)
}

// SizeOf is the size of a node, counted as ProseMirror counts.
func SizeOf(node *Node) int { return nodeSize(node) }
