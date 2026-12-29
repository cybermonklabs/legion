package pmdoc

import (
	"fmt"
	"reflect"

	"github.com/reearth/ygo/crdt"
)

// ReadBlockInTransaction owns one element's tree, using ReadUnshared's rules
// inside the transaction holding its document. It does not validate the block.
// The flag identifies text content the stricter ReadInTransaction refuses, so
// callers can retain that reader's whole-document refusal behavior.
func ReadBlockInTransaction(txn *crdt.Transaction, element *crdt.YXmlElement) (*Node, bool, error) {
	if txn == nil {
		return nil, false, fmt.Errorf("%w: ReadBlockInTransaction requires transaction", ErrSchema)
	}
	if element == nil {
		return nil, false, fmt.Errorf("%w: ReadBlockInTransaction requires an element", ErrSchema)
	}
	refused := TransactionReaderRefuses(element)
	block, err := readElementInTransaction(txn, element, 1)
	return block, refused, err
}

// ReadUnsharedInTransaction reads and validates the same owned tree as
// ReadUnshared, inside the transaction holding the fragment's document.
// Schema-dependent decisions use the served schema; the enclosing write step
// must repeat if its at-use schema check observes an install.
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

func readElementInTransaction(txn *crdt.Transaction, e *crdt.YXmlElement, depth int) (*Node, error) {
	if err := treeDepthError(depth); err != nil {
		return nil, err
	}
	raw := make(map[string]any)
	txn.EachXMLAttribute(e, func(key string, value any) bool {
		raw[key] = value
		return true
	})
	n := readElementNode(e.NodeName, raw, true)
	children, err := readChildrenInTransaction(txn, &e.YXmlFragment, depth+1)
	if err != nil {
		return nil, err
	}
	n.Children = children
	return n, nil
}

func readChildrenInTransaction(txn *crdt.Transaction, frag *crdt.YXmlFragment, depth int) ([]*Node, error) {
	var out []*Node
	var err error
	frag.EachChild(func(_ int, child crdt.XMLNode) bool {
		switch c := child.(type) {
		case *crdt.YXmlElement:
			var node *Node
			node, err = readElementInTransaction(txn, c, depth)
			if err == nil {
				out = append(out, node)
			}
		case *crdt.YXmlText:
			var nodes []*Node
			nodes, err = readUnsharedText(c, true)
			if err == nil {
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

// TransactionReaderRefuses reports text content ReadInTransaction refuses but
// ReadUnshared may read or ignore. It takes no lock, allocates no text or tree,
// and stops at the reader's depth bound. The caller excludes document writes.
func TransactionReaderRefuses(element *crdt.YXmlElement) bool {
	refused := false
	var fragment func(*crdt.YXmlFragment, int)
	fragment = func(frag *crdt.YXmlFragment, depth int) {
		frag.EachChild(func(_ int, child crdt.XMLNode) bool {
			switch c := child.(type) {
			case *crdt.YXmlElement:
				if treeDepthError(depth+1) == nil {
					fragment(&c.YXmlFragment, depth+1)
				}
			case *crdt.YXmlText:
				c.EachContentKind(func(kind crdt.ContentKind, _ reflect.Kind) bool {
					refused = kind != crdt.ContentKindString && kind != crdt.ContentKindFormat
					return !refused
				})
			}
			return !refused
		})
	}
	fragment(&element.YXmlFragment, 1)
	return refused
}

// TransactionReaderError returns the strict transaction reader's first content
// refusal in element order, without decoding or retaining the text. It takes no
// lock; the caller excludes document writes. A block with invalid marks or
// attributes must still be read before using this content-only refusal.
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
			default:
				err = fmt.Errorf("%w: unexpected yjs child %T", ErrSchema, child)
			}
			return err == nil
		})
		return err
	}
	return visit(&element.YXmlFragment, 2)
}
