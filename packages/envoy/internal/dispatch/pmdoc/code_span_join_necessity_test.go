package pmdoc

import (
	"strings"
	"testing"
)

// A code line ending stays a space only where the run's final writing needs it: written there as
// the line ending again, with every other line ending as the render finally wrote it, it would
// change the paragraph or the blocks after it. A line ending joined while the line under it stood
// alone, which a later join of that line made harmless, is written as it is again, LF or CRLF.
// Each row's code is written from the span's first line, and again after a line `q`: a setext
// underline makes the whole paragraph above it a heading, and Go's reader takes only the line
// above a delimiter row as its header row.
func TestCodeSpanJoinsUseTheFinalRealLines(t *testing.T) {
	t.Parallel()
	const template = "x `probe`\n\nnext\n\n# h\n"
	for _, row := range []struct{ name, code, want string }{
		// "---" under "x `a|b" underlines a setext heading, so that line ending joins. Under the
		// joined "x `a|b ---", a header row of two cells, "|-" is a delimiter row of one, which
		// opens no table, so its line ending stays, though under "---" alone, of one cell, it
		// would open one.
		{"one-cell delimiter row", "a|b\n---\n|-\nc", "a|b ---\n|-\nc"},
		// Under "x `a|b ---", "-|-" is a delimiter row of two cells under a header row of two, so
		// that line ending joins. Under "x `a|b", the joined "--- -|-" is no setext underline, no
		// delimiter row and no thematic break, so the first line ending, which "---" alone would
		// change, stays.
		{"two-cell delimiter row", "a|b\n---\n-|-\nc", "a|b\n--- -|-\nc"},
	} {
		for _, prefix := range []struct{ name, code string }{{"first line", ""}, {"after q", "q\n"}} {
			for _, eol := range []struct{ name, text string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
				t.Run(row.name+"/"+prefix.name+"/"+eol.name, func(t *testing.T) {
					code := strings.ReplaceAll(prefix.code+row.code, "\n", eol.text)
					wantCode := strings.ReplaceAll(prefix.code+row.want, "\n", eol.text)
					markdown, err := Render(codeBudgetDocument(t, template, code))
					if err != nil {
						t.Fatal(err)
					}
					if want := "x `" + wantCode + "`\n\nnext\n\n# h\n"; markdown != want {
						t.Fatalf("Render() = %q, want %q", markdown, want)
					}
					back, err := Parse(markdown)
					if err != nil {
						t.Fatalf("Go refuses %q: %v", markdown, err)
					}
					if want := codeBudgetDocument(t, template, wantCode); !back.Equal(want) {
						got, _ := back.JSON()
						expected, _ := want.JSON()
						t.Fatalf("Go reads %q as %s, want %s", markdown, got, expected)
					}
				})
			}
		}
	}
}
