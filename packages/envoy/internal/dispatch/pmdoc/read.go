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
	return readElement(e, readLiveText, 1, false, false, nil)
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
	return readElement(element, viewTextReader(view), 1, false, false, nil)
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

// viewTextReader reads a text through view's delta of it (crdt.ApplyView.TextDelta), which is the
// delta readLiveText reads through ToDelta, taken without the document's lock.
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

// textReader expands one Y.XmlText into ProseMirror text nodes: one per run of identical marks,
// exactly as y-prosemirror's createTypeFromTextNodes stores them. copyAttrs copies each mark's
// attributes (ownedValue).
type textReader func(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error)

// readLiveText reads text through its delta outside any transaction, as Read and ReadForRendering
// walk it.
func readLiveText(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
	return textNodesOfDelta(text.ToDelta(), copyAttrs)
}

// readTextInTransaction reads text through the lock-free delta walk Update makes inside the
// transaction holding the document's lock.
func readTextInTransaction(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
	delta, err := yTextDeltaInTransaction(text)
	if err != nil {
		return nil, err
	}
	return textNodesOfDelta(delta, copyAttrs)
}

// readDocument reads and validates a whole fragment for Read, ReadForRendering,
// ReadInTransaction, ReadInView, and heldInFragment.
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
	children, err := readChildren(frag, readText, 1, copyAttrs, false, nil)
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

// readChildren reads frag's children; cell is whether they stand in a table cell, where an inline
// formula reads with a cell's canonical source (CanonicalInlineSource). Where formulas is not nil,
// readChildren appends to it the element of each inline formula among the children it reads, in
// their order.
func readChildren(frag *crdt.YXmlFragment, readText textReader, depth int, copyAttrs, cell bool, formulas *[]*crdt.YXmlElement) ([]*Node, error) {
	var out []*Node
	droppedMath := false
	for _, child := range frag.Children() {
		switch c := child.(type) {
		case *crdt.YXmlElement:
			n, err := readElement(c, readText, depth, copyAttrs, cell, nil)
			if err != nil {
				return nil, err
			}
			if n.Type == "math_inline" && active.Load().dropsFormula(MathSource(n)) {
				droppedMath = true
				continue
			}
			if formulas != nil && n.Type == "math_inline" {
				*formulas = append(*formulas, c)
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
	if droppedMath {
		out = joinTexts(out)
	}
	return out, nil
}

// readElement reads e; where formulas is not nil, it gets the element of each inline formula among
// the children e reads as, in their order (readChildren).
func readElement(e *crdt.YXmlElement, readText textReader, depth int, copyAttrs, cell bool, formulas *[]*crdt.YXmlElement) (*Node, error) {
	if err := treeDepthError(depth); err != nil {
		return nil, err
	}
	// GetAttributeValues owns its map; its values still belong to the document.
	attrs := e.GetAttributeValues()
	n := &Node{Type: e.NodeName}
	if n.Type == "math_inline" {
		// An inline formula's surrounding marks are its own marks, not an attribute it holds.
		var err error
		n.Marks, err = readMathMarks(attrs[mathMarksAttr], copyAttrs)
		if err != nil {
			return nil, err
		}
		delete(attrs, mathMarksAttr)
	}
	n.Attrs = decodeNodeAttrs(e.NodeName, attrs, true, copyAttrs)
	// A typed block an earlier build wrote may lack an attribute added since; it reads with the
	// attribute's default, as the browser editor reads it.
	if typ, typed := typedBlock(e.NodeName); typed {
		n.Attrs.Block = withWrittenDefaults(typ, n.Attrs.Block)
	}
	children, err := readChildren(&e.YXmlFragment, readText, depth+1, copyAttrs, cell || tableCellNode(e.NodeName), formulas)
	if err != nil {
		return nil, err
	}
	n.Children = children
	if n.Type == "math_inline" {
		// An inline formula reads with its canonical source, the one every writer writes, so a
		// source the editor holds as typed (`a `, `x\`) reads as the formula its rendering reads
		// back as; one whose canonical source is empty reads as no formula (readChildren).
		n.Children, _ = canonicalFormula(n, cell)
	} else if n.Type == "paragraph" || n.Type == "heading" {
		n.Children, _ = withFormulaBoundaries(n.Children, textblockBoundaries(n, n.Children, cell))
	}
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
	marks, err := readYMarks(attributes, copyAttrs)
	if err != nil {
		return nil, err
	}
	return &Node{Type: "text", Text: s, Marks: marks}, nil
}

func readYMarks(attributes map[string]any, copyAttrs bool) ([]Mark, error) {
	var marks []Mark
	for name, raw := range attributes {
		typ := yattrToMarkName(name)
		attrs, err := attrsFromY(typ, raw, copyAttrs)
		if err != nil {
			return nil, fmt.Errorf("%w: mark %q attributes: %v", ErrSchema, name, err)
		}
		marks = append(marks, Mark{Type: typ, Attrs: attrs})
	}
	sortMarks(marks)
	return marks, nil
}

// readUnsharedText is text's nodes as readLiveText reads them, without ygo's ToDelta: it is
// ToDelta's loop (crdt/ytext.go, YText.ToDelta, sjawhar/ygo v1.55.1-sami.2) with its state, the
// buffered run's text and attribute snapshot, attrsDirty and the live attribute set, emitting each
// delta ToDelta would emit as its node (deltaTextNode) instead, in the same order, so the first
// node refused is the one readLiveText refuses. It takes no lock, which is what ReadUnshared
// asks of its caller: no other goroutine reads or writes the document while the call runs. The
// rules it keeps from ToDelta:
//
//   - A deleted item is skipped. A format sets its key in the live set, and an untyped nil value
//     deletes the key (crdt's updateAttr); a typed nil sets it.
//
//   - A string starts a run when none is buffered, the run taking a snapshot of the live set (nil
//     when it is empty). It ends the run and starts another only when a format arrived since the
//     last string and the live set differs from the run's snapshot, comparing each value with
//     reflect.DeepEqual, so distinct mark objects holding NaN do not match. Every string, an
//     empty one too, clears that a format arrived. A run with no text makes no node, so an empty
//     string never makes one.
//
//   - An embed ends the run. A string embed is its own node, never joined to a neighbour, carrying
//     the live set rather than a run's snapshot, and an empty node when the string is empty; any
//     other embed is refused, as deltaTextNode refuses it.
//
//   - Any other content in a text (a type, Any, JSON, binary, deleted content) is ignored.
//
// A run's text is a string of its own, never a string item's Str, which can be a slice of a longer
// string an item split left behind.
func readUnsharedText(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
	var out []*Node
	current := make(crdt.Attributes)
	var run strings.Builder
	var runAttrs crdt.Attributes // the buffered run's attributes; nil when it is unformatted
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

// sameYTextRunAttrs matches ygo's ToDelta: format values keep their exact Go types here,
// unlike attributes compared for equality between trees. A nil snapshot equals an empty set.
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

// readMathMarks reads held, the value of an inline formula element's mathMarksAttr, as the
// formula's own marks: the one read of that attribute, which readElement and CheckAttribute make.
func readMathMarks(held any, copyAttrs bool) ([]Mark, error) {
	encoded, ok := rawMarkAttrs(held)
	if !ok {
		return nil, fmt.Errorf("%w: inline math marks: want object, got %T", ErrSchema, held)
	}
	return readYMarks(encoded, copyAttrs)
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

// ownedValue is value, an attribute value a Yjs document holds, with every map and slice in it
// copied. ygo hands a reader the document's own values - a mark's attribute map, an element's
// list - and a tree read from a document others read after it, such as a live room, would
// otherwise carry its holder's edits to them into every later read.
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
