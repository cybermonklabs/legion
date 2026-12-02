package docs

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func proseFixture1MiB(t *testing.T) string { return proseMarkdown(t, 1<<20) }

func proseFixture100KiB(t *testing.T) string { return proseMarkdown(t, 100<<10) }

// proseMarkdown takes whole sections from the browser memory test's fixture (9819785f), up to size bytes.
func proseMarkdown(t *testing.T, size int) string {
	t.Helper()
	padding := " " + strings.Repeat("word ", 279) + "word"
	var markdown, next strings.Builder
	for section := 0; ; section++ {
		next.Reset()
		fmt.Fprintf(&next, "## Section %d\n\n", section)
		fmt.Fprintf(&next, "Paragraph %d holds **bold text**, `inline code`, *emphasis* and a "+
			"[link](https://example.com/%d) among the ordinary words a spec's paragraph runs to.%s\n\n",
			section, section, padding)
		next.WriteString("- the first item\n- the second item with `code`\n- the third item\n\n")
		fmt.Fprintf(&next, "| Column | Value |\n| --- | --- |\n| row %d | cell |\n| other | cell |\n\n", section)
		next.WriteString("```go\nfunc example() int {\n\treturn 1\n}\n```\n\n")
		if markdown.Len()+next.Len() > size {
			break
		}
		markdown.WriteString(next.String())
	}
	if measured := pmdoc.MeasureDocument(markdown.String()); !measured.Counted || measured.Bytes > pmdoc.MaxDocumentBytes || measured.Elements > pmdoc.MaxDocumentElements {
		t.Fatalf("%d bytes of prose measure %+v, past a bound an upload obeys", size, measured)
	}
	return markdown.String()
}

func TestTheProseFixturesMeasureAsPlanned(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		text string
		want pmdoc.DocumentSize
	}{
		{"1 MiB", proseFixture1MiB(t), pmdoc.DocumentSize{Bytes: 1_048_360, Elements: 57_600, Counted: true}},
		{"100 KiB", proseFixture100KiB(t), pmdoc.DocumentSize{Bytes: 101_112, Elements: 5_568, Counted: true}},
	} {
		got := pmdoc.MeasureDocument(row.text)
		t.Logf("%s fixture: %d elements, %d bytes", row.name, got.Elements, got.Bytes)
		if got != row.want {
			t.Errorf("%s fixture measures %+v, want %+v", row.name, got, row.want)
		}
	}
}
