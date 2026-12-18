package pmdoc

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// TestALayoutKeepsEachTextReadersStateApart holds the question blocks and the mentions a layout
// reads block by block to the whole reads of its markdown, across the commits that change what a
// closed first front matter carries into the blocks after it.
func TestALayoutKeepsEachTextReadersStateApart(t *testing.T) {
	t.Parallel()

	// The question reader and the mention scan read a closed first front matter apart: the scan
	// carries the tilde fence of `---\n~~~\n---` on into the blocks after it, where the question
	// reader reads no line of front matter as markdown. The layout keeps each reader's state apart,
	// so its question blocks and its mentions are the whole reads', before and after a commit that
	// adds the tilde line and one that removes it, each spliced.
	const tail = "\n\nSee dispatch://ACME-1 here.\n\n:::ask{#q1}\nWhich day?\n:::\n"
	fenced, plain := "---\n~~~\n---"+tail, "---\nx\n---"+tail
	for _, step := range []struct{ name, from, to string }{
		{"the tilde line added", plain, fenced},
		{"the tilde line removed", fenced, plain},
	} {
		before, err := Parse(step.from)
		if err != nil {
			t.Fatal(err)
		}
		after, err := Parse(step.to)
		if err != nil {
			t.Fatal(err)
		}
		after.Children[1], after.Children[2] = before.Children[1], before.Children[2]
		markdown, offsets, layout, err := RenderWithLayout(before)
		if err != nil {
			t.Fatal(err)
		}
		measureLayout(t, markdown, layout, before)
		checkReaderStates(t, step.name+", before", markdown, layout)
		spliced, _, splicedLayout, ok := layout.Splice(markdown, offsets, changedRuns(3, []int{0}), func(index int) (*Node, error) { return after.Children[index], nil })
		if !ok {
			t.Fatalf("%s: the commit declined", step.name)
		}
		checkReaderStates(t, step.name+", after", spliced, splicedLayout)
		if want, _, wantLayout, err := RenderWithLayout(after); err != nil || spliced != want || !sameLayout(t, splicedLayout, wantLayout, want, after) {
			t.Errorf("%s: the splice answers %q; the whole render %q (%v)", step.name, spliced, want, err)
		}
	}
}

// checkReaderStates holds layout's per-block question blocks and mentions to the whole reads of
// markdown: the ask block q1 declared, and the one reference in code exactly where the fenced
// front matter stands before it.
func checkReaderStates(t *testing.T, name, markdown string, layout *Layout) {
	t.Helper()
	if got, ok := layout.QuestionBlocks(); !ok || !slices.Equal(got, QuestionBlocks(markdown)) || len(got) != 1 || got[0].ID != "q1" {
		want := QuestionBlocks(markdown)
		t.Errorf("%s: the blocks declare %+v; the whole read %+v, want the ask block q1 alone", name, got, want)
	}
	origins := text.NewOrigins("https://dispatch.example.com")
	want, wantErr := mentions.Mentions(markdown, origins, editCostResolver{})
	got, err := layout.Mentions(markdown, origins, editCostResolver{})
	if !sameError(err, wantErr) || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: the blocks' mentions %+v (%v); the whole scan %+v (%v)", name, got, err, want, wantErr)
	}
	if len(want) != 1 || want[0].InCode != strings.Contains(markdown, "~~~") {
		t.Errorf("%s: the whole scan finds %+v; want the one reference, in code exactly where the front matter holds a tilde fence", name, want)
	}
}
