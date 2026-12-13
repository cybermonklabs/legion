package pmdoc

import (
	"encoding/json"
	"os"
	"testing"
)

// codeSpanLinesPath holds the code spans both writers are held to: each row's code value, and the
// markdown each writer writes of the paragraph `a `, or the row's text, and that code in a place,
// with a paragraph `next` after it where the row says so, with the code's text both readers read
// that markdown as, or null where a blank line in the code ends the paragraph before any reader
// reads the span. packages/proof-editor/tests/code-span-lines.test.ts reads the same rows.
const codeSpanLinesPath = "testdata/code-span-lines.json"

type codeSpanLineRow struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// Text is the paragraph's text before the code, `a ` where it is empty.
	Text string `json:"text"`
	// Next is whether a paragraph `next` follows the place's blocks.
	Next   bool `json:"next"`
	Writes []struct {
		Place string `json:"place"`
		// By is which writer writes Markdown: "go", "browser" or "both".
		By       string  `json:"by"`
		Markdown string  `json:"markdown"`
		Code     *string `json:"code"`
		// Again is whether the writer writes what it reads back as the same markdown.
		Again bool `json:"again"`
	} `json:"writes"`
}

// renderedTree is doc's rendering and the tree the render wrote (writtenTree).
func renderedTree(doc *Node) (string, *Node, error) {
	r, err := render(doc, maxSpanCells)
	if err != nil {
		return "", nil, err
	}
	return r.b.String(), r.writtenTree(), nil
}

// Go's writer writes a code span's line ending as a space only where the line after it, as it is
// written, changes the paragraph, and the browser editor's writer where one of its `atBreak`
// patterns matches that line or the line opens a directive Go's reader refuses; each row holds
// each writer's bytes as they are, and the code's text each reader reads them as, none derived from
// either writer. Go's reader and Go's write path, which reads each CR LF as a line feed
// (LineFeeds), read each writer's bytes here, and the browser editor's reader through
// testdata/engine-answers.json. Go's reader and the browser editor's read the tree Go's writer says
// it wrote; Go's write path reads that tree with each CR LF of the code as a line feed.
func TestCodeSpanLinesReadBackInTheirParagraph(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(codeSpanLinesPath)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Rows []codeSpanLineRow `json:"rows"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("reading %s: %v", codeSpanLinesPath, err)
	}

	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	code := func(value string) *Node {
		return &Node{Type: "text", Text: value, Marks: []Mark{{Type: "inlineCode"}}}
	}
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	doc := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }
	// The list item is a tight item as both readers read one under a number.
	item := func(blocks ...*Node) *Node {
		return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Label: Some("•"), ListType: Some("bullet"), Checked: Null[bool](), Spread: Some(false)}}, Children: blocks}
	}
	quote := func(p *Node) *Node { return &Node{Type: "blockquote", Children: []*Node{p}} }
	list := func(blocks ...*Node) *Node {
		return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}, Children: []*Node{item(blocks...)}}
	}
	orderedList := func(blocks ...*Node) *Node { return doc(list(blocks...)) }
	footnote := func(block *Node) *Node {
		return doc(
			paragraph(text("x"), &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("1")}}}),
			&Node{Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("1")}}, Children: []*Node{block}},
		)
	}
	places := map[string]func(paragraph *Node) *Node{
		"at the top level":         func(p *Node) *Node { return doc(p) },
		"in a quote":               func(p *Node) *Node { return doc(quote(p)) },
		"in an ordered list item":  func(p *Node) *Node { return orderedList(p) },
		"in a footnote definition": footnote,
		// A list item opens with a paragraph in the Proof schema, so both readers read a quote on
		// the marker's line as an empty paragraph and the quote.
		"in a quote in an ordered list item":  func(p *Node) *Node { return orderedList(paragraph(), quote(p)) },
		"in a quote in a footnote definition": func(p *Node) *Node { return footnote(quote(p)) },
		"in an ordered list item in a quote":  func(p *Node) *Node { return doc(quote(list(p))) },
	}

	var read []string
	engine := map[string]*Node{}
	for _, row := range fixture.Rows {
		for _, write := range row.Writes {
			if _, asked := engine[write.Markdown]; write.Code != nil && !asked {
				engine[write.Markdown] = nil
				read = append(read, write.Markdown)
			}
		}
	}
	for index, reading := range engineReadings(t, read) {
		engine[read[index]] = reading
	}

	empty := doc(paragraph())
	for _, row := range fixture.Rows {
		for _, write := range row.Writes {
			holding := places[write.Place]
			if holding == nil {
				t.Fatalf("%s: no place %q", row.Name, write.Place)
			}
			// placed is the row's paragraph with the code value in the place.
			placed := func(value string) *Node {
				words := row.Text
				if words == "" {
					words = "a "
				}
				tree := holding(paragraph(text(words), code(value)))
				if row.Next {
					tree.Children = append(tree.Children, paragraph(text("next")))
				}
				return tree
			}
			t.Run(write.Place+": "+row.Name+", "+write.By, func(t *testing.T) {
				t.Parallel()
				tree := placed(row.Value)
				if write.By != "browser" {
					markdown, written, err := renderedTree(tree)
					if err != nil {
						t.Fatalf("Render() = %v", err)
					}
					if markdown != write.Markdown {
						t.Fatalf("Render() = %q, want %q", markdown, write.Markdown)
					}
					if write.Code != nil {
						if want := placed(*write.Code); !written.Equal(want) {
							got, _ := written.JSON()
							t.Fatalf("%q is the render's tree %s, want the code %q", markdown, got, *write.Code)
						}
						if misread, err := NewMisread(empty, tree); err != nil || misread != "" {
							t.Fatalf("NewMisread() = %q, %v, want the write to read back as written", misread, err)
						}
					}
				}
				if write.Code == nil {
					return
				}
				want := placed(*write.Code)
				back, err := Parse(write.Markdown)
				if err != nil {
					t.Fatalf("Parse(%q) = %v", write.Markdown, err)
				}
				if !back.Equal(want) {
					got, _ := back.JSON()
					t.Fatalf("Go reads %q as %s, want the code %q", write.Markdown, got, *write.Code)
				}
				stored, err := ParseForWrite(write.Markdown, nil)
				if err != nil {
					t.Fatalf("Go's write path refuses %q: %v", write.Markdown, err)
				}
				if lineFeeds := placed(LineFeeds(*write.Code)); !stored.Equal(lineFeeds) {
					got, _ := stored.JSON()
					t.Fatalf("Go's write path reads %q as %s, want the code %q", write.Markdown, got, LineFeeds(*write.Code))
				}
				reading := engine[write.Markdown]
				if reading == nil {
					t.Fatalf("the browser editor reads %q as no tree", write.Markdown)
				}
				if !reading.Equal(back) {
					got, _ := reading.JSON()
					t.Fatalf("the browser editor reads %q as %s, want the code %q", write.Markdown, got, *write.Code)
				}
				if write.Again && write.By != "browser" {
					// What Go reads back is written again as the same markdown.
					if again, err := Render(back); err != nil || again != write.Markdown {
						t.Fatalf("Render(Parse(%q)) = %q, %v, want the same markdown", write.Markdown, again, err)
					}
				}
			})
		}
	}
}

// Go's bytes for a paragraph whose line a hard break opens with HTML Go's reader refuses as a
// block, which is written four spaces in once it ends (indentHTMLLine), then a code span holding a
// lone CR. A lone CR in code is written as a line feed (literalLineFeeds), and the line after it
// opens a heading, which would change the paragraph: Go writes that line ending as a space, after
// the four spaces the HTML's line takes, and reads the paragraph back as the tree it wrote.
func TestCodeSpanLineEndingOnAnIndentedHTMLLineIsWrittenWhereItStands(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: "x"},
		{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
		{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<div>")}}},
		{Type: "text", Text: " a "},
		{Type: "text", Text: "b\r# c", Marks: []Mark{{Type: "inlineCode"}}},
		{Type: "text", Text: " y"},
	}}}}
	markdown, err := Render(doc)
	if want := "x\\\n    <div> a `b # c` y\n"; err != nil || markdown != want {
		t.Fatalf("Render() = %q, %v; want %q", markdown, err, want)
	}
	back, written, err := readBack(doc, maxSpanCells)
	if err != nil {
		t.Fatalf("readBack() = %v", err)
	}
	if difference := readDifference(written, back, skip{}); difference != "" {
		t.Fatalf("%q reads back otherwise: %s", markdown, difference)
	}
	if code := back.Children[0].Children[4]; code.Text != "b # c" || !HasMark(code, "inlineCode") {
		t.Fatalf("%q reads back holding the node %+v, want the code `b # c`", markdown, code)
	}
}
