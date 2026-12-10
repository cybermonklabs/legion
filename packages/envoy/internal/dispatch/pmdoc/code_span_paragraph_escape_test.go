package pmdoc

import (
	"testing"
)

// A paragraph holding a code span with a line ending is written by codeLinesWritten, each pass of
// it in the paragraph's own inline context. That context is what has the writer escape a line's
// colon where the browser editor's reading would refuse the line as a directive after whitespace
// it trims, such as a no-break space (refusedByTheBrowserReading). Written outside that context,
// the line after the span keeps its colon bare: `\u00a0:a{x}`, which both readers refuse, so the
// document cannot be stored. Each row's paragraph holds such a line after a code span whose line
// ending is kept or, before a heading's `#`, written as a space, at the top level and in a list
// item; Go must write the bytes given and read them back as the paragraph it wrote. (In a quote
// the line is read from its `>`, so neither reading refuses it and no escape is written there.)
func TestCodeSpanParagraphKeepsTheBrowserDirectiveEscape(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		template string
		code     string
		reads    string
		want     string
	}{
		{
			name:     "at the top level, a kept line ending",
			template: "x `probe`\\\n\u00a0\\:a{x}\n\nnext\n",
			code:     "b\nc",
			reads:    "b\nc",
			want:     "x `b\nc`\\\n\u00a0\\:a{x}\n\nnext\n",
		},
		{
			name:     "at the top level, a line ending before a heading's marker",
			template: "x `probe`\\\n\u00a0\\:a{x}\n\nnext\n",
			code:     "b\n# c",
			reads:    "b # c",
			want:     "x `b # c`\\\n\u00a0\\:a{x}\n\nnext\n",
		},
		{
			name:     "in a list item, a kept line ending",
			template: "- x `probe`\\\n  \u00a0\\:a{x}\n\nnext\n",
			code:     "b\nc",
			reads:    "b\nc",
			want:     "- x `b\nc`\\\n  \u00a0\\:a{x}\n\nnext\n",
		},
		{
			name:     "in a list item, a line ending before a heading's marker",
			template: "- x `probe`\\\n  \u00a0\\:a{x}\n\nnext\n",
			code:     "b\n# c",
			reads:    "b # c",
			want:     "- x `b # c`\\\n  \u00a0\\:a{x}\n\nnext\n",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree := codeSpanProbeTree(t, row.template, row.code)
			markdown, err := Render(tree)
			if err != nil {
				t.Fatalf("Render() = %v", err)
			}
			if markdown != row.want {
				t.Errorf("Render() = %q, want %q", markdown, row.want)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if want := codeSpanProbeTree(t, row.template, row.reads); !back.Equal(want) {
				got, _ := back.JSON()
				expected, _ := want.JSON()
				t.Fatalf("Render() = %q reads back as %s, want %s", markdown, got, expected)
			}
		})
	}
}

// codeSpanProbeTree is template's tree with the text of its one code span `probe` replaced by
// code.
func codeSpanProbeTree(t *testing.T, template, code string) *Node {
	t.Helper()
	tree, err := Parse(template)
	if err != nil {
		t.Fatalf("Parse(%q) = %v", template, err)
	}
	probes := 0
	Walk(tree, func(node *Node) bool {
		if node.Type == "text" && HasMark(node, "inlineCode") && node.Text == "probe" {
			node.Text = code
			probes++
		}
		return true
	})
	if probes != 1 {
		t.Fatalf("%q holds %d code spans `probe`, want 1", template, probes)
	}
	return tree
}
