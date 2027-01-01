package text

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/fencecases"
)

func TestCodeBlockLinesReadsTheFenceCases(t *testing.T) {
	t.Parallel()
	for _, c := range fencecases.Read(t, "testdata/cases/fences.json") {
		lines := c.Lines
		code, _ := CodeBlockLines(c.Text)
		if len(code) != len(lines) {
			t.Fatalf("%s: CodeBlockLines(%q) answers %d lines, want %d", c.Name, c.Text, len(code), len(lines))
		}
		if want := c.Reads != "prose"; code[c.Line] != want {
			t.Errorf("%s: CodeBlockLines(%q) holds line %d (%q) as code: %t, want %t (reads %s)",
				c.Name, c.Text, c.Line, lines[c.Line], code[c.Line], want, c.Reads)
		}
	}
}
