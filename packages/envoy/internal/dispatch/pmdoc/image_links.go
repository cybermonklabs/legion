package pmdoc

// WithoutImageLinks is a copy of tree in which no image holds a link or a link title, and the
// number of images that held a link in tree. A write takes it for a document that stays past
// MaxDocumentBytes with the line feeds of its titles as they are (renderDocument), and renders it
// afresh, so its titles are written with references again where they fit without the links.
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
