package docs

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func proseFixture1MiB(t *testing.T) string { return proseMarkdown(t, 1<<20) }

func proseFixture100KiB(t *testing.T) string { return proseMarkdown(t, 100<<10) }

// proseMarkdown fills up to size bytes with whole sections, each a heading, a paragraph with inline
// marks, a list, a table and a code block (writeProseSection).
func proseMarkdown(t testing.TB, size int) string {
	t.Helper()
	markdown, _ := proseMarkdownMeasured(t, size)
	return markdown
}

func proseMarkdownMeasured(t testing.TB, size int) (string, pmdoc.DocumentSize) {
	t.Helper()
	padding := " " + strings.Repeat("word ", 279) + "word"
	var markdown, next strings.Builder
	for section := 0; ; section++ {
		next.Reset()
		writeProseSection(&next, section, padding)
		if markdown.Len()+next.Len() > size {
			break
		}
		markdown.WriteString(next.String())
	}
	text := markdown.String()
	measured := pmdoc.MeasureDocument(text, false)
	if !measured.Counted || measured.Bytes > pmdoc.MaxDocumentBytes || measured.Elements > pmdoc.MaxDocumentElements {
		t.Fatalf("%d bytes of prose measure %+v, past a bound an upload obeys", size, measured)
	}
	return text, measured
}

func writeProseSection(markdown *strings.Builder, section int, padding string) {
	fmt.Fprintf(markdown, "## Section %d\n\n", section)
	fmt.Fprintf(markdown, "Paragraph %d holds **bold text**, `inline code`, *emphasis* and a "+
		"[link](https://example.com/%d) among the ordinary words a spec's paragraph runs to.%s\n\n",
		section, section, padding)
	markdown.WriteString("- the first item\n- the second item with `code`\n- the third item\n\n")
	fmt.Fprintf(markdown, "| Column | Value |\n| --- | --- |\n| row %d | cell |\n| other | cell |\n\n", section)
	markdown.WriteString("```go\nfunc example() int {\n\treturn 1\n}\n```\n\n")
}

func TestTheProseFixturesMeasureAsPlanned(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		size int
		want pmdoc.DocumentSize
	}{
		{"1 MiB", 1 << 20, pmdoc.DocumentSize{Bytes: 1_048_360, Elements: 57_600, Counted: true}},
		{"100 KiB", 100 << 10, pmdoc.DocumentSize{Bytes: 101_112, Elements: 5_568, Counted: true}},
	} {
		_, got := proseMarkdownMeasured(t, row.size)
		t.Logf("%s fixture: %d elements, %d bytes", row.name, got.Elements, got.Bytes)
		if got != row.want {
			t.Errorf("%s fixture measures %+v, want %+v", row.name, got, row.want)
		}
	}
}
