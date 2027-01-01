package text

import (
	"strings"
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

func TestDropFencesReadsTheFenceCases(t *testing.T) {
	t.Parallel()
	for _, c := range fencecases.Read(t, "testdata/cases/fences.json") {
		got := DropFences(c.Text, func(string, string) bool { return false })
		if got != c.Text {
			t.Errorf("%s: DropFences changed a rejected fence case: got %q, want %q", c.Name, got, c.Text)
		}
		if c.Fenced {
			got = DropFences(c.Text, func(string, string) bool { return true })
			line := c.Lines[c.Line]
			if strings.Count(got, line) >= strings.Count(c.Text, line) {
				t.Errorf("%s: DropFences kept fenced line %d (%q): %q", c.Name, c.Line, line, got)
			}
		}
	}
}
