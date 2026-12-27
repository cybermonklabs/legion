package pmdoc

import (
	"errors"
	"reflect"
	"testing"
)

func TestOwnedTotalsMatchWholeContextWithoutRetainingBlocks(t *testing.T) {
	t.Parallel()
	schema := CurrentSchemaContext()
	tree, err := schema.ParseRendering("Intro.\n\n- [ ] Work\n\n| A | B |\n| --- | --- |\n| One | Two |\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := schema.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	read := func(index int) (*Node, error) { return tree.Children[index], nil }
	var owned *Layout
	whole, blocks, _ := RenderActivityForTest(func() {
		owned, err = schema.MeasureOwnedTotals(layout, markdown, read)
	})
	if err != nil {
		t.Fatal(err)
	}
	if whole != 0 || blocks != 0 {
		t.Fatalf("owned totals rendered again: whole=%d blocks=%d", whole, blocks)
	}
	if len(owned.partial.blocks) != 0 || layout.HoldsDocumentTotals() {
		t.Fatal("the owned load retained block measurements or mutated its source layout")
	}
	got, gotHeld := owned.DocumentTotals()
	if err := layout.MeasureBlocks(markdown, read); err != nil {
		t.Fatal(err)
	}
	want, wantHeld := layout.DocumentTotals()
	if !gotHeld || !wantHeld || !reflect.DeepEqual(got, want) || got.Tasks != 1 {
		t.Fatalf("owned totals=%+v; whole-context totals=%+v", got, want)
	}
	if _, err := schema.MeasureOwnedTotals(owned, markdown+"wrong", read); !errors.Is(err, ErrSchema) {
		t.Fatalf("wrong rendering=%v, want schema refusal", err)
	}
	other := schemaContextFixture(t)
	for index := range other.Types {
		if other.Types[index].Name == "callout" {
			other.Types[index].Content = BlockContentParagraphs
		}
	}
	if _, err := compileContextFixture(t, other).MeasureOwnedTotals(owned, markdown, read); !errors.Is(err, ErrSchema) {
		t.Fatalf("wrong measured context=%v, want schema refusal", err)
	}
}

func TestOwnedPaddedTotalsRenderOnlyPaddedHolders(t *testing.T) {
	t.Parallel()
	schema := CurrentSchemaContext()
	tree, err := schema.ParseRendering("Intro.\n\n| A | B |\n| --- | --- |\n| One | Two |\n\nTail.\n")
	if err != nil {
		t.Fatal(err)
	}
	table := tree.Children[1]
	table.Children[1].Children = table.Children[1].Children[:1]
	markdown, _, layout, err := schema.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	_, wantBlocks, _ := RenderActivityForTest(func() {
		schema.manifest.blockPaddingCounts(table)
	})
	if wantBlocks == 0 {
		t.Fatal("the fixture has no padded-holder rendering")
	}
	read := func(index int) (*Node, error) { return tree.Children[index], nil }
	var owned *Layout
	whole, blocks, _ := RenderActivityForTest(func() {
		owned, err = schema.MeasureOwnedTotals(layout, markdown, read)
	})
	if err != nil || whole != 0 || blocks != wantBlocks {
		t.Fatalf("owned padding measurement: whole=%d blocks=%d, want only %d padded-holder blocks; error=%v", whole, blocks, wantBlocks, err)
	}
	got, held := owned.DocumentTotals()
	if err := layout.MeasureBlocks(markdown, read); err != nil {
		t.Fatal(err)
	}
	want, _ := layout.DocumentTotals()
	if !held || !reflect.DeepEqual(got, want) || got.ReadWritten == 0 {
		t.Fatalf("owned padded totals=%+v, want full exact %+v", got, want)
	}
}

//nolint:paralleltest // It installs one process-wide source context before deriving the candidate.
func TestSchemaTotalsRefreshRecomputesPaddingRefusal(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	wide := schemaContextFixture(t)
	if err := Install(wide); err != nil {
		t.Fatal(err)
	}
	tree, err := Parse(":::callout{#box}\n| A | B |\n| --- | --- |\n| One | Two |\n:::\n\nUnrelated.\n")
	if err != nil {
		t.Fatal(err)
	}
	table := tree.Children[0].Children[0]
	table.Children[1].Children = table.Children[1].Children[:1]
	markdown, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	read := func(index int) (*Node, error) { return tree.Children[index], nil }
	if err := layout.MeasureBlocks(markdown, read); err != nil {
		t.Fatal(err)
	}
	old, _ := layout.DocumentTotals()
	unmeasured := *layout
	unmeasured.records = &layoutRecords{}
	partial := unmeasured.WithDocumentTotals(old)
	_, wantBlocks, _ := RenderActivityForTest(func() {
		CurrentSchemaContext().manifest.blockPaddingCounts(asWritten(tree.Children[0]))
	})
	if wantBlocks == 0 {
		t.Fatal("the fixture has no padded-holder rendering")
	}
	var unchanged *Layout
	whole, blocks, _ := RenderActivityForTest(func() {
		unchanged, err = CurrentSchemaContext().RefreshLayoutForSchema(partial, markdown, read)
	})
	if err != nil || whole != 0 || blocks != wantBlocks {
		t.Fatalf("valid candidate measured whole=%d blocks=%d, want only %d padded-holder blocks; error=%v", whole, blocks, wantBlocks, err)
	}
	if got, held := unchanged.DocumentTotals(); !held || !reflect.DeepEqual(got, old) {
		t.Fatalf("valid padded candidate changed renderer padding: %+v, want %+v", got, old)
	}
	for index := range wide.Types {
		if wide.Types[index].Name == "callout" {
			wide.Types[index].Content = BlockContentParagraphs
		}
	}
	candidate := compileContextFixture(t, wide)
	var spanless, writtenPadding int
	_, wantBlocks, _ = RenderActivityForTest(func() {
		spanless, writtenPadding = candidate.manifest.blockPaddingCounts(asWritten(tree.Children[0]))
	})
	if spanless != -1 || writtenPadding != -1 {
		t.Fatalf("the tightened padded holder rendered: spanless=%d written=%d", spanless, writtenPadding)
	}
	var refreshed *Layout
	whole, blocks, _ = RenderActivityForTest(func() {
		refreshed, err = candidate.RefreshLayoutForSchema(partial, markdown, read)
	})
	if err != nil {
		t.Fatal(err)
	}
	if whole != 0 || blocks != wantBlocks {
		t.Fatalf("candidate measured whole=%d blocks=%d, want only %d padded-holder blocks", whole, blocks, wantBlocks)
	}
	got, held := refreshed.DocumentTotals()
	full := *layout
	candidate.recordTaskIDs(&full, markdown)
	written := make([]*Node, len(tree.Children))
	for index, block := range tree.Children {
		written[index] = asWritten(block)
	}
	full.records = heldRecords(full.measureRecords(written, markdown))
	want, _ := full.DocumentTotals()
	if !held || !reflect.DeepEqual(got, want) || got.NotReadingBack != 1 || got.Unrenderable != 1 || old.Unrenderable != 0 {
		t.Fatalf("candidate partial=%+v; exact whole-current-context=%+v; old=%+v", got, want, old)
	}
}
