package pmdoc

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/reearth/ygo/crdt"
)

func Read(frag *crdt.YXmlFragment) (*Node, error) {
	return readDocument(frag, readLiveText, true)
}

func ReadForRendering(frag *crdt.YXmlFragment) (*Node, error) {
	return readDocument(frag, readLiveText, false)
}

func ReadBlockForRenderingInView(view *crdt.ApplyView, element *crdt.YXmlElement) (*Node, error) {
	if element == nil {
		return nil, fmt.Errorf("%w: ReadBlockForRenderingInView wants an element, got nil", ErrSchema)
	}
	return readElement(element, viewTextReader(view), 1, false, &inexactNodes{})
}

func ReadInView(view *crdt.ApplyView, frag *crdt.YXmlFragment) (*Node, error) {
	return readDocument(frag, viewTextReader(view), false)
}

func ReadOwnedInView(view *crdt.ApplyView, frag *crdt.YXmlFragment) (*Node, error) {
	return readDocumentTree(frag, viewTextReader(view), true, &inexactNodes{})
}

func viewTextReader(view *crdt.ApplyView) textReader {
	return func(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
		return textNodesOfDelta(view.TextDelta(&text.YText), copyAttrs)
	}
}

type inexactNodes struct {
	// unshared is set where nobody else writes the fragment during the read. Only then are its nodes
	// compared with their elements: a text's length is read without the document's lock.
	unshared bool

	found int
	nodes map[*Node]bool
}

func ReadUnshared(frag *crdt.YXmlFragment) (ValidDocument, error) {
	inexact := &inexactNodes{unshared: true}
	readText := func(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
		return readUnsharedText(text, copyAttrs, inexact)
	}
	valid, err := readValidatedDocument(frag, readText, true, inexact)
	if err != nil {
		return ValidDocument{}, err
	}
	valid.inexact = inexact
	return valid, nil
}

// ReadUnsharedAfter reads frag as ReadUnshared does, and takes from before, the read of an earlier
// state of frag, each top-level block for which kept answers its node there. It reads frag whole where
// before was read under another schema, or where a child of frag is no element.
func ReadUnsharedAfter(before ValidDocument, frag *crdt.YXmlFragment, kept func(block *crdt.YXmlElement) *Node) (ValidDocument, error) {
	if before.inexact == nil || before.schema != active.Load() {
		return ReadUnshared(frag)
	}
	inexact := &inexactNodes{unshared: true, nodes: maps.Clone(before.inexact.nodes)}
	readText := func(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
		return readUnsharedText(text, copyAttrs, inexact)
	}
	tree := &Node{Type: "doc", Children: make([]*Node, 0, len(before.doc.Children))}
	for _, child := range frag.Children() {
		block, element := child.(*crdt.YXmlElement)
		if !element {
			return ReadUnshared(frag)
		}
		node := kept(block)
		if node == nil {
			var err error
			if node, err = readElement(block, readText, 1, true, inexact); err != nil {
				return ValidDocument{}, err
			}
		}
		tree.Children = append(tree.Children, node)
	}
	if err := before.validateChanged(tree); err != nil {
		return ValidDocument{}, unknownBeside(tree, err)
	}
	return ValidDocument{doc: tree, schema: before.schema, inexact: inexact}, nil
}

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
	doc, err := readValidatedDocument(frag, readText, copyAttrs, &inexactNodes{})
	return doc.Node(), err
}

func readValidatedDocument(frag *crdt.YXmlFragment, readText textReader, copyAttrs bool, inexact *inexactNodes) (ValidDocument, error) {
	doc, err := readDocumentTree(frag, readText, copyAttrs, inexact)
	if err != nil {
		return ValidDocument{}, err
	}
	return ValidateReadDocument(doc)
}

func readDocumentTree(frag *crdt.YXmlFragment, readText textReader, copyAttrs bool, inexact *inexactNodes) (*Node, error) {
	children, err := readChildren(frag, readText, 1, copyAttrs, inexact)
	if err != nil {
		return nil, err
	}
	return &Node{Type: "doc", Children: children}, nil
}

func ValidateReadDocument(doc *Node) (ValidDocument, error) {
	if doc == nil || doc.Type != "doc" {
		return ValidDocument{}, wantsDocument("ValidateReadDocument")
	}
	schema := active.Load()
	if err := doc.Validate(); err != nil {
		return ValidDocument{}, unknownBeside(doc, err)
	}
	return ValidDocument{doc: doc, schema: schema}, nil
}

func readChildren(frag *crdt.YXmlFragment, readText textReader, depth int, copyAttrs bool, inexact *inexactNodes) ([]*Node, error) {
	var out []*Node
	for _, child := range frag.Children() {
		switch c := child.(type) {
		case *crdt.YXmlElement:
			n, err := readElement(c, readText, depth, copyAttrs, inexact)
			if err != nil {
				return nil, err
			}
			if n.Type == "text" {
				inexact.found++
			}
			out = append(out, n)
		case *crdt.YXmlText:
			nodes, err := readText(c, copyAttrs)
			if err != nil {
				return nil, err
			}
			if inexact.unshared && !isEmptyText(c) && (len(nodes) == 0 || len(out) > 0 && out[len(out)-1].Type == "text") {
				inexact.found++
			}
			out = append(out, nodes...)
		default:
			return nil, fmt.Errorf("%w: unexpected yjs child %T", ErrSchema, child)
		}
	}
	return out, nil
}

func readElement(e *crdt.YXmlElement, readText textReader, depth int, copyAttrs bool, inexact *inexactNodes) (*Node, error) {
	if err := treeDepthError(depth); err != nil {
		return nil, err
	}
	n := &Node{Type: e.NodeName, Attrs: decodeNodeAttrs(e.NodeName, e.GetAttributeValues(), true, copyAttrs)}
	foundBefore := inexact.found
	served := active.Load()
	if typ, typed := served.types[e.NodeName]; typed {
		n.Attrs.Block = served.withWrittenDefaults(typ, n.Attrs.Block)
		if inexact.unshared && !equalYElementAttrs(e.GetAttributeValues(), n) {
			inexact.found++
		}
	}
	children, err := readChildren(&e.YXmlFragment, readText, depth+1, copyAttrs, inexact)
	if err != nil {
		return nil, faultOfBlock(n, err)
	}
	n.Children = children
	if inexact.found > foundBefore {
		if inexact.nodes == nil {
			inexact.nodes = make(map[*Node]bool)
		}
		inexact.nodes[n] = true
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

func readUnsharedText(text *crdt.YXmlText, copyAttrs bool, inexact *inexactNodes) ([]*Node, error) {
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
			inexact.found++
		case *crdt.ContentFormat:
			if content.Val == nil {
				delete(current, content.Key)
			} else {
				current[content.Key] = content.Val
			}
			attrsDirty = true
		default:
			inexact.found++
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
