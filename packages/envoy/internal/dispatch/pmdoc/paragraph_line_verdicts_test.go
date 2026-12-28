package pmdoc

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
)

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

func goParagraphLineVerdict(markdown string) *int {
	if _, err := Parse(lineending.ToLF(markdown)); err == nil {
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
		if end == len(markdown) {
			break
		}
		if _, err := Parse(lineending.ToLF(markdown[:end])); err != nil {
			break
		}
	}
	return &line
}

func TestParagraphLineNamesAreGos(t *testing.T) {
	t.Parallel()
	fixture := readParagraphLineVerdictsFixture(t)
	if len(fixture.NamedLines) == 0 {
		t.Fatal("testdata/paragraph-line-verdicts.json holds no named line")
	}
	for _, row := range fixture.NamedLines {
		if _, err := Parse(lineending.ToLF(row.Markdown)); err == nil {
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

func goNamedLine(markdown string) int {
	count := 0
	for range strings.Lines(markdown) {
		count++
	}
	for k := 1; k < count; k++ {
		if _, err := Parse(lineending.ToLF(escapeColonsAfterLine(markdown, k))); err != nil {
			return k
		}
	}
	return count
}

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

func describeParagraphLineVerdict(line *int) string {
	if line == nil {
		return "taken"
	}
	return fmt.Sprintf("refused at line %d", *line)
}
