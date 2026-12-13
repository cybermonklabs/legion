package text

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// fenceCase is one row of the shared fence cases (testdata/cases/fences.json): a text and what
// one of its lines is, as CommonMark reads it. Reads is "opens" for the opening fence of a fenced
// code block, "closes" for its closing fence, "code" for any other line of a code block and
// "prose" for a line outside every code block. The table's `fenced` column is pmdoc's to read
// (pmdoc's TestQuestionBlocksAndSearchSnippetsReadTheFenceCases).
type fenceCase struct {
	Name  string `json:"name"`
	Text  string `json:"text"`
	Line  int    `json:"line"`
	Reads string `json:"reads"`
}

// readFenceCases reads the shared fence cases, each row's line inside its text.
func readFenceCases(t *testing.T) []fenceCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/cases/fences.json")
	if err != nil {
		t.Fatalf("read the fence cases: %v", err)
	}
	var cases []fenceCase
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d fence cases: %v", len(cases), err)
	}
	for _, c := range cases {
		if lines := strings.Split(c.Text, "\n"); c.Line < 0 || c.Line >= len(lines) || lines[c.Line] == "" {
			t.Fatalf("the fence case %q names line %d of %q, which is no line of it that holds anything", c.Name, c.Line, c.Text)
		}
		switch c.Reads {
		case "opens", "closes", "code", "prose":
		default:
			t.Fatalf("the fence case %q reads %q, want opens, closes, code or prose", c.Name, c.Reads)
		}
	}
	return cases
}

// fenceCaseLine is where the row's line starts in its text and where it ends, before its line
// feed.
func fenceCaseLine(c fenceCase) (start, end int) {
	for range c.Line {
		start += strings.IndexByte(c.Text[start:], '\n') + 1
	}
	end = len(c.Text)
	if next := strings.IndexByte(c.Text[start:], '\n'); next >= 0 {
		end = start + next
	}
	return start, end
}

// blockHolding reports whether a code block of ranges holds the whole of [start, end), and
// reaches whether a block holds any byte of it.
func blockHolding(ranges []CodeRange, start, end int) (holds, reaches bool) {
	for _, candidate := range ranges {
		if !candidate.Block || candidate.End <= start || candidate.Start >= end {
			continue
		}
		if candidate.Start <= start && end <= candidate.End {
			return true, true
		}
		reaches = true
	}
	return false, reaches
}

// TestCodeRangesReadTheFenceCases reads the shared fence cases (testdata/cases/fences.json) with
// CodeRanges, the one fence rule's owner: a code block holds the whole of each row's line that
// opens a fence, closes one or is code, and no code block holds any byte of a line that is prose.
// A container that ends ends the fence in it, so a line its container does not hold is read as
// any other line.
func TestCodeRangesReadTheFenceCases(t *testing.T) {
	for _, c := range readFenceCases(t) {
		start, end := fenceCaseLine(c)
		holds, reaches := blockHolding(CodeRanges(c.Text), start, end)
		if inCode := c.Reads != "prose"; holds != inCode || reaches != inCode {
			t.Errorf("%s: CodeRanges(%q) holds line %d (%q) in a code block %t, reaches it %t; want %t, the line %s",
				c.Name, c.Text, c.Line, c.Text[start:end], holds, reaches, inCode, c.Reads)
		}
	}
}
