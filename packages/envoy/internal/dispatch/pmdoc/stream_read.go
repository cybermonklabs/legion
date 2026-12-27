package pmdoc

import (
	"fmt"
	"reflect"

	"github.com/reearth/ygo/crdt"
)

// ReadBlockInTransaction reads one top-level element of a live document into a Node of the
// caller's own, inside the transaction holding that document, and reports whether
// ReadInTransaction would refuse the block.
//
// It reads by ReadUnshared's rules, the reader an edit reads its document with (treeOfUnshared),
// so a string-valued Yjs embed reads as a text node where ReadInTransaction refuses every embed,
// and the refusal it gives is the refusal ReadUnshared gives reading that block. Every read it
// makes takes no lock, which the transaction already holds: the element's attributes come from the
// transaction's own walk of them, which builds no map for an element holding only its block id, and
// its texts from the item walk.
//
// The block is not validated: a read of the whole document validates the tree it builds
// (ValidateReadDocument), and an edit validates the blocks it changes (validateNode).
//
// The rendering state retains the refusal flag. Content the transaction reader refuses
// (embeds, binary, Any, JSON or shared types) requires the edit's whole-document path,
// because UpdateDocument can encounter that content outside the touched blocks too.
func ReadBlockInTransaction(txn *crdt.Transaction, element *crdt.YXmlElement) (*Node, bool, error) {
	if txn == nil {
		return nil, false, fmt.Errorf("%w: ReadBlockInTransaction requires transaction", ErrSchema)
	}
	if element == nil {
		return nil, false, fmt.Errorf("%w: ReadBlockInTransaction requires an element", ErrSchema)
	}
	refused := TransactionReaderRefuses(element)
	block, err := readElementInTransaction(txn, element, 1)
	if err != nil {
		return nil, refused, err
	}
	return block, refused, nil
}

// ReadBlockInTransaction preserves the captured source defaults through one block read.
func (c SchemaContext) ReadBlockInTransaction(txn *crdt.Transaction, element *crdt.YXmlElement) (*Node, bool, error) {
	if c.manifest == nil || txn == nil || element == nil {
		return nil, false, fmt.Errorf("%w: block reader requires its context, transaction and element", ErrSchema)
	}
	refused := TransactionReaderRefuses(element)
	block, err := c.manifest.readElementInTransaction(txn, element, 1)
	return block, refused, err
}

// ReadUnsharedInTransaction is ReadUnshared of frag inside the transaction holding its document:
// the same tree, read by the same rules, with the same refusals, and validated once, read with
// the transaction's attribute walk (readElementInTransaction) and each fragment's children walked
// in place rather than copied out. It takes no lock, which the transaction already holds.
func ReadUnsharedInTransaction(txn *crdt.Transaction, frag *crdt.YXmlFragment) (ValidDocument, error) {
	if txn == nil {
		return ValidDocument{}, fmt.Errorf("%w: ReadUnsharedInTransaction requires transaction", ErrSchema)
	}
	children, err := readChildrenInTransaction(txn, frag, 1)
	if err != nil {
		return ValidDocument{}, err
	}
	return ValidateReadDocument(&Node{Type: "doc", Children: children})
}

// readElementInTransaction is readElement inside a transaction: the same node, read with the
// transaction's attribute walk in place of GetAttributeValues, which builds a map of every live
// attribute, and with ReadUnshared's text walk, which takes no lock. The walk takes the block id
// apart, so an element holding nothing else, as most of a document's do, builds no map at all. Its
// values are the caller's own (ownedValue), as Read's and ReadUnshared's are.
func readElementInTransaction(txn *crdt.Transaction, e *crdt.YXmlElement, depth int) (*Node, error) {
	return active.Load().readElementInTransaction(txn, e, depth)
}

func (m *compiledManifest) readElementInTransaction(txn *crdt.Transaction, e *crdt.YXmlElement, depth int) (*Node, error) {
	if err := treeDepthError(depth); err != nil {
		return nil, err
	}
	n := &Node{Type: e.NodeName}
	var id any
	var hasID bool
	var attrs map[string]any
	txn.EachXMLAttribute(e, func(key string, value any) bool {
		if key == BlockIDAttr {
			id, hasID = ownedValue(value), true
			return true
		}
		if attrs == nil {
			attrs = make(map[string]any)
		}
		attrs[key] = ownedValue(value)
		return true
	})
	n.Attrs = m.decodeNodeAttrsBesideID(e.NodeName, attrs, id, hasID, true, false)
	// A typed block an earlier build wrote may lack an attribute added since; it reads with the
	// attribute's default, as the browser editor reads it.
	if typ, typed := m.typedBlock(e.NodeName); typed {
		n.Attrs.Block = m.withWrittenDefaults(typ, n.Attrs.Block)
	}
	children, err := m.readChildrenInTransaction(txn, &e.YXmlFragment, depth+1)
	if err != nil {
		return nil, err
	}
	n.Children = children
	return n, nil
}

func readChildrenInTransaction(txn *crdt.Transaction, frag *crdt.YXmlFragment, depth int) ([]*Node, error) {
	return active.Load().readChildrenInTransaction(txn, frag, depth)
}

func (m *compiledManifest) readChildrenInTransaction(txn *crdt.Transaction, frag *crdt.YXmlFragment, depth int) ([]*Node, error) {
	var out []*Node
	var err error
	frag.EachChild(func(_ int, child crdt.XMLNode) bool {
		switch c := child.(type) {
		case *crdt.YXmlElement:
			var read *Node
			if read, err = m.readElementInTransaction(txn, c, depth); err != nil {
				return false
			}
			out = append(out, read)
		case *crdt.YXmlText:
			var nodes []*Node
			if nodes, err = readUnsharedText(c, true); err != nil {
				return false
			}
			out = append(out, nodes...)
		default:
			err = fmt.Errorf("%w: unexpected yjs child %T", ErrSchema, child)
			return false
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// TransactionReaderRefuses reports whether any text under e holds content ReadInTransaction
// refuses: anything other than a string or a format, which is an embed, binary, Any, JSON, a type
// or a deleted struct's content, every one of which that reader's delta walk refuses
// (yTextDeltaInTransaction) and ReadUnshared's walk reads or ignores. It reads each text's content
// kinds alone (YText.EachContentKind), so it takes no lock and allocates nothing.
//
// It descends no deeper than a read of the block does (treeDepthError, as
// readElementInTransaction bounds itself): a crafted document can nest elements without end, and
// a block that nests past that depth is one the read itself refuses, so nothing below the bound
// reaches a tree the flag is kept for.
func TransactionReaderRefuses(e *crdt.YXmlElement) bool {
	refused := false
	var fragment func(frag *crdt.YXmlFragment, depth int)
	fragment = func(frag *crdt.YXmlFragment, depth int) {
		frag.EachChild(func(_ int, child crdt.XMLNode) bool {
			switch c := child.(type) {
			case *crdt.YXmlElement:
				if treeDepthError(depth+1) == nil {
					fragment(&c.YXmlFragment, depth+1)
				}
			case *crdt.YXmlText:
				c.EachContentKind(func(kind crdt.ContentKind, _ reflect.Kind) bool {
					if kind != crdt.ContentKindString && kind != crdt.ContentKindFormat {
						refused = true
					}
					return !refused
				})
			}
			return !refused
		})
	}
	fragment(&e.YXmlFragment, 1)
	return refused
}

// TransactionReaderError records the strict transaction reader's first content
// refusal while a block is already being read or flagged. It walks content kinds
// only, without decoding text or retaining any of the live block's content.
func TransactionReaderError(element *crdt.YXmlElement) error {
	var visit func(*crdt.YXmlFragment, int) error
	visit = func(fragment *crdt.YXmlFragment, depth int) error {
		var err error
		fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
			switch node := child.(type) {
			case *crdt.YXmlElement:
				err = treeDepthError(depth)
				if err == nil {
					err = visit(&node.YXmlFragment, depth+1)
				}
			case *crdt.YXmlText:
				for item := yTextStart(node); item != nil; item = item.Right {
					if item.Deleted {
						continue
					}
					switch content := item.Content.(type) {
					case *crdt.ContentString, *crdt.ContentFormat:
					case *crdt.ContentEmbed:
						err = fmt.Errorf("%w: unsupported Yjs text embed %T", ErrSchema, content.Val)
					default:
						err = fmt.Errorf("%w: unsupported Yjs text content %T", ErrSchema, item.Content)
					}
					if err != nil {
						break
					}
				}
			}
			return err == nil
		})
		return err
	}
	return visit(&element.YXmlFragment, 2)
}
