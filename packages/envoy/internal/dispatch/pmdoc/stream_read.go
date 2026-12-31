package pmdoc

import (
	"fmt"
	"reflect"

	"github.com/reearth/ygo/crdt"
)

// ReadBlockInTransaction owns one element's tree, using ReadUnshared's rules
// inside the transaction holding its document. It does not validate the block.
// The flag identifies text content the stricter ReadInTransaction refuses, so
// callers can retain that reader's whole-document refusal behavior. A refused
// read still reports the flag for every text below the element.
func ReadBlockInTransaction(txn *crdt.Transaction, element *crdt.YXmlElement) (*Node, bool, error) {
	if txn == nil {
		return nil, false, fmt.Errorf("%w: ReadBlockInTransaction requires transaction", ErrSchema)
	}
	if element == nil {
		return nil, false, fmt.Errorf("%w: ReadBlockInTransaction requires an element", ErrSchema)
	}
	texts := newUnsharedTexts()
	block, err := readElementInTransaction(txn, texts, element, 1)
	if err != nil {
		return nil, TransactionReaderRefuses(element), err
	}
	return block, texts.walk.strictRefused, nil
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
// or depth refusal in element order, through the shared strict text walk,
// without building text. It takes no lock; the caller excludes document
// writes. A block with invalid marks or attributes must still be read before
// using this content-only refusal.
func TransactionReaderError(element *crdt.YXmlElement) error {
	walk := liveWalk{strict: true, intoLeaves: true, depth: 1}
	walk.prepare()
	walk.children(&element.YXmlFragment)
	return walk.err
}
