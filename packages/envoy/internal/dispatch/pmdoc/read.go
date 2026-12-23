package pmdoc

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/reearth/ygo/crdt"
)

// Read converts the live Yjs tree the browser editor writes into a Node tree. The tree is the
// caller's own: it shares no map or slice with the document it was read from (ownedValue).
func Read(frag *crdt.YXmlFragment) (*Node, error) {
	return readDocument(frag, readLiveText, true)
}

// ReadForRendering is Read without ownedValue's copy: for a caller that renders the tree and
// discards it before releasing whatever lock makes the document's values safe to read, so
// nothing retains the tree afterward to alias a later reader or a write that lands once the lock
// is released.
func ReadForRendering(frag *crdt.YXmlFragment) (*Node, error) {
	return readDocument(frag, readLiveText, false)
}

// ReadBlockForRendering is ReadForRendering for one block at the document's top level, the
// element e of the document's fragment: the node ReadForRendering reads it as, without
// ownedValue's copy. It does not validate the block (Layout.Splice does, as Render would).
func ReadBlockForRendering(e *crdt.YXmlElement) (*Node, error) {
	if e == nil {
		return nil, fmt.Errorf("%w: ReadBlockForRendering wants an element, got nil", ErrSchema)
	}
	return readElement(e, readLiveText, 1, false)
}

// ReadBlockForRenderingInView is ReadBlockForRendering of element read through view, a view of the
// document held under its lock (crdt.ApplyView: Doc.View, an apply check or a commit note), where
// ReadBlockForRendering's ToDelta would take that lock again: it reads each text through the
// view's delta (viewTextReader), and the rest of the walk takes no lock, as ReadInView's does. It
// takes no document lock and makes no copy of the document's values, so the caller renders the
// block and drops it before the view returns. It does not validate the block (Layout.Splice does).
func ReadBlockForRenderingInView(view *crdt.ApplyView, element *crdt.YXmlElement) (*Node, error) {
	if element == nil {
		return nil, fmt.Errorf("%w: ReadBlockForRenderingInView wants an element, got nil", ErrSchema)
	}
	return readElement(element, viewTextReader(view), 1, false)
}

// ReadInView is ReadForRendering of frag as a remote apply has left it, read through view, the
// apply's own view of the document (crdt.ApplyView), for the document's apply check
// (crdt.WithApplyCheck), which runs under the document's write lock: ReadForRendering reads each
// text through ygo's ToDelta, which takes that lock and so deadlocks there. view.TextDelta answers
// what ToDelta answers and takes no lock, and the rest of the walk - an element's children, its
// name and its attribute values - takes none either. Like ReadForRendering it makes no copy of
// the document's values, so the caller renders the tree and drops it before the check returns.
func ReadInView(view *crdt.ApplyView, frag *crdt.YXmlFragment) (*Node, error) {
	return readDocument(frag, viewTextReader(view), false)
}

// ReadOwnedInView reads frag through view without validating the tree. Its values
// are owned, so the caller can validate it with ValidateReadDocument after the view
// returns, without holding the document's lock.
func ReadOwnedInView(view *crdt.ApplyView, frag *crdt.YXmlFragment) (*Node, error) {
	return readDocumentTree(frag, viewTextReader(view), true)
}

func viewTextReader(view *crdt.ApplyView) textReader {
	return func(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
		return textNodesOfDelta(view.TextDelta(&text.YText), copyAttrs)
	}
}

// ReadUnshared is Read for a document no other goroutine reads or writes for the whole of the
// call - its caller either holds the only reference to the document or holds the lock every
// reader and writer of it takes. The tree is the caller's own, as Read's is (ownedValue). It
// reads each text by walking its items directly (readUnsharedText) rather than through ygo's
// ToDelta, which takes the document's read lock and builds a delta the walk would only turn into
// nodes, and it returns the tree validated once, with the Validate and so the errors Read gives,
// so its holder never validates it again.
func ReadUnshared(frag *crdt.YXmlFragment) (ValidDocument, error) {
	return readValidatedDocument(frag, readUnsharedText, true)
}

// ReadInTransaction reads a live tree while the caller's Yjs transaction holds
// the document mutex. It uses the same lock-free text-delta walk as Update.
func ReadInTransaction(txn *crdt.Transaction, frag *crdt.YXmlFragment) (*Node, error) {
	if txn == nil {
		return nil, fmt.Errorf("%w: ReadInTransaction requires transaction", ErrSchema)
	}
	return readDocument(frag, readTextInTransaction, true)
}

type textReader func(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error)

func readLiveText(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
	return textNodesOfDelta(text.ToDelta(), copyAttrs)
}

func readTextInTransaction(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
	delta, err := yTextDeltaInTransaction(text)
	if err != nil {
		return nil, err
	}
	return textNodesOfDelta(delta, copyAttrs)
}

func readDocument(frag *crdt.YXmlFragment, readText textReader, copyAttrs bool) (*Node, error) {
	doc, err := readValidatedDocument(frag, readText, copyAttrs)
	return doc.Node(), err
}

func readValidatedDocument(frag *crdt.YXmlFragment, readText textReader, copyAttrs bool) (ValidDocument, error) {
	doc, err := readDocumentTree(frag, readText, copyAttrs)
	if err != nil {
		return ValidDocument{}, err
	}
	return ValidateReadDocument(doc)
}

func readDocumentTree(frag *crdt.YXmlFragment, readText textReader, copyAttrs bool) (*Node, error) {
	children, err := readChildren(frag, readText, 1, copyAttrs)
	if err != nil {
		return nil, err
	}
	return &Node{Type: "doc", Children: children}, nil
}

// ValidateReadDocument validates a fragment's tree, such as one from ReadOwnedInView.
// It reports unknown elements alongside schema errors, as Read does.
func ValidateReadDocument(doc *Node) (ValidDocument, error) {
	if doc == nil || doc.Type != "doc" {
		return ValidDocument{}, wantsDocument("ValidateReadDocument")
	}
	if err := doc.Validate(); err != nil {
		return ValidDocument{}, unknownBeside(doc, err)
	}
	return ValidDocument{doc: doc}, nil
}

func readChildren(frag *crdt.YXmlFragment, readText textReader, depth int, copyAttrs bool) ([]*Node, error) {
	var out []*Node
	for _, child := range frag.Children() {
		switch c := child.(type) {
		case *crdt.YXmlElement:
			n, err := readElement(c, readText, depth, copyAttrs)
			if err != nil {
				return nil, err
			}
			out = append(out, n)
		case *crdt.YXmlText:
			nodes, err := readText(c, copyAttrs)
			if err != nil {
				return nil, err
			}
			out = append(out, nodes...)
		default:
			return nil, fmt.Errorf("%w: unexpected yjs child %T", ErrSchema, child)
		}
	}
	return out, nil
}

func readElement(e *crdt.YXmlElement, readText textReader, depth int, copyAttrs bool) (*Node, error) {
	if err := treeDepthError(depth); err != nil {
		return nil, err
	}
	n := &Node{Type: e.NodeName, Attrs: decodeNodeAttrs(e.NodeName, e.GetAttributeValues(), true, copyAttrs)}
	if typ, typed := typedBlock(e.NodeName); typed {
		n.Attrs.Block = withWrittenDefaults(typ, n.Attrs.Block)
	}
	children, err := readChildren(&e.YXmlFragment, readText, depth+1, copyAttrs)
	if err != nil {
		return nil, err
	}
	n.Children = children
	return n, nil
}

func textNodesOfDelta(delta []crdt.Delta, copyAttrs bool) ([]*Node, error) {
	var out []*Node
	for _, d := range delta {
		if d.Op != crdt.DeltaOpInsert {
			return nil, fmt.Errorf("%w: unexpected yjs text delta operation %d", ErrSchema, d.Op)
		}
		n, err := deltaTextNode(d.Insert, d.Attributes, copyAttrs)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func deltaTextNode(insert any, attributes crdt.Attributes, copyAttrs bool) (*Node, error) {
	s, ok := insert.(string)
	if !ok {
		return nil, fmt.Errorf("%w: unsupported yjs text embed %T", ErrSchema, insert)
	}
	n := &Node{Type: "text", Text: s}
	for name, raw := range attributes {
		typ := yattrToMarkName(name)
		attrs, err := attrsFromY(typ, raw, copyAttrs)
		if err != nil {
			return nil, fmt.Errorf("%w: mark %q attributes: %v", ErrSchema, name, err)
		}
		n.Marks = append(n.Marks, Mark{Type: typ, Attrs: attrs})
	}
	sortMarks(n.Marks)
	return n, nil
}

func readUnsharedText(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
	var out []*Node
	current := make(crdt.Attributes)
	var run strings.Builder
	var runAttrs crdt.Attributes
	attrsDirty := false

	flush := func() error {
		if run.Len() == 0 {
			return nil
		}
		n, err := deltaTextNode(run.String(), runAttrs, copyAttrs)
		if err != nil {
			return err
		}
		out = append(out, n)
		run.Reset()
		runAttrs = nil
		return nil
	}

	for item := yTextStart(text); item != nil; item = item.Right {
		if item.Deleted {
			continue
		}
		switch content := item.Content.(type) {
		case *crdt.ContentString:
			switch {
			case run.Len() == 0:
				runAttrs = cloneYAttributes(current)
			case attrsDirty && !sameYTextRunAttrs(runAttrs, current):
				if err := flush(); err != nil {
					return nil, err
				}
				runAttrs = cloneYAttributes(current)
			}
			attrsDirty = false
			run.WriteString(content.Str)
		case *crdt.ContentEmbed:
			if err := flush(); err != nil {
				return nil, err
			}
			n, err := deltaTextNode(content.Val, current, copyAttrs)
			if err != nil {
				return nil, err
			}
			out = append(out, n)
		case *crdt.ContentFormat:
			if content.Val == nil {
				delete(current, content.Key)
			} else {
				current[content.Key] = content.Val
			}
			attrsDirty = true
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

func sameYTextRunAttrs(a, b crdt.Attributes) bool {
	return maps.EqualFunc(a, b, reflect.DeepEqual)
}

func attrsFromY(typ string, raw any, own bool) (MarkAttrs, error) {
	attrs, ok := rawMarkAttrs(raw)
	if !ok {
		return MarkAttrs{}, fmt.Errorf("want object, got %T", raw)
	}
	return decodeMarkAttrs(typ, attrs, own), nil
}

func rawMarkAttrs(raw any) (map[string]any, bool) {
	switch attrs := raw.(type) {
	case nil:
		return nil, true
	case map[string]any:
		return attrs, true
	case crdt.Attributes:
		return attrs, true
	default:
		return nil, false
	}
}

func ownedValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		owned := make(map[string]any, len(value))
		for name, item := range value {
			owned[name] = ownedValue(item)
		}
		return owned
	case crdt.Attributes:
		owned := make(crdt.Attributes, len(value))
		for name, item := range value {
			owned[name] = ownedValue(item)
		}
		return owned
	case []any:
		owned := make([]any, len(value))
		for index, item := range value {
			owned[index] = ownedValue(item)
		}
		return owned
	case []byte:
		return slices.Clone(value)
	case []string:
		return slices.Clone(value)
	default:
		return value
	}
}
