package pmdoc

import "testing"

func TestWithoutImageLinksTakesTheLinksOffImagesAlone(t *testing.T) {
	t.Parallel()
	const markdown = "[![x](i.png \"t\")](https://u.com \"lt\") and ![y](j.png) and [text](https://v.com \"vt\")\n\n" +
		"> - [![](k.png)](dispatch://KEY-1)\n"
	const want = "![x](i.png \"t\") and ![y](j.png) and [text](https://v.com \"vt\")\n\n> - ![](k.png)\n"
	tree, err := ParseForWrite(markdown, nil)
	if err != nil {
		t.Fatal(err)
	}
	unlinked, links := WithoutImageLinks(tree)
	if got := mustRender(t, unlinked); got != want || links != 2 {
		t.Errorf("WithoutImageLinks takes %d links and leaves %q, want 2 and %q", links, got, want)
	}
	if got := mustRender(t, tree); got != markdown {
		t.Errorf("the tree it copies renders %q afterwards, want %q", got, markdown)
	}
	if again, links := WithoutImageLinks(unlinked); links != 0 || !again.Equal(unlinked) {
		t.Errorf("a second pass takes %d links, want none", links)
	}
}
