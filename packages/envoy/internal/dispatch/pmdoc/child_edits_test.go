package pmdoc

import (
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// childEditsMarker is the text of the first paragraph of each document
// TestRecordChildEditsForTestReportsEachCallOfTheWritesItSelects writes and selects, which no other
// test writes.
const childEditsMarker = "the child edits test selects this document"

// holdsChildEditsMarker is whether written begins with a paragraph of childEditsMarker alone.
func holdsChildEditsMarker(written *Node) bool {
	if len(written.Children) == 0 {
		return false
	}
	first := written.Children[0]
	return first.Type == "paragraph" && len(first.Children) == 1 && first.Children[0].Text == childEditsMarker
}

// RecordChildEditsForTest reports each call a write it selects makes to a fragment's children, in
// the order ygo receives them, and nothing of a write it does not select. Replacing the middle one
// of three paragraphs with a heading reads the three; reads the first and the last paragraph's
// children to choose which end to keep first, and each again as it keeps it; deletes the middle
// paragraph at index 1; inserts the heading's text into the heading the write builds; and inserts
// the heading at index 1. Replacing the heading with a paragraph again is the same, with the
// paragraph's text. Two recorders that select the same write each take all of its calls, and one
// that selects none takes none; a write of a document no recorder selects reports to none of them;
// a restored recorder takes no later write's calls, and a second restore changes nothing.
func TestRecordChildEditsForTestReportsEachCallOfTheWritesItSelects(t *testing.T) {
	t.Parallel()
	parse := func(markdown string) *Node {
		t.Helper()
		tree, err := ParseRendering(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		return tree
	}
	paragraphs := parse(childEditsMarker + "\n\na\n\na\n")
	withHeading := parse(childEditsMarker + "\n\n# b\n\na\n")
	if !holdsChildEditsMarker(paragraphs) || !holdsChildEditsMarker(withHeading) {
		t.Fatalf("the row's documents do not begin with the marker: %v and %v", paragraphs, withHeading)
	}
	unmarked := parse("a\n\na\n\na\n")
	if holdsChildEditsMarker(unmarked) {
		t.Fatalf("a document without the marker is selected: %v", unmarked)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	writeUpdate(t, doc, fragment, paragraphs)
	other := crdt.New()
	otherFragment := other.GetXmlFragment("prosemirror")
	writeUpdate(t, other, otherFragment, unmarked)
	want := []ChildEdit{
		{Kind: ChildRead, Count: 3},
		{Kind: ChildRead, Count: 1},
		{Kind: ChildRead, Count: 1},
		{Kind: ChildRead, Count: 1},
		{Kind: ChildRead, Count: 1},
		{Kind: ChildDelete, Index: 1, Count: 1},
		{Kind: ChildInsert, Index: 0, Count: 1},
		{Kind: ChildInsert, Index: 1, Count: 1},
	}

	var first, second, none []ChildEdit
	restoreFirst := RecordChildEditsForTest(holdsChildEditsMarker, func(edit ChildEdit) { first = append(first, edit) })
	defer restoreFirst()
	restoreSecond := RecordChildEditsForTest(holdsChildEditsMarker, func(edit ChildEdit) { second = append(second, edit) })
	defer restoreSecond()
	restoreNone := RecordChildEditsForTest(func(*Node) bool { return false }, func(edit ChildEdit) { none = append(none, edit) })
	defer restoreNone()

	writeUpdate(t, doc, fragment, withHeading)
	if !slices.Equal(first, want) || !slices.Equal(second, want) || len(none) != 0 {
		t.Fatalf("replacing the middle paragraph with a heading reported %v and %v to the two recorders that select it, and %v to the one that selects nothing; want %v, %v and none",
			first, second, none, want, want)
	}

	writeUpdate(t, other, otherFragment, parse("a\n\n# b\n\na\n"))
	if len(first) != len(want) || len(second) != len(want) || len(none) != 0 {
		t.Fatalf("a write of a document no recorder selects reported to one of them: %v, %v and %v", first, second, none)
	}

	restoreSecond()
	writeUpdate(t, doc, fragment, paragraphs)
	if !slices.Equal(first[len(want):], want) || len(second) != len(want) {
		t.Fatalf("replacing the heading with a paragraph reported %v to the standing recorder and %v more to the restored one; want %v and none",
			first[len(want):], second[len(want):], want)
	}

	restoreFirst()
	restoreFirst()
	writeUpdate(t, doc, fragment, withHeading)
	if len(first) != 2*len(want) || len(second) != len(want) || len(none) != 0 {
		t.Fatalf("a write after both recorders were restored reported to one of them: %v, %v and %v", first, second, none)
	}
}
