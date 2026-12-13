package pmdoc

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestDisplayJSONWithSoftBreaksReadsASoftBreakAsTheModeSays(t *testing.T) {
	t.Parallel()
	const markdown = "first line\nsecond line\n"
	for _, lines := range []bool{false, true} {
		tree, err := DisplayJSONWithSoftBreaks(markdown, DisplayBody, lines)
		if err != nil {
			t.Fatalf("lines %v: %v", lines, err)
		}
		if got := strings.Contains(string(tree), `"hardbreak"`); got != lines {
			t.Errorf("lines %v: the tree holds a hard break %v, want %v: %s", lines, got, lines, tree)
		}
		if !lines && !strings.Contains(string(tree), "first line second line") {
			t.Errorf("with soft breaks as spaces the tree holds no %q: %s", "first line second line", tree)
		}
		// The read with soft breaks as spaces is the body's display read itself.
		if !lines {
			if want := string(DisplayJSON(markdown, DisplayBody)); string(tree) != want {
				t.Errorf("with soft breaks as spaces the tree differs from DisplayJSON's:\n got %s\nwant %s", tree, want)
			}
		}
	}
}

// Read with soft breaks as lines, each line ending a text holds is a line break, as the live view's
// reader splits each line feed of a text into a break (remarkSoftBreakAsLine, proof-editor's
// dispatch-soft-breaks.ts): a soft break under a mark, one in a heading, and a line feed a
// character reference writes. A hard break stays one break. Each reading is the first block's
// type and its inline nodes, a text as its marks and its words.
func TestDisplayJSONWithSoftBreaksAsLinesBreaksEveryLineOfText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, markdown string
		spaces, lines  []string
	}{
		{"under a mark", "*one\ntwo*\n",
			[]string{"paragraph", "emphasis:one two"},
			[]string{"paragraph", "emphasis:one", "hardbreak", "emphasis:two"}},
		{"beside a hard break", "a  \nb\nc\n",
			[]string{"paragraph", ":a", "hardbreak", ":b c"},
			[]string{"paragraph", ":a", "hardbreak", ":b", "hardbreak", ":c"}},
		{"in a heading", "one\ntwo\n===\n",
			[]string{"heading", ":one two"},
			[]string{"heading", ":one", "hardbreak", ":two"}},
		{"a character reference", "one&#10;two\n",
			[]string{"paragraph", ":one two"},
			[]string{"paragraph", ":one", "hardbreak", ":two"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []struct {
				lines bool
				want  []string
			}{{false, tc.spaces}, {true, tc.lines}} {
				tree, err := DisplayJSONWithSoftBreaks(tc.markdown, DisplayBody, mode.lines)
				if err != nil {
					t.Fatal(err)
				}
				if got := blockReading(t, tree, 0); !slices.Equal(got, mode.want) {
					t.Errorf("%q with lines %v reads as %q, want %q: %s", tc.markdown, mode.lines, got, mode.want, tree)
				}
			}
		})
	}
}

// A block the whole read refuses sends the read to read each block on its own, which is a parse
// of its own: the line reading reaches those parses too, so the paragraph after a refused fence
// still breaks its lines, while the fence is the literal text every reading draws it as.
func TestDisplayJSONWithSoftBreaksAsLinesReachesABlockReadOnItsOwn(t *testing.T) {
	t.Parallel()
	const markdown = "```go&amp;x\nx := 1\n```\n\none\ntwo\n"
	fence := []string{"paragraph", ":```go&amp;x", "hardbreak", ":x := 1", "hardbreak", ":```"}
	for _, mode := range []struct {
		lines bool
		want  []string
	}{{false, []string{"paragraph", ":one two"}}, {true, []string{"paragraph", ":one", "hardbreak", ":two"}}} {
		tree, err := DisplayJSONWithSoftBreaks(markdown, DisplayBody, mode.lines)
		if err != nil {
			t.Fatal(err)
		}
		if got := blockReading(t, tree, 0); !slices.Equal(got, fence) {
			t.Errorf("lines %v: the refused fence reads as %q, want its literal text %q: %s", mode.lines, got, fence, tree)
		}
		if got := blockReading(t, tree, 1); !slices.Equal(got, mode.want) {
			t.Errorf("lines %v: the paragraph after the fence reads as %q, want %q: %s", mode.lines, got, mode.want, tree)
		}
	}
}

// blockReading is the type of block index of tree, a display tree's JSON, and then each inline
// node it holds: a text as its mark types, a colon and its text, and any other node as its type.
func blockReading(t *testing.T, tree []byte, index int) []string {
	t.Helper()
	type node struct {
		Type    string                  `json:"type"`
		Text    string                  `json:"text"`
		Marks   []struct{ Type string } `json:"marks"`
		Content []node                  `json:"content"`
	}
	var doc node
	if err := json.Unmarshal(tree, &doc); err != nil || len(doc.Content) <= index {
		t.Fatalf("read block %d of the display tree %s: %v", index, tree, err)
	}
	block := doc.Content[index]
	reading := []string{block.Type}
	for _, inline := range block.Content {
		if inline.Type != "text" {
			reading = append(reading, inline.Type)
			continue
		}
		var marks []string
		for _, mark := range inline.Marks {
			marks = append(marks, mark.Type)
		}
		reading = append(reading, strings.Join(marks, ",")+":"+inline.Text)
	}
	return reading
}

// An empty text is a document of one empty paragraph in either reading, as the body's display read
// draws it, never no tree.
func TestDisplayJSONWithSoftBreaksAnswersAnEmptyTextWithAnEmptyParagraph(t *testing.T) {
	t.Parallel()
	for _, lines := range []bool{false, true} {
		tree, err := DisplayJSONWithSoftBreaks("", DisplayBody, lines)
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"type":"doc","content":[{"type":"paragraph"}]}`; string(tree) != want {
			t.Errorf("the empty text with lines %v = %s, want %s", lines, tree, want)
		}
	}
}

// Code keeps the line endings it holds as code, and an image's alt text keeps its line feed, so
// reading soft breaks as lines leaves both as the read with soft breaks as spaces leaves them.
func TestDisplayJSONWithSoftBreaksAsLinesLeavesCodeAndAltText(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{"`one\ntwo`\n", "``one\ntwo``\n", "![one\ntwo](https://example.com/a.png)\n", "```\none\ntwo\n```\n"} {
		spaces, err := DisplayJSONWithSoftBreaks(markdown, DisplayBody, false)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := DisplayJSONWithSoftBreaks(markdown, DisplayBody, true)
		if err != nil {
			t.Fatal(err)
		}
		if string(lines) != string(spaces) {
			t.Errorf("%q read with soft breaks as lines =\n %s\nwant the reading with soft breaks as spaces\n %s", markdown, lines, spaces)
		}
	}
}

// A read with soft breaks as lines leaves the process's display reads as they were: the next
// DisplayJSON of the same text still reads its soft breaks as spaces.
func TestDisplayJSONWithSoftBreaksAsLinesLeavesTheDisplayReadAsItWas(t *testing.T) {
	t.Parallel()
	const markdown = "lines read\nas lines once\n"
	if _, err := DisplayJSONWithSoftBreaks(markdown, DisplayLatest, true); err != nil {
		t.Fatal(err)
	}
	if tree := string(DisplayJSON(markdown, DisplayLatest)); strings.Contains(tree, `"hardbreak"`) || !strings.Contains(tree, "lines read as lines once") {
		t.Errorf("DisplayJSON after a read with soft breaks as lines = %s, want the soft break read as a space", tree)
	}
}
