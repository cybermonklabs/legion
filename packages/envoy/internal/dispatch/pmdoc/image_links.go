package pmdoc

// WithoutImageLinks is a copy of tree in which no image holds a link or a link title, and the
// number of images that held a link in tree.
func WithoutImageLinks(tree *Node) (unlinked *Node, links int) {
	unlinked = cloneNode(tree)
	Walk(unlinked, func(node *Node) bool {
		if image, ok := node.Attrs.Core.(ImageAttrs); ok {
			if _, _, linked := imageLink(node); linked {
				links++
			}
			image.Link, image.LinkTitle = Attr[string]{}, Attr[string]{}
			node.Attrs.Core = image
		}
		return true
	})
	return unlinked, links
}

func ImageLinks(tree *Node) (links int) {
	Walk(tree, func(node *Node) bool {
		if _, _, linked := imageLink(node); linked {
			links++
		}
		return true
	})
	return links
}
