package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type displayFixture struct {
	Name     string          `json:"name"`
	Markdown string          `json:"markdown"`
	Latest   json.RawMessage `json:"latest"`
	Version  json.RawMessage `json:"version"`
}

func displayCorpusDocuments(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "corpus-display", "*.md"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("testdata/corpus-display: %d documents, %v", len(paths), err)
	}
	for _, name := range nulCorpusDocuments {
		paths = append(paths, filepath.Join("testdata", "corpus", name+".md"))
	}
	for _, name := range []string{
		"list-nested-33-deep", "mention", "reply-quoting-a-block",
		"typed-block-with-a-server-attribute", "typed-blocks-of-every-type",
		"byte-order-mark-before-a-checked-task", "byte-order-mark-before-front-matter",
		"byte-order-mark-before-a-nul-and-crlf-line-endings",
	} {
		paths = append(paths, filepath.Join("testdata", "corpus", name+".md"))
	}
	return paths
}

func TestReadForDisplayMatchesItsFixtures(t *testing.T) {
	t.Parallel()
	path := filepath.Join("testdata", "display.json")
	fixtures := make([]displayFixture, 0, len(displayCorpusDocuments(t)))
	for _, document := range displayCorpusDocuments(t) {
		markdown, err := os.ReadFile(document)
		if err != nil {
			t.Fatal(err)
		}
		fixture := displayFixture{Name: strings.TrimSuffix(filepath.Base(document), ".md"), Markdown: string(markdown)}
		fixture.Latest = displayReading(t, string(markdown), DisplayLatest)
		fixture.Version = displayReading(t, string(markdown), DisplayVersion)
		fixtures = append(fixtures, fixture)
	}
	next, err := json.MarshalIndent(fixtures, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	next = append(next, '\n')
	if os.Getenv("PMDOC_WRITE_DISPLAY") != "" {
		if err := os.WriteFile(path, next, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s (%d documents)", path, len(fixtures))
		return
	}
	golden, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want []displayFixture
	if err := json.Unmarshal(golden, &want); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if len(want) != len(fixtures) {
		t.Fatalf("%s holds %d documents, the display corpus has %d: run with PMDOC_WRITE_DISPLAY=1", path, len(want), len(fixtures))
	}
	for index, fixture := range fixtures {
		t.Run(fixture.Name, func(t *testing.T) {
			if want[index].Name != fixture.Name {
				t.Fatalf("%s holds %q where the corpus has %q", path, want[index].Name, fixture.Name)
			}
			for _, mode := range []struct {
				name        string
				got, golden json.RawMessage
			}{
				{"latest", fixture.Latest, want[index].Latest},
				{"version", fixture.Version, want[index].Version},
			} {
				if !sameDisplayJSON(t, mode.got, mode.golden) {
					t.Errorf("%s reading differs from %s:\n got: %s\nwant: %s", mode.name, path, mode.got, mode.golden)
				}
			}
		})
	}
}

func displayReading(t *testing.T, markdown string, mode DisplayMode) json.RawMessage {
	t.Helper()
	doc := ReadForDisplay(markdown, mode)
	if err := doc.Validate(); err != nil {
		t.Fatalf("the display read is outside the schema: %v", err)
	}
	encoded, err := json.Marshal(doc.toDisplayJSON())
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func sameDisplayJSON(t *testing.T, got, want json.RawMessage) bool {
	t.Helper()
	left, err := FromJSON(got)
	if err != nil {
		t.Fatalf("the display read: %v", err)
	}
	right, err := FromJSON(want)
	if err != nil {
		t.Fatalf("the golden reading: %v", err)
	}
	return left.EqualWithBlockIDs(right)
}

func TestReadForDisplayRefusesNothingTheWriterRefuses(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob(filepath.Join("testdata", "corpus-errors", "*.md"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("testdata/corpus-errors: %d documents, %v", len(paths), err)
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			markdown, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Parse(string(markdown)); err == nil {
				t.Fatalf("%s is stored by the writer, so it belongs in testdata/corpus", path)
			}
			doc := ReadForDisplay(string(markdown), DisplayLatest)
			if err := doc.Validate(); err != nil {
				t.Fatalf("the display read is outside the schema: %v", err)
			}
		})
	}
}

func TestReadForDisplayShowsADocumentPastTheElementLimitAsItsText(t *testing.T) {
	t.Parallel()
	markdown := strings.Repeat(")_", MaxDocumentElements) + "\n\nthe second part\n"
	if _, err := Parse(markdown); !errors.Is(err, ErrTooManyElements) {
		t.Fatalf("Parse() = %v, want ErrTooManyElements", err)
	}
	doc := ReadForDisplay(markdown, DisplayLatest)
	if err := doc.Validate(); err != nil {
		t.Fatalf("the display read is outside the schema: %v", err)
	}
	if len(doc.Children) != 2 {
		t.Fatalf("the display read holds %s, want two paragraphs", BlockNames(doc.Children))
	}
	for index, want := range []string{strings.Repeat(")_", MaxDocumentElements), "the second part"} {
		block := doc.Children[index]
		if block.Type != "paragraph" || len(block.Children) != 1 || block.Children[0].Text != want {
			t.Errorf("block %d is %s holding %d nodes, want one paragraph of the part's own text", index, block.Type, len(block.Children))
		}
	}
}

func TestReadBodyPartyReferencesPastDocumentWeightLimit(t *testing.T) {
	t.Parallel()
	const citations = "> Earlier note to dispatch://role/quoted\n" +
		"continued to dispatch://role/lazy\n\n" +
		"```text\ndispatch://role/fenced\n```\n\n" +
		"An inline citation is `dispatch://role/inline`.[^source]\n\n" +
		"[^source]: dispatch://role/footnote\n\n"
	paragraph := strings.TrimSpace(strings.Repeat("a  \n", 6_000))
	longReply := citations + strings.Join([]string{paragraph, paragraph, paragraph}, "\n\n")
	for _, test := range []struct {
		name string
		tail string
		want []string
	}{
		{name: "authored role after the weight limit", tail: "\n\nPlease ask dispatch://role/reviewer.\n", want: []string{"role:reviewer"}},
		{name: "quoted code and footnote citations alone"},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := longReply + test.tail
			if _, err := Parse(body); !errors.Is(err, ErrTooManyElements) {
				t.Fatalf("the fixture must exceed the document weight limit, got %v", err)
			}
			var got []string
			for _, ref := range ReadBodyPartyReferences(body, text.Origins{}) {
				got = append(got, ref.Kind+":"+ref.ID)
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("body recipients = %v, want %v", got, test.want)
			}
		})
	}
}

func TestReadBodyPartyReferencesDiscardsIncompleteParse(t *testing.T) {
	t.Parallel()
	body := "Please ask dispatch://role/reviewer.\n\n" + strings.Repeat("# a\n\n", nodeGuard*MaxDocumentElements+1)
	if got := ReadBodyPartyReferences(body, text.Origins{}); len(got) != 0 {
		t.Fatalf("a parse stopped by the node limit nominated recipients: %+v", got)
	}
}

func TestReadForDisplayShowsARefusedBlockAsItsTextAndKeepsTheOthers(t *testing.T) {
	t.Parallel()
	fence := "```"
	markdown := "# A heading\n\n" + fence + "go&amp;x\nx := 1\n" + fence + "\n\n*emphasis* after\n"
	if _, err := Parse(markdown); err == nil {
		t.Fatal("Parse() stored the document; this test wants one it refuses")
	}
	doc := ReadForDisplay(markdown, DisplayLatest)
	if err := doc.Validate(); err != nil {
		t.Fatalf("the display read is outside the schema: %v", err)
	}
	if got := BlockNames(doc.Children); got != "a heading and two paragraphs" {
		t.Fatalf("the display read holds %s", got)
	}
	code := doc.Children[1]
	want := []string{fence + "go&amp;x", "x := 1", fence}
	for index, line := range want {
		node := code.Children[2*index]
		if code.Type != "paragraph" || len(code.Children) != 5 || node.Text != line {
			t.Fatalf("the refused block reads as %s holding %d nodes, want one paragraph of its three lines", code.Type, len(code.Children))
		}
	}
	last := doc.Children[2]
	if len(last.Children) != 2 || len(last.Children[0].Marks) != 1 || last.Children[0].Marks[0].Type != "emphasis" {
		t.Errorf("the paragraph after it lost its formatting: %+v", last.Children)
	}
}

func TestReadForDisplayEndsAnUnknownBlocksLinesAtEveryLineEnding(t *testing.T) {
	t.Parallel()
	want := []string{":::a", "body words", ":::"}
	for _, ending := range []struct{ name, between string }{
		{"a line feed", "\n"},
		{"a carriage return and a line feed", "\r\n"},
		{"a lone carriage return", "\r"},
	} {
		t.Run(ending.name, func(t *testing.T) {
			markdown := "Lead **bold**\n\n" + strings.Join(want, ending.between) + "\n\nAfter"
			doc := ReadForDisplay(markdown, DisplayLatest)
			if err := doc.Validate(); err != nil {
				t.Fatalf("the display read is outside the schema: %v", err)
			}
			if got := len(doc.Children); got != len(want)+2 {
				t.Fatalf("the display read holds %s, want the lead, the block's %d lines and the line after it", BlockNames(doc.Children), len(want))
			}
			for index, line := range want {
				block := doc.Children[index+1]
				if block.Type != "paragraph" || len(block.Children) != 1 || block.Children[0].Text != line {
					t.Errorf("line %d reads as %s holding %d nodes, want one paragraph of %q", index, block.Type, len(block.Children), line)
				}
			}
			for _, block := range doc.Children {
				for _, node := range block.Children {
					if strings.ContainsAny(node.Text, "\r\n") {
						t.Errorf("a text node keeps a line ending, which draws as no break at all: %q", node.Text)
					}
				}
			}
		})
	}
}

var nulCorpusDocuments = []string{
	"nul-characters",
	"nul-in-a-directive-attribute",
	"nul-in-a-fence-info-string",
	"nul-in-a-link-destination",
	"nul-in-an-image",
}

func TestReadForDisplayReplacesANulAsEveryOtherReaderDoes(t *testing.T) {
	t.Parallel()
	for _, name := range nulCorpusDocuments {
		t.Run(name, func(t *testing.T) {
			markdown, err := os.ReadFile(filepath.Join("testdata", "corpus", name+".md"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.ContainsRune(string(markdown), 0) {
				t.Fatalf("%s.md holds no U+0000; this test is about documents that do", name)
			}
			written, err := Parse(string(markdown))
			if err != nil {
				t.Fatalf("the writer refuses the document this test is about: %v", err)
			}
			if held := nulsHeld(written); len(held) != 0 {
				t.Fatalf("Parse keeps a NUL at %s; this test assumes it replaces them", strings.Join(held, ", "))
			}
			for _, mode := range []struct {
				name string
				mode DisplayMode
			}{{"the latest mode", DisplayLatest}, {"the version mode", DisplayVersion}} {
				t.Run(mode.name, func(t *testing.T) {
					doc := ReadForDisplay(string(markdown), mode.mode)
					if err := doc.Validate(); err != nil {
						t.Fatalf("the display read is outside the schema: %v", err)
					}
					if held := nulsHeld(doc); len(held) != 0 {
						t.Errorf("the display read keeps a NUL at %s, where Parse and both browser engines answer U+FFFD",
							strings.Join(held, ", "))
					}
				})
			}
		})
	}
}

func nulsHeld(doc *Node) []string {
	var held []string
	attrs := func(path string, values []attrEntry) {
		for _, attr := range values {
			if text, ok := attr.value.(string); ok && strings.ContainsRune(text, 0) {
				held = append(held, fmt.Sprintf("%s attribute %s = %q", path, attr.name, text))
			}
		}
	}
	var walk func(node *Node, path string)
	walk = func(node *Node, path string) {
		path += "/" + node.Type
		if strings.ContainsRune(node.Text, 0) {
			held = append(held, fmt.Sprintf("%s text %q", path, node.Text))
		}
		attrs(path, node.Attrs.entries(node.Type, false))
		for _, mark := range node.Marks {
			attrs(path+" mark "+mark.Type, mark.Attrs.entries(mark.Type))
		}
		for _, child := range node.Children {
			walk(child, path)
		}
	}
	walk(doc, "")
	return held
}
