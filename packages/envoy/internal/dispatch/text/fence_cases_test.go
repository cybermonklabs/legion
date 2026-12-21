package text

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text/fencecases"
)

// TestCodeBlockLinesReadsTheFenceCases reads the shared fence cases (testdata/cases/fences.json),
// each a text and what one of its lines is as CommonMark reads it: "opens" for the opening fence of
// a fenced code block, "closes" for its closing fence, "code" for any other line of a code block,
// and "prose" for a line outside every code block. CodeBlockLines holds the line exactly where it
// is no prose, and answers one entry for each line strings.Split cuts.
func TestCodeBlockLinesReadsTheFenceCases(t *testing.T) {
	t.Parallel()
	for _, c := range fencecases.Read(t, "testdata/cases/fences.json") {
		lines := c.Lines
		code := CodeBlockLines(c.Text)
		if len(code) != len(lines) {
			t.Fatalf("%s: CodeBlockLines(%q) answers %d lines, want %d", c.Name, c.Text, len(code), len(lines))
		}
		if want := c.Reads != "prose"; code[c.Line] != want {
			t.Errorf("%s: CodeBlockLines(%q) holds line %d (%q) as code: %t, want %t (reads %s)",
				c.Name, c.Text, c.Line, lines[c.Line], code[c.Line], want, c.Reads)
		}
	}
}
