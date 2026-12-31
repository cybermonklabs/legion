package pmdoc_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func TestATablesChangedRowsReadBackAsTheWholeTable(t *testing.T) {
	t.Parallel()
	const pairs = 500
	short, refusals, settles := 0, 0, 0
	for seed := range uint64(pairs) {
		tables := pmdoctest.NewTables(seed)
		before := tables.Table()
		after, edit := tables.Edit(before)
		name := fmt.Sprintf("seed %d, %s", seed, edit)

		shortBefore, shortAfter := pmdoc.ReadBackBlockPair(before, after, pmdoc.ReadBackBlock)
		wholeBefore, wholeAfter := pmdoc.ReadBackBlock(before), pmdoc.ReadBackBlock(after)
		if holdsOwnRow(before, shortBefore.Block) || holdsOwnRow(after, shortAfter.Block) {
			short++
		}
		for _, check := range []struct {
			name                    string
			pairBefore, pairAfter   error
			wholeBefore, wholeAfter error
		}{
			{"Read", shortBefore.Read, shortAfter.Read, wholeBefore.Read, wholeAfter.Read},
			{"Shape", shortBefore.Shape, shortAfter.Shape, wholeBefore.Shape, wholeAfter.Shape},
		} {
			got, want := refusalOf(check.pairBefore, check.pairAfter), refusalOf(check.wholeBefore, check.wholeAfter)
			if got != want {
				t.Errorf("%s: the pair's %s refuses the edit with %q, the whole tables' with %q", name, check.name, got, want)
			}
			if want != "" {
				refusals++
			}
		}
		if wholeAfter.Block == nil || shortAfter.Block == nil {
			if wholeAfter.Block != nil {
				t.Errorf("%s: the pair reads no table back, and the whole table reads back as one", name)
			}
			continue
		}
		want := settledBy(before, after, wholeBefore, wholeAfter)
		if got := settledBy(before, after, shortBefore, shortAfter); !got.EqualWithBlockIDs(want) {
			t.Errorf("%s: the edit settles otherwise by the pair than by the whole tables", name)
		}
		if !want.EqualWithBlockIDs(after) {
			settles++
		}
	}
	t.Logf("%d pairs of tables: %d read back by their changed rows, %d refusals, %d settled", pairs, short, refusals, settles)
	if 3*short < pairs {
		t.Errorf("%d of %d pairs were read back by their changed rows, want at least a third", short, pairs)
	}
	if refusals == 0 || settles < pairs/10 {
		t.Errorf("the pairs hold %d refusals and %d edits that settle an alignment, want some and at least %d", refusals, settles, pairs/10)
	}
}

func TestADeletedRowLeavesTheRowBesideItAsItWas(t *testing.T) {
	t.Parallel()
	doc, err := pmdoc.Parse("| a | b |\n| :--- | --- |\n| c | d |\n| e | f |\n| g | h |\n")
	if err != nil {
		t.Fatal(err)
	}
	before := doc.Children[0]
	beside := before.Children[2].Children[0]
	core, ok := beside.Attrs.Core.(pmdoc.TableCellAttrs)
	if !ok {
		t.Fatalf("the cell holds attributes %#v, want a table cell's", beside.Attrs.Core)
	}
	core.Alignment = pmdoc.Some("right")
	beside.Attrs.Core = core
	after := &pmdoc.Node{Type: before.Type, Attrs: before.Attrs, Children: slices.Delete(slices.Clone(before.Children), 1, 2)}

	readBefore, readAfter := pmdoc.ReadBackBlockPair(before, after, pmdoc.ReadBackBlock)
	if !holdsOwnRow(after, readAfter.Block) {
		t.Fatal("the pair read the whole table, want the row beside the gap alone")
	}
	for name, settled := range map[string]*pmdoc.Node{
		"the pair":         settledBy(before, after, readBefore, readAfter),
		"the whole tables": settledBy(before, after, pmdoc.ReadBackBlock(before), pmdoc.ReadBackBlock(after)),
	} {
		if !settled.EqualWithBlockIDs(after) {
			t.Errorf("by %s the deletion of a row changes a cell of the row beside it", name)
		}
	}
}

func TestATableWithARowOnTwoLinesReadsBackWhole(t *testing.T) {
	t.Parallel()
	for index, split := range pmdoctest.LineEnds() {
		doc, err := pmdoc.Parse("| a |\n| :--- |\n| b |\n| c |\n| d |\n")
		if err != nil {
			t.Fatal(err)
		}
		before := doc.Children[0]
		before.Children[2].Children[0].Children[0].Children = []*pmdoc.Node{split}
		row := *before.Children[3]
		cell := *row.Children[0]
		core, ok := cell.Attrs.Core.(pmdoc.TableCellAttrs)
		if !ok {
			t.Fatalf("the cell holds attributes %#v, want a table cell's", cell.Attrs.Core)
		}
		core.Alignment = pmdoc.Some("right")
		cell.Attrs.Core = core
		row.Children = []*pmdoc.Node{&cell}
		after := &pmdoc.Node{Type: before.Type, Attrs: before.Attrs, Children: []*pmdoc.Node{before.Children[0], before.Children[1], before.Children[2], &row}}

		wholeBefore, wholeAfter := pmdoc.ReadBackBlock(before), pmdoc.ReadBackBlock(after)
		if wholeBefore.Shape == nil || wholeAfter.Shape == nil {
			t.Errorf("node %d of LineEnds (%s) leaves its row on one line", index, split.Type)
		}
		readBefore, readAfter := pmdoc.ReadBackBlockPair(before, after, pmdoc.ReadBackBlock)
		if readBefore.Shape == nil || readAfter.Shape == nil || holdsOwnRow(after, readAfter.Block) {
			t.Errorf("node %d of LineEnds (%s): the pair reads the changed row alone beside a row on two lines", index, split.Type)
		}
		if !settledBy(before, after, readBefore, readAfter).EqualWithBlockIDs(settledBy(before, after, wholeBefore, wholeAfter)) {
			t.Errorf("node %d of LineEnds (%s): the edit settles otherwise by the pair than by the whole tables", index, split.Type)
		}
	}
}

func TestARowPutInAgainWithOtherIDsCountsAsChanged(t *testing.T) {
	t.Parallel()
	doc, err := pmdoc.Parse("| a | b |\n| :--- | --- |\n| c | d |\n| e | f |\n| g | h |\n")
	if err != nil {
		t.Fatal(err)
	}
	before := doc.Children[0]
	misaligned := before.Children[2].Children[0]
	core, ok := misaligned.Attrs.Core.(pmdoc.TableCellAttrs)
	if !ok {
		t.Fatalf("the cell holds attributes %#v, want a table cell's", misaligned.Attrs.Core)
	}
	core.Alignment = pmdoc.Some("right")
	misaligned.Attrs.Core = core

	again := *before.Children[2]
	again.Attrs.BlockID = pmdoc.Some("again")
	again.Children = slices.Clone(again.Children)
	for index, cell := range again.Children {
		put := *cell
		put.Attrs.BlockID = pmdoc.Some(fmt.Sprintf("again-%d", index))
		again.Children[index] = &put
	}
	last := *before.Children[3]
	cell := *last.Children[0]
	paragraph := *cell.Children[0]
	paragraph.Children = []*pmdoc.Node{{Type: "text", Text: "changed"}}
	cell.Children = []*pmdoc.Node{&paragraph}
	last.Children = []*pmdoc.Node{&cell, last.Children[1]}
	after := &pmdoc.Node{Type: before.Type, Attrs: before.Attrs, Children: []*pmdoc.Node{before.Children[0], before.Children[1], &again, &last}}

	whole := settledBy(before, after, pmdoc.ReadBackBlock(before), pmdoc.ReadBackBlock(after))
	if whole.EqualWithBlockIDs(after) {
		t.Fatal("the whole tables settle nothing, so this edit shows no difference")
	}
	readBefore, readAfter := pmdoc.ReadBackBlockPair(before, after, pmdoc.ReadBackBlock)
	if !holdsOwnRow(after, readAfter.Block) {
		t.Fatal("the pair read the whole table, want its changed rows alone")
	}
	if !settledBy(before, after, readBefore, readAfter).EqualWithBlockIDs(whole) {
		t.Error("a row put in again with other ids settles otherwise by the pair than by the whole tables")
	}
}

func TestTablePairsSettleAsTheWholeTables(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name          string
		before, after [2]*pmdoc.Node
		want          []string
		pairs         int
	}{
		{
			"a cell id in two tables",
			[2]*pmdoc.Node{
				namedTable("first", alignedCell("shared", "one", "center"), alignedCell("a", "two", "left")),
				namedTable("second", alignedCell("shared", "three", "left"), alignedCell("b", "four", "left")),
			},
			[2]*pmdoc.Node{
				namedTable("first", alignedCell("shared", "one", "center"), alignedCell("a", "two changed", "left")),
				namedTable("second", alignedCell("shared", "three", "left"), alignedCell("b", "four changed", "left")),
			},
			[]string{"left", "left", "left", "left"},
			0,
		},
		{
			"a cell id in two tables, one of which loses it",
			[2]*pmdoc.Node{
				namedTable("first", alignedCell("shared", "one", "center"), alignedCell("a", "two", "left")),
				namedTable("second", alignedCell("shared", "three", "left"), alignedCell("b", "four", "left")),
			},
			[2]*pmdoc.Node{
				namedTable("first", alignedCell("shared", "one", "center"), alignedCell("a", "two changed", "left")),
				namedTable("second", alignedCell("b", "four", "left")),
			},
			[]string{"left", "left", "left"},
			0,
		},
		{
			"a cell without an id",
			[2]*pmdoc.Node{
				namedTable("first", alignedCell("", "one", "center"), alignedCell("a", "two", "left")),
				namedTable("second", alignedCell("b", "three", "left"), alignedCell("c", "four", "left")),
			},
			[2]*pmdoc.Node{
				namedTable("first", alignedCell("", "one", "center"), alignedCell("a", "two changed", "left")),
				namedTable("second", alignedCell("b", "three", "left"), alignedCell("c", "four changed", "left")),
			},
			[]string{"left", "left", "left", "left"},
			1,
		},
		{
			"a cell id that the edit repeats",
			[2]*pmdoc.Node{
				namedTable("first", alignedCell("shared", "one", "center"), alignedCell("a", "two", "left")),
				namedTable("second", alignedCell("b", "three", "left"), alignedCell("c", "four", "left")),
			},
			[2]*pmdoc.Node{
				namedTable("first", alignedCell("shared", "one", "center"), alignedCell("a", "two changed", "left")),
				namedTable("second", alignedCell("b", "three", "left"), alignedCell("shared", "one", "center")),
			},
			[]string{"center", "left", "left", "center"},
			0,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			before := &pmdoc.Node{Type: "doc", Children: test.before[:]}
			after := &pmdoc.Node{Type: "doc", Children: test.after[:]}
			for _, doc := range []*pmdoc.Node{before, after} {
				if _, err := pmdoc.ValidateDocument(doc, "SettleDerived"); err != nil {
					t.Fatalf("a document cannot hold these tables: %v", err)
				}
			}
			backs := map[*pmdoc.Node]pmdoc.BlockReadBack{}
			pairs := pmdoc.TablePairs(before, after)
			for _, pair := range pairs {
				backs[pair.Before], backs[pair.After] = pmdoc.ReadBackBlockPair(pair.Before, pair.After, pmdoc.ReadBackBlock)
			}
			if len(pairs) != test.pairs {
				t.Errorf("%d tables may be read by their changed rows, want %d", len(pairs), test.pairs)
			}

			want := pmdoc.SettleDerived(before, after, pmdoc.ReadBackBlock)
			if got := bodyAlignments(t, want); !slices.Equal(got, test.want) {
				t.Errorf("the whole tables settle the cells as %q, want %q", got, test.want)
			}
			got := pmdoc.SettleDerived(before, after, func(block *pmdoc.Node) pmdoc.BlockReadBack {
				if back, paired := backs[block]; paired {
					return back
				}
				return pmdoc.ReadBackBlock(block)
			})
			if !got.EqualWithBlockIDs(want) {
				t.Errorf("the pairs settle the cells as %q, want %q as the whole tables do", bodyAlignments(t, got), test.want)
			}
		})
	}
}

func namedTable(id string, cells ...*pmdoc.Node) *pmdoc.Node {
	named := func(kind, part string, children ...*pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: kind, Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(id + part)}, Children: children}
	}
	header := alignedCell(id+"-heading", "State", "left")
	header.Type = "table_header"
	table := named("table", "", named("table_header_row", "-header", header))
	for index, cell := range cells {
		table.Children = append(table.Children, named("table_row", fmt.Sprintf("-row-%d", index+1), cell))
	}
	return table
}

func alignedCell(id, text, alignment string) *pmdoc.Node {
	cell := &pmdoc.Node{
		Type: "table_cell",
		Attrs: pmdoc.Attrs{Core: pmdoc.TableCellAttrs{
			Alignment: pmdoc.Some(alignment), Colspan: pmdoc.Some(1.0), Colwidth: pmdoc.Null[[]float64](), Rowspan: pmdoc.Some(1.0),
		}},
		Children: []*pmdoc.Node{{
			Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("text " + text)}, Children: []*pmdoc.Node{{Type: "text", Text: text}},
		}},
	}
	if id != "" {
		cell.Attrs.BlockID = pmdoc.Some(id)
	}
	return cell
}

func bodyAlignments(t *testing.T, doc *pmdoc.Node) []string {
	t.Helper()
	var alignments []string
	for _, table := range doc.Children {
		for _, row := range table.Children[1:] {
			core, ok := row.Children[0].Attrs.Core.(pmdoc.TableCellAttrs)
			if !ok {
				t.Fatalf("the cell holds attributes %#v, want a table cell's", row.Children[0].Attrs.Core)
			}
			alignments = append(alignments, core.Alignment.Value())
		}
	}
	return alignments
}

func settledBy(before, after *pmdoc.Node, readBefore, readAfter pmdoc.BlockReadBack) *pmdoc.Node {
	docOf := func(table *pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{table}}
	}
	settled := pmdoc.SettleDerived(docOf(before), docOf(after), func(block *pmdoc.Node) pmdoc.BlockReadBack {
		if block == before {
			return readBefore
		}
		return readAfter
	})
	return settled.Children[0]
}

func holdsOwnRow(table, back *pmdoc.Node) bool {
	if back == nil || len(back.Children) != len(table.Children) {
		return false
	}
	for index, row := range table.Children[1:] {
		if back.Children[1+index] == row {
			return true
		}
	}
	return false
}

func refusalOf(before, after error) string {
	switch {
	case errors.Is(before, pmdoc.ErrTablePadding):
		return before.Error()
	case before != nil || after == nil:
		return ""
	}
	return after.Error()
}
