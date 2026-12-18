package pmdoc

import (
	"errors"
	"fmt"
)

var ErrUnknownBlockType = errors.New("unknown typed block")

var ErrBlockNotRetypable = errors.New("block cannot be retyped")

// RetypeBlock is a copy of doc in which the paragraph or typed block carrying blockID is a typed
// block of typeName with attributes. doc is a plain tree its caller has validated none of, so the
// whole copy is held to the schema and to the elements this build may create
// (validateWholeTransform).
func RetypeBlock(doc *Node, blockID, typeName string, attributes map[string]any) (*Node, error) {
	return retypeBlock(doc, blockID, typeName, attributes, validateWholeTransform)
}

// RetypeBlock is RetypeBlock over d's validated tree, validating only the block it changes and
// reading staged elements of unread stand-ins from d's layout when d validates a sparse document
// (validateChangedTransform).
func (d ValidDocument) RetypeBlock(blockID, typeName string, attributes map[string]any) (*Node, error) {
	return retypeBlock(d.doc, blockID, typeName, attributes, d.validateChangedTransform)
}

func retypeBlock(doc *Node, blockID, typeName string, attributes map[string]any, validate transformCheck) (*Node, error) {
	if doc == nil || doc.Type != "doc" {
		return nil, fmt.Errorf("%w: RetypeBlock wants a doc", ErrSchema)
	}
	if blockID == "" {
		return nil, fmt.Errorf("%w: retype block id is required", ErrSchema)
	}
	typ, known := typedBlock(typeName)
	if !known {
		return nil, fmt.Errorf("%w: %w %q", ErrSchema, ErrUnknownBlockType, typeName)
	}

	targetPath, _, found := findBlock(doc, blockID)
	if !found {
		return nil, missingBlock(doc, blockID)
	}
	target := nodeAtPath(doc, targetPath)
	_, typed := typedBlock(target.Type)
	if target.Type != "paragraph" && !typed {
		return nil, fmt.Errorf("%w: %w: block %q is a %s; retype accepts a paragraph or a typed block", ErrSchema, ErrBlockNotRetypable, blockID, target.Type)
	}

	out, body := pathCopy(doc, targetPath)
	children := body.Children
	if !typed {
		body.Attrs = body.Attrs.withoutID()
		children = []*Node{body}
	}
	attrs := defaultAttributes(typ)
	for name, value := range attributes {
		if name == BlockIDAttr || typ.Attributes.Get(name).Server {
			continue
		}
		attrs[name] = decodeBlockValue(typ.Attributes.Get(name), value, true)
	}
	retyped := &Node{Type: typeName, Attrs: Attrs{BlockID: Some(blockID), Block: attrs}, Children: children}
	replaceNodeAtPath(out, targetPath, retyped)
	if err := validate(out, doc, targetPath[0]); err != nil {
		return nil, err
	}
	return out, nil
}

// StripServerOwnedAttrs takes typed-block server attributes off at an agent markdown boundary: a
// server attribute has no written default (writtenDefault), so each is removed. Parsed historical
// versions retain their recorded values; agent operations never supply them.
func StripServerOwnedAttrs(doc *Node) {
	walk(doc, func(node *Node, _ []int, _, _ int) bool {
		typ, typed := typedBlock(node.Type)
		if !typed {
			return true
		}
		for _, attribute := range typ.Attributes {
			if !attribute.Server {
				continue
			}
			value, ok := writtenDefault(typ, attribute)
			if !ok {
				delete(node.Attrs.Block, attribute.Name)
				continue
			}
			node.Attrs.Block[attribute.Name] = value
		}
		return true
	})
}

// SetBlockAttributes replaces named attributes on one typed block. A nil value
// removes an optional attribute so the canonical directive omits it. Unlike RetypeBlock, it writes
// server-owned attributes, since the server is their writer: a caller passes only attribute names
// the server chose itself, never names taken from a request (a caller's value under a name it
// chose, such as an answer's text or an edit's urgency, is fine).
func SetBlockAttributes(doc *Node, blockID string, attributes map[string]any) (*Node, error) {
	return setBlockAttributes(doc, blockID, attributes, validateWholeTransform)
}

// SetBlockAttributes is SetBlockAttributes over d's validated tree: only the block it changes is
// validated again, and d's layout supplies the staged elements of unread stand-ins.
func (d ValidDocument) SetBlockAttributes(blockID string, attributes map[string]any) (*Node, error) {
	return setBlockAttributes(d.doc, blockID, attributes, d.validateChangedTransform)
}

func setBlockAttributes(doc *Node, blockID string, attributes map[string]any, validate transformCheck) (*Node, error) {
	if doc == nil || doc.Type != "doc" {
		return nil, fmt.Errorf("%w: SetBlockAttributes wants a doc", ErrSchema)
	}
	if blockID == "" {
		return nil, fmt.Errorf("%w: block id is required", ErrSchema)
	}
	targetPath, err := findTypedBlock(doc, blockID)
	if err != nil {
		return nil, err
	}

	out, target := pathCopy(doc, targetPath)
	patchBlockValues(target, attributes)
	if err := validate(out, doc, targetPath[0]); err != nil {
		return nil, err
	}
	return out, nil
}

// SetBlockBody replaces a typed block's children, and the named attributes, in place. The block
// keeps its position, its type, its identity, and every attribute the call does not name, so a
// reader that finds it after the write finds the same block: replacing the node outright would
// lose its id, the closer would stamp a fresh one, and a projection keyed by block id - an ask -
// would be opened again as a new row and the original retracted as removed.
func SetBlockBody(doc *Node, blockID string, children []*Node, attributes map[string]any) (*Node, error) {
	return setBlockBody(doc, blockID, children, attributes, validateWholeTransform)
}

// SetBlockBody is SetBlockBody over d's validated tree: only the block it changes is validated
// again, and d's layout supplies the staged elements of unread stand-ins.
func (d ValidDocument) SetBlockBody(blockID string, children []*Node, attributes map[string]any) (*Node, error) {
	return setBlockBody(d.doc, blockID, children, attributes, d.validateChangedTransform)
}

func setBlockBody(doc *Node, blockID string, children []*Node, attributes map[string]any, validate transformCheck) (*Node, error) {
	if doc == nil || doc.Type != "doc" {
		return nil, fmt.Errorf("%w: SetBlockBody wants a doc", ErrSchema)
	}
	if blockID == "" {
		return nil, fmt.Errorf("%w: block id is required", ErrSchema)
	}
	targetPath, err := findTypedBlock(doc, blockID)
	if err != nil {
		return nil, err
	}

	out, target := pathCopy(doc, targetPath)
	target.Children = make([]*Node, 0, len(children))
	for _, child := range children {
		target.Children = append(target.Children, cloneNode(child))
	}
	patchBlockValues(target, attributes)
	if err := validate(out, doc, targetPath[0]); err != nil {
		return nil, err
	}
	return out, nil
}

// transformCheck holds out, the tree a typed-block transform made of doc by changing doc's
// top-level block at index, to the schema and to the elements this build may create.
type transformCheck func(out, doc *Node, index int) error

// validateWholeTransform validates the whole of out, since a plain tree's caller has validated
// none of it: a block the transform left untouched is held to the schema as the changed one is
// (validateTransformed).
func validateWholeTransform(out, doc *Node, _ int) error {
	return validateTransformed(out, doc, nil)
}

// validateChangedTransform validates only the block the transform changed: every other block of
// d's tree was validated when d was made (ValidateDocument, Layout.ValidateSparseDocument), and an
// unread stand-in's staged elements come from d's layout.
func (d ValidDocument) validateChangedTransform(out, doc *Node, index int) error {
	if err := validateChanged(out, index); err != nil {
		return err
	}
	return refuseUncreatableInLayout(out.Children[index:index+1], func() *Node { return doc }, d.layout)
}

func findTypedBlock(doc *Node, blockID string) ([]int, error) {
	var targetPath []int
	walk(doc, func(node *Node, path []int, _, _ int) bool {
		if id, held := node.Attrs.BlockID.Get(); !held || id != blockID {
			return true
		}
		if _, typed := typedBlock(node.Type); !typed {
			return true
		}
		targetPath = append([]int(nil), path...)
		return false
	})
	if targetPath == nil {
		if holdsStandIn(doc) {
			return nil, fmt.Errorf("%w: typed block %q is in none of the blocks this edit read", ErrStandIn, blockID)
		}
		return nil, fmt.Errorf("%w: typed block %q", ErrTargetNotFound, blockID)
	}
	return targetPath, nil
}

func patchBlockValues(target *Node, attributes map[string]any) {
	typ, _ := typedBlock(target.Type)
	for name, value := range attributes {
		if name == BlockIDAttr {
			continue
		}
		if value == nil {
			delete(target.Attrs.Block, name)
			continue
		}
		if target.Attrs.Block == nil {
			target.Attrs.Block = make(BlockValues, len(attributes))
		}
		target.Attrs.Block[name] = decodeBlockValue(typ.Attributes.Get(name), value, true)
	}
}

// validateTransformed validates out, the whole document a transform of doc produces, and refuses
// what it makes that this build may not create (refuseUncreatable), reading doc's unfilled
// stand-ins from layout where it is not nil.
func validateTransformed(out, doc *Node, layout *Layout) error {
	if err := out.Validate(); err != nil {
		return err
	}
	return refuseUncreatableIn(out.Children, func() *Node { return doc }, func() []*Node { return out.Children }, layout)
}
