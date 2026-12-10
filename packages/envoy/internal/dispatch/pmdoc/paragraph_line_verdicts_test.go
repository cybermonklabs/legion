package pmdoc

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// paragraphLineVerdictsFixture is testdata/paragraph-line-verdicts.json. Each row of rows names
// its case and gives a markdown and Go's verdict on it, refusedLine, which is null where the
// markdown is taken (TestParagraphLineVerdictsAreGos says what the rows hold and how a verdict is
// measured). Each row of namedLines names its case and gives a markdown Go refuses and the line
// its refusal names (TestParagraphLineNamesAreGos says how that line is measured).
type paragraphLineVerdictsFixture struct {
	Rows []struct {
		Case        string `json:"case"`
		Markdown    string `json:"markdown"`
		RefusedLine *int   `json:"refusedLine"`
	} `json:"rows"`
	NamedLines []struct {
		Case     string `json:"case"`
		Markdown string `json:"markdown"`
		Line     int    `json:"line"`
	} `json:"namedLines"`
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
		// The whole markdown is known refused, so its parse is not repeated.
		if end == len(markdown) {
			break
		}
		if _, err := Parse(LineFeeds(markdown[:end])); err != nil {
			break
		}
	}
	return &line
}

// namedLines holds, for each markdown Go refuses, the line a reader's refusal names. Go's refusal
// message names no line for most directive refusals (only a typed opening that continues a
// paragraph, and an HTML block, name one), so the test measures the line Go refuses with Go's
// reader alone: the smallest k for which Parse of LineFeeds of the markdown still refuses it with
// a backslash inserted before the first `:` of each line after line k. A line with no colon is
// unchanged, and a backslash before a colon makes that line plain text in both readers, so k is
// the first line whose directive-like text Go refuses. The two measures differ where a line is
// refused only once another line follows it, as `:::` then spaces or a tab four columns past a
// paragraph's prefixes is: the table's verdict is the line that follows, and the named line is
// the `:::` line. The browser editor's strict reader is held to the same list by the message it
// throws, which starts `line <n>:` (packages/proof-editor/tests/paragraph-line-verdicts.test.ts).
func TestParagraphLineNamesAreGos(t *testing.T) {
	t.Parallel()
	fixture := readParagraphLineVerdictsFixture(t)
	if len(fixture.NamedLines) == 0 {
		t.Fatal("testdata/paragraph-line-verdicts.json holds no named line")
	}
	for _, row := range fixture.NamedLines {
		if _, err := Parse(LineFeeds(row.Markdown)); err == nil {
			t.Errorf("%s: Parse of %q takes it, want a refusal naming line %d",
				row.Case, row.Markdown, row.Line)
			continue
		}
		if got := goNamedLine(row.Markdown); got != row.Line {
			t.Errorf("%s: Parse of %q refuses line %d, want line %d",
				row.Case, row.Markdown, got, row.Line)
		}
	}
}

// goNamedLine is the line Parse refuses in markdown, which it refuses: the smallest k for which it
// still refuses markdown with a backslash before the first colon of each line after line k.
func goNamedLine(markdown string) int {
	count := 0
	for range strings.Lines(markdown) {
		count++
	}
	for k := 1; k < count; k++ {
		if _, err := Parse(LineFeeds(escapeColonsAfterLine(markdown, k))); err != nil {
			return k
		}
	}
	// With no line after the last one the text is markdown itself, which Parse refuses.
	return count
}

// escapeColonsAfterLine is markdown with a backslash before the first colon of each line after
// line k.
func escapeColonsAfterLine(markdown string, k int) string {
	var text strings.Builder
	text.Grow(len(markdown) + strings.Count(markdown, "\n") + 1)
	line := 0
	for current := range strings.Lines(markdown) {
		line++
		colon := strings.IndexByte(current, ':')
		if line <= k || colon < 0 {
			text.WriteString(current)
			continue
		}
		text.WriteString(current[:colon])
		text.WriteByte('\\')
		text.WriteString(current[colon:])
	}
	return text.String()
}

// describeParagraphLineVerdict is a verdict as a failure names it: taken, or the line refused.
func describeParagraphLineVerdict(line *int) string {
	if line == nil {
		return "taken"
	}
	return fmt.Sprintf("refused at line %d", *line)
}
