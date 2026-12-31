package pmdoc

import "testing"

func TestMisreadBlocksOfNamesEachWayABlockIsNotGivenBack(t *testing.T) {
	t.Parallel()
	struck := Mark{Type: "strike_through"}
	comment := &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<!--")}}}
	for _, row := range []struct {
		name  string
		block *Node
		want  MisreadBlocks
	}{
		{name: "a paragraph of plain words", block: paragraph("plain words")},
		{name: "an empty paragraph beside other blocks", block: &Node{Type: "paragraph"}},
		{name: "a paragraph of a line break alone", block: &Node{Type: "paragraph", Children: []*Node{{Type: "hardbreak"}}}, want: MisreadBlocks{ReadsAsOthers: true}},
		{name: "a text struck twice", block: &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "struck", Marks: []Mark{struck, struck}}}}, want: MisreadBlocks{MarkTwice: true}},
		{name: "a comment that nothing closes", block: &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Opening "}, comment, {Type: "text", Text: " words."}}}, want: MisreadBlocks{Refused: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree := &Node{Type: "doc", Children: []*Node{paragraph("before"), row.block, paragraph("after")}}
			ensureBlockIDs(tree, MintBlockID)
			got, err := MisreadBlocksOf(tree)
			if err != nil {
				t.Fatalf("measure the document: %v", err)
			}
			if got != row.want {
				t.Errorf("the document's misreads are %+v, want %+v", got, row.want)
			}
		})
	}
}
