package pmdoc

import (
	"cmp"
	"strings"
)

const titleLineFeed = "&#10;"

// RawTitles is how many link and image titles of doc hold a line feed that markdown, doc's rendering, holds as it
// is and not as a reference (renderDocument).
func RawTitles(doc *Node, markdown string) (int, error) {
	if len(titlesOverLines(doc)) == 0 {
		return 0, nil
	}
	titles, certain := titlesAndOneWritten(asWritten(doc))
	if len(titles) == 0 {
		return 0, nil
	}
	if len(markdown) > MaxDocumentBytes {
		return len(titles), nil
	}
	holds := func(raw bool) bool {
		return certain != "" && (strings.Contains(markdown, titleSuffix(certain, false, raw)) || strings.Contains(markdown, titleSuffix(certain, true, raw)))
	}
	referenced, raw := holds(false), holds(true)
	if referenced == raw {
		// Another part of the document can hold a title's words, so they alone do not tell.
		r, err := renderTitles(doc, maxSpanCells, false, false, false)
		if err != nil {
			return 0, err
		}
		raw = r.b.Len() > MaxDocumentBytes
	}
	if !raw {
		return 0, nil
	}
	return len(titles), nil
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

// titlesOverLines is each title of doc that holds a line feed, one for each link or image. Front matter is written
// without marks.
func titlesOverLines(doc *Node) []string {
	titles, _ := titlesAndOneWritten(doc)
	return titles
}

// titlesAndOneWritten is titlesOverLines and the first of those titles that is certain to be written. A text under two
// links can be written as its address alone, without the title of either.
func titlesAndOneWritten(doc *Node) (titles []string, certain string) {
	Walk(doc, func(node *Node) bool {
		if node.Type == "frontmatter" {
			return true
		}
		for index, child := range node.Children {
			if image, ok := child.Attrs.Core.(ImageAttrs); ok && strings.Contains(image.Title.Value(), "\n") {
				titles = append(titles, image.Title.Value())
				certain = cmp.Or(certain, image.Title.Value())
			}
			before, links := len(titles), 0
			for _, mark := range child.Marks {
				if mark.Type != "link" {
					continue
				}
				links++
				title := attrsOf[LinkAttrs](mark.Attrs.Core).Title.Value()
				if strings.Contains(title, "\n") && (index == 0 || !containsSameMark(node.Children[index-1].Marks, mark)) {
					titles = append(titles, title)
				}
			}
			if links == 1 && len(titles) > before {
				certain = cmp.Or(certain, titles[before])
			}
		}
		return true
	})
	return titles, certain
}
