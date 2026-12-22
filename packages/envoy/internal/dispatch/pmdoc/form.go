package pmdoc

import "slices"

// Form is a form a write stores its document in: the zero Form, this build's own, or BaseForm.
// Tree gives a tree in its form, and Update, UpdateHolding and UpdateDocument write one in it.
// A form also says how a write spells its tree (Spell): within a room of bytes (Within), as
// written (Unspelled), or as a version of a room (Settling).
//
// BaseForm is the form the release before linked images stores the same write in. That release
// knows no image link: its parse reads a link around one whole image as the image alone, it writes
// an image element with neither `link` nor `linkTitle`, and so no document it stores holds either.
// What this build adds to a write can take it past a bound the same write in the base's form fits:
// a linked image's link lengthens the rendering, and that link, or the "" the live document holds
// for either key of an image with none (imageFields), adds items to the live history. So the
// documents service writes a write one of those bounds refuses in this build's form again in
// BaseForm, and no write that release takes is refused here. What that release writes of such a
// write is weighed as BaseBytes renders it.
type Form struct {
	base      bool
	room      int
	unspelled bool
	settling  bool
	place     Place
}

// BaseForm is the form the release before linked images stores a write in (Form).
var BaseForm = Form{base: true}

// baseUnknownImageAttributes is the image's attributes this build writes that the release before it
// does not know: a tree in BaseForm holds neither, and its live document holds no value of either.
var baseUnknownImageAttributes = []string{"link", "linkTitle"}

// BaseFormDiffers reports whether a write of tree can be stored otherwise in BaseForm than in this
// build's own form: whether tree holds an image, whose link and link title BaseForm leaves out and
// whose element it writes with no live value for either.
func BaseFormDiffers(tree *Node) bool {
	holds := false
	Walk(tree, func(node *Node) bool {
		holds = node.Type == "image"
		return !holds
	})
	return holds
}

// Tree is tree in form f: tree itself in this build's own form, and in BaseForm tree with every
// image without its link and link title. Only the nodes on the way to an image that held either are
// copied, and tree is returned itself where none did; tree is never changed.
func (f Form) Tree(tree *Node) *Node {
	if !f.base || tree == nil {
		return tree
	}
	return withoutImageLinks(tree)
}

func withoutImageLinks(node *Node) *Node {
	out := node
	if node.Type == "image" {
		image := attrsOf[ImageAttrs](node.Attrs.Core)
		attrs := node.Attrs
		for _, name := range baseUnknownImageAttributes {
			attrs = attrs.withoutCarried(name)
		}
		if image.Link.Present() || image.LinkTitle.Present() || len(attrs.carried) != len(node.Attrs.carried) {
			image.Link, image.LinkTitle = Attr[string]{}, Attr[string]{}
			if node.Attrs.Core != nil {
				attrs.Core = image
			}
			copied := *node
			copied.Attrs = attrs
			out = &copied
		}
	}
	var children []*Node
	for index, child := range node.Children {
		written := withoutImageLinks(child)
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

// liveEntries is node's attributes as form f writes them into the live document, read into the
// write's buffers (writeBuffers.attributes): BaseForm writes no value of an attribute the release
// before does not know, whose value for none that release never writes.
func (f Form) liveEntries(node *Node, buffers *writeBuffers) []attrEntry {
	entries := buffers.attributes(node)
	if !f.base || node.Type != "image" {
		return entries
	}
	return slices.DeleteFunc(entries, func(entry attrEntry) bool {
		return slices.Contains(baseUnknownImageAttributes, entry.name)
	})
}
