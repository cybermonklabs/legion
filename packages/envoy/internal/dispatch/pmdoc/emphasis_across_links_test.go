package pmdoc

import "testing"

// A bold or italic span that runs across text whose link mark changes is written with the emphasis
// outside the link, which closes and opens inside it. Written inside the link, the emphasis closes
// and opens again at each of the link's edges, beside a space there, and the writer writes that
// space as a character reference so that the delimiter runs open and close
// (`[**Sami&#32;**](u)**X**`). A doc-edit replace of a linked word inside a bold run writes such a
// tree (INFRA-4345 R6). A run whose first writing writes no such reference keeps its bytes, and so
// does one that no order of its marks writes without one. Each rendering reads back as the tree,
// in Go and in the browser editor's engine.
func TestABoldRunAcrossALinksEdgeIsWrittenWithNoCharacterReference(t *testing.T) {
	t.Parallel()
	strong := Mark{Type: "strong", Attrs: Attrs{"marker": "*"}}
	emphasis := Mark{Type: "emphasis", Attrs: Attrs{"marker": "*"}}
	link := Mark{Type: "link", Attrs: Attrs{"href": "https://u.example/1", "title": nil}}
	text := func(value string, marks ...Mark) *Node {
		sortMarks(marks)
		return &Node{Type: "text", Text: value, Marks: marks}
	}
	paragraph := func(children ...*Node) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
	}
	rows := []struct {
		name string
		tree *Node
		want string
	}{
		{
			"bold across a link's two edges",
			paragraph(text("Sami ", link, strong), text("X", strong), text(" bold", link, strong)),
			"**[Sami ](https://u.example/1)X[ bold](https://u.example/1)**\n",
		},
		{
			"italic across a link's two edges",
			paragraph(text("Sami ", link, emphasis), text("X", emphasis), text(" bold", link, emphasis)),
			"*[Sami ](https://u.example/1)X[ bold](https://u.example/1)*\n",
		},
		{
			"bold wholly under one link",
			paragraph(text("Sami bold", link, strong)),
			"[**Sami bold**](https://u.example/1)\n",
		},
		{
			"bold that stops at a link's edges",
			paragraph(text("Sami ", link, strong), text("X"), text(" bold", link, strong)),
			"[**Sami&#32;**](https://u.example/1)X[**&#32;bold**](https://u.example/1)\n",
		},
		{
			"bold around a link with no space at its edges",
			paragraph(text("Sami", strong), text("said", link, strong), text("bold", strong)),
			"**Sami**[**said**](https://u.example/1)**bold**\n",
		},
		{
			"bold around a link with a space at its edges",
			paragraph(text("Sami ", strong), text("said", link, strong), text(" bold", strong)),
			"**Sami [said](https://u.example/1) bold**\n",
		},
		{
			"bold across a link's edge before punctuation",
			paragraph(text("Sami ", link, strong), text(".", strong)),
			"**[Sami ](https://u.example/1).**\n",
		},
	}
	rendered := make([]string, len(rows))
	for index, row := range rows {
		markdown, err := Render(row.tree)
		if err != nil {
			t.Fatalf("%s: Render: %v", row.name, err)
		}
		rendered[index] = markdown
	}
	readings := engineReadings(t, rendered)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if rendered[index] != row.want {
				t.Errorf("Render = %q, want %q", rendered[index], row.want)
			}
			if back, err := Parse(rendered[index]); err != nil || !back.Equal(row.tree) {
				got, _ := back.JSON()
				t.Errorf("Go reads the rendering %q back as %s (%v), want the tree", rendered[index], got, err)
			}
			if engine := readings[index]; engine == nil || !engine.Equal(row.tree) {
				got, _ := engine.JSON()
				t.Errorf("the engine reads the rendering %q back as %s, want the tree", rendered[index], got)
			}
		})
	}
}
