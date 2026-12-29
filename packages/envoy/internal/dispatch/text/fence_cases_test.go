package text

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text/fencecases"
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

func TestFencesReadsTheFenceCases(t *testing.T) {
	t.Parallel()
	for _, c := range fencecases.Read(t, "testdata/cases/fences.json") {
		start := 0
		for _, line := range c.Lines[:c.Line] {
			start += len(line) + 1
		}
		reads := ""
		for _, fence := range Fences(c.Text) {
			body := fence.Start + strings.Index(c.Text[fence.Start:fence.End], "\n") + 1
			switch end := start + len(c.Lines[c.Line]); {
			case end < fence.Start || start >= fence.End:
			case start < body:
				reads = "opens"
			case start < body+len(fence.Body):
				reads = "code"
			case !fence.Open:
				reads = "closes"
			}
		}
		if c.Fenced != (reads != "") || c.Fenced && reads != c.Reads {
			t.Errorf("%s: Fences(%q) reads line %d (%q) as %q, want %q, fenced %t", c.Name, c.Text, c.Line, c.Lines[c.Line], reads, c.Reads, c.Fenced)
		}
	}
}
