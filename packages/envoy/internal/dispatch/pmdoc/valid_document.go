package pmdoc

import "fmt"

type ValidDocument struct {
	doc *Node
	// layout supplies the staged elements of unread top-level stand-ins for transforms over a
	// sparse document (Layout.ValidateSparseDocument). Whole-tree validation leaves it nil.
	layout *Layout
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
