package pmdoc

import (
	"bytes"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
)

// AuthoredAttributes reads the attributes of a typed block as a Markdown text spells them, without the
// id, and gives them as TypedSource holds them. It refuses those that the schema does not take. In a
// text that somebody sends now, the rules for a new block apply. The document editor's code finds the
// block, and the rules for it stand here.
func AuthoredAttributes(blockType string, attributes map[string]string, sent bool) ([]blockwire.BlockAttributeValue, error) {
	directive := &typedDirective{Name: blockType, Attrs: make(BlockValues, len(attributes)), Closed: true, written: sent}
	for name, value := range attributes {
		directive.Attrs[name] = value
	}
	err := typedDirectiveRefusal(directive)
	return heldAttributes(directive, &Node{Attrs: directive.values}), err
}

// BrokenContentRefusal refuses a typed block whose content breaks the rule of its type, where a text
// with such a block is refused whole: always for a type that keeps the order of its content, and in a
// text that somebody sends now for a decision too. It is nil for every other type, whose block
// BrokenBlock names.
func BrokenContentRefusal(blockType string, sent bool) error {
	typ, typed := typedBlock(blockType)
	if !typed || TypeWaitsOnPerson(blockType) || admitsBlocksAfterContent(blockType) && !sent {
		return nil
	}
	return typedContentError(&Node{Type: blockType}, typ)
}

// WideRowRefusal refuses a table with a row of more cells than its heading. opening is how the row
// starts.
func WideRowRefusal(cells, width int, opening string) error {
	return fmt.Errorf("%w: %w", ErrSchema, wideRow{cells: cells, width: width, opening: opening})
}

// ValidateBlocks checks blocks that stand in a block of the type parent, or in the document where
// parent is empty.
func ValidateBlocks(blocks []*Node, parent string) error {
	return validateWithin(documentOf(blocks), parent)
}

// Unknown names the first element, mark or attribute in the block that this build does not know. It is
// empty where the build knows all of them.
func (n *Node) Unknown() string {
	schema, unknown := active.Load(), ""
	Walk(n, func(node *Node) bool {
		unknown = node.unknownIn(schema)
		return unknown == ""
	})
	return unknown
}

func (n *Node) unknownIn(schema *compiledManifest) string {
	if _, typed := schema.types[n.Type]; !typed && !schema.nodes[n.Type] {
		return fmt.Sprintf("the element %q", n.Type)
	}
	for name := range n.Attrs.carried {
		return fmt.Sprintf("the attribute %q of a %q", name, n.Type)
	}
	for _, mark := range n.Marks {
		if !schema.marks[mark.Type] {
			return fmt.Sprintf("the mark %q", mark.Type)
		}
		for name := range mark.Attrs.carried {
			return fmt.Sprintf("the attribute %q of a %q", name, mark.Type)
		}
	}
	return ""
}

// WrittenAttributes are the attributes that BlockOffset holds for a typed block.
func WrittenAttributes(block *Node) ([]blockwire.BlockAttributeValue, error) {
	typ, typed := typedBlock(block.Type)
	if !typed {
		return nil, nil
	}
	_, values, err := renderTypedAttributes(block, typ)
	return values, err
}

// JSON is the block schema as the store holds it, which the document editor's code takes.
func (s Schema) JSON() []byte {
	if s.manifest == nil {
		return nil
	}
	return bytes.Clone(s.manifest.json)
}
