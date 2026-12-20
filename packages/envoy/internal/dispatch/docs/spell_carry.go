package docs

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// carriedSpelling is spelled's spelling for tree, where tree equals spelled's tree in everything
// but the ids of blocks a build of the write minted: a block an edit inserts, one a browser added
// with no id, a new block of a parse. Each build of a write mints those afresh, so the tree a write
// builds under its lock names other ids than the one it spelled before the lock, and its spelling,
// made of the same text, differs only in them. So the ids are carried: tree with spelled's ids in
// place of its own must be spelled's tree node for node, seeds and every other attribute included
// (pmdoc.Spellings.Lookup), and the spelling is given back with tree's ids in place of spelled's. A
// typed block writes its id into the markdown, which is carried there where the two ids are of one
// length, as minted ids are, and appear once; any other difference is no carry. The spelling's
// layout, which holds the ids it was rendered with, is dropped.
func carriedSpelling(spelled *runSpelling, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, bool) {
	toSpelled, toTree, typed, ok := carriedIDs(spelled.tree, tree)
	if !ok || len(toSpelled) == 0 {
		return pmdoc.DocumentSpelling{}, false
	}
	aligned := withBlockIDs(tree, toSpelled)
	spelling, ok := spelled.memo.Lookup(form, aligned)
	if !ok {
		return pmdoc.DocumentSpelling{}, false
	}
	return renamedSpelling(spelling, aligned, tree, toTree, typed)
}

// carriedIDs pairs the blocks of spelled and tree, two trees equal but for block ids
// (pmdoc.Node.Equal), in document order, and answers each id of tree that differs from its
// spelled block's, mapped to that one (toSpelled) and back (toTree), with the typed blocks' pairs
// among them. A block holding an id on one side and none on the other, an id mapped to two, an id
// another block of tree holds as its own, or a typed block's ids of two lengths is no carry.
func carriedIDs(spelled, tree *pmdoc.Node) (toSpelled, toTree map[string]string, typed [][2]string, ok bool) {
	var left, right []*pmdoc.Node
	pmdoc.Walk(spelled, func(node *pmdoc.Node) bool { left = append(left, node); return true })
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool { right = append(right, node); return true })
	if len(left) != len(right) {
		return nil, nil, nil, false
	}
	held := make(map[string]bool)
	for _, node := range right {
		if id := node.ID(); id != "" {
			held[id] = true
		}
	}
	toSpelled, toTree = make(map[string]string), make(map[string]string)
	for index, node := range right {
		from, to := node.ID(), left[index].ID()
		if from == to {
			continue
		}
		if from == "" || to == "" || held[to] {
			return nil, nil, nil, false
		}
		if mapped, seen := toSpelled[from]; seen && mapped != to {
			return nil, nil, nil, false
		}
		if mapped, seen := toTree[to]; seen && mapped != from {
			return nil, nil, nil, false
		}
		if pmdoc.IsTypedBlock(node.Type) {
			if len(from) != len(to) {
				return nil, nil, nil, false
			}
			typed = append(typed, [2]string{to, from})
		}
		toSpelled[from], toTree[to] = to, from
	}
	return toSpelled, toTree, typed, true
}

// withBlockIDs is a copy of tree with each block whose id ids maps given the id it maps to. The
// copy shares nothing it changes with tree: each node is copied, its seeds with it.
func withBlockIDs(tree *pmdoc.Node, ids map[string]string) *pmdoc.Node {
	if tree == nil {
		return nil
	}
	copied := *tree
	if id, renamed := ids[tree.ID()]; renamed && tree.ID() != "" {
		copied.SetID(id)
	}
	if len(tree.Children) > 0 {
		copied.Children = make([]*pmdoc.Node, len(tree.Children))
		for index, child := range tree.Children {
			copied.Children[index] = withBlockIDs(child, ids)
		}
	}
	return &copied
}

// renameBlockIDs gives each block of tree whose id ids maps the id it maps to, in place.
func renameBlockIDs(tree *pmdoc.Node, ids map[string]string) {
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if to, renamed := ids[node.ID()]; renamed && node.ID() != "" {
			node.SetID(to)
		}
		return true
	})
}

// renamedSpelling is spelling, made of aligned, given back for tree: its tree, offsets, losses and
// held blocks with each id toTree maps renamed, and each typed block's id renamed in its markdown,
// typed holding the pairs (spelled's id, tree's). Its layout goes.
func renamedSpelling(spelling pmdoc.DocumentSpelling, aligned, tree *pmdoc.Node, toTree map[string]string, typed [][2]string) (pmdoc.DocumentSpelling, bool) {
	var ok bool
	if spelling.Markdown, ok = renamedTypedIDs(spelling.Markdown, typed); !ok {
		return pmdoc.DocumentSpelling{}, false
	}
	if spelling.Unbound != "" {
		if spelling.Unbound, ok = renamedTypedIDs(spelling.Unbound, typed); !ok {
			return pmdoc.DocumentSpelling{}, false
		}
	}
	if spelling.ReadBack.Markdown != "" {
		if spelling.ReadBack.Markdown, ok = renamedTypedIDs(spelling.ReadBack.Markdown, typed); !ok {
			return pmdoc.DocumentSpelling{}, false
		}
	}
	if spelling.Tree == aligned {
		spelling.Tree = tree
	} else {
		spelling.Tree = withBlockIDs(spelling.Tree, toTree)
	}
	if spelling.ReadBack.Tree != nil {
		spelling.ReadBack.Tree = withBlockIDs(spelling.ReadBack.Tree, toTree)
	}
	spelling.Offsets = renamedOffsets(spelling.Offsets, toTree)
	spelling.UnboundOffsets = renamedOffsets(spelling.UnboundOffsets, toTree)
	spelling.Losses = slices.Clone(spelling.Losses)
	for index, loss := range spelling.Losses {
		if id, renamed := toTree[loss.BlockID]; renamed {
			spelling.Losses[index].BlockID = id
		}
	}
	if held := spelling.Held; held != nil {
		renamed := *held
		renamed.Blocks = slices.Clone(held.Blocks)
		for index, id := range renamed.Blocks {
			if to, ok := toTree[id]; ok {
				renamed.Blocks[index] = to
			}
		}
		spelling.Held = &renamed
	}
	spelling.Layout = nil
	return spelling, true
}

func renamedOffsets(offsets []pmdoc.BlockOffset, toTree map[string]string) []pmdoc.BlockOffset {
	if offsets == nil {
		return nil
	}
	renamed := slices.Clone(offsets)
	for index, offset := range renamed {
		if id, ok := toTree[offset.ID]; ok {
			renamed[index].ID = id
		}
	}
	return renamed
}

// renamedTypedIDs is markdown with each typed block's id attribute renamed, typed holding the pairs
// (from, to) of one length, so no offset moves; false where an attribute does not appear exactly
// once.
func renamedTypedIDs(markdown string, typed [][2]string) (string, bool) {
	for _, pair := range typed {
		from, to := pmdoc.TypedBlockIDAttribute(pair[0]), pmdoc.TypedBlockIDAttribute(pair[1])
		if len(from) != len(to) || strings.Count(markdown, from) != 1 {
			return "", false
		}
		markdown = strings.Replace(markdown, from, to, 1)
	}
	return markdown, true
}
