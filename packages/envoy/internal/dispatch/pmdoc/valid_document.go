package pmdoc

import "fmt"

type ValidDocument struct {
	doc *Node
	// layout supplies the staged elements of unread top-level stand-ins for transforms over a
	// sparse document (Layout.ValidateSparseDocument). Whole-tree validation leaves it nil.
	layout *Layout
	schema SchemaContext
}

func ValidateDocument(doc *Node, operation string) (ValidDocument, error) {
	return CurrentSchemaContext().ValidateDocument(doc, operation)
}

func (c SchemaContext) ValidateDocument(doc *Node, operation string) (ValidDocument, error) {
	if c.manifest == nil {
		return ValidDocument{}, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	if doc == nil || doc.Type != "doc" {
		return ValidDocument{}, wantsDocument(operation)
	}
	if err := c.manifest.validateNode(doc, 0); err != nil {
		return ValidDocument{}, err
	}
	return ValidDocument{doc: doc, schema: c}, nil
}

func wantsDocument(operation string) error {
	return fmt.Errorf("%w: %s wants a document", ErrSchema, operation)
}

func (d ValidDocument) Node() *Node {
	return d.doc
}

// SchemaContext identifies the manifest that validated this document.
func (d ValidDocument) SchemaContext() SchemaContext {
	if d.schema.manifest != nil {
		return d.schema
	}
	return CurrentSchemaContext()
}
