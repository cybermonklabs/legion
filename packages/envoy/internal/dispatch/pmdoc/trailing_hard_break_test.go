package pmdoc

import (
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// A hard break at the end of a paragraph has no markdown form: CommonMark's backslash and its two
// trailing spaces each read back as text there (§6.7, Examples 644 and 645), and the browser
// editor's own writer drops the break. One Shift-Enter at the end of a paragraph leaves exactly
// that tree, so it is stored as the paragraph's text alone, with no backslash and no blank line
// after it, and a tight list it stands in stays tight (INFRA-4345 R23). These are the three trees
// INFRA-4848's architect measured in the headless harness at main fa7a102e
// (dispatch://INFRA-4345/comment/1bac8c6c-2d68-4623-8e24-208f767b406d), where Go wrote
// "Hello world\\\n", read it back holding a literal backslash, and read the first item's list
// back loose.

// trailingHardBreak is the hard break one Shift-Enter makes.
func trailingHardBreak() *Node {
	return &Node{Type: "hardbreak", Attrs: Attrs{"isInline": false}}
}

// withTrailingBreak is markdown read by Parse, with a hard break appended to the children of the
// paragraph at path, each step an index into Children.
func withTrailingBreak(t *testing.T, markdown string, path ...int) *Node {
	t.Helper()
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	paragraph := doc
	for _, index := range path {
		paragraph = paragraph.Children[index]
	}
	if paragraph.Type != "paragraph" {
		t.Fatalf("the node at %v of %q is a %s, want a paragraph", path, markdown, paragraph.Type)
	}
	paragraph.Children = append(paragraph.Children, trailingHardBreak())
	return doc
}

func TestAHardBreakThatEndsAParagraphIsStoredAsNothing(t *testing.T) {
	for _, row := range []struct {
		name, markdown string
		path           []int
	}{
		{"a plain paragraph", "Hello world\n", []int{0}},
		{"the last item of a tight list", "- one\n- two\n", []int{0, 1, 0}},
		{"the first item of a tight list", "- one\n- two\n", []int{0, 0, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc := withTrailingBreak(t, row.markdown, row.path...)
			rendered, err := Render(doc)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if rendered != row.markdown {
				t.Errorf("rendered %q, want %q: the break is written as nothing, so no backslash ends the paragraph and no blank line follows it", rendered, row.markdown)
			}
			if strings.Contains(rendered, `\`) {
				t.Errorf("rendered %q, which holds a backslash the person did not type", rendered)
			}
			back, err := Parse(rendered)
			if err != nil {
				t.Fatalf("parse the rendering %q: %v", rendered, err)
			}
			want, err := Parse(row.markdown)
			if err != nil {
				t.Fatalf("parse %q: %v", row.markdown, err)
			}
			if !back.Equal(want) {
				got, _ := back.JSON()
				wanted, _ := want.JSON()
				t.Errorf("the rendering reads back as\n\t%s\nwant the paragraph's text without the break, the list as tight as it was:\n\t%s", got, wanted)
			}
			if err := RefuseMisreadDocument(doc); err != nil {
				t.Errorf("the read-back judge refuses the tree: %v", err)
			}
		})
	}
}

// Every hard break that nothing follows in its paragraph is written as nothing: a second such
// break, and a line feed just before one. A hard break that spaces follow is no such break: the
// spaces are written as character references, so the line after the break is not empty and the
// break reads back, as at main. Each rendering is the markdown given, ends no textblock with a
// backslash, and is accepted by the read-back judge.
func TestEveryHardBreakAtATextblocksEndIsWrittenAsNothing(t *testing.T) {
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	for _, row := range []struct {
		name string
		doc  *Node
		want string
	}{
		{"two breaks", &Node{Type: "doc", Children: []*Node{paragraph(text("a"), trailingHardBreak(), trailingHardBreak())}}, "a\n"},
		{"a line feed, then a break", &Node{Type: "doc", Children: []*Node{paragraph(text("a\n"), trailingHardBreak())}}, "a\n"},
		{"a break, then text, then a break", &Node{Type: "doc", Children: []*Node{paragraph(text("a"), trailingHardBreak(), text("b"), trailingHardBreak())}}, "a\\\nb\n"},
		{"a break, then spaces", &Node{Type: "doc", Children: []*Node{paragraph(text("a"), trailingHardBreak(), text("  "))}}, "a\\\n&#32;&#32;\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rendered, err := Render(row.doc)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if rendered != row.want {
				t.Errorf("rendered %q, want %q", rendered, row.want)
			}
			if strings.HasSuffix(strings.TrimRight(rendered, "\n"), `\`) {
				t.Errorf("rendered %q, which ends its textblock with a backslash", rendered)
			}
			if err := RefuseMisreadDocument(row.doc); err != nil {
				t.Errorf("the read-back judge refuses the tree, rendered %q: %v", rendered, err)
			}
		})
	}
}

// A hard break that ends a heading or a table cell is written as nothing too: the heading keeps
// its one-line form, with no setext underline and no trailing space written as a character
// reference, and reads back as one heading; the cell reads back as one cell, holding its text.
// Each rendering is the rendering of the same block with no break, and the read-back judge
// accepts the tree.
func TestAHardBreakThatEndsAHeadingOrATableCellIsStoredAsNothing(t *testing.T) {
	for _, row := range []struct {
		name, markdown string
		path           []int
	}{
		{"a level-1 heading", "# Title\n", []int{0}},
		{"a level-3 heading", "### Title\n", []int{0}},
		{"a table cell", "| a | b |\n| --- | --- |\n| c | d |\n", []int{0, 1, 0, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			want, err := Parse(row.markdown)
			if err != nil {
				t.Fatalf("parse %q: %v", row.markdown, err)
			}
			wantMarkdown, err := Render(want)
			if err != nil {
				t.Fatalf("render %q with no break: %v", row.markdown, err)
			}
			doc, err := Parse(row.markdown)
			if err != nil {
				t.Fatalf("parse %q: %v", row.markdown, err)
			}
			block := doc
			for _, index := range row.path {
				block = block.Children[index]
			}
			block.Children = append(block.Children, trailingHardBreak())
			rendered, err := Render(doc)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if rendered != wantMarkdown {
				t.Errorf("rendered %q, want %q, the block's rendering with no break", rendered, wantMarkdown)
			}
			for _, written := range []string{`\`, "&#", "===", "---\n"} {
				if strings.Contains(rendered, written) && !strings.Contains(wantMarkdown, written) {
					t.Errorf("rendered %q, which holds %q", rendered, written)
				}
			}
			back, err := Parse(rendered)
			if err != nil {
				t.Fatalf("parse the rendering %q: %v", rendered, err)
			}
			if !back.Equal(want) {
				got, _ := back.JSON()
				t.Errorf("the rendering reads back as %s, want the block without the break", got)
			}
			if err := RefuseMisreadDocument(doc); err != nil {
				t.Errorf("the read-back judge refuses the tree: %v", err)
			}
		})
	}
}

// A paragraph that holds only a hard break is written as an empty paragraph is, alone in its
// document and between two others.
func TestAParagraphHoldingOnlyAHardBreakIsWrittenAsAnEmptyOne(t *testing.T) {
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	doc := func(children ...*Node) *Node { return &Node{Type: "doc", Children: children} }
	for _, row := range []struct {
		name          string
		broken, empty *Node
	}{
		{"alone", doc(paragraph(trailingHardBreak())), doc(paragraph())},
		{"between two paragraphs", doc(paragraph(text("a")), paragraph(trailingHardBreak()), paragraph(text("b"))),
			doc(paragraph(text("a")), paragraph(), paragraph(text("b")))},
	} {
		t.Run(row.name, func(t *testing.T) {
			want, err := Render(row.empty)
			if err != nil {
				t.Fatalf("render the empty paragraph: %v", err)
			}
			rendered, err := Render(row.broken)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if rendered != want {
				t.Errorf("rendered %q, want %q, the empty paragraph's rendering", rendered, want)
			}
		})
	}
}

// A hard break with text after it in its paragraph has its markdown form, and is written as at
// main: a backslash and a newline, which reads back as the break.
func TestAHardBreakInsideAParagraphIsWrittenAsBefore(t *testing.T) {
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: "Hello"}, trailingHardBreak(), {Type: "text", Text: "world"},
	}}}}
	rendered, err := Render(doc)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if want := "Hello\\\nworld\n"; rendered != want {
		t.Errorf("rendered %q, want %q", rendered, want)
	}
	back, err := Parse(rendered)
	if err != nil {
		t.Fatalf("parse the rendering %q: %v", rendered, err)
	}
	if !back.Equal(doc) {
		got, _ := back.JSON()
		t.Errorf("the rendering reads back as %s, want the paragraph with its break", got)
	}
}

// One Shift-Enter at the end of a paragraph in the browser editor, with nothing typed after it,
// leaves the room's live document holding that paragraph with a hard break at its end, and this
// build writes the document read from it as the person sees it: no backslash, no blank line, the
// list as tight as it was. The keydown goes to the editor proof-editor's headless harness builds
// (tests/marks-editor.ts, through gen/shift-enter.ts), and the Y.Doc it leaves is read here with
// pmdoc.Read, as a room's settlement reads it. At main fa7a102e each of these wrote a backslash
// (dispatch://INFRA-4345/comment/1bac8c6c-2d68-4623-8e24-208f767b406d).
func TestAShiftEnterAtAParagraphsEndInTheEditorWritesNoBackslash(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown, which string
	}{
		{"a plain paragraph", "Hello world\n", "last"},
		{"the last item of a tight list", "- one\n- two\n", "last"},
		{"the first item of a tight list", "- one\n- two\n", "first"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			live := crdt.New()
			if err := crdt.ApplyUpdateV1(live, genResult(t, "shift-enter.ts", row.markdown, row.which), nil); err != nil {
				t.Fatalf("apply the editor's update: %v", err)
			}
			tree, err := Read(live.GetXmlFragment("prosemirror"))
			if err != nil {
				t.Fatalf("read the editor's document: %v", err)
			}
			if !endsInHardBreak(tree) {
				read, _ := tree.JSON()
				t.Fatalf("the editor's document holds no paragraph ending in a hard break, so this row reads nothing of R23: %s", read)
			}
			rendered, err := Render(tree)
			if err != nil {
				t.Fatalf("render the editor's document: %v", err)
			}
			if rendered != row.markdown {
				t.Errorf("rendered %q, want %q: the break the Shift-Enter left is written as nothing", rendered, row.markdown)
			}
		})
	}
}

// endsInHardBreak reports whether a paragraph anywhere in doc ends in a hard break.
func endsInHardBreak(doc *Node) bool {
	if doc.Type == "paragraph" {
		return len(doc.Children) > 0 && doc.Children[len(doc.Children)-1].Type == "hardbreak"
	}
	for _, child := range doc.Children {
		if endsInHardBreak(child) {
			return true
		}
	}
	return false
}
