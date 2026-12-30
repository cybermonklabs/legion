package docs

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

type comparedBatch struct {
	name         string
	backs, whole blockReadBacks
	first, last  *pmdoc.Node
	refused      int
}

func compareBatch(name string, tables ...*pmdoc.Node) *comparedBatch {
	intro := &pmdoc.Node{
		Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("intro")},
		Children: []*pmdoc.Node{{Type: "text", Text: "Before the tables."}},
	}
	doc := &pmdoc.Node{Type: "doc", Children: append([]*pmdoc.Node{intro}, tables...)}
	return &comparedBatch{name: name, backs: blockReadBacks{}, whole: blockReadBacks{}, first: doc, last: doc}
}

func (b *comparedBatch) table(at int) *pmdoc.Node { return b.last.Children[1+at] }

func (b *comparedBatch) replace(t *testing.T, at int, table *pmdoc.Node) {
	t.Helper()
	next := &pmdoc.Node{Type: "doc", Children: slices.Clone(b.last.Children)}
	next.Children[1+at] = table
	found := matchBlocks{first: 1 + at, last: 1 + at, blocks: len(next.Children)}
	paired := b.backs.replaced(b.last, next, found)
	for _, check := range []struct {
		name        string
		pair, whole func(*pmdoc.Node) error
	}{
		{"read", paired.read, blockReader(b.whole.of).read},
		{"shape", paired.shape, blockReader(b.whole.of).shape},
	} {
		block, broke, err := replacementBroke(b.last, next, found, check.pair)
		wantBlock, wantBroke, wantErr := replacementBroke(b.last, next, found, check.whole)
		if got, want := fmt.Sprint(block, broke, err), fmt.Sprint(wantBlock, wantBroke, wantErr); got != want {
			t.Errorf("%s: the %s check of the pair answers %q, want %q as the whole tables do", b.name, check.name, got, want)
		}
		if wantBroke != nil || wantErr != nil {
			b.refused++
		}
	}
	b.last = next
}

func (b *comparedBatch) settle(t *testing.T) (want *pmdoc.Node, read bool) {
	t.Helper()
	want = pmdoc.SettleDerived(b.first, b.last, b.whole.of)
	paired := pmdoc.SettleDerived(b.first, b.last, b.backs.edited(b.first, b.last))
	read = !slices.ContainsFunc(b.last.Children, func(block *pmdoc.Node) bool {
		return block.Type == "table" && b.whole.of(block).Block == nil
	})
	if read && !paired.EqualWithBlockIDs(want) {
		t.Errorf("%s: the tables settle otherwise than the whole tables do", b.name)
	}
	batch, err := settleBatchTree(editBatch{beforeTree: b.first, tree: b.last, backs: b.backs})
	if err != nil {
		t.Fatalf("%s: settle the batch: %v", b.name, err)
	}
	if read && !batch.tree.Equal(want) {
		t.Errorf("%s: the batch settles its tables otherwise than the whole tables do", b.name)
	}
	return want, read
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
	for _, table := range doc.Children[1:] {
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

func TestABatchOnATableSettlesAsTheWholeTable(t *testing.T) {
	t.Parallel()
	for name, count := range map[string]int{"one table": 1, "two tables that share ids": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const batches = 150
			refused, settled, unread := 0, 0, 0
			for seed := range uint64(batches) {
				var sources []*pmdoctest.Tables
				var made []*pmdoc.Node
				for source := seed; len(sources) < count; source += batches {
					tables := pmdoctest.NewTables(source)
					if len(sources) > 0 && seed%2 == 1 {
						tables.Table()
					}
					sources, made = append(sources, tables), append(made, tables.Table())
				}
				batch := compareBatch(fmt.Sprintf("seed %d", seed), made...)
				edits := count + int(seed%3)
				for index := range edits {
					at := index % count
					table, edit := sources[at].Edit(batch.table(at))
					batch.name += fmt.Sprintf(", table %d: %s", at, edit)
					batch.replace(t, at, table)
				}
				refused += batch.refused
				want, read := batch.settle(t)
				if !read {
					unread++
				} else if edits > 1 && !want.Equal(batch.last) {
					settled++
				}
			}
			t.Logf("%d batches: %d refused checks, %d batches of several edits that settled a cell, %d with a table that does not read back",
				batches, refused, settled, unread)
			if refused == 0 || settled == 0 {
				t.Errorf("%d checks refused an edit and %d batches of several edits settled a cell, want some of both", refused, settled)
			}
		})
	}

	for _, test := range []struct {
		name          string
		before, after [2]*pmdoc.Node
		want          []string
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
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			split := namedTable("first", test.after[0].Children[1].Children[0], alignedCell("a", "two", "left"))
			split.Children[2].Children[0].Children[0].Children = pmdoctest.LineEnds()[:1]
			broken := compareBatch(test.name+", with a row on two lines", test.before[:]...)
			broken.replace(t, 0, split)
			if broken.refused == 0 {
				t.Error("no check refuses a row on two lines")
			}

			batch := compareBatch(test.name, test.before[:]...)
			for at, table := range test.after {
				batch.replace(t, at, table)
			}
			if batch.refused != 0 {
				t.Errorf("%d checks refuse the edits, want none", batch.refused)
			}
			for _, doc := range []*pmdoc.Node{batch.first, batch.last} {
				if _, err := pmdoc.ValidateDocument(doc, "SettleDerived"); err != nil {
					t.Fatalf("a document cannot hold these tables: %v", err)
				}
			}
			want, read := batch.settle(t)
			if !read {
				t.Fatal("a table does not read back")
			}
			if got := bodyAlignments(t, want); !slices.Equal(got, test.want) {
				t.Errorf("the whole tables settle the cells as %q, want %q", got, test.want)
			}
		})
	}
}
