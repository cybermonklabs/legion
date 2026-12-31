package pmdoc

// WithoutImageLinks is a copy of tree in which no image holds a link or a link title, and the
// number of images that held a link in tree.
func WithoutImageLinks(tree *Node) (unlinked *Node, links int) {
	unlinked = cloneNode(tree)
	return unlinked, dropImageLinks(unlinked)
}

func dropImageLinks(tree *Node) (links int) {
	Walk(tree, func(node *Node) bool {
		if image, ok := node.Attrs.Core.(ImageAttrs); ok {
			if _, _, linked := imageLink(node); linked {
				links++
			}
			image.Link, image.LinkTitle = Attr[string]{}, Attr[string]{}
			node.Attrs.Core = image
		}
		return true
	})
	return links
}

// DropNewImageLinks takes the link off each picture in written, and answers how many, where this build
// does not create one yet and held, the document that written goes into, holds none. A write that
// kept it would be refused.
func DropNewImageLinks(written, held *Node) (links int) {
	budget := WriteBudget{}
	dropNewImageLinks([]*Node{written}, held, &budget)
	return budget.droppedImageLinks
}

func dropNewImageLinks(written []*Node, held *Node, budget *WriteBudget) {
	made := &Node{Children: written}
	if createsElement(imageLinkElement) || ImageLinks(made) == 0 || ImageLinks(held) > 0 {
		return
	}
	links := dropImageLinks(made)
	if budget != nil {
		budget.droppedImageLinks += links
	}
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
