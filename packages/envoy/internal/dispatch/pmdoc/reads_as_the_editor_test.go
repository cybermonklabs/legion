package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

func TestRefusesAListThatADefinitionWouldSplit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		refused        bool
	}{
		{"an item after the definition", "[b]\n\n- -\n\n  [b]: /u\n- c\n", true},
		{"text of the outer item after the definition", "[b]\n\n- -\n\n  [b]: /u\n  c\n", true},
		{"an item after two definitions in a quote", "[b] [c]\n\n> - a\n>   - x\n>   -\n>\n>   [b]: /u\n>   [c]: /v\n> - d\n", true},
		{"nothing after the definition", "[b]\n\n- -\n\n  [b]: /u\n", false},
		{"a paragraph after the list", "[b]\n\n- -\n\n  [b]: /u\n\nc\n", false},
		{"an ordered item after the definition", "1. -\n\n   [b]: /u\n2. [b]\n", true},
		{"a list of another kind", "[b]\n\n- -\n\n  [b]: /u\n\n1. c\n", false},
	} {
		if _, err := ParseForWrite(row.markdown, nil); errors.Is(err, errEndedOuterItem) != row.refused {
			t.Errorf("%s: a write of %q gives the error %v, want refused %v", row.name, row.markdown, err, row.refused)
		}
	}
}

func TestReadsAsTheEditor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, markdown, as string }{
		{"an address whose parenthesis stays open", "[a]: b(\n\n[a]\n", "\\[a]: b(\n\n\\[a]\n"},
		{"an address whose parenthesis stays open, before a title", "[a]: b( \"t\"\n\n[a]\n", "\\[a]: b( \"t\"\n\n\\[a]\n"},
		{"an address whose parenthesis stays open, below a definition", "[z]: /v\n[a]: b(\n\n[a] [z]\n", "\\[a]: b(\n\n\\[a] [z](/v)\n"},
		{"an address whose parenthesis stays open, above a definition", "[a]: b(\n[z]: /v\n\n[a] [z]\n", "\\[a]: b( \\[z]: /v\n\n\\[a] \\[z]\n"},
		{"an address whose open parenthesis is escaped", "[a]: b\\(\n\n[a]\n", "[a](<b(>)\n"},
		{"an address whose open parenthesis stands in angle brackets", "[a]: <b(>\n\n[a]\n", "[a](<b(>)\n"},
		{"empty brackets after the name of a definition", "[a][]\n\n[a]: /u\n", "[a](/u)\n"},
		{"empty brackets between the names of two definitions", "[a][][b]\n\n[a]: /u\n\n[b]: /v\n", "[a](/u)[b](/v)\n"},
		{"a definition named by a dotless i", "[\u0131]: /u\n\n[I]\n", "[I](/u)\n"},
		{"a dotless i that names a definition", "[I]: /u\n\n[\u0131]\n", "[\u0131](/u)\n"},
		{"a box indented by a tab under a bare marker", "-\n\t[x] w\n", "- \\[x] w\n"},
		{"a box indented by a space more than its item", "*\n   [ ] a\n", "- \\[ ] a\n"},
		{"a box right under a bare marker", "-\n  [x] w\n", "- [x] w\n"},
		{"a box below a marker that a space follows", "- \n  [x] w\n", "- \\[x] w\n"},
		{"a box broken over two lines below a marker that a tab follows", "-\t\n  [\n] a\n", "- \\[ ] a\n"},
		{"a box holding a tab one column wide", "- [\t] a\n", "- [ ] a\n"},
		{"a box holding a tab over several columns", "1. [\t] a\n", "1. \\[\t] a\n"},
		{"a box holding a tab at another column than it is written at", "1. a\n   1.  [\t] b\n", "1. a\n   1. \\[\t] b\n"},
		{"a box holding a tab in a footnote", "x[^fo]\n\n[^fo]: 1.  [\t] b\n", "x[^fo]\n\n[^fo]: 1. \\[\t] b\n"},
		{"a box holding a tab behind a letter of two bytes", "x[^aéb]\n\n[^aéb]: - [\t] c\n", "x[^aéb]\n\n[^aéb]: - [ ] c\n"},
		{"brackets holding a tab behind a letter of two bytes", "x[^éa]\n\n[^éa]: - [\t] c\n", "x[^éa]\n\n[^éa]: - \\[\t] c\n"},
		{"a box holding a tab behind a letter of two units", "x[^a😀]\n\n[^a😀]: - [\t] c\n", "x[^a😀]\n\n[^a😀]: - [ ] c\n"},
		{"brackets holding a tab behind a letter of two units", "x[^😀]\n\n[^😀]: - [\t] c\n", "x[^😀]\n\n[^😀]: - \\[\t] c\n"},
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
		{"brackets holding a space after a label", "[a]: /w\n\n[a][ ] b\n", "\\[a]: /w\n\n\\[a]\\[ ] b\n"},
		{"brackets holding a line break after a label", "[a]: /w\n\n[a][\n] b\n", "\\[a]: /w\n\n\\[a]\\[ ] b\n"},
		{"empty brackets after a label", "[a]: /w\n\n[a][] b\n", "[a](/w) b\n"},
		{"brackets in brackets after a label", "[a]: /w\n\n[a][b[c]] d\n", "\\[a]: /w\n\n\\[a]\\[b\\[c]] d\n"},
		{"brackets holding a space after the label of a picture", "[a]: /w\n\n![a][ ] b\n", "\\[a]: /w\n\n!\\[a]\\[ ] b\n"},
		{"an open bracket after a label", "[a]: /w\n\n[a][b\n", "\\[a]: /w\n\n\\[a]\\[b\n"},
		{"brackets holding a space after a label and another", "[b]: /v\n\n[a][b][ ] c\n", "[a](/v)\\[ ] c\n"},
		{"a picture described by the name of a footnote", "![^a](p.png) x[^a]\n\n[^a]: n\n", "![^a](p.png) x[^a]\n\n[^a]: n\n"},
		{"a picture described by the name of a footnote, with its address in a definition", "![^a][r]\n\n[^a]: n\n\n[r]: /u\n", "![^a](/u)\n\n[^a]: n\n"},
		{"a footnote after an exclamation mark, before brackets that name nothing", "![^a][r]\n\n[^a]: n\n", "\\![^a]\\[r]\n\n[^a]: n\n"},
		{"a footnote after an exclamation mark, before an open bracket", "![^a](p.png\n\n[^a]: n\n", "\\![^a]\\(p.png\n\n[^a]: n\n"},
		{"an unused definition over three lines", "[a]:\n/u\n'title'\n", "\\[a]: /u 'title'\n"},
		{"two unused definitions in an item", "- [a]: /u\n  [b]: /v\n", "- \\[a]: /u\n\n  \\[b]: /v\n"},
		{"a table headed by what would be a definition", "[x]: u\n| - |\n| [x] |\n", "| \\[x]: u |\n| --- |\n| \\[x] |\n"},
		{"a table headed by what would be a definition in an item", "- [x]: u\n  | - |\n", "- | \\[x]: u |\n  | --- |\n"},
		{"a definition right before a table headed by another", "[y]: /v\n[x]: u\n| - |\n\n[y]\n", "| \\[x]: u |\n| --- |\n\n[y](/v)\n"},
		{"a table that a title over its rows would hold", "[x]: u 't\n| - |\n'\n\n[x]\n", "| \\[x]: u 't |\n| --- |\n| ' |\n\n\\[x]\n"},
		{"an escape after a backslash and a hard break", "a\\  \n\\*b*\n", "a\\\\\\\n\\*b\\*\n"},
		{"a bracket escaped after a backslash and a hard break", "[a\\  \n\\][x]\n\n[x]: /u\n", "\\[a\\\\\\\n\\][x](/u)\n"},
		{"a hard break after an escaped backslash", "a\\\\\\\n*b*\n", "a\\\\  \n*b*\n"},
		{"an escape after an escaped backslash, a backslash and a hard break", "a\\\\\\  \n\\*b*\n", "a\\\\\\\\  \n\\*b\\*\n"},
		{"a used definition that a line without its indentation follows", "- [x]: /u\n[y]\n\n- b\n\n[x]\n", "- \\[y]\n\n- b\n\n[x](/u)\n"},
		{"a used definition in nested items that a line without its indentation follows", "> - - [x]: /u\n>   a\n>\n> - z\n\n[x]\n", "> - - a\n> - z\n\n[x](/u)\n"},
		{"a table headed by a line without its item's indentation", "- a\nI\n  | - |\n\n- b\n", "- a\n  | I |\n  | - |\n\n- b\n"},
		{"an open fence before a definition and a list", "- ```\n  a\n\n[x]: /u\n\n* b [x]\n", "- ```\n  a\n  ```\n\n* b [x](/u)\n"},
		{"an open fence before two empty items", "- ~~~\n\n-\n\n-\n", "- ```\n  \n  ```\n\n-\n\n-\n"},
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
	for _, row := range []struct {
		name, markdown string
		blocks         int
		last           string
	}{
		{"a use in a block shown as it was sent", undrawn + "[a]: https://x.test/v\n", 2, "\\[a]: [https://x.test/v](https://x.test/v)\n"},
		{"a use in a drawn block too", undrawn + "[a]: https://x.test/v\n\nsee [a]\n", 2, "see [a](https://x.test/v)\n"},
		{"a drawn use after lines that bring each other back", undrawn + "> - *\n>\n>   [a]: /a\n>\n> see [b]\n\n[b]: /b\n\nsee [c]\n\n[c]: /c\n", 4, "see [c](/c)\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			want := parseFixture(t, row.last).Children[0]
			shown := ReadForDisplay(row.markdown, DisplayLatest).Children
			if got := shown[len(shown)-1]; len(shown) != row.blocks || !got.Equal(want) {
				t.Errorf("the display draws %d blocks and ends with %s, want %d and %s", len(shown), treeText(t, got), row.blocks, treeText(t, want))
			}
		})
	}
}

func TestDisplayWeighsADefinitionAsTheTextItIsShownAs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		item  string
		items int
	}{
		{"- [b]: /v\n", 7_000},
		{"- [b]: https://e.test\n", 5_600},
	} {
		shown := ReadForDisplay(strings.Repeat(row.item, row.items), DisplayLatest).Children
		if len(shown) != 1 || shown[0].Type != "bullet_list" || len(shown[0].Children) != row.items {
			t.Errorf("%d times %q is drawn as %d blocks that open with a %s, want one list", row.items, row.item, len(shown), shown[0].Type)
		}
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

func TestDisplayDrawsAReferenceToAFootnoteOfAnotherDrawnBlock(t *testing.T) {
	t.Parallel()
	const undrawn = "> ```x&amp;\n> ```\n\n"
	for _, row := range []struct{ name, markdown, as string }{
		{"a footnote of a drawn block", "x[^a]\n\n[^a]: b\n", "x[^a]\n\n[^a]: b\n"},
		{"a footnote whose label is written in other letters", "x[^A]\n\n[^a]: b\n", "x[^A]\n\n[^a]: b\n"},
		{"a footnote that a footnote names", "[^a]: b[^c]\n\n[^c]: d\n", "[^a]: b[^c]\n\n[^c]: d\n"},
		{"a footnote of a block shown as it was sent", "x[^a]\n\n[^a]: > ```x&amp;\n    > ```\n", ""},
		{"a label that no footnote has", "x[^a]\n\n[^b]: c\n", "x\\[^a]\n\n[^b]: c\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			shown := &Node{Type: "doc", Children: ReadForDisplay(undrawn+row.markdown, DisplayLatest).Children[1:]}
			if row.as == "" {
				if got := TextContent(shown.Children[0]); got != "x[^a]" {
					t.Errorf("the block before it is shown as %q, want its text", got)
				}
				return
			}
			if want := parseFixture(t, row.as); !shown.Equal(want) {
				t.Errorf("%q is shown as %s, want %s", row.markdown, treeText(t, shown), treeText(t, want))
			}
		})
	}
}

func TestDisplayKeepsALineThatStandsAmongDefinitions(t *testing.T) {
	t.Parallel()
	for markdown, want := range map[string]string{
		"[c]: /c\n\"KEEP\" [b]: /v\n":                         "[c]: /c\n\"KEEP\" [b]: /v",
		"- x [a]\n\n  [a]: /u\n\n[c]: /c\n\"KEEP\" [b]: /v\n": "x a\n[a]: /u\n[c]: /c\n\"KEEP\" [b]: /v",
	} {
		if got := displayedLines(ReadForDisplay(markdown, DisplayLatest)); got != want {
			t.Errorf("%q is shown as %q, want %q", markdown, got, want)
		}
	}
}

func displayedLines(doc *Node) string {
	var lines []string
	Walk(doc, func(node *Node) bool {
		if node.Type != "paragraph" {
			return true
		}
		var line strings.Builder
		for _, child := range node.Children {
			if child.Type == "hardbreak" {
				line.WriteByte('\n')
			}
			line.WriteString(child.Text)
		}
		lines = append(lines, line.String())
		return true
	})
	return strings.Join(lines, "\n")
}
