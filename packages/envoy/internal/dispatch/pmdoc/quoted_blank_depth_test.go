package pmdoc

import (
	"strings"
	"testing"
)

func TestAnUnclosedTypedBlocksTabBlankLinesFollowTheBrowserAtEveryQuoteDepth(t *testing.T) {
	t.Parallel()
	const callout = ":::callout{#c1 kind=\"note\" title=\"T\"}"
	for _, test := range []struct {
		name   string
		quotes int
		spread bool
	}{
		{name: "one quote", quotes: 1, spread: true},
		{name: "two quotes", quotes: 2, spread: false},
		{name: "three quotes", quotes: 3, spread: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			markers := strings.Repeat("> ", test.quotes)
			blank := strings.TrimRight(markers, " ") + "\t\n"
			markdown := markers + "- a\n" +
				markers + "  " + callout + "\n" +
				markers + "  - x\n" +
				blank + blank
			doc, err := ParseForWrite(markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q): %v", markdown, err)
			}
			list := innerTypedListOf(doc)
			if list == nil {
				t.Fatalf("ParseForWrite(%q) holds no list inside its typed block", markdown)
			}
			if spread := listSpread(list).Value(); spread != test.spread {
				t.Errorf("ParseForWrite(%q) reads the typed block's list spread=%t, want %t, as the browser editor's parser reads it at this depth",
					markdown, spread, test.spread)
			}
		})
	}
}

func innerTypedListOf(tree *Node) *Node {
	var found *Node
	var walk func(node *Node, inTyped bool)
	walk = func(node *Node, inTyped bool) {
		if found != nil {
			return
		}
		typed := inTyped || node.Type == "callout"
		if typed && (node.Type == "bullet_list" || node.Type == "ordered_list") {
			found = node
			return
		}
		for _, child := range node.Children {
			walk(child, typed)
		}
	}
	walk(tree, false)
	return found
}
