package pmdoc

import "testing"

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
		{"a box broken over two lines", "- [\n] a\n", "- [ ] a\n"},
		{"an empty bullet right after a definition", "[x]: u\n-\n\n[x]\n", "\\-\n\n[x](u)\n"},
		{"a later number right after a definition", "[x]: u\n2. b\n\n[x]\n", "2\\. b\n\n[x](u)\n"},
		{"an empty bullet right after a quoted definition", "> [x]: u\n> -\n\n[x]\n", "> \\-\n\n[x](u)\n"},
		{"a definition that a link uses", "see [a]\n\n[a]: /u\n", "see [a](/u)\n"},
		{"a definition that a picture uses", "![][a]\n\n[a]: /u\n", "![](/u)\n"},
		{"a used definition alone in a quote", "[a]\n\n> [a]: /u\n", "[a](/u)\n\n> \n"},
		{"a used definition after the text of an item", "- x [a]\n\n  [a]: /u\n- y\n", "- x [a](/u)\n- y\n"},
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

func treeText(t *testing.T, tree *Node) string {
	t.Helper()
	text, err := tree.JSON()
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}
