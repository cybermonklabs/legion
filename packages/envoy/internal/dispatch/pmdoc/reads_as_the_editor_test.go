package pmdoc

import (
	"strings"
	"testing"
)

func TestReadsAsTheEditor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, markdown, as string }{
		{"a box indented by a tab under a bare marker", "-\n\t[x] w\n", "- \\[x] w\n"},
		{"a box indented by a space more than its item", "*\n   [ ] a\n", "- \\[ ] a\n"},
		{"a box right under a bare marker", "-\n  [x] w\n", "- [x] w\n"},
		{"a box below a marker that a space follows", "- \n  [x] w\n", "- \\[x] w\n"},
		{"a box broken over two lines below a marker that a tab follows", "-\t\n  [\n] a\n", "- \\[ ] a\n"},
		{"a box holding a tab one column wide", "- [\t] a\n", "- [ ] a\n"},
		{"a box holding a tab over several columns", "1. [\t] a\n", "1. \\[\t] a\n"},
		{"a box holding a tab at another column than it is written at", "1. a\n   1.  [\t] b\n", "1. a\n   1. \\[\t] b\n"},
		{"a box holding a tab in a footnote", "x[^fo]\n\n[^fo]: 1.  [\t] b\n", "x[^fo]\n\n[^fo]: 1. \\[\t] b\n"},
		{"brackets before a line break in an item of a footnote", "x[^f]\n\n[^f]: *\n       [ ] x\\\n    b\n", "x[^f]\n\n[^f]: - \\[ ] x\\\n      b\n"},
		{"a box broken over two lines", "- [\n] a\n", "- [ ] a\n"},
		{"an empty bullet right after a definition", "[x]: u\n-\n\n[x]\n", "\\-\n\n[x](u)\n"},
		{"a later number right after a definition", "[x]: u\n2. b\n\n[x]\n", "2\\. b\n\n[x](u)\n"},
		{"an empty bullet right after a quoted definition", "> [x]: u\n> -\n\n[x]\n", "> \\-\n\n[x](u)\n"},
		{"a definition that a link uses", "see [a]\n\n[a]: /u\n", "see [a](/u)\n"},
		{"a definition that a picture uses", "![][a]\n\n[a]: /u\n", "![](/u)\n"},
		{"a used definition alone in a quote", "[a]\n\n> [a]: /u\n", "[a](/u)\n\n> \n"},
		{"a used definition after the text of an item", "- x [a]\n\n  [a]: /u\n- y\n", "- x [a](/u)\n- y\n"},
		{"a used definition below an empty nested item", "- a\n  - b\n  -\n\n  [a]: /v\n\nsee [a]\n", "- a\n\n  - b\n  -\n\nsee [a](/v)\n"},
		{"a used definition alone below an empty nested item", "- *\n\n  [a]: /v\n\n[a]\n", "- -\n\n[a](/v)\n"},
		{"a used definition before a table in an item", "- [a]: /u\n\n  | h |\n  | - |\n  | [a] |\n", "- | h |\n  | - |\n  | [a](/u) |\n"},
		{"a used definition in a list of a footnote", "x[^1] [a]\n\n[^1]: - y\n\n      [a]: /u\n    - z\n", "x[^1] [a](/u)\n\n[^1]: - y\n\n    - z\n"},
		{"a used definition whose title runs over two lines", "[a]: /u (a\n b)\n\n[a]\n", "[a](/u \"a\nb\")\n"},
		{"a definition that nothing uses", "[spec]: https://example.com\n", "\\[spec]: [https://example.com](https://example.com)\n"},
		{"a second definition of a used label", "[a]\n\n[a]: /u\n[a]: /v\n", "[a](/u)\n\n\\[a]: /v\n"},
		{"an unused definition over three lines", "[a]:\n/u\n'title'\n", "\\[a]: /u 'title'\n"},
		{"two unused definitions in an item", "- [a]: /u\n  [b]: /v\n", "- \\[a]: /u\n\n  \\[b]: /v\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			want := parseFixture(t, row.as)
			if got, err := CountTasksMarkdown(row.markdown); err != nil || got != CountTasks(want) {
				t.Errorf("%q counts %v tasks (%v), want %v", row.markdown, got, err, CountTasks(want))
			}
			stored, err := ParseForWrite(row.markdown, nil)
			if err != nil {
				t.Fatal(err)
			}
			for reading, got := range map[string]*Node{
				"a write":     stored,
				"the display": ReadForDisplay(row.markdown, DisplayLatest),
			} {
				if !got.Equal(want) {
					t.Errorf("%s reads %q as %s, want %s", reading, row.markdown, treeText(t, got), treeText(t, want))
				}
			}
		})
	}
}

func TestDisplayKeepsALinkBesideABlockItCannotRead(t *testing.T) {
	t.Parallel()
	unused := strings.Repeat("[b]: /v\n\n", 9_380)
	for _, row := range []struct{ name, markdown, block string }{
		{"a code block whose language holds a character reference", "[a]\n\n[a]: /u\n\n```x&amp;\n```\n", "[a](/u)\n"},
		{"a definition inside the block", "[a]\n\n- *\n\n  x\n\n  [a]: /u\n", "[a](/u)\n"},
		{"definitions that nothing uses near the limit of a document", "[a]\n\n[a]: /u\n\n" + unused, "[a](/u)\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			want := parseFixture(t, row.block).Children[0]
			if got := ReadForDisplay(row.markdown, DisplayLatest).Children[0]; !got.Equal(want) {
				t.Errorf("the display draws the first block as %s, want %s", treeText(t, got), treeText(t, want))
			}
		})
	}
}

func TestDisplayKeepsTheLineOfADefinitionThatNoDrawnBlockUses(t *testing.T) {
	t.Parallel()
	const undrawn = "> ```x&amp;\n> ```\n>\n> see [a]\n\n"
	for _, row := range []struct{ name, markdown, last string }{
		{"a use in a block shown as it was sent", undrawn + "[a]: https://x.test/v\n", "\\[a]: [https://x.test/v](https://x.test/v)\n"},
		{"a use in a drawn block too", undrawn + "[a]: https://x.test/v\n\nsee [a]\n", "see [a](https://x.test/v)\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			want := parseFixture(t, row.last).Children[0]
			shown := ReadForDisplay(row.markdown, DisplayLatest).Children
			if got := shown[len(shown)-1]; len(shown) != 2 || !got.Equal(want) {
				t.Errorf("the display draws %d blocks and ends with %s, want 2 and %s", len(shown), treeText(t, got), treeText(t, want))
			}
		})
	}
}

func TestDisplaySpacesAnItemThatHeldADefinitionBesideAComment(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		spread         bool
	}{
		{"an unused definition before a comment", "- [b]: /v\n  <!-- x -->\n", true},
		{"an unused definition after a comment", "- <!-- x -->\n  [b]: /v\n", true},
		{"a used definition after two comments", "- <!-- x -->\n  <!-- y -->\n  [b]: /v\n\n[b]\n", true},
		{"a used definition after one comment", "- <!-- x -->\n  [b]: /v\n\n[b]\n", false},
		{"two comments beside a definition elsewhere", "- <!-- x -->\n  <!-- y -->\n\n[b]: /v\n\n[b]\n", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := ReadForDisplay(row.markdown, DisplayLatest).Children[0].Children[0]
			if got := listSpread(item).Value(); got != row.spread {
				t.Errorf("the display spaces the item of %q: %t, want %t", row.markdown, got, row.spread)
			}
		})
	}
}

func treeText(t *testing.T, tree *Node) string {
	t.Helper()
	text, err := tree.JSON()
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}
