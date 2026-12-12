package pmdoc

import (
	"slices"
	"strings"
	"testing"
)

// An edit stores this renderer's own rendering of the tree it wrote and judges that text as an
// upload of it is judged (RefuseMisreadStored), against the tree it was written from. Where the
// renderer writes a code span's line ending as a space, because the line after it would change
// the paragraph (codeLinesWritten), a reader reads that space as the code's: the text reads back
// as the tree the render wrote, not as the tree the edit holds, and is not refused for it. Only
// this renderer's own bytes are judged so: the same join written with another fence is refused.
func TestCodeSpanJoinedLineEndingPassesTheStoredTextCheck(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, template string }{
		{name: "at the top level", template: "x `probe` y\n"},
		{name: "in a list item", template: "- x `probe` y\n"},
		{name: "in a quote", template: "> x `probe` y\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree := codeBudgetDocument(t, row.template, "b\n# c")
			markdown, err := Render(tree)
			if err != nil {
				t.Fatalf("Render() = %v", err)
			}
			if !strings.Contains(markdown, "`b # c`") {
				t.Fatalf("Render() = %q, want the code's line ending written as a space", markdown)
			}
			verdict, err := RefuseMisreadStored(nil, "", tree, markdown)
			if err != nil || verdict.Refusal != nil {
				t.Fatalf("RefuseMisreadStored(%q) = %+v, %v; want no refusal", markdown, verdict, err)
			}
			if err := RefuseMisreadDocument(tree); err != nil {
				t.Fatalf("RefuseMisreadDocument() = %v", err)
			}
			other := strings.Replace(markdown, "`b # c`", "``b # c``", 1)
			verdict, err = RefuseMisreadStored(nil, "", tree, other)
			if err != nil || verdict.Refusal == nil {
				t.Fatalf("RefuseMisreadStored(%q) = %+v, %v; want a refusal of a text this renderer does not write", other, verdict, err)
			}
		})
	}
}

// An edit's check excuses a block that the text stored before already read back otherwise, under
// the same block id, the same way (storedMisreadsOf). That text is this renderer's too, so a joined
// code line ending in it is no misread the check keeps: the old misread beside it is excused, the
// joined code line ending in the text stored now refuses nothing, and nothing else is excused.
func TestCodeSpanJoinedLineEndingBesideAnOldMisreadIsNotExcused(t *testing.T) {
	t.Parallel()
	before := codeBudgetDocument(t, "| h |\n| :- |\n| old |\n\nx `probe` y\n", "b\n# c")
	EnsureBlockIDs(before)
	stale := before.Children[0].Children[1].Children[0]
	alignment := attrsOf[TableCellAttrs](stale.Attrs.Core)
	alignment.Alignment = Some("center")
	stale.Attrs.Core = alignment
	previous, err := Render(before)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(previous, "`b # c`") {
		t.Fatalf("Render(before) = %q, want the code's line ending written as a space", previous)
	}
	after := cloneNode(before)
	after.Children = append(after.Children, &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "z"}}})
	EnsureBlockIDs(after)
	markdown, err := Render(after)
	if err != nil {
		t.Fatal(err)
	}
	verdict, err := RefuseMisreadStored(before, previous, after, markdown)
	if err != nil || verdict.Refusal != nil {
		t.Fatalf("RefuseMisreadStored(%q) = %+v, %v; want no refusal", markdown, verdict, err)
	}
	if want := []StoredMisread{{Block: stale.ID(), Kind: "table_cell alignment"}}; !slices.Equal(verdict.Excused, want) {
		t.Errorf("excused %+v, want only the old alignment %+v", verdict.Excused, want)
	}
}
