package text

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TestCodeBlockLinesReadsTheFenceCases reads the shared fence cases (testdata/cases/fences.json),
// each a text and what one of its lines is as CommonMark reads it: "opens" for the opening fence of
// a fenced code block, "closes" for its closing fence, "code" for any other line of a code block,
// and "prose" for a line outside every code block. CodeBlockLines holds the line exactly where it
// is no prose, and answers one entry for each line strings.Split cuts.
func TestCodeBlockLinesReadsTheFenceCases(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/cases/fences.json")
	if err != nil {
		t.Fatalf("read the fence cases: %v", err)
	}
	var cases []struct {
		Name  string `json:"name"`
		Text  string `json:"text"`
		Line  int    `json:"line"`
		Reads string `json:"reads"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d fence cases: %v", len(cases), err)
	}
	for _, c := range cases {
		lines := strings.Split(c.Text, "\n")
		code := CodeBlockLines(c.Text)
		if len(code) != len(lines) {
			t.Fatalf("%s: CodeBlockLines(%q) answers %d lines, want %d", c.Name, c.Text, len(code), len(lines))
		}
		if c.Line < 0 || c.Line >= len(lines) {
			t.Fatalf("%s: line %d is no line of %q", c.Name, c.Line, c.Text)
		}
		if want := c.Reads != "prose"; code[c.Line] != want {
			t.Errorf("%s: CodeBlockLines(%q) holds line %d (%q) as code: %t, want %t (reads %s)",
				c.Name, c.Text, c.Line, lines[c.Line], code[c.Line], want, c.Reads)
		}
	}
}
