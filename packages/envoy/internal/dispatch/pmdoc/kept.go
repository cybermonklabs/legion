package pmdoc

import "github.com/reearth/ygo/crdt"

// ReadKeptBlocks reads each of elements, top-level blocks of one document, for a caller that keeps
// the nodes until their blocks change. Nobody writes in them: many readers hold one at the same time.
// A text that the document holds in one piece is that piece, and no copy of it. A node is nil where
// ReadUnsharedKeeping could not take it in place of its block: where the block is outside the schema,
// or holds more than a node says. All are nil where the process does not serve schema. The caller
// holds the document's lock, or is alone with the document.
func ReadKeptBlocks(schema Schema, elements []*crdt.YXmlElement) []*Node {
	nodes := make([]*Node, len(elements))
	reader := unsharedReader(nil)
	reader.sharesWords = true
	for index, element := range elements {
		found := reader.inexact.found
		node, err := reader.element(element, nil, 1)
		if err == nil && reader.inexact.found == found && validateNode(node, 1) == nil && isBlockNodeType(node.Type) {
			nodes[index] = node
		}
	}
	if active.Load() != schema.manifest {
		clear(nodes)
	}
	return nodes
}

// ReadUnsharedKeeping reads frag as ReadUnshared does, and takes each top-level block for which kept
// has a node (ReadKeptBlocks) from there. kept has one place for each child of frag, in the order of
// frag, and its nodes were read under schema. Where kept does not fit frag, where the process does not
// serve schema, and where the document is outside the schema, it reads frag whole.
func ReadUnsharedKeeping(frag *crdt.YXmlFragment, schema Schema, kept []*Node) (ValidDocument, error) {
	children := frag.Children()
	if len(children) != len(kept) {
		return ReadUnshared(frag)
	}
	reader := unsharedReader(nil)
	tree := &Node{Type: "doc", Children: make([]*Node, len(children))}
	for index, child := range children {
		node := kept[index]
		if node == nil {
			block, element := child.(*crdt.YXmlElement)
			if !element {
				return ReadUnshared(frag)
			}
			var err error
			if node, err = reader.element(block, nil, 1); err != nil || validateNode(node, 1) != nil {
				return ReadUnshared(frag)
			}
		}
		tree.Children[index] = node
	}
	if validateContent(tree) != nil || active.Load() != schema.manifest {
		return ReadUnshared(frag)
	}
	return ValidDocument{doc: tree, schema: schema.manifest, inexact: reader.inexact}, nil
}
