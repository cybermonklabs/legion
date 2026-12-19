package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A real rendering can place an empty trailing child's start at its list's end. That child
// remains enclosed: the version's typed pass and ask strip must still address the next holders.
func TestAnEmptyTrailingChildKeepsTheFollowingTypedBlocksInTheirHolders(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("- One\n- Two\n\n:::ask{#after urgency=\"low\" multiple=\"false\" answer=\"Discard these words.\"}\nWhich?\n:::\n\n:::decision{#choice}\nWe chose Monday.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	list := tree.Children[0]
	last := list.Children[len(list.Children)-1]
	last.Children = append(last.Children, &pmdoc.Node{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("empty-last")}})
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	var boundary bool
	var listEnd int
	blocks := make([]model.ArtifactBlock, 0, len(offsets))
	for _, offset := range offsets {
		blocks = append(blocks, model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To})
		if offset.ID == list.ID() {
			listEnd = offset.To
		}
		if offset.ID == "empty-last" {
			boundary = offset.From == listEnd && offset.To == listEnd
			t.Logf("REAL-ENCLOSURE list-end=%d empty-child=%d:%d equal=%t markdown=%q", listEnd, offset.From, offset.To, boundary, markdown)
		}
	}
	if !boundary {
		t.Fatalf("the real render did not produce its empty trailing child at the list's end: %+v", offsets)
	}
	sparse := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{pmdoc.StandIn(0, 2), tree.Children[1], tree.Children[2]}}
	service := &Service{}
	typed, err := service.versionTree(context.Background(), "", markdown, blocks, sparse, offsets, nil)
	if err != nil {
		t.Errorf("the typed-block consumer misplaced a holder: %v", err)
	} else if typed.Children[1] != tree.Children[1] || typed.Children[2] != tree.Children[2] || typed.Children[0] != sparse.Children[0] {
		t.Error("the typed-block consumer changed the ask or decision's holder, or read the untouched list")
	}
	rendered := renderedTree{tree: sparse, markdown: markdown, offsets: offsets, layout: layout}
	stripped, err := service.strippedAskBlocks(context.Background(), nil, "", nil, rendered, renderedAskBlocks(offsets))
	if err != nil {
		t.Fatalf("the ask-strip consumer misplaced a holder: %v", err)
	}
	if len(stripped) != 1 || stripped[1] == nil || stripped[1].ID() != "after" {
		t.Fatalf("the ask-strip consumer changed holders %v, want the ask's holder at index 1 alone", stripped)
	}
	stored, err := spliceStrippedBlocks(rendered, stripped)
	if err != nil {
		t.Fatal(err)
	}
	expected := strippedTree(tree, stripped)
	want, err := documentMarkdown(expected)
	if err != nil {
		t.Fatal(err)
	}
	if stored.markdown != want {
		t.Fatalf("the ask-strip consumer stored %q, want the whole stripped rendering %q", stored.markdown, want)
	}
}
