package pmdoc

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

func (a parityAnswer) renamed(names map[string]string, minted string) parityAnswer {
	count := 0
	for _, offset := range a.offsets {
		if _, named := names[offset.ID]; !named && strings.HasPrefix(offset.ID, minted+"-") {
			count++
			names[offset.ID] = fmt.Sprintf("%s#%d", minted, count)
		}
	}
	if len(names) == 0 {
		return a
	}
	ids := slices.SortedFunc(maps.Keys(names), func(left, right string) int {
		return len(right) - len(left)
	})
	pairs := make([]string, 0, 2*len(ids))
	for _, id := range ids {
		pairs = append(pairs, id, names[id])
	}
	replace := strings.NewReplacer(pairs...).Replace
	a.offsets = slices.Clone(a.offsets)
	for index := range a.offsets {
		if name, held := names[a.offsets[index].ID]; held {
			a.offsets[index].ID = name
		}
	}
	a.records = slices.Clone(a.records)
	for index := range a.records {
		a.records[index] = replace(a.records[index])
	}
	a.found, a.refusal, a.verdict, a.stored, a.markdown = replace(a.found), replace(a.refusal), replace(a.verdict), replace(a.stored), replace(a.markdown)
	a.totals = a.totals.clone()
	for index := range a.totals.Stored {
		reading := &a.totals.Stored[index]
		for at := range reading.Misreads {
			difference := &reading.Misreads[at]
			difference.ID, difference.Differs = replace(difference.ID), replace(difference.Differs)
		}
		for at := range reading.Spreads {
			reading.Spreads[at] = replace(reading.Spreads[at])
		}
	}
	return a
}

func TestParityDiagnosticsLeaveSharedRecordsUnchanged(t *testing.T) {
	t.Parallel()
	tree := blocksAlone([]*Node{paragraph("one"), paragraph("two")})
	markdown, offsets, layout := measuredReadbackLayout(t, tree)
	record := *layout.measurements().at(1)
	record.stored.block = 17
	layout.records.measured.Store(measuredLeaf([]measuredBlock{*layout.measurements().at(0), record}))
	wantMeasured := fmt.Sprintf("%+v", *layout.measurements().at(1))
	var measured parityAnswer
	parityLayoutOf(markdown, offsets, layout, &measured)
	if got := fmt.Sprintf("%+v", *layout.measurements().at(1)); got != wantMeasured {
		t.Fatalf("diagnostics changed a shared measured record: %s, want %s", got, wantMeasured)
	}
	_, _, partial, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	totals, held := layout.DocumentTotals()
	if !held {
		t.Fatal("the fixture has no complete totals")
	}
	partial = partial.WithDocumentTotals(totals)
	partial.partial.blocks[1] = record
	wantPartial := fmt.Sprintf("%+v", partial.partial.blocks[1])
	var carried parityAnswer
	parityLayoutOf(markdown, offsets, partial, &carried)
	if got := fmt.Sprintf("%+v", partial.partial.blocks[1]); got != wantPartial {
		t.Fatalf("diagnostics changed a retained partial record: %s, want %s", got, wantPartial)
	}
	record.stored.block = 0
	if measured.records[1] != fmt.Sprintf("%+v", record) || carried.records[1] != measured.records[1] {
		t.Fatal("the diagnostics did not normalize their own record copies")
	}
}
