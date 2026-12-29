package pmdoc

import "strings"

const titleLineFeed = "&#10;"

// RawTitles is whether markdown, doc's rendering, holds the line feeds of its link and image titles as they are and
// not as references (renderDocument).
func RawTitles(doc *Node, markdown string) (bool, error) {
	if held, _ := titlesOverLines(doc); !held {
		return false, nil
	}
	held, certain := titlesOverLines(asWritten(doc))
	if !held {
		return false, nil
	}
	if len(markdown) > MaxDocumentBytes {
		return true, nil
	}
	holds := func(raw bool) bool {
		return certain != "" && (strings.Contains(markdown, titleSuffix(certain, false, raw)) || strings.Contains(markdown, titleSuffix(certain, true, raw)))
	}
	referenced, raw := holds(false), holds(true)
	if referenced != raw {
		return raw, nil
	}
	// Another part of the document can hold a title's words, so they alone do not tell.
	r, err := renderTitles(doc, maxSpanCells, false, false, false)
	if err != nil {
		return false, err
	}
	return r.b.Len() > MaxDocumentBytes, nil
}

// WithRawTitles is markdown, doc's rendering, with each line feed of a title as it is.
func WithRawTitles(doc *Node, markdown string) (string, error) {
	if held, _ := titlesOverLines(doc); !held {
		return markdown, nil
	}
	r, err := renderBeside(doc, maxSpanCells, true)
	if err != nil {
		return "", err
	}
	return r.b.String(), nil
}

// titlesOverLines is whether a link or an image of doc has a title that holds a line feed, and the first such title
// that is certain to be written. A text under two links can be written as its address alone, without the title of
// either. A linked image is left out: its titles are written with references wherever it keeps its link. Front matter
// is written without marks.
func titlesOverLines(doc *Node) (held bool, certain string) {
	Walk(doc, func(node *Node) bool {
		if node.Type == "frontmatter" {
			return true
		}
		for _, child := range node.Children {
			title, links := "", 0
			for _, mark := range child.Marks {
				if mark.Type == "link" {
					title = attrsOf[LinkAttrs](mark.Attrs.Core).Title.Value()
					held = held || strings.Contains(title, "\n")
					links++
				}
			}
			if image, ok := child.Attrs.Core.(ImageAttrs); ok {
				if _, _, linked := imageLink(child); linked {
					links = 0
				} else if strings.Contains(image.Title.Value(), "\n") {
					title, links = image.Title.Value(), 1
				}
			}
			if links == 1 && strings.Contains(title, "\n") {
				held, certain = true, title
				return false
			}
		}
		return true
	})
	return held, certain
}
