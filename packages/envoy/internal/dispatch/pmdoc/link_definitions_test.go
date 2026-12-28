package pmdoc

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestAWriteSpellsAReferenceLinkInline(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, want string }{
		{"a full use", "See [text][ref].\n\n[ref]: https://example.com/a\n", "See [text](https://example.com/a).\n"},
		{"a collapsed use", "See [text][].\n\n[text]: https://example.com/a\n", "See [text](https://example.com/a).\n"},
		{"a shortcut use", "See [text].\n\n[text]: https://example.com/a\n", "See [text](https://example.com/a).\n"},
		{"an image", "See ![alt][pic].\n\n[pic]: /i.png \"Picture\"\n", "See ![alt](/i.png \"Picture\").\n"},
		{"a definition before its use", "[ref]: /u\n\nSee [text][ref].\n", "See [text](/u).\n"},
		{"a definition on the first line of the paragraph that uses it", "[ref]: /u\nSee [text][ref].\n", "See [text](/u).\n"},
		{"one definition used twice", "[a][ref] and [b][ref]\n\n[ref]: /u\n", "[a](/u) and [b](/u)\n"},
		{"two definitions of one label", "[a][ref]\n\n[ref]: /first\n[ref]: /second\n", "[a](/first)\n"},
		{"labels that differ in case and space", "[a][My   Label]\n\n[my label]: /u\n", "[a](/u)\n"},
		{"labels that fold to one", "[a][STRASSE]\n\n[straẞe]: /u\n", "[a](/u)\n"},
		{"a definition nothing uses", "Before.\n\n[ref]: /u\n\nAfter.\n", "Before.\n\nAfter.\n"},
		{"a title in double quotes", "[a][ref]\n\n[ref]: /u \"title\"\n", "[a](/u \"title\")\n"},
		{"a title in single quotes", "[a][ref]\n\n[ref]: /u 'title'\n", "[a](/u \"title\")\n"},
		{"a title in parentheses", "[a][ref]\n\n[ref]: /u (title)\n", "[a](/u \"title\")\n"},
		{"a title of two lines in a paragraph", "[a][ref]\n\n[ref]: /u \"one\ntwo\"\n", "[a](/u \"one\ntwo\")\n"},
		{"an address in angle brackets", "[a][ref]\n\n[ref]: </a b>\n", "[a](</a b>)\n"},
		{"a definition in a list item", "- One.\n\n  [ref]: /u\n\n  See [a][ref].\n", "- One.\n\n  See [a](/u).\n"},
		{"a definition in a quote", "> One.\n>\n> [ref]: /u\n\nSee [a][ref].\n", "> One.\n\nSee [a](/u).\n"},
		{"a definition in a footnote", "One[^1] and [a][ref].\n\n[^1]: Note.\n\n    [ref]: /u\n", "One[^1] and [a](/u).\n\n[^1]: Note.\n"},
		{
			"a definition in a typed block",
			":::callout{#c1 kind=\"note\" title=\"Note\"}\nOne.\n\n[ref]: /u\n\nSee [a][ref].\n:::\n",
			":::callout{#c1 kind=\"note\" title=\"Note\"}\nOne.\n\nSee [a](/u).\n:::\n",
		},
		{"a definition after the only paragraph of a list item", "- See [a][ref].\n\n  [ref]: /u\n- Two.\n", "- See [a](/u).\n- Two.\n"},
		{"a quote of a definition alone", "> [ref]: /u\n\n[a][ref]\n", "> \n\n[a](/u)\n"},
		{"a list item of a definition alone", "- [ref]: /u\n- [a][ref]\n", "- \n- [a](/u)\n"},
		{"a footnote of a definition alone", "[a][ref][^1]\n\n[^1]: [ref]: /u\n", "[a](/u)[^1]\n\n[^1]: \n"},
		{
			"a typed block of a definition alone",
			":::callout{#c1 kind=\"note\" title=\"Note\"}\n[ref]: /u\n:::\n\n[a][ref]\n",
			":::callout{#c1 kind=\"note\" title=\"Note\"}\n\n:::\n\n[a](/u)\n",
		},
		{"a use in a heading", "# See [a][ref]\n\n[ref]: /u \"title\"\n", "# See [a](/u \"title\")\n"},
		{"a use in a table cell", "| a |\n| --- |\n| [b][ref] |\n\n[ref]: /u|v\n", "| a |\n| --- |\n| [b](/u\\|v) |\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, err := Parse(test.markdown); !errors.Is(err, ErrSchema) {
				t.Errorf("Parse answers %v, want the refusal of a definition", err)
			}
			written, back, err := ParseWritten(test.markdown, nil)
			if err != nil {
				t.Fatal(err)
			}
			if back.Markdown != test.want {
				t.Errorf("a write stores\n%q\nwant\n%q", back.Markdown, test.want)
			}
			replacement, back, err := ParseWrittenAsReplacement(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			if back.Markdown != test.want {
				t.Errorf("a replacement stores\n%q\nwant\n%q", back.Markdown, test.want)
			}
			if read, err := ParseRendering(test.want); err != nil || !read.Equal(written) || !read.Equal(replacement) {
				t.Errorf("%q reads back as %v (%v), want the tree written", test.want, read, err)
			}
		})
	}
}

func TestTextThatDefinesNoLinkIsWrittenAsItWas(t *testing.T) {
	t.Parallel()
	for markdown, want := range map[string]string{
		"[text][missing], [this] and [that][].\n":                    "[text][missing], [this] and [that][].\n",
		"\\[a]: https://example.com/a\n":                             "\\[a]: https://example.com/a\n",
		"[a] \\[a]: /u\n":                                            "[a] \\[a]: /u\n",
		"```markdown\n[a]: /u\n```\n":                                "```markdown\n[a]: /u\n```\n",
		"See `[text][a]`.\n\n    [a]: /u\n\n[text][a]\n":             "See `[text][a]`.\n\n```\n[a]: /u\n```\n\n[text][a]\n",
		"See [text][a].\n\n[a]: /u \"title\" more\n":                 "See [text][a].\n\n\\[a]: /u \"title\" more\n",
		"[a]: /u \"title\" more\n\nSee ![alt][a] and \\[text][a].\n": "\\[a]: /u \"title\" more\n\nSee ![alt][a] and [text][a].\n",
		"See [one [text][a] two](/v).\n\n[a]: /u \"title\" more\n":   "See [one [text][a] two](/v).\n\n\\[a]: /u \"title\" more\n",
		"See [text][a]\n[a]: /u\n":                                   "See [text][a] \\[a]: /u\n",
		"- See [text][a]\n[a]: /u\n":                                 "- See [text][a] \\[a]: /u\n",
		"See [a]: /u here.\n":                                        "See \\[a]: /u here.\n",
		"See [text][^a].\n\n[^a]: /u\n":                              "See [text][^a].\n\n[^a]: /u\n",
	} {
		_, back, err := ParseWritten(markdown, nil)
		if err != nil || back.Markdown != want {
			t.Errorf("%q is stored as %q (%v), want %q", markdown, back.Markdown, err, want)
		}
	}
	if _, err := ParseForWrite(strings.Repeat("a line\n", maxReferenceLines+1), nil); err != nil {
		t.Errorf("a paragraph of more than %d lines that defines no link answers %v, want it written", maxReferenceLines, err)
	}
}

func TestDefinitionsAWriteCannotStoreAreRefused(t *testing.T) {
	t.Parallel()
	var definitions strings.Builder
	for line := range maxReferenceLines {
		fmt.Fprintf(&definitions, "[r%d]: /%d\n", line, line)
	}
	label := strings.Repeat("a", maxReferenceLabel+1)
	address := "/" + strings.Repeat("a", 999)
	uses := MaxDocumentBytes / len(address)
	for _, test := range []struct {
		name, markdown string
		refusal        error
		reason         string
	}{
		{"definitions alone", "[a]: /u\n\n[b]: /v\n", ErrSchema, "link reference definitions and no text"},
		{"a title of two lines in a heading", "# [a][ref]\n\nText.\n\n[ref]: /u \"one\ntwo\"\n", ErrSchema, "line 5 defines a link whose title holds a line break, and line 1 uses it"},
		{"a line feed written as a reference in a table cell's title", "[ref]: /u 'one&#10;two'\n\n| a |\n| --- |\n| ![b][REF] |\n", ErrSchema, "line 1 defines a link whose title holds a line break, and line 5 uses it"},
		{"a paragraph longer than its definitions are read", "[r0]\n\n" + definitions.String() + "Text.\n", ErrSchema, "line 3 opens a paragraph of more than 1024 lines"},
		{"a label longer than a use may be", "[x][" + label + "]\n\n[" + label + "]: /u\n", ErrSchema, "unsupported markdown block LinkReferenceDefinition"},
		{"addresses that pass a document's bytes", strings.Repeat("[r] ", uses+1) + "\n\n[r]: " + address + "\n", ErrTooManyElements, "passing that at line 1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := ParseWritten(test.markdown, nil); !errors.Is(err, test.refusal) || !strings.Contains(err.Error(), test.reason) {
				t.Errorf("the write answers %v, want %v naming %q", err, test.refusal, test.reason)
			}
		})
	}
	for name, markdown := range map[string]string{
		"as many lines of definitions as are read": "[r0]\n\n" + definitions.String(),
		"a label as long as a use may be":          "[x][" + label[1:] + "]\n\n[" + label[1:] + "]: /u\n",
		"addresses that fill a document's bytes":   strings.Repeat("[r] ", uses) + "\n\n[r]: " + address + "\n",
	} {
		if _, _, err := ParseWritten(markdown, nil); err != nil {
			t.Errorf("%s: %v, want them stored", name, err)
		}
	}
}

func TestAFragmentsParseSaysWhetherItTookADefinition(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		markdown        string
		took, blockHTML bool
	}{
		{markdown: "[x][a]\n\n[a]: /u", took: true},
		{markdown: "> [a]: /u\n> [x][a]", took: true},
		{markdown: "[a]: /u\n[x][a]\n<div>y</div>", took: true, blockHTML: true},
		{markdown: "<div>y</div>\n[a]: /u", blockHTML: true},
		{markdown: "<!-- c -->\n[a]: /u\n[x][a]", blockHTML: true},
		{markdown: "a]: b"},
		{markdown: "`[a]: /u`"},
		{markdown: "[a]\n[a]: /u"},
	} {
		_, took, err := ParseFragmentTakingDefinitions(test.markdown, false, NewWriteBudget(), nil)
		if took != test.took || errors.Is(err, ErrBlockHTML) != test.blockHTML || err != nil && !test.blockHTML {
			t.Errorf("%q took a definition %t and answers %v, want %t and the refusal of block HTML %t", test.markdown, took, err, test.took, test.blockHTML)
		}
	}
}
