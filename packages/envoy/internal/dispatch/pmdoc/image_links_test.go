package pmdoc

import "testing"

func TestWithoutImageLinksTakesTheLinksOffImagesAlone(t *testing.T) {
	t.Parallel()
	const markdown = "[![x](i.png \"t\")](https://u.com \"lt\") and ![y](j.png) and [text](https://v.com \"vt\")\n\n" +
		"> - [![](k.png)](dispatch://KEY-1)\n"
	const want = "![x](i.png \"t\") and ![y](j.png) and [text](https://v.com \"vt\")\n\n> - ![](k.png)\n"
	tree := recorded(t, markdown)
	unlinked, links := WithoutImageLinks(tree)
	if !unlinked.Equal(recorded(t, want)) || links != 2 {
		t.Errorf("WithoutImageLinks takes %d links and leaves\n%s\nwant 2 and the blocks of %q", links, described(unlinked), want)
	}
	if !tree.Equal(recorded(t, markdown)) {
		t.Errorf("the tree it copies holds afterwards\n%s\nwant the blocks of %q", described(tree), markdown)
	}
	if again, links := WithoutImageLinks(unlinked); links != 0 || !again.Equal(unlinked) {
		t.Errorf("a second pass takes %d links, want none", links)
	}
}
