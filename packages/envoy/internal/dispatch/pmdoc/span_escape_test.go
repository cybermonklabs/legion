package pmdoc

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// spanEscapeFixture is testdata/span-escape.json, which the browser editor's headless writer is
// held to as well (packages/proof-editor/tests/span-escape.test.ts). Each case is a paragraph
// whose marked text holds a character that writer escapes in plain paragraph text; each row gives
// the bytes it writes for that paragraph under one of the marks the editor writes as a span, and
// unmarked gives the bytes it writes for the same paragraph without the mark. Reading is what
// both readers read back from each row: its texts, which of them carry the span's mark, and each
// text's other marks. UnmarkedReading is what they read back from the unmarked paragraph, and
// control says whether that is literal text or a link. A row of a full address (control "link")
// gives main's bytes too, which wrote the text under a span as it is. Each shape is a paragraph
// wholly under the span whose middle text holds a link, a code span or a strong, which the writer
// writes inside the span as it writes them without the mark, with the same rows and readings.
// ComparisonFixtures are the writer fixtures the comparison of the writers reads, each a document
// (pm_json) with the bytes the headless writer writes for it (rendered_by_milkdown).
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
	Shapes []struct {
		Name            string          `json:"name"`
		UnmarkedReading []spanEscapeRun `json:"unmarkedReading"`
		Reading         []spanEscapeRun `json:"reading"`
		Unmarked        string          `json:"unmarked"`
		Rows            []struct {
			Mark     string `json:"mark"`
			Markdown string `json:"markdown"`
		} `json:"rows"`
	} `json:"shapes"`
	ComparisonFixtures []fixture `json:"comparisonFixtures"`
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

// spanEscapeRun is a text the readers read back: whether it carries the span's mark, and its other
// marks, each with every attribute the browser editor's reader gives it.
type spanEscapeRun struct {
	Text   string              `json:"text"`
	Marked bool                `json:"marked"`
	Marks  []spanEscapeRunMark `json:"marks"`
}

// spanEscapeRunMark is a mark as ProseMirror mark JSON: a link's href and title, a strong's marker.
type spanEscapeRunMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs"`
}

// linked says whether run is a link.
func (run spanEscapeRun) linked() bool {
	return slices.ContainsFunc(run.Marks, func(mark spanEscapeRunMark) bool { return mark.Type == "link" })
}

// describe is describeMark of the mark, decoded as this reader decodes the browser editor's JSON.
func (mark spanEscapeRunMark) describe() string {
	return describeMark(Mark{Type: mark.Type, Attrs: decodeMarkAttrs(mark.Type, mark.Attrs, false)})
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
	if len(fixture.Marks) != 6 || len(fixture.Cases) == 0 || len(fixture.Nested) == 0 || len(fixture.Shapes) == 0 {
		t.Fatalf("testdata/span-escape.json holds %d marks, %d cases, %d nested rows and %d shapes, want 6 marks and some of each", len(fixture.Marks), len(fixture.Cases), len(fixture.Nested), len(fixture.Shapes))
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

// describeMark is mark's type with the attributes it holds, each as name=value in name order: a
// link's href and title, a strong's marker.
func describeMark(mark Mark) string {
	return describeAttrs(mark.Type, mark.Attrs.asMap(mark.Type, false))
}

// describeSetMark is describeMark of the attributes mark sets, those whose value is not null. The
// browser engine's ProseMirror JSON gives a mark every attribute its schema declares, null where
// the mark sets none, while a fixture mark lists only the attributes it sets (describeSpanMark).
func describeSetMark(mark Mark) string {
	attrs := mark.Attrs.asMap(mark.Type, false)
	maps.DeleteFunc(attrs, func(_ string, value any) bool { return value == nil })
	return describeAttrs(mark.Type, attrs)
}

// describeAttrs is a mark's type with attrs, each as name=value in name order.
func describeAttrs(markType string, attrs map[string]any) string {
	parts := make([]string, 0, len(attrs))
	for _, name := range slices.Sorted(maps.Keys(attrs)) {
		parts = append(parts, fmt.Sprintf("%s=%v", name, attrs[name]))
	}
	return markType + "(" + strings.Join(parts, " ") + ")"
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
// node of it, each mark by describeMark (describeSpanEscapeNodes).
func readSpanEscapeParagraph(t *testing.T, markdown string) []string {
	t.Helper()
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatalf("Parse(%q) = %v", markdown, err)
	}
	if len(doc.Children) != 1 || doc.Children[0].Type != "paragraph" {
		t.Fatalf("Parse(%q) = %q, want one paragraph", markdown, mustRender(t, doc))
	}
	return describeSpanEscapeNodes(doc.Children[0], describeMark)
}

// describeSpanEscapeNodes describes each node of block: a text with its marks (describeText, each
// mark described by describe), an inline HTML node as "html:" and its value, any other node by its
// type.
func describeSpanEscapeNodes(block *Node, describe func(Mark) string) []string {
	var nodes []string
	for _, child := range block.Children {
		switch child.Type {
		case "text":
			marks := make([]string, 0, len(child.Marks))
			for _, mark := range child.Marks {
				marks = append(marks, describe(mark))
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

// describeSpanEscapeBlocks describes each block of doc as its type followed by each node of it
// (describeSpanEscapeNodes).
func describeSpanEscapeBlocks(doc *Node, describe func(Mark) string) [][]string {
	blocks := make([][]string, 0, len(doc.Children))
	for _, block := range doc.Children {
		blocks = append(blocks, append([]string{block.Type}, describeSpanEscapeNodes(block, describe)...))
	}
	return blocks
}

// spanEscapeReading is what this reader must read back from a paragraph whose runs are reading
// under mark: each marked run carries the mark, or, for a span this reader reads as inline HTML,
// stands between the HTML of its opening tag and of `</span>` with no mark of the span's.
func spanEscapeReading(reading []spanEscapeRun, mark spanEscapeMark) []string {
	var nodes []string
	open := false
	for _, run := range reading {
		var marks []string
		for _, held := range run.Marks {
			marks = append(marks, held.describe())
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
			linked := slices.ContainsFunc(row.UnmarkedReading, func(run spanEscapeRun) bool { return run.linked() && strings.Contains(run.Text, row.Character) })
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
				if !slices.ContainsFunc(row.Reading, func(run spanEscapeRun) bool { return run.Marked && run.linked() }) {
					t.Errorf("%s: the full address reads back with no link under the mark", marked.Mark)
				}
				if got := readSpanEscapeParagraph(t, marked.Main); !slices.Equal(got, want) {
					t.Errorf("%s: main's %q reads as %q, want %q, as the head's %q", marked.Mark, marked.Main, got, want, marked.Markdown)
				}
			}
		})
	}
}

// Each shape is a paragraph wholly under each mark whose middle text holds a link (its words its
// web or email address, a title, or a space or a parenthesis in its href), a code span (holding a
// backtick or two, or spaces at its edges) or a strong that opens on punctuation after a letter.
// The writer writes it inside the span as it writes the same paragraph without the mark, and this
// reader reads each row back as it reads that unmarked paragraph, with the hrefs, titles and
// formatting marks the browser editor's reader gives: under a comment, a suggestion and an ask
// every text carries the mark as well, and under authorship, a flag and an approval the texts
// stand between the inline HTML of the span's two tags.
func TestSpanEscapeReadsBackNestedShapesUnderEachMark(t *testing.T) {
	t.Parallel()
	fixture := readSpanEscapeFixture(t)
	for _, shape := range fixture.Shapes {
		t.Run(shape.Name, func(t *testing.T) {
			t.Parallel()
			if got, want := readSpanEscapeParagraph(t, shape.Unmarked), spanEscapeReading(shape.UnmarkedReading, spanEscapeMark{}); !slices.Equal(got, want) {
				t.Errorf("the unmarked control %q reads as %q, want %q", shape.Unmarked, got, want)
			}
			if len(shape.Rows) != len(fixture.Marks) {
				t.Fatalf("%d rows, want one for each of the %d marks", len(shape.Rows), len(fixture.Marks))
			}
			for _, row := range shape.Rows {
				mark := fixture.markOf(t, row.Mark)
				if got, want := readSpanEscapeParagraph(t, row.Markdown), spanEscapeReading(shape.Reading, mark); !slices.Equal(got, want) {
					t.Errorf("%s: %q reads as %q, want %q", row.Mark, row.Markdown, got, want)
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

// spanSpaceStartGoParagraph is what Go's Render writes for the paragraph `  Zed` under any span
// mark, as main writes it. Canonical Markdown keeps only the marks in renderedMarkTypes
// (marks.go), so Render writes no span: it writes the paragraph as it writes it without the mark,
// its first space a character reference, so that a reader keeps both spaces.
const spanSpaceStartGoParagraph = "&#32; Zed\n"

// The comparison fixture span-escape-space-start is one document of seven paragraphs of `  Zed`:
// the first unmarked, each other under one of the six marks the editor writes as a span. Each
// writer, Go's Render, the live Proof editor's `serialize` and the headless engine's
// `serialize-headless`, writes each marked paragraph alone and the whole document, and both
// readers, Go's Parse and the browser engine, read each writing back with both spaces and `Zed`,
// every node in its order. Milkdown moves the spaces out of the span, so from both Proof writers a
// marked paragraph reads back as the case space-start's reading: the two spaces unmarked, then
// `Zed` under the span. The engine reads every span as its mark, with the fixture's attributes.
// Go's reader reads a comment, a suggestion and an ask as the mark too, and authorship, a flag and
// an approval as the inline HTML of the span's two tags around `Zed`, the opening tag as the
// fixture gives it (goReadsAs). Go's Render writes no span, so it writes each paragraph as main
// does (spanSpaceStartGoParagraph), a blank line between two paragraphs, and both readers read
// each paragraph back as the unmarked `  Zed`. The headless engine writes the bytes the fixture
// records: the case's row for a paragraph alone, and the entry's rendered_by_milkdown for the
// whole document.
func TestSpanSpaceStartKeepsBothSpacesFromEachWriterInBothReaders(t *testing.T) {
	t.Parallel()
	spans := readSpanEscapeFixture(t)
	var reading, unmarkedReading []spanEscapeRun
	headlessRows := make(map[string]string, len(spans.Marks))
	for _, row := range spans.Cases {
		if row.Name == "space-start" {
			reading, unmarkedReading = row.Reading, row.UnmarkedReading
			for _, marked := range row.Rows {
				headlessRows[marked.Mark] = marked.Markdown
			}
		}
	}
	if reading == nil {
		t.Fatal("testdata/span-escape.json has no case space-start")
	}
	at := slices.IndexFunc(spans.ComparisonFixtures, func(entry fixture) bool { return entry.Name == "span-escape-space-start" })
	if at < 0 {
		t.Fatal("testdata/span-escape.json has no comparison fixture span-escape-space-start")
	}
	entry := spans.ComparisonFixtures[at]
	whole, err := FromJSON(entry.PMJSON)
	if err != nil {
		t.Fatalf("span-escape-space-start: %v", err)
	}
	// The span mark of each paragraph, the zero mark where it holds none: the unmarked paragraph
	// first, then one paragraph under each of the fixture's marks, in the fixture's order and with
	// the fixture's attributes.
	marks := make([]spanEscapeMark, len(whole.Children))
	names := make([]string, len(whole.Children))
	for index, block := range whole.Children {
		if block.Type != "paragraph" || len(block.Children) != 1 || block.Children[0].Type != "text" || len(block.Children[0].Marks) > 1 {
			t.Fatalf("span-escape-space-start's block %d is a %s holding %q, want a paragraph of one text under at most one mark", index, block.Type, describeSpanEscapeNodes(block, describeMark))
		}
		if held := block.Children[0].Marks; len(held) == 1 {
			marks[index] = spans.markOf(t, held[0].Type)
			if got, want := describeSetMark(held[0]), describeSpanMark(marks[index]); got != want {
				t.Fatalf("span-escape-space-start's paragraph %d is under %s, want the fixture's %s", index, got, want)
			}
		}
		names[index] = marks[index].Mark
	}
	wantNames := []string{""}
	for _, mark := range spans.Marks {
		wantNames = append(wantNames, mark.Mark)
	}
	if !slices.Equal(names, wantNames) {
		t.Fatalf("span-escape-space-start's paragraphs are under %q, want %q", names, wantNames)
	}
	// Each input is a tree, the span mark of each of its paragraphs, and the headless engine's
	// writing of the tree that the fixture records.
	type spaceStartInput struct {
		name     string
		doc      *Node
		marks    []spanEscapeMark
		headless string
	}
	inputs := make([]spaceStartInput, 0, len(marks))
	for index, mark := range marks[1:] {
		if headlessRows[mark.Mark] == "" {
			t.Fatalf("the case space-start has no row for %s", mark.Mark)
		}
		inputs = append(inputs, spaceStartInput{
			name:     mark.Mark,
			doc:      &Node{Type: "doc", Children: []*Node{whole.Children[1+index]}},
			marks:    []spanEscapeMark{mark},
			headless: headlessRows[mark.Mark],
		})
	}
	inputs = append(inputs, spaceStartInput{name: "the whole document", doc: whole, marks: marks, headless: entry.RenderedByMilkdown})
	docs := make([]string, len(inputs))
	renderings := make([]string, len(inputs))
	for index, input := range inputs {
		encoded, err := input.doc.JSON()
		if err != nil {
			t.Fatalf("%s: the JSON of the tree: %v", input.name, err)
		}
		docs[index] = string(encoded)
		if renderings[index], err = Render(input.doc); err != nil {
			t.Fatalf("%s: Go does not render the tree: %v", input.name, err)
		}
	}
	live, headless := liveProofWritings(t, docs), headlessProofWritings(t, docs)
	// The engine reads every input's three writings in one batch, each input's in this order.
	const perInput = 3
	markdowns := make([]string, 0, perInput*len(inputs))
	for index := range inputs {
		markdowns = append(markdowns, renderings[index], live[index], headless[index])
	}
	readings := engineReadings(t, markdowns)
	unmarked := append([]string{"paragraph"}, spanEscapeReading(unmarkedReading, spanEscapeMark{})...)
	for index, input := range inputs {
		t.Run(input.name, func(t *testing.T) {
			// What both readers read back from Go's writing, each paragraph the unmarked reading,
			// and what Go's reader and the engine read back from a Proof writer's: the unmarked
			// paragraph as the unmarked reading, and a marked one as the case's reading under its
			// span, which the engine reads as the mark.
			var goWriting, goReads, engineReads [][]string
			for _, mark := range input.marks {
				goWriting = append(goWriting, unmarked)
				if mark.Mark == "" {
					goReads, engineReads = append(goReads, unmarked), append(engineReads, unmarked)
					continue
				}
				asMark := mark
				asMark.GoReadsAs = "mark"
				goReads = append(goReads, append([]string{"paragraph"}, spanEscapeReading(reading, mark)...))
				engineReads = append(engineReads, append([]string{"paragraph"}, spanEscapeReading(reading, asMark)...))
			}
			goWrites := strings.Join(slices.Repeat([]string{spanSpaceStartGoParagraph}, len(input.marks)), "\n")
			for offset, writing := range []struct {
				writer, markdown, exact string
				goReads, engineReads    [][]string
			}{
				{"Go's Render", renderings[index], goWrites, goWriting, goWriting},
				{"the live Proof editor", live[index], "", goReads, engineReads},
				{"the headless Proof engine", headless[index], input.headless, goReads, engineReads},
			} {
				if writing.exact != "" && writing.markdown != writing.exact {
					t.Errorf("%s writes the tree as %q, want %q", writing.writer, writing.markdown, writing.exact)
				}
				if back, err := Parse(writing.markdown); err != nil {
					t.Errorf("%s writes the tree as %q, which Go does not read: %v", writing.writer, writing.markdown, err)
				} else if got := describeSpanEscapeBlocks(back, describeMark); !reflect.DeepEqual(got, writing.goReads) {
					t.Errorf("%s writes the tree as %q, which Go reads back as %q, want %q", writing.writer, writing.markdown, got, writing.goReads)
				}
				if engine := readings[perInput*index+offset]; engine == nil {
					t.Errorf("%s writes the tree as %q, which the engine does not read", writing.writer, writing.markdown)
				} else if got := describeSpanEscapeBlocks(engine, describeSetMark); !reflect.DeepEqual(got, writing.engineReads) {
					t.Errorf("%s writes the tree as %q, which the engine reads back as %q, want %q", writing.writer, writing.markdown, got, writing.engineReads)
				}
			}
		})
	}
}
