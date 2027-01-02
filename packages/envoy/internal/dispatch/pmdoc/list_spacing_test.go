package pmdoc

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestBrowserListSpacingRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name              string
		refused, readable string
	}{
		{
			name:    "an empty list item followed by a blank line in a list in a quote in a list item",
			refused: "- > 1. - a\n  >\n  >    -\n  >\n  >    - c\n",
		},
		{
			name:    "an empty list item followed by a blank quote line in a list item in two quotes",
			refused: "> > - a\n> >\n> >   -\n> >\n> >   x\n",
		},
		{
			name:    "an empty list item followed by a blank quote line and the next item of a list further out",
			refused: "> 1. ---\n>    2. *\n>\n>    3. Setext\n",
		},
		{
			name:    "an empty list item in a quote in a list item, then blank quote lines the outer item holds",
			refused: "2. >\t10. # heading\n   >\t11. 1.\n   >\n   >\n",
		},
		{
			name:    "an empty list item in a quoted item, then that quote's next item in the list item around it",
			refused: "3. > - \t-\n   >\n   > - \t\n   >\n   >\n",
		},
		{
			name:    "an empty list item in a quote in a list item, then a quote that item holds after a blank line",
			refused: "1. > 2. Setext\n   > * *\n   >\n\n   >\n",
		},
		{
			name:    "an empty list item in a list item in a list item, then a footnote definition the outermost holds",
			refused: "* - 1.\n\n  [^m]:     indented code\n",
		},
		{
			name:    "an empty list item in an item whose marker line holds nothing, then that item's next list item",
			refused: "2. \n     ===\n\n   - 1.\n\n   - *\n",
		},
		{
			name:    "an empty list item in a quote in an item opening with indented code, then a paragraph the quote holds",
			refused: "*     indented code\n  > ===\n\n  > 1.\n  >\n  > text a\n",
		},
		{
			name:    "an empty list item holding a list on its next line, then a blank line and a paragraph",
			refused: "-\n  1.\n\n  para\n",
		},
		{
			name:    "an empty list item followed by a blank quote line and a quote in the list item around it",
			refused: "> - a\n>\n>   -\n>\n>   > x\n",
		},
		{
			name:    "an empty list item before a paragraph its outer item holds",
			refused: "- t\n\n  -\n\n  para\n",
		},
		{
			name:    "an empty list item in an item opening a definition indented in its quote",
			refused: ">   [^n]: - a\n>\n>       -\n>\n>       - c\n",
		},
		{
			name:    "the same, indented by a tab after the quote's marker",
			refused: ">\t[^n]: - a\n>\n>\t    -\n>\n>\t    - c\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := Parse(test.refused); !errors.Is(err, ErrSchema) {
				t.Fatalf("Parse(%q) = %v, want a schema refusal", test.refused, err)
			}
			if test.readable == "" {
				return
			}
			if _, err := Parse(test.readable); err != nil {
				t.Fatalf("Parse(%q): %v", test.readable, err)
			}
		})
	}
}

func TestQuotedItemsAreTightWhereTheirTypedBlocksEndInBlankLines(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		markdown string
	}{
		{"a list the block ends with, before its closing fence", "> - a\n>   :::callout{#c1 kind=\"note\" title=\"T\"}\n>   - x\n>\n>   :::\n"},
		{"the same, with nothing in the document past the block", "> - a\n>   :::callout{#c1 kind=\"note\" title=\"T\"}\n>   - x\n>\n"},
		{"indented code, with nothing in the document past the block", "> - a\n>   :::callout{#c1 kind=\"note\" title=\"T\"}\n>       code\n>\n"},
		{"a list the block ends with, before a line of markers and spaces", "> - a\n>   :::callout{#c1 kind=\"note\" title=\"T\"}\n>   - x\n>   \n>   :::\n"},
		{"a list the block ends with, before two blank lines", "> - a\n>   :::callout{#c1 kind=\"note\" title=\"T\"}\n>   - x\n>\n>\n>   :::\n"},
		{"a list holding a list", "> - a\n>   :::callout{#c1 kind=\"note\" title=\"T\"}\n>   - x\n>     - y\n>\n>   :::\n"},
		{"a list holding a lazy line of its own", "> - a\n>   :::callout{#c1 kind=\"note\" title=\"T\"}\n>   - x\n>         code\n>\n>   :::\n"},
		{"a list in a typed block no fence closes inside the block", "> - a\n>   ::::callout{#c1 kind=\"note\" title=\"T\"}\n>   :::callout{#c2 kind=\"note\" title=\"T\"}\n>   - x\n>\n>\n>   ::::\n"},
		{"a list the block ends with, in two quotes", "> > - a\n> >   :::callout{#c1 kind=\"note\" title=\"T\"}\n> >   - x\n> >\n> >   :::\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := ParseForWrite(test.markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q): %v", test.markdown, err)
			}
			item := firstNodeOfType(doc, "list_item")
			if item == nil {
				t.Fatalf("ParseForWrite(%q) read no list item", test.markdown)
			}
			if listSpread(item).Value() {
				t.Errorf("ParseForWrite(%q) reads its outer item spread, want tight, as the browser editor's parser reads it", test.markdown)
			}
		})
	}
}

func TestAListKeepsItsSpacingWhereverItEnds(t *testing.T) {
	t.Parallel()
	const callout = `:::callout{#c1 kind="note" title="T"}`
	for _, row := range []struct {
		name, markdown string
		lists, items   []bool
	}{
		{"a list that ends a footnote of a quote", "> [^1]: - a\n>\n>\n",
			[]bool{true}, []bool{false}},
		{"a list of two items that ends a footnote of a quote", "> [^1]: - a\n>\n>     - b\n>\n>\n",
			[]bool{true}, []bool{true, false}},
		{"a list that ends a footnote of a quote, before a paragraph", "> [^1]: - a\n>\n>\n> p\n",
			[]bool{true}, []bool{false}},
		{"a list in a footnote of an item of a quote, before the next item", "> - a\n>   [^1]: - k\n>\n>\n> - z\n",
			[]bool{false, true}, []bool{false, false, false}},
		{"a list that ends a panel of a footnote of a quote", "> [^1]: " + callout + "\n>     - a\n>\n>\n>     :::\n",
			[]bool{true}, []bool{false}},
		{"a close list in a panel of a footnote of a quote, before a heading", "> [^1]: " + callout + "\n>     - a\n>     # h\n>     :::\n",
			[]bool{false}, []bool{false}},
		{"a list that ends a quote of a footnote", "[^1]: > - a\n    >\n    >\n",
			[]bool{false}, []bool{true}},
		{"an empty item right inside an item of a quote of a footnote", "[^1]: > - w\n    >\n    >   - \n    >\n    >\n",
			[]bool{false, false}, []bool{true, true}},
		{"a list in a quoted panel of a footnote, before a paragraph, where one empty line would do", "[^1]: > " + callout + "\n    > - a\n    >\n    >\n    > z\n    > :::\n",
			[]bool{false}, []bool{true}},
		{"a list in a quote in a panel of a footnote, before a paragraph, where one empty line would do", "[^1]: " + callout + "\n    > - a\n    >\n    >\n    > z\n    :::\n",
			[]bool{false}, []bool{true}},
		{"a footnote in a quote that ends in a list with code, before a paragraph, where no empty line is needed", "> - a\n>   [^1]: - ```\n>         k\n>         ```\n> z\n",
			[]bool{false, false}, []bool{false, false}},
		{"an empty footnote that ends a close item of an item of a quote, before a paragraph", "> - w\n>\n>   - y\n>\n>   - [^1]: \n>   p\n",
			[]bool{false, true}, []bool{true, false, false}},
		{"a list that ends a quote in a panel of a footnote", "[^1]: " + callout + "\n    > - a\n    >\n    >\n    :::\n",
			[]bool{false}, []bool{true}},
		{"an inner list in a panel of a footnote, before the next item", "[^1]: " + callout + "\n    - a\n      - b\n\n    - c\n    :::\n",
			[]bool{false, false}, []bool{false, true, false}},
		{"an item of a footnote that holds a list and a quote, before the next item", "[^1]: - - a\n      > q\n\n    - b\n",
			[]bool{false, false}, []bool{true, false, false}},
		{"the same in a quote of the footnote", "[^1]: > - - a\n    >   > q\n    >\n    > - b\n",
			[]bool{false, false}, []bool{true, false, false}},
		{"a list whose first item ends in a footnote, at the end of a quote", "> - w\n>\n>   [^1]: p\n> - b\n>\n>\n",
			[]bool{true}, []bool{true, false}},
		{"a list whose first item ends in a quote, at the end of a quoted panel", "> " + callout + "\n> - w\n>\n>   > a\n>\n> - b\n>\n>\n> :::\n",
			[]bool{true}, []bool{true, false}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc, err := ParseForWrite(row.markdown, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := readCodeAndSpread(doc); !slices.Equal(got.lists, row.lists) || !slices.Equal(got.items, row.items) {
				t.Errorf("ParseForWrite(%q) spreads lists %v and items %v, want %v and %v", row.markdown, got.lists, got.items, row.lists, row.items)
			}
			if got := mustRender(t, doc); got != row.markdown {
				t.Errorf("Render(ParseForWrite(%q)) = %q", row.markdown, got)
			}
			if err := RefuseMisreadDocument(doc); err != nil {
				t.Errorf("a write of %q is refused: %v", row.markdown, err)
			}
		})
	}
}

func TestNoLineMarksAnEmptyItemThatAnotherItemHolds(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"[^1]: - > - \n",
		"[^1]: - o\n      > - w\n      > - \n",
		"- > - \n",
		"- o\n\n  [^1]: > - w\n      > - \n",
		"- w\n\n  [^1]: - \n      - a\n",
		"[^1]: - o\n\n      - \n      - v\n",
	} {
		doc, err := ParseForWrite(markdown, nil)
		if err != nil {
			t.Fatal(err)
		}
		Walk(doc, func(node *Node) bool {
			if isList(node) && len(node.Children) == 1 && endsInEmptyItem(node) || node.Type == "list_item" && holdsOnlyAnEmptyParagraph(node) {
				setListSpread(node, Some(true))
			}
			return true
		})
		if got := mustRender(t, doc); got != markdown {
			t.Errorf("Render of %q with its last item spread = %q", markdown, got)
		}
		if _, err := Parse(mustRender(t, doc)); err != nil {
			t.Errorf("%q with its last item spread is written as text that is refused: %v", markdown, err)
		}
	}
}

func TestNoLineMarksAnItemOfTwoEmptyParagraphsThatAnotherItemHolds(t *testing.T) {
	t.Parallel()
	list := bulletList(true, listItem(false, paragraph("c")), listItem(false, paragraph(""), paragraph("")))
	doc := synthDoc(bulletList(false, listItem(false, paragraph("o"), &Node{Type: "blockquote", Children: []*Node{footnoteDefinition("g", list)}})))
	const want = "- o\n  > [^g]: - c\n  >     - \n"
	if got := mustRender(t, doc); got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}
}

func TestABlockBelowAListStaysOutOfTheTableThatEndsIt(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"> :::callout{#c kind=\"note\" title=\"\"}\n> - | h |\n>   | --- |\n>   | b |\n>\n> p\n> :::\n",
		"[^1]: :::callout{#c kind=\"note\" title=\"\"}\n    - | h |\n      | --- |\n      | b |\n\n    p\n    :::\n",
		"- x\n  - | h |\n    | --- |\n    | b |\n\n  p\n",
		"- x\n  - | h |\n    | --- |\n    | b |\n  2. p\n",
	} {
		doc, err := ParseForWrite(markdown, nil)
		if err != nil {
			t.Fatal(err)
		}
		Walk(doc, func(node *Node) bool {
			if isList(node) || node.Type == "list_item" {
				setListSpread(node, Some(false))
			}
			return true
		})
		if got := mustRender(t, doc); got != markdown {
			t.Errorf("Render of %q with its lists and items close = %q", markdown, got)
		}
	}
}

func TestQuotedListsAreSpreadWhereTheBrowserEditorsExitLands(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		markdown string
		spread   bool
	}{
		{
			name:     "a list in a quote in a typed block in a quote, then a blank line and a line of the typed block",
			markdown: "> :::callout{}\n> > - x\n> >\n> a\n",
			spread:   true,
		},
		{
			name:     "the same, the list's quote three deep and no space after the markers",
			markdown: ">:::callout{}\n>>>- x\n>>>\n>a\n",
			spread:   true,
		},
		{
			name:     "the same, one blank line before the typed block's fence",
			markdown: "> :::callout{}\n> > - x\n> >\n> :::\n",
			spread:   false,
		},
		{
			name:     "the same, two blank lines before the typed block's fence",
			markdown: "> :::callout{}\n> > - x\n> >\n> >\n> :::\n",
			spread:   true,
		},
		{
			name:     "the same, one blank line after an item ending in a quote",
			markdown: "> :::callout{}\n> > - x\n> >   > q\n> >\n> a\n",
			spread:   false,
		},
		{
			name:     "the same, two blank lines after an item ending in a quote",
			markdown: "> :::callout{}\n> > - x\n> >   > q\n> >\n> >\n> a\n",
			spread:   true,
		},
		{
			name:     "a blank line, then a footnote definition opening in the quote around the list's",
			markdown: "> > - a\n> >\n> [^f]: b\n",
			spread:   true,
		},
		{
			name:     "a blank line, then a list opening in the quote around the list's",
			markdown: "> > - a\n> >\n> - b\n",
			spread:   true,
		},
		{
			name:     "a blank line, then text in the quote around the list's",
			markdown: "> > - a\n> >\n> a\n",
			spread:   false,
		},
		{
			name:     "a blank line of the quote around the list's, then a list opening there",
			markdown: "> > - a\n> >\n>\n> - b\n",
			spread:   false,
		},
		{
			name:     "a typed block in a quote no fence closes, ending in a line of spaces past the quote's marker",
			markdown: "> :::callout{}\n> - a\n>\n>   \n",
			spread:   true,
		},
		{
			name:     "the same, ending in a line holding nothing past the quote's marker",
			markdown: "> :::callout{}\n> - a\n>\n> \n",
			spread:   false,
		},
		{
			name:     "the same, with a third blank line",
			markdown: "> :::callout{}\n> - a\n>\n>\n> \n",
			spread:   true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := ParseForWrite(test.markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q): %v", test.markdown, err)
			}
			list := firstNodeOfType(doc, "bullet_list")
			if list == nil {
				t.Fatalf("ParseForWrite(%q) read no list", test.markdown)
			}
			if spread := listSpread(list).Value(); spread != test.spread {
				t.Errorf("ParseForWrite(%q) reads its list spread = %v, want %v, as the browser editor's parser reads it", test.markdown, spread, test.spread)
			}
		})
	}
}

func TestCorpusErrorsOfItemSpreadReadOtherwiseAreRefused(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]string{
		"ordered-item-callout-holding-a-definition-opening-on-a-later-line":                       typedDefinitionInItem,
		"item-callout-holding-a-definition-opening-on-a-later-line":                               typedDefinitionInItem,
		"item-text-then-callout-holding-a-definition-opening-on-a-later-line":                     typedDefinitionInItem,
		"referenced-item-callout-holding-a-definition-opening-on-a-later-line":                    typedDefinitionInItem,
		"item-unclosed-callout-holding-a-definition-opening-on-a-later-line":                      typedDefinitionInItem,
		"quoted-item-callout-holding-a-definition-opening-on-a-later-line":                        typedDefinitionInItem,
		"item-callout-opening-with-a-blank-line-before-a-definition":                              typedDefinitionInItem,
		"item-callout-opening-with-a-blank-line-before-an-empty-definition-at-the-end":            typedDefinitionInItem,
		"item-callout-definition-then-blank-line-and-text":                                        typedDefinitionInItem,
		"ordered-item-nested-callout-opening-with-a-blank-line-before-a-definition":               typedDefinitionInItem,
		"ordered-item-nested-callout-opening-with-a-whitespace-line-before-a-rule-and-definition": typedDefinitionInItem,
		"item-callout-quote-then-two-blank-lines-before-a-list-and-definition":                    typedDefinitionInItem,
		"quoted-item-callout-empty-definition-before-text":                                        typedDefinitionInItem,
		"quoted-callout-quoted-item-empty-definition-before-text":                                 typedDefinitionInItem,
		"quoted-ordered-item-callout-quoted-item-empty-definition-before-text":                    typedDefinitionInItem,
		"quoted-callout-item-definition-then-blank-line-and-text":                                 typedDefinitionInItem,
		"quoted-callout-item-empty-definition-before-next-item":                                   typedDefinitionInItem,
	} {
		markdown, err := os.ReadFile("testdata/corpus-errors/" + name + ".md")
		if err != nil {
			t.Fatalf("read %s corpus: %v", name, err)
		}
		for _, reader := range blockMarkdownReaders() {
			if _, err := reader.parse(string(markdown)); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
				t.Errorf("%s of %s: %v, want ErrSchema saying %q", reader.name, name, err, refusal)
			}
		}
	}
}

func TestAListInADefinitionInATypedBlockIsReadSpreadAsTheBrowserReadsItOrRefused(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		":::callout{}\n[^f]: - a\n\n    - b\n:::\n\nText[^f].\n",
		":::callout{}\n[^f]:\n    - x\n      \n      note\n:::\n\nText[^f].\n",
		":::callout{}\n[^g]:1. \n       ***\n    \n       ***\n:::\n\nText[^g].\n",
	} {
		doc, err := ParseForWrite(markdown, nil)
		if errors.Is(err, ErrSchema) {
			if !strings.Contains(err.Error(), typedDefinitionHoldingBlock) {
				t.Errorf("ParseForWrite(%q) = %v, want it refused as %q", markdown, err, typedDefinitionHoldingBlock)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseForWrite(%q): %v", markdown, err)
			continue
		}
		item := firstNodeOfType(doc, "list_item")
		if item == nil {
			t.Errorf("ParseForWrite(%q) read no list item", markdown)
			continue
		}
		if !listSpread(item).Value() {
			t.Errorf("ParseForWrite(%q) stores its first list item tight; the browser editor reads it spread, so a write must read it spread or refuse it", markdown)
		}
	}
}
