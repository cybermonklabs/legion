package docs

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A room whose paragraphs end in a hard break - one Shift-Enter at the end of a paragraph and at
// the end of a tight list's first item, with nothing typed after either - settles into a version
// that holds the paragraphs' text without the breaks: no backslash, and the list as tight as it
// was (INFRA-4345 R23). The settlement renders the room's tree with no read-back
// (renderTreeWithOffsets), so the version is what the renderer writes. The edit also types words
// into both paragraphs, so the room renders otherwise than the version before it and the
// settlement writes a version at all.
func TestASettledRoomWhoseParagraphsEndInAHardBreakStoresThemWithoutIt(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Hello world\n\n- one\n- two\n")
	settleCurrentGeneration(t, service, artifactID)

	breakAfter := func(paragraph *pmdoc.Node, typed string) {
		paragraph.Children[len(paragraph.Children)-1].Text += typed
		paragraph.Children = append(paragraph.Children, &pmdoc.Node{Type: "hardbreak", Attrs: pmdoc.Attrs{"isInline": false}})
	}
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		if len(tree.Children) != 2 || tree.Children[0].Type != "paragraph" || tree.Children[1].Type != "bullet_list" {
			t.Fatalf("the room holds %d top-level blocks, want the paragraph and the list it was seeded with", len(tree.Children))
		}
		breakAfter(tree.Children[0], " again")
		breakAfter(tree.Children[1].Children[0].Children[0], " more")
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)

	if got, want := latestVersionMarkdown(t, service, artifactID), "Hello world again\n\n- one more\n- two\n"; got != want {
		t.Fatalf("the settled version holds %q, want %q: each hard break that ends its paragraph is stored as nothing", got, want)
	}
}
