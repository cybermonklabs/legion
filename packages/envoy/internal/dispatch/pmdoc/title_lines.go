package pmdoc

import "strings"

const titleLineFeed = "&#10;"

// RawTitles is how many link and image titles of doc hold a line feed that markdown, doc's rendering, holds as it
// is and not as a reference (renderDocument).
func RawTitles(doc *Node, markdown string) int {
	if len(markdown)*len(titleLineFeed) <= MaxDocumentBytes {
		return 0
	}
	titles := titlesOverLines(doc)
	if len(titles) == 0 {
		return 0
	}
	for _, escapePipes := range []bool{false, true} {
		if strings.Contains(markdown, titleSuffix(titles[0], escapePipes, false)) {
			return 0
		}
	}
	return len(titles)
}

// WithRawTitles is markdown, doc's rendering, with each line feed of a title as it is.
func WithRawTitles(doc *Node, markdown string) (string, error) {
	if doc == nil || len(titlesOverLines(doc)) == 0 {
		return markdown, nil
	}
	r, err := renderBeside(doc, maxSpanCells, true)
	if err != nil {
		return "", err
	}
	return r.b.String(), nil
}

// titlesOverLines is each title of doc that holds a line feed, one for each link or image.
func titlesOverLines(doc *Node) (titles []string) {
	add := func(title string) {
		if strings.Contains(title, "\n") {
			titles = append(titles, title)
		}
	}
	Walk(doc, func(node *Node) bool {
		for index, child := range node.Children {
			if image, ok := child.Attrs.Core.(ImageAttrs); ok {
				add(image.Title.Value())
			}
			for _, mark := range child.Marks {
				if link, ok := mark.Attrs.Core.(LinkAttrs); ok && (index == 0 || !containsSameMark(node.Children[index-1].Marks, mark)) {
					add(link.Title.Value())
				}
			}
		}
		return true
	})
	return titles
}
