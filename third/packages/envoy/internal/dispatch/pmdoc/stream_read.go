package pmdoc

import (
	"fmt"

	"github.com/reearth/ygo/crdt"
)

// ReadBlockInTransaction owns one element's tree, using ReadUnshared's rules
// inside the transaction holding its document. It does not validate the block.
func ReadBlockInTransaction(txn *crdt.Transaction, element *crdt.YXmlElement) (*Node, error) {
	return readBlockInTransaction(txn, newUnsharedTexts(), element)
}

func readBlockInTransaction(txn *crdt.Transaction, texts *unsharedTexts, element *crdt.YXmlElement) (*Node, error) {
	if txn == nil {
		return nil, fmt.Errorf("%w: ReadBlockInTransaction requires transaction", ErrSchema)
	}
	if element == nil {
		return nil, fmt.Errorf("%w: ReadBlockInTransaction requires an element", ErrSchema)
	}
	return readElementInTransaction(txn, texts, element, 1)
}

// FillFrom is Fill of the block that ReadBlockInTransaction reads from element, the live block that
// the stand-in at index stands for. It also keeps which rows of the block element holds in another
// form than the tree does, so that the batch's write can pass over the rows that the edit left
// alone (UpdateDocumentBlocks). A block that Fill took is compared row by row.
func (d *SparseDocument) FillFrom(txn *crdt.Transaction, index int, element *crdt.YXmlElement) error {
	texts := newUnsharedTexts()
	if d != nil && d.slots != nil {
		if d.slots.inexact == nil {
			d.slots.inexact = &inexactNodes{}
		}
		texts.inexact = d.slots.inexact
	}
	block, err := readBlockInTransaction(txn, texts, element)
	if err != nil {
		return err
	}
	if err := d.Fill(index, block); err != nil {
		return err
	}
	stand := d.doc.Children[index]
	d.slots.filled[stand].tracked = true
	if texts.inexact.nodes[block] {
		texts.inexact.nodes[stand] = true
	}
	return nil
}

// ReadUnsharedInTransaction reads and validates the same owned tree as
// ReadUnshared, inside the transaction holding the fragment's document.
// Schema-dependent decisions use the served schema; the enclosing write step
// must repeat if its at-use schema check observes an install.
func ReadUnsharedInTransaction(txn *crdt.Transaction, frag *crdt.YXmlFragment) (ValidDocument, error) {
	if txn == nil {
		return ValidDocument{}, fmt.Errorf("%w: ReadUnsharedInTransaction requires transaction", ErrSchema)
	}
	texts := newUnsharedTexts()
	texts.inexact = &inexactNodes{}
	children, err := readChildrenInTransaction(txn, texts, frag, 1)
	if err != nil {
		return ValidDocument{}, err
	}
	valid, err := ValidateReadDocument(&Node{Type: "doc", Children: children})
	if err != nil {
		return ValidDocument{}, err
	}
	valid.inexact = texts.inexact
	return valid, nil
}

func readElementInTransaction(txn *crdt.Transaction, texts *unsharedTexts, e *crdt.YXmlElement, depth int) (*Node, error) {
	if err := treeDepthError(depth); err != nil {
		return nil, err
	}
	raw := make(map[string]any)
	txn.EachXMLAttribute(e, func(key string, value any) bool {
		raw[key] = value
		return true
	})
	before := texts.inexact.count()
	n := readElementNode(e.NodeName, raw, true, texts.inexact)
	children, err := readChildrenInTransaction(txn, texts, &e.YXmlFragment, depth+1)
	if err != nil {
		return nil, err
	}
	n.Children = children
	texts.inexact.nameSince(before, n)
	return n, nil
}

func readChildrenInTransaction(txn *crdt.Transaction, texts *unsharedTexts, frag *crdt.YXmlFragment, depth int) ([]*Node, error) {
	var out []*Node
	var err error
	frag.EachChild(func(_ int, child crdt.XMLNode) bool {
		switch c := child.(type) {
		case *crdt.YXmlElement:
			var node *Node
			node, err = readElementInTransaction(txn, texts, c, depth)
			if err == nil {
				texts.inexact.note(node.Type == "text")
				out = append(out, node)
			}
		case *crdt.YXmlText:
			var nodes []*Node
			nodes, err = texts.read(c, true)
			if err == nil {
				texts.inexact.noteText(out, nodes)
				out = append(out, nodes...)
			}
		default:
			err = fmt.Errorf("%w: unexpected yjs child %T", ErrSchema, child)
		}
		return err == nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
