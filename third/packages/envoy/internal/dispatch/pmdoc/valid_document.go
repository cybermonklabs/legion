package pmdoc

import "fmt"

type ValidDocument struct {
	doc     *Node
	layout  *Layout
	inexact *inexactNodes
}

func ValidateDocument(doc *Node, operation string) (ValidDocument, error) {
	if doc == nil || doc.Type != "doc" {
		return ValidDocument{}, wantsDocument(operation)
	}
	if err := doc.Validate(); err != nil {
		return ValidDocument{}, err
	}
	return ValidDocument{doc: doc}, nil
}

func wantsDocument(operation string) error {
	return fmt.Errorf("%w: %s wants a document", ErrSchema, operation)
}

func (d ValidDocument) Node() *Node {
	return d.doc
}

func (d ValidDocument) validateTransformed(out, doc *Node) error {
	if d.layout != nil && d.layout.Schema() != ServedSchema() {
		return ErrSchemaMoved
	}
	if err := validateNodeWithLayout(out, 0, d.layout); err != nil {
		return err
	}
	err := refuseUncreatableIn(out.Children, func() *Node { return doc }, true, d.layout)
	if d.layout != nil && d.layout.Schema() != ServedSchema() {
		return ErrSchemaMoved
	}
	return err
}
