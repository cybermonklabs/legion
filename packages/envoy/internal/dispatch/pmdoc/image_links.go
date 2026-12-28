package pmdoc

import "strings"

// ImageLinks is what the links on a tree's images add to its rendering, over the rendering of
// WithoutImageLinks of the tree.
type ImageLinks struct {
	Count    int
	Bytes    int
	Elements int
}

// ImageLinksOf measures the links on the images of tree without rendering it.
func ImageLinksOf(tree *Node) ImageLinks {
	var links ImageLinks
	links.add(tree, false)
	return links
}

func (l *ImageLinks) add(node *Node, tableCell bool) {
	tableCell = tableCell || node.Type == "table_cell" || node.Type == "table_header"
	for index, child := range node.Children {
		link, linkTitle, linked := imageLink(child)
		if !linked {
			l.add(child, tableCell)
			continue
		}
		title := attrsOf[ImageAttrs](child.Attrs.Core).Title.Value()
		l.Count++
		l.Elements += inlineWeight
		l.Bytes += len("[](") + len(escapeLinkDestination(link, tableCell)) + len(oneLineTitleSuffix(linkTitle, tableCell)) + len(")") +
			len(oneLineTitleSuffix(title, tableCell)) - len(titleSuffix(title, tableCell))
		if index > 0 && escapesBeforeLabel(node.Children[index-1]) {
			l.Bytes++
			l.Elements += escapeWeight
		}
	}
}

func escapesBeforeLabel(before *Node) bool {
	if before.Type != "text" || !strings.HasSuffix(before.Text, "!") {
		return false
	}
	marks, _ := renderedMarks(before.Marks)
	return len(marks) == 0
}

// WithoutImageLinks is a copy of tree in which no image holds a link or a link title.
func WithoutImageLinks(tree *Node) *Node {
	unlinked := cloneNode(tree)
	Walk(unlinked, func(node *Node) bool {
		if image, ok := node.Attrs.Core.(ImageAttrs); ok {
			image.Link, image.LinkTitle = Attr[string]{}, Attr[string]{}
			node.Attrs.Core = image
		}
		return true
	})
	return unlinked
}
