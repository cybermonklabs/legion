package pmdoc

import "github.com/reearth/ygo/crdt"

type editedElements struct {
	held    map[*crdt.YXmlFragment][]crdt.XMLNode
	created map[*crdt.YXmlElement]bool
	changed map[crdt.SharedType]bool
}

func (e *editedElements) hold(frag *crdt.YXmlFragment, children []crdt.XMLNode) {
	if e == nil {
		return
	}
	if e.held == nil {
		e.held = make(map[*crdt.YXmlFragment][]crdt.XMLNode)
	}
	e.held[frag] = children
}

func (e *editedElements) create(element *crdt.YXmlElement) {
	if e == nil {
		return
	}
	if e.created == nil {
		e.created = make(map[*crdt.YXmlElement]bool)
	}
	e.created[element] = true
}

func (e *editedElements) read(txn *crdt.Transaction, frag *crdt.YXmlFragment, before ValidDocument) ValidDocument {
	schema := servedManifest()
	if before.inexact == nil || before.schema != schema {
		return ValidDocument{}
	}
	e.changed = make(map[crdt.SharedType]bool)
	for _, changed := range txn.ChangedTypes() {
		for at := changed; at != nil && !e.changed[at]; at = at.Parent() {
			e.changed[at] = true
		}
	}
	reader := unsharedReader(before.inexact.nodes)
	reader.edited = e
	doc, err := reader.document(frag, before.doc)
	if err == nil {
		err = validateBesideChildren(doc, 0)
	}
	if err != nil || servedManifest() != schema {
		return ValidDocument{}
	}
	return ValidDocument{doc: doc, schema: schema, inexact: reader.inexact}
}

type elementPairs struct {
	held    []crdt.XMLNode
	nodes   []*Node
	created map[*crdt.YXmlElement]bool
}

func (e *editedElements) pairs(frag *crdt.YXmlFragment, now []crdt.XMLNode, was *Node) elementPairs {
	if e == nil || was == nil {
		return elementPairs{}
	}
	held, visited := e.held[frag]
	if !visited {
		held = now
	}
	return elementPairs{held: held, nodes: was.Children, created: e.created}
}

func (p *elementPairs) nodeOf(element *crdt.YXmlElement) *Node {
	if p.created[element] {
		return nil
	}
	for len(p.held) > 0 {
		held, ok := p.held[0].(*crdt.YXmlElement)
		p.held = p.held[1:]
		if !ok || held.NodeName == "text" {
			continue
		}
		for len(p.nodes) > 0 && p.nodes[0].Type == "text" {
			p.nodes = p.nodes[1:]
		}
		if len(p.nodes) == 0 {
			return nil
		}
		node := p.nodes[0]
		p.nodes = p.nodes[1:]
		if held == element && node.Type == element.NodeName {
			return node
		}
	}
	return nil
}
