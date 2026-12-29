package pmdoc

import "strings"

const titleLineFeed = "&#10;"

// RawTitles is how many link and image titles of doc hold a line feed that markdown, doc's rendering, holds as it
// is and not as a reference (renderDocument).
func RawTitles(doc *Node, markdown string) (int, error) {
	if len(titlesOverLines(doc)) == 0 {
		return 0, nil
	}
	titles := titlesOverLines(asWritten(doc))
	if len(titles) == 0 {
		return 0, nil
	}
	if len(markdown) > MaxDocumentBytes {
		return len(titles), nil
	}
	holds := func(raw bool) bool {
		return strings.Contains(markdown, titleSuffix(titles[0], false, raw)) || strings.Contains(markdown, titleSuffix(titles[0], true, raw))
	}
	referenced, raw := holds(false), holds(true)
	if referenced == raw {
		// Another part of the document can hold a title's words, so they alone do not tell.
		written, err := WithRawTitles(doc, markdown)
		if err != nil {
			return 0, err
		}
		raw = written == markdown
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

// titlesOverLines is each title of doc that holds a line feed, one for each link or image. A linked image is left
// out: its titles are written with references wherever it keeps its link. Front matter is written
// without marks.
func titlesOverLines(doc *Node) (titles []string) {
	add := func(title string) {
		if strings.Contains(title, "\n") {
			titles = append(titles, title)
		}
	}
	Walk(doc, func(node *Node) bool {
		if node.Type == "frontmatter" {
			return true
		}
		for index, child := range node.Children {
			if image, ok := child.Attrs.Core.(ImageAttrs); ok {
				if _, _, linked := imageLink(child); !linked {
					add(image.Title.Value())
				}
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
