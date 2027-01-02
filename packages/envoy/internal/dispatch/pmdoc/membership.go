package pmdoc

import (
	"errors"
	"fmt"
)

func AdmitsChild(parent, child string) bool {
	manifest := active.Load()
	if _, typed := manifest.types[child]; !typed && !manifest.nodes[child] {
		return false
	}
	if parent == "" {
		parent = "doc"
	}
	typ, typed := manifest.types[parent]
	if !typed && !manifest.nodes[parent] {
		return false
	}
	switch parent {
	case "doc", "blockquote", "footnote_definition", "list_item":
		return isBlockNodeType(child)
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
	if keepsAnyOrder(parent) {
		return isBlockNodeType(child) || AdmitsAfterContent(parent, child)
	}
	switch typ.Content {
	case BlockContentParagraphs:
		return child == "paragraph"
	case BlockContentBlocks:
		return isBlockNodeType(child)
	case BlockContentParagraphsOptionalBulletList:
		return child == "paragraph" || child == "bullet_list"
	default:
		return false
	}
}

// ChildError is why parent never admits child, or nil where it does. It is an ErrUnknownElement
// where this build knows no element of one of the two names.
func ChildError(parent, child string) error {
	if AdmitsChild(parent, child) {
		return nil
	}
	err := fmt.Errorf("%w: node %q never admits child %q", ErrSchema, parent, child)
	manifest := active.Load()
	for _, name := range []string{child, parent} {
		if _, typed := manifest.types[name]; name != "" && !typed && !manifest.nodes[name] {
			return unknownElement(err, name)
		}
	}
	return err
}

var ErrAttributeValue = errors.New("typed block attribute value outside Proof schema")

type attributeValueError struct {
	err error
}

func (e *attributeValueError) Error() string { return e.err.Error() }

func (e *attributeValueError) Is(target error) bool { return target == ErrAttributeValue }

func (e *attributeValueError) Unwrap() error { return e.err }

func CheckAttribute(node, key string, value any) error {
	if nestsPast(value, maxNodeAttrNesting) {
		return attrNestingError("node", node, maxNodeAttrNesting, BlockValues{key: value}, nil)
	}
	typ, typed := typedBlock(node)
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
	if nullReadsAbsent(typ, BlockAttribute{Name: key, BlockAttributeSchema: definition}, value) {
		return nil
	}
	if err := validateAttributeValue(node, key, definition, value); err != nil {
		return &attributeValueError{err: fmt.Errorf("%w: typed block %q attribute %q: %w", ErrSchema, node, key, err)}
	}
	return nil
}

func SetOutsideBound(node, key string, value any) (float64, bool) {
	typ, typed := typedBlock(node)
	if !typed {
		return 0, false
	}
	definition, declared := typ.Attributes.Lookup(key)
	if !declared || definition.Kind != BlockAttributeMinutes || bridgesMinutes(Element{Kind: AttributeElement, Block: node, Name: key}) {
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
	if payload == nil {
		return nil
	}
	typ := yattrToMarkName(mark)
	if !active.Load().marks[typ] {
		return unknownElement(fmt.Errorf("%w: node %q contains unknown mark %q", ErrSchema, place, typ), typ)
	}
	if !AdmitsChild(place, "text") {
		return fmt.Errorf("%w: node %q cannot contain text bearing mark %q", ErrSchema, place, typ)
	}
	if place == "code_block" && !MarkAllowedInTextblock(typ, place) {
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
