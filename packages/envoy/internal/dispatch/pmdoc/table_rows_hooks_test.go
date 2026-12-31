//go:build testhooks

package pmdoc_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

//nolint:paralleltest // it counts the block work of the whole process (CountBlockWorkForTest), which a test beside it would add to.
func TestATablesSplicedRowsRenderAsTheWholeTable(t *testing.T) {
	const pairs = 500
	rendered := 0
	testcleanup.Add(t, pmdoc.CountBlockWorkForTest(func(bytes int) { rendered += bytes }))
	surroundings, err := pmdoc.Parse("A paragraph.\n\nAnother, with a note[^note].\n\n[^note]: The note.\n")
	if err != nil {
		t.Fatal(err)
	}
	around := func(table *pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{surroundings.Children[0], table, surroundings.Children[1], surroundings.Children[2]}}
	}
	reader := func(doc *pmdoc.Node) func(index int) (*pmdoc.Node, error) {
		return func(index int) (*pmdoc.Node, error) { return doc.Children[index], nil }
	}
	runs := []pmdoc.BlockRun{{Edit: pmdoc.BlockKept, Blocks: 1}, {Edit: pmdoc.BlockChanged, Blocks: 1}, {Edit: pmdoc.BlockKept, Blocks: 2}}
	spliced, short := 0, 0
	for seed := range uint64(pairs) {
		tables := pmdoctest.NewTables(seed)
		table := tables.Table()
		edited, edit := tables.Edit(table)
		name := fmt.Sprintf("seed %d, %s", seed, edit)

		before, after := around(table), around(edited)
		markdown, offsets, layout, err := pmdoc.RenderWithLayout(before)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want, wantOffsets, wantLayout, err := pmdoc.RenderWithLayout(after)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		work := map[string]int{}
		for _, splice := range []struct {
			name string
			was  func(index int) (*pmdoc.Node, error)
		}{{"with the table as it was", reader(before)}, {"without it", nil}} {
			rendered = 0
			got, gotOffsets, gotLayout, ok := layout.Splice(markdown, offsets, runs, reader(after), splice.was)
			if !ok {
				continue
			}
			work[splice.name] = rendered
			if got != want {
				t.Errorf("%s: the splice %s gives %q, the whole render %q", name, splice.name, got, want)
			}
			if !reflect.DeepEqual(gotOffsets, wantOffsets) || !reflect.DeepEqual(gotLayout, wantLayout) {
				t.Errorf("%s: the splice %s gives offsets %+v and layout %+v, the whole render %+v and %+v",
					name, splice.name, gotOffsets, gotLayout, wantOffsets, wantLayout)
			}
			if splice.was != nil {
				spliced++
			}
		}
		if len(work) == 2 && work["with the table as it was"] < work["without it"] {
			short++
		}
	}
	t.Logf("%d pairs of tables: %d spliced, %d by their changed rows", pairs, spliced, short)
	if 3*short < pairs {
		t.Errorf("%d of %d tables were spliced by their changed rows, want at least a third", short, pairs)
	}
}
