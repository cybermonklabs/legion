package pmdoc

import (
	"os"
	"path/filepath"
	"testing"
)

// TestTheWriteParseRefusesEachDrawnShapeAsAtTheBase holds the write parse where the display read
// changed. Each row is a fixture of testdata/corpus-display holding a shape both browser engines
// draw alike and the write parse refuses: the display read draws each as those engines do
// (ReadForDisplay), but for the footnote label holding whitespace, whose drawing is still to come.
// ParseForWrite must refuse each with the reason it gave before the display read drew it, which
// each row holds as written then, so a change to what a writer is told fails here.
func TestTheWriteParseRefusesEachDrawnShapeAsAtTheBase(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, refusal string }{
		{"footnote-label-holding-whitespace", `outside Proof schema: a footnote definition whose label holds whitespace, which the browser editor's parser reads as a paragraph`},
		{"indented-code-right-after-a-quote", `outside Proof schema: an indented code block right after a quote, which the browser editor's parser splits after its first line`},
		{"indented-code-right-after-a-list", `outside Proof schema: an indented code block right after a list, which the browser editor's parser splits after its first line`},
		{"table-row-wider-than-its-table", `outside Proof schema: a table row holding 2 cells where its table has 1, written "| &amp;www.x.y_z/a|b) and more |": a cell ends at every | not written \|, in code and links too, and at a | after an even run of backslashes (\\|), and goldmark drops the cells past the table's width, which the browser editor's parser keeps; write a | inside a cell as \|, or give the header and delimiter rows as many cells as the row`},
		{"code-language-with-escapes-and-references", `outside Proof schema: a code block whose language holds a backslash escape or a character reference, which the browser editor's parser decodes and goldmark keeps as written`},
		{"html-declaration-block", `outside Proof schema: block HTML is not accepted by Proof`},
		{"footnote-definition-inside-a-typed-block", `outside Proof schema: a footnote definition inside a typed block with a list item around it, whose spacing the browser editor reads otherwise`},
		{"tabbed-html-start-inside-a-quote-or-item", `outside Proof schema: block HTML is not accepted by Proof: line 3, "  \t<div x", opens with HTML the browser editor's parser reads as a block of HTML where goldmark reads the text of a paragraph: that parser takes a tab in the line's indentation, inside the tag or after it as goldmark takes spaces, and reads a closing tag of script, pre or style as a block as well; escape the < to write it as text`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			markdown, err := os.ReadFile(filepath.Join("testdata", "corpus-display", row.name+".md"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseForWrite(string(markdown), nil); err == nil {
				t.Errorf("ParseForWrite stored %s, which it refused with %q", row.name, row.refusal)
			} else if err.Error() != row.refusal {
				t.Errorf("ParseForWrite refuses %s with\n%q\nwhere it refused it with\n%q", row.name, err.Error(), row.refusal)
			}
		})
	}
}
