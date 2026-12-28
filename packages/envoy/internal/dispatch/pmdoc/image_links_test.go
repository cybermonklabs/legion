package pmdoc

import (
	"strings"
	"testing"
)

func TestImageLinksOfCountsWhatTheLinksAddToTheRendering(t *testing.T) {
	t.Parallel()
	const (
		linked = "[![x](i.png)](https://u.com)"
		titled = "[![x](i.png \"t\")](<https://u.com/a b> \"c&#10;&#10;d\\\"\")"
		broken = "[![x](i.png \"a&#10;b\")](https://u.com)"
	)
	for _, test := range []struct {
		name, inline      string
		links             int
		elementsOnOneLine bool
	}{
		{"a link", linked, 1, true},
		{"a link and an image with titles", titled, 1, true},
		{"an image title holding a line feed", broken, 1, false},
		{"a pipe in the address and the link title", "[![x](i.png)](https://u.com/a\\|b \"c \\| d\")", 1, true},
		{"after text ending in !", "Wow\\!" + linked, 1, true},
		{"after bold text ending in !", "**Wow!**" + linked, 1, true},
		{"after code ending in !", "`Wow!`" + linked, 1, true},
		{"two side by side", linked + titled, 2, true},
		{"beside an unlinked image", linked + "![y](j.png)", 1, true},
		{"no linked image", "![x](i.png) and [text](https://u.com)", 0, true},
	} {
		for _, block := range []struct {
			name, template string
			oneLine        bool
		}{
			{"a paragraph", "X\n", false},
			{"a heading", "## X\n", true},
			{"a list item", "- X\n", false},
			{"a table cell", "| h |\n| --- |\n| X |\n", true},
		} {
			t.Run(test.name+" in "+block.name, func(t *testing.T) {
				tree, err := ParseForWrite(strings.Replace(block.template, "X", test.inline, 1), nil)
				if err != nil {
					t.Fatal(err)
				}
				with, err := Render(tree)
				if err != nil {
					t.Fatal(err)
				}
				without, err := Render(WithoutImageLinks(tree))
				if err != nil {
					t.Fatal(err)
				}
				links := ImageLinksOf(tree)
				if links.Count != test.links {
					t.Errorf("%q holds %d links, want %d", with, links.Count, test.links)
				}
				if got := len(with) - len(without); got != links.Bytes {
					t.Errorf("the links add %d bytes to %q, over %q, and ImageLinksOf counts %d", got, with, without, links.Bytes)
				}
				got := MeasureDocument(with).Elements - MeasureDocument(without).Elements
				if exact := test.elementsOnOneLine || !block.oneLine; exact && got != links.Elements || !exact && got >= links.Elements {
					t.Errorf("the links add %d elements to %q, over %q, and ImageLinksOf counts %d", got, with, without, links.Elements)
				}
				if again := ImageLinksOf(WithoutImageLinks(tree)); again != (ImageLinks{}) {
					t.Errorf("WithoutImageLinks leaves %+v of %q", again, with)
				}
			})
		}
	}
}
