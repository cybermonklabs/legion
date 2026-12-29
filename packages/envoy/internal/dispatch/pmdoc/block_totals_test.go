package pmdoc

import (
	"errors"
	"reflect"
	"testing"
)

func TestCarriedTotalsEqualMeasuredBlocks(t *testing.T) {
	t.Parallel()
	tree, err := Parse("Intro.\n\n- [ ] Work\n- [x] Done\n\n| A | B |\n| --- | --- |\n| One | Two |\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	read := func(index int) (*Node, error) { return tree.Children[index], nil }
	owned, err := layout.Schema().MeasureOwnedTotals(layout, markdown, read)
	if err != nil {
		t.Fatal(err)
	}
	got, held := owned.DocumentTotals()
	if !held || got.Blocks != 3 || got.Tasks != 2 || got.Checked != 1 || len(owned.partial.blocks) != 0 {
		t.Fatalf("owned totals=%+v held=%t", got, held)
	}
	if err := layout.MeasureBlocks(markdown, read); err != nil {
		t.Fatal(err)
	}
	want, held := layout.DocumentTotals()
	if !held || !reflect.DeepEqual(got, want) {
		t.Fatalf("owned=%+v measured=%+v held=%t", got, want, held)
	}
	copy := owned.ForEdit()
	if err := copy.MeasureBlock(markdown, 0, tree.Children[0]); err != nil {
		t.Fatal(err)
	}
	if len(owned.partial.blocks) != 0 || len(copy.partial.blocks) != 1 {
		t.Fatal("one edit changed another rendering's measured blocks")
	}
	if _, err := owned.Schema().MeasureOwnedTotals(owned, markdown+"wrong", read); !errors.Is(err, ErrSchema) {
		t.Fatalf("wrong rendering=%v", err)
	}
}

func TestCarriedTotalsRefuseIncompleteCoverage(t *testing.T) {
	t.Parallel()
	tree, err := Parse("One.\n\nTwo.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	measured, err := layout.WithMeasuredTotals(markdown, func(index int) (*Node, error) { return tree.Children[index], nil })
	if err != nil {
		t.Fatal(err)
	}
	totals, held := measured.DocumentTotals()
	if !held {
		t.Fatal("fixture has no totals")
	}
	bad := totals.clone()
	bad.Blocks++
	if layout.WithDocumentTotals(bad).HoldsDocumentTotals() {
		t.Fatal("another rendering's block count was accepted")
	}
	bad = totals.clone()
	bad.Since = nil
	if layout.WithDocumentTotals(bad).HoldsDocumentTotals() {
		t.Fatal("totals without schema coverage were accepted")
	}
	bad = totals.clone()
	bad.Tasks = -1
	if layout.WithDocumentTotals(bad).HoldsDocumentTotals() {
		t.Fatal("negative stored counts were accepted")
	}
}
