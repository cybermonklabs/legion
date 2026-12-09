package pmdoc

import (
	"strings"
	"testing"
)

// A code line ending stays a space only where the run's final writing needs it: written there as
// the line ending again, with every other line ending as the render finally wrote it, it would
// change the paragraph or the blocks after it. A line ending joined while the line under it stood
// alone, which a later join of that line made harmless, is written as it is again, LF or CRLF.
// The one-cell and two-cell rows are written from the span's first line, and again after a
// line `q`: a setext underline makes the whole paragraph above it a heading, and Go's reader
// takes only the line above a delimiter row as its header row.
//
// At the top level, the line `---`, `***` or `===` under `x `a|b` changes the paragraph only
// until `-|-`, a delimiter row of as many cells as that line, is run onto it, so the final writing
// needs that one space and writes the first line ending as it is (m1 to m3, and m4 with CRLF).
// In a quote and a list item the lines after the first are lazy: `---`, `***` and `- - -` there
// are thematic breaks that end the container, so the first line ending stays a space, and a lazy
// line heads no table and underlines no heading, so the line ending before `-|-` stays, and m3
// keeps both. m5 and m6 are controls: in every place their first line ending stays a space,
// since Go reads it otherwise written as it is.
func TestCodeSpanJoinsUseTheFinalRealLines(t *testing.T) {
	t.Parallel()
	const (
		top   = "x `probe`\n\nnext\n\n# h\n"
		quote = "> x `probe`\n\nnext\n"
		list  = "- x `probe`\n\nnext\n"
	)
	for _, row := range []struct {
		name, template, value, code string
		// firstEnding, where set, asserts a retained line ending or a necessarily joined space.
		firstEnding string
	}{
		{"top/m1", top, "a|b\n---\n-|-\nc", "a|b\n--- -|-\nc", "\n"},
		{"top/m2", top, "a|b\n***\n-|-\nc", "a|b\n*** -|-\nc", "\n"},
		{"top/m3", top, "a|b\n===\n-|-\nc", "a|b\n=== -|-\nc", "\n"},
		{"top/m4", top, "a|b\r\n---\r\n-|-\r\nc", "a|b\r\n--- -|-\r\nc", "\r\n"},
		{"top/m5", top, "b\n---\n-|-\nc", "b ---\n-|-\nc", " "},
		{"top/m6", top, "a|b\n- - -\n-|-\nc", "a|b - - - -|-\nc", " "},
		{"quote/m1", quote, "a|b\n---\n-|-\nc", "a|b ---\n-|-\nc", ""},
		{"quote/m2", quote, "a|b\n***\n-|-\nc", "a|b ***\n-|-\nc", ""},
		{"quote/m3", quote, "a|b\n===\n-|-\nc", "a|b\n===\n-|-\nc", ""},
		{"quote/m4", quote, "a|b\r\n---\r\n-|-\r\nc", "a|b ---\r\n-|-\r\nc", ""},
		{"quote/m5", quote, "b\n---\n-|-\nc", "b ---\n-|-\nc", " "},
		{"quote/m6", quote, "a|b\n- - -\n-|-\nc", "a|b - - -\n-|-\nc", " "},
		{"list/m1", list, "a|b\n---\n-|-\nc", "a|b ---\n-|-\nc", ""},
		{"list/m2", list, "a|b\n***\n-|-\nc", "a|b ***\n-|-\nc", ""},
		{"list/m3", list, "a|b\n===\n-|-\nc", "a|b\n===\n-|-\nc", ""},
		{"list/m4", list, "a|b\r\n---\r\n-|-\r\nc", "a|b ---\r\n-|-\r\nc", ""},
		{"list/m5", list, "b\n---\n-|-\nc", "b ---\n-|-\nc", " "},
		{"list/m6", list, "a|b\n- - -\n-|-\nc", "a|b - - -\n-|-\nc", " "},
		// "---" under "x `a|b" underlines a setext heading, so that line ending joins. Under
		// the joined "x `a|b ---", a header row of two cells, "|-" is a delimiter row of one,
		// which opens no table, so its line ending stays, though under "---" alone, of one
		// cell, it would open one.
		{"one-cell/first-line/LF", top, "a|b\n---\n|-\nc", "a|b ---\n|-\nc", ""},
		{"one-cell/first-line/CRLF", top, "a|b\r\n---\r\n|-\r\nc", "a|b ---\r\n|-\r\nc", ""},
		{"one-cell/after-q/LF", top, "q\na|b\n---\n|-\nc", "q\na|b ---\n|-\nc", ""},
		{"one-cell/after-q/CRLF", top, "q\r\na|b\r\n---\r\n|-\r\nc", "q\r\na|b ---\r\n|-\r\nc", ""},
		// Under "x `a|b ---", "-|-" is a delimiter row of two cells under a header row of two,
		// so that line ending joins. Under "x `a|b", the joined "--- -|-" is no setext
		// underline, no delimiter row and no thematic break, so the first line ending, which
		// "---" alone would change, stays. top/m1 and top/m4 are these rows from the span's
		// first line.
		{"two-cell/after-q/LF", top, "q\na|b\n---\n-|-\nc", "q\na|b\n--- -|-\nc", ""},
		{"two-cell/after-q/CRLF", top, "q\r\na|b\r\n---\r\n-|-\r\nc", "q\r\na|b\r\n--- -|-\r\nc", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			markdown, err := Render(codeBudgetDocument(t, row.template, row.value))
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Replace(row.template, "probe", row.code, 1); markdown != want {
				t.Fatalf("Render() = %q, want %q", markdown, want)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Go refuses %q: %v", markdown, err)
			}
			if want := codeBudgetDocument(t, row.template, row.code); !back.Equal(want) {
				got, _ := back.JSON()
				expected, _ := want.JSON()
				t.Fatalf("Go reads %q as %s, want %s", markdown, got, expected)
			}
			if row.firstEnding == "" {
				return
			}
			first := strings.IndexAny(row.value, "\r\n")
			if !strings.HasPrefix(row.code, row.value[:first]+row.firstEnding) {
				t.Fatalf("Go writes the code as %q, want its first line ending as %q", row.code, row.firstEnding)
			}
			if row.firstEnding == " " {
				ending := row.value[first : first+1]
				if ending == "\r" {
					ending = "\r\n"
				}
				restored := row.value[:first] + ending + row.code[first+1:]
				again := strings.Replace(row.template, "probe", restored, 1)
				if back, err := Parse(again); err == nil && back.Equal(codeBudgetDocument(t, row.template, restored)) {
					t.Fatalf("control: Go reads %q with its first line ending as it is, so the space is not needed", again)
				}
			}
		})
	}
}
