package pmdoc_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func TestATablesChangedRowsReadBackAsTheWholeTable(t *testing.T) {
	t.Parallel()
	const pairs = 500
	short, refusals, settles := 0, 0, 0
	for seed := range uint64(pairs) {
		tables := pmdoctest.NewTables(seed)
		before := tables.Table()
		after, edit := tables.Edit(before)
		if seed%2 == 1 {
			var again string
			after, again = tables.Edit(after)
			edit += " and " + again
		}
		name := fmt.Sprintf("seed %d, %s", seed, edit)

		shortBefore, shortAfter := pmdoc.ReadBackBlockPair(before, after, nil, pmdoc.ReadBackBlock)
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

func TestATablesChangedRowsAnswerForItsDocument(t *testing.T) {
	t.Parallel()
	var beside strings.Builder
	for index := range 8 {
		fmt.Fprintf(&beside, "Paragraph %d stands beside the table, %s.\n\n", index, strings.Repeat("and no edit changes it, ", 20))
	}
	edits, refused, operations, byRows, whole := 0, 0, 0, 0, 0
	for seed := range uint64(600) {
		tables := pmdoctest.NewTables(seed)
		drawn, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{tables.Table()}})
		if err != nil {
			continue
		}
		minted := 0
		before, err := pmdoc.ParseWithBlockIDs(beside.String()+drawn+"\n"+beside.String(), func() string {
			minted++
			return fmt.Sprintf("block-%d", minted)
		})
		if err != nil {
			continue
		}
		at := slices.IndexFunc(before.Children, func(block *pmdoc.Node) bool { return block.Type == "table" })
		start, known := renderedAsRead(t, before)
		if at < 0 || !known.Known() {
			continue
		}
		table, edit := tables.Edit(before.Children[at])
		after := &pmdoc.Node{Type: before.Type, Attrs: before.Attrs, Children: slices.Clone(before.Children)}
		after.Children[at] = table
		if after.Validate() != nil {
			continue
		}
		edits++
		name := fmt.Sprintf("seed %d, %s", seed, edit)

		valid, err := pmdoc.ValidateDocument(before, name)
		if err != nil {
			t.Fatal(err)
		}
		kept := valid.ReadBacksOf(start)
		got, want := pmdoc.RefuseMisreadWrite(before, after, kept), pmdoc.RefuseMisreadWrite(before, after, nil)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: the changed rows answer %v for the operation, the whole document %v", name, got, want)
		}
		if want != nil {
			refused++
		} else if kept.Tree == nil {
			operations++
		}
		end, all := renderedAsRead(t, after)
		if end == nil {
			continue
		}
		if all.Known() {
			whole++
		}
		if reading := start.ReadChanges(end, start.RunsTo(after), nil); reading.Known() {
			byRows++
			if reading != all {
				t.Errorf("%s: the changed rows say %+v of the document, the whole document %+v", name, reading, all)
			}
		}
	}
	t.Logf("%d edits: %d refused, %d operations taken by their changed rows; %d documents read back as written, %d of them by their changed rows", edits, refused, operations, whole, byRows)
	if edits < 200 || refused < 10 || 2*operations < edits-refused || 2*byRows < whole {
		t.Error("too few edits, refusals or answers by the changed rows to compare")
	}
}

func renderedAsRead(t *testing.T, doc *pmdoc.Node) (*pmdoc.RenderedDocument, pmdoc.TextReading) {
	t.Helper()
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(doc)
	if err != nil {
		return nil, pmdoc.TextReading{}
	}
	verdict, err := pmdoc.RefuseMisreadStored(nil, "", doc, markdown, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &pmdoc.RenderedDocument{Tree: doc, Markdown: markdown, Offsets: offsets, Layout: layout.WithReading(verdict.Reading), Schema: pmdoc.ServedSchema()}, verdict.Reading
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

	readBefore, readAfter := pmdoc.ReadBackBlockPair(before, after, nil, pmdoc.ReadBackBlock)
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
		readBefore, readAfter := pmdoc.ReadBackBlockPair(before, after, nil, pmdoc.ReadBackBlock)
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
	readBefore, readAfter := pmdoc.ReadBackBlockPair(before, after, nil, pmdoc.ReadBackBlock)
	if !holdsOwnRow(after, readAfter.Block) {
		t.Fatal("the pair read the whole table, want its changed rows alone")
	}
	if !settledBy(before, after, readBefore, readAfter).EqualWithBlockIDs(whole) {
		t.Error("a row put in again with other ids settles otherwise by the pair than by the whole tables")
	}
}

func TestTablePairsSettleAsTheWholeTables(t *testing.T) {
	t.Parallel()
	for _, test := range pmdoctest.TablesWithUnclearCellIDs() {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()
			before := &pmdoc.Node{Type: "doc", Children: test.Before[:]}
			after := &pmdoc.Node{Type: "doc", Children: test.After[:]}
			for _, doc := range []*pmdoc.Node{before, after} {
				if _, err := pmdoc.ValidateDocument(doc, "SettleDerived"); err != nil {
					t.Fatalf("a document cannot hold these tables: %v", err)
				}
			}
			backs := map[*pmdoc.Node]pmdoc.BlockReadBack{}
			distinct := pmdoc.BlockIDRepairCount(before) == 0
			pairs := pmdoc.TablePairs(before, after, distinct)
			if whole := pmdoc.TablePairs(before, after, false); !slices.Equal(pairs, whole) {
				t.Errorf("the tables to read by their changed rows are %v where the ids are known to be distinct, want %v", pairs, whole)
			}
			for _, pair := range pairs {
				backs[pair.Before], backs[pair.After] = pmdoc.ReadBackBlockPair(pair.Before, pair.After, nil, pmdoc.ReadBackBlock)
			}
			if len(pairs) != test.Pairs {
				t.Errorf("%d tables may be read by their changed rows, want %d", len(pairs), test.Pairs)
			}

			want := pmdoc.SettleDerived(before, after, pmdoc.ReadBackBlock)
			if got := bodyAlignments(t, want); !slices.Equal(got, test.Settled) {
				t.Errorf("the whole tables settle the cells as %q, want %q", got, test.Settled)
			}
			got := pmdoc.SettleDerived(before, after, func(block *pmdoc.Node) pmdoc.BlockReadBack {
				if back, paired := backs[block]; paired {
					return back
				}
				return pmdoc.ReadBackBlock(block)
			})
			if !got.EqualWithBlockIDs(want) {
				t.Errorf("the pairs settle the cells as %q, want %q as the whole tables do", bodyAlignments(t, got), test.Settled)
			}
		})
	}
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
