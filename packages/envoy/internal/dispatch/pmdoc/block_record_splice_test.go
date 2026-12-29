package pmdoc

import (
	"reflect"
	"testing"
)

func TestMeasuredReadbackFollowsStructuralSplices(t *testing.T) {
	t.Parallel()
	definition := footnoteDefinition("n", paragraph("note"))
	for _, row := range []struct {
		name   string
		doc    *Node
		change func(*Node) blockChange
	}{
		{"leading mark becomes first", blocksAlone([]*Node{paragraph("intro"), paragraph("\ufeffkept"), paragraph("last")}), func(doc *Node) blockChange { return newBlockChanger(doc, "deleted", "first deleted").remove().done() }},
		{"leading mark stops being first", blocksAlone([]*Node{paragraph("\ufeffkept"), paragraph("last")}), func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "new first").insert(paragraph("intro")).done()
		}},
		{"definition text changes", blocksAlone([]*Node{paragraph("intro"), definition, paragraph("last")}), func(doc *Node) blockChange {
			return newBlockChanger(doc, "changed", "definition changed").keep(1).replace(footnoteDefinition("n", paragraph("longer note"))).done()
		}},
		{"duplicate definition inserted", blocksAlone([]*Node{paragraph("intro"), definition, paragraph("last")}), func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "duplicate inserted").keep(2).insert(footnoteDefinition("n", paragraph("another note"))).done()
		}},
		{"duplicate definition deleted", blocksAlone([]*Node{paragraph("intro"), definition, footnoteDefinition("n", paragraph("another note")), paragraph("last")}), func(doc *Node) blockChange {
			return newBlockChanger(doc, "deleted", "duplicate deleted").keep(2).remove().done()
		}},
		{"charged table deleted", blocksAlone([]*Node{paragraph("intro"), spliceSpanTable(), paragraph("last")}), func(doc *Node) blockChange {
			return newBlockChanger(doc, "deleted", "table deleted").keep(1).remove().done()
		}},
		{"charged table replaced", blocksAlone([]*Node{paragraph("intro"), spliceSpanTable(), paragraph("last")}), func(doc *Node) blockChange {
			return newBlockChanger(doc, "changed", "table replaced").keep(1).replace(spliceSpanTable()).done()
		}},
		{"charged table inserted", blocksAlone([]*Node{paragraph("intro"), paragraph("last")}), func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "table inserted").keep(1).insert(spliceSpanTable()).done()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			markdown, offsets, layout := measuredReadbackLayout(t, row.doc)
			change := row.change(row.doc)
			got, positions, next, ok, cause, _ := layout.AgentSplice(markdown, offsets, change.runs, func(index int) (*Node, error) { return change.next.Children[index], nil })
			if !ok {
				t.Fatalf("allowed structural change declined: %s", cause)
			}
			want, wholePositions, whole := measuredReadbackLayout(t, change.next)
			if got != want || !equalBlockOffsets(positions, wholePositions) || !sameSpliceStructure(next, whole) {
				t.Fatal("structural splice differs from its whole rendering")
			}
			if !next.BlocksMeasured() || !reflect.DeepEqual(next.measurements().totals, whole.measurements().totals) {
				t.Fatalf("spliced totals %+v, whole %+v", next.measurements(), whole.measurements())
			}
			for index := range next.ends {
				if !reflect.DeepEqual(next.measurements().at(index), whole.measurements().at(index)) {
					t.Fatalf("block %d: spliced record %+v, whole %+v", index, next.measurements().at(index), whole.measurements().at(index))
				}
			}
			_, _, _, measured := next.Measure(got)
			if whole := MeasureDocument(want); measured != whole {
				t.Fatalf("spliced size %+v, whole %+v", measured, whole)
			}
			compareBlockReadback(t, row.doc, change.next, change.runs)
		})
	}
}

func TestTouchedReadbackUsesTheCandidatesNarrowedVerbatimRule(t *testing.T) {
	t.Parallel()
	for _, row := range narrowedProbes() {
		t.Run(row.name, func(t *testing.T) {
			before := blocksAlone([]*Node{paragraph("intro"), row.block, paragraph("last")})
			markdown, offsets, layout := measuredReadbackLayout(t, before)
			after := replaceBlocks(before, map[int]*Node{2: paragraph("last edited")})
			runs := changedRuns(3, []int{2})
			_, _, next, ok, _, _ := layout.AgentSplice(markdown, offsets, runs, func(index int) (*Node, error) { return after.Children[index], nil })
			if ok == row.marks {
				t.Fatalf("spliced=%t, uncontained=%t", ok, row.marks)
			}
			if ok && !layout.WriteReadsBackWithLayout(next, WholeDocument(before), WholeDocument(after), runs) {
				t.Fatal("contained verbatim text forced the whole write verdict")
			}
			compareBlockReadback(t, before, after, runs)
		})
	}
}
