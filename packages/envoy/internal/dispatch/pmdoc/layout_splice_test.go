package pmdoc

import (
	"reflect"
	"testing"
)

// spliceRow is one change an agent edit's splice takes or declines: the document before it, the
// change, and the cause the splice declines it with, "" where it takes it.
type spliceRow struct {
	name   string
	before *Node
	change blockChange
	cause  string
}

// agentSpliceRows are the changes the splice takes - a kept block starting with U+FEFF that moves
// into or out of the first place, a deleted table whose spans charged cells, a table whose spans
// charge more cells than the budget leaves beside its old charge moved earlier, and a repeated
// footnote label added or deleted - and the two documents R1 lists whose every edit renders whole,
// with the cause each such render records.
func agentSpliceRows(t *testing.T) []spliceRow {
	t.Helper()
	var rows []spliceRow
	add := func(name string, before *Node, change blockChange, cause string) {
		rows = append(rows, spliceRow{name: name, before: before, change: change, cause: cause})
	}

	markedSecond := identified(document(paragraph("First."), paragraph("\ufeffSecond."), paragraph("Third.")))
	add("a kept block starting with U+FEFF that becomes the first block", markedSecond,
		newBlockChanger(markedSecond, "deleted", "the first block deleted").remove().keep(2).done(), "")
	markedFirst := identified(document(paragraph("\ufeffFirst."), paragraph("Second.")))
	add("a kept block starting with U+FEFF that stops being the first block", markedFirst,
		newBlockChanger(markedFirst, "inserted", "a paragraph inserted first").insert(paragraph("New.")).keep(2).done(), "")

	charged := identified(document(paragraph("First paragraph."), spannedTable(2, 1, 1, "spans"), paragraph("Last paragraph.")))
	add("a deleted table whose spans charged cells", charged,
		newBlockChanger(charged, "deleted", "the table deleted").keep(1).remove().keep(1).done(), "")
	// The table's spans charge 59,999 cells (999 beside the spanning cell and 1,000 in each of the
	// 59 rows under it), so the budget less that charge leaves 40,001 for the table moved.
	wide := spannedTable(1000, 60, 60, "spans")
	movable := identified(document(paragraph("P."), paragraph("Q."), paragraph("S."), wide, paragraph("R.")))
	add("a table charging 59,999 cells moved two blocks earlier", movable,
		newBlockChanger(movable, "moved", "the table moved before Q").keep(1).insert(wide).keep(2).remove().keep(1).done(), "")

	defined := identified(parsedTree(t, "Text[^a] here.\n\n[^a]: One.\n\nLast.\n"))
	repeated := parsedTree(t, "[^a]: Two.\n").Children[0]
	add("a definition repeating an existing label in the same spelling added", defined,
		newBlockChanger(defined, "inserted", "a second definition of a").keep(2).insert(repeated).keep(1).done(), "")
	twice := identified(parsedTree(t, "Text[^a] here.\n\n[^a]: One.\n\n[^a]: Two.\n\nLast.\n"))
	add("a definition repeating an existing label in the same spelling deleted", twice,
		newBlockChanger(twice, "deleted", "the second definition of a").keep(2).remove().keep(1).done(), "")

	emptyCode := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}
	callout := &Node{Type: "callout", Attrs: Attrs{BlockID: Some("c1"), Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{emptyCode}}
	blank := identified(document(paragraph("text"), bulletList(false, listItem(true, paragraph("item"), callout)), paragraph("after")))
	add("an edit beside a blank empty code block", blank, editedAt(t, blank, 2), causeBlankEmptyCode)

	exhausted := identified(document(spannedTable(1000, 120, 120, "spans"), paragraph("text"), paragraph("after")))
	add("an edit beside a table whose spans the budget cut short", exhausted, editedAt(t, exhausted, 2), causeSpansPastTheBudget)
	return rows
}

// TestTheAgentSpliceTakesWhatR1DoesNotListAndNamesWhatItDoes holds an agent edit's splice
// (Layout.AgentSplice) to taking each of those changes - a kept block starting with U+FEFF that
// moves into or out of the first place, a deleted table whose spans charged cells, a table whose
// spans charge more than half the budget moved earlier, and a definition repeating an existing
// footnote label added or deleted - with the markdown, the block offsets and the layout the whole
// render gives, on a layout whose records are measured and on one holding the document's totals;
// and to declining an edit beside a blank empty code block, or beside a table whose spans the
// budget cut short, with the cause R1 lists for it.
func TestTheAgentSpliceTakesWhatR1DoesNotListAndNamesWhatItDoes(t *testing.T) {
	t.Parallel()
	for _, row := range agentSpliceRows(t) {
		markdown, offsets, layout, err := RenderWithLayout(row.before)
		if err != nil {
			t.Fatalf("%s: render the document before: %v", row.name, err)
		}
		read := func(index int) (*Node, error) { return row.change.next.Children[index], nil }
		measured := cloneLayout(layout)
		measureLayout(t, markdown, measured, row.before)
		totals, err := layout.WithMeasuredTotals(markdown, func(index int) (*Node, error) { return row.before.Children[index], nil })
		if err != nil {
			t.Fatalf("%s: measure the document's totals: %v", row.name, err)
		}
		for _, carried := range []struct {
			name   string
			layout *Layout
		}{{"measured records", measured}, {"carried totals", totals}} {
			name := row.name + ", " + carried.name
			got, gotOffsets, gotLayout, ok, cause, _ := carried.layout.AgentSplice(markdown, offsets, row.change.runs, read)
			if row.cause != "" {
				if ok || cause != row.cause {
					t.Errorf("%s: the splice answered %v with cause %q, want a whole render with cause %q", name, ok, cause, row.cause)
				}
				continue
			}
			if !ok {
				t.Errorf("%s: the splice declined with cause %q, want it taken", name, cause)
				continue
			}
			want, wantOffsets, wantLayout, err := RenderWithLayout(row.change.next)
			if err != nil {
				t.Fatalf("%s: the whole render fails: %v", name, err)
			}
			if got != want {
				t.Errorf("%s: the splice wrote\n%q\nthe whole render\n%q", name, got, want)
				continue
			}
			if !reflect.DeepEqual(gotOffsets, wantOffsets) {
				t.Errorf("%s: the splice answered offsets %+v, the whole render %+v", name, gotOffsets, wantOffsets)
			}
			if carried.layout.HoldsDocumentTotals() {
				gotTotals, gotHeld := gotLayout.DocumentTotals()
				wantTotals, wantHeld := wantLayout.WithMeasuredTotals(want, read)
				if wantHeld != nil {
					t.Fatalf("%s: measure the whole render's totals: %v", name, wantHeld)
				}
				wantSums, _ := wantTotals.DocumentTotals()
				if !gotHeld || !reflect.DeepEqual(gotTotals, wantSums) {
					t.Errorf("%s: the splice holds totals %+v (%v), the whole render's are %+v", name, gotTotals, gotHeld, wantSums)
				}
				continue
			}
			if !sameLayout(t, gotLayout, wantLayout, got, row.change.next) {
				t.Errorf("%s: the splice answered layout %+v, the whole render records %+v", name, gotLayout, wantLayout)
			}
		}
	}
}
