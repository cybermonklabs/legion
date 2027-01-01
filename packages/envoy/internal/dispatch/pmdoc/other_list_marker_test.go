package pmdoc

import (
	"slices"
	"testing"
)

// The renderer is the judge: it writes each list alone and as the second of two, which gives it the other marker.
func TestWithOtherListMarkerIsWhatTheRendererWritesForASecondList(t *testing.T) {
	t.Parallel()
	for name, markdown := range map[string]string{
		"a bullet list":               "- One.\n- Two.\n",
		"an ordered list":             "9. One.\n10. Two.\n",
		"lists in a list":             "- One.\n  - Nested.\n  - Nested too.\n- Two.\n  1. Counted.\n  2. Counted too.\n",
		"a list that opens a list":    "1. - One.\n   - Two.\n2. - Three.\n",
		"a loose list":                "- One.\n\n  More.\n\n- Two.\n",
		"a task list":                 "- [ ] One.\n- [x] Two.\n",
		"code and a rule in an item":  "- One.\n\n  ```\n  - code\n  * code\n  ```\n\n  ---\n\n- Two.\n",
		"a dash that opens a line":    "- One\n  \\- two.\n- Three.\n",
		"a quoted list in an item":    "- One.\n\n  > - Quoted.\n  > - Quoted too.\n\n- Two.\n",
		"a number that opens an item": "- 1\\. One.\n- Two.\n",
	} {
		for around, wrap := range map[string]func(...*Node) *Node{
			"at the top": func(lists ...*Node) *Node { return &Node{Type: "doc", Children: lists} },
			"in a quote": func(lists ...*Node) *Node {
				return &Node{Type: "doc", Children: []*Node{{Type: "blockquote", Children: lists}}}
			},
			"in an item": func(lists ...*Node) *Node {
				item := &Node{Type: "list_item", Children: append([]*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Outer."}}}}, lists...)}
				return &Node{Type: "doc", Children: []*Node{{Type: "ordered_list", Children: []*Node{item}}}}
			},
		} {
			t.Run(name+" "+around, func(t *testing.T) {
				t.Parallel()
				list := func(id string) *Node {
					parsed, err := Parse(markdown)
					if err != nil || len(parsed.Children) != 1 {
						t.Fatalf("read %q: %d blocks, %v; want one list", markdown, len(parsed.Children), err)
					}
					parsed.Children[0].Attrs.BlockID = Some(id)
					return parsed.Children[0]
				}
				written := func(doc *Node, id string) (string, BlockOffset, string) {
					rendered, blocks, err := RenderWithBlockOffsets(doc)
					if err != nil {
						t.Fatalf("write %q: %v", markdown, err)
					}
					at := slices.IndexFunc(blocks, func(block BlockOffset) bool { return block.ID == id })
					if at < 0 {
						t.Fatalf("the list has no place in %q", rendered)
					}
					return rendered, blocks[at], rendered[blocks[at].From:blocks[at].To]
				}
				aloneDocument, aloneBlock, alone := written(wrap(list("list")), "list")
				pairDocument, pairBlock, second := written(wrap(list("before"), list("list")), "list")
				if alone == second {
					t.Fatalf("the second list has the marker of the first: %q", second)
				}
				if got, ok := WithOtherListMarker(aloneDocument, aloneBlock); !ok || got != second {
					t.Errorf("the first list with the other marker is\n%q, want\n%q", got, second)
				}
				if got, ok := WithOtherListMarker(pairDocument, pairBlock); !ok || got != alone {
					t.Errorf("the second list with the other marker is\n%q, want\n%q", got, alone)
				}
				if !FirstListMarker(alone) || FirstListMarker(second) {
					t.Errorf("the first marker is read as %t of %q and %t of %q", FirstListMarker(alone), alone, FirstListMarker(second), second)
				}
			})
		}
	}
	if _, ok := WithOtherListMarker("- One.\n", BlockOffset{Type: "paragraph", To: 7}); ok {
		t.Error("a paragraph has another marker, want none")
	}
}
