package pmdoc

import (
	"reflect"
	"testing"
)

func servedStampIDs(doc *Node) []string {
	ids := make([]string, len(doc.Children))
	for i, block := range doc.Children {
		ids[i] = block.Attrs.BlockID.Value()
	}
	return ids
}

func TestStampTopLevelBlockIDs(t *testing.T) {
	t.Parallel()
	para := func(id, text string) *Node { return stampIdentified(id, synthParagraph(synthText(text))) }
	heading := func(id string) *Node {
		return stampIdentified(id, &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: []*Node{synthText("Heading")}})
	}
	callout := func(id string, children ...*Node) *Node {
		return stampIdentified(id, &Node{Type: "callout", Children: children})
	}
	comment := writtenCommentMark("ids-comment")
	marked := func(id, text string) *Node { return stampIdentified(id, synthParagraph(synthText(text, comment))) }
	refused := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some("go&amp;x")}}, Children: []*Node{synthText("x := 1")}}
	for _, row := range []struct {
		name    string
		live    *Node
		types   []string
		want    []string
		warn    []int
		prepare func(*Node, DisplaySources, []BlockOffset) []BlockOffset
	}{
		{
			name: "each top-level node in its own block",
			live: synthDoc(para("first", "same"), para("second", "same"), heading("heading"),
				stampIdentified("list", &Node{Type: "bullet_list", Children: []*Node{{Type: "list_item", Children: []*Node{synthParagraph(synthText("item"))}}}}),
				stampIdentified("table", writtenTable(synthText("head"))), callout("typed", synthParagraph(synthText("typed body")))),
			types: []string{"paragraph", "paragraph", "heading", "bullet_list", "table", "callout"},
			want:  []string{"first", "second", "heading", "list", "table", "typed"},
		},
		{
			name:  "drawn directive does not take its neighbours IDs",
			live:  synthDoc(marked("before", "Before"), stampSplitDirective(synthParagraph(synthText("Body"))), marked("after", "After")),
			types: []string{"paragraph", "paragraph", "paragraph", "heading", "paragraph", "paragraph"},
			want:  []string{"before", "", "", "", "", "after"},
			warn:  []int{1, 2, 3, 4},
		},
		{
			name:  "typed block drawn as one paragraph",
			live:  synthDoc(para("before", "Before"), callout("refused", refused), para("after", "After")),
			types: []string{"paragraph", "paragraph", "paragraph"},
			want:  []string{"before", "", "after"},
			warn:  []int{1},
		},
		{
			name:  "no live block contains the whole range",
			live:  synthDoc(para("first", "first"), para("second", "second")),
			types: []string{"paragraph", "paragraph"},
			want:  []string{"", "second"},
			warn:  []int{0},
			prepare: func(_ *Node, _ DisplaySources, offsets []BlockOffset) []BlockOffset {
				offsets[0].To--
				return offsets
			},
		},
		{
			name:  "display typed ID differs from the live ID",
			live:  synthDoc(callout("markdown-id", synthParagraph(synthText("Body"))), para("after", "After")),
			types: []string{"callout", "paragraph"},
			want:  []string{"", "after"},
			prepare: func(_ *Node, _ DisplaySources, offsets []BlockOffset) []BlockOffset {
				offsets[0].ID = "live-id"
				return offsets
			},
		},
		{
			name:  "child with no ID",
			live:  synthDoc(para("before", "Before"), synthParagraph(synthText("Body")), para("after", "After")),
			types: []string{"paragraph", "paragraph", "paragraph"},
			want:  []string{"before", "", "after"},
		},
		{
			name:  "repeated ID is served on neither block",
			live:  synthDoc(para("before", "Before"), para("twins", "Same"), para("twins", "Same"), para("after", "After")),
			types: []string{"paragraph", "paragraph", "paragraph", "paragraph"},
			want:  []string{"before", "", "", "after"},
		},
		{
			name:  "empty paragraph draws no byte",
			live:  synthDoc(para("undrawn", "")),
			types: []string{"paragraph"},
			want:  []string{""},
			prepare: func(served *Node, _ DisplaySources, offsets []BlockOffset) []BlockOffset {
				stampIdentified("stale", served.Children[0])
				return offsets
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			markdown, _, offsets, _, err := RenderWithSources(row.live, nil)
			if err != nil {
				t.Fatalf("RenderWithSources: %v", err)
			}
			served, sources := ReadForDisplayWithSources(markdown, DisplayLatest)
			var types []string
			for _, n := range served.Children {
				types = append(types, n.Type)
			}
			if !reflect.DeepEqual(types, row.types) {
				t.Fatalf("served types = %q, want %q (markdown %q)", types, row.types, markdown)
			}
			if row.prepare != nil {
				offsets = row.prepare(served, sources, offsets)
			}
			logger, output := stampLog(t)
			StampTopLevelBlockIDs(served, sources, offsets, logger.Warn)
			if got := servedStampIDs(served); !reflect.DeepEqual(got, row.want) {
				t.Errorf("served IDs = %q, want %q", got, row.want)
			}
			var wants []map[string]any
			for _, index := range row.warn {
				wants = append(wants, map[string]any{"index": float64(index)})
			}
			requireStampWarnings(t, output, wants...)
		})
	}
}
