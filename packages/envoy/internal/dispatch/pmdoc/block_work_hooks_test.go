//go:build testhooks

package pmdoc

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func workOf(t *testing.T, count func(func(bytes int)) (stop func())) *[]int {
	t.Helper()
	counted := &[]int{}
	testcleanup.Add(t, count(func(bytes int) { *counted = append(*counted, bytes) }))
	return counted
}

const longTable = "| a | b |\n| --- | --- |\n| r1 | c1 |\n| r2 | c2 |\n| r3 | c3 |\n| r4 | c4 |\n| r5 | c5 |\n"

func editedTable(t *testing.T) (before, after *Node) {
	t.Helper()
	doc, err := Parse(longTable)
	if err != nil || len(doc.Children) != 1 {
		t.Fatalf("the table reads as %+v, %v", doc, err)
	}
	before = doc.Children[0]
	after = cloneNode(before)
	after.Children[4].Children[1].Children[0].Children[0].Text = "changed"
	return before, after
}

func paragraphsOf(texts ...string) *Node {
	doc := &Node{Type: "doc"}
	for _, text := range texts {
		doc.Children = append(doc.Children, &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}})
	}
	return doc
}

//nolint:paralleltest // it counts the block work of the whole process (CountBlockWorkForTest), which a test beside it would add to.
func TestCountBlockWorkReportsARenderAndItsParse(t *testing.T) {
	t.Run("a block read back alone", func(t *testing.T) {
		counted := workOf(t, CountBlockWorkForTest)
		if read := ReadBackBlock(paragraphsOf("Cell.").Children[0]); read.Read != nil || read.Shape != nil {
			t.Fatalf("the paragraph reads back as %+v", read)
		}
		if want := []int{len("Before.\n\nCell.\n"), len("Before.\n\nCell.\n")}; !slices.Equal(*counted, want) {
			t.Errorf("reading one block back reported %v bytes, want its render and its parse, %v", *counted, want)
		}
	})
	t.Run("a splice", func(t *testing.T) {
		markdown, offsets, layout, err := RenderWithLayout(paragraphsOf("First.", "Old.", "Third."))
		if err != nil {
			t.Fatal(err)
		}
		next := paragraphsOf("First.", "Changed.", "Third.", "Added here.")
		counted := workOf(t, CountBlockWorkForTest)
		spliced, _, _, ok := layout.Splice(markdown, offsets, []BlockRun{
			{Edit: BlockKept, Blocks: 1}, {Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 1}, {Edit: BlockInserted, Blocks: 1},
		}, blocksOf(next), nil)
		if !ok || spliced != "First.\n\nChanged.\n\nThird.\n\nAdded here.\n" {
			t.Fatalf("the splice gave %q, %v", spliced, ok)
		}
		if want := []int{len("Changed."), len("Added here.")}; !slices.Equal(*counted, want) {
			t.Errorf("the splice reported %v bytes, want the two blocks it rendered, %v", *counted, want)
		}
	})
	t.Run("a table's changed rows read back", func(t *testing.T) {
		before, after := editedTable(t)
		counted := workOf(t, CountBlockWorkForTest)
		if was, now := ReadBackBlockPair(before, after, ReadBackBlock); was.Shape != nil || now.Shape != nil {
			t.Fatalf("the tables read back as %+v and %+v", was, now)
		}
		was, now := len("Before.\n\n| a | b |\n| --- | --- |\n| r4 | c4 |\n"), len("Before.\n\n| a | b |\n| --- | --- |\n| r4 | changed |\n")
		if want := []int{was, was, now, now}; !slices.Equal(*counted, want) {
			t.Errorf("reading the tables back reported %v bytes, want the render and the parse of the header and the changed row, before and after the edit, %v", *counted, want)
		}
	})
	t.Run("a table's changed rows spliced", func(t *testing.T) {
		before, after := paragraphsOf("First.", "Table.", "Last."), paragraphsOf("First.", "Table.", "Last.")
		before.Children[1], after.Children[1] = editedTable(t)
		markdown, offsets, layout, err := RenderWithLayout(before)
		if err != nil {
			t.Fatal(err)
		}
		for _, splice := range []struct {
			name string
			was  func(index int) (*Node, error)
			want int
		}{
			{"with the table as it was", blocksOf(before), len("\n| --- | --- |") + len("\n")*5 + len("| r4 | changed |")},
			{"without it", nil, len(strings.TrimSpace(longTable)) + len("changed") - len("c4")},
		} {
			counted := workOf(t, CountBlockWorkForTest)
			spliced, _, _, ok := layout.Splice(markdown, offsets, changedRuns(3, []int{1}), blocksOf(after), splice.was)
			if want := strings.Replace(markdown, "| c4 |", "| changed |", 1); !ok || spliced != want {
				t.Fatalf("the splice %s gave %q, %v, want %q", splice.name, spliced, ok, want)
			}
			if want := []int{splice.want}; !slices.Equal(*counted, want) {
				t.Errorf("the splice %s reported %v bytes, want those that it did not copy, %v", splice.name, *counted, want)
			}
		}
	})
	t.Run("a whole document", func(t *testing.T) {
		counted := workOf(t, CountBlockWorkForTest)
		if _, err := ReadBack(paragraphsOf("First.", "Second.")); err != nil {
			t.Fatal(err)
		}
		if len(*counted) != 0 {
			t.Errorf("a pass over the whole document reported %v bytes of block work", *counted)
		}
	})
	t.Run("after stop", func(t *testing.T) {
		var counted []int
		stop := CountBlockWorkForTest(func(bytes int) { counted = append(counted, bytes) })
		stop()
		ReadBackBlock(paragraphsOf("Cell.").Children[0])
		if len(counted) != 0 {
			t.Errorf("the stopped count was given %v bytes", counted)
		}
	})
}

//nolint:paralleltest // it counts the read-backs of the whole process (CountReadBacksForTest), which a test beside it would add to.
func TestCountReadBacksReportsEachParse(t *testing.T) {
	const before, after = "First.\n\nOld.\n", "First.\n\nChanged.\n"
	previous, next := paragraphsOf("First.", "Old."), paragraphsOf("First.", "Changed.")
	for _, reads := range []struct {
		name string
		read func() error
		want []int
	}{
		{"a read-back", func() error { _, err := ReadBack(next); return err }, []int{len(after)}},
		{"a write that reads as written", func() error { return RefuseMisreadWrite(previous, next, nil) }, []int{len(after)}},
		{"stored text that reads as written", func() error {
			verdict, err := RefuseMisreadStored(previous, before, next, after, nil)
			if err == nil {
				err = verdict.Refusal
			}
			return err
		}, []int{len(after)}},
		{"one block read back alone", func() error { return ReadBackBlock(next.Children[1]).Read }, nil},
	} {
		t.Run(reads.name, func(t *testing.T) {
			counted := workOf(t, CountReadBacksForTest)
			if err := reads.read(); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(*counted, reads.want) {
				t.Errorf("reported %v bytes, want %v", *counted, reads.want)
			}
		})
	}
}
