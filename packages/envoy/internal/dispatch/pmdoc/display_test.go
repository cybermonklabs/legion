package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		"linked-images", "list-nested-33-deep", "mention", "reply-quoting-a-block",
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

// TestReadForDisplayShowsARefusedBlockAsItsTextAndKeepsTheOthers holds the per-block answer: a
// block of HTML, which the Proof schema holds nothing like so no writer stores it, is shown as its
// own text, a paragraph holding its HTML as written (drawDisplayHTML), and the blocks around it keep
// their formatting. A fenced code block whose language holds a character reference is read decoded
// in a document's modes, as the browser's engines read it, and is shown as its own text in a
// body's, whose readers keep goldmark's reading and refuse it.
func TestReadForDisplayShowsARefusedBlockAsItsTextAndKeepsTheOthers(t *testing.T) {
	t.Parallel()
	markdown := "# A heading\n\n<div>\nhtml block\n</div>\n\n*emphasis* after\n"
	if _, err := Parse(markdown); err == nil {
		t.Fatal("Parse() stored the document; this test wants one it refuses")
	}
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion} {
		doc := ReadForDisplay(markdown, mode)
		if err := doc.Validate(); err != nil {
			t.Fatalf("the display read is outside the schema: %v", err)
		}
		if got := BlockNames(doc.Children); got != "a heading and two paragraphs" {
			t.Fatalf("the display read holds %s", got)
		}
		html := doc.Children[1]
		if html.Type != "paragraph" || len(html.Children) != 1 || html.Children[0].Type != "html" || attrsOf[HTMLAttrs](html.Children[0].Attrs.Core).Value != Some("<div>\nhtml block\n</div>") {
			got, _ := html.JSON()
			t.Fatalf("the refused block reads as %s, want one paragraph of its HTML as written", got)
		}
		last := doc.Children[2]
		if len(last.Children) != 2 || len(last.Children[0].Marks) != 1 || last.Children[0].Marks[0].Type != "emphasis" {
			t.Errorf("the paragraph after it lost its formatting: %+v", last.Children)
		}
	}
	fence := "```"
	language := "# A heading\n\n" + fence + "go&amp;x\nx := 1\n" + fence + "\n\n*emphasis* after\n"
	if doc := ReadForDisplay(language, DisplayLatest); BlockNames(doc.Children) != "a heading, a code block and a paragraph" ||
		attrsOf[CodeBlockAttrs](doc.Children[1].Attrs.Core).Language != Some("go&x") {
		t.Fatalf("a document's display read holds %s, want the code block's language decoded", BlockNames(doc.Children))
	}
	doc := ReadForDisplay(language, DisplayBody)
	code := doc.Children[1]
	for index, line := range []string{fence + "go&amp;x", "x := 1", fence} {
		if code.Type != "paragraph" || len(code.Children) != 5 || code.Children[2*index].Text != line {
			t.Fatalf("a body's refused block reads as %s holding %d nodes, want one paragraph of its three lines", code.Type, len(code.Children))
		}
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

// TestTheDisplayReadDrawsADefinitionAsNothingInADocument holds that DisplayLatest and
// DisplayVersion draw nothing for a link reference definition and a link for its use, while
// DisplayBody keeps drawing the definition as a paragraph of its literal text beside the link.
func TestTheDisplayReadDrawsADefinitionAsNothingInADocument(t *testing.T) {
	t.Parallel()
	markdown := "See [text][ref].\n\n[ref]: https://example.com/a\n"
	wantUseParagraph := &Node{
		Type: "paragraph",
		Children: []*Node{
			{Type: "text", Text: "See "},
			{Type: "text", Text: "text", Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com/a"), Title: Null[string]()}}}}},
			{Type: "text", Text: "."},
		},
	}

	for _, mode := range []struct {
		name string
		mode DisplayMode
	}{
		{"DisplayLatest", DisplayLatest},
		{"DisplayVersion", DisplayVersion},
	} {
		t.Run(mode.name, func(t *testing.T) {
			got := ReadForDisplay(markdown, mode.mode)
			if err := got.Validate(); err != nil {
				t.Fatalf("ReadForDisplay(%s) invalid: %v", mode.name, err)
			}
			want := &Node{Type: "doc", Children: []*Node{wantUseParagraph}}
			if !got.Equal(want) {
				t.Errorf("ReadForDisplay(%s) =\n%#v\nwant only the resolved link paragraph (no definition):\n%#v", mode.name, got, want)
			}
		})
	}

	t.Run("DisplayBody", func(t *testing.T) {
		got := ReadForDisplay(markdown, DisplayBody)
		if err := got.Validate(); err != nil {
			t.Fatalf("ReadForDisplay(DisplayBody) invalid: %v", err)
		}
		want := &Node{
			Type: "doc",
			Children: []*Node{
				wantUseParagraph,
				{Type: "paragraph", Children: []*Node{{Type: "text", Text: "[ref]: https://example.com/a"}}},
			},
		}
		if !got.Equal(want) {
			t.Errorf("ReadForDisplay(DisplayBody) =\n%#v\nwant link paragraph plus literal definition paragraph:\n%#v", got, want)
		}
	})
}
