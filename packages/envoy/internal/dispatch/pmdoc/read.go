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
	return (&treeReader{text: viewTextReader(view), inexact: &inexactNodes{}}).element(element, nil, 1)
}

func ReadBlockInTransaction(txn *crdt.Transaction, element *crdt.YXmlElement) (*Node, error) {
	if txn == nil || element == nil {
		return nil, fmt.Errorf("%w: ReadBlockInTransaction requires a transaction and an element", ErrSchema)
	}
	return (&treeReader{text: readTextInTransaction, inexact: &inexactNodes{}}).element(element, nil, 1)
}

func ReadInView(view *crdt.ApplyView, frag *crdt.YXmlFragment) (*Node, error) {
	return readDocument(frag, viewTextReader(view), false)
}

func ReadOwnedInView(view *crdt.ApplyView, frag *crdt.YXmlFragment) (*Node, error) {
	return (&treeReader{text: viewTextReader(view), own: true, inexact: &inexactNodes{}}).document(frag, nil)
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
	reader := unsharedReader(nil)
	valid, err := reader.validDocument(frag)
	if err != nil {
		return ValidDocument{}, err
	}
	valid.inexact = reader.inexact
	return valid, nil
}

// ReadUnsharedAfter reads frag as ReadUnshared does, and takes from before, the read of an earlier
// state of frag, each top-level block for which kept answers its node there. It reads frag whole where
// before was read under another schema, or where a child of frag is no element.
func ReadUnsharedAfter(before ValidDocument, frag *crdt.YXmlFragment, kept func(block *crdt.YXmlElement) *Node) (ValidDocument, error) {
	if before.inexact == nil || before.schema != active.Load() {
		return ReadUnshared(frag)
	}
	reader := unsharedReader(before.inexact.nodes)
	tree := &Node{Type: "doc", Children: make([]*Node, 0, len(before.doc.Children))}
	for _, child := range frag.Children() {
		block, element := child.(*crdt.YXmlElement)
		if !element {
			return ReadUnshared(frag)
		}
		node := kept(block)
		if node == nil {
			var err error
			if node, err = reader.element(block, nil, 1); err != nil {
				return ValidDocument{}, err
			}
		}
		tree.Children = append(tree.Children, node)
	}
	if err := before.validateChanged(tree); err != nil {
		return ValidDocument{}, unknownBeside(tree, err)
	}
	return ValidDocument{doc: tree, schema: before.schema, inexact: reader.inexact, ids: before.HeldBlockIDs().movedTo(tree)}, nil
}

func unsharedReader(inexact map[*Node]bool) *treeReader {
	reader := &treeReader{own: true, inexact: &inexactNodes{unshared: true, nodes: maps.Clone(inexact)}}
	reader.text = func(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
		return readUnsharedText(text, copyAttrs, reader.inexact, reader.sharesWords)
	}
	return reader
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

type treeReader struct {
	text        textReader
	own         bool
	inexact     *inexactNodes
	edited      *editedElements
	sharesWords bool
}

func readDocument(frag *crdt.YXmlFragment, readText textReader, copyAttrs bool) (*Node, error) {
	doc, err := (&treeReader{text: readText, own: copyAttrs, inexact: &inexactNodes{}}).validDocument(frag)
	return doc.Node(), err
}

func (r *treeReader) validDocument(frag *crdt.YXmlFragment) (ValidDocument, error) {
	doc, err := r.document(frag, nil)
	if err != nil {
		return ValidDocument{}, err
	}
	return ValidateReadDocument(doc)
}

func (r *treeReader) document(frag *crdt.YXmlFragment, was *Node) (*Node, error) {
	children, err := r.children(frag, was, 1)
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

func (r *treeReader) children(frag *crdt.YXmlFragment, was *Node, depth int) ([]*Node, error) {
	held := frag.Children()
	pairs := r.edited.pairs(frag, held, was)
	var out []*Node
	for _, child := range held {
		switch c := child.(type) {
		case *crdt.YXmlElement:
			n, err := r.element(c, pairs.nodeOf(c), depth)
			if err != nil {
				return nil, err
			}
			if n.Type == "text" {
				r.inexact.found++
			}
			out = append(out, n)
		case *crdt.YXmlText:
			nodes, err := r.text(c, r.own)
			if err != nil {
				return nil, err
			}
			if r.inexact.unshared && !isEmptyText(c) && (len(nodes) == 0 || len(out) > 0 && out[len(out)-1].Type == "text") {
				r.inexact.found++
			}
			out = append(out, nodes...)
		default:
			return nil, fmt.Errorf("%w: unexpected yjs child %T", ErrSchema, child)
		}
	}
	return out, nil
}

func (r *treeReader) element(e *crdt.YXmlElement, was *Node, depth int) (*Node, error) {
	if was != nil && !r.edited.changed[e] {
		if r.inexact.nodes[was] {
			r.inexact.found++
		}
		return was, nil
	}
	if err := treeDepthError(depth); err != nil {
		return nil, err
	}
	n := &Node{Type: e.NodeName, Attrs: decodeNodeAttrs(e.NodeName, e.GetAttributeValues(), true, r.own)}
	foundBefore := r.inexact.found
	served := active.Load()
	if typ, typed := served.types[e.NodeName]; typed {
		n.Attrs.Block = served.withWrittenDefaults(typ, n.Attrs.Block)
		if r.inexact.unshared && !equalYElementAttrs(e.GetAttributeValues(), n) {
			r.inexact.found++
		}
	}
	children, err := r.children(&e.YXmlFragment, was, depth+1)
	if err != nil {
		return nil, err
	}
	n.Children = children
	if r.edited != nil {
		if err := validateBesideChildren(n, depth); err != nil {
			return nil, err
		}
	}
	if r.inexact.found > foundBefore {
		if r.inexact.nodes == nil {
			r.inexact.nodes = make(map[*Node]bool)
		}
		r.inexact.nodes[n] = true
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

func readUnsharedText(text *crdt.YXmlText, copyAttrs bool, inexact *inexactNodes, sharesWords bool) ([]*Node, error) {
	var out []*Node
	current := make(crdt.Attributes)
	run := textPieces{shared: sharesWords}
	var runAttrs crdt.Attributes
	attrsDirty := false

	flush := func() error {
		if run.empty() {
			return nil
		}
		n, err := deltaTextNode(run.take(), runAttrs, copyAttrs)
		if err != nil {
			return err
		}
		out = append(out, n)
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
			case run.empty():
				runAttrs = cloneYAttributes(current)
			case attrsDirty && !sameYTextRunAttrs(runAttrs, current):
				if err := flush(); err != nil {
					return nil, err
				}
				runAttrs = cloneYAttributes(current)
			}
			attrsDirty = false
			run.add(content.Str)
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

type textPieces struct {
	shared bool
	first  string
	all    strings.Builder
}

func (p *textPieces) empty() bool { return p.first == "" }

func (p *textPieces) add(piece string) {
	switch {
	case piece == "":
	case p.first == "":
		p.first = piece
	default:
		if p.all.Len() == 0 {
			p.all.WriteString(p.first)
		}
		p.all.WriteString(piece)
	}
}

func (p *textPieces) take() string {
	text := p.first
	switch {
	case p.all.Len() > 0:
		text = p.all.String()
	case !p.shared:
		text = strings.Clone(text)
	}
	p.first = ""
	p.all.Reset()
	return text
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
