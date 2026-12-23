package pmdoc

import (
	"fmt"
	"slices"
)

// BlockRemoval is the path, the child indexes from the document down, of the outermost node
// DeleteBlockKeeping(blockID, held) removes from the tree d validated with all that node holds:
// the block carrying blockID where blocks inside it that held does not name take its place
// (keptBlocks), and otherwise that block or the list, list item or blockquote its removal empties,
// up through every such container (removalRoot). MoveBlock takes the block it moves out of its
// place by the same removal, so BlockRemoval(blockID, nil) is what a move of blockID removes
// there; a paragraph that is its list item's whole content moves as that item, and the item's
// removal empties the containers the paragraph's does. The zero ValidDocument wants a document.
func (d ValidDocument) BlockRemoval(blockID string, held map[string]struct{}) ([]int, error) {
	if d.doc == nil {
		return nil, wantsDocument("BlockRemoval")
	}
	path, _, ok := findBlock(d.doc, blockID)
	if !ok {
		return nil, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
	}
	if kept, _ := keptBlocks(nodeAtPath(d.doc, path), held); len(kept) > 0 {
		return path, nil
	}
	return removalRoot(d.doc, path), nil
}

// TextblockRemoval is the path of the outermost node DeleteTextblock(r) removes from the tree d
// validated with all it holds, and nil where it removes none: the textblock whose whole text r
// covers, or the list item that goes with that text, or else the list, list item or blockquote
// that removal empties, up through every such container (removalRoot). A list item whose one
// nested list's items take its place keeps every block it held but its text, so the textblock is
// what it removes. Its error is DeleteTextblock's refusal of r (ErrListItemContent). The zero
// ValidDocument wants a document.
func (d ValidDocument) TextblockRemoval(r Range) ([]int, error) {
	if d.doc == nil {
		return nil, wantsDocument("TextblockRemoval")
	}
	removePath, hoistNested, found, err := textblockRemoval(d.doc, r)
	if err != nil || !found {
		return nil, err
	}
	if hoistNested {
		removePath = append(slices.Clip(removePath), 0)
	} else {
		removePath = removalRoot(d.doc, removePath)
	}
	return removePath, nil
}

// UncoveredBlocks is what of the node at path in the tree d validated, the outermost node a
// removal takes there (BlockRemoval, TextblockRemoval), a guard naming the block ids in named
// leaves uncovered, as the listing names blocks (listedBlocks): nothing where a node from the
// document down to that node, the node included, carries a named id, and otherwise what
// uncoveredIn finds in that node. An empty path, which a removal of nothing answers, takes
// nothing, so it leaves nothing uncovered, and the zero ValidDocument, which holds no tree, leaves
// nothing uncovered either.
func (d ValidDocument) UncoveredBlocks(path []int, named map[string]struct{}) []string {
	if d.doc == nil || len(path) == 0 {
		return nil
	}
	node := d.doc
	for _, index := range path {
		node = node.Children[index]
		if carriesNamedID(node, named) {
			return nil
		}
	}
	return uncoveredIn(node, named)
}

func uncoveredIn(node *Node, named map[string]struct{}) []string {
	if carriesNamedID(node, named) {
		return nil
	}
	if !wrapsBlocks(node.Type) || !holdsNamedBlock(node, named) {
		return listedBlocks(node)
	}
	var uncovered []string
	for _, child := range node.Children {
		uncovered = append(uncovered, uncoveredIn(child, named)...)
	}
	return uncovered
}

func carriesNamedID(node *Node, named map[string]struct{}) bool {
	id := node.ID()
	if id == "" {
		return false
	}
	_, found := named[id]
	return found
}

func holdsNamedBlock(node *Node, named map[string]struct{}) bool {
	holds := false
	Walk(node, func(inner *Node) bool {
		holds = holds || (inner != node && carriesNamedID(inner, named))
		return !holds
	})
	return holds
}

func listedBlocks(node *Node) []string {
	if id := node.ID(); id != "" && node.Type != "list_item" {
		return []string{id}
	}
	var ids []string
	for _, child := range node.Children {
		if !isInlineNodeType(child.Type) {
			ids = append(ids, listedBlocks(child)...)
		}
	}
	return ids
}
