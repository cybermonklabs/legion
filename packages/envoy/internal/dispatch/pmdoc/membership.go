package pmdoc

import (
	"errors"
	"fmt"
)

// AdmitsChild reports whether parent can hold child in any position or count.
// An empty parent names the document fragment. Unlike Validate, it judges only
// membership, so concurrent edits may still break a count or ordering rule.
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

// ErrAttributeValue is also each refusal CheckAttribute makes of a typed-block attribute's value.
// That refusal's message quotes the value, so a log names it by its refusal class instead.
var ErrAttributeValue = errors.New("typed block attribute value outside Proof schema")

// attributeValueError is CheckAttribute's refusal of a typed-block attribute's value: err, whose
// message and chain it keeps, and also ErrAttributeValue.
type attributeValueError struct {
	err error
}

func (e *attributeValueError) Error() string { return e.err.Error() }

func (e *attributeValueError) Is(target error) bool { return target == ErrAttributeValue }

func (e *attributeValueError) Unwrap() error { return e.err }

// CheckAttribute judges one raw element attribute as decodeNodeAttrs reads it.
// Core-node attributes, including malformed and unrecognized values, survive
// the read; typed-block attributes must be declared and readable by the schema.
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

// CheckPlanTaskRunCombination checks the resulting attribute set, not the order in which
// the attributes were written. has reports a non-null value; an editor's unset key is absent.
func CheckPlanTaskRunCombination(key string, has func(string) bool) error {
	for _, incompatible := range [...]string{"steps", "owner", "merges", "issue"} {
		if (key == "run" || key == incompatible) && has(incompatible) && has("run") {
			return fmt.Errorf("%w: typed block %q attribute %q cannot be combined with %q", ErrSchema, "plan_task", "run", incompatible)
		}
	}
	return nil
}

// CheckPlanTaskRunCreation guards a browser's direct write of a run attribute, which does
// not go through the Markdown and tree writers' staged-element checks.
func CheckPlanTaskRunCreation() error {
	element := Element{Kind: AttributeElement, Block: "plan_task", Name: "run"}
	if !createsElement(element) {
		return uncreatableRefusal(element)
	}
	return nil
}

// SetOutsideBound is value as a count of attribute key of a typed block of type node, and whether
// it is one a document may hold that no write may set or change the attribute to: key is a
// `minutes` attribute this build creates, and value a count outside 1..contracts.MinutesAttributeMax
// (heldMinutesValue, minutesAttributeValue). A page's update that writes such a count sets or
// changes the attribute unless the block held that count already, as refuseSetMinutes judges a
// markdown or API write. Where this build reads the attribute but does not create it yet
// (bridgesMinutes), a write sets any count, so no value is outside.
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

// SetOutsideBoundRefusal is the refusal of a count of attribute key of a typed block of type node
// that SetOutsideBound reports, in the words refuseSetMinutes refuses such a write with.
func SetOutsideBoundRefusal(node, key string) error {
	return fmt.Errorf("%w: typed block %q attribute %q: %w", ErrSchema, node, key, minutesRefusal(key))
}

// CheckMark judges a raw Y.Text format at its containing element's type, place.
// A nil payload removes a mark and is never refused. Unknown or malformed fields
// inside an object are carried by the read and are judged only for nesting.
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
	// markAllowedInTextblock's code_block alphabet is validateNode's code_block branch's.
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

// DepthError refuses a node deeper than the read's bound. The document is at
// depth zero and each child stands one level below its parent.
func DepthError(depth int) error {
	return treeDepthError(depth)
}
