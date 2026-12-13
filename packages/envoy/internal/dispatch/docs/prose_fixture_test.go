package docs

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func proseFixture1MiB(t *testing.T) string { return proseMarkdown(t, 1<<20) }

func proseFixture100KiB(t *testing.T) string { return proseMarkdown(t, 100<<10) }

// proseMarkdown is as many whole sections as a document stored within size bytes holds, each a
// heading, a paragraph with inline marks, a list, a table and a code block (writeProseSection): the
// store measures the document's rendering, so the sections are counted by their rendered bytes.
func proseMarkdown(t testing.TB, size int) string {
	t.Helper()
	text := proseSections(proseSectionsWithin(t, size))
	if measured := pmdoc.MeasureDocument(text); !measured.Counted || measured.Bytes > pmdoc.MaxDocumentBytes || measured.Elements > pmdoc.MaxDocumentElements {
		t.Fatalf("%d bytes of prose measure %+v, past a bound an upload obeys", size, measured)
	}
	return text
}

// prosePadding lengthens each section's paragraph to the size of a spec's.
var prosePadding = " " + strings.Repeat("word ", 279) + "word"

func proseSections(count int) string {
	var markdown strings.Builder
	for section := range count {
		writeProseSection(&markdown, section, prosePadding)
	}
	return markdown.String()
}

// proseSectionsWithin is how many whole sections' rendering fits in size bytes. A section renders
// to the same bytes wherever it stands, and how many they are depends only on how many digits its
// number has, so one section of each width is rendered; a line feed parts each from the next.
func proseSectionsWithin(t testing.TB, size int) int {
	t.Helper()
	width := map[int]int{}
	rendered := -1
	for section := 0; ; section++ {
		digits := len(strconv.Itoa(section))
		bytes, measured := width[digits]
		if !measured {
			var one strings.Builder
			writeProseSection(&one, section, prosePadding)
			bytes = len(renderedMarkdown(t, one.String())) + 1
			width[digits] = bytes
		}
		if rendered+bytes > size {
			return section
		}
		rendered += bytes
	}
}

func renderedMarkdown(t testing.TB, markdown string) string {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("read the prose: %v", err)
	}
	rendered, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render the prose: %v", err)
	}
	return rendered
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

// Each prose fixture is the largest whole-section document the store holds within its size: its
// rendering fits and one more section's does not, the rendering stays within the element bound,
// and every section holds its heading, marked paragraph, list, table and code block, in order.
func TestTheProseFixturesMeasureAsPlanned(t *testing.T) {
	t.Parallel()
	shape := []string{"heading", "paragraph", "bullet_list", "table", "code_block"}
	for _, row := range []struct {
		name string
		size int
	}{
		{"1 MiB", 1 << 20},
		{"100 KiB", 100 << 10},
	} {
		sections := proseSectionsWithin(t, row.size)
		text := proseMarkdown(t, row.size)
		rendered := renderedMarkdown(t, text)
		measured := pmdoc.MeasureDocument(rendered)
		next := len(renderedMarkdown(t, proseSections(sections+1)))
		t.Logf("%s fixture: %d sections, %d bytes written, %d rendered, %d elements; one more section renders %d bytes",
			row.name, sections, len(text), len(rendered), measured.Elements, next)
		if len(rendered) > row.size || next <= row.size {
			t.Errorf("%s fixture renders %d bytes and with one more section %d, want the first within %d and the second past it", row.name, len(rendered), next, row.size)
		}
		if !measured.Counted || measured.Bytes > pmdoc.MaxDocumentBytes || measured.Elements > pmdoc.MaxDocumentElements {
			t.Errorf("%s fixture's rendering measures %+v, past a bound an upload obeys", row.name, measured)
		}
		tree := markdownReading(t, text)
		if len(tree.Children) != sections*len(shape) {
			t.Fatalf("%s fixture holds %d blocks, want %d sections of %d", row.name, len(tree.Children), sections, len(shape))
		}
		for index, block := range tree.Children {
			if want := shape[index%len(shape)]; block.Type != want {
				t.Fatalf("%s fixture's block %d is a %s, want a %s", row.name, index, block.Type, want)
			}
		}
	}
}
