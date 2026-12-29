package pmdoc

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func partialReadbackLayout(t *testing.T, tree *Node) (string, []BlockOffset, *Layout) {
	t.Helper()
	markdown, offsets, measured := measuredReadbackLayout(t, tree)
	totals, ok := measured.DocumentTotals()
	if !ok {
		t.Fatal("whole rendering has no complete totals")
	}
	_, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	layout = layout.WithDocumentTotals(totals)
	if !layout.HoldsDocumentTotals() {
		t.Fatal("fixture did not retain totals")
	}
	return markdown, offsets, layout
}

func TestPartialReadbackUsesOnlyMeasuredChangedBlocks(t *testing.T) {
	t.Parallel()
	before := blocksAlone([]*Node{paragraph("one"), paragraph("two"), paragraph("three")})
	markdown, offsets, from := partialReadbackLayout(t, before)
	if err := from.MeasureBlock(markdown, 1, before.Children[1]); err != nil {
		t.Fatal(err)
	}
	after := replaceBlocks(before, map[int]*Node{1: paragraph("edited")})
	runs := changedRuns(3, []int{1})
	spliced, _, next, ok, cause, _ := from.AgentSplice(markdown, offsets, runs, func(index int) (*Node, error) {
		if index != 1 {
			t.Fatalf("read untouched block %d", index)
		}
		return after.Children[index], nil
	})
	if !ok || !next.HoldsDocumentTotals() {
		t.Fatalf("splice kept no totals: ok=%t cause=%q", ok, cause)
	}
	if !from.WriteReadsBackWithLayout(next, WholeDocument(before), WholeDocument(after), runs) {
		t.Fatal("ordinary edit did not take the partial write verdict")
	}
	if reads, decided := from.ReadsBackFromBlocks(before, after, runs); !decided || !reads {
		t.Fatalf("partial parse reads=%t decided=%t", reads, decided)
	}
	if got, cause := next.StoredVerdictFromBlocks(from, WholeDocument(before), WholeDocument(after)); cause != "" || got.Refusal != nil {
		t.Fatalf("partial stored verdict %+v cause=%q", got, cause)
	}
	_, _, whole := measuredReadbackLayout(t, after)
	got, held := next.DocumentTotals()
	want, _ := whole.DocumentTotals()
	if !held || !reflect.DeepEqual(got, want) {
		t.Fatalf("spliced totals %+v held=%t, whole %+v", got, held, want)
	}
	if tasks, held := next.TasksRecorded(); !held || tasks != CountTasks(after) {
		t.Fatalf("tasks %+v held=%t", tasks, held)
	}
	_, _, _, size := next.Measure(spliced)
	if want := MeasureDocument(spliced); size != want {
		t.Fatalf("size %+v, whole %+v", size, want)
	}
	if len(from.partial.blocks) != 1 || len(next.partial.blocks) != 1 {
		t.Fatal("partial splice measured an untouched block")
	}
}

func TestPartialSpliceSubtractsOldBytesAndRerenderedMarkers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		tree   *Node
		change func(*Node) blockChange
	}{
		{"changed block", blocksAlone([]*Node{paragraph("one"), paragraph("two"), paragraph("three")}), func(doc *Node) blockChange {
			return newBlockChanger(doc, "changed", "replace").keep(1).replace(paragraph("edited")).done()
		}},
		{"deleted table", blocksAlone([]*Node{paragraph("one"), spliceSpanTable(), paragraph("three")}), func(doc *Node) blockChange { return newBlockChanger(doc, "deleted", "delete").keep(1).remove().done() }},
		{"marker rerender", blocksAlone([]*Node{bulletList(false, listItem(false, paragraph("one"))), paragraph("between"), bulletList(false, listItem(false, paragraph("two")))}), func(doc *Node) blockChange {
			return newBlockChanger(doc, "changed", "empty").keep(1).replace(paragraph("")).done()
		}},
		{"new first", blocksAlone([]*Node{paragraph("intro"), paragraph("\ufeffkept"), paragraph("last")}), func(doc *Node) blockChange { return newBlockChanger(doc, "deleted", "first").remove().done() }},
		{"old first", blocksAlone([]*Node{paragraph("\ufeffkept"), paragraph("last")}), func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "first").insert(paragraph("intro")).done()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			markdown, offsets, from := partialReadbackLayout(t, row.tree)
			change := row.change(row.tree)
			got, _, next, ok, _, _ := from.AgentSplice(markdown, offsets, change.runs, func(index int) (*Node, error) { return change.next.Children[index], nil })
			if !ok || !next.HoldsDocumentTotals() {
				t.Fatal("allowed splice dropped the totals")
			}
			wantMarkdown, _, whole := measuredReadbackLayout(t, change.next)
			want, _ := whole.DocumentTotals()
			counts, held := next.DocumentTotals()
			if got != wantMarkdown || !held || !reflect.DeepEqual(counts, want) {
				t.Fatalf("splice %q totals %+v held=%t, whole %q %+v", got, counts, held, wantMarkdown, want)
			}
			if len(from.partial.blocks) != 0 {
				t.Fatal("room splice changed the source's partial records")
			}
			for index, record := range next.partial.blocks {
				wantRecord := *whole.measurements().at(index)
				record.stored.block, wantRecord.stored.block = 0, 0
				if !reflect.DeepEqual(record, wantRecord) {
					t.Fatalf("block %d: spliced %+v, whole %+v", index, record, wantRecord)
				}
			}
		})
	}
}

func TestPartialStoredReadbackKeepsStampedAndStaleSpreadVerdicts(t *testing.T) {
	t.Parallel()
	before, err := Parse("- one\n- two\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	item := before.Children[0].Children[1]
	setListSpread(item, Some(true))
	EnsureBlockIDs(before)
	previous, _, from := partialReadbackLayout(t, before)
	for index := range before.Children {
		if err := from.MeasureBlock(previous, index, before.Children[index]); err != nil {
			t.Fatal(err)
		}
	}
	stamped, err := from.WithStampedStoredIDs(previous, WholeDocument(before), []int{0})
	if err != nil {
		t.Fatal(err)
	}
	after := documentAdding(before, paragraph("new"))
	markdown, _, now := partialReadbackLayout(t, after)
	for index := range after.Children {
		if err := now.MeasureBlock(markdown, index, after.Children[index]); err != nil {
			t.Fatal(err)
		}
	}
	want, err := RefuseMisreadStored(before, previous, after, markdown)
	if err != nil || want.Refusal != nil || len(want.Excused) == 0 {
		t.Fatalf("whole fixture verdict %+v, %v", want, err)
	}
	got, cause := now.StoredVerdictFromBlocks(stamped, WholeDocument(before), WholeDocument(after))
	if cause != "" || got.Refusal != nil || !slices.Equal(got.Excused, want.Excused) {
		t.Fatalf("partial %+v cause=%q, whole %+v", got, cause, want)
	}
	fresh := cloneNode(after)
	fresh.Children[0].Children[1].SetID("new-item")
	_, _, changed := partialReadbackLayout(t, fresh)
	if err := changed.MeasureBlock(markdown, 0, fresh.Children[0]); err != nil {
		t.Fatal(err)
	}
	if _, cause := changed.StoredVerdictFromBlocks(stamped, WholeDocument(before), WholeDocument(fresh)); cause == "" {
		t.Fatal("new identity excused the old spread difference")
	}
	if fmt.Sprint(from.records.stamped) != "map[]" {
		t.Fatal("stamping changed the prior layout")
	}
}

func TestPartialStoredReadbackIncludesUnreadCarriedAttribute(t *testing.T) {
	t.Parallel()
	before := blocksAlone([]*Node{paragraph("kept"), paragraph("edited"), paragraph("last")})
	before.Children[0].Attrs.carried = carriedAttrs{"futureAnnotation": "editor value"}
	EnsureBlockIDs(before)
	previous, offsets, from := partialReadbackLayout(t, before)
	if err := from.MeasureBlock(previous, 1, before.Children[1]); err != nil {
		t.Fatal(err)
	}
	after := replaceBlocks(before, map[int]*Node{1: paragraph("changed")})
	runs := changedRuns(3, []int{1})
	markdown, _, now, ok, cause, _ := from.AgentSplice(previous, offsets, runs, func(index int) (*Node, error) {
		if index != 1 {
			t.Fatalf("read kept attribute block %d", index)
		}
		return after.Children[index], nil
	})
	if !ok || !now.HoldsDocumentTotals() {
		t.Fatalf("splice=%t cause=%q", ok, cause)
	}
	want, err := RefuseMisreadStored(before, previous, after, markdown)
	if err != nil || want.Refusal != nil || len(want.Excused) != 1 || want.Excused[0].Block != before.Children[0].ID() {
		t.Fatalf("whole fixture verdict %+v, %v", want, err)
	}
	got, cause := now.StoredVerdictFromBlocks(from, WholeDocument(before), WholeDocument(after))
	if cause != "" || got.Refusal != nil || !slices.Equal(got.Excused, want.Excused) {
		t.Fatalf("partial %+v cause=%q, whole %+v", got, cause, want)
	}
	if len(from.partial.blocks) != 1 || len(now.partial.blocks) != 1 {
		t.Fatal("stored verdict measured a kept block")
	}
}

func TestPartialSpliceCarriesStampedUnreadMisreadIdentity(t *testing.T) {
	t.Parallel()
	before := blocksAlone([]*Node{paragraph("kept"), paragraph("edited")})
	before.Children[0].Attrs.carried = carriedAttrs{"futureAnnotation": "editor value"}
	previous, offsets, from := partialReadbackLayout(t, before)
	EnsureBlockIDs(before)
	stamped, err := from.WithStampedStoredIDs(previous, WholeDocument(before), []int{0})
	if err != nil {
		t.Fatal(err)
	}
	if err := stamped.MeasureBlock(previous, 1, before.Children[1]); err != nil {
		t.Fatal(err)
	}
	after := replaceBlocks(before, map[int]*Node{1: paragraph("changed")})
	markdown, _, now, ok, cause, _ := stamped.AgentSplice(previous, offsets, changedRuns(2, []int{1}), func(index int) (*Node, error) {
		if index != 1 {
			t.Fatalf("read stamped kept block %d", index)
		}
		return after.Children[index], nil
	})
	if !ok || !now.HoldsDocumentTotals() {
		t.Fatalf("splice=%t cause=%q", ok, cause)
	}
	want, err := RefuseMisreadStored(before, previous, after, markdown)
	if err != nil || want.Refusal != nil || len(want.Excused) != 1 {
		t.Fatalf("whole fixture verdict %+v, %v", want, err)
	}
	got, cause := now.StoredVerdictFromBlocks(stamped, WholeDocument(before), WholeDocument(after))
	if cause != "" || got.Refusal != nil || !slices.Equal(got.Excused, want.Excused) {
		t.Fatalf("partial %+v cause=%q, whole %+v", got, cause, want)
	}
	if len(from.records.stamped) != 0 {
		t.Fatal("stamping changed the prior layout")
	}
}

func TestPartialAgreementNormalizesChangedListLikeWhole(t *testing.T) {
	t.Parallel()
	before, err := Parse("- one\n- two\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	EnsureBlockIDs(before)
	markdown, _, from := partialReadbackLayout(t, before)
	if err := from.MeasureBlock(markdown, 0, before.Children[0]); err != nil {
		t.Fatal(err)
	}
	after := cloneNode(before)
	item := after.Children[0].Children[1]
	item.Children[0].Children[0].Text = "changed"
	setListSpread(item, Some(true))
	want := AgreeWithReadBack(before, after, 0, 0, false)
	if want.Equal(after) {
		t.Fatal("the fixture needs spread normalization")
	}
	got, decided := from.AgreeWithReadBackFromBlocks(WholeDocument(before), WholeDocument(after), 0, 0, false)
	if !decided {
		t.Fatal("the partial layout needed whole agreement")
	}
	whole, err := got.Whole()
	if err != nil || !whole.Equal(want) {
		t.Fatalf("partial agreement differs: err=%v got=%+v want=%+v", err, whole, want)
	}
	at, decided := from.agreeWithReadBackAt(before, after, [2]*Node{after.Children[0]})
	if !decided || !at.Equal(want) {
		t.Fatal("the partial targeted agreement lost spread normalization")
	}
	if len(from.partial.blocks) != 1 {
		t.Fatal("agreement measured an untouched block")
	}
}
