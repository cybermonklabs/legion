package pmdoc

import (
	"fmt"
	"testing"
)

// A task list item's checkbox stands before its first paragraph, on that paragraph's first line,
// so a code span that begins the paragraph does not begin its markdown line: its fence of three
// backticks or more opens no fenced code block there, and each line ending of its code before its
// first backtick changes nothing. Go writes such a span with each line ending of its code as it
// is, and both readers read those bytes back unchanged, as the item with the whole code span in
// it. A code span that begins a later paragraph of the item, or a plain item's first paragraph,
// does begin its line: there a line ending before the first backtick would leave the fence
// opening a code block, so Go writes it as a space.
func TestCodeSpanInATaskItemKeepsTheLineEndingsItsCheckboxProtects(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, template, value, want string
		// joined is whether Go writes a line ending of the code as a space.
		joined bool
	}{
		{"an unchecked item", "- [ ] `probe`\n\nnext\n", "b\n``", "- [ ] ``` b\n`` ```\n\nnext\n", false},
		{"an unchecked item", "- [ ] `probe`\n\nnext\n", "b\r\n``", "- [ ] ``` b\r\n`` ```\n\nnext\n", false},
		{"an unchecked item", "- [ ] `probe`\n\nnext\n", "b\nc\n``", "- [ ] ``` b\nc\n`` ```\n\nnext\n", false},
		{"an unchecked item", "- [ ] `probe`\n\nnext\n", "\n``", "- [ ] ``` \n`` ```\n\nnext\n", false},
		{"a checked item", "- [x] `probe`\n\nnext\n", "b\n```", "- [x] ```` b\n``` ````\n\nnext\n", false},
		{"a checked item", "- [x] `probe`\n\nnext\n", "b\n ``", "- [x] ``` b\n `` ```\n\nnext\n", false},
		{"an ordered item", "1. [ ] `probe`\n\nnext\n", "b\n``", "1. [ ] ``` b\n`` ```\n\nnext\n", false},
		{"an item in a quote", "> - [ ] `probe`\n\nnext\n", "b\n``", "> - [ ] ``` b\n`` ```\n\nnext\n", false},
		{"control: a later paragraph of the item", "- [ ] a\n\n  `probe`\n\nnext\n", "b\n``", "- [ ] a\n\n  ``` b `` ```\n\nnext\n", true},
		{"control: a plain item", "- `probe`\n\nnext\n", "b\n``", "- ``` b `` ```\n\nnext\n", true},
	}
	var wanted []string
	for _, row := range rows {
		wanted = append(wanted, row.want)
	}
	readings := engineReadings(t, wanted)
	for index, row := range rows {
		t.Run(fmt.Sprintf("%s-%q", row.name, row.value), func(t *testing.T) {
			t.Parallel()
			tree, err := Parse(row.template)
			if err != nil {
				t.Fatal(err)
			}
			Walk(tree, func(n *Node) bool {
				if n.Type == "text" && n.Text == "probe" {
					n.Text = row.value
				}
				return true
			})
			markdown, written, err := renderedTree(tree)
			if err != nil {
				t.Fatalf("Render() = %v", err)
			}
			if markdown != row.want {
				t.Fatalf("Render() = %q, want %q", markdown, row.want)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if !back.Equal(written) {
				got, _ := back.JSON()
				t.Fatalf("Go reads %q as %s, not as the tree the render wrote", markdown, got)
			}
			if written.Equal(tree) == row.joined {
				got, _ := written.JSON()
				t.Fatalf("the render of %q wrote the tree %s, want a line ending joined: %v", row.value, got, row.joined)
			}
			reading := readings[index]
			if reading == nil {
				t.Fatalf("the browser editor reads %q as no tree", markdown)
			}
			if !reading.Equal(back) {
				got, _ := reading.JSON()
				t.Fatalf("the browser editor reads %q as %s, want Go's reading", markdown, got)
			}
		})
	}
}
