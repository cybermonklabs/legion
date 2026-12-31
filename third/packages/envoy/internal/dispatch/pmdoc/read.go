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

func ReadBlockForRendering(e *crdt.YXmlElement) (*Node, error) {
	if e == nil {
		return nil, fmt.Errorf("%w: ReadBlockForRendering wants an element, got nil", ErrSchema)
	}
	return readElement(e, readLiveText, 1, false, nil)
}

func ReadBlockForRenderingInView(view *crdt.ApplyView, element *crdt.YXmlElement) (*Node, error) {
	if element == nil {
		return nil, fmt.Errorf("%w: ReadBlockForRenderingInView wants an element, got nil", ErrSchema)
	}
	return readElement(element, viewTextReader(view), 1, false, nil)
}

func ReadInView(view *crdt.ApplyView, frag *crdt.YXmlFragment) (*Node, error) {
	return readDocument(frag, viewTextReader(view), false)
}

func ReadOwnedInView(view *crdt.ApplyView, frag *crdt.YXmlFragment) (*Node, error) {
	return readDocumentTree(frag, viewTextReader(view), true, nil)
}

func viewTextReader(view *crdt.ApplyView) textReader {
	return func(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
		return textNodesOfDelta(view.TextDelta(&text.YText), copyAttrs)
	}
}

type inexactNodes struct {
	found int
	nodes map[*Node]bool
}

func (i *inexactNodes) count() int {
	if i == nil {
		return 0
	}
	return i.found
}

func (i *inexactNodes) note(inexact bool) {
	if i != nil && inexact {
		i.found++
	}
}

func (i *inexactNodes) nameSince(before int, node *Node) {
	if i.count() == before {
		return
	}
	if i.nodes == nil {
		i.nodes = make(map[*Node]bool)
	}
	i.nodes[node] = true
}

func (i *inexactNodes) noteText(before, nodes []*Node) {
	i.note(len(nodes) == 0 || len(before) > 0 && before[len(before)-1].Type == "text")
}

func ReadUnshared(frag *crdt.YXmlFragment) (ValidDocument, error) {
	texts := newUnsharedTexts()
	texts.inexact = &inexactNodes{}
	valid, err := readValidatedDocument(frag, texts.read, true, texts.inexact)
	if err != nil {
		return ValidDocument{}, err
	}
	valid.inexact = texts.inexact
	return valid, nil
}

func ReadInTransaction(txn *crdt.Transaction, frag *crdt.YXmlFragment) (*Node, error) {
	if txn == nil {
		return nil, fmt.Errorf("%w: ReadInTransaction requires transaction", ErrSchema)
	}
	return readDocument(frag, newStrictTexts().read, true)
}

type textReader func(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error)

func readLiveText(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
	return textNodesOfDelta(text.ToDelta(), copyAttrs)
}

func readDocument(frag *crdt.YXmlFragment, readText textReader, copyAttrs bool) (*Node, error) {
	doc, err := readValidatedDocument(frag, readText, copyAttrs, nil)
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
	if err := doc.Validate(); err != nil {
		return ValidDocument{}, unknownBeside(doc, err)
	}
	return ValidDocument{doc: doc}, nil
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
			inexact.note(n.Type == "text")
			out = append(out, n)
		case *crdt.YXmlText:
			nodes, err := readText(c, copyAttrs)
			if err != nil {
				return nil, err
			}
			inexact.noteText(out, nodes)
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
	before := inexact.count()
	n := readElementNode(e.NodeName, e.GetAttributeValues(), copyAttrs, inexact)
	children, err := readChildren(&e.YXmlFragment, readText, depth+1, copyAttrs, inexact)
	if err != nil {
		return nil, err
	}
	n.Children = children
	inexact.nameSince(before, n)
	return n, nil
}

func readElementNode(name string, raw map[string]any, copyAttrs bool, inexact *inexactNodes) *Node {
	served := active.Load()
	typ, typed := served.types[name]
	element := raw
	if typed && inexact != nil {
		element = maps.Clone(raw)
	}
	n := &Node{Type: name, Attrs: decodeNodeAttrs(name, raw, true, copyAttrs)}
	if typed {
		n.Attrs.Block = served.withWrittenDefaults(typ, n.Attrs.Block)
		if inexact != nil {
			inexact.note(!equalYElementAttrs(element, n))
		}
	}
	return n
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

type unsharedTexts struct {
	walk      liveWalk
	inexact   *inexactNodes
	out       []*Node
	node      *Node
	run       strings.Builder
	copyAttrs bool
}

func newUnsharedTexts() *unsharedTexts {
	r := &unsharedTexts{}
	r.walk.openTextNode = r.open
	r.walk.textChunk = r.chunk
	r.walk.closeTextNode = r.close
	return r
}

func (r *unsharedTexts) read(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
	r.out, r.copyAttrs = nil, copyAttrs
	r.run.Reset()
	if r.inexact != nil {
		r.walk.strictRefused = false
	}
	if err := r.walk.text(text); err != nil {
		return nil, err
	}
	r.inexact.note(r.walk.strictRefused)
	return r.out, nil
}

func (r *unsharedTexts) open(_ int, attrs crdt.Attributes) error {
	var err error
	r.node, err = deltaTextNode("", attrs, r.copyAttrs)
	return err
}

func (r *unsharedTexts) chunk(chunk string) error {
	r.run.WriteString(chunk)
	return nil
}

func (r *unsharedTexts) close(int, int) error {
	r.node.Text = r.run.String()
	r.run.Reset()
	r.out = append(r.out, r.node)
	return nil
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
