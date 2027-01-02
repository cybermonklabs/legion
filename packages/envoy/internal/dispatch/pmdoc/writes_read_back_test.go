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
	emphasis := Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("*")}}}
	strong := Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}
	spreadTask := func(children ...*Node) *Node {
		item := taskItem(false, children...)
		setListSpread(item, Some(true))
		return item
	}
	for _, row := range []struct {
		name   string
		blocks []*Node
	}{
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
		{"an empty task", []*Node{bulletList(false, taskItem(false, paragraph("")))}},
		{"an empty done task before an item", []*Node{bulletList(false, taskItem(true, paragraph("")), listItem(false, paragraph("b")))}},
		{"an empty task over a paragraph", []*Node{bulletList(false, spreadTask(paragraph(""), paragraph("b")))}},
		{"an empty task over a list", []*Node{bulletList(false, taskItem(false, paragraph(""), bulletList(false, listItem(false, paragraph("b")))))}},
		{"an empty task over a rule", []*Node{bulletList(false, taskItem(false, paragraph(""), &Node{Type: "hr"}))}},
		{"an empty task in a quote", []*Node{{Type: "blockquote", Children: []*Node{bulletList(false, taskItem(true, paragraph("")))}}}},
		{"an empty task in an item", []*Node{bulletList(true, listItem(false, paragraph("a"), bulletList(false, taskItem(false, paragraph("")))), listItem(false, paragraph("b")))}},
		{"two empty tasks apart", []*Node{bulletList(true, taskItem(false, paragraph("")), taskItem(false, paragraph("")))}},
		{"an empty task after a paragraph", []*Node{paragraph("a"), bulletList(false, taskItem(false, paragraph("")))}},
		{"a mark on a space that does not break a line", []*Node{paragraphOf(plainText("a"), typedText("\u00a0", emphasis), plainText("b"))}},
		{"bold words that end in a space that does not break a line", []*Node{paragraphOf(plainText("a "), typedText("b\u00a0", strong), plainText("c"))}},
		{"struck words that begin with a wide space", []*Node{paragraphOf(plainText("a"), typedText("\u3000b", Mark{Type: "strike_through"}), plainText(" c"))}},
		{"bold words that begin with a byte order mark", []*Node{paragraphOf(plainText("a"), typedText("\ufeffb", strong), plainText(" c"))}},
		{"a quote under a list that ends a footnote of a quote", []*Node{{Type: "blockquote", Children: []*Node{footnoteDefinition("g", paragraph("g"), bulletList(false, listItem(false, paragraph("x")))), {Type: "blockquote", Children: []*Node{paragraph("q")}}}}}},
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

func TestOnlyATaskKeepsAnEmptyFirstParagraphOverAnother(t *testing.T) {
	t.Parallel()
	spread := func(item *Node) *Node {
		setListSpread(item, Some(true))
		return synthDoc(bulletList(false, item))
	}
	item := synthDoc(bulletList(false, listItem(false, paragraph(""), paragraph("b"))))
	open := spread(taskItem(false, paragraph(""), paragraph("b")))
	done := spread(taskItem(true, paragraph(""), paragraph("b")))
	for _, row := range []struct {
		name     string
		doc      *Node
		markdown string
		refused  bool
	}{
		{"an item", item, mustRender(t, item), false},
		{"an open task", open, mustRender(t, open), false},
		{"a done task", done, mustRender(t, done), false},
		{"a task that loses the paragraph", open, "- [ ] b\n", true},
	} {
		if verdict, err := RefuseMisreadStored(nil, "", row.doc, row.markdown, nil); err != nil || (verdict.Refusal != nil) != row.refused {
			t.Errorf("%s written as %q is judged %+v (%v), want refused %v", row.name, row.markdown, verdict, err, row.refused)
		}
	}
}

func TestAnEmptyParagraphSpacesNoList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, markdown, stored string }{
		{"an item that opens with one", "- [](/a)\n\n  b\n", "- b\n"},
		{"an item that opens with two", "1. [](/a)\n\n   [](/a)\n\n   b\n", "1. b\n"},
		{"an item that opens with one over a quote", "- [](/a)\n\n  > b\n", "- > b\n"},
		{"an item that opens with two over a list", "- [](/a)\n\n  [](/a)\n\n  - b\n", "- \n  - b\n"},
		{"an item that opens with one over two paragraphs", "- [](/a)\n\n  b\n\n  c\n", "- b\n\n  c\n"},
		{"an item that holds nothing else", "- [](/a)\n\n  [](/a)\n", "- \n"},
		{"a task that opens with one", "- [ ] [](/a)\n\n  b\n", "- [ ] []()\n\n  b\n"},
		{"the end of an item before another", "- x\n\n  a\n\n  [](/a)\n- z\n", "- x\n\n  a\n- z\n"},
		{"the end of an item that a list ends", "- x\n\n  - a\n\n  [](/a)\n- z\n", "- x\n\n  - a\n- z\n"},
		{"between two lists of a quote", "> - a\n>\n> [](/a)\n>\n> - b\n", "> - a\n> * b\n"},
		{"two between two numbered lists of a quote", "> 1. a\n>\n> [](/a)\n>\n> [](/a)\n>\n> 1. b\n", "> 1. a\n> 1) b\n"},
		{"between two lists of a quoted item", "> - x\n>\n>   - a\n>\n>   [](/a)\n>\n>   - b\n", "> - x\n>\n>   - a\n>   * b\n"},
		{"between a list and a paragraph of a quote", "> - a\n>\n> [](/a)\n>\n> b\n", "> - a\n>\n> b\n"},
		{"the end of a quote after a list", "> - a\n>\n> [](/a)\n", "> - a\n"},
		{"between a list and a quote of a footnote", "x[^f]\n\n[^f]: y\n\n    - a\n\n    [](/a)\n\n    > b\n", "x[^f]\n\n[^f]: y\n\n    - a\n    > b\n"},
		{"a footnote's list before a list of its quote", "> [^n]: -\n> -\n", "> [^n]: - \n> - \n"},
		{"a footnote's list before a numbered list of its quote", "> [^n]: *\n> 10. text x[^n]\n", "> [^n]: - \n> 10. text x[^n]\n"},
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

func TestWritesALineBreakThatNoFormHoldsAsASpace(t *testing.T) {
	t.Parallel()
	heading := func(level float64, children ...*Node) *Node {
		return &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{ID: Some(""), Level: Some(level)}}, Children: children}
	}
	html := func(value string) *Node {
		return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
	}
	code := func(text string) *Node { return typedText(text, Mark{Type: "inlineCode"}) }
	cell := func(kind string, children ...*Node) *Node {
		return &Node{Type: kind, Attrs: Attrs{Core: TableCellAttrs{Colspan: Some(1.0), Rowspan: Some(1.0)}}, Children: []*Node{paragraphOf(children...)}}
	}
	table := func(header, body *Node) *Node {
		return &Node{Type: "table", Children: []*Node{{Type: "table_header_row", Children: []*Node{header}}, {Type: "table_row", Children: []*Node{body}}}}
	}
	quote := func(blocks ...*Node) *Node { return &Node{Type: "blockquote", Children: blocks} }
	item := func(children ...*Node) *Node { return bulletList(false, listItem(false, paragraphOf(children...))) }
	task := func(children ...*Node) *Node {
		list := item(children...)
		core := attrsOf[ListItemAttrs](list.Children[0].Attrs.Core)
		core.Checked = Some(false)
		list.Children[0].Attrs.Core = core
		return list
	}
	for _, row := range []struct {
		name  string
		block *Node
		want  string
	}{
		{"code in a heading of level 3", heading(3, plainText("a "), code("b\nc")), "### a `b c`\n"},
		{"a comment in a heading of level 4", heading(4, plainText("a "), html("<!-- b\nc -->")), "#### a <!-- b c -->\n"},
		{"a comment that opens a heading of level 1", heading(1, html("<!-- b\nc -->"), plainText(" d")), "# <!-- b c --> d\n"},
		{"code in a cell", table(cell("table_header", plainText("h")), cell("table_cell", code("a\nb"))), "| h |\n| --- |\n| `a b` |\n"},
		{"code that would open a fence", paragraphOf(code("a\nb ` `` c\nd")), "```a b ` `` c\nd```\n"},
		{"code that would open a fence after a checkbox", task(code("a\nb ` `` c")), "- [ ] ```a\nb ` `` c```\n"},
		{"a line of code that opens a list", paragraphOf(plainText("x "), code("-\n- b\nc")), "x `- - b\nc`\n"},
		{"a line of code that opens a list in an item", item(plainText("x "), code("a\n- b")), "- x `a - b`\n"},
		{"a line of code that opens a list in a quote", quote(paragraphOf(plainText("x "), code("a\n- b"))), "> x `a - b`\n"},
		{"a line of code that opens a heading", paragraphOf(plainText("x "), code("a\n# b")), "x `a # b`\n"},
		{"a line of code that underlines a heading", paragraphOf(plainText("x "), code("a\n---\nb")), "x `a ---\nb`\n"},
		{"a line of code that reads as a directive", paragraphOf(plainText("x "), code("a\n:b{c}")), "x `a :b{c}`\n"},
		{"a line of code that opens a list in an item under words", bulletList(false, listItem(false, paragraphOf(plainText("x")), bulletList(false, listItem(false, paragraphOf(code("a\n1.\nb")))))), "- x\n  - `a 1.\nb`\n"},
		{"a line of code that opens a list in a quote under words", bulletList(false, listItem(false, paragraphOf(plainText("x")), quote(paragraphOf(code("a\n+\nb"))))), "- x\n  > `a +\nb`\n"},
		{"a blank line in code", paragraphOf(plainText("x "), code("a\n\nb")), "x `a \nb`\n"},
		{"a blank line in code of a heading", heading(2, plainText("x "), code("a\n\nb")), "x `a \nb`\n---\n"},
		{"a blank line in a comment after words", paragraphOf(plainText("x "), html("<!-- a\n\nb -->")), "x <!-- a \nb -->\n"},
		{"a line of a comment that opens a heading", paragraphOf(plainText("x "), html("<!-- a\n# b -->")), "x <!-- a\n    # b -->\n"},
		{"a line of a comment in an item that opens a list", item(plainText("x "), html("<!-- a\n- b -->")), "- x <!-- a\n      - b -->\n"},
		{"a line of a comment in a quote that opens a list", quote(paragraphOf(plainText("x "), html("<!-- a\n- b -->"))), "> x <!-- a\n>     - b -->\n"},
		{"words after a comment", paragraphOf(html("<!-- a -->"), plainText(" x")), "&#32;<!-- a --> x\n"},
		{"a comment after another", paragraphOf(html("<!-- a -->"), html("<!-- b\n# c -->")), "&#32;<!-- a --><!-- b\n    # c -->\n"},
		{"a space after a comment that holds a heading's line", paragraphOf(html("<!-- a\n# b -->"), plainText(" ")), "&#32;<!-- a\n    # b -->&#32;\n"},
		{"a tag over two lines that starts no block", paragraphOf(html("<b c='a\n # b'>")), "<b c='a\n    # b'>\n"},
		{"words after a comment in an item", item(html("<!-- a -->"), plainText(" x")), "- &#32;<!-- a --> x\n"},
		{"words after a comment behind a checkbox", task(html("<!-- a -->"), plainText(" x")), "- [ ] <!-- a --> x\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			written, err := Render(synthDoc(row.block))
			if err != nil {
				t.Fatal(err)
			}
			if written != row.want {
				t.Errorf("%s is written as %q, want %q", treeText(t, row.block), written, row.want)
			}
			stored, err := ParseForWrite(written, nil)
			if err != nil {
				t.Fatal(err)
			}
			if again := mustRender(t, stored); again != written {
				t.Errorf("%q is written again as %q", written, again)
			}
		})
	}
}

func TestKeepsALineOfCodeThatOpensNoBlock(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"x `a\n+\nb`\n",
		"x `a\n1.\nb`\n",
		"x `a\n::\nb`\n",
		"x `a\n    - b` c\n",
		"- x `a\n      - b` c\n",
		"x <!-- a\n    # b --> c\n",
	} {
		if written := mustRender(t, parseFixture(t, markdown)); written != markdown {
			t.Errorf("%q is written as %q", markdown, written)
		}
	}
}
