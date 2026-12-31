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

func dropNewImageLinks(written []*Node, held *Node, layout *Layout, budget *WriteBudget) error {
	made := &Node{Children: written}
	if createsElement(imageLinkElement) || ImageLinks(made) == 0 {
		return nil
	}
	if stands, err := holdsImageLink(held, layout); stands || err != nil {
		return err
	}
	links := dropImageLinks(made)
	if budget != nil {
		budget.droppedImageLinks += links
	}
	return nil
}

func holdsImageLink(held *Node, layout *Layout) (bool, error) {
	if ImageLinks(held) > 0 {
		return true, nil
	}
	unread := make(map[Element]bool)
	err := layout.heldUncreatable(held, unread)
	return unread[imageLinkElement], err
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
