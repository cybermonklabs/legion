package pmdoc

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// paragraphLineVerdictsFixture is testdata/paragraph-line-verdicts.json: each row names its case
// and gives a markdown and Go's verdict on it, refusedLine, which is null where the markdown is
// taken (TestParagraphLineVerdictsAreGos says what the rows hold and how a verdict is measured).
type paragraphLineVerdictsFixture struct {
	Rows []struct {
		Case        string `json:"case"`
		Markdown    string `json:"markdown"`
		RefusedLine *int   `json:"refusedLine"`
	} `json:"rows"`
}

// readParagraphLineVerdictsFixture reads testdata/paragraph-line-verdicts.json.
func readParagraphLineVerdictsFixture(t *testing.T) paragraphLineVerdictsFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/paragraph-line-verdicts.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture paragraphLineVerdictsFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture
}

// The rows put a directive-like line on a paragraph's later line inside a quote, a list item in a
// quote, nested quotes, a task item in a quote and a task item in a list in a quote, the checkbox
// on its own line and on the text's line, less than four columns past the containers' prefixes
// and four or more: a text directive (`:0{x}`), a leaf directive (`::x`), a typed opening
// (`:::requirement{#r}`), `:x` with no brace, `:::` alone and plain text, with a few more shapes
// beside them (a lazy line, a tab, a no-break space, an escaped colon, an ordered item, a
// footnote, a typed block). The browser editor's strict reader is held to the same rows
// (packages/proof-editor/tests/paragraph-line-verdicts.test.ts).
//
// A reader's verdict on a row is taken (null) when it reads the whole markdown, else the line it
// refuses: the smallest k for which it refuses the markdown's first k lines, the text up to and
// including the k-th line feed. Go's refusal names no line for most directive refusals, so both
// languages measure the line this way rather than read it from the message. Parse of LineFeeds of
// the text, the server's write path, gives each row the verdict the fixture holds.
func TestParagraphLineVerdictsAreGos(t *testing.T) {
	t.Parallel()
	fixture := readParagraphLineVerdictsFixture(t)
	if len(fixture.Rows) == 0 {
		t.Fatal("testdata/paragraph-line-verdicts.json holds no row")
	}
	for _, row := range fixture.Rows {
		got := describeParagraphLineVerdict(goParagraphLineVerdict(row.Markdown))
		if want := describeParagraphLineVerdict(row.RefusedLine); got != want {
			t.Errorf("%s: Parse of %q gives %s, want %s", row.Case, row.Markdown, got, want)
		}
	}
}

// goParagraphLineVerdict is Parse's verdict on markdown, read through LineFeeds: nil when it reads
// the whole markdown, else the smallest k for which it refuses the markdown's first k lines.
func goParagraphLineVerdict(markdown string) *int {
	if _, err := Parse(LineFeeds(markdown)); err == nil {
		return nil
	}
	line, end := 0, 0
	for end < len(markdown) {
		line++
		if next := strings.IndexByte(markdown[end:], '\n'); next >= 0 {
			end += next + 1
		} else {
			end = len(markdown)
		}
		if _, err := Parse(LineFeeds(markdown[:end])); err != nil {
			break
		}
	}
	return &line
}

// describeParagraphLineVerdict is a verdict as a failure names it: taken, or the line refused.
func describeParagraphLineVerdict(line *int) string {
	if line == nil {
		return "taken"
	}
	return fmt.Sprintf("refused at line %d", *line)
}
