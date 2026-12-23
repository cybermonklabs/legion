package pmdoc

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// TestParseNamesTheFirstRefusedBlock pins the order refuseBlocks gives refusals: a document holding
// two refused blocks is refused with the reason of the one written first, whichever kinds they are,
// since the walk, not conversion, refuses every block.
func TestParseNamesTheFirstRefusedBlock(t *testing.T) {
	t.Parallel()
	blocks := []struct{ name, markdown string }{
		{"a link reference definition", "[a]: http://x\n"},
		{"block HTML", "<div>\nx\n</div>\n"},
		{"a quoted line the browser editor reads as block HTML", "> </a\t>\n> text\n"},
		{"an unknown typed block", ":::unknown{#b1}\nBody.\n:::\n"},
		{"an undeclared attribute", ":::callout{#b2 kind=\"note\" title=\"T\" priority=\"high\"}\nBody.\n:::\n"},
		{"an invalid attribute value", ":::callout{#b3 kind=\"urgent\" title=\"T\"}\nBody.\n:::\n"},
		{"a footnote definition inside another", "x[^n]\n\n[^n]: a\n\n    [^m]: b\n"},
		{"a footnote definition whose label holds whitespace", "[^x y]: note\n"},
		{"a lazy line after a table in a quote", "> | a |\n> | - |\n> | b |\ntail\n"},
		{"an ordered item numbered 2 after a table", "| a | b |\n| - | - |\n| 1 | 2 |\n2. a\n"},
		{"a lone dash under a table after text", "text\n| a | b |\n| - | - |\n| 1 | 2 |\n-\n"},
		{"a table row holding more cells than its table", "| a | b |\n| - | - |\n| `x | y` | z |\n"},
		{"indented code after a list", "100. a\n\n    x\n    y\n"},
		{"indented code after a quote", ">\n    a\n    b\n"},
		{"a code block whose language holds an escape", "```a\\*b\nx\n```\n"},
		{"a Pandoc fenced div", "::: {.callout}\nBody.\n:::\n"},
		{"a leaf directive", "::callout{#b4}\n"},
	}
	reasons := make([]string, len(blocks))
	seen := map[string]string{}
	for i, block := range blocks {
		_, err := Parse(block.markdown)
		if !errors.Is(err, ErrSchema) {
			t.Fatalf("%s alone: Parse(%q) = %v, want a schema refusal", block.name, block.markdown, err)
		}
		reasons[i] = err.Error()
		if other, ok := seen[reasons[i]]; ok {
			t.Fatalf("%s and %s are refused with one reason, %q, so their order cannot be told apart", other, block.name, reasons[i])
		}
		seen[reasons[i]] = block.name
	}
	for i, first := range blocks {
		for j, second := range blocks {
			if i == j {
				continue
			}
			markdown := first.markdown + "\nNext.\n\n" + second.markdown
			if _, err := Parse(markdown); err == nil || err.Error() != reasons[i] {
				t.Errorf("%s, then %s: Parse(%q) = %v, want %q", first.name, second.name, markdown, err, reasons[i])
			}
		}
	}
}

// A code block's language is refused where an escape or a character reference in it decodes: the
// browser editor's parser decodes both in the info string's first word, and goldmark keeps them as
// written. What that parser leaves as written, and the rest of the info string, which both drop,
// is read as before.
func TestParseRefusesACodeLanguageTheBrowserDecodes(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"```a\\*b\nx\n```\n",
		"```a&amp;b\nx\n```\n",
		"```a&#42;b\nx\n```\n",
		"~~~a\\~b\nx\n~~~\n",
		"- ```q=1\\_x\n  y\n  ```\n",
	} {
		if _, err := Parse(markdown); !errors.Is(err, ErrSchema) {
			t.Errorf("Parse(%q) = %v, want a schema refusal", markdown, err)
		}
	}
	for markdown, language := range map[string]string{
		"```a\\qb\nx\n```\n":     `a\qb`,
		"```a&bogus;b\nx\n```\n": "a&bogus;b",
		"```a b\\*c\nx\n```\n":   "a",
		"```c++\nx\n```\n":       "c++",
	} {
		doc, err := Parse(markdown)
		if err != nil {
			t.Errorf("Parse(%q) = %v, want it read", markdown, err)
			continue
		}
		if got := attrsOf[CodeBlockAttrs](doc.Children[0].Attrs.Core).Language.Value(); got != language {
			t.Errorf("Parse(%q) language = %v, want %q", markdown, got, language)
		}
	}
	// A document's reads - the write parse and the read back of a rendering - read the language
	// decoded, as the browser editor's parser does, and refuse none.
	for markdown, language := range map[string]string{
		"```a\\*b\nx\n```\n":         "a*b",
		"```a&amp;b\nx\n```\n":       "a&b",
		"```a&#42;b\nx\n```\n":       "a*b",
		"~~~a\\~b\nx\n~~~\n":         "a~b",
		"```a&#10;b\nx\n```\n":       "a\nb",
		"```a&#32;b\nx\n```\n":       "a b",
		"~~~\\~~a`b\nx\n~~~\n":       "~~a`b",
		"```&#9;go\nx\n```\n":        "\tgo",
		"```a&#13;b\nx\n```\n":       "a\rb",
		"```a\\\\*b\nx\n```\n":       `a\*b`,
		"- ```q=1\\_x\n  y\n  ```\n": "q=1_x",
	} {
		for _, read := range []struct {
			name  string
			parse func(string) (*Node, error)
		}{
			{"ParseForWrite", func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }},
			{"ParseRendering", ParseRendering},
		} {
			doc, err := read.parse(markdown)
			if err != nil {
				t.Errorf("%s(%q) = %v, want it read", read.name, markdown, err)
				continue
			}
			var got string
			Walk(doc, func(node *Node) bool {
				if node.Type == "code_block" {
					got = attrsOf[CodeBlockAttrs](node.Attrs.Core).Language.Value()
					return false
				}
				return true
			})
			if got != language {
				t.Errorf("%s(%q) language = %q, want %q", read.name, markdown, got, language)
			}
		}
	}
}

// A paragraph line the browser editor's parser opens a block of HTML on, where goldmark's own
// patterns open none and read the line as text, is refused: that parser drops the block it reads
// with the container around it, so nothing the document could be stored as reads back as written.
// The two grammars part where micromark takes a tab for the whitespace goldmark's patterns spell as
// a space - in the line's indentation, inside the tag and after it - and over a closing tag of a
// raw text name, which goldmark's patterns match nowhere. A declaration opening with a lower-case
// letter parted them until PR #2518, which opens that block in this package's reader too
// (declarationBlockParser), so such a line belongs to no paragraph now and is goldmark's own block
// of HTML; only a tab in its indentation, which that parser alone reads as a block, still parts the
// two.
func TestParseRefusesALineTheBrowserReadsAsBlockHTML(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, line string }{
		{"a closing tag a tab ends, opening a quoted paragraph", "> </a\t>\n> text\n", `"> </a\t>"`},
		{"a tab indenting a block-level tag under a paragraph", "> A quote\n> \t<div>\n", `"> \t<div>"`},
		{"a tab indenting a comment under a paragraph", "> A quote\n> \t<!-- c -->\n", `"> \t<!-- c -->"`},
		{"a tab before a tag's own closing slash", "> <br\t/>\n> text\n", `"> <br\t/>"`},
		{"a tab after a tag opening a quoted paragraph", "> <b>\t\n> text\n", `"> <b>\t"`},
		{"a tab indenting a declaration opening with a lower-case letter", "> A quote\n> \t<!x>\n", `"> \t<!x>"`},
		{"a closing tag of a raw text name", "> </script>\n> text\n", `"> </script>"`},
		{"such a line in a tight item's text block", "- </a\t>\n  text\n", `"- </a\t>"`},
		{"such a line in the paragraph a setext underline ends", "> </a\t>\n> text\n> ===\n", `"> </a\t>"`},
	} {
		for _, reader := range []struct {
			name string
			read func(string) (*Node, error)
		}{
			{name: "Parse", read: Parse},
			{name: "ParseForWrite", read: func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }},
		} {
			t.Run(test.name+"/"+reader.name, func(t *testing.T) {
				_, err := reader.read(test.markdown)
				if !errors.Is(err, ErrBlockHTML) {
					t.Fatalf("read(%q) = %v, want it refused as block HTML", test.markdown, err)
				}
				if !strings.Contains(err.Error(), test.line) {
					t.Errorf("read(%q) = %v, want the refusal to name the line %s", test.markdown, err, test.line)
				}
			})
		}
	}
}

// A line both parsers read on the same terms is read, not refused. A lone tag continuing a
// paragraph opens a block of HTML in neither - CommonMark forbids a block of kind 7 from
// interrupting a paragraph, and the browser editor's copy of the construct obeys that on a lazy
// line as on any other (packages/proof-editor/src/html-flow.ts) - so the tab inside such a line
// is no reason to refuse it either.
func TestParseReadsALineBothParsersReadAsText(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown string }{
		{"a lone tag on a lazy line", "> A quote\n<b>\n"},
		{"a lone tag carrying the quote's prefix", "> A quote\n> <b>\n"},
		{"a closing tag a tab ends, continuing the paragraph", "> A quote\n> </a\t>\n"},
		{"a tag a tab ends on a lazy line", "> A quote\n</a\t>\n"},
		{"a lone closing tag on an item's lazy line", "- An item\n</b>\n"},
		{"a tag beside text", "a <b>x</b>\n"},
		{"four columns of indentation before the tag", "> A quote\n>     <div>\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := Parse(test.markdown); err != nil {
				t.Errorf("Parse(%q) = %v, want it read", test.markdown, err)
			}
			if _, err := ParseForWrite(test.markdown, nil); err != nil {
				t.Errorf("ParseForWrite(%q) = %v, want it read", test.markdown, err)
			}
		})
	}
}

// The reading of a line that opens a block of HTML is a document's, not an inline replacement's:
// a textblock's inline markdown lands inside a paragraph the document already holds, where no
// line opens a block, so ParseInline reads such a line as what it is - inline HTML, or the text of
// a tag no `>` closes - where every reader of a document's markdown reads a block
// (dropHTMLFlowLines). Goldmark opens a block of HTML on both lines below when it reads a
// document: Parse refuses it (ErrBlockHTML), and a document's write reads it as the browser
// editor does, a paragraph of its own holding one html node of the whole line, which the inline
// reader never makes.
func TestParseInlineReadsHTMLADocumentReadsAsABlock(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, kind, written, block string }{
		{"a block-level tag after a hard break", "x  \n<div>y</div>", "html", "<div>", "<div>y</div>"},
		{"an unclosed block-level tag after a hard break", "Title\\\n<div", "text", "<div", "<div"},
	} {
		t.Run(test.name, func(t *testing.T) {
			nodes, err := ParseInline(test.markdown, NewWriteBudget())
			if err != nil {
				t.Fatalf("ParseInline(%q) = %v, want it read", test.markdown, err)
			}
			read := false
			for _, node := range nodes {
				written := node.Text
				if value, ok := attrsOf[HTMLAttrs](node.Attrs.Core).Value.Get(); ok {
					written = value
				}
				read = read || node.Type == test.kind && strings.Contains(written, test.written)
			}
			if !read {
				t.Errorf("ParseInline(%q) read no %s node holding %q", test.markdown, test.kind, test.written)
			}
			if _, err := Parse(test.markdown); !errors.Is(err, ErrBlockHTML) {
				t.Errorf("Parse(%q) = %v, want it refused as block HTML", test.markdown, err)
			}
			doc, err := ParseForWrite(test.markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q) = %v, want the block read", test.markdown, err)
			}
			last := doc.Children[len(doc.Children)-1]
			if len(doc.Children) != 2 || last.Type != "paragraph" || len(last.Children) != 1 || last.Children[0].Type != "html" ||
				attrsOf[HTMLAttrs](last.Children[0].Attrs.Core).Value.Value() != test.block {
				t.Errorf("ParseForWrite(%q) = %v, want the paragraph before the line and a paragraph holding the one html node %q", test.markdown, doc, test.block)
			}
		})
	}
}

// A document's read takes a block of HTML goldmark opens as the browser editor's engine reads it,
// a paragraph holding one html node, only where that engine's grammar opens a block of the same
// kind on the block's first line (htmlFlowKind), at the top level and in list items, quotes, typed
// blocks and footnote definitions, nested in any of those: the places that engine was shown to
// read it so. Every other block of HTML is refused by each read of a document as Parse refuses it,
// in each of those containers: a closing tag with a space before its name, which goldmark's
// patterns open a block of kind 6 on and that grammar reads as text, and a `meta` tag, a
// block-level name to goldmark's patterns and a tag of kind 7 to that grammar, which interrupts no
// paragraph.
func TestADocumentsReadTakesABlockOfHTMLOnlyWhereTheBrowserEditorReadsItSo(t *testing.T) {
	t.Parallel()
	reads := map[string]func(markdown string) error{
		"ParseForWrite": func(markdown string) error {
			_, err := ParseForWrite(markdown, nil)
			return err
		},
		"ParseRendering": func(markdown string) error {
			_, err := ParseRendering(markdown)
			return err
		},
		"VersionSource": func(markdown string) error {
			_, err := VersionSource(markdown)
			return err
		},
	}
	const callout = ":::callout{#c1 kind=\"note\" title=\"T\"}\n"
	for _, test := range []struct{ name, markdown string }{
		{"a closing tag with a space before its name", "</ div>\n"},
		{"a meta tag", "<meta>\n"},
		{"a meta tag on a paragraph's line", "a\n<meta>\n"},
		{"a closing tag with a space before its name in a typed block", callout + "</ div>\n:::\n"},
		{"a meta tag in a typed block", callout + "<meta>\n:::\n"},
		{"a closing tag with a space before its name in a footnote definition", "a[^1]\n\n[^1]: </ div>\n"},
		{"a meta tag in a footnote definition", "a[^1]\n\n[^1]: <meta>\n"},
		{"a closing tag with a space before its name in a list item", "- </ div>\n"},
		{"a meta tag in a list item", "- <meta>\n"},
		{"a closing tag with a space before its name in a quote", "> </ div>\n"},
		{"a meta tag in a quote", "> <meta>\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for name, read := range reads {
				if err := read(test.markdown); !errors.Is(err, ErrBlockHTML) || err.Error() != ErrBlockHTML.Error() {
					t.Errorf("%s(%q) = %v, want Parse's refusal, %q", name, test.markdown, err, ErrBlockHTML)
				}
			}
		})
	}
	for _, test := range []struct {
		name, markdown, value string
		path                  []string
	}{
		{"a block in a quote in a list item", "- > <div>\n", "<div>", []string{"doc", "bullet_list", "list_item", "blockquote", "paragraph"}},
		{"a block in a list item in a quote", "> - <div>\n", "<div>", []string{"doc", "blockquote", "bullet_list", "list_item", "paragraph"}},
		{"a block in a typed block", callout + "<div>\n:::\n", "<div>", []string{"doc", "callout", "paragraph"}},
		{"a comment in a typed block", callout + "<!-- c -->\n:::\n", "<!-- c -->", []string{"doc", "callout", "paragraph"}},
		{"a block in a footnote definition", "a[^1]\n\n[^1]: <div>\n", "<div>", []string{"doc", "footnote_definition", "paragraph"}},
		{"a comment on a footnote definition's later line", "a[^1]\n\n[^1]: b\n\n    <!-- c -->\n", "<!-- c -->", []string{"doc", "footnote_definition", "paragraph"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			for name, read := range reads {
				if err := read(test.markdown); err != nil {
					t.Errorf("%s(%q) = %v, want the block read", name, test.markdown, err)
				}
			}
			doc, err := ParseForWrite(test.markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q) = %v, want the block read", test.markdown, err)
			}
			if path := htmlParagraphPath(doc, test.value); !slices.Equal(path, test.path) {
				t.Errorf("ParseForWrite(%q) holds a paragraph of the one html node %q under %v, want %v", test.markdown, test.value, path, test.path)
			}
			if markdown, err := Render(doc); err != nil || markdown != test.markdown {
				t.Errorf("Render(ParseForWrite(%q)) = %q, %v, want it written as read", test.markdown, markdown, err)
			}
		})
	}
}

// ParseInlineReadingDefinitions reads a `with` that holds a block of HTML as one textblock's inline
// markdown with its definitions read as a write reads them: a definition before the block's first
// line is left out, and its use is a link to its address, while the HTML stays inline HTML; a
// definition's line after the block's first line is the block's, and stays text.
func TestParseInlineReadingDefinitionsReadsTheDefinitionsAWriteTakesOut(t *testing.T) {
	t.Parallel()
	nodes, err := ParseInlineReadingDefinitions("[a]: /u\n[x][a]\n<div>y</div>", NewWriteBudget())
	if err != nil {
		t.Fatalf("a definition before a block of HTML: %v", err)
	}
	linked, html := false, 0
	for _, node := range nodes {
		if strings.Contains(node.Text, "[a]:") {
			t.Errorf("the definition stays text: %q", node.Text)
		}
		for _, mark := range node.Marks {
			linked = linked || node.Text == "x" && mark.Type == "link" && attrsOf[LinkAttrs](mark.Attrs.Core).Href.Value() == "/u"
		}
		if node.Type == "html" {
			html++
		}
	}
	if !linked || html != 2 {
		t.Errorf("a definition before a block of HTML reads as %v, want the text x linked to /u and the inline HTML <div> and </div>", nodes)
	}
	nodes, err = ParseInlineReadingDefinitions("<div>y</div>\n[a]: /u", NewWriteBudget())
	if err != nil {
		t.Fatalf("a definition's line after a block of HTML's first line: %v", err)
	}
	kept := false
	for _, node := range nodes {
		kept = kept || node.Type == "text" && strings.Contains(node.Text, "[a]: /u")
	}
	if !kept {
		t.Errorf("a definition's line after a block of HTML's first line reads as %v, want it kept as text", nodes)
	}
}

// htmlParagraphPath is the types from node down to the first paragraph under it holding one html
// node of value alone, node's own first, or nil where none holds it.
func htmlParagraphPath(node *Node, value string) []string {
	if node.Type == "paragraph" && len(node.Children) == 1 && node.Children[0].Type == "html" &&
		attrsOf[HTMLAttrs](node.Children[0].Attrs.Core).Value.Value() == value {
		return []string{node.Type}
	}
	for _, child := range node.Children {
		if path := htmlParagraphPath(child, value); path != nil {
			return append([]string{node.Type}, path...)
		}
	}
	return nil
}

// The corpus-errors documents, each refused by every reader of caller markdown for the reason
// named here, so that a reader lifting a refusal for some other reason would still be caught. Two
// reasons stand behind them. A footnote definition inside a typed block whose delimiter-like line
// and narrower setext underline the browser editor's parser reads as a table and a heading holds a
// block other than a paragraph there (typedDefinitionHoldingBlock). A line whose tab or closing
// tag of a raw text name opens a block of HTML for that parser, where goldmark's own patterns read
// the text of a paragraph, is refused by name (browserBlockHTML, html_flow.go): the Proof schema
// holds no block of HTML, and that parser drops the one it reads together with the container
// around it, so no tree the document could be stored as reads back. A line that opens a block of
// kind 6, a tag of a block-level name however unfinished, is refused with them, because that tag
// is one the two parsers read apart.
func TestCorpusErrorsOfDefinitionsAndBrowserBlockHTMLAreRefused(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]string{
		"nested-typed-blocks-definition-before-an-indented-underline":                     typedDefinitionHoldingBlock,
		"nested-typed-blocks-definition-ending-in-a-hard-break-before-a-tabbed-underline": typedDefinitionHoldingBlock,
		"typed-block-definition-before-a-tabbed-underline":                                typedDefinitionHoldingBlock,
		"typed-block-definition-before-an-indented-underline":                             typedDefinitionHoldingBlock,
		"typed-block-definition-ending-in-a-hard-break-before-a-tabbed-underline":         typedDefinitionHoldingBlock,
		"typed-block-definition-ending-in-a-hard-break-before-an-indented-underline":      typedDefinitionHoldingBlock,
		"typed-block-definition-of-an-underline-character-before-a-tabbed-underline":      typedDefinitionHoldingBlock,
		"warning-typed-block-definition-before-an-indented-underline":                     typedDefinitionHoldingBlock,
		"warning-typed-block-definition-of-a-bracket-before-a-tabbed-underline":           typedDefinitionHoldingBlock,
		"written-out-typed-block-definition-before-an-indented-underline":                 typedDefinitionHoldingBlock,
		"written-out-typed-block-definition-of-other-text-before-an-indented-underline":   typedDefinitionHoldingBlock,
		"item-text-block-opening-with-a-closing-tag-a-tab-ends":                           browserBlockHTML,
		"quoted-paragraph-opening-with-a-closing-raw-text-tag":                            browserBlockHTML,
		"quoted-paragraph-opening-with-a-closing-tag-a-tab-ends":                          browserBlockHTML,
		"quoted-paragraph-opening-with-a-tab-before-a-tags-slash":                         browserBlockHTML,
		"quoted-paragraph-opening-with-a-tag-a-tab-follows":                               browserBlockHTML,
		"quoted-paragraph-then-a-tab-indented-block-tag":                                  browserBlockHTML,
		"quoted-paragraph-then-a-tab-indented-comment":                                    browserBlockHTML,
		"quoted-setext-heading-opening-with-a-closing-tag-a-tab-ends":                     browserBlockHTML,
		"item-paragraph-then-a-tab-indented-unfinished-block-tag":                         browserBlockHTML,
		"item-paragraph-then-a-tab-indented-closing-block-tag-a-tab-ends":                 browserBlockHTML,
	} {
		t.Run(name, func(t *testing.T) {
			markdown, err := os.ReadFile("testdata/corpus-errors/" + name + ".md")
			if err != nil {
				t.Fatalf("read %s corpus: %v", name, err)
			}
			for _, reader := range blockMarkdownReaders() {
				if _, err := reader.parse(string(markdown)); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
					t.Errorf("%s of %s: %v, want ErrSchema saying %q", reader.name, name, err, refusal)
				}
			}
		})
	}
}
