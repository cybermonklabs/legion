//go:build testhooks

package pmdoc

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

func workOf(t *testing.T, count func(func(bytes int)) (stop func())) *[]int {
	t.Helper()
	counted := &[]int{}
	testcleanup.Add(t, count(func(bytes int) { *counted = append(*counted, bytes) }))
	return counted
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
		}, func(index int) (*Node, error) { return next.Children[index], nil })
		if !ok || spliced != "First.\n\nChanged.\n\nThird.\n\nAdded here.\n" {
			t.Fatalf("the splice gave %q, %v", spliced, ok)
		}
		if want := []int{len("Changed."), len("Added here.")}; !slices.Equal(*counted, want) {
			t.Errorf("the splice reported %v bytes, want the two blocks it rendered, %v", *counted, want)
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
