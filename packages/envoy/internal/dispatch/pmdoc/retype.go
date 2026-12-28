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
	m := active.Load()
	return m.retypeBlock(doc, blockID, typeName, attributes, m.validateWholeTransform)
}

// RetypeBlock is RetypeBlock over d's validated tree, validating only the block it changes and
// reading staged elements of unread stand-ins from d's layout when d validates a sparse document
// (validateChangedTransform).
func (d ValidDocument) RetypeBlock(blockID, typeName string, attributes map[string]any) (*Node, error) {
	return d.SchemaContext().manifest.retypeBlock(d.doc, blockID, typeName, attributes, d.validateChangedTransform)
}

func (m *compiledManifest) retypeBlock(doc *Node, blockID, typeName string, attributes map[string]any, validate transformCheck) (*Node, error) {
	if doc == nil || doc.Type != "doc" {
		return nil, fmt.Errorf("%w: RetypeBlock wants a doc", ErrSchema)
	}
	if blockID == "" {
		return nil, fmt.Errorf("%w: retype block id is required", ErrSchema)
	}
	typ, known := m.typedBlock(typeName)
	if !known {
		return nil, fmt.Errorf("%w: %w %q", ErrSchema, ErrUnknownBlockType, typeName)
	}

	targetPath, _, found := findBlock(doc, blockID)
	if !found {
		return nil, missingBlock(doc, blockID)
	}
	target := nodeAtPath(doc, targetPath)
	_, typed := m.typedBlock(target.Type)
	if target.Type != "paragraph" && !typed {
		return nil, fmt.Errorf("%w: %w: block %q is a %s; retype accepts a paragraph or a typed block", ErrSchema, ErrBlockNotRetypable, blockID, target.Type)
	}

	out, body := pathCopy(doc, targetPath)
	children := body.Children
	if !typed {
		body.Attrs = body.Attrs.withoutID()
		children = []*Node{body}
	}
	attrs := m.defaultAttributes(typ)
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

func StripServerOwnedAttrs(doc *Node) {
	CurrentSchemaContext().StripServerOwnedAttrs(doc)
}

func (c SchemaContext) StripServerOwnedAttrs(doc *Node) {
	walk(doc, func(node *Node, _ []int, _, _ int) bool {
		typ, typed := c.manifest.typedBlock(node.Type)
		if !typed {
			return true
		}
		for _, attribute := range typ.Attributes {
			if !attribute.Server {
				continue
			}
			value, ok := c.manifest.writtenDefault(typ, attribute)
			if !ok {
				delete(node.Attrs.Block, attribute.Name)
				continue
			}
			node.Attrs.Block[attribute.Name] = value
		}
		return true
	})
}

func SetBlockAttributes(doc *Node, blockID string, attributes map[string]any) (*Node, error) {
	m := active.Load()
	return m.setBlockAttributes(doc, blockID, attributes, m.validateWholeTransform)
}

// SetBlockAttributes is SetBlockAttributes over d's validated tree: only the block it changes is
// validated again, and d's layout supplies the staged elements of unread stand-ins.
func (d ValidDocument) SetBlockAttributes(blockID string, attributes map[string]any) (*Node, error) {
	return d.SchemaContext().manifest.setBlockAttributes(d.doc, blockID, attributes, d.validateChangedTransform)
}

func (m *compiledManifest) setBlockAttributes(doc *Node, blockID string, attributes map[string]any, validate transformCheck) (*Node, error) {
	if doc == nil || doc.Type != "doc" {
		return nil, fmt.Errorf("%w: SetBlockAttributes wants a doc", ErrSchema)
	}
	if blockID == "" {
		return nil, fmt.Errorf("%w: block id is required", ErrSchema)
	}
	targetPath, err := m.findTypedBlock(doc, blockID)
	if err != nil {
		return nil, err
	}

	out, target := pathCopy(doc, targetPath)
	m.patchBlockValues(target, attributes)
	if err := validate(out, doc, targetPath[0]); err != nil {
		return nil, err
	}
	return out, nil
}

func SetBlockBody(doc *Node, blockID string, children []*Node, attributes map[string]any) (*Node, error) {
	m := active.Load()
	return m.setBlockBody(doc, blockID, children, attributes, m.validateWholeTransform)
}

// SetBlockBody is SetBlockBody over d's validated tree: only the block it changes is validated
// again, and d's layout supplies the staged elements of unread stand-ins.
func (d ValidDocument) SetBlockBody(blockID string, children []*Node, attributes map[string]any) (*Node, error) {
	return d.SchemaContext().manifest.setBlockBody(d.doc, blockID, children, attributes, d.validateChangedTransform)
}

func (m *compiledManifest) setBlockBody(doc *Node, blockID string, children []*Node, attributes map[string]any, validate transformCheck) (*Node, error) {
	if doc == nil || doc.Type != "doc" {
		return nil, fmt.Errorf("%w: SetBlockBody wants a doc", ErrSchema)
	}
	if blockID == "" {
		return nil, fmt.Errorf("%w: block id is required", ErrSchema)
	}
	targetPath, err := m.findTypedBlock(doc, blockID)
	if err != nil {
		return nil, err
	}

	out, target := pathCopy(doc, targetPath)
	target.Children = make([]*Node, 0, len(children))
	for _, child := range children {
		target.Children = append(target.Children, cloneNode(child))
	}
	m.patchBlockValues(target, attributes)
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
func (m *compiledManifest) validateWholeTransform(out, doc *Node, _ int) error {
	return m.validateTransformed(out, doc, nil)
}

// validateChangedTransform validates only the block the transform changed: every other block of
// d's tree was validated when d was made (ValidateDocument, Layout.ValidateSparseDocument), and an
// unread stand-in's staged elements come from d's layout.
func (d ValidDocument) validateChangedTransform(out, doc *Node, index int) error {
	if err := d.SchemaContext().manifest.validateChanged(out, index); err != nil {
		return err
	}
	return d.SchemaContext().manifest.refuseUncreatableIn(out.Children[index:index+1], func() *Node { return doc }, nil, d.layout)
}

func (m *compiledManifest) findTypedBlock(doc *Node, blockID string) ([]int, error) {
	var targetPath []int
	walk(doc, func(node *Node, path []int, _, _ int) bool {
		if id, held := node.Attrs.BlockID.Get(); !held || id != blockID {
			return true
		}
		if _, typed := m.typedBlock(node.Type); !typed {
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

func (m *compiledManifest) patchBlockValues(target *Node, attributes map[string]any) {
	typ, _ := m.typedBlock(target.Type)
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

func (m *compiledManifest) validateTransformed(out, doc *Node, layout *Layout) error {
	if err := m.validateNode(out, 0); err != nil {
		return err
	}
	return m.refuseUncreatableIn(out.Children, func() *Node { return doc }, func() []*Node { return out.Children }, layout)
}
