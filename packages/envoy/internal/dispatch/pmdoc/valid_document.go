package pmdoc

import "fmt"

type ValidDocument struct {
	doc     *Node
	schema  *compiledManifest
	inexact *inexactNodes
	parts   *blockParts
	ids     *DistinctBlockIDs
}

func ValidateDocument(doc *Node, operation string) (ValidDocument, error) {
	if doc == nil || doc.Type != "doc" {
		return ValidDocument{}, wantsDocument(operation)
	}
	schema := active.Load()
	if err := doc.Validate(); err != nil {
		return ValidDocument{}, err
	}
	return ValidDocument{doc: doc, schema: schema}, nil
}

func wantsDocument(operation string) error {
	return fmt.Errorf("%w: %s wants a document", ErrSchema, operation)
}

func (d ValidDocument) Node() *Node {
	return d.doc
}
