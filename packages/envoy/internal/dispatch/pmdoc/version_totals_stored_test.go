package pmdoc

import (
	"reflect"
	"testing"
)

func TestVersionTotalsDeltaKeepsAndRemovesStoredExceptions(t *testing.T) {
	t.Parallel()
	before, err := Parse("First.\n\nAnnotated.\n\nLast.\n")
	if err != nil {
		t.Fatal(err)
	}
	ensureBlockIDs(before, counterBlockIDs())
	before.Children[1].Attrs.carried = carriedAttrs{"futureAnnotation": "editor value"}
	oldMarkdown, _, oldLayout := measuredReadbackLayout(t, before)
	oldTotals, held := oldLayout.DocumentTotals()
	if !held || len(oldTotals.Stored) != 1 {
		t.Fatal("fixture lost stored exception facts")
	}
	version, held := oldLayout.VersionBlocks(oldMarkdown)
	if !held {
		t.Fatal("fixture has no version blocks")
	}
	for _, row := range []struct {
		name  string
		after *Node
		runs  []BlockRun
	}{
		{"kept exception shifts right", &Node{Type: "doc", Children: append([]*Node{paragraph("Inserted.")}, before.Children...)}, []BlockRun{{Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 3}}},
		{"removed exception", &Node{Type: "doc", Children: []*Node{before.Children[0], before.Children[2]}}, []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}}},
		{"replacement at colliding ordinal", &Node{Type: "doc", Children: []*Node{paragraph("Inserted."), before.Children[0], paragraph("Replacement."), before.Children[2]}}, []BlockRun{{Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}, {Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 1}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			markdown, _, layout, err := RenderWithLayout(row.after)
			if err != nil {
				t.Fatal(err)
			}
			read := func(index int) (*Node, error) { return row.after.Children[index], nil }
			derived, cause := layout.WithTotalsSince(markdown, read, version, oldTotals, row.runs, func(ordinal int) (string, bool) {
				from, length := version.Cut(ordinal)
				return oldMarkdown[from : from+length], true
			})
			if cause != "" {
				t.Fatalf("delta declined: %s", cause)
			}
			_, _, fresh := measuredReadbackLayout(t, row.after)
			want, ok := fresh.DocumentTotals()
			got, held := derived.DocumentTotals()
			if !ok || !held || !reflect.DeepEqual(got, want) {
				t.Fatalf("derived=%+v fresh=%+v", got, want)
			}
			if !reflect.DeepEqual(oldTotals.Stored[0].Misreads, oldLayout.measurements().at(1).stored.reading().Misreads) {
				t.Fatal("delta mutated its stored source")
			}
		})
	}
}

func TestVersionTotalsDeltaSubtractsOriginalSpanTableMeasure(t *testing.T) {
	t.Parallel()
	before := blocksAlone([]*Node{paragraph("First."), spliceSpanTable(), paragraph("Last.")})
	oldMarkdown, _, oldLayout := measuredReadbackLayout(t, before)
	oldTotals, held := oldLayout.DocumentTotals()
	if !held || oldTotals.ReadSpanless != 1 || len(oldTotals.Stored) != 1 || oldTotals.Stored[0].Measure == nil {
		t.Fatalf("original colspan measure is missing: held=%t totals=%+v", held, oldTotals)
	}
	version, held := oldLayout.VersionBlocks(oldMarkdown)
	if !held {
		t.Fatal("fixture has no version blocks")
	}
	for _, row := range []struct {
		name  string
		after *Node
		runs  []BlockRun
	}{
		{"deleted colspan", blocksAlone([]*Node{before.Children[0], before.Children[2]}), []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}}},
		{"replaced colspan", blocksAlone([]*Node{before.Children[0], paragraph("Replacement."), before.Children[2]}), []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 1}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			markdown, _, layout, err := RenderWithLayout(row.after)
			if err != nil {
				t.Fatal(err)
			}
			old := func(ordinal int) (string, bool) {
				if ordinal != 1 {
					t.Fatalf("delta reread untouched stored block %d", ordinal)
				}
				from, length := version.Cut(ordinal)
				return oldMarkdown[from : from+length], true
			}
			read := func(index int) (*Node, error) { return row.after.Children[index], nil }
			derived, cause := layout.WithTotalsSince(markdown, read, version, oldTotals, row.runs, old)
			if cause != "" {
				t.Fatalf("delta declined: %s", cause)
			}
			got, held := derived.DocumentTotals()
			if !held || got.ReadSpanless != 0 || got.ReadWritten != 0 || len(got.Stored) != 0 {
				t.Fatalf("delta kept the removed colspan's measurements: held=%t totals=%+v", held, got)
			}
			_, _, fresh := measuredReadbackLayout(t, row.after)
			want, held := fresh.DocumentTotals()
			if !held || !reflect.DeepEqual(got, want) {
				t.Fatalf("derived=%+v; fresh=%+v", got, want)
			}
			incomplete := oldTotals.clone()
			incomplete.Stored[0].Measure = nil
			if _, cause := layout.WithTotalsSince(markdown, read, version, incomplete, row.runs, old); cause == "" {
				t.Fatal("delta accepted an old exceptional reading without its original measure")
			}
			if oldTotals.Stored[0].Measure.Spanless != 1 {
				t.Fatal("delta mutated the original stored measure")
			}
		})
	}
}
