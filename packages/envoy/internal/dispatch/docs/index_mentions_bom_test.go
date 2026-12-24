package docs

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The derived index must resolve a bare key after the whole text's mark, but not after a later
// block's content mark. Both layout and markdown scans keep the whole scan's offsets and code.
func TestADerivedMentionScanKeepsLaterLeadingContentMarks(t *testing.T) {
	t.Parallel()
	f := newEditIndexFixture(t)
	const body = "\ufeffCORE-1 opens the document.\n\n\ufeffCORE-2 is not a bare reference, but dispatch://CORE-1 is.\n\n~~~\nCORE-2 is in code.\n~~~\n\n\ufeff    dispatch://CORE-2 is prose.\n"
	tree, err := pmdoc.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	// The layout scan starts each block from the state measured records hold
	// (pmdoc.Layout.MentionsIn); a render measures none.
	if err := layout.MeasureBlocks(markdown, func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil }); err != nil {
		t.Fatal(err)
	}
	blocks := offsetBlocks(offsets)
	scan := make([]int, len(blocks))
	for index := range scan {
		scan[index] = index
	}
	read := scannedBlocks(markdown, blocks, scan)
	ctx := context.Background()
	writer := model.Actor{Kind: "user", ID: "alice"}
	reader := refs.NewReader(ctx, f.database.Pool, writer, "artifact", "", f.service.origins)
	want := reader.Mentions(markdown)
	for _, withLayout := range []bool{false, true} {
		reader := refs.NewReader(ctx, f.database.Pool, writer, "artifact", "", f.service.origins)
		got, ok := markdownMentions(reader, markdown, read.blocks)
		if withLayout {
			got, ok = layoutMentions(reader, layout, markdown, f.service.origins, read.blocks)
		}
		if !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("layout=%v: derived mentions %+v (%v), whole %+v", withLayout, got, ok, want)
		}
	}
}
