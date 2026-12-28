package pmdoc

import (
	"errors"
	"fmt"
)

func AdmitsChild(parent, child string) bool {
	return CurrentSchemaContext().AdmitsChild(parent, child)
}

// AdmitsChild reports whether parent may hold child under this context.
func (c SchemaContext) AdmitsChild(parent, child string) bool {
	return c.manifest.admitsChild(parent, child)
}

func (m *compiledManifest) admitsChild(parent, child string) bool {
	if _, typed := m.types[child]; !typed && !m.nodes[child] {
		return false
	}
	if parent == "" {
		parent = "doc"
	}
	typ, typed := m.types[parent]
	if !typed && !m.nodes[parent] {
		return false
	}
	switch parent {
	case "doc", "blockquote", "footnote_definition", "list_item":
		return m.isBlockNodeType(child)
	case "paragraph", "heading":
		return isInlineNodeType(child)
	case "bullet_list", "ordered_list":
		return child == "list_item"
	case "table":
		return child == "table_header_row" || child == "table_row"
	case "table_header_row":
		return child == "table_header"
	case "table_row":
		return child == "table_cell"
	case "table_header", "table_cell":
		return child == "paragraph"
	case "code_block", "frontmatter":
		return child == "text"
	case "text", "hr", "hardbreak", "image", "html", "footnote_reference":
		return false
	}
	if !typed {
		return false
	}
	if m.keepsAnyOrder(parent) {
		return m.isBlockNodeType(child) || m.admitted[parent][child]
	}
	switch typ.Content {
	case BlockContentParagraphs:
		return child == "paragraph"
	case BlockContentBlocks:
		return m.isBlockNodeType(child)
	case BlockContentParagraphsOptionalBulletList:
		return child == "paragraph" || child == "bullet_list"
	default:
		return false
	}
}

var ErrAttributeValue = errors.New("typed block attribute value outside Proof schema")

type attributeValueError struct {
	err error
}

func (e *attributeValueError) Error() string { return e.err.Error() }

func (e *attributeValueError) Is(target error) bool { return target == ErrAttributeValue }

func (e *attributeValueError) Unwrap() error { return e.err }

func CheckAttribute(node, key string, value any) error {
	return CurrentSchemaContext().CheckAttribute(node, key, value)
}

// CheckAttribute checks one attribute a browser update sets on node under this context.
func (c SchemaContext) CheckAttribute(node, key string, value any) error {
	if nestsPast(value, maxNodeAttrNesting) {
		return attrNestingError("node", node, maxNodeAttrNesting, BlockValues{key: value}, nil)
	}
	m := c.manifest
	typ, typed := m.typedBlock(node)
	if !typed {
		return nil
	}
	if key == BlockIDAttr {
		if _, ok := value.(string); !ok {
			return fmt.Errorf("%w: typed block %q attribute %q must be a string", ErrSchema, node, key)
		}
		return nil
	}
	definition, declared := typ.Attributes.Lookup(key)
	if !declared {
		return undeclaredAttributes(node, BlockValues{key: value}, typ.Attributes)
	}
	if m.nullReadsAbsent(typ, BlockAttribute{Name: key, BlockAttributeSchema: definition}, value) {
		return nil
	}
	if err := validateAttributeValue(node, key, definition, value); err != nil {
		return &attributeValueError{err: fmt.Errorf("%w: typed block %q attribute %q: %w", ErrSchema, node, key, err)}
	}
	return nil
}

func SetOutsideBound(node, key string, value any) (float64, bool) {
	return CurrentSchemaContext().SetOutsideBound(node, key, value)
}

// SetOutsideBound answers a minutes value a browser update sets on node that this context
// cannot set, and whether it is one.
func (c SchemaContext) SetOutsideBound(node, key string, value any) (float64, bool) {
	m := c.manifest
	typ, typed := m.typedBlock(node)
	if !typed {
		return 0, false
	}
	definition, declared := typ.Attributes.Lookup(key)
	if !declared || definition.Kind != BlockAttributeMinutes || m.bridgesMinutes(Element{Kind: AttributeElement, Block: node, Name: key}) {
		return 0, false
	}
	count, held := heldMinutesValue(value)
	if !held {
		return 0, false
	}
	_, settable := minutesAttributeValue(count)
	return count, !settable
}

func SetOutsideBoundRefusal(node, key string) error {
	return fmt.Errorf("%w: typed block %q attribute %q: %w", ErrSchema, node, key, minutesRefusal(key))
}

func CheckMark(place, mark string, payload any) error {
	return CurrentSchemaContext().CheckMark(place, mark, payload)
}

// CheckMark checks one mark a browser update sets on text in place under this context.
func (c SchemaContext) CheckMark(place, mark string, payload any) error {
	if payload == nil {
		return nil
	}
	typ := yattrToMarkName(mark)
	m := c.manifest
	if !m.marks[typ] {
		return unknownElement(fmt.Errorf("%w: node %q contains unknown mark %q", ErrSchema, place, typ), typ)
	}
	if !m.admitsChild(place, "text") {
		return fmt.Errorf("%w: node %q cannot contain text bearing mark %q", ErrSchema, place, typ)
	}
	if place == "code_block" && !markAllowedInTextblock(typ, place) {
		return fmt.Errorf("%w: node %q cannot contain mark %q", ErrSchema, place, typ)
	}
	attrs, ok := rawMarkAttrs(payload)
	if !ok {
		return fmt.Errorf("%w: node %q mark %q attributes: want object, got %T", ErrSchema, place, typ, payload)
	}
	if err := attrNestingError("mark", typ, maxMarkAttrNesting, nil, carriedAttrs(attrs)); err != nil {
		return fmt.Errorf("node %q: %w", place, err)
	}
	return nil
}

func DepthError(depth int) error {
	return treeDepthError(depth)
}
