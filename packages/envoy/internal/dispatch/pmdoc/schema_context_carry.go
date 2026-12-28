package pmdoc

import (
	"fmt"
)

// AdmitDeclared applies stored-version declaration precedence under this context.
func (c SchemaContext) AdmitDeclared(declared int) error {
	if c.manifest == nil {
		return fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	if reads := c.manifest.schema.Version; declared > reads {
		return fmt.Errorf("%w: %w: the version declares schema version %d, and this build reads schema version %d and below", ErrSchema, ErrUnknownElement, declared, reads)
	}
	return nil
}

// Render renders a document under this captured context.
func (c SchemaContext) Render(doc *Node) (string, error) {
	return c.RenderCounting(doc, nil)
}

// RenderCounting is Render telling count of the whole render it makes.
func (c SchemaContext) RenderCounting(doc *Node, count WholeRenderCount) (string, error) {
	r, err := c.manifest.renderDocumentCounting(count, doc, maxSpanCells, true, false)
	if err != nil {
		return "", err
	}
	return r.b.String(), nil
}

// TypeWaitsOnPerson reports this context's ask classification.
func (c SchemaContext) TypeWaitsOnPerson(name string) bool { return c.manifest.waitingTypes[name] }

// WaitingTypes returns the types that wait on a person under this context, in manifest order.
// Callers must not modify the returned slice.
func (c SchemaContext) WaitingTypes() []string { return c.manifest.waitingOrder }

// IsTypedBlock reports whether this context declares the block type.
func (c SchemaContext) IsTypedBlock(name string) bool {
	_, held := c.manifest.typedBlock(name)
	return held
}

// TypedContent splits trailing admitted children under this captured context.
func (c SchemaContext) TypedContent(node *Node) (content, admitted []*Node) {
	return c.manifest.splitAdmitted(node.Type, node.Children)
}

// ServerAttributesInMarkdown returns this context's server-owned Markdown attributes.
func (c SchemaContext) ServerAttributesInMarkdown(name string) []string {
	return c.manifest.markdownServerAttributes[name]
}

// WithoutCarryAskAttributes applies the established attribute transform under this context.
func (c SchemaContext) WithoutCarryAskAttributes(tree *Node) (*Node, bool) {
	return c.manifest.withoutCarryAskAttributes(tree)
}

// WithoutCarryReadings applies the established trailing-reading transform under this context.
func (c SchemaContext) WithoutCarryReadings(tree *Node, answered map[string]bool) (*Node, bool) {
	return c.manifest.withoutCarryReadings(tree, answered)
}

// CarryTypedIDs classifies retained offsets under this context without reading blocks.
func (c SchemaContext) CarryTypedIDs(offsets []BlockOffset) map[string]struct{} {
	ids := make(map[string]struct{})
	for _, offset := range offsets {
		if c.IsTypedBlock(offset.Type) {
			ids[offset.ID] = struct{}{}
		}
	}
	return ids
}

// CarryClosingAsks returns asks with trailing admitted children in these captured records.
func (l *Layout) CarryClosingAsks() map[string]bool {
	units, _ := l.carryUnits()
	var closing map[string]bool
	for _, block := range units {
		for _, node := range block.unit.nodes {
			if node.isAsk() && node.closesWithReadings {
				if closing == nil {
					closing = make(map[string]bool)
				}
				closing[node.id] = true
			}
		}
	}
	return closing
}

// ServerAttributes returns the captured type's server-owned attributes.
func (c SchemaContext) ServerAttributes(name string) []string {
	return c.manifest.serverAttributes[name]
}
