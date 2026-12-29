package pmdoc

import (
	"fmt"
	"strings"
	"testing"
)

func TestATitlesLineFeedReadsBackInEveryBlock(t *testing.T) {
	t.Parallel()
	var texts, titles []string
	for _, place := range []string{"%s\n", "# %s\n", "| h |\n| --- |\n| %s |\n", "- %s\n", "> %s\n"} {
		for _, shape := range []string{`[x](https://u.test "%s")`, `![x](https://u.test "%s")`} {
			for _, title := range []string{"a\nb", "a\n\nb", "a\n# b"} {
				written := strings.ReplaceAll(title, "\n", "&#10;")
				texts, titles = append(texts, fmt.Sprintf(place, fmt.Sprintf(shape, written))), append(titles, title)
			}
		}
	}
	for index, doc := range parseAsTheEngine(t, texts) {
		if doc == nil {
			continue
		}
		text := texts[index]
		if held := titleOf(doc); held != titles[index] {
			t.Errorf("%q reads with the title %q, want %q", text, held, titles[index])
		}
		if rendered := mustRender(t, doc); rendered != text {
			t.Errorf("Render() = %q, want %q", rendered, text)
		}
		if _, err := ParseForWrite(text, nil); err != nil {
			t.Errorf("an upload of %q is refused: %v", text, err)
		}
	}
}

func titleOf(doc *Node) (title string) {
	Walk(doc, func(node *Node) bool {
		if image, ok := node.Attrs.Core.(ImageAttrs); ok {
			title = image.Title.Value()
		}
		for _, mark := range node.Marks {
			if link, ok := mark.Attrs.Core.(LinkAttrs); ok {
				title = link.Title.Value()
			}
		}
		return title == ""
	})
	return title
}
