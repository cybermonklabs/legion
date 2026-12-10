package pmdoc

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// spanEscapeFixture is testdata/span-escape.json, which the browser editor's headless writer is
// held to as well (packages/proof-editor/tests/span-escape.test.ts). Each case is a paragraph
// whose marked text holds a character that writer escapes in plain paragraph text; each row gives
// the bytes it writes for that paragraph under one of the marks the editor writes as a span, and
// unmarked gives the bytes it writes for the same paragraph without the mark. Reading is what
// both readers read back from each row: its texts, which of them carry the span's mark, and the
// href of each link. UnmarkedReading is what they read back from the unmarked paragraph, and
// control says whether that is literal text or a link. A row of a full address (control "link")
// gives main's bytes too, which wrote the text under a span as it is.
type spanEscapeFixture struct {
	Marks []spanEscapeMark `json:"marks"`
	Cases []struct {
		Name            string          `json:"name"`
		Character       string          `json:"character"`
		Control         string          `json:"control"`
		UnmarkedReading []spanEscapeRun `json:"unmarkedReading"`
		Reading         []spanEscapeRun `json:"reading"`
		Unmarked        string          `json:"unmarked"`
		Rows            []struct {
			Mark     string `json:"mark"`
			Markdown string `json:"markdown"`
			Main     string `json:"main"`
		} `json:"rows"`
	} `json:"cases"`
	Nested []struct {
		Name     string `json:"name"`
		Inner    string `json:"inner"`
		Before   string `json:"before"`
		Text     string `json:"text"`
		Markdown string `json:"markdown"`
	} `json:"nested"`
}

// spanEscapeMark is a mark the editor writes as a span: its attributes, the opening tag it is
// written with, and how this reader reads that span, as the mark ("mark") or as the inline HTML
// of its two tags around the text ("html", parseAnchorMark).
type spanEscapeMark struct {
	Mark      string            `json:"mark"`
	Attrs     map[string]string `json:"attrs"`
	OpenTag   string            `json:"openTag"`
	GoReadsAs string            `json:"goReadsAs"`
}

// spanEscapeRun is a text the readers read back: whether it carries the span's mark, and the
// href of the link it is, if any.
type spanEscapeRun struct {
	Text   string `json:"text"`
	Marked bool   `json:"marked"`
	Link   string `json:"link"`
}

// readSpanEscapeFixture reads testdata/span-escape.json.
func readSpanEscapeFixture(t *testing.T) spanEscapeFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/span-escape.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture spanEscapeFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Marks) != 6 || len(fixture.Cases) == 0 || len(fixture.Nested) == 0 {
		t.Fatalf("testdata/span-escape.json holds %d marks, %d cases and %d nested rows, want 6 marks and some of each", len(fixture.Marks), len(fixture.Cases), len(fixture.Nested))
	}
	return fixture
}

// markOf is the fixture's mark named name.
func (fixture spanEscapeFixture) markOf(t *testing.T, name string) spanEscapeMark {
	t.Helper()
	index := slices.IndexFunc(fixture.Marks, func(mark spanEscapeMark) bool { return mark.Mark == name })
	if index < 0 {
		t.Fatalf("testdata/span-escape.json has no mark %q", name)
	}
	return fixture.Marks[index]
}

// describeMark is mark's type with the attributes it holds, each as name=value in name order, or
// the href of a link.
func describeMark(mark Mark) string {
	if mark.Type == "link" {
		return "link " + attrsOf[LinkAttrs](mark.Attrs.Core).Href.Value()
	}
	attrs := mark.Attrs.asMap(mark.Type, false)
	parts := make([]string, 0, len(attrs))
	for _, name := range slices.Sorted(maps.Keys(attrs)) {
		parts = append(parts, fmt.Sprintf("%s=%v", name, attrs[name]))
	}
	return mark.Type + "(" + strings.Join(parts, " ") + ")"
}

// describeSpanMark is describeMark of the fixture's mark, as this reader would hold it.
func describeSpanMark(mark spanEscapeMark) string {
	parts := make([]string, 0, len(mark.Attrs))
	for _, name := range slices.Sorted(maps.Keys(mark.Attrs)) {
		parts = append(parts, fmt.Sprintf("%s=%s", name, mark.Attrs[name]))
	}
	return mark.Mark + "(" + strings.Join(parts, " ") + ")"
}

// describeText is a text with its marks, described in name order.
func describeText(text string, marks []string) string {
	return fmt.Sprintf("%q %v", text, slices.Sorted(slices.Values(marks)))
}

// readSpanEscapeParagraph parses markdown, which must read as one paragraph, and describes each
// node of it: a text with its marks (describeText of describeMark), an inline HTML node as
// "html:" and its value, any other node by its type.
func readSpanEscapeParagraph(t *testing.T, markdown string) []string {
	t.Helper()
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatalf("Parse(%q) = %v", markdown, err)
	}
	if len(doc.Children) != 1 || doc.Children[0].Type != "paragraph" {
		t.Fatalf("Parse(%q) = %q, want one paragraph", markdown, mustRender(t, doc))
	}
	var nodes []string
	for _, child := range doc.Children[0].Children {
		switch child.Type {
		case "text":
			marks := make([]string, 0, len(child.Marks))
			for _, mark := range child.Marks {
				marks = append(marks, describeMark(mark))
			}
			nodes = append(nodes, describeText(child.Text, marks))
		case "html":
			nodes = append(nodes, "html:"+attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value())
		default:
			nodes = append(nodes, child.Type)
		}
	}
	return nodes
}

// spanEscapeReading is what this reader must read back from a paragraph whose runs are reading
// under mark: each marked run carries the mark, or, for a span this reader reads as inline HTML,
// stands between the HTML of its opening tag and of `</span>` with no mark of the span's.
func spanEscapeReading(reading []spanEscapeRun, mark spanEscapeMark) []string {
	var nodes []string
	open := false
	for _, run := range reading {
		var marks []string
		if run.Link != "" {
			marks = append(marks, "link "+run.Link)
		}
		if run.Marked && mark.GoReadsAs == "mark" {
			marks = append(marks, describeSpanMark(mark))
		}
		if mark.GoReadsAs == "html" && run.Marked != open {
			if open {
				nodes = append(nodes, "html:</span>")
			} else {
				nodes = append(nodes, "html:"+mark.OpenTag)
			}
			open = run.Marked
		}
		nodes = append(nodes, describeText(run.Text, marks))
	}
	if open {
		nodes = append(nodes, "html:</span>")
	}
	return nodes
}

// Each case puts a character the browser editor's writer escapes in plain paragraph text under
// each mark it writes as a span, and gives the bytes the headless writer writes for it, which
// tests/span-escape.test.ts holds that writer to. Each row reads back as the same text under the
// same mark, with no formatting mark added: `**Zed**` under the authorship mark is the literal
// text `**Zed**`, not bold `Zed`. A comment, a suggestion and an ask are read as the mark with
// their id, author and kind; authorship, a flag and an approval as the inline HTML of their two
// tags, the opening one with every attribute it was written with, around that text. A full
// address under the mark reads as the same link as main's bytes for it do, and as the same
// paragraph without the mark does: the escape the writer adds to it keeps no link from forming.
func TestSpanEscapeReadsBackUnderEachMark(t *testing.T) {
	t.Parallel()
	fixture := readSpanEscapeFixture(t)
	for _, row := range fixture.Cases {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			if got, want := readSpanEscapeParagraph(t, row.Unmarked), spanEscapeReading(row.UnmarkedReading, spanEscapeMark{}); !slices.Equal(got, want) {
				t.Errorf("the unmarked control %q reads as %q, want %q", row.Unmarked, got, want)
			}
			linked := slices.ContainsFunc(row.UnmarkedReading, func(run spanEscapeRun) bool { return run.Link != "" && strings.Contains(run.Text, row.Character) })
			if want := map[bool]string{false: "literal", true: "link"}[linked]; row.Control != want {
				t.Errorf("control %q, but the unmarked control reads back as %s", row.Control, want)
			}
			if len(row.Rows) != len(fixture.Marks) {
				t.Fatalf("%d rows, want one for each of the %d marks", len(row.Rows), len(fixture.Marks))
			}
			for _, marked := range row.Rows {
				mark := fixture.markOf(t, marked.Mark)
				want := spanEscapeReading(row.Reading, mark)
				if got := readSpanEscapeParagraph(t, marked.Markdown); !slices.Equal(got, want) {
					t.Errorf("%s: %q reads as %q, want %q", marked.Mark, marked.Markdown, got, want)
				}
				if row.Control != "link" {
					continue
				}
				if !slices.ContainsFunc(row.Reading, func(run spanEscapeRun) bool { return run.Marked && run.Link != "" }) {
					t.Errorf("%s: the full address reads back with no link under the mark", marked.Mark)
				}
				if got := readSpanEscapeParagraph(t, marked.Main); !slices.Equal(got, want) {
					t.Errorf("%s: main's %q reads as %q, want %q, as the head's %q", marked.Mark, marked.Main, got, want, marked.Markdown)
				}
			}
		})
	}
}

// A Proof mark inside an ask is written as both spans, the ask's outside, with the text under
// both escaped: `**Zed**` reads back as the literal text under the ask, and under a comment as
// well, which this reader reads as a mark; an authorship span it reads as the inline HTML of its
// two tags around that text.
func TestSpanEscapeReadsAProofMarkInsideAnAsk(t *testing.T) {
	t.Parallel()
	fixture := readSpanEscapeFixture(t)
	ask := describeSpanMark(fixture.markOf(t, "dispatchAsk"))
	for _, row := range fixture.Nested {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			inner := fixture.markOf(t, row.Inner)
			want := []string{describeText(row.Before, []string{ask})}
			if inner.GoReadsAs == "html" {
				want = append(want, "html:"+inner.OpenTag, describeText(row.Text, []string{ask}), "html:</span>")
			} else {
				want = append(want, describeText(row.Text, []string{ask, describeSpanMark(inner)}))
			}
			if got := readSpanEscapeParagraph(t, row.Markdown); !slices.Equal(got, want) {
				t.Errorf("%q reads as %q, want %q", row.Markdown, got, want)
			}
		})
	}
}
