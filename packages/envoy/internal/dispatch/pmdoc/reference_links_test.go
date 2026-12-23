package pmdoc

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestAReferenceStyleLinkIsSpelledInline holds the document write parse to every reference-link
// shape of testdata/corpus-display/reference-links.md: each resolved use is spelled inline and
// every definition is dropped through ParseForWrite, ParseWritten, ParseWrittenAsReplacement and
// ParseFragment. Each row that holds a definition block still fails Parse and
// ParseWithSourceStarts, which keep refusing a definition; each control row with no definition
// block is taken by Parse and reads as the release before reads it.
func TestAReferenceStyleLinkIsSpelledInline(t *testing.T) {
	t.Parallel()
	type row struct {
		name           string
		markdown       string
		want           string
		hasDefinition  bool
		wantBaseParsed *Node
	}
	rows := []row{
		{
			name:          "full reference link",
			markdown:      "See [text][ref].\n\n[ref]: https://example.com/full\n",
			want:          "See [text](https://example.com/full).\n",
			hasDefinition: true,
		},
		{
			name:          "collapsed reference link",
			markdown:      "See [collapsed][].\n\n[collapsed]: https://example.com/collapsed\n",
			want:          "See [collapsed](https://example.com/collapsed).\n",
			hasDefinition: true,
		},
		{
			name:          "shortcut reference link",
			markdown:      "See [shortcut].\n\n[shortcut]: https://example.com/shortcut\n",
			want:          "See [shortcut](https://example.com/shortcut).\n",
			hasDefinition: true,
		},
		{
			name:          "reference image",
			markdown:      "See ![alt text][pic].\n\n[pic]: https://example.com/pic.png \"Picture\"\n",
			want:          "See ![alt text](https://example.com/pic.png \"Picture\").\n",
			hasDefinition: true,
		},
		{
			name:          "double-quoted title",
			markdown:      "[double][t].\n\n[t]: https://example.com/d \"double title\"\n",
			want:          "[double](https://example.com/d \"double title\").\n",
			hasDefinition: true,
		},
		{
			name:          "single-quoted title",
			markdown:      "[single][t].\n\n[t]: https://example.com/s 'single title'\n",
			want:          "[single](https://example.com/s \"single title\").\n",
			hasDefinition: true,
		},
		{
			name:          "parenthesized title",
			markdown:      "[parens][t].\n\n[t]: https://example.com/p (paren title)\n",
			want:          "[parens](https://example.com/p \"paren title\").\n",
			hasDefinition: true,
		},
		{
			name:          "duplicate label first wins",
			markdown:      "[first wins][dup].\n\n[dup]: https://example.com/first\n[dup]: https://example.com/second\n",
			want:          "[first wins](https://example.com/first).\n",
			hasDefinition: true,
		},
		{
			name:          "case and inner whitespace label folding",
			markdown:      "[folded][My   Label].\n\n[my label]: https://example.com/folded\n",
			want:          "[folded](https://example.com/folded).\n",
			hasDefinition: true,
		},
		{
			name:          "non-ASCII label folding",
			markdown:      "[café][café].\n\n[CAFÉ]: https://example.com/cafe\n",
			want:          "[café](https://example.com/cafe).\n",
			hasDefinition: true,
		},
		{
			name:          "sharp s full Unicode case folding",
			markdown:      "[sharp s][STRASSE].\n\n[straẞe]: https://example.com/sharp-s\n",
			want:          "[sharp s](https://example.com/sharp-s).\n",
			hasDefinition: true,
		},
		{
			name:          "unused definition dropped",
			markdown:      "Before.\n\n[unused]: https://example.com/unused\n\nAfter.\n",
			want:          "Before.\n\nAfter.\n",
			hasDefinition: true,
		},
		{
			name:          "definition only document",
			markdown:      "[only]: https://example.com/only\n",
			want:          "",
			hasDefinition: true,
		},
		{
			name:          "definition in list item",
			markdown:      "- List item.\n\n  [in-list]: https://example.com/list\n\n  Uses [list link][in-list].\n",
			want:          "- List item.\n\n  Uses [list link](https://example.com/list).\n",
			hasDefinition: true,
		},
		{
			name:          "definition in quote",
			markdown:      "> Quote.\n>\n> [in-quote]: https://example.com/quote\n>\n> Uses [quote link][in-quote].\n",
			want:          "> Quote.\n>\n> Uses [quote link](https://example.com/quote).\n",
			hasDefinition: true,
		},
		{
			name:          "definition in callout",
			markdown:      ":::callout{#c1 kind=\"note\" title=\"Note\"}\nCallout.\n\n[in-callout]: https://example.com/callout\n\nUses [callout link][in-callout].\n:::\n",
			want:          ":::callout{#c1 kind=\"note\" title=\"Note\"}\nCallout.\n\nUses [callout link](https://example.com/callout).\n:::\n",
			hasDefinition: true,
		},
		{
			name:          "definition in footnote definition",
			markdown:      "Note[^1] and [footnote link][in-fn].\n\n[^1]: Footnote.\n\n    [in-fn]: https://example.com/footnote\n",
			want:          "Note[^1] and [footnote link](https://example.com/footnote).\n\n[^1]: Footnote.\n",
			hasDefinition: true,
		},
		{
			name:          "definition after use",
			markdown:      "Before [defined later][later].\n\n[later]: https://example.com/later\n",
			want:          "Before [defined later](https://example.com/later).\n",
			hasDefinition: true,
		},
		{
			name:          "reference image inside reference link",
			markdown:      "[![badge][pic]][full].\n\n[pic]: https://example.com/pic.png \"Picture\"\n[full]: https://example.com/full\n",
			want:          "[![badge](https://example.com/pic.png \"Picture\")](https://example.com/full).\n",
			hasDefinition: true,
		},
		{
			name:          "use with no definition stays text",
			markdown:      "Unresolved: [stays text][missing] and [also missing].\n",
			want:          "Unresolved: [stays text][missing] and [also missing].\n",
			hasDefinition: false,
			wantBaseParsed: &Node{
				Type: "doc",
				Children: []*Node{{
					Type: "paragraph",
					Children: []*Node{{
						Type: "text",
						Text: "Unresolved: [stays text][missing] and [also missing].",
					}},
				}},
			},
		},
		{
			name:          "escaped definition stays text",
			markdown:      "\\[a]: https://example.com/escaped\n",
			want:          "\\[a]: https://example.com/escaped\n",
			hasDefinition: false,
			wantBaseParsed: &Node{
				Type: "doc",
				Children: []*Node{{
					Type: "paragraph",
					Children: []*Node{
						{Type: "text", Text: "[a]: "},
						{
							Type:  "text",
							Text:  "https://example.com/escaped",
							Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com/escaped"), Title: Null[string]()}}}},
						},
					},
				}},
			},
		},
		{
			name:          "definition inside fenced code stays code",
			markdown:      "```markdown\n[code]: https://example.com/in-code\n```\n",
			want:          "```markdown\n[code]: https://example.com/in-code\n```\n",
			hasDefinition: false,
			wantBaseParsed: &Node{
				Type: "doc",
				Children: []*Node{{
					Type:     "code_block",
					Attrs:    Attrs{Core: CodeBlockAttrs{Language: Some("markdown")}},
					Children: []*Node{{Type: "text", Text: "[code]: https://example.com/in-code"}},
				}},
			},
		},
	}

	for _, test := range rows {
		t.Run(test.name, func(t *testing.T) {
			doc, err := ParseForWrite(test.markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite() = %v", err)
			}
			got, err := Render(doc)
			if err != nil {
				t.Fatalf("Render(ParseForWrite()) = %v", err)
			}
			if got != test.want {
				t.Errorf("Render(ParseForWrite()) = %q, want %q", got, test.want)
			}

			written, readBack, err := ParseWritten(test.markdown, nil)
			if err != nil {
				t.Fatalf("ParseWritten() = %v", err)
			}
			if rendered, err := Render(written); err != nil || rendered != test.want {
				t.Errorf("Render(ParseWritten()) = %q, %v; want %q", rendered, err, test.want)
			}
			if readBack.Markdown != test.want {
				t.Errorf("ParseWritten().Markdown = %q, want %q", readBack.Markdown, test.want)
			}

			replacement, replReadBack, err := ParseWrittenAsReplacement(test.markdown)
			if err != nil {
				t.Fatalf("ParseWrittenAsReplacement() = %v", err)
			}
			if rendered, err := Render(replacement); err != nil || rendered != test.want {
				t.Errorf("Render(ParseWrittenAsReplacement()) = %q, %v; want %q", rendered, err, test.want)
			}
			if replReadBack.Markdown != test.want {
				t.Errorf("ParseWrittenAsReplacement().Markdown = %q, want %q", replReadBack.Markdown, test.want)
			}

			fragment, err := ParseFragment(test.markdown, true, NewWriteBudget())
			if err != nil {
				t.Fatalf("ParseFragment() = %v", err)
			}
			if rendered, err := Render(fragment); err != nil || rendered != test.want {
				t.Errorf("Render(ParseFragment()) = %q, %v; want %q", rendered, err, test.want)
			}

			if test.hasDefinition {
				if _, err := Parse(test.markdown); !errors.Is(err, ErrSchema) {
					t.Errorf("Parse() = %v, want ErrSchema: Parse refuses a definition", err)
				}
				if _, _, err := ParseWithSourceStarts(test.markdown); !errors.Is(err, ErrSchema) {
					t.Errorf("ParseWithSourceStarts() = %v, want ErrSchema: it refuses a definition", err)
				}
				return
			}

			parsed, err := Parse(test.markdown)
			if err != nil {
				t.Fatalf("Parse() on control row = %v, want accepted", err)
			}
			if !parsed.Equal(test.wantBaseParsed) {
				t.Errorf("Parse() on control row differs from base tree:\n got: %#v\nwant: %#v", parsed, test.wantBaseParsed)
			}
		})
	}
}

// TestALongParagraphOfDefinitionsIsRefused holds that, under the write parse option, a
// paragraph longer than maxReferenceLines lines from whose first maxReferenceLines lines goldmark
// took a definition is refused with its own reason naming its first line; 1,024 lines of
// definitions are stored; 1,025 lines of prose with no definition are stored as at the base; a
// definition whose title crosses to line 1,025 is refused; and the display read of each refuses
// nothing.
func TestALongParagraphOfDefinitionsIsRefused(t *testing.T) {
	t.Parallel()

	definitions := func(count int) string {
		var b strings.Builder
		for i := range count {
			fmt.Fprintf(&b, "[r%d]: https://example.com/%d\n", i, i)
		}
		return b.String()
	}

	// 1,025 lines opening with a definition, placed after a leading paragraph so its first line
	// is line 3 rather than line 1.
	longDefs := "Intro [a].\n\n[a]: /u\n" + strings.Repeat("trailing line\n", maxReferenceLines)
	if _, err := ParseForWrite(longDefs, nil); !errors.Is(err, ErrSchema) ||
		!strings.Contains(err.Error(), "line 3") ||
		!strings.Contains(err.Error(), "1024") {
		t.Fatalf("1,025-line paragraph opening with [a]: /u: ParseForWrite() = %v, want ErrSchema naming line 3 and 1024", err)
	}
	if doc := ReadForDisplay(longDefs, DisplayLatest); doc == nil || doc.Validate() != nil {
		t.Fatalf("ReadForDisplay(longDefs) invalid: %v", doc)
	}

	// 1,024 lines of definitions are stored.
	atBound := "Use [r0] and [r1023].\n\n" + definitions(maxReferenceLines)
	doc, err := ParseForWrite(atBound, nil)
	if err != nil {
		t.Fatalf("1,024 lines of definitions: ParseForWrite() = %v, want accepted", err)
	}
	rendered, err := Render(doc)
	if err != nil {
		t.Fatalf("Render(1,024 lines of definitions) = %v", err)
	}
	want := "Use [r0](https://example.com/0) and [r1023](https://example.com/1023).\n"
	if rendered != want {
		t.Fatalf("1,024 lines of definitions rendered = %q, want %q", rendered, want)
	}
	if d := ReadForDisplay(atBound, DisplayLatest); d == nil || d.Validate() != nil {
		t.Fatalf("ReadForDisplay(atBound) invalid: %v", d)
	}

	// 1,025 lines of prose with no definition are stored as at the base.
	longProse := strings.Repeat("plain line\n", maxReferenceLines+1)
	if _, err := ParseForWrite(longProse, nil); err != nil {
		t.Fatalf("1,025 lines of prose: ParseForWrite() = %v, want accepted", err)
	}
	if d := ReadForDisplay(longProse, DisplayLatest); d == nil || d.Validate() != nil {
		t.Fatalf("ReadForDisplay(longProse) invalid: %v", d)
	}

	// A definition whose title sits on line 1,025: the first 1,023 lines are definitions, line
	// 1,024 opens [last]: /last, and line 1,025 carries its title "title". Goldmark takes
	// definitions from the first 1,024 lines, so the paragraph is refused rather than leaving the
	// title as literal text.
	titleOn1025 := definitions(maxReferenceLines-1) + "[last]: /last\n\"title\"\n"
	if _, err := ParseForWrite(titleOn1025, nil); !errors.Is(err, ErrSchema) ||
		!strings.Contains(err.Error(), "line 1") ||
		!strings.Contains(err.Error(), "1024") {
		t.Fatalf("definition with title on line 1,025: ParseForWrite() = %v, want ErrSchema naming line 1 and 1024", err)
	}
	if d := ReadForDisplay(titleOn1025, DisplayLatest); d == nil || d.Validate() != nil {
		t.Fatalf("ReadForDisplay(titleOn1025) invalid: %v", d)
	}
}

// TestAnInlineSpellingPastTheDocumentBoundIsRefused holds that each resolved reference use
// charges its inline spelling's added bytes (destination + title) to the write budget, refusing
// once past MaxDocumentBytes before conversion and rendering with the size refusal (ErrTooManyElements),
// while one use fewer than the bound allows is stored.
func TestAnInlineSpellingPastTheDocumentBoundIsRefused(t *testing.T) {
	t.Parallel()
	const destLen = 1_000
	dest := "https://example.com/" + strings.Repeat("a", destLen-len("https://example.com/"))
	if len(dest) != destLen {
		t.Fatalf("dest length = %d, want %d", len(dest), destLen)
	}
	maxUses := MaxDocumentBytes / destLen
	makeDoc := func(uses int) string {
		return strings.Repeat("[r] ", uses) + "\n\n[r]: " + dest + "\n"
	}

	over := makeDoc(maxUses + 1)
	if _, err := ParseForWrite(over, nil); !errors.Is(err, ErrTooManyElements) || errors.Is(err, ErrSchema) {
		t.Fatalf("%d uses of %d-byte destination (%d bytes > %d): ParseForWrite() = %v, want ErrTooManyElements (not ErrSchema)",
			maxUses+1, destLen, (maxUses+1)*destLen, MaxDocumentBytes, err)
	}

	within := makeDoc(maxUses)
	doc, err := ParseForWrite(within, nil)
	if err != nil {
		t.Fatalf("%d uses of %d-byte destination (%d bytes <= %d): ParseForWrite() = %v, want accepted",
			maxUses, destLen, maxUses*destLen, MaxDocumentBytes, err)
	}
	rendered, err := Render(doc)
	if err != nil {
		t.Fatalf("Render(within) = %v", err)
	}
	if !strings.Contains(rendered, "[r]("+dest+")") {
		t.Fatalf("Render(within) did not spell [r] inline with %d-byte destination", destLen)
	}
}

// ParseFragmentRefusingBlockHTML says whether its parse took a link reference definition out of the
// markdown, both where it reads the markdown and where it refuses a block of HTML in it, and a
// write's Spellings answers the same when the call is made again and it answers from its memo. A
// label and a colon that define nothing take none out: in text, in a code span, in a fenced code
// block, escaped, after a paragraph's first line, or on a line a block of HTML holds.
func TestAFragmentWriteParseSaysWhetherItTookADefinitionOut(t *testing.T) {
	t.Parallel()
	live, err := ParseForWrite("Intro.\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, markdown  string
		blockHTML, took bool
	}{
		{name: "a definition on a paragraph's first line", markdown: "[a]: /u\n[x][a]", took: true},
		{name: "a definition after its use", markdown: "[x][a]\n\n[a]: /u", took: true},
		{name: "a definition alone", markdown: "[a]: /u", took: true},
		{name: "a definition in a quote", markdown: "> [a]: /u\n> [x][a]", took: true},
		{name: "text", markdown: "a]: b"},
		{name: "a code span", markdown: "`[a]: /u`"},
		{name: "a fenced code block", markdown: "```\n[a]: /u\n```"},
		{name: "an escaped label", markdown: "\\[a]: /u"},
		{name: "a paragraph's second line", markdown: "[a]\n[a]: /u"},
		{name: "a definition before a block of HTML", markdown: "[a]: /u\n<div>y</div>", blockHTML: true, took: true},
		{name: "a definition and its use before a block of HTML", markdown: "[a]: /u\n[x][a]\n<div>y</div>", blockHTML: true, took: true},
		{name: "a block of HTML's line", markdown: "<div>y</div>\n[a]: /u", blockHTML: true},
		{name: "text before a block of HTML", markdown: "a]: b\n<div>y</div>", blockHTML: true},
		{name: "a code span before a block of HTML", markdown: "`[a]: /u`\n<div>y</div>", blockHTML: true},
		{name: "a fenced code block before a block of HTML", markdown: "```\n[a]: /u\n```\n<div>y</div>", blockHTML: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, took, err := ParseFragmentRefusingBlockHTML(test.markdown, false, NewWriteBudget(), live)
			if refused := errors.Is(err, ErrBlockHTML); refused != test.blockHTML || err != nil && !refused {
				t.Fatalf("ParseFragmentRefusingBlockHTML(%q) = %v, want the refusal of block HTML %t", test.markdown, err, test.blockHTML)
			}
			if took != test.took {
				t.Fatalf("ParseFragmentRefusingBlockHTML(%q) took a definition out %t, want %t", test.markdown, took, test.took)
			}
			var s Spellings
			for call := range 2 {
				_, took, err := s.ParseFragmentRefusingBlockHTML(test.markdown, false, NewWriteBudget(), live)
				if errors.Is(err, ErrBlockHTML) != test.blockHTML || took != test.took {
					t.Fatalf("call %d of Spellings.ParseFragmentRefusingBlockHTML(%q) = %t, %v, want %t and the refusal of block HTML %t", call+1, test.markdown, took, err, test.took, test.blockHTML)
				}
			}
			if len(s.memo.parses) != 1 {
				t.Fatalf("Spellings kept %d parses of one call made twice, want one", len(s.memo.parses))
			}
		})
	}
}
