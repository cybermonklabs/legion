package pmdoc

import "fmt"

type ValidDocument struct {
	doc     *Node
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
	if err := validateNode(out, 0); err != nil {
		return err
	}
	return refuseUncreatable(out.Children, func() *Node { return doc })
}
