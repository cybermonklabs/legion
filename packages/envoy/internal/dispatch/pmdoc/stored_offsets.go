package pmdoc

import (
	"strconv"
	"strings"
)

// Node is the block that b lists in blocks, the blocks of the text that b was read from, or nil where
// they hold none at its Path.
func (b SourceBlock) Node(blocks []*Node) *Node {
	var node *Node
	for step := range strings.SplitSeq(b.Path, ".") {
		index, err := strconv.Atoi(step)
		if err != nil || index < 0 || index >= len(blocks) {
			return nil
		}
		node = blocks[index]
		blocks = node.Children
	}
	return node
}

// StoredOffsets lists the blocks of tree, the document that a stored text reads as, as
// RenderWithBlockOffsets lists them, but with their places in that text: source is the text's own list.
// A block that no byte stands for has an empty range behind what stands before it.
func StoredOffsets(tree *Node, source []SourceBlock) ([]BlockOffset, error) {
	offsets := make([]BlockOffset, 0, len(source))
	unwritten := unwrittenParagraphs(tree)
	end, table := 0, ""
	for index, block := range source {
		if table != "" && strings.HasPrefix(block.Path, table) {
			continue
		}
		from, to := block.From, block.To
		if from < 0 {
			from, to = end, end
		}
		end = to
		if block.Type == "table" {
			table = block.Path + "."
		} else if index+1 < len(source) && strings.HasPrefix(source[index+1].Path, block.Path+".") {
			end = from
		}
		node := block.Node(tree.Children)
		if block.Type == "list_item" || node == nil || node.ID() == "" {
			continue
		}
		if _, skipped := unwritten[node]; skipped {
			continue
		}
		offset := BlockOffset{ID: node.ID(), Type: node.Type, From: from, To: to}
		if typ, typed := typedBlock(node.Type); typed {
			values, err := typedAttributeValues(node, typ)
			if err != nil {
				return nil, err
			}
			offset.Attributes = values
		}
		offsets = append(offsets, offset)
	}
	return offsets, nil
}
