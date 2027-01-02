package pmdoc

import (
	"fmt"
	"slices"
	"testing"
)

func blocksByName(doc *Node) map[string]string {
	ids := map[string]string{}
	counts := map[string]int{}
	Walk(doc, func(node *Node) bool {
		id := node.ID()
		switch {
		case id == "" || node.Type == "doc":
		case node.Type == "paragraph":
			ids[TextContent(node)] = id
		default:
			ids[fmt.Sprintf("%s %d", node.Type, counts[node.Type])] = id
			counts[node.Type]++
		}
		return true
	})
	return ids
}

const (
	nestedBlocks = "- Parent\n  - Child\n- Other\n"
	twiceBlocks  = "- Parent\n  - First\n  - Second\n- Other\n"
	loneBlocks   = "Intro.\n\n- Only\n"
	quotedBlocks = "> Quoted.\n\nAfter.\n"
	typedBlocks  = "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nAlpha.\n:::\n"
)

type uncoveredRow struct {
	name, markdown   string
	block, find      string
	named, uncovered []string
	removed          []int
}

func uncoveredRows() []uncoveredRow {
	return []uncoveredRow{
		{
			name: "a list item under a guard on the item", markdown: twiceBlocks, block: "list_item 0", removed: []int{0, 0},
			named: []string{"list_item 0"},
		},
		{
			name: "a list item under a guard on the list holding it", markdown: twiceBlocks, block: "list_item 0", removed: []int{0, 0},
			named: []string{"bullet_list 0"},
		},
		{
			name: "a list item under no guard", markdown: twiceBlocks, block: "list_item 0", removed: []int{0, 0},
			uncovered: []string{"Parent", "bullet_list 1"},
		},
		{
			name: "a list item under its paragraph alone", markdown: twiceBlocks, block: "list_item 0", removed: []int{0, 0},
			named: []string{"Parent"}, uncovered: []string{"bullet_list 1"},
		},
		{
			name: "a list item under its paragraph and one of its nested items", markdown: twiceBlocks, block: "list_item 0", removed: []int{0, 0},
			named: []string{"Parent", "First"}, uncovered: []string{"Second"},
		},
		{
			name: "a list's only paragraph, which empties the list, under that paragraph", markdown: loneBlocks, block: "Only", removed: []int{1},
			named: []string{"Only"},
		},
		{
			name: "a list's only paragraph, which empties the list, under another block", markdown: loneBlocks, block: "Only", removed: []int{1},
			named: []string{"Intro."}, uncovered: []string{"bullet_list 0"},
		},
		{
			name: "the whole text of a list's only item, under its paragraph", markdown: loneBlocks, find: "Only", removed: []int{1},
			named: []string{"Only"},
		},
		{
			name: "the whole text of an item whose nested list takes its place, under the item", markdown: nestedBlocks, find: "Parent", removed: []int{0, 0, 0},
			named: []string{"list_item 0"},
		},
		{
			name: "the whole text of an item whose nested list takes its place, under no guard", markdown: nestedBlocks, find: "Parent", removed: []int{0, 0, 0},
			uncovered: []string{"Parent"},
		},
		{name: "part of a paragraph's text", markdown: loneBlocks, find: "Intro"},
		{
			name: "a quote's only paragraph, which empties the quote, under another block", markdown: quotedBlocks, block: "Quoted.", removed: []int{0},
			named: []string{"After."}, uncovered: []string{"blockquote 0"},
		},
		{
			name: "a typed block under the paragraph it holds", markdown: typedBlocks, block: "callout 0", removed: []int{1},
			named: []string{"Alpha."}, uncovered: []string{"callout 0"},
		},
	}
}

func TestUncoveredBlocksIsWhatOfARemovalTheGuardDoesNotCover(t *testing.T) {
	t.Parallel()
	for _, test := range uncoveredRows() {

		t.Run(test.name, func(t *testing.T) {
			doc := recorded(t, test.markdown)
			ids := blocksByName(doc)
			idOf := func(name string) string {
				t.Helper()
				if ids[name] == "" {
					t.Fatalf("no block %q in %v", name, ids)
				}
				return ids[name]
			}
			valid, err := ValidateDocument(doc, "UncoveredBlocks")
			if err != nil {
				t.Fatal(err)
			}
			named := make(map[string]struct{}, len(test.named))
			for _, name := range test.named {
				named[idOf(name)] = struct{}{}
			}
			want := make([]string, 0, len(test.uncovered))
			for _, name := range test.uncovered {
				want = append(want, idOf(name))
			}
			got := valid.UncoveredBlocks(test.removed, named)
			if !slices.Equal(got, want) {
				t.Fatalf("UncoveredBlocks under %v = %v, want %v (%v)", test.named, got, want, test.uncovered)
			}
		})
	}
}

func TestTheZeroValidDocumentLeavesNothingUncovered(t *testing.T) {
	t.Parallel()
	if got := (ValidDocument{}).UncoveredBlocks([]int{0}, nil); got != nil {
		t.Fatalf("the zero ValidDocument's UncoveredBlocks = %v, want nil", got)
	}
}
