//go:build testhooks

package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

func TestParseWrittenAsReplacementMakesNoRefusalALiveDocumentRelaxes(t *testing.T) {
	restore, err := UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	t.Cleanup(restore)
	const note = ":::callout{#note}\nA note.\n:::\n"
	const future = ":::future{#future-1}\nBody.\n:::\n"
	const misread = "2. [^N]:\n       12. *\n       --\n"
	repeated, err := Parse(note + "\n" + ":::callout{#other}\nA note.\n:::\n")
	if err != nil {
		t.Fatalf("parse the live document: %v", err)
	}
	repeated.Children[1].Attrs.BlockID = Some("note")
	held, err := Parse(future)
	if err != nil {
		t.Fatalf("parse the live document: %v", err)
	}
	for _, test := range []struct {
		name, markdown, refusal, rendering string
		live                               *Node
	}{
		{name: "a block id named on two blocks", markdown: note + "\n" + note, refusal: `block id "note" would name two blocks`,
			rendering: ":::callout{#note kind=\"note\" title=\"\"}\nA note.\n:::\n\n:::callout{#b-000002 kind=\"note\" title=\"\"}\nA note.\n:::\n",
			live:      repeated},
		{name: "an element this build cannot create yet", markdown: future, refusal: "cannot write it yet", rendering: future, live: held},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, _, _, err := ParseWritten(test.markdown, nil); err == nil || !strings.Contains(err.Error(), test.refusal) {
				t.Fatalf("ParseWritten over no live document = %v, want the refusal a live document relaxes, naming %q", err, test.refusal)
			}
			if _, _, _, err := ParseWritten(test.markdown, test.live); err != nil {
				t.Fatalf("ParseWritten over a live document holding the same = %v, want it taken", err)
			}
			installCounterBlockIDs(t)
			if _, read, err := ParseWrittenAsReplacement(test.markdown); err != nil || read.Markdown != test.rendering {
				t.Fatalf("ParseWrittenAsReplacement = %q, %v; want %q", read.Markdown, err, test.rendering)
			}
			_, _, err := ParseWrittenAsReplacement(test.markdown + "\n" + misread)
			if !errors.Is(err, ErrRenderingRefused) || strings.Contains(err.Error(), test.refusal) {
				t.Fatalf("ParseWrittenAsReplacement beside a rendering no reader reads back = %v, want ErrRenderingRefused", err)
			}
		})
	}
}

//nolint:paralleltest // it counts the nodes that the whole process visits (CountTreeWorkForTest).
func TestDistinctBlockIDsReadOnlyTheBlocksThatAnEditChanged(t *testing.T) {
	tree, err := Parse(strings.Repeat("A paragraph.\n\n", 300) + "| a | b |\n| --- | --- |\n" + strings.Repeat("| c | d |\n", 100))
	if err != nil {
		t.Fatal(err)
	}
	reads := func(work func()) (nodes int) {
		defer CountTreeWorkForTest(func(count int) { nodes += count })()
		work()
		return nodes
	}
	changedCell := func(change func(Attrs) Attrs) *Node {
		out := shallowCopy(tree)
		holder := out
		for _, at := range []int{len(tree.Children) - 1, 50, 1} {
			holder.Children[at] = shallowCopy(holder.Children[at])
			holder = holder.Children[at]
		}
		holder.Attrs = change(holder.Attrs)
		return out
	}
	all := reads(func() { BlockIDRepairCount(tree) })
	for _, test := range []struct {
		name   string
		edited *Node
		whole  bool
	}{
		{name: "a cell with its id", edited: changedCell(func(attrs Attrs) Attrs { return attrs })},
		{name: "a cell with another id", edited: changedCell(func(attrs Attrs) Attrs { return attrs.withID("another") })},
		{name: "a cell with the id of a paragraph", whole: true, edited: changedCell(func(attrs Attrs) Attrs { return attrs.withID(tree.Children[0].ID()) })},
	} {
		doc := ValidDocument{doc: tree}.WithDistinctBlockIDs()
		if nodes := reads(func() { doc.DistinctBlockIDs() }); nodes != 0 {
			t.Errorf("%s: the ids of a document that holds them are read from %d nodes again", test.name, nodes)
		}
		settles := reads(func() { doc.DistinctBlockIDs().WithBlockIDs(test.edited) })
		if whole := settles >= all; whole != test.whole || !whole && settles > 20 {
			t.Errorf("%s: the edit gets its ids from %d of %d nodes, want all of them: %t", test.name, settles, all, test.whole)
		}
		if follows := reads(func() { doc.HeldBlockIDs().movedTo(test.edited) }); follows > 20 {
			t.Errorf("%s: the ids follow the edit through %d of %d nodes", test.name, follows, all)
		}
	}
}
