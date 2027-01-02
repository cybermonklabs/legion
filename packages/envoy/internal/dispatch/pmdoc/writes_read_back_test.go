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
