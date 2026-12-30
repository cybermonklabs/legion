package pmdoc

import (
	"slices"
	"strings"
	"testing"
)

var nulPlaces = map[string]string{
	"text":                  "a\x00b\n",
	"a code span":           "`a\x00b`\n",
	"a heading":             "# a\x00b\n",
	"a fence's info string": "```g\x00o\nx\n```\n",
	"a fence's body":        "```go\na\x00b\n```\n",
	"a link's href":         "[l](https://example.com/a\x00b)\n",
	"a typed block's title": ":::callout{#c1 kind=\"note\" title=\"t\x00t\"}\ninside\n:::\n",
	"the character alone":   "\x00",
	"indented code":         "    a\x00b\n",
	"a table cell":          "| a\x00b |\n| --- |\n| c |\n",
}

func TestEveryReaderReadsNulAsReplacement(t *testing.T) {
	t.Parallel()
	for place, markdown := range nulPlaces {
		for _, reader := range blockMarkdownReaders() {
			t.Run(place+"/"+reader.name, func(t *testing.T) {
				doc, err := reader.parse(markdown)
				if err != nil {
					t.Fatalf("%s of %q: %v", reader.name, markdown, err)
				}
				assertNulRead(t, doc, markdown)
			})
		}
	}
}

func TestParseWithSourceStartsCountsTheCallersBytes(t *testing.T) {
	t.Parallel()
	markdown := "\x00\x00\x00\n\nshort\nline two of para long\n\n# heading long\n"
	doc, starts, err := ParseWithSourceStarts(markdown)
	if err != nil {
		t.Fatalf("ParseWithSourceStarts(%q): %v", markdown, err)
	}
	if len(starts) != len(doc.Children) {
		t.Fatalf("ParseWithSourceStarts(%q) read %d children and %d starts", markdown, len(doc.Children), len(starts))
	}
	want := []string{"\x00\x00\x00\n", "short\nline two of para long\n", "# heading long\n"}
	if len(starts) != len(want) {
		t.Fatalf("ParseWithSourceStarts(%q) read %d blocks, want %d", markdown, len(starts), len(want))
	}
	for index, start := range starts {
		if start < 0 || start > len(markdown) {
			t.Fatalf("start %d of %q is %d, want an offset into it", index, markdown, start)
		}
		if !strings.HasPrefix(markdown[start:], want[index]) {
			t.Errorf("markdown from start %d (%d) is %q, want it to open with %q", index, start, markdown[start:], want[index])
		}
	}
}

func TestRenderingOutlineCountsTheCallersBytes(t *testing.T) {
	const callout = ":::callout{#c kind=\"note\" title=\"\"}\n\x00 in the callout.\n\n## B\n:::"
	const list = "- \x00 item.\n\n  ## D\n\n- Other \x00."
	markdown := "\x00\x00 first.\n\n# A \x00\n\n" + callout + "\n\n## C\n\n" + list + "\n"
	outline, err := RenderingOutline(markdown)
	if err != nil {
		t.Fatalf("RenderingOutline(%q): %v", markdown, err)
	}
	at := func(text string) int { return strings.Index(markdown, text) }
	want := []OutlineHeading{
		{LineStart: at("# A"), Start: at("# A"), Within: -1, ContainerEnd: -1},
		{LineStart: at("## B"), Start: at("## B"), Within: 0, ContainerEnd: -1},
		{LineStart: at("## C"), Start: at("## C"), Within: -1, ContainerEnd: -1},
		{LineStart: at("  ## D"), Start: at("## D"), Within: -1, ContainerEnd: at(list) + len(list)},
	}
	start := at(callout)
	if !slices.Equal(outline.Headings, want) ||
		!slices.Equal(outline.TypedBlocks, []OutlineTypedBlock{{Start: start, End: start + len(callout), Within: -1}}) {
		t.Fatalf("RenderingOutline(%q) = %+v, want headings %+v and the callout from %d to %d",
			markdown, outline, want, start, start+len(callout))
	}
}

func TestParseInlineReadsNulAsReplacement(t *testing.T) {
	t.Parallel()
	for _, place := range []string{"text", "a code span", "a link's href", "the character alone"} {
		markdown := nulPlaces[place]
		t.Run(place, func(t *testing.T) {
			inline, err := ParseInline(markdown, NewWriteBudget())
			if err != nil {
				t.Fatalf("ParseInline(%q): %v", markdown, err)
			}
			assertNulRead(t, &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: inline}}}, markdown)
		})
	}
}

func assertNulRead(t *testing.T, doc *Node, markdown string) {
	t.Helper()
	data, err := doc.JSON()
	if err != nil {
		t.Fatalf("JSON of the tree read from %q: %v", markdown, err)
	}
	tree := string(data)
	if strings.Contains(tree, `\u0000`) {
		t.Errorf("the tree read from %q is %s, want its U+0000 read as U+FFFD", markdown, tree)
	}
	if count := strings.Count(tree, "\uFFFD"); count != 1 {
		t.Errorf("the tree read from %q holds %d U+FFFD, want the one its U+0000 is read as: %s", markdown, count, tree)
	}
	rendering := mustRender(t, doc)
	if strings.IndexByte(rendering, 0) >= 0 || !strings.Contains(rendering, "\uFFFD") {
		t.Errorf("Render of the tree read from %q = %q, want the U+FFFD written as it is", markdown, rendering)
	}
}
