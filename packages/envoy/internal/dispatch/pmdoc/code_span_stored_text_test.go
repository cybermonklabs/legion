package pmdoc

import (
	"strings"
	"testing"
)

// An edit stores this renderer's own rendering of the tree it wrote and judges that text as an
// upload of it is judged (RefuseMisreadStored), against the tree it was written from. Where the
// renderer writes a code span's line ending as a space, because the line after it would change
// the paragraph (codeLinesWritten), a reader reads that space as the code's: the text reads back
// as the tree the render wrote, not as the tree the edit holds, and is not refused for it.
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
		})
	}
}
