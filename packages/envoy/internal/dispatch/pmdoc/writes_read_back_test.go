package pmdoc

import "testing"

func TestWritesReadBack(t *testing.T) {
	t.Parallel()
	nested := func(levels int) *Node {
		list := bulletList(false, listItem(false, paragraph("")))
		for range levels - 1 {
			list = bulletList(false, listItem(false, paragraph(""), list))
		}
		return list
	}
	heading := func(level float64, children ...*Node) *Node {
		return &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{ID: Some(""), Level: Some(level)}}, Children: children}
	}
	comment := &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<!-- b\nc -->")}}}
	code := func(text string) *Node { return typedText(text, Mark{Type: "inlineCode"}) }
	note := &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("g")}}}
	lineBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	tableBelowWords := func(head string) *Node {
		return bulletList(false, listItem(false, paragraph("x"), &Node{Type: "table", Children: []*Node{
			{Type: "table_header_row", Children: []*Node{spliceCell("table_header", head, 1, 1)}},
			{Type: "table_row", Children: []*Node{spliceCell("table_cell", "b", 1, 1)}},
		}}))
	}
	emphasis := Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("*")}}}
	strong := Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}
	for _, row := range []struct {
		name   string
		blocks []*Node
	}{
		{"a colon right after a note that opens a paragraph", []*Node{paragraphOf(note, plainText(": b")), footnoteDefinition("g", paragraph("n"))}},
		{"a colon right after a note that opens a line", []*Node{paragraphOf(plainText("x"), lineBreak, note, plainText(": b")), footnoteDefinition("g", paragraph("n"))}},
		{"a colon right after a note that opens an item", []*Node{bulletList(false, listItem(false, paragraphOf(note, plainText(":")))), footnoteDefinition("g", paragraph("n"))}},
		{"a table headed by hyphens right below words", []*Node{tableBelowWords("--")}},
		{"a table headed by a colon and hyphens right below words of a quoted item", []*Node{{Type: "blockquote", Children: []*Node{tableBelowWords(":--")}}}},
		{"three nested empty bullets", []*Node{nested(3)}},
		{"five nested empty bullets", []*Node{nested(5)}},
		{"three nested empty bullets after a paragraph of an item", []*Node{bulletList(false, listItem(true, paragraph("a"), nested(3)))}},
		{"two nested empty bullets after a paragraph of an item", []*Node{bulletList(false, listItem(true, paragraph("a"), nested(2)))}},
		{"an item whose text opens with a tab in brackets", []*Node{bulletList(false, listItem(false, paragraph("[\t] a")))}},
		{"a heading holding a comment over two lines", []*Node{heading(1, plainText("a "), comment)}},
		{"a quoted heading holding a comment over two lines", []*Node{{Type: "blockquote", Children: []*Node{heading(2, plainText("a "), comment)}}}},
		{"code holding a run of two backticks on its second line", []*Node{paragraphOf(code("b\n``a"), plainText(" c"))}},
		{"code holding a run of two backticks after a line of several words", []*Node{paragraphOf(code(" para\nInternal ``a"), plainText(" b"))}},
		{"code holding a run of three backticks on its second line", []*Node{paragraphOf(code("b\n```a"), plainText(" c"))}},
		{"a mark on a space that does not break a line", []*Node{paragraphOf(plainText("a"), typedText("\u00a0", emphasis), plainText("b"))}},
		{"bold words that end in a space that does not break a line", []*Node{paragraphOf(plainText("a "), typedText("b\u00a0", strong), plainText("c"))}},
		{"struck words that begin with a wide space", []*Node{paragraphOf(plainText("a"), typedText("\u3000b", Mark{Type: "strike_through"}), plainText(" c"))}},
		{"bold words that begin with a byte order mark", []*Node{paragraphOf(plainText("a"), typedText("\ufeffb", strong), plainText(" c"))}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc := synthDoc(row.blocks...)
			written, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			if got := parseFixture(t, written); !got.Equal(doc) {
				t.Errorf("%s is written as %q, which reads as %s", treeText(t, doc), written, treeText(t, got))
			}
			if stored, err := ParseForWrite(written, nil); err != nil || !stored.Equal(doc) {
				t.Errorf("a write of %q stores %v (%v)", written, stored, err)
			}
		})
	}
}

func TestAnEmptyParagraphSpacesNoList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, markdown, stored string }{
		{"an item that opens with one", "- [](/a)\n\n  b\n", "- b\n"},
		{"an item that opens with two", "1. [](/a)\n\n   [](/a)\n\n   b\n", "1. b\n"},
		{"an item that opens with one over a quote", "- [](/a)\n\n  > b\n", "- > b\n"},
		{"an item that opens with two over a list", "- [](/a)\n\n  [](/a)\n\n  - b\n", "- - b\n"},
		{"an item that opens with one over two paragraphs", "- [](/a)\n\n  b\n\n  c\n", "- b\n\n  c\n"},
		{"an item that holds nothing else", "- [](/a)\n\n  [](/a)\n", "- \n"},
		{"a quoted item that holds nothing else, below words", "- w\n  > - [](/a)\n  >\n  >   [](/a)\n", "- w\n  >\n  > - \n"},
		{"the end of an item before another", "- x\n\n  a\n\n  [](/a)\n- z\n", "- x\n\n  a\n- z\n"},
		{"the end of an item that a list ends", "- x\n\n  - a\n\n  [](/a)\n- z\n", "- x\n\n  - a\n- z\n"},
		{"between two lists of a quote", "> - a\n>\n> [](/a)\n>\n> - b\n", "> - a\n> * b\n"},
		{"two between two numbered lists of a quote", "> 1. a\n>\n> [](/a)\n>\n> [](/a)\n>\n> 1. b\n", "> 1. a\n> 1) b\n"},
		{"between two lists of a quoted item", "> - x\n>\n>   - a\n>\n>   [](/a)\n>\n>   - b\n", "> - x\n>\n>   - a\n>   * b\n"},
		{"between a list and a paragraph of a quote", "> - a\n>\n> [](/a)\n>\n> b\n", "> - a\n>\n> b\n"},
		{"the end of a quote after a list", "> - a\n>\n> [](/a)\n", "> - a\n"},
		{"between a list and a quote of a footnote", "x[^f]\n\n[^f]: y\n\n    - a\n\n    [](/a)\n\n    > b\n", "x[^f]\n\n[^f]: y\n\n    - a\n    > b\n"},
		{"between two lists", "- a\n\n[](/a)\n\n- b\n", "- a\n\n\n\n* b\n"},
		{"after a spaced list of a quote", "> - a\n>\n> - a\n>\n> [](/a)\n>\n> b\n", "> - a\n>\n> - a\n>\n> \n>\n> b\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc, err := ParseForWrite(row.markdown, nil)
			if err != nil {
				t.Fatalf("a write of %q is refused: %v", row.markdown, err)
			}
			if stored := mustRender(t, doc); stored != row.stored {
				t.Errorf("%q is stored as %q, want %q", row.markdown, stored, row.stored)
			}
			again, err := ParseForWrite(row.stored, nil)
			if err != nil {
				t.Fatalf("a write of the stored text %q is refused: %v", row.stored, err)
			}
			if difference := readDifference(doc, again, skip{}); difference != "" {
				t.Errorf("%q is stored as %q, which reads otherwise: %s", row.markdown, row.stored, difference)
			}
		})
	}
}

func TestAnItemOfEmptyParagraphsRightBelowWordsGetsABlankLine(t *testing.T) {
	t.Parallel()
	words := listItem(false, paragraph("w"), bulletList(false, listItem(false, paragraphOf(), paragraphOf())))
	if got, want := mustRender(t, synthDoc(bulletList(false, words))), "- w\n\n  - \n"; got != want {
		t.Errorf("an item of two empty paragraphs right below words is written as %q, want %q", got, want)
	}
}

func TestCodeWhoseFenceOpensNoBlockKeepsIt(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"x ```a ``\n    ``` y\n",
		"- x ```a ``\n      ``` y\n",
		"x ``` ``a\n    ``` y\n",
		"````  ``` \n ````**`y`**\n",
		"- [x] ```a\n`` b```\n",
		"```a `` b\nc``` d\n",
		"x ``` ``a\n ```<!-- ` -->\n",
		"x ``` ``a\n ``` [c](/a \"q ` r\")\n",
		"x [``` ``a\n ```](/a \"q ` r\")\n",
		"x ``` ``a\n ``` ![c](/a \"q ` r\")\n",
	} {
		if written := mustRender(t, parseFixture(t, markdown)); written != markdown {
			t.Errorf("%q is written as %q", markdown, written)
		}
	}
}
