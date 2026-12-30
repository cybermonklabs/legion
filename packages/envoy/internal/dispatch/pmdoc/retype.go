package pmdoc

import (
	"errors"
	"fmt"
	"slices"
)

var ErrUnknownBlockType = errors.New("unknown typed block")

var ErrBlockNotRetypable = errors.New("block cannot be retyped")

func RetypeBlock(doc *Node, blockID, typeName string, attributes map[string]any) (*Node, error) {
	return retypeBlock(doc, blockID, typeName, attributes, func(out *Node) error { return validateTransformed(out, doc) })
}

// RetypeBlock is RetypeBlock over d's validated tree: it validates only the top-level blocks the
// retype changed, and takes the elements of d's unread blocks from d's layout.
func (d ValidDocument) RetypeBlock(blockID, typeName string, attributes map[string]any) (*Node, error) {
	return retypeBlock(d.doc, blockID, typeName, attributes, d.validateChangedTransform)
}

func retypeBlock(doc *Node, blockID, typeName string, attributes map[string]any, validate func(out *Node) error) (*Node, error) {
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
		return nil, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
	}
	target := nodeAtPath(doc, targetPath)
	_, typed := typedBlock(target.Type)
	if target.Type != "paragraph" && !typed {
		return nil, fmt.Errorf("%w: %w: block %q is a %s; retype accepts a paragraph or a typed block", ErrSchema, ErrBlockNotRetypable, blockID, target.Type)
	}

	children := slices.Clone(target.Children)
	if !typed {
		body := shallowCopy(target)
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
	out, parent := pathCopy(doc, targetPath[:len(targetPath)-1])
	parent.Children[targetPath[len(targetPath)-1]] = retyped
	if err := validate(out); err != nil {
		return nil, err
	}
	return out, nil
}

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

func SetBlockAttributes(doc *Node, blockID string, attributes map[string]any) (*Node, error) {
	targetPath, err := typedBlockPath(doc, blockID, "SetBlockAttributes")
	if err != nil {
		return nil, err
	}

	out, target := pathCopy(doc, targetPath)
	patchBlockValues(target, attributes)
	if err := validateTransformed(out, doc); err != nil {
		return nil, err
	}
	return out, nil
}

func SetBlockBody(doc *Node, blockID string, children []*Node, attributes map[string]any) (*Node, error) {
	targetPath, err := typedBlockPath(doc, blockID, "SetBlockBody")
	if err != nil {
		return nil, err
	}

	cloned := make([]*Node, len(children))
	for i, child := range children {
		cloned[i] = cloneNode(child)
	}
	out, target := pathCopyHolding(doc, targetPath, cloned)
	patchBlockValues(target, attributes)
	if err := validateTransformed(out, doc); err != nil {
		return nil, err
	}
	return out, nil
}

func typedBlockPath(doc *Node, blockID, caller string) ([]int, error) {
	if doc == nil || doc.Type != "doc" {
		return nil, fmt.Errorf("%w: %s wants a doc", ErrSchema, caller)
	}
	if blockID == "" {
		return nil, fmt.Errorf("%w: block id is required", ErrSchema)
	}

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

func validateTransformed(out, doc *Node) error {
	if err := out.Validate(); err != nil {
		return err
	}
	return refuseUncreatable(out.Children, func() *Node { return doc })
}
