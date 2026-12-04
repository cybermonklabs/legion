package pmdoc

import "slices"

// Form is a form a write stores its document in: the zero Form, this build's own, or BaseForm.
// Tree gives a tree in its form, and Update, UpdateHolding and UpdateDocument write one in it.
// A form also says how a write spells its tree (Spell): within a room of bytes (Within), or as
// written (Unspelled).
//
// BaseForm is the form the release before linked images (84720ebc, INFRA-7437's base) stores the
// same write in. That release knows no attribute of baseUnknownAttributes: its parse reads a link
// around one whole image as the image alone, it writes an image element with neither key, and so
// no document it stores holds either. What this build adds to a write can take it past a bound
// the same write in the base's form fits: a linked image's link lengthens the rendering, and that
// link, or the "" the live document holds for either key of an image with none (liveNulls), adds
// items to the live history. So the documents service writes a write one of those bounds refuses
// in this build's form again in BaseForm (docs' formRetry), and no write that release takes is
// refused here. What that release writes of such a write is weighed as BaseBytes renders it.
type Form struct {
	base      bool
	room      int
	unspelled bool
}

// BaseForm is the form the release before linked images stores a write in (Form).
var BaseForm = Form{base: true}

// baseUnknownAttributes is, by node type, the attributes this build writes that the release before
// it does not know, which a tree in BaseForm holds none of and its live document holds no value of:
// a linked image's link and link title (linkedImage).
var baseUnknownAttributes = map[string][]string{
	"image": {"link", "linkTitle"},
}

// BaseFormDiffers reports whether a write of tree can be stored otherwise in BaseForm than in this
// build's own form: whether tree holds an image, whose link and link title BaseForm leaves out and
// whose element it writes with no live value for either.
func BaseFormDiffers(tree *Node) bool {
	holds := false
	Walk(tree, func(node *Node) bool {
		_, holds = baseUnknownAttributes[node.Type]
		return !holds
	})
	return holds
}

// Tree is tree in form f: tree itself in this build's own form, and in BaseForm tree without any
// attribute of baseUnknownAttributes, every image without its link and link title. Only the nodes
// on the way to a node that held one are copied, and tree is returned itself where none did; tree is
// never changed.
func (f Form) Tree(tree *Node) *Node {
	if !f.base || tree == nil {
		return tree
	}
	return withoutBaseUnknownAttributes(tree)
}

func withoutBaseUnknownAttributes(node *Node) *Node {
	out := node
	if unknown := baseUnknownAttributes[node.Type]; holdsAny(node.Attrs, unknown) {
		copied := *node
		copied.Attrs = make(Attrs, len(node.Attrs))
		for name, value := range node.Attrs {
			if !slices.Contains(unknown, name) {
				copied.Attrs[name] = value
			}
		}
		out = &copied
	}
	var children []*Node
	for index, child := range node.Children {
		written := withoutBaseUnknownAttributes(child)
		if written == child {
			continue
		}
		if children == nil {
			children = slices.Clone(node.Children)
		}
		children[index] = written
	}
	if children == nil {
		return out
	}
	if out == node {
		copied := *node
		out = &copied
	}
	out.Children = children
	return out
}

func holdsAny(attrs Attrs, names []string) bool {
	for _, name := range names {
		if _, held := attrs[name]; held {
			return true
		}
	}
	return false
}

// leavesOut reports whether form f writes no live value for the attribute name of a node of
// nodeType, which liveNulls would give one for none: BaseForm's for an attribute the release
// before does not know (baseUnknownAttributes).
func (f Form) leavesOut(nodeType, name string) bool {
	return f.base && slices.Contains(baseUnknownAttributes[nodeType], name)
}
