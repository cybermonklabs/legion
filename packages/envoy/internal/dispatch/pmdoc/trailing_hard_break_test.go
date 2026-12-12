package pmdoc

import (
	"fmt"
	"testing"
)

// A hard break at the end of a textblock has no markdown form: CommonMark's backslash and its two
// trailing spaces each read back as text there (§6.7, Examples 644 and 645), and the browser
// editor's own writer drops the break. One Shift-Enter at the end of a paragraph leaves exactly
// that tree, so the tree is written as the same tree without its trailing breaks: no backslash, no
// blank line after it, a tight list it stands in stays tight, a heading keeps its one-line form,
// and a cell writes no `&#32;` for it (INFRA-4345 R23). The three paragraph trees are the ones
// INFRA-4848's architect measured in the headless harness at main fa7a102e
// (dispatch://INFRA-4345/comment/1bac8c6c-2d68-4623-8e24-208f767b406d), where Go wrote
// "Hello world\\\n", read it back holding a literal backslash, and read the first item's list
// back loose.

// trailingHardBreak is the hard break one Shift-Enter makes.
func trailingHardBreak() *Node {
	return &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
}

func TestAHardBreakAtATextblocksEndIsWrittenAsNothing(t *testing.T) {
	// appended is Parse(markdown) with breaks hard breaks appended to the textblock at path, and
	// Parse(markdown) itself, the same tree without them.
	appended := func(markdown string, breaks int, path ...int) func(t *testing.T) (*Node, *Node) {
		return func(t *testing.T) (*Node, *Node) {
			broken := parsedDoc(t, markdown)
			textblock := nodeAtPath(broken, path)
			for range breaks {
				textblock.Children = append(textblock.Children, trailingHardBreak())
			}
			return broken, parsedDoc(t, markdown)
		}
	}
	// emptied is Parse(markdown) with the paragraph at path holding only a hard break, and the same
	// tree with that paragraph holding nothing.
	emptied := func(markdown string, path ...int) func(t *testing.T) (*Node, *Node) {
		return func(t *testing.T) (*Node, *Node) {
			broken, without := parsedDoc(t, markdown), parsedDoc(t, markdown)
			nodeAtPath(broken, path).Children = []*Node{trailingHardBreak()}
			nodeAtPath(without, path).Children = nil
			return broken, without
		}
	}
	// stored is Parse(markdown), whose last textblock ends in a hard break, and the same tree
	// without that break.
	stored := func(markdown string, path ...int) func(t *testing.T) (*Node, *Node) {
		return func(t *testing.T) (*Node, *Node) {
			broken, without := parsedDoc(t, markdown), parsedDoc(t, markdown)
			textblock := nodeAtPath(without, path)
			if last := len(textblock.Children) - 1; last < 0 || textblock.Children[last].Type != "hardbreak" {
				t.Fatalf("Parse(%q) ends its textblock in no hard break, so this row reads nothing of R23", markdown)
			}
			textblock.Children = textblock.Children[:len(textblock.Children)-1]
			return broken, without
		}
	}
	for _, row := range []struct {
		name  string
		build func(t *testing.T) (broken, without *Node)
		// want is the markdown the check names for the row, and back the markdown whose Parse the
		// rendering must read back as where the check names no bytes; "" where it names neither.
		want, back string
	}{
		{"a plain paragraph", appended("Hello world\n", 1, 0), "Hello world\n", ""},
		{"the last item of a tight list", appended("- one\n- two\n", 1, 0, 1, 0), "- one\n- two\n", ""},
		{"the first item of a tight list", appended("- one\n- two\n", 1, 0, 0, 0), "- one\n- two\n", ""},
		{"a paragraph in a quote", appended("> q\n", 1, 0, 0), "", ""},
		{"a nested list item", appended("- a\n  - b\n", 1, 0, 0, 1, 0, 0), "", ""},
		{"a footnote definition", appended("x[^1]\n\n[^1]: note\n", 1, 1, 0), "", ""},
		{"a typed block", appended(":::check{#c-x run=\"a\" when=\"before_merge\"}\nA check.\n:::\n", 1, 0, 0), "", ""},
		{"a table cell", appended("| a | b |\n| --- | --- |\n| c | d |\n", 1, 0, 1, 0, 0), "", "| a | b |\n| --- | --- |\n| c | d |\n"},
		{"a level-1 heading", appended("# Title\n", 1, 0), "# Title\n", ""},
		{"a level-3 heading", appended("### Title\n", 1, 0), "### Title\n", ""},
		{"two breaks", appended("Hello\n", 2, 0), "Hello\n", ""},
		{"a paragraph of only a break between two", emptied("a\n\nb\n\nc\n", 1), "", ""},
		{"a task item holding only a break", emptied("- [ ] a\n", 0, 0, 0), "", ""},
		{"a task item's text before a nested list", appended("- [ ] foo\n  - nested\n", 1, 0, 0, 0), "- [ ] foo\n  - nested\n", ""},
		{"a stored break before an empty link", stored("foo\\\n[](https://u.example/1)\n", 0), "foo\n", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			broken, without := row.build(t)
			rendered, err := Render(broken)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			wanted, err := Render(without)
			if err != nil {
				t.Fatalf("render the tree without the break: %v", err)
			}
			if rendered != wanted {
				t.Errorf("rendered %q, want %q, the same tree's rendering without the break", rendered, wanted)
			}
			if got, want := errorText(RefuseMisreadDocument(broken)), errorText(RefuseMisreadDocument(without)); got != want {
				t.Errorf("the read-back judge answers %q, want %q, its answer for the same tree without the break", got, want)
			}
			if row.want != "" && rendered != row.want {
				t.Errorf("rendered %q, want %q", rendered, row.want)
			}
			if row.back != "" {
				back := parsedDoc(t, rendered)
				if want := parsedDoc(t, row.back); !back.Equal(want) {
					got, _ := back.JSON()
					wantJSON, _ := want.JSON()
					t.Errorf("the rendering reads back as\n\t%s\nwant the block's text without the break:\n\t%s", got, wantJSON)
				}
			}
		})
	}
}

// A hard break that something the textblock writes follows is written as at main, and so is the
// first paragraph of a task item that holds another block (R23's exception, written `- [ ] \`):
// each guard's want is the bytes the merge base, main 2dcdc1fc, writes for it, measured on
// 2026-12-05.
func TestAHardBreakThatSomethingFollowsIsWrittenAsBefore(t *testing.T) {
	paragraph := func(children ...*Node) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
	}
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	taskWith := func(t *testing.T, markdown string) *Node {
		doc := parsedDoc(t, markdown)
		nodeAtPath(doc, []int{0, 0, 0}).Children = []*Node{trailingHardBreak()}
		return doc
	}
	for _, row := range []struct {
		name  string
		build func(t *testing.T) *Node
		want  string
		// judge is RefuseMisreadDocument's answer at 2dcdc1fc, for the row whose next child is a
		// paragraph, which writesChild decides; "" where the row checks no answer.
		judge string
	}{
		{"an inner break", func(*testing.T) *Node { return paragraph(text("Hello"), trailingHardBreak(), text("world")) }, "Hello\\\nworld\n", ""},
		{"a break, then spaces", func(*testing.T) *Node { return paragraph(text("Hello"), trailingHardBreak(), text(" ")) }, "Hello\\\n&#32;\n", ""},
		{"a soft break at the end", func(*testing.T) *Node {
			return paragraph(text("Hello"), &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}})
		}, "Hello&#32;\n", ""},
		{"a task item with a nested list", func(t *testing.T) *Node { return taskWith(t, "- [ ] a\n  - nested\n") }, "- [ ] \\\n  \n  - nested\n", ""},
		{"a task item with a paragraph after", func(t *testing.T) *Node { return taskWith(t, "- [x] a\n\n  para\n") }, "- [x] \\\n  \n\n  para\n",
			fmt.Sprintf("%v: the markdown the document would be stored as reads back otherwise (a paragraph reads back holding %q, not %q)", ErrSchema, `\`, "\n")},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc := row.build(t)
			rendered, err := Render(doc)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if rendered != row.want {
				t.Errorf("rendered %q, want %q, as main writes it", rendered, row.want)
			}
			if row.judge != "" {
				if got := errorText(RefuseMisreadDocument(doc)); got != row.judge {
					t.Errorf("the read-back judge answers %q, want %q, as at main", got, row.judge)
				}
			}
		})
	}
}

// A write that ends a paragraph in a hard break, one Shift-Enter with nothing after it, writes no
// new misread: the paragraph reads back as itself without the break. At main 2dcdc1fc it read
// back holding a backslash, which the paragraph before the write did not hold, so the write was
// refused. Beside it, a write into a paragraph that already ends in a break, which main sets aside
// as a misread the document already held, is no misread either.
func TestAWriteThatEndsAParagraphInAHardBreakIsNoMisread(t *testing.T) {
	paragraph := func(children ...*Node) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Attrs: Attrs{BlockID: Some("p1")}, Children: children}}}
	}
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	for _, row := range []struct {
		name          string
		before, after *Node
	}{
		{"a break written at the end", paragraph(text("Hello world")), paragraph(text("Hello world"), trailingHardBreak())},
		{"text changed before a break", paragraph(text("Hello world"), trailingHardBreak()), paragraph(text("Hello there"), trailingHardBreak())},
	} {
		t.Run(row.name, func(t *testing.T) {
			misread, err := NewMisread(row.before, row.after)
			if err != nil {
				t.Fatalf("NewMisread: %v", err)
			}
			if misread != "" {
				t.Errorf("NewMisread answers %q, want none", misread)
			}
			if err := RefuseMisreadWrite(row.before, row.after); err != nil {
				t.Errorf("RefuseMisreadWrite refuses the write: %v", err)
			}
		})
	}
}
