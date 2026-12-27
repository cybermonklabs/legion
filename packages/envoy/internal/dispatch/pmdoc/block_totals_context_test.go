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
