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

// displayFixture is one document's display read in both modes, as testdata/display.json holds it.
type displayFixture struct {
	Name     string          `json:"name"`
	Markdown string          `json:"markdown"`
	Latest   json.RawMessage `json:"latest"`
	Version  json.RawMessage `json:"version"`
}

// displayCorpusDocuments are the documents the display read is held to: every one of
// testdata/corpus-display, which holds the shapes a reader must still be shown and no writer
// stores, the documents of testdata/corpus written to carry a U+0000 (nulCorpusDocuments), five
// documents of testdata/corpus - a list nested 33 deep, a mention, a reply quoting a block, a
// typed block with an attribute the server owns, and typed blocks of every type - and three of
// testdata/corpus that start with a byte order mark, which the read drops: before a checked task,
// before front matter, and before a U+0000 and CR LF line endings. Their fixture is a golden of
// the trees a reader is shown, read through the editor's engine with each mode's policy and steps
// (readForDisplay), so a change to any of them shows in its diff.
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

// TestReadForDisplayMatchesItsFixtures reads each document twice and holds both readings to
// testdata/display.json. Run it with PMDOC_WRITE_DISPLAY=1 to write that file from what this
// build reads, and read the diff: every line of it is a change to what a reader is shown.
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

// displayReading is the display read of markdown in mode, encoded as a response carries it
// (toDisplayJSON): the attributes the browser's schema supplies itself are no part of the
// golden, and neither is a block id the markdown did not name, since the read mints none.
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

// sameDisplayJSON compares two readings by what they hold rather than by their bytes, so the
// golden's indentation is no part of the comparison.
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

// TestReadForDisplayRefusesNothingTheWriterRefuses reads every document no writer stores and
// answers a tree for each: the display read never refuses (ReadForDisplay).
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

// TestReadForDisplayShowsADocumentPastTheElementLimitAsItsText reads markdown whose elements pass
// MaxDocumentElements as one paragraph of literal text per part between blank lines, the answer
// to a refusal no block can be named for (ReadForDisplay).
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

// A read past the element bound is refused by the engine, so the reader is shown each part
// between blank lines as one paragraph of its literal characters, with its line breaks kept.
func TestReadForDisplayShowsATextTheEngineRefusesAsItsLiteralText(t *testing.T) {
	t.Parallel()
	span := strings.Repeat(")_", MaxDocumentElements)
	markdown := "Lead **bold**\n\n" + span + "\nnext line\n"
	if _, err := Parse(markdown); !errors.Is(err, ErrTooManyElements) {
		t.Fatalf("the fallback fixture is not refused at the element bound: %v", err)
	}
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
		doc := ReadForDisplay(markdown, mode)
		if err := doc.Validate(); err != nil {
			t.Fatalf("mode %d: the display read is outside the schema: %v", mode, err)
		}
		if got := BlockNames(doc.Children); got != "two paragraphs" {
			t.Fatalf("mode %d: the display read holds %s, want the two parts as paragraphs", mode, got)
		}
		lead, part := doc.Children[0].Children, doc.Children[1].Children
		if len(lead) != 1 || lead[0].Text != "Lead **bold**" || len(lead[0].Marks) != 0 {
			t.Errorf("mode %d: the first part reads as %+v, want its literal text", mode, lead)
		}
		if len(part) != 3 || part[0].Text != span || part[1].Type != "hardbreak" || part[2].Text != "next line" {
			t.Errorf("mode %d: the second part reads as %+v, want its two lines with a hard break between", mode, part)
		}
	}
}

func TestReadForDisplaySettlesShortAndLongTableRowsInEveryMode(t *testing.T) {
	t.Parallel()
	markdown := "| h1 | h2 | h3 |\n| --- | --- | --- |\n| x |\n| a | b | c | | |\n\n| p | q |\n| --- | --- |\n| 1 | 2 |\n"
	cell := func(kind, text string) string {
		content := `{"type":"paragraph"}`
		if text != "" {
			content = `{"type":"paragraph","content":[{"type":"text","text":"` + text + `"}]}`
		}
		return `{"type":"` + kind + `","attrs":{"alignment":null},"content":[` + content + `]}`
	}
	row := func(kind string, cells ...string) string {
		return `{"type":"` + kind + `","content":[` + strings.Join(cells, ",") + `]}`
	}
	want := json.RawMessage(`{"type":"doc","content":[` +
		`{"type":"table","content":[` +
		row("table_header_row", cell("table_header", "h1"), cell("table_header", "h2"), cell("table_header", "h3")) + `,` +
		row("table_row", cell("table_cell", "x"), cell("table_cell", ""), cell("table_cell", "")) + `,` +
		row("table_row", cell("table_cell", "a"), cell("table_cell", "b"), cell("table_cell", "c")) +
		`]},` +
		`{"type":"table","content":[` +
		row("table_header_row", cell("table_header", "p"), cell("table_header", "q")) + `,` +
		row("table_row", cell("table_cell", "1"), cell("table_cell", "2")) +
		`]}]}`)
	for _, mode := range []struct {
		name string
		mode DisplayMode
	}{{"latest", DisplayLatest}, {"version", DisplayVersion}, {"body", DisplayBody}} {
		t.Run(mode.name, func(t *testing.T) {
			if got := displayReading(t, markdown, mode.mode); !sameDisplayJSON(t, got, want) {
				t.Errorf("the display read is %s, want %s", got, want)
			}
		})
	}
}

// An unknown record-mark kind is raw HTML, not a node the parser has no mark for. Reading it
// must not make the display fall back to literal text or change the document's root blocks.
func TestDisplayJSONKeepsUnknownRecordMarkSpansAsHTML(t *testing.T) {
	t.Parallel()
	for _, attribute := range []string{"data-dispatch", "data-proof"} {
		t.Run(attribute, func(t *testing.T) {
			opening := `<span ` + attribute + `="bogus" data-id="b1" data-by="ai:x">`
			markdown := opening + "\n\nAfter\n"
			want := &Node{Type: "doc", Children: []*Node{
				{Type: "paragraph", Children: []*Node{{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(opening)}}}}},
				paragraph("After"),
			}}
			encoded, err := json.Marshal(want.toDisplayJSON())
			if err != nil {
				t.Fatal(err)
			}
			for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
				got := DisplayJSON(markdown, mode)
				if !sameDisplayJSON(t, got, encoded) {
					t.Errorf("mode %d reads %s, want %s", mode, got, encoded)
				}
			}
		})
	}
}

// TestReadForDisplayDrawsACodeBlockAsTheEditorReadsItsLanguage holds the display read to the
// editor's reading of a fence's info string, which decodes a character reference: the block is a
// code block of language `go&x`, and the blocks around it keep their formatting.
func TestReadForDisplayDrawsACodeBlockAsTheEditorReadsItsLanguage(t *testing.T) {
	t.Parallel()
	fence := "```"
	markdown := "# A heading\n\n" + fence + "go&amp;x\nx := 1\n" + fence + "\n\n*emphasis* after\n"
	doc := ReadForDisplay(markdown, DisplayLatest)
	if err := doc.Validate(); err != nil {
		t.Fatalf("the display read is outside the schema: %v", err)
	}
	if got := BlockNames(doc.Children); got != "a heading, a code block and a paragraph" {
		t.Fatalf("the display read holds %s", got)
	}
	code := doc.Children[1]
	if language := attrsOf[CodeBlockAttrs](code.Attrs.Core).Language.Value(); language != "go&x" || len(code.Children) != 1 || code.Children[0].Text != "x := 1" {
		t.Fatalf("the code block reads as language %q holding %+v, want go&x holding x := 1", language, code.Children)
	}
	last := doc.Children[2]
	if len(last.Children) != 2 || len(last.Children[0].Marks) != 1 || last.Children[0].Marks[0].Type != "emphasis" {
		t.Errorf("the paragraph after it lost its formatting: %+v", last.Children)
	}
}

// TestReadForDisplayEndsAnUnknownBlocksLinesAtEveryLineEnding holds the unknown-directive rule
// to the line endings a stored text actually carries. A message is stored as it was sent, and a
// person or an agent writing through a Windows client sends CRLF, while a lone CR reaches the
// store the same way (e2e/unknown-directive.stub.e2e.ts). The fence lines of an unknown directive
// read as paragraph text line by line, so each of its lines is its own paragraph whichever
// ending the text uses: with LF the read already does this, and the two others must agree with
// it, since a reader is shown one body and not three readings of it. A line ending left inside
// a text node is worse than a wrong block: HTML draws neither CR nor CRLF as a break, so the
// lines run together on the page.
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

// nulCorpusDocuments are the corpus documents written to hold a U+0000: the one main added with
// #2507, which holds one in each place markdown can carry one, and one per attribute the display
// read writes a value into, so the differential proves each of those seams on a document of its
// own rather than on one document that happens to cover them all.
var nulCorpusDocuments = []string{
	"nul-characters",
	"nul-in-a-directive-attribute",
	"nul-in-a-fence-info-string",
	"nul-in-a-link-destination",
	"nul-in-an-image",
}

// TestReadForDisplayReplacesANulAsEveryOtherReaderDoes holds the display read to the one rule
// every other reader of the same text already follows: CommonMark replaces U+0000 with U+FFFD,
// which is what Parse does and what the browser's own engines do, so a reader is shown the
// replacement character. The display read kept the NUL, so a text holding one was served to the
// dashboard as a tree whose text node carried a raw U+0000 where every other reading of the same
// bytes carries U+FFFD - the disagreement the differential's two cross-reader gates reported on
// testdata/corpus/nul-characters.md, the document main added with #2507.
//
// A text node is not the only place the character reached: the read writes attribute values of
// its own - a fence's info string, a link's destination, an image's address, alt text and title,
// a directive's attribute value - on a node and on a mark, and each of those is a seam the one
// rule must hold at. The walk below reads all three, over every document written to carry a NUL
// (nulCorpusDocuments).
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

// nulsHeld is every place in doc that holds a U+0000 - a node's text, a node's attribute and a
// mark's attribute - each named by the node types that reach it and by the value it stands in,
// so a failure says where the character is rather than how many there are. The attributes of one
// node are read in name order, so two runs name the same places in the same order.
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
