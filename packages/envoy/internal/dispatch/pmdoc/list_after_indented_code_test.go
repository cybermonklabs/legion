package pmdoc

import (
	"strconv"
	"strings"
	"testing"
)

// A list opens on the line after indented code as CommonMark reads it (micromark's pull request
// 273): indented code ends where a new container starts, so the list takes none of a paragraph's
// rules for a list that interrupts it, and an empty first item or an ordered list past 1 opens
// there. Each placement of an item that opens with an empty item and then, after a blank line, its
// words reads as that list, at the top level and in each container; a document write keeps that
// tree, and its rendering reads back as it, the blank line that spreads the item (in a typed block
// in a quote, the inner list) included.
func TestAListAfterIndentedCodeIsWrittenAndReadBackAsItsTree(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, markdown, shape string }{
		{"at the top level", "    code\n- -\n\n  text\n",
			`doc(code_block("code"),bullet_list(list_item[s](paragraph,bullet_list(list_item(paragraph)),paragraph("text"))))`},
		{"over an ordered empty item past 1", "    code\n- 2.\n\n  text\n",
			`doc(code_block("code"),bullet_list(list_item[s](paragraph,ordered_list(list_item(paragraph)),paragraph("text"))))`},
		{"in a quote opened on the code's line", ">     code\n> - -\n>\n>   text\n",
			`doc(blockquote(code_block("code"),bullet_list(list_item(paragraph,bullet_list(list_item(paragraph)),paragraph("text")))))`},
		{"in a bullet item", "- a\n\n      code\n  - -\n\n    text\n",
			`doc(bullet_list(list_item[s](paragraph("a"),code_block("code"),bullet_list(list_item[s](paragraph,bullet_list(list_item(paragraph)),paragraph("text"))))))`},
		{"in an ordered item", "1. a\n\n       code\n   - -\n\n     text\n",
			`doc(ordered_list(list_item[s](paragraph("a"),code_block("code"),bullet_list(list_item[s](paragraph,bullet_list(list_item(paragraph)),paragraph("text"))))))`},
		{"in an ordered item's quote", "1. a\n\n       code\n   > - -\n   >\n   >   text\n",
			`doc(ordered_list(list_item[s](paragraph("a"),code_block("code"),blockquote(bullet_list(list_item(paragraph,bullet_list(list_item(paragraph)),paragraph("text")))))))`},
		{"in a footnote definition", "x[^f]\n\n[^f]: a\n\n        code\n    - -\n\n      text\n",
			`doc(paragraph("x",footnote_reference),footnote_definition(paragraph("a"),code_block("code"),bullet_list(list_item[s](paragraph,bullet_list(list_item(paragraph)),paragraph("text")))))`},
		{"in a typed block", ":::callout{#c1 kind=\"note\" title=\"T\"}\n    code\n- -\n\n  text\n:::\n",
			`doc(callout(code_block("code"),bullet_list(list_item[s](paragraph,bullet_list(list_item(paragraph)),paragraph("text")))))`},
		{"in a typed block in a quote", "> :::callout{#c1 kind=\"note\" title=\"T\"}\n>     code\n> - -\n>\n>   text\n> :::\n",
			`doc(blockquote(callout(code_block("code"),bullet_list(list_item(paragraph,bullet_list[s](list_item(paragraph)),paragraph("text"))))))`},
		{"an ordered list starting at 2 after a blank line", "    code\n\n2. word\n",
			`doc(code_block("code"),ordered_list(list_item(paragraph("word"))))`},
		{"an item whose marker line is blank", "    code\n-\n  word\n",
			`doc(code_block("code"),bullet_list(list_item(paragraph("word"))))`},
		{"with no code, at the top level", "- -\n\n  text\n",
			`doc(bullet_list(list_item[s](paragraph,bullet_list(list_item(paragraph)),paragraph("text"))))`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, err := Parse(row.markdown)
			if err != nil {
				t.Fatalf("Parse(%q): %v", row.markdown, err)
			}
			if got := shapeWithSpread(tree); got != row.shape {
				t.Fatalf("Parse(%q) reads\n  %s\nwant\n  %s", row.markdown, got, row.shape)
			}
			written, err := ParseForWrite(row.markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q): %v, want the document written", row.markdown, err)
			}
			if !written.Equal(tree) {
				t.Errorf("ParseForWrite(%q) stores %s, want what Parse reads", row.markdown, shapeWithSpread(written))
			}
			rendering, err := Render(written)
			if err != nil {
				t.Fatal(err)
			}
			back, err := Parse(rendering)
			if err != nil {
				t.Fatalf("Parse of the rendering %q: %v", rendering, err)
			}
			if !back.Equal(tree) {
				t.Errorf("the rendering %q of %q reads back as %s, want %s", rendering, row.markdown, shapeWithSpread(back), row.shape)
			}
		})
	}
}

// shapeWithSpread is n's node types, texts and nesting, each spread list or list item marked [s].
func shapeWithSpread(n *Node) string {
	if n.Type == "text" {
		return strconv.Quote(n.Text)
	}
	name := n.Type
	if spread, held := listSpread(n).Get(); held && spread {
		name += "[s]"
	}
	if len(n.Children) == 0 {
		return name
	}
	parts := make([]string, len(n.Children))
	for i, child := range n.Children {
		parts[i] = shapeWithSpread(child)
	}
	return name + "(" + strings.Join(parts, ",") + ")"
}
