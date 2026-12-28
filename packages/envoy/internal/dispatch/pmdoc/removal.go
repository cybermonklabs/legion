package pmdoc

import (
	"fmt"
	"slices"
)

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
