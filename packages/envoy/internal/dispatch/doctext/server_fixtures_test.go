package doctext_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var update = flag.Bool("update", false, "write testdata/server-text.json from what the Go copy answers now")

const serverTextPath = "testdata/server-text.json"

type serverFixtures struct {
	Texts  []serverText  `json:"texts"`
	Pieces []serverPiece `json:"pieces"`
}

type serverText struct {
	Name     string         `json:"name"`
	Markdown string         `json:"markdown"`
	Stored   *serverReading `json:"stored"`
	Sent     *serverReading `json:"sent,omitempty"`
	Written  *serverWriting `json:"written,omitempty"`
}

type serverPiece struct {
	Name      string         `json:"name"`
	Markdown  string         `json:"markdown"`
	Source    string         `json:"source"`
	Place     string         `json:"place"`
	Parent    string         `json:"parent,omitempty"`
	Footnotes []string       `json:"footnotes,omitempty"`
	Reading   *serverReading `json:"reading"`
}

type serverReading struct {
	Blocks   json.RawMessage `json:"blocks,omitempty"`
	Starts   []int           `json:"starts,omitempty"`
	Open     bool            `json:"open,omitempty"`
	Links    bool            `json:"links,omitempty"`
	Refused  string          `json:"refused,omitempty"`
	Elements int             `json:"elements"`
	Cells    int             `json:"cells,omitempty"`
	Source   [][]any         `json:"source,omitempty"`
}

type serverWriting struct {
	Markdown string  `json:"markdown,omitempty"`
	Starts   []int   `json:"starts"`
	Offsets  [][]any `json:"offsets"`
	Refused  string  `json:"refused,omitempty"`
}

var serverPieces = []struct {
	name, markdown, parent string
	place                  doctext.Place
	footnotes              []string
}{
	{name: "nothing", place: doctext.Inside},
	{name: "nothing at the start", place: doctext.Opening},
	{name: "a rule", markdown: "---\n", place: doctext.Inside},
	{name: "a rule at the start", markdown: "---\n", place: doctext.Opening},
	{name: "two rules", markdown: "---\n\ntext\n\n---\n", place: doctext.Inside},
	{name: "front matter", markdown: "---\na: 1\n---\n\ntext\n", place: doctext.Opening},
	{name: "front matter that is not closed", markdown: "---\na: 1\n", place: doctext.Opening},
	{name: "front matter inside a document", markdown: "---\na: 1\n---\n\ntext\n", place: doctext.Inside},
	{name: "a byte order mark", markdown: "\ufefftext\n\nmore\n", place: doctext.Whole},
	{name: "a byte order mark at the start", markdown: "\ufefftext\n\nmore\n", place: doctext.Opening},
	{name: "a byte order mark inside", markdown: "\ufefftext\n\nmore\n", place: doctext.Inside},
	{name: "a byte order mark before front matter", markdown: "\ufeff---\na: 1\n---\n\nmore\n", place: doctext.Opening},
	{name: "a NUL", markdown: "a\x00b\n\n> \x00\n\nlast\n", place: doctext.Whole},
	{name: "wide letters", markdown: "h\u00e9llo \U0001f9ea e\u0301\n\n> \U0001f9ea quoted\n\n:::callout{#c1 kind=\"note\" title=\"\U0001f9ea\"}\nhi\n:::\n\nlast\n", place: doctext.Whole},
	{name: "CR LF", markdown: "one\r\ntwo\r\n\r\n- a\r\n  b\r\n\r\n```\r\nx\r\n\r\ny\r\n```\r\n\r\n:::callout{#c1 kind=\"note\" title=\"T\"}\r\nhi\r\n:::\r\n\r\nlast\r\n", place: doctext.Whole},
	{name: "CR LF inside", markdown: "one\r\n\r\n> two\r\n> three\r\n\r\nlast\r\n", place: doctext.Inside},
	{name: "CR alone", markdown: "one\rtwo\r\r- a\r- b\r\r```\rx\ry\r```\r\rlast\r", place: doctext.Whole},
	{name: "a code block that is not closed", markdown: "text\n\n```go\nx\n", place: doctext.Inside},
	{name: "a code block in a list that is not closed", markdown: "- a\n\n  ```\n  x\n", place: doctext.Inside},
	{name: "a typed block that is not closed", markdown: ":::callout{#c1 kind=\"note\" title=\"T\"}\nhi\n", place: doctext.Inside},
	{name: "a typed block that is not closed in a whole document", markdown: ":::callout{#c1 kind=\"note\" title=\"T\"}\nhi\n", place: doctext.Whole},
	{name: "an HTML comment that is not closed", markdown: "text\n\n<!-- a\n\nb\n", place: doctext.Inside},
	{name: "a list", markdown: "- a\n- b\n\n- c\n", place: doctext.Inside},
	{name: "an empty list item", markdown: "-\n- b\n", place: doctext.Inside},
	{name: "an empty quote", markdown: ">\n\ntext\n", place: doctext.Inside},
	{name: "indented blocks", markdown: "  text\n\n   > quote\n\n   - item\n\n      code\n\n    code\n", place: doctext.Inside},
	{name: "a tab before a block", markdown: "-\ta\n\n\tb\n\n>\tq\n", place: doctext.Inside},
	{name: "a footnote that the document defines elsewhere", markdown: "a[^1] and b[^2]\n", place: doctext.Inside, footnotes: []string{"1"}},
	{name: "a footnote and its definition", markdown: "a[^1]\n\n[^1]: note\n\n    more\n", place: doctext.Inside, footnotes: []string{"1", "2"}},
	{name: "a footnote's definition alone", markdown: "[^1]: note\n", place: doctext.Inside},
	{name: "a table with a short row", markdown: "| a | b |\n| --- | :-: |\n| 1 |\n", place: doctext.Inside},
	{name: "a table of a heading alone", markdown: "| a | b |\n| --- | --- |\n", place: doctext.Inside},
	{name: "a table right behind text", markdown: "text\n| a |\n| --- |\n| 1 |\n", place: doctext.Inside},
	{name: "a link definition", markdown: "[a] and [b]\n\n[a]: https://example.com/a\n[c]: https://example.com/c\n", place: doctext.Inside},
	{name: "a link definition alone", markdown: "[a]: https://example.com/a\n", place: doctext.Inside},
	{name: "a reading of a decision", markdown: "text\n\n:::reading{#r1}\nhi\n:::\n", place: doctext.Inside, parent: "decision"},
	{name: "a reading outside a decision", markdown: "text\n\n:::reading{#r1}\nhi\n:::\n", place: doctext.Inside},
	{name: "a typed block without an id", markdown: "text\n\n:::callout{kind=\"note\"}\nhi\n:::\n", place: doctext.Inside},
	{name: "an old opener", markdown: ":::requirement\nOld.\n:::\n", place: doctext.Whole},
	{name: "an empty typed block", markdown: "text\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n:::\n", place: doctext.Inside},
	{name: "typed blocks in typed blocks", markdown: "::::decision{#d1}\nWhich?\n\n:::reading{#r1}\nThis.\n:::\n::::\n\n- a\n\n  :::callout{#c2 kind=\"note\" title=\"T\"}\n  hi\n  :::\n", place: doctext.Inside},
}

var sourceNames = map[doctext.Source]string{doctext.Stored: "stored", doctext.Sent: "sent"}
var placeNames = map[doctext.Place]string{doctext.Whole: "whole", doctext.Opening: "opening", doctext.Inside: "inside"}

func fixtureReading(t *testing.T, piece doctext.Piece, blocks bool) *serverReading {
	t.Helper()
	read := readOne(t, doctext.Go(), piece)
	reading := &serverReading{Starts: read.Starts, Open: read.Open, Links: read.Links, Elements: read.Counts.Elements, Cells: read.Counts.Cells}
	if read.Refused != nil {
		reading.Refused = read.Refused.Error()
	}
	if (blocks || read.Refused != nil) && len(read.Blocks) > 0 {
		given, err := pmdoc.EncodeBlocks(read.Blocks)
		if err != nil {
			t.Fatal(err)
		}
		reading.Blocks = given
	}
	for _, block := range read.Source {
		listed := []any{block.Path, block.Type, block.SavedID}
		if typed := block.Typed; typed != nil {
			attributes := []string{}
			for _, held := range typed.Attributes {
				attributes = append(attributes, held.Name, held.Value)
			}
			listed = append(listed, typed.From, typed.To, attributes)
		}
		reading.Source = append(reading.Source, listed)
	}
	return reading
}

func fixtureWriting(t *testing.T, markdown string) *serverWriting {
	t.Helper()
	doc, err := pmdoc.ParseRenderingWithBlockIDs(markdown, counter())
	if err != nil {
		return nil
	}
	written := writeOne(t, doctext.Go(), doctext.Run{Blocks: doc.Children, Place: doctext.Whole})
	writing := &serverWriting{Starts: written.Starts}
	if written.Markdown != markdown {
		writing.Markdown = written.Markdown
	}
	if written.Refused != nil {
		writing.Refused = written.Refused.Error()
	}
	for _, at := range written.Offsets {
		writing.Offsets = append(writing.Offsets, []any{at.ID, at.From, at.To})
	}
	return writing
}

func goCopyFixtures(t *testing.T) serverFixtures {
	t.Helper()
	var fixtures serverFixtures
	for _, name := range []string{"corpus", "corpus-errors"} {
		documents := corpus(t, name)
		for _, path := range slices.Sorted(maps.Keys(documents)) {
			markdown := documents[path]
			whole := doctext.Piece{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole}
			text := serverText{Name: path, Markdown: markdown, Stored: fixtureReading(t, whole, false), Written: fixtureWriting(t, markdown)}
			whole.Source = doctext.Sent
			if sent := fixtureReading(t, whole, false); !reflect.DeepEqual(sent, text.Stored) {
				text.Sent = sent
			}
			fixtures.Texts = append(fixtures.Texts, text)
		}
	}
	for _, piece := range serverPieces {
		for _, source := range []doctext.Source{doctext.Stored, doctext.Sent} {
			given := doctext.Piece{Markdown: piece.markdown, Source: source, Place: piece.place, Parent: piece.parent, Footnotes: piece.footnotes}
			fixtures.Pieces = append(fixtures.Pieces, serverPiece{
				Name: piece.name, Markdown: piece.markdown, Source: sourceNames[source], Place: placeNames[piece.place],
				Parent: piece.parent, Footnotes: piece.footnotes, Reading: fixtureReading(t, given, true),
			})
		}
	}
	return fixtures
}

func TestTheGoCopyAnswersAsTheFixturesSay(t *testing.T) {
	t.Parallel()
	var answers bytes.Buffer
	lines := json.NewEncoder(&answers)
	lines.SetEscapeHTML(false)
	fixtures := goCopyFixtures(t)
	answers.WriteString("{\"texts\": [\n")
	for index, text := range fixtures.Texts {
		if index > 0 {
			answers.WriteString(",")
		}
		if err := lines.Encode(text); err != nil {
			t.Fatal(err)
		}
	}
	answers.WriteString("], \"pieces\": [\n")
	for index, piece := range fixtures.Pieces {
		if index > 0 {
			answers.WriteString(",")
		}
		if err := lines.Encode(piece); err != nil {
			t.Fatal(err)
		}
	}
	answers.WriteString("]}\n")
	if *update {
		if err := os.WriteFile(serverTextPath, answers.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	committed, err := os.ReadFile(serverTextPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(committed, answers.Bytes()) {
		return
	}
	want, got := strings.Split(string(committed), "\n"), strings.Split(answers.String(), "\n")
	for index := range min(len(want), len(got)) {
		if want[index] != got[index] {
			t.Errorf("line %d of %s is old:\n%.600s\nthe Go copy answers now:\n%.600s", index+1, serverTextPath, want[index], got[index])
			break
		}
	}
	t.Errorf("run go test ./internal/dispatch/doctext -run %s -update", t.Name())
}
